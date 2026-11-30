// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build wasmplugins

package plugins

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/handler"
	"jul/internal/middleware"
	"jul/internal/router"
)

// This characterizes a parity gap in the unwired prototype, not desired behavior.
func TestDownloadPacingPluginGeneratedOverlongMismatch(t *testing.T) {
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
			if received[0] != int(downloadbudget.MaxChunk)+1000 || received[1] >= received[0] {
				t.Fatalf("expected known parity gap: unpaced %d bytes, paced %d bytes", received[0], received[1])
			}
		})
	}
}

func TestDownloadPacingRejectsPluginRouteBeforeGeneratedResponse(t *testing.T) {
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
				budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: downloadbudget.MaxChunk}, 1, 1)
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
						hasPlugins, ok := router.PreselectedRouteHasPlugins(req)
						return ok && !hasPlugins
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
				if readErr != nil || response.ProtoMajor != 2 || response.StatusCode != http.StatusServiceUnavailable || len(body) != 0 {
					t.Fatalf("response: %s %d %q, error %v", response.Proto, response.StatusCode, body, readErr)
				}
				select {
				case got := <-selections:
					if got != middleware.DownloadPacingRejectedUnsupportedRoute {
						t.Fatalf("selection = %v", got)
					}
				case <-time.After(time.Second):
					t.Fatal("selection was not reported")
				}
				if calls.Load() != 0 || budget.Snapshot().AvailableBytes != downloadbudget.MaxChunk {
					t.Fatal("incompatible route ran or spent budget")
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
				if calls.Load() != 1 || budget.Snapshot().AvailableBytes != downloadbudget.MaxChunk {
					t.Fatal("HEAD did not reach the handler or spent budget")
				}
			})
		}
	}
}
