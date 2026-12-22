// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"net/http"
	"strconv"
	"strings"

	"jul/internal/adminapi"
	"jul/internal/config"
)

// handleV1ConfigExport serves GET /api/v1/config/export: the whole
// configuration source as a redacted structured projection at one revision.
// It is not the serving generation; Provenance says which source it read.
//
// The four collections are captured from a single read, so reading them
// together cannot straddle a reload and produce a document that never existed.
func (s *Server) handleV1ConfigExport(w http.ResponseWriter, r *http.Request) {
	if !requireExternalMethod(w, r, http.MethodGet) {
		return
	}
	state, apiErr := s.v1ConfigState()
	if apiErr != nil {
		writeAPIError(w, r, apiErr)
		return
	}
	c := state.Config
	writeAPIJSON(w, http.StatusOK, adminapi.ConfigExportResponse{
		APIVersion:     adminapi.APIVersion,
		BaseVersion:    state.Version,
		Redacted:       true,
		SecretRefCount: config.CountSecretRefs(c),
		Global:         exportGlobal(c),
		Listeners:      v1Listeners(c),
		Routes:         v1Routes(c),
		Upstreams:      s.v1Upstreams(c),
		Streams:        v1Streams(c),
		Provenance:     s.sourceProvenance(state.Version),
	})
}

// exportGlobal projects the reviewed global scalars. It names each field
// explicitly rather than reflecting the block, so a field added to the schema
// later is absent until someone publishes it.
func exportGlobal(c *config.Config) adminapi.ExportGlobal {
	if c == nil {
		return adminapi.ExportGlobal{}
	}
	g := c.Global
	return adminapi.ExportGlobal{
		LogLevel:            g.LogLevel,
		LogFormat:           g.LogFormat,
		ConfigAuthority:     g.ConfigAuthority,
		ShutdownTimeoutMS:   g.ShutdownTimeout.Std().Milliseconds(),
		ReloadTimeoutMS:     g.ReloadTimeout.Std().Milliseconds(),
		CompressionEnabled:  c.Compression.IsEnabled(),
		CacheEnabled:        c.Cache.Enabled,
		RateLimitEnabled:    c.RateLimit.Enabled,
		WAFEnabled:          c.WAF.Enabled,
		TracingEnabled:      c.Observability.Tracing.Enabled,
		AccessLogConfigured: strings.TrimSpace(g.AccessLog) != "",
		ErrorLogConfigured:  strings.TrimSpace(g.ErrorLog) != "",
	}
}

// handleV1HistoryDiff serves GET /api/v1/config/history/{id}/diff: what
// rolling back to a stored revision would change.
//
// It reads the snapshot server-side and accepts no request body, which is what
// lets a rollback-only principal preview exactly what its rollback would do
// without holding config:write and without submitting candidate TOML. That is
// also why the snapshot body itself never crosses the API: the diff is the
// answer the operator needs, and the body would be a second raw-readback path
// (ADR 0019 §24).
func (s *Server) handleV1HistoryDiff(w http.ResponseWriter, r *http.Request) {
	if !prepareCacheCutoverRequest(w, r, "", "") {
		return
	}
	if !requireExternalMethod(w, r, http.MethodGet) {
		return
	}
	binding, apiErr := readHistoryDiagnosisBinding(r)
	if apiErr != nil {
		writeAPIError(w, r, apiErr)
		return
	}
	if binding != nil {
		if apiErr := s.validateHistoryDiagnosisBinding(binding); apiErr != nil {
			writeAPIError(w, r, apiErr)
			return
		}
	}
	id := r.PathValue("id")
	raw, err := s.hist.get(id)
	if err != nil {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeNotFound, "No stored configuration revision with that id.").
			WithDetails(adminapi.Details{Kind: "history_revision", ID: id}))
		return
	}
	after, err := config.Parse(raw)
	if err != nil {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeInternalError,
			"The stored revision is no longer valid configuration and cannot be compared."))
		return
	}
	state, apiErr := s.v1ConfigState()
	if apiErr != nil {
		writeAPIError(w, r, apiErr)
		return
	}
	if binding != nil && binding.baseVersion != "" && binding.baseVersion != state.Version {
		writeAPIError(w, r, staleHistoryDiagnosisBinding())
		return
	}

	var moduleDigests map[string]string
	beforeEffective, _ := s.patchRuntimeBaseline(nil, state.Config, &moduleDigests)
	var afterEffective *config.Config
	if candidate, candidateErr := config.NewCandidateContext(r.Context(), after); candidateErr == nil {
		afterEffective = candidate.Effective
	}
	diff := diffConfigsWithEffectiveCutover(state.Config, after, beforeEffective, afterEffective, config.CacheCutoverMode(r.Context()), observeCutoverModules(r.Context(), afterEffective, moduleDigests))
	if binding != nil {
		current, currentErr := s.v1ConfigState()
		if currentErr != nil {
			writeAPIError(w, r, currentErr)
			return
		}
		if current.Version != state.Version {
			writeAPIError(w, r, staleHistoryDiagnosisBinding())
			return
		}
		if apiErr := s.validateHistoryDiagnosisBinding(binding); apiErr != nil {
			writeAPIError(w, r, apiErr)
			return
		}
	}
	writeAPIJSON(w, http.StatusOK, adminapi.HistoryDiffResponse{
		APIVersion:    adminapi.APIVersion,
		BaseVersion:   state.Version,
		HistoryID:     id,
		Summary:       diff.Summary,
		Affected:      diff.Affected,
		Warnings:      diff.Warnings,
		Additions:     v1DiffEntries(diff.Additions),
		Removals:      v1DiffEntries(diff.Removals),
		Modifications: v1DiffEntries(diff.Modifications),
		CacheCutover:  diff.CacheCutover,
	})
}

type historyDiagnosisBinding struct {
	servingVersion string
	bootID         string
	generation     uint64
	authority      string
	baseVersion    string
}

func readHistoryDiagnosisBinding(r *http.Request) (*historyDiagnosisBinding, *adminapi.Error) {
	query := r.URL.Query()
	names := []string{
		"diagnosis_serving_version", "diagnosis_boot_id", "diagnosis_generation", "diagnosis_authority",
	}
	present := 0
	for _, name := range names {
		if len(query[name]) > 0 {
			present++
		}
		if len(query[name]) > 1 {
			return nil, adminapi.Errorf(adminapi.CodeInvalidRequest, "Diagnosis review binding must contain one value per field.")
		}
	}
	if len(query["diagnosis_base_version"]) > 1 {
		return nil, adminapi.Errorf(adminapi.CodeInvalidRequest, "Diagnosis review binding must contain one base version.")
	}
	if present == 0 && len(query["diagnosis_base_version"]) == 0 {
		return nil, nil
	}
	if present != len(names) {
		return nil, adminapi.Errorf(adminapi.CodeInvalidRequest, "Diagnosis review binding is incomplete.")
	}
	version := strings.TrimSpace(query.Get("diagnosis_serving_version"))
	bootID := strings.TrimSpace(query.Get("diagnosis_boot_id"))
	authority := strings.TrimSpace(query.Get("diagnosis_authority"))
	generationText := strings.TrimSpace(query.Get("diagnosis_generation"))
	generation, err := strconv.ParseUint(generationText, 10, 64)
	if err != nil || generation == 0 || version == "" || bootID == "" || authority != "managed" {
		return nil, adminapi.Errorf(adminapi.CodeInvalidRequest, "Diagnosis review binding is invalid.")
	}
	baseVersion := strings.TrimSpace(query.Get("diagnosis_base_version"))
	if len(baseVersion) > 128 {
		return nil, adminapi.Errorf(adminapi.CodeInvalidRequest, "Diagnosis review base version is invalid.")
	}
	return &historyDiagnosisBinding{
		servingVersion: version,
		bootID:         bootID,
		generation:     generation,
		authority:      authority,
		baseVersion:    baseVersion,
	}, nil
}

func (s *Server) validateHistoryDiagnosisBinding(binding *historyDiagnosisBinding) *adminapi.Error {
	if binding == nil {
		return nil
	}
	authority := s.currentAuthority()
	target := s.diagnosisTarget(s.liveSnapshot())
	if authority.Mode != binding.authority || target.Kind != "serving" ||
		target.ServingVersion != binding.servingVersion || target.BootID != binding.bootID ||
		target.Generation != binding.generation {
		return staleHistoryDiagnosisBinding()
	}
	return nil
}

func historyDiagnosisBindingFromReview(review *adminapi.HistoryDiagnosisReview) (*historyDiagnosisBinding, *adminapi.Error) {
	if review == nil {
		return nil, nil
	}
	binding := &historyDiagnosisBinding{
		servingVersion: strings.TrimSpace(review.ServingVersion),
		bootID:         strings.TrimSpace(review.BootID),
		generation:     review.Generation,
		authority:      strings.TrimSpace(review.Authority),
	}
	if binding.servingVersion == "" || binding.bootID == "" || binding.generation == 0 ||
		binding.authority != "managed" {
		return nil, adminapi.Errorf(adminapi.CodeInvalidRequest, "Diagnosis rollback binding is invalid.")
	}
	return binding, nil
}

func staleHistoryDiagnosisBinding() *adminapi.Error {
	return adminapi.Errorf(adminapi.CodeStaleEvidence,
		"The managed authority or serving target changed since this diagnosis; diagnose again.")
}

func v1DiffEntries(in []DiffEntry) []adminapi.DiffEntry {
	if len(in) == 0 {
		return nil
	}
	out := make([]adminapi.DiffEntry, 0, len(in))
	for _, e := range in {
		out = append(out, adminapi.DiffEntry{
			Kind:           e.Kind,
			Name:           e.Name,
			Before:         e.Before,
			After:          e.After,
			Detail:         e.Detail,
			LifecycleClass: e.LifecycleClass,
		})
	}
	return out
}
