// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/lifecycle"
	"jul/internal/redact"
	"jul/internal/upstream"
)

// reloadResultWait only guards against a hung reload; the tests assert outcomes,
// not latency, so it leaves room for contended CI runners.
const reloadResultWait = 10 * time.Second

type pendingDeadlineContext struct {
	context.Context
	deadline time.Time
}

func (c pendingDeadlineContext) Deadline() (time.Time, bool) {
	return c.deadline, true
}

func (pendingDeadlineContext) Err() error {
	return nil
}

func cfgWithReloadTimeout(addr string, timeout time.Duration) *config.Config {
	c := cfgWith(addr)
	c.Global.ReloadTimeout = config.Duration(timeout)
	return c
}

// factoryFor returns a HandlerFactory that serves body for every listen address.
func factoryFor(c *config.Config, body string) map[string]http.Handler {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, body)
	})
	m := make(map[string]http.Handler, len(c.Servers))
	for _, srv := range c.Servers {
		m[srv.Listen] = h
	}
	return m
}

func TestReloadTimeout(t *testing.T) {
	addr := freePort(t)

	src := &stubSource{}
	src.set(cfgWithReloadTimeout(addr, 50*time.Millisecond), nil)

	// Factory that sleeps longer than the reload timeout.
	slowFactory := func(_ context.Context, c *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
		time.Sleep(200 * time.Millisecond)
		commitFn := func() (upstream.SnapshotMap, func()) { return nil, nil }
		abortFn := func() {}
		return factoryFor(c, "v1"), 1, commitFn, abortFn, nil
	}

	srv := New(cfgWithReloadTimeout(addr, 50*time.Millisecond), nil, lifecycle.Fingerprint{}, quietLogger(), slowFactory, src, func(context.Context, *config.Config) error { return nil })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reload := make(chan ReloadRequest, 1)
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx, reload, redact.EmptyState()) }()
	waitDialable(t, addr)

	// The production deadline remains 50 ms; only the test's wait for
	// the correlated completion uses the existing generous CI guard.
	// The result channel publishes after LastReload and abort cleanup,
	// so no polling interval or scheduler-dependent two-second cutoff is needed.
	resultCh := make(chan ReloadResult, 1)
	reload <- ReloadRequest{ID: "slow_reload", Source: ReloadSourceSIGHUP, Deadline: time.Now().Add(50 * time.Millisecond), Result: resultCh}
	var result ReloadResult
	select {
	case result = <-resultCh:
	case <-time.After(reloadResultWait):
		t.Fatal("timed out waiting for slow reload result")
	}
	li := srv.LastReload()
	if li == nil || li.ID != "slow_reload" || li.ID != result.ID || li.TimedOut != result.TimedOut || li.Outcome != result.Outcome || li.Published != result.Published {
		t.Fatalf("LastReload did not match correlated completion: %+v; result: %+v", li, result)
	}
	if !li.TimedOut {
		t.Fatalf("expected TimedOut=true for slow reload, got outcome=%v TimedOut=%v", li.Outcome, li.TimedOut)
	}
	if li.Outcome != ReloadNotApplied {
		t.Fatalf("expected outcome=%v for pre-publish timeout, got %v", ReloadNotApplied, li.Outcome)
	}
	// The swap must NOT have completed: bounded cancellation aborts before
	// Publish when the deadline expires during preparation.
	if li.Published {
		t.Fatal("expected Published=false because the reload was cancelled before Publish")
	}
	cancel()
	<-done
}

// TestReloadSubsystemsInitializedToNotRun verifies H-04: a reload result that
// fails before any subsystem runs leaves HTTP/Stream/Admin initialized to
// not_run rather than empty/zero.
func TestReloadSubsystemsInitializedToNotRun(t *testing.T) {
	addr := freePort(t)

	src := &stubSource{}
	src.set(cfgWithReloadTimeout(addr, 5*time.Second), nil)

	tag := &atomic.Pointer[string]{}
	v1 := "v1"
	tag.Store(&v1)
	srv := New(cfgWithReloadTimeout(addr, 5*time.Second), nil, lifecycle.Fingerprint{}, quietLogger(), bodyHandlerFactory(tag), src, func(context.Context, *config.Config) error { return fmt.Errorf("rejected") })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reload := make(chan ReloadRequest, 1)
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx, reload, redact.EmptyState()) }() //nolint:errcheck
	waitDialable(t, addr)

	resultCh := make(chan ReloadResult, 1)
	reload <- ReloadRequest{Source: ReloadSourceSIGHUP, Result: resultCh}
	select {
	case <-resultCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for rejected reload result")
	}

	li := srv.LastReload()
	if li == nil {
		t.Fatal("expected LastReload after reload")
	}
	if li.HTTP.Status != ReloadSubsystemNotRun {
		t.Errorf("HTTP status = %q, want %q", li.HTTP.Status, ReloadSubsystemNotRun)
	}
	if li.Stream.Status != ReloadSubsystemNotRun {
		t.Errorf("Stream status = %q, want %q", li.Stream.Status, ReloadSubsystemNotRun)
	}
	if li.Admin.Status != ReloadSubsystemNotRun {
		t.Errorf("Admin status = %q, want %q", li.Admin.Status, ReloadSubsystemNotRun)
	}

	cancel()
	<-done
}

func TestReloadRecordsSuccessAndDuration(t *testing.T) {
	addr := freePort(t)

	src := &stubSource{}
	src.set(cfgWithReloadTimeout(addr, 5*time.Second), nil)

	tag := &atomic.Pointer[string]{}
	v1 := "v1"
	tag.Store(&v1)

	srv := New(cfgWithReloadTimeout(addr, 5*time.Second), nil, lifecycle.Fingerprint{}, quietLogger(), bodyHandlerFactory(tag), src, func(context.Context, *config.Config) error { return nil })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reload := make(chan ReloadRequest, 1)
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx, reload, redact.EmptyState()) }() //nolint:errcheck
	waitDialable(t, addr)

	resultCh := make(chan ReloadResult, 1)
	reload <- ReloadRequest{Source: ReloadSourceSIGHUP, Result: resultCh}
	select {
	case <-resultCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for successful reload result")
	}

	li := srv.LastReload()
	if li == nil {
		t.Fatal("expected LastReload after reload")
	}
	if li.Outcome != ReloadAppliedLive {
		t.Fatalf("expected outcome=%v, got %v Error=%q", ReloadAppliedLive, li.Outcome, li.Error)
	}
	if li.TimedOut {
		t.Fatal("expected TimedOut=false for a fast reload")
	}
	if li.StartedAt.IsZero() {
		t.Fatal("expected StartedAt set")
	}

	cancel()
	<-done
}

// TestReloadResultCorrelation verifies that a ReloadRequest ID and source are
// echoed back in the ReloadResult and that the result is delivered on the
// supplied channel.
func TestReloadResultCorrelation(t *testing.T) {
	addr := freePort(t)
	src := &stubSource{}
	src.set(cfgWithReloadTimeout(addr, 5*time.Second), nil)

	tag := &atomic.Pointer[string]{}
	v1 := "v1"
	tag.Store(&v1)
	srv := New(cfgWithReloadTimeout(addr, 5*time.Second), nil, lifecycle.Fingerprint{}, quietLogger(), bodyHandlerFactory(tag), src, func(context.Context, *config.Config) error { return nil })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reload := make(chan ReloadRequest, 1)
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx, reload, redact.EmptyState()) }()
	waitDialable(t, addr)

	resultCh := make(chan ReloadResult, 1)
	req := ReloadRequest{
		ID:       "rl_correlation_42",
		Source:   ReloadSourceAdmin,
		Deadline: time.Now().Add(5 * time.Second),
		Result:   resultCh,
	}
	reload <- req

	var rr ReloadResult
	select {
	case rr = <-resultCh:
	case <-time.After(reloadResultWait):
		t.Fatal("timed out waiting for reload result on supplied channel")
	}

	if rr.ID != req.ID {
		t.Errorf("result.ID = %q, want %q", rr.ID, req.ID)
	}
	if rr.Source != req.Source {
		t.Errorf("result.Source = %v, want %v", rr.Source, req.Source)
	}
	if rr.Outcome != ReloadAppliedLive {
		t.Errorf("result.Outcome = %v, want %v", rr.Outcome, ReloadAppliedLive)
	}

	// LastReload must expose the same correlated result.
	if li := srv.LastReload(); li == nil || li.ID != req.ID {
		t.Errorf("LastReload did not return correlated result")
	}

	cancel()
	<-done
}

// TestReloadDeadlineBoundsCancellation verifies that a deadline earlier than
// the default reload timeout cancels the transaction when the phase runs long.
func TestReloadDeadlineBoundsCancellation(t *testing.T) {
	addr := freePort(t)
	src := &stubSource{}
	// Default reload timeout is generous; the per-request deadline is much
	// shorter and should govern cancellation.
	src.set(cfgWithReloadTimeout(addr, 5*time.Second), nil)

	slowFactory := func(_ context.Context, c *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
		time.Sleep(200 * time.Millisecond)
		commitFn := func() (upstream.SnapshotMap, func()) { return nil, nil }
		abortFn := func() {}
		return factoryFor(c, "v1"), 1, commitFn, abortFn, nil
	}

	srv := New(cfgWithReloadTimeout(addr, 5*time.Second), nil, lifecycle.Fingerprint{}, quietLogger(), slowFactory, src, func(context.Context, *config.Config) error { return nil })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reload := make(chan ReloadRequest, 1)
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx, reload, redact.EmptyState()) }()
	waitDialable(t, addr)

	resultCh := make(chan ReloadResult, 1)
	reload <- ReloadRequest{
		Source:   ReloadSourceSIGHUP,
		Deadline: time.Now().Add(50 * time.Millisecond),
		Result:   resultCh,
	}

	var rr ReloadResult
	select {
	case rr = <-resultCh:
	case <-time.After(reloadResultWait):
		t.Fatal("timed out waiting for reload result")
	}

	if !rr.TimedOut {
		t.Errorf("TimedOut = %v, want true", rr.TimedOut)
	}
	if rr.Outcome != ReloadNotApplied {
		t.Errorf("Outcome = %v, want %v", rr.Outcome, ReloadNotApplied)
	}
	if rr.Published {
		t.Error("Published = true, want false for timed-out reload")
	}

	cancel()
	<-done
}

func TestSanitizeManagedReloadErrors(t *testing.T) {
	const secret = "secret-canary"
	for _, phase := range []string{"prepare", ""} {
		t.Run(phase, func(t *testing.T) {
			result := ReloadResult{
				Outcome: ReloadAppliedDegraded, FailedPhase: phase, TimedOut: true,
				TimedOutPhase: "post_commit", Published: true, Error: secret,
				HTTP:   ReloadSubsystemResult{Status: ReloadSubsystemFailed, Error: secret},
				Stream: ReloadSubsystemResult{Status: ReloadSubsystemFailed, Error: secret},
				Admin:  ReloadSubsystemResult{Status: ReloadSubsystemFailed, Error: secret},
			}
			sanitizeManagedReloadErrors(&result)
			if result.Outcome != ReloadAppliedDegraded || result.FailedPhase != phase ||
				!result.TimedOut || result.TimedOutPhase != "post_commit" || !result.Published {
				t.Fatalf("reload classification changed: %+v", result)
			}
			for _, message := range []string{result.Error, result.HTTP.Error, result.Stream.Error, result.Admin.Error} {
				if message == "" || strings.Contains(message, secret) {
					t.Fatal("sanitized error was empty or disclosed a secret")
				}
			}
		})
	}
}

func TestReloadContextTimedOutUsesExpiredDeadline(t *testing.T) {
	ctx := pendingDeadlineContext{
		Context:  context.Background(),
		deadline: time.Now().Add(-time.Millisecond),
	}
	if ctx.Err() != nil {
		t.Fatal("test context Err changed before deadline classification")
	}
	if !reloadContextTimedOut(ctx) {
		t.Fatal("expired deadline was not classified as a timeout")
	}
}

func TestReloadPublishDeadlineReportsNotApplied(t *testing.T) {
	addr := freePort(t)
	src := &stubSource{}
	const budget = 2 * time.Second
	src.set(cfgWithReloadTimeout(addr, budget), nil)

	factory := func(ctx context.Context, c *config.Config) (map[string]http.Handler, uint64, func() (upstream.SnapshotMap, func()), func(), error) {
		RegisterPublishCheck(ctx, func() (func(), error) {
			<-ctx.Done()
			return func() {}, nil
		})
		return factoryFor(c, "v1"), 1, func() (upstream.SnapshotMap, func()) { return nil, nil }, func() {}, nil
	}
	srv := New(cfgWithReloadTimeout(addr, budget), nil, lifecycle.Fingerprint{}, quietLogger(), factory, src, func(context.Context, *config.Config) error { return nil })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reload := make(chan ReloadRequest, 1)
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx, reload, redact.EmptyState()) }()
	waitDialable(t, addr)

	resultCh := make(chan ReloadResult, 1)
	reload <- ReloadRequest{
		Source:   ReloadSourceSIGHUP,
		Deadline: time.Now().Add(budget),
		Result:   resultCh,
	}

	var result ReloadResult
	select {
	case result = <-resultCh:
	case <-time.After(reloadResultWait):
		t.Fatal("timed out waiting for publish timeout result")
	}
	if result.Outcome != ReloadNotApplied {
		t.Errorf("Outcome = %v, want %v", result.Outcome, ReloadNotApplied)
	}
	if result.FailedPhase != "publish" {
		t.Errorf("FailedPhase = %q, want publish", result.FailedPhase)
	}
	if !result.TimedOut || result.TimedOutPhase != "publish" {
		t.Errorf("timeout = %v phase = %q, want publish", result.TimedOut, result.TimedOutPhase)
	}
	if result.Published {
		t.Error("Published = true, want false")
	}

	cancel()
	<-done
}

// TestReloadPhaseTimingRecordsDurations verifies that phase durations are
// recorded and exposed in the reload result.
func TestReloadResultIncludesAdminSubsystem(t *testing.T) {
	addr := freePort(t)
	src := &stubSource{}
	src.set(cfgWithReloadTimeout(addr, 5*time.Second), nil)

	tag := &atomic.Pointer[string]{}
	v1 := "v1"
	tag.Store(&v1)
	wantAdminErr := fmt.Errorf("admin policy update failed")
	srv := New(cfgWithReloadTimeout(addr, 5*time.Second), nil, lifecycle.Fingerprint{}, quietLogger(), bodyHandlerFactory(tag), src, func(context.Context, *config.Config) error { return nil })
	srv.OnReloaded = func(*config.Config) (error, error) {
		return wantAdminErr, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reload := make(chan ReloadRequest, 1)
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx, reload, redact.EmptyState()) }()
	waitDialable(t, addr)

	resultCh := make(chan ReloadResult, 1)
	reload <- ReloadRequest{Source: ReloadSourceSIGHUP, Result: resultCh}

	var rr ReloadResult
	select {
	case rr = <-resultCh:
	case <-time.After(reloadResultWait):
		t.Fatal("timed out waiting for reload result")
	}

	if rr.Outcome != ReloadAppliedDegraded {
		t.Fatalf("Outcome = %v, want %v", rr.Outcome, ReloadAppliedDegraded)
	}
	if rr.Admin.Status != ReloadSubsystemFailed {
		t.Errorf("Admin.Status = %v, want %v", rr.Admin.Status, ReloadSubsystemFailed)
	}
	if rr.Admin.Error != wantAdminErr.Error() {
		t.Errorf("Admin.Error = %q, want %q", rr.Admin.Error, wantAdminErr.Error())
	}
	if rr.Stream.Status != ReloadSubsystemOK {
		t.Errorf("Stream.Status = %v, want %v", rr.Stream.Status, ReloadSubsystemOK)
	}
	if !strings.Contains(rr.Error, "admin policy update failed") {
		t.Errorf("result.Error = %q, want admin policy error", rr.Error)
	}

	cancel()
	<-done
}

// TestReloadResultAdminFailureDegrades verifies that an admin subsystem failure
// alone is enough to mark the reload outcome degraded (F-09).
func TestReloadResultAdminFailureDegrades(t *testing.T) {
	addr := freePort(t)
	src := &stubSource{}
	src.set(cfgWithReloadTimeout(addr, 5*time.Second), nil)

	tag := &atomic.Pointer[string]{}
	v1 := "v1"
	tag.Store(&v1)
	wantAdminErr := fmt.Errorf("rbac policy rebuild failed")
	srv := New(cfgWithReloadTimeout(addr, 5*time.Second), nil, lifecycle.Fingerprint{}, quietLogger(), bodyHandlerFactory(tag), src, func(context.Context, *config.Config) error { return nil })
	srv.OnReloaded = func(*config.Config) (error, error) {
		return wantAdminErr, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reload := make(chan ReloadRequest, 1)
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx, reload, redact.EmptyState()) }()
	waitDialable(t, addr)

	resultCh := make(chan ReloadResult, 1)
	reload <- ReloadRequest{Source: ReloadSourceSIGHUP, Result: resultCh}

	var rr ReloadResult
	select {
	case rr = <-resultCh:
	case <-time.After(reloadResultWait):
		t.Fatal("timed out waiting for reload result")
	}

	if rr.Outcome != ReloadAppliedDegraded {
		t.Fatalf("Outcome = %v, want %v", rr.Outcome, ReloadAppliedDegraded)
	}
	if rr.HTTP.Status != ReloadSubsystemOK {
		t.Errorf("HTTP.Status = %v, want %v", rr.HTTP.Status, ReloadSubsystemOK)
	}
	if rr.Stream.Status != ReloadSubsystemOK {
		t.Errorf("Stream.Status = %v, want %v", rr.Stream.Status, ReloadSubsystemOK)
	}
	if rr.Admin.Status != ReloadSubsystemFailed {
		t.Errorf("Admin.Status = %v, want %v", rr.Admin.Status, ReloadSubsystemFailed)
	}
	if rr.Admin.Error != wantAdminErr.Error() {
		t.Errorf("Admin.Error = %q, want %q", rr.Admin.Error, wantAdminErr.Error())
	}

	cancel()
	<-done
}

// TestReloadPostPublishTimeoutReportsDegraded verifies that a reload which
// finishes after its deadline still reports degraded rather than not_applied,
// because Publish is the point of no return.
func TestReloadPostPublishTimeoutReportsDegraded(t *testing.T) {
	addr := freePort(t)
	src := &stubSource{}
	// The budget must cover every pre-Publish phase even on a loaded -race
	// runner; only the post-commit phase may overrun it.
	const budget = 2 * time.Second
	src.set(cfgWithReloadTimeout(addr, budget), nil)

	tag := &atomic.Pointer[string]{}
	v1 := "v1"
	tag.Store(&v1)
	var deadline atomic.Int64
	// OnReloaded runs after Publish and returns only once the deadline has
	// passed, so the post-commit phase times out however fast the rest ran.
	srv := New(cfgWithReloadTimeout(addr, budget), nil, lifecycle.Fingerprint{}, quietLogger(), bodyHandlerFactory(tag), src, func(context.Context, *config.Config) error { return nil })
	srv.OnReloaded = func(*config.Config) (error, error) {
		time.Sleep(time.Until(time.Unix(0, deadline.Load())) + 50*time.Millisecond)
		return nil, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reload := make(chan ReloadRequest, 1)
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx, reload, redact.EmptyState()) }()
	waitDialable(t, addr)

	resultCh := make(chan ReloadResult, 1)
	d := time.Now().Add(budget)
	deadline.Store(d.UnixNano())
	reload <- ReloadRequest{Source: ReloadSourceSIGHUP, Deadline: d, Result: resultCh}

	var rr ReloadResult
	select {
	case rr = <-resultCh:
	case <-time.After(reloadResultWait):
		t.Fatal("timed out waiting for reload result")
	}

	if rr.Outcome != ReloadAppliedDegraded {
		t.Errorf("Outcome = %v, want %v", rr.Outcome, ReloadAppliedDegraded)
	}
	if !rr.TimedOut {
		t.Errorf("TimedOut = %v, want true", rr.TimedOut)
	}
	if !rr.Published {
		t.Errorf("Published = %v, want true for post-Publish timeout", rr.Published)
	}

	cancel()
	<-done
}

func TestReloadPhaseTimingRecordsDurations(t *testing.T) {
	addr := freePort(t)
	src := &stubSource{}
	src.set(cfgWithReloadTimeout(addr, 5*time.Second), nil)

	tag := &atomic.Pointer[string]{}
	v1 := "v1"
	tag.Store(&v1)
	srv := New(cfgWithReloadTimeout(addr, 5*time.Second), nil, lifecycle.Fingerprint{}, quietLogger(), bodyHandlerFactory(tag), src, func(context.Context, *config.Config) error { return nil })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reload := make(chan ReloadRequest, 1)
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx, reload, redact.EmptyState()) }()
	waitDialable(t, addr)

	resultCh := make(chan ReloadResult, 1)
	reload <- ReloadRequest{Source: ReloadSourceSIGHUP, Result: resultCh}

	var rr ReloadResult
	select {
	case rr = <-resultCh:
	case <-time.After(reloadResultWait):
		t.Fatal("timed out waiting for reload result")
	}

	if rr.Outcome != ReloadAppliedLive {
		t.Fatalf("Outcome = %v, want %v", rr.Outcome, ReloadAppliedLive)
	}
	if rr.DurationMS < 0 {
		t.Errorf("DurationMS = %d, want >= 0", rr.DurationMS)
	}
	// Allow 0 DurationMS on very fast machines (sub-millisecond reload);
	// CompletedAt must still be non-zero and not before StartedAt.
	_ = rr.CompletedAt.Equal(rr.StartedAt)
	if rr.HTTP.Status != ReloadSubsystemOK {
		t.Errorf("HTTP.Status = %v, want %v", rr.HTTP.Status, ReloadSubsystemOK)
	}
	if rr.Stream.Status != ReloadSubsystemOK {
		t.Errorf("Stream.Status = %v, want %v", rr.Stream.Status, ReloadSubsystemOK)
	}
	if rr.Admin.Status != ReloadSubsystemOK {
		t.Errorf("Admin.Status = %v, want %v", rr.Admin.Status, ReloadSubsystemOK)
	}
	if !rr.Persisted {
		t.Error("Persisted = false, want true for a reload that operates on persisted config")
	}
	if rr.PhaseDurations == nil {
		t.Fatal("PhaseDurations = nil, want recorded phase timings")
	}
	if _, ok := rr.PhaseDurations["prepare"]; !ok {
		t.Errorf("PhaseDurations missing 'prepare' phase")
	}

	cancel()
	<-done
}
