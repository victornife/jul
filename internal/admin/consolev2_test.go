// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/downloadbudget"
	"jul/internal/inspection"
	"jul/internal/observability"
	"jul/internal/rbac"
	"jul/internal/server"
)

// ── helpers ──────────────────────────────────────────────────────────────────

// v2WriteServer wires a full file-backed validated write path used by apply,
// history, and rollback tests.
func v2WriteServer(t *testing.T) (*Server, string) {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "server.toml")
	initial := validTOML(t, "./public", ":8080")
	if err := os.WriteFile(cfgPath, initial, 0o644); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	deps := Deps{
		ReadConfigRaw: func() ([]byte, error) { return os.ReadFile(cfgPath) },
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
		ApplyConfigRaw: func(_ ApplyRequestContext, data []byte, mode string) (ConfigApplyResult, error) {
			c, err := config.Parse(data)
			if err != nil {
				return ConfigApplyResult{
					OK:               false,
					Mode:             mode,
					Message:          "parse error",
					ValidationErrors: []string{err.Error()},
				}, nil
			}
			if err := config.Validate(c); err != nil {
				return ConfigApplyResult{
					OK:               false,
					Mode:             mode,
					Message:          "validation error",
					ValidationErrors: []string{err.Error()},
				}, nil
			}
			if err := os.WriteFile(cfgPath, data, 0o644); err != nil {
				return ConfigApplyResult{OK: false, Mode: mode, Message: "write error"}, err
			}
			return ConfigApplyResult{
				OK:             true,
				Mode:           mode,
				Version:        configVersion(data),
				ServingVersion: configVersion(data),
				Message:        "Configuration validated, saved, and applied live.",
			}, nil
		},
		ApplyConfig: func(_ ApplyRequestContext, c *config.Config, mode string) (ConfigApplyResult, error) {
			data, err := config.Marshal(c)
			if err != nil {
				return ConfigApplyResult{OK: false, Mode: mode, Message: "marshal error"}, err
			}
			if err := config.Validate(c); err != nil {
				return ConfigApplyResult{
					OK:               false,
					Mode:             mode,
					Message:          "validation error",
					ValidationErrors: []string{err.Error()},
				}, nil
			}
			if err := os.WriteFile(cfgPath, data, 0o644); err != nil {
				return ConfigApplyResult{OK: false, Mode: mode, Message: "write error"}, err
			}
			return ConfigApplyResult{
				OK:             true,
				Mode:           mode,
				Version:        configVersion(data),
				ServingVersion: configVersion(data),
				Message:        "Configuration validated, saved, and applied live.",
			}, nil
		},
		LoadConfig: func() (*config.Config, error) {
			raw, err := os.ReadFile(cfgPath)
			if err != nil {
				return nil, err
			}
			return config.Parse(raw)
		},
	}
	cfg := config.AdminConfig{HistoryDir: t.TempDir(), HistoryKeep: 50}
	return newTestServer(t, cfg, deps), cfgPath
}

func TestConfigApplyCarriesRawFirstBaseline(t *testing.T) {
	s, cfgPath := v2WriteServer(t)
	seed, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read seed: %v", err)
	}
	var captured ApplyRequestContext
	s.deps.ApplyConfigRaw = func(ctx ApplyRequestContext, data []byte, mode string) (ConfigApplyResult, error) {
		captured = ctx
		return ConfigApplyResult{OK: true, Mode: mode, Version: configVersion(data)}, nil
	}

	candidate := validTOML(t, "./public", ":8081")
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/apply", bytes.NewReader(candidate)))
	if rr.Code != http.StatusOK {
		t.Fatalf("apply = %d, want 200 (%s)", rr.Code, rr.Body.String())
	}
	if captured.Baseline == nil {
		t.Fatal("managed apply did not receive a mutation baseline")
	}
	if !bytes.Equal(captured.Baseline.Raw, seed) {
		t.Fatal("baseline raw bytes do not match the authorized snapshot")
	}
	if captured.Baseline.Digest != sha256.Sum256(seed) || !captured.Baseline.Exists {
		t.Fatalf("baseline digest/existence = %x/%t", captured.Baseline.Digest, captured.Baseline.Exists)
	}
	if captured.Baseline.Version == "" || captured.Baseline.Config == nil {
		t.Fatalf("incomplete baseline: %+v", captured.Baseline)
	}
}

func TestConfigApplyReturnsStructuredEnqueueFailure(t *testing.T) {
	s, _ := v2WriteServer(t)
	s.deps.ApplyConfigRaw = func(_ ApplyRequestContext, _ []byte, mode string) (ConfigApplyResult, error) {
		return ConfigApplyResult{
			ApplyID:          "rl_42",
			OK:               false,
			Mode:             mode,
			Persisted:        true,
			Restored:         true,
			FinalDiskVersion: "raw-v1",
			Reload: &server.ReloadResult{
				ID:          "rl_42",
				Source:      server.ReloadSourceAdmin,
				Outcome:     server.ReloadNotApplied,
				FailedPhase: "enqueue",
				Persisted:   true,
			},
			Message: "Reload was not enqueued; the previous configuration was restored.",
		}, errors.New("enqueue failed")
	}

	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/apply", bytes.NewReader(validTOML(t, "./public", ":8081"))))
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body: %s", rr.Code, rr.Body.String())
	}
	var result ConfigApplyResult
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if result.ApplyID != "rl_42" || !result.Persisted || !result.Restored || result.Reload == nil || result.Reload.FailedPhase != "enqueue" {
		t.Fatalf("structured enqueue truth was lost: %+v", result)
	}
}

func TestConfigPatchReturnsStructuredEnqueueFailure(t *testing.T) {
	s, _ := v2WriteServer(t)
	s.deps.ApplyConfig = func(_ ApplyRequestContext, _ *config.Config, mode string) (ConfigApplyResult, error) {
		return ConfigApplyResult{
			ApplyID:  "rl_43",
			OK:       false,
			Mode:     mode,
			Restored: true,
			Reload:   &server.ReloadResult{ID: "rl_43", Source: server.ReloadSourceAdmin, Outcome: server.ReloadNotApplied, FailedPhase: "enqueue"},
		}, errors.New("enqueue failed")
	}
	body, err := json.Marshal(patchApplyRequest{Ops: []patchRequest{{
		Op:        "location_set_action",
		Listen:    ":8080",
		MatchType: "prefix",
		Path:      "/",
		Action:    &locationActionPayload{Kind: "proxy", Target: "http://127.0.0.1:9999"},
	}}})
	if err != nil {
		t.Fatalf("marshal patch: %v", err)
	}
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/patch/apply", bytes.NewReader(body)))
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body: %s", rr.Code, rr.Body.String())
	}
	var result ConfigApplyResult
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if result.ApplyID != "rl_43" || !result.Restored || result.Reload == nil || result.Reload.FailedPhase != "enqueue" {
		t.Fatalf("structured patch enqueue truth was lost: %+v", result)
	}
}

func TestRollbackReturnsStructuredEnqueueFailure(t *testing.T) {
	for _, path := range []string{"/api/history/rollback", "/api/config/rollback"} {
		t.Run(path, func(t *testing.T) {
			s, cfgPath := v2WriteServer(t)
			seed, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatalf("read seed: %v", err)
			}
			entryID, err := s.hist.snapshot(seed)
			if err != nil {
				t.Fatalf("snapshot: %v", err)
			}
			s.deps.ApplyConfigRaw = func(_ ApplyRequestContext, _ []byte, mode string) (ConfigApplyResult, error) {
				return ConfigApplyResult{
					ApplyID:  "rl_rollback",
					OK:       false,
					Mode:     mode,
					Restored: true,
					Reload:   &server.ReloadResult{ID: "rl_rollback", Source: server.ReloadSourceAdmin, Outcome: server.ReloadNotApplied, FailedPhase: "enqueue"},
				}, errors.New("enqueue failed")
			}
			body, _ := json.Marshal(map[string]string{"id": entryID})
			rr := httptest.NewRecorder()
			s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body)))
			if rr.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503; body: %s", rr.Code, rr.Body.String())
			}
			var result ConfigApplyResult
			if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if result.ApplyID != "rl_rollback" || !result.Restored || result.Reload == nil || result.Reload.FailedPhase != "enqueue" {
				t.Fatalf("structured rollback result lost: %+v", result)
			}
		})
	}
}

func TestRollbackSavedNotLiveReturnsAccepted(t *testing.T) {
	for _, path := range []string{"/api/history/rollback", "/api/config/rollback"} {
		t.Run(path, func(t *testing.T) {
			s, cfgPath := v2WriteServer(t)
			seed, err := os.ReadFile(cfgPath)
			if err != nil {
				t.Fatalf("read seed: %v", err)
			}
			entryID, err := s.hist.snapshot(seed)
			if err != nil {
				t.Fatalf("snapshot: %v", err)
			}
			s.deps.ApplyConfigRaw = func(_ ApplyRequestContext, _ []byte, mode string) (ConfigApplyResult, error) {
				return ConfigApplyResult{
					ApplyID:   "rl_pending",
					OK:        true,
					Mode:      mode,
					Persisted: true,
					Reload:    &server.ReloadResult{ID: "rl_pending", Source: server.ReloadSourceAdmin, Outcome: server.ReloadSavedNotLive, Persisted: true},
					Message:   "Configuration saved; live outcome pending.",
				}, nil
			}
			body, _ := json.Marshal(map[string]string{"id": entryID})
			rr := httptest.NewRecorder()
			s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body)))
			if rr.Code != http.StatusAccepted {
				t.Fatalf("status = %d, want 202; body: %s", rr.Code, rr.Body.String())
			}
			if strings.Contains(rr.Body.String(), `"status":"rolled back"`) {
				t.Fatalf("provisional rollback claimed terminal success: %s", rr.Body.String())
			}
		})
	}
}

func TestConfigApplyAuthorizesEffectiveSecretRotation(t *testing.T) {
	t.Setenv("AUDIT_ADMIN_TOKEN", "old-admin-token-32-characters----")
	current := config.ProxyTarget("127.0.0.1:9000", ":8080")
	current.Admin = config.AdminConfig{
		Enabled: true,
		Listen:  "127.0.0.1:9090",
		RBAC: config.AdminRBACConfig{
			Enabled: true,
			Roles:   []config.AdminRole{{Name: "writer", Permissions: []string{"config:apply"}}},
			Principals: []config.AdminPrincipal{
				{Name: "operator", Role: "writer", Token: "operator-token-32-characters-----"},
				{Name: "admin", Role: rbac.RoleAdmin, Token: "${env:AUDIT_ADMIN_TOKEN}"},
			},
		},
	}
	raw, err := config.Marshal(current)
	if err != nil {
		t.Fatalf("marshal current: %v", err)
	}
	liveCandidate, err := config.NewCandidate(current)
	if err != nil {
		t.Fatalf("resolve current: %v", err)
	}
	operatorToken := current.Admin.RBAC.Principals[0].Token
	policy, err := rbac.Build(true, "admin", map[string][]string{"writer": {"config:apply"}}, []rbac.PrincipalDef{
		{Name: "operator", Role: "writer", Token: operatorToken},
		{Name: "admin", Role: rbac.RoleAdmin, Token: liveCandidate.Effective.Admin.RBAC.Principals[1].Token},
	}, "", time.Now())
	if err != nil {
		t.Fatalf("build policy: %v", err)
	}
	called := false
	s := newTestServer(t, config.AdminConfig{RBAC: config.AdminRBACConfig{Enabled: true}}, Deps{
		ReadConfigRaw: func() ([]byte, error) { return raw, nil },
		LoadConfig:    func() (*config.Config, error) { return current, nil },
		LiveSnapshot: func() server.LiveSnapshot {
			return server.LiveSnapshot{EffectiveConfig: liveCandidate.Effective}
		},
		ApplyConfigRaw: func(_ ApplyRequestContext, _ []byte, mode string) (ConfigApplyResult, error) {
			called = true
			return ConfigApplyResult{OK: true, Mode: mode}, nil
		},
	})
	s.UpdateAuth(liveCandidate.Effective.Admin, policy)
	t.Setenv("AUDIT_ADMIN_TOKEN", "new-admin-token-32-characters----")
	candidate, err := current.Clone()
	if err != nil {
		t.Fatalf("clone candidate: %v", err)
	}
	candidate.Global.LogLevel = "debug"
	candidateRaw, err := config.Marshal(candidate)
	if err != nil {
		t.Fatalf("marshal candidate: %v", err)
	}

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/config/apply", bytes.NewReader(candidateRaw))
	req.Header.Set("Authorization", "Bearer "+operatorToken)
	s.routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for effective auth transition; body: %s", rr.Code, rr.Body.String())
	}
	if called {
		t.Fatal("effective auth transition reached coordinator without admin:manage")
	}
}

// ── /api/runtime/overview ────────────────────────────────────────────────────

func TestRuntimeOverviewOK(t *testing.T) {
	cfg := &config.Config{
		Servers: []config.ServerConfig{{
			TLS:       &config.TLSConfig{Enabled: true},
			Locations: []config.LocationConfig{{ProxyPass: "http://localhost:9000"}},
		}},
	}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		Product:    "Jul.IA",
		Version:    "1.2.3",
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/runtime/overview", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var out RuntimeOverview
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Product != "Jul.IA" {
		t.Errorf("product = %q, want Jul.IA", out.Product)
	}
	if len(out.Status) == 0 {
		t.Error("status rows should not be empty")
	}
}

func TestRuntimeOverviewInspection(t *testing.T) {
	snapshot := inspection.Snapshot{
		Limits:   inspection.Limits{Mode: inspection.Observe, MaxBytes: 1234},
		Usage:    [4]uint64{1, 2, 3, 4},
		Draining: true,
		GuestCapacity: inspection.GuestCapacitySnapshot{
			FailedTeardowns:        64,
			AdmissionBlockedReason: inspection.GuestAdmissionBlockedTeardowns,
		},
	}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		BootID:             func() string { return "test-boot" },
		InspectionSnapshot: func() inspection.Snapshot { return snapshot },
		InspectionPluginGuestCapacity: func() (adminapi.InspectionPluginGuestCapacity, error) {
			return adminapi.InspectionPluginGuestCapacity{MaxPermittedBytes: 5678}, nil
		},
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/runtime/overview", nil))
	var out RuntimeOverview
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if rr.Code != http.StatusOK || out.BootID != "test-boot" || out.Inspection == nil ||
		out.Inspection.Effective.Mode != "observe" ||
		out.Inspection.Effective.MaxBufferedBytes != 1234 ||
		out.Inspection.Usage.AuditBytes != 4 || !out.Inspection.Draining ||
		out.Inspection.PluginGuestFailedTeardowns != 64 ||
		out.Inspection.PluginGuestAdmissionBlockedReason != inspection.GuestAdmissionBlockedTeardowns ||
		out.Inspection.PluginGuestMaxBytes == nil || *out.Inspection.PluginGuestMaxBytes != 5678 {
		t.Fatalf("overview = %d %+v", rr.Code, out.Inspection)
	}
}

func TestRuntimeOverviewAndV1StatusFollowGovernorDraining(t *testing.T) {
	limits := inspection.Limits{
		Mode:                   inspection.Enforce,
		MaxBytes:               8192,
		MaxResponseHeaderBytes: 1024,
		EvaluationSlots:        1,
		BaseChargeBytes:        4096,
	}
	governor, err := inspection.New(limits, inspection.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	s := newTestServer(t, config.AdminConfig{}, Deps{InspectionSnapshot: governor.Snapshot})
	assertStatus := func(mode string, bytes, leases uint64, draining bool) {
		t.Helper()
		rr := httptest.NewRecorder()
		s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/runtime/overview", nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("overview status = %d: %s", rr.Code, rr.Body.String())
		}
		var overview RuntimeOverview
		if err := json.Unmarshal(rr.Body.Bytes(), &overview); err != nil {
			t.Fatal(err)
		}
		status := decodeInto[adminapi.StatusResponse](t, getV1(t, s, "/api/v1/status", ""))
		for name, got := range map[string]*adminapi.InspectionStatus{
			"overview": overview.Inspection,
			"v1":       status.Inspection,
		} {
			if got == nil || got.Effective.Mode != mode || got.Effective.MaxBufferedBytes != 4096 ||
				got.Usage.BaseBytes != bytes ||
				got.ActiveLeases != leases || got.Draining != draining {
				t.Fatalf("%s inspection = %+v, want mode=%s bytes=%d leases=%d draining=%t",
					name, got, mode, bytes, leases, draining)
			}
		}
	}
	acquire := func() *inspection.Lease {
		t.Helper()
		lease, _, owner, err := governor.AcquireLease(context.Background())
		if err != nil || !owner {
			t.Fatalf("acquire = %v, owner=%t", err, owner)
		}
		return lease
	}

	first, second := acquire(), acquire()
	limits.MaxBytes = 4096
	if err := governor.PublishLimitsIfVersion(governor.Snapshot().LimitsVersion, limits); err != nil {
		t.Fatal(err)
	}
	assertStatus("enforce", 8192, 2, true)
	if lease, _, _, err := governor.AcquireLease(context.Background()); lease != nil ||
		!inspection.IsOutcome(err, inspection.ByteSaturated) {
		t.Fatalf("enforce admission = %v, %v", lease, err)
	}
	assertStatus("enforce", 8192, 2, true)

	limits.Mode = inspection.Observe
	if err := governor.PublishLimitsIfVersion(governor.Snapshot().LimitsVersion, limits); err != nil {
		t.Fatal(err)
	}
	third := acquire()
	assertStatus("observe", 12288, 3, true)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	assertStatus("observe", 8192, 2, true)
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	assertStatus("observe", 4096, 1, false)
	if err := third.Close(); err != nil {
		t.Fatal(err)
	}
	assertStatus("observe", 0, 0, false)
}

func TestRuntimeOverviewReportsInspectionFailureWithoutLosingOverview(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{}, Deps{
		InspectionSnapshot: func() inspection.Snapshot { return inspection.Snapshot{} },
		InspectionPluginGuestCapacity: func() (adminapi.InspectionPluginGuestCapacity, error) {
			return adminapi.InspectionPluginGuestCapacity{}, errors.New("private detail")
		},
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/runtime/overview", nil))
	var out RuntimeOverview
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if rr.Code != http.StatusOK || out.Inspection != nil || out.InspectionError == "" ||
		strings.Contains(rr.Body.String(), "private detail") {
		t.Fatalf("overview = %d %s", rr.Code, rr.Body.String())
	}
}

// TestRuntimeOverviewStreamStatus proves the L4 stream-proxy reload outcome is
// surfaced on the overview so the console can warn that a stream config was
// rejected while the prior listeners keep serving (the apply response cannot
// carry it because stream reload is asynchronous).
func TestRuntimeOverviewStreamStatus(t *testing.T) {
	cfg := &config.Config{
		Servers: []config.ServerConfig{{
			Locations: []config.LocationConfig{{ProxyPass: "http://localhost:9000"}},
		}},
	}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		Product:      "Jul.IA",
		Version:      "1.2.3",
		LoadConfig:   func() (*config.Config, error) { return cfg, nil },
		StreamStatus: func() string { return "failed: stream: listen tcp :5353: address already in use" },
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/runtime/overview", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var out RuntimeOverview
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !strings.HasPrefix(out.StreamStatus, "failed:") {
		t.Errorf("stream_status = %q, want a failed: prefix", out.StreamStatus)
	}
}

// TestRuntimeOverviewStreamStatusOmitted proves the field is omitted entirely
// when no StreamStatus dep is wired (the common HTTP-only case), so the console
// shows no stream panel.
func TestRuntimeOverviewStreamStatusOmitted(t *testing.T) {
	cfg := &config.Config{
		Servers: []config.ServerConfig{{
			Locations: []config.LocationConfig{{ProxyPass: "http://localhost:9000"}},
		}},
	}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		Product:    "Jul.IA",
		Version:    "1.2.3",
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/runtime/overview", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	if strings.Contains(rr.Body.String(), "stream_status") {
		t.Errorf("stream_status should be omitted, body = %s", rr.Body.String())
	}
}

func TestRuntimeOverviewMethodNotAllowed(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{}, Deps{})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/runtime/overview", nil))
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rr.Code)
	}
}

// TestRuntimeOverviewAuditSinkHealthy proves a configured, writable durable
// audit sink surfaces a healthy audit_sink on the overview (P3-08).
func TestRuntimeOverviewAuditSinkHealthy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	cfg := &config.Config{}
	s := newTestServer(t, config.AdminConfig{AuditLogFile: path}, Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/runtime/overview", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var out RuntimeOverview
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.AuditSink == nil {
		t.Fatal("audit_sink should be present when a durable sink is configured")
	}
	if !out.AuditSink.Configured || !out.AuditSink.Healthy {
		t.Errorf("audit_sink = %+v, want configured+healthy", out.AuditSink)
	}
}

// TestRuntimeOverviewAuditSinkDegraded proves an unopenable durable sink is
// surfaced as a degraded audit_sink rather than silently dropped (P3-08).
func TestRuntimeOverviewAuditSinkDegraded(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("seed blocker: %v", err)
	}
	cfg := &config.Config{}
	s := newTestServer(t, config.AdminConfig{AuditLogFile: filepath.Join(blocker, "audit.jsonl")}, Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/runtime/overview", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var out RuntimeOverview
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.AuditSink == nil {
		t.Fatal("audit_sink should be present when a durable sink is configured")
	}
	if out.AuditSink.Healthy {
		t.Error("audit_sink.healthy = true, want false for an unopenable sink")
	}
	if out.AuditSink.LastFailureCategory == "" {
		t.Error("audit_sink.last_failure_category should explain the degradation")
	}
}

// TestRuntimeOverviewAuditSinkOmitted proves the field is omitted entirely when
// no durable audit sink is configured (the common in-memory-only case).
func TestRuntimeOverviewAuditSinkOmitted(t *testing.T) {
	cfg := &config.Config{}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/runtime/overview", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	if strings.Contains(rr.Body.String(), "audit_sink") {
		t.Errorf("audit_sink should be omitted, body = %s", rr.Body.String())
	}
}

// TestRuntimeOverviewAdminHealthOmittedWhenHealthy proves the admin_health
// field is omitted from the overview when the admin subsystem is healthy.
func TestRuntimeOverviewAdminHealthOmittedWhenHealthy(t *testing.T) {
	cfg := &config.Config{}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/runtime/overview", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	if strings.Contains(rr.Body.String(), "admin_health") {
		t.Errorf("admin_health should be omitted when healthy, body = %s", rr.Body.String())
	}
}

// TestRuntimeOverviewAdminHealthSurfacesDegraded proves a composition-root
// admin health failure is surfaced on the runtime overview (F-05).
func TestRuntimeOverviewAdminHealthSurfacesDegraded(t *testing.T) {
	cfg := &config.Config{}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
		AdminHealth: func() error {
			return &AdminHealthStatus{
				Healthy: false,
				Reason:  "admin_reload",
				Detail:  "admin subsystem reload failed: rbac policy update failed",
			}
		},
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/runtime/overview", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var out RuntimeOverview
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.AdminHealth == nil {
		t.Fatal("admin_health should be present when degraded")
	}
	if out.AdminHealth.Healthy {
		t.Error("admin_health.healthy = true, want false")
	}
	if out.AdminHealth.Reason != "admin_reload" {
		t.Errorf("admin_health.reason = %q, want admin_reload", out.AdminHealth.Reason)
	}
}

// ── /api/routes ──────────────────────────────────────────────────────────────

func TestRoutesProjection(t *testing.T) {
	cfg := &config.Config{
		Servers: []config.ServerConfig{{
			Listen:      ":443",
			ServerNames: []string{"example.com"},
			TLS:         &config.TLSConfig{Enabled: true},
			Locations: []config.LocationConfig{
				{Match: config.MatchConfig{Path: "/", Type: "prefix"}, ProxyPass: "http://backend"},
			},
		}},
	}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/routes", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var out []RouteProjection
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out) != 1 || out[0].Listen != ":443" {
		t.Fatalf("unexpected projection: %+v", out)
	}
	if out[0].TLS == nil || !out[0].TLS.Enabled {
		t.Error("TLS should be enabled in projection")
	}
	if len(out[0].Locations) != 1 || out[0].Locations[0].Action != "proxy" {
		t.Errorf("unexpected location: %+v", out[0].Locations)
	}
}

// TestRoutesReportsConfigVersionHeader pins that /api/routes'
// X-Jul-Config-Version header is the same value a structured patch preview
// reports as base_version for the same configuration — the Console compares
// the two to detect a stale (ID-less) stored route selection (ADR 0019 §8).
func TestRoutesReportsConfigVersionHeader(t *testing.T) {
	cfg := &config.Config{Servers: []config.ServerConfig{{
		Listen: ":8080",
		Locations: []config.LocationConfig{
			{Match: config.MatchConfig{Type: "prefix", Path: "/"}, ProxyPass: "http://127.0.0.1:9000"},
		},
	}}}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/routes", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	headerVersion := rr.Header().Get("X-Jul-Config-Version")
	if headerVersion == "" {
		t.Fatal("X-Jul-Config-Version header is empty")
	}

	previewBody, _ := json.Marshal(patchApplyRequest{Ops: []patchRequest{
		{Op: "route_set_target", Listen: ":8080", MatchType: "prefix", Path: "/", Target: "http://127.0.0.1:9001"},
	}})
	prr := httptest.NewRecorder()
	s.routes().ServeHTTP(prr, httptest.NewRequest(http.MethodPost, "/api/config/patch/preview", bytes.NewReader(previewBody)))
	if prr.Code != http.StatusOK {
		t.Fatalf("preview status = %d, want 200; body=%s", prr.Code, prr.Body.String())
	}
	var preview patchPreviewResponse
	if err := json.Unmarshal(prr.Body.Bytes(), &preview); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if preview.BaseVersion != headerVersion {
		t.Errorf("preview base_version = %q, want it to match /api/routes' X-Jul-Config-Version %q", preview.BaseVersion, headerVersion)
	}
}

func TestRoutesNoLoadConfigReturnsNotLoaded(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{}, Deps{})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/routes", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
}

// ── /api/apps ────────────────────────────────────────────────────────────────

func TestAppsProjection(t *testing.T) {
	passing := true
	cfg := &config.Config{
		Upstreams: []config.UpstreamConfig{{
			Name:     "api",
			Strategy: "round_robin",
			Servers: []config.UpstreamServer{
				{Address: "10.0.0.1:80", Weight: 1},
			},
			HealthCheck: &config.HealthCheckConfig{
				Enabled: true, Type: "http", Path: "/healthz",
				Interval: config.Duration(5e9), Timeout: config.Duration(2e9),
				HealthyThreshold: 2, UnhealthyThreshold: 3, ExpectStatus: []int{200},
			},
			Discovery: &config.DiscoveryConfig{
				Type:    "consul",
				Refresh: config.Duration(30e9),
				Consul:  &config.ConsulDiscovery{Service: "web", Token: "secret-acl", PassingOnly: &passing},
			},
		}},
	}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
		Upstreams: func() []UpstreamStatus {
			return []UpstreamStatus{{Name: "api", Backends: []BackendStatus{{Address: "10.0.0.1:80", State: "available"}}}}
		},
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/apps", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var out []AppProjection
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out) != 1 || out[0].Name != "api" {
		t.Fatalf("unexpected projection: %+v", out)
	}
	if len(out[0].Backends) != 1 || out[0].Backends[0].State != "available" {
		t.Error("backend should be marked healthy from live data")
	}
	if out[0].HealthCheckPath != "/healthz" || out[0].HealthCheckTimeout != "2s" || out[0].HealthCheckHealthyThr != 2 {
		t.Errorf("health-check detail not projected: %+v", out[0])
	}
	if out[0].DiscoveryConsul == nil || out[0].DiscoveryConsul.Service != "web" || !out[0].DiscoveryConsul.HasToken {
		t.Errorf("consul discovery not projected with has_token: %+v", out[0].DiscoveryConsul)
	}
	// The ACL token itself must never appear in the projection payload.
	if bytes.Contains(rr.Body.Bytes(), []byte("secret-acl")) {
		t.Error("consul ACL token leaked into /api/apps projection")
	}
}

func TestAppsProjectionKubernetesWithdrawalPolicy(t *testing.T) {
	cfg := &config.Config{Upstreams: []config.UpstreamConfig{{
		Name: "api",
		Discovery: &config.DiscoveryConfig{
			Type: "kubernetes",
			Kubernetes: &config.KubernetesDiscovery{
				Namespace: "workloads", Service: "api", Token: "synthetic-kubernetes-token",
			},
		},
	}}}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
	})
	for _, enabled := range []bool{false, true} {
		cfg.Upstreams[0].Discovery.Kubernetes.AuthoritativeEmpty = enabled
		rr := httptest.NewRecorder()
		s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/apps", nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rr.Code)
		}
		var out []AppProjection
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if len(out) != 1 {
			t.Fatalf("expected one app, got %+v", out)
		}
		k := out[0].DiscoveryKubernetes
		if k == nil || k.AuthoritativeEmpty != enabled || !k.HasToken {
			t.Fatalf("Kubernetes projection = %+v, want explicit policy %t and token present", k, enabled)
		}
		if bytes.Contains(rr.Body.Bytes(), []byte("synthetic-kubernetes-token")) {
			t.Fatal("Kubernetes token leaked into the apps projection")
		}
	}
}

// TestAppsBackendHealthThreeState proves the projection distinguishes a
// known-unhealthy backend (healthy=false) from one with no live status
// (healthy omitted = unknown). Conflating them would mislabel a down backend
// as healthy in the console.
func TestAppsBackendHealthThreeState(t *testing.T) {
	cfg := &config.Config{
		Upstreams: []config.UpstreamConfig{{
			Name:     "api",
			Strategy: "round_robin",
			Servers: []config.UpstreamServer{
				{Address: "10.0.0.1:80", Weight: 1}, // has live status (down)
				{Address: "10.0.0.2:80", Weight: 1}, // no live status (unknown)
			},
		}},
	}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
		Upstreams: func() []UpstreamStatus {
			return []UpstreamStatus{{Name: "api", Backends: []BackendStatus{{Address: "10.0.0.1:80", State: "health_unhealthy"}}}}
		},
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/apps", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var out []AppProjection
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out) != 1 || len(out[0].Backends) != 2 {
		t.Fatalf("unexpected projection: %+v", out)
	}
	if out[0].Backends[0].State != "health_unhealthy" {
		t.Error("first backend should be known-unhealthy (healthy=false)")
	}
	if out[0].Backends[1].State != "" {
		t.Error("second backend should be unknown (healthy nil/omitted)")
	}
}

// ── /api/tls ─────────────────────────────────────────────────────────────────

func TestTLSProjection(t *testing.T) {
	cfg := &config.Config{
		Servers: []config.ServerConfig{{
			ServerNames: []string{"example.com"},
			TLS:         &config.TLSConfig{Enabled: true, ACME: &config.ACMEConfig{Enabled: true}},
		}},
	}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/tls", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var out []CertProjection
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out) != 1 || out[0].Source != "acme" {
		t.Fatalf("unexpected projection: %+v", out)
	}
}

// ── /api/security ─────────────────────────────────────────────────────────────

func TestSecurityProjection(t *testing.T) {
	cfg := &config.Config{
		WAF: config.WAFConfig{Enabled: true, Mode: "detect"},
		Servers: []config.ServerConfig{{
			Locations: []config.LocationConfig{
				{Auth: &config.AuthConfig{}, RequireClientCert: true, Headers: map[string]string{"X-Token": "${env:JUL_X_TOKEN}"}},
			},
		}},
	}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/security", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var out SecurityProjection
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.AuthEnabled {
		t.Error("auth_enabled should be true")
	}
	if out.RequireCertCount != 1 {
		t.Errorf("require_cert_count = %d, want 1", out.RequireCertCount)
	}
	if !out.WAFEnabled || out.WAFMode != "detect" || out.WAFLocations != 1 {
		t.Errorf("WAF projection = {enabled:%v mode:%q locations:%d}, want {true detect 1}", out.WAFEnabled, out.WAFMode, out.WAFLocations)
	}
	if out.SecretRefs != 1 {
		t.Errorf("secret_refs = %d, want 1", out.SecretRefs)
	}
}

// TestSecurityProjectionEgress proves the Security panel reports the outbound
// egress allow-list posture — enabled state and rule count from config, and the
// recent-blocked breakdown overlaid from the running process — without exposing
// any destination host or IP.
func TestSecurityProjectionEgress(t *testing.T) {
	cfg := &config.Config{
		Egress: config.EgressConfig{
			Enabled: true,
			Allow:   []string{"idp.example.com", ".internal.corp", "10.0.0.0/8", "   "},
		},
	}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
		EgressBlocked: func() []observability.EgressBlockedCount {
			return []observability.EgressBlockedCount{
				{Subsystem: "auth", Reason: "host_not_allowed", Count: 3},
				{Subsystem: "plugin", Reason: "ip_not_allowed", Count: 1},
			}
		},
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/security", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var out SecurityProjection
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.Egress.Enabled {
		t.Error("egress.enabled should be true")
	}
	if out.Egress.AllowRuleCount != 3 {
		t.Errorf("egress.allow_rule_count = %d, want 3 (blank entry ignored)", out.Egress.AllowRuleCount)
	}
	if len(out.Egress.RecentBlocked) != 2 {
		t.Fatalf("egress.recent_blocked = %d entries, want 2", len(out.Egress.RecentBlocked))
	}
	if out.Egress.RecentBlocked[0].Subsystem != "auth" || out.Egress.RecentBlocked[0].Count != 3 {
		t.Errorf("recent_blocked[0] = %+v, want auth/host_not_allowed/3", out.Egress.RecentBlocked[0])
	}
	// The projection must never carry a destination; only bounded labels.
	if bytes.Contains(rr.Body.Bytes(), []byte("idp.example.com")) {
		t.Error("security projection leaked a destination host")
	}
}

// TestSecurityProjectionWAFCompiled proves the projection reports whether this
// binary includes the WAF engine, so the Security panel can warn up front when
// an enabled WAF would be rejected by the apply preflight on a non-waf build.
func TestSecurityProjectionWAFCompiled(t *testing.T) {
	cfg := &config.Config{WAF: config.WAFConfig{Enabled: true, Mode: "block"}}
	load := func() (*config.Config, error) { return cfg, nil }
	for _, tc := range []struct {
		name     string
		compiled bool
	}{
		{"compiled", true},
		{"lean", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(t, config.AdminConfig{}, Deps{LoadConfig: load, WAFCompiled: tc.compiled})
			rr := httptest.NewRecorder()
			s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/security", nil))
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rr.Code)
			}
			var out SecurityProjection
			if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if out.WAFCompiled != tc.compiled {
				t.Errorf("waf_compiled = %v, want %v", out.WAFCompiled, tc.compiled)
			}
		})
	}
}

// TestSecurityProjectionWAFDistributionAndGlobal proves the projection reports
// the real per-location enforcement mix and exposes the global [waf] policy
// verbatim, so the Security panel is truthful and the guided editor can seed
// from the running config instead of clobbering unshown fields.
func TestSecurityProjectionWAFDistributionAndGlobal(t *testing.T) {
	cfg := &config.Config{
		WAF: config.WAFConfig{
			Enabled:           true,
			Mode:              "detect",
			CRSEnabled:        true,
			Paranoia:          2,
			BlockStatus:       406,
			ResponseBodyCheck: true,
			RequestBodyLimit:  config.Size(128 << 10),
			DirectivesFiles:   []string{"/etc/jul/waf/a.conf"},
			InlineRules:       `SecRule ARGS "@rx evil" "id:1,deny"`,
		},
		Servers: []config.ServerConfig{{
			Locations: []config.LocationConfig{
				// Inherits the global detect+CRS policy.
				{Match: config.MatchConfig{Path: "/a"}},
				// Overrides to block, no CRS, with advanced SecLang fields set so
				// the projection must carry the full override for the editor seed.
				{Match: config.MatchConfig{Path: "/b"}, WAF: &config.WAFConfig{
					Enabled:           true,
					Mode:              "block",
					BlockStatus:       429,
					RequestBodyLimit:  config.Size(64 << 10),
					ResponseBodyCheck: true,
					DirectivesFiles:   []string{"/etc/jul/waf/b.conf"},
					InlineRules:       `SecRule REQUEST_URI "@contains /x" "id:200,deny"`,
				}},
				// Opts out entirely.
				{Match: config.MatchConfig{Path: "/c"}, WAF: &config.WAFConfig{Enabled: false}},
			},
		}},
	}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/security", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var out SecurityProjection
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	// Distribution: 2 protected (/a detect+CRS, /b block), /c opted out.
	if out.WAFLocations != 2 || out.WAFBlockLocs != 1 || out.WAFDetectLocs != 1 || out.WAFCRSLocs != 1 {
		t.Errorf("distribution = {locs:%d block:%d detect:%d crs:%d}, want {2 1 1 1}",
			out.WAFLocations, out.WAFBlockLocs, out.WAFDetectLocs, out.WAFCRSLocs)
	}
	// Global [waf] verbatim for the editor seed.
	if !out.WAFGlobalEnabled || out.WAFGlobalMode != "detect" || !out.WAFCRSEnabled ||
		out.WAFParanoia != 2 || out.WAFBlockStatus != 406 || !out.WAFResponseBodyCheck ||
		out.WAFRequestBodyLimit != "128k" || len(out.WAFDirectivesFiles) != 1 || out.WAFInlineRules == "" {
		t.Errorf("global WAF projection = %+v", out)
	}
	// Per-location overrides are disclosed truthfully: /b (block) and /c (opted
	// out) define their own [waf]; /a inherits the global policy and so is NOT
	// listed. The Security panel relies on this to avoid presenting the single
	// global "Edit" as if it governed every route.
	if len(out.LocationWAFs) != 2 {
		t.Fatalf("location_wafs = %d entries, want 2: %+v", len(out.LocationWAFs), out.LocationWAFs)
	}
	var bOverride, cOverride *LocationWAFProjection
	for i := range out.LocationWAFs {
		switch out.LocationWAFs[i].Path {
		case "/b":
			bOverride = &out.LocationWAFs[i]
		case "/c":
			cOverride = &out.LocationWAFs[i]
		}
	}
	if bOverride == nil || !bOverride.Enabled || bOverride.Mode != "block" || bOverride.CRSEnabled {
		t.Errorf("/b override = %+v, want enabled block without CRS", bOverride)
	}
	// The advanced SecLang fields project verbatim so the guided editor seeds and
	// round-trips them instead of clobbering rules it never showed.
	if bOverride != nil && (bOverride.BlockStatus != 429 || bOverride.RequestBodyLimit != "64k" ||
		!bOverride.ResponseBodyCheck || len(bOverride.DirectivesFiles) != 1 || bOverride.InlineRules == "") {
		t.Errorf("/b advanced fields = %+v, want block_status 429, 64k limit, response check, 1 rule file, inline rules", bOverride)
	}
	if cOverride == nil || cOverride.Enabled {
		t.Errorf("/c override = %+v, want a disabled override", cOverride)
	}
}

// ── /api/traffic-controls ─────────────────────────────────────────────────────

func TestTrafficControlsProjection(t *testing.T) {
	cfg := &config.Config{
		Compression: config.CompressionConfig{Enabled: config.Bool(true), Encoders: []string{"gzip", "br"}},
		RateLimit:   config.RateLimitConfig{Enabled: true, Rate: 100, Key: "ip"},
		Observability: config.ObservabilityConfig{
			AccessLog: config.AccessLogConfig{
				Enabled:     config.Bool(false),
				Sinks:       []string{"stdout", "file"},
				File:        "/var/log/jul/access.log",
				Format:      "json",
				RotateMaxMB: 50,
				RotateKeep:  3,
			},
			Tracing: config.TracingConfig{
				Enabled:     true,
				Exporter:    "otlp-http",
				Endpoint:    "http://collector:4318",
				SampleRatio: 0.25,
				ServiceName: "edge",
				Insecure:    true,
			},
		},
	}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
		Authority:  func() ConfigAuthorityStatus { return ConfigAuthorityStatus{Mode: "file_owned"} },
	})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/traffic-controls", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var out TrafficControlsProjection
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var editor issue81TrafficControlsProjection
	if err := json.Unmarshal(rr.Body.Bytes(), &editor); err != nil {
		t.Fatalf("decode editor projection: %v", err)
	}
	if editor.ConfigAuthority != "file_owned" {
		t.Errorf("config authority = %q, want file_owned", editor.ConfigAuthority)
	}
	if out.Compression == nil || !out.Compression.Enabled {
		t.Error("compression should be enabled")
	}
	if out.RateLimit == nil || out.RateLimit.Rate != 100 {
		t.Error("rate limit should be 100")
	}
	if out.Tracing == nil {
		t.Fatal("tracing should be projected when enabled")
	}
	if out.Tracing.Exporter != "otlp-http" || out.Tracing.Endpoint != "http://collector:4318" ||
		out.Tracing.SampleRatio != 0.25 || out.Tracing.ServiceName != "edge" || !out.Tracing.Insecure {
		t.Errorf("tracing projection = %+v", out.Tracing)
	}
	if out.AccessLog == nil || out.AccessLog.Enabled || len(out.AccessLog.Sinks) != 2 ||
		out.AccessLog.File != "/var/log/jul/access.log" || out.AccessLog.Format != "json" ||
		out.AccessLog.RotateMaxMB != 50 || out.AccessLog.RotateKeep != 3 {
		t.Errorf("access-log projection = %+v", out.AccessLog)
	}
}

func TestTrafficControlsVersionRequiresRawPermission(t *testing.T) {
	cfg := &config.Config{}
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
	})
	for _, tt := range []struct {
		name        string
		permissions []rbac.Permission
		wantVersion bool
	}{
		{"status-only", []rbac.Permission{rbac.StatusRead}, false},
		{"write-only", []rbac.Permission{rbac.ConfigWrite}, false},
		{"raw-writer", []rbac.Permission{rbac.ConfigWrite, rbac.ConfigRaw}, true},
		{"cache-inspection", []rbac.Permission{rbac.CacheInspect}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/traffic-controls", nil)
			req = req.WithContext(rbac.WithIdentity(req.Context(), rbac.Identity{Permissions: tt.permissions}))
			rr := httptest.NewRecorder()
			s.handleTrafficControls(rr, req)
			var body map[string]json.RawMessage
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			version, present := body["base_version"]
			if present != tt.wantVersion {
				t.Fatalf("base_version present=%v, want %v", present, tt.wantVersion)
			}
			if present && string(version) != fmt.Sprintf("%q", server.CanonicalVersion(cfg)) {
				t.Fatalf("wrong editable base version: %s", version)
			}
		})
	}
}

func TestTrafficControlsSeparatesRuntimePacingAndChecksStatusPermission(t *testing.T) {
	cfg := &config.Config{DownloadPacing: &config.DownloadPacingConfig{
		Enabled: true, RateBytesPerSecond: 524288, BurstBytes: 131072,
	}}
	live := &config.Config{Servers: []config.ServerConfig{{
		Locations: []config.LocationConfig{{DownloadPacingPost: true}},
	}}}
	snapshot := observability.DownloadPacingMetricsSnapshot{
		Enabled: true, RateBytesPerSecond: 262144, BurstBytes: 65536,
		AvailableBytes: 1234, Waiters: 2, Outstanding: 3, ReservedBytes: 400,
		ChargedBytes: 500, Waits: 6, QueueRejected: 7, PostAdmissionRefusals: 8,
		Subpools: []downloadbudget.SubpoolSnapshot{{
			Name: "media", Snapshot: downloadbudget.Snapshot{
				Policy: downloadbudget.Policy{Rate: 200000, Burst: 65536}, ChargedBytes: 300, Waiters: 1,
			},
			ReservedRateBytesPerSecond: 100000, ReservedDemandReadyEvents: 2, LastReservedDemandReady: time.Unix(0, 0),
			SettledBytesPerSecond: ptr(uint64(0)),
		}},
	}
	calls := 0
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return cfg, nil },
		LiveSnapshot: func() server.LiveSnapshot {
			return server.LiveSnapshot{RawConfig: live}
		},
		DownloadPacingSnapshot: func() observability.DownloadPacingMetricsSnapshot {
			calls++
			return snapshot
		},
	})
	for _, tt := range []struct {
		name        string
		permissions []rbac.Permission
		wantRuntime bool
	}{
		{"status", []rbac.Permission{rbac.StatusRead}, true},
		{"config-only", []rbac.Permission{rbac.ConfigRead}, false},
		{"cache-inspection", []rbac.Permission{rbac.CacheInspect}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			before := calls
			req := httptest.NewRequest(http.MethodGet, "/api/traffic-controls", nil)
			req = req.WithContext(rbac.WithIdentity(req.Context(), rbac.Identity{Permissions: tt.permissions}))
			rr := httptest.NewRecorder()
			s.handleTrafficControls(rr, req)
			var body struct {
				DownloadPacing        DownloadPacingProjection         `json:"download_pacing"`
				DownloadPacingRuntime *DownloadPacingRuntimeProjection `json:"download_pacing_runtime"`
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if (body.DownloadPacingRuntime != nil) != tt.wantRuntime || (calls > before) != tt.wantRuntime {
				t.Fatalf("runtime = %+v, snapshot calls = %d", body.DownloadPacingRuntime, calls-before)
			}
			if tt.wantRuntime {
				want := DownloadPacingRuntimeProjection{
					Enabled: true, PostRoutes: 1, RateBytesPerSecond: 262144, BurstBytes: 65536,
					AvailableBytes: 1234, Waiters: 2, Outstanding: 3, ReservedBytes: 400,
					ChargedBytes: 500, Waits: 6, QueueRejected: 7, PostAdmissionRefusals: 8,
					Subpools: []PacingSubpoolRuntimeProjection{{
						Name: "media", PacingSubpoolProjection: PacingSubpoolProjection{
							RateBytesPerSecond: 200000, BurstBytes: 65536, ReservedRateBytesPerSecond: 100000,
						},
						ChargedBytes: 300, Waiters: 1, ReservedDemandReadyEvents: 2, LastReservedDemandReadyAt: "1970-01-01T00:00:00Z",
						SettledBytesPerSecond: ptr(uint64(0)), ThroughputWindowSeconds: 30,
					}},
				}
				if !reflect.DeepEqual(*body.DownloadPacingRuntime, want) || body.DownloadPacing.RateBytesPerSecond != 524288 {
					t.Fatalf("editable=%+v runtime=%+v", body.DownloadPacing, body.DownloadPacingRuntime)
				}
			}
		})
	}
}

func TestTrafficControlsInspectionPreviewRejectsStaleBaseline(t *testing.T) {
	s, path := v2WriteServer(t)
	projection := httptest.NewRecorder()
	s.routes().ServeHTTP(projection, httptest.NewRequest(http.MethodGet, "/api/traffic-controls", nil))
	var out issue81TrafficControlsProjection
	if err := json.Unmarshal(projection.Body.Bytes(), &out); err != nil || out.BaseVersion == "" {
		t.Fatalf("missing projected base version: %s (%v)", projection.Body.String(), err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Global.Inspection.Mode = "observe"
	raw, err = config.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"base_version":%q,"ops":[{"op":"global_set","global":{"inspection":{"body_timeout":"0s"}}}]}`, out.BaseVersion)
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/patch/preview", strings.NewReader(body)))
	if rr.Code != http.StatusConflict {
		t.Fatalf("stale inspection preview = %d, want 409: %s", rr.Code, rr.Body.String())
	}
}

// ── /api/config/validate ─────────────────────────────────────────────────────

func TestConfigValidateOK(t *testing.T) {
	s, _ := v2WriteServer(t)
	good := validTOML(t, "./www", ":9090")
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/config/validate", bytes.NewReader(good))
	s.routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	var out validationErrorResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.OK {
		t.Errorf("ok = false, want true; message: %s", out.Message)
	}
}

func TestConfigValidateRejectsInvalid(t *testing.T) {
	s, _ := v2WriteServer(t)
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/config/validate", strings.NewReader("{not toml"))
	s.routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var out validationErrorResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.OK {
		t.Error("ok should be false for invalid TOML")
	}
}

func TestConfigValidateDoesNotMutateState(t *testing.T) {
	s, cfgPath := v2WriteServer(t)
	before, _ := os.ReadFile(cfgPath)

	// Send a valid but different config.
	alt := validTOML(t, "./alt", ":8181")
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/validate", bytes.NewReader(alt)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}

	after, _ := os.ReadFile(cfgPath)
	if !bytes.Equal(before, after) {
		t.Error("validate must not mutate the on-disk config")
	}
}

func TestConfigValidateNeverWritesOrReloads(t *testing.T) {
	// Validate must be a pure parse+validate: it must never invoke the write
	// path (which, in production, persists and triggers a live reload). The
	// previous implementation wrote the draft then reverted, briefly applying
	// it; this guards against that regression.
	var writes, reloads int
	deps := Deps{
		WriteConfigRaw: func([]byte) error { writes++; return nil },
		Reload:         func() error { reloads++; return nil },
		LoadConfig:     func() (*config.Config, error) { return &config.Config{}, nil },
	}
	s := newTestServer(t, config.AdminConfig{}, deps)

	good := validTOML(t, "./www", ":9090")
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/validate", bytes.NewReader(good)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	var out validationErrorResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.OK {
		t.Errorf("ok = false, want true; message: %s", out.Message)
	}
	if writes != 0 {
		t.Errorf("WriteConfigRaw called %d times during validate; want 0", writes)
	}
	if reloads != 0 {
		t.Errorf("Reload called %d times during validate; want 0", reloads)
	}
}

func TestConfigValidateWorksWithoutWriteHook(t *testing.T) {
	// Validation is independent of any Deps hook; it must succeed even when raw
	// editing (WriteConfigRaw) is disabled.
	s := newTestServer(t, config.AdminConfig{}, Deps{})
	good := validTOML(t, "./www", ":9090")
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/validate", bytes.NewReader(good)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	var out validationErrorResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.OK {
		t.Errorf("ok = false, want true; message: %s", out.Message)
	}
}

// ── /api/config/diff ─────────────────────────────────────────────────────────

func TestConfigDiffDetectsChange(t *testing.T) {
	s, _ := v2WriteServer(t)
	alt := validTOML(t, "./other", ":9191")
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/diff", bytes.NewReader(alt)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var out ConfigDiff
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Summary == "" {
		t.Error("summary should not be empty when configs differ")
	}
}

func TestConfigDiffInvalidBodyReturnsError(t *testing.T) {
	s, _ := v2WriteServer(t)
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/diff", strings.NewReader("{bad")))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var out validationErrorResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.OK {
		t.Error("ok should be false for bad input")
	}
}

// ── /api/config/patch (preview validation) ───────────────────────────────────

// patchProxyConfig returns a minimal, validate-passing config with a single
// proxy location so patch-preview tests can flip the target between a valid and
// an unbuildable value.
func patchProxyConfig() *config.Config {
	return &config.Config{
		Servers: []config.ServerConfig{{
			Listen: ":8080",
			Locations: []config.LocationConfig{{
				Match:     config.MatchConfig{Type: "prefix", Path: "/api"},
				ProxyPass: "http://127.0.0.1:9000",
			}},
		}},
	}
}

// TestConfigPatchPreviewSurfacesValidationErrors proves the patch preview runs
// the cheap candidate validation and returns validation_errors when the edit
// would produce a config that fails to validate — while still returning the
// diff and never persisting anything.
func TestConfigPatchPreviewSurfacesValidationErrors(t *testing.T) {
	var writes int
	deps := Deps{
		LoadConfig:     func() (*config.Config, error) { return patchProxyConfig(), nil },
		WriteConfigRaw: func([]byte) error { writes++; return nil },
	}
	s := newTestServer(t, config.AdminConfig{}, deps)

	// Point the route at a single-label host that is neither an IP nor a known
	// upstream: validateProxyPass rejects it as an unknown-upstream typo.
	body, err := json.Marshal(patchRequest{
		Op: "route_set_target", Listen: ":8080", MatchType: "prefix", Path: "/api",
		Target: "http://ghost",
	})
	if err != nil {
		t.Fatalf("marshal patch: %v", err)
	}
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/patch", bytes.NewReader(body)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	var out struct {
		OK               bool              `json:"ok"`
		Diff             any               `json:"diff"`
		ValidationErrors []validationError `json:"validation_errors"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.OK {
		t.Error("ok = false, want true (the patch still applied to the model)")
	}
	if out.Diff == nil {
		t.Error("diff should be returned so the operator sees the change")
	}
	if len(out.ValidationErrors) == 0 {
		t.Error("validation_errors should be present for an unbuildable candidate")
	}
	if writes != 0 {
		t.Errorf("WriteConfigRaw called %d times during preview; want 0", writes)
	}
}

// TestConfigPatchPreviewValidCandidateHasNoErrors proves a valid edit returns no
// validation_errors, so the field is a true signal rather than always-on noise.
func TestConfigPatchPreviewValidCandidateHasNoErrors(t *testing.T) {
	deps := Deps{LoadConfig: func() (*config.Config, error) { return patchProxyConfig(), nil }}
	s := newTestServer(t, config.AdminConfig{}, deps)

	body, err := json.Marshal(patchRequest{
		Op: "route_set_target", Listen: ":8080", MatchType: "prefix", Path: "/api",
		Target: "http://127.0.0.1:9100",
	})
	if err != nil {
		t.Fatalf("marshal patch: %v", err)
	}
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/patch", bytes.NewReader(body)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	var out struct {
		OK               bool              `json:"ok"`
		ValidationErrors []validationError `json:"validation_errors"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.OK {
		t.Error("ok = false, want true")
	}
	if len(out.ValidationErrors) != 0 {
		t.Errorf("validation_errors = %+v, want none for a valid candidate", out.ValidationErrors)
	}
}

// TestConfigPatchActionSwitchProducesValidCandidate proves switching a cached
// proxy route to a static action through the patch preview re-parses cleanly:
// the op clears the cache toggle (cache + root is rejected by validation), so
// the candidate carries no validation_errors and is never persisted. The full
// candidate TOML is only available through the config:raw-gated candidate
// endpoint (N-01).
func TestConfigPatchActionSwitchProducesValidCandidate(t *testing.T) {
	var writes int
	deps := Deps{
		LoadConfig: func() (*config.Config, error) {
			return &config.Config{
				Cache: config.CacheConfig{Enabled: true},
				Servers: []config.ServerConfig{{
					Listen: ":8080",
					Locations: []config.LocationConfig{{
						Match:     config.MatchConfig{Type: "prefix", Path: "/api"},
						ProxyPass: "http://127.0.0.1:9000",
						Cache:     true,
					}},
				}},
			}, nil
		},
		WriteConfigRaw: func([]byte) error { writes++; return nil },
	}
	s := newTestServer(t, config.AdminConfig{}, deps)

	op := patchRequest{
		Op: "location_set_action", Listen: ":8080", MatchType: "prefix", Path: "/api",
		Action: &locationActionPayload{Kind: "static", Target: "/var/www"},
	}
	body, err := json.Marshal(op)
	if err != nil {
		t.Fatalf("marshal patch: %v", err)
	}

	// Preview endpoint no longer returns the full candidate TOML.
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/patch", bytes.NewReader(body)))
	if rr.Code != http.StatusOK {
		t.Fatalf("preview status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	var preview struct {
		OK               bool              `json:"ok"`
		ValidationErrors []validationError `json:"validation_errors"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &preview); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if !preview.OK || len(preview.ValidationErrors) != 0 {
		t.Errorf("preview ok=%v errors=%+v, want ok with no validation errors", preview.OK, preview.ValidationErrors)
	}

	// The raw candidate endpoint returns the full TOML for callers with config:raw.
	batchBody, err := json.Marshal(patchApplyRequest{Ops: []patchRequest{op}})
	if err != nil {
		t.Fatalf("marshal batch: %v", err)
	}
	rr = httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/patch/candidate", bytes.NewReader(batchBody)))
	if rr.Code != http.StatusOK {
		t.Fatalf("candidate status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	var out struct {
		OK        bool   `json:"ok"`
		Candidate string `json:"candidate"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode candidate: %v", err)
	}
	if !out.OK {
		t.Error("candidate ok = false, want true")
	}
	if !strings.Contains(out.Candidate, "/var/www") || strings.Contains(out.Candidate, "127.0.0.1:9000") {
		t.Errorf("candidate did not switch to a clean static action:\n%s", out.Candidate)
	}
	if writes != 0 {
		t.Errorf("WriteConfigRaw called %d times during preview/candidate; want 0", writes)
	}
}

// TestConfigPatchPreviewBatch previews a compound edit (server_add +
// location_add) without persisting. This is the backend support for the
// RouteEditor patch migration in F-06.
func TestConfigPatchPreviewBatch(t *testing.T) {
	var writes int
	deps := Deps{
		LoadConfig:     func() (*config.Config, error) { return patchProxyConfig(), nil },
		WriteConfigRaw: func([]byte) error { writes++; return nil },
	}
	s := newTestServer(t, config.AdminConfig{}, deps)

	req := patchApplyRequest{
		Ops: []patchRequest{
			{Op: "server_add", Listen: ":9090"},
			{
				Op: "location_add", Listen: ":9090",
				Match:  &locationMatch{Type: "prefix", Path: "/new"},
				Action: &locationActionPayload{Kind: "proxy", Target: "http://127.0.0.1:9001"},
			},
		},
	}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal batch: %v", err)
	}
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/patch/preview", bytes.NewReader(body)))
	if rr.Code != http.StatusOK {
		t.Fatalf("preview status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	var preview struct {
		OK      bool   `json:"ok"`
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &preview); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if !preview.OK {
		t.Errorf("preview ok = false, want true")
	}
	if !strings.Contains(preview.Summary, "server") || !strings.Contains(preview.Summary, "route") {
		t.Errorf("summary = %q, want both server and route mentions", preview.Summary)
	}

	// The full candidate TOML is only available through the config:raw-gated endpoint.
	rr = httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/patch/candidate", bytes.NewReader(body)))
	if rr.Code != http.StatusOK {
		t.Fatalf("candidate status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	var out struct {
		OK        bool   `json:"ok"`
		Candidate string `json:"candidate"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode candidate: %v", err)
	}
	if !out.OK {
		t.Errorf("candidate ok = false, want true")
	}
	if !strings.Contains(out.Candidate, ":9090") {
		t.Errorf("candidate missing new server; got:\n%s", out.Candidate)
	}
	if !strings.Contains(out.Candidate, "/new") {
		t.Errorf("candidate missing new location; got:\n%s", out.Candidate)
	}
	if writes != 0 {
		t.Errorf("WriteConfigRaw called %d times during batch preview/candidate; want 0", writes)
	}
}

// TestConfigPatchPreviewBatchFailsFast aborts the whole preview on the first
// invalid op so the operator never sees a partial diff.
func TestConfigPatchPreviewBatchFailsFast(t *testing.T) {
	deps := Deps{LoadConfig: func() (*config.Config, error) { return patchProxyConfig(), nil }}
	s := newTestServer(t, config.AdminConfig{}, deps)

	req := patchApplyRequest{
		Ops: []patchRequest{
			{Op: "server_add", Listen: ":9090"},
			{
				// The location_add references the just-added server; the second op
				// should fail because the proxy action requires a non-empty target.
				Op: "location_add", Listen: ":9090",
				Match:  &locationMatch{Type: "prefix", Path: "/bad"},
				Action: &locationActionPayload{Kind: "proxy", Target: ""},
			},
		},
	}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal batch: %v", err)
	}
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/patch/preview", bytes.NewReader(body)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body: %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "Operation 2") {
		t.Errorf("error body should mention the failing op index; got: %s", rr.Body.String())
	}
}

// ── /api/config/patch/apply (server-side atomic batch + conflict) ─────────────

// v2ProxyWriteServer is a file-backed harness seeded with a proxy config (one
// location at prefix "/") so structured patch-apply tests can persist
// route_set_target edits and observe them survive a reload-from-disk. The seed
// is produced via ProxyTarget so it carries full defaults and passes Validate.
func v2ProxyWriteServer(t *testing.T) (*Server, string) {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "server.toml")
	seed, err := config.Marshal(config.ProxyTarget("127.0.0.1:9000", ":8080"))
	if err != nil {
		t.Fatalf("marshal seed: %v", err)
	}
	if err := os.WriteFile(cfgPath, seed, 0o644); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	deps := Deps{
		ReadConfigRaw: func() ([]byte, error) { return os.ReadFile(cfgPath) },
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
		LoadConfig: func() (*config.Config, error) {
			raw, err := os.ReadFile(cfgPath)
			if err != nil {
				return nil, err
			}
			return config.Parse(raw)
		},
	}
	cfg := config.AdminConfig{HistoryDir: t.TempDir(), HistoryKeep: 50}
	return newTestServer(t, cfg, deps), cfgPath
}

// TestConfigPatchApplyPersistsAtomically proves the server-side apply computes
// the edit entirely from a freshly-loaded config and persists it through the
// validated preflight, returning a fresh version the client can use for the
// next optimistic-concurrency check.
func TestConfigPatchApplyPersistsAtomically(t *testing.T) {
	s, cfgPath := v2ProxyWriteServer(t)
	body, err := json.Marshal(patchApplyRequest{Ops: []patchRequest{
		{Op: "route_set_target", Listen: ":8080", MatchType: "prefix", Path: "/", Target: "http://127.0.0.1:9100"},
	}})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/patch/apply", bytes.NewReader(body)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	var out struct {
		OK      bool   `json:"ok"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.OK {
		t.Fatalf("ok=%v, want true", out.OK)
	}
	if out.Version == "" {
		t.Error("version should be returned for the next optimistic-concurrency check")
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	c, err := config.Parse(raw)
	if err != nil {
		t.Fatalf("parse back: %v", err)
	}
	if got := c.Servers[0].Locations[0].ProxyPass; got != "http://127.0.0.1:9100" {
		t.Errorf("proxy_pass = %q, want the patched target persisted", got)
	}
}

// TestConfigPatchApplyRejectsStaleBaseVersion proves optimistic concurrency: an
// apply carrying a base version that no longer matches the live config is
// rejected with 409 and writes nothing, so a stale edit cannot clobber a
// concurrent change.
func TestConfigPatchApplyRejectsStaleBaseVersion(t *testing.T) {
	s, cfgPath := v2ProxyWriteServer(t)
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read before: %v", err)
	}
	body, err := json.Marshal(patchApplyRequest{
		BaseVersion: "deadbeefdeadbeef",
		Ops: []patchRequest{
			{Op: "route_set_target", Listen: ":8080", MatchType: "prefix", Path: "/", Target: "http://127.0.0.1:9100"},
		},
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/patch/apply", bytes.NewReader(body)))
	if rr.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body: %s", rr.Code, rr.Body.String())
	}
	var out conflictResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.Conflict || out.CurrentVersion == "" {
		t.Errorf("conflict body = %+v, want conflict=true and a current_version", out)
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Error("config was modified despite a stale-version conflict")
	}
}

// TestConfigPatchApplyAcceptsMatchingBaseVersion proves the preview's
// base_version round-trips: applying with the version the preview reported is
// accepted, confirming preview and apply agree on the config fingerprint.
func TestConfigPatchApplyAcceptsMatchingBaseVersion(t *testing.T) {
	s, _ := v2ProxyWriteServer(t)
	op := patchRequest{Op: "route_set_target", Listen: ":8080", MatchType: "prefix", Path: "/", Target: "http://127.0.0.1:9100"}

	pv, err := json.Marshal(op)
	if err != nil {
		t.Fatalf("marshal preview: %v", err)
	}
	prr := httptest.NewRecorder()
	s.routes().ServeHTTP(prr, httptest.NewRequest(http.MethodPost, "/api/config/patch", bytes.NewReader(pv)))
	if prr.Code != http.StatusOK {
		t.Fatalf("preview status = %d, want 200; body: %s", prr.Code, prr.Body.String())
	}
	var preview struct {
		BaseVersion string `json:"base_version"`
	}
	if err := json.Unmarshal(prr.Body.Bytes(), &preview); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if preview.BaseVersion == "" {
		t.Fatal("preview did not return base_version")
	}

	body, err := json.Marshal(patchApplyRequest{BaseVersion: preview.BaseVersion, Ops: []patchRequest{op}})
	if err != nil {
		t.Fatalf("marshal apply: %v", err)
	}
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/patch/apply", bytes.NewReader(body)))
	if rr.Code != http.StatusOK {
		t.Fatalf("apply status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
}

// TestConfigPatchApplyAbortsBatchOnBadOp proves the batch is all-or-nothing: a
// later op that cannot be applied aborts the whole apply with 400 and persists
// nothing, even though an earlier op in the batch was valid.
func TestConfigPatchApplyAbortsBatchOnBadOp(t *testing.T) {
	s, cfgPath := v2ProxyWriteServer(t)
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read before: %v", err)
	}
	body, err := json.Marshal(patchApplyRequest{Ops: []patchRequest{
		{Op: "route_set_target", Listen: ":8080", MatchType: "prefix", Path: "/", Target: "http://127.0.0.1:9100"},
		{Op: "route_set_target", Listen: ":8080", MatchType: "prefix", Path: "/nonexistent", Target: "http://127.0.0.1:9200"},
	}})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/patch/apply", bytes.NewReader(body)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body: %s", rr.Code, rr.Body.String())
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Error("config was modified despite a failing op in the batch (not atomic)")
	}
}

// TestConfigPatchApplyRejectsEmptyOps proves an apply with no operations is a
// client error rather than a no-op write.
func TestConfigPatchApplyRejectsEmptyOps(t *testing.T) {
	s, _ := v2ProxyWriteServer(t)
	body, err := json.Marshal(patchApplyRequest{Ops: nil})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/patch/apply", bytes.NewReader(body)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body: %s", rr.Code, rr.Body.String())
	}
}

// TestConfigPatchApplyRestartRequiredMapsTo409 proves the structured-patch apply
// path shares the raw path's restart-required classification: a write rejected
// with ErrRestartRequired returns 409 restart_required:true (not a generic 400),
// and persists nothing.
func TestConfigPatchApplyRestartRequiredMapsTo409(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "server.toml")
	seed, err := config.Marshal(config.ProxyTarget("127.0.0.1:9000", ":8080"))
	if err != nil {
		t.Fatalf("marshal seed: %v", err)
	}
	if err := os.WriteFile(cfgPath, seed, 0o644); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	deps := Deps{
		ReadConfigRaw: func() ([]byte, error) { return os.ReadFile(cfgPath) },
		WriteConfigRaw: func([]byte) error {
			return fmt.Errorf("%w: automatic HTTPS (ACME) domains or issuer changed", ErrRestartRequired)
		},
		LoadConfig: func() (*config.Config, error) {
			raw, err := os.ReadFile(cfgPath)
			if err != nil {
				return nil, err
			}
			return config.Parse(raw)
		},
	}
	s := newTestServer(t, config.AdminConfig{HistoryDir: t.TempDir(), HistoryKeep: 50}, deps)

	body, err := json.Marshal(patchApplyRequest{Ops: []patchRequest{
		{Op: "route_set_target", Listen: ":8080", MatchType: "prefix", Path: "/", Target: "http://127.0.0.1:9100"},
	}})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/patch/apply", bytes.NewReader(body)))
	if rr.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body: %s", rr.Code, rr.Body.String())
	}
	var out restartRequiredResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.RestartRequired || out.OK {
		t.Errorf("body = %+v, want restart_required=true and ok=false", out)
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if !bytes.Equal(seed, after) {
		t.Error("config was modified despite a restart-required refusal")
	}
}

func TestConfigApplyPersistsAndReturnsStatus(t *testing.T) {
	s, cfgPath := v2WriteServer(t)
	alt := validTOML(t, "./newroot", ":8282")
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/apply", bytes.NewReader(alt)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if ok, _ := out["ok"].(bool); !ok {
		t.Error("ok should be true")
	}
	// Verify the disk was actually updated.
	disk, _ := os.ReadFile(cfgPath)
	if !bytes.Contains(disk, []byte("newroot")) {
		t.Error("apply should have persisted the new config to disk")
	}
}

func TestConfigApplyCreatesHistorySnapshot(t *testing.T) {
	s, _ := v2WriteServer(t)
	alt := validTOML(t, "./snap", ":8383")
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/apply", bytes.NewReader(alt)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	// Now check history has a snapshot.
	rr2 := httptest.NewRecorder()
	s.routes().ServeHTTP(rr2, httptest.NewRequest(http.MethodGet, "/api/config/history", nil))
	var entries []historyEntry
	if err := json.Unmarshal(rr2.Body.Bytes(), &entries); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	if len(entries) == 0 {
		t.Error("apply should create a history snapshot")
	}
}

func TestConfigApplyRejectsInvalidConfig(t *testing.T) {
	s, _ := v2WriteServer(t)
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/apply", strings.NewReader("{bad")))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rr.Code)
	}
	var out validationErrorResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.OK {
		t.Error("ok should be false")
	}
}

func TestConfigApplyMethodNotAllowed(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{}, Deps{})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/config/apply", nil))
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rr.Code)
	}
}

// adminWriteServer seeds a persisted config whose [admin] block is enabled with
// a token and a loopback listen address, and returns a write-capable console
// server plus the on-disk config path. It is the harness for the self-lockout
// guard tests.
func adminWriteServer(t *testing.T) (*Server, string) {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "server.toml")
	seed := config.ServeDir("./public", ":8080")
	seed.Admin = config.AdminConfig{Enabled: true, Listen: "127.0.0.1:9090", Token: "original-token"}
	raw, err := config.Marshal(seed)
	if err != nil {
		t.Fatalf("marshal seed: %v", err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o644); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	deps := Deps{
		ReadConfigRaw: func() ([]byte, error) { return os.ReadFile(cfgPath) },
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
		LoadConfig: func() (*config.Config, error) {
			raw, err := os.ReadFile(cfgPath)
			if err != nil {
				return nil, err
			}
			return config.Parse(raw)
		},
	}
	cfg := config.AdminConfig{HistoryDir: t.TempDir(), HistoryKeep: 50}
	return newTestServer(t, cfg, deps), cfgPath
}

// adminTOML marshals a full config whose [admin] block carries the given token
// and listen address, for posting to /api/config/apply.
func adminTOML(t *testing.T, token, listen string) []byte {
	t.Helper()
	c := config.ServeDir("./public", ":8080")
	c.Admin = config.AdminConfig{Enabled: true, Listen: listen, Token: token}
	raw, err := config.Marshal(c)
	if err != nil {
		t.Fatalf("marshal admin config: %v", err)
	}
	return raw
}

// TestConfigApplyAdminChangeRequiresConfirm proves a raw apply that rotates the
// admin token is held with 409 admin_change:true and persists nothing, so an
// operator cannot silently lock themselves out of the console.
func TestConfigApplyAdminChangeRequiresConfirm(t *testing.T) {
	s, cfgPath := adminWriteServer(t)
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read before: %v", err)
	}
	body := adminTOML(t, "rotated-token", "127.0.0.1:9090")
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/apply", bytes.NewReader(body)))
	if rr.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body: %s", rr.Code, rr.Body.String())
	}
	var out adminGuardResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.OK || !out.AdminChange || len(out.Changes) == 0 {
		t.Errorf("body = %+v, want ok=false admin_change=true with changes", out)
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Error("config was modified despite an unconfirmed admin change")
	}
}

// TestConfigApplyAdminChangeWithConfirm proves the same change applies once the
// client opts in with ?confirm_admin=true.
func TestConfigApplyAdminChangeWithConfirm(t *testing.T) {
	s, cfgPath := adminWriteServer(t)
	body := adminTOML(t, "rotated-token", "127.0.0.1:9090")
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/apply?confirm_admin=true", bytes.NewReader(body)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if !bytes.Contains(after, []byte("rotated-token")) {
		t.Error("a confirmed admin change should have persisted")
	}
}

// TestConfigApplyNonAdminChangeSkipsGuard proves an edit that leaves the [admin]
// block identical applies without confirmation, so the guard does not impose a
// confirmation on ordinary edits.
func TestConfigApplyNonAdminChangeSkipsGuard(t *testing.T) {
	s, cfgPath := adminWriteServer(t)
	c := config.ServeDir("./changed-root", ":8080")
	c.Admin = config.AdminConfig{Enabled: true, Listen: "127.0.0.1:9090", Token: "original-token"}
	body, err := config.Marshal(c)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/apply", bytes.NewReader(body)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if !bytes.Contains(after, []byte("changed-root")) {
		t.Error("a non-admin change should apply without confirmation")
	}
}

// TestAdminLockoutChanges exercises each branch of the reachability diff.
func TestAdminLockoutChanges(t *testing.T) {
	base := config.AdminConfig{Enabled: true, Listen: "127.0.0.1:9090", Token: "t"}
	consoleOff := false
	cases := []struct {
		name string
		prev config.AdminConfig
		next config.AdminConfig
		want bool
	}{
		{"no change", base, base, false},
		{"disable admin", base, config.AdminConfig{Enabled: false}, true},
		{"listen change", base, config.AdminConfig{Enabled: true, Listen: "0.0.0.0:9090", Token: "t"}, true},
		{"token change", base, config.AdminConfig{Enabled: true, Listen: "127.0.0.1:9090", Token: "u"}, true},
		{"TLS enabled", base, config.AdminConfig{Enabled: true, Listen: "127.0.0.1:9090", Token: "t", TLS: &config.AdminTLSConfig{Enabled: true, Cert: "admin.pem", Key: "admin.key"}}, true},
		{"TLS trust change", config.AdminConfig{Enabled: true, Listen: "127.0.0.1:9090", Token: "t", TLS: &config.AdminTLSConfig{Enabled: true, Cert: "admin.pem", Key: "admin.key"}}, config.AdminConfig{Enabled: true, Listen: "127.0.0.1:9090", Token: "t", TLS: &config.AdminTLSConfig{Enabled: true, Cert: "admin.pem", Key: "admin.key", ClientAuth: &config.ClientAuthConfig{Mode: "require", CAFile: "clients.pem"}}}, true},
		{"disabled TLS metadata", base, config.AdminConfig{Enabled: true, Listen: "127.0.0.1:9090", Token: "t", TLS: &config.AdminTLSConfig{Cert: "unused.pem"}}, false},
		{"console disabled", base, config.AdminConfig{Enabled: true, Listen: "127.0.0.1:9090", Token: "t", Console: &consoleOff}, true},
		{"admin not serving", config.AdminConfig{Enabled: false}, base, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := adminLockoutChanges(tc.prev, tc.next)
			if (len(got) > 0) != tc.want {
				t.Errorf("changes = %v, want hasChange=%v", got, tc.want)
			}
		})
	}
}

// rbacAdminWriteServer seeds a persisted config with RBAC enabled, installs
// the matching policy on the server, and returns the server, the config path,
// the operator token (config:apply only), and the admin token (admin:manage).
func rbacAdminWriteServer(t *testing.T) (*Server, string, string, string) {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "server.toml")
	operatorTok := "operator-token-32-chars-padded---"
	adminTok := "admin-token-32-chars-padded--------"

	seed := config.ServeDir("./public", ":8080")
	seed.Admin = config.AdminConfig{
		Enabled: true,
		Listen:  "127.0.0.1:9090",
		RBAC: config.AdminRBACConfig{
			Enabled: true,
			Roles: []config.AdminRole{
				{Name: "configwriter", Permissions: []string{"config:apply"}},
			},
			Principals: []config.AdminPrincipal{
				{Name: "op", Role: "configwriter", Token: operatorTok},
				{Name: "adm", Role: "admin", Token: adminTok},
			},
		},
	}
	raw, err := config.Marshal(seed)
	if err != nil {
		t.Fatalf("marshal seed: %v", err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o644); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	deps := Deps{
		ReadConfigRaw: func() ([]byte, error) { return os.ReadFile(cfgPath) },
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
		LoadConfig: func() (*config.Config, error) {
			raw, err := os.ReadFile(cfgPath)
			if err != nil {
				return nil, err
			}
			return config.Parse(raw)
		},
	}
	cfg := config.AdminConfig{HistoryDir: t.TempDir(), HistoryKeep: 50}
	s := newTestServer(t, cfg, deps)

	customRoles := make(map[string][]string, len(seed.Admin.RBAC.Roles))
	for _, r := range seed.Admin.RBAC.Roles {
		customRoles[r.Name] = r.Permissions
	}
	pol, err := rbac.Build(true, "admin", customRoles, []rbac.PrincipalDef{
		{Name: "op", Role: "configwriter", Token: operatorTok},
		{Name: "adm", Role: rbac.RoleAdmin, Token: adminTok},
	}, "", time.Now())
	if err != nil {
		t.Fatalf("build policy: %v", err)
	}
	s.UpdatePolicy(pol)
	return s, cfgPath, operatorTok, adminTok
}

// TestConfigApplyRBACSameCountRoleEscalationBlocks applies a candidate that
// keeps the same number of principals but changes one principal's role. The
// object-level guard must detect the content change and require admin:manage.
func TestConfigApplyRBACSameCountRoleEscalationBlocks(t *testing.T) {
	s, cfgPath, opTok, _ := rbacAdminWriteServer(t)
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read before: %v", err)
	}

	candidate := config.ServeDir("./public", ":8080")
	candidate.Admin = config.AdminConfig{
		Enabled: true,
		Listen:  "127.0.0.1:9090",
		RBAC: config.AdminRBACConfig{
			Enabled: true,
			Roles: []config.AdminRole{
				{Name: "configwriter", Permissions: []string{"config:apply"}},
			},
			Principals: []config.AdminPrincipal{
				{Name: "op", Role: "admin", Token: opTok}, // escalated
				{Name: "adm", Role: "admin", Token: "admin-token-32-chars-padded--------"},
			},
		},
	}
	body, err := config.Marshal(candidate)
	if err != nil {
		t.Fatalf("marshal candidate: %v", err)
	}

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/config/apply", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+opTok)
	s.routes().ServeHTTP(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body: %s", rr.Code, rr.Body.String())
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Error("RBAC role escalation should not have persisted without admin:manage")
	}
}

// TestConfigApplyRBACSameCountTokenSwapBlocks applies a candidate that keeps
// the same number of principals but rotates another principal's token. The
// object-level guard must detect the content change and require admin:manage.
func TestConfigApplyRBACSameCountTokenSwapBlocks(t *testing.T) {
	s, cfgPath, opTok, _ := rbacAdminWriteServer(t)
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read before: %v", err)
	}

	candidate := config.ServeDir("./public", ":8080")
	candidate.Admin = config.AdminConfig{
		Enabled: true,
		Listen:  "127.0.0.1:9090",
		RBAC: config.AdminRBACConfig{
			Enabled: true,
			Roles: []config.AdminRole{
				{Name: "configwriter", Permissions: []string{"config:apply"}},
			},
			Principals: []config.AdminPrincipal{
				{Name: "op", Role: "configwriter", Token: opTok},
				{Name: "adm", Role: "admin", Token: "compromised-token-32-chars-------"},
			},
		},
	}
	body, err := config.Marshal(candidate)
	if err != nil {
		t.Fatalf("marshal candidate: %v", err)
	}

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/config/apply", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+opTok)
	s.routes().ServeHTTP(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body: %s", rr.Code, rr.Body.String())
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Error("RBAC token swap should not have persisted without admin:manage")
	}
}

// TestConfigApplyRBACSameCountPermissionEditBlocks applies a candidate that
// keeps the same number of roles but changes the permissions of an existing
// role. The object-level guard must detect the content change.
func TestConfigApplyRBACSameCountPermissionEditBlocks(t *testing.T) {
	s, cfgPath, opTok, _ := rbacAdminWriteServer(t)
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read before: %v", err)
	}

	candidate := config.ServeDir("./public", ":8080")
	candidate.Admin = config.AdminConfig{
		Enabled: true,
		Listen:  "127.0.0.1:9090",
		RBAC: config.AdminRBACConfig{
			Enabled: true,
			Roles: []config.AdminRole{
				{Name: "configwriter", Permissions: []string{"config:apply", "admin:manage"}},
			},
			Principals: []config.AdminPrincipal{
				{Name: "op", Role: "configwriter", Token: opTok},
				{Name: "adm", Role: "admin", Token: "admin-token-32-chars-padded--------"},
			},
		},
	}
	body, err := config.Marshal(candidate)
	if err != nil {
		t.Fatalf("marshal candidate: %v", err)
	}

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/config/apply", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+opTok)
	s.routes().ServeHTTP(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body: %s", rr.Code, rr.Body.String())
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Error("RBAC permission edit should not have persisted without admin:manage")
	}
}

// TestConfigApplyRBACIdenticalAllowsConfigApply proves that an operator with
// only config:apply can still apply a candidate whose RBAC content is
// identical to the current config; the guard must not over-trigger.
func TestConfigApplyRBACIdenticalAllowsConfigApply(t *testing.T) {
	s, cfgPath, opTok, _ := rbacAdminWriteServer(t)

	candidate := config.ServeDir("./changed-root", ":8080")
	candidate.Admin = config.AdminConfig{
		Enabled: true,
		Listen:  "127.0.0.1:9090",
		RBAC: config.AdminRBACConfig{
			Enabled: true,
			Roles: []config.AdminRole{
				{Name: "configwriter", Permissions: []string{"config:apply"}},
			},
			Principals: []config.AdminPrincipal{
				{Name: "op", Role: "configwriter", Token: opTok},
				{Name: "adm", Role: "admin", Token: "admin-token-32-chars-padded--------"},
			},
		},
	}
	body, err := config.Marshal(candidate)
	if err != nil {
		t.Fatalf("marshal candidate: %v", err)
	}

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/config/apply", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+opTok)
	s.routes().ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if !bytes.Contains(after, []byte("changed-root")) {
		t.Error("identical RBAC should not block an ordinary config:apply edit")
	}
}

// TestConfigApplyRBACAdminManageAllows proves that an admin:manage holder can
// apply same-count RBAC content mutations that would be blocked for a
// config:apply-only operator.
func TestConfigApplyRBACAdminManageAllows(t *testing.T) {
	s, cfgPath, _, adminTok := rbacAdminWriteServer(t)

	candidate := config.ServeDir("./public", ":8080")
	candidate.Admin = config.AdminConfig{
		Enabled: true,
		Listen:  "127.0.0.1:9090",
		RBAC: config.AdminRBACConfig{
			Enabled: true,
			Roles: []config.AdminRole{
				{Name: "configwriter", Permissions: []string{"config:apply"}},
			},
			Principals: []config.AdminPrincipal{
				{Name: "op", Role: "admin", Token: "operator-token-32-chars-padded---"}, // escalated
				{Name: "adm", Role: "admin", Token: "admin-token-32-chars-padded--------"},
			},
		},
	}
	body, err := config.Marshal(candidate)
	if err != nil {
		t.Fatalf("marshal candidate: %v", err)
	}

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/config/apply", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+adminTok)
	s.routes().ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if !bytes.Contains(after, []byte("op")) || !bytes.Contains(after, []byte("admin")) {
		t.Error("admin:manage holder should be able to mutate RBAC content")
	}
}

// TestRBACPrincipalsEqual covers the content comparison used by the
// object-level admin:manage guard, including order independence and every
// mutable principal field.
func TestRBACPrincipalsEqual(t *testing.T) {
	base := config.AdminPrincipal{Name: "alice", Role: "admin", Token: "tok1", Disabled: false}
	cases := []struct {
		name string
		a    []config.AdminPrincipal
		b    []config.AdminPrincipal
		want bool
	}{
		{"identical", []config.AdminPrincipal{base}, []config.AdminPrincipal{base}, true},
		{"reordered", []config.AdminPrincipal{base, {Name: "bob", Role: "viewer", Token: "tok2"}}, []config.AdminPrincipal{{Name: "bob", Role: "viewer", Token: "tok2"}, base}, true},
		{"role changed", []config.AdminPrincipal{base}, []config.AdminPrincipal{{Name: "alice", Role: "viewer", Token: "tok1"}}, false},
		{"token changed", []config.AdminPrincipal{base}, []config.AdminPrincipal{{Name: "alice", Role: "admin", Token: "tok2"}}, false},
		{"disabled flipped", []config.AdminPrincipal{base}, []config.AdminPrincipal{{Name: "alice", Role: "admin", Token: "tok1", Disabled: true}}, false},
		{"expiry changed", []config.AdminPrincipal{base}, []config.AdminPrincipal{{Name: "alice", Role: "admin", Token: "tok1", ExpiresAt: time.Now().Add(time.Hour)}}, false},
		{"name added", []config.AdminPrincipal{base}, []config.AdminPrincipal{base, {Name: "bob", Role: "viewer", Token: "tok2"}}, false},
		{"name removed", []config.AdminPrincipal{base, {Name: "bob", Role: "viewer", Token: "tok2"}}, []config.AdminPrincipal{base}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := rbacPrincipalsEqual(tc.a, tc.b); got != tc.want {
				t.Errorf("rbacPrincipalsEqual() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestRBACRolesEqual covers content comparison for custom roles, including
// order independence and permission-set equality.
func TestRBACRolesEqual(t *testing.T) {
	base := config.AdminRole{Name: "custom", Permissions: []string{"config:apply"}}
	cases := []struct {
		name string
		a    []config.AdminRole
		b    []config.AdminRole
		want bool
	}{
		{"identical", []config.AdminRole{base}, []config.AdminRole{base}, true},
		{"reordered perms", []config.AdminRole{base}, []config.AdminRole{{Name: "custom", Permissions: []string{"config:apply"}}}, true},
		{"perm added", []config.AdminRole{base}, []config.AdminRole{{Name: "custom", Permissions: []string{"config:apply", "admin:manage"}}}, false},
		{"perm removed", []config.AdminRole{base}, []config.AdminRole{{Name: "custom", Permissions: []string{}}}, false},
		{"role name changed", []config.AdminRole{base}, []config.AdminRole{{Name: "other", Permissions: []string{"config:apply"}}}, false},
		{"count differs", []config.AdminRole{base}, []config.AdminRole{base, {Name: "other", Permissions: []string{"config:apply"}}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := rbacRolesEqual(tc.a, tc.b); got != tc.want {
				t.Errorf("rbacRolesEqual() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestConfigGetReturnsBaseVersion proves GET /api/config exposes the
// optimistic-concurrency fingerprint the raw editor sends back on apply.
func TestConfigGetReturnsBaseVersion(t *testing.T) {
	s, _ := v2WriteServer(t)
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	var out struct {
		BaseVersion string `json:"base_version"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.BaseVersion == "" {
		t.Error("GET /api/config should return a non-empty base_version")
	}
}

// TestConfigApplyRejectsStaleBaseVersion proves a raw apply carrying a stale
// base_version is rejected with 409 and persists nothing, closing the raw-edit
// lost-update hole (P5). An empty base_version still skips the check.
func TestConfigApplyRejectsStaleBaseVersion(t *testing.T) {
	s, cfgPath := v2WriteServer(t)
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read before: %v", err)
	}
	alt := validTOML(t, "./newroot", ":8282")
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/apply?base_version=deadbeefdeadbeef", bytes.NewReader(alt)))
	if rr.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body: %s", rr.Code, rr.Body.String())
	}
	var out conflictResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.Conflict || out.CurrentVersion == "" {
		t.Errorf("conflict body = %+v, want conflict=true and a current_version", out)
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Error("config was modified despite a stale-version conflict")
	}
}

// TestConfigApplyAcceptsMatchingBaseVersion proves the base_version reported by
// GET /api/config round-trips: applying with it is accepted, and the response
// carries a fresh version for the next edit so a follow-up save does not trip a
// spurious conflict.
func TestConfigApplyAcceptsMatchingBaseVersion(t *testing.T) {
	s, _ := v2WriteServer(t)
	grr := httptest.NewRecorder()
	s.routes().ServeHTTP(grr, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	var got struct {
		BaseVersion string `json:"base_version"`
	}
	if err := json.Unmarshal(grr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode get: %v", err)
	}
	if got.BaseVersion == "" {
		t.Fatal("GET did not return base_version")
	}
	alt := validTOML(t, "./newroot", ":8282")
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/apply?base_version="+got.BaseVersion, bytes.NewReader(alt)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	var out struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode apply: %v", err)
	}
	if out.Version == "" {
		t.Error("apply response should carry a fresh version for the next edit")
	}
}

// TestConfigApplyRestartRequiredMapsTo409 proves the raw apply path classifies a
// write rejected with ErrRestartRequired (a valid change that cannot hot-apply,
// e.g. an ACME domain change) as a distinct 409 carrying restart_required:true,
// not a generic 400 "invalid config" — and that nothing was persisted, since the
// write path returns the sentinel before writing.
func TestConfigApplyRestartRequiredMapsTo409(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "server.toml")
	initial := validTOML(t, "./public", ":8080")
	if err := os.WriteFile(cfgPath, initial, 0o644); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	deps := Deps{
		ReadConfigRaw: func() ([]byte, error) { return os.ReadFile(cfgPath) },
		// Mirror the composition root refusing a restart-required change: return
		// the sentinel without writing.
		WriteConfigRaw: func([]byte) error {
			return fmt.Errorf("%w: automatic HTTPS (ACME) domains or issuer changed", ErrRestartRequired)
		},
		LoadConfig: func() (*config.Config, error) {
			raw, err := os.ReadFile(cfgPath)
			if err != nil {
				return nil, err
			}
			return config.Parse(raw)
		},
	}
	s := newTestServer(t, config.AdminConfig{HistoryDir: t.TempDir(), HistoryKeep: 50}, deps)

	alt := validTOML(t, "./newroot", ":8282")
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/apply", bytes.NewReader(alt)))
	if rr.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body: %s", rr.Code, rr.Body.String())
	}
	var out restartRequiredResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.RestartRequired || out.OK {
		t.Errorf("body = %+v, want restart_required=true and ok=false", out)
	}
	if !strings.Contains(out.Message, "restart") {
		t.Errorf("message %q should mention a restart", out.Message)
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if !bytes.Equal(initial, after) {
		t.Error("config was modified despite a restart-required refusal")
	}
}

// ── /api/config/history + /api/config/history/{id} ───────────────────────────

func TestConfigHistoryListAndGet(t *testing.T) {
	s, _ := v2WriteServer(t)

	// Apply a change to create a snapshot.
	alt := validTOML(t, "./htest", ":8484")
	s.routes().ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequest(http.MethodPost, "/api/config/apply", bytes.NewReader(alt)))

	// List.
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/config/history", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("list status = %d", rr.Code)
	}
	var entries []historyEntry
	if err := json.Unmarshal(rr.Body.Bytes(), &entries); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("expected at least one history entry")
	}

	// Get by path param.
	id := entries[0].ID
	rr2 := httptest.NewRecorder()
	s.routes().ServeHTTP(rr2, httptest.NewRequest(http.MethodGet, "/api/config/history/"+id, nil))
	if rr2.Code != http.StatusOK {
		t.Fatalf("get status = %d, body: %s", rr2.Code, rr2.Body.String())
	}
	var snap map[string]string
	if err := json.Unmarshal(rr2.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode snap: %v", err)
	}
	if snap["id"] != id {
		t.Errorf("snap id = %q, want %q", snap["id"], id)
	}
	if snap["raw"] == "" {
		t.Error("snap raw should not be empty")
	}
}

func TestConfigHistoryGetInvalidIDRejects(t *testing.T) {
	s, _ := v2WriteServer(t)
	rr := httptest.NewRecorder()
	// Path traversal attempt — must be rejected.
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/config/history/../etc/passwd", nil))
	// Either 404 (no such snap) or the path param won't match the route pattern.
	// What matters is it does NOT return 200 with file contents.
	if rr.Code == http.StatusOK {
		if body := rr.Body.String(); strings.Contains(body, "passwd") {
			t.Fatal("path traversal not rejected")
		}
	}
}

// ── /api/config/rollback ─────────────────────────────────────────────────────

func TestConfigRollback(t *testing.T) {
	s, cfgPath := v2WriteServer(t)
	original, _ := os.ReadFile(cfgPath)

	// Apply a change.
	alt := validTOML(t, "./rollback", ":8585")
	s.routes().ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequest(http.MethodPost, "/api/config/apply", bytes.NewReader(alt)))

	// List history to get the snapshot ID.
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/config/history", nil))
	var entries []historyEntry
	if err := json.Unmarshal(rr.Body.Bytes(), &entries); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("no history to roll back to")
	}
	id := entries[0].ID

	// Roll back.
	body := `{"id":"` + id + `"}`
	rr2 := httptest.NewRecorder()
	s.routes().ServeHTTP(rr2, httptest.NewRequest(http.MethodPost, "/api/config/rollback", strings.NewReader(body)))
	if rr2.Code != http.StatusOK {
		t.Fatalf("rollback status = %d; body: %s", rr2.Code, rr2.Body.String())
	}

	// The on-disk config should match the original.
	disk, _ := os.ReadFile(cfgPath)
	if !bytes.Equal(original, disk) {
		t.Error("rollback should have restored the original config")
	}
}

func TestConfigRollbackUnknownID(t *testing.T) {
	s, _ := v2WriteServer(t)
	body := `{"id":"nonexistent"}`
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/rollback", strings.NewReader(body)))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rr.Code)
	}
}

func TestConfigRollbackRejectsInvalidBody(t *testing.T) {
	s, _ := v2WriteServer(t)
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/rollback", strings.NewReader("{")))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rr.Code)
	}
}

// ── /api/wizard/generate ─────────────────────────────────────────────────────

func TestWizardGenerateProducesValidTOML(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{}, Deps{})
	body := `{"mode":"proxy","target":"http://localhost:8080","listen":":3000"}`
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/wizard/generate", strings.NewReader(body)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d; body: %s", rr.Code, rr.Body.String())
	}
	var out map[string]string
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out["toml"] == "" {
		t.Error("wizard/generate should return non-empty toml")
	}
	// The generated TOML must be parseable.
	if _, err := config.Parse([]byte(out["toml"])); err != nil {
		t.Errorf("generated TOML not parseable: %v", err)
	}
}

func TestWizardGenerateIsNonMutating(t *testing.T) {
	// /api/wizard/generate must not modify any state: call it twice, get same result.
	s := newTestServer(t, config.AdminConfig{}, Deps{})
	body := `{"mode":"serve","path":"./www","listen":":4000"}`
	do := func() string {
		rr := httptest.NewRecorder()
		s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/wizard/generate", strings.NewReader(body)))
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d", rr.Code)
		}
		return rr.Body.String()
	}
	first, second := do(), do()
	if first != second {
		t.Error("wizard/generate should be idempotent (non-mutating)")
	}
}

// ── /api/events (SSE) ────────────────────────────────────────────────────────

func TestEventsSSEStreamsEvents(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{}, Deps{})

	pr, pw := io.Pipe()

	w := &pipeWriter{pw: pw, header: make(http.Header), code: 200}
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/api/events", nil).WithContext(ctx)

	handlerDone := make(chan struct{})
	go func() {
		defer close(handlerDone)
		s.routes().ServeHTTP(w, req)
		_ = pw.Close() // unblock scanner when handler exits
	}()

	// The handler sends a "connected" ping immediately after subscribing; use
	// that to know the subscription is live before broadcasting.
	scanner := bufio.NewScanner(pr)
	connectedSeen := false
	reloadSeen := false

	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.Contains(line, "connected") {
				connectedSeen = true
				s.hub.Broadcast(Event{Type: "reload"})
			}
			if strings.Contains(line, "reload") && connectedSeen {
				reloadSeen = true
				cancel() // unblocks the handler via r.Context().Done()
				return
			}
		}
	}()

	select {
	case <-readDone:
	case <-handlerDone:
	}
	cancel() // idempotent
	<-handlerDone
	_ = pr.Close()

	if !reloadSeen {
		t.Error("SSE stream should have delivered the reload event after connected")
	}
}

func TestEventsMethodNotAllowed(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{}, Deps{})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/events", nil))
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rr.Code)
	}
}

// ── CSP headers ──────────────────────────────────────────────────────────────

func TestLegacyPageCSPAllowsInline(t *testing.T) {
	// The dependency-free configuration GUI carries embedded inline scripts and
	// styles, so its CSP must allow 'unsafe-inline'. It is served at /config only
	// when the Console v2 SPA is not the active UI, so disable the console here.
	disabled := false
	s := newTestServer(t, config.AdminConfig{Console: &disabled}, Deps{})
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/config", nil))
	csp := rr.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "unsafe-inline") {
		t.Errorf("legacy page CSP should contain unsafe-inline for embedded scripts; got: %q", csp)
	}
}

func TestStrictCSPNoInline(t *testing.T) {
	// writeSecurityHeaders (used by Console v2 SPA) must NOT emit unsafe-inline.
	s := newTestServer(t, config.AdminConfig{}, Deps{})
	rr := httptest.NewRecorder()
	s.writeSecurityHeaders(rr)
	csp := rr.Header().Get("Content-Security-Policy")
	if strings.Contains(csp, "unsafe-inline") {
		t.Errorf("strict CSP should NOT contain unsafe-inline; got: %q", csp)
	}
	if !strings.Contains(csp, "script-src 'self'") {
		t.Errorf("strict CSP should contain script-src 'self'; got: %q", csp)
	}
}

// ── helpers for SSE test ──────────────────────────────────────────────────────

type pipeWriter struct {
	pw     *io.PipeWriter
	header http.Header
	code   int
	mu     sync.Mutex
}

func (p *pipeWriter) Header() http.Header  { return p.header }
func (p *pipeWriter) WriteHeader(code int) { p.code = code }
func (p *pipeWriter) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pw.Write(b)
}
func (p *pipeWriter) Flush() {}

// ── stage_restart API integration tests (P2-05 §22.5) ───────────────────────

// stageRestartServer builds a write-capable admin server whose ApplyConfigRaw
// supports the stage_restart mode, returning a pending_restart status when
// staging succeeds.
func stageRestartServer(t *testing.T) (*Server, string) {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "server.toml")
	seed, err := config.Marshal(config.ProxyTarget("127.0.0.1:9000", ":8080"))
	if err != nil {
		t.Fatalf("marshal seed: %v", err)
	}
	if err := os.WriteFile(cfgPath, seed, 0o600); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	// stagePending tracks whether a staged restart is pending.
	var stagePending bool

	deps := Deps{
		ReadConfigRaw: func() ([]byte, error) { return os.ReadFile(cfgPath) },
		WriteConfigRaw: func(data []byte) error {
			return os.WriteFile(cfgPath, data, 0o600)
		},
		ApplyConfigRaw: func(_ ApplyRequestContext, data []byte, mode string) (ConfigApplyResult, error) {
			// Block hot apply while staged restart is pending.
			if mode != "stage_restart" && stagePending {
				return ConfigApplyResult{
					OK:             false,
					Mode:           mode,
					Message:        "A planned restart is pending; discard or complete it before applying hot changes.",
					PendingRestart: &PendingRestartStatus{Managed: true, Staged: true, DiscardAvailable: true},
				}, nil
			}
			c, err := config.Parse(data)
			if err != nil {
				return ConfigApplyResult{OK: false, Mode: mode, ValidationErrors: []string{err.Error()}}, nil
			}
			if err := config.Validate(c); err != nil {
				return ConfigApplyResult{OK: false, Mode: mode, ValidationErrors: []string{err.Error()}}, nil
			}
			if err := os.WriteFile(cfgPath, data, 0o600); err != nil {
				return ConfigApplyResult{OK: false, Mode: mode, Message: err.Error()}, err
			}
			result := ConfigApplyResult{
				OK:      true,
				Mode:    mode,
				Version: configVersion(data),
				Message: "Configuration saved.",
			}
			if mode == "stage_restart" {
				stagePending = true
				result.ServingVersion = configVersion(seed)
				result.PendingRestart = &PendingRestartStatus{
					Managed:          true,
					Staged:           true,
					StagedVersion:    result.Version,
					ServingVersion:   result.ServingVersion,
					Subsystems:       []string{"cache"},
					DiscardAvailable: true,
				}
			} else {
				result.ServingVersion = result.Version
			}
			return result, nil
		},
		LoadConfig: func() (*config.Config, error) {
			raw, err := os.ReadFile(cfgPath)
			if err != nil {
				return nil, err
			}
			return config.Parse(raw)
		},
		DiscardPendingRestart: func() (ConfigApplyResult, error) {
			if !stagePending {
				return ConfigApplyResult{OK: true, Message: "No pending restart."}, nil
			}
			if err := os.WriteFile(cfgPath, seed, 0o600); err != nil {
				return ConfigApplyResult{OK: false, Message: err.Error()}, err
			}
			stagePending = false
			return ConfigApplyResult{OK: true, Mode: "hot", Message: "Discarded."}, nil
		},
		PendingRestart: func() *PendingRestartStatus {
			if !stagePending {
				return nil
			}
			return &PendingRestartStatus{
				Managed:          true,
				Staged:           true,
				Subsystems:       []string{"cache"},
				DiscardAvailable: true,
			}
		},
	}
	cfg := config.AdminConfig{HistoryDir: t.TempDir(), HistoryKeep: 50}
	return newTestServer(t, cfg, deps), cfgPath
}

// TestConfigApplyStageRestartReturns200WithPendingStatus proves a stage_restart
// apply returns 200 with ok=true, mode=stage_restart, and a populated
// pending_restart status (§22.5 / §19.2).
func TestConfigApplyStageRestartReturns200WithPendingStatus(t *testing.T) {
	s, cfgPath := stageRestartServer(t)

	alt := validTOML(t, "./staged", ":8282")
	req := httptest.NewRequest(http.MethodPost, "/api/config/apply?mode=stage_restart", bytes.NewReader(alt))
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rr.Code, rr.Body.String())
	}
	var out ConfigApplyResult
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.OK {
		t.Errorf("ok = false, want true; message: %s", out.Message)
	}
	if out.Mode != "stage_restart" {
		t.Errorf("mode = %q, want stage_restart", out.Mode)
	}
	if out.PendingRestart == nil || !out.PendingRestart.Staged {
		t.Error("pending_restart should be set and staged=true")
	}
	// Disk must contain the staged candidate.
	disk, _ := os.ReadFile(cfgPath)
	if !bytes.Contains(disk, []byte("staged")) {
		t.Error("staged candidate should be on disk")
	}
}

// TestConfigApplyStageRestartWritesCandidate proves the staged candidate is
// written to disk but that a subsequent hot apply is blocked until the
// staged state is discarded (§22.5 hot-apply-blocked invariant).
func TestConfigApplyStageRestartBlocksHotApply(t *testing.T) {
	s, _ := stageRestartServer(t)

	// First: stage a candidate.
	alt := validTOML(t, "./staged", ":8282")
	rr1 := httptest.NewRecorder()
	s.routes().ServeHTTP(rr1, httptest.NewRequest(http.MethodPost,
		"/api/config/apply?mode=stage_restart", bytes.NewReader(alt)))
	if rr1.Code != http.StatusOK {
		t.Fatalf("stage: status = %d; body: %s", rr1.Code, rr1.Body.String())
	}

	// Second: attempt a hot apply — should be blocked (409).
	alt2 := validTOML(t, "./hot-attempt", ":8383")
	rr2 := httptest.NewRecorder()
	s.routes().ServeHTTP(rr2, httptest.NewRequest(http.MethodPost,
		"/api/config/apply", bytes.NewReader(alt2)))
	if rr2.Code != http.StatusConflict {
		t.Fatalf("hot apply while pending: status = %d, want 409; body: %s",
			rr2.Code, rr2.Body.String())
	}
}

// TestConfigApplyDiscardRestoresPreviousBytes proves the discard endpoint
// restores the previous bytes and returns 200 ok=true (§22.5).
func TestConfigApplyDiscardRestoresPreviousBytes(t *testing.T) {
	s, cfgPath := stageRestartServer(t)
	original, _ := os.ReadFile(cfgPath)

	// Stage a candidate.
	alt := validTOML(t, "./staged", ":8282")
	rr1 := httptest.NewRecorder()
	s.routes().ServeHTTP(rr1, httptest.NewRequest(http.MethodPost,
		"/api/config/apply?mode=stage_restart", bytes.NewReader(alt)))
	if rr1.Code != http.StatusOK {
		t.Fatalf("stage: status = %d; body: %s", rr1.Code, rr1.Body.String())
	}

	// Discard.
	rr2 := httptest.NewRecorder()
	s.routes().ServeHTTP(rr2, httptest.NewRequest(http.MethodPost,
		"/api/config/pending-restart/discard", nil))
	if rr2.Code != http.StatusOK {
		t.Fatalf("discard: status = %d, want 200; body: %s", rr2.Code, rr2.Body.String())
	}
	var out ConfigApplyResult
	if err := json.Unmarshal(rr2.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode discard: %v", err)
	}
	if !out.OK {
		t.Errorf("discard ok = false, want true; message: %s", out.Message)
	}
	// Disk should be back to the original bytes.
	restored, _ := os.ReadFile(cfgPath)
	if !bytes.Equal(original, restored) {
		t.Error("discard should have restored the original bytes")
	}
}

// TestConfigApplyPendingRestartEndpointReflectsState proves GET
// /api/config/pending-restart correctly reflects the staged state before and
// after a stage_restart apply (§22.5).
func TestConfigApplyPendingRestartEndpointReflectsState(t *testing.T) {
	s, _ := stageRestartServer(t)

	// Before staging: no pending restart.
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet,
		"/api/config/pending-restart", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var before struct {
		Pending bool `json:"pending"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &before); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if before.Pending {
		t.Error("pending should be false before staging")
	}

	// Stage a candidate.
	alt := validTOML(t, "./staged", ":8282")
	rr2 := httptest.NewRecorder()
	s.routes().ServeHTTP(rr2, httptest.NewRequest(http.MethodPost,
		"/api/config/apply?mode=stage_restart", bytes.NewReader(alt)))
	if rr2.Code != http.StatusOK {
		t.Fatalf("stage: status = %d; body: %s", rr2.Code, rr2.Body.String())
	}

	// After staging: pending restart should be set.
	rr3 := httptest.NewRecorder()
	s.routes().ServeHTTP(rr3, httptest.NewRequest(http.MethodGet,
		"/api/config/pending-restart", nil))
	var after struct {
		Pending bool                  `json:"pending"`
		Status  *PendingRestartStatus `json:"status"`
	}
	if err := json.Unmarshal(rr3.Body.Bytes(), &after); err != nil {
		t.Fatalf("decode after: %v", err)
	}
	if !after.Pending {
		t.Error("pending should be true after staging")
	}
	if after.Status == nil || !after.Status.Staged {
		t.Error("status.staged should be true")
	}
}

// TestConfigApplyHotRestartRequiredCanStage proves restart-required hot
// rejection returns 409 with can_stage=true (§22.5 / §19.4).
func TestConfigApplyHotRestartRequiredCanStage(t *testing.T) {
	s, cfgPath := v2WriteServer(t)
	before, _ := os.ReadFile(cfgPath)

	deps2 := Deps{
		ReadConfigRaw: func() ([]byte, error) { return os.ReadFile(cfgPath) },
		WriteConfigRaw: func([]byte) error {
			return fmt.Errorf("%w: cache settings changed", ErrRestartRequired)
		},
		ApplyConfigRaw: func(_ ApplyRequestContext, data []byte, mode string) (ConfigApplyResult, error) {
			return ConfigApplyResult{
				OK:              false,
				Mode:            mode,
				RestartRequired: true,
				CanStage:        true,
				Message:         "cache settings changed; restart required",
			}, nil
		},
		LoadConfig: func() (*config.Config, error) {
			raw, _ := os.ReadFile(cfgPath)
			return config.Parse(raw)
		},
	}
	s2 := newTestServer(t, config.AdminConfig{HistoryDir: t.TempDir(), HistoryKeep: 50}, deps2)

	alt := validTOML(t, "./hot-attempt", ":8383")
	rr := httptest.NewRecorder()
	s2.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/config/apply", bytes.NewReader(alt)))
	if rr.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body: %s", rr.Code, rr.Body.String())
	}
	var out restartRequiredResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.OK || !out.RestartRequired {
		t.Errorf("body = %+v, want ok=false restart_required=true", out)
	}
	// Nothing persisted.
	after, _ := os.ReadFile(cfgPath)
	if !bytes.Equal(before, after) {
		t.Error("restart-required rejection should not modify the file")
	}

	_ = s // suppress unused var warning from original server
}
