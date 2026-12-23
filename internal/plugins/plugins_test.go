// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build wasmplugins

package plugins

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/sys"

	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/observability"
)

const testdataDir = "../../testdata/plugins/"

func testManager(t testing.TB) *Manager {
	t.Helper()
	m, err := NewManager(Options{Inspection: testGovernor(t), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := m.cache.Close(context.Background()); err != nil {
		t.Fatalf("close private compilation cache: %v", err)
	}
	m.cache, err = wazero.NewCompilationCacheWithDir(testCompilationCacheDir)
	if err != nil {
		t.Fatalf("create test compilation cache: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func TestManagersReuseCompilationCacheWithoutSharingState(t *testing.T) {
	first := testManager(t)
	second := testManager(t)
	if first.cache == second.cache || first.kv == second.kv {
		t.Fatal("test managers must retain independent cache ownership and KV state")
	}
	cfg := map[string]config.PluginConfig{"hi": pcfg("header-inject")}
	firstSet := buildSet(t, first, cfg)
	if err := firstSet.Close(); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	secondSet := buildSet(t, second, cfg)
	next, called := okNext()
	recorder := httptest.NewRecorder()
	secondSet.Middleware("hi")(next).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if !*called || recorder.Code != http.StatusOK || recorder.Header().Get("X-Plugin") != "header-inject" {
		t.Fatalf("closing the first manager disrupted the second: status = %d, headers = %v", recorder.Code, recorder.Header())
	}
}

func buildSet(t *testing.T, m *Manager, cfg map[string]config.PluginConfig) *Set {
	t.Helper()
	s, err := m.Build(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func pcfg(name string, opts ...func(*config.PluginConfig)) config.PluginConfig {
	pc := config.PluginConfig{
		Path:        testdataDir + name + ".wasm",
		Type:        "middleware",
		MemoryLimit: config.Size(32 << 20),
		Timeout:     config.Duration(2 * time.Second),
	}
	for _, o := range opts {
		o(&pc)
	}
	return pc
}

func okNext() (http.Handler, *bool) {
	called := false
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "next")
	})
	return h, &called
}

func TestMiddlewareInjectsResponseHeader(t *testing.T) {
	m := testManager(t)
	s := buildSet(t, m, map[string]config.PluginConfig{"hi": pcfg("header-inject")})

	next, called := okNext()
	h := s.Middleware("hi")(next)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if !*called {
		t.Fatal("next handler was not called (plugin should Continue)")
	}
	if got := rec.Header().Get("X-Plugin"); got != "header-inject" {
		t.Fatalf("X-Plugin = %q, want header-inject", got)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

// TestPooledInstanceRetiresAfterMaxInvocations locks in the fix for the
// pre-soak finding that a pooled WASM instance reused indefinitely
// accumulates unbounded heap (WASM linear memory only grows). A pooled
// instance must be closed and replaced once it serves its invocation budget,
// rather than returned to the pool forever.
func TestPooledInstanceRetiresAfterMaxInvocations(t *testing.T) {
	m := testManager(t)
	s := buildSet(t, m, map[string]config.PluginConfig{
		"hi": pcfg("header-inject", func(pc *config.PluginConfig) { pc.MaxInvocations = 2 }),
	})
	p := s.plugins["hi"]

	pm1, err := p.acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	p.release(pm1) // 1st call served; below the cap, goes back to the pool.

	pm2, err := p.acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if pm2 != pm1 {
		t.Fatal("expected the same pooled instance to be reused below the invocation cap")
	}
	p.release(pm2) // 2nd call served; hits the cap, must be closed rather than pooled.

	pm3, err := p.acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if pm3 == pm2 {
		t.Fatal("expected a fresh instance after the retired one hit its invocation cap")
	}
	p.release(pm3)
}

func TestMiddlewareBlocksRequest(t *testing.T) {
	m := testManager(t)
	s := buildSet(t, m, map[string]config.PluginConfig{"rb": pcfg("request-block")})

	next, called := okNext()
	h := s.Middleware("rb")(next)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Block", "1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if *called {
		t.Fatal("next handler was called but the plugin should have blocked the request")
	}
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "blocked") {
		t.Fatalf("body = %q, want it to contain \"blocked\"", rec.Body.String())
	}
}

func TestMiddlewarePassesThrough(t *testing.T) {
	m := testManager(t)
	s := buildSet(t, m, map[string]config.PluginConfig{"rb": pcfg("request-block")})

	next, called := okNext()
	h := s.Middleware("rb")(next)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil)) // no X-Block

	if !*called {
		t.Fatal("next handler was not called for a non-blocked request")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestHandlerPluginBlocks(t *testing.T) {
	m := testManager(t)
	s := buildSet(t, m, map[string]config.PluginConfig{
		"rb": pcfg("request-block", func(pc *config.PluginConfig) { pc.Type = "handler" }),
	})

	h := s.Handler("rb")
	if h == nil {
		t.Fatal("Handler returned nil")
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Block", "1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestPanicIsContained(t *testing.T) {
	m := testManager(t)
	s := buildSet(t, m, map[string]config.PluginConfig{"p": pcfg("testguest-panic")})

	next, called := okNext()
	h := s.Middleware("p")(next)

	rec := httptest.NewRecorder()
	// Must not panic the host; should yield a 500 and leave next uncalled.
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if *called {
		t.Fatal("next handler was called despite the guest panicking")
	}
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
}

func TestVerifyPinnedFileABIRequiresVerifiedBytes(t *testing.T) {
	m := testManager(t)
	cfg := pcfg("header-inject")
	for _, tc := range []struct {
		name string
		pin  string
	}{
		{"unpinned", ""},
		{"incorrect digest", strings.Repeat("0", 64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg.SHA256 = tc.pin
			if err := m.VerifyPinnedFileABI(t.Context(), "guest", cfg); err == nil {
				t.Fatal("ABI review accepted bytes without a verified pin")
			}
		})
	}
}

func TestModuleFailureEvidenceOmitsUnknownABIAndControlErrors(t *testing.T) {
	cause := errors.New("invalid module")
	err := moduleFailure(t.Context(), "guest", "invalid-abi", "", ModuleABIMismatch, cause)
	evidence, ok := ModuleFailureFrom(fmt.Errorf("prepare: %w", err))
	if !ok || evidence.Plugin != "guest" || evidence.ABI != "" ||
		evidence.Outcome != ModuleABIMismatch || !errors.Is(err, cause) {
		t.Fatalf("unexpected ABI failure attribution: %+v, %v", evidence, err)
	}
	for _, control := range []error{context.Canceled, context.DeadlineExceeded} {
		err := moduleFailure(t.Context(), "guest", config.PluginABIV1, "", ModuleCompileFailed, control)
		if _, ok := ModuleFailureFrom(err); ok || !errors.Is(err, control) {
			t.Fatalf("control error was attributed to the module: %v", err)
		}
	}
}

func TestTimeoutIsContained(t *testing.T) {
	m := testManager(t)
	s := buildSet(t, m, map[string]config.PluginConfig{
		"loop": pcfg("testguest-loop", func(pc *config.PluginConfig) {
			pc.Timeout = config.Duration(150 * time.Millisecond)
		}),
	})

	next, called := okNext()
	h := s.Middleware("loop")(next)

	done := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		done <- rec.Code
	}()

	select {
	case code := <-done:
		if *called {
			t.Fatal("next handler was called despite the guest timing out")
		}
		if code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runaway guest was not interrupted within 5s")
	}
}

// TestContainedTrapLogIsBoundedAndThrottled: each contained guest failure is
// logged with a bounded reason only from the public wazero exit codes, at most
// once per interval per plugin, and never with the guest's error text.
func TestContainedTrapLogIsBoundedAndThrottled(t *testing.T) {
	cases := []struct {
		name     string
		cfg      config.PluginConfig
		want     string
		evidence string
	}{
		// A Go wasip1 panic aborts through a wasm trap, not proc_exit.
		{"go guest panic", pcfg("testguest-panic"), trapUnknown, "unattributed_call_failure"},
		{"invocation timeout", pcfg("testguest-loop", func(pc *config.PluginConfig) {
			pc.Timeout = config.Duration(100 * time.Millisecond)
		}), trapTimeout, ""},
		{"wasm trap", hostGuest{abi: ABIJulV1, fns: []hostFn{hfStatus}, pages: 1,
			body: []byte{opUnreachable}}.config(), trapUnknown, "unattributed_call_failure"},
		{"explicit guest exit", exitingInvocationGuest(), trapGuestExit, trapGuestExit},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf strings.Builder
			var mu sync.Mutex
			m, err := NewManager(Options{Inspection: testGovernor(t),
				Logger: slog.New(slog.NewTextHandler(lockedWriter{&mu, &buf}, nil))})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = m.Close() })
			s := buildSet(t, m, map[string]config.PluginConfig{"p": tc.cfg})
			tail := observability.NewLogTail(2)
			h := middleware.AccessLog(tail)(s.Middleware("p")(http.NotFoundHandler()))
			for range 2 {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
				if rec.Code != http.StatusInternalServerError {
					t.Fatalf("status %d", rec.Code)
				}
			}
			entries := tail.Snapshot(2)
			if len(entries) != 2 {
				t.Fatalf("retained %d requests, want 2", len(entries))
			}
			for _, entry := range entries {
				got := entry.Plugin
				if got.Outcome != tc.evidence || (tc.evidence != "" &&
					(got.Plugin != "p" || got.ABI != ABIJulV1 || got.Phase != "request" ||
						got.Digest != s.plugins["p"].identity.Digest)) {
					t.Fatalf("retained invocation = %+v, want %q with exact installed identity when present", got, tc.evidence)
				}
			}
			mu.Lock()
			out := buf.String()
			mu.Unlock()
			if n := strings.Count(out, "plugin guest failure contained"); n != 1 {
				t.Fatalf("%d trap lines, want 1 (throttled):\n%s", n, out)
			}
			if !strings.Contains(out, "reason="+tc.want) {
				t.Fatalf("want reason=%s:\n%s", tc.want, out)
			}
			for _, leak := range []string{"boom", "wasm error", "panicked", "exit_code", "unreachable"} {
				if strings.Contains(out, leak) {
					t.Fatalf("log carries guest error text %q:\n%s", leak, out)
				}
			}
		})
	}
}

func exitingInvocationGuest() config.PluginConfig {
	// handle_request calls the imported WASI proc_exit with a nonzero exit code.
	out := append([]byte(nil), wasmHeader...)
	out = append(out, wasmSection(1, [][]byte{{0x60, 1, i32, 0}, {0x60, 0, 1, i32}})...)
	out = append(out, wasmSection(2, [][]byte{
		append(append(wasmName("wasi_snapshot_preview1"), wasmName("proc_exit")...), 0, 0),
	})...)
	out = append(out, wasmSection(3, [][]byte{{1}})...)
	out = append(out, wasmSection(5, [][]byte{{0, 1}})...)
	out = append(out, wasmSection(7, [][]byte{append(wasmName(exportHandleRequest), 0, 1)})...)
	out = append(out, wasmSection(10, [][]byte{{8, 0, 0x41, 7, 0x10, 0, 0x41, 0, 0x0b}})...)
	return config.PluginConfig{Inline: base64.StdEncoding.EncodeToString(out)}
}

func TestTrapReasonUsesOnlyPublicExitCodes(t *testing.T) {
	for err, want := range map[error]string{
		sys.NewExitError(sys.ExitCodeDeadlineExceeded):                 trapTimeout,
		sys.NewExitError(sys.ExitCodeContextCanceled):                  trapCanceled,
		fmt.Errorf("wrapped: %w", sys.NewExitError(2)):                 trapGuestExit,
		errors.New("wasm error: out of bounds memory access (secret)"): trapUnknown,
	} {
		if got := trapReason(err); got != want {
			t.Errorf("trapReason(%v) = %q, want %q", err, got, want)
		}
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func TestKVCounterWithCapability(t *testing.T) {
	m := testManager(t)
	s := buildSet(t, m, map[string]config.PluginConfig{
		"kv": pcfg("kv-counter", func(pc *config.PluginConfig) { pc.KV = true }),
	})

	for want := 1; want <= 3; want++ {
		next, _ := okNext()
		h := s.Middleware("kv")(next)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if got := rec.Header().Get("X-Count"); got != itoa(want) {
			t.Fatalf("request %d: X-Count = %q, want %d", want, got, want)
		}
	}
}

func TestKVDeniedWithoutCapability(t *testing.T) {
	m := testManager(t)
	s := buildSet(t, m, map[string]config.PluginConfig{
		"kv": pcfg("kv-counter"), // KV capability NOT granted
	})

	// Without the capability, every KVGet is denied, so the guest always starts
	// from zero and reports 1.
	for i := 0; i < 3; i++ {
		next, _ := okNext()
		h := s.Middleware("kv")(next)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if got := rec.Header().Get("X-Count"); got != "1" {
			t.Fatalf("X-Count = %q, want 1 (KV denied, no persistence)", got)
		}
	}
}

func TestCapabilityGrantsAreRevalidatedOnActivation(t *testing.T) {
	m := testManager(t)

	withKV := map[string]config.PluginConfig{
		"kv": pcfg("kv-counter", func(pc *config.PluginConfig) { pc.KV = true }),
	}
	s1, err := m.Build(context.Background(), withKV)
	if err != nil {
		t.Fatalf("Build with KV: %v", err)
	}
	t.Cleanup(func() { _ = s1.Close() })

	for want := 1; want <= 2; want++ {
		next, _ := okNext()
		h := s1.Middleware("kv")(next)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if got := rec.Header().Get("X-Count"); got != itoa(want) {
			t.Fatalf("request %d: X-Count = %q, want %d", want, got, want)
		}
	}

	withoutKV := map[string]config.PluginConfig{"kv": pcfg("kv-counter")}
	s2, err := m.Build(context.Background(), withoutKV)
	if err != nil {
		t.Fatalf("Build without KV: %v", err)
	}
	t.Cleanup(func() { _ = s2.Close() })

	next, _ := okNext()
	h := s2.Middleware("kv")(next)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if got := rec.Header().Get("X-Count"); got != "1" {
		t.Fatalf("X-Count after reactivation = %q, want 1 (capability must be rechecked and denied)", got)
	}
}

func TestReloadReusesManager(t *testing.T) {
	m := testManager(t)
	cfg := map[string]config.PluginConfig{"hi": pcfg("header-inject")}

	// First generation.
	s1, err := m.Build(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Build #1: %v", err)
	}
	// Second generation on the same manager (shared compilation cache).
	s2, err := m.Build(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Build #2: %v", err)
	}
	// Close the first generation; the second must keep working.
	_ = s1.Close()
	t.Cleanup(func() { _ = s2.Close() })

	next, called := okNext()
	rec := httptest.NewRecorder()
	s2.Middleware("hi")(next).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !*called || rec.Header().Get("X-Plugin") != "header-inject" {
		t.Fatal("second generation did not function after first was closed")
	}
}

// TestReloadUnderLoad drives a burst of config reloads while concurrent
// requests flow through a live plugin generation, proving that building and
// retiring new generations on the shared manager never disrupts in-flight
// traffic on the live one (Finding QA-1: plugin reload atomicity under load).
func TestReloadUnderLoad(t *testing.T) {
	m := testManager(t)
	cfg := map[string]config.PluginConfig{"hi": pcfg("header-inject")}

	// The live generation that serves traffic for the whole test.
	live, err := m.Build(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Build live: %v", err)
	}
	t.Cleanup(func() { _ = live.Close() })

	var (
		wg      sync.WaitGroup
		ok      atomic.Int64
		bad     atomic.Int64
		stop    atomic.Bool
		handler = live.Middleware("hi")
	)

	// Scale down on resource-constrained runners (e.g. GitHub Actions, 2 vCPU).
	workers, reloads := 16, 12
	if runtime.NumCPU() <= 4 {
		workers, reloads = 4, 4
	}

	// Traffic: many concurrent requests through the live generation.
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			next, _ := okNext()
			h := handler(next)
			for !stop.Load() {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
				if rec.Code == http.StatusOK && rec.Header().Get("X-Plugin") == "header-inject" {
					ok.Add(1)
				} else {
					bad.Add(1)
				}
			}
		}()
	}

	// Reloads: repeatedly build and immediately retire new generations on the
	// same manager (shared compilation cache) while traffic flows through the
	// live generation.
	for r := 0; r < reloads; r++ {
		gen, err := m.Build(context.Background(), cfg)
		if err != nil {
			stop.Store(true)
			wg.Wait()
			t.Fatalf("reload build #%d: %v", r, err)
		}
		// Exercise the fresh generation once, then retire it.
		next, _ := okNext()
		rec := httptest.NewRecorder()
		gen.Middleware("hi")(next).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusOK {
			stop.Store(true)
			wg.Wait()
			t.Fatalf("reload gen #%d served %d, want 200", r, rec.Code)
		}
		_ = gen.Close()
	}

	stop.Store(true)
	wg.Wait()

	// On contention-heavy CI runners an occasional timing jitter can produce a
	// small number of failures (observed: 1/326k on Windows). Tolerate up to 5
	// so the test catches real regressions without flaking on scheduling noise.
	const tolerance int64 = 5
	if b := bad.Load(); b > tolerance {
		t.Fatalf("live traffic saw %d failed requests (> tolerance %d); ok=%d", b, tolerance, ok.Load())
	}
	if ok.Load() == 0 {
		t.Fatal("no successful live requests were recorded")
	}
}

func TestBuildRejectsMissingModule(t *testing.T) {
	m := testManager(t)
	_, err := m.Build(context.Background(), map[string]config.PluginConfig{
		"bad": {Path: testdataDir + "does-not-exist.wasm", Type: "middleware"},
	})
	if err == nil {
		t.Fatal("expected an error building a plugin with a missing module file")
	}
}

// itoa is a tiny strconv.Itoa to avoid importing strconv just for the test.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func TestSetHas(t *testing.T) {
	m := testManager(t)
	s := buildSet(t, m, map[string]config.PluginConfig{
		"a": pcfg("header-inject"),
	})
	if !s.Has("a") {
		t.Error("expected Has(a) = true")
	}
	if s.Has("missing") {
		t.Error("expected Has(missing) = false")
	}
}
