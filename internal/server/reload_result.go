// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"crypto/sha256"
	"encoding/hex"
	"time"

	"jul/internal/cachemeta"
	"jul/internal/config"
	"jul/internal/plugins"
	"jul/internal/redact"
	"jul/internal/respwriter"
	"jul/internal/versionid"
)

// ReloadOutcome is the terminal classification of a reload transaction.
type ReloadOutcome string

const (
	// ReloadAppliedLive means the new generation was published and all
	// post-commit side effects completed without degradation.
	ReloadAppliedLive ReloadOutcome = "applied_live"
	// ReloadAppliedDegraded means the new generation was published but at
	// least one post-commit side effect (certificate refresh, stream reload,
	// etc.) failed or the reload exceeded its deadline after Publish.
	ReloadAppliedDegraded ReloadOutcome = "applied_degraded"
	// ReloadNoChange means the validated candidate was accepted as current but
	// no serving runtime generation needed to cross the Publish boundary.
	ReloadNoChange ReloadOutcome = "no_change"
	// ReloadNotApplied means the reload did not reach Publish and the
	// previous runtime state remains serving.
	ReloadNotApplied ReloadOutcome = "not_applied"
	// ReloadSavedNotLive is used by the app-layer coordinator when the
	// configuration was persisted but the live reload outcome is not yet
	// known (for example, the coordinator timed out waiting for the result).
	// The server itself never produces this outcome.
	ReloadSavedNotLive ReloadOutcome = "saved_not_live"
)

// ReloadSubsystemStatus reports the outcome for one subsystem.
type ReloadSubsystemStatus string

const (
	ReloadSubsystemOK       ReloadSubsystemStatus = "ok"
	ReloadSubsystemFailed   ReloadSubsystemStatus = "failed"
	ReloadSubsystemTimedOut ReloadSubsystemStatus = "timed_out"
	ReloadSubsystemSkipped  ReloadSubsystemStatus = "skipped"
	ReloadSubsystemNotRun   ReloadSubsystemStatus = "not_run"
)

// ReloadSubsystemResult carries per-subsystem timing and error details.
type ReloadSubsystemResult struct {
	Status     ReloadSubsystemStatus `json:"status"`
	DurationMS int64                 `json:"duration_ms,omitempty"`
	Error      string                `json:"error,omitempty"`
}

// ReloadResult is the structured, correlated outcome of a single reload
// transaction. It is produced by the server after every reload attempt and
// returned to callers that supplied a result channel on ReloadRequest.
type ReloadResult struct {
	ID             string        `json:"id"`
	Source         ReloadSource  `json:"source"`
	DesiredVersion string        `json:"desired_version,omitempty"`
	ServingVersion string        `json:"serving_version,omitempty"`
	StartedAt      time.Time     `json:"started_at"`
	CompletedAt    time.Time     `json:"completed_at"`
	DurationMS     int64         `json:"duration_ms"`
	Outcome        ReloadOutcome `json:"outcome"`
	Persisted      bool          `json:"persisted"`
	Published      bool          `json:"published"`
	// Publication identity is process-local evidence for correlating a receipt
	// with a live snapshot, not an externally persisted version.
	PublicationActivation uint64 `json:"-"`
	TimedOut              bool   `json:"timed_out"`
	TimedOutPhase         string `json:"timed_out_phase,omitempty"`
	FailedPhase           string `json:"failed_phase,omitempty"`
	// PhaseDurations records wall-clock time spent in each named reload phase
	// (resolve/validate/lifecycle/change_assessment/prepare/stage_listeners/
	// publish/activate) in
	// milliseconds. Present only when phases ran; absent if the result comes
	// from a cached store.
	PhaseDurations map[string]int64      `json:"phase_durations_ms,omitempty"`
	HTTP           ReloadSubsystemResult `json:"http"`
	Stream         ReloadSubsystemResult `json:"stream"`
	Admin          ReloadSubsystemResult `json:"admin"`
	// PluginModules lists WASM plugins whose executable content identity
	// changed in the published generation (added, removed, or new bytes —
	// including at an unchanged path). Digests only, never module bytes.
	CacheCutover  *cachemeta.CutoverResult       `json:"cache_cutover,omitempty"`
	PluginModules []PluginModuleChange           `json:"plugin_modules,omitempty"`
	PluginFailure *plugins.ModuleFailureEvidence `json:"plugin_failure,omitempty"`
	// EntryRetirements reports the bounded per-entry exchange retirement outcomes
	// produced by narrowing or uncertain changes in this publish (#642, #563, #562).
	EntryRetirements []respwriter.EntryRetirementResult `json:"entry_retirements,omitempty"`
	Error            string                             `json:"error,omitempty"`
}

// PluginModuleChange is one plugin's module content-identity transition. An
// empty Before means the plugin was added; an empty After means it was removed.
type PluginModuleChange struct {
	Name   string `json:"name"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}

func (r *ReloadResult) recordPluginFailure(candidate *config.Candidate, err error) {
	r.PluginFailure = RedactedPluginFailure(candidate, err)
}

// RedactedPluginFailure extracts only bounded candidate evidence safe for an operator.
func RedactedPluginFailure(candidate *config.Candidate, err error) *plugins.ModuleFailureEvidence {
	failure, ok := plugins.ModuleFailureFrom(err)
	if !ok || candidate == nil || failure.Plugin == "" || len(failure.Plugin) > 128 {
		return nil
	}
	secrets := redact.Global()
	if secrets.Overlaps(failure.Plugin) || candidate.Redaction.Overlaps(failure.Plugin) {
		return nil
	}
	if secrets.Overlaps(failure.Digest) || candidate.Redaction.Overlaps(failure.Digest) {
		failure.Digest = ""
	}
	return &failure
}

// CanonicalVersion fingerprints unresolved configuration for optimistic
// concurrency and raw history. It
// is computed over the canonical marshaled form so it is insensitive to
// comments and whitespace in the on-disk file.
func CanonicalVersion(c *config.Config) string {
	if c == nil {
		return ""
	}
	data, err := config.Marshal(c)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

// EffectiveVersion is the boot-scoped fallback for internal callers. Production
// servers use their injected durable context. Never use CanonicalVersion on
// resolved configurations in a public result.
func EffectiveVersion(c *config.Config) string { return versionid.Process().Config(c) }
