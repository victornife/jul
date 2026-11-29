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
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/handler"
	"jul/internal/middleware"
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
