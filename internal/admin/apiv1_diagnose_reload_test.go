// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/plugins"
	"jul/internal/server"
)

func TestDiagnoseReloadUsesExactReceiptAndEffectiveServingVersion(t *testing.T) {
	const applyID = "rl_abcdef123456_4"
	registry := NewManagedApplyRegistry(0, 0)
	if err := registry.Complete(ManagedApplyRecord{
		ID: applyID, Operation: ApplyOperationConfigApply,
		Result: ConfigApplyResult{
			ApplyID: applyID, OK: true, Mode: "hot", Persisted: true,
			// This is the canonical disk-domain version and must not be joined
			// to the effective serving_version used by Diagnose.
			FinalDiskVersion:    "base:disk-version",
			FinalServingVersion: "base:serving-version",
			ServingVersion:      "ev1:current",
			Reload: &server.ReloadResult{
				Outcome: server.ReloadAppliedLive, Published: true, Persisted: true,
				ServingVersion: "ev1:current",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	const otherApplyID = "rl_abcdef123456_5"
	if err := registry.Complete(ManagedApplyRecord{
		ID: otherApplyID, Operation: ApplyOperationConfigApply,
		Result: ConfigApplyResult{
			ApplyID: otherApplyID, OK: false, Mode: "hot",
			Reload: &server.ReloadResult{
				Outcome: server.ReloadNotApplied, ServingVersion: "ev1:current",
				PluginFailure: &plugins.ModuleFailureEvidence{Plugin: "candidate", Outcome: plugins.ModuleLoadFailed},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	snapshot := server.LiveSnapshot{
		EffectiveConfig: &config.Config{}, EffectiveVersion: "ev1:current",
		Generation: 7, ActivatedAt: time.Now().UTC(),
	}
	s := &Server{deps: Deps{
		ManagedApplies: registry,
		BootID:         func() string { return "abcdef123456" },
		LastManagedApply: func() *ManagedApplyOutcome {
			return &ManagedApplyOutcome{ID: otherApplyID, Outcome: string(server.ReloadNotApplied)}
		},
		LiveSnapshot: func() server.LiveSnapshot { return snapshot },
	}}
	s.authState.Store(deriveAuthSnapshot(config.AdminConfig{}, nil, "test"))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", nil)
	scope := adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionReload, ApplyID: applyID}
	d, reads, err := s.diagnoseReload(context.Background(), req, scope, adminapi.DiagnoseRequest{ApplyID: applyID})
	if err != nil {
		t.Fatal(err)
	}
	if d.Code != adminapi.DiagnosisReloadOutcomeObserved || d.Conclusion != adminapi.ConclusionObserved {
		t.Fatalf("finding = %s/%s: %s", d.Code, d.Conclusion, d.Summary)
	}
	if d.Reload == nil || d.Reload.ServingVersion != "ev1:current" || d.Reload.ServingRelation != "fingerprint_matches" {
		t.Fatalf("reload receipt = %+v", d.Reload)
	}
	if d.Reload.PersistedVersion != "base:disk-version" {
		t.Fatalf("persisted version = %q", d.Reload.PersistedVersion)
	}
	if d.Provenance.RecordsRead != 1 || reads != 2 || d.Provenance.Provider != "not_used" {
		t.Fatalf("provenance = %+v, returned reads = %d", d.Provenance, reads)
	}
	if len(d.Evidence) != 2 || d.Evidence[0].Source != "managed_apply.ledger" || d.Evidence[1].Source != "runtime.status" {
		t.Fatalf("evidence sources = %+v", d.Evidence)
	}
	if d.Reload.PluginFailure != nil {
		t.Fatalf("the other receipt's plugin failure leaked into the successful receipt: %+v", d.Reload.PluginFailure)
	}
	scope.ApplyID = otherApplyID
	d, _, err = s.diagnoseReload(context.Background(), req, scope, adminapi.DiagnoseRequest{ApplyID: otherApplyID})
	if err != nil || d.Reload == nil || d.Reload.PluginFailure == nil ||
		d.Reload.PluginFailure.Plugin != "candidate" || d.Reload.PluginFailure.Outcome != plugins.ModuleLoadFailed {
		t.Fatalf("exact failed receipt = %+v; error = %v", d.Reload, err)
	}
}

func TestDiagnoseReloadBindsCurrentEvidenceToExactReceipt(t *testing.T) {
	const applyID = "rl_abcdef123456_4"
	activated := time.Now().UTC()
	for _, tc := range []struct {
		name     string
		result   ConfigApplyResult
		pending  *PendingRestartStatus
		code     string
		relation string
	}{
		{
			name: "published activation matches",
			result: ConfigApplyResult{ApplyID: applyID, Mode: "hot", Persisted: true,
				Reload: &server.ReloadResult{Outcome: server.ReloadAppliedLive, Published: true, Persisted: true,
					ServingVersion: "ev1:current", PublicationActivation: 7}},
			code: adminapi.DiagnosisReloadOutcomeObserved, relation: "current",
		},
		{
			name: "returned to same fingerprint after later activation",
			result: ConfigApplyResult{ApplyID: applyID, Mode: "hot", Persisted: true,
				Reload: &server.ReloadResult{Outcome: server.ReloadAppliedLive, Published: true, Persisted: true,
					ServingVersion: "ev1:current", PublicationActivation: 5}},
			code: adminapi.DiagnosisReloadHistorical, relation: "historical",
		},
		{
			name: "newer stage has a different candidate",
			result: ConfigApplyResult{ApplyID: applyID, OK: true, Mode: "stage_restart", Persisted: true,
				PendingRestart: &PendingRestartStatus{State: "managed_staged", StagedVersion: "ev1:old"}},
			pending: &PendingRestartStatus{State: "managed_staged", StagedVersion: "ev1:new", VersionComparison: "same_context"},
			code:    adminapi.DiagnosisReloadHistorical, relation: "historical",
		},
		{
			name: "staged candidate matches",
			result: ConfigApplyResult{ApplyID: applyID, OK: true, Mode: "stage_restart", Persisted: true,
				PendingRestart: &PendingRestartStatus{State: "managed_staged", StagedVersion: "ev1:new"}},
			pending: &PendingRestartStatus{State: "managed_staged", StagedVersion: "ev1:new", VersionComparison: "same_context"},
			code:    adminapi.DiagnosisReloadRestartStaged, relation: "restart_required",
		},
		{
			name: "pending stage identity unavailable",
			result: ConfigApplyResult{ApplyID: applyID, OK: true, Mode: "stage_restart", Persisted: true,
				PendingRestart: &PendingRestartStatus{State: "managed_staged"}},
			pending: &PendingRestartStatus{State: "managed_staged", StagedVersion: "ev1:new", VersionComparison: "same_context"},
			code:    adminapi.DiagnosisObservationUnavailable, relation: "unknown",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registry := NewManagedApplyRegistry(0, 0)
			if err := registry.Complete(ManagedApplyRecord{ID: applyID, Operation: ApplyOperationConfigApply, Result: tc.result}); err != nil {
				t.Fatal(err)
			}
			s := &Server{deps: Deps{
				ManagedApplies: registry,
				BootID:         func() string { return "abcdef123456" },
				LiveSnapshot: func() server.LiveSnapshot {
					return server.LiveSnapshot{EffectiveConfig: &config.Config{}, EffectiveVersion: "ev1:current",
						Generation: 7, ActivationID: 7, ActivatedAt: activated}
				},
				PendingRestart: func() *PendingRestartStatus { return tc.pending },
			}}
			s.authState.Store(deriveAuthSnapshot(config.AdminConfig{}, nil, "test"))
			req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", nil)
			scope := adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionReload, ApplyID: applyID}
			d, _, err := s.diagnoseReload(context.Background(), req, scope, adminapi.DiagnoseRequest{ApplyID: applyID})
			if err != nil || d.Code != tc.code || d.Reload == nil || d.Reload.ServingRelation != tc.relation {
				t.Fatalf("diagnosis = %+v, error %v", d, err)
			}
		})
	}
}

func TestDiagnoseReloadRejectsMalformedAndDifferentBootBeforeLedgerLookup(t *testing.T) {
	s := &Server{deps: Deps{BootID: func() string { return "abcdef123456" }}}
	s.authState.Store(deriveAuthSnapshot(config.AdminConfig{}, nil, "test"))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", nil)
	for _, tc := range []struct {
		id   string
		code string
	}{
		{id: "invalid", code: adminapi.DiagnosisMalformed},
		{id: "rl_000000000000_1", code: adminapi.DiagnosisStaleGeneration},
	} {
		t.Run(tc.id, func(t *testing.T) {
			scope := adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionReload, ApplyID: tc.id}
			d, reads, err := s.diagnoseReload(context.Background(), req, scope, adminapi.DiagnoseRequest{ApplyID: tc.id})
			if err != nil {
				t.Fatal(err)
			}
			if d.Code != tc.code || reads != 1 || d.Provenance.RecordsRead != 0 {
				t.Fatalf("diagnosis = %+v, reads = %d", d, reads)
			}
		})
	}
}

func TestDiagnoseReloadAdmissionAndMissingReceipt(t *testing.T) {
	const applyID = "rl_abcdef123456_4"
	snapshot := server.LiveSnapshot{EffectiveConfig: &config.Config{}, EffectiveVersion: "ev1:current"}
	s := &Server{deps: Deps{
		ManagedApplies: NewManagedApplyRegistry(0, 0),
		BootID:         func() string { return "abcdef123456" },
		LiveSnapshot:   func() server.LiveSnapshot { return snapshot },
	}}
	auth := deriveAuthSnapshot(config.AdminConfig{}, nil, "test")
	s.authState.Store(auth)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", nil)
	scope := adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionReload, ApplyID: applyID}
	t.Run("target mismatch prevents lookup", func(t *testing.T) {
		d, reads, err := s.diagnoseReload(context.Background(), req, scope, adminapi.DiagnoseRequest{
			Target: &adminapi.DiagnosisTarget{ServingVersion: "ev1:other"},
		})
		if err != nil || d.Code != adminapi.DiagnosisTargetMismatch || reads != 1 || d.Reload != nil {
			t.Fatalf("diagnosis = %+v, reads %d, error %v", d, reads, err)
		}
	})
	t.Run("missing exact receipt", func(t *testing.T) {
		d, reads, err := s.diagnoseReload(context.Background(), req, scope, adminapi.DiagnoseRequest{})
		if err != nil || d.Code != adminapi.DiagnosisObservationUnavailable || reads != 2 || d.Provenance.RecordsRead != 0 {
			t.Fatalf("diagnosis = %+v, reads %d, error %v", d, reads, err)
		}
	})
	t.Run("stale authorization prevents lookup", func(t *testing.T) {
		old := deriveAuthSnapshot(config.AdminConfig{}, nil, "old")
		stale := req.WithContext(context.WithValue(req.Context(), adminRuntimeContextKey{}, old))
		d, reads, err := s.diagnoseReload(context.Background(), stale, scope, adminapi.DiagnoseRequest{})
		if err != nil || d.Code != adminapi.DiagnosisPermissionDenied || reads != 1 || d.Reload != nil {
			t.Fatalf("diagnosis = %+v, reads %d, error %v", d, reads, err)
		}
	})
	t.Run("caller cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, reads, err := s.diagnoseReload(ctx, req, scope, adminapi.DiagnoseRequest{})
		if err != context.Canceled || reads != 0 {
			t.Fatalf("error %v, reads %d", err, reads)
		}
	})
}

func TestDiagnoseReloadReportsFileOwnedLimitWithoutInventingReceipt(t *testing.T) {
	const applyID = "rl_abcdef123456_9"
	activated := time.Now().UTC()
	newSnapshot := func() server.LiveSnapshot {
		return server.LiveSnapshot{
			EffectiveConfig: &config.Config{}, EffectiveVersion: "ev1:current",
			Generation: 7, ActivatedAt: activated,
		}
	}
	s := &Server{deps: Deps{
		BootID:       func() string { return "abcdef123456" },
		LiveSnapshot: func() server.LiveSnapshot { return newSnapshot() },
		Authority: func() ConfigAuthorityStatus {
			return ConfigAuthorityStatus{Mode: "file_owned", Source: "explicit", ConfigState: "file_owned_clean"}
		},
	}}
	s.authState.Store(deriveAuthSnapshot(config.AdminConfig{}, nil, "test"))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", nil)
	scope := adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionReload, ApplyID: applyID}
	d, _, err := s.diagnoseReload(context.Background(), req, scope, adminapi.DiagnoseRequest{ApplyID: applyID})
	if err != nil {
		t.Fatal(err)
	}
	if d.Code != adminapi.DiagnosisObservationUnavailable || d.Reload == nil || d.Reload.ReceiptAvailable ||
		d.Reload.CurrentAuthority != "file_owned" || d.Target.ServingVersion != "ev1:current" {
		t.Fatalf("finding did not preserve the file-owned evidence limit: %+v", d)
	}
	if strings.Contains(d.Summary, "applied") || d.NextCheck.Jul == nil || len(d.NextCheck.Jul) != 1 ||
		d.NextCheck.Jul[0].API != "GET /api/v1/status" {
		t.Fatalf("file-owned finding claimed an outcome or gave an unrelated next check: %+v", d)
	}
}

func TestDiagnoseReloadRevalidatesTargetAndAuthorizationBeforeReturningReceipt(t *testing.T) {
	const applyID = "rl_abcdef123456_8"
	newSnapshot := func() server.LiveSnapshot {
		return server.LiveSnapshot{
			EffectiveConfig: &config.Config{}, EffectiveVersion: "ev1:current",
			Generation: 7, ActivatedAt: time.Now().UTC(),
		}
	}
	newRegistry := func(t *testing.T) *ManagedApplyRegistry {
		t.Helper()
		registry := NewManagedApplyRegistry(0, 0)
		if err := registry.Complete(ManagedApplyRecord{
			ID: applyID, Operation: ApplyOperationConfigApply,
			Result: ConfigApplyResult{
				ApplyID: applyID, OK: true, Mode: "hot", Persisted: true, ServingVersion: "ev1:current",
				Reload: &server.ReloadResult{Outcome: server.ReloadAppliedLive, Published: true, Persisted: true, ServingVersion: "ev1:current"},
			},
		}); err != nil {
			t.Fatal(err)
		}
		return registry
	}
	newServer := func(registry *ManagedApplyRegistry, snapshot *server.LiveSnapshot, pending func()) *Server {
		s := &Server{deps: Deps{
			ManagedApplies: registry,
			BootID:         func() string { return "abcdef123456" },
			LiveSnapshot:   func() server.LiveSnapshot { return *snapshot },
			PendingRestart: func() *PendingRestartStatus {
				if pending != nil {
					pending()
				}
				return nil
			},
		}}
		s.authState.Store(deriveAuthSnapshot(config.AdminConfig{}, nil, "test"))
		return s
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", nil)
	scope := adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionReload, ApplyID: applyID}
	request := adminapi.DiagnoseRequest{ApplyID: applyID}

	t.Run("serving target changes during pending status read", func(t *testing.T) {
		snapshot := newSnapshot()
		changed := false
		s := newServer(newRegistry(t), &snapshot, func() {
			if !changed {
				snapshot.EffectiveVersion = "ev1:next"
				snapshot.Generation++
				changed = true
			}
		})
		d, _, err := s.diagnoseReload(context.Background(), req, scope, request)
		if err != nil {
			t.Fatal(err)
		}
		if d.Code != adminapi.DiagnosisStaleGeneration || d.Reload != nil ||
			d.Target.ServingVersion != "ev1:next" {
			t.Fatalf("changed-target receipt was returned or misclassified: %+v", d)
		}
	})

	t.Run("same fingerprint publication occurs during pending status read", func(t *testing.T) {
		snapshot := newSnapshot()
		snapshot.ActivationID = 7
		s := newServer(newRegistry(t), &snapshot, func() {
			snapshot.ActivationID++
		})
		d, _, err := s.diagnoseReload(context.Background(), req, scope, request)
		if err != nil {
			t.Fatal(err)
		}
		if d.Code != adminapi.DiagnosisStaleGeneration || d.Reload != nil {
			t.Fatalf("receipt escaped a same-fingerprint publication: %+v", d)
		}
	})

	t.Run("status read permission changes during lookup", func(t *testing.T) {
		snapshot := newSnapshot()
		var s *Server
		s = newServer(newRegistry(t), &snapshot, func() {
			s.authState.Store(deriveAuthSnapshot(config.AdminConfig{Enabled: true}, nil, "revoked"))
		})

		d, _, err := s.diagnoseReload(context.Background(), req, scope, request)
		if err != nil {
			t.Fatal(err)
		}
		if d.Code != adminapi.DiagnosisPermissionDenied || d.Reload != nil ||
			d.Target.ServingVersion != "" {
			t.Fatalf("revoked receipt was returned or target disclosed: %+v", d)
		}
	})

	t.Run("authority changes during lookup", func(t *testing.T) {
		snapshot := newSnapshot()
		authority := "managed"
		s := newServer(newRegistry(t), &snapshot, func() { authority = "file_owned" })
		s.deps.Authority = func() ConfigAuthorityStatus {
			return ConfigAuthorityStatus{Mode: authority}
		}
		d, _, err := s.diagnoseReload(context.Background(), req, scope, request)
		if err != nil || d.Code != adminapi.DiagnosisStaleGeneration || d.Reload != nil {
			t.Fatalf("changed authority disclosed a receipt: %+v, %v", d, err)
		}
	})
}

func TestNormalizeDiagnoseReloadAcceptsOnlyApplyIDAndTarget(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		scope, message := normalizeDiagnoseScope(adminapi.DiagnoseRequest{
			Question: adminapi.DiagnosisQuestionReload, ApplyID: "rl_abcdef123456_4",
			Target: &adminapi.DiagnosisTarget{ServingVersion: "ev1:expected"},
		})
		if message != "" || scope.ApplyID != "rl_abcdef123456_4" {
			t.Fatalf("scope = %+v, message = %q", scope, message)
		}
	})
	t.Run("reject route fields", func(t *testing.T) {
		_, message := normalizeDiagnoseScope(adminapi.DiagnoseRequest{
			Question: adminapi.DiagnosisQuestionReload, ApplyID: "rl_abcdef123456_4", Host: "example.test",
		})
		if message == "" {
			t.Fatal("reload request accepted unrelated route fields")
		}
	})
	t.Run("reject missing or oversized ID", func(t *testing.T) {
		for _, id := range []string{"", strings.Repeat("x", 65)} {
			_, message := normalizeDiagnoseScope(adminapi.DiagnoseRequest{Question: adminapi.DiagnosisQuestionReload, ApplyID: id})
			if message == "" {
				t.Fatalf("accepted apply ID %q", id)
			}
		}
	})
	t.Run("reject apply ID for a different question", func(t *testing.T) {
		_, message := normalizeDiagnoseScope(adminapi.DiagnoseRequest{
			Question: adminapi.DiagnosisQuestionRoute, ApplyID: "rl_abcdef123456_4",
		})
		if message == "" {
			t.Fatal("route diagnosis accepted an apply ID")
		}
	})
}

func TestDiagnoseReloadDeadlineProducesBoundedUnknownFinding(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", nil)
	scope := adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionReload, ApplyID: "rl_abcdef123456_4"}
	s := &Server{}
	d, reads, err := s.diagnoseReload(ctx, req, scope, adminapi.DiagnoseRequest{ApplyID: scope.ApplyID})
	if err != nil {
		t.Fatal(err)
	}
	if d.Code != adminapi.DiagnosisLimitReached || d.Conclusion != adminapi.ConclusionUnknown ||
		reads != 0 || d.Reload != nil {
		t.Fatalf("expired diagnosis returned an unsupported finding: %+v, reads %d", d, reads)
	}
}

type reloadTestDeadline struct {
	context.Context
	done chan struct{}
}

func (c *reloadTestDeadline) Done() <-chan struct{} { return c.done }

func (c *reloadTestDeadline) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func TestDiagnoseReloadDeadlineBoundsStalledPendingRead(t *testing.T) {
	const applyID = "rl_abcdef123456_4"
	registry := NewManagedApplyRegistry(0, 0)
	if err := registry.Complete(ManagedApplyRecord{
		ID: applyID, Operation: ApplyOperationConfigApply,
		Result: ConfigApplyResult{ApplyID: applyID, OK: true, Mode: "stage_restart"},
	}); err != nil {
		t.Fatal(err)
	}
	started, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	s := &Server{deps: Deps{
		ManagedApplies: registry,
		BootID:         func() string { return "abcdef123456" },
		PendingRestart: func() *PendingRestartStatus {
			close(started)
			<-release
			close(finished)
			return nil
		},
	}}
	s.authState.Store(deriveAuthSnapshot(config.AdminConfig{}, nil, "test"))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", nil)
	scope := adminapi.DiagnosisScope{Question: adminapi.DiagnosisQuestionReload, ApplyID: applyID}
	ctx := &reloadTestDeadline{Context: context.Background(), done: make(chan struct{})}
	type result struct {
		d     adminapi.Diagnosis
		reads int
		err   error
	}
	done := make(chan result, 1)
	go func() {
		d, reads, err := s.diagnoseReload(ctx, req, scope, adminapi.DiagnoseRequest{ApplyID: applyID})
		done <- result{d, reads, err}
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("pending read did not start")
	}
	close(ctx.done)
	select {
	case got := <-done:
		if got.err != nil || got.d.Code != adminapi.DiagnosisLimitReached || got.d.Reload != nil ||
			got.reads != 2 || got.d.Provenance.EvidenceReads != 2 {
			t.Fatalf("timed-out diagnosis = %+v, %v", got.d, got.err)
		}
	case <-time.After(time.Second):
		t.Fatal("diagnosis remained blocked after its deadline")
	}
	d, _, err := s.diagnoseReload(context.Background(), req, scope, adminapi.DiagnoseRequest{ApplyID: applyID})
	if err != nil || d.Code != adminapi.DiagnosisLimitReached || d.Reload != nil {
		t.Fatalf("stalled worker did not retain its principal slot: %+v, %v", d, err)
	}
	unblock()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("pending read did not finish")
	}
}
