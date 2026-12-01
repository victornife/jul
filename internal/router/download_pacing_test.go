// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package router

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/middleware"
	"jul/internal/respwriter"
	"jul/internal/websocketx"
)

func TestDownloadPacingSendTimeoutAcrossProtocols(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "h1", true: "h2"}[h2], func(t *testing.T) {
			burst := int64(1)
			if h2 {
				burst = downloadbudget.MaxChunk
			}
			budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: burst}, 1, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer budget.Close()
			held, err := budget.Acquire(context.Background(), 1)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Settle(0)
			results := make(chan error, 1)
			handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, err := w.Write([]byte("x"))
				results <- err
			})
			cfg := &config.Config{Servers: []config.ServerConfig{{
				Listen: "test", SendTimeout: config.Duration(50 * time.Millisecond),
				Locations: []config.LocationConfig{{Match: config.MatchConfig{Type: "prefix", Path: "/"}, Root: "."}},
			}}}
			router, err := New(cfg, map[string]Builder{ActionStatic: func(config.ServerConfig, config.LocationConfig) (http.Handler, error) {
				return handler, nil
			}}, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
				WriteTimeout: time.Second, WaitTimeout: time.Second, PreserveServerDeadline: true,
				OnSelection: func(middleware.DownloadPacingSelection) {},
			})
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewUnstartedServer(pacing(router.For("test")))
			server.EnableHTTP2 = h2
			server.Config.ConnContext = respwriter.SendTimeoutContext
			server.Listener = respwriter.WithSendTimeoutListener(server.Listener)
			server.StartTLS()
			defer server.Close()
			client := server.Client()
			client.Timeout = 2 * time.Second
			done := make(chan struct{})
			go func() {
				defer close(done)
				resp, err := client.Get(server.URL)
				if err == nil {
					_ = resp.Body.Close()
				}
			}()
			select {
			case err := <-results:
				if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, middleware.ErrDownloadPacingWaitTimeout) {
					t.Errorf("write error = %v, want send timeout", err)
				}
			case <-time.After(500 * time.Millisecond):
				t.Error("send timeout did not bound grant wait")
			}
			<-done
		})
	}
}

func TestDownloadPacingHTTP2LargeRewriteRedirect(t *testing.T) {
	cfg := &config.Config{Servers: []config.ServerConfig{{
		Listen: "test",
		Locations: []config.LocationConfig{{
			Match:    config.MatchConfig{Type: "prefix", Path: "/"},
			Root:     ".",
			Rewrites: []config.RewriteConfig{{Pattern: "^/(.*)$", Replacement: "/new/$1", Flag: "redirect"}},
		}},
	}}}
	router, err := New(cfg, map[string]Builder{ActionStatic: func(config.ServerConfig, config.LocationConfig) (http.Handler, error) {
		return http.NotFoundHandler(), nil
	}}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1 << 20, Burst: downloadbudget.MaxChunk}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
		WaitTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second,
		RouteEligible: func(req *http.Request) bool {
			_, _, ok := PreselectedLocation(req)
			return ok
		},
		RouteSupported: preselectedWithoutPlugins,
		OnSelection:    func(middleware.DownloadPacingSelection) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := "/" + strings.Repeat("x", int(downloadbudget.MaxChunk)+1000)
	var bodies [][]byte
	for _, handler := range []http.Handler{
		router.For("test"),
		router.PreselectFor("test")(pacing(router.ForPreselected("test"))),
	} {
		server := httptest.NewUnstartedServer(handler)
		server.EnableHTTP2 = true
		server.StartTLS()
		client := server.Client()
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		response, err := client.Get(server.URL + path)
		if err != nil {
			server.Close()
			var requestErr *url.Error
			if errors.As(err, &requestErr) {
				err = requestErr.Err
			}
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		server.Close()
		if readErr != nil || response.ProtoMajor != 2 || response.StatusCode != http.StatusFound || response.Header.Get("Location") != "/new"+path {
			t.Fatalf("response: %s %d, location length %d, read error %v", response.Proto, response.StatusCode, len(response.Header.Get("Location")), readErr)
		}
		bodies = append(bodies, body)
	}
	if len(bodies[0]) <= int(downloadbudget.MaxChunk) || !bytes.Equal(bodies[0], bodies[1]) {
		t.Fatalf("redirect bodies differ: baseline=%d paced=%d", len(bodies[0]), len(bodies[1]))
	}
}

func preselectionTestRouter(t *testing.T) *Router {
	t.Helper()
	cfg := &config.Config{Servers: []config.ServerConfig{{
		Listen: "test",
		Locations: []config.LocationConfig{
			{Match: config.MatchConfig{Type: "exact", Path: "/download", Headers: []config.HeaderMatch{{Name: "X-Request-Id", Op: "present"}}}, Root: "download"},
			{Match: config.MatchConfig{Type: "prefix", Path: "/"}, Root: "fallback"},
		},
	}}}
	r, err := New(cfg, map[string]Builder{ActionStatic: func(_ config.ServerConfig, loc config.LocationConfig) (http.Handler, error) {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, loc.Root)
		}), nil
	}}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func preselectedWithoutPlugins(req *http.Request) bool {
	hasPlugins, ok := PreselectedRouteHasPlugins(req)
	return ok && !hasPlugins
}

func TestPreselectedRouteHasPluginsWithoutSelection(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	if hasPlugins, ok := PreselectedRouteHasPlugins(req); ok || hasPlugins {
		t.Fatalf("missing selection: hasPlugins = %t, ok = %t", hasPlugins, ok)
	}
	r := preselectionTestRouter(t)
	h := r.PreselectFor("missing")(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		if hasPlugins, ok := PreselectedRouteHasPlugins(req); ok || hasPlugins {
			t.Errorf("unmatched listener: hasPlugins = %t, ok = %t", hasPlugins, ok)
		}
	}))
	h.ServeHTTP(httptest.NewRecorder(), req)
}

func TestDownloadPacingPreselectedPluginRoutesFailClosed(t *testing.T) {
	cfg := &config.Config{Servers: []config.ServerConfig{
		{Listen: "test", ServerNames: []string{"server.test"}, Plugins: []string{"server-plugin"},
			Locations: []config.LocationConfig{{Match: config.MatchConfig{Type: "prefix", Path: "/"}, Root: "."}}},
		{Listen: "test", ServerNames: []string{"other.test"}, Locations: []config.LocationConfig{
			{Match: config.MatchConfig{Type: "exact", Path: "/location"}, Root: ".", Plugins: []string{"location-plugin"}},
			{Match: config.MatchConfig{Type: "exact", Path: "/action"}, Plugin: "handler-plugin"},
			{Match: config.MatchConfig{Type: "prefix", Path: "/"}, Root: "."},
		}},
	}}
	var calls atomic.Int32
	builder := func(config.ServerConfig, config.LocationConfig) (http.Handler, error) {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			_, _ = io.WriteString(w, "ok")
		}), nil
	}
	r, err := New(cfg, map[string]Builder{ActionStatic: builder, ActionPlugin: builder}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers[0].Plugins = nil
	cfg.Servers[1].Locations[0].Plugins = nil
	cfg.Servers[1].Locations[1].Plugin = ""

	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: downloadbudget.MaxChunk}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	selections := make(chan middleware.DownloadPacingSelection, 1)
	pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
		WaitTimeout: time.Second, WriteTimeout: time.Second,
		RouteEligible: func(req *http.Request) bool {
			_, _, ok := PreselectedLocation(req)
			return ok
		},
		RouteSupported: preselectedWithoutPlugins,
		OnSelection:    func(s middleware.DownloadPacingSelection) { selections <- s },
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
	for _, tc := range []struct {
		name, host, path string
		status           int
		selection        middleware.DownloadPacingSelection
		body             string
	}{
		{"server-plugin", "server.test", "/", http.StatusServiceUnavailable, middleware.DownloadPacingRejectedUnsupportedRoute, ""},
		{"location-plugin", "other.test", "/location", http.StatusServiceUnavailable, middleware.DownloadPacingRejectedUnsupportedRoute, ""},
		{"handler-plugin", "other.test", "/action", http.StatusServiceUnavailable, middleware.DownloadPacingRejectedUnsupportedRoute, ""},
		{"plugin-free", "other.test", "/safe", http.StatusOK, middleware.DownloadPacingSelected, "ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, server.URL+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = tc.host
			response, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if readErr != nil || response.ProtoMajor != 2 || response.StatusCode != tc.status || string(body) != tc.body {
				t.Fatalf("response: %s %d %q, error %v", response.Proto, response.StatusCode, body, readErr)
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
	if got := calls.Load(); got != 1 {
		t.Fatalf("handlers called %d times, want only the plugin-free route", got)
	}
}

func TestDownloadPacingPreselectionUsesActualRoute(t *testing.T) {
	r := preselectionTestRouter(t)
	var gotServer, gotLocation int
	var selected bool
	probe := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		gotServer, gotLocation, selected = PreselectedLocation(req)
		r.ForPreselected("test").ServeHTTP(w, req)
	})
	handler := middleware.RequestID()(r.PreselectFor("test")(probe))
	req := httptest.NewRequest(http.MethodGet, "http://example.test/a/../download", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "download" || !selected || gotServer != 0 || gotLocation != 0 {
		t.Fatalf("status %d body %q, selected %t at %d/%d", rec.Code, rec.Body.String(), selected, gotServer, gotLocation)
	}
}

func TestDownloadPacingPreselectionHostAndRedirectParity(t *testing.T) {
	cfg := &config.Config{Servers: []config.ServerConfig{
		{Listen: "test", ServerNames: []string{"*.example.test"}, Locations: []config.LocationConfig{
			{Match: config.MatchConfig{Type: "prefix", Path: "/"}, Root: "wildcard"},
		}},
		{Listen: "test", ServerNames: []string{"api.example.test"}, Locations: []config.LocationConfig{
			{Match: config.MatchConfig{Type: "prefix", Path: "/"}, Root: "exact"},
		}},
		{Listen: "test", ServerNames: []string{"redirect.example.test"}, RedirectHTTPS: http.StatusPermanentRedirect},
	}}
	r, err := New(cfg, map[string]Builder{ActionStatic: func(_ config.ServerConfig, loc config.LocationConfig) (http.Handler, error) {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, loc.Root)
		}), nil
	}}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		host     string
		server   int
		location bool
	}{
		{"api.example.test", 1, true},
		{"other.example.test", 0, true},
		{"unknown.test", 0, true},
		{"redirect.example.test", 0, false},
	} {
		t.Run(tc.host, func(t *testing.T) {
			var selectedServer int
			var ok bool
			wrapped := r.PreselectFor("test")(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				selectedServer, _, ok = PreselectedLocation(req)
				r.ForPreselected("test").ServeHTTP(w, req)
			}))
			baseline := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+"/file", nil)
			r.For("test").ServeHTTP(baseline, req)
			actual := httptest.NewRecorder()
			req = httptest.NewRequest(http.MethodGet, "http://"+tc.host+"/file", nil)
			wrapped.ServeHTTP(actual, req)
			if ok != tc.location || (ok && selectedServer != tc.server) ||
				actual.Code != baseline.Code || actual.Body.String() != baseline.Body.String() ||
				actual.Header().Get("Location") != baseline.Header().Get("Location") {
				t.Fatalf("selection %d/%t; baseline %d %q %q, got %d %q %q", selectedServer, ok,
					baseline.Code, baseline.Body.String(), baseline.Header().Get("Location"),
					actual.Code, actual.Body.String(), actual.Header().Get("Location"))
			}
		})
	}
}

func TestDownloadPacingPreselectionFencesChangedInputs(t *testing.T) {
	r := preselectionTestRouter(t)
	other := preselectionTestRouter(t)
	for _, tc := range []struct {
		name   string
		mutate func(*http.Request) *http.Request
		router *Router
		addr   string
	}{
		{"header", func(req *http.Request) *http.Request { req.Header.Set("X-Request-Id", "changed"); return req }, r, "test"},
		{"path", func(req *http.Request) *http.Request { req.URL.Path = "/download"; return req }, r, "test"},
		{"query", func(req *http.Request) *http.Request { req.URL.RawQuery = "a=1"; return req }, r, "test"},
		{"host", func(req *http.Request) *http.Request { req.Host = "other.test"; return req }, r, "test"},
		{"method", func(req *http.Request) *http.Request { req.Method = http.MethodConnect; return req }, r, "test"},
		{"framing", func(req *http.Request) *http.Request { req.ContentLength = 1; return req }, r, "test"},
		{"body", func(req *http.Request) *http.Request { req.Body = io.NopCloser(strings.NewReader("x")); return req }, r, "test"},
		{"extended-context", websocketx.AsApplicationRequest, r, "test"},
		{"lost-context", func(req *http.Request) *http.Request { return req.WithContext(context.Background()) }, r, "test"},
		{"other-router", func(req *http.Request) *http.Request { return req }, other, "test"},
		{"other-listener", func(req *http.Request) *http.Request { return req }, r, "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				tc.router.ForPreselected(tc.addr).ServeHTTP(w, tc.mutate(req))
			})
			req := httptest.NewRequest(http.MethodGet, "http://example.test/other", nil)
			rec := httptest.NewRecorder()
			r.PreselectFor("test")(next).ServeHTTP(rec, req)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status %d, body %q", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestDownloadPacingPreselectedHTTP2Routes(t *testing.T) {
	r := preselectionTestRouter(t)
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: downloadbudget.MaxChunk}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	selected := make(chan middleware.DownloadPacingSelection, 1)
	pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
		WaitTimeout: time.Second, WriteTimeout: time.Second,
		RouteEligible: func(req *http.Request) bool {
			server, location, ok := PreselectedLocation(req)
			return ok && server == 0 && location == 0
		},
		RouteSupported: preselectedWithoutPlugins,
		OnSelection:    func(s middleware.DownloadPacingSelection) { selected <- s },
	})
	if err != nil {
		t.Fatal(err)
	}
	compression, err := middleware.NewCompression(middleware.CompressionOptions{Encoders: []string{"gzip"}, Types: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	handler := middleware.RequestID()(r.PreselectFor("test")(pacing(compression(r.ForPreselected("test")))))
	server := httptest.NewUnstartedServer(handler)
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	client := server.Client()
	client.Timeout = 3 * time.Second
	for _, tc := range []struct {
		name, path, contentType string
		status                  int
		selection               middleware.DownloadPacingSelection
		body                    string
	}{
		{"protected", "/a/../download", "", http.StatusOK, middleware.DownloadPacingSelected, "download"},
		{"spoofed-grpc", "/download", "application/grpc", http.StatusServiceUnavailable, middleware.DownloadPacingRejectedUnsupportedRequest, ""},
		{"excluded", "/other", "application/grpc", http.StatusOK, middleware.DownloadPacingBypassedScope, "fallback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			before := budget.Snapshot().AvailableBytes
			req, err := http.NewRequest(http.MethodGet, server.URL+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Accept-Encoding", "gzip")
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			response, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if readErr != nil || response.ProtoMajor != 2 || response.StatusCode != tc.status {
				t.Fatalf("response: %s %d, error %v", response.Proto, response.StatusCode, readErr)
			}
			if tc.selection == middleware.DownloadPacingSelected && response.Header.Get("Content-Encoding") != "gzip" {
				t.Fatalf("protected response encoding = %q", response.Header.Get("Content-Encoding"))
			}
			body := raw
			if response.Header.Get("Content-Encoding") == "gzip" {
				zr, err := gzip.NewReader(bytes.NewReader(raw))
				if err != nil {
					t.Fatal(err)
				}
				body, err = io.ReadAll(zr)
				if err != nil {
					t.Fatal(err)
				}
				if err := zr.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if string(body) != tc.body {
				t.Fatalf("body = %q, want %q", body, tc.body)
			}
			select {
			case got := <-selected:
				if got != tc.selection {
					t.Fatalf("selection = %v, want %v", got, tc.selection)
				}
			case <-time.After(time.Second):
				t.Fatal("selection was not reported")
			}
			expected := before
			if tc.selection == middleware.DownloadPacingSelected {
				expected -= int64(len(raw))
			}
			allowance := int64(time.Since(start)/time.Second) + 1
			if got := budget.Snapshot(); got.Outstanding != 0 || got.AvailableBytes < expected || got.AvailableBytes > expected+allowance {
				t.Fatalf("budget %+v, expected %d plus at most %d refill bytes", got, expected, allowance)
			}
		})
	}
}

func TestDownloadPacingPreselectedHTTP1PostWithoutDeadlineOwnerFailsClosed(t *testing.T) {
	r := preselectionTestRouter(t)
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: downloadbudget.MaxChunk}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	selected := make(chan middleware.DownloadPacingSelection, 1)
	pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
		WaitTimeout: time.Second, WriteTimeout: time.Second,
		RouteEligible: func(req *http.Request) bool {
			server, location, ok := PreselectedLocation(req)
			return ok && server == 0 && location == 0
		},
		RouteSupported: preselectedWithoutPlugins,
		OnSelection:    func(s middleware.DownloadPacingSelection) { selected <- s },
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(middleware.RequestID()(r.PreselectFor("test")(pacing(r.ForPreselected("test")))))
	defer server.Close()
	client := server.Client()
	client.Timeout = 3 * time.Second
	req, err := http.NewRequest(http.MethodPost, server.URL+"/download", strings.NewReader("body"))
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil || response.ProtoMajor != 1 || response.StatusCode != http.StatusServiceUnavailable || len(body) != 0 {
		t.Fatalf("response: %s %d %q, error %v", response.Proto, response.StatusCode, body, readErr)
	}
	select {
	case got := <-selected:
		if got != middleware.DownloadPacingRejectedUnsupportedDeadline {
			t.Fatalf("selection = %v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("selection was not reported")
	}
	if got := budget.Snapshot(); got.Outstanding != 0 || got.AvailableBytes != downloadbudget.MaxChunk {
		t.Fatalf("unsupported request spent budget: %+v", got)
	}
}

func TestDownloadPacingPreselectsExtendedConnectRoute(t *testing.T) {
	r := preselectionTestRouter(t)
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 1, Burst: downloadbudget.MaxChunk}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	var selected middleware.DownloadPacingSelection
	var selectedServer, selectedLocation int
	var matched bool
	pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
		WaitTimeout: time.Second, WriteTimeout: time.Second,
		RouteEligible: func(req *http.Request) bool {
			server, location, ok := PreselectedLocation(req)
			selectedServer, selectedLocation, matched = server, location, ok
			return ok && server == 0 && location == 0
		},
		RouteSupported: preselectedWithoutPlugins,
		OnSelection:    func(s middleware.DownloadPacingSelection) { selected = s },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, protocol := range []int{2, 3} {
		t.Run(fmt.Sprint(protocol), func(t *testing.T) {
			req := httptest.NewRequest(http.MethodConnect, "https://example.test/a/../download", nil)
			req.URL.Path = "/a/../download"
			req.Host = "example.test"
			if protocol == 2 {
				req.Proto, req.ProtoMajor, req.ProtoMinor = "HTTP/2.0", 2, 0
				req.Header[":protocol"] = []string{"websocket"}
			} else {
				req.Proto, req.ProtoMajor, req.ProtoMinor = "websocket", 3, 0
			}
			req.Header.Set("Sec-WebSocket-Version", "13")
			rec := httptest.NewRecorder()
			middleware.RequestID()(r.PreselectFor("test")(pacing(r.ForPreselected("test")))).ServeHTTP(rec, req)
			if rec.Code != http.StatusServiceUnavailable || selected != middleware.DownloadPacingRejectedUnsupportedRequest {
				t.Fatalf("status %d, selection %v, route %d/%d matched %t, path %q, body %q", rec.Code, selected, selectedServer, selectedLocation, matched, req.URL.Path, rec.Body.String())
			}
		})
	}
}

func TestDownloadPacingPreselectInvalidExtendedConnect(t *testing.T) {
	r := preselectionTestRouter(t)
	req := httptest.NewRequest(http.MethodConnect, "https://example.test/", nil)
	req.URL = nil
	req.Proto, req.ProtoMajor, req.ProtoMinor = "HTTP/2.0", 2, 0
	req.Header[":protocol"] = []string{"websocket"}
	rec := httptest.NewRecorder()
	r.PreselectFor("test")(r.ForPreselected("test")).ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, body %q", rec.Code, rec.Body.String())
	}
}

func TestDownloadPacingKeepsHTTP1ProgressingSendTimeout(t *testing.T) {
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: downloadbudget.MaxRate, Burst: 32768}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	results := make(chan error, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := io.WriteString(w, strings.Repeat("x", 32768))
		results <- err
	})
	cfg := &config.Config{Servers: []config.ServerConfig{{
		Listen: "pipe", SendTimeout: config.Duration(100 * time.Millisecond),
		Locations: []config.LocationConfig{{Match: config.MatchConfig{Type: "prefix", Path: "/"}, Root: "."}},
	}}}
	router, err := New(cfg, map[string]Builder{ActionStatic: func(config.ServerConfig, config.LocationConfig) (http.Handler, error) {
		return handler, nil
	}}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
		WriteTimeout: 2 * time.Second, WaitTimeout: 2 * time.Second, PreserveServerDeadline: true,
		OnSelection: func(middleware.DownloadPacingSelection) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	serverConn, client := net.Pipe()
	listener := &timeoutPipeListener{
		connection: respwriter.WithSendTimeoutConnection(serverConn),
		closed:     make(chan struct{}),
	}
	server := &http.Server{Handler: pacing(router.For("pipe")), ConnContext: respwriter.SendTimeoutContext}
	serveDone := make(chan struct{})
	go func() { defer close(serveDone); _ = server.Serve(listener) }()
	defer func() { _ = client.Close(); _ = server.Close(); <-serveDone }()
	go func() {
		_, _ = io.WriteString(client, "GET / HTTP/1.1\r\nHost: example.test\r\nConnection: close\r\n\r\n")
	}()
	stopReading := make(chan struct{})
	defer close(stopReading)
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		buf := make([]byte, 1024)
		for {
			select {
			case <-stopReading:
				return
			case <-ticker.C:
			}
			if _, err := client.Read(buf); err != nil {
				return
			}
		}
	}()
	start := time.Now()
	select {
	case err := <-results:
		if err != nil || time.Since(start) <= 100*time.Millisecond {
			t.Fatalf("progressing write failed or was too short: error %v, duration %v", err, time.Since(start))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("progressing write did not finish")
	}
}

func TestDownloadPacingHTTP1ProgressingGrantWaits(t *testing.T) {
	budget, err := downloadbudget.New(downloadbudget.Policy{Rate: 20, Burst: 1}, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer budget.Close()
	results := make(chan error, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := w.Write([]byte("abcdefg"))
		results <- err
	})
	cfg := &config.Config{Servers: []config.ServerConfig{{
		Listen: "test", SendTimeout: config.Duration(200 * time.Millisecond),
		Locations: []config.LocationConfig{{Match: config.MatchConfig{Type: "prefix", Path: "/"}, Root: "."}},
	}}}
	router, err := New(cfg, map[string]Builder{ActionStatic: func(config.ServerConfig, config.LocationConfig) (http.Handler, error) {
		return handler, nil
	}}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	pacing, err := middleware.DownloadPacing(budget, middleware.DownloadPacingOptions{
		WriteTimeout: time.Second, WaitTimeout: time.Second, PreserveServerDeadline: true,
		OnSelection: func(middleware.DownloadPacingSelection) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(pacing(router.For("test")))
	server.Listener = respwriter.WithSendTimeoutListener(server.Listener)
	server.Config.ConnContext = respwriter.SendTimeoutContext
	server.Start()
	defer server.Close()
	start := time.Now()
	response, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err := <-results; err != nil || readErr != nil || string(body) != "abcdefg" {
		t.Fatalf("progressing paced response = %q, write %v, read %v", body, err, readErr)
	}
	if time.Since(start) <= 200*time.Millisecond {
		t.Fatalf("probe did not exercise successive waits: %v", time.Since(start))
	}
}
