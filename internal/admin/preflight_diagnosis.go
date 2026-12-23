// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"sync"
	"time"

	"jul/internal/adminapi"
	"jul/internal/plugins"
	"jul/internal/rbac"
)

const (
	preflightReferencePrefix = "preflight_"
	preflightReferenceTTL    = 15 * time.Minute
)

type preflightDiagnosisEntry struct {
	id, principal, authGeneration string
	at                            time.Time
	failure                       plugins.ModuleFailureEvidence
}

type preflightDiagnosisStore struct {
	mu      sync.Mutex
	entries [128]preflightDiagnosisEntry
	next    int
}

func (s *Server) retainPreflightDiagnosis(r *http.Request, failure *plugins.ModuleFailureEvidence) string {
	auth := s.requestAdminSnapshot(r)
	if failure == nil || auth != s.currentAuth() || !callerHas(r, rbac.StatusRead) || !callerHas(r, rbac.ConfigApply) {
		return ""
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		s.log.Error("could not create preflight diagnosis reference", "err", err)
		return ""
	}
	id := preflightReferencePrefix + hex.EncodeToString(random[:])
	store := &s.preflightDiagnoses
	store.mu.Lock()
	store.entries[store.next] = preflightDiagnosisEntry{id, s.callerPrincipal(r), auth.gen, time.Now(), *failure}
	store.next = (store.next + 1) % len(store.entries)
	store.mu.Unlock()
	return id
}

func (s *Server) readPreflightDiagnosis(r *http.Request, id string, now time.Time) *adminapi.DiagnosisReload {
	if !callerHas(r, rbac.ConfigApply) {
		return nil
	}
	store := &s.preflightDiagnoses
	auth, principal := s.requestAdminSnapshot(r), s.callerPrincipal(r)
	store.mu.Lock()
	defer store.mu.Unlock()
	for _, entry := range store.entries {
		if entry.id != id || entry.principal != principal || entry.authGeneration != auth.gen ||
			now.Sub(entry.at) >= preflightReferenceTTL {
			continue
		}
		p := entry.failure
		return &adminapi.DiagnosisReload{
			ApplyID: id, ReceiptAvailable: true, State: "terminal", Terminal: true,
			Operation: "config.apply", Mode: "hot", Outcome: adminapi.OutcomeNotApplied,
			CompletedAt: adminapi.Timestamp(entry.at), FailedPhase: "preflight",
			ServingRelation: "not_published",
			PluginFailure: &adminapi.DiagnosisPluginFailure{
				Plugin: p.Plugin, ABI: p.ABI, Digest: p.Digest, Outcome: p.Outcome,
			},
		}
	}
	return nil
}
