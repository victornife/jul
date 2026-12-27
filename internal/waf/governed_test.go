// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build waf

package waf

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/corazawaf/coraza/v3"
	"github.com/corazawaf/coraza/v3/experimental/plugins/plugintypes"
	"github.com/corazawaf/coraza/v3/types"

	"jul/internal/config"
	"jul/internal/inspection"
	"jul/internal/reqdeadline"
)

func governedLimits(mode inspection.Mode) inspection.Limits {
	return inspection.Limits{
		Mode:                   mode,
		MaxBytes:               1 << 30,
		MaxResponseHeaderBytes: 1 << 20,
		EvaluationSlots:        1,
		EvaluationQueueTimeout: 50 * time.Millisecond,
		BaseChargeBytes:        16 << 10,
	}
}

func newGovernor(t *testing.T, limits inspection.Limits) *inspection.Governor {
	t.Helper()
	g, err := inspection.New(limits, inspection.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func governedFirewall(t *testing.T, cfg config.WAFConfig, g *inspection.Governor, hooks Hooks) *Firewall {
	t.Helper()
	applyTestDefaults(&cfg)
	cfg.Enabled = true
	fw, err := New(context.Background(), cfg, Options{Governor: g, Hooks: hooks})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fw.Close() })
	return fw
}

func assertDrained(t *testing.T, g *inspection.Governor) {
	t.Helper()
	s := g.Snapshot()
	if s.ActiveLeases != 0 || s.ActiveEvaluations != 0 || s.Usage != ([len(s.Usage)]uint64{}) {
		t.Fatalf("governor not drained: %+v", s)
	}
}

type outcomeRecorder struct {
	mu       sync.Mutex
	outcomes []string
}

func (o *outcomeRecorder) hook(_, outcome string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.outcomes = append(o.outcomes, outcome)
}

func (o *outcomeRecorder) get() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.outcomes...)
}

func TestGovernedWAFChargesAndReleasesTransaction(t *testing.T) {
	g := newGovernor(t, governedLimits(inspection.Enforce))
	fw := governedFirewall(t, config.WAFConfig{CRSEnabled: true}, g, Hooks{})
	var during inspection.Snapshot
	var leaseSeen bool
	var gotBody string
	h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		during = g.Snapshot()
		leaseSeen = inspection.LeaseFrom(r.Context()) != nil
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	body := "a=1&b=2&c=hello"
	req := httptest.NewRequest(http.MethodPost, "/submit?x=1&y=2", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK || gotBody != body {
		t.Fatalf("status %d body %q, want 200 and the original body", rr.Code, gotBody)
	}
	if !leaseSeen || during.ActiveLeases != 1 {
		t.Fatalf("origin did not run under the WAF's lease: %+v", during)
	}
	if during.Usage[inspection.WAFStateBytes] == 0 || during.Usage[inspection.BufferBytes] == 0 ||
		during.Usage[inspection.AuditBytes] < inspection.WAFR5FixedBytes {
		t.Fatalf("transaction not charged while the origin ran: %+v", during.Usage)
	}
	assertDrained(t, g)
}

func TestGovernedWAFBodyProcessingFailureRefusesBeforeOriginDispatch(t *testing.T) {
	const boundary = "jul-body-error-test-boundary"
	body := "--" + boundary + "\r\n" +
		"Content-Disposition: form-data; name=\"file\"; filename=\"one.txt\"\r\n" +
		"Content-Type: text/plain\r\n\r\none\r\n" +
		"--" + boundary + "--\r\n"
	for _, crs := range []bool{false, true} {
		for _, mode := range []string{"block", "detect"} {
			for _, governorMode := range []inspection.Mode{inspection.Enforce, inspection.Observe} {
				t.Run(fmt.Sprintf("crs=%t/mode=%s/governor=%s", crs, mode, governorMode), func(t *testing.T) {
					uploadDir := filepath.Join(t.TempDir(), "uploads")
					if err := os.Mkdir(uploadDir, 0o700); err != nil {
						t.Fatal(err)
					}
					g := newGovernor(t, governedLimits(governorMode))
					fw := governedFirewall(t, config.WAFConfig{
						CRSEnabled:       crs,
						Mode:             mode,
						InlineRules:      "SecUploadDir " + uploadDir,
						RequestBodyLimit: config.Size(256 << 10),
					}, g, Hooks{OnTransaction: func(_, outcome string) {
						if outcome == OutcomeInspectionError || crs && outcome == OutcomeInterruptedRequest {
							return
						}
						t.Errorf("transaction outcome = %q, want an inspection error or CRS interruption", outcome)
					}})
					if err := os.Remove(uploadDir); err != nil {
						t.Fatal(err)
					}
					originCalls, originBytes := 0, int64(0)
					h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						originCalls++
						n, err := io.Copy(io.Discard, r.Body)
						if err != nil {
							t.Errorf("read origin body: %v", err)
						}
						originBytes += n
						w.WriteHeader(http.StatusNoContent)
					}))
					req := httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader(body))
					req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
					rr := httptest.NewRecorder()
					h.ServeHTTP(rr, req)
					if rr.Code != http.StatusBadRequest || originCalls != 0 || originBytes != 0 {
						t.Fatalf("body processing failure status=%d calls=%d bytes=%d, want 400 with no origin dispatch (body %q)",
							rr.Code, originCalls, originBytes, rr.Body.String())
					}
					assertDrained(t, g)
				})
			}
		}
	}
}

func TestGovernedWAFBodyProcessingFailureIgnoresRuleControls(t *testing.T) {
	const boundary = "jul-body-error-controls"
	body := "--" + boundary + "\r\n" +
		"Content-Disposition: form-data; name=\"file\"; filename=\"one.txt\"\r\n" +
		"Content-Type: text/plain\r\n\r\none\r\n" +
		"--" + boundary + "--\r\n"
	policies := []struct {
		name string
		rule string
	}{
		{"remove", `SecAction "id:98701,phase:1,pass,nolog,ctl:ruleRemoveById=900002"`},
		{"skip", `SecAction "id:98702,phase:2,pass,nolog,skip:1"`},
		{"allow", `SecAction "id:98703,phase:2,allow,nolog"`},
	}
	for _, mode := range []string{"block", "detect"} {
		for _, governorMode := range []inspection.Mode{inspection.Enforce, inspection.Observe} {
			for _, policy := range policies {
				t.Run(fmt.Sprintf("%s/%s/%s", mode, governorMode, policy.name), func(t *testing.T) {
					uploadDir := filepath.Join(t.TempDir(), "uploads")
					if err := os.Mkdir(uploadDir, 0o700); err != nil {
						t.Fatal(err)
					}
					g := newGovernor(t, governedLimits(governorMode))
					var outcome string
					fw := governedFirewall(t, config.WAFConfig{
						Mode:             mode,
						InlineRules:      "SecUploadDir " + uploadDir + "\n" + policy.rule,
						RequestBodyLimit: config.Size(256 << 10),
					}, g, Hooks{OnTransaction: func(_, got string) { outcome = got }})
					if err := os.Remove(uploadDir); err != nil {
						t.Fatal(err)
					}
					originCalls := 0
					h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						originCalls++
						w.WriteHeader(http.StatusNoContent)
					}))
					req := httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader(body))
					req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
					rr := httptest.NewRecorder()
					h.ServeHTTP(rr, req)
					if rr.Code != http.StatusBadRequest || originCalls != 0 || outcome != OutcomeInspectionError {
						t.Fatalf("status=%d origin_calls=%d outcome=%q, want 400, no dispatch and inspection error",
							rr.Code, originCalls, outcome)
					}
					assertDrained(t, g)
				})
			}
		}
	}
}

func TestGovernedWAFBodyProcessingFailurePreservesInterruption(t *testing.T) {
	const boundary = "jul-body-error-interruption"
	body := "--" + boundary + "\r\n" +
		"Content-Disposition: form-data; name=\"file\"; filename=\"one.txt\"\r\n\r\none\r\n" +
		"--" + boundary + "--\r\n"
	uploadDir := filepath.Join(t.TempDir(), "uploads")
	if err := os.Mkdir(uploadDir, 0o700); err != nil {
		t.Fatal(err)
	}
	g := newGovernor(t, governedLimits(inspection.Enforce))
	var outcome string
	fw := governedFirewall(t, config.WAFConfig{
		Mode: "block",
		InlineRules: "SecUploadDir " + uploadDir + "\n" +
			`SecRule REQBODY_ERROR "@eq 1" "id:98704,phase:2,deny,status:418,log"`,
		RequestBodyLimit: config.Size(256 << 10),
	}, g, Hooks{OnTransaction: func(_, got string) { outcome = got }})
	if err := os.Remove(uploadDir); err != nil {
		t.Fatal(err)
	}
	originCalls := 0
	h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		originCalls++
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader(body))
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusTeapot || originCalls != 0 || outcome != OutcomeInterruptedRequest {
		t.Fatalf("status=%d origin_calls=%d outcome=%q, want 418, no dispatch and interruption",
			rr.Code, originCalls, outcome)
	}
	assertDrained(t, g)
}

func TestRequestBodyProcessingFailureRequiresTransactionState(t *testing.T) {
	opaque := struct{ types.Transaction }{}
	if _, err := requestBodyProcessingFailed(opaque); err == nil {
		t.Fatal("transaction without Coraza state must fail explicitly")
	}
}

type opaqueTransactionWAF struct{ coraza.WAF }

func (w opaqueTransactionWAF) NewTransaction() types.Transaction {
	return struct{ types.Transaction }{w.WAF.NewTransaction()}
}

func TestGovernedWAFMissingBodyErrorStateDoesNotDispatch(t *testing.T) {
	g := newGovernor(t, governedLimits(inspection.Enforce))
	var outcome string
	fw := governedFirewall(t, config.WAFConfig{Mode: "block"}, g, Hooks{
		OnTransaction: func(_, got string) { outcome = got },
	})
	original := fw.waf
	fw.waf = opaqueTransactionWAF{original}
	defer func() { fw.waf = original }()

	originCalls := 0
	h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		originCalls++
		w.WriteHeader(http.StatusNoContent)
	}))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("body")))
	if rr.Code != http.StatusInternalServerError || originCalls != 0 || outcome != OutcomeInspectionError {
		t.Fatalf("status=%d origin_calls=%d outcome=%q, want 500, no dispatch and inspection error",
			rr.Code, originCalls, outcome)
	}
	assertDrained(t, g)
}

func TestGovernedWAFResponseHeaderCeilingModes(t *testing.T) {
	for _, mode := range []inspection.Mode{inspection.Enforce, inspection.Observe} {
		t.Run(string(mode), func(t *testing.T) {
			limits := governedLimits(mode)
			limits.MaxResponseHeaderBytes = 128
			g := newGovernor(t, limits)
			fw := governedFirewall(t, config.WAFConfig{}, g, Hooks{})
			reached := false
			h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				reached = true
				w.Header().Set("Content-Type", "text/plain")
				w.Header().Set("X-Large", strings.Repeat("x", 256))
				_, _ = io.WriteString(w, "response")
			}))

			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
			if mode == inspection.Enforce {
				if rr.Code != http.StatusInternalServerError || rr.Body.Len() != 0 || rr.Header().Get("X-Large") != "" {
					t.Fatalf("enforce response = %d %v %q, want empty 500", rr.Code, rr.Header(), rr.Body.String())
				}
			} else if rr.Code != http.StatusOK || rr.Body.String() != "response" || rr.Header().Get("X-Large") == "" {
				t.Fatalf("observe response = %d %v %q, want original 200 response", rr.Code, rr.Header(), rr.Body.String())
			}
			if !reached {
				t.Fatal("origin handler was not reached")
			}
			snapshot := g.Snapshot()
			modeIndex := 0
			if mode == inspection.Observe {
				modeIndex = 1
			}
			if snapshot.Rejections[inspection.RejectWAFState][modeIndex] != 1 {
				t.Fatalf("response-header rejection not counted in %s mode: %+v", mode, snapshot.Rejections)
			}
			assertDrained(t, g)
		})
	}
}

func TestResponseHeaderShapeCountsEveryOccurrence(t *testing.T) {
	h := http.Header{"X-Test": {"a", "bc"}}
	if got, want := responseHeaderShape(h), uint64(2*(len("X-Test")+64)+len("a")+len("bc")); got != want {
		t.Fatalf("response header shape = %d, want %d", got, want)
	}
}

func TestGovernedWAFResponseHeaderLimitUsesAdmissionSnapshot(t *testing.T) {
	limits := governedLimits(inspection.Enforce)
	limits.MaxResponseHeaderBytes = 128
	g := newGovernor(t, limits)
	fw := governedFirewall(t, config.WAFConfig{}, g, Hooks{})
	h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		next := limits
		next.MaxResponseHeaderBytes = 1 << 20
		if err := g.PublishLimitsIfVersion(g.Snapshot().LimitsVersion, next); err != nil {
			t.Error(err)
		}
		w.Header().Set("X-Large", strings.Repeat("x", 256))
		_, _ = io.WriteString(w, "response")
	}))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusInternalServerError || rr.Body.Len() != 0 {
		t.Fatalf("in-flight request used newly published header ceiling: %d %q", rr.Code, rr.Body.String())
	}
	assertDrained(t, g)
}

func TestGovernedWAFR3ReservationRefusalIs503(t *testing.T) {
	limits := governedLimits(inspection.Enforce)
	limits.MaxBytes = 64 << 20
	g := newGovernor(t, limits)
	fw := governedFirewall(t, config.WAFConfig{}, g, Hooks{})
	filler, _, _, err := g.AcquireLease(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	reached := false
	h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		var used uint64
		for _, amount := range g.Snapshot().Usage {
			used += amount
		}
		if _, err := filler.Charge(inspection.BufferBytes, limits.MaxBytes-used-1024); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "origin body")
	}))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if !reached || rr.Code != http.StatusServiceUnavailable || rr.Header().Get("Retry-After") != "1" {
		t.Fatalf("R3 reservation refusal = %d %v reached=%v, want 503 Retry-After: 1", rr.Code, rr.Header(), reached)
	}
	if rr.Body.String() != "inspection_overloaded\n" {
		t.Fatalf("R3 refusal body = %q", rr.Body.String())
	}
	_ = filler.Close()
	assertDrained(t, g)
}

func TestGovernedWAFChargesResponseBufferAndR3R4(t *testing.T) {
	g := newGovernor(t, governedLimits(inspection.Enforce))
	fw := governedFirewall(t, config.WAFConfig{
		ResponseBodyCheck: true,
		InlineRules: strings.Join([]string{
			`SecResponseBodyAccess On`,
			`SecResponseBodyMimeType text/plain`,
			`SecResponseBodyLimit 16`,
			`SecResponseBodyLimitAction ProcessPartial`,
		}, "\n"),
	}, g, Hooks{})
	body := "0123456789abcdef"
	var during inspection.Snapshot
	h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, body)
		during = g.Snapshot()
	}))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusOK || rr.Body.String() != body {
		t.Fatalf("response = %d %q, want unchanged 200 body", rr.Code, rr.Body.String())
	}
	r3Min := r3Estimate(responseHeaderShape(http.Header{"Content-Type": {"text/plain"}}))
	r4Min := r4Estimate(0, uint64(len(body)))
	if during.Usage[inspection.WAFStateBytes] < r3Min+r4Min || during.Usage[inspection.BufferBytes] < 2*uint64(len(body)) {
		t.Fatalf("response reservations missing: usage=%v, want R3+R4 >= %d and buffer >= %d", during.Usage, r3Min+r4Min, 2*len(body))
	}
	assertDrained(t, g)
}

func TestGovernedWAFExplicitResponseBodyEvaluationIsCharged(t *testing.T) {
	for _, tc := range []struct {
		name  string
		body  string
		raise string
	}{
		{name: "below limit", body: "short"},
		{name: "exact buffer cap with raised engine limit", body: "0123456789abcdef", raise: `SecAction "id:1,phase:3,pass,nolog,ctl:responseBodyLimit=32"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGovernor(t, governedLimits(inspection.Enforce))
			var during inspection.Snapshot
			evaluations := 0
			fw := governedFirewall(t, config.WAFConfig{
				ResponseBodyCheck: true,
				InlineRules: strings.Join([]string{
					`SecResponseBodyLimit 16`,
					`SecResponseBodyLimitAction ProcessPartial`,
					tc.raise,
					`SecAction "id:2,phase:4,pass,log"`,
				}, "\n"),
			}, g, Hooks{OnEvent: func(_, id string) {
				if id == "2" {
					evaluations++
					during = g.Snapshot()
				}
			}})
			h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/plain")
				_, _ = io.WriteString(w, tc.body)
				if evaluations != 0 {
					t.Fatalf("phase 4 ran during Write, want it to run at response completion")
				}
			}))
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
			if rr.Code != http.StatusOK || rr.Body.String() != tc.body {
				t.Fatalf("response = %d %q, want unchanged 200 body", rr.Code, rr.Body.String())
			}
			if evaluations != 1 || during.ActiveEvaluations != 1 {
				t.Fatalf("phase 4 ran %d times with %d active slots, want once with a slot", evaluations, during.ActiveEvaluations)
			}
			r3Min := r3Estimate(responseHeaderShape(http.Header{"Content-Type": {"text/plain"}}))
			r4Min := r4Estimate(0, uint64(len(tc.body)))
			if during.Usage[inspection.WAFStateBytes] < r3Min+r4Min || during.Usage[inspection.BufferBytes] < 2*uint64(len(tc.body)) {
				t.Fatalf("explicit response reservations missing: usage=%v, want R3+R4 >= %d and buffer >= %d", during.Usage, r3Min+r4Min, 2*len(tc.body))
			}
			assertDrained(t, g)
		})
	}
}

func TestGovernedWAFResponseBodyEvaluationSlotRefusal(t *testing.T) {
	limits := governedLimits(inspection.Enforce)
	limits.EvaluationQueueTimeout = 5 * time.Millisecond
	g := newGovernor(t, limits)
	fw := governedFirewall(t, config.WAFConfig{
		ResponseBodyCheck: true,
		InlineRules: strings.Join([]string{
			`SecResponseBodyAccess On`,
			`SecResponseBodyMimeType text/plain`,
			`SecResponseBodyLimit 16`,
			`SecResponseBodyLimitAction ProcessPartial`,
		}, "\n"),
	}, g, Hooks{})
	h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		lease := inspection.LeaseFrom(r.Context())
		token, _, err := g.TryEvaluation(r.Context(), lease)
		if err != nil {
			t.Errorf("occupy evaluation slot: %v", err)
			return
		}
		_, _ = io.WriteString(w, "0123456789abcdef")
		_ = token.Release()
	}))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusServiceUnavailable || rr.Header().Get("Retry-After") != "1" {
		t.Fatalf("R4 slot refusal = %d %v, want 503 Retry-After: 1", rr.Code, rr.Header())
	}
	if g.Snapshot().Rejections[inspection.RejectEvaluation][0] != 1 {
		t.Fatalf("R4 slot refusal not counted: %+v", g.Snapshot().Rejections)
	}
	assertDrained(t, g)
}

func TestWAFResponseMissingLimitStateFailsClosed(t *testing.T) {
	fw := assessmentFirewall(t, config.WAFConfig{ResponseBodyCheck: true})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	tx := fw.newTransaction()
	t.Cleanup(func() { _ = tx.Close() })
	tx.ProcessURI(req.URL.Path, req.Method, req.Proto)
	if it := tx.ProcessRequestHeaders(); it != nil {
		t.Fatalf("request interrupted: %+v", it)
	}
	if it, err := tx.ProcessRequestBody(); it != nil || err != nil {
		t.Fatalf("request body: interruption=%+v error=%v", it, err)
	}
	rr := httptest.NewRecorder()
	opaque := struct{ types.Transaction }{tx}
	ic, w := newWAFResponseInterceptor(rr, req, opaque, http.StatusForbidden, func(string) {}, nil)
	w.Header().Set("Content-Type", "text/plain")
	_, _ = io.WriteString(w, "origin data")
	if err := ic.finishResponse(); err != nil {
		t.Fatal(err)
	}
	if rr.Code != http.StatusInternalServerError || rr.Body.Len() != 0 || ic.errCategory != "transaction_state_unavailable" {
		t.Fatalf("status=%d body=%q category=%q; want an empty 500 for unavailable transaction state", rr.Code, rr.Body.String(), ic.errCategory)
	}
}

func TestWAFResponseFailureAfterCommitAbortsWithoutReplacementStatus(t *testing.T) {
	for name, fail := range map[string]func(*wafResponseInterceptor){
		"admission": func(ic *wafResponseInterceptor) {
			ic.failAdmission(&inspection.AdmissionError{Outcome: inspection.ByteSaturated})
		},
		"body buffer": func(ic *wafResponseInterceptor) {
			ic.failResponse("response_body_buffer_error")
		},
	} {
		t.Run(name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			rr.WriteHeader(http.StatusOK)
			ic := &wafResponseInterceptor{
				w:                  rr,
				req:                httptest.NewRequest(http.MethodGet, "/", nil),
				statusCode:         http.StatusOK,
				flushedStatus:      http.StatusOK,
				isWriteHeaderFlush: true,
			}
			func() {
				defer func() {
					if got := recover(); got != http.ErrAbortHandler {
						t.Fatalf("panic = %v, want http.ErrAbortHandler", got)
					}
				}()
				fail(ic)
			}()
			if rr.Code != http.StatusOK || rr.Body.Len() != 0 || ic.flushedStatus != http.StatusOK {
				t.Fatalf("committed response was replaced: code=%d body=%q flushed=%d", rr.Code, rr.Body.String(), ic.flushedStatus)
			}
		})
	}
}

func TestGovernedWAFSSECommitReleasesTransactionWhileHandlerContinues(t *testing.T) {
	g := newGovernor(t, governedLimits(inspection.Enforce))
	fw := governedFirewall(t, config.WAFConfig{}, g, Hooks{})
	flushed := make(chan inspection.Snapshot, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseHandler := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseHandler()
	done := make(chan struct{})
	h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		flushed <- g.Snapshot()
		<-release
		_, _ = io.WriteString(w, "data: next\n\n")
		w.(http.Flusher).Flush()
	}))
	rr := &flushCountRecorder{ResponseRecorder: httptest.NewRecorder()}
	go func() {
		defer close(done)
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	during := <-flushed
	if during.ActiveLeases != 0 || during.ActiveEvaluations != 0 ||
		during.Usage[inspection.WAFStateBytes] != 0 || during.Usage[inspection.AuditBytes] != 0 {
		t.Fatalf("stream retained WAF transaction ownership after commit: %+v", during)
	}
	releaseHandler()
	<-done
	if rr.Code != http.StatusOK || rr.Body.String() != "data: next\n\n" {
		t.Fatalf("continued SSE response = %d %q", rr.Code, rr.Body.String())
	}
	if rr.flushes != 2 {
		t.Fatalf("downstream flushes = %d, want initial and continued stream flush", rr.flushes)
	}
	assertDrained(t, g)
}

func TestGovernedWAFSSECommitRetainsUnreadInspectedRequestBody(t *testing.T) {
	g := newGovernor(t, governedLimits(inspection.Enforce))
	fw := governedFirewall(t, config.WAFConfig{CRSEnabled: true}, g, Hooks{})
	flushed := make(chan inspection.Snapshot, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseHandler := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseHandler()
	done := make(chan struct{})
	h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		flushed <- g.Snapshot()
		<-release
	}))
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("a=1"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	go func() {
		defer close(done)
		h.ServeHTTP(rr, req)
	}()
	during := <-flushed
	if during.ActiveLeases != 1 || during.Usage[inspection.WAFStateBytes] == 0 ||
		during.Usage[inspection.AuditBytes] == 0 {
		t.Fatalf("stream released an unread inspected request body: %+v", during)
	}
	releaseHandler()
	<-done
	assertDrained(t, g)
}

type blockedWriteResponseWriter struct {
	header  http.Header
	entered chan []byte
	release <-chan struct{}
	status  int
}

func (w *blockedWriteResponseWriter) Header() http.Header { return w.header }

func (w *blockedWriteResponseWriter) WriteHeader(status int) { w.status = status }

func (w *blockedWriteResponseWriter) Write(p []byte) (int, error) {
	w.entered <- append([]byte(nil), p...)
	<-w.release
	return len(p), nil
}

func TestGovernedWAFRetainsChargesDuringDownstreamBackpressure(t *testing.T) {
	g := newGovernor(t, governedLimits(inspection.Enforce))
	fw := governedFirewall(t, config.WAFConfig{
		ResponseBodyCheck: true,
		InlineRules: strings.Join([]string{
			`SecResponseBodyAccess On`,
			`SecResponseBodyMimeType text/plain`,
			`SecResponseBodyLimit 1024`,
			`SecResponseBodyLimitAction ProcessPartial`,
		}, "\n"),
	}, g, Hooks{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseWriter := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseWriter()
	writer := &blockedWriteResponseWriter{
		header:  make(http.Header),
		entered: make(chan []byte, 1),
		release: release,
	}
	done := make(chan struct{})
	body := "bounded response awaiting downstream"
	h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, body)
	}))
	go func() {
		defer close(done)
		h.ServeHTTP(writer, httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	select {
	case got := <-writer.entered:
		if string(got) != body {
			t.Fatalf("downstream body = %q, want %q", got, body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("buffered WAF response did not reach the blocked downstream writer")
	}
	during := g.Snapshot()
	if during.ActiveLeases != 1 || during.Usage[inspection.WAFStateBytes] == 0 ||
		during.Usage[inspection.BufferBytes] < 2*uint64(len(body)) {
		t.Fatalf("WAF released response ownership while downstream was blocked: %+v", during)
	}
	releaseWriter()
	<-done
	if writer.status != http.StatusOK {
		t.Fatalf("downstream status = %d, want 200", writer.status)
	}
	assertDrained(t, g)
}

type flushCountRecorder struct {
	*httptest.ResponseRecorder
	flushes int
}

func (r *flushCountRecorder) Flush() {
	r.flushes++
	r.ResponseRecorder.Flush()
}

func TestGovernedWAFReusesOuterLease(t *testing.T) {
	g := newGovernor(t, governedLimits(inspection.Enforce))
	fw := governedFirewall(t, config.WAFConfig{CRSEnabled: true}, g, Hooks{})
	lease, ctx, owner, err := g.AcquireLease(context.Background())
	if err != nil || !owner {
		t.Fatal(err)
	}
	var inner *inspection.Lease
	var leases uint64
	h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inner = inspection.LeaseFrom(r.Context())
		leases = g.Snapshot().ActiveLeases
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
	h.ServeHTTP(httptest.NewRecorder(), req)
	if inner != lease || leases != 1 {
		t.Fatalf("WAF did not reuse the outer lease (same=%v, leases=%d)", inner == lease, leases)
	}
	// The WAF released its own charges; only the outer base remains.
	s := g.Snapshot()
	if s.ActiveLeases != 1 || s.Usage[inspection.WAFStateBytes] != 0 || s.Usage[inspection.AuditBytes] != 0 || s.Usage[inspection.BufferBytes] != 0 {
		t.Fatalf("WAF charges outlived its transaction: %+v", s)
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	assertDrained(t, g)
}

func TestGovernedWAFRefusesBeforeTransaction(t *testing.T) {
	limits := governedLimits(inspection.Enforce)
	limits.MaxBytes = limits.BaseChargeBytes + inspection.WAFR5FixedBytes - 1
	g := newGovernor(t, limits)
	rec := &outcomeRecorder{}
	fw := governedFirewall(t, config.WAFConfig{CRSEnabled: true}, g, Hooks{OnTransaction: rec.hook})
	reached := false
	h := fw.Middleware()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("a=1")))
	if rr.Code != http.StatusServiceUnavailable || rr.Header().Get("Retry-After") != "1" || rr.Header().Get("Connection") != "close" {
		t.Fatalf("R5 refusal = %d %v, want 503 Retry-After: 1 Connection: close", rr.Code, rr.Header())
	}
	if reached || len(rec.get()) != 0 {
		t.Fatalf("refused request reached the origin (%v) or created a transaction (%v)", reached, rec.get())
	}
	assertDrained(t, g)
}

func TestGovernedWAFSlotSaturation(t *testing.T) {
	for _, mode := range []inspection.Mode{inspection.Enforce, inspection.Observe} {
		t.Run(string(mode), func(t *testing.T) {
			g := newGovernor(t, governedLimits(mode))
			rec := &outcomeRecorder{}
			fw := governedFirewall(t, config.WAFConfig{CRSEnabled: true}, g, Hooks{OnTransaction: rec.hook})
			holder, _, _, err := g.AcquireLease(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			slot, _, err := g.TryEvaluation(context.Background(), holder)
			if err != nil {
				t.Fatal(err)
			}
			reached := false
			h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reached = true
				_, _ = io.Copy(io.Discard, r.Body)
			}))
			// An unread body forbids waiting: the slot is only try-acquired.
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("a=1"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rr := httptest.NewRecorder()
			start := time.Now()
			h.ServeHTTP(rr, req)
			if mode == inspection.Enforce {
				if rr.Code != http.StatusServiceUnavailable || reached {
					t.Fatalf("saturated enforce = %d (origin reached %v), want 503 without the origin", rr.Code, reached)
				}
				if time.Since(start) > time.Second {
					t.Fatal("try-acquire waited")
				}
				if got := rec.get(); len(got) != 1 || got[0] != OutcomeInspectionRefused {
					t.Fatalf("outcomes = %v, want [%s]", got, OutcomeInspectionRefused)
				}
			} else if rr.Code != http.StatusOK || !reached {
				t.Fatalf("saturated observe = %d (origin reached %v), want unchanged 200", rr.Code, reached)
			}
			_ = slot.Release()
			_ = holder.Close()
			assertDrained(t, g)
		})
	}
}

func TestGovernedWAFPartialProcessingForwardsWholeBody(t *testing.T) {
	g := newGovernor(t, governedLimits(inspection.Enforce))
	fw := governedFirewall(t, config.WAFConfig{
		RequestBodyLimit: config.Size(64),
		InlineRules:      "SecRequestBodyLimitAction ProcessPartial",
	}, g, Hooks{})
	var got string
	h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
	}))
	body := strings.Repeat("0123456789", 20)
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || got != body {
		t.Fatalf("partial processing = %d, forwarded %d of %d bytes", rr.Code, len(got), len(body))
	}
	assertDrained(t, g)
}

func TestGovernedWAFBodyLimitStays413(t *testing.T) {
	g := newGovernor(t, governedLimits(inspection.Enforce))
	fw := governedFirewall(t, config.WAFConfig{RequestBodyLimit: config.Size(64)}, g, Hooks{})
	h := fw.Middleware()(newOKHandler())
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(strings.Repeat("x", 64))))
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("body at the limit = %d, want 413", rr.Code)
	}
	assertDrained(t, g)
}

func TestGovernedWAFUnsupportedDeadlineFailsClosed(t *testing.T) {
	limits := governedLimits(inspection.Enforce)
	limits.BodyTimeout = time.Second
	g := newGovernor(t, limits)
	fw := governedFirewall(t, config.WAFConfig{CRSEnabled: true}, g, Hooks{})
	reached := false
	h := fw.Middleware()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	rr := httptest.NewRecorder() // applies no read deadline
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("a=1")))
	if rr.Code != http.StatusInternalServerError || reached {
		t.Fatalf("unsupported deadline = %d (origin reached %v), want 500 without the origin", rr.Code, reached)
	}
	assertDrained(t, g)
}

func TestGovernedWAFRejectsUnsupportedAuditWriter(t *testing.T) {
	g := newGovernor(t, governedLimits(inspection.Enforce))
	dir := t.TempDir()
	for name, rules := range map[string]string{
		"writer":    "SecAuditLogType Concurrent\nSecAuditLogStorageDir " + dir + "\nSecAuditLog " + filepath.Join(dir, "a.log"),
		"formatter": "SecAuditLog " + filepath.Join(dir, "b.log") + "\nSecAuditLogFormat OCSF",
	} {
		t.Run(name, func(t *testing.T) {
			cfg := config.WAFConfig{Enabled: true, InlineRules: rules}
			applyTestDefaults(&cfg)
			if _, err := New(context.Background(), cfg, Options{Governor: g}); err == nil {
				t.Fatal("governed WAF accepted an unsupported audit configuration")
			}
			fw, err := New(context.Background(), cfg, Options{})
			if err != nil {
				t.Fatalf("ungoverned WAF rejected it: %v", err)
			}
			_ = fw.Close()
		})
	}
}

const auditRules = `SecAuditEngine On
SecAuditLogParts ABCFHKZ
SecRule ARGS:attack "@streq yes" "id:4100,phase:2,pass,log,msg:'attack'"`

func TestGovernedWAFWritesAuditRecord(t *testing.T) {
	for _, format := range []string{"Native", "JSON"} {
		t.Run(format, func(t *testing.T) {
			g := newGovernor(t, governedLimits(inspection.Enforce))
			target := filepath.Join(t.TempDir(), "audit.log")
			fw := governedFirewall(t, config.WAFConfig{
				InlineRules: auditRules + "\nSecAuditLogFormat " + format + "\nSecAuditLog " + target,
			}, g, Hooks{})
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("attack=yes"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			fw.Middleware()(newOKHandler()).ServeHTTP(httptest.NewRecorder(), req)
			out, err := os.ReadFile(target)
			if err != nil || !strings.Contains(string(out), "attack") {
				t.Fatalf("audit record not written: %v %q", err, out)
			}
			assertDrained(t, g)
			// Close releases the file handle (Windows cannot remove an open file).
			f := fw.audit.writer.closer.(*os.File)
			if err := fw.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("audit file still open after Close: %v", err)
			}
		})
	}
}

func TestGovernedWAFAuditsUploadedFiles(t *testing.T) {
	g := newGovernor(t, governedLimits(inspection.Enforce))
	target := filepath.Join(t.TempDir(), "audit.log")
	fw := governedFirewall(t, config.WAFConfig{
		InlineRules: "SecAuditEngine On\nSecAuditLogFormat Native\nSecAuditLogParts AJZ\nSecAuditLog " + target,
	}, g, Hooks{})
	rr := httptest.NewRecorder()
	fw.Middleware()(newOKHandler()).ServeHTTP(rr, multipartRequest())
	out, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	// Part J includes the file size and name even when the request body is not logged.
	if rr.Code != http.StatusOK || !strings.Contains(string(out), `1,61440,"a.bin",`) {
		t.Fatalf("status=%d audit=%q, want 200 with uploaded file metadata", rr.Code, out)
	}
	assertDrained(t, g)
}

func TestGovernedWAFDropsAuditRecordOverBudget(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  config.WAFConfig
	}{
		{"always", config.WAFConfig{InlineRules: auditRules}},
		{"relevant-by-rule-with-unmatched-status", config.WAFConfig{
			InlineRules: auditRules + "\nSecAuditEngine RelevantOnly\nSecAuditLogRelevantStatus \"^5\"",
		}},
		{"relevant-by-detection-only-status", config.WAFConfig{
			Mode: "detect",
			InlineRules: `SecAuditEngine RelevantOnly
SecAuditLogRelevantStatus "^403$"
SecAuditLogParts ABCFHKZ
SecRule ARGS:attack "@streq yes" "id:4100,phase:2,deny,status:403,nolog,noauditlog"`,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) { testGovernedWAFDropsAuditRecordOverBudget(t, tc.cfg) })
	}
}

func testGovernedWAFDropsAuditRecordOverBudget(t *testing.T, cfg config.WAFConfig) {
	t.Helper()
	limits := governedLimits(inspection.Enforce)
	limits.MaxBytes = 256 << 20
	limits.MaxResponseHeaderBytes = 2 << 20
	var drops []string
	var auditBytesAtDrop uint64
	var g *inspection.Governor
	g, err := inspection.New(limits, inspection.Hooks{OnAuditDrop: func(reason string) {
		drops = append(drops, reason)
		auditBytesAtDrop = g.Snapshot().Usage[inspection.AuditBytes]
	}})
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "audit.log")
	cfg.InlineRules += "\nSecAuditLog " + target
	fw := governedFirewall(t, cfg, g, Hooks{})
	filler, _, _, err := g.AcquireLease(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Leave room for R3 and the transaction's remaining work, but not
		// for an audit record carrying a 1 MiB response header (part F).
		var used uint64
		for _, u := range g.Snapshot().Usage {
			used += u
		}
		if _, err := filler.Charge(inspection.BufferBytes, limits.MaxBytes-used-(50<<20)); err != nil {
			t.Error(err)
		}
		w.Header().Set("X-Pad", strings.Repeat("p", 1<<20))
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("attack=yes"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("audit budget refusal changed the response: %d", rr.Code)
	}
	if len(drops) != 1 || drops[0] != inspection.AuditDropBudget {
		t.Fatalf("drops = %v, want [%s]", drops, inspection.AuditDropBudget)
	}
	if auditBytesAtDrop != inspection.WAFR5FixedBytes {
		t.Errorf("audit drop left %d bytes charged, want only the fixed phase-5 reservation (%d)", auditBytesAtDrop, inspection.WAFR5FixedBytes)
	}
	if out, _ := os.ReadFile(target); len(out) != 0 {
		t.Fatalf("dropped record was written: %q", out)
	}
	_ = filler.Close()
	assertDrained(t, g)
}

func TestGovernedWAFAuditsPhase5OnlyMatch(t *testing.T) {
	const ruleID = "4100"
	const marker = "phase-5-only"
	for _, tc := range []struct {
		name      string
		match     bool
		exhaust   bool
		wantCalls int
	}{
		{name: "unmatched"},
		{name: "writes", match: true, wantCalls: 1},
		{name: "drops-before-formatting", match: true, exhaust: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dropReason string
			limits := governedLimits(inspection.Enforce)
			g, err := inspection.New(limits, inspection.Hooks{OnAuditDrop: func(reason string) { dropReason = reason }})
			if err != nil {
				t.Fatal(err)
			}
			lease, ctx, _, err := g.AcquireLease(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lease.Close() })

			target := filepath.Join(t.TempDir(), "audit.log")
			cfg := config.WAFConfig{InlineRules: `SecAuditEngine RelevantOnly
SecAuditLogRelevantStatus "^5"
SecAuditLogParts AHKZ
SecRule REQUEST_HEADERS:X-Audit-Test "@streq yes" "id:` + ruleID + `,phase:5,pass,log,auditlog,msg:'` + marker + `'"
SecAuditLog ` + target}
			var matched bool
			fw := governedFirewall(t, cfg, g, Hooks{OnEvent: func(_, id string) {
				if id != ruleID {
					return
				}
				matched = true
				before := g.Snapshot()
				if got := before.Usage[inspection.AuditBytes]; got != inspection.WAFR5FixedBytes {
					t.Errorf("before phase-5 record construction: audit bytes = %d, want only the fixed reservation", got)
				}
				if tc.exhaust {
					// Exhaust the budget after the precheck and before Coraza constructs the record.
					var used uint64
					for _, n := range before.Usage {
						used += n
					}
					if _, err := lease.Charge(inspection.BufferBytes, limits.MaxBytes-used); err != nil {
						t.Errorf("exhausting the budget: %v", err)
					}
				}
			}})
			formatter := &auditFormatterProbe{AuditLogFormatter: fw.audit.writer.formatter}
			fw.audit.writer.formatter = formatter
			req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
			if tc.match {
				req.Header.Set("X-Audit-Test", "yes")
			}
			rr := httptest.NewRecorder()
			fw.Middleware()(newOKHandler()).ServeHTTP(rr, req)
			if rr.Code != http.StatusOK || rr.Body.String() != "reached-action" {
				t.Fatalf("response = %d %q, want the unchanged upstream response", rr.Code, rr.Body.String())
			}

			out, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			if matched != tc.match || formatter.calls != tc.wantCalls ||
				(tc.wantCalls == 1 && !strings.Contains(string(out), marker)) ||
				(tc.wantCalls == 0 && len(out) != 0) {
				t.Fatalf("phase-5 rule matched=%v, formatter calls=%d, audit=%q", matched, formatter.calls, out)
			}
			after := g.Snapshot()
			if tc.exhaust {
				if dropReason != inspection.AuditDropBudget || after.AuditOutput.Drops != 1 ||
					after.CommittedOverruns != 1 || after.Rejections[inspection.RejectAudit][0] != 1 {
					t.Fatalf("want one committed construction overrun and one formatting refusal: drop=%q snapshot=%+v", dropReason, after)
				}
			} else if after.AuditOutput.Drops != 0 || after.CommittedOverruns != 0 {
				t.Fatalf("unexpected audit drop or overrun: %+v", after)
			}
			if after.ActiveLeases != 1 || after.Usage[inspection.AuditBytes] != 0 || after.ActiveEvaluations != 0 {
				t.Fatalf("audit charges or slots outlived the transaction on a shared lease: %+v", after)
			}
			if err := lease.Close(); err != nil {
				t.Fatal(err)
			}
			assertDrained(t, g)
		})
	}
}

type auditFormatterProbe struct {
	plugintypes.AuditLogFormatter
	calls int
}

func (p *auditFormatterProbe) Format(record plugintypes.AuditLog) ([]byte, error) {
	p.calls++
	return p.AuditLogFormatter.Format(record)
}

type blockingWriter struct {
	release chan struct{}
	mu      sync.Mutex
	records []string
}

func (b *blockingWriter) Write(p []byte) (int, error) {
	<-b.release
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(p) > 1 {
		b.records = append(b.records, string(p))
	}
	return len(p), nil
}

// TestGovernedWAFAbandonsBlockedAuditWriter checks the writer deadline: the
// request completes, the abandoned charge stays visible until the write
// returns, and the written record is a detached copy that a later
// transaction (reusing the pooled one) cannot change.
func TestGovernedWAFAbandonsBlockedAuditWriter(t *testing.T) {
	old := auditWriteTimeout
	auditWriteTimeout = 20 * time.Millisecond
	t.Cleanup(func() { auditWriteTimeout = old })
	g := newGovernor(t, governedLimits(inspection.Enforce))
	fw := governedFirewall(t, config.WAFConfig{
		InlineRules: auditRules + "\nSecAuditLog " + filepath.Join(t.TempDir(), "audit.log"),
	}, g, Hooks{})
	blocker := &blockingWriter{release: make(chan struct{})}
	fw.audit.writer.mu.Lock()
	fw.audit.writer.out = blocker
	fw.audit.writer.mu.Unlock()

	serve := func(marker string) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("attack=yes&marker="+marker))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		done := make(chan struct{})
		go func() {
			fw.Middleware()(newOKHandler()).ServeHTTP(httptest.NewRecorder(), req)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("a blocked audit writer held the request past its deadline")
		}
	}
	serve("first")
	s := g.Snapshot()
	if s.AuditOutput.Abandoned != 1 || s.AuditOutput.AbandonedBytes == 0 || s.Usage[inspection.AuditBytes] == 0 {
		t.Fatalf("abandoned write not visible after the request: %+v", s)
	}
	serve("second")
	close(blocker.release)
	deadline := time.Now().Add(5 * time.Second)
	for g.Snapshot().AuditOutput.Abandoned != 0 {
		if time.Now().After(deadline) {
			t.Fatal("abandoned write was never refunded")
		}
		time.Sleep(time.Millisecond)
	}
	blocker.mu.Lock()
	records := append([]string(nil), blocker.records...)
	blocker.mu.Unlock()
	if len(records) != 2 {
		t.Fatalf("got %d records, want 2", len(records))
	}
	for _, rec := range records {
		if strings.Contains(rec, "marker=first") == strings.Contains(rec, "marker=second") {
			t.Fatalf("record mixes or lacks transactions: %q", rec)
		}
	}
	assertDrained(t, g)
}

func TestGovernedWAFSlowBodyTimesOut(t *testing.T) {
	limits := governedLimits(inspection.Enforce)
	limits.BodyTimeout = 100 * time.Millisecond
	g := newGovernor(t, limits)
	fw := governedFirewall(t, config.WAFConfig{CRSEnabled: true}, g, Hooks{})
	reached := make(chan struct{}, 1)
	srv := httptest.NewUnstartedServer(fw.Middleware()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		reached <- struct{}{}
	})))
	srv.Config.ConnContext = reqdeadline.ConnContext
	srv.Start()
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = io.WriteString(conn, "POST / HTTP/1.1\r\nHost: x\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 100\r\n\r\na=1")
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestTimeout {
		t.Fatalf("slow body = %d, want 408", resp.StatusCode)
	}
	select {
	case <-reached:
		t.Fatal("slow body reached the origin")
	default:
	}
	waitDrained(t, g)
}

func TestGovernedWAFHijackEndsTransactionOwnership(t *testing.T) {
	for _, tc := range []struct {
		name     string
		req      string
		released bool
	}{
		{"upgrade", "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", true},
		// The unread inspected body is still the transaction's buffer.
		{"undrained_body", "POST /ws HTTP/1.1\r\nHost: x\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 3\r\n\r\na=1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGovernor(t, governedLimits(inspection.Enforce))
			rec := &outcomeRecorder{}
			fw := governedFirewall(t, config.WAFConfig{CRSEnabled: true}, g, Hooks{OnTransaction: rec.hook})
			type observed struct {
				snap     inspection.Snapshot
				outcomes []string
			}
			seen := make(chan observed, 1)
			srv := httptest.NewUnstartedServer(fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				conn, brw, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				// The tunnel is still open: ownership must already be over.
				seen <- observed{g.Snapshot(), rec.get()}
				if tc.released {
					// A committed exchange bypasses the transaction entirely.
					w.WriteHeader(http.StatusOK)
					if _, err := w.Write([]byte("x")); err != http.ErrHijacked {
						t.Errorf("write after hijack = %v, want ErrHijacked", err)
					}
					_ = http.NewResponseController(w).Flush()
				}
				_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
				_ = brw.Flush()
			})))
			srv.Config.ConnContext = reqdeadline.ConnContext
			srv.Config.ErrorLog = log.New(io.Discard, "", 0)
			srv.Start()
			defer srv.Close()
			conn, err := net.Dial("tcp", srv.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_, _ = io.WriteString(conn, tc.req)
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusSwitchingProtocols {
				t.Fatalf("status %d, want 101", resp.StatusCode)
			}
			o := <-seen
			s := o.snap
			idle := s.ActiveLeases == 0 && s.ActiveEvaluations == 0 &&
				s.Usage[inspection.WAFStateBytes] == 0 && s.Usage[inspection.BufferBytes] == 0
			if idle != tc.released {
				t.Fatalf("ownership released at hijack = %v, want %v: %+v", idle, tc.released, s)
			}
			if tc.released && len(o.outcomes) != 1 {
				t.Fatalf("phase 5 did not run at the commit point: %v", o.outcomes)
			}
			waitDrained(t, g)
			if got := rec.get(); len(got) != 1 {
				t.Fatalf("outcomes %v, want exactly one", got)
			}
		})
	}
}

func TestWAFEngineOffForwardsWholeBody(t *testing.T) {
	cfg := config.WAFConfig{
		RequestBodyLimit: config.Size(1 << 20),
		InlineRules:      `SecRule REQUEST_URI "@beginsWith /off" "id:9001,phase:1,pass,nolog,ctl:ruleEngine=Off"`,
	}
	body := strings.Repeat("a=1&", 50_000) // larger than the 32 KiB read buffer
	for _, governed := range []bool{false, true} {
		var g *inspection.Governor
		if governed {
			g = newGovernor(t, governedLimits(inspection.Enforce))
		}
		fw := governedFirewall(t, cfg, g, Hooks{})
		var got string
		h := fw.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			got = string(b)
		}))
		req := httptest.NewRequest(http.MethodPost, "/off", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK || got != body {
			t.Fatalf("governed=%v: status %d, forwarded %d of %d bytes", governed, rr.Code, len(got), len(body))
		}
		if governed {
			assertDrained(t, g)
		}
	}
}

func TestMetadataOnlyWAFIsReadOnlyAndEnforcesGovernedAuditContract(t *testing.T) {
	dir := t.TempDir()
	rulesDir := filepath.Join(dir, "rules")
	if err := os.MkdirAll(filepath.Join(rulesDir, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	uploadDir := filepath.Join(dir, "uploads")
	if err := os.MkdirAll(uploadDir, 0o700); err != nil {
		t.Fatal(err)
	}

	auditInline := filepath.Join(dir, "inline-audit.log")
	debugInline := filepath.Join(dir, "inline-debug.log")
	auditExternal := filepath.Join(dir, "external-audit.log")
	debugExternal := filepath.Join(dir, "external-debug.log")
	auditGlob := filepath.Join(dir, "glob-audit.log")

	pmFile := filepath.Join(rulesDir, "nested", "words.data")
	if err := os.WriteFile(pmFile, []byte("SecAuditLog\nSecDebugLog\ncanaryword\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	nestedRule := filepath.Join(rulesDir, "nested", "child.conf")
	if err := os.WriteFile(nestedRule, []byte(
		"# comment before continuation\n"+
			"SecAuditLog \\\n# comment inside continuation\n\""+filepath.ToSlash(auditExternal)+"\"\n"+
			"SecDebugLog \""+filepath.ToSlash(debugExternal)+"\"\n"+
			"SecDataset \\\nds_sample `\nSecAuditLog /should/remain/dataset/entry\n`\n"+
			`SecRule ARGS:word "@pmFromFile words.data" "id:47581,phase:2,deny,status:403"`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	globRule := filepath.Join(rulesDir, "extra-1.conf")
	if err := os.WriteFile(globRule, []byte(
		"SecAuditLog "+filepath.ToSlash(auditGlob)+"\n"+
			`SecRule ARGS:glob "@streq hit" "id:47582,phase:2,deny,status:403"`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	entryRule := filepath.Join(rulesDir, "entry.conf")
	if err := os.WriteFile(entryRule, []byte(
		"Include \"./nested/../nested/child.conf\"\n"+
			"SecRuleRemoveById 911000-911999\n"+
			"Include @owasp_crs/REQUEST-911-METHOD-ENFORCEMENT.conf\n"+
			"SecUploadKeepFiles On\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}

	// Verify uncleaned "/"-prefixed paths ("/../", "/./"), "./"-prefixed and quoted directives_files entries,
	// and @owasp_crs includes from external files.
	uncleanAbs := filepath.ToSlash(filepath.Dir(rulesDir)) + "/rules/./nested/../entry.conf"
	relEntry, err := filepath.Rel(".", entryRule)
	if err != nil {
		relEntry = entryRule
	}
	dotRelEntry := "./" + filepath.ToSlash(relEntry)
	if filepath.IsAbs(relEntry) {
		dotRelEntry = `"` + filepath.ToSlash(entryRule) + `"`
	}

	uncleanChild := filepath.Join(rulesDir, "unclean-abs.conf")
	auditUnclean := filepath.Join(dir, "unclean-abs-audit.log")
	if err := os.WriteFile(uncleanChild, []byte("SecAuditLog "+filepath.ToSlash(auditUnclean)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	uncleanAbsChild := filepath.ToSlash(rulesDir) + "/nested/../unclean-abs.conf"

	// Regression (Pass 3 #3 & Pass 4 #1): "@"-prefixed and "@owasp_crs/..." on-disk rule files outside embedded CRS must still be sanitized,
	// and Include @coraza.conf-recommended resets SecAuditLogType back to Serial just like Coraza v3.8.1.
	atRule := filepath.Join(rulesDir, "@local-custom.conf")
	auditAt := filepath.Join(dir, "at-prefixed-audit.log")
	if err := os.WriteFile(atRule, []byte("SecAuditLog "+filepath.ToSlash(auditAt)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(rulesDir, "@owasp_crs"), 0o700); err != nil {
		t.Fatal(err)
	}
	osCRSRule := filepath.Join(rulesDir, "@owasp_crs", "LOCAL-999.conf")
	auditOSCRS := filepath.Join(dir, "oscrs-audit.log")
	if err := os.WriteFile(osCRSRule, []byte("SecAuditLog "+filepath.ToSlash(auditOSCRS)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entryRule, []byte(
		"Include \"./nested/../nested/child.conf\"\n"+
			"Include @local-custom.conf\n"+
			"Include @owasp_crs/LOCAL-999.conf\n"+
			"SecAuditLogType Concurrent\n"+
			"SecRuleRemoveById 200000-200010\n"+
			"Include @coraza.conf-recommended\n"+
			"SecRuleRemoveById 911000-911999\n"+
			"Include @owasp_crs/REQUEST-911-METHOD-ENFORCEMENT.conf\n"+
			"SecUploadKeepFiles On\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.WAFConfig{
		Enabled:         true,
		CRSEnabled:      true,
		Mode:            "block",
		DirectivesFiles: []string{dotRelEntry, uncleanAbsChild},
		InlineRules: strings.Join([]string{
			"Include " + filepath.ToSlash(filepath.Join(rulesDir, "extra-*.conf")),
			"SecAuditEngine On",
			"SecAuditLogFormat JSON",
			"SecAuditLog " + filepath.ToSlash(auditInline),
			"SecDebugLog " + filepath.ToSlash(debugInline),
			"SecUploadDir " + filepath.ToSlash(uploadDir),
			"SecUploadKeepFiles RelevantOnly",
		}, "\n"),
	}
	_ = uncleanAbs
	applyTestDefaults(&cfg)

	fwMeta, err := New(context.Background(), cfg, Options{MetadataOnly: true})
	if err != nil {
		t.Fatalf("MetadataOnly New: %v", err)
	}
	defer func() { _ = fwMeta.Close() }()

	for _, forbidden := range []string{auditInline, debugInline, auditExternal, debugExternal, auditGlob, auditUnclean, auditAt, auditOSCRS} {
		if _, err := os.Stat(forbidden); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("MetadataOnly created %s: stat err=%v", forbidden, err)
		}
	}
	entries, err := os.ReadDir(uploadDir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("uploadDir mutated: entries=%v err=%v", entries, err)
	}

	// Verify @pmFromFile dataset lines ("SecAuditLog", "canaryword") remained untouched.
	for _, word := range []string{"SecAuditLog", "canaryword"} {
		rr := httptest.NewRecorder()
		fwMeta.Middleware()(newOKHandler()).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/?word="+word, nil))
		if rr.Code != http.StatusForbidden {
			t.Fatalf("@pmFromFile word %q status = %d, want 403", word, rr.Code)
		}
	}

	// Manifest digests and external asset inventory match non-MetadataOnly compilation.
	liveDir := t.TempDir()
	liveCfg := cfg
	liveCfg.InlineRules = strings.ReplaceAll(liveCfg.InlineRules, filepath.ToSlash(auditInline), filepath.ToSlash(filepath.Join(liveDir, "a.log")))
	liveCfg.InlineRules = strings.ReplaceAll(liveCfg.InlineRules, filepath.ToSlash(debugInline), filepath.ToSlash(filepath.Join(liveDir, "d.log")))
	m1, fw1, err := BuildPolicyManifest(context.Background(), "global", liveCfg, nil)
	if err != nil {
		t.Fatalf("BuildPolicyManifest: %v", err)
	}
	_ = fw1.Close()
	if _, err := os.Stat(filepath.Join(liveDir, "a.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("BuildPolicyManifest created audit log file on disk")
	}
	if m1.RawExternalSHA256 == "" || len(m1.ExternalAssets) < 3 {
		t.Fatalf("unexpected manifest external assets: %+v", m1)
	}

	// Unsupported audit writer/formatter, invalid SecUploadDir, and empty directives still fail closed without creating files.
	nonExistAudit := filepath.Join(dir, "never-created.log")
	notADir := pmFile
	for name, rules := range map[string]string{
		"concurrent_writer": "SecAuditLogType Concurrent\nSecAuditLogStorageDir " + filepath.ToSlash(dir) + "\nSecAuditLog " + filepath.ToSlash(nonExistAudit),
		"https_writer":      "SecAuditLogType HTTPS\nSecAuditLog https://audit.example.test/collect",
		"syslog_writer":     "SecAuditLogType Syslog",
		"ocsf_formatter":    "SecAuditLog " + filepath.ToSlash(nonExistAudit) + "\nSecAuditLogFormat OCSF",
		"missing_upload":    "SecUploadDir " + filepath.ToSlash(filepath.Join(dir, "missing-upload-dir")),
		"file_upload":       "SecUploadDir " + filepath.ToSlash(notADir),
		"empty_audit":       "SecAuditLog",
		"empty_debug":       "SecDebugLog",
		"empty_upload":      "SecUploadDir",
		"keep_without_dir":  "SecUploadKeepFiles On",
		"bad_keep_value":    "SecUploadKeepFiles InvalidMode",
		"multispace_keep":   "SecUploadDir " + filepath.ToSlash(uploadDir) + "\nSecUploadKeepFiles  On",
		"multispace_upload": "SecUploadDir  " + filepath.ToSlash(uploadDir),
		"multispace_audit":  "SecAuditLog  " + filepath.ToSlash(nonExistAudit),
		"multispace_debug":  "SecDebugLog  " + filepath.ToSlash(nonExistAudit),
		"trailing_slash":    "SecAuditLog \\",
		"backtick_slash":    "SecDataset ds_tail `\nitem\n`\\",
		"open_backtick":     "SecDataset broken `\nentry",
	} {
		t.Run(name, func(t *testing.T) {
			bad := config.WAFConfig{Enabled: true, InlineRules: rules}
			applyTestDefaults(&bad)
			if _, err := New(context.Background(), bad, Options{MetadataOnly: true}); err == nil {
				t.Fatalf("%s unexpectedly succeeded in MetadataOnly mode", name)
			}
			if _, err := os.Stat(nonExistAudit); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s created %s", name, nonExistAudit)
			}
		})
	}

	// Regression (Pass 3 #2 & #3): ungoverned HTTPS writer Close does not panic, and newline/trailing-backslash directives_files fail closed.
	fwHTTPS, err := New(context.Background(), config.WAFConfig{
		Enabled:     true,
		InlineRules: "SecAuditLogType HTTPS\nSecAuditLog https://audit.example.test/collect",
	}, Options{})
	if err != nil {
		t.Fatalf("ungoverned HTTPS New: %v", err)
	}
	if err := fwHTTPS.Close(); err != nil {
		t.Fatalf("ungoverned HTTPS Close: %v", err)
	}
	for _, badDF := range []string{
		filepath.ToSlash(entryRule) + "\nSecAuditLog " + filepath.ToSlash(nonExistAudit),
		filepath.ToSlash(entryRule) + `\`,
		filepath.ToSlash(entryRule) + "`",
	} {
		if _, err := New(context.Background(), config.WAFConfig{
			Enabled:         true,
			DirectivesFiles: []string{badDF},
		}, Options{MetadataOnly: true}); err == nil {
			t.Fatalf("accepted unsafe directives_files entry %q", badDF)
		}
		if _, err := os.Stat(nonExistAudit); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unsafe directives_files created %s", nonExistAudit)
		}
	}
}
