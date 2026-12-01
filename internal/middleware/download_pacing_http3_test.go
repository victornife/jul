// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build http3

package middleware

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"

	"jul/internal/config"
	"jul/internal/downloadbudget"
)

func pacingHTTP3Server(t *testing.T, handler http.Handler) (*http.Client, string) {
	t.Helper()
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(certs.Close)
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = packet.Close() })
	server := &http3.Server{TLSConfig: certs.TLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(NewRecorder(w).Writer(), r)
	})}
	served := make(chan struct{})
	go func() { defer close(served); _ = server.Serve(packet) }()
	t.Cleanup(func() { _ = server.Close(); <-served })
	transport := &http3.Transport{
		TLSClientConfig:    certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone(),
		DisableCompression: true,
	}
	t.Cleanup(func() { _ = transport.Close() })
	return &http.Client{Transport: transport, Timeout: 3 * time.Second}, "https://" + packet.LocalAddr().String()
}

func TestDownloadPacingHTTP3ActiveBurstReduction(t *testing.T) {
	testDownloadPacingActiveBurstReduction(t, 3, pacingHTTP3Server)
}

func TestDownloadPacingHTTP3HeaderTransparency(t *testing.T) {
	handler, b, selections := pacingComparisonHandler(t, false)
	client, url := pacingHTTP3Server(t, handler)
	comparePacingHTTPResponses(t, client, url, 3, b, selections)
}

func TestDownloadPacingHTTP3HeaderFailures(t *testing.T) {
	client, url := pacingHTTP3Server(t, pacingFailureHandler(t))
	checkPacingFailureHTTP(t, client, url, 3)
}

func TestDownloadPacingHTTP3PreservesKnownWriteDeadline(t *testing.T) {
	const burst = int64(4096)
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 2, Burst: burst}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	grant, err := budget.Acquire(context.Background(), burst)
	if err != nil {
		t.Fatal(err)
	}
	if err := grant.Settle(burst - 1); err != nil {
		t.Fatal(err)
	}
	type result struct {
		err     error
		elapsed time.Duration
	}
	results := make(chan result, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deadline := time.Now().Add(100 * time.Millisecond)
		if err := http.NewResponseController(w).SetWriteDeadline(deadline); err != nil {
			results <- result{err: err}
			return
		}
		mw, err := DownloadPacing(budget, DownloadPacingOptions{
			WaitTimeout: 2 * time.Second, WriteTimeout: time.Second, AbsoluteDeadline: deadline,
			PreserveServerDeadline: true, OnSelection: ignorePacingSelection,
			HTTP3Eligible: func(*http.Request) bool { return true },
			HTTP3Contract: &DownloadPacingHTTP3Contract{ConfiguredBurst: burst},
		})
		if err != nil {
			results <- result{err: err}
			return
		}
		mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if _, err := w.Write([]byte("a")); err != nil {
				results <- result{err: err}
				return
			}
			start := time.Now()
			_, err := w.Write([]byte("b"))
			results <- result{err: err, elapsed: time.Since(start)}
		})).ServeHTTP(w, r)
	})
	client, url := pacingHTTP3Server(t, handler)
	done := make(chan struct{})
	go func() {
		defer close(done)
		res, _ := client.Get(url)
		if res != nil {
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
		}
	}()
	select {
	case got := <-results:
		if !errors.Is(got.err, context.DeadlineExceeded) || got.elapsed >= 400*time.Millisecond {
			t.Fatalf("write error %v, elapsed %v", got.err, got.elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("write did not stop at the known deadline")
	}
	<-done
}

func TestDownloadPacingHTTP3FirstGrantSniffTransparency(t *testing.T) {
	for _, burst := range []int64{4096, 8192} {
		t.Run(strconv.FormatInt(burst, 10), func(t *testing.T) {
			for _, mode := range []string{"plain", "explicit-status", "outer-single-encoding", "outer-multiple-encodings"} {
				t.Run(mode, func(t *testing.T) {
					b, err := downloadbudget.New(downloadbudget.Policy{Rate: downloadbudget.MaxRate, Burst: burst}, 1, 1)
					if err != nil {
						t.Fatal(err)
					}
					selections := make(chan DownloadPacingSelection, 2)
					mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
						WriteTimeout: time.Second, OnSelection: func(s DownloadPacingSelection) { selections <- s },
						HTTP3Eligible: func(r *http.Request) bool { return r.URL.Path == "/paced" },
						HTTP3Contract: &DownloadPacingHTTP3Contract{ConfiguredBurst: burst},
					})
					if err != nil {
						t.Fatal(err)
					}
					body := strings.Repeat(" ", 180) + "<!DOCTYPE html>" + strings.Repeat("x", 8192)
					var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						if mode == "explicit-status" {
							w.WriteHeader(http.StatusOK)
						}
						_, _ = io.WriteString(w, body)
					})
					if mode == "outer-single-encoding" || mode == "outer-multiple-encodings" {
						empty, encoding := "", "gzip"
						ops := []config.ResponseHeaderOp{{Op: "add", Name: "Content-Encoding", Value: &encoding}}
						if mode == "outer-multiple-encodings" {
							ops = append([]config.ResponseHeaderOp{{Op: "add", Name: "Content-Encoding", Value: &empty}}, ops...)
						}
						handler = ResponsePolicy(ops, nil)(handler)
					}
					handler = mw(handler)
					client, url := pacingHTTP3Server(t, handler)
					var types [2]string
					for i, path := range []string{"/raw", "/paced"} {
						response, err := client.Get(url + path)
						if err != nil {
							t.Fatal(err)
						}
						data, err := io.ReadAll(response.Body)
						response.Body.Close()
						if err != nil || string(data) != body || response.ProtoMajor != 3 {
							t.Fatalf("%s response length %d, error %v", path, len(data), err)
						}
						selection := <-selections
						if (path == "/paced") != (selection == DownloadPacingSelected) {
							t.Fatalf("%s selection %v", path, selection)
						}
						if mode == "outer-multiple-encodings" {
							values := response.Header.Values("Content-Encoding")
							if len(values) != 2 || values[0] != "" || values[1] != "gzip" {
								t.Fatalf("%s encodings %q", path, values)
							}
						} else if mode == "outer-single-encoding" && response.Header.Get("Content-Encoding") != "gzip" {
							t.Fatalf("%s encoding %q", path, response.Header.Get("Content-Encoding"))
						}
						types[i] = response.Header.Get("Content-Type")
					}
					if types[0] != types[1] {
						t.Fatalf("unpaced Content-Type %q, paced %q", types[0], types[1])
					}
				})
			}
		})
	}
}

func TestDownloadPacingHTTP3SerializationBoundary(t *testing.T) {
	for _, before := range []int{0, 1, 4095, 4096} {
		for _, flush := range []bool{false, true} {
			for _, explicit := range []bool{false, true} {
				name := fmt.Sprintf("before-%d-flush-%t-explicit-%t", before, flush, explicit)
				t.Run(name, func(t *testing.T) {
					b, err := downloadbudget.New(downloadbudget.Policy{Rate: downloadbudget.MaxRate, Burst: 4096}, 4, 1)
					if err != nil {
						t.Fatal(err)
					}
					mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
						WriteTimeout: time.Second, OnSelection: ignorePacingSelection,
						HTTP3Eligible: func(r *http.Request) bool { return r.URL.Path == "/paced" },
						HTTP3Contract: &DownloadPacingHTTP3Contract{ConfiguredBurst: 4096},
					})
					if err != nil {
						t.Fatal(err)
					}
					first := strings.Repeat(" ", before)
					last := "<!DOCTYPE html>" + strings.Repeat("x", 8192)
					client, url := pacingHTTP3Server(t, mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						if explicit {
							w.WriteHeader(http.StatusAccepted)
						}
						if before > 0 {
							split := before / 2
							if split > 0 {
								_, _ = io.WriteString(w, first[:split])
							}
							_, _ = io.WriteString(w, first[split:])
						}
						if flush {
							_ = http.NewResponseController(w).Flush()
						}
						_, _ = io.WriteString(w, last)
					})))
					var reference pacingHTTPObservation
					for _, path := range []string{"/raw", "/paced"} {
						response, err := client.Get(url + path)
						if err != nil {
							t.Fatal(err)
						}
						body, err := io.ReadAll(response.Body)
						response.Body.Close()
						if err != nil {
							t.Fatal(err)
						}
						got := pacingHTTPObservation{status: response.StatusCode, protocol: response.ProtoMajor,
							headers: http.Header{"Content-Type": response.Header.Values("Content-Type")}, body: string(body)}
						if path == "/raw" {
							reference = got
						} else if !reflect.DeepEqual(got, reference) || got.body != first+last {
							t.Fatalf("paced %+v, raw %+v", got, reference)
						}
					}
				})
			}
		}
	}
}

func TestDownloadPacingHTTP3ContentLength(t *testing.T) {
	type writeResult struct {
		firstN, secondN int
		firstErr        bool
		secondErr       string
	}
	for _, tc := range []struct {
		name       string
		values     []string
		explicit   bool
		policy     bool
		lateChange bool
		prefix     bool
	}{
		{"implicit", []string{"5000"}, false, false, false, false},
		{"explicit", []string{"5000"}, true, false, false, false},
		{"policy", nil, false, true, false, false},
		{"late-change", []string{"5000"}, true, false, true, false},
		{"after-flush", []string{"5000"}, true, false, false, true},
		{"zero", []string{"0"}, false, false, false, false},
		{"invalid", []string{"invalid"}, false, false, false, false},
		{"multiple", []string{"5000", "8000"}, false, false, false, false},
		{"empty-first", []string{"", "5000"}, false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := downloadbudget.New(downloadbudget.Policy{Rate: downloadbudget.MaxRate, Burst: 4096}, 4, 1)
			if err != nil {
				t.Fatal(err)
			}
			mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
				WriteTimeout: time.Second, OnSelection: ignorePacingSelection,
				HTTP3Eligible: func(r *http.Request) bool { return r.URL.Path == "/paced" },
				HTTP3Contract: &DownloadPacingHTTP3Contract{ConfiguredBurst: 4096},
			})
			if err != nil {
				t.Fatal(err)
			}
			results := make(chan writeResult, 2)
			var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.values != nil {
					w.Header()["Content-Length"] = append([]string(nil), tc.values...)
				}
				if tc.explicit {
					w.WriteHeader(http.StatusOK)
				}
				if tc.prefix {
					_, _ = w.Write([]byte("prefix"))
					_ = http.NewResponseController(w).Flush()
				}
				if tc.lateChange {
					w.Header().Set("Content-Length", "10000")
				}
				size := 8192
				if tc.name == "zero" || tc.name == "invalid" || tc.name == "empty-first" {
					size = 4095
				}
				n, firstErr := w.Write(make([]byte, size))
				result := writeResult{firstN: n, firstErr: errors.Is(firstErr, http.ErrContentLength)}
				if firstErr != nil && !result.firstErr {
					result.secondErr = firstErr.Error()
				}
				if tc.lateChange {
					w.Header().Set("Content-Length", "5000")
				}
				if result.firstErr {
					length := 5000
					if tc.prefix {
						length -= len("prefix")
					} else if tc.name == "multiple" {
						length = 5
					} else if tc.name == "zero" {
						length = 0
					}
					var err error
					result.secondN, err = w.Write(make([]byte, length))
					if err != nil {
						result.secondErr = err.Error()
					}
				}
				results <- result
			})
			if tc.policy {
				value := "5000"
				handler = ResponsePolicy([]config.ResponseHeaderOp{{Op: "set", Name: "Content-Length", Value: &value}}, nil)(handler)
			}
			client, url := pacingHTTP3Server(t, mw(handler))
			var reference writeResult
			for _, path := range []string{"/raw", "/paced"} {
				response, requestErr := client.Get(url + path)
				var body []byte
				var bodyErr error
				if response != nil {
					body, bodyErr = io.ReadAll(response.Body)
					response.Body.Close()
				}
				got := <-results
				if tc.name == "implicit" || tc.name == "explicit" || tc.policy || tc.lateChange || tc.prefix {
					if requestErr != nil || bodyErr != nil || len(body) != 5000 ||
						(tc.prefix && string(body[:len("prefix")]) != "prefix") {
						t.Fatalf("%s response length %d, request error %v, body error %v", path, len(body), requestErr, bodyErr)
					}
				}
				if path == "/raw" {
					reference = got
				} else if got != reference {
					t.Fatalf("paced %+v, raw %+v", got, reference)
				}
			}
			if tc.name == "implicit" || tc.name == "explicit" || tc.policy || tc.lateChange || tc.prefix || tc.name == "multiple" || tc.name == "zero" {
				expected := 5000
				if tc.prefix {
					expected -= len("prefix")
				} else if tc.name == "multiple" {
					expected = 5
				} else if tc.name == "zero" {
					expected = 0
				}
				if !reference.firstErr || reference.firstN != 0 || reference.secondN != expected || reference.secondErr != "" {
					t.Fatalf("expected rejected then valid write: %+v", reference)
				}
			} else if reference.firstN != 4095 || reference.firstErr || reference.secondErr != "" {
				t.Fatalf("expected unrestricted write: %+v", reference)
			}
		})
	}
}

func TestDownloadPacingHTTP3ZeroLengthRejectsBeforeBudgetWait(t *testing.T) {
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: 4096}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	held, err := budget.Acquire(context.Background(), 4096)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := held.Settle(0); err != nil {
			t.Error(err)
		}
	})
	mw, err := DownloadPacing(budget, DownloadPacingOptions{
		WaitTimeout: time.Second, WriteTimeout: time.Second, OnSelection: ignorePacingSelection,
		HTTP3Eligible: func(*http.Request) bool { return true },
		HTTP3Contract: &DownloadPacingHTTP3Contract{ConfiguredBurst: 4096},
	})
	if err != nil {
		t.Fatal(err)
	}
	writes := make(chan error, 1)
	client, url := pacingHTTP3Server(t, mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "0")
		_, err := w.Write([]byte("x"))
		writes <- err
	})))
	response, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if err := <-writes; !errors.Is(err, http.ErrContentLength) {
		t.Fatalf("write error = %v, want ErrContentLength without a budget wait", err)
	}
	if snapshot := budget.Snapshot(); snapshot.Outstanding != 1 || snapshot.Waiters != 0 || snapshot.ReservedBytes != 4096 {
		t.Fatalf("unexpected budget state: %+v", snapshot)
	}
}

func TestDownloadPacingHTTP3CompressedOutput(t *testing.T) {
	b := pacingBudget(t, 1<<20, 1)
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: time.Second, OnSelection: ignorePacingSelection,
		HTTP3Eligible: func(r *http.Request) bool { return r.URL.Path == "/paced" },
		HTTP3Contract: &DownloadPacingHTTP3Contract{ConfiguredBurst: 1 << 20},
	})
	if err != nil {
		t.Fatal(err)
	}
	compression, err := NewCompression(CompressionOptions{Encoders: []string{"gzip"}, Types: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	body := make([]byte, 32768)
	_, _ = rand.New(rand.NewSource(42)).Read(body)
	handler := compression(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(body)
	}))
	client, url := pacingHTTP3Server(t, mw(handler))
	var reference []byte
	for _, path := range []string{"/raw", "/paced"} {
		before := b.Snapshot()
		start := time.Now()
		req, err := http.NewRequest("GET", url+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept-Encoding", "gzip")
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.Header.Get("Content-Encoding") != "gzip" || len(encoded) <= 4096 {
			t.Fatalf("%s encoded length %d, encoding %q, error %v",
				path, len(encoded), response.Header.Get("Content-Encoding"), err)
		}
		if path == "/raw" {
			reference = encoded
		} else {
			allowance := int64(time.Since(start)/time.Second) + 1
			after := b.Snapshot()
			if !bytes.Equal(encoded, reference) || after.Outstanding != 0 ||
				after.AvailableBytes > before.AvailableBytes-int64(len(encoded))+allowance {
				t.Fatalf("compressed output or accounting differs: before %+v after %+v", before, after)
			}
		}
		z, err := gzip.NewReader(bytes.NewReader(encoded))
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := io.ReadAll(z)
		z.Close()
		if err != nil || !bytes.Equal(decoded, body) {
			t.Fatalf("%s decompression: %v", path, err)
		}
	}
}

func TestDownloadPacingHTTP3ImplicitContentSniffing(t *testing.T) {
	b := pacingBudget(t, 100000, 1)
	selections := make(chan DownloadPacingSelection, 6)
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: time.Second, OnSelection: func(s DownloadPacingSelection) { selections <- s },
		HTTP3Eligible: func(r *http.Request) bool { return strings.HasPrefix(r.URL.Path, "/paced/") },
		HTTP3Contract: &DownloadPacingHTTP3Contract{ConfiguredBurst: 100000},
	})
	if err != nil {
		t.Fatal(err)
	}
	body := "<!DOCTYPE html>" + strings.Repeat("x", 8192)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/nil") {
			w.Header()["Content-Type"] = nil
		}
		if strings.HasSuffix(r.URL.Path, "/encoded") {
			w.Header().Set("Content-Encoding", "gzip")
		}
		_, _ = io.WriteString(w, body)
	}))
	client, url := pacingHTTP3Server(t, handler)
	for _, mode := range []string{"plain", "nil", "encoded"} {
		var reference string
		for _, prefix := range []string{"raw", "paced"} {
			response, err := client.Get(url + "/" + prefix + "/" + mode)
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil || string(data) != body || response.ProtoMajor != 3 {
				t.Fatalf("%s/%s response %q: %v", prefix, mode, data, err)
			}
			selection := <-selections
			if (prefix == "paced") != (selection == DownloadPacingSelected) {
				t.Fatalf("%s/%s selection: %v", prefix, mode, selection)
			}
			got := response.Header.Get("Content-Type")
			if prefix == "raw" {
				reference = got
			} else if got != reference {
				t.Fatalf("%s content type %q, raw %q", mode, got, reference)
			}
		}
		if reference != "" {
			t.Fatalf("%s unexpectedly sniffed: %q", mode, reference)
		}
	}
}

func TestDownloadPacingHTTP3HeadPreservesMetadata(t *testing.T) {
	b := pacingBudget(t, 4096, 0)
	b.Close()
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: time.Second, OnSelection: ignorePacingSelection,
		HTTP3Eligible: func(r *http.Request) bool { return r.URL.Path == "/paced" },
		HTTP3Contract: &DownloadPacingHTTP3Contract{ConfiguredBurst: 4096},
	})
	if err != nil {
		t.Fatal(err)
	}
	body := "<!DOCTYPE html>" + strings.Repeat("x", 8192)
	results := make(chan error, 2)
	client, url := pacingHTTP3Server(t, mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := io.WriteString(w, body)
		results <- err
	})))
	for _, path := range []string{"/raw", "/paced"} {
		response, err := client.Head(url + path)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || <-results != nil || len(data) != 0 || response.ContentLength != int64(len(body)) {
			t.Fatalf("%s HEAD length %d, type %q, body %q, error %v",
				path, response.ContentLength, response.Header.Get("Content-Type"), data, err)
		}
	}
}

func TestDownloadPacingHTTP3HeadContentLengthRecovery(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		for _, prefix := range []bool{false, true} {
			t.Run(fmt.Sprintf("explicit-%t-prefix-%t", explicit, prefix), func(t *testing.T) {
				b := pacingBudget(t, 4096, 0)
				b.Close()
				mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
					WriteTimeout: time.Second, OnSelection: ignorePacingSelection,
					HTTP3Eligible: func(r *http.Request) bool { return r.URL.Path == "/paced" },
					HTTP3Contract: &DownloadPacingHTTP3Contract{ConfiguredBurst: 4096},
				})
				if err != nil {
					t.Fatal(err)
				}
				type result struct {
					prefixN int
					badN    int
					badErr  bool
					goodN   int
					goodErr string
				}
				results := make(chan result, 2)
				client, url := pacingHTTP3Server(t, mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Length", "5")
					if explicit {
						w.WriteHeader(http.StatusOK)
					}
					var got result
					if prefix {
						got.prefixN, _ = w.Write([]byte("ab"))
					}
					var badErr error
					got.badN, badErr = w.Write([]byte("oversized"))
					got.badErr = errors.Is(badErr, http.ErrContentLength)
					valid := "hello"
					if prefix {
						valid = "llo"
					}
					var goodErr error
					got.goodN, goodErr = w.Write([]byte(valid))
					if goodErr != nil {
						got.goodErr = goodErr.Error()
					}
					results <- got
				})))
				var reference result
				for _, path := range []string{"/raw", "/paced"} {
					response, err := client.Head(url + path)
					if err != nil {
						t.Fatal(err)
					}
					data, err := io.ReadAll(response.Body)
					response.Body.Close()
					got := <-results
					if err != nil || len(data) != 0 || response.ContentLength != 5 {
						t.Fatalf("%s HEAD length %d, body %q, error %v", path, response.ContentLength, data, err)
					}
					if path == "/raw" {
						reference = got
					} else if got != reference {
						t.Fatalf("paced %+v, raw %+v", got, reference)
					}
				}
				want := result{badErr: true, goodN: 5}
				if prefix {
					want.prefixN, want.goodN = 2, 3
				}
				if reference != want {
					t.Fatalf("writes %+v, want %+v", reference, want)
				}
			})
		}
	}
}

func TestDownloadPacingHTTP3DisabledByDefault(t *testing.T) {
	b := pacingBudget(t, 10, 0)
	b.Close()
	selections := make(chan DownloadPacingSelection, 2)
	type observation struct {
		framing pacingRequestFraming
		body    string
		err     error
	}
	observations := make(chan observation, 2)
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: time.Second,
		OnSelection:  func(s DownloadPacingSelection) { selections <- s },
	})
	if err != nil {
		t.Fatal(err)
	}
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	defer certs.Close()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer packet.Close()
	server := &http3.Server{TLSConfig: certs.TLS, Handler: mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f := pacingFraming(r)
		body, err := io.ReadAll(r.Body)
		observations <- observation{f, string(body), err}
		_, _ = w.Write([]byte("ok"))
	}))}
	served := make(chan struct{})
	go func() { defer close(served); _ = server.Serve(packet) }()
	defer func() { _ = server.Close(); <-served }()
	transport := &http3.Transport{
		TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone(),
	}
	defer transport.Close()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	url := "https://" + packet.LocalAddr().String()

	for _, withBody := range []bool{false, true} {
		var body io.Reader
		var writer *io.PipeWriter
		if withBody {
			reader, pipeWriter := io.Pipe()
			body, writer = reader, pipeWriter
		}
		req, err := http.NewRequest("GET", url, body)
		if err != nil {
			t.Fatal(err)
		}
		if writer != nil {
			go func() { _, _ = io.WriteString(writer, "data"); _ = writer.Close() }()
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.ProtoMajor != 3 || string(data) != "ok" {
			t.Fatalf("response %s, %q, %v", resp.Proto, data, err)
		}
		selection, obs := <-selections, <-observations
		wantBody := ""
		if withBody {
			wantBody = "data"
		}
		if selection != DownloadPacingBypassedScope || obs.framing.proto != 3 ||
			obs.framing.length != -1 || !obs.framing.stream || obs.framing.hasLength ||
			obs.body != wantBody || obs.err != nil {
			t.Fatalf("selection %v, observation %+v", selection, obs)
		}
	}

}

type pacingHTTP3ConnKey struct{}

func TestDownloadPacingHTTP3IndependentUploadAndDownload(t *testing.T) {
	for _, declared := range []bool{false, true} {
		name := "unknown-length"
		if declared {
			name = "declared-length"
		}
		t.Run(name, func(t *testing.T) {
			testDownloadPacingHTTP3IndependentUploadAndDownload(t, declared)
		})
	}
}

func testDownloadPacingHTTP3IndependentUploadAndDownload(t *testing.T, declared bool) {
	t.Helper()
	const uploadResponse = "upload-response"
	const downloadResponse = "download-response"
	start := time.Now()
	b := pacingBudget(t, 4096, 1)
	selections := make(chan DownloadPacingSelection, 4)
	type observation struct {
		path    string
		conn    *quic.Conn
		framing pacingRequestFraming
		err     error
	}
	observations := make(chan observation, 4)
	release := make(chan struct{})
	uploadDone := make(chan struct{})
	mw, err := DownloadPacing(b, DownloadPacingOptions{WaitTimeout: 2 * time.Second,
		WriteTimeout: time.Second,
		OnSelection:  func(s DownloadPacingSelection) { selections <- s },
		HTTP3Eligible: func(r *http.Request) bool {
			return r.URL.Path != "/unscoped"
		},
		HTTP3Contract: &DownloadPacingHTTP3Contract{ConfiguredBurst: 4096},
	})
	if err != nil {
		t.Fatal(err)
	}
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	defer certs.Close()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer packet.Close()
	server := &http3.Server{
		TLSConfig: certs.TLS,
		ConnContext: func(ctx context.Context, conn *quic.Conn) context.Context {
			return context.WithValue(ctx, pacingHTTP3ConnKey{}, conn)
		},
		Handler: mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body := downloadResponse
			if r.URL.Path == "/upload" {
				body = uploadResponse
			}
			_, writeErr := io.WriteString(w, body)
			if writeErr == nil {
				writeErr = http.NewResponseController(w).Flush()
			}
			observations <- observation{r.URL.Path, r.Context().Value(pacingHTTP3ConnKey{}).(*quic.Conn), pacingFraming(r), writeErr}
			if r.URL.Path == "/upload" {
				defer close(uploadDone)
				select {
				case <-release:
				case <-r.Context().Done():
				}
			}
		})),
	}
	next := server.Handler
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(NewRecorder(w).Writer(), r)
	})
	served := make(chan struct{})
	go func() { defer close(served); _ = server.Serve(packet) }()
	defer func() { _ = server.Close(); <-served }()
	transport := &http3.Transport{
		TLSClientConfig: certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone(),
	}
	defer transport.Close()
	defer close(release)
	client := &http.Client{Transport: transport, Timeout: 4 * time.Second}
	url := "https://" + packet.LocalAddr().String()

	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	req, err := http.NewRequest(http.MethodPost, url+"/upload", reader)
	if err != nil {
		t.Fatal(err)
	}
	if declared {
		req.ContentLength = 100
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data := make([]byte, len(uploadResponse))
	if _, err := io.ReadFull(resp.Body, data); err != nil || string(data) != uploadResponse {
		t.Fatalf("upload response %q: %v", data, err)
	}
	upload := <-observations
	wantLength := int64(-1)
	if declared {
		wantLength = 100
	}
	if got := <-selections; got != DownloadPacingSelected || upload.err != nil ||
		upload.path != "/upload" || upload.framing.proto != 3 || upload.framing.length != wantLength ||
		upload.framing.hasLength != declared || !upload.framing.stream {
		t.Fatalf("upload selection %v, observation %+v", got, upload)
	}
	allowance := func() int64 { return int64(time.Since(start)/time.Second) + 1 }
	if s := b.Snapshot(); s.Outstanding != 0 || s.ReservedBytes != 0 ||
		s.AvailableBytes > 4096-int64(len(uploadResponse))+allowance() {
		t.Fatalf("stalled upload retained a grant or was not charged: %+v", s)
	}

	other, err := client.Get(url + "/download")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(other.Body)
	other.Body.Close()
	if err != nil || other.ProtoMajor != 3 || string(body) != downloadResponse {
		t.Fatalf("download response %s, %q: %v", other.Proto, body, err)
	}
	download := <-observations
	if got := <-selections; got != DownloadPacingSelected || download.err != nil ||
		download.conn != upload.conn || download.path != "/download" ||
		download.framing.length != -1 || !download.framing.stream {
		t.Fatalf("download selection %v, observation %+v", got, download)
	}
	select {
	case <-uploadDone:
		t.Fatal("upload handler completed before the independent download")
	default:
	}
	if s := b.Snapshot(); s.Outstanding != 0 || s.ReservedBytes != 0 ||
		s.AvailableBytes > 4096-int64(len(uploadResponse)+len(downloadResponse))+allowance() {
		t.Fatalf("independent download not charged or grant retained: %+v", s)
	}

	// A closed budget proves that bypassed routes are not accidentally shaped.
	b.Close()
	for _, tc := range []struct {
		path      string
		mediaType string
		expect    string
		want      DownloadPacingSelection
	}{
		{"/grpc", "application/grpc+proto", "", DownloadPacingBypassedGRPC},
		{"/unscoped", "", "", DownloadPacingBypassedScope},
		{"/expect", "", "100-continue", DownloadPacingBypassedExpect},
	} {
		req, err := http.NewRequest(http.MethodPost, url+tc.path, strings.NewReader(""))
		if err != nil {
			t.Fatal(err)
		}
		if tc.mediaType != "" {
			req.Header.Set("Content-Type", tc.mediaType)
		}
		if tc.expect != "" {
			req.Header.Set("Expect", tc.expect)
		}
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK || string(body) != downloadResponse {
			t.Fatalf("%s response %d, %q: %v", tc.path, response.StatusCode, body, err)
		}
		obs := <-observations
		if got := <-selections; got != tc.want || obs.err != nil || obs.path != tc.path || obs.conn != upload.conn {
			t.Fatalf("%s selection %v, observation %+v", tc.path, got, obs)
		}
	}
}
