// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/rbac"
)

const diskBody = `{"question":"disk","host":"127.0.0.1:18081","path":"/api/"}`

func diskSourceConfig() *config.Config {
	cfg := diagnoseFixtureConfig()
	cfg.Servers[0].Locations[2].ProxyPass = diagAPI
	return cfg
}

func newDiskDiagnoseServer(deps Deps) *Server {
	s := &Server{deps: deps}
	s.installAuth(config.AdminConfig{}, nil)
	return s
}

func TestDiagnoseDiskComparesSourceAndServingRouteSelections(t *testing.T) {
	f := newDiagnoseFixture()
	source := diskSourceConfig()
	var reads atomic.Int32
	deps := f.deps()
	deps.LoadConfig = func() (*config.Config, error) {
		reads.Add(1)
		return source, nil
	}
	s := newDiskDiagnoseServer(deps)

	status, d, body := diagnoseRequest(t, s, diskBody, context.Background())
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	if d.Code != adminapi.DiagnosisFileActiveDivergence || d.Disk == nil || d.Disk.Relation != "route_divergent" {
		t.Fatalf("diagnosis = %+v", d)
	}
	if reads.Load() != 2 {
		t.Fatalf("source reads = %d, want 2", reads.Load())
	}
}

func TestDiagnoseDiskLeavesEquivalentSelectionDespiteOtherConfigChanges(t *testing.T) {
	f := newDiagnoseFixture()
	source := diagnoseFixtureConfig()
	source.Servers[0].Locations[0].ProxyPass = "http://unrelated.example"
	deps := f.deps()
	deps.LoadConfig = func() (*config.Config, error) { return source, nil }
	s := newDiskDiagnoseServer(deps)

	status, d, body := diagnoseRequest(t, s, diskBody, context.Background())
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	if d.Code != adminapi.DiagnosisRouteSelectionObserved || d.Disk == nil || d.Disk.Relation != "route_equivalent" {
		t.Fatalf("diagnosis = %+v", d)
	}
}

func TestDiagnoseDiskRequiresOptInPermissionBeforeReadingSource(t *testing.T) {
	f := newDiagnoseFixture()
	var reads atomic.Int32
	deps := f.deps()
	deps.LoadConfig = func() (*config.Config, error) {
		reads.Add(1)
		return diskSourceConfig(), nil
	}
	s := newDiskDiagnoseServer(deps)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", strings.NewReader(diskBody))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(rbac.WithIdentity(req.Context(), rbac.Identity{
		Principal: "viewer", Permissions: []rbac.Permission{rbac.StatusRead},
	}))
	rec := httptest.NewRecorder()
	s.handleV1Diagnose(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if reads.Load() != 0 {
		t.Fatalf("unauthorized diagnosis read the configured source %d times", reads.Load())
	}
}

func TestDiagnoseDiskBudgetBoundsStalledSourceReadAndRetainsWorkerSlot(t *testing.T) {
	previousBudget := diagnoseBudget
	diagnoseBudget = 25 * time.Millisecond
	defer func() { diagnoseBudget = previousBudget }()

	f := newDiagnoseFixture()
	entered := make(chan struct{})
	release := make(chan struct{})
	var reads atomic.Int32
	deps := f.deps()
	deps.LoadConfig = func() (*config.Config, error) {
		if reads.Add(1) == 1 {
			close(entered)
			<-release
		}
		return diskSourceConfig(), nil
	}
	s := newDiskDiagnoseServer(deps)
	status, d, body := diagnoseRequest(t, s, diskBody, context.Background())
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("configured source read did not start")
	}
	if d.Code != adminapi.DiagnosisLimitReached || d.Disk != nil || d.Provenance.EvidenceReads != 1 {
		close(release)
		t.Fatalf("stalled read diagnosis = %+v", d)
	}

	status, competing, body := diagnoseRequest(t, s, diskBody, context.Background())
	if status != http.StatusOK {
		close(release)
		t.Fatalf("competing status = %d, body = %s", status, body)
	}
	if !strings.Contains(competing.Summary, "in progress") {
		close(release)
		t.Fatalf("competing diagnosis did not report worker slot: %+v", competing)
	}
	close(release)
	waitUntil(t, func() bool {
		_, busy := s.diagnoses.Load("shared")
		return !busy
	})
}

func TestDiagnoseDiskResponseContainsOnlyBoundedComparisonFields(t *testing.T) {
	f := newDiagnoseFixture()
	deps := f.deps()
	deps.LoadConfig = func() (*config.Config, error) { return diskSourceConfig(), nil }
	s := newDiskDiagnoseServer(deps)
	_, _, body := diagnoseRequest(t, s, diskBody, context.Background())
	var response map[string]any
	if err := json.Unmarshal([]byte(body), &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	disk, ok := response["disk"].(map[string]any)
	if !ok {
		t.Fatalf("disk comparison missing: %s", body)
	}
	for _, forbidden := range []string{"path", "toml", "error", "secret"} {
		if _, exists := disk[forbidden]; exists {
			t.Errorf("disk response contains forbidden field %q: %#v", forbidden, disk)
		}
	}
}

func TestDiagnoseDiskReportsChangingSourceAsInconclusive(t *testing.T) {
	f := newDiagnoseFixture()
	first := diskSourceConfig()
	second := diagnoseFixtureConfig()
	second.Servers[0].Locations[2].ProxyPass = "http://changed.example"
	var reads atomic.Int32
	deps := f.deps()
	deps.LoadConfig = func() (*config.Config, error) {
		if reads.Add(1) == 1 {
			return first, nil
		}
		return second, nil
	}
	s := newDiskDiagnoseServer(deps)

	status, d, body := diagnoseRequest(t, s, diskBody, context.Background())
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	if d.Code != adminapi.DiagnosisStaleGeneration || d.Disk != nil || d.Freshness.State != "stale" {
		t.Fatalf("changed source diagnosis = %+v", d)
	}
}

func TestDiagnoseDiskDoesNotDiscloseLoaderErrors(t *testing.T) {
	f := newDiagnoseFixture()
	var reads atomic.Int32
	deps := f.deps()
	deps.LoadConfig = func() (*config.Config, error) {
		if reads.Add(1) == 1 {
			return diskSourceConfig(), nil
		}
		return nil, errors.New("private config path and SECRET_VALUE")
	}
	s := newDiskDiagnoseServer(deps)

	status, d, body := diagnoseRequest(t, s, diskBody, context.Background())
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	if d.Code != adminapi.DiagnosisObservationUnavailable || d.Disk == nil ||
		d.Disk.SourceState != "unavailable" {
		t.Fatalf("loader failure diagnosis = %+v", d)
	}
	if reads.Load() != 2 {
		t.Fatalf("source reads = %d, want 2", reads.Load())
	}
	if strings.Contains(body, "private config path") || strings.Contains(body, "SECRET_VALUE") {
		t.Fatalf("loader error leaked in response: %s", body)
	}
}

func TestDiagnoseDiskRedactsConfiguredTargetCredentialsAndQuery(t *testing.T) {
	f := newDiagnoseFixture()
	source := diagnoseFixtureConfig()
	source.Servers[0].Locations[2].ProxyPass =
		"http://operator:SECRET_VALUE@origin.example/private/path?token=TOKEN_VALUE#fragment"
	deps := f.deps()
	deps.LoadConfig = func() (*config.Config, error) { return source, nil }
	s := newDiskDiagnoseServer(deps)

	status, d, body := diagnoseRequest(t, s, diskBody, context.Background())
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	if d.Code != adminapi.DiagnosisObservationUnavailable || d.Disk == nil ||
		d.Disk.SourceSelection == nil || !strings.Contains(d.Disk.SourceSelection.Target, "REDACTED") {
		t.Fatalf("secret-bearing target did not become inconclusive and redacted: %+v", d)
	}
	for _, secret := range []string{"SECRET_VALUE", "TOKEN_VALUE", "/private/path", "fragment"} {
		if strings.Contains(body, secret) {
			t.Errorf("diagnosis disclosed %q: %s", secret, body)
		}
	}
}

func TestDiagnoseDiskRechecksServingTargetBeforeComparing(t *testing.T) {
	f := newDiagnoseFixture()
	deps := f.deps()
	var reads atomic.Int32
	deps.LoadConfig = func() (*config.Config, error) {
		if reads.Add(1) == 2 {
			f.gen.Add(1)
		}
		return diskSourceConfig(), nil
	}
	s := newDiskDiagnoseServer(deps)

	status, d, body := diagnoseRequest(t, s, diskBody, context.Background())
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	if d.Code != adminapi.DiagnosisStaleGeneration || d.Disk != nil || d.Freshness.State != "stale" {
		t.Fatalf("changed target diagnosis = %+v", d)
	}
}

func TestDiagnoseDiskReadBoundsReadFailuresAndContextExpiry(t *testing.T) {
	source := diskSourceConfig()
	for _, tc := range []struct {
		name        string
		failAt      int32
		err         error
		wantErr     bool
		wantReads   int
		firstResult error
		secondError bool
		secondNil   bool
	}{
		{name: "canceled during first read", failAt: 2, err: context.Canceled, wantErr: true, wantReads: 2},
		{name: "canceled before simulation", failAt: 3, err: context.Canceled, wantErr: true, wantReads: 2},
		{name: "canceled during second read", failAt: 4, err: context.Canceled, wantErr: true, wantReads: 3},
		{name: "deadline during first read", failAt: 2, err: context.DeadlineExceeded, wantReads: 2},
		{name: "deadline before simulation", failAt: 3, err: context.DeadlineExceeded, wantReads: 2},
		{name: "deadline during second read", failAt: 4, err: context.DeadlineExceeded, wantReads: 3},
		{name: "first read error", firstResult: errors.New("unavailable"), wantReads: 2},
		{name: "first read nil config", wantReads: 2},
		{name: "second read error", secondError: true, wantReads: 3},
		{name: "second read nil config", secondNil: true, wantReads: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnoseFixture()
			var sourceReads atomic.Int32
			deps := f.deps()
			deps.LoadConfig = func() (*config.Config, error) {
				n := sourceReads.Add(1)
				switch {
				case n == 1 && tc.firstResult != nil:
					return nil, tc.firstResult
				case n == 1 && tc.name == "first read nil config":
					return nil, nil
				case n == 2 && tc.secondError:
					return nil, errors.New("unavailable")
				case n == 2 && tc.name == "second read nil config":
					return nil, nil
				default:
					return source, nil
				}
			}
			s := newDiskDiagnoseServer(deps)
			ctx := context.Context(&diagnosisErrorContext{Context: context.Background(), failAt: tc.failAt, err: tc.err})
			if tc.failAt == 0 {
				ctx = context.Background()
			}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", nil)
			var completed atomic.Int32
			d, reads, err := s.diagnoseDiskRead(ctx, req, adminapi.DiagnosisScope{
				Question: adminapi.DiagnosisQuestionDisk, Method: "GET", Scheme: "http",
				Host: "127.0.0.1:18081", Path: "/api/",
			}, adminapi.DiagnoseRequest{}, &completed)
			if err != nil && (!tc.wantErr || !errors.Is(err, context.Canceled)) {
				t.Fatalf("diagnoseDiskRead error = %v", err)
			}
			if err == nil && tc.wantErr {
				t.Fatal("diagnoseDiskRead did not return context cancellation")
			}
			if reads != tc.wantReads || sourceReads.Load() > 2 {
				t.Fatalf("reads = %d, loader calls = %d; want %d", reads, sourceReads.Load(), tc.wantReads)
			}
			if errors.Is(tc.err, context.DeadlineExceeded) && d.Code != adminapi.DiagnosisLimitReached {
				t.Fatalf("deadline finding = %+v", d)
			}
			if (tc.firstResult != nil || tc.name == "first read nil config" || tc.secondNil) &&
				d.Code != adminapi.DiagnosisObservationUnavailable {
				t.Fatalf("unavailable finding = %+v", d)
			}
		})
	}
}

type diagnosisErrorContext struct {
	context.Context
	calls  atomic.Int32
	failAt int32
	err    error
}

func (c *diagnosisErrorContext) Err() error {
	if c.failAt > 0 && c.calls.Add(1) >= c.failAt {
		return c.err
	}
	return nil
}

func TestDiagnoseDiskReadRejectsUnavailableAuthorityAndTarget(t *testing.T) {
	for _, tc := range []struct {
		name        string
		permissions []rbac.Permission
		target      *adminapi.DiagnosisTarget
		noLoader    bool
		wantError   bool
		wantCode    string
	}{
		{name: "authority changed", permissions: []rbac.Permission{rbac.StatusRead}, wantError: true},
		{name: "target mismatch", target: &adminapi.DiagnosisTarget{ServingVersion: "ev1:older"}, wantCode: adminapi.DiagnosisTargetMismatch},
		{name: "loader unavailable", noLoader: true, wantCode: adminapi.DiagnosisObservationUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiagnoseFixture()
			deps := f.deps()
			if tc.noLoader {
				deps.LoadConfig = nil
			} else {
				deps.LoadConfig = func() (*config.Config, error) { return diskSourceConfig(), nil }
			}
			s := newDiskDiagnoseServer(deps)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", nil)
			if tc.permissions != nil {
				req = req.WithContext(rbac.WithIdentity(req.Context(), rbac.Identity{
					Principal: "disk-test", Permissions: tc.permissions,
				}))
			}
			var completed atomic.Int32
			d, reads, err := s.diagnoseDiskRead(context.Background(), req, adminapi.DiagnosisScope{
				Question: adminapi.DiagnosisQuestionDisk,
			}, adminapi.DiagnoseRequest{Target: tc.target}, &completed)
			if (err != nil) != tc.wantError {
				t.Fatalf("error = %v, wantError = %v", err, tc.wantError)
			}
			if tc.wantCode != "" && d.Code != tc.wantCode {
				t.Fatalf("code = %q, want %q (%+v)", d.Code, tc.wantCode, d)
			}
			if tc.name == "target mismatch" && reads != 1 {
				t.Fatalf("target mismatch loader calls = %d, want 1", reads)
			}
		})
	}
}

func TestDiagnoseDiskReadDetectsAuthorityChange(t *testing.T) {
	f := newDiagnoseFixture()
	var authorityReads atomic.Int32
	deps := f.deps()
	deps.LoadConfig = func() (*config.Config, error) { return diskSourceConfig(), nil }
	deps.Authority = func() ConfigAuthorityStatus {
		if authorityReads.Add(1) == 1 {
			return ConfigAuthorityStatus{Mode: "managed", Source: "explicit"}
		}
		return ConfigAuthorityStatus{Mode: "file_owned", Source: "config_source"}
	}
	s := newDiskDiagnoseServer(deps)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", nil)
	d, reads, err := s.diagnoseDiskRead(context.Background(), req, adminapi.DiagnosisScope{
		Question: adminapi.DiagnosisQuestionDisk,
	}, adminapi.DiagnoseRequest{}, &atomic.Int32{})
	if err != nil || reads != 3 || d.Code != adminapi.DiagnosisStaleGeneration ||
		d.Disk != nil {
		t.Fatalf("changed authority diagnosis = %+v, reads=%d, err=%v", d, reads, err)
	}
}

func TestDiagnoseDiskSourceSimulationPreservesServingRouterCache(t *testing.T) {
	f := newDiagnoseFixture()
	deps := f.deps()
	deps.LoadConfig = func() (*config.Config, error) { return diskSourceConfig(), nil }
	s := newDiskDiagnoseServer(deps)
	scope := adminapi.DiagnosisScope{
		Question: adminapi.DiagnosisQuestionDisk, Method: "GET", Scheme: "http",
		Host: "127.0.0.1:18081", Path: "/api/",
	}
	live := s.liveSnapshot()
	if sim, _ := s.simulateServing(live, scope); !sim.Determinate {
		t.Fatalf("warm serving simulation = %+v", sim)
	}
	s.diagnoseRouters.mu.Lock()
	cachedRouter, cachedConfig := s.diagnoseRouters.rt, s.diagnoseRouters.cfg
	s.diagnoseRouters.mu.Unlock()
	if cachedRouter == nil || cachedConfig != f.cfg {
		t.Fatal("serving router was not cached before the source comparison")
	}
	if d, _, err := s.diagnoseDiskRead(context.Background(),
		httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", nil), scope,
		adminapi.DiagnoseRequest{}, &atomic.Int32{}); err != nil ||
		d.Code != adminapi.DiagnosisFileActiveDivergence {
		t.Fatalf("disk comparison = %+v, %v", d, err)
	}
	s.diagnoseRouters.mu.Lock()
	defer s.diagnoseRouters.mu.Unlock()
	if s.diagnoseRouters.rt != cachedRouter || s.diagnoseRouters.cfg != cachedConfig {
		t.Fatal("source comparison evicted the shared serving-router cache entry")
	}
}

func TestDiagnoseDiskStoppedContextsAndTargetRedaction(t *testing.T) {
	f := newDiagnoseFixture()
	deps := f.deps()
	deps.LoadConfig = func() (*config.Config, error) { return diskSourceConfig(), nil }
	s := newDiskDiagnoseServer(deps)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", nil)
	scope := adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionDisk}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := s.diagnoseDisk(canceled, req, scope, adminapi.DiagnoseRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled diagnosis error = %v", err)
	}
	if _, _, err := s.diagnoseDiskRead(canceled, req, scope, adminapi.DiagnoseRequest{}, &atomic.Int32{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled source read error = %v", err)
	}
	expired, expire := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer expire()
	if d, _, err := s.diagnoseDisk(expired, req, scope, adminapi.DiagnoseRequest{}); err != nil ||
		d.Code != adminapi.DiagnosisLimitReached {
		t.Fatalf("expired diagnosis = %+v, %v", d, err)
	}
	if d, _, err := s.diagnoseDiskRead(expired, req, scope, adminapi.DiagnoseRequest{}, &atomic.Int32{}); err != nil ||
		d.Code != adminapi.DiagnosisLimitReached {
		t.Fatalf("expired source read = %+v, %v", d, err)
	}

	for _, tc := range []struct{ input, want string }{
		{"https://origin.example/private/path?token=x", "https://origin.example/REDACTED"},
		{"//origin.example/private/path", "//origin.example/REDACTED"},
		{"/private/path", "/REDACTED"},
		{"safe-target", "safe-target"},
		{"https://origin.example", "https://origin.example"},
	} {
		if got := redactDiskTargetPath(tc.input); got != tc.want {
			t.Errorf("redactDiskTargetPath(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
	if canonicalRawConfig(nil) != "" {
		t.Fatal("nil raw configuration must have no canonical version")
	}
}

func TestDiagnoseDiskNormalizeAndSimulateUnmatchedListener(t *testing.T) {
	if _, message := normalizeDiagnoseScope(adminapi.DiagnoseRequest{
		Question: adminapi.DiagnosisQuestionDisk, RequestID: "not-allowed",
	}); message == "" {
		t.Fatal("disk diagnosis accepted a request ID")
	}
	f := newDiagnoseFixture()
	s := newDiskDiagnoseServer(f.deps())
	simulation, listeners := s.simulateServing(s.liveSnapshot(), adminapi.DiagnosisScope{
		Method: "GET", Scheme: "http", Listen: "127.0.0.1:19000", Host: "missing.example", Path: "/",
	})
	if len(listeners) == 0 || !simulation.Determinate ||
		!strings.Contains(simulation.Problem, "no server block on the selected listener accepts host") {
		t.Fatalf("simulation = %+v, listeners = %v", simulation, listeners)
	}
}

func TestDiagnoseDiskHandlerReportsWorkerAuthorityChange(t *testing.T) {
	f := newDiagnoseFixture()
	var reads atomic.Int32
	deps := f.deps()
	s := newDiskDiagnoseServer(deps)
	deps.LoadConfig = func() (*config.Config, error) {
		if reads.Add(1) == 2 {
			s.installAuth(config.AdminConfig{Token: "changed-token"}, nil)
		}
		return diskSourceConfig(), nil
	}
	s.deps = deps
	status, _, body := diagnoseRequest(t, s, diskBody, context.Background())
	if status == http.StatusOK || !strings.Contains(body, "Disk diagnosis could not complete") {
		t.Fatalf("worker authority change = %d: %s", status, body)
	}
}

func TestDiagnoseDiskFileOwnedDivergenceUsesOwnerBoundary(t *testing.T) {
	f := newDiagnoseFixture()
	deps := f.deps()
	deps.LoadConfig = func() (*config.Config, error) { return diskSourceConfig(), nil }
	deps.Authority = func() ConfigAuthorityStatus {
		return ConfigAuthorityStatus{Mode: "file_owned", Source: "config_source"}
	}
	s := newDiskDiagnoseServer(deps)

	status, d, body := diagnoseRequest(t, s, diskBody, context.Background())
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	if d.Code != adminapi.DiagnosisFileActiveDivergence || d.Disk == nil ||
		d.Disk.ConfigAuthority != "file_owned" {
		t.Fatalf("file-owned diagnosis = %+v", d)
	}
	if !strings.Contains(d.NextCheck.Confirm, "owner-controlled publication workflow") ||
		strings.Contains(body, "Review retained rollback revisions") {
		t.Fatalf("file-owned diagnosis crossed the owner boundary: %+v", d)
	}
}

func waitUntil(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("condition did not become true before deadline")
}
