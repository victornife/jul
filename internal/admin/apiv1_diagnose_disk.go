// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/diagnose"
	"jul/internal/rbac"
	"jul/internal/server"
)

func (s *Server) diagnoseDisk(
	ctx context.Context,
	r *http.Request,
	scope adminapi.DiagnosisScope,
	req adminapi.DiagnoseRequest,
) (adminapi.Diagnosis, int, error) {
	var completed atomic.Int32
	stopped := func() (adminapi.Diagnosis, int, error) {
		reads := int(completed.Load())
		if errors.Is(ctx.Err(), context.Canceled) {
			return adminapi.Diagnosis{}, reads, ctx.Err()
		}
		return diagnose.DiagnoseDisk(diagnose.DiskInput{
			Scope: scope, Now: time.Now(), Reference: diagnose.DiskReferenceLimitReached,
			EvidenceReads: reads,
		}), reads, nil
	}
	if ctx.Err() != nil {
		return stopped()
	}
	type result struct {
		diagnosis adminapi.Diagnosis
		reads     int
		err       error
	}
	ready := startDiagnosisWorker(s, r, func() result {
		d, reads, err := s.diagnoseDiskRead(ctx, r, scope, req, &completed)
		return result{d, reads, err}
	})
	if ready == nil {
		d, reads, err := stopped()
		d.Summary = "Another diagnosis by this principal is in progress."
		return d, reads, err
	}
	select {
	case got := <-ready:
		if ctx.Err() != nil {
			return stopped()
		}
		return got.diagnosis, got.reads, got.err
	case <-ctx.Done():
		return stopped()
	}
}

func (s *Server) diagnoseDiskRead(
	ctx context.Context,
	r *http.Request,
	scope adminapi.DiagnosisScope,
	req adminapi.DiagnoseRequest,
	completed *atomic.Int32,
) (adminapi.Diagnosis, int, error) {
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.Canceled) {
			return adminapi.Diagnosis{}, 0, err
		}
		return diagnose.DiagnoseDisk(diagnose.DiskInput{
			Scope: scope, Now: time.Now(), Reference: diagnose.DiskReferenceLimitReached,
		}), 0, nil
	}

	auth := s.requestAdminSnapshot(r)
	live := s.liveSnapshot()
	target := s.diagnosisTarget(live)
	in := diagnose.DiskInput{
		Scope: scope, Target: target, Activated: live.ActivatedAt, Now: time.Now(),
		EvidenceReads: 1,
	}
	completed.Store(1)
	if !callerHas(r, rbac.StatusRead) || !callerHas(r, rbac.DiagnoseDisk) || auth != s.currentAuth() {
		return adminapi.Diagnosis{}, 1, errors.New("diagnosis authority changed")
	}
	if diagnose.TargetMismatch(req.Target, target) {
		in.Reference = diagnose.DiskReferenceTargetMismatch
		return diagnose.DiagnoseDisk(in), 1, nil
	}
	authority := s.currentAuthority()
	in.Authority = authority.Mode
	if authority.IsFileOwned() {
		in.Source = adminapi.ProvenanceConfigurationSource
	} else {
		in.Source = adminapi.ProvenanceSavedConfiguration
	}
	if s.deps.LoadConfig == nil {
		in.Reference = diagnose.DiskReferenceUnavailable
		return diagnose.DiagnoseDisk(in), 1, nil
	}

	in.EvidenceReads++
	source, err := s.deps.LoadConfig()
	completed.Store(int32(in.EvidenceReads))
	if err := ctx.Err(); errors.Is(err, context.Canceled) {
		return adminapi.Diagnosis{}, in.EvidenceReads, err
	} else if errors.Is(err, context.DeadlineExceeded) {
		in.Reference = diagnose.DiskReferenceLimitReached
		return diagnose.DiagnoseDisk(in), in.EvidenceReads, nil
	}
	if err != nil || source == nil {
		in.Reference = diagnose.DiskReferenceUnavailable
		return diagnose.DiagnoseDisk(in), in.EvidenceReads, nil
	}
	if err := ctx.Err(); errors.Is(err, context.Canceled) {
		return adminapi.Diagnosis{}, in.EvidenceReads, err
	} else if errors.Is(err, context.DeadlineExceeded) {
		in.Reference = diagnose.DiskReferenceLimitReached
		return diagnose.DiagnoseDisk(in), in.EvidenceReads, nil
	}

	in.SourceVersion = server.CanonicalVersion(source)
	in.SourceSimulation, _ = s.simulateServing(server.LiveSnapshot{
		RawConfig: source, EffectiveConfig: source,
	}, scope)
	in.ServingSimulation, _ = s.simulateServing(live, scope)
	if live.RawConfig != nil {
		in.ServingBaseVersion = server.CanonicalVersion(live.RawConfig)
	}
	in.EvidenceReads++
	sourceAfter, sourceErr := s.deps.LoadConfig()
	completed.Store(int32(in.EvidenceReads))
	if err := ctx.Err(); errors.Is(err, context.Canceled) {
		return adminapi.Diagnosis{}, in.EvidenceReads, err
	} else if errors.Is(err, context.DeadlineExceeded) {
		in.Reference = diagnose.DiskReferenceLimitReached
	} else if sourceErr != nil || sourceAfter == nil {
		in.Reference = diagnose.DiskReferenceUnavailable
	} else if server.CanonicalVersion(sourceAfter) != in.SourceVersion {
		in.Reference = diagnose.DiskReferenceTargetChanged
	} else {
		after := s.liveSnapshot()
		afterTarget := s.diagnosisTarget(after)
		authorityAfter := s.currentAuthority()
		switch {
		case auth != s.currentAuth() || !callerHas(r, rbac.StatusRead) || !callerHas(r, rbac.DiagnoseDisk):
			return adminapi.Diagnosis{}, in.EvidenceReads, errors.New("diagnosis authority changed")
		case authorityAfter != authority:
			in.Reference = diagnose.DiskReferenceTargetChanged
		case afterTarget != target || after.ActivationID != live.ActivationID ||
			!after.ActivatedAt.Equal(live.ActivatedAt) ||
			canonicalRawConfig(after.RawConfig) != canonicalRawConfig(live.RawConfig):
			in.Reference = diagnose.DiskReferenceTargetChanged
			in.Target = afterTarget
		default:
			in.Reference = diagnose.DiskReferenceCompared
		}
	}
	in.CanRollbackPreview = callerHas(r, rbac.HistoryRollback) && callerHas(r, rbac.ConfigRaw)
	result := diagnose.DiagnoseDisk(in)
	redactDiskSelectionPaths(&result)
	return result, in.EvidenceReads, nil
}

func redactDiskSelectionPaths(result *adminapi.Diagnosis) {
	if result == nil || result.Disk == nil {
		return
	}
	for _, selection := range []*adminapi.DiagnosisSelection{
		result.Disk.SourceSelection, result.Disk.ServingSelection,
	} {
		if selection == nil || selection.Target == "" {
			continue
		}
		selection.Target = redactDiskTargetPath(selection.Target)
	}
}

func redactDiskTargetPath(target string) string {
	safe := redactTarget(target)
	prefix, rest := "", safe
	if scheme, after, ok := strings.Cut(safe, "://"); ok && !strings.ContainsAny(scheme, "/?#") {
		prefix, rest = scheme+"://", after
	} else if strings.HasPrefix(safe, "//") {
		prefix, rest = "//", safe[2:]
	} else if strings.HasPrefix(safe, "/") {
		return "/REDACTED"
	}
	if prefix == "" {
		return safe
	}
	end := authorityEnd(rest)
	if strings.HasPrefix(rest[end:], "/") {
		return prefix + rest[:end] + "/REDACTED"
	}
	return safe
}

func canonicalRawConfig(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return server.CanonicalVersion(cfg)
}
