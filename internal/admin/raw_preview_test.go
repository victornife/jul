// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"jul/internal/config"
	"jul/internal/lifecycle"
)

func TestIssue81RawCachePreviewIsRestartOnlyAndValueFree(t *testing.T) {
	beforeRaw := []byte(`
[cache]
enabled = true
memory_max_size = "64m"
disk_path = "/tmp/jul-cache"
disk_max_size = "2g"
default_ttl = "1m"
stale_while_revalidate = "10s"
stale_if_error = "20s"

[[servers]]
listen = "127.0.0.1:8080"
[[servers.locations]]
root = "."
[servers.locations.match]
type = "prefix"
path = "/"
`)
	candidateRaw := []byte(`
[cache]
enabled = true
memory_max_size = "64m"
disk_path = "/tmp/jul-cache-2"
disk_max_size = "2g"
default_ttl = "1m"
stale_while_revalidate = "10s"
stale_if_error = "20s"

[[servers]]
listen = "127.0.0.1:8080"
[[servers.locations]]
root = "."
[servers.locations.match]
type = "prefix"
path = "/"
`)
	before, err := config.Parse(beforeRaw)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := previewRawCandidate(
		context.Background(),
		before,
		nil,
		lifecycle.Live{BoundHTTPAddrs: []string{"127.0.0.1:8080"}},
		"base-a",
		candidateRaw,
	)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if preview.BaseVersion != "base-a" {
		t.Fatalf("base=%q", preview.BaseVersion)
	}
	if preview.Lifecycle.CanApplyHot {
		t.Fatal("cache preview unexpectedly permits hot apply")
	}
	if !preview.Lifecycle.CanStageRestart {
		t.Fatal("cache preview does not permit stage_restart")
	}
	found := false
	for _, path := range preview.Lifecycle.RestartRequired {
		if path == "cache.disk_path" {
			found = true
		}
	}
	if !found {
		t.Fatalf("restart paths=%v", preview.Lifecycle.RestartRequired)
	}
}

func TestRawPreviewReportsRouteOrderChange(t *testing.T) {
	before := config.ProxyTarget("127.0.0.1:9001", "127.0.0.1:8080")
	before.Servers[0].Locations = []config.LocationConfig{
		{Match: config.MatchConfig{Type: "regex", Path: "^/"}, Return: 200},
		{Match: config.MatchConfig{Type: "regex", Path: "^/private/"}, Return: 403},
	}
	after, err := before.Clone()
	if err != nil {
		t.Fatal(err)
	}
	after.Servers[0].Locations[0], after.Servers[0].Locations[1] =
		after.Servers[0].Locations[1], after.Servers[0].Locations[0]
	raw, err := config.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := previewRawCandidate(context.Background(), before, nil,
		lifecycle.Live{BoundHTTPAddrs: []string{"127.0.0.1:8080"}}, "base", raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Lifecycle.Changes) == 0 || len(preview.Diff.Affected) == 0 {
		t.Fatalf("preview missed route order change: lifecycle=%+v diff=%+v", preview.Lifecycle, preview.Diff)
	}
}

func TestRawPreviewRejectsHopByHopQuotaPrincipalHeader(t *testing.T) {
	before := config.ProxyTarget("127.0.0.1:9001", "127.0.0.1:8080")
	before.Servers[0].Locations[0].Auth = &config.AuthConfig{
		ForwardAuth:    &config.ForwardAuthConfig{URL: "http://127.0.0.1:9002/auth"},
		QuotaPrincipal: &config.AuthQuotaPrincipalConfig{Domain: "services", ResponseHeader: "X-Quota-User"},
	}
	after, err := before.Clone()
	if err != nil {
		t.Fatal(err)
	}
	after.Servers[0].Locations[0].Auth.QuotaPrincipal.ResponseHeader = "Keep-Alive"
	raw, err := config.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := previewRawCandidate(context.Background(), before, nil,
		lifecycle.Live{BoundHTTPAddrs: []string{"127.0.0.1:8080"}}, "base", raw)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Valid || len(preview.ValidationErrors) == 0 {
		t.Fatalf("managed preview accepted hop-by-hop quota identity header: %+v", preview)
	}
}

func TestIssue81RawValidationErrorsDoNotEchoCandidateValues(t *testing.T) {
	const marker = "ISSUE81_SECRET_VALUE_MUST_NOT_ESCAPE"
	issues := secretSafeRawValidationErrors(errors.New("rate_limit.key: invalid value " + marker))
	encoded, err := json.Marshal(issues)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), marker) {
		t.Fatalf("validation response leaked configured value: %s", encoded)
	}
	if len(issues) == 0 || issues[0].Summary == "" || issues[0].Detail == "" {
		t.Fatalf("secret-safe validation response lost usable UX: %#v", issues)
	}
}

func TestSafeValidationDoesNotTreatSecretAsPath(t *testing.T) {
	for _, secret := range []string{"credentialCanary[123]", "x[1]"} {
		t.Run(secret, func(t *testing.T) {
			issues := secretSafeRawValidationErrors(errors.New("invalid value\n" + secret + ": invalid"))
			encoded, err := json.Marshal(issues)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(encoded), secret) {
				t.Fatal("validation response disclosed a secret as a path")
			}
		})
	}
}

func TestSecretSafeValidationError(t *testing.T) {
	if err := SecretSafeValidationError(nil); err != nil {
		t.Fatalf("nil error became %v", err)
	}

	err := errors.Join(
		errors.New("servers[0].tls.acme.domains[0]: invalid DNS-01 certificate name private-value"),
		errors.New("invalid value\nx[1]: another-private-value"),
	)
	safe := SecretSafeValidationError(err)
	if safe == nil {
		t.Fatal("invalid candidate lost its error")
	}
	for _, secret := range []string{"private-value", "x[1]"} {
		if strings.Contains(safe.Error(), secret) {
			t.Fatal("safe error disclosed a resolved value")
		}
	}
	for _, guidance := range []string{"A DNS-01 certificate name is invalid.", "The candidate value is invalid."} {
		if !strings.Contains(safe.Error(), guidance) {
			t.Fatalf("safe error omitted guidance %q", guidance)
		}
	}
}

func TestSafeValidationPreservesFixedClassification(t *testing.T) {
	const marker = "CONFIGURED_VALUE_MUST_NOT_ESCAPE"
	for _, test := range []struct {
		message string
		code    string
		path    string
	}{
		{"servers[0].client_address.trusted_proxies[0]: host bits in " + marker, "noncanonical_cidr", "config"},
		{"invalid proxy_pass " + marker, "bad_proxy_pass", "config"},
		{"requested encoder " + marker + " is not compiled in this build", "unsupported_build_capability", "config"},
		{"servers[0].locations[0]: invalid value " + marker, "candidate_validation", "config"},
	} {
		t.Run(test.code, func(t *testing.T) {
			issues := secretSafeRawValidationErrors(errors.New(test.message))
			if len(issues) != 1 || issues[0].Code != test.code || issues[0].Path != test.path {
				t.Fatalf("unexpected safe classification: %#v", issues)
			}
			encoded, err := json.Marshal(issues)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(encoded), marker) || issues[0].Summary == "" || issues[0].Detail == "" {
				t.Fatal("safe classification lost guidance or disclosed a configured value")
			}
		})
	}
}

func TestIssue81MalformedRawCandidateReturnsBoundedSentinel(t *testing.T) {
	before, err := config.Parse([]byte(`
[[servers]]
listen = "127.0.0.1:8080"
[[servers.locations]]
root = "."
[servers.locations.match]
type = "prefix"
path = "/"
`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = previewRawCandidate(
		context.Background(),
		before,
		nil,
		lifecycle.Live{},
		"base-a",
		[]byte("token = \"ISSUE81_SECRET\"\n["),
	)
	if !errors.Is(err, errRawCandidateSyntax) {
		t.Fatalf("error=%v want bounded raw syntax sentinel", err)
	}
	if strings.Contains(err.Error(), "ISSUE81_SECRET") {
		t.Fatalf("syntax error echoed raw candidate: %v", err)
	}
}
