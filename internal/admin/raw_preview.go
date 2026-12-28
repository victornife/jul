// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"jul/internal/config"
	"jul/internal/lifecycle"
	"jul/internal/rbac"
)

const rawPreviewBaseVersionHeader = "X-Jul-Base-Version"

var errRawCandidateSyntax = errors.New("raw candidate TOML could not be parsed")

type rawConfigPreviewAssessment struct {
	BaseVersion        string
	Valid              bool
	ValidationErrors   []validationError
	Lint               []config.Diagnostic
	Diff               ConfigDiff
	Lifecycle          lifecycle.Result
	BeforeConfig       *config.Config
	BeforeEffective    *config.Config
	CandidateConfig    *config.Config
	CandidateEffective *config.Config
}

type rawConfigPreviewResponse struct {
	OK               bool                  `json:"ok"`
	BaseVersion      string                `json:"base_version"`
	Valid            bool                  `json:"valid"`
	ValidationErrors []validationError     `json:"validation_errors"`
	Lint             []config.Diagnostic   `json:"lint"`
	Diff             ConfigDiff            `json:"diff"`
	Lifecycle        patchLifecycleSummary `json:"lifecycle"`
	Sharing          *SharingPlanReport    `json:"sharing,omitempty"`
}

func secretSafeRawValidationErrors(err error) []validationError {
	if err == nil {
		return nil
	}
	humanized := humanizeErr(err.Error())
	if len(humanized) == 0 {
		humanized = []validationError{{Path: "config"}}
	}
	out := make([]validationError, 0, len(humanized))
	for _, issue := range humanized {
		if issue.Code != "unknown" {
			// Parsed paths can themselves be part of a resolved secret.
			issue.Path = "config"
			out = append(out, issue)
			continue
		}
		out = append(out, validationError{
			Code:     "candidate_validation",
			Path:     "config",
			Summary:  "The candidate value is invalid.",
			Detail:   "Review this field and generate a fresh preview.",
			Severity: "error",
		})
	}
	return out
}

// SecretSafeValidationError returns fixed guidance without exposing values
// from a resolved candidate.
func SecretSafeValidationError(err error) error {
	if err == nil {
		return nil
	}
	issues := secretSafeRawValidationErrors(err)
	safe := make([]error, 0, len(issues))
	for _, issue := range issues {
		message := issue.Summary
		if issue.Detail != "" {
			message += " " + issue.Detail
		}
		if issue.Path != "" {
			message = issue.Path + ": " + message
		}
		safe = append(safe, errors.New(message))
	}
	return errors.Join(safe...)
}

func previewRawCandidate(
	ctx context.Context,
	before *config.Config,
	beforeEffective *config.Config,
	live lifecycle.Live,
	baseVersion string,
	candidateRaw []byte,
	moduleBefore ...map[string]string,
) (rawConfigPreviewAssessment, error) {
	var out rawConfigPreviewAssessment
	var servingModules map[string]string
	if len(moduleBefore) > 0 {
		servingModules = moduleBefore[0]
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if before == nil {
		return out, errors.New("raw preview: baseline configuration is nil")
	}
	candidateConfig, err := config.Parse(candidateRaw)
	if err != nil {
		return out, errRawCandidateSyntax
	}
	candidate, err := config.NewCandidateContext(ctx, candidateConfig)
	if err != nil {
		return out, err
	}
	cutoverBefore := beforeEffective
	if beforeEffective == nil {
		baselineCandidate, resolveErr := config.NewCandidateContext(ctx, before)
		if resolveErr != nil {
			return out, resolveErr
		}
		beforeEffective = baselineCandidate.Effective
	}

	validationErrors := make([]validationError, 0)
	if validateErr := validateEffectiveConfig(ctx, candidate.Effective); validateErr != nil {
		if errors.Is(validateErr, context.Canceled) || errors.Is(validateErr, context.DeadlineExceeded) {
			return out, validateErr
		}
		validationErrors = append(validationErrors, secretSafeRawValidationErrors(validateErr)...)
	}
	classification, err := lifecycle.Classify(beforeEffective, candidate.Effective, live)
	if err != nil {
		return out, err
	}
	lint := config.LintWithRaw(candidateConfig, candidate.Effective, true)
	if lint == nil {
		lint = []config.Diagnostic{}
	}
	out = rawConfigPreviewAssessment{
		BaseVersion:        baseVersion,
		Valid:              len(validationErrors) == 0 && len(classification.ValidationRejected) == 0,
		ValidationErrors:   validationErrors,
		Lint:               lint,
		Diff:               diffConfigsWithEffectiveCutover(before, candidateConfig, cutoverBefore, candidate.Effective, config.CacheCutoverMode(ctx), observeCutoverModules(ctx, candidate.Effective, servingModules)),
		Lifecycle:          classification,
		BeforeConfig:       before,
		BeforeEffective:    beforeEffective,
		CandidateConfig:    candidateConfig,
		CandidateEffective: candidate.Effective,
	}
	if err := ctx.Err(); err != nil {
		return rawConfigPreviewAssessment{}, err
	}
	return out, nil
}

func (s *Server) buildRawPreviewResponse(r *http.Request, assessment rawConfigPreviewAssessment) rawConfigPreviewResponse {
	callerHasRaw := true
	if r != nil {
		if id, ok := rbac.IdentityFromContext(r.Context()); ok {
			callerHasRaw = id.Has(rbac.ConfigRaw)
		}
	}
	sharing := s.BuildSharingPlanReport(
		assessment.BeforeConfig,
		assessment.BeforeEffective,
		assessment.CandidateConfig,
		assessment.CandidateEffective,
		true,
		nil,
		callerHasRaw,
	)
	diff := assessment.Diff
	if r != nil {
		s.addPacingRetirementWarnings(r.Context(), &diff, assessment.CandidateEffective)
	}
	diff.Sharing = &sharing
	return rawConfigPreviewResponse{
		OK:               true,
		BaseVersion:      assessment.BaseVersion,
		Valid:            assessment.Valid,
		ValidationErrors: assessment.ValidationErrors,
		Lint:             assessment.Lint,
		Diff:             diff,
		Lifecycle:        s.patchLifecycleProjection(assessment.Lifecycle, assessment.Valid),
		Sharing:          &sharing,
	}
}

func (s *Server) handleConfigPreview(w http.ResponseWriter, r *http.Request) {
	if !prepareCacheCutoverRequest(w, r, "", "") {
		return
	}
	if r.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	requestedVersion := strings.TrimSpace(r.Header.Get(rawPreviewBaseVersionHeader))
	if requestedVersion == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":      false,
			"message": "A pinned base version is required for raw preview.",
		})
		return
	}
	body, err := readBoundedBody(r, 1<<20)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "message": "Could not read the candidate."})
		return
	}
	state, err := s.currentWriteState(true)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "message": "The editable configuration is unavailable."})
		return
	}
	if requestedVersion != state.Version {
		writeJSON(w, http.StatusConflict, map[string]any{
			"ok":              false,
			"conflict":        true,
			"current_version": state.Version,
			"message":         "The configuration changed since this raw candidate was generated.",
		})
		return
	}
	var moduleDigests map[string]string
	effective, live := s.patchRuntimeBaseline(nil, state.Config, &moduleDigests)
	assessment, err := previewRawCandidate(r.Context(), state.Config, effective, live, state.Version, body, moduleDigests)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			writeJSON(w, http.StatusRequestTimeout, map[string]any{"ok": false, "message": "Raw preview timed out."})
			return
		}
		if errors.Is(err, errRawCandidateSyntax) {
			writeJSON(w, http.StatusBadRequest, validationErrorResponse{
				OK:      false,
				Message: "The candidate configuration contains invalid TOML.",
				Errors: []validationError{{
					Code:     "toml_syntax",
					Path:     "config",
					Summary:  "The candidate TOML could not be parsed.",
					Detail:   "Correct the syntax and generate a fresh preview.",
					Severity: "error",
				}},
			})
			return
		}
		writeJSON(w, http.StatusBadRequest, validationErrorResponse{
			OK:      false,
			Message: "The candidate configuration could not be assessed.",
			Errors: []validationError{{
				Code:     "candidate_assessment",
				Path:     "config",
				Summary:  "The candidate could not be resolved or classified.",
				Detail:   "Review referenced files, secrets, and external dependencies, then retry.",
				Severity: "error",
			}},
		})
		return
	}
	writeJSON(w, http.StatusOK, s.buildRawPreviewResponse(r, assessment))
}
