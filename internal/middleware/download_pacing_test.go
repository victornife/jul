// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/reqdeadline"
	"jul/internal/respwriter"
	"jul/internal/websocketx"
)

type pacingTestWriter struct {
	header   http.Header
	statuses []int
	headers  []http.Header
	body     bytes.Buffer
	write    func([]byte) (int, error)
	deadline func(time.Time) error
	flushed  int
}

func TestDownloadPacingDeferredRefusalUsesBoundedFallback(t *testing.T) {
	policy := downloadbudget.Policy{Rate: 1, Burst: downloadbudget.MaxChunk}
	manager, err := downloadbudget.NewSubpoolManager(policy, 4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Configure(policy, []downloadbudget.SubpoolPolicy{{
		Name:   "media",
		Policy: policy,
	}}); err != nil {
		t.Fatal(err)
	}
	budget, err := manager.SelectGlobal()
	if err != nil {
		t.Fatal(err)
	}
	held, err := manager.PacingAcquireAtLeast(
		t.Context(), downloadbudget.MaxChunk, downloadbudget.MaxChunk,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Settle(0) }()

	pacing, err := DownloadPacing(budget, DownloadPacingOptions{
		WriteTimeout:      time.Second,
		WaitTimeout:       10 * time.Millisecond,
		RouteGETAdmission: true,
		OnSelection:       func(DownloadPacingSelection) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	body := bytes.Repeat([]byte("x"), 8<<10)
	handler := pacing(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write(body)
	}))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := downloadbudget.WithSelection(
			r.Context(), downloadbudget.Selection{Pacer: budget},
		)
		handler.ServeHTTP(w, r.WithContext(ctx))
	}))
	defer server.Close()
	response, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	responseBody, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil || response.StatusCode != http.StatusForbidden ||
		!bytes.Equal(responseBody, body) {
		t.Fatalf("status=%d body=%d error=%v, want %d with full refusal body",
			response.StatusCode, len(responseBody), readErr, http.StatusForbidden)
	}
}

type testPacingGrant struct {
	size    int64
	settled int64
}

func (g *testPacingGrant) Size() int64 { return g.size }
func (g *testPacingGrant) Settle(written int64) error {
	g.settled += written
	return nil
}

type testPacingBudget struct {
	acquire func(context.Context, int64, int64) (downloadbudget.PacingGrant, error)
}

func (b testPacingBudget) PacingAcquire(context.Context, int64) (downloadbudget.PacingGrant, error) {
	return nil, errors.New("unexpected acquire")
}
func (b testPacingBudget) PacingAcquireAtLeast(
	ctx context.Context, want, minimum int64,
) (downloadbudget.PacingGrant, error) {
	return b.acquire(ctx, want, minimum)
}
func (b testPacingBudget) PacingAcquireFramed(
	ctx context.Context, want int64,
) (downloadbudget.PacingGrant, error) {
	return b.acquire(ctx, want, want)
}
func (testPacingBudget) PacingReserveTransfer() (downloadbudget.PacingTransferSlot, error) {
	return nil, errors.New("not implemented")
}
func (testPacingBudget) PacingProtectMinimumBurst(int64) (downloadbudget.PacingBurstLease, error) {
	return nil, errors.New("not implemented")
}
func (testPacingBudget) Snapshot() downloadbudget.Snapshot { return downloadbudget.Snapshot{} }

func newFramingTestWriter(
	t *testing.T,
	raw *pacingTestWriter,
	budget downloadbudget.PacingBudget,
) *downloadPacingWriter {
	t.Helper()
	pw := &downloadPacingWriter{
		ResponseWriter: raw,
		ctx:            context.Background(),
		budget:         budget,
		opts: DownloadPacingOptions{
			WriteTimeout: time.Second,
			WaitTimeout:  20 * time.Millisecond,
		},
		controller: http.NewResponseController(raw),
		h2:         true,
		h2Length:   -1,
		h3Length:   -1,
	}
	pw.deadlines = newPacingDeadlines(pw.ctx, pw.controller, time.Time{}, false)
	t.Cleanup(pw.deadlines.close)
	return pw
}

func TestDownloadPacingH2FramingHelperErrors(t *testing.T) {
	t.Run("zero declaration retains ambiguous native charge", func(t *testing.T) {
		sentinel := errors.New("native framing error")
		raw := pacingWriter()
		raw.write = func([]byte) (int, error) { return 0, sentinel }
		grant := &testPacingGrant{size: 1}
		pw := newFramingTestWriter(t, raw, testPacingBudget{
			acquire: func(_ context.Context, want, minimum int64) (downloadbudget.PacingGrant, error) {
				if want != 1 || minimum != 1 {
					t.Fatalf("grant want=%d minimum=%d", want, minimum)
				}
				return grant, nil
			},
		})
		pw.h2Length = 0
		n, err := pw.writeH2FramingCall([]byte("x"))
		if n != 0 || !errors.Is(err, sentinel) || !errors.Is(pw.err, sentinel) || grant.settled != 1 {
			t.Fatalf("n=%d err=%v pacing_err=%v settled=%d",
				n, err, pw.err, grant.settled)
		}
	})

	t.Run("native length rejection refunds reserved bytes", func(t *testing.T) {
		sentinel := errors.New(errPacingHTTP2ContentLength.Error())
		raw := pacingWriter()
		raw.write = func([]byte) (int, error) { return 0, sentinel }
		grant := &testPacingGrant{size: 7}
		pw := newFramingTestWriter(t, raw, testPacingBudget{
			acquire: func(context.Context, int64, int64) (downloadbudget.PacingGrant, error) {
				return grant, nil
			},
		})
		pw.status = http.StatusOK
		pw.h2Length = 3
		_, err := pw.writeH2FramingCall([]byte("payload"))
		if !errors.Is(err, sentinel) || grant.settled != 0 || !pw.h2Rejected || pw.err != nil {
			t.Fatalf("err=%v settled=%d", err, grant.settled)
		}
	})

	t.Run("refusal acquisition falls back unbudgeted", func(t *testing.T) {
		raw := pacingWriter()
		pw := newFramingTestWriter(t, raw, testPacingBudget{
			acquire: func(context.Context, int64, int64) (downloadbudget.PacingGrant, error) {
				return nil, downloadbudget.ErrQueueFull
			},
		})
		pw.status, pw.beforeGETAdmission = http.StatusForbidden, true
		n, err := pw.writeH2FramingCall([]byte("denied"))
		if err != nil || n != 6 || raw.body.String() != "denied" ||
			!pw.unbudgetedRefusal || pw.err != nil {
			t.Fatalf("n=%d err=%v body=%q pacing_err=%v fallback=%t",
				n, err, raw.body.String(), pw.err, pw.unbudgetedRefusal)
		}
	})

	t.Run("success acquisition error fails closed", func(t *testing.T) {
		raw := pacingWriter()
		sentinel := errors.New("queue unavailable")
		pw := newFramingTestWriter(t, raw, testPacingBudget{
			acquire: func(context.Context, int64, int64) (downloadbudget.PacingGrant, error) {
				return nil, sentinel
			},
		})
		pw.status = http.StatusOK
		pw.sendTimeout = time.Millisecond
		n, err := pw.writeH2FramingCall([]byte("payload"))
		if n != 0 || !errors.Is(err, sentinel) || !errors.Is(pw.err, sentinel) {
			t.Fatalf("n=%d err=%v pacing_err=%v", n, err, pw.err)
		}
	})

	t.Run("send timeout keeps its cause", func(t *testing.T) {
		raw := pacingWriter()
		pw := newFramingTestWriter(t, raw, testPacingBudget{
			acquire: func(ctx context.Context, _, _ int64) (downloadbudget.PacingGrant, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
		})
		pw.sendTimeout = time.Millisecond
		n, err := pw.writeH2FramingCall([]byte("payload"))
		if n != 0 || !errors.Is(err, context.DeadlineExceeded) ||
			!errors.Is(pw.err, context.DeadlineExceeded) {
			t.Fatalf("n=%d err=%v pacing_err=%v", n, err, pw.err)
		}
	})

}

func TestDownloadPacingHTTP2FramedWritesAcrossBudgets(t *testing.T) {
	const burst = downloadbudget.MaxChunk
	for _, path := range []struct {
		name      string
		rate      int64
		length    int
		first     int
		second    int
		wantBytes int
		wantError bool
	}{
		{
			name: "large valid write", rate: 10 << 20, length: 160 << 10,
			first: 160 << 10, wantBytes: 160 << 10,
		},
		{
			name: "implicit serialization then rejected write", rate: 1, length: 128 << 10,
			first: int(burst), second: 160 << 10, wantBytes: int(burst), wantError: true,
		},
		{
			name: "burst remains bounded", rate: 1, length: 160 << 10,
			first: 160 << 10, wantBytes: int(burst), wantError: true,
		},
	} {
		for _, scope := range []string{"flat", "global", "named"} {
			t.Run(path.name+"/"+scope, func(t *testing.T) {
				policy := downloadbudget.Policy{Rate: path.rate, Burst: burst}
				var budget downloadbudget.PacingBudget
				if scope == "flat" {
					flat, err := downloadbudget.New(policy, 8, 8)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(flat.Close)
					budget = flat
				} else {
					manager, err := downloadbudget.NewSubpoolManager(policy, 8, 8)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(manager.Close)
					setup := downloadbudget.Policy{Rate: 10 << 20, Burst: burst}
					if err := manager.Configure(policy, []downloadbudget.SubpoolPolicy{{
						Name: "media", Policy: setup,
					}}); err != nil {
						t.Fatal(err)
					}
					if scope == "named" {
						budget, err = manager.Select("media")
					} else {
						budget, err = manager.SelectGlobal()
					}
					if err != nil {
						t.Fatal(err)
					}
					// Fill the newly installed named pool before reducing its rate.
					deadline := time.Now().Add(time.Second)
					for budget.Snapshot().AvailableBytes < burst && time.Now().Before(deadline) {
						time.Sleep(time.Millisecond)
					}
					if budget.Snapshot().AvailableBytes < burst {
						t.Fatal("initial burst did not fill")
					}
					if err := manager.Configure(policy, []downloadbudget.SubpoolPolicy{{
						Name: "media", Policy: policy,
					}}); err != nil {
						t.Fatal(err)
					}
				}
				pacing, err := DownloadPacing(budget, DownloadPacingOptions{
					WriteTimeout: time.Second, WaitTimeout: 250 * time.Millisecond,
					RouteGETAdmission: true, ConfiguredBurstFloor: scope != "flat",
					OnSelection: func(DownloadPacingSelection) {},
				})
				if err != nil {
					t.Fatal(err)
				}
				action := pacing(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if !AdmitDownloadDeliveryGET(w, r) {
						return
					}
					w.Header().Set("Content-Length", strconv.Itoa(path.length))
					_, _ = w.Write(bytes.Repeat([]byte("x"), path.first))
					if path.second != 0 {
						n, err := w.Write(bytes.Repeat([]byte("y"), path.second))
						if n != 0 || !isHTTP2ContentLengthError(err) {
							t.Errorf("rejected write returned %d, %v", n, err)
						}
					}
				}))
				settled := make(chan struct{})
				server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					defer close(settled)
					ctx := downloadbudget.WithSelection(r.Context(), downloadbudget.Selection{Pacer: budget})
					action.ServeHTTP(w, r.WithContext(ctx))
				}))
				server.EnableHTTP2 = true
				server.StartTLS()
				defer server.Close()
				client := server.Client()
				client.Timeout = 2 * time.Second

				response, err := client.Get(server.URL)
				if err != nil {
					t.Fatal(err)
				}
				body, readErr := io.ReadAll(response.Body)
				_ = response.Body.Close()
				<-settled
				if response.ProtoMajor != 2 || response.StatusCode != http.StatusOK ||
					!bytes.Equal(body, bytes.Repeat([]byte("x"), path.wantBytes)) ||
					(readErr != nil) != path.wantError {
					t.Fatalf("response: %s %d body=%d, error=%v", response.Proto, response.StatusCode, len(body), readErr)
				}
				if got := budget.Snapshot().ChargedBytes; got != uint64(path.wantBytes) {
					t.Fatalf("charged=%d want=%d", got, path.wantBytes)
				}
			})
		}
	}
}

func TestDownloadPacingHTTP2FramedAdmissionAfterPartialGrant(t *testing.T) {
	const declared = downloadbudget.MaxChunk + 1000
	payload := bytes.Repeat([]byte("x"), int(declared))
	policy := downloadbudget.Policy{Rate: 1, Burst: downloadbudget.MaxChunk}
	for _, status := range []int{http.StatusOK, http.StatusForbidden} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			manager, err := downloadbudget.NewSubpoolManager(policy, 8, 8)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			if err := manager.Configure(policy, []downloadbudget.SubpoolPolicy{{
				Name:   "media",
				Policy: policy,
			}}); err != nil {
				t.Fatal(err)
			}
			budget, err := manager.SelectGlobal()
			if err != nil {
				t.Fatal(err)
			}
			held, err := manager.PacingAcquireAtLeast(
				t.Context(), downloadbudget.MaxChunk, downloadbudget.MaxChunk,
			)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = held.Settle(0) }()
			pacing, err := DownloadPacing(budget, DownloadPacingOptions{
				WriteTimeout:         time.Second,
				WaitTimeout:          10 * time.Millisecond,
				RouteGETAdmission:    true,
				ConfiguredBurstFloor: true,
				OnSelection:          func(DownloadPacingSelection) {},
			})
			if err != nil {
				t.Fatal(err)
			}
			action := pacing(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", strconv.Itoa(int(declared)))
				w.WriteHeader(status)
				_, _ = w.Write(payload)
			}))
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx := downloadbudget.WithSelection(
					r.Context(), downloadbudget.Selection{Pacer: budget},
				)
				action.ServeHTTP(w, r.WithContext(ctx))
			}))
			server.EnableHTTP2 = true
			server.StartTLS()
			defer server.Close()

			response, requestErr := server.Client().Get(server.URL)
			var body []byte
			var readErr error
			if response != nil {
				body, readErr = io.ReadAll(response.Body)
				_ = response.Body.Close()
			}
			if status == http.StatusForbidden {
				if requestErr != nil || readErr != nil || response.StatusCode != status ||
					!bytes.Equal(body, payload) {
					t.Fatalf("refusal: status=%v body=%d request=%v read=%v",
						func() any {
							if response == nil {
								return nil
							}
							return response.StatusCode
						}(), len(body), requestErr, readErr)
				}
				return
			}
			if requestErr == nil && readErr == nil && bytes.Equal(body, payload) {
				t.Fatal("successful response bypassed exhausted framing credit")
			}
		})
	}
}

func (w *pacingTestWriter) Header() http.Header { return w.header }
func (w *pacingTestWriter) WriteHeader(s int) {
	w.statuses = append(w.statuses, s)
	w.headers = append(w.headers, w.header.Clone())
}
func (w *pacingTestWriter) Write(p []byte) (int, error) {
	w.ensureFinal()
	if w.write != nil {
		return w.write(p)
	}
	return w.body.Write(p)
}
func (w *pacingTestWriter) ensureFinal() {
	for _, status := range w.statuses {
		if status >= 200 || status == http.StatusSwitchingProtocols {
			return
		}
	}
	w.WriteHeader(http.StatusOK)
}
func (w *pacingTestWriter) SetWriteDeadline(d time.Time) error {
	if w.deadline != nil {
		return w.deadline(d)
	}
	return nil
}
func (w *pacingTestWriter) Flush() { _ = w.FlushError() }
func (w *pacingTestWriter) FlushError() error {
	w.ensureFinal()
	w.flushed++
	return nil
}
func (w *pacingTestWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, errors.New("not hijacked")
}
func (w *pacingTestWriter) ReadFrom(io.Reader) (int64, error) {
	panic("underlying ReadFrom bypassed pacing")
}

func pacingBudget(t *testing.T, burst int64, waiters int) *downloadbudget.Budget {
	t.Helper()
	b, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: burst}, waiters, 1)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func pacingHandler(t *testing.T, b *downloadbudget.Budget, h http.Handler) http.Handler {
	t.Helper()
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second, WriteTimeout: time.Second, OnSelection: ignorePacingSelection})
	if err != nil {
		t.Fatal(err)
	}
	return mw(h)
}

func ignorePacingSelection(DownloadPacingSelection) {}

func TestDownloadPacingPostAdmission(t *testing.T) {
	for _, exhausted := range []bool{false, true} {
		t.Run(fmt.Sprintf("exhausted=%t", exhausted), func(t *testing.T) {
			budget := pacingBudget(t, 10, 4)
			defer budget.Close()
			if exhausted {
				grant, err := budget.Acquire(context.Background(), 10)
				if err != nil {
					t.Fatal(err)
				}
				if err := grant.Settle(10); err != nil {
					t.Fatal(err)
				}
			}
			var refusal string
			mw, err := DownloadPacing(budget, DownloadPacingOptions{
				WaitTimeout: time.Second, WriteTimeout: time.Second,
				PostAdmissionTimeout: 20 * time.Millisecond,
				OnPostAdmissionRefusal: func(reason string) {
					refusal = reason
				},
				OnSelection: ignorePacingSelection,
			})
			if err != nil {
				t.Fatal(err)
			}
			dispatched := false
			sink := &captureSink{}
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !AdmitDownloadPacing(w, r) {
					return
				}
				dispatched = true
				_, _ = io.WriteString(w, "ok")
			})
			handler := RequestID()(AccessLog(sink)(mw(next)))
			w := &pacingTestWriter{header: make(http.Header)}
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", nil))
			if exhausted {
				if dispatched || refusal != "timeout" || len(w.statuses) != 1 || w.statuses[0] != http.StatusTooManyRequests ||
					w.Header().Get("Retry-After") != "1" || w.Header().Get("Content-Length") != "0" || w.body.Len() != 0 ||
					budget.Snapshot().ChargedBytes != 10 {
					t.Fatalf("refusal: dispatch=%t reason=%q statuses=%v headers=%v body=%q",
						dispatched, refusal, w.statuses, w.Header(), w.body.String())
				}
				if len(sink.records) != 1 || sink.records[0].PacingReason != "download_admission_timeout" {
					t.Fatalf("access records = %+v", sink.records)
				}
			} else if !dispatched || refusal != "" || w.body.String() != "ok" ||
				budget.Snapshot().AvailableBytes > 8 {
				t.Fatalf("admission: dispatch=%t reason=%q body=%q snapshot=%+v",
					dispatched, refusal, w.body.String(), budget.Snapshot())
			}
			if snapshot := budget.Snapshot(); snapshot.Waiters != 0 || snapshot.Outstanding != 0 {
				t.Fatalf("admission leaked budget state: %+v", snapshot)
			}
		})
	}
}

func TestDownloadPacingPostAdmissionQueueClosedAndCanceled(t *testing.T) {
	for _, mode := range []string{"queue_full", "closed", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			budget := pacingBudget(t, 10, 0)
			defer budget.Close()
			switch mode {
			case "queue_full":
				grant, err := budget.Acquire(context.Background(), 10)
				if err != nil {
					t.Fatal(err)
				}
				if err := grant.Settle(10); err != nil {
					t.Fatal(err)
				}
			case "closed":
				budget.Close()
			}
			var refusal string
			mw, err := DownloadPacing(budget, DownloadPacingOptions{
				WaitTimeout: time.Second, WriteTimeout: time.Second, PostAdmissionTimeout: 20 * time.Millisecond,
				OnPostAdmissionRefusal: func(reason string) { refusal = reason },
				OnSelection:            ignorePacingSelection,
			})
			if err != nil {
				t.Fatal(err)
			}
			dispatched := false
			sink := &captureSink{}
			handler := RequestID()(AccessLog(sink)(mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if AdmitDownloadPacing(w, r) {
					dispatched = true
				}
			}))))
			req := httptest.NewRequest(http.MethodPost, "/", nil)
			if mode == "canceled" {
				ctx, cancel := context.WithCancel(req.Context())
				cancel()
				req = req.WithContext(ctx)
			}
			writer := &pacingTestWriter{header: make(http.Header)}
			handler.ServeHTTP(writer, req)
			wantReason := "download_admission_" + mode
			wantStatus, wantRefusal, wantRetry := http.StatusTooManyRequests, mode, "1"
			switch mode {
			case "closed":
				wantReason, wantStatus, wantRefusal, wantRetry = "download_admission_unavailable", http.StatusServiceUnavailable, "unavailable", ""
			case "canceled":
				wantReason, wantStatus, wantRefusal, wantRetry = "download_canceled", 0, "", ""
			}
			if dispatched || refusal != wantRefusal || writer.body.Len() != 0 || writer.Header().Get("Retry-After") != wantRetry ||
				(wantStatus == 0 && len(writer.statuses) != 0) ||
				(wantStatus != 0 && (len(writer.statuses) != 1 || writer.statuses[0] != wantStatus)) ||
				len(sink.records) != 1 || sink.records[0].PacingReason != wantReason {
				t.Fatalf("dispatch=%t refusal=%q statuses=%v headers=%v body=%q records=%+v",
					dispatched, refusal, writer.statuses, writer.Header(), writer.body.String(), sink.records)
			}
			snapshot := budget.Snapshot()
			if snapshot.Waiters != 0 || snapshot.Outstanding != 0 {
				t.Fatalf("admission leaked budget state: %+v", snapshot)
			}
		})
	}
}

func TestDownloadPostProbeReleasesSlotAndAttributesSaturation(t *testing.T) {
	policy := downloadbudget.Policy{Rate: downloadbudget.MaxChunk, Burst: downloadbudget.MaxChunk}
	const transfers = downloadbudget.MinimumParentWaiters
	budget, err := downloadbudget.NewSubpoolManager(policy, transfers, transfers)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	if err := budget.ConfigureWithLending(policy, []downloadbudget.SubpoolPolicy{{Name: "media", Policy: policy}}, false); err != nil {
		t.Fatal(err)
	}
	sink := &captureSink{}
	mw, err := DownloadPacing(budget, DownloadPacingOptions{
		WaitTimeout: time.Second, WriteTimeout: time.Second, PostAdmissionTimeout: time.Second,
		OnSelection:    ignorePacingSelection,
		RouteEligible:  func(*http.Request) bool { return true },
		RouteSupported: func(*http.Request) bool { return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	dispatches := 0
	handler := RequestID()(AccessLog(sink)(mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !AdmitDownloadPacing(w, r) {
			return
		}
		dispatches++
		// This is the window in which the proxy waits for upload admission.
		if got := budget.Snapshot().Transfers; got != 0 {
			t.Errorf("upload admission held %d download transfer slots", got)
		}
		other, err := budget.PacingReserveTransfer()
		if err != nil {
			t.Errorf("unrelated download refused during upload admission: %v", err)
		} else {
			other.Release()
		}
		w.Header().Set("Content-Length", "1")
		_, _ = w.Write([]byte("x"))
	}))))
	send := func() *pacingTestWriter {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.Proto, req.ProtoMajor, req.ProtoMinor = "HTTP/2.0", 2, 0
		req = req.WithContext(downloadbudget.WithSelection(req.Context(), downloadbudget.Selection{Pacer: budget}))
		writer := &pacingTestWriter{header: make(http.Header)}
		handler.ServeHTTP(writer, req)
		return writer
	}
	first := send()
	if first.body.String() != "x" || budget.Snapshot().ChargedBytes != 1 || budget.Snapshot().Transfers != 0 {
		t.Fatalf("response did not reacquire and settle exactly once: body=%q budget=%+v", &first.body, budget.Snapshot())
	}
	for range transfers {
		blocking, err := budget.PacingReserveTransfer()
		if err != nil {
			t.Fatal(err)
		}
		defer blocking.Release()
	}
	refused := send()
	if dispatches != 1 || len(refused.statuses) != 1 || refused.statuses[0] != http.StatusTooManyRequests ||
		refused.Header().Get("Retry-After") != "1" || refused.body.Len() != 0 {
		t.Fatalf("wrong saturation response: statuses=%v headers=%v dispatched=%d", refused.statuses, refused.Header(), dispatches)
	}
	record := sink.records[1]
	if record.PacingReason != "download_admission_queue_full" || record.PacingDirection != "download" || record.PacingTier != "parent" {
		t.Fatalf("lost request attribution: %+v", record)
	}
}

func TestDownloadPacingHTTP1PostBodiesAndEarlyResponse(t *testing.T) {
	budget := pacingBudget(t, 65536, 4)
	defer budget.Close()
	mw, err := DownloadPacing(budget, DownloadPacingOptions{
		WaitTimeout: time.Second, WriteTimeout: time.Second,
		OnSelection:    ignorePacingSelection,
		RouteEligible:  func(*http.Request) bool { return true },
		RouteSupported: func(*http.Request) bool { return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	readBodies := make(chan string, 8)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = GuardDownloadPacingProxyBody(r)
		var data []byte
		var err error
		switch r.URL.Query().Get("mode") {
		case "complete":
			data, err = io.ReadAll(r.Body)
		case "partial":
			data = make([]byte, 4)
			_, err = io.ReadFull(r.Body, data)
		}
		if err != nil {
			t.Errorf("request body: %v", err)
		}
		readBodies <- string(data)
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, "paced-response")
	}))
	server := httptest.NewUnstartedServer(handler)
	server.Config.ConnContext = reqdeadline.ConnContext
	server.Start()
	defer server.Close()
	for _, tc := range []struct {
		name, mode, framing, body, want string
		expectContinue                  bool
	}{
		{"fixed complete", "complete", "Content-Length: 8\r\n", "complete", "complete", false},
		{"fixed partial", "partial", "Content-Length: 8\r\n", "part", "part", false},
		{"fixed unread", "unread", "Content-Length: 8\r\n", "", "", false},
		{"chunked complete", "complete", "Transfer-Encoding: chunked\r\n", "4\r\npart\r\n0\r\n\r\n", "part", false},
		{"chunked partial", "partial", "Transfer-Encoding: chunked\r\n", "4\r\npart\r\n", "part", false},
		{"expect consumed", "complete", "Content-Length: 8\r\nExpect: 100-continue\r\n", "complete", "complete", true},
		{"expect unread", "unread", "Content-Length: 8\r\nExpect: 100-continue\r\n", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			reader := bufio.NewReader(conn)
			if _, err := fmt.Fprintf(conn, "POST /?mode=%s HTTP/1.1\r\nHost: test\r\n%s\r\n", tc.mode, tc.framing); err != nil {
				t.Fatal(err)
			}
			if tc.expectContinue {
				response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodPost})
				if err != nil || response.StatusCode != http.StatusContinue {
					t.Fatalf("continue response=%v error=%v", response, err)
				}
			}
			if _, err := io.WriteString(conn, tc.body); err != nil {
				t.Fatal(err)
			}
			response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodPost})
			if err != nil {
				t.Fatal(err)
			}
			body, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			wantClose := tc.mode != "complete"
			if readErr != nil || response.StatusCode != http.StatusAccepted || response.Close != wantClose || string(body) != "paced-response" {
				t.Fatalf("status=%d close=%t body=%q error=%v", response.StatusCode, response.Close, body, readErr)
			}
			if got := <-readBodies; got != tc.want {
				t.Fatalf("read request body %q, want %q", got, tc.want)
			}
			if !wantClose {
				if _, err := io.WriteString(conn, "GET /?mode=unread HTTP/1.1\r\nHost: test\r\nConnection: close\r\n\r\n"); err != nil {
					t.Fatal(err)
				}
				reused, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
				if err != nil {
					t.Fatalf("reuse after consumed body: %v", err)
				}
				data, err := io.ReadAll(reused.Body)
				_ = reused.Body.Close()
				if err != nil || reused.StatusCode != http.StatusAccepted || string(data) != "paced-response" {
					t.Fatalf("reused response=%v body=%q error=%v", reused.StatusCode, data, err)
				}
				<-readBodies
			}
		})
	}
	if snapshot := budget.Snapshot(); snapshot.Outstanding != 0 || snapshot.Waiters != 0 {
		t.Fatalf("leaked pacing state: %+v", snapshot)
	}
}

func TestDownloadPacingHTTP1PostPreCommitFailureClosesConnection(t *testing.T) {
	budget := pacingBudget(t, 65536, 4)
	defer budget.Close()
	mw, err := DownloadPacing(budget, DownloadPacingOptions{
		WaitTimeout: time.Second, WriteTimeout: time.Second,
		OnSelection:    ignorePacingSelection,
		RouteEligible:  func(*http.Request) bool { return true },
		RouteSupported: func(*http.Request) bool { return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		budget.Close()
		if _, err := w.Write([]byte("unsent")); !errors.Is(err, downloadbudget.ErrClosed) {
			t.Errorf("write error = %v, want closed budget", err)
		}
	})))
	server.Config.ConnContext = reqdeadline.ConnContext
	server.Start()
	defer server.Close()

	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 8\r\n\r\npart"); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil || response.StatusCode != http.StatusServiceUnavailable || !response.Close || len(body) != 0 {
		t.Fatalf("status=%d close=%t body=%q error=%v", response.StatusCode, response.Close, body, readErr)
	}
}

func TestDownloadPacingHTTP1DuplexBreaksBlockedResponseWrite(t *testing.T) {
	budget, err := downloadbudget.New(downloadbudget.Policy{
		Rate: downloadbudget.MaxRate, Burst: downloadbudget.MaxBurst,
	}, 4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	mw, err := DownloadPacing(budget, DownloadPacingOptions{
		WaitTimeout: time.Second, WriteTimeout: 200 * time.Millisecond,
		OnSelection:    ignorePacingSelection,
		RouteEligible:  func(*http.Request) bool { return true },
		RouteSupported: func(*http.Request) bool { return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(32<<20))
		w.WriteHeader(http.StatusAccepted)
		_, err := io.Copy(w, bytes.NewReader(bytes.Repeat([]byte("d"), 32<<20)))
		result <- err
	}))
	server := httptest.NewUnstartedServer(handler)
	server.Config.ConnContext = reqdeadline.ConnContext
	server.Start()
	defer server.Close()
	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	sent := make(chan error, 1)
	go func() {
		if _, err := fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: %d\r\n\r\n", 32<<20); err != nil {
			sent <- err
			return
		}
		chunk := bytes.Repeat([]byte("u"), 64<<10)
		for i := 0; i < 512; i++ {
			if _, err := conn.Write(chunk); err != nil {
				sent <- err
				return
			}
		}
		sent <- nil
	}()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("blocked response write unexpectedly succeeded")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("bidirectional HTTP/1 traffic did not terminate on the write deadline")
	}
	_ = conn.Close()
	<-sent
}

func TestDownloadPacingLogsCommittedFailureOnAbort(t *testing.T) {
	for _, proxyAbort := range []bool{false, true} {
		t.Run(fmt.Sprintf("downstream-aborts=%t", proxyAbort), func(t *testing.T) {
			budget := pacingBudget(t, 65536, 4)
			defer budget.Close()
			mw, err := DownloadPacing(budget, DownloadPacingOptions{
				WaitTimeout: time.Second, WriteTimeout: time.Second, OnSelection: ignorePacingSelection,
			})
			if err != nil {
				t.Fatal(err)
			}
			sink := &captureSink{}
			next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusAccepted)
				_, _ = w.Write([]byte("response"))
				if proxyAbort {
					panic(http.ErrAbortHandler)
				}
			})
			w := &pacingTestWriter{header: make(http.Header), write: func([]byte) (int, error) {
				return 0, io.ErrClosedPipe
			}}
			handler := RequestID()(AccessLog(sink)(mw(next)))
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", nil))
			}()
			if recovered != http.ErrAbortHandler || len(sink.records) != 1 ||
				sink.records[0].Status != http.StatusAccepted || sink.records[0].PacingReason != "download_stream_failure" {
				t.Fatalf("panic=%v records=%+v", recovered, sink.records)
			}
		})
	}
}

func TestDownloadPacingAttributesFailuresAndCommitment(t *testing.T) {
	for _, tt := range []struct {
		name      string
		committed bool
		exhaust   bool
		cancel    bool
		writeErr  error
		reason    string
		phase     string
		status    int
	}{
		{"admitted-wait-before-commit", false, true, false, nil, "wait_timeout", "pre_commit", http.StatusServiceUnavailable},
		{"admitted-wait-after-commit", true, true, false, nil, "wait_timeout", "committed", http.StatusAccepted},
		{"client-canceled", true, false, true, nil, "canceled", "committed", http.StatusAccepted},
		{"write-timeout", true, false, false, context.DeadlineExceeded, "write_timeout", "committed", http.StatusAccepted},
		{"socket-write-timeout", true, false, false, os.ErrDeadlineExceeded, "write_timeout", "committed", http.StatusAccepted},
		{"write-failure", true, false, false, io.ErrClosedPipe, "stream_failure", "committed", http.StatusAccepted},
	} {
		t.Run(tt.name, func(t *testing.T) {
			budget := pacingBudget(t, 1, 4)
			defer budget.Close()
			if tt.exhaust {
				grant, err := budget.Acquire(context.Background(), 1)
				if err != nil {
					t.Fatal(err)
				}
				if err := grant.Settle(1); err != nil {
					t.Fatal(err)
				}
			}
			var reason, phase string
			mw, err := DownloadPacing(budget, DownloadPacingOptions{
				WaitTimeout: 20 * time.Millisecond, WriteTimeout: time.Second, OnSelection: ignorePacingSelection,
				OnFailure: func(r, p string) { reason, phase = r, p },
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tt.committed {
					w.WriteHeader(http.StatusAccepted)
				}
				if tt.cancel {
					cancel()
				}
				_, _ = w.Write([]byte("x"))
			})
			sink := &captureSink{}
			w := &pacingTestWriter{header: make(http.Header)}
			if tt.writeErr != nil {
				w.write = func([]byte) (int, error) { return 0, tt.writeErr }
			}
			handler := RequestID()(AccessLog(sink)(mw(next)))
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx))
			}()
			if tt.committed && recovered != http.ErrAbortHandler || !tt.committed && recovered != nil {
				t.Fatalf("panic = %v", recovered)
			}
			if len(sink.records) != 1 || sink.records[0].Status != tt.status ||
				sink.records[0].PacingReason != "download_"+tt.reason || reason != tt.reason || phase != tt.phase {
				t.Fatalf("records=%+v reason=%q phase=%q", sink.records, reason, phase)
			}
		})
	}
}

func TestDownloadPacingRejectsHTTP1PostBodiesWithoutDraining(t *testing.T) {
	budget := pacingBudget(t, 65536, 4)
	defer budget.Close()
	mw, err := DownloadPacing(budget, DownloadPacingOptions{
		WaitTimeout: time.Second, WriteTimeout: time.Second,
		OnSelection:    ignorePacingSelection,
		RouteEligible:  func(*http.Request) bool { return true },
		RouteSupported: func(*http.Request) bool { return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	var dispatched atomic.Bool
	server := httptest.NewServer(mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		dispatched.Store(true)
	})))
	defer server.Close()
	for _, tc := range []struct {
		name, framing, body string
	}{
		{"fixed-unread", "Content-Length: 8\r\n", ""},
		{"fixed-partial", "Content-Length: 8\r\n", "part"},
		{"fixed-complete", "Content-Length: 8\r\n", "complete"},
		{"chunked-partial", "Transfer-Encoding: chunked\r\n", "4\r\npart\r\n"},
		{"chunked-complete", "Transfer-Encoding: chunked\r\n", "4\r\npart\r\n0\r\n\r\n"},
		{"expect-continue", "Content-Length: 8\r\nExpect: 100-continue\r\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: example.test\r\n%s\r\n%s", tc.framing, tc.body); err != nil {
				t.Fatal(err)
			}
			response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
			if err != nil {
				t.Fatal(err)
			}
			_, err = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if err != nil || response.StatusCode != http.StatusServiceUnavailable || !response.Close {
				t.Fatalf("refusal: status=%d close=%t error=%v", response.StatusCode, response.Close, err)
			}
		})
	}
	if dispatched.Load() {
		t.Fatal("unsupported request reached the handler")
	}
}

func TestDownloadPacingUninterruptiblePostRefusalAborts(t *testing.T) {
	budget := pacingBudget(t, 65536, 1)
	defer budget.Close()
	var refusalErr error
	mw, err := DownloadPacing(budget, DownloadPacingOptions{
		WaitTimeout: time.Second, WriteTimeout: time.Second,
		OnSelection:    ignorePacingSelection,
		RouteEligible:  func(*http.Request) bool { return true },
		RouteSupported: func(*http.Request) bool { return true },
		OnRefusalError: func(err error) { refusalErr = err },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if got := recover(); got != http.ErrAbortHandler || !errors.Is(refusalErr, reqdeadline.ErrUnsupported) {
			t.Fatalf("panic=%v refusal error=%v", got, refusalErr)
		}
	}()
	mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("unsupported request reached the handler")
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader("body")))
}

type pacingCapabilityBase struct{ raw *pacingTestWriter }

func (w *pacingCapabilityBase) Header() http.Header                { return w.raw.Header() }
func (w *pacingCapabilityBase) WriteHeader(status int)             { w.raw.WriteHeader(status) }
func (w *pacingCapabilityBase) Write(p []byte) (int, error)        { return w.raw.Write(p) }
func (w *pacingCapabilityBase) SetWriteDeadline(d time.Time) error { return w.raw.SetWriteDeadline(d) }

type pacingCapabilityFlush struct{ raw *pacingTestWriter }

func (w pacingCapabilityFlush) Flush()            { w.raw.Flush() }
func (w pacingCapabilityFlush) FlushError() error { return w.raw.FlushError() }

type pacingCapabilityHijack struct{ conn net.Conn }

func (w pacingCapabilityHijack) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.conn, bufio.NewReadWriter(bufio.NewReader(w.conn), bufio.NewWriter(w.conn)), nil
}

type pacingCapabilityPush struct {
	target  string
	options *http.PushOptions
	err     error
}

func (w *pacingCapabilityPush) Push(target string, options *http.PushOptions) error {
	w.target, w.options = target, options
	return w.err
}

type pacingCapabilityReadFrom struct{}

func (pacingCapabilityReadFrom) ReadFrom(io.Reader) (int64, error) {
	panic("underlying ReaderFrom bypassed pacing")
}

type pacingCapabilityFailFlush struct {
	raw *pacingTestWriter
	err error
}

func (w pacingCapabilityFailFlush) Flush() { _ = w.FlushError() }
func (w pacingCapabilityFailFlush) FlushError() error {
	w.raw.ensureFinal()
	w.raw.flushed++
	return w.err
}

func pacingCapabilities(mask int, base *pacingCapabilityBase, flush pacingCapabilityFlush,
	hijack pacingCapabilityHijack, push *pacingCapabilityPush, read pacingCapabilityReadFrom) http.ResponseWriter {
	switch mask {
	case 0:
		return base
	case 1:
		return struct {
			*pacingCapabilityBase
			pacingCapabilityHijack
		}{base, hijack}
	case 2:
		return struct {
			*pacingCapabilityBase
			*pacingCapabilityPush
		}{base, push}
	case 3:
		return struct {
			*pacingCapabilityBase
			pacingCapabilityHijack
			*pacingCapabilityPush
		}{base, hijack, push}
	case 4:
		return struct {
			*pacingCapabilityBase
			pacingCapabilityReadFrom
		}{base, read}
	case 5:
		return struct {
			*pacingCapabilityBase
			pacingCapabilityHijack
			pacingCapabilityReadFrom
		}{base, hijack, read}
	case 6:
		return struct {
			*pacingCapabilityBase
			*pacingCapabilityPush
			pacingCapabilityReadFrom
		}{base, push, read}
	case 7:
		return struct {
			*pacingCapabilityBase
			pacingCapabilityHijack
			*pacingCapabilityPush
			pacingCapabilityReadFrom
		}{base, hijack, push, read}
	case 8:
		return struct {
			*pacingCapabilityBase
			pacingCapabilityFlush
		}{base, flush}
	case 9:
		return struct {
			*pacingCapabilityBase
			pacingCapabilityFlush
			pacingCapabilityHijack
		}{base, flush, hijack}
	case 10:
		return struct {
			*pacingCapabilityBase
			pacingCapabilityFlush
			*pacingCapabilityPush
		}{base, flush, push}
	case 11:
		return struct {
			*pacingCapabilityBase
			pacingCapabilityFlush
			pacingCapabilityHijack
			*pacingCapabilityPush
		}{base, flush, hijack, push}
	case 12:
		return struct {
			*pacingCapabilityBase
			pacingCapabilityFlush
			pacingCapabilityReadFrom
		}{base, flush, read}
	case 13:
		return struct {
			*pacingCapabilityBase
			pacingCapabilityFlush
			pacingCapabilityHijack
			pacingCapabilityReadFrom
		}{base, flush, hijack, read}
	case 14:
		return struct {
			*pacingCapabilityBase
			pacingCapabilityFlush
			*pacingCapabilityPush
			pacingCapabilityReadFrom
		}{base, flush, push, read}
	case 15:
		return struct {
			*pacingCapabilityBase
			pacingCapabilityFlush
			pacingCapabilityHijack
			*pacingCapabilityPush
			pacingCapabilityReadFrom
		}{base, flush, hijack, push, read}
	default:
		panic("invalid capability mask")
	}
}

func TestDownloadPacingOptionalCapabilities(t *testing.T) {
	for mask := 0; mask < 16; mask++ {
		t.Run(fmt.Sprintf("mask-%02d", mask), func(t *testing.T) {
			raw := pacingWriter()
			b := pacingBudget(t, 64, 0)
			start := time.Now()
			conn, peer := net.Pipe()
			defer conn.Close()
			defer peer.Close()
			pushErr := errors.New("push rejected")
			push := &pacingCapabilityPush{err: pushErr}
			under := pacingCapabilities(mask, &pacingCapabilityBase{raw}, pacingCapabilityFlush{raw},
				pacingCapabilityHijack{conn}, push, pacingCapabilityReadFrom{})
			options := &http.PushOptions{Method: "GET", Header: http.Header{"X-Test": {"value"}}}
			handler := pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				h, hasH := w.(http.Hijacker)
				p, hasP := w.(http.Pusher)
				rf, hasR := w.(io.ReaderFrom)
				f, hasF := w.(http.Flusher)
				if hasH != (mask&1 != 0) || hasP != (mask&2 != 0) ||
					hasR != (mask&4 != 0) || hasF != (mask&8 != 0) {
					t.Fatalf("capabilities hijack=%t push=%t readfrom=%t flush=%t", hasH, hasP, hasR, hasF)
				}
				if hasP {
					if err := p.Push("/asset", options); !errors.Is(err, pushErr) {
						t.Errorf("push error: %v", err)
					}
				}
				if hasR {
					if n, err := rf.ReadFrom(strings.NewReader("payload")); n != 7 || err != nil {
						t.Errorf("ReadFrom = %d, %v", n, err)
					}
				} else if n, err := w.Write([]byte("payload")); n != 7 || err != nil {
					t.Errorf("Write = %d, %v", n, err)
				}
				controller := http.NewResponseController(w)
				if hasF {
					f.Flush()
					if err := controller.Flush(); err != nil {
						t.Errorf("controller Flush: %v", err)
					}
				} else if err := controller.Flush(); !errors.Is(err, http.ErrNotSupported) {
					t.Errorf("unsupported Flush: %v", err)
				}
				if hasH {
					got, rw, err := h.Hijack()
					if err != nil || got != conn || rw == nil {
						t.Errorf("Hijack = %v, %v, %v", got, rw, err)
					}
					if _, err := w.Write([]byte("late")); !errors.Is(err, http.ErrHijacked) {
						t.Errorf("post-hijack Write: %v", err)
					}
					if err := controller.Flush(); !errors.Is(err, http.ErrHijacked) {
						t.Errorf("post-hijack Flush: %v", err)
					}
				}
			}))
			handler.ServeHTTP(under, httptest.NewRequest("GET", "/", nil))
			allowance := int64(time.Since(start)/time.Second) + 1
			if raw.body.String() != "payload" || b.Snapshot().AvailableBytes > 57+allowance {
				t.Fatalf("body %q, budget %+v", raw.body.String(), b.Snapshot())
			}
			if mask&2 != 0 && (push.target != "/asset" || push.options != options) {
				t.Fatalf("push target %q, options %v", push.target, push.options)
			}
			if mask&8 != 0 && raw.flushed != 2 {
				t.Fatalf("flush count %d", raw.flushed)
			}
		})
	}
}

func TestDownloadPacingOptionalFlushErrorForwarding(t *testing.T) {
	raw := pacingWriter()
	sentinel := errors.New("flush failed")
	under := struct {
		*pacingCapabilityBase
		pacingCapabilityFailFlush
		*pacingCapabilityPush
	}{&pacingCapabilityBase{raw}, pacingCapabilityFailFlush{raw, sentinel}, &pacingCapabilityPush{}}
	handler := pacingHandler(t, pacingBudget(t, 64, 0), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := http.NewResponseController(w).Flush(); !errors.Is(err, sentinel) {
			t.Errorf("controller Flush: %v", err)
		}
		if err := w.(interface{ FlushError() error }).FlushError(); !errors.Is(err, sentinel) {
			t.Errorf("FlushError: %v", err)
		}
	}))
	mustAbort(t, func() { handler.ServeHTTP(under, httptest.NewRequest("GET", "/", nil)) })
	if raw.flushed != 1 {
		t.Fatalf("underlying flush count = %d, want 1", raw.flushed)
	}
}

func TestDownloadPacingHTTP3ContractValidation(t *testing.T) {
	b := pacingBudget(t, 4096, 1)
	eligible := func(*http.Request) bool { return true }
	for _, tc := range []struct {
		name     string
		eligible func(*http.Request) bool
		contract *DownloadPacingHTTP3Contract
		valid    bool
	}{
		{"disabled", nil, nil, true},
		{"missing-contract", eligible, nil, false},
		{"missing-selector", nil, &DownloadPacingHTTP3Contract{ConfiguredBurst: 4096}, false},
		{"too-small", eligible, &DownloadPacingHTTP3Contract{ConfiguredBurst: 4095}, false},
		{"valid", eligible, &DownloadPacingHTTP3Contract{ConfiguredBurst: 4096}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
				WriteTimeout: time.Second, OnSelection: ignorePacingSelection,
				HTTP3Eligible: tc.eligible, HTTP3Contract: tc.contract,
			})
			if (err == nil) != tc.valid {
				t.Fatalf("construction error: %v", err)
			}
		})
	}
}

func TestDownloadPacingHTTP3ShortWriteRefund(t *testing.T) {
	b := pacingBudget(t, 4096, 1)
	raw := pacingWriter()
	raw.write = func([]byte) (int, error) { return 3, nil }
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: time.Second, OnSelection: ignorePacingSelection,
		HTTP3Eligible: func(*http.Request) bool { return true },
		HTTP3Contract: &DownloadPacingHTTP3Contract{ConfiguredBurst: 4096},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Proto, req.ProtoMajor, req.ProtoMinor = "HTTP/3.0", 3, 0
	req.Body, req.ContentLength = io.NopCloser(strings.NewReader("")), -1
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n, err := w.Write(make([]byte, 4096))
		if n != 3 || !errors.Is(err, io.ErrShortWrite) {
			t.Errorf("short write: %d, %v", n, err)
		}
	}))
	mustAbort(t, func() { h.ServeHTTP(NewRecorder(raw).Writer(), req) })
	if snapshot := b.Snapshot(); snapshot.Outstanding != 0 || snapshot.AvailableBytes != 4093 {
		t.Fatalf("short write settlement: %+v", snapshot)
	}
}

func TestDownloadPacingHTTP3LargeWriteDoesNotBlockShortQueue(t *testing.T) {
	b := pacingBudget(t, 16384, 2)
	held, err := b.Acquire(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: 2 * time.Second, OnSelection: ignorePacingSelection,
		HTTP3Eligible: func(*http.Request) bool { return true },
		HTTP3Contract: &DownloadPacingHTTP3Contract{ConfiguredBurst: 16384},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	writes := make(chan string, 4)
	done := make(chan error, 2)
	start := func(name string, size int) {
		raw := pacingWriter()
		raw.write = func(p []byte) (int, error) {
			writes <- name
			return len(p), nil
		}
		req := httptest.NewRequest("GET", "/", nil).WithContext(ctx)
		req.Proto, req.ProtoMajor, req.ProtoMinor = "HTTP/3.0", 3, 0
		req.Body, req.ContentLength = io.NopCloser(strings.NewReader("")), -1
		go func() {
			var writeErr error
			mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, writeErr = w.Write(make([]byte, size))
			})).ServeHTTP(NewRecorder(raw).Writer(), req)
			done <- writeErr
		}()
	}
	waitForWaiters := func(want int) {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for b.Snapshot().Waiters != want && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if got := b.Snapshot().Waiters; got != want {
			t.Fatalf("waiters %d, want %d", got, want)
		}
	}
	start("large", 8192)
	waitForWaiters(1)
	start("short", 512)
	waitForWaiters(2)
	if err := held.Settle(0); err != nil {
		t.Fatal(err)
	}
	select {
	case first := <-writes:
		if first != "short" {
			t.Errorf("first underlying write = %q, want short", first)
		}
	case <-time.After(time.Second):
		t.Fatal("neither write progressed")
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestDownloadPacingHTTP2BurstProtection(t *testing.T) {
	for _, burst := range []int64{downloadbudget.MaxChunk - 1, downloadbudget.MaxChunk} {
		t.Run(fmt.Sprint(burst), func(t *testing.T) {
			b := pacingBudget(t, burst, 1)
			raw := pacingWriter()
			var selection DownloadPacingSelection
			mw, err := DownloadPacing(b, DownloadPacingOptions{
				WaitTimeout: time.Second, WriteTimeout: time.Second,
				OnSelection: func(s DownloadPacingSelection) { selection = s },
			})
			if err != nil {
				t.Fatal(err)
			}
			called := false
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			request.Proto, request.ProtoMajor, request.ProtoMinor = "HTTP/2.0", 2, 0
			mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				called = true
				if err := b.Reconfigure(downloadbudget.Policy{Rate: 1, Burst: burst - 1}); !errors.Is(err, downloadbudget.ErrInvalid) {
					t.Errorf("unsafe reduction error = %v", err)
				}
				if n, err := w.Write(make([]byte, downloadbudget.MaxChunk)); err != nil || n != int(downloadbudget.MaxChunk) {
					t.Errorf("atomic write = %d, %v", n, err)
				}
			})).ServeHTTP(NewRecorder(raw).Writer(), request)
			if burst < downloadbudget.MaxChunk {
				if called || selection != DownloadPacingRejectedUnavailableBudget || len(raw.statuses) != 1 || raw.statuses[0] != http.StatusServiceUnavailable {
					t.Fatalf("called %t, selection %v, statuses %v", called, selection, raw.statuses)
				}
			} else if !called || selection != DownloadPacingSelected || raw.body.Len() != int(downloadbudget.MaxChunk) {
				t.Fatalf("called %t, selection %v, body %d", called, selection, raw.body.Len())
			}
			if err := b.Reconfigure(downloadbudget.Policy{Rate: 1, Burst: burst - 1}); err != nil {
				t.Fatalf("reduction after response: %v", err)
			}
		})
	}
}

func TestDownloadPacingHTTP3BurstReductionIsRejected(t *testing.T) {
	b := pacingBudget(t, 4096, 1)
	raw := pacingWriter()
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: time.Second, OnSelection: ignorePacingSelection,
		HTTP3Eligible: func(*http.Request) bool { return true },
		HTTP3Contract: &DownloadPacingHTTP3Contract{ConfiguredBurst: 4096},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Proto, req.ProtoMajor, req.ProtoMinor = "HTTP/3.0", 3, 0
	req.Body, req.ContentLength = io.NopCloser(strings.NewReader("")), -1
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		if err := b.Reconfigure(downloadbudget.Policy{Rate: 1, Burst: 1}); !errors.Is(err, downloadbudget.ErrInvalid) {
			t.Fatalf("burst reduction error = %v", err)
		}
		if _, err := w.Write([]byte("more")); err != nil {
			t.Errorf("write after burst reduction: %v", err)
		}
	}))
	h.ServeHTTP(NewRecorder(raw).Writer(), req)
	if raw.body.String() != "xmore" {
		t.Fatalf("unexpected body after burst reduction: %q", raw.body.String())
	}
}

func TestDownloadPacingBurstLeaseReleasedOnPanic(t *testing.T) {
	b := pacingBudget(t, downloadbudget.MaxChunk, 1)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Proto, req.ProtoMajor, req.ProtoMinor = "HTTP/2.0", 2, 0
	func() {
		defer func() {
			if got := recover(); got != "handler panic" {
				t.Fatalf("panic = %v", got)
			}
		}()
		pacingHandler(t, b, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("handler panic")
		})).ServeHTTP(NewRecorder(pacingWriter()).Writer(), req)
	}()
	if err := b.Reconfigure(downloadbudget.Policy{Rate: 1, Burst: 1}); err != nil {
		t.Fatalf("reduction after panic: %v", err)
	}
}

func TestDownloadPacingHTTP3RejectsSwitchingProtocols(t *testing.T) {
	b := pacingBudget(t, 4096, 1)
	raw := pacingWriter()
	raw.Header().Set("X-Request-ID", "outer-id")
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: time.Second, OnSelection: ignorePacingSelection,
		HTTP3Eligible: func(*http.Request) bool { return true },
		HTTP3Contract: &DownloadPacingHTTP3Contract{ConfiguredBurst: 4096},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Proto, req.ProtoMajor, req.ProtoMinor = "HTTP/3.0", 3, 0
	req.Body, req.ContentLength = io.NopCloser(strings.NewReader("")), -1
	mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(http.StatusSwitchingProtocols)
		if _, err := w.Write([]byte("unbudgeted")); !errors.Is(err, http.ErrNotSupported) {
			t.Errorf("write after 101: %v", err)
		}
	})).ServeHTTP(NewRecorder(raw).Writer(), req)
	if len(raw.statuses) != 1 || raw.statuses[0] != http.StatusServiceUnavailable || raw.body.Len() != 0 ||
		raw.headers[0].Get("X-Request-ID") != "outer-id" || raw.headers[0].Get("Content-Encoding") != "" {
		t.Fatalf("contract violation response: %v %q", raw.statuses, raw.body.String())
	}
}

func pacingWriter() *pacingTestWriter { return &pacingTestWriter{header: make(http.Header)} }

func mustAbort(t *testing.T, f func()) {
	t.Helper()
	defer func() {
		if got := recover(); got != http.ErrAbortHandler {
			t.Fatalf("panic = %v, want ErrAbortHandler", got)
		}
	}()
	f()
}

func TestDownloadPacingCancellationAndSaturation(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(map[bool]string{false: "saturated", true: "cancelled"}[cancelled], func(t *testing.T) {
			b := pacingBudget(t, 8, 0)
			grant, err := b.Acquire(context.Background(), 8)
			if err != nil {
				t.Fatal(err)
			}
			defer grant.Settle(0)
			w := pacingWriter()
			w.Header().Set("X-Request-ID", "outer-id")
			w.Header().Set("Connection", "close")
			ctx, cancel := context.WithCancel(context.Background())
			if cancelled {
				cancel()
			}
			defer cancel()
			h := pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", "7")
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("ETag", `"stale"`)
				w.Header().Set("Trailer", "X-Digest")
				w.Header().Set("X-Request-ID", "handler-id")
				_, err := w.Write([]byte("payload"))
				want := error(downloadbudget.ErrQueueFull)
				if cancelled {
					want = context.Canceled
				}
				if !errors.Is(err, want) {
					t.Errorf("write error = %v, want %v", err, want)
				}
			}))
			h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil).WithContext(ctx))
			if len(w.statuses) != 1 || w.statuses[0] != 503 || w.headers[0].Get("Content-Length") != "" || w.body.Len() != 0 {
				t.Fatalf("failure response: statuses %v headers %v body %q", w.statuses, w.headers, w.body.String())
			}
			if h := w.headers[0]; h.Get("X-Request-ID") != "outer-id" || h.Get("Connection") != "close" || h.Get("Content-Encoding") != "" || h.Get("ETag") != "" || h.Get("Trailer") != "" {
				t.Fatalf("failure headers: %v", h)
			}
		})
	}
}

func TestDownloadPacingPreservesExpiredServerDeadline(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	connection := respwriter.WithSendTimeoutConnection(server)
	if err := connection.SetWriteDeadline(time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	b := pacingBudget(t, 8, 1)
	w := pacingWriter()
	w.Header().Set("X-Request-ID", "outer-id")
	mw, err := DownloadPacing(b, DownloadPacingOptions{
		WaitTimeout: time.Second, WriteTimeout: time.Second, PreserveServerDeadline: true, OnSelection: ignorePacingSelection,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req = req.WithContext(respwriter.SendTimeoutContext(req.Context(), connection))
	mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w = respwriter.WithRequestSendTimeout(w, r, time.Second, time.Now().Add(time.Hour))
		_, err := w.Write([]byte("payload"))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("write error = %v", err)
		}
	})).ServeHTTP(w, req)
	if len(w.statuses) != 1 || w.statuses[0] != http.StatusServiceUnavailable ||
		w.headers[0].Get("X-Request-ID") != "outer-id" || w.headers[0].Get("Content-Encoding") != "" {
		t.Fatalf("refusal: statuses %v headers %v", w.statuses, w.headers)
	}
}

func TestDownloadPacingWaitPreservesCancellationCause(t *testing.T) {
	b := pacingBudget(t, 8, 1)
	held, err := b.Acquire(context.Background(), 8)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Settle(0)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	cause := errors.New("request revoked")
	result := make(chan error, 1)
	writer := pacingWriter()
	handler := pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := w.Write([]byte("payload"))
		result <- err
	}))
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler.ServeHTTP(writer, httptest.NewRequest("GET", "/", nil).WithContext(ctx))
	}()
	deadline := time.After(time.Second)
	for b.Snapshot().Waiters != 1 {
		select {
		case <-deadline:
			t.Fatal("grant acquisition did not enter the queue")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	cancel(cause)
	err = <-result
	<-done
	if !errors.Is(err, context.Canceled) || !errors.Is(err, cause) || errors.Is(err, ErrDownloadPacingWaitTimeout) {
		t.Fatalf("write error = %v, want request cancellation and its cause", err)
	}
	if snapshot := b.Snapshot(); snapshot.Waiters != 0 || snapshot.Outstanding != 1 || snapshot.ReservedBytes != 8 {
		t.Fatalf("cancellation changed grant ownership: %+v", snapshot)
	}
	if len(writer.statuses) != 1 || writer.statuses[0] != http.StatusServiceUnavailable || writer.body.Len() != 0 {
		t.Fatalf("cancelled response: statuses %v body %q", writer.statuses, writer.body.String())
	}
}

func TestDownloadPacingExplicitStatusCommitsBeforeSaturation(t *testing.T) {
	b := pacingBudget(t, 1, 0)
	b.Close()
	w := pacingWriter()
	h := pacingHandler(t, b, http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("X-Phase", "before")
		rw.WriteHeader(http.StatusCreated)
		if len(w.statuses) != 1 || w.statuses[0] != http.StatusCreated {
			t.Errorf("status not forwarded immediately: %v", w.statuses)
		}
		rw.Header().Set("X-Phase", "after")
		rw.WriteHeader(http.StatusAccepted)
		if _, err := rw.Write([]byte("payload")); !errors.Is(err, downloadbudget.ErrClosed) {
			t.Errorf("write error: %v", err)
		}
	}))
	mustAbort(t, func() { h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil)) })
	if len(w.statuses) != 1 || w.statuses[0] != http.StatusCreated || w.headers[0].Get("X-Phase") != "before" {
		t.Fatalf("committed response %v, headers %v", w.statuses, w.headers)
	}
}

func TestDownloadPacingSharesHeaderMap(t *testing.T) {
	raw := pacingWriter()
	h := pacingHandler(t, pacingBudget(t, 10, 0), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-From-Handler", "visible")
		if raw.Header().Get("X-From-Handler") != "visible" {
			t.Error("handler header is not visible downstream")
		}
		raw.Header().Set("X-From-Downstream", "visible")
		if w.Header().Get("X-From-Downstream") != "visible" {
			t.Error("downstream header is not visible to handler")
		}
		w.WriteHeader(http.StatusAccepted)
		w.Header().Set(http.TrailerPrefix+"X-Late", "trailer")
		if raw.Header().Get(http.TrailerPrefix+"X-Late") != "trailer" {
			t.Error("late trailer is not visible downstream")
		}
	}))
	h.ServeHTTP(raw, httptest.NewRequest("GET", "/", nil))
}

func TestDownloadPacingShortWriteRefundAndAbort(t *testing.T) {
	b := pacingBudget(t, 10, 0)
	w := pacingWriter()
	w.write = func(p []byte) (int, error) { return 3, nil }
	h := pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n, err := w.Write([]byte("abcdefghij"))
		if n != 3 || !errors.Is(err, io.ErrShortWrite) {
			t.Errorf("write = %d, %v", n, err)
		}
	}))
	mustAbort(t, func() { h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil)) })
	s := b.Snapshot()
	if s.Outstanding != 0 || s.ReservedBytes != 0 || s.AvailableBytes != 7 {
		t.Fatalf("grant not settled: %+v", s)
	}
}

func TestDownloadPacingSaturationAfterChunkAborts(t *testing.T) {
	b := pacingBudget(t, 1, 0)
	w := pacingWriter()
	h := pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n, err := w.Write([]byte("ab"))
		if n != 1 || !errors.Is(err, downloadbudget.ErrQueueFull) {
			t.Errorf("write = %d, %v", n, err)
		}
	}))
	mustAbort(t, func() { h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil)) })
	if w.body.String() != "a" || b.Snapshot().Outstanding != 0 {
		t.Fatalf("body %q snapshot %+v", w.body.String(), b.Snapshot())
	}
}

func TestDownloadPacingCaughtWritePanicStillAborts(t *testing.T) {
	b := pacingBudget(t, 10, 0)
	w := pacingWriter()
	w.write = func([]byte) (int, error) { panic("unknown write progress") }
	h := pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		func() {
			defer func() { _ = recover() }()
			_, _ = w.Write([]byte("abcd"))
		}()
	}))
	mustAbort(t, func() { h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil)) })
	if s := b.Snapshot(); s.Outstanding != 0 || s.AvailableBytes != 6 {
		t.Fatalf("panic reservation: %+v", s)
	}
}

func TestDownloadPacingStatusFlushAndCompletion(t *testing.T) {
	b := pacingBudget(t, 64, 0)
	w := pacingWriter()
	h := pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Phase", "interim")
		w.WriteHeader(103)
		w.Header().Set("X-Phase", "final")
		w.WriteHeader(202)
		w.Header().Set("X-Phase", "too-late")
		w.(http.Flusher).Flush()
		if _, err := w.Write([]byte("ok")); err != nil {
			t.Error(err)
		}
	}))
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if len(w.statuses) != 2 || w.statuses[0] != 103 || w.statuses[1] != 202 ||
		w.headers[1].Get("X-Phase") != "final" || w.flushed != 1 || w.body.String() != "ok" {
		t.Fatalf("response: %v %v flush %d body %q", w.statuses, w.headers, w.flushed, w.body.String())
	}
	empty := pacingWriter()
	pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(204)
	})).ServeHTTP(empty, httptest.NewRequest("GET", "/", nil))
	if len(empty.statuses) != 1 || empty.statuses[0] != 204 {
		t.Fatalf("empty response: %v", empty.statuses)
	}
}

func TestDownloadPacingNoBodyAndHeadDoNotAcquire(t *testing.T) {
	for _, tc := range []struct {
		method string
		status int
	}{{"HEAD", 200}, {"GET", 204}, {"GET", 304}} {
		b := pacingBudget(t, 1, 0)
		b.Close()
		w := pacingWriter()
		pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte("ignored"))
		})).ServeHTTP(w, httptest.NewRequest(tc.method, "/", nil))
		if len(w.statuses) != 1 || w.statuses[0] != tc.status {
			t.Fatalf("%s %d: %v", tc.method, tc.status, w.statuses)
		}
	}
}

func TestDownloadPacingNoBodyPreservesWriteErrorAfterCancellation(t *testing.T) {
	for _, status := range []int{http.StatusNoContent, http.StatusNotModified} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			b := pacingBudget(t, 1, 0)
			b.Close()
			raw := pacingWriter()
			raw.write = func([]byte) (int, error) { return 0, http.ErrBodyNotAllowed }
			var deadlines int
			raw.deadline = func(time.Time) error { deadlines++; return nil }
			ctx, cancel := context.WithCancel(context.Background())
			pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				cancel()
				if _, err := w.Write([]byte("ignored")); err != http.ErrBodyNotAllowed {
					t.Errorf("write error = %v; want ErrBodyNotAllowed", err)
				}
			})).ServeHTTP(raw, httptest.NewRequest("GET", "/", nil).WithContext(ctx))
			if deadlines != 0 || b.Snapshot().Outstanding != 0 {
				t.Fatalf("deadlines %d, snapshot %+v", deadlines, b.Snapshot())
			}
		})
	}
}

func TestDownloadPacingReaderFromAndDeadlines(t *testing.T) {
	b := pacingBudget(t, 128, 0)
	w := pacingWriter()
	var deadlines []time.Time
	w.deadline = func(d time.Time) error { deadlines = append(deadlines, d); return nil }
	pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := w.(io.ReaderFrom).ReadFrom(strings.NewReader("hello"))
		if err != nil {
			t.Error(err)
		}
		if _, ok := w.(http.Hijacker); !ok {
			t.Error("lost Hijacker")
		}
	})).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.body.String() != "hello" || len(deadlines) != 2 || deadlines[0].IsZero() || !deadlines[1].IsZero() {
		t.Fatalf("body %q deadlines %v", w.body.String(), deadlines)
	}
	unsupported := httptest.NewRecorder()
	pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("x"))
	})).ServeHTTP(unsupported, httptest.NewRequest("GET", "/", nil))
	if unsupported.Code != 503 {
		t.Fatalf("unsupported deadline: %d", unsupported.Code)
	}
}

func TestDownloadPacingCompressionFinalization(t *testing.T) {
	compress, err := NewCompression(CompressionOptions{Encoders: []string{"gzip"}, Types: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, fail := range []bool{false, true} {
		b := pacingBudget(t, 1024, 0)
		if fail {
			b.Close()
		}
		w := pacingWriter()
		inner := compress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("compressed response"))
		}))
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		h := pacingHandler(t, b, inner)
		if fail {
			mustAbort(t, func() { h.ServeHTTP(w, req) })
			if len(w.statuses) != 1 || w.statuses[0] != http.StatusOK {
				t.Fatalf("finalization failure: %v", w.statuses)
			}
			continue
		}
		h.ServeHTTP(w, req)
		z, err := gzip.NewReader(bytes.NewReader(w.body.Bytes()))
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(z)
		if err != nil || string(data) != "compressed response" {
			t.Fatalf("decoded %q, %v", data, err)
		}
		if b.Snapshot().AvailableBytes != 1024-int64(w.body.Len()) {
			t.Fatalf("encoded bytes not charged: %d", w.body.Len())
		}
	}
}

func TestDownloadPacingCompressionFailureAfterFlushAborts(t *testing.T) {
	b := pacingBudget(t, 1024, 0)
	compress, err := NewCompression(CompressionOptions{Encoders: []string{"gzip"}, Types: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	w := pacingWriter()
	h := compress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("hello"))
		w.(http.Flusher).Flush()
		b.Close()
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	mustAbort(t, func() { pacingHandler(t, b, h).ServeHTTP(w, req) })
	if len(w.statuses) != 1 || w.statuses[0] != 200 || w.body.Len() == 0 {
		t.Fatalf("committed response: %v, %d bytes", w.statuses, w.body.Len())
	}
}

func TestDownloadPacingCancelBlockedWrite(t *testing.T) {
	b := pacingBudget(t, 100, 1)
	w := pacingWriter()
	cancelled := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.deadline = func(d time.Time) error {
		if !d.IsZero() && time.Until(d) <= 0 {
			close(cancelled)
		}
		return nil
	}
	w.write = func([]byte) (int, error) {
		cancel()
		<-cancelled
		return 0, context.Canceled
	}
	h := pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("blocked"))
	}))
	mustAbort(t, func() { h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil).WithContext(ctx)) })
	if s := b.Snapshot(); s.Outstanding != 0 || s.ReservedBytes != 0 || s.AvailableBytes != 100 {
		t.Fatalf("unsettled write: %+v", s)
	}
}

func TestDownloadPacingCancelQueuedRequest(t *testing.T) {
	b := pacingBudget(t, 8, 1)
	grant, err := b.Acquire(context.Background(), 8)
	if err != nil {
		t.Fatal(err)
	}
	defer grant.Settle(0)
	ctx, cancel := context.WithCancel(context.Background())
	w := pacingWriter()
	done := make(chan struct{})
	go func() {
		defer close(done)
		pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("queued"))
		})).ServeHTTP(w, httptest.NewRequest("GET", "/", nil).WithContext(ctx))
	}()
	deadline := time.Now().Add(time.Second)
	for b.Snapshot().Waiters != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if b.Snapshot().Waiters != 1 {
		cancel()
		<-done
		t.Fatal("request did not queue")
	}
	cancel()
	<-done
	if b.Snapshot().Waiters != 0 || len(w.statuses) != 1 || w.statuses[0] != 503 {
		t.Fatalf("queued cancellation: %v %+v", w.statuses, b.Snapshot())
	}
}

func TestDownloadPacingBoundedChunks(t *testing.T) {
	b := pacingBudget(t, downloadbudget.MaxChunk+20, 0)
	w := pacingWriter()
	var sizes []int
	w.write = func(p []byte) (int, error) { sizes = append(sizes, len(p)); return len(p), nil }
	pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := w.Write(make([]byte, downloadbudget.MaxChunk+20))
		if err != nil {
			t.Error(err)
		}
	})).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if len(sizes) != 2 || sizes[0] != int(downloadbudget.MaxChunk) || sizes[1] != 20 {
		t.Fatalf("chunks: %v", sizes)
	}
}

func TestDownloadPacingRefillBatchAndSmallWrites(t *testing.T) {
	for _, size := range []int{128, 5} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			b, err := downloadbudget.New(downloadbudget.Policy{Rate: 640, Burst: 128}, 1, 1)
			if err != nil {
				t.Fatal(err)
			}
			grant, err := b.Acquire(context.Background(), 128)
			if err != nil {
				t.Fatal(err)
			}
			if err := grant.Settle(grant.Size()); err != nil {
				t.Fatal(err)
			}
			w := pacingWriter()
			var chunks []int
			w.write = func(p []byte) (int, error) {
				chunks = append(chunks, len(p))
				return len(p), nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			h := pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if n, err := w.Write(make([]byte, size)); err != nil || n != size {
					t.Errorf("write = %d, %v", n, err)
				}
			}))
			h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil).WithContext(ctx))
			if len(chunks) == 0 || chunks[0] < min(size, 64) || b.Snapshot().Outstanding != 0 {
				t.Fatalf("chunks %v, snapshot %+v", chunks, b.Snapshot())
			}
		})
	}
}

type pacingUnwrapWriter struct{ http.ResponseWriter }

func (w pacingUnwrapWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func TestDownloadPacingResponseControllerFlush(t *testing.T) {
	w := pacingWriter()
	b := pacingBudget(t, 8, 0)
	h := pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, ok := w.(http.Flusher); ok {
			t.Error("invented Flusher")
		}
		w.WriteHeader(202)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		b.Close()
		_, _ = w.Write([]byte("cannot write"))
	}))
	mustAbort(t, func() {
		h.ServeHTTP(pacingUnwrapWriter{w}, httptest.NewRequest("GET", "/", nil))
	})
	if len(w.statuses) != 1 || w.statuses[0] != 202 || w.flushed != 1 {
		t.Fatalf("flush did not commit: %v, %d", w.statuses, w.flushed)
	}
}

func TestDownloadPacingNetworkCompletionAndAbort(t *testing.T) {
	for _, fail := range []bool{false, true} {
		b := pacingBudget(t, 100, 0)
		handler := pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("first"))
			w.(http.Flusher).Flush()
			if fail {
				b.Close()
			}
			_, _ = w.Write([]byte("second"))
		}))
		server := httptest.NewServer(handler)
		resp, err := server.Client().Get(server.URL)
		if err != nil {
			server.Close()
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		server.Close()
		if fail && (string(body) != "first" || readErr == nil) {
			t.Fatalf("abort: body %q, err %v", body, readErr)
		}
		if !fail && (string(body) != "firstsecond" || readErr != nil) {
			t.Fatalf("completion: body %q, err %v", body, readErr)
		}
	}
}

type pacingBlockingFlushWriter struct {
	*pacingTestWriter
	mu       sync.Mutex
	deadline time.Time
	changed  chan struct{}
	started  chan struct{}
}

func (w *pacingBlockingFlushWriter) SetWriteDeadline(deadline time.Time) error {
	w.mu.Lock()
	w.deadline = deadline
	w.mu.Unlock()
	select {
	case w.changed <- struct{}{}:
	default:
	}
	return nil
}

func (w *pacingBlockingFlushWriter) Flush() { _ = w.FlushError() }

func (w *pacingBlockingFlushWriter) FlushError() error {
	close(w.started)
	limit := time.Now().Add(2 * time.Second)
	for {
		w.mu.Lock()
		deadline := w.deadline
		w.mu.Unlock()
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return os.ErrDeadlineExceeded
		}
		if !time.Now().Before(limit) {
			return errors.New("flush was not bounded")
		}
		delay := time.Second
		if !deadline.IsZero() {
			delay = time.Until(deadline)
		}
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-w.changed:
			timer.Stop()
		}
	}
}

func TestDownloadPacingFlushTimeoutAndCancellation(t *testing.T) {
	for _, cancelRequest := range []bool{false, true} {
		t.Run(map[bool]string{false: "timeout", true: "cancellation"}[cancelRequest], func(t *testing.T) {
			w := &pacingBlockingFlushWriter{
				pacingTestWriter: pacingWriter(), changed: make(chan struct{}, 1), started: make(chan struct{}),
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			mw, err := DownloadPacing(pacingBudget(t, 10, 0), DownloadPacingOptions{WaitTimeout: 2 * time.Second, WriteTimeout: 40 * time.Millisecond, OnSelection: ignorePacingSelection})
			if err != nil {
				t.Fatal(err)
			}
			if cancelRequest {
				go func() { <-w.started; cancel() }()
			}
			start := time.Now()
			var flushErr error
			h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(202)
				flushErr = http.NewResponseController(w).Flush()
			}))
			mustAbort(t, func() { h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil).WithContext(ctx)) })
			if flushErr == nil || time.Since(start) > time.Second || len(w.statuses) != 1 || w.statuses[0] != 202 {
				t.Fatalf("flush error %v, duration %v, statuses %v", flushErr, time.Since(start), w.statuses)
			}
			w.mu.Lock()
			restored := w.deadline
			w.mu.Unlock()
			if !restored.IsZero() {
				t.Fatalf("deadline not restored: %v", restored)
			}
		})
	}
}

func TestDownloadPacingHEADPreservesWriterAndCancellation(t *testing.T) {
	b := pacingBudget(t, 10, 0)
	b.Close()
	raw := pacingWriter()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var selection DownloadPacingSelection
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: time.Second,
		OnSelection:  func(s DownloadPacingSelection) { selection = s },
	})
	if err != nil {
		t.Fatal(err)
	}
	mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if w != raw || r.Context().Err() != context.Canceled {
			t.Errorf("HEAD must retain the original writer and context")
		}
	})).ServeHTTP(raw, httptest.NewRequest("HEAD", "/", nil).WithContext(ctx))
	if selection != DownloadPacingBypassedHEAD || b.Snapshot().Outstanding != 0 {
		t.Fatalf("selection %v, snapshot %+v", selection, b.Snapshot())
	}
}

func TestDownloadPacingHTTP1AndHTTP2Trailers(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "http1", true: "http2"}[h2], func(t *testing.T) {
			mw, err := DownloadPacing(pacingBudget(t, downloadbudget.MaxChunk, 1), DownloadPacingOptions{WaitTimeout: 2 * time.Second,
				WriteTimeout: time.Second, OnSelection: ignorePacingSelection,
			})
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewUnstartedServer(mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Trailer", "X-Digest")
				w.Header().Set("X-Phase", "initial")
				w.WriteHeader(http.StatusOK)
				w.Header().Set("X-Phase", "late")
				_, _ = w.Write([]byte("ok"))
				w.(http.Flusher).Flush()
				w.Header().Set("X-Digest", "declared")
				w.Header().Set(http.TrailerPrefix+"X-Late", "prefixed")
			})))
			server.EnableHTTP2 = h2
			server.StartTLS()
			defer server.Close()
			response, err := server.Client().Get(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			wantProto := 1
			if h2 {
				wantProto = 2
			}
			if err != nil || string(body) != "ok" || response.ProtoMajor != wantProto ||
				response.Header.Get("X-Phase") != "initial" || response.Trailer.Get("X-Digest") != "declared" ||
				response.Trailer.Get("X-Late") != "prefixed" {
				t.Fatalf("response %s, body %q, headers %v, trailers %v, error %v",
					response.Proto, body, response.Header, response.Trailer, err)
			}
		})
	}
}

type pacingHTTPObservation struct {
	status   int
	protocol int
	headers  http.Header
	trailers http.Header
	body     string
}

func pacingComparisonHandler(t *testing.T, policyOutside bool) (http.Handler, *downloadbudget.Budget, <-chan DownloadPacingSelection) {
	t.Helper()
	b := pacingBudget(t, 1<<20, 1)
	selections := make(chan DownloadPacingSelection, 1)
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: time.Second, OnSelection: func(s DownloadPacingSelection) { selections <- s },
		HTTP3Eligible: func(*http.Request) bool { return true },
		HTTP3Contract: &DownloadPacingHTTP3Contract{ConfiguredBurst: 1 << 20},
	})
	if err != nil {
		t.Fatal(err)
	}
	compression, err := NewCompression(CompressionOptions{Encoders: []string{"gzip"}, Types: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	origin := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mode := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		switch mode {
		case "cookie", "cookie-late", "trailers", "policy-trailer":
			w.Header().Set("Set-Cookie", "session=secret")
			w.Header().Set("X-Phase", "initial")
			switch mode {
			case "trailers":
				w.Header().Set("Trailer", "X-Digest, Set-Cookie, X-Arbitrary")
			case "policy-trailer":
				w.Header().Set("Trailer", "X-Policy")
			}
			w.WriteHeader(http.StatusAccepted)
			if mode == "cookie-late" {
				w.Header().Set("Set-Cookie", "late=secret")
			}
			w.Header().Set("X-Phase", "late")
			_, _ = io.WriteString(w, "ok")
			if mode == "trailers" {
				w.(http.Flusher).Flush()
				w.Header().Set("X-Digest", "digest")
				w.Header().Set("X-Arbitrary", "arbitrary")
				w.Header().Set("Set-Cookie", "late=secret")
				w.Header().Set(http.TrailerPrefix+"X-Late", "late-value")
			}
		default:
			if mode == "multi-encoding" {
				w.Header()["Content-Encoding"] = []string{"", "gzip"}
			}
			_, _ = io.WriteString(w, "<!DOCTYPE html>"+strings.Repeat("x", 8192))
		}
	})
	conditionalCompression := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/compressed") {
			compression(origin).ServeHTTP(w, r)
			return
		}
		origin.ServeHTTP(w, r)
	})
	value, empty, encoding := "policy", "", "gzip"
	ops := []config.ResponseHeaderOp{
		{Op: "remove", Name: "Set-Cookie"},
		{Op: "set", Name: "X-Policy", Value: &value},
	}
	normalPolicy := ResponsePolicy(ops, nil)
	multiPolicy := ResponsePolicy(append(append([]config.ResponseHeaderOp{}, ops...),
		config.ResponseHeaderOp{Op: "add", Name: "Content-Encoding", Value: &empty},
		config.ResponseHeaderOp{Op: "add", Name: "Content-Encoding", Value: &encoding}), nil)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		policy := normalPolicy
		if strings.HasSuffix(r.URL.Path, "/policy-encoding") {
			policy = multiPolicy
		}
		var h http.Handler = conditionalCompression
		if strings.HasPrefix(r.URL.Path, "/paced/") {
			if policyOutside {
				h = policy(mw(h))
			} else {
				h = mw(policy(h))
			}
		} else {
			h = policy(h)
		}
		h.ServeHTTP(w, r)
	}), b, selections
}

func comparePacingHTTPResponses(t *testing.T, client *http.Client, url string, protocol int, b *downloadbudget.Budget, selections <-chan DownloadPacingSelection) {
	t.Helper()
	for _, mode := range []string{"cookie", "cookie-late", "trailers", "policy-trailer", "sniff", "compressed", "multi-encoding", "policy-encoding"} {
		t.Run(mode, func(t *testing.T) {
			var reference pacingHTTPObservation
			for _, prefix := range []string{"raw", "paced"} {
				before := b.Snapshot()
				start := time.Now()
				req, err := http.NewRequest(http.MethodGet, url+"/"+prefix+"/"+mode, nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Accept-Encoding", "gzip")
				response, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(response.Body)
				response.Body.Close()
				if err != nil {
					t.Fatal(err)
				}
				got := pacingHTTPObservation{status: response.StatusCode, protocol: response.ProtoMajor,
					headers: make(http.Header), trailers: response.Trailer.Clone(), body: string(body)}
				for _, key := range []string{"Content-Type", "Content-Encoding", "Set-Cookie", "X-Phase", "X-Policy"} {
					if values, ok := response.Header[key]; ok {
						got.headers[key] = append([]string(nil), values...)
					}
				}
				if got.protocol != protocol {
					t.Fatalf("%s protocol %d, want %d", prefix, got.protocol, protocol)
				}
				if prefix == "raw" {
					reference = got
					continue
				}
				if selection := <-selections; selection != DownloadPacingSelected {
					t.Fatalf("selection %v", selection)
				}
				if !reflect.DeepEqual(got, reference) {
					t.Fatalf("paced differs from raw:\n got %+v\nwant %+v", got, reference)
				}
				if mode == "compressed" {
					after := b.Snapshot()
					allowance := int64(time.Since(start)/time.Second) + 1
					if after.Outstanding != 0 || after.AvailableBytes > before.AvailableBytes-int64(len(body))+allowance {
						t.Fatalf("encoded bytes not charged: before %+v after %+v, size %d", before, after, len(body))
					}
					z, err := gzip.NewReader(bytes.NewReader(body))
					if err != nil {
						t.Fatal(err)
					}
					decoded, err := io.ReadAll(z)
					z.Close()
					if err != nil || string(decoded) != "<!DOCTYPE html>"+strings.Repeat("x", 8192) {
						t.Fatalf("compressed response: %v", err)
					}
				}
			}
			if mode == "cookie" && len(reference.headers.Values("Set-Cookie")) != 0 {
				t.Fatalf("policy did not remove cookie: %v", reference.headers)
			}
			if mode == "trailers" && (reference.trailers.Get("X-Digest") != "digest" ||
				reference.trailers.Get("X-Arbitrary") != "arbitrary" || reference.trailers.Get("X-Late") != "late-value") {
				t.Fatalf("missing trailers: %v", reference.trailers)
			}
			if mode == "cookie-late" && protocol == 3 && reference.headers.Get("Set-Cookie") != "late=secret" {
				t.Fatalf("unexpected native HTTP/3 late-header behavior: %v", reference.headers)
			}
			if (mode == "multi-encoding" || mode == "policy-encoding") && len(reference.headers.Values("Content-Encoding")) != 2 {
				t.Fatalf("missing encoding values: %v", reference.headers)
			}
		})
	}
}

func TestDownloadPacingHTTP1AndHTTP2HeaderTransparency(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		for _, policyOutside := range []bool{false, true} {
			name := map[bool]string{false: "http1", true: "http2"}[h2] +
				map[bool]string{false: "-policy-inside", true: "-policy-outside"}[policyOutside]
			t.Run(name, func(t *testing.T) {
				handler, b, selections := pacingComparisonHandler(t, policyOutside)
				server := httptest.NewUnstartedServer(handler)
				server.EnableHTTP2 = h2
				server.StartTLS()
				defer server.Close()
				client := server.Client()
				client.Transport.(*http.Transport).DisableCompression = true
				protocol := 1
				if h2 {
					protocol = 2
				}
				comparePacingHTTPResponses(t, client, server.URL, protocol, b, selections)
			})
		}
	}
}

func pacingFailureHandler(t *testing.T) http.Handler {
	t.Helper()
	b := pacingBudget(t, 4096, 0)
	b.Close()
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: time.Second, OnSelection: ignorePacingSelection,
		HTTP3Eligible: func(*http.Request) bool { return true },
		HTTP3Contract: &DownloadPacingHTTP3Contract{ConfiguredBurst: 4096},
	})
	if err != nil {
		t.Fatal(err)
	}
	return mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/explicit" {
			w.Header().Set("Content-Length", "1")
			w.WriteHeader(http.StatusCreated)
			w.(http.Flusher).Flush()
		}
		_, _ = w.Write([]byte("x"))
	}))
}

func checkPacingFailureHTTP(t *testing.T, client *http.Client, url string, protocol int) {
	t.Helper()
	response, err := client.Get(url + "/implicit")
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.ProtoMajor != protocol || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("implicit response %s %d: %v", response.Proto, response.StatusCode, err)
	}
	response, err = client.Get(url + "/explicit")
	if err != nil {
		return
	}
	_, err = io.ReadAll(response.Body)
	response.Body.Close()
	if err == nil || response.ProtoMajor != protocol || response.StatusCode != http.StatusCreated {
		t.Fatalf("explicit response %s %d: %v", response.Proto, response.StatusCode, err)
	}
}

func TestDownloadPacingHTTP1AndHTTP2HeaderFailures(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "http1", true: "http2"}[h2], func(t *testing.T) {
			server := httptest.NewUnstartedServer(pacingFailureHandler(t))
			server.EnableHTTP2 = h2
			server.StartTLS()
			defer server.Close()
			protocol := 1
			if h2 {
				protocol = 2
			}
			checkPacingFailureHTTP(t, server.Client(), server.URL, protocol)
		})
	}
}

func TestDownloadPacingHTTP12ContentLengthParity(t *testing.T) {
	testDownloadPacingHTTP12ContentLengthParity(t)
}

func testDownloadPacingHTTP12ContentLengthParity(t *testing.T) {
	t.Helper()
	type writeResult struct {
		firstN, retryN int
		firstErr       string
		retryErr       string
	}
	for _, h2 := range []bool{false, true} {
		for _, tc := range []struct {
			name     string
			method   string
			status   int
			length   []string
			flush    bool
			policy   bool
			implicit bool
			prefix   string
			late     bool
			chunked  bool
		}{
			{name: "flushed", method: "GET", status: 200, length: []string{"5000"}, flush: true},
			{name: "unflushed", method: "GET", status: 200, length: []string{"5000"}},
			{name: "implicit", method: "GET", status: 200, length: []string{"5000"}, implicit: true},
			{name: "prefix", method: "GET", status: 200, length: []string{"5000"}, prefix: "prefix"},
			{name: "late-mutation", method: "GET", status: 200, length: []string{"5000"}, late: true},
			{name: "chunked", method: "GET", status: 200, length: []string{"5000"}, flush: true, chunked: true},
			{name: "head", method: "HEAD", status: 200, length: []string{"5000"}, flush: true},
			{name: "no-content", method: "GET", status: 204, length: []string{"5000"}, flush: true},
			{name: "not-modified", method: "GET", status: 304, length: []string{"5000"}, flush: true},
			{name: "zero", method: "GET", status: 200, length: []string{"0"}, flush: true},
			{name: "invalid", method: "GET", status: 200, length: []string{"invalid"}, flush: true},
			{name: "signed", method: "GET", status: 200, length: []string{"+5000"}, flush: true},
			{name: "negative", method: "GET", status: 200, length: []string{"-1"}, flush: true},
			{name: "multiple", method: "GET", status: 200, length: []string{"5000", "8000"}, flush: true},
			{name: "policy", method: "GET", status: 200, flush: true, policy: true},
		} {
			name := fmt.Sprintf("h2-%t/%s", h2, tc.name)
			t.Run(name, func(t *testing.T) {
				burst := int64(128)
				if h2 {
					burst = downloadbudget.MaxChunk
				}
				b, err := downloadbudget.New(downloadbudget.Policy{Rate: downloadbudget.MaxRate, Burst: burst}, 1, 1)
				if err != nil {
					t.Fatal(err)
				}
				mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second, WriteTimeout: time.Second, OnSelection: ignorePacingSelection})
				if err != nil {
					t.Fatal(err)
				}
				results := make(chan writeResult, 2)
				var origin http.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if tc.length != nil {
						w.Header()["Content-Length"] = append([]string(nil), tc.length...)
					}
					if tc.chunked {
						w.Header().Set("Transfer-Encoding", "chunked")
					}
					if !tc.implicit {
						w.WriteHeader(tc.status)
					}
					if tc.late {
						w.Header().Set("Content-Length", "10000")
					}
					if tc.prefix != "" {
						if _, err := io.WriteString(w, tc.prefix); err != nil {
							t.Errorf("prefix write: %v", err)
						}
					}
					if tc.flush {
						_ = http.NewResponseController(w).Flush()
					}
					n, firstErr := w.Write(make([]byte, 8192))
					retryN, retryErr := w.Write([]byte("retry"))
					result := writeResult{firstN: n, retryN: retryN}
					if firstErr != nil {
						result.firstErr = firstErr.Error()
					}
					if retryErr != nil {
						result.retryErr = retryErr.Error()
					}
					results <- result
				})
				if tc.policy {
					value := "5000"
					origin = ResponsePolicy([]config.ResponseHeaderOp{{Op: "set", Name: "Content-Length", Value: &value}}, nil)(origin)
				}
				paced := mw(origin)
				server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					recorded := NewRecorder(w).Writer()
					if r.URL.Path == "/paced" {
						paced.ServeHTTP(recorded, r)
					} else {
						origin.ServeHTTP(recorded, r)
					}
				}))
				server.EnableHTTP2 = h2
				server.StartTLS()
				defer server.Close()
				client := server.Client()
				client.Timeout = 3 * time.Second
				var values [2]writeResult
				for i, path := range []string{"/raw", "/paced"} {
					if !h2 {
						tlsConfig := client.Transport.(*http.Transport).TLSClientConfig.Clone()
						tlsConfig.NextProtos = []string{"http/1.1"}
						conn, err := tls.Dial("tcp", server.Listener.Addr().String(), tlsConfig)
						if err != nil {
							t.Fatal(err)
						}
						if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
							conn.Close()
							t.Fatal(err)
						}
						if _, err := fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: example.test\r\nConnection: close\r\n\r\n", tc.method, path); err != nil {
							conn.Close()
							t.Fatal(err)
						}
						select {
						case values[i] = <-results:
						case <-time.After(3 * time.Second):
							conn.Close()
							t.Fatal("handler did not complete writes")
						}
						_, _ = io.Copy(io.Discard, conn)
						conn.Close()
						continue
					}
					req, err := http.NewRequest(tc.method, server.URL+path, nil)
					if err != nil {
						t.Fatal(err)
					}
					response, _ := client.Do(req)
					select {
					case values[i] = <-results:
					case <-time.After(3 * time.Second):
						t.Fatal("handler did not complete writes")
					}
					if response != nil {
						_, _ = io.Copy(io.Discard, response.Body)
						response.Body.Close()
					}
				}
				t.Logf("raw %+v; paced %+v", values[0], values[1])
				if values[0] != values[1] {
					t.Errorf("Content-Length behavior differs: raw %+v; paced %+v", values[0], values[1])
				}
			})
		}
	}
}

type pacingHijackWriter struct {
	*pacingTestWriter
	conn net.Conn
}

func (w *pacingHijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.conn, bufio.NewReadWriter(bufio.NewReader(w.conn), bufio.NewWriter(w.conn)), nil
}

func TestDownloadPacingUnwrappedControllerHijack(t *testing.T) {
	conn, peer := net.Pipe()
	defer conn.Close()
	defer peer.Close()
	w := &pacingHijackWriter{pacingTestWriter: pacingWriter(), conn: conn}
	h := pacingHandler(t, pacingBudget(t, 10, 0), http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		if _, ok := rw.(http.Hijacker); ok {
			t.Error("invented classic Hijacker")
		}
		rw.WriteHeader(202)
		got, _, err := http.NewResponseController(rw).Hijack()
		if err != nil || got != conn {
			t.Errorf("hijack = %v, %v", got, err)
		}
		if _, err := rw.Write([]byte("after")); !errors.Is(err, http.ErrHijacked) {
			t.Errorf("write after hijack = %v", err)
		}
	}))
	h.ServeHTTP(pacingUnwrapWriter{w}, httptest.NewRequest("GET", "/", nil))
	if len(w.statuses) != 1 || w.statuses[0] != 202 || w.body.Len() != 0 {
		t.Fatalf("hijacked response: %v %q", w.statuses, w.body.String())
	}
}

func TestDownloadPacingHandlerDeadlinePersists(t *testing.T) {
	b := pacingBudget(t, 100, 0)
	w := pacingWriter()
	var deadlines []time.Time
	w.deadline = func(d time.Time) error { deadlines = append(deadlines, d); return nil }
	handlerDeadline := time.Now().Add(5 * time.Second)
	absolute := time.Now().Add(10 * time.Second)
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second, WriteTimeout: time.Second, AbsoluteDeadline: absolute, OnSelection: ignorePacingSelection})
	if err != nil {
		t.Fatal(err)
	}
	mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rc := http.NewResponseController(w)
		if err := rc.SetWriteDeadline(handlerDeadline); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte("x"))
		if err := rc.Flush(); err != nil {
			t.Fatal(err)
		}
		if err := rc.SetWriteDeadline(time.Time{}); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte("y"))
	})).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if len(deadlines) != 8 || !deadlines[0].Equal(handlerDeadline) ||
		!deadlines[2].Equal(handlerDeadline) || !deadlines[4].Equal(handlerDeadline) ||
		!deadlines[5].Equal(absolute) || !deadlines[7].Equal(absolute) {
		t.Fatalf("handler deadline was lost: %v", deadlines)
	}
	for _, i := range []int{1, 3, 6} {
		if deadlines[i].IsZero() || !deadlines[i].Before(handlerDeadline) {
			t.Fatalf("missing operation timeout: %v", deadlines)
		}
	}
}

func TestDownloadPacingAbsoluteDeadlineBoundsAcquire(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(map[bool]string{false: "before-commit", true: "after-flush"}[committed], func(t *testing.T) {
			b := pacingBudget(t, 1, 1)
			grant, err := b.Acquire(context.Background(), 1)
			if err != nil {
				t.Fatal(err)
			}
			defer grant.Settle(0)
			w := pacingWriter()
			mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second, WriteTimeout: time.Second, AbsoluteDeadline: time.Now().Add(40 * time.Millisecond), OnSelection: ignorePacingSelection})
			if err != nil {
				t.Fatal(err)
			}
			var writeErr error
			h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if committed {
					w.(http.Flusher).Flush()
				}
				_, writeErr = w.Write([]byte("x"))
			}))
			start := time.Now()
			run := func() { h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil)) }
			if committed {
				mustAbort(t, run)
			} else {
				run()
			}
			if !errors.Is(writeErr, context.DeadlineExceeded) || time.Since(start) > time.Second || b.Snapshot().Waiters != 0 {
				t.Fatalf("write = %v, duration %v, snapshot %+v", writeErr, time.Since(start), b.Snapshot())
			}
			want := 503
			if committed {
				want = 200
			}
			if len(w.statuses) != 1 || w.statuses[0] != want {
				t.Fatalf("statuses: %v", w.statuses)
			}
		})
	}
}

func TestDownloadPacingSendTimeoutBoundsAcquire(t *testing.T) {
	b := pacingBudget(t, 1, 1)
	grant, err := b.Acquire(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer grant.Settle(0)
	w := pacingWriter()
	var writeErr error
	h := pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w = respwriter.WithSendTimeout(w, 40*time.Millisecond, time.Time{})
		_, writeErr = w.Write([]byte("x"))
	}))
	start := time.Now()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if !errors.Is(writeErr, context.DeadlineExceeded) || errors.Is(writeErr, ErrDownloadPacingWaitTimeout) || time.Since(start) > time.Second ||
		b.Snapshot().Waiters != 0 || len(w.statuses) != 1 || w.statuses[0] != 503 {
		t.Fatalf("write = %v, duration %v, statuses %v, snapshot %+v", writeErr, time.Since(start), w.statuses, b.Snapshot())
	}
}

func TestDownloadPacingBoundsGrantWait(t *testing.T) {
	if _, err := DownloadPacing(pacingBudget(t, 1, 0), DownloadPacingOptions{
		WriteTimeout: time.Second, OnSelection: ignorePacingSelection,
	}); !errors.Is(err, downloadbudget.ErrInvalid) {
		t.Fatalf("missing wait bound: %v", err)
	}
	for _, committed := range []bool{false, true} {
		t.Run(map[bool]string{false: "before-commit", true: "after-flush"}[committed], func(t *testing.T) {
			b := pacingBudget(t, 1, 1)
			held, err := b.Acquire(context.Background(), 1)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Settle(0)
			w := pacingWriter()
			mw, err := DownloadPacing(b, DownloadPacingOptions{
				WriteTimeout: time.Second, WaitTimeout: 40 * time.Millisecond, OnSelection: ignorePacingSelection,
			})
			if err != nil {
				t.Fatal(err)
			}
			var writeErr error
			h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if committed {
					w.(http.Flusher).Flush()
				}
				_, writeErr = w.Write([]byte("x"))
			}))
			start := time.Now()
			run := func() { h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil)) }
			if committed {
				mustAbort(t, run)
			} else {
				run()
			}
			wantStatus := http.StatusServiceUnavailable
			if committed {
				wantStatus = http.StatusOK
			}
			if !errors.Is(writeErr, context.DeadlineExceeded) || !errors.Is(writeErr, ErrDownloadPacingWaitTimeout) || time.Since(start) > time.Second ||
				b.Snapshot().Waiters != 0 || len(w.statuses) != 1 || w.statuses[0] != wantStatus {
				t.Fatalf("write %v, duration %v, statuses %v, snapshot %+v", writeErr, time.Since(start), w.statuses, b.Snapshot())
			}
		})
	}
}

func TestDownloadPacingPreservesServerWriteTimeout(t *testing.T) {
	for _, protocol := range []struct {
		name string
		tls  bool
		h2   bool
	}{{"h1", false, false}, {"h1-tls", true, false}, {"h2", true, true}} {
		t.Run(protocol.name, func(t *testing.T) {
			burst := int64(1)
			if protocol.h2 {
				burst = downloadbudget.MaxChunk
			}
			budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 2, Burst: burst}, 1, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer budget.Close()
			if protocol.h2 {
				grant, err := budget.Acquire(context.Background(), burst)
				if err != nil {
					t.Fatal(err)
				}
				if err := grant.Settle(burst - 1); err != nil {
					t.Fatal(err)
				}
			}
			pacing, err := DownloadPacing(budget, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
				WriteTimeout: time.Second, PreserveServerDeadline: true, OnSelection: ignorePacingSelection,
			})
			if err != nil {
				t.Fatal(err)
			}
			type result struct {
				err     error
				elapsed time.Duration
			}
			results := make(chan result, 1)
			h := pacing(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if _, err := w.Write([]byte("a")); err != nil {
					results <- result{err: err}
					return
				}
				start := time.Now()
				_, err := w.Write([]byte("b"))
				results <- result{err: err, elapsed: time.Since(start)}
			}))
			server := httptest.NewUnstartedServer(h)
			server.EnableHTTP2 = protocol.h2
			server.Config.WriteTimeout = 100 * time.Millisecond
			server.Config.ConnContext = respwriter.SendTimeoutContext
			server.Listener = respwriter.WithSendTimeoutListener(server.Listener)
			if protocol.tls {
				server.StartTLS()
			} else {
				server.Start()
			}
			defer server.Close()
			client := server.Client()
			client.Timeout = 2 * time.Second
			type clientResult struct {
				status int
				body   []byte
				err    error
			}
			done := make(chan clientResult, 1)
			go func() {
				res, err := client.Get(server.URL)
				if err != nil {
					done <- clientResult{err: err}
					return
				}
				body, err := io.ReadAll(res.Body)
				_ = res.Body.Close()
				done <- clientResult{status: res.StatusCode, body: body, err: err}
			}()
			select {
			case got := <-results:
				if got.err == nil || got.elapsed >= 400*time.Millisecond {
					t.Errorf("second write after server deadline: error %v, elapsed %v", got.err, got.elapsed)
				}
			case <-time.After(2 * time.Second):
				t.Error("second write did not finish")
			}
			observed := <-done
			if observed.err == nil && observed.status == http.StatusOK && string(observed.body) == "ab" {
				t.Error("client received a complete response after the server write deadline")
			}
		})
	}
}

func TestDownloadPacingPreservedDeadlineDoesNotTouchSuccessfulIO(t *testing.T) {
	b := pacingBudget(t, 100, 0)
	w := pacingWriter()
	var deadlines []time.Time
	w.deadline = func(deadline time.Time) error {
		deadlines = append(deadlines, deadline)
		return nil
	}
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: time.Second, PreserveServerDeadline: true, OnSelection: ignorePacingSelection,
	})
	if err != nil {
		t.Fatal(err)
	}
	mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		controller := http.NewResponseController(w)
		if err := controller.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("body")); err != nil {
			t.Fatal(err)
		}
		if err := controller.Flush(); err != nil {
			t.Fatal(err)
		}
		if err := controller.SetWriteDeadline(time.Time{}); err != nil {
			t.Fatal(err)
		}
	})).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if len(deadlines) != 0 {
		t.Fatalf("successful I/O replaced an opaque server deadline: %v", deadlines)
	}
}

type pacingUnsupportedDeadlineWriter struct{ *pacingTestWriter }

func (pacingUnsupportedDeadlineWriter) SupportsWriteDeadline() bool { return false }

func TestDownloadPacingPreservedDeadlineRejectsUnsupportedWriter(t *testing.T) {
	b := pacingBudget(t, 10, 0)
	var selected DownloadPacingSelection
	mw, err := DownloadPacing(b, DownloadPacingOptions{
		WriteTimeout: time.Second, WaitTimeout: time.Second, PreserveServerDeadline: true,
		OnSelection: func(s DownloadPacingSelection) { selected = s },
	})
	if err != nil {
		t.Fatal(err)
	}
	called := false
	h := mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	w := httptest.NewRecorder()
	w.Header().Set("Content-Length", "10")
	w.Header().Set("X-Request-ID", "outer-id")
	w.Header().Set("Connection", "close")
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if called || selected != DownloadPacingRejectedUnsupportedDeadline ||
		w.Code != http.StatusServiceUnavailable || w.Header().Get("Content-Length") != "" || w.Header().Get("X-Request-ID") != "outer-id" || w.Header().Get("Connection") != "close" {
		t.Fatalf("called %v, selection %v, status %d, headers %v", called, selected, w.Code, w.Header())
	}
	reporting := pacingUnsupportedDeadlineWriter{pacingWriter()}
	h.ServeHTTP(reporting, httptest.NewRequest("GET", "/", nil))
	if called || selected != DownloadPacingRejectedUnsupportedDeadline ||
		len(reporting.statuses) != 1 || reporting.statuses[0] != http.StatusServiceUnavailable {
		t.Fatalf("unsupported forwarding writer: called %v, selection %v, statuses %v", called, selected, reporting.statuses)
	}
}

func TestDownloadPacingRefusalPreservesRequestIDOnServer(t *testing.T) {
	b := pacingBudget(t, 65536, 1)
	mw, err := DownloadPacing(b, DownloadPacingOptions{
		WriteTimeout: time.Second, WaitTimeout: time.Second, OnSelection: ignorePacingSelection,
		RouteEligible:  func(*http.Request) bool { return true },
		RouteSupported: func(*http.Request) bool { return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-ID", r.Header.Get("X-Request-ID"))
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	for _, tc := range []struct {
		contentType string
		status      int
	}{{"text/plain", http.StatusOK}, {"application/grpc", http.StatusServiceUnavailable}} {
		req, err := http.NewRequest(http.MethodGet, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Request-ID", "request-123")
		req.Header.Set("Content-Type", tc.contentType)
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tc.status || resp.Header.Get("X-Request-ID") != "request-123" {
			t.Fatalf("status %d headers %v, want %d and request ID", resp.StatusCode, resp.Header, tc.status)
		}
	}
}

func TestDownloadPacingPreservedDeadlineBoundsFlush(t *testing.T) {
	for _, cancelRequest := range []bool{false, true} {
		t.Run(map[bool]string{false: "timeout", true: "cancellation"}[cancelRequest], func(t *testing.T) {
			w := &pacingBlockingFlushWriter{
				pacingTestWriter: pacingWriter(), changed: make(chan struct{}, 1), started: make(chan struct{}),
			}
			mw, err := DownloadPacing(pacingBudget(t, 10, 0), DownloadPacingOptions{WaitTimeout: 2 * time.Second,
				WriteTimeout: 40 * time.Millisecond, PreserveServerDeadline: true, OnSelection: ignorePacingSelection,
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			want := error(context.DeadlineExceeded)
			if cancelRequest {
				want = context.Canceled
				go func() { <-w.started; cancel() }()
			}
			var flushErr error
			start := time.Now()
			h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(202)
				flushErr = http.NewResponseController(w).Flush()
			}))
			mustAbort(t, func() { h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil).WithContext(ctx)) })
			if !errors.Is(flushErr, want) || time.Since(start) > time.Second {
				t.Fatalf("flush error %v, duration %v", flushErr, time.Since(start))
			}
		})
	}
}

func TestDownloadPacingPreservedDeadlineReportsSetterFailure(t *testing.T) {
	w := pacingWriter()
	want := errors.New("deadline setter failed")
	expired := make(chan struct{})
	w.deadline = func(time.Time) error {
		close(expired)
		return want
	}
	w.write = func([]byte) (int, error) {
		<-expired
		return 0, nil
	}
	mw, err := DownloadPacing(pacingBudget(t, 10, 0), DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: 40 * time.Millisecond, PreserveServerDeadline: true, OnSelection: ignorePacingSelection,
	})
	if err != nil {
		t.Fatal(err)
	}
	var writeErr error
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, writeErr = w.Write([]byte("x"))
	}))
	mustAbort(t, func() { h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil)) })
	if !errors.Is(writeErr, context.DeadlineExceeded) || !errors.Is(writeErr, want) {
		t.Fatalf("write error %v, want deadline and setter failure", writeErr)
	}
}

func TestDownloadPacingHandlerDeadlineInterruptsAcquire(t *testing.T) {
	b := pacingBudget(t, 1, 1)
	grant, err := b.Acquire(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer grant.Settle(0)
	w := pacingWriter()
	var setErr, writeErr error
	doneSet := make(chan struct{})
	h := pacingHandler(t, b, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rc := http.NewResponseController(w)
		go func() {
			defer close(doneSet)
			deadline := time.Now().Add(time.Second)
			for b.Snapshot().Waiters == 0 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			setErr = rc.SetWriteDeadline(time.Now().Add(30 * time.Millisecond))
		}()
		_, writeErr = w.Write([]byte("x"))
		<-doneSet
	}))
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if setErr != nil || !errors.Is(writeErr, context.DeadlineExceeded) || b.Snapshot().Waiters != 0 ||
		len(w.statuses) != 1 || w.statuses[0] != 503 {
		t.Fatalf("set %v, write %v, status %v, snapshot %+v", setErr, writeErr, w.statuses, b.Snapshot())
	}
}

func TestDownloadPacingHandlerDeadlineInterruptsFlush(t *testing.T) {
	w := &pacingBlockingFlushWriter{
		pacingTestWriter: pacingWriter(), changed: make(chan struct{}, 1), started: make(chan struct{}),
	}
	var setErr, flushErr error
	doneSet := make(chan struct{})
	h := pacingHandler(t, pacingBudget(t, 10, 0), http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rc := http.NewResponseController(rw)
		go func() {
			defer close(doneSet)
			<-w.started
			setErr = rc.SetWriteDeadline(time.Now().Add(30 * time.Millisecond))
		}()
		flushErr = rc.Flush()
		<-doneSet
	}))
	start := time.Now()
	mustAbort(t, func() { h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil)) })
	if setErr != nil || flushErr == nil || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("set %v, flush %v, duration %v", setErr, flushErr, time.Since(start))
	}
}

type pacingVoidFlusher struct {
	http.ResponseWriter
	called bool
}

func (w *pacingVoidFlusher) Flush()                      { w.called = true }
func (w *pacingVoidFlusher) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func TestDownloadPacingFlushWithoutErrorReportingFailsClosed(t *testing.T) {
	raw := pacingWriter()
	w := &pacingVoidFlusher{ResponseWriter: raw}
	var flushErr error
	h := pacingHandler(t, pacingBudget(t, 10, 0), http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.WriteHeader(202)
		flushErr = http.NewResponseController(rw).Flush()
	}))
	mustAbort(t, func() { h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil)) })
	if !errors.Is(flushErr, http.ErrNotSupported) || w.called || len(raw.statuses) != 1 || raw.statuses[0] != 202 {
		t.Fatalf("flush %v, called %t, statuses %v", flushErr, w.called, raw.statuses)
	}
}

type pacingSilentFlushWriter struct{ *pacingBlockingFlushWriter }

func (w *pacingSilentFlushWriter) FlushError() error {
	_ = w.pacingBlockingFlushWriter.FlushError()
	return nil
}

func TestDownloadPacingFlushTimeoutNotHidden(t *testing.T) {
	raw := &pacingBlockingFlushWriter{
		pacingTestWriter: pacingWriter(), changed: make(chan struct{}, 1), started: make(chan struct{}),
	}
	w := &pacingSilentFlushWriter{raw}
	mw, err := DownloadPacing(pacingBudget(t, 10, 0), DownloadPacingOptions{WaitTimeout: 2 * time.Second, WriteTimeout: 30 * time.Millisecond, OnSelection: ignorePacingSelection})
	if err != nil {
		t.Fatal(err)
	}
	var flushErr error
	h := mw(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		flushErr = http.NewResponseController(rw).Flush()
	}))
	mustAbort(t, func() { h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil)) })
	if !errors.Is(flushErr, context.DeadlineExceeded) {
		t.Fatalf("flush error = %v", flushErr)
	}
}

func TestDownloadPacingExtendedHandlerDeadlineKeepsWaiting(t *testing.T) {
	b := pacingBudget(t, 1, 1)
	grant, err := b.Acquire(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	w := pacingWriter()
	var writeErr, settleErr error
	done := make(chan struct{})
	h := pacingHandler(t, b, http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rc := http.NewResponseController(rw)
		if err := rc.SetWriteDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
			t.Error(err)
		}
		if err := rc.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Error(err)
		}
		go func() {
			defer close(done)
			time.Sleep(200 * time.Millisecond)
			settleErr = grant.Settle(0)
		}()
		_, writeErr = rw.Write([]byte("x"))
		<-done
	}))
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if writeErr != nil || settleErr != nil || w.body.String() != "x" {
		t.Fatalf("write %v, settle %v, body %q", writeErr, settleErr, w.body.String())
	}
}

type pacingInterimWriter struct{ *pacingBlockingFlushWriter }

func (w *pacingInterimWriter) WriteHeader(status int) {
	w.pacingTestWriter.WriteHeader(status)
	if status == http.StatusEarlyHints {
		_ = w.FlushError()
	}
}

func TestDownloadPacingInterimTimeoutAndCancellation(t *testing.T) {
	for _, cancelRequest := range []bool{false, true} {
		t.Run(map[bool]string{false: "timeout", true: "cancellation"}[cancelRequest], func(t *testing.T) {
			raw := &pacingBlockingFlushWriter{
				pacingTestWriter: pacingWriter(), changed: make(chan struct{}, 1), started: make(chan struct{}),
			}
			w := &pacingInterimWriter{raw}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if cancelRequest {
				go func() { <-raw.started; cancel() }()
			}
			mw, err := DownloadPacing(pacingBudget(t, 10, 0), DownloadPacingOptions{WaitTimeout: 2 * time.Second, WriteTimeout: 40 * time.Millisecond, OnSelection: ignorePacingSelection})
			if err != nil {
				t.Fatal(err)
			}
			h := mw(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
				rw.WriteHeader(http.StatusEarlyHints)
			}))
			start := time.Now()
			mustAbort(t, func() { h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil).WithContext(ctx)) })
			if time.Since(start) > time.Second || len(w.statuses) != 1 || w.statuses[0] != 103 {
				t.Fatalf("duration %v, statuses %v", time.Since(start), w.statuses)
			}
		})
	}
}

func TestDownloadPacingInterimCancelledBeforeSending(t *testing.T) {
	w := pacingWriter()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pacingHandler(t, pacingBudget(t, 10, 0), http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.WriteHeader(http.StatusEarlyHints)
	})).ServeHTTP(w, httptest.NewRequest("GET", "/", nil).WithContext(ctx))
	if len(w.statuses) != 1 || w.statuses[0] != http.StatusServiceUnavailable {
		t.Fatalf("statuses %v", w.statuses)
	}
}

func TestDownloadPacingExpectContinueAfterFinalStatus(t *testing.T) {
	for _, paced := range []bool{false, true} {
		t.Run(map[bool]string{false: "native", true: "paced"}[paced], func(t *testing.T) {
			readErr := make(chan error, 1)
			var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				_, err := r.Body.Read(make([]byte, 1))
				readErr <- err
			})
			if paced {
				handler = pacingHandler(t, pacingBudget(t, 10, 0), handler)
			}
			server := httptest.NewServer(handler)
			defer server.Close()
			conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatal(err)
			}
			_, err = io.WriteString(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 1\r\nExpect: 100-continue\r\n\r\n")
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("first response status %d, want 401", resp.StatusCode)
			}
			if err := <-readErr; !errors.Is(err, http.ErrBodyReadAfterClose) {
				t.Fatalf("body read error = %v", err)
			}
		})
	}
}

func TestDownloadPacingExpectBypassesBeforeWrapping(t *testing.T) {
	b := pacingBudget(t, 10, 0)
	b.Close()
	w := pacingWriter()
	req := httptest.NewRequest("POST", "/", strings.NewReader("body"))
	req.Header.Set("Expect", "100-continue")
	var selections []DownloadPacingSelection
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second, WriteTimeout: time.Second, OnSelection: func(s DownloadPacingSelection) {
		selections = append(selections, s)
	}})
	if err != nil {
		t.Fatal(err)
	}
	h := mw(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if rw != w || r != req || len(selections) != 1 || selections[0] != DownloadPacingBypassedExpect {
			t.Errorf("bypass did not preserve request/writer or report selection: %v", selections)
		}
		rw.WriteHeader(http.StatusUnauthorized)
		_, _ = rw.Write([]byte("body"))
	}))
	h.ServeHTTP(w, req)
	if len(w.statuses) != 1 || w.statuses[0] != http.StatusUnauthorized || w.body.String() != "body" {
		t.Fatalf("statuses %v, body %q", w.statuses, w.body.String())
	}
}

func TestDownloadPacingRequestSelection(t *testing.T) {
	tests := []struct {
		name string
		set  func(*http.Request)
		want DownloadPacingSelection
	}{
		{"bodyless", func(*http.Request) {}, DownloadPacingSelected},
		{"head", func(r *http.Request) { r.Method = http.MethodHead }, DownloadPacingBypassedHEAD},
		{"head-expect", func(r *http.Request) {
			r.Method = http.MethodHead
			r.Header.Set("Expect", "100-continue")
		}, DownloadPacingBypassedExpect},
		{"declared-zero", func(r *http.Request) { r.Header.Set("Content-Length", "0") }, DownloadPacingSelected},
		{"unknown-body", func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader("")) }, DownloadPacingBypassedRequestBody},
		{"declared-body", func(r *http.Request) { r.ContentLength = 1 }, DownloadPacingBypassedRequestBody},
		{"chunked", func(r *http.Request) { r.TransferEncoding = []string{"chunked"} }, DownloadPacingBypassedRequestBody},
		{"framing-header", func(r *http.Request) { r.Header.Set("Transfer-Encoding", "chunked") }, DownloadPacingBypassedRequestBody},
		{"conflicting-length", func(r *http.Request) { r.Header.Set("Content-Length", "1") }, DownloadPacingBypassedRequestBody},
		{"h2-end-stream", func(r *http.Request) {
			r.ProtoMajor = 2
			r.Body = io.NopCloser(strings.NewReader(""))
		}, DownloadPacingSelected},
		{"h2-zero-ambiguous", func(r *http.Request) {
			r.ProtoMajor = 2
			r.Body = io.NopCloser(strings.NewReader(""))
			r.Header.Set("Content-Length", "0")
		}, DownloadPacingSelected},
		{"h2-open-unknown", func(r *http.Request) {
			r.ProtoMajor, r.ContentLength = 2, -1
			r.Body = io.NopCloser(strings.NewReader(""))
		}, DownloadPacingSelected},
		{"h2-declared-body", func(r *http.Request) {
			r.ProtoMajor, r.ContentLength = 2, 3
			r.Body = io.NopCloser(strings.NewReader("abc"))
			r.Header.Set("Content-Length", "3")
		}, DownloadPacingSelected},
		{"h3-unknown", func(r *http.Request) {
			r.Proto, r.ProtoMajor, r.ProtoMinor, r.ContentLength = "HTTP/3.0", 3, 0, -1
			r.Body = io.NopCloser(strings.NewReader(""))
		}, DownloadPacingBypassedScope},
		{"connect", func(r *http.Request) { r.Method = http.MethodConnect }, DownloadPacingBypassedUpgrade},
		{"upgrade", func(r *http.Request) { r.Header.Set("Upgrade", "websocket") }, DownloadPacingBypassedUpgrade},
		{"connection-upgrade", func(r *http.Request) { r.Header.Set("Connection", "keep-alive, Upgrade") }, DownloadPacingBypassedUpgrade},
		{"grpc", func(r *http.Request) { r.Header.Set("Content-Type", "Application/GRPC+proto; charset=utf-8") }, DownloadPacingBypassedGRPC},
		{"grpc-web-duplicate", func(r *http.Request) {
			r.Header["Content-Type"] = []string{"text/plain", "application/grpc-web+proto"}
		}, DownloadPacingBypassedGRPC},
		{"grpc-malformed-combined", func(r *http.Request) {
			r.Header.Set("Content-Type", "text/plain, application/grpc")
		}, DownloadPacingBypassedGRPC},
		{"empty-expect", func(r *http.Request) { r.Header["expect"] = []string{""} }, DownloadPacingBypassedExpect},
		{"expect-and-body", func(r *http.Request) {
			r.Header.Set("Expect", "100-continue")
			r.Body = io.NopCloser(strings.NewReader("x"))
		}, DownloadPacingBypassedExpect},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			tc.set(req)
			w := pacingWriter()
			var selections []DownloadPacingSelection
			mw, err := DownloadPacing(pacingBudget(t, downloadbudget.MaxChunk, 0), DownloadPacingOptions{WaitTimeout: 2 * time.Second,
				WriteTimeout: time.Second,
				OnSelection:  func(s DownloadPacingSelection) { selections = append(selections, s) },
			})
			if err != nil {
				t.Fatal(err)
			}
			called := false
			mw(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				called = true
				if len(selections) != 1 || selections[0] != tc.want || (tc.want != DownloadPacingSelected && r != req) {
					t.Errorf("selection %v, same request %t", selections, r == req)
				}
				if (rw == w) != (tc.want != DownloadPacingSelected) {
					t.Errorf("incorrect writer wrapping for %v", tc.want)
				}
			})).ServeHTTP(w, req)
			if !called {
				t.Fatal("request did not reach the handler")
			}
		})
	}
	if _, err := DownloadPacing(pacingBudget(t, 1, 0), DownloadPacingOptions{WaitTimeout: 2 * time.Second, WriteTimeout: time.Second}); !errors.Is(err, downloadbudget.ErrInvalid) {
		t.Fatalf("missing selection observer: %v", err)
	}
}

func TestDownloadPacingHTTP3SelectionScope(t *testing.T) {
	base := func() *http.Request {
		r := httptest.NewRequest("POST", "/", nil)
		r.Proto, r.ProtoMajor, r.ProtoMinor, r.ContentLength = "HTTP/3.0", 3, 0, -1
		r.Body = io.NopCloser(strings.NewReader(""))
		return r
	}
	allowed := func(*http.Request) bool { return true }
	r := base()
	if got := downloadPacingSelection(r, allowed); got != DownloadPacingSelected {
		t.Fatalf("open HTTP/3 stream: %v", got)
	}
	r = base()
	r.ContentLength = 3
	r.Header.Set("Content-Length", "3")
	if got := downloadPacingSelection(r, allowed); got != DownloadPacingSelected {
		t.Fatalf("declared HTTP/3 upload: %v", got)
	}
	r.Header.Set("Content-Length", "4")
	if got := downloadPacingSelection(r, allowed); got != DownloadPacingBypassedUnverifiedFraming {
		t.Fatalf("conflicting length: %v", got)
	}
	r = base()
	r.Header["Content-Length"] = []string{"0", "0"}
	if got := downloadPacingSelection(r, allowed); got != DownloadPacingBypassedUnverifiedFraming {
		t.Fatalf("duplicate lengths: %v", got)
	}
	r = base()
	r.TransferEncoding = []string{"chunked"}
	if got := downloadPacingSelection(r, allowed); got != DownloadPacingBypassedUnverifiedFraming {
		t.Fatalf("transfer encoding: %v", got)
	}
	r = base()
	r.Body = http.NoBody
	if got := downloadPacingSelection(r, allowed); got != DownloadPacingBypassedUnverifiedFraming {
		t.Fatalf("missing server stream reader: %v", got)
	}
	r = base()
	r.Proto = "websocket"
	if got := downloadPacingSelection(r, allowed); got != DownloadPacingBypassedUnverifiedFraming {
		t.Fatalf("unexpected protocol: %v", got)
	}
	r = base()
	if got := downloadPacingSelection(r, func(*http.Request) bool { return false }); got != DownloadPacingBypassedScope {
		t.Fatalf("scope rejection: %v", got)
	}
	r = websocketx.AsApplicationRequest(base())
	if got := downloadPacingSelection(r, allowed); got != DownloadPacingBypassedUpgrade {
		t.Fatalf("normalized extended CONNECT: %v", got)
	}
}

func TestDownloadPacingBodylessRequestIsSelectedAndCharged(t *testing.T) {
	b := pacingBudget(t, 20, 0)
	w := pacingWriter()
	var selection DownloadPacingSelection
	calls := 0
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second, WriteTimeout: time.Second, OnSelection: func(s DownloadPacingSelection) {
		selection, calls = s, calls+1
	}})
	if err != nil {
		t.Fatal(err)
	}
	mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("hello"))
	})).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if calls != 1 || selection != DownloadPacingSelected || w.body.String() != "hello" || b.Snapshot().AvailableBytes != 15 {
		t.Fatalf("selection %v (%d), body %q, snapshot %+v", selection, calls, w.body.String(), b.Snapshot())
	}
}

func TestDownloadPacingHTTP1StalledUploadBypasses(t *testing.T) {
	b := pacingBudget(t, 16<<10, 0)
	selections := make(chan DownloadPacingSelection, 1)
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: 40 * time.Millisecond,
		OnSelection:  func(s DownloadPacingSelection) { selections <- s },
	})
	if err != nil {
		t.Fatal(err)
	}
	started, done := make(chan struct{}), make(chan struct{})
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		defer close(done)
		close(started)
		_, _ = w.Write(bytes.Repeat([]byte("x"), 8<<10))
	}))
	server := httptest.NewServer(h)
	defer server.Close()
	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, err = io.WriteString(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 10\r\n\r\nx")
	if err != nil {
		t.Fatal(err)
	}
	if got := <-selections; got != DownloadPacingBypassedRequestBody {
		t.Fatalf("selection %v", got)
	}
	<-started
	select {
	case <-done:
		t.Fatal("HTTP/1 writer did not wait for the remaining request body")
	case <-time.After(120 * time.Millisecond):
	}
	if snapshot := b.Snapshot(); snapshot.Outstanding != 0 || snapshot.AvailableBytes != 16<<10 {
		t.Fatalf("upload consumed budget: %+v", snapshot)
	}
	if _, err := io.WriteString(conn, "123456789"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 200 || len(body) != 8<<10 {
		t.Fatalf("response %d, bytes %d, error %v", resp.StatusCode, len(body), err)
	}
	<-done
}

func TestDownloadPacingHTTP1ExpectContinueBypasses(t *testing.T) {
	b := pacingBudget(t, 10, 0)
	b.Close()
	selections := make(chan DownloadPacingSelection, 1)
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: time.Second,
		OnSelection:  func(s DownloadPacingSelection) { selections <- s },
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, readErr := io.ReadAll(r.Body)
		if readErr != nil || string(body) != "data" {
			t.Errorf("body %q, error %v", body, readErr)
		}
		_, _ = w.Write([]byte("ok"))
	})))
	defer server.Close()
	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, err = io.WriteString(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 4\r\nExpect: 100-continue\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusContinue || <-selections != DownloadPacingBypassedExpect {
		t.Fatalf("interim status %d", resp.StatusCode)
	}
	if _, err := io.WriteString(conn, "data"); err != nil {
		t.Fatal(err)
	}
	resp, err = http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 200 || string(body) != "ok" {
		t.Fatalf("final response %d, %q, %v", resp.StatusCode, body, err)
	}
}

func TestDownloadPacingHTTP1EmptyExpectBypasses(t *testing.T) {
	b := pacingBudget(t, 10, 0)
	b.Close()
	selections := make(chan DownloadPacingSelection, 1)
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: time.Second,
		OnSelection:  func(s DownloadPacingSelection) { selections <- s },
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})))
	defer server.Close()
	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, err = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: test\r\nExpect:\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 200 || string(body) != "ok" || <-selections != DownloadPacingBypassedExpect {
		t.Fatalf("response %d, %q, %v", resp.StatusCode, body, err)
	}
}

func TestDownloadPacingBypassPreservesCompressionExpectBehavior(t *testing.T) {
	for _, paced := range []bool{false, true} {
		t.Run(map[bool]string{false: "compression-only", true: "bypassed"}[paced], func(t *testing.T) {
			compress, err := NewCompression(CompressionOptions{Encoders: []string{"gzip"}, Types: []string{"*"}})
			if err != nil {
				t.Fatal(err)
			}
			handler := compress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = r.Body.Read(make([]byte, 1))
			}))
			selections := make(chan DownloadPacingSelection, 1)
			if paced {
				b := pacingBudget(t, 10, 0)
				b.Close()
				mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
					WriteTimeout: time.Second,
					OnSelection:  func(s DownloadPacingSelection) { selections <- s },
				})
				if err != nil {
					t.Fatal(err)
				}
				handler = mw(handler)
			}
			server := httptest.NewServer(handler)
			defer server.Close()
			conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatal(err)
			}
			_, err = io.WriteString(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 1\r\nExpect: 100-continue\r\nAccept-Encoding: gzip\r\n\r\n")
			if err != nil {
				t.Fatal(err)
			}
			reader := bufio.NewReader(conn)
			resp, err := http.ReadResponse(reader, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusContinue {
				t.Fatalf("existing interim status = %d", resp.StatusCode)
			}
			if paced && <-selections != DownloadPacingBypassedExpect {
				t.Fatal("Expect request was not reported as bypassed")
			}
			if _, err := io.WriteString(conn, "x"); err != nil {
				t.Fatal(err)
			}
			resp, err = http.ReadResponse(reader, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("final status = %d", resp.StatusCode)
			}
		})
	}
}

type pacingRequestFraming struct {
	proto     int
	length    int64
	stream    bool
	hasLength bool
}

func pacingFraming(r *http.Request) pacingRequestFraming {
	_, hasLength := r.Header["Content-Length"]
	return pacingRequestFraming{r.ProtoMajor, r.ContentLength, r.Body != nil && r.Body != http.NoBody, hasLength}
}

func TestDownloadPacingHTTP2BodylessSelected(t *testing.T) {
	b := pacingBudget(t, downloadbudget.MaxChunk, 0)
	selections := make(chan DownloadPacingSelection, 1)
	framing := make(chan pacingRequestFraming, 1)
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: time.Second,
		OnSelection:  func(s DownloadPacingSelection) { selections <- s },
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		framing <- pacingFraming(r)
		_, _ = w.Write([]byte("hello"))
	})))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	resp, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.ProtoMajor != 2 || string(body) != "hello" {
		t.Fatalf("response %s, %q, %v", resp.Proto, body, err)
	}
	if got, f := <-selections, <-framing; got != DownloadPacingSelected || f.proto != 2 || f.length != 0 || !f.stream || f.hasLength {
		t.Fatalf("selection %v, framing %+v", got, f)
	}
	if snapshot := b.Snapshot(); snapshot.Outstanding != 0 || snapshot.AvailableBytes < downloadbudget.MaxChunk-5 || snapshot.AvailableBytes > downloadbudget.MaxChunk-4 {
		t.Fatalf("body not charged: %+v", snapshot)
	}
}

func TestDownloadPacingHTTP2RequestBodySelection(t *testing.T) {
	for _, tc := range []struct {
		name      string
		length    string
		endStream bool
	}{
		{name: "unknown-length-open"},
		{name: "declared-zero-open", length: "0"},
		{name: "declared-zero-ended", length: "0", endStream: true},
		{name: "declared-body-open", length: "3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := pacingBudget(t, downloadbudget.MaxChunk, 0)
			defer b.Close()
			selections := make(chan DownloadPacingSelection, 1)
			framing := make(chan pacingRequestFraming, 1)
			writes := make(chan error, 1)
			mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
				WriteTimeout: time.Second,
				OnSelection:  func(s DownloadPacingSelection) { selections <- s },
			})
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewUnstartedServer(mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				framing <- pacingFraming(r)
				_, err := w.Write([]byte("ok"))
				writes <- err
			})))
			server.EnableHTTP2 = true
			server.StartTLS()
			defer server.Close()
			cfg := server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
			cfg.NextProtos = []string{"h2"}
			conn, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", server.Listener.Addr().String(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(conn, http2.ClientPreface); err != nil {
				t.Fatal(err)
			}
			framer := http2.NewFramer(conn, conn)
			if err := framer.WriteSettings(); err != nil {
				t.Fatal(err)
			}
			var headers bytes.Buffer
			encoder := hpack.NewEncoder(&headers)
			fields := []hpack.HeaderField{{Name: ":method", Value: "GET"}, {Name: ":scheme", Value: "https"},
				{Name: ":authority", Value: "test"}, {Name: ":path", Value: "/"}}
			if tc.length != "" {
				fields = append(fields, hpack.HeaderField{Name: "content-length", Value: tc.length})
			}
			for _, field := range fields {
				if err := encoder.WriteField(field); err != nil {
					t.Fatal(err)
				}
			}
			if err := framer.WriteHeaders(http2.HeadersFrameParam{
				StreamID: 1, BlockFragment: headers.Bytes(), EndHeaders: true, EndStream: tc.endStream,
			}); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-selections:
				var f pacingRequestFraming
				select {
				case f = <-framing:
				case <-time.After(2 * time.Second):
					t.Fatal("request did not reach the handler")
				}
				wantLength := int64(-1)
				if tc.length != "" {
					wantLength, err = strconv.ParseInt(tc.length, 10, 64)
					if err != nil {
						t.Fatal(err)
					}
				}
				if got != DownloadPacingSelected || f.proto != 2 || f.length != wantLength || !f.stream || f.hasLength != (tc.length != "") {
					t.Fatalf("selection %v, framing %+v", got, f)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("HTTP/2 request was not handled")
			}
			var body []byte
			for {
				frame, err := framer.ReadFrame()
				if err != nil {
					t.Fatalf("read response: %v", err)
				}
				if data, ok := frame.(*http2.DataFrame); ok && data.StreamID == 1 {
					body = append(body, data.Data()...)
					if data.StreamEnded() {
						break
					}
				}
			}
			if string(body) != "ok" {
				t.Fatalf("response = %q", body)
			}
			select {
			case err := <-writes:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("response write did not finish")
			}
			if snapshot := b.Snapshot(); snapshot.Outstanding != 0 || snapshot.AvailableBytes >= downloadbudget.MaxChunk {
				t.Fatalf("response did not spend the shared budget: %+v", snapshot)
			}
		})
	}
}

func TestDownloadPacingHTTP2ExpectContinue(t *testing.T) {
	b := pacingBudget(t, downloadbudget.MaxChunk, 1)
	defer b.Close()
	selections := make(chan DownloadPacingSelection, 1)
	result := make(chan error, 1)
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: time.Second, OnSelection: func(s DownloadPacingSelection) { selections <- s },
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err == nil && string(body) != "hello" {
			err = fmt.Errorf("request body = %q", body)
		}
		if err == nil {
			_, err = w.Write([]byte("done"))
		}
		result <- err
	})))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	cfg := server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	cfg.NextProtos = []string{"h2"}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", server.Listener.Addr().String(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, http2.ClientPreface); err != nil {
		t.Fatal(err)
	}
	framer := http2.NewFramer(conn, conn)
	framer.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
	if err := framer.WriteSettings(); err != nil {
		t.Fatal(err)
	}
	var headers bytes.Buffer
	encoder := hpack.NewEncoder(&headers)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: "POST"}, {Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "test"}, {Name: ":path", Value: "/"},
		{Name: "content-length", Value: "5"}, {Name: "expect", Value: "100-continue"},
	} {
		if err := encoder.WriteField(field); err != nil {
			t.Fatal(err)
		}
	}
	if err := framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: headers.Bytes(), EndHeaders: true,
	}); err != nil {
		t.Fatal(err)
	}
	var interim, final bool
	var body []byte
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}
		switch f := frame.(type) {
		case *http2.MetaHeadersFrame:
			if f.StreamID != 1 {
				continue
			}
			switch f.PseudoValue("status") {
			case "100":
				if interim || final {
					t.Fatal("unexpected duplicate or late 100 response")
				}
				interim = true
				if err := framer.WriteData(1, true, []byte("hello")); err != nil {
					t.Fatal(err)
				}
			case "200":
				final = true
			default:
				t.Fatalf("unexpected status %q", f.PseudoValue("status"))
			}
		case *http2.DataFrame:
			if f.StreamID != 1 {
				continue
			}
			body = append(body, f.Data()...)
			if f.StreamEnded() {
				if !interim || !final || string(body) != "done" {
					t.Fatalf("interim %t, final %t, body %q", interim, final, body)
				}
				select {
				case selection := <-selections:
					if selection != DownloadPacingSelected {
						t.Fatalf("selection = %v", selection)
					}
				case <-time.After(time.Second):
					t.Fatal("selection was not reported")
				}
				select {
				case err := <-result:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(time.Second):
					t.Fatal("handler did not finish")
				}
				if snapshot := b.Snapshot(); snapshot.Outstanding != 0 || snapshot.AvailableBytes >= downloadbudget.MaxChunk {
					t.Fatalf("response was not charged: %+v", snapshot)
				}
				return
			}
		}
	}
}

func TestDownloadPacingHTTP2ExpectEarlyCompressedResponse(t *testing.T) {
	start := time.Now()
	b := pacingBudget(t, downloadbudget.MaxChunk, 1)
	defer b.Close()
	selections := make(chan DownloadPacingSelection, 1)
	finished := make(chan struct{})
	compress, err := NewCompression(CompressionOptions{Encoders: []string{"gzip"}, Types: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: time.Second, OnSelection: func(s DownloadPacingSelection) { selections <- s },
	})
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Repeat("early response ", 100)
	handler := mw(compress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, text)
	})))
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		handler.ServeHTTP(w, r)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	reader, writer := io.Pipe()
	defer writer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	continued := make(chan struct{}, 1)
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		Got100Continue: func() {
			select {
			case continued <- struct{}{}:
			default:
			}
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Expect", "100-continue")
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	encoded, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.ProtoMajor != 2 || resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("response: %s %d encoding %q", resp.Proto, resp.StatusCode, resp.Header.Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if err := zr.Close(); err != nil {
		t.Fatal(err)
	}
	if string(decoded) != text {
		t.Fatalf("decoded body = %q", decoded)
	}
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-continued:
		t.Fatal("received 100 Continue for an unread request body")
	default:
	}
	if selection := <-selections; selection != DownloadPacingSelected {
		t.Fatalf("selection = %v", selection)
	}
	expected := downloadbudget.MaxChunk - int64(len(encoded))
	allowance := int64(time.Since(start)/time.Second) + 1
	if snapshot := b.Snapshot(); snapshot.Outstanding != 0 || snapshot.AvailableBytes < expected || snapshot.AvailableBytes > expected+allowance {
		t.Fatalf("encoded response was not charged: %d bytes, %+v", len(encoded), snapshot)
	}
}

func TestDownloadPacingRouteCompatibilityConfiguration(t *testing.T) {
	b := pacingBudget(t, downloadbudget.MaxChunk, 1)
	defer b.Close()
	callback := func(*http.Request) bool { return true }
	for _, tc := range []struct {
		name                string
		eligible, supported func(*http.Request) bool
		wantErr             bool
	}{
		{"unscoped", nil, nil, false},
		{"missing-support", callback, nil, true},
		{"missing-scope", nil, callback, true},
		{"paired", callback, callback, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DownloadPacing(b, DownloadPacingOptions{
				WaitTimeout: time.Second, WriteTimeout: time.Second,
				OnSelection:   func(DownloadPacingSelection) {},
				RouteEligible: tc.eligible, RouteSupported: tc.supported,
			})
			if (err != nil) != tc.wantErr || (err != nil && !errors.Is(err, downloadbudget.ErrInvalid)) {
				t.Fatalf("error = %v, want invalid = %t", err, tc.wantErr)
			}
		})
	}
}

func TestDownloadPacingEligibleRouteFailsClosed(t *testing.T) {
	b := pacingBudget(t, downloadbudget.MaxChunk, 1)
	defer b.Close()
	selections := make(chan DownloadPacingSelection, 1)
	mw, err := DownloadPacing(b, DownloadPacingOptions{
		WaitTimeout: 2 * time.Second, WriteTimeout: time.Second,
		RouteEligible:  func(r *http.Request) bool { return r.URL.Path == "/download" || r.URL.Path == "/unsupported" },
		RouteSupported: func(r *http.Request) bool { return r.URL.Path != "/unsupported" && r.URL.Path != "/other" },
		OnSelection:    func(s DownloadPacingSelection) { selections <- s },
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ordinary"))
	})))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	client := server.Client()
	client.Timeout = 3 * time.Second
	for _, tc := range []struct {
		name, method, path, header, value string
		status                            int
		selection                         DownloadPacingSelection
		body                              string
	}{
		{"normal", http.MethodGet, "/download", "", "", http.StatusOK, DownloadPacingSelected, "ordinary"},
		{"grpc-header", http.MethodGet, "/download", "Content-Type", "application/grpc", http.StatusServiceUnavailable, DownloadPacingRejectedUnsupportedRequest, ""},
		{"unrecognized-expect", http.MethodGet, "/download", "Expect", "other", http.StatusServiceUnavailable, DownloadPacingRejectedUnsupportedRequest, ""},
		{"head-expect", http.MethodHead, "/download", "Expect", "other", http.StatusOK, DownloadPacingBypassedHEAD, ""},
		{"head-grpc", http.MethodHead, "/download", "Content-Type", "application/grpc", http.StatusOK, DownloadPacingBypassedHEAD, ""},
		{"excluded-route", http.MethodGet, "/other", "Content-Type", "application/grpc", http.StatusOK, DownloadPacingBypassedScope, "ordinary"},
		{"unsupported-route", http.MethodGet, "/unsupported", "", "", http.StatusServiceUnavailable, DownloadPacingRejectedUnsupportedRoute, ""},
		{"unsupported-head", http.MethodHead, "/unsupported", "", "", http.StatusOK, DownloadPacingBypassedHEAD, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, server.URL+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.header != "" {
				req.Header.Set(tc.header, tc.value)
			}
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, readErr := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if readErr != nil || res.ProtoMajor != 2 || res.StatusCode != tc.status || string(body) != tc.body {
				t.Fatalf("response: %s %d %q, error %v", res.Proto, res.StatusCode, body, readErr)
			}
			select {
			case got := <-selections:
				if got != tc.selection {
					t.Fatalf("selection = %v, want %v", got, tc.selection)
				}
			case <-time.After(time.Second):
				t.Fatal("selection was not reported")
			}
		})
	}
}

func TestDownloadPacingEligibleHeadUpgradeFailsClosed(t *testing.T) {
	b := pacingBudget(t, downloadbudget.MaxChunk, 1)
	defer b.Close()
	var selection DownloadPacingSelection
	mw, err := DownloadPacing(b, DownloadPacingOptions{
		WaitTimeout: time.Second, WriteTimeout: time.Second,
		RouteEligible:  func(*http.Request) bool { return true },
		RouteSupported: func(*http.Request) bool { return true },
		OnSelection:    func(s DownloadPacingSelection) { selection = s },
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodHead, "/", nil)
	req.Header.Set("Expect", "other")
	req.Header.Set("Upgrade", "websocket")
	rec := httptest.NewRecorder()
	mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("unsupported upgrade reached handler")
	})).ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || selection != DownloadPacingRejectedUnsupportedRequest {
		t.Fatalf("status %d, selection %v", rec.Code, selection)
	}
}

func TestDownloadPacingEligibleUnknownProtocolFailsClosed(t *testing.T) {
	b := pacingBudget(t, downloadbudget.MaxChunk, 1)
	defer b.Close()
	for _, tc := range []struct {
		name, method, proto string
		major, minor        int
	}{
		{"future-get", http.MethodGet, "HTTP/4.0", 4, 0},
		{"future-head", http.MethodHead, "HTTP/4.0", 4, 0},
		{"mismatched-h2", http.MethodGet, "HTTP/1.1", 2, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var selection DownloadPacingSelection
			mw, err := DownloadPacing(b, DownloadPacingOptions{
				WaitTimeout: time.Second, WriteTimeout: time.Second,
				RouteEligible:  func(*http.Request) bool { return true },
				RouteSupported: func(*http.Request) bool { return true },
				OnSelection:    func(s DownloadPacingSelection) { selection = s },
			})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(tc.method, "/", nil)
			req.Proto, req.ProtoMajor, req.ProtoMinor = tc.proto, tc.major, tc.minor
			rec := httptest.NewRecorder()
			mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Error("unsupported protocol reached handler")
			})).ServeHTTP(rec, req)
			if rec.Code != http.StatusServiceUnavailable || selection != DownloadPacingRejectedUnsupportedRequest {
				t.Fatalf("status %d, selection %v", rec.Code, selection)
			}
		})
	}
}

type pacingBlockingHijackWriter struct {
	*pacingBlockingFlushWriter
	conn    net.Conn
	succeed bool
}

func (w *pacingBlockingHijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	_ = w.FlushError()
	if w.succeed {
		return w.conn, bufio.NewReadWriter(bufio.NewReader(w.conn), bufio.NewWriter(w.conn)), nil
	}
	return nil, nil, os.ErrDeadlineExceeded
}

func TestDownloadPacingHijackTimeoutAndCancellation(t *testing.T) {
	for _, cancelRequest := range []bool{false, true} {
		t.Run(map[bool]string{false: "timeout", true: "cancellation"}[cancelRequest], func(t *testing.T) {
			raw := &pacingBlockingFlushWriter{
				pacingTestWriter: pacingWriter(), changed: make(chan struct{}, 1), started: make(chan struct{}),
			}
			w := &pacingBlockingHijackWriter{pacingBlockingFlushWriter: raw}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if cancelRequest {
				go func() { <-raw.started; cancel() }()
			}
			mw, err := DownloadPacing(pacingBudget(t, 10, 0), DownloadPacingOptions{WaitTimeout: 2 * time.Second,
				WriteTimeout: 40 * time.Millisecond, OnSelection: ignorePacingSelection,
			})
			if err != nil {
				t.Fatal(err)
			}
			var hijackErr error
			h := mw(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
				rw.WriteHeader(http.StatusAccepted)
				_, _, hijackErr = http.NewResponseController(rw).Hijack()
			}))
			start := time.Now()
			mustAbort(t, func() { h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil).WithContext(ctx)) })
			if hijackErr == nil || time.Since(start) > time.Second || len(w.statuses) != 1 || w.statuses[0] != 202 {
				t.Fatalf("hijack error %v, duration %v, statuses %v", hijackErr, time.Since(start), w.statuses)
			}
		})
	}
}

func TestDownloadPacingLateHijackClosesTransferredConnection(t *testing.T) {
	conn, peer := net.Pipe()
	defer peer.Close()
	if err := peer.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	raw := &pacingBlockingFlushWriter{
		pacingTestWriter: pacingWriter(), changed: make(chan struct{}, 1), started: make(chan struct{}),
	}
	w := &pacingBlockingHijackWriter{pacingBlockingFlushWriter: raw, conn: conn, succeed: true}
	mw, err := DownloadPacing(pacingBudget(t, 10, 0), DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: 30 * time.Millisecond, OnSelection: ignorePacingSelection,
	})
	if err != nil {
		t.Fatal(err)
	}
	var hijackErr error
	h := mw(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		got, _, err := http.NewResponseController(rw).Hijack()
		if got != nil {
			t.Error("timed-out hijack returned a connection")
		}
		hijackErr = err
	}))
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if !errors.Is(hijackErr, context.DeadlineExceeded) {
		t.Fatalf("hijack error = %v", hijackErr)
	}
	if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("transferred connection was not closed: %v", err)
	}
}

func TestDownloadPacingHijackDoesNotRestoreDeadlineAfterTransfer(t *testing.T) {
	conn, peer := net.Pipe()
	defer conn.Close()
	defer peer.Close()
	raw := pacingWriter()
	var deadlines []time.Time
	raw.deadline = func(d time.Time) error { deadlines = append(deadlines, d); return nil }
	w := &pacingHijackWriter{pacingTestWriter: raw, conn: conn}
	h := pacingHandler(t, pacingBudget(t, 10, 0), http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		got, _, err := http.NewResponseController(rw).Hijack()
		if err != nil || got != conn {
			t.Errorf("hijack = %v, %v", got, err)
		}
	}))
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if len(deadlines) != 1 || deadlines[0].IsZero() || len(w.statuses) != 0 {
		t.Fatalf("deadlines %v, statuses %v", deadlines, w.statuses)
	}
}

func TestDownloadPacingHTTP1HijackDeadline(t *testing.T) {
	result := make(chan error, 1)
	mw, err := DownloadPacing(pacingBudget(t, 10, 0), DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: 100 * time.Millisecond, OnSelection: ignorePacingSelection,
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Large", strings.Repeat("x", 8<<20))
		w.WriteHeader(http.StatusAccepted)
		conn, _, err := http.NewResponseController(w).Hijack()
		if conn != nil {
			conn.Close()
		}
		result <- err
	})))
	defer server.Close()
	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if tcp, ok := conn.(*net.TCPConn); ok {
		if err := tcp.SetReadBuffer(1024); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: test\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("blocked hijack unexpectedly succeeded")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("hijack remained blocked past its write deadline")
	}
}

func TestDownloadPacingHTTP1HeadWriteDeadline(t *testing.T) {
	result := make(chan error, 1)
	mw, err := DownloadPacing(pacingBudget(t, 10, 0), DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: 100 * time.Millisecond, OnSelection: ignorePacingSelection,
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Large", strings.Repeat("x", 8<<20))
		_, err := w.Write([]byte(strings.Repeat("x", 8192)))
		result <- err
	})))
	server.Config.WriteTimeout = 100 * time.Millisecond
	server.Start()
	defer server.Close()
	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if tcp, ok := conn.(*net.TCPConn); ok {
		if err := tcp.SetReadBuffer(1024); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := io.WriteString(conn, "HEAD / HTTP/1.1\r\nHost: test\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-result:
	case <-time.After(3 * time.Second):
		t.Fatal("HEAD write remained blocked past its write deadline")
	}
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodHead})
	if err == nil {
		response.Body.Close()
		t.Fatal("client received complete headers despite the stalled write")
	}
}

type pacingNoDeadlineHijacker struct {
	http.ResponseWriter
	called bool
}

func (w *pacingNoDeadlineHijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.called = true
	return nil, nil, nil
}

func TestDownloadPacingHijackWithoutDeadlineFailsClosed(t *testing.T) {
	recorder := httptest.NewRecorder()
	w := &pacingNoDeadlineHijacker{ResponseWriter: recorder}
	var hijackErr error
	h := pacingHandler(t, pacingBudget(t, 10, 0), http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		_, _, hijackErr = http.NewResponseController(rw).Hijack()
	}))
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if !errors.Is(hijackErr, http.ErrNotSupported) || w.called || recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("hijack error %v, called %t, status %d", hijackErr, w.called, recorder.Code)
	}
}

func TestDownloadPacingCancelledHijackClosesTransferredConnection(t *testing.T) {
	conn, peer := net.Pipe()
	defer peer.Close()
	if err := peer.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	raw := &pacingBlockingFlushWriter{
		pacingTestWriter: pacingWriter(), changed: make(chan struct{}, 1), started: make(chan struct{}),
	}
	w := &pacingBlockingHijackWriter{pacingBlockingFlushWriter: raw, conn: conn, succeed: true}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { <-raw.started; cancel() }()
	var hijackErr error
	h := pacingHandler(t, pacingBudget(t, 10, 0), http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		got, _, err := http.NewResponseController(rw).Hijack()
		if got != nil {
			t.Error("cancelled hijack returned a connection")
		}
		hijackErr = err
	}))
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil).WithContext(ctx))
	if !errors.Is(hijackErr, context.Canceled) {
		t.Fatalf("hijack error = %v", hijackErr)
	}
	if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("transferred connection was not closed: %v", err)
	}
}
