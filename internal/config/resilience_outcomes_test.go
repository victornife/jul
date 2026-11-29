// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseAndRoundTripApplicationOutcomesOmittedVsEmpty(t *testing.T) {
	omittedTOML := `
[[upstreams]]
name = "api"
servers = ["127.0.0.1:9001"]
  [upstreams.resilience]
  retry_on   = ["http_503"]
  circuit_on = ["http_500", "http_503"]

[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/inherit/" }
  proxy_pass = "http://api"
    [servers.locations.resilience]
    retry_attempts = 2
`
	explicitEmptyTOML := `
[[upstreams]]
name = "api"
servers = ["127.0.0.1:9001"]
  [upstreams.resilience]
  retry_on   = ["http_503"]
  circuit_on = ["http_500", "http_503"]

[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/disable/" }
  proxy_pass = "http://api"
    [servers.locations.resilience]
    retry_attempts = 2
    retry_on = []
`
	overrideTOML := `
[[upstreams]]
name = "api"
servers = ["127.0.0.1:9001"]
  [upstreams.resilience]
  retry_on   = ["http_503"]
  circuit_on = ["http_500", "http_503"]

[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/override/" }
  proxy_pass = "http://api"
    [servers.locations.resilience]
    retry_on = ["http_502", "http_429"]
`

	cOmit, err := Parse([]byte(omittedTOML))
	if err != nil {
		t.Fatalf("Parse omitted: %v", err)
	}
	if err := Validate(cOmit); err != nil {
		t.Fatalf("Validate omitted: %v", err)
	}
	if cOmit.Servers[0].Locations[0].Resilience.RetryOn != nil {
		t.Fatalf("omitted location retry_on = %v, want nil", cOmit.Servers[0].Locations[0].Resilience.RetryOn)
	}

	cEmpty, err := Parse([]byte(explicitEmptyTOML))
	if err != nil {
		t.Fatalf("Parse explicit empty: %v", err)
	}
	if err := Validate(cEmpty); err != nil {
		t.Fatalf("Validate explicit empty: %v", err)
	}
	if got := cEmpty.Servers[0].Locations[0].Resilience.RetryOn; got == nil || len(*got) != 0 {
		t.Fatalf("explicit [] location retry_on = %v, want non-nil empty slice", got)
	}

	// Marshal + Parse round-trip must preserve the distinction between omitted
	// (nil -> inherit) and explicit [] (non-nil empty -> disable).
	rawOmit, err := Marshal(cOmit)
	if err != nil {
		t.Fatalf("Marshal omitted: %v", err)
	}
	rtOmit, err := Parse(rawOmit)
	if err != nil {
		t.Fatalf("re-parse omitted: %v", err)
	}
	if rtOmit.Servers[0].Locations[0].Resilience.RetryOn != nil {
		t.Fatalf("round-tripped omitted retry_on = %v, want nil\nTOML:\n%s", rtOmit.Servers[0].Locations[0].Resilience.RetryOn, rawOmit)
	}

	rawEmpty, err := Marshal(cEmpty)
	if err != nil {
		t.Fatalf("Marshal explicit empty: %v", err)
	}
	rtEmpty, err := Parse(rawEmpty)
	if err != nil {
		t.Fatalf("re-parse explicit empty: %v", err)
	}
	if got := rtEmpty.Servers[0].Locations[0].Resilience.RetryOn; got == nil || len(*got) != 0 {
		t.Fatalf("round-tripped explicit [] retry_on = %v, want non-nil empty slice\nTOML:\n%s", got, rawEmpty)
	}

	cOver, err := Parse([]byte(overrideTOML))
	if err != nil {
		t.Fatalf("ParseBytes override: %v", err)
	}
	if err := Validate(cOver); err != nil {
		t.Fatalf("Validate override: %v", err)
	}
	if got := cOver.Servers[0].Locations[0].Resilience.RetryOn; got == nil || len(*got) != 2 {
		t.Fatalf("override retry_on = %v, want 2 items", got)
	}
}

func TestLocationRejectsPoolScopedCircuitOnAndInvalidTokens(t *testing.T) {
	locCircuitTOML := `
[[upstreams]]
name = "api"
servers = ["127.0.0.1:9001"]
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  proxy_pass = "http://api"
    [servers.locations.resilience]
    circuit_on = ["http_503"]
`
	if _, err := Parse([]byte(locCircuitTOML)); err == nil || !strings.Contains(err.Error(), "circuit_on") {
		t.Fatalf("expected strict TOML parse to reject circuit_on at location scope, got: %v", err)
	}

	for _, tc := range []struct {
		name string
		toml string
	}{
		{
			name: "unknown pool retry_on token",
			toml: `
[[upstreams]]
name = "api"
servers = ["127.0.0.1:9001"]
  [upstreams.resilience]
  retry_on = ["http_404"]
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  proxy_pass = "http://api"`,
		},
		{
			name: "auth denial status rejected in circuit_on",
			toml: `
[[upstreams]]
name = "api"
servers = ["127.0.0.1:9001"]
  [upstreams.resilience]
  circuit_on = ["http_401"]
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  proxy_pass = "http://api"`,
		},
		{
			name: "duplicate location retry_on token",
			toml: `
[[upstreams]]
name = "api"
servers = ["127.0.0.1:9001"]
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/" }
  proxy_pass = "http://api"
    [servers.locations.resilience]
    retry_on = ["http_503", "http_503"]`,
		},
		{
			name: "non-proxy return 503 location rejects retry_on",
			toml: `
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/maintenance" }
  return = 503
    [servers.locations.resilience]
    retry_on = ["http_503"]`,
		},
		{
			name: "grpc passthrough location rejects retry_on",
			toml: `
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/grpc" }
  proxy_pass = "http://127.0.0.1:9001"
  grpc = true
    [servers.locations.resilience]
    retry_on = ["http_503"]`,
		},
		{
			name: "fastcgi_pass location rejects retry_on",
			toml: `
[[servers]]
listen = "127.0.0.1:8080"
  [[servers.locations]]
  match = { type = "prefix", path = "/php" }
  fastcgi_pass = "127.0.0.1:9000"
    [servers.locations.resilience]
    retry_on = []`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Parse([]byte(tc.toml))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if err := Validate(c); err == nil {
				t.Fatalf("Validate accepted invalid config for %s", tc.name)
			}
		})
	}
}

func TestRunnableApplicationOutcomesFixtureValidates(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "application-outcomes.toml"))
	if err != nil {
		t.Fatalf("ReadFile testdata/application-outcomes.toml: %v", err)
	}
	c, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse testdata/application-outcomes.toml: %v", err)
	}
	if err := Validate(c); err != nil {
		t.Fatalf("Validate testdata/application-outcomes.toml: %v", err)
	}
}
