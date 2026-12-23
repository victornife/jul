// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package diagnose

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/middleware"
)

const (
	portal = "http://127.0.0.1:18082"
	api    = "http://127.0.0.1:18083"
)

var (
	activated = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	live      = adminapi.DiagnosisTarget{Kind: "serving", ServingVersion: "ev1:live", BootID: "boot-live"}
)

func selection(target string) *adminapi.DiagnosisSelection {
	return &adminapi.DiagnosisSelection{Listen: "127.0.0.1:18081", MatchType: "exact", Match: "/api/", Action: "proxy", Target: target}
}

func record(status int, reason string) Record {
	return Record{Time: activated.Add(time.Second), Method: "GET", Host: "127.0.0.1", Path: "/api/", Status: status, UpstreamReason: reason}
}

func base(target string, obs Observation) Input {
	return Input{
		Scope:         adminapi.DiagnosisScope{Method: "GET", Host: "127.0.0.1:18081", Path: "/api/", RequestID: "diag-1", IntendedTarget: api},
		Key:           Key{Method: "GET", Host: "127.0.0.1", Path: "/api/"},
		Simulation:    Simulation{Selected: selection(target), Candidates: 2, ServingListen: "127.0.0.1:18081"},
		Target:        live,
		ActivatedAt:   activated,
		HostListeners: []string{"127.0.0.1:18081"},
		Observation:   obs,
		Now:           activated.Add(time.Minute),
	}
}

func read(rs ...Record) Observation { return Observation{State: ObservationRead, Matches: rs} }

func TestPluginOutcomeRequiresCurrentExactRoute(t *testing.T) {
	for _, tc := range []struct {
		name       string
		route      string
		generation uint64
		want       bool
	}{
		{"current route", "plugin-route", 7, true},
		{"different route", "control", 7, false},
		{"previous generation", "plugin-route", 6, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := record(http.StatusInternalServerError, "")
			r.RouteID, r.Generation = tc.route, tc.generation
			r.Plugin = middleware.PluginInvocationOutcome{
				Plugin: "test", Digest: "sha256:" + strings.Repeat("a", 64),
				ABI: "jul-abi/v1", Phase: "request", Outcome: "guest_exit",
			}
			in := base(api, read(r))
			in.Target.Generation, in.Simulation.Selected.RouteID = 7, "plugin-route"
			got := Diagnose(in)
			found := false
			for _, ev := range got.Evidence {
				if ev.Plugin != nil {
					found = true
					if ev.Plugin.Digest != r.Plugin.Digest || ev.RouteID != tc.route ||
						ev.Generation != tc.generation || ev.Time != adminapi.Timestamp(r.Time) || ev.Time == "" {
						t.Fatalf("unexpected plugin evidence: %+v", ev)
					}
				}
			}
			if found != tc.want {
				t.Fatalf("plugin evidence present = %v, want %v (code %s)", found, tc.want, got.Code)
			}
		})
	}
}

func TestGRPCFindingRequiresExactCurrentProtocolEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Input, *Record)
		code string
	}{
		{"application status", nil, "grpc.application_status"},
		{"native status", func(in *Input, r *Record) {
			in.Simulation.Selected.Action, r.GRPC.Mode = "grpc", "native"
		}, "grpc.application_status"},
		{"transport failure", func(_ *Input, r *Record) {
			r.GRPC.Outcome, r.GRPC.Status = "transport_failure", ""
		}, "grpc.transport_failure"},
		{"mapping rejected", func(_ *Input, r *Record) {
			r.GRPC.Outcome, r.GRPC.Status, r.GRPC.Backend = "mapping_rejected", "", ""
		}, "grpc.mapping_rejected"},
		{"unknown status", func(_ *Input, r *Record) { r.GRPC.Status = "" }, "grpc.no_evidence"},
		{"wrong route", func(_ *Input, r *Record) { r.RouteID = "control" }, "grpc.no_evidence"},
		{"wrong mode", func(_ *Input, r *Record) { r.GRPC.Mode = "native" }, "grpc.no_evidence"},
		{"ambiguous ID", func(in *Input, r *Record) {
			in.Observation.Matches = append(in.Observation.Matches, *r)
		}, adminapi.DiagnosisAmbiguous},
		{"old generation", func(_ *Input, r *Record) { r.Generation-- }, adminapi.DiagnosisStaleGeneration},
		{"Lean", func(in *Input, _ *Record) { in.GRPCEnabled = false }, "grpc.capability_unavailable"},
		{"not authorized", func(in *Input, _ *Record) {
			in.Observation.State = ObservationDenied
		}, adminapi.DiagnosisPermissionDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := record(http.StatusServiceUnavailable, "")
			r.RouteID, r.Listen, r.Generation = "grpc-route", "127.0.0.1:18081", 7
			r.GRPC = middleware.GRPCRequestOutcome{
				Mode: "transcoded", Outcome: "application_status", RPC: "echo.EchoService.Echo",
				Backend: "127.0.0.1:18090", Status: "Unavailable",
			}
			in := base("", read(r))
			in.GRPCEnabled = true
			in.Scope.Question, in.Scope.IntendedTarget = adminapi.DiagnosisQuestionGRPC, ""
			in.Target.Generation = r.Generation
			in.Simulation.Selected.RouteID, in.Simulation.Selected.Action = r.RouteID, "grpc_transcode"
			if tc.edit != nil {
				tc.edit(&in, &in.Observation.Matches[0])
			}
			got := Diagnose(in)
			if got.Code != tc.code {
				t.Fatalf("code = %s, want %s (%s)", got.Code, tc.code, got.Summary)
			}
			found := slices.ContainsFunc(got.Evidence, func(ev adminapi.DiagnosisEvidence) bool { return ev.GRPC != nil })
			wantEvidence := tc.code == "grpc.application_status" || tc.code == "grpc.transport_failure" || tc.code == "grpc.mapping_rejected"
			if found != wantEvidence {
				t.Fatalf("protocol evidence present = %t, want %t", found, wantEvidence)
			}
		})
	}
}

func TestDiagnoseMatrix(t *testing.T) {
	cases := []struct {
		name   string
		in     func() Input
		code   string
		intent string
		fresh  string
	}{
		{"A1 wrong route, tail only", func() Input { return base(portal, read(record(200, ""))) },
			adminapi.DiagnosisTargetUnattributed, "differs", "current"},
		{"A2 intended route, upstream error", func() Input { return base(api, read(record(502, "upstream_connect_failed"))) },
			adminapi.DiagnosisTargetUnattributed, "matches", "current"},
		{"A4 valid simulation, no observation", func() Input { return base(api, read()) },
			adminapi.DiagnosisObservationUnavailable, "matches", "unknown"},
		{"A5 stale after restart", func() Input {
			in := base(api, read())
			in.SentUnder = &adminapi.DiagnosisTarget{BootID: "boot-old"}
			return in
		}, adminapi.DiagnosisStaleGeneration, "matches", "stale"},
		{"A5 stale after config change", func() Input {
			in := base(api, read(record(200, "")))
			in.SentUnder = &adminapi.DiagnosisTarget{ServingVersion: "ev1:old", BootID: "boot-live"}
			return in
		}, adminapi.DiagnosisStaleGeneration, "matches", "stale"},
		{"A6 record older than activation", func() Input {
			r := record(200, "")
			r.Time = activated.Add(-time.Second)
			return base(api, read(r))
		}, adminapi.DiagnosisStaleGeneration, "matches", "stale"},
		{"target changed during the read", func() Input {
			in := base(api, read(record(200, "")))
			in.TargetChanged = true
			return in
		}, adminapi.DiagnosisStaleGeneration, "matches", "stale"},
		{"A7 duplicate request ID", func() Input { return base(api, read(record(200, ""), record(200, ""))) },
			adminapi.DiagnosisAmbiguous, "matches", "unknown"},
		{"A20 same ID on another host", func() Input {
			r := record(200, "")
			r.Host = "other.example"
			return base(api, read(r))
		}, adminapi.DiagnosisAmbiguous, "matches", "unknown"},
		{"method mismatch", func() Input {
			r := record(200, "")
			r.Method = "POST"
			return base(api, read(r))
		}, adminapi.DiagnosisAmbiguous, "matches", "unknown"},
		{"path mismatch", func() Input {
			r := record(200, "")
			r.Path = "/apix"
			return base(api, read(r))
		}, adminapi.DiagnosisAmbiguous, "matches", "unknown"},
		{"G8 several listeners accept the host", func() Input {
			in := base(api, read(record(200, "")))
			in.HostListeners = []string{"127.0.0.1:18081", "127.0.0.1:18084"}
			return in
		}, adminapi.DiagnosisAmbiguous, "matches", "unknown"},
		{"A8 record without status", func() Input { return base(api, read(record(0, ""))) },
			adminapi.DiagnosisMalformed, "matches", "unknown"},
		{"A27 no route simulated, with record", func() Input {
			in := base(api, read(record(200, "")))
			in.Simulation = Simulation{Problem: "No server block accepts this host."}
			return in
		}, adminapi.DiagnosisMalformed, "unknown", "unknown"},
		{"A27 no route simulated, no record", func() Input {
			in := base(api, read())
			in.Simulation = Simulation{Problem: "No location matches this path."}
			return in
		}, adminapi.DiagnosisMalformed, "unknown", "unknown"},
		{"tail unreadable", func() Input { return base(api, Observation{State: ObservationUnreadable}) },
			adminapi.DiagnosisMalformed, "matches", "unknown"},
		{"A9 access log disabled", func() Input { return base(api, Observation{State: ObservationDisabled}) },
			adminapi.DiagnosisObservationUnavailable, "matches", "unknown"},
		{"A10 wrong target", func() Input {
			in := base(api, read(record(200, "")))
			in.Expected = &adminapi.DiagnosisTarget{ServingVersion: "ev1:other"}
			return in
		}, adminapi.DiagnosisTargetMismatch, "matches", "unknown"},
		{"A11 missing observability:read", func() Input { return base(portal, Observation{State: ObservationDenied}) },
			adminapi.DiagnosisPermissionDenied, "differs", "unknown"},
		{"A14 limit", func() Input { return base(api, Observation{State: ObservationLimit, Limit: "concurrency"}) },
			adminapi.DiagnosisLimitReached, "matches", "unknown"},
		{"A24 no request reference", func() Input {
			in := base(portal, Observation{State: ObservationNotRequested})
			in.Scope.RequestID = ""
			in.FreshRequestID = "diag-fresh"
			return in
		}, adminapi.DiagnosisObservationUnavailable, "differs", "unknown"},
		{"no intended target", func() Input {
			in := base(api, read(record(200, "")))
			in.Scope.IntendedTarget = ""
			return in
		}, adminapi.DiagnosisTargetUnattributed, "unknown", "current"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := Diagnose(c.in())
			if d.Code != c.code || d.Simulation.Intent != c.intent || d.Freshness.State != c.fresh {
				t.Fatalf("got code=%s intent=%s freshness=%s, want %s %s %s\n%s",
					d.Code, d.Simulation.Intent, d.Freshness.State, c.code, c.intent, c.fresh, d.Summary)
			}
			assertInvariants(t, d)
		})
	}
}

// assertInvariants checks properties every finding must hold in this pilot.
func assertInvariants(t *testing.T, d adminapi.Diagnosis) {
	t.Helper()
	if d.Schema != adminapi.DiagnosisSchemaV1 || d.Provenance.Producer != "jul" || d.Provenance.Provider != "not_used" {
		t.Fatalf("schema/provenance: %+v %+v", d.Schema, d.Provenance)
	}
	// Only recorded attempts conclude anything; without them nothing may be.
	attempts := 0
	for _, ev := range d.Evidence {
		if ev.Fact == "attempt" {
			attempts++
		}
	}
	if d.Conclusion != adminapi.ConclusionUnknown && (d.Attribution != adminapi.AttributionObserved || attempts == 0) {
		t.Fatalf("conclusion=%s attribution=%s attempts=%d", d.Conclusion, d.Attribution, attempts)
	}
	if (d.Attribution == adminapi.AttributionObserved) != (attempts > 0 && !strings.Contains(d.Summary, "more not recorded")) && d.Code != adminapi.DiagnosisPermissionDenied {
		t.Fatalf("attribution=%s with %d attempt facts", d.Attribution, attempts)
	}
	if d.Summary == "" || d.NextCheck.Confirm == "" || len(d.NextCheck.Jul) == 0 {
		t.Fatalf("finding without a native next check: %+v", d.NextCheck)
	}
	// A28: next checks name only status and access-log reads, never the route
	// tester, config:write or an unshipped command.
	for _, c := range d.NextCheck.Jul {
		if c.Permission != PermStatusRead && c.Permission != PermObservabilityRead {
			t.Fatalf("next check needs %s", c.Permission)
		}
	}
	text := strings.ToLower(d.Summary + d.NextCheck.Confirm + d.NextCheck.Request)
	for _, banned := range []string{"route tester", "routes/test", "config:write", "jul routes", "unchanged since"} {
		if strings.Contains(text, banned) {
			t.Fatalf("finding names %q: %s", banned, text)
		}
	}
	for _, ev := range d.Evidence {
		if ev.Type == "observed" && ev.Selected != nil {
			t.Fatalf("observed evidence names a target: %+v", ev)
		}
	}
}

func TestDiagnoseSummariesAndChecks(t *testing.T) {
	d := Diagnose(base(portal, read(record(200, ""))))
	for _, want := range []string{"diag-1 returned 200", "exact location /api/", "proxies to " + portal, "not the intended target " + api} {
		if !strings.Contains(d.Summary, want) {
			t.Errorf("A1 summary %q lacks %q", d.Summary, want)
		}
	}
	if !strings.Contains(d.NextCheck.Confirm, portal+"'s own log for X-Request-ID diag-1") {
		t.Errorf("A1 confirm: %q", d.NextCheck.Confirm)
	}

	d = Diagnose(base(api, read(record(502, "upstream_connect_failed"))))
	if !strings.Contains(d.Summary, "upstream error upstream_connect_failed") || !strings.Contains(d.NextCheck.Confirm, "whether "+api+" accepts connections") {
		t.Errorf("A2: %q / %q", d.Summary, d.NextCheck.Confirm)
	}
	if ev := d.Evidence[1]; ev.Status != 502 || ev.UpstreamReason != "upstream_connect_failed" || ev.Selected != nil {
		t.Errorf("A2 observed evidence: %+v", ev)
	}

	in := base(portal, Observation{State: ObservationNotRequested})
	in.Scope.RequestID = ""
	in.FreshRequestID = "diag-fresh"
	d = Diagnose(in)
	want := "curl -sS -o /dev/null -w '%{http_code}\\n' -H 'Host: 127.0.0.1:18081' -H 'X-Request-ID: diag-fresh' -- 'http://127.0.0.1:18081/api/'"
	if d.NextCheck.Request != want {
		t.Errorf("A24 request:\n got %s\nwant %s", d.NextCheck.Request, want)
	}

	d = Diagnose(base(api, Observation{State: ObservationDisabled}))
	if !strings.Contains(d.Summary, AccessLogEnabledField) || d.NextCheck.Docs != DocsAccessLog {
		t.Errorf("A9 must name the config field: %q %q", d.Summary, d.NextCheck.Docs)
	}

	d = Diagnose(base(api, Observation{State: ObservationRead, Full: true}))
	if len(d.Limitations) != 2 || !strings.Contains(d.Limitations[1], "evicted") {
		t.Errorf("a full tail must report possible eviction: %v", d.Limitations)
	}

	in = base(api, read(record(200, "")))
	in.Expected = &adminapi.DiagnosisTarget{BootID: "boot-other"}
	d = Diagnose(in)
	if len(d.Evidence) != 0 || !strings.Contains(d.Summary, "No evidence was read") {
		t.Errorf("A10 must read nothing: %+v", d)
	}

	d = Diagnose(base(portal, Observation{State: ObservationDenied}))
	if d.Evidence[0].Selected == nil || d.Evidence[0].Selected.Target != portal {
		t.Errorf("A11 must still show the simulation: %+v", d.Evidence)
	}
}

func TestCopyableRequestForms(t *testing.T) {
	in := base(api, read())
	in.Scope.Method = "POST"
	if got := Diagnose(in).NextCheck.Request; got != "" {
		t.Errorf("POST must not get a copyable request: %s", got)
	}
	in = base(api, read())
	in.Scope.Method = "HEAD"
	in.Scope.Host = "app.example.test"
	in.Simulation.Scheme = "https"
	in.Simulation.Selected.Listen = "[::]:8443"
	if got := Diagnose(in).NextCheck.Request; !strings.Contains(got, "curl -sS -I") || !strings.Contains(got, "'https://app.example.test/api/'") ||
		!strings.Contains(got, "--connect-to '::127.0.0.1:8443'") || !strings.Contains(got, "diag-<unique>") {
		t.Errorf("HEAD request: %s", got)
	}
	for listen, want := range map[string]string{"0.0.0.0:80": "127.0.0.1:80", "[::1]:81": "[::1]:81", "unix": "", "h:0": "", "${env:L}:80": "", "a'b:80": ""} {
		if got, _ := dialAddress(listen); got != want {
			t.Errorf("dialAddress(%s) = %s, want %s", listen, got, want)
		}
	}
}

func TestCopyableHTTPSRequestVerifiesHostname(t *testing.T) {
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("curl is not installed")
	}
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{
		Subject:      pkix.Name{CommonName: "Diagnose TLS test"},
		SerialNumber: big.NewInt(1), DNSNames: []string{"app.example.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &private.PublicKey, private)
	if err != nil {
		t.Fatal(err)
	}
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	type request struct{ host, sni string }
	requests := make(chan request, 2)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- request{r.Host, r.TLS.ServerName}
		w.WriteHeader(http.StatusNoContent)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: private}}}
	srv.StartTLS()
	defer srv.Close()
	for _, host := range []string{"app.example.test", "app.example.test:9443", "wrong.example.test"} {
		t.Run(host, func(t *testing.T) {
			in := base(api, read())
			in.Scope.Host = host
			in.Simulation.Scheme = "https"
			in.Simulation.Selected.Listen = srv.Listener.Addr().String()
			command := Diagnose(in).NextCheck.Request
			args := shellWords(t, strings.TrimPrefix(command, "curl "))
			if args == nil {
				t.Skip("POSIX shell is not available")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, curl, append([]string{"-q", "--cacert", caFile}, args...)...)
			cmd.Env = append(os.Environ(),
				"HTTPS_PROXY=http://127.0.0.1:1", "ALL_PROXY=http://127.0.0.1:1", "NO_PROXY=")
			out, err := cmd.CombinedOutput()
			if host == "wrong.example.test" {
				if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 60 {
					t.Fatalf("hostname mismatch must fail verification: err=%v output=%s", err, out)
				}
				return
			}
			if err != nil || strings.TrimSpace(string(out)) != "204" {
				t.Fatalf("generated request failed: %s\nerr=%v output=%s", command, err, out)
			}
			select {
			case got := <-requests:
				if got.host != host || got.sni != "app.example.test" {
					t.Fatalf("request host/SNI = %+v, want host=%q SNI=app.example.test", got, host)
				}
			default:
				t.Fatal("selected listener received no request")
			}
		})
	}
}

// TestCopyableRequestIsShellSafe feeds hostile request fields through the
// copyable command and checks that a POSIX shell reads each back as one
// literal argument, or that no command is offered at all.
func TestCopyableRequestIsShellSafe(t *testing.T) {
	for _, host := range []string{"h'; touch /tmp/pwned; '", "h$(id)", "h`id`:80", "h:80'", "[::1", "[nothost]:80", "h:99999"} {
		in := base(api, read())
		in.Scope.Host = host
		if got := Diagnose(in).NextCheck.Request; got != "" {
			t.Errorf("host %q must not yield a command: %s", host, got)
		}
	}
	in := base(api, read())
	in.Scope.Path = "/a'b/$(id)/`x`;&|"
	in.FreshRequestID = "diag-1"
	got := Diagnose(in).NextCheck.Request
	want := []string{"-sS", "-o", "/dev/null", "-w", `%{http_code}\n`, "-H", "Host: 127.0.0.1:18081", "-H", "X-Request-ID: diag-1", "--",
		"http://127.0.0.1:18081/a%27b/$%28id%29/%60x%60;&%7C"}
	if args := shellWords(t, strings.TrimPrefix(got, "curl ")); args != nil && strings.Join(args, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("the shell reads %q from %s", args, got)
	}
	if args := shellWords(t, shellQuote("a'b $(id) `x`")); args != nil && (len(args) != 1 || args[0] != "a'b $(id) `x`") {
		t.Errorf("shellQuote: %q", args)
	}
	for _, h := range []string{"example.com", "example.com:8080", "[::1]:80", "[::1]", "10.0.0.1"} {
		in := base(api, read())
		in.Scope.Host = h
		if Diagnose(in).NextCheck.Request == "" {
			t.Errorf("valid host %q got no command", h)
		}
	}
	if shellQuote("") != "''" || shellQuote("/dev/null") != "/dev/null" {
		t.Error("shellQuote edge cases")
	}
}

// shellWords has /bin/sh split words exactly as an operator's shell would,
// returning nil where no POSIX shell is available.
func shellWords(t *testing.T, words string) []string {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil || runtime.GOOS == "windows" {
		return nil
	}
	out, err := exec.Command("sh", "-c", `eval "set -- $1"; for a in "$@"; do printf '%s\0' "$a"; done`, "sh", words).Output()
	if err != nil {
		t.Fatalf("sh: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

func TestIndeterminateAndInexactCorrelation(t *testing.T) {
	in := base(api, read(record(200, "")))
	in.Simulation = Simulation{Indeterminate: []string{"exact location /api/ match.headers"}, Problem: "depends on headers"}
	d := Diagnose(in)
	if d.Code != adminapi.DiagnosisRouteIndeterminate || d.Simulation.Intent != "unknown" || !strings.Contains(d.Summary, "match.headers") || d.NextCheck.Docs != DocsPredicates {
		t.Fatalf("indeterminate: %+v", d)
	}
	assertInvariants(t, d)

	in = base(api, read(record(200, "")))
	in.Key.Inexact = "the tail records the path as /api/:id, a redacted or shortened form that other paths share"
	d = Diagnose(in)
	if d.Code != adminapi.DiagnosisAmbiguous || !strings.Contains(d.Summary, "other paths share") {
		t.Fatalf("inexact key: %+v", d)
	}
	assertInvariants(t, d)
}

func TestDescribeSelection(t *testing.T) {
	for action, want := range map[string]string{
		"proxy": "proxies to x", "redirect": "redirects to x", "static": "serves files from x", "return": "(return x)",
	} {
		sel := &adminapi.DiagnosisSelection{MatchType: "prefix", Match: "/", Listen: ":80", Action: action, Target: "x"}
		if got := describeSelection(sel); !strings.HasSuffix(got, want) {
			t.Errorf("%s: %s", action, got)
		}
	}
	sel := &adminapi.DiagnosisSelection{MatchType: "prefix", Match: "/", Listen: ":80", Action: "proxy", Target: "http://pool", Upstream: "pool"}
	if got := describeSelection(sel); !strings.HasSuffix(got, "proxies to upstream pool") || targetName(sel) != "upstream pool" {
		t.Errorf("pool: %s", got)
	}
	if got := describeSelection(&adminapi.DiagnosisSelection{Action: "deny"}); !strings.HasSuffix(got, "(deny)") {
		t.Errorf("deny: %s", got)
	}
	if targetName(&adminapi.DiagnosisSelection{}) != "the selected location" {
		t.Error("empty target name")
	}
	in := base("", read())
	in.Simulation.Selected.Upstream = "api-pool"
	in.Scope.IntendedTarget = "api-pool"
	if intent(in) != "matches" {
		t.Error("an upstream name must match the intended target")
	}
	in.Simulation.Selected.Target = "http://api-pool?REDACTED"
	in.Simulation.TargetRedacted = true
	in.Scope.IntendedTarget = "http://api-pool?token=value"
	if got := intent(in); got != "unknown" {
		t.Errorf("redacted target intent = %q, want unknown", got)
	}
	in.Scope.IntendedTarget = "api-pool"
	if got := intent(in); got != "matches" {
		t.Errorf("known pool name intent = %q, want matches", got)
	}
}

func TestIntentWithUnresolvedTarget(t *testing.T) {
	cases := []struct {
		name, target, upstream, intended, want string
	}{
		{"environment reference", "${env:TARGET}", "", "http://127.0.0.1:8080", "unknown"},
		{"embedded file reference", "http://${file:/target}:8080", "", "http://127.0.0.1:8080", "unknown"},
		{"reference supplied as intent", "${env:TARGET}", "", "${env:TARGET}", "unknown"},
		{"known pool with unresolved path", "http://api/${env:PATH}", "api", "api", "matches"},
		{"literal target matches", "http://127.0.0.1:8080", "", "http://127.0.0.1:8080", "matches"},
		{"literal target differs", "http://127.0.0.1:8080", "", "http://127.0.0.1:8081", "differs"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := base("", read())
			in.Simulation.Selected.Target = tc.target
			in.Simulation.Selected.Upstream = tc.upstream
			in.Scope.IntendedTarget = tc.intended
			if got := intent(in); got != tc.want {
				t.Errorf("intent = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCurrency(t *testing.T) {
	cases := []struct {
		recorded, live adminapi.DiagnosisTarget
		want           string
	}{
		{live, live, "current"},
		{live, adminapi.DiagnosisTarget{ServingVersion: "ev1:new", BootID: "boot-live"}, "superseded"},
		{live, adminapi.DiagnosisTarget{ServingVersion: "ev1:live", BootID: "boot-new"}, "superseded"},
		{adminapi.DiagnosisTarget{ServingVersion: "ev1:live"}, live, "unknown"},
		{live, adminapi.DiagnosisTarget{BootID: "boot-live"}, "unknown"},
	}
	for _, c := range cases {
		if got := Currency(c.recorded, c.live); got != c.want {
			t.Errorf("Currency(%+v, %+v) = %s, want %s", c.recorded, c.live, got, c.want)
		}
	}
	if describeTarget(adminapi.DiagnosisTarget{}) != "none" {
		t.Error("empty target")
	}
}

func TestAttributionStates(t *testing.T) {
	resp := func(n int, b string) adminapi.DiagnosisAttempt {
		return adminapi.DiagnosisAttempt{N: n, Backend: b, Outcome: adminapi.AttemptOutcomeResponse, Status: 200}
	}
	fail := func(n int, b string) adminapi.DiagnosisAttempt {
		return adminapi.DiagnosisAttempt{N: n, Backend: b, Outcome: "upstream_connect_failed"}
	}
	rec := func(total int, trunc bool, responder string, at ...adminapi.DiagnosisAttempt) Record {
		return Record{Generation: 1, AttemptsTotal: total, AttemptsTruncated: trunc, Responder: responder, Attempts: at}
	}
	cases := []struct {
		name, want, why string
		r               Record
	}{
		{"empty attempt evidence", adminapi.AttributionUnknown, "", rec(0, false, "")},
		{"retry", adminapi.AttributionObserved, "", rec(2, false, "b", fail(1, "a"), resp(2, "b"))},
		{"failed only", adminapi.AttributionObserved, "", rec(1, false, "", fail(1, "a"))},
		{"truncated", adminapi.AttributionUnknown, "", rec(5, true, "", fail(1, "a"))},
		{"truncated responder not listed", adminapi.AttributionUnknown, "", rec(5, true, "z", fail(1, "a"))},
		{"fewer counted than listed", adminapi.AttributionUnknown, "counts 1 attempts but lists 2", rec(1, false, "", fail(1, "a"), fail(2, "a"))},
		{"unflagged truncation", adminapi.AttributionUnknown, "counts 3 attempts but lists 1", rec(3, false, "", fail(1, "a"))},
		{"flag without truncation", adminapi.AttributionUnknown, "counts 1 attempts but lists 1", rec(1, true, "", fail(1, "a"))},
		{"out of order", adminapi.AttributionUnknown, "attempt 1 is out of order", rec(1, false, "", fail(2, "a"))},
		{"empty backend", adminapi.AttributionUnknown, "attempt 1 is out of order or incomplete", rec(1, false, "", fail(1, ""))},
		{"status on a failure", adminapi.AttributionUnknown, "attempt 1 states a status", rec(1, false, "", adminapi.DiagnosisAttempt{N: 1, Backend: "a", Outcome: "upstream_timeout", Status: 504})},
		{"response without status", adminapi.AttributionUnknown, "attempt 1 states a status", rec(1, false, "", adminapi.DiagnosisAttempt{N: 1, Backend: "a", Outcome: adminapi.AttemptOutcomeResponse})},
		{"unrecognized TLS category", adminapi.AttributionUnknown, "invalid TLS failure evidence", rec(1, false, "", adminapi.DiagnosisAttempt{N: 1, Backend: "a", Outcome: "upstream_connect_failed", TLSFailure: "untrusted raw error"})},
		{"TLS failure with response", adminapi.AttributionUnknown, "invalid TLS failure evidence", rec(1, false, "a", adminapi.DiagnosisAttempt{N: 1, Backend: "a", Outcome: adminapi.AttemptOutcomeResponse, Status: 200, TLSFailure: "hostname_mismatch"})},
		{"unrecognized no-attempt reason", adminapi.AttributionUnknown, "unrecognized no-attempt reason", Record{Generation: 1, UpstreamNotAttempted: "raw error"}},
		{"attempt contradicts no-attempt reason", adminapi.AttributionUnknown, "both a no-attempt reason and upstream attribution", Record{Generation: 1, UpstreamNotAttempted: middleware.UpstreamNotAttemptedAdmission, AttemptsTotal: 1, Attempts: []adminapi.DiagnosisAttempt{fail(1, "a")}}},
		{"responder without attempts", adminapi.AttributionUnknown, "without any attempt", rec(0, false, "a")},
		{"responder is not the last", adminapi.AttributionUnknown, "but the last attempt is b (response 200)", rec(2, false, "a", resp(1, "a"), resp(2, "b"))},
		{"responder after a failure", adminapi.AttributionUnknown, "but the last attempt is a (upstream_connect_failed)", rec(1, false, "a", fail(1, "a"))},
	}
	for _, tc := range cases {
		got, why := attribution(tc.r)
		if got != tc.want || (tc.why == "") != (why == "") || !strings.Contains(why, tc.why) {
			t.Errorf("%s: %s %q, want %s %q", tc.name, got, why, tc.want, tc.why)
		}
	}
	if h := describeHistory(rec(0, false, "")); !strings.Contains(h, "does not establish that no attempt occurred") {
		t.Errorf("empty history: %q", h)
	}
}

func TestDiagnoseExplicitNoAttemptEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, reason, listener, summary string
		want                            string
	}{
		{"no eligible backend", middleware.UpstreamNotAttemptedNoBackend, "127.0.0.1:18081", "no backend was eligible", adminapi.DiagnosisUpstreamErrorObserved},
		{"admission refusal", middleware.UpstreamNotAttemptedAdmission, "127.0.0.1:18081", "admission rejected", adminapi.DiagnosisUpstreamErrorObserved},
		{"missing evidence", "", "127.0.0.1:18081", "neither an attempt nor its absence", adminapi.DiagnosisTargetUnattributed},
		{"wrong listener", middleware.UpstreamNotAttemptedNoBackend, "", "neither an attempt nor its absence", adminapi.DiagnosisTargetUnattributed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := record(http.StatusServiceUnavailable, "upstream_unavailable")
			r.Generation, r.Listen, r.UpstreamNotAttempted = 1, tc.listener, tc.reason
			got := Diagnose(base(api, read(r)))
			if got.Code != tc.want || !strings.Contains(got.Summary, tc.summary) {
				t.Fatalf("finding = %+v, want %s and %q", got, tc.want, tc.summary)
			}
		})
	}
}

func TestDiagnoseNoAttemptEvidenceDoesNotClaimCachedResponseWasRefused(t *testing.T) {
	r := record(http.StatusOK, "upstream_unavailable")
	r.Generation, r.Listen, r.UpstreamNotAttempted = 1, "127.0.0.1:18081", middleware.UpstreamNotAttemptedNoBackend
	got := Diagnose(base(api, read(r)))
	if got.Code != adminapi.DiagnosisUpstreamErrorObserved || !strings.Contains(got.Summary, "returned 200") ||
		strings.Contains(got.Summary, "request was refused") {
		t.Fatalf("cached response finding = %+v", got)
	}
}

func TestDiagnoseAttributedTLSFailureWithoutUpstreamReason(t *testing.T) {
	r := record(http.StatusBadGateway, "")
	r.Generation, r.AttemptsTotal = 1, 1
	r.Attempts = []adminapi.DiagnosisAttempt{{
		N: 1, Backend: "backend:443", Outcome: "upstream_tls_identity", TLSFailure: "hostname_mismatch",
	}}
	in := base(api, read(r))
	in.Simulation.BackendsKnown = true
	in.Simulation.Backends = []string{"backend:443"}
	got := Diagnose(in)
	if got.Code != adminapi.DiagnosisUpstreamErrorObserved || got.Conclusion != adminapi.ConclusionObserved ||
		!strings.Contains(got.Summary, "backend TLS: hostname_mismatch") ||
		!strings.Contains(got.NextCheck.Confirm, "backend TLS policy") {
		t.Fatalf("TLS finding = %+v", got)
	}
}

// TestAttributedRecordWithoutBinding keeps an attributed record from a
// different generation stale even when its time falls inside this one.
func TestAttributedRecordWithoutBinding(t *testing.T) {
	r := record(200, "")
	r.Generation, r.AttemptsTotal, r.Responder = 3, 1, "127.0.0.1:18082"
	r.Attempts = []adminapi.DiagnosisAttempt{{N: 1, Backend: "127.0.0.1:18082", Outcome: adminapi.AttemptOutcomeResponse, Status: 200}}
	in := base(portal, read(r))
	in.Simulation.Generation = 4
	d := Diagnose(in)
	if d.Code != adminapi.DiagnosisStaleGeneration || d.Attribution != adminapi.AttributionObserved {
		t.Fatalf("got %s/%s: %s", d.Code, d.Attribution, d.Summary)
	}
	assertInvariants(t, d)
}

func TestRecordCorrelatesByTheClientPath(t *testing.T) {
	r := record(200, "")
	r.ClientPath, r.Path = "/api/", "/v2/"
	plain := Diagnose(base(api, read(record(200, ""))))
	d := Diagnose(base(api, read(r)))
	if d.Code != plain.Code || d.Code == adminapi.DiagnosisAmbiguous {
		t.Fatalf("a request sent to /api/ and rewritten: %s %q, want %s", d.Code, d.Summary, plain.Code)
	}
	if !slices.ContainsFunc(d.Evidence, func(ev adminapi.DiagnosisEvidence) bool {
		return ev.Source == "access_log.tail" && ev.Path == "/v2/" && strings.Contains(ev.Detail, "The client sent /api/")
	}) {
		t.Fatalf("the record evidence does not name the client path: %+v", d.Evidence)
	}

	r.ClientPath, r.Path = "/legacy/", "/api/"
	d = Diagnose(base(api, read(r)))
	if d.Code != adminapi.DiagnosisAmbiguous || !strings.Contains(d.Summary, "sent to /legacy/ (rewritten to /api/), not /api/") {
		t.Fatalf("a request sent to /legacy/ diagnosed as /api/: %s %q", d.Code, d.Summary)
	}
}
