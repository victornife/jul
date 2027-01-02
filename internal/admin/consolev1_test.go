// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/observability"
	"jul/internal/server"
)

func TestRuntimeOverviewUsesLiveSnapshotWhenSourceUnavailable(t *testing.T) {
	live := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":8080",
		Locations: []config.LocationConfig{{
			Match:     config.MatchConfig{Type: "prefix", Path: "/"},
			ProxyPass: "http://backend",
		}},
	}}}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) {
			return nil, errors.New("config source unavailable")
		},
		LiveSnapshot: func() server.LiveSnapshot {
			return server.LiveSnapshot{RawConfig: live, EffectiveConfig: live}
		},
	})

	rr := httptest.NewRecorder()
	s.handleRuntimeOverview(rr, httptest.NewRequest(http.MethodGet, "/api/runtime/overview", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("runtime overview: %d %s", rr.Code, rr.Body.String())
	}
	var overview RuntimeOverview
	if err := json.Unmarshal(rr.Body.Bytes(), &overview); err != nil {
		t.Fatal(err)
	}
	if len(overview.Status) == 0 {
		t.Fatalf("live status unavailable after source failure: %s", rr.Body.String())
	}
}

func TestRuntimeOverviewDoesNotBlockOnPendingRestartRefresh(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	live := server.LiveSnapshot{Generation: 1, RawConfig: &config.Config{}}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LiveSnapshot: func() server.LiveSnapshot { return live },
		PendingRestartCheck: func(server.LiveSnapshot) []string {
			close(entered)
			<-release
			return []string{"cache"}
		},
	})

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rr := httptest.NewRecorder()
		s.handleRuntimeOverview(rr, httptest.NewRequest(http.MethodGet, "/api/runtime/overview", nil))
		done <- rr
	}()

	select {
	case rr := <-done:
		if rr.Code != http.StatusOK {
			t.Fatalf("runtime overview: %d %s", rr.Code, rr.Body.String())
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Overview blocked on pending-restart refresh")
	}
	select {
	case <-entered:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("pending-restart refresh did not start")
	}
	close(release)

	deadline := time.Now().Add(time.Second)
	for {
		rr := httptest.NewRecorder()
		s.handleRuntimeOverview(rr, httptest.NewRequest(http.MethodGet, "/api/runtime/overview", nil))
		if strings.Contains(rr.Body.String(), `"pending_restart":["cache"]`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("refreshed pending restart not published: %s", rr.Body.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRuntimeOverviewCachesAuthorityOffPollingPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jul.toml")
	if err := os.WriteFile(path, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	live := server.LiveSnapshot{Generation: 1, RawConfig: &config.Config{}}
	initial := ConfigAuthorityStatus{
		Mode:        "file_owned",
		Source:      "config_source",
		ConfigState: "file_owned_clean",
	}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		ConfigPath:               path,
		AuthorityOverviewInitial: &initial,
		LiveSnapshot: func() server.LiveSnapshot {
			return live
		},
		Authority: func() ConfigAuthorityStatus {
			if calls.Add(1) == 1 {
				close(entered)
				<-release
			}
			return ConfigAuthorityStatus{
				Mode:        "file_owned",
				Source:      "config_source",
				ConfigState: "file_owned_clean",
			}
		},
	})

	for range 4 {
		rr := httptest.NewRecorder()
		s.handleRuntimeOverview(rr, httptest.NewRequest(http.MethodGet, "/api/runtime/overview", nil))
		if rr.Code != http.StatusOK ||
			!strings.Contains(rr.Body.String(), `"config_authority":"file_owned"`) {
			t.Fatalf("initial authority: %d %s", rr.Code, rr.Body.String())
		}
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("authority assessments for unchanged source = %d, want 0", got)
	}

	if err := os.WriteFile(path, []byte("changed-source\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rr := httptest.NewRecorder()
		s.handleRuntimeOverview(rr, httptest.NewRequest(http.MethodGet, "/api/runtime/overview", nil))
		done <- rr
	}()
	select {
	case rr := <-done:
		if rr.Code != http.StatusOK {
			t.Fatalf("runtime overview: %d %s", rr.Code, rr.Body.String())
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Overview blocked on authority refresh")
	}
	<-entered
	close(release)

	deadline := time.Now().Add(time.Second)
	for calls.Load() != 1 {
		rr := httptest.NewRecorder()
		s.handleRuntimeOverview(rr, httptest.NewRequest(http.MethodGet, "/api/runtime/overview", nil))
		if time.Now().After(deadline) {
			t.Fatal("source change did not schedule authority refresh")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTLSProjectionUsesLiveSnapshotWhenSourceUnavailable(t *testing.T) {
	live := &config.Config{Servers: []config.ServerConfig{{
		Listen:      ":443",
		ServerNames: []string{"example.test"},
		TLS:         &config.TLSConfig{Enabled: true},
	}}}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) {
			return nil, errors.New("config source unavailable")
		},
		LiveSnapshot: func() server.LiveSnapshot {
			return server.LiveSnapshot{RawConfig: live, EffectiveConfig: live}
		},
		Certs: func() []CertStatus {
			return []CertStatus{{
				Listen:      ":443",
				ServerNames: []string{"example.test"},
				NotAfter:    time.Now().Add(time.Hour),
			}}
		},
	})

	rr := httptest.NewRecorder()
	s.handleTLS(rr, httptest.NewRequest(http.MethodGet, "/api/tls", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("TLS projection: %d %s", rr.Code, rr.Body.String())
	}
	var certs []CertProjection
	if err := json.Unmarshal(rr.Body.Bytes(), &certs); err != nil {
		t.Fatal(err)
	}
	if len(certs) != 1 || certs[0].Listen != ":443" || certs[0].DaysLeft == nil {
		t.Fatalf("live TLS projection unavailable: %+v", certs)
	}
}

// validTOML returns a marshaled, validate-passing starter config for tests.
func validTOML(t *testing.T, dir, listen string) []byte {
	t.Helper()
	raw, err := config.Marshal(config.ServeDir(dir, listen))
	if err != nil {
		t.Fatalf("marshal starter config: %v", err)
	}
	return raw
}

func TestUpstreamsAPI(t *testing.T) {
	want := []UpstreamStatus{{
		Name:     "api",
		Strategy: "round_robin",
		Backends: []BackendStatus{
			{Address: "10.0.0.1:80", Weight: 1, State: "available", Inflight: 2},
			{Address: "10.0.0.2:80", Weight: 3, State: "health_unhealthy", Inflight: 0},
		},
	}}
	s := newTestServer(t, config.AdminConfig{}, Deps{Upstreams: func() []UpstreamStatus { return want }})
	h := s.routes()

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/upstreams", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var got []UpstreamStatus
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got) != 1 || got[0].Name != "api" || len(got[0].Backends) != 2 {
		t.Fatalf("unexpected payload: %+v", got)
	}
	if got[0].Backends[1].State != "health_unhealthy" {
		t.Errorf("second backend state = %q, want health_unhealthy", got[0].Backends[1].State)
	}
}

func TestUpstreamsAPINilHookReturnsEmptyArray(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{}, Deps{})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/upstreams", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	if strings.TrimSpace(rr.Body.String()) != "[]" {
		t.Errorf("body = %q, want []", rr.Body.String())
	}
}

func TestCertsAPI(t *testing.T) {
	want := []CertStatus{{ServerNames: []string{"example.com"}, Source: "file", Subject: "example.com"}}
	s := newTestServer(t, config.AdminConfig{}, Deps{Certs: func() []CertStatus { return want }})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/certs", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var got []CertStatus
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got) != 1 || got[0].Source != "file" {
		t.Fatalf("unexpected payload: %+v", got)
	}
}

func TestWizardGeneratesValidConfig(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{}, Deps{})
	h := s.routes()

	cases := []struct {
		name string
		body string
		want string
	}{
		{"serve", `{"mode":"serve","path":"./public","listen":":8080"}`, "[[servers]]"},
		{"proxy", `{"mode":"proxy","target":":3000"}`, "proxy_pass"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/wizard", strings.NewReader(tc.body))
			h.ServeHTTP(rr, req)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body %s)", rr.Code, rr.Body.String())
			}
			var resp struct {
				TOML string `json:"toml"`
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if !strings.Contains(resp.TOML, tc.want) {
				t.Errorf("generated TOML missing %q:\n%s", tc.want, resp.TOML)
			}
			// The generated config must itself pass validation.
			c, err := config.Parse([]byte(resp.TOML))
			if err != nil {
				t.Fatalf("parse generated: %v", err)
			}
			if err := config.Validate(c); err != nil {
				t.Fatalf("generated config invalid: %v", err)
			}
		})
	}
}

func TestStatusAPI(t *testing.T) {
	cfg := &config.Config{
		AdmissionPolicies: map[string]config.AdmissionPolicyConfig{"edge": {}},
		QuotaPolicies: map[string]config.QuotaPolicyConfig{
			"app": {
				Mode: "enforce", Rate: 100, Burst: 100, MaxCallers: 100,
				Classes: map[string]config.QuotaClassConfig{
					"public": {
						Shared:    config.QuotaLimitConfig{Rate: 100, Burst: 100},
						PerCaller: config.QuotaLimitConfig{Rate: 100, Burst: 100},
					},
				},
			},
		},
		Servers: []config.ServerConfig{{
			Listen: ":8443",
			TLS: &config.TLSConfig{
				Enabled:    true,
				ClientAuth: &config.ClientAuthConfig{Mode: "require", CAFile: "ca.pem"},
				ACME:       &config.ACMEConfig{Enabled: true, Challenge: "dns-01", DNSProvider: "rfc2136"},
			},
			HTTP3:         &config.HTTP3Config{Enabled: true},
			ClientAddress: &config.ClientAddressConfig{TrustedProxies: []string{"10.0.0.0/8"}},
			SendTimeout:   config.Duration(time.Minute),
			Locations: []config.LocationConfig{
				{Root: "./public", Cache: true, QuotaPolicy: "app", AdmissionPolicy: "edge"},
				{ProxyPass: "https://127.0.0.1:9000", Auth: &config.AuthConfig{}, RequireClientCert: true, UploadPacingMethods: []string{"PUT"}},
				{GRPCTranscode: &config.GRPCTranscodeConfig{Target: "127.0.0.1:50051"}},
			},
		}},
		Upstreams: []config.UpstreamConfig{{
			WebSocketUpstreamProtocol: "http3",
			Name:                      "api",
			HealthCheck:               &config.HealthCheckConfig{Enabled: true},
			Discovery:                 &config.DiscoveryConfig{Type: "dns"},
			Resilience: &config.ResilienceConfig{
				RetryOn:   []string{"http_503"},
				CircuitOn: []string{"http_500", "http_503"},
			},
		}, {
			Name:     "sessions",
			Servers:  []config.UpstreamServer{{Address: "127.0.0.1:9001", Maintenance: true}, {Address: "127.0.0.1:9002"}, {Address: "127.0.0.1:9003", Backup: true}},
			Strategy: "consistent_hash",
			Hash:     &config.HashConfig{Key: "cookie", Name: "sid"},
		}, {
			Name:             "web",
			Discovery:        &config.DiscoveryConfig{Type: "kubernetes", Kubernetes: &config.KubernetesDiscovery{AuthoritativeEmpty: true}},
			FallbackUpstream: "sessions",
		}, {
			Name:      "worker",
			Discovery: &config.DiscoveryConfig{Type: "kubernetes", Kubernetes: &config.KubernetesDiscovery{}},
		}},
		Compression:    config.CompressionConfig{Enabled: config.Bool(true), Encoders: []string{"gzip", "br"}},
		Observability:  config.ObservabilityConfig{Metrics: config.MetricsConfig{RouteLabel: true}},
		RateLimit:      config.RateLimitConfig{Enabled: true, Rate: 100},
		DownloadPacing: &config.DownloadPacingConfig{Enabled: true, RateBytesPerSecond: 262144, BurstBytes: 65536},
		UploadPacing:   &config.UploadPacingConfig{Enabled: true, RateBytesPerSecond: 1048576, BurstBytes: 65536},
		Cache:          config.CacheConfig{Enabled: true, Lock: true, LockTimeout: config.Duration(5 * time.Second)},
		Admin:          config.AdminConfig{Enabled: true, Listen: "127.0.0.1:9090"},
	}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		Metrics:                     http.NewServeMux(),
		LoadConfig:                  func() (*config.Config, error) { return cfg, nil },
		HTTP2ExtendedConnectEnabled: true,
		HTTP3Compiled:               true,
		MCPRunning:                  func() bool { return true },
	})

	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var got []FeatureStatus
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	active := map[string]bool{}
	statusRows := map[string]FeatureStatus{}
	for _, f := range got {
		active[f.Name] = f.Active
		statusRows[f.Name] = f
	}
	wantActive := []string{
		"MCP HTTPS listener", "Configuration diagnosis",
		"Virtual hosts", "Static file serving", "Reverse proxy", "Response cache",
		"Downstream send timeout",
		"Compression", "Rate limiting", "Download pacing", "Upload pacing", "Early admission", "Application quotas", "TLS", "Mutual TLS (client certs)", "ACME DNS-01 (RFC 2136)",
		"Access control (auth)", "Trusted client address", "HTTP/3 (QUIC)",
		"WebSocket Extended CONNECT (HTTP/2)", "WebSocket Extended CONNECT (HTTP/3)",
		"WebSocket upstream HTTP/3",
		"gRPC transcoding", "Upstream pools", "Active health checks", "Service discovery",
		"Consistent-hash affinity", "Application outcome policy", "Dynamic HTTP fallback",
		"Prometheus metrics", "Access log", "Backend dial-failure accounting",
		"Per-route HTTP metrics",
		"Admin transport security", "Supported external admin API",
	}
	for _, name := range wantActive {
		if v, ok := active[name]; !ok {
			t.Errorf("missing capability %q", name)
		} else if !v {
			t.Errorf("capability %q = inactive, want active", name)
		}
		if got := statusRows["Service discovery"].Detail; got != "3 pools (dns, kubernetes); authoritative empty enabled on 1 pool" {
			t.Errorf("service discovery detail = %q, want count of pools opting into authoritative empty", got)
		}
	}
	if got := statusRows["Application quotas"].Detail; got != "1 policy; 1 attached route" {
		t.Errorf("application quota status detail = %q, want bounded policy and route counts", got)
	}
	if got := statusRows["Dynamic HTTP fallback"].Detail; got != "1 configured pool pair" {
		t.Errorf("dynamic HTTP fallback detail = %q", got)
	}
	if got := statusRows["Early admission"].Detail; got != "1 policy; 1 attached route" {
		t.Errorf("early admission status detail = %q, want bounded policy and route counts", got)
	}
	if got := statusRows["Download pacing"].Detail; !strings.Contains(got, "262144 bytes/s") || !strings.Contains(got, "not network emission") {
		t.Errorf("download pacing status detail = %q", got)
	}
	if got := statusRows["Upload pacing"].Detail; !strings.Contains(got, "1048576 bytes/s") || !strings.Contains(got, "1 opted-in route;") ||
		!strings.Contains(got, "max duration 1h0m0s") {
		t.Errorf("upload pacing status detail = %q", got)
	}
	if got := statusRows["Configuration diagnosis"].Detail; !strings.Contains(got, "configured-source comparison") ||
		!strings.Contains(got, "diagnose:disk") || !strings.Contains(got, "diagnose:tls-check") ||
		!strings.Contains(got, "route auth uses a stable route ID and observability:read") {
		t.Errorf("configuration diagnosis status detail = %q", got)
	}
	if got := statusRows["Member maintenance"]; !got.Active || got.Detail != "1 member in 1 pool" {
		t.Errorf("member maintenance status = %+v, want one drained member", got)
	}
	if got := statusRows["Standby members"]; !got.Active || got.Detail != "1 member in 1 pool" {
		t.Errorf("standby members status = %+v, want one standby member", got)
	}
	wantInactive := []string{"FastCGI / uWSGI", "gRPC passthrough", "L4 stream proxy", "WASM plugins", "Secret references", "Web application firewall (WAF)"}
	for _, name := range wantInactive {
		if active[name] {
			t.Errorf("capability %q = active, want inactive", name)
		}
	}
}

func TestStatusAPIEarlyAdmissionRequiresAttachedRoute(t *testing.T) {
	tests := []struct {
		name   string
		config *config.Config
		detail string
	}{
		{name: "unconfigured", config: &config.Config{}, detail: ""},
		{
			name:   "configured but unattached",
			config: &config.Config{AdmissionPolicies: map[string]config.AdmissionPolicyConfig{"edge": {}}},
			detail: "1 policy",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			row, ok := statusRows(t, tt.config)["Early admission"]
			if !ok || row.Active || row.Detail != tt.detail {
				t.Fatalf("early admission status = %+v, exists=%v; want inactive detail %q", row, ok, tt.detail)
			}
		})
	}
}

func TestStatusAPIDownloadPacingReportsLiveAndRetainedWaits(t *testing.T) {
	cfg := &config.Config{DownloadPacing: &config.DownloadPacingConfig{
		Enabled: true, RateBytesPerSecond: 262144, BurstBytes: 65536,
	}}
	snapshot := observability.DownloadPacingMetricsSnapshot{
		Enabled: true, Waiters: 2, Outstanding: 1, Waits: 9, QueueRejected: 3,
		AvailableBytes: 1234, PostAdmissionRefusals: 4,
	}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig:             func() (*config.Config, error) { return cfg, nil },
		DownloadPacingSnapshot: func() observability.DownloadPacingMetricsSnapshot { return snapshot },
	})
	for _, path := range []string{"/api/status", "/api/runtime/overview"} {
		t.Run(path, func(t *testing.T) {
			rr := httptest.NewRecorder()
			s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d", rr.Code)
			}
			var rows []FeatureStatus
			if path == "/api/status" {
				if err := json.Unmarshal(rr.Body.Bytes(), &rows); err != nil {
					t.Fatal(err)
				}
			} else {
				var overview RuntimeOverview
				if err := json.Unmarshal(rr.Body.Bytes(), &overview); err != nil {
					t.Fatal(err)
				}
				rows = overview.Status
			}
			for _, row := range rows {
				if row.Name == "Download pacing" {
					if row.Active != cfg.DownloadPacing.Enabled ||
						!strings.Contains(row.Detail, "waiting: 2, outstanding grants: 1; waits: 9, queue rejections: 3 (since start)") ||
						!strings.Contains(row.Detail, "available credit: 1234 bytes; POST admission refusals: 4") ||
						!strings.Contains(row.Detail, "eligible GET and POST on 0 opted-in routes") {
						t.Fatalf("unexpected pacing status: %+v", row)
					}
					return
				}
			}
			t.Fatal("download pacing status missing")
		})
	}
	cfg.DownloadPacing.Enabled = false
	snapshot.Enabled = false
	for _, row := range s.runtimeStatus(cfg) {
		if row.Name == "Download pacing" && (row.Active || !strings.Contains(row.Detail, "waiting: 2")) {
			t.Fatalf("retained wait missing after disable: %+v", row)
		}
	}
	s.deps.DownloadPacingSnapshot = nil
	cfg.DownloadPacing.Enabled = true
	for _, row := range s.runtimeStatus(cfg) {
		if row.Name == "Download pacing" && !strings.Contains(row.Detail, "pacing activity unavailable") {
			t.Fatalf("unavailable activity not reported: %+v", row)
		}
	}
}

func TestStatusAPIWebSocketCapabilityPrerequisites(t *testing.T) {
	cfg := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":8443", TLS: &config.TLSConfig{Enabled: true},
		HTTP3: &config.HTTP3Config{Enabled: true},
	}}}
	for _, tt := range []struct {
		name        string
		cfg         *config.Config
		h2Enabled   bool
		h3Compiled  bool
		h2Active    bool
		h3Active    bool
		h2DetailHas string
		h3DetailHas string
	}{
		{
			name: "startup switch disabled", h2DetailHas: "GODEBUG=http2xconnect=1",
			h3Compiled: true, h3Active: true, h3DetailHas: "HTTP/3 listener",
		},
		{
			name: "both available", h2Enabled: true, h3Compiled: true,
			h2Active: true, h3Active: true, h2DetailHas: "restart required",
			h3DetailHas: "advertised",
		},
		{
			name: "HTTP/3 build tag missing", h2Enabled: true, h2Active: true,
			h2DetailHas: "restart required", h3DetailHas: "-tags http3",
		},
		{
			name: "startup switch enabled without HTTP/2 or HTTP/3 listeners",
			cfg: &config.Config{Servers: []config.ServerConfig{{
				Listen: ":8080",
			}}},
			h2Enabled: true, h3Compiled: true,
			h2DetailHas: "no HTTP/2-capable data listener is configured",
			h3DetailHas: "no HTTP/3 listener is configured",
		},
		{
			name: "cleartext HTTP/2 listeners",
			cfg: &config.Config{Servers: []config.ServerConfig{
				{Listen: ":8080", H2C: true},
				{Listen: ":8081", H2C: true, TLS: &config.TLSConfig{Enabled: false}},
			}},
			h2Enabled: true, h3Compiled: true, h2Active: true,
			h2DetailHas: "2 HTTP/2 data listeners",
			h3DetailHas: "no HTTP/3 listener is configured",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			testCfg := cfg
			if tt.cfg != nil {
				testCfg = tt.cfg
			}
			s := newTestServer(t, config.AdminConfig{}, Deps{
				LoadConfig:                  func() (*config.Config, error) { return testCfg, nil },
				HTTP2ExtendedConnectEnabled: tt.h2Enabled,
				HTTP3Compiled:               tt.h3Compiled,
			})
			recorder := httptest.NewRecorder()
			s.routes().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/status", nil))
			var rows []FeatureStatus
			if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
			got := make(map[string]FeatureStatus, len(rows))
			for _, row := range rows {
				got[row.Name] = row
			}
			h2 := got["WebSocket Extended CONNECT (HTTP/2)"]
			h3 := got["WebSocket Extended CONNECT (HTTP/3)"]
			if h2.Active != tt.h2Active || !strings.Contains(h2.Detail, tt.h2DetailHas) {
				t.Errorf("HTTP/2 status=%+v", h2)
			}
			if h3.Active != tt.h3Active || !strings.Contains(h3.Detail, tt.h3DetailHas) {
				t.Errorf("HTTP/3 status=%+v", h3)
			}
		})
	}
}

func TestStatusAPIDNS01Capability(t *testing.T) {
	cfg := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":443", TLS: &config.TLSConfig{Enabled: true, ACME: &config.ACMEConfig{
			Enabled: true, Challenge: "dns-01", DNSProvider: "rfc2136",
		}},
	}}}
	s := newTestServer(t, config.AdminConfig{}, Deps{LoadConfig: func() (*config.Config, error) { return cfg, nil }})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	var status []FeatureStatus
	if err := json.Unmarshal(rr.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	for _, row := range status {
		if row.Name == "ACME DNS-01 (RFC 2136)" {
			if !row.Active || row.Detail != "1 server block" {
				t.Fatalf("DNS-01 feature status: %+v", row)
			}
			return
		}
	}
	t.Fatal("DNS-01 feature status missing")
}

func TestDNS01StagedConfigurationDoesNotAppearLive(t *testing.T) {
	staged := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":443", ServerNames: []string{"example.test"},
		TLS: &config.TLSConfig{Enabled: true, ACME: &config.ACMEConfig{
			Enabled: true, Challenge: "dns-01", DNSProvider: "rfc2136",
		}},
	}}}
	live := &config.Config{Servers: []config.ServerConfig{{Listen: ":8080"}}}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig:   func() (*config.Config, error) { return staged, nil },
		LiveSnapshot: func() server.LiveSnapshot { return server.LiveSnapshot{RawConfig: live} },
		Certs:        func() []CertStatus { return nil },
	})
	for _, path := range []string{"/api/status", "/api/runtime/overview"} {
		rr := httptest.NewRecorder()
		s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rr.Code, rr.Body.String())
		}
		var rows []FeatureStatus
		if path == "/api/status" {
			if err := json.Unmarshal(rr.Body.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
		} else {
			var overview RuntimeOverview
			if err := json.Unmarshal(rr.Body.Bytes(), &overview); err != nil {
				t.Fatal(err)
			}
			rows = overview.Status
			if overview.CertRisk != nil {
				t.Fatalf("staged certificate appeared in live risk: %+v", overview.CertRisk)
			}
		}
		found := false
		for _, row := range rows {
			if row.Name == "ACME DNS-01 (RFC 2136)" {
				found = true
				if row.Active {
					t.Fatal("staged DNS-01 reported active before restart")
				}
			}
		}
		if !found {
			t.Fatal("DNS-01 feature status missing")
		}
	}
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/tls", nil))
	if rr.Code != http.StatusOK || strings.TrimSpace(rr.Body.String()) != "[]" {
		t.Fatalf("staged certificate appeared in live TLS inventory: %d %s", rr.Code, rr.Body.String())
	}
}

func TestReadyzUsesServingCertificateRatherThanStagedConfig(t *testing.T) {
	tlsConfig := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":443", ServerNames: []string{"example.test"},
		TLS: &config.TLSConfig{Enabled: true, ACME: &config.ACMEConfig{Enabled: true}},
	}}}
	plainConfig := &config.Config{Servers: []config.ServerConfig{{Listen: ":8080"}}}
	tests := []struct {
		name        string
		live        *config.Config
		staged      *config.Config
		expiresIn   time.Duration
		wantStatus  int
		wantExpired bool
	}{
		{"expired live certificate", tlsConfig, plainConfig, -time.Hour, http.StatusServiceUnavailable, true},
		{"valid live certificate", tlsConfig, plainConfig, time.Hour, http.StatusOK, false},
		{"staged certificate is not live", plainConfig, tlsConfig, -time.Hour, http.StatusOK, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t, config.AdminConfig{}, Deps{
				LoadConfig:   func() (*config.Config, error) { return tt.staged, nil },
				LiveSnapshot: func() server.LiveSnapshot { return server.LiveSnapshot{RawConfig: tt.live} },
				Certs: func() []CertStatus {
					return []CertStatus{{Listen: ":443", ServerNames: []string{"example.test"}, NotAfter: time.Now().Add(tt.expiresIn)}}
				},
			})
			rr := httptest.NewRecorder()
			s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/readyz", nil))
			if rr.Code != tt.wantStatus || strings.Contains(rr.Body.String(), "certificate_expired") != tt.wantExpired {
				t.Fatalf("readiness for serving certificate: %d %s", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestTLSStatusMatchesResolvedServingIdentityWithoutDisclosingIt(t *testing.T) {
	raw := &config.Config{Servers: []config.ServerConfig{{
		Listen: "${env:JUL_LISTEN}", ServerNames: []string{"${env:JUL_NAME}"},
		TLS: &config.TLSConfig{Enabled: true, ACME: &config.ACMEConfig{Enabled: true}},
	}}}
	effective := &config.Config{Servers: []config.ServerConfig{{
		Listen: "127.0.0.1:9443", ServerNames: []string{"private.example.test"},
		TLS: &config.TLSConfig{Enabled: true, ACME: &config.ACMEConfig{Enabled: true}},
	}}}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return &config.Config{}, nil },
		LiveSnapshot: func() server.LiveSnapshot {
			return server.LiveSnapshot{RawConfig: raw, EffectiveConfig: effective}
		},
		Certs: func() []CertStatus {
			return []CertStatus{{Listen: "127.0.0.1:9443", ServerNames: []string{"private.example.test"},
				State: "failed", NotAfter: time.Now().Add(-time.Hour), Error: "renewal failed"}}
		},
	})
	for _, path := range []string{"/api/tls", "/api/runtime/overview", "/readyz"} {
		rr := httptest.NewRecorder()
		s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		want := http.StatusOK
		if path == "/readyz" {
			want = http.StatusServiceUnavailable
		}
		if rr.Code != want || strings.Contains(rr.Body.String(), "private.example.test") ||
			strings.Contains(rr.Body.String(), "127.0.0.1:9443") {
			t.Fatalf("%s: unsafe or incorrect response %d %s", path, rr.Code, rr.Body.String())
		}
		switch path {
		case "/api/tls":
			if !strings.Contains(rr.Body.String(), `"state":"failed"`) || !strings.Contains(rr.Body.String(), `"days_left":-1`) {
				t.Fatalf("resolved certificate state missing: %s", rr.Body.String())
			}
		case "/api/runtime/overview":
			if !strings.Contains(rr.Body.String(), `"expired":1`) {
				t.Fatalf("resolved certificate risk missing: %s", rr.Body.String())
			}
		case "/readyz":
			if !strings.Contains(rr.Body.String(), "certificate_expired") {
				t.Fatalf("expired serving certificate did not affect readiness: %s", rr.Body.String())
			}
		}
	}
}

func TestStatsAPIGenerationRetirements(t *testing.T) {
	for _, state := range []string{"zero", "counted", "unavailable"} {
		t.Run(state, func(t *testing.T) {
			metrics := observability.NewMetrics()
			if state == "counted" {
				metrics.ObserveTransportRetired("graceful")
				metrics.ObserveTransportRetired("forced")
			}
			dependencies := Deps{}
			if state != "unavailable" {
				dependencies.Stats = metrics.Snapshot
			}
			server := newTestServer(t, config.AdminConfig{}, dependencies)
			response := httptest.NewRecorder()
			server.routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/stats", nil))
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d", response.Code)
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			raw, present := body["generationRetirements"]
			if state == "unavailable" {
				if present {
					t.Fatalf("unavailable response contains retirement totals: %s", raw)
				}
				return
			}
			if !present {
				t.Fatal("available retirement totals omitted")
			}
			var totals observability.GenerationRetirementStats
			if err := json.Unmarshal(raw, &totals); err != nil {
				t.Fatal(err)
			}
			want := 0.0
			if state == "counted" {
				want = 1
			}
			if totals.Graceful != want || totals.Forced != want {
				t.Fatalf("HTTP totals=%+v, want %v/%v", totals, want, want)
			}
		})
	}
}

func TestStatsAPIRouteMetricsProjection(t *testing.T) {
	server := newTestServer(t, config.AdminConfig{}, Deps{Stats: func() observability.StatsSnapshot {
		return observability.StatsSnapshot{Available: true, RouteMetricsEnabled: true, RouteMetrics: []observability.HTTPRouteStats{{RouteID: "route-one", Requests: 10, Errors: 2, ResponseBytes: 100, DurationCount: 10, DurationSumSeconds: 0.5}}}
	}})
	response := httptest.NewRecorder()
	server.routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/stats", nil))
	var snapshot observability.StatsSnapshot
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d", response.Code)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if !snapshot.RouteMetricsEnabled || len(snapshot.RouteMetrics) != 1 || snapshot.RouteMetrics[0].RouteID != "route-one" {
		t.Fatalf("snapshot=%+v", snapshot.RouteMetrics)
	}
}

func TestStatusAPISendTimeoutScopes(t *testing.T) {
	positive := config.Duration(time.Second)
	zero := config.Duration(0)
	for _, test := range []struct {
		name   string
		server config.ServerConfig
		active bool
	}{
		{"disabled", config.ServerConfig{}, false},
		{"location enabled", config.ServerConfig{Locations: []config.LocationConfig{{SendTimeout: &positive}}}, true},
		{"location disabled", config.ServerConfig{Locations: []config.LocationConfig{{SendTimeout: &zero}}}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := newTestServer(t, config.AdminConfig{}, Deps{LoadConfig: func() (*config.Config, error) {
				return &config.Config{Servers: []config.ServerConfig{test.server}}, nil
			}})
			response := httptest.NewRecorder()
			server.routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/status", nil))
			var rows []FeatureStatus
			if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				if row.Name == "Downstream send timeout" {
					if row.Active != test.active {
						t.Fatalf("active=%v, want %v", row.Active, test.active)
					}
					return
				}
			}
			t.Fatal("send timeout missing from Console Status")
		})
	}
}

func TestStatusAPIAccessLogDisabled(t *testing.T) {
	cfg := &config.Config{
		Servers: []config.ServerConfig{{Listen: ":80"}},
		Observability: config.ObservabilityConfig{AccessLog: config.AccessLogConfig{
			Enabled: config.Bool(false),
			Sinks:   []string{"file"},
			File:    "/var/log/jul/access.log",
		}},
	}
	s := newTestServer(t, config.AdminConfig{}, Deps{LoadConfig: func() (*config.Config, error) { return cfg, nil }})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var got []FeatureStatus
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, feature := range got {
		if feature.Name == "Access log" {
			if feature.Active {
				t.Fatal("disabled access log reported active")
			}
			if !strings.Contains(feature.Detail, "dormant sinks: file") {
				t.Fatalf("detail = %q, want dormant sink detail", feature.Detail)
			}
			return
		}
	}
	t.Fatal("Access log feature missing")
}

func TestStatusAPINilHookReturnsEmptyArray(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{}, Deps{})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	if strings.TrimSpace(rr.Body.String()) != "[]" {
		t.Errorf("body = %q, want []", rr.Body.String())
	}
}

func TestStatusAPIMethodNotAllowed(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{}, Deps{})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/status", nil))
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rr.Code)
	}
}

func TestWizardRejectsBadInput(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{}, Deps{})
	h := s.routes()
	bad := []string{
		`{"mode":"bogus"}`,
		`{"mode":"serve"}`, // missing path
		`{"mode":"proxy"}`, // missing target
		`{not json`,        // malformed
	}
	for _, body := range bad {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/wizard", strings.NewReader(body)))
		if rr.Code != http.StatusBadRequest {
			t.Errorf("body %q: status = %d, want 400", body, rr.Code)
		}
	}
}

func TestWizardMethodNotAllowed(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{}, Deps{})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/wizard", nil))
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rr.Code)
	}
}

// historyTestServer wires a file-backed validated write path with history,
// mirroring the composition root, so the snapshot-on-write behavior is exercised
// end to end through the HTTP API.
func historyTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "server.toml")
	initial := validTOML(t, "./public", ":8080")
	if err := os.WriteFile(cfgPath, initial, 0o644); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	deps := Deps{
		ReadConfigRaw: func() ([]byte, error) { return os.ReadFile(cfgPath) },
		LoadConfig: func() (*config.Config, error) {
			return config.Parse(initial)
		},
		WriteConfigRaw: func(data []byte) error {
			c, err := config.Parse(data)
			if err != nil {
				return err
			}
			if err := config.Validate(c); err != nil {
				return err
			}
			return os.WriteFile(cfgPath, data, 0o644)
		},
	}
	cfg := config.AdminConfig{HistoryDir: t.TempDir(), HistoryKeep: 50}
	return newTestServer(t, cfg, deps), cfgPath
}

func TestHistorySnapshotOnWriteAndRollback(t *testing.T) {
	s, cfgPath := historyTestServer(t)
	h := s.routes()
	initial, _ := os.ReadFile(cfgPath)

	// 1) Save a new config via the raw write path; the prior config is snapshotted.
	updated := validTOML(t, "./web", ":9090")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/raw", bytes.NewReader(updated)))
	if rr.Code != http.StatusOK {
		t.Fatalf("write status = %d, want 200 (body %s)", rr.Code, rr.Body.String())
	}

	// 2) History now lists exactly one snapshot (the prior config).
	var list []historyEntry
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/history", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("history list status = %d", rr.Code)
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("history len = %d, want 1", len(list))
	}
	snapID := list[0].ID

	// 3) The snapshot content equals the original config.
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/history/get?id="+snapID, nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("history get status = %d", rr.Code)
	}
	var got struct{ Raw string }
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode get: %v", err)
	}
	if got.Raw != string(initial) {
		t.Errorf("snapshot content mismatch:\n got %q\nwant %q", got.Raw, initial)
	}

	// 4) Roll back; the file returns to the original and a fresh snapshot is taken.
	rr = httptest.NewRecorder()
	body := strings.NewReader(`{"id":"` + snapID + `"}`)
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/history/rollback", body))
	if rr.Code != http.StatusOK {
		t.Fatalf("rollback status = %d, want 200 (body %s)", rr.Code, rr.Body.String())
	}
	after, _ := os.ReadFile(cfgPath)
	if string(after) != string(initial) {
		t.Errorf("after rollback config = %q, want %q", after, initial)
	}
	// Rollback snapshots the pre-rollback config, so there are now two entries.
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/history", nil))
	_ = json.Unmarshal(rr.Body.Bytes(), &list)
	if len(list) != 2 {
		t.Errorf("history len after rollback = %d, want 2", len(list))
	}
}

func TestHistoryRollbackUnknownID(t *testing.T) {
	s, _ := historyTestServer(t)
	rr := httptest.NewRecorder()
	body := strings.NewReader(`{"id":"20990101T000000.000Z"}`)
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/history/rollback", body))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rr.Code)
	}
}

func TestHistoryRollbackRejectsInvalidBody(t *testing.T) {
	s, _ := historyTestServer(t)
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/history/rollback", strings.NewReader("{")))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rr.Code)
	}
}

func TestConsoleAPIRequiresToken(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{Token: "secret"}, Deps{
		Upstreams: func() []UpstreamStatus { return nil },
		Certs:     func() []CertStatus { return nil },
	})
	h := s.routes()
	paths := []struct {
		method, path string
	}{
		{http.MethodGet, "/api/upstreams"},
		{http.MethodGet, "/api/certs"},
		{http.MethodGet, "/api/history"},
		{http.MethodGet, "/api/status"},
		{http.MethodPost, "/api/wizard"},
		{http.MethodPost, "/api/history/rollback"},
	}
	for _, p := range paths {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(p.method, p.path, nil))
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without token = %d, want 401", p.method, p.path, rr.Code)
		}
	}
}
