// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
)

// TestRouteTesterNamesTheSourceItEvaluated is the #807 regression, shaped like
// #806 scenario S3: the configuration source is edited but not published. It
// asserts the three facts together. Route Test follows the edited source, live
// traffic still follows the serving generation, and both route-test endpoints
// and the export say they read the source. Publishing the source then makes
// traffic match, and the result is still labelled as a source read.
func TestRouteTesterNamesTheSourceItEvaluated(t *testing.T) {
	portal := markerUpstream(t, "PORTAL-FALLBACK")
	api := markerUpstream(t, "API-EXPECTED")
	for _, tc := range []struct {
		authority string
		label     string
	}{
		{"file_owned", adminapi.ProvenanceConfigurationSource},
		{"managed", adminapi.ProvenanceSavedConfiguration},
	} {
		t.Run(tc.authority, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "jul.toml")
			adminAddr, trafficAddr := freePort(t), freePort(t)
			render := func(shadowed bool) []byte {
				var b strings.Builder
				fmt.Fprintf(&b, "[global]\nconfig_authority = %q\n\n[admin]\nenabled = true\nlisten = %q\ntoken = \"provenance-integration-token\"\nhistory_dir = %q\n\n",
					tc.authority, adminAddr, filepath.Join(dir, "history"))
				fmt.Fprintf(&b, "[[servers]]\nlisten = %q\n", trafficAddr)
				fmt.Fprintf(&b, "  [[servers.locations]]\n  match = { type = \"prefix\", path = \"/\" }\n  proxy_pass = %q\n", portal)
				fmt.Fprintf(&b, "  [[servers.locations]]\n  match = { type = \"prefix\", path = \"/api/\" }\n  proxy_pass = %q\n", api)
				if shadowed {
					fmt.Fprintf(&b, "  [[servers.locations]]\n  match = { type = \"exact\", path = \"/api/\" }\n  proxy_pass = %q\n", portal)
				}
				return []byte(b.String())
			}
			initial := render(true)
			if err := os.WriteFile(path, initial, 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.authority == "managed" {
				if err := NewManagedBaselineStore(path).CommitMark(initial, ""); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := config.Parse(initial)
			if err != nil {
				t.Fatal(err)
			}
			opts := []ServeOption{WithLogOutput(io.Discard)}
			if tc.authority == "file_owned" {
				// Hold the edit unpublished; the watcher would reload it in 300ms.
				opts = append(opts, withoutConfigWatch())
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan int, 1)
			go func() { done <- Serve(ctx, nil, config.NewTOMLSource(path), cfg, "Jul.IA", "provenance-test", opts...) }()
			t.Cleanup(func() {
				cancel()
				select {
				case code := <-done:
					if code != 0 {
						t.Errorf("Serve exit %d", code)
					}
				case <-time.After(10 * time.Second):
					t.Error("Serve did not stop")
				}
			})
			if !waitForURL(t, "http://"+adminAddr+"/healthz", 5*time.Second) {
				t.Fatal("admin not ready")
			}
			client := &http.Client{Timeout: 5 * time.Second}
			call := func(method, endpoint string, body any, header ...string) (int, []byte) {
				t.Helper()
				var reader io.Reader
				if body != nil {
					data, err := json.Marshal(body)
					if err != nil {
						t.Fatal(err)
					}
					reader = bytes.NewReader(data)
				}
				req, err := http.NewRequest(method, "http://"+adminAddr+endpoint, reader)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer provenance-integration-token")
				req.Header.Set("Content-Type", "application/json")
				for i := 0; i+1 < len(header); i += 2 {
					req.Header.Set(header[i], header[i+1])
				}
				res, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				content, err := io.ReadAll(res.Body)
				if err != nil {
					t.Fatal(err)
				}
				return res.StatusCode, content
			}
			type result struct {
				BaseVersion string                    `json:"base_version"`
				Target      string                    `json:"target"`
				Provenance  adminapi.ConfigProvenance `json:"provenance"`
			}
			fetch := func(method, what string, body any) result {
				t.Helper()
				code, content := call(method, what, body)
				if code != http.StatusOK {
					t.Fatalf("%s %d: %s", what, code, content)
				}
				var out result
				if err := json.Unmarshal(content, &out); err != nil {
					t.Fatal(err)
				}
				if out.Provenance.Source != tc.label || out.Provenance.ConfigAuthority != tc.authority {
					t.Fatalf("%s provenance = %+v, want %s under %s", what, out.Provenance, tc.label, tc.authority)
				}
				if out.Provenance.SourceVersion != out.BaseVersion || out.BaseVersion == "" {
					t.Fatalf("%s source_version %q, base_version %q", what, out.Provenance.SourceVersion, out.BaseVersion)
				}
				return out
			}
			// test runs both route-test endpoints and the export, and checks they
			// read the same source and report the same serving generation.
			test := func(wantTarget string, inSync bool) result {
				t.Helper()
				probe := map[string]string{"method": "GET", "path": "/api/"}
				legacy := fetch(http.MethodPost, "/api/routes/test", probe)
				v1 := fetch(http.MethodPost, "/api/v1/routes/test", probe)
				export := fetch(http.MethodGet, "/api/v1/config/export", nil)
				for _, r := range []result{legacy, v1} {
					if r.Target != wantTarget {
						t.Fatalf("route test target %q, want %q", r.Target, wantTarget)
					}
				}
				if legacy.Provenance != v1.Provenance || v1.Provenance != export.Provenance {
					t.Fatalf("provenance disagrees: legacy %+v v1 %+v export %+v", legacy.Provenance, v1.Provenance, export.Provenance)
				}
				if p := v1.Provenance; p.ServingBaseVersion == "" || (p.ServingBaseVersion == p.SourceVersion) != inSync {
					t.Fatalf("provenance %+v, want in sync = %v", p, inSync)
				}
				return v1
			}
			live := func() string {
				t.Helper()
				res, err := client.Get("http://" + trafficAddr + "/api/")
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				body, _ := io.ReadAll(res.Body)
				return string(body)
			}
			status := func() adminapi.StatusResponse {
				t.Helper()
				code, content := call(http.MethodGet, "/api/v1/status", nil)
				if code != http.StatusOK {
					t.Fatalf("status %d: %s", code, content)
				}
				var out adminapi.StatusResponse
				if err := json.Unmarshal(content, &out); err != nil {
					t.Fatal(err)
				}
				return out
			}

			before := test(portal, true)
			if got := live(); got != "PORTAL-FALLBACK" {
				t.Fatalf("initial live traffic %q", got)
			}
			servingBefore := status().ServingVersion

			// Edited but unpublished.
			if err := os.WriteFile(path, render(false), 0o600); err != nil {
				t.Fatal(err)
			}
			edited := test(api, false)
			if edited.Provenance.ServingBaseVersion != before.Provenance.ServingBaseVersion {
				t.Fatalf("serving generation moved without a reload: %+v -> %+v", before.Provenance, edited.Provenance)
			}
			if got := live(); got != "PORTAL-FALLBACK" {
				t.Fatalf("live traffic %q followed the unpublished edit", got)
			}
			if got := status().ServingVersion; got != servingBefore || got == edited.Provenance.SourceVersion {
				t.Fatalf("serving_version %q, before %q, source %q", got, servingBefore, edited.Provenance.SourceVersion)
			}

			// Publish the source.
			if tc.authority == "file_owned" {
				if code, content := call(http.MethodPost, "/reload", nil); code != http.StatusAccepted {
					t.Fatalf("reload %d: %s", code, content)
				}
			} else {
				call(http.MethodPost, "/api/config/authority/refresh", nil)
				code, content := call(http.MethodPost, "/api/v1/config/adopt-external/preview", map[string]any{})
				if code != http.StatusOK {
					t.Fatalf("adopt preview %d: %s", code, content)
				}
				var preview struct {
					ObservedDigest string `json:"observed_digest"`
					BaseVersion    string `json:"base_version"`
				}
				if err := json.Unmarshal(content, &preview); err != nil {
					t.Fatal(err)
				}
				code, content = call(http.MethodPost, "/api/v1/config/adopt-external", map[string]any{
					"observed_digest": preview.ObservedDigest, "base_version": preview.BaseVersion, "mode": "hot", "confirm": true,
				}, "Idempotency-Key", "provenance-adopt-0001")
				if code != http.StatusOK && code != http.StatusAccepted {
					t.Fatalf("adopt %d: %s", code, content)
				}
			}
			deadline := time.Now().Add(10 * time.Second)
			for live() != "API-EXPECTED" {
				if time.Now().After(deadline) {
					t.Fatal("live traffic never followed the published source")
				}
				time.Sleep(25 * time.Millisecond)
			}
			after := test(api, true)
			if after.Provenance.SourceVersion != edited.Provenance.SourceVersion {
				t.Fatalf("published source %q, edited %q", after.Provenance.SourceVersion, edited.Provenance.SourceVersion)
			}
		})
	}
}

func markerUpstream(t *testing.T, marker string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, marker)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}
