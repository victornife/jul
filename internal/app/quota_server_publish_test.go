// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/lifecycle"
	"jul/internal/quota"
	"jul/internal/server"
	"jul/internal/upstream"
)

func TestQuotaLiveSharedPolicyIndependentHostFences(t *testing.T) {
	enteredA, enteredB := make(chan struct{}), make(chan struct{})
	releaseA, releaseB := make(chan struct{}), make(chan struct{})
	unblockA := sync.OnceFunc(func() { close(releaseA) })
	unblockB := sync.OnceFunc(func() { close(releaseB) })
	defer unblockA()
	defer unblockB()
	var onceA, onceB sync.Once
	authService := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		release := releaseB
		if r.URL.Path == "/a" {
			onceA.Do(func() { close(enteredA) })
			release = releaseA
		} else {
			onceB.Do(func() { close(enteredB) })
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("X-Quota-User", "alice")
		w.WriteHeader(http.StatusOK)
	}))
	defer authService.Close()
	var dispatched atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dispatched.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer origin.Close()

	listen := freePort(t)
	cfg := config.ProxyTarget(origin.URL, listen)
	cfg.QuotaPolicies = map[string]config.QuotaPolicyConfig{
		"app": quotaServingPolicy(2, 2, map[string]config.QuotaClassConfig{
			"public": quotaServingClass(1, 1, 1, 1),
			"service": {
				Shared: config.QuotaLimitConfig{Rate: 1, Burst: 1}, PerCaller: config.QuotaLimitConfig{Rate: 1, Burst: 1},
				Principals: []config.QuotaPrincipalMatch{{Method: "forward", Domain: "services", Subject: "alice"}},
			},
		}),
	}
	cfg.Servers[0].ServerNames = []string{"a.example"}
	cfg.Servers[0].Locations[0].QuotaPolicy = "app"
	cfg.Servers[0].Locations[0].Auth = &config.AuthConfig{
		ForwardAuth:    &config.ForwardAuthConfig{URL: authService.URL + "/a", AuthResponseHeaders: []string{"X-Quota-User"}},
		QuotaPrincipal: &config.AuthQuotaPrincipalConfig{Domain: "services", ResponseHeader: "X-Quota-User"},
	}
	other := cfg.Servers[0]
	other.ServerNames = []string{"b.example"}
	other.Locations = append([]config.LocationConfig(nil), other.Locations...)
	other.Locations[0].Auth = &config.AuthConfig{
		ForwardAuth:    &config.ForwardAuthConfig{URL: authService.URL + "/b", AuthResponseHeaders: []string{"X-Quota-User"}},
		QuotaPrincipal: &config.AuthQuotaPrincipalConfig{Domain: "services", ResponseHeader: "X-Quota-User"},
	}
	cfg.Servers = append(cfg.Servers, other)
	startup, err := config.NewCandidate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := config.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "jul.toml")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	factory, cleanup := minimalFactory(t)
	factory.QuotaRuntime = newQuotaRuntime()
	live := server.New(startup.Effective, startup.Raw, lifecycle.ComputeFingerprint(startup.Effective),
		factory.Log, factory.Prepare, config.NewTOMLSource(path),
		func(_ context.Context, cfg *config.Config) error { return config.Validate(cfg) })
	ctx, cancel := context.WithCancel(context.Background())
	reloads := make(chan server.ReloadRequest, 1)
	done := make(chan error, 1)
	go func() { done <- live.Run(ctx, reloads, startup.Redaction) }()
	t.Cleanup(func() {
		unblockA()
		unblockB()
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("server shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not shut down")
		}
		cleanup()
	})
	deadline := time.Now().Add(5 * time.Second)
	for live.LiveSnapshot().Generation == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if live.LiveSnapshot().Generation == 0 {
		t.Fatal("initial server generation did not start")
	}
	client := &http.Client{Timeout: 5 * time.Second}
	type response struct {
		status int
		err    error
	}
	request := func(host string) response {
		req, err := http.NewRequest(http.MethodGet, "http://"+listen+"/hold", nil)
		if err != nil {
			return response{err: err}
		}
		req.Host = host
		resp, err := client.Do(req)
		if err != nil {
			return response{err: err}
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return response{status: resp.StatusCode}
	}
	oldA, oldB := make(chan response, 1), make(chan response, 1)
	go func() { oldA <- request("a.example") }()
	go func() { oldB <- request("b.example") }()
	for host, entered := range map[string]<-chan struct{}{"a": enteredA, "b": enteredB} {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatalf("%s request did not enter auth", host)
		}
	}
	cfg.Servers[0].Locations[0].Auth = nil
	next, err := config.NewCandidate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = config.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	result := make(chan server.ReloadResult, 1)
	generation := live.LiveSnapshot().Generation
	reloads <- server.ReloadRequest{ID: "shared-policy-scopes", Source: server.ReloadSourceAdmin, Candidate: next,
		ExpectedGeneration: generation, Result: result}
	deadline = time.Now().Add(3 * time.Second)
	for live.LiveSnapshot().Generation == generation && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if live.LiveSnapshot().Generation == generation {
		select {
		case outcome := <-result:
			t.Fatalf("reload did not publish: %+v", outcome)
		default:
			t.Fatal("reload did not publish")
		}
	}
	unblockA()
	unblockB()
	for host, item := range map[string]struct {
		ch   <-chan response
		want int
	}{"a": {oldA, http.StatusServiceUnavailable}, "b": {oldB, http.StatusOK}} {
		select {
		case got := <-item.ch:
			if got.err != nil || got.status != item.want {
				t.Fatalf("old %s request: %+v, want %d", host, got, item.want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("old %s request did not finish", host)
		}
	}
	if got := dispatched.Load(); got != 1 {
		t.Fatalf("old requests dispatched %d times, want 1", got)
	}
	if got := request("a.example"); got.err != nil || got.status != http.StatusOK {
		t.Fatalf("fresh public request: %+v", got)
	}
	if got := request("b.example"); got.err != nil || got.status != http.StatusTooManyRequests {
		t.Fatalf("shared aggregate ceiling: %+v", got)
	}
	counts := factory.QuotaRuntime.decisionSnapshot()["app"]
	if counts["enforce:"+string(quota.ReasonApplication)] != 1 {
		t.Fatalf("expected shared application denial, decisions=%v", counts)
	}
	select {
	case outcome := <-result:
		if outcome.Outcome != server.ReloadAppliedLive {
			t.Fatalf("reload: %+v", outcome)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reload did not finish")
	}
}

func TestQuotaLiveVerifierAndIndependentHostReload(t *testing.T) {
	for _, scenario := range []string{"client-ca", "client-ca-observe", "client-ca-replaced-after-prepare", "client-ca-shared-listener", "independent-host", "default-host-reordered", "https-redirect", "wildcard-exact-reorder", "disjoint-route-reorder", "cors-preflight", "withdrawn"} {
		t.Run(scenario, func(t *testing.T) {
			entered := make(chan struct{})
			releaseAuth := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(releaseAuth) })
			var enterOnce sync.Once
			auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				enterOnce.Do(func() { close(entered) })
				select {
				case <-releaseAuth:
				case <-r.Context().Done():
					return
				}
				w.Header().Set("X-Quota-User", "alice")
				w.WriteHeader(http.StatusOK)
			}))
			defer auth.Close()
			defer unblock()
			var dispatched atomic.Int64
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				dispatched.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			defer origin.Close()

			listen := freePort(t)
			cfg := config.ProxyTarget(origin.URL, listen)
			cfg.QuotaPolicies = map[string]config.QuotaPolicyConfig{
				"app": quotaServingPolicy(2, 2, map[string]config.QuotaClassConfig{
					"public": quotaServingClass(1, 1, 1, 1),
					"service": {
						Shared: config.QuotaLimitConfig{Rate: 1, Burst: 1}, PerCaller: config.QuotaLimitConfig{Rate: 1, Burst: 1},
						Principals: []config.QuotaPrincipalMatch{{Method: "forward", Domain: "services", Subject: "alice"}},
					},
				}),
			}
			if scenario == "client-ca-observe" {
				policy := cfg.QuotaPolicies["app"]
				policy.Mode = "observe"
				cfg.QuotaPolicies["app"] = policy
			}
			loc := &cfg.Servers[0].Locations[0]
			loc.QuotaPolicy = "app"
			loc.Auth = &config.AuthConfig{
				ForwardAuth:    &config.ForwardAuthConfig{URL: auth.URL, AuthResponseHeaders: []string{"X-Quota-User"}},
				QuotaPrincipal: &config.AuthQuotaPrincipalConfig{Domain: "services", ResponseHeader: "X-Quota-User"},
			}
			scheme := "http"
			var caFile string
			var replacementCA []byte
			var originalCA []byte
			transport := &http.Transport{}
			if strings.HasPrefix(scenario, "client-ca") {
				firstDir, secondDir := t.TempDir(), t.TempDir()
				firstCA, certFile, keyFile, roots, clientCert, _ := generateTestPKI(t, firstDir)
				caFile = firstCA
				replacement, _, _, _, _, _ := generateTestPKI(t, secondDir)
				var err error
				replacementCA, err = os.ReadFile(replacement)
				if err != nil {
					t.Fatal(err)
				}
				originalCA, err = os.ReadFile(caFile)
				if err != nil {
					t.Fatal(err)
				}
				cfg.Servers[0].TLS = &config.TLSConfig{Enabled: true, Cert: certFile, Key: keyFile,
					ClientAuth: &config.ClientAuthConfig{Mode: "require", CAFile: caFile}}
				transport.TLSClientConfig = &tls.Config{RootCAs: roots, Certificates: []tls.Certificate{clientCert}, MinVersion: tls.VersionTLS12}
				scheme = "https"
				if scenario == "client-ca-shared-listener" {
					other := cfg.Servers[0]
					other.ServerNames = []string{"a.example"}
					other.Locations = append([]config.LocationConfig(nil), other.Locations...)
					other.Locations[0].QuotaPolicy = ""
					other.Locations[0].Auth = nil
					cfg.Servers[0].ServerNames = []string{"b.example"}
					cfg.Servers[0].TLS = &config.TLSConfig{Enabled: true, Cert: certFile, Key: keyFile}
					cfg.Servers = []config.ServerConfig{other, cfg.Servers[0]}
				}
			} else if scenario == "wildcard-exact-reorder" {
				wildcard := cfg.Servers[0]
				wildcard.ServerNames = []string{"*.example"}
				exact := wildcard
				exact.ServerNames = []string{"b.example"}
				exact.Locations = append([]config.LocationConfig(nil), wildcard.Locations...)
				exact.Locations[0].QuotaPolicy = ""
				exact.Locations[0].Auth = nil
				def := exact
				def.ServerNames = []string{"default.example"}
				cfg.Servers = []config.ServerConfig{def, wildcard, exact}
			} else if scenario == "independent-host" {
				cfg.Servers[0].ServerNames = []string{"b.example"}
				other := cfg.Servers[0]
				other.ServerNames = []string{"a.example"}
				other.Locations = append([]config.LocationConfig(nil), other.Locations...)
				other.Locations[0].QuotaPolicy = ""
				other.Locations[0].Auth = nil
				cfg.Servers = []config.ServerConfig{other, cfg.Servers[0]}
			} else {
				cfg.Servers[0].ServerNames = []string{"b.example"}
				other := cfg.Servers[0]
				other.ServerNames = []string{"a.example"}
				other.Locations = append([]config.LocationConfig(nil), other.Locations...)
				other.Locations[0].QuotaPolicy = ""
				other.Locations[0].Auth = nil
				cfg.Servers = append(cfg.Servers, other)
			}
			if scenario == "disjoint-route-reorder" {
				other := cfg.Servers[0].Locations[0]
				other.Match = config.MatchConfig{Type: "exact", Path: "/unrelated"}
				other.QuotaPolicy, other.Auth = "", nil
				cfg.Servers[0].Locations = append(cfg.Servers[0].Locations, other)
			}
			defer transport.CloseIdleConnections()
			startup, err := config.NewCandidate(cfg)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := config.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "jul.toml")
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			factory, cleanup := minimalFactory(t)
			factory.QuotaRuntime = newQuotaRuntime()
			handlerFactory := server.HandlerFactory(factory.Prepare)
			if scenario == "client-ca-replaced-after-prepare" {
				handlerFactory = func(ctx context.Context, cfg *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
					server.RegisterPublishCheck(ctx, func() (func(), error) {
						if err := os.WriteFile(caFile, originalCA, 0o600); err != nil {
							return nil, err
						}
						return nil, nil
					})
					return factory.Prepare(ctx, cfg)
				}
			}
			live := server.New(startup.Effective, startup.Raw, lifecycle.ComputeFingerprint(startup.Effective),
				factory.Log, handlerFactory, config.NewTOMLSource(path),
				func(_ context.Context, cfg *config.Config) error { return config.Validate(cfg) })
			ctx, cancel := context.WithCancel(context.Background())
			reloads := make(chan server.ReloadRequest, 1)
			done := make(chan error, 1)
			go func() { done <- live.Run(ctx, reloads, startup.Redaction) }()
			t.Cleanup(func() {
				unblock()
				cancel()
				select {
				case err := <-done:
					if err != nil {
						t.Errorf("server shutdown: %v", err)
					}
				case <-time.After(5 * time.Second):
					t.Error("server did not shut down")
				}
				cleanup()
			})
			deadline := time.Now().Add(5 * time.Second)
			for live.LiveSnapshot().Generation == 0 && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if live.LiveSnapshot().Generation == 0 {
				t.Fatal("initial server generation did not start")
			}
			client := &http.Client{Timeout: 5 * time.Second, Transport: transport,
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			type response struct {
				status int
				err    error
			}
			oldResponse := make(chan response, 1)
			go func() {
				method := http.MethodGet
				if scenario == "cors-preflight" {
					method = http.MethodOptions
				}
				req, err := http.NewRequest(method, scheme+"://"+listen+"/hold", nil)
				if err == nil {
					if scenario == "cors-preflight" {
						req.Header.Set("Origin", "https://client.example")
						req.Header.Set("Access-Control-Request-Method", "GET")
					}
					switch scenario {
					case "independent-host", "client-ca-shared-listener":
						req.Host = "b.example"
					case "wildcard-exact-reorder":
						req.Host = "x.example"
					case "default-host-reordered":
						req.Host = "unmatched.example"
					}
					var resp *http.Response
					resp, err = client.Do(req)
					if err == nil {
						_, _ = io.Copy(io.Discard, resp.Body)
						_ = resp.Body.Close()
						oldResponse <- response{status: resp.StatusCode}
						return
					}
				}
				oldResponse <- response{err: err}
			}()
			select {
			case <-entered:
			case got := <-oldResponse:
				t.Fatalf("request finished before auth hold: %+v", got)
			case <-time.After(3 * time.Second):
				t.Fatal("request did not enter auth")
			}
			if strings.HasPrefix(scenario, "client-ca") {
				if err := os.WriteFile(caFile, replacementCA, 0o600); err != nil {
					t.Fatal(err)
				}
			} else if scenario == "independent-host" {
				cfg.Servers[0].Locations[0].Match.Path = "/changed"
			} else if scenario == "https-redirect" {
				cfg.Servers[0].RedirectHTTPS = http.StatusPermanentRedirect
			} else if scenario == "wildcard-exact-reorder" {
				cfg.Servers[1], cfg.Servers[2] = cfg.Servers[2], cfg.Servers[1]
			} else if scenario == "disjoint-route-reorder" {
				cfg.Servers[0].Locations[0], cfg.Servers[0].Locations[1] = cfg.Servers[0].Locations[1], cfg.Servers[0].Locations[0]
			} else if scenario == "cors-preflight" {
				cfg.Servers[0].Locations[0].CORS = &config.CORSConfig{
					Enabled: true, AllowedOrigins: []string{"https://client.example"}, AllowedMethods: []string{"GET"},
				}
			} else if scenario == "withdrawn" {
				cfg.Servers[0].Locations[0].Withdrawn = true
			} else {
				cfg.Servers[0], cfg.Servers[1] = cfg.Servers[1], cfg.Servers[0]
			}
			next, err := config.NewCandidate(cfg)
			if err != nil {
				t.Fatal(err)
			}
			raw, err = config.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			result := make(chan server.ReloadResult, 1)
			generation := live.LiveSnapshot().Generation
			reloads <- server.ReloadRequest{ID: scenario, Source: server.ReloadSourceAdmin, Candidate: next,
				ExpectedGeneration: generation, Result: result}
			deadline = time.Now().Add(3 * time.Second)
			for live.LiveSnapshot().Generation == generation && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if live.LiveSnapshot().Generation == generation {
				select {
				case outcome := <-result:
					t.Fatalf("reload did not publish: %+v", outcome)
				default:
					t.Fatal("reload did not publish")
				}
			}
			if strings.HasPrefix(scenario, "client-ca") {
				freshTransport := transport.Clone()
				freshTransport.DisableKeepAlives = true
				defer freshTransport.CloseIdleConnections()
				fresh := &http.Client{Timeout: 3 * time.Second, Transport: freshTransport}
				resp, err := fresh.Get(scheme + "://" + listen + "/hold")
				if err == nil {
					_ = resp.Body.Close()
					t.Fatalf("fresh connection with old client certificate returned %d", resp.StatusCode)
				}
			}
			if scenario == "https-redirect" {
				req, err := http.NewRequest(http.MethodGet, "http://"+listen+"/hold", nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Host = "b.example"
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusPermanentRedirect {
					t.Fatalf("fresh HTTP request = %d, want 308", resp.StatusCode)
				}
			}
			if scenario == "withdrawn" {
				resp, err := client.Get("http://" + listen + "/hold")
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusForbidden {
					t.Fatalf("fresh withdrawn request = %d, want 403", resp.StatusCode)
				}
			}
			unblock()
			select {
			case got := <-oldResponse:
				want := http.StatusOK
				wantDispatch := int64(1)
				if scenario != "independent-host" && scenario != "wildcard-exact-reorder" && scenario != "disjoint-route-reorder" {
					want = http.StatusServiceUnavailable
					wantDispatch = 0
				}
				withdrawalReset := scenario == "withdrawn" && got.err != nil
				if (!withdrawalReset && (got.err != nil || got.status != want)) || dispatched.Load() != wantDispatch {
					t.Fatalf("pending request: status=%d error=%v dispatches=%d, want %d/%d",
						got.status, got.err, dispatched.Load(), want, wantDispatch)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("pending request did not finish")
			}
			if scenario == "https-redirect" || scenario == "cors-preflight" || scenario == "withdrawn" {
				factory.QuotaRuntime.mu.Lock()
				state := factory.QuotaRuntime.policies["app"]
				factory.QuotaRuntime.mu.Unlock()
				if full, _ := state.enforce.RefillStatus(); !full {
					t.Fatal("retired admission charged quota after publication")
				}
			}
			if scenario == "cors-preflight" {
				req, err := http.NewRequest(http.MethodOptions, "http://"+listen+"/hold", nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Origin", "https://client.example")
				req.Header.Set("Access-Control-Request-Method", "GET")
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusNoContent || dispatched.Load() != 0 {
					t.Fatalf("fresh preflight: status=%d dispatches=%d, want 204/0", resp.StatusCode, dispatched.Load())
				}
			}
			select {
			case outcome := <-result:
				if outcome.Outcome != server.ReloadAppliedLive {
					t.Fatalf("reload: %+v", outcome)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("reload did not finish")
			}
		})
	}
}

func TestQuotaLiveRouteReorderFencesPendingAuthorization(t *testing.T) {
	for _, competingPolicy := range []string{"app", ""} {
		t.Run("competing-policy="+competingPolicy, func(t *testing.T) {
			authEntered := make(chan struct{})
			authRelease := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(authRelease) })
			var entered sync.Once
			authService := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				entered.Do(func() { close(authEntered) })
				select {
				case <-authRelease:
				case <-r.Context().Done():
					return
				}
				w.Header().Set("X-Quota-User", "alice")
				w.WriteHeader(http.StatusOK)
			}))
			defer authService.Close()
			defer unblock()
			deniedAuth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusForbidden)
			}))
			defer deniedAuth.Close()
			var dispatched atomic.Int64
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				dispatched.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			defer origin.Close()
			listen := freePort(t)
			makeConfig := func(reordered bool) *config.Config {
				cfg := config.ProxyTarget(origin.URL, listen)
				cfg.QuotaPolicies = map[string]config.QuotaPolicyConfig{
					"app": quotaServingPolicy(2, 2, map[string]config.QuotaClassConfig{
						"public": quotaServingClass(1, 1, 1, 1),
						"service": {
							Shared: config.QuotaLimitConfig{Rate: 1, Burst: 1}, PerCaller: config.QuotaLimitConfig{Rate: 1, Burst: 1},
							Principals: []config.QuotaPrincipalMatch{{Method: "forward", Domain: "services", Subject: "alice"}},
						},
					}),
				}
				allow := cfg.Servers[0].Locations[0]
				allow.Match = config.MatchConfig{Type: "regex", Path: "^/"}
				allow.QuotaPolicy = "app"
				allow.Auth = &config.AuthConfig{
					ForwardAuth:    &config.ForwardAuthConfig{URL: authService.URL, AuthResponseHeaders: []string{"X-Quota-User"}},
					QuotaPrincipal: &config.AuthQuotaPrincipalConfig{Domain: "services", ResponseHeader: "X-Quota-User"},
				}
				deny := allow
				deny.Match = config.MatchConfig{Type: "regex", Path: "^/hold"}
				deny.QuotaPolicy = competingPolicy
				deny.Auth = &config.AuthConfig{ForwardAuth: &config.ForwardAuthConfig{URL: deniedAuth.URL}}
				cfg.Servers[0].Locations = []config.LocationConfig{allow, deny}
				if reordered {
					cfg.Servers[0].Locations[0], cfg.Servers[0].Locations[1] = cfg.Servers[0].Locations[1], cfg.Servers[0].Locations[0]
				}
				return cfg
			}
			initial := makeConfig(false)
			startup, err := config.NewCandidate(initial)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := config.Marshal(initial)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "jul.toml")
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			factory, cleanup := minimalFactory(t)
			factory.QuotaRuntime = newQuotaRuntime()
			live := server.New(startup.Effective, startup.Raw, lifecycle.ComputeFingerprint(startup.Effective),
				factory.Log, factory.Prepare, config.NewTOMLSource(path),
				func(_ context.Context, cfg *config.Config) error { return config.Validate(cfg) })
			ctx, cancel := context.WithCancel(context.Background())
			reloads := make(chan server.ReloadRequest, 1)
			done := make(chan error, 1)
			go func() { done <- live.Run(ctx, reloads, startup.Redaction) }()
			t.Cleanup(func() {
				unblock()
				cancel()
				select {
				case err := <-done:
					if err != nil {
						t.Errorf("server shutdown: %v", err)
					}
				case <-time.After(5 * time.Second):
					t.Error("server did not shut down")
				}
				cleanup()
			})
			deadline := time.Now().Add(5 * time.Second)
			for live.LiveSnapshot().Generation == 0 && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if live.LiveSnapshot().Generation == 0 {
				t.Fatal("initial server generation did not start")
			}
			client := &http.Client{Timeout: 5 * time.Second}
			type response struct {
				status int
				err    error
			}
			oldResponse := make(chan response, 1)
			go func() {
				resp, err := client.Get("http://" + listen + "/hold")
				if err != nil {
					oldResponse <- response{err: err}
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				oldResponse <- response{status: resp.StatusCode}
			}()
			select {
			case <-authEntered:
			case result := <-oldResponse:
				t.Fatalf("old request finished before authentication hold: %+v", result)
			case <-time.After(3 * time.Second):
				t.Fatal("old request did not enter authentication")
			}
			next := makeConfig(true)
			candidate, err := config.NewCandidate(next)
			if err != nil {
				t.Fatal(err)
			}
			raw, err = config.Marshal(next)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			result := make(chan server.ReloadResult, 1)
			generation := live.LiveSnapshot().Generation
			reloads <- server.ReloadRequest{
				ID: "route-reorder", Source: server.ReloadSourceAdmin, Candidate: candidate,
				ExpectedGeneration: generation, Result: result,
			}
			deadline = time.Now().Add(3 * time.Second)
			for live.LiveSnapshot().Generation == generation && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if live.LiveSnapshot().Generation == generation {
				t.Fatal("route reorder did not publish")
			}
			fresh, err := client.Get("http://" + listen + "/hold")
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, fresh.Body)
			_ = fresh.Body.Close()
			if fresh.StatusCode != http.StatusForbidden {
				t.Fatalf("fresh reordered request status=%d, want 403", fresh.StatusCode)
			}
			unblock()
			select {
			case result := <-oldResponse:
				if result.err != nil || result.status != http.StatusServiceUnavailable {
					t.Fatalf("old authorized request after publication: status=%d error=%v, want fenced 503", result.status, result.err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("old request did not finish after auth release")
			}
			if dispatched.Load() != 0 {
				t.Fatal("stale authorization reached the origin after route reorder")
			}
			select {
			case outcome := <-result:
				if outcome.Outcome != server.ReloadAppliedLive {
					t.Fatalf("route reorder reload: %+v", outcome)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("route reorder did not finish draining")
			}
		})
	}
}

func TestQuotaCapacityGrowthDuringPrepareRejectsReloadAndKeepsServing(t *testing.T) {
	listen := freePort(t)
	backend := func(body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, body)
		}))
	}
	firstBackend := backend("current")
	defer firstBackend.Close()
	middleBackend := backend("middle")
	defer middleBackend.Close()
	nextBackend := backend("candidate")
	defer nextBackend.Close()

	makeConfig := func(prefix, target string) *config.Config {
		cfg := config.ProxyTarget(target, listen)
		classes := make(map[string]config.QuotaClassConfig, 8)
		classes["public"] = config.QuotaClassConfig{
			Shared:    config.QuotaLimitConfig{Rate: 8, Burst: 8},
			PerCaller: config.QuotaLimitConfig{Rate: 1, Burst: 1},
		}
		for i := 1; i <= 7; i++ {
			classes[fmt.Sprintf("%s-%d", prefix, i)] = config.QuotaClassConfig{
				Shared:    config.QuotaLimitConfig{Rate: 8, Burst: 8},
				PerCaller: config.QuotaLimitConfig{Rate: 1, Burst: 1},
			}
		}
		cfg.QuotaPolicies = map[string]config.QuotaPolicyConfig{
			"app": {Mode: "enforce", Rate: 80, Burst: 80, MaxCallers: 1, Classes: classes},
		}
		cfg.Servers[0].Locations[0].QuotaPolicy = "app"
		return cfg
	}

	runtime := newQuotaRuntime()
	oldPolicy := makeConfig("old", firstBackend.URL)
	if err := config.Validate(oldPolicy); err != nil {
		t.Fatalf("validate initial policy: %v", err)
	}
	oldCandidate := prepareQuotaCandidate(t, runtime, oldPolicy)
	oldCandidate.Commit()
	coordinator := oldCandidate.Binding("app").state.enforce
	for name := range oldPolicy.QuotaPolicies["app"].Classes {
		if name == "public" {
			continue
		}
		if got, err := coordinator.Admit(name, name); err != nil || !got.Allowed {
			t.Fatalf("deplete old class %q = %+v, %v", name, got, err)
		}
	}
	time.Sleep(110 * time.Millisecond)
	current := makeConfig("current", firstBackend.URL)
	if err := config.Validate(current); err != nil {
		t.Fatalf("validate serving policy: %v", err)
	}
	currentCandidate := prepareQuotaCandidate(t, runtime, current)
	currentCandidate.Commit()

	startup, err := config.NewCandidate(current)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := config.Marshal(current)
	if err != nil {
		t.Fatal(err)
	}
	sourcePath := filepath.Join(t.TempDir(), "jul.toml")
	if err := os.WriteFile(sourcePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	factory, cleanupFactory := minimalFactory(t)
	factory.QuotaRuntime = runtime
	var lateAdmissionClass atomic.Value
	lateAdmissionClass.Store("current-7")
	handlerFactory := server.HandlerFactory(func(ctx context.Context, cfg *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
		class := lateAdmissionClass.Load().(string)
		server.RegisterPublishCheck(ctx, func() (func(), error) {
			if got, err := coordinator.Admit(class, "caller-arrived-after-prepare"); err != nil || !got.Allowed {
				return nil, fmt.Errorf("late admission = %+v, %v", got, err)
			}
			return func() {}, nil
		})
		return factory.Prepare(ctx, cfg)
	})
	liveServer := server.New(
		startup.Effective,
		startup.Raw,
		lifecycle.ComputeFingerprint(startup.Effective),
		factory.Log,
		handlerFactory,
		config.NewTOMLSource(sourcePath),
		func(_ context.Context, candidate *config.Config) error { return config.Validate(candidate) },
	)
	ctx, cancel := context.WithCancel(context.Background())
	reloads := make(chan server.ReloadRequest, 1)
	runDone := make(chan error, 1)
	go func() { runDone <- liveServer.Run(ctx, reloads, startup.Redaction) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-runDone:
			if err != nil {
				t.Errorf("server shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not stop after cancellation")
		}
		cleanupFactory()
	})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := liveServer.LiveSnapshot().Listeners[listen]; ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	initialGeneration := liveServer.LiveSnapshot().Generation
	if initialGeneration == 0 {
		t.Fatal("initial generation did not become live")
	}

	publish := func(id string, expectedGeneration uint64, candidateCfg *config.Config) server.ReloadResult {
		t.Helper()
		candidate, err := config.NewCandidate(candidateCfg)
		if err != nil {
			t.Fatal(err)
		}
		candidateRaw, err := config.Marshal(candidateCfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(sourcePath, candidateRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		result := make(chan server.ReloadResult, 1)
		reloads <- server.ReloadRequest{
			ID:                 id,
			Source:             server.ReloadSourceAdmin,
			Candidate:          candidate,
			ExpectedGeneration: expectedGeneration,
			Result:             result,
		}
		select {
		case outcome := <-result:
			return outcome
		case <-time.After(5 * time.Second):
			t.Fatalf("reload %q did not complete", id)
			return server.ReloadResult{}
		}
	}

	middleCfg := makeConfig("current", middleBackend.URL)
	delete(middleCfg.QuotaPolicies["app"].Classes, "current-7")
	middleCfg.QuotaPolicies["app"].Classes["middle-7"] = config.QuotaClassConfig{
		Shared:    config.QuotaLimitConfig{Rate: 8, Burst: 8},
		PerCaller: config.QuotaLimitConfig{Rate: 1, Burst: 1},
	}
	firstOutcome := publish("quota-fill-last-retired-slot", initialGeneration, middleCfg)
	if firstOutcome.Outcome != server.ReloadAppliedLive {
		t.Fatalf("first reload outcome=%q phase=%q error=%q; want successful capacity-filling publish", firstOutcome.Outcome, firstOutcome.FailedPhase, firstOutcome.Error)
	}

	lateAdmissionClass.Store("current-1")
	candidateCfg := makeConfig("current", nextBackend.URL)
	delete(candidateCfg.QuotaPolicies["app"].Classes, "current-7")
	candidateCfg.QuotaPolicies["app"].Classes["middle-7"] = config.QuotaClassConfig{
		Shared:    config.QuotaLimitConfig{Rate: 8, Burst: 8},
		PerCaller: config.QuotaLimitConfig{Rate: 1, Burst: 1},
	}
	delete(candidateCfg.QuotaPolicies["app"].Classes, "current-1")
	candidateCfg.QuotaPolicies["app"].Classes["next-1"] = config.QuotaClassConfig{
		Shared:    config.QuotaLimitConfig{Rate: 8, Burst: 8},
		PerCaller: config.QuotaLimitConfig{Rate: 1, Burst: 1},
	}
	outcome := publish("quota-caller-growth", liveServer.LiveSnapshot().Generation, candidateCfg)
	if outcome.Outcome == server.ReloadAppliedLive || outcome.FailedPhase != "publish" ||
		!strings.Contains(outcome.Error, "class-state registry is full") {
		t.Fatalf("reload outcome=%q phase=%q error=%q; want clean publish rejection", outcome.Outcome, outcome.FailedPhase, outcome.Error)
	}
	if got := liveServer.LiveSnapshot().Generation; got != initialGeneration+1 {
		t.Fatalf("failed reload published generation %d, want unchanged %d", got, initialGeneration+1)
	}
	if got := liveServer.LiveSnapshot().EffectiveConfig.Servers[0].Locations[0].ProxyPass; got != middleBackend.URL {
		t.Fatalf("failed reload changed live upstream to %q", got)
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + listen + "/")
	if err != nil {
		t.Fatalf("request current generation after rejected reload: %v", err)
	}
	body, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if resp.StatusCode != http.StatusOK || string(body) != "middle" {
		t.Fatalf("current generation response=(%d,%q), want (200,middle)", resp.StatusCode, body)
	}
}

func TestQuotaStateSurvivesServerPublishAndRollback(t *testing.T) {
	// Let the live listener claim an ephemeral port in a single bind.
	const listen = "127.0.0.1:0"
	backend := func(body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, body)
		}))
	}
	firstBackend := backend("first")
	defer firstBackend.Close()
	secondBackend := backend("second")
	defer secondBackend.Close()

	makeConfig := func(target string) *config.Config {
		cfg := config.ProxyTarget(target, listen)
		cfg.QuotaPolicies = map[string]config.QuotaPolicyConfig{
			"api": {
				Mode:       "enforce",
				Rate:       1,
				Burst:      1,
				MaxCallers: 16,
				Classes: map[string]config.QuotaClassConfig{
					"public": {
						Shared:    config.QuotaLimitConfig{Rate: 1, Burst: 1},
						PerCaller: config.QuotaLimitConfig{Rate: 1, Burst: 1},
					},
				},
			},
		}
		cfg.Servers[0].Locations[0].QuotaPolicy = "api"
		return cfg
	}

	initial := makeConfig(firstBackend.URL)
	initialCandidate, err := config.NewCandidate(initial)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := config.Marshal(initial)
	if err != nil {
		t.Fatal(err)
	}
	sourcePath := filepath.Join(t.TempDir(), "jul.toml")
	if err := os.WriteFile(sourcePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	factory, cleanupFactory := minimalFactory(t)
	factory.QuotaRuntime = newQuotaRuntime()
	handlerFactory := server.HandlerFactory(func(ctx context.Context, cfg *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
		return factory.Prepare(ctx, cfg)
	})

	// Use a real server listener and the production three-phase publish path;
	// only the upstream itself is provided by an httptest server.
	liveServer := server.New(
		initialCandidate.Effective,
		initialCandidate.Raw,
		lifecycle.ComputeFingerprint(initialCandidate.Effective),
		factory.Log,
		handlerFactory,
		config.NewTOMLSource(sourcePath),
		func(_ context.Context, candidate *config.Config) error { return config.Validate(candidate) },
	)
	ctx, cancel := context.WithCancel(context.Background())
	reloads := make(chan server.ReloadRequest, 1)
	runDone := make(chan error, 1)
	go func() {
		runDone <- liveServer.Run(ctx, reloads, initialCandidate.Redaction)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-runDone:
			if err != nil {
				t.Errorf("server shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server did not stop after cancellation")
		}
		cleanupFactory()
	})

	var address string
	waitUntil := time.Now().Add(5 * time.Second)
	for time.Now().Before(waitUntil) {
		snapshot := liveServer.LiveSnapshot()
		if listener, ok := snapshot.Listeners[listen]; ok && snapshot.Generation != 0 && listener.BoundAddr != "" {
			address = listener.BoundAddr
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if address == "" {
		t.Fatal("server did not publish a bound listener")
	}

	client := &http.Client{Timeout: 2 * time.Second}
	request := func() (int, string) {
		t.Helper()
		resp, err := client.Get("http://" + address + "/")
		if err != nil {
			t.Fatalf("request Jul listener: %v", err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read Jul response: %v", err)
		}
		return resp.StatusCode, string(body)
	}
	publish := func(id string, cfg *config.Config) {
		t.Helper()
		raw, err := config.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(sourcePath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		candidate, err := config.NewCandidate(cfg)
		if err != nil {
			t.Fatal(err)
		}
		result := make(chan server.ReloadResult, 1)
		reloads <- server.ReloadRequest{
			ID:                 id,
			Source:             server.ReloadSourceAdmin,
			Candidate:          candidate,
			ExpectedGeneration: liveServer.LiveSnapshot().Generation,
			Result:             result,
		}
		select {
		case outcome := <-result:
			if outcome.Outcome != server.ReloadAppliedLive {
				t.Fatalf("reload %q outcome=%q failed_phase=%q error=%q", id, outcome.Outcome, outcome.FailedPhase, outcome.Error)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("reload %q did not complete", id)
		}
	}

	if status, body := request(); status != http.StatusOK || body != "first" {
		t.Fatalf("initial request = (%d, %q), want (200, first)", status, body)
	}
	lastAdmission := time.Now()

	publish("quota-publish", makeConfig(secondBackend.URL))
	if elapsed := time.Since(lastAdmission); elapsed >= time.Second {
		t.Fatalf("publish took %s after the last admission; fixture no longer distinguishes preserved state from a reset", elapsed)
	}
	if got := liveServer.LiveSnapshot().EffectiveConfig.Servers[0].Locations[0].ProxyPass; got != secondBackend.URL {
		t.Fatalf("published upstream = %q, want %q", got, secondBackend.URL)
	}
	if status, _ := request(); status != http.StatusTooManyRequests {
		t.Fatalf("request after server publish = %d, want 429 with the original depleted budget", status)
	}

	if elapsed := time.Since(lastAdmission); elapsed >= time.Second {
		t.Fatalf("publish and verification took %s after the last admission; fixture no longer distinguishes preserved state from a reset", elapsed)
	}
	publish("quota-rollback", initial)
	if elapsed := time.Since(lastAdmission); elapsed >= time.Second {
		t.Fatalf("rollback took %s after the last admission; fixture no longer distinguishes preserved state from a reset", elapsed)
	}
	if got := liveServer.LiveSnapshot().EffectiveConfig.Servers[0].Locations[0].ProxyPass; got != firstBackend.URL {
		t.Fatalf("rolled-back upstream = %q, want %q", got, firstBackend.URL)
	}
	if status, _ := request(); status != http.StatusTooManyRequests {
		t.Fatalf("request after server rollback = %d, want 429 with the original depleted budget", status)
	}
}
