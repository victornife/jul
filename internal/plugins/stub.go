// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build !wasmplugins

// Package plugins is compiled without the WASM plugin runtime in this build. It
// provides the same public API as the "wasm" build so the server wires plugins
// unconditionally, but Build refuses any configuration that declares plugins so
// a lean binary fails the reload with a clear message instead of silently
// ignoring them (mirroring the gRPC/ACME/compression "not compiled" pattern).
package plugins

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"jul/internal/config"
	"jul/internal/inspection"
	"jul/internal/middleware"
)

// Compiled reports whether this build includes the WASM plugin runtime. It is
// false here and true in the "wasm" build.
const Compiled = false

// EngineMode reports no engine: this build has no WASM runtime.
func EngineMode() (mode, reason string) { return "", "" }

// ABIJulV1 is the native Jul.IA ABI identifier (declared for API symmetry).
const ABIJulV1 = config.PluginABIV1

// ABIJulV2 is the response-phase ABI identifier (declared for API symmetry).
const ABIJulV2 = config.PluginABIV2

// DialFunc matches net.Dialer.DialContext (declared for API symmetry).
type DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error)

// KVStore mirrors the compiled build's interface for API symmetry.
type KVStore interface {
	Get(key string) ([]byte, bool)
	Set(key string, value []byte)
}

// Options mirrors the compiled build's Options for API symmetry.
type Options struct {
	Logger       *slog.Logger
	OnInvocation func(plugin, result string, d time.Duration)
	OnPanic      func(plugin string)
	KV           KVStore
	// EgressWrap mirrors the compiled build's global egress guard hook.
	EgressWrap func(base DialFunc) DialFunc
	// OnResponseInvocation and OnResponseBodyUnavailable mirror the compiled
	// build's response-phase hooks.
	OnResponseInvocation      func(plugin, result string, d time.Duration)
	OnResponseBodyUnavailable func(plugin, reason string)
	// OnInstanceWait mirrors the compiled build's instance-cap hook.
	OnInstanceWait func(plugin, result string)
	// OnRequestBodyFailure mirrors the compiled build's body-preparation hook.
	OnRequestBodyFailure func(plugin, reason string)
	// Inspection and MetadataOnly mirror the compiled build's governor wiring.
	Inspection   *inspection.Governor
	MetadataOnly bool
}

// InstanceStats mirrors the compiled build's live-instance report.
type InstanceStats struct {
	Plugin string
	Live   int
}

// InstanceStats reports nothing in the lean build.
func (*Manager) InstanceStats() []InstanceStats { return nil }

// GuestCapacityStats mirrors the compiled build's guest-capacity report.
type GuestCapacityStats struct {
	MaxPermittedBytes uint64
	LiveInstances     uint64
	MaxInstances      uint64
}

// GuestCapacityStats reports no plugin guest capacity in the lean build.
func (*Manager) GuestCapacityStats() (GuestCapacityStats, error) {
	return GuestCapacityStats{}, nil
}

// Manager is a no-op plugin manager in the lean build.
type Manager struct{}

// NewManager returns a no-op manager.
func NewManager(Options) (*Manager, error) { return &Manager{}, nil }

// Close is a no-op.
func (*Manager) Close() error { return nil }

func (m *Manager) VerifyPinnedFileABI(ctx context.Context, name string, pc config.PluginConfig) error {
	_, err := m.Build(ctx, map[string]config.PluginConfig{name: pc})
	return err
}

// Build returns an empty Set when no plugins are configured, and an error when
// any are, since this build cannot run them.
func (m *Manager) Build(ctx context.Context, cfg map[string]config.PluginConfig) (*Set, error) {
	return m.BuildWithEgress(ctx, cfg, nil)
}

// BuildWithEgress mirrors the compiled build. The wrapper is intentionally
// ignored because this build cannot instantiate plugins.
func (*Manager) BuildWithEgress(ctx context.Context, cfg map[string]config.PluginConfig, _ func(base DialFunc) DialFunc) (*Set, error) {
	if len(cfg) > 0 {
		return nil, errors.New("plugins are configured but this build was compiled without the \"wasmplugins\" tag")
	}
	return &Set{}, nil
}

// InspectionFacts mirrors Build: empty when no plugins are configured, and an
// error when any are.
func (m *Manager) InspectionFacts(ctx context.Context, cfg map[string]config.PluginConfig) (map[string]inspection.PluginFacts, error) {
	if _, err := m.BuildWithEgress(ctx, cfg, nil); err != nil {
		return nil, err
	}
	return map[string]inspection.PluginFacts{}, nil
}

// Set is an empty plugin set in the lean build.
type Set struct{}

// Close is a no-op.
func (*Set) Close() error { return nil }

// Identities is empty in the lean build.
func (*Set) Identities() map[string]ModuleIdentity { return nil }

// Has always reports false in the lean build.
func (*Set) Has(string) bool { return false }

// Middleware returns nil in the lean build (never reached: Build rejects any
// configured plugin first).
func (*Set) Middleware(string) middleware.Middleware { return nil }

// Handler returns nil in the lean build (never reached: Build rejects any
// configured plugin first).
func (*Set) Handler(string) http.Handler { return nil }

// ResponsePoint returns nil in the lean build.
func (*Set) ResponsePoint(...string) middleware.Middleware { return nil }

// ABIs is empty in the lean build.
func (*Set) ABIs() map[string]string { return nil }

// InspectionFacts reports no plugin: the lean build has none.
func (*Set) InspectionFacts(string) (inspection.PluginFacts, bool) {
	return inspection.PluginFacts{}, false
}
