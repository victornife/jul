// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package plugins

import (
	"context"
	"errors"

	"jul/internal/config"
	"jul/internal/inspection"
)

const (
	ModuleLoadFailed       = "module_load_failed"
	ModuleCompileFailed    = "module_compile_failed"
	ModuleABIMismatch      = "module_abi_mismatch"
	ModuleActivationFailed = "module_activation_failed"
)

// ModuleFailureEvidence describes a rejected candidate. It never includes
// paths, stack traces, a loaded generation, or other request evidence.
type ModuleFailureEvidence struct {
	Plugin  string `json:"plugin"`
	ABI     string `json:"abi,omitempty"`
	Digest  string `json:"digest,omitempty"`
	Outcome string `json:"outcome"`
}

type moduleFailureError struct {
	evidence ModuleFailureEvidence
	cause    error
}

func (e *moduleFailureError) Error() string { return e.cause.Error() }
func (e *moduleFailureError) Unwrap() error { return e.cause }

func moduleFailure(ctx context.Context, name, abi, digest, outcome string, cause error) error {
	if ctx.Err() != nil || errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) ||
		inspection.IsOverload(cause) || inspection.IsOutcome(cause, inspection.InvalidAccounting) {
		return cause
	}
	if abi != config.PluginABIV1 && abi != config.PluginABIV2 {
		abi = ""
	}
	return &moduleFailureError{evidence: ModuleFailureEvidence{
		Plugin: name, ABI: abi, Digest: digest, Outcome: outcome,
	}, cause: cause}
}

func ModuleFailureFrom(err error) (ModuleFailureEvidence, bool) {
	var failure *moduleFailureError
	if !errors.As(err, &failure) {
		return ModuleFailureEvidence{}, false
	}
	return failure.evidence, true
}
