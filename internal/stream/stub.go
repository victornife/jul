// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build !stream

package stream

import (
	"context"
	"errors"

	"jul/internal/config"
	"jul/internal/streamevidence"
)

// Compiled reports whether this binary includes L4 stream-proxy support. It is
// false in the default build, which excludes the stream listeners entirely.
const Compiled = false

// Server is the no-stream stub. It holds no listeners and never binds.
type Server struct{}

// NewServer returns a no-op stream server for builds without the "stream" tag.
func NewServer(_ Options) *Server { return &Server{} }

// Reload is the stub reload. It rejects any configured stream so a reload that
// newly adds a [[stream]] block fails clearly (the startup-time safety net is
// Check); an empty stream set is accepted as a no-op.
func (s *Server) Reload(streams []config.StreamServer, _ map[string]config.UpstreamConfig) error {
	if len(streams) > 0 {
		return errors.New("stream proxy requires a build with -tags stream")
	}
	return nil
}

// PreflightBuild mirrors Reload's contract for the stub: a non-empty stream set
// cannot be built without the "stream" tag, so it is rejected; an empty set is a
// no-op success. This keeps the apply-time preflight gate honest in lean builds.
func (s *Server) PreflightBuild(_ context.Context, streams []config.StreamServer, _ map[string]config.UpstreamConfig) error {
	if len(streams) > 0 {
		return errors.New("stream proxy requires a build with -tags stream")
	}
	return nil
}

// PreflightListeners is a no-op for the stub: a non-empty stream set is already
// rejected by PreflightBuild before any bind-probe would run, so there is
// nothing to probe in a lean build.
func (s *Server) PreflightListeners(_ context.Context, _ map[string]struct{}, _ []config.StreamServer) error {
	return nil
}

// BoundKeys is a no-op for the stub.
func (s *Server) BoundKeys() []string { return nil }

func (s *Server) ReadEvidence(_ streamevidence.Scope) streamevidence.Inventory {
	return streamevidence.Inventory{}
}

func (s *Server) ReloadForPublication(streams []config.StreamServer, upstreams map[string]config.UpstreamConfig, _ uint64) error {
	return s.Reload(streams, upstreams)
}

func (s *Server) RelateEvidencePublication(_, _ uint64) {}

func (s *Server) TryPinEvidencePublication(_ uint64) func() { return nil }

// Close is a no-op for the stub.
func (s *Server) Close() error { return nil }
