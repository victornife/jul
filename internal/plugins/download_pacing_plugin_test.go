// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build wasmplugins

package plugins

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/handler"
	"jul/internal/middleware"
	"jul/internal/router"
)

type observedRequestBody struct {
	*strings.Reader
	reads int
}

func (b *observedRequestBody) Read(p []byte) (int, error) {
	b.reads++
	return b.Reader.Read(p)
}

func (b *observedRequestBody) Close() error { return nil }

func TestPacingFencePreventsPluginBodyRead(t *testing.T) {
	for _, abi := range bothABIs {
		t.Run(abi, func(t *testing.T) {
			manager, _ := v2Manager(t, nil)
			set := buildSet(t, manager, map[string]config.PluginConfig{
				"reader": bodyGuestConfig(abi, guestEcho),
			})
			body := &observedRequestBody{Reader: strings.NewReader(strings.Repeat("x", 8192))}
			request := httptest.NewRequest(http.MethodPost, "http://example.test/", body)
			refusals := 0
			request = request.WithContext(middleware.WithPacingPreBodyRefusal(
				request.Context(),
				func(w http.ResponseWriter, _ *http.Request) int {
					refusals++
					w.WriteHeader(http.StatusServiceUnavailable)
					return http.StatusServiceUnavailable
				},
			))
			response := httptest.NewRecorder()
			set.Middleware("reader")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, ok := middleware.PacingPreBodyAdmission(w, r); ok {
					t.Error("fenced request reached the action")
				}
			})).ServeHTTP(response, request)
			if response.Code != http.StatusServiceUnavailable || refusals != 1 || body.reads != 0 {
				t.Fatalf("status=%d refusals=%d reads=%d",
					response.Code, refusals, body.reads)
			}
		})
	}
}

func TestPacingPluginRefusalPreservesHeaderMiddlewareOrdering(t *testing.T) {
	for _, abi := range bothABIs {
		t.Run(abi, func(t *testing.T) {
			guest := hostGuest{
				abi: abi, fns: []hostFn{hfStatus, hfRespHdr},
				data: map[int32][]byte{
					64:  []byte("X-Plugin-Only"),
					128: []byte("discard"),
				},
				body: seq(
					call(1, 64, 13, 128, 7),
					call(0, http.StatusOK),
					i32c(0),
				),
			}
			manager, _ := v2Manager(t, nil)
			set := buildSet(t, manager, map[string]config.PluginConfig{"stop": guest.config()})
			downstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodOptions {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				w.Header().Set("WWW-Authenticate", "Bearer")
				w.WriteHeader(http.StatusUnauthorized)
			})
			handler := set.Middleware("stop")(downstream)

			for _, tc := range []struct {
				method string
				status int
			}{
				{http.MethodOptions, http.StatusNoContent},
				{http.MethodPut, http.StatusUnauthorized},
			} {
				request := httptest.NewRequest(tc.method, "http://example.test/", nil)
				request = request.WithContext(middleware.WithPacingPreBodyRefusal(
					request.Context(),
					func(w http.ResponseWriter, _ *http.Request) int {
						w.WriteHeader(http.StatusMethodNotAllowed)
						return http.StatusMethodNotAllowed
					},
				))
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if response.Code != tc.status {
					t.Fatalf("%s status=%d want=%d", tc.method, response.Code, tc.status)
				}
				if tc.status == http.StatusUnauthorized &&
					response.Header().Get("WWW-Authenticate") != "Bearer" {
					t.Fatal("authentication challenge was not preserved")
				}
				if response.Header().Get("X-Plugin-Only") != "" {
					t.Fatal("discarded plugin response header reached the ordinary refusal")
				}
			}
		})
	}
}

func TestDownloadPacingPluginGeneratedOverlongParity(t *testing.T) {
	page := filepath.Join(t.TempDir(), "error.html")
	if err := os.WriteFile(page, bytes.Repeat([]byte("x"), 160<<10), 0o600); err != nil {
		t.Fatal(err)
	}

	pages, err := handler.NewErrorPages(map[string]string{"404": page})
	if err != nil {
		t.Fatal(err)
	}
	length := fmt.Sprint(downloadbudget.MaxChunk + 1000)
	for _, abi := range bothABIs {
		t.Run(abi, func(t *testing.T) {
			guest := hostGuest{
				abi: abi, fns: []hostFn{hfRespHdr},
				data: map[int32][]byte{64: []byte("Content-Length"), 128: []byte(length)},
				body: seq(call(0, 64, 14, 128, int32(len(length))), i32c(1)),
			}
			manager, _ := v2Manager(t, nil)
			set := buildSet(t, manager, map[string]config.PluginConfig{"header": guest.config()})
			action := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				pages.Render(w, r, http.StatusNotFound)
			})
			var received [2]int
			for i, paced := range []bool{false, true} {
				budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: 1 << 20}, 8, 8)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(budget.Close)
				h := chainFor(set, action, "header")
				if paced {
					pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
						WaitTimeout: 2 * time.Second, WriteTimeout: 5 * time.Second,
						OnSelection: func(middleware.DownloadPacingSelection) {},
					})
					if err != nil {
						t.Fatal(err)
					}
					h = pacing(h)
				}
				server := httptest.NewUnstartedServer(h)
				t.Cleanup(server.Close)
				server.EnableHTTP2 = true
				server.StartTLS()
				response, err := server.Client().Get(server.URL)
				if err != nil {
					server.Close()
					t.Fatal(err)
				}
				body, readErr := io.ReadAll(response.Body)
				_ = response.Body.Close()
				server.Close()
				budget.Close()
				if response.ProtoMajor != 2 || response.StatusCode != http.StatusNotFound || readErr == nil {
					t.Fatalf("paced %t: protocol %s status %d bytes %d error %v",
						paced, response.Proto, response.StatusCode, len(body), readErr)
				}
				received[i] = len(body)
			}
			if received[0] != int(downloadbudget.MaxChunk)+1000 || received[1] != received[0] {
				t.Fatalf("malformed Content-Length delivery differed: unpaced %d bytes, paced %d bytes", received[0], received[1])
			}
		})
	}
}

func TestDownloadPacingPluginGeneratedOverlongParityByBudget(t *testing.T) {
	const declared = (4 << 20) + 1
	payload := bytes.Repeat([]byte("x"), 5<<20)
	length := fmt.Sprint(declared)

	type responseResult struct {
		status int
		body   []byte
		err    string
	}
	request := func(t *testing.T, handler http.Handler) responseResult {
		t.Helper()
		server := httptest.NewUnstartedServer(handler)
		server.EnableHTTP2 = true
		server.StartTLS()
		t.Cleanup(server.Close)
		response, err := server.Client().Get(server.URL)
		if err != nil {
			return responseResult{err: err.Error()}
		}
		body, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		message := ""
		if readErr != nil {
			message = readErr.Error()
		}
		return responseResult{status: response.StatusCode, body: body, err: message}
	}

	for _, abi := range bothABIs {
		guest := hostGuest{
			abi: abi, pages: 96,
			fns: []hostFn{hfRespHdr, hfWriteBody},
			data: map[int32][]byte{
				64:  []byte("Content-Length"),
				128: []byte(length),
				192: payload,
			},
			body: seq(
				call(0, 64, 14, 128, int32(len(length))),
				call(1, 192, int32(len(payload))),
				i32c(0),
			),
		}
		pluginManager, _ := v2Manager(t, nil)
		set := buildSet(t, pluginManager, map[string]config.PluginConfig{"stop": guest.config()})
		plugin := set.Middleware("stop")(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Error("short-circuited plugin reached the action")
		}))
		baseline := request(t, plugin)
		if len(baseline.body) != int(declared) || baseline.err == "" {
			t.Fatalf("%s native overlong response body=%d error=%q",
				abi, len(baseline.body), baseline.err)
		}

		for _, scope := range []string{"flat", "global", "named"} {
			t.Run(abi+"/"+scope, func(t *testing.T) {
				parent := downloadbudget.Policy{Rate: 20 << 20, Burst: 128 << 10}
				var (
					budget      downloadbudget.PacingBudget
					closeBudget func()
				)
				switch scope {
				case "flat":
					flat, err := downloadbudget.New(parent, 8, 8)
					if err != nil {
						t.Fatal(err)
					}
					budget, closeBudget = flat, flat.Close
				default:
					manager, err := downloadbudget.NewSubpoolManager(parent, 8, 8)
					if err != nil {
						t.Fatal(err)
					}
					if err := manager.Configure(parent, []downloadbudget.SubpoolPolicy{{
						Name:   "media",
						Policy: parent,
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
					closeBudget = manager.Close
				}
				defer closeBudget()

				pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
					WaitTimeout:          5 * time.Second,
					WriteTimeout:         2 * time.Second,
					RouteGETAdmission:    scope != "flat",
					ConfiguredBurstFloor: scope != "flat",
					OnSelection:          func(middleware.DownloadPacingSelection) {},
				})
				if err != nil {
					t.Fatal(err)
				}
				handled := make(chan struct{})
				served := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					defer close(handled)
					ctx := downloadbudget.WithSelection(
						r.Context(), downloadbudget.Selection{Pacer: budget},
					)
					pacing(plugin).ServeHTTP(w, r.WithContext(ctx))
				})
				got := request(t, served)
				<-handled
				if got.status != baseline.status ||
					!bytes.Equal(got.body, baseline.body) || got.err != baseline.err {
					t.Fatalf("response differs from native: status %d/%d body %d/%d error %q/%q",
						got.status, baseline.status, len(got.body), len(baseline.body), got.err, baseline.err)
				}
				if got.status != http.StatusOK || len(got.body) != int(declared) {
					t.Fatalf("paced response status=%d body=%d error=%q",
						got.status, len(got.body), got.err)
				}
				if charged := budget.Snapshot().ChargedBytes; charged != uint64(len(payload)) {
					t.Fatalf("charged=%d want=%d", charged, len(payload))
				}
			})
		}
	}
}

type pluginPacingWriteRecorder struct {
	http.ResponseWriter
	calls   int
	size    int
	written int
	err     error
}

func (w *pluginPacingWriteRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *pluginPacingWriteRecorder) Write(p []byte) (int, error) {
	w.calls++
	w.size = len(p)
	w.written, w.err = w.ResponseWriter.Write(p)
	return w.written, w.err
}

func TestDownloadPacingPluginZeroLengthChargesAcceptedWrite(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 32<<10)
	for _, abi := range bothABIs {
		guest := hostGuest{
			abi: abi, pages: 2,
			fns: []hostFn{hfRespHdr, hfWriteBody},
			data: map[int32][]byte{
				64:  []byte("Content-Length"),
				128: []byte("0"),
				192: payload,
			},
			body: seq(
				call(0, 64, 14, 128, 1),
				call(1, 192, int32(len(payload))),
				i32c(0),
			),
		}
		manager, _ := v2Manager(t, nil)
		set := buildSet(t, manager, map[string]config.PluginConfig{"stop": guest.config()})
		plugin := set.Middleware("stop")(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Error("short-circuited plugin reached the action")
		}))
		type zeroLengthResult struct {
			status            int
			body              []byte
			requestErr        error
			responseReadError error
		}
		request := func(t *testing.T, handler http.Handler) zeroLengthResult {
			t.Helper()
			server := httptest.NewUnstartedServer(handler)
			server.EnableHTTP2 = true
			server.StartTLS()
			defer server.Close()
			response, requestErr := server.Client().Get(server.URL)
			result := zeroLengthResult{requestErr: requestErr}
			if response != nil {
				if response.ProtoMajor != 2 {
					t.Errorf("protocol = %s, want HTTP/2", response.Proto)
				}
				result.status = response.StatusCode
				result.body, result.responseReadError = io.ReadAll(response.Body)
				_ = response.Body.Close()
			}
			return result
		}
		baseline := request(t, plugin)

		for _, scope := range []string{"flat", "global", "named"} {
			t.Run(abi+"/"+scope, func(t *testing.T) {
				policy := downloadbudget.Policy{Rate: 10 << 20, Burst: 64 << 10}
				var (
					budget      downloadbudget.PacingBudget
					closeBudget func()
				)
				if scope == "flat" {
					flat, err := downloadbudget.New(policy, 8, 8)
					if err != nil {
						t.Fatal(err)
					}
					budget, closeBudget = flat, flat.Close
				} else {
					pools, err := downloadbudget.NewSubpoolManager(policy, 8, 8)
					if err != nil {
						t.Fatal(err)
					}
					if err := pools.Configure(policy, []downloadbudget.SubpoolPolicy{{
						Name: "media", Policy: policy,
					}}); err != nil {
						t.Fatal(err)
					}
					if scope == "global" {
						budget, err = pools.SelectGlobal()
					} else {
						budget, err = pools.Select("media")
					}
					if err != nil {
						t.Fatal(err)
					}
					closeBudget = pools.Close
				}
				defer closeBudget()

				pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
					WaitTimeout:          time.Second,
					WriteTimeout:         time.Second,
					RouteGETAdmission:    scope != "flat",
					ConfiguredBurstFloor: scope != "flat",
					OnSelection:          func(middleware.DownloadPacingSelection) {},
				})
				if err != nil {
					t.Fatal(err)
				}
				handled := make(chan struct{})
				var transportWrite pluginPacingWriteRecorder
				served := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					defer close(handled)
					transportWrite.ResponseWriter = w
					ctx := downloadbudget.WithSelection(
						r.Context(), downloadbudget.Selection{Pacer: budget},
					)
					pacing(plugin).ServeHTTP(&transportWrite, r.WithContext(ctx))
				})
				got := request(t, served)
				if got.status != baseline.status ||
					!bytes.Equal(got.body, baseline.body) ||
					fmt.Sprint(got.requestErr) != fmt.Sprint(baseline.requestErr) ||
					fmt.Sprint(got.responseReadError) != fmt.Sprint(baseline.responseReadError) {
					t.Fatalf(
						"paced/native status=%d/%d body=%d/%d request=%v/%v read=%v/%v",
						got.status, baseline.status, len(got.body), len(baseline.body),
						got.requestErr, baseline.requestErr,
						got.responseReadError, baseline.responseReadError,
					)
				}

				// An HTTP/2 client can return on a stream error before the handler settles its grant.
				select {
				case <-handled:
				case <-time.After(5 * time.Second):
					t.Fatal("paced handler did not finish")
				}
				if transportWrite.calls != 1 || transportWrite.size != len(payload) {
					t.Fatalf("transport writes=%d last size=%d, want one %d-byte write",
						transportWrite.calls, transportWrite.size, len(payload))
				}
				wantCharge := uint64(transportWrite.written)
				if err := transportWrite.err; err != nil &&
					!errors.Is(err, http.ErrContentLength) &&
					!errors.Is(err, http.ErrBodyNotAllowed) &&
					err.Error() != "http2: handler wrote more than declared Content-Length" {
					// An ambiguous HTTP/2 failure may have sent DATA without reporting a byte count.
					wantCharge = uint64(transportWrite.size)
				}
				if charged := budget.Snapshot().ChargedBytes; charged != wantCharge {
					t.Fatalf("charged=%d want=%d after transport Write returned (%d, %v)",
						charged, wantCharge, transportWrite.written, transportWrite.err)
				}
			})
		}
	}
}

func TestDownloadPacingAllowsPluginRouteGeneratedResponse(t *testing.T) {
	page := filepath.Join(t.TempDir(), "error.html")
	if err := os.WriteFile(page, bytes.Repeat([]byte("x"), 160<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	pages, err := handler.NewErrorPages(map[string]string{"404": page})
	if err != nil {
		t.Fatal(err)
	}
	length := fmt.Sprint(160 << 10)
	for _, abi := range bothABIs {
		for _, scope := range []string{"server", "location"} {
			t.Run(abi+"/"+scope, func(t *testing.T) {
				guest := hostGuest{
					abi: abi, fns: []hostFn{hfRespHdr},
					data: map[int32][]byte{64: []byte("Content-Length"), 128: []byte(length)},
					body: seq(call(0, 64, 14, 128, int32(len(length))), i32c(1)),
				}
				manager, _ := v2Manager(t, nil)
				set := buildSet(t, manager, map[string]config.PluginConfig{"header": guest.config()})
				cfg := &config.Config{Servers: []config.ServerConfig{{
					Listen: "test", Locations: []config.LocationConfig{{
						Match: config.MatchConfig{Type: "prefix", Path: "/"}, Root: ".",
					}},
				}}}
				if scope == "server" {
					cfg.Servers[0].Plugins = []string{"header"}
				} else {
					cfg.Servers[0].Locations[0].Plugins = []string{"header"}
				}
				var calls atomic.Int32
				r, err := router.New(cfg, map[string]router.Builder{
					router.ActionStatic: func(config.ServerConfig, config.LocationConfig) (http.Handler, error) {
						action := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							calls.Add(1)
							pages.Render(w, r, http.StatusNotFound)
						})
						return chainFor(set, action, "header"), nil
					},
				}, nil, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: 4 * downloadbudget.MaxChunk}, 1, 1)
				if err != nil {
					t.Fatal(err)
				}
				defer budget.Close()
				selections := make(chan middleware.DownloadPacingSelection, 1)
				pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
					WaitTimeout: time.Second, WriteTimeout: time.Second,
					RouteEligible: func(req *http.Request) bool {
						_, _, ok := router.PreselectedLocation(req)
						return ok
					},
					RouteSupported: func(req *http.Request) bool {
						_, _, ok := router.PreselectedLocation(req)
						return ok
					},
					OnSelection: func(s middleware.DownloadPacingSelection) { selections <- s },
				})
				if err != nil {
					t.Fatal(err)
				}
				server := httptest.NewUnstartedServer(r.PreselectFor("test")(pacing(r.ForPreselected("test"))))
				server.EnableHTTP2 = true
				server.StartTLS()
				defer server.Close()
				client := server.Client()
				client.Timeout = 5 * time.Second
				response, err := client.Get(server.URL)
				if err != nil {
					t.Fatal(err)
				}
				body, readErr := io.ReadAll(response.Body)
				_ = response.Body.Close()
				wantLength := 160 << 10
				if readErr != nil || response.ProtoMajor != 2 || response.StatusCode != http.StatusNotFound || len(body) != wantLength {
					t.Fatalf("response: %s %d %q, error %v", response.Proto, response.StatusCode, body, readErr)
				}
				select {
				case got := <-selections:
					if got != middleware.DownloadPacingSelected {
						t.Fatalf("selection = %v", got)
					}
				case <-time.After(time.Second):
					t.Fatal("selection was not reported")
				}
				if calls.Load() != 1 || budget.Snapshot().AvailableBytes >= 4*downloadbudget.MaxChunk {
					t.Fatal("plugin route did not run with paced bytes")
				}
				request, err := http.NewRequest(http.MethodHead, server.URL, nil)
				if err != nil {
					t.Fatal(err)
				}
				response, err = client.Do(request)
				if err != nil {
					t.Fatal(err)
				}
				body, readErr = io.ReadAll(response.Body)
				_ = response.Body.Close()
				if readErr != nil || response.ProtoMajor != 2 || response.StatusCode != http.StatusNotFound ||
					response.Header.Get("Content-Length") != length || len(body) != 0 {
					t.Fatalf("HEAD response: %s %d length %q body %q, error %v",
						response.Proto, response.StatusCode, response.Header.Get("Content-Length"), body, readErr)
				}
				select {
				case got := <-selections:
					if got != middleware.DownloadPacingBypassedHEAD {
						t.Fatalf("HEAD selection = %v", got)
					}
				case <-time.After(time.Second):
					t.Fatal("HEAD selection was not reported")
				}
				if calls.Load() != 2 || budget.Snapshot().AvailableBytes >= 4*downloadbudget.MaxChunk {
					t.Fatal("HEAD did not reach the handler or spent budget")
				}
			})
		}
	}
}

func TestDownloadPacingPluginShortCircuitRespectsAdmission(t *testing.T) {
	const bodySize = 160 << 10
	payload := bytes.Repeat([]byte("x"), int(bodySize))
	parent := downloadbudget.Policy{Rate: 1, Burst: downloadbudget.MaxChunk}
	child := downloadbudget.SubpoolPolicy{
		Name:   "media",
		Policy: downloadbudget.Policy{Rate: 1, Burst: downloadbudget.MaxChunk},
	}

	for _, abi := range bothABIs {
		for _, scope := range []string{"global", "named"} {
			for _, status := range []int{http.StatusOK, http.StatusForbidden} {
				t.Run(fmt.Sprintf("%s/%s/%d", abi, scope, status), func(t *testing.T) {
					guest := hostGuest{
						abi: abi, pages: 4,
						fns:  []hostFn{hfWriteBody, hfStatus},
						data: map[int32][]byte{64: payload},
						body: seq(call(0, 64, bodySize), call(1, int32(status)), i32c(0)),
					}
					pluginManager, _ := v2Manager(t, nil)
					set := buildSet(t, pluginManager, map[string]config.PluginConfig{"stop": guest.config()})

					manager, err := downloadbudget.NewSubpoolManager(parent, 8, 8)
					if err != nil {
						t.Fatal(err)
					}
					defer manager.Close()
					if err := manager.Configure(parent, []downloadbudget.SubpoolPolicy{child}); err != nil {
						t.Fatal(err)
					}
					var budget downloadbudget.PacingBudget
					if scope == "named" {
						budget, err = manager.Select("media")
					} else {
						budget, err = manager.SelectGlobal()
						if err == nil {
							var held downloadbudget.PacingGrant
							held, err = manager.PacingAcquireAtLeast(
								t.Context(), downloadbudget.MaxChunk, downloadbudget.MaxChunk,
							)
							if err == nil {
								defer func() {
									if held != nil {
										_ = held.Settle(0)
									}
								}()
							}
						}

					}
					if err != nil {
						t.Fatal(err)
					}

					pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
						WaitTimeout:          10 * time.Millisecond,
						WriteTimeout:         time.Second,
						RouteGETAdmission:    true,
						ConfiguredBurstFloor: true,
						OnSelection:          func(middleware.DownloadPacingSelection) {},
					})
					if err != nil {
						t.Fatal(err)
					}
					actionCalls := new(atomic.Int32)
					plugin := set.Middleware("stop")(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
						actionCalls.Add(1)
					}))
					served := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						ctx := downloadbudget.WithSelection(
							r.Context(), downloadbudget.Selection{Pacer: budget},
						)
						pacing(plugin).ServeHTTP(w, r.WithContext(ctx))
					})
					server := httptest.NewUnstartedServer(served)
					server.EnableHTTP2 = true
					server.StartTLS()
					defer server.Close()
					client := server.Client()
					client.Timeout = 5 * time.Second

					response, requestErr := client.Get(server.URL)
					var responseBody []byte
					var readErr error
					if response != nil {
						responseBody, readErr = io.ReadAll(response.Body)
						_ = response.Body.Close()
					}
					if actionCalls.Load() != 0 {
						t.Fatal("short-circuited plugin reached the route action")
					}
					if status == http.StatusForbidden {
						if requestErr != nil || readErr != nil || response == nil ||
							response.StatusCode != http.StatusForbidden ||
							!bytes.Equal(responseBody, payload) {
							t.Fatalf("refusal response: status=%v body=%d request=%v read=%v",
								func() any {
									if response == nil {
										return nil
									}
									return response.StatusCode
								}(), len(responseBody), requestErr, readErr)
						}
						return
					}
					if requestErr == nil && readErr == nil && len(responseBody) == len(payload) {
						t.Fatalf("successful plugin bypassed exhausted %s pacing", scope)
					}
				})
			}
		}
	}
}

func TestDownloadPacingPooledPluginShortCircuitWithCredit(t *testing.T) {
	const bodySize = 65*downloadbudget.MaxChunk + 1
	payload := bytes.Repeat([]byte("x"), int(bodySize))
	parent := downloadbudget.Policy{Rate: 10 << 20, Burst: bodySize}
	child := downloadbudget.SubpoolPolicy{
		Name:   "media",
		Policy: downloadbudget.Policy{Rate: 10 << 20, Burst: bodySize},
	}

	for _, abi := range bothABIs {
		for _, scope := range []string{"global", "named"} {
			t.Run(abi+"/"+scope, func(t *testing.T) {
				guest := hostGuest{
					abi: abi, pages: 66,
					fns:  []hostFn{hfWriteBody, hfStatus},
					data: map[int32][]byte{64: payload},
					body: seq(call(0, 64, int32(bodySize)), call(1, http.StatusOK), i32c(0)),
				}
				pluginManager, _ := v2Manager(t, nil)
				pluginConfig := guest.config()
				pluginConfig.MaxResponseBody = config.Size(bodySize)
				set := buildSet(t, pluginManager, map[string]config.PluginConfig{"stop": pluginConfig})

				manager, err := downloadbudget.NewSubpoolManager(parent, 8, 8)
				if err != nil {
					t.Fatal(err)
				}
				defer manager.Close()
				if err := manager.Configure(parent, []downloadbudget.SubpoolPolicy{child}); err != nil {
					t.Fatal(err)
				}
				var budget downloadbudget.PacingBudget
				if scope == "named" {
					budget, err = manager.Select("media")
				} else {
					budget, err = manager.SelectGlobal()
				}
				if err != nil {
					t.Fatal(err)
				}

				pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
					WaitTimeout:          time.Second,
					WriteTimeout:         time.Second,
					RouteGETAdmission:    true,
					ConfiguredBurstFloor: true,
					OnSelection:          func(middleware.DownloadPacingSelection) {},
				})
				if err != nil {
					t.Fatal(err)
				}
				plugin := set.Middleware("stop")(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
					t.Error("short-circuited plugin reached the action")
				}))
				served := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					ctx := downloadbudget.WithSelection(
						r.Context(), downloadbudget.Selection{Pacer: budget},
					)
					pacing(plugin).ServeHTTP(w, r.WithContext(ctx))
				})
				server := httptest.NewUnstartedServer(served)
				server.EnableHTTP2 = true
				server.StartTLS()
				defer server.Close()

				response, err := server.Client().Get(server.URL)
				if err != nil {
					t.Fatal(err)
				}
				body, readErr := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if readErr != nil || response.StatusCode != http.StatusOK ||
					!bytes.Equal(body, payload) {
					t.Fatalf("response: status=%d body=%d error=%v", response.StatusCode, len(body), readErr)
				}
				if manager.Snapshot().ChargedBytes != uint64(bodySize) {
					t.Fatalf("charged = %d, want %d", manager.Snapshot().ChargedBytes, bodySize)
				}
			})
		}
	}

}

func TestDownloadPacingPluginAdmissionSlotFailure(t *testing.T) {
	const bodySize = 160 << 10
	payload := bytes.Repeat([]byte("x"), bodySize)
	parent := downloadbudget.Policy{Rate: 10 << 20, Burst: 4 * downloadbudget.MaxChunk}

	for _, abi := range bothABIs {
		t.Run(abi, func(t *testing.T) {
			guest := hostGuest{
				abi: abi, pages: 4,
				fns:  []hostFn{hfWriteBody, hfStatus},
				data: map[int32][]byte{64: payload},
				body: seq(call(0, 64, bodySize), call(1, http.StatusOK), i32c(0)),
			}
			pluginManager, _ := v2Manager(t, nil)
			set := buildSet(t, pluginManager, map[string]config.PluginConfig{"stop": guest.config()})

			manager, err := downloadbudget.NewSubpoolManager(parent, 8, 3)
			if err != nil {
				t.Fatal(err)
			}
			defer manager.Close()
			if err := manager.Configure(parent, []downloadbudget.SubpoolPolicy{{
				Name:   "media",
				Policy: parent,
			}}); err != nil {
				t.Fatal(err)
			}
			pool, err := manager.Select("media")
			if err != nil {
				t.Fatal(err)
			}
			saturated := false
			for range 100 {
				slot, err := pool.PacingReserveTransfer()
				if errors.Is(err, downloadbudget.ErrQueueFull) {
					saturated = true
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				defer slot.Release()
			}
			if !saturated {
				t.Fatal("transfer slots did not saturate")
			}

			pacing, err := middleware.DownloadPacing(pool, middleware.DownloadPacingOptions{
				WaitTimeout:          200 * time.Millisecond,
				WriteTimeout:         time.Second,
				RouteGETAdmission:    true,
				ConfiguredBurstFloor: true,
				OnSelection:          func(middleware.DownloadPacingSelection) {},
			})
			if err != nil {
				t.Fatal(err)
			}
			plugin := set.Middleware("stop")(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Error("short-circuited plugin reached the action")
			}))
			served := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx := downloadbudget.WithSelection(
					r.Context(), downloadbudget.Selection{Pacer: pool},
				)
				pacing(plugin).ServeHTTP(w, r.WithContext(ctx))
			})
			server := httptest.NewUnstartedServer(served)
			server.EnableHTTP2 = true
			server.StartTLS()
			defer server.Close()

			response, err := server.Client().Get(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			body, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if readErr != nil || response.StatusCode < http.StatusBadRequest || len(body) != 0 {
				t.Fatalf("response: status=%d body=%d error=%v",
					response.StatusCode, len(body), readErr)
			}
		})
	}
}
