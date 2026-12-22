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
