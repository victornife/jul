// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package lifecycle

import (
	"reflect"
	"testing"

	"jul/internal/config"
)

func TestOutcomeExtractorsPreserveLocationOmittedVsEmptyAndOrderInsensitivity(t *testing.T) {
	base := func(poolRetry, poolCircuit []string, locRetry *[]string) *config.Config {
		return &config.Config{
			Upstreams: []config.UpstreamConfig{{
				Name:    "api",
				Servers: []config.UpstreamServer{{Address: "127.0.0.1:9001"}},
				Resilience: &config.ResilienceConfig{
					RetryOn:   poolRetry,
					CircuitOn: poolCircuit,
				},
			}},
			Servers: []config.ServerConfig{{
				Listen: "127.0.0.1:8080",
				Locations: []config.LocationConfig{{
					Match:      config.MatchConfig{Type: "prefix", Path: "/"},
					ProxyPass:  "http://api",
					Resilience: &config.LocationResilienceConfig{RetryOn: locRetry},
				}},
			}},
		}
	}

	// Pool omission and pool [] have identical disable semantics.
	pNil := base(nil, nil, nil)
	pEmpty := base([]string{}, []string{}, nil)
	if v1, _ := EffectiveValue(pNil, "upstreams.*.resilience.retry_on"); !reflect.DeepEqual(v1, func() any { v, _ := EffectiveValue(pEmpty, "upstreams.*.resilience.retry_on"); return v }()) {
		t.Fatalf("pool nil vs [] differed: %v", v1)
	}
	if v1, _ := EffectiveValue(pNil, "upstreams.*.resilience.circuit_on"); !reflect.DeepEqual(v1, func() any { v, _ := EffectiveValue(pEmpty, "upstreams.*.resilience.circuit_on"); return v }()) {
		t.Fatalf("pool circuit_on nil vs [] differed: %v", v1)
	}

	// Order-insensitive set semantics at both scopes.
	orderA := base([]string{"http_503", "http_429"}, []string{"http_504", "http_500"}, &[]string{"http_503", "http_502"})
	orderB := base([]string{"http_429", "http_503"}, []string{"http_500", "http_504"}, &[]string{"http_502", "http_503"})
	for _, path := range []string{
		"upstreams.*.resilience.retry_on",
		"upstreams.*.resilience.circuit_on",
		"servers.*.locations.*.resilience.retry_on",
	} {
		va, _ := EffectiveValue(orderA, path)
		vb, _ := EffectiveValue(orderB, path)
		if !reflect.DeepEqual(va, vb) {
			t.Fatalf("%s is order-sensitive: %v != %v", path, va, vb)
		}
	}

	// Location omitted (inherit) vs explicit [] (disable) must NOT compare equal.
	empty := []string{}
	locInherit := base([]string{"http_503"}, nil, nil)
	locDisable := base([]string{"http_503"}, nil, &empty)
	vInh, _ := EffectiveValue(locInherit, "servers.*.locations.*.resilience.retry_on")
	vDis, _ := EffectiveValue(locDisable, "servers.*.locations.*.resilience.retry_on")
	if reflect.DeepEqual(vInh, vDis) {
		t.Fatalf("location omitted vs explicit [] collapsed to equal value: %#v", vInh)
	}
}
