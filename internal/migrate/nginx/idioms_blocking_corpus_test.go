// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build importer

package nginx

import (
	"strings"
	"testing"
)

// The original audit probe now translates cleanly with zero blocking findings:
// proxy_next_upstream error timeout http_503 maps to approximated location
// resilience.retry_on = ["http_503"], and send_timeout stays approximated.
func TestOriginalCommonIdiomProbe(t *testing.T) {
	src := `http {
 gzip on;gzip_types text/plain application/json;
 upstream media {server 127.0.0.1:18096;}
 server {listen 18080;client_max_body_size 50m;
 location /socket {proxy_pass http://media;proxy_http_version 1.1;proxy_set_header Upgrade $http_upgrade;proxy_set_header Connection upgrade;}
 location /events {proxy_pass http://media;proxy_buffering off;proxy_read_timeout 1h;}
 location /videos/ {proxy_pass http://media;proxy_next_upstream error timeout http_503;send_timeout 30s;expires 1h;}
 }}`
	a, rep := assessString(t, src)
	if !a.Summary.Ready {
		t.Fatalf("expected audit probe to be ready with #406 landed, got: %+v", a.Summary)
	}
	sawNextUpstream := false
	for _, r := range a.Results {
		if r.Class == AssessmentBlocking {
			t.Fatalf("unexpected blocker: %+v", r)
		}
		if r.Directive == "send_timeout" && r.Class != AssessmentApproximated {
			t.Fatal("timeout approximation lost")
		}
		if r.Directive == "proxy_next_upstream" {
			sawNextUpstream = true
			if r.Class != AssessmentApproximated || r.Code != "NGX_LOCATION_PROXY_NEXT_UPSTREAM" {
				t.Fatalf("unexpected proxy_next_upstream assessment: %+v", r)
			}
		}
	}
	if !sawNextUpstream {
		t.Fatal("missing proxy_next_upstream assessment result")
	}
	if len(rep.Skipped) != 0 {
		t.Fatalf("unexpected skipped directives: %+v", rep.Skipped)
	}
	tree, err := parseString(src)
	if err != nil {
		t.Fatalf("parseString: %v", err)
	}
	cfg, _ := Translate(tree, "fixture.conf")
	var videosRetryOn *[]string
	for _, loc := range cfg.Servers[0].Locations {
		if loc.Match.Path == "/videos/" && loc.Resilience != nil {
			videosRetryOn = loc.Resilience.RetryOn
		}
	}
	if videosRetryOn == nil || len(*videosRetryOn) != 1 || (*videosRetryOn)[0] != "http_503" {
		t.Fatalf("/videos/ retry_on = %v, want [http_503]", videosRetryOn)
	}
}

func TestProxyNextUpstreamUnsupportedVariantsStayBlocking(t *testing.T) {
	cases := []struct {
		name       string
		conf       string
		wantReason string
	}{
		{
			name:       "off disables transport failover",
			conf:       `http { server { listen 8080; location / { proxy_pass http://127.0.0.1:9000; proxy_next_upstream off; } } }`,
			wantReason: "disables transport error and timeout failover",
		},
		{
			name:       "non_idempotent unsafe methods",
			conf:       `http { server { listen 8080; location / { proxy_pass http://127.0.0.1:9000; proxy_next_upstream error timeout http_503 non_idempotent; } } }`,
			wantReason: "never retries unsafe POST or PATCH",
		},
		{
			name:       "http_404 outside closed vocabulary",
			conf:       `http { server { listen 8080; location / { proxy_pass http://127.0.0.1:9000; proxy_next_upstream error timeout http_404; } } }`,
			wantReason: "http_404",
		},
		{
			name:       "http_403 outside closed vocabulary",
			conf:       `http { server { listen 8080; location / { proxy_pass http://127.0.0.1:9000; proxy_next_upstream error timeout http_403; } } }`,
			wantReason: "http_403",
		},
		{
			name:       "missing timeout turns off timeout failover",
			conf:       `http { server { listen 8080; location / { proxy_pass http://127.0.0.1:9000; proxy_next_upstream error http_503; } } }`,
			wantReason: "omitting error or timeout",
		},
		{
			name:       "server scope inheritance not translated",
			conf:       `http { server { listen 8080; proxy_next_upstream error timeout http_503; location / { proxy_pass http://127.0.0.1:9000; } } }`,
			wantReason: "server-level proxy_next_upstream",
		},
		{
			name:       "empty proxy_next_upstream value",
			conf:       `http { server { listen 8080; location / { proxy_pass http://127.0.0.1:9000; proxy_next_upstream; } } }`,
			wantReason: "has no value",
		},
		{
			name:       "unknown proxy_next_upstream token",
			conf:       `http { server { listen 8080; location / { proxy_pass http://127.0.0.1:9000; proxy_next_upstream error timeout bogus_token; } } }`,
			wantReason: "bogus_token",
		},
		{
			name:       "non-proxy fastcgi_pass location rejects proxy_next_upstream",
			conf:       `http { server { listen 8080; location / { fastcgi_pass 127.0.0.1:9000; proxy_next_upstream error timeout http_503; } } }`,
			wantReason: "requires proxy_pass",
		},
		{
			name:       "grpc_pass alongside proxy_pass rejects proxy_next_upstream",
			conf:       `http { server { listen 8080; location / { proxy_pass http://127.0.0.1:9000; grpc_pass grpc://127.0.0.1:9001; proxy_next_upstream error timeout http_503; } } }`,
			wantReason: "requires proxy_pass",
		},
		{
			name:       "variable proxy_pass rejects proxy_next_upstream",
			conf:       `http { server { listen 8080; location / { proxy_pass http://$backend; proxy_next_upstream error timeout http_503; } } }`,
			wantReason: "requires proxy_pass",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, rep := assessString(t, tc.conf)
			if a.Summary.Ready {
				t.Fatalf("expected blocking assessment for %s, got ready: %+v", tc.name, a.Summary)
			}
			found := false
			for _, r := range a.Results {
				if r.Directive == "proxy_next_upstream" && r.Class == AssessmentBlocking && strings.Contains(r.Message, tc.wantReason) {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing expected blocking message %q in results %+v", tc.wantReason, a.Results)
			}
			if len(rep.Skipped) == 0 && !strings.Contains(tc.name, "server scope") {
				t.Fatalf("expected skipped directive in translation report, got %+v", rep)
			}
		})
	}

	// Transport-only `proxy_next_upstream error timeout;` translates to explicit `retry_on = []`.
	tree, err := parseString(`http { server { listen 8080; location / { proxy_pass http://127.0.0.1:9000; proxy_next_upstream error timeout; } } }`)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := Translate(tree, "transport-only.conf")
	got := cfg.Servers[0].Locations[0].Resilience.RetryOn
	if got == nil || len(*got) != 0 {
		t.Fatalf("error timeout retry_on = %v, want explicit []", got)
	}

	// Non-proxy location (`fastcgi_pass`) never populates HTTP location retry_on.
	fcgiTree, err := parseString(`http { server { listen 8080; location / { fastcgi_pass 127.0.0.1:9000; proxy_next_upstream error timeout http_503; } } }`)
	if err != nil {
		t.Fatal(err)
	}
	fcgiCfg, fcgiRep := Translate(fcgiTree, "fcgi.conf")
	if fcgiCfg.Servers[0].Locations[0].Resilience != nil || len(fcgiRep.Skipped) == 0 {
		t.Fatalf("fastcgi location unexpectedly populated Resilience=%+v skipped=%+v", fcgiCfg.Servers[0].Locations[0].Resilience, fcgiRep.Skipped)
	}

	// Coexisting location root + proxy_pass translates as HTTP proxy_pass and preserves proxy_next_upstream.
	rootProxyConf := `http { server { listen 8080; location / { root /var/www; proxy_pass http://127.0.0.1:9000; proxy_next_upstream error timeout http_503; } } }`
	aRP, _ := assessString(t, rootProxyConf)
	if !aRP.Summary.Ready {
		t.Fatalf("root + proxy_pass + proxy_next_upstream should be ready, got %+v", aRP.Results)
	}
	rpTree, err := parseString(rootProxyConf)
	if err != nil {
		t.Fatal(err)
	}
	rpCfg, _ := Translate(rpTree, "rp.conf")
	if got := rpCfg.Servers[0].Locations[0].Resilience.RetryOn; got == nil || len(*got) != 1 || (*got)[0] != "http_503" {
		t.Fatalf("root + proxy_pass retry_on = %v, want [http_503]", got)
	}

	// Post-loop Translate guard clears RetryOn if a location's ProxyPass resolved to empty/conflicting.
	conflictTree, err := parseString(`http { server { listen 8080; location / { proxy_pass http://127.0.0.1:9000; grpc_pass grpc://127.0.0.1:9001; proxy_next_upstream error timeout http_503; } } }`)
	if err != nil {
		t.Fatal(err)
	}
	conflictCfg, conflictRep := Translate(conflictTree, "conflict.conf")
	if conflictCfg.Servers[0].Locations[0].Resilience != nil || len(conflictRep.Skipped) == 0 {
		t.Fatalf("conflicting grpc_pass location kept Resilience=%+v skipped=%+v", conflictCfg.Servers[0].Locations[0].Resilience, conflictRep.Skipped)
	}
}
