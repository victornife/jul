// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"jul/internal/config"
	"jul/internal/rbac"
	"jul/internal/respwriter"
	"jul/internal/server"
)

func strPtrTest(s string) *string { return &s }

func TestLocationSharingTypedPatchOperations(t *testing.T) {
	baseCfg := func() *config.Config {
		return &config.Config{
			Global: config.GlobalConfig{ConfigAuthority: "managed"},
			Servers: []config.ServerConfig{{
				Listen:      "127.0.0.1:8080",
				ServerNames: []string{"app.example.com"},
				Locations: []config.LocationConfig{
					{
						RouteID: strPtrTest("dash"),
						Match:   config.MatchConfig{Type: "prefix", Path: "/dash"},
						Return:  200,
					},
					{
						Match:  config.MatchConfig{Type: "prefix", Path: "/idless"},
						Return: 200,
					},
					{
						RouteID: strPtrTest("${env:SECRET_ROUTE_ID}"),
						Match:   config.MatchConfig{Type: "prefix", Path: "/refid"},
						Return:  200,
					},
				},
			}},
		}
	}

	t.Run("refuses route without literal route_id before any side effect", func(t *testing.T) {
		cfg := baseCfg()
		_, err := applyPatch(cfg, patchRequest{
			Op:          "location_set_sharing",
			Listen:      "127.0.0.1:8080",
			ServerNames: []string{"app.example.com"},
			MatchType:   "prefix",
			Path:        "/idless",
			Sharing: &locationSharingPatch{
				Mode: "restricted",
			},
		})
		if err == nil || !strings.Contains(err.Error(), "no literal route_id") || !strings.Contains(err.Error(), "raw TOML") {
			t.Fatalf("expected refusal directing operator to raw TOML, got: %v", err)
		}
		if cfg.Servers[0].Locations[1].Sharing != nil || cfg.Servers[0].Locations[1].RouteID != nil {
			t.Fatal("failed patch must not mutate location or mint route_id")
		}

		// Also refuse when route_id is a secret reference.
		_, err = applyPatch(cfg, patchRequest{
			Op:          "location_set_sharing",
			Listen:      "127.0.0.1:8080",
			ServerNames: []string{"app.example.com"},
			MatchType:   "prefix",
			Path:        "/refid",
			Sharing: &locationSharingPatch{
				Mode: "restricted",
			},
		})
		if err == nil || !strings.Contains(err.Error(), "no literal route_id") {
			t.Fatalf("expected refusal for reference route_id, got: %v", err)
		}
	})

	t.Run("sets and clears sharing by route_id or coordinates and is repeatable", func(t *testing.T) {
		cfg := baseCfg()
		setOp := patchRequest{
			Op:      "location_set_sharing",
			RouteID: strPtrTest("dash"),
			Sharing: &locationSharingPatch{
				Mode:             "restricted",
				AudienceLabel:    strPtrTest("engineering"),
				ExternalEnforcer: strPtrTest("cloudflare-access:eng"),
			},
		}
		if !IsPatchOpRepeatable(setOp) || !IsPatchBatchRepeatable([]patchRequest{setOp}) {
			t.Fatal("location_set_sharing must be classified as repeatable")
		}
		if IsPatchBatchRepeatable(nil) || IsPatchBatchRepeatable([]patchRequest{{Op: "location_add"}}) {
			t.Fatal("location_add and empty batch must not be classified as repeatable")
		}

		if _, err := applyPatch(cfg, setOp); err != nil {
			t.Fatalf("applyPatch set: %v", err)
		}
		got := cfg.Servers[0].Locations[0].Sharing
		if got == nil || got.Mode != "restricted" || got.AudienceLabelValue() != "engineering" || got.ExternalEnforcerValue() != "cloudflare-access:eng" {
			t.Fatalf("unexpected Sharing after set: %+v", got)
		}

		// Repeating the exact same operation produces an identical configuration.
		raw1, _ := config.Marshal(cfg)
		if _, err := applyPatch(cfg, setOp); err != nil {
			t.Fatalf("repeat applyPatch set: %v", err)
		}
		raw2, _ := config.Marshal(cfg)
		if !bytes.Equal(raw1, raw2) {
			t.Fatal("repeating location_set_sharing must be a no-op")
		}

		// Clear via location_clear_sharing and repeat clear.
		clearOp := patchRequest{
			Op:      "location_clear_sharing",
			RouteID: strPtrTest("dash"),
		}
		if !IsPatchOpRepeatable(clearOp) {
			t.Fatal("location_clear_sharing must be repeatable")
		}
		if _, err := applyPatch(cfg, clearOp); err != nil {
			t.Fatalf("applyPatch clear: %v", err)
		}
		if cfg.Servers[0].Locations[0].Sharing != nil {
			t.Fatal("expected Sharing to be nil after clear")
		}
		if _, err := applyPatch(cfg, clearOp); err != nil {
			t.Fatalf("repeat applyPatch clear: %v", err)
		}

		// Set via coordinates + matching route_id, then clear via location_set_sharing with nil payload.
		if _, err := applyPatch(cfg, patchRequest{
			Op:          "location_set_sharing",
			Listen:      "127.0.0.1:8080",
			ServerNames: []string{"app.example.com"},
			MatchType:   "prefix",
			Path:        "/dash",
			RouteID:     strPtrTest("dash"),
			Sharing:     &locationSharingPatch{Mode: "preview"},
		}); err != nil {
			t.Fatalf("applyPatch by coordinates: %v", err)
		}
		if _, err := applyPatch(cfg, patchRequest{
			Op:      "location_set_sharing",
			RouteID: strPtrTest("dash"),
			Sharing: nil,
		}); err != nil {
			t.Fatalf("applyPatch nil sharing clear: %v", err)
		}
		if cfg.Servers[0].Locations[0].Sharing != nil {
			t.Fatal("expected nil sharing payload to clear block")
		}

		// Error cases: mismatched route_id, missing target, empty/invalid mode.
		for _, bad := range []patchRequest{
			{
				Op:          "location_set_sharing",
				Listen:      "127.0.0.1:8080",
				ServerNames: []string{"app.example.com"},
				MatchType:   "prefix",
				Path:        "/dash",
				RouteID:     strPtrTest("wrong-id"),
				Sharing:     &locationSharingPatch{Mode: "public"},
			},
			{
				Op:      "location_set_sharing",
				RouteID: strPtrTest("nonexistent"),
				Sharing: &locationSharingPatch{Mode: "public"},
			},
			{
				Op:      "location_set_sharing",
				Sharing: &locationSharingPatch{Mode: "public"},
			},
			{
				Op:      "location_set_sharing",
				RouteID: strPtrTest("dash"),
				Sharing: &locationSharingPatch{Mode: ""},
			},
			{
				Op:      "location_set_sharing",
				RouteID: strPtrTest("dash"),
				Sharing: &locationSharingPatch{Mode: "bogus"},
			},
		} {
			if _, err := applyPatch(cfg, bad); err == nil {
				t.Fatalf("expected error for invalid request %+v", bad)
			}
		}
	})

	t.Run("file_owned authority refuses patch apply with 409 config_authority_read_only", func(t *testing.T) {
		cfg := baseCfg()
		cfg.Global.ConfigAuthority = "file_owned"
		raw, _ := config.Marshal(cfg)
		ver := configVersion(raw)
		s := newTestServer(t, config.AdminConfig{}, Deps{
			LoadConfig:    func() (*config.Config, error) { return cfg.Clone() },
			ReadConfigRaw: func() ([]byte, error) { return raw, nil },
			Authority: func() ConfigAuthorityStatus {
				return ConfigAuthorityStatus{Mode: "file_owned", Source: "explicit", ConfigState: "file_owned_clean"}
			},
		})
		body, _ := json.Marshal(patchApplyRequest{
			BaseVersion: ver,
			Ops: []patchRequest{{
				Op:      "location_set_sharing",
				RouteID: strPtrTest("dash"),
				Sharing: &locationSharingPatch{Mode: "restricted"},
			}},
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/config/patch/apply", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		s.routes().ServeHTTP(rr, req)
		if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "config_authority_read_only") {
			t.Fatalf("status = %d, body = %s; want 409 config_authority_read_only", rr.Code, rr.Body.String())
		}
	})
}

func TestAudienceDeltaClassificationMatrix(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{}, Deps{})

	makeSingleLocConfig := func(srv config.ServerConfig, loc config.LocationConfig) *config.Config {
		if srv.Listen == "" {
			srv.Listen = "127.0.0.1:8080"
		}
		if loc.RouteID == nil {
			loc.RouteID = strPtrTest("app")
		}
		if loc.Match.Path == "" {
			loc.Match = config.MatchConfig{Type: "prefix", Path: "/"}
		}
		if loc.Return == 0 && loc.ProxyPass == "" && !loc.Deny {
			loc.Return = 200
		}
		srv.Locations = []config.LocationConfig{loc}
		return &config.Config{Servers: []config.ServerConfig{srv}}
	}

	classifySingle := func(t *testing.T, before, after *config.Config) SharingEntryDelta {
		t.Helper()
		rep := s.BuildSharingPlanReport(before, before, after, after, true, nil, true)
		if len(rep.Entries) == 0 {
			return SharingEntryDelta{Class: AudienceDeltaUnchanged}
		}
		return rep.Entries[0]
	}

	t.Run("metadata_only intent change vs mode widening acknowledgement", func(t *testing.T) {
		b := makeSingleLocConfig(config.ServerConfig{}, config.LocationConfig{
			Sharing: &config.SharingConfig{Mode: "restricted", AudienceLabel: strPtrTest("team-a")},
		})
		aNarrow := makeSingleLocConfig(config.ServerConfig{}, config.LocationConfig{
			Sharing: &config.SharingConfig{Mode: "private_network", AudienceLabel: strPtrTest("team-b")},
		})
		d1 := classifySingle(t, b, aNarrow)
		if d1.Class != AudienceDeltaMetadataOnly || d1.TriggersRetirement || d1.RequiresAcknowledgement {
			t.Fatalf("narrowing declared mode alone must be metadata_only without retirement or ack: %+v", d1)
		}

		aWide := makeSingleLocConfig(config.ServerConfig{}, config.LocationConfig{
			Sharing: &config.SharingConfig{Mode: "public"},
		})
		d2 := classifySingle(t, b, aWide)
		if d2.Class != AudienceDeltaMetadataOnly || d2.TriggersRetirement || !d2.RequiresAcknowledgement || !d2.DeclaredModeWidened {
			t.Fatalf("widening declared mode must be metadata_only with acknowledgement and no retirement: %+v", d2)
		}
	})

	t.Run("CIDR permitted set shrinkage, growth, removing last allow, and RR11 secret reference", func(t *testing.T) {
		bAllow := makeSingleLocConfig(config.ServerConfig{}, config.LocationConfig{
			Auth: &config.AuthConfig{Allow: []string{"10.0.0.0/8"}},
		})
		aNarrow := makeSingleLocConfig(config.ServerConfig{}, config.LocationConfig{
			Auth: &config.AuthConfig{Allow: []string{"10.1.0.0/16"}},
		})
		if got := classifySingle(t, bAllow, aNarrow); got.Class != AudienceDeltaNarrowed || !got.TriggersRetirement {
			t.Fatalf("subnet narrowing: got %+v, want narrowed", got)
		}
		if got := classifySingle(t, aNarrow, bAllow); got.Class != AudienceDeltaWidened || !got.RequiresAcknowledgement {
			t.Fatalf("subnet widening: got %+v, want widened", got)
		}

		// Removing the last allow entry leaves only deny, so the permitted set grows to all other addresses (widened).
		bAllowAndDeny := makeSingleLocConfig(config.ServerConfig{}, config.LocationConfig{
			Auth: &config.AuthConfig{Allow: []string{"10.0.0.0/8"}, Deny: []string{"10.0.0.1/32"}},
		})
		aOnlyDeny := makeSingleLocConfig(config.ServerConfig{}, config.LocationConfig{
			Auth: &config.AuthConfig{Deny: []string{"10.0.0.1/32"}},
		})
		if got := classifySingle(t, bAllowAndDeny, aOnlyDeny); got.Class != AudienceDeltaWidened {
			t.Fatalf("removing last allow entry must be widened, got %+v", got)
		}

		// Disjoint CIDR change -> uncertain.
		aDisjoint := makeSingleLocConfig(config.ServerConfig{}, config.LocationConfig{
			Auth: &config.AuthConfig{Allow: []string{"192.168.0.0/16"}},
		})
		if got := classifySingle(t, bAllow, aDisjoint); got.Class != AudienceDeltaUncertain {
			t.Fatalf("disjoint CIDR change must be uncertain, got %+v", got)
		}

		// RR11 secret-reference oracle protection: unchanged ${env:...} is unchanged;
		// comparing ${env:...} against any literal candidate is always uncertain regardless of resolved value.
		bRefRaw := makeSingleLocConfig(config.ServerConfig{}, config.LocationConfig{
			Auth: &config.AuthConfig{Allow: []string{"${env:OFFICE_CIDR}"}},
		})
		bRefEff1 := makeSingleLocConfig(config.ServerConfig{}, config.LocationConfig{
			Auth: &config.AuthConfig{Allow: []string{"10.1.2.3/32"}},
		})
		bRefEff2 := makeSingleLocConfig(config.ServerConfig{}, config.LocationConfig{
			Auth: &config.AuthConfig{Allow: []string{"203.0.113.9/32"}},
		})
		// Unchanged written reference -> unchanged.
		repUnchanged := s.BuildSharingPlanReport(bRefRaw, bRefEff1, bRefRaw, bRefEff1, true, nil, true)
		if len(repUnchanged.Entries) != 0 {
			t.Fatalf("unchanged ${env:...} reference must classify as unchanged, got %+v", repUnchanged.Entries)
		}
		// Candidate probing 0.0.0.0/1 against ${env:OFFICE_CIDR} must produce identical uncertain output for both resolved values!
		probeCand := makeSingleLocConfig(config.ServerConfig{}, config.LocationConfig{
			Auth: &config.AuthConfig{Allow: []string{"0.0.0.0/1"}},
		})
		repProbe1 := s.BuildSharingPlanReport(bRefRaw, bRefEff1, probeCand, probeCand, true, nil, true)
		repProbe2 := s.BuildSharingPlanReport(bRefRaw, bRefEff2, probeCand, probeCand, true, nil, true)
		if repProbe1.Entries[0].Class != AudienceDeltaUncertain || repProbe2.Entries[0].Class != AudienceDeltaUncertain {
			t.Fatalf("RR11 violation: secret reference comparison must be uncertain (%s vs %s)", repProbe1.Entries[0].Class, repProbe2.Entries[0].Class)
		}
	})

	t.Run("bind changes, credentials, client_auth, CORS, and WAF SD-14 rules", func(t *testing.T) {
		// Bind specific IPv4 -> 0.0.0.0 (same port) is widened; reverse is narrowed; loopback -> LAN is uncertain.
		bLoop := makeSingleLocConfig(config.ServerConfig{Listen: "127.0.0.1:8080"}, config.LocationConfig{})
		aWild := makeSingleLocConfig(config.ServerConfig{Listen: "0.0.0.0:8080"}, config.LocationConfig{})
		aLan := makeSingleLocConfig(config.ServerConfig{Listen: "192.168.1.10:8080"}, config.LocationConfig{})
		if got := classifySingle(t, bLoop, aWild); got.Class != AudienceDeltaWidened {
			t.Fatalf("127.0.0.1 -> 0.0.0.0 want widened, got %+v", got)
		}
		if got := classifySingle(t, aWild, bLoop); got.Class != AudienceDeltaNarrowed {
			t.Fatalf("0.0.0.0 -> 127.0.0.1 want narrowed, got %+v", got)
		}
		if got := classifySingle(t, bLoop, aLan); got.Class != AudienceDeltaUncertain {
			t.Fatalf("127.0.0.1 -> 192.168.1.10 want uncertain, got %+v", got)
		}

		// Credential added / removed / replaced.
		bOpen := makeSingleLocConfig(config.ServerConfig{}, config.LocationConfig{})
		aBasic := makeSingleLocConfig(config.ServerConfig{}, config.LocationConfig{
			Auth: &config.AuthConfig{Basic: &config.BasicAuthConfig{File: "/etc/htpasswd"}},
		})
		aJWT := makeSingleLocConfig(config.ServerConfig{}, config.LocationConfig{
			Auth: &config.AuthConfig{JWT: &config.JWTAuthConfig{JWKSURL: "https://idp.example/jwks"}},
		})
		if got := classifySingle(t, bOpen, aBasic); got.Class != AudienceDeltaNarrowed {
			t.Fatalf("adding Basic auth want narrowed, got %+v", got)
		}
		if got := classifySingle(t, aBasic, bOpen); got.Class != AudienceDeltaWidened {
			t.Fatalf("removing Basic auth want widened, got %+v", got)
		}
		if got := classifySingle(t, aBasic, aJWT); got.Class != AudienceDeltaUncertain {
			t.Fatalf("replacing Basic with JWT want uncertain, got %+v", got)
		}

		// client_auth: none <-> request is uncertain; request -> require is narrowed; require -> request (without require_client_cert) is widened.
		tlsSrv := func(mode string) config.ServerConfig {
			return config.ServerConfig{
				Listen: "127.0.0.1:8443",
				TLS: &config.TLSConfig{
					Enabled: true,
					Cert:    "c.pem",
					Key:     "k.pem",
					ClientAuth: &config.ClientAuthConfig{
						Mode:   mode,
						CAFile: "/etc/ca.pem",
					},
				},
			}
		}
		bNone := makeSingleLocConfig(tlsSrv("none"), config.LocationConfig{})
		bReq := makeSingleLocConfig(tlsSrv("request"), config.LocationConfig{})
		bMust := makeSingleLocConfig(tlsSrv("require"), config.LocationConfig{})
		if got := classifySingle(t, bNone, bReq); got.Class != AudienceDeltaUncertain {
			t.Fatalf("client_auth none -> request want uncertain, got %+v", got)
		}
		if got := classifySingle(t, bReq, bMust); got.Class != AudienceDeltaNarrowed {
			t.Fatalf("client_auth request -> require want narrowed, got %+v", got)
		}
		if got := classifySingle(t, bMust, bReq); got.Class != AudienceDeltaWidened {
			t.Fatalf("client_auth require -> request want widened, got %+v", got)
		}

		// CORS: adding origin or enabling credentials -> widened; removing origin -> narrowed.
		bCors := makeSingleLocConfig(config.ServerConfig{}, config.LocationConfig{
			CORS: &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://a.example"}},
		})
		aCorsWide := makeSingleLocConfig(config.ServerConfig{}, config.LocationConfig{
			CORS: &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://a.example", "https://b.example"}, AllowCredentials: true},
		})
		if got := classifySingle(t, bCors, aCorsWide); got.Class != AudienceDeltaWidened {
			t.Fatalf("CORS origin+credentials added want widened, got %+v", got)
		}
		if got := classifySingle(t, aCorsWide, bCors); got.Class != AudienceDeltaNarrowed {
			t.Fatalf("CORS origin+credentials removed want narrowed, got %+v", got)
		}

		// WAF SD-14: provably without ctl:ruleEngine vs with ctl:ruleEngine / directives_files.
		wafLoc := func(enabled bool, mode, inline string, files []string) *config.Config {
			return makeSingleLocConfig(config.ServerConfig{}, config.LocationConfig{
				WAF: &config.WAFConfig{
					Enabled:         enabled,
					Mode:            mode,
					InlineRules:     inline,
					DirectivesFiles: files,
				},
			})
		}
		wOff := wafLoc(false, "", `SecRule ARGS:x "@streq 1" "id:1,phase:1,deny"`, nil)
		wDetectNoCtl := wafLoc(true, "detect", `SecRule ARGS:x "@streq 1" "id:1,phase:1,deny"`, nil)
		wBlockNoCtl := wafLoc(true, "block", `SecRule ARGS:x "@streq 1" "id:1,phase:1,deny"`, nil)
		if got := classifySingle(t, wOff, wDetectNoCtl); got.Class != AudienceDeltaUnchanged {
			t.Fatalf("WAF without ctl: disabled -> detect want unchanged, got %+v", got)
		}
		if got := classifySingle(t, wDetectNoCtl, wBlockNoCtl); got.Class != AudienceDeltaNarrowed {
			t.Fatalf("WAF without ctl: detect -> block want narrowed, got %+v", got)
		}
		if got := classifySingle(t, wBlockNoCtl, wDetectNoCtl); got.Class != AudienceDeltaWidened {
			t.Fatalf("WAF without ctl: block -> detect want widened, got %+v", got)
		}

		// With ctl:ruleEngine or directives_files: disabled -> detect is narrowed; detect <-> block is uncertain.
		wOffCtl := wafLoc(false, "", "", []string{"/etc/waf/rules.conf"})
		wDetectCtl := wafLoc(true, "detect", "", []string{"/etc/waf/rules.conf"})
		wBlockCtl := wafLoc(true, "block", "", []string{"/etc/waf/rules.conf"})
		if got := classifySingle(t, wOffCtl, wDetectCtl); got.Class != AudienceDeltaNarrowed {
			t.Fatalf("WAF with rule files: disabled -> detect want narrowed, got %+v", got)
		}
		if got := classifySingle(t, wDetectCtl, wBlockCtl); got.Class != AudienceDeltaUncertain {
			t.Fatalf("WAF with rule files: detect -> block want uncertain, got %+v", got)
		}
	})

	t.Run("normative host-dispatch expansion marks overlapping and first-declared blocks only", func(t *testing.T) {
		before := &config.Config{
			Servers: []config.ServerConfig{
				{
					Name:        "first-block",
					Listen:      ":8080",
					ServerNames: []string{" *.example.com. "},
					Locations: []config.LocationConfig{{
						RouteID: strPtrTest("first-route"),
						Match:   config.MatchConfig{Type: "prefix", Path: "/"},
						Return:  200,
					}},
				},
				{
					Name:        "disjoint-block",
					Listen:      ":8080",
					ServerNames: []string{"unrelated.org"},
					Locations: []config.LocationConfig{{
						RouteID: strPtrTest("unrelated-route"),
						Match:   config.MatchConfig{Type: "prefix", Path: "/"},
						Return:  200,
					}},
				},
			},
		}
		after, _ := before.Clone()
		after.Servers = append(after.Servers, config.ServerConfig{
			Name:        "corp-block",
			Listen:      ":8080",
			ServerNames: []string{"*.corp.example.com"},
			Locations: []config.LocationConfig{{
				RouteID: strPtrTest("corp-route"),
				Match:   config.MatchConfig{Type: "prefix", Path: "/"},
				Return:  200,
			}},
		})

		rep := s.BuildSharingPlanReport(before, before, after, after, true, nil, true)
		byID := make(map[string]SharingEntryDelta)
		for _, e := range rep.Entries {
			byID[e.Ref.RouteID] = e
		}
		if d, ok := byID["first-route"]; !ok || d.Class != AudienceDeltaUncertain {
			t.Fatalf("first-route (overlapping *.example.com) must be marked uncertain, got %+v", byID)
		}
		if d, ok := byID["corp-route"]; !ok || d.Class != AudienceDeltaUncertain {
			t.Fatalf("added corp-route must be marked uncertain, got %+v", byID)
		}
		if _, ok := byID["unrelated-route"]; ok {
			t.Fatalf("disjoint unrelated.org block must not be marked affected, got %+v", byID["unrelated-route"])
		}
	})
}

func TestPostconditionProducerAndEvaluator(t *testing.T) {
	baseCfg := &config.Config{
		Global: config.GlobalConfig{ConfigAuthority: "managed"},
		Servers: []config.ServerConfig{{
			Listen:      "127.0.0.1:8080",
			ServerNames: []string{"app.example.com"},
			Locations: []config.LocationConfig{
				{
					RouteID: strPtrTest("dash"),
					Match:   config.MatchConfig{Type: "prefix", Path: "/dash"},
					Return:  200,
					Sharing: &config.SharingConfig{Mode: "preview"},
				},
				{
					Match:  config.MatchConfig{Type: "prefix", Path: "/pos-only"},
					Return: 200,
				},
			},
		}},
	}
	candCfg, _ := baseCfg.Clone()
	candCfg.Servers[0].Locations[0].Auth = &config.AuthConfig{
		Allow: []string{"127.0.0.1/32"},
		JWT:   &config.JWTAuthConfig{JWKSURL: "https://idp.example/jwks", Algorithms: []string{"RS256"}},
	}
	candCfg.Servers[0].Locations[0].Sharing = &config.SharingConfig{
		Mode:             "restricted",
		ExternalEnforcer: strPtrTest("cloudflare-access:dash"),
	}
	// Mutate the position-only route too so both route_id and position refs are tested.
	candCfg.Servers[0].Locations[1].Deny = true

	var currentServing *config.Config
	currentServing, _ = baseCfg.Clone()

	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig: func() (*config.Config, error) { return currentServing.Clone() },
		LiveSnapshot: func() server.LiveSnapshot {
			c, _ := currentServing.Clone()
			return server.LiveSnapshot{
				Generation:      1,
				RawConfig:       c,
				EffectiveConfig: c,
			}
		},
	})

	t.Run("S17-1 disclosure gate withholds postcondition without config:raw on raw plans and plugin_set", func(t *testing.T) {
		repNoRaw := s.BuildSharingPlanReport(baseCfg, baseCfg, candCfg, candCfg, true, nil, false)
		if repNoRaw.Postcondition == nil || repNoRaw.Postcondition.Status != "unavailable" || repNoRaw.Postcondition.UnavailableReason != "config_raw_required" {
			t.Fatalf("expected unavailable postcondition for raw plan without config:raw, got %+v", repNoRaw.Postcondition)
		}

		repPluginNoRaw := s.BuildSharingPlanReport(baseCfg, baseCfg, candCfg, candCfg, false, []patchRequest{{Op: "plugin_set", PluginName: "authz"}}, false)
		if repPluginNoRaw.Postcondition == nil || repPluginNoRaw.Postcondition.Status != "unavailable" {
			t.Fatalf("expected unavailable postcondition for plugin_set without config:raw, got %+v", repPluginNoRaw.Postcondition)
		}

		repTypedReadable := s.BuildSharingPlanReport(baseCfg, baseCfg, candCfg, candCfg, false, []patchRequest{{Op: "location_set_sharing", RouteID: strPtrTest("dash")}}, false)
		if repTypedReadable.Postcondition == nil || repTypedReadable.Postcondition.Status != "available" {
			t.Fatalf("expected available postcondition for readable typed op, got %+v", repTypedReadable.Postcondition)
		}
	})

	t.Run("evaluates not_serving_yet, candidate_serving, access_matches, diverged, and unverifiable", func(t *testing.T) {
		rep := s.BuildSharingPlanReport(baseCfg, baseCfg, candCfg, candCfg, true, nil, true)
		post := rep.Postcondition
		if post == nil || post.Status != "available" || len(post.Entries) != 2 {
			t.Fatalf("unexpected postcondition: %+v", post)
		}

		evalReq := SharingPostconditionEvaluateRequest{
			PostconditionVersion:  post.PostconditionVersion,
			KeyID:                 post.KeyID,
			BaseConfigDigest:      post.BaseConfigDigest,
			CandidateConfigDigest: post.CandidateConfigDigest,
			Repeatable:            post.Repeatable,
			Entries:               post.Entries,
		}

		// 1. While baseCfg is still serving -> not_serving_yet.
		resBase := s.EvaluatePostcondition(evalReq, true)
		if resBase.Result != PostconditionResultNotServingYet || resBase.Candidate != "base_serving" {
			t.Fatalf("expected not_serving_yet while base is serving, got %+v", resBase)
		}

		// 2. When candCfg is serving -> candidate_serving.
		currentServing, _ = candCfg.Clone()
		resServing := s.EvaluatePostcondition(evalReq, true)
		if resServing.Result != PostconditionResultCandidateServing || resServing.Candidate != "serving" || resServing.Access != "matches" {
			t.Fatalf("expected candidate_serving when candidate serves, got %+v", resServing)
		}

		// 3. When a third revision is serving that keeps "dash" access facts identical -> access_matches for route_id-only postcondition,
		// and unverifiable when position-bound entry is included!
		thirdCfg, _ := candCfg.Clone()
		thirdCfg.Global.LogLevel = "debug"
		currentServing = thirdCfg
		resThirdWithPos := s.EvaluatePostcondition(evalReq, true)
		if resThirdWithPos.Result != PostconditionResultUnverifiable || resThirdWithPos.Candidate != "other_revision" {
			t.Fatalf("expected unverifiable for position ref under other_revision, got %+v", resThirdWithPos)
		}

		routeIDOnlyReq := evalReq
		routeIDOnlyReq.Entries = []SharingPostconditionItem{post.Entries[0]}
		resThirdRouteID := s.EvaluatePostcondition(routeIDOnlyReq, true)
		if resThirdRouteID.Result != PostconditionResultAccessMatches || resThirdRouteID.Candidate != "other_revision" || resThirdRouteID.Access != "matches" {
			t.Fatalf("expected access_matches for route_id ref under other_revision, got %+v", resThirdRouteID)
		}

		// 4. When access facts on "dash" diverge -> diverged.
		divCfg, _ := candCfg.Clone()
		divCfg.Servers[0].Locations[0].Auth = nil
		currentServing = divCfg
		resDiverged := s.EvaluatePostcondition(routeIDOnlyReq, true)
		if resDiverged.Result != PostconditionResultDiverged || resDiverged.Access != "differs" {
			t.Fatalf("expected diverged when auth is removed, got %+v", resDiverged)
		}

		// 5. After a simulated restart (different key_id) -> unverifiable.
		wrongKeyReq := routeIDOnlyReq
		wrongKeyReq.KeyID = "pk1-0000000000000000"
		resRestart := s.EvaluatePostcondition(wrongKeyReq, true)
		if resRestart.Result != PostconditionResultUnverifiable || resRestart.Candidate != "unverifiable" {
			t.Fatalf("expected unverifiable on key_id mismatch, got %+v", resRestart)
		}
	})

	t.Run("RR12 omits file-dependent expected facts and never treats them as differing", func(t *testing.T) {
		rawBefore := &config.Config{
			Servers: []config.ServerConfig{{
				Listen: "${file:/etc/jul/listen}",
				Locations: []config.LocationConfig{{
					RouteID: strPtrTest("file-bound"),
					Match:   config.MatchConfig{Type: "prefix", Path: "/"},
					Return:  200,
					Sharing: &config.SharingConfig{Mode: "private_network"},
				}},
			}},
		}
		effBefore := &config.Config{
			Servers: []config.ServerConfig{{
				Listen: "10.0.0.1:8080",
				Locations: []config.LocationConfig{{
					RouteID: strPtrTest("file-bound"),
					Match:   config.MatchConfig{Type: "prefix", Path: "/"},
					Return:  200,
					Sharing: &config.SharingConfig{Mode: "private_network"},
				}},
			}},
		}
		rawAfter, _ := rawBefore.Clone()
		rawAfter.Servers[0].Locations[0].Sharing = &config.SharingConfig{Mode: "restricted"}
		effAfter, _ := effBefore.Clone()
		effAfter.Servers[0].Locations[0].Sharing = &config.SharingConfig{Mode: "restricted"}

		rep := s.BuildSharingPlanReport(rawBefore, effBefore, rawAfter, effAfter, true, nil, true)
		item := rep.Postcondition.Entries[0]
		if item.Expected.BindScope != "" || !strings.Contains(strings.Join(item.Expected.OmittedFileFacts, ","), "bind_scope") {
			t.Fatalf("RR12: expected bind_scope to be omitted when listen uses ${file:...}, got %+v", item.Expected)
		}
		if !strings.Contains(strings.Join(item.ExternalInputs, ","), ExternalInputFileContents) {
			t.Fatalf("RR12: expected file_contents in external_inputs, got %+v", item.ExternalInputs)
		}
	})
}

func TestSharingViewProjectionAndFullValueRead(t *testing.T) {
	longLabel := strings.Repeat(" audience-成员 ", 30)  // > 256 bytes with multibyte UTF-8
	longPath := "/" + strings.Repeat("segment/", 150) // > 1024 bytes

	rawCfg := &config.Config{
		Global: config.GlobalConfig{ConfigAuthority: "managed"},
		Cache:  config.CacheConfig{Enabled: true},
		Servers: []config.ServerConfig{
			{
				Name:        "primary",
				Listen:      "0.0.0.0:8080",
				ServerNames: []string{"app.example.com", "*.wild.example.com", "${env:SECRET_HOST}"},
				Locations: []config.LocationConfig{
					{
						RouteID:   strPtrTest("dash"),
						Match:     config.MatchConfig{Type: "prefix", Path: longPath},
						ProxyPass: "http://backend",
						Cache:     true,
						Sharing: &config.SharingConfig{
							Mode:             "restricted",
							AudienceLabel:    strPtrTest(longLabel),
							ExternalEnforcer: strPtrTest("cloudflare-access:dash"),
						},
					},
					{
						RouteID:   strPtrTest("${env:SECRET_ROUTE_ID}"),
						Match:     config.MatchConfig{Type: "prefix", Path: "/ref"},
						ProxyPass: "http://backend",
					},
				},
			},
		},
		Upstreams: []config.UpstreamConfig{{
			Name:    "backend",
			Servers: []config.UpstreamServer{{Address: "127.0.0.1:9000", Weight: 1}},
		}},
	}
	effCfg, _ := rawCfg.Clone()
	effCfg.Servers[0].ServerNames = []string{"app.example.com", "*.wild.example.com", "resolved-secret-host.internal"}
	effCfg.Servers[0].Locations[1].RouteID = strPtrTest("resolved-secret-route-id")

	savedCfg, _ := rawCfg.Clone()
	savedCfg.Servers[0].Listen = "${env:SAVED_LISTEN}"
	savedCfg.Servers[0].Locations[0].Sharing = &config.SharingConfig{Mode: "${env:SAVED_MODE}"}
	savedRawBytes, _ := config.Marshal(savedCfg)

	var gen uint64 = 1
	s := newTestServer(t, config.AdminConfig{}, Deps{
		LoadConfig:    func() (*config.Config, error) { return effCfg.Clone() },
		ReadConfigRaw: func() ([]byte, error) { return savedRawBytes, nil },
		LiveSnapshot: func() server.LiveSnapshot {
			return server.LiveSnapshot{
				Generation:      gen,
				RawConfig:       rawCfg,
				EffectiveConfig: effCfg,
			}
		},
		Authority: func() ConfigAuthorityStatus {
			return ConfigAuthorityStatus{
				Mode:        "managed",
				Source:      "explicit",
				ConfigState: "managed_desired_ahead",
				DiskVersion: "saved-v2",
			}
		},
	})

	t.Run("sharing view bounds display strings, withholds resolved secrets, and separates serving vs saved layers", func(t *testing.T) {
		page1, err := s.BuildSharingViewPage("", 1)
		if err != nil {
			t.Fatalf("BuildSharingViewPage(1): %v", err)
		}
		if page1.SharingViewVersion != 1 || page1.TotalEntries != 2 || len(page1.Entries) != 1 || page1.NextCursor == "" {
			t.Fatalf("unexpected page1 metadata: %+v", page1)
		}
		rawJSON, _ := json.Marshal(page1)
		if strings.Contains(string(rawJSON), "resolved-secret-host.internal") || strings.Contains(string(rawJSON), "resolved-secret-route-id") {
			t.Fatalf("sharing view leaked resolved secret reference value: %s", string(rawJSON))
		}

		e0 := page1.Entries[0]
		if e0.Serving == nil || e0.Saved == nil {
			t.Fatalf("expected both serving and saved layers on entry 0, got %+v", e0)
		}
		if !e0.Serving.Path.Truncated || e0.Serving.Path.FullBytes != len(longPath) || len(e0.Serving.Path.Text) > BoundedPathMaxBytes {
			t.Fatalf("expected truncated path BoundedText, got %+v", e0.Serving.Path)
		}
		if e0.Serving.DeclaredIntent.AudienceLabel == nil || !e0.Serving.DeclaredIntent.AudienceLabel.Truncated {
			t.Fatalf("expected truncated audience_label BoundedText, got %+v", e0.Serving.DeclaredIntent)
		}
		if e0.Serving.Selector.TooLarge {
			t.Fatalf("expected entry 0 selector to fit within 4 KiB cap, got %+v", e0.Serving.Selector)
		}
		// In the saved layer, listen and sharing.mode are written as ${env:...} references, so they report unknown!
		if e0.Saved.Listener.BindScope != config.BindScopeUnknown || e0.Saved.DeclaredIntent.State != config.SharingModeUnknown || e0.Saved.IntentFindingsComplete {
			t.Fatalf("expected saved layer to report unknown for reference-backed facts and intent_findings_complete=false: %+v", e0.Saved)
		}

		// Fetch page 2 using NextCursor.
		page2, err := s.BuildSharingViewPage(page1.NextCursor, 1)
		if err != nil {
			t.Fatalf("BuildSharingViewPage(2): %v", err)
		}
		if len(page2.Entries) != 1 || page2.NextCursor != "" {
			t.Fatalf("unexpected page2: %+v", page2)
		}
		e1 := page2.Entries[0]
		if e1.Serving.Identity != "revision_bound" || e1.Serving.RouteID == nil || e1.Serving.RouteID.FromReference == nil {
			t.Fatalf("expected reference-backed route_id to be revision_bound with from_reference: %+v", e1.Serving)
		}

		// Bumping the snapshot generation invalidates the cursor (SH-13 -> 409).
		gen = 2
		if _, err := s.BuildSharingViewPage(page1.NextCursor, 1); err == nil || !strings.Contains(err.Error(), "the configuration changed") {
			t.Fatalf("expected stale cursor error after generation bump, got: %v", err)
		}
	})

	t.Run("full-value chunked read returns raw strings across chunks and refuses stale snapshot", func(t *testing.T) {
		page, err := s.BuildSharingViewPage("", 10)
		if err != nil {
			t.Fatalf("BuildSharingViewPage: %v", err)
		}
		var reassembled strings.Builder
		offset := 0
		for {
			chunk, err := s.ReadSharingFullValue(page.Snapshot, "serving", "dash", "path", offset, 300)
			if err != nil {
				t.Fatalf("ReadSharingFullValue at %d: %v", offset, err)
			}
			reassembled.WriteString(chunk.Chunk)
			if chunk.NextOffset == nil {
				break
			}
			offset = *chunk.NextOffset
		}
		if reassembled.String() != longPath {
			t.Fatalf("reassembled path length = %d, want %d", reassembled.Len(), len(longPath))
		}

		// Reading route_id_ref on entry 0:1 returns the raw reference text "${env:SECRET_ROUTE_ID}", never the resolved value!
		refVal, err := s.ReadSharingFullValue(page.Snapshot, "serving", "0:1", "route_id_ref", 0, 1024)
		if err != nil {
			t.Fatalf("ReadSharingFullValue route_id_ref: %v", err)
		}
		if refVal.Chunk != "${env:SECRET_ROUTE_ID}" {
			t.Fatalf("route_id_ref = %q, want raw reference text", refVal.Chunk)
		}

		// Stale snapshot token is refused.
		if _, err := s.ReadSharingFullValue("stale-token", "serving", "dash", "path", 0, 1024); err == nil {
			t.Fatal("expected stale snapshot token to be refused")
		}
	})

	t.Run("HTTP endpoints enforce status:read AND config:read", func(t *testing.T) {
		policy, err := rbac.Build(true, "admin", map[string][]string{
			"status_only": {string(rbac.StatusRead)},
			"inspector":   {string(rbac.StatusRead), string(rbac.ConfigRead)},
		}, []rbac.PrincipalDef{
			{Name: "admin-user", Role: rbac.RoleAdmin, Token: "tok-admin-12345"},
			{Name: "status-user", Role: "status_only", Token: "tok-status-only-12345"},
			{Name: "inspector-user", Role: "inspector", Token: "tok-inspector-12345"},
		}, "", time.Now())
		if err != nil {
			t.Fatalf("rbac.Build: %v", err)
		}
		s.UpdatePolicy(policy)
		h := s.routes()

		// status:read without config:read -> 403 Forbidden.
		for _, ep := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/sharing"},
			{http.MethodGet, "/api/sharing/value?snapshot=x&ref=dash&field=path"},
			{http.MethodPost, "/api/sharing/postcondition/evaluate"},
		} {
			req := httptest.NewRequest(ep.method, ep.path, strings.NewReader(`{}`))
			req.Header.Set("Authorization", "Bearer tok-status-only-12345")
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			if rr.Code != http.StatusForbidden {
				t.Fatalf("%s %s with status:read only returned %d, want 403", ep.method, ep.path, rr.Code)
			}
		}

		// status:read + config:read -> 200 OK on /api/sharing.
		reqOK := httptest.NewRequest(http.MethodGet, "/api/sharing?limit=1", nil)
		reqOK.Header.Set("Authorization", "Bearer tok-inspector-12345")
		rrOK := httptest.NewRecorder()
		h.ServeHTTP(rrOK, reqOK)
		if rrOK.Code != http.StatusOK {
			t.Fatalf("GET /api/sharing with inspector returned %d: %s", rrOK.Code, rrOK.Body.String())
		}
		var page SharingViewResponse
		if err := json.Unmarshal(rrOK.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode SharingViewResponse: %v", err)
		}

		// Full-value HTTP endpoint returns 200 with valid snapshot and 409 with stale snapshot.
		reqVal := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/sharing/value?snapshot=%s&ref=dash&field=audience_label&offset=0&limit=64", page.Snapshot), nil)
		reqVal.Header.Set("Authorization", "Bearer tok-inspector-12345")
		rrVal := httptest.NewRecorder()
		h.ServeHTTP(rrVal, reqVal)
		if rrVal.Code != http.StatusOK {
			t.Fatalf("GET /api/sharing/value returned %d: %s", rrVal.Code, rrVal.Body.String())
		}

		// HTTP POST /api/sharing/postcondition/evaluate endpoint.
		postBody, _ := json.Marshal(SharingPostconditionEvaluateRequest{
			PostconditionVersion: 1,
			KeyID:                "pk1-test",
			Entries:              nil,
		})
		reqPost := httptest.NewRequest(http.MethodPost, "/api/sharing/postcondition/evaluate", bytes.NewReader(postBody))
		reqPost.Header.Set("Authorization", "Bearer tok-inspector-12345")
		rrPost := httptest.NewRecorder()
		h.ServeHTTP(rrPost, reqPost)
		if rrPost.Code != http.StatusOK {
			t.Fatalf("POST /api/sharing/postcondition/evaluate returned %d: %s", rrPost.Code, rrPost.Body.String())
		}

		// Method not allowed and bad JSON on /api/sharing/postcondition/evaluate and /api/sharing.
		for _, badReq := range []*http.Request{
			httptest.NewRequest(http.MethodPost, "/api/sharing", nil),
			httptest.NewRequest(http.MethodPost, "/api/sharing/value", nil),
			httptest.NewRequest(http.MethodGet, "/api/sharing/postcondition/evaluate", nil),
		} {
			badReq.Header.Set("Authorization", "Bearer tok-inspector-12345")
			rrBad := httptest.NewRecorder()
			h.ServeHTTP(rrBad, badReq)
			if rrBad.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s returned %d, want 405", badReq.Method, badReq.URL.Path, rrBad.Code)
			}
		}
		reqBadJSON := httptest.NewRequest(http.MethodPost, "/api/sharing/postcondition/evaluate", strings.NewReader("not-json"))
		reqBadJSON.Header.Set("Authorization", "Bearer tok-inspector-12345")
		rrBadJSON := httptest.NewRecorder()
		h.ServeHTTP(rrBadJSON, reqBadJSON)
		if rrBadJSON.Code != http.StatusBadRequest {
			t.Fatalf("bad JSON returned %d, want 400", rrBadJSON.Code)
		}
	})
}

func TestSharingAdditionalCoverageBranches(t *testing.T) {
	s := newTestServer(t, config.AdminConfig{}, Deps{})

	t.Run("CIDR IPv4/IPv6 single hosts, merging intervals, and invalid CIDRs", func(t *testing.T) {
		// Single IPv4 and IPv6 addresses, adjacent/overlapping ranges, and IPv6 bind changes.
		cls, _ := classifyCIDRChange(
			[]string{"10.0.0.1", "10.0.0.2", "10.0.0.0/30", "2001:db8::/32"},
			[]string{"10.0.0.3", "2001:db8:1::1"},
			[]string{"10.0.0.1"},
			nil,
		)
		if cls != AudienceDeltaNarrowed {
			t.Fatalf("expected narrowed for IPv4+IPv6 interval subset, got %s", cls)
		}
		if got, _ := classifyCIDRChange([]string{"not-an-ip"}, nil, []string{"10.0.0.0/8"}, nil); got != AudienceDeltaUncertain {
			t.Fatalf("expected uncertain on invalid CIDR, got %s", got)
		}

		// IPv6 bind widening/narrowing and secret-ref bind.
		if got, _ := classifyBindChange("[::1]:8443", "[::]:8443"); got != AudienceDeltaWidened {
			t.Fatalf("expected IPv6 bind widened, got %s", got)
		}
		if got, _ := classifyBindChange("[::]:8443", "[::1]:8443"); got != AudienceDeltaNarrowed {
			t.Fatalf("expected IPv6 bind narrowed, got %s", got)
		}
		if got, _ := classifyBindChange("${env:B1}", ":8080"); got != AudienceDeltaUncertain {
			t.Fatalf("expected secret-ref bind uncertain, got %s", got)
		}
		if got, _ := classifyBindChange(":8080", ":8081"); got != AudienceDeltaUncertain {
			t.Fatalf("expected port change uncertain, got %s", got)
		}
	})

	t.Run("plugins, upstreams, backend_tls, rewrites, forward_auth, CORS, and file-backed inputs", func(t *testing.T) {
		before := &config.Config{
			Plugins: map[string]config.PluginConfig{
				"authz": {Path: "/etc/plugins/authz.wasm", Type: "middleware", Config: map[string]string{"k": "v1"}},
			},
			Upstreams: []config.UpstreamConfig{{
				Name:       "up1",
				Strategy:   "round_robin",
				Servers:    []config.UpstreamServer{{Address: "127.0.0.1:9001", Weight: 1}},
				BackendTLS: &config.BackendTLSConfig{ServerName: "a.internal"},
				Discovery:  &config.DiscoveryConfig{Type: "dns", Target: "a.internal"},
			}},
			Servers: []config.ServerConfig{{
				Name:          "srv-a",
				Listen:        "127.0.0.1:8443",
				ServerNames:   []string{"a.example.com", "b.example.com"},
				RedirectHTTPS: 301,
				ProxyProtocol: "in",
				ClientAddress: &config.ClientAddressConfig{TrustedProxies: []string{"10.0.0.0/8"}},
				Plugins:       []string{"authz"},
				TLS: &config.TLSConfig{
					Enabled:    true,
					Cert:       "c.pem",
					Key:        "k.pem",
					MinVersion: "1.2",
					ClientAuth: &config.ClientAuthConfig{
						Mode:      "request",
						CAFile:    "/etc/ca.pem",
						CRLFile:   "/etc/crl.pem",
						VerifySAN: []string{"client.example"},
					},
				},
				Locations: []config.LocationConfig{
					{
						RouteID:           strPtrTest("r-main"),
						Match:             config.MatchConfig{Type: "prefix", Path: "/api"},
						ProxyPass:         "http://up1",
						RequireClientCert: true,
						Rewrites:          []config.RewriteConfig{{Pattern: "^/api/(.*)$", Replacement: "/v1/$1", Flag: "last"}},
						CORS:              &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://a.example"}, AllowCredentials: true},
						Auth: &config.AuthConfig{
							ForwardAuth: &config.ForwardAuthConfig{URL: "http://auth.internal/check", AuthResponseHeaders: []string{"X-User"}},
						},
						BackendTLS: &config.BackendTLSConfig{ServerName: "loc.internal"},
					},
					{
						Match:  config.MatchConfig{Type: "prefix", Path: "/removed"},
						Return: 200,
					},
				},
			}},
		}

		after, _ := before.Clone()
		// Mutate plugin config, upstream server, redirect_https, client_auth CA, require_client_cert, rewrites, CORS wildcard, forward_auth URL, and replace /removed with /added.
		after.Plugins["authz"] = config.PluginConfig{Path: "/etc/plugins/authz.wasm", Type: "middleware", Config: map[string]string{"k": "v2"}}
		after.Upstreams[0].Servers[0].Address = "127.0.0.1:9002"
		after.Servers[0].RedirectHTTPS = 308
		after.Servers[0].TLS.MinVersion = "1.3"
		after.Servers[0].TLS.ClientAuth.CAFile = "/etc/ca2.pem"
		after.Servers[0].Locations[0].RequireClientCert = false
		after.Servers[0].Locations[0].Rewrites[0].Replacement = "/v2/$1"
		after.Servers[0].Locations[0].CORS.AllowedOrigins = []string{"*"}
		after.Servers[0].Locations[0].Auth.ForwardAuth.URL = "http://auth.internal/v2"
		after.Servers[0].Locations[1] = config.LocationConfig{
			Match:  config.MatchConfig{Type: "prefix", Path: "/added"},
			Return: 201,
		}

		rep := s.BuildSharingPlanReport(before, before, after, after, false, []patchRequest{{Op: "plugin_set", PluginName: "authz"}}, false)
		if !rep.RequiresAcknowledgement || rep.FileBackedEntryCount == 0 {
			t.Fatalf("expected acknowledgement and file-backed entries, got %+v", rep)
		}

		// Evaluate postcondition when no entries are affected (none_expected):
		// 1) when candidate is serving -> candidate_serving
		// 2) when another revision is serving -> other_revision
		sEval := newTestServer(t, config.AdminConfig{}, Deps{
			LiveSnapshot: func() server.LiveSnapshot {
				return server.LiveSnapshot{Generation: 1, RawConfig: after, EffectiveConfig: after}
			},
		})
		keyID, _ := sEval.ensurePostconditionKey()
		bDig, _ := sEval.keyedConfigDigest(before)
		aDig, _ := sEval.keyedConfigDigest(after)

		resNoneServing := sEval.EvaluatePostcondition(SharingPostconditionEvaluateRequest{
			PostconditionVersion:  1,
			KeyID:                 keyID,
			BaseConfigDigest:      bDig,
			CandidateConfigDigest: aDig,
			Repeatable:            true,
			Entries:               nil,
		}, true)
		if resNoneServing.Result != PostconditionResultCandidateServing || resNoneServing.Access != "none_expected" {
			t.Fatalf("expected candidate_serving with none_expected, got %+v", resNoneServing)
		}

		resNoneOther := sEval.EvaluatePostcondition(SharingPostconditionEvaluateRequest{
			PostconditionVersion:  1,
			KeyID:                 keyID,
			BaseConfigDigest:      bDig,
			CandidateConfigDigest: "hmac-sha256:0000",
			Repeatable:            false,
			Entries:               nil,
		}, true)
		if resNoneOther.Result != PostconditionResultOtherRevision {
			t.Fatalf("expected other_revision with none_expected, got %+v", resNoneOther)
		}

		// Absent entry expectation when still present -> differs ("still_present") vs when absent -> matches.
		resStillPresent := sEval.EvaluatePostcondition(SharingPostconditionEvaluateRequest{
			PostconditionVersion:  1,
			KeyID:                 keyID,
			BaseConfigDigest:      bDig,
			CandidateConfigDigest: aDig,
			Entries: []SharingPostconditionItem{{
				Ref:    SharingEntryRef{Kind: "route_id", RouteID: "r-main"},
				Expect: "absent",
			}},
		}, true)
		if resStillPresent.Result != PostconditionResultDiverged || resStillPresent.Entries[0].DifferingFields[0] != "still_present" {
			t.Fatalf("expected still_present divergence, got %+v", resStillPresent)
		}

		resAbsentMatches := sEval.EvaluatePostcondition(SharingPostconditionEvaluateRequest{
			PostconditionVersion:  1,
			KeyID:                 keyID,
			BaseConfigDigest:      bDig,
			CandidateConfigDigest: aDig,
			Entries: []SharingPostconditionItem{{
				Ref:    SharingEntryRef{Kind: "route_id", RouteID: "gone-route"},
				Expect: "absent",
			}},
		}, true)
		if resAbsentMatches.Result != PostconditionResultCandidateServing || resAbsentMatches.Access != "matches" {
			t.Fatalf("expected absent route_id to match when absent, got %+v", resAbsentMatches)
		}
	})

	t.Run("sharing view selector too_large, backend groups, warnings, and full-value block/entry fields", func(t *testing.T) {
		manyNames := make([]string, 105)
		for i := range manyNames {
			manyNames[i] = fmt.Sprintf("host-%d.example.com", i)
		}
		cfg := &config.Config{
			Cache:     config.CacheConfig{Enabled: true},
			RateLimit: config.RateLimitConfig{Enabled: true, Rate: 10, Burst: 10, Key: "ip"},
			WAF:       config.WAFConfig{Enabled: true, Mode: "detect"},
			Servers: []config.ServerConfig{{
				Name:          "big-block",
				Listen:        "0.0.0.0:443",
				ServerNames:   manyNames,
				RedirectHTTPS: 301,
				ClientAddress: &config.ClientAddressConfig{TrustedProxies: []string{"10.0.0.0/8"}},
				TLS: &config.TLSConfig{
					Enabled:    true,
					Cert:       "c.pem",
					Key:        "k.pem",
					ClientAuth: &config.ClientAuthConfig{Mode: "request", CAFile: "/etc/ca.pem"},
				},
				HTTP3: &config.HTTP3Config{Enabled: true},
				Locations: []config.LocationConfig{
					{
						RouteID: strPtrTest("jwt-route"),
						Match:   config.MatchConfig{Type: "regex", Path: "^/v1/.*"},
						GRPCTranscode: &config.GRPCTranscodeConfig{
							Target:        "127.0.0.1:9090",
							UseReflection: true,
						},
						Cache: true,
						CORS:  &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"*"}},
						Auth: &config.AuthConfig{
							Allow: []string{"10.0.0.0/8"},
							Deny:  []string{"10.0.0.1/32"},
							JWT:   &config.JWTAuthConfig{JWKSURL: "https://idp.example/jwks"},
						},
						Sharing: &config.SharingConfig{
							Mode:             "restricted",
							AudienceLabel:    strPtrTest("partner"),
							ExternalEnforcer: strPtrTest("cf:partner"),
						},
					},
					{
						RouteID: strPtrTest("open-peer"),
						Match:   config.MatchConfig{Type: "prefix", Path: "/open"},
						GRPCTranscode: &config.GRPCTranscodeConfig{
							Target:        "127.0.0.1:9090",
							UseReflection: true,
						},
					},
				},
			}},
		}

		// Saved config removes "open-peer" and adds "saved-only" so both PendingRemoval and saved-only entries are exercised.
		savedCfg, _ := cfg.Clone()
		savedCfg.Servers[0].Locations = []config.LocationConfig{
			cfg.Servers[0].Locations[0],
			{
				RouteID: strPtrTest("saved-only"),
				Match:   config.MatchConfig{Type: "prefix", Path: "/new"},
				Root:    "/var/www",
			},
		}
		savedBytes, _ := config.Marshal(savedCfg)

		sView := newTestServer(t, config.AdminConfig{}, Deps{
			ReadConfigRaw: func() ([]byte, error) { return savedBytes, nil },
			LiveSnapshot: func() server.LiveSnapshot {
				return server.LiveSnapshot{Generation: 1, RawConfig: cfg, EffectiveConfig: cfg}
			},
		})

		page, err := sView.BuildSharingViewPage("", 50)
		if err != nil {
			t.Fatalf("BuildSharingViewPage: %v", err)
		}
		if len(page.Blocks) == 0 || !page.Blocks[0].Truncated {
			t.Fatalf("expected truncated block names (>100), got %+v", page.Blocks)
		}
		if len(page.BackendGroups) == 0 {
			t.Fatalf("expected shared backend group for 127.0.0.1:9090, got %+v", page.BackendGroups)
		}
		if !page.Entries[0].Serving.Selector.TooLarge {
			t.Fatalf("expected selector TooLarge when block names are truncated, got %+v", page.Entries[0].Serving.Selector)
		}

		for _, tc := range []struct {
			layer string
			ref   string
			field string
		}{
			{"serving", "0", "listen"},
			{"serving", "serving:block:0", "display_label"},
			{"serving", "0", "server_names"},
			{"serving", "jwt-route", "path"},
			{"serving", "jwt-route", "audience_label"},
			{"serving", "jwt-route", "external_enforcer"},
			{"serving", "jwt-route", "selector"},
			{"saved", "saved-only", "path"},
		} {
			val, err := sView.ReadSharingFullValue(page.Snapshot, tc.layer, tc.ref, tc.field, 0, 0)
			if err != nil || val.Chunk == "" {
				t.Fatalf("ReadSharingFullValue(%q, %q, %q) = %+v, err=%v", tc.layer, tc.ref, tc.field, val, err)
			}
		}

		// Error cases for ReadSharingFullValue and handleSharingValue.
		for _, bad := range []struct {
			layer string
			ref   string
			field string
		}{
			{"invalid-layer", "jwt-route", "path"},
			{"serving", "bad-block", "listen"},
			{"serving", "missing-entry", "path"},
			{"serving", "jwt-route", "unknown_field"},
		} {
			if _, err := sView.ReadSharingFullValue(page.Snapshot, bad.layer, bad.ref, bad.field, 0, 0); err == nil {
				t.Fatalf("expected error for %+v", bad)
			}
		}
		rrBadVal := httptest.NewRecorder()
		sView.handleSharingValue(rrBadVal, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/sharing/value?snapshot=%s&ref=missing&field=path", page.Snapshot), nil))
		if rrBadVal.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 on missing ref, got %d", rrBadVal.Code)
		}

		// Test SharingRouteIDView JSON round-trip.
		var ridLit, ridRef SharingRouteIDView
		if err := json.Unmarshal([]byte(`"my-route"`), &ridLit); err != nil || ridLit.Literal != "my-route" {
			t.Fatalf("Unmarshal literal route_id: %v (%+v)", err, ridLit)
		}
		if err := json.Unmarshal([]byte(`{"from_reference":{"text":"${env:X}","truncated":false,"full_bytes":8}}`), &ridRef); err != nil || ridRef.FromReference == nil {
			t.Fatalf("Unmarshal reference route_id: %v (%+v)", err, ridRef)
		}
	})

	t.Run("remaining classifier, postcondition, and sharing view edge branches", func(t *testing.T) {
		// 1. symmetricNormalizedHostDiff catch-all vs named, block reorder, and correlation by route_id.
		if diff := symmetricNormalizedHostDiff(nil, []string{"a.example"}); len(diff) == 0 {
			t.Fatal("expected non-empty diff between catch-all and named block")
		}
		reorderBefore := &config.Config{
			Servers: []config.ServerConfig{
				{
					Name:        "b1",
					Listen:      ":8080",
					ServerNames: []string{"a.example"},
					Locations:   []config.LocationConfig{{RouteID: strPtrTest("r1"), Match: config.MatchConfig{Type: "prefix", Path: "/"}, Return: 200}},
				},
				{
					Name:        "b2",
					Listen:      ":8080",
					ServerNames: []string{"b.example"},
					Locations:   []config.LocationConfig{{RouteID: strPtrTest("r2"), Match: config.MatchConfig{Type: "prefix", Path: "/"}, Return: 200}},
				},
			},
		}
		reorderAfter := &config.Config{
			Servers: []config.ServerConfig{
				reorderBefore.Servers[1],
				reorderBefore.Servers[0],
			},
		}
		ab, aa := computeHostDispatchAffectedBlocks(reorderBefore, reorderAfter)
		if !ab[0] || !ab[1] || !aa[0] || !aa[1] {
			t.Fatalf("expected reordered blocks on same listener to be marked affected: ab=%v aa=%v", ab, aa)
		}

		// Correlate server block by shared literal route_id when listen and server_names both change.
		corrBefore := &config.Config{
			Servers: []config.ServerConfig{{
				Listen:      "127.0.0.1:8080",
				ServerNames: []string{"old.example"},
				Locations:   []config.LocationConfig{{RouteID: strPtrTest("shared-rid"), Match: config.MatchConfig{Type: "prefix", Path: "/"}, Return: 200}},
			}},
		}
		corrAfter := &config.Config{
			Servers: []config.ServerConfig{{
				Listen:      "127.0.0.1:8081",
				ServerNames: []string{"new.example"},
				Locations:   []config.LocationConfig{{RouteID: strPtrTest("shared-rid"), Match: config.MatchConfig{Type: "prefix", Path: "/"}, Return: 200}},
			}},
		}
		if m := correlateServerBlocks(corrBefore.Servers, corrAfter.Servers); m[0] != 0 {
			t.Fatalf("expected block correlation by route_id, got %v", m)
		}

		// 2. classifyCredentialChange, classifyCORSChange, classifyWAFChange, classifyListenerAndCertChanges.
		if cls, _ := classifyCredentialChange(
			&config.AuthConfig{Basic: &config.BasicAuthConfig{File: "/a"}},
			&config.AuthConfig{Basic: &config.BasicAuthConfig{File: "/b"}},
		); cls != AudienceDeltaUncertain {
			t.Fatalf("expected basic file change uncertain, got %s", cls)
		}
		if cls, _ := classifyCredentialChange(
			&config.AuthConfig{JWT: &config.JWTAuthConfig{JWKSURL: "https://a", Issuer: "i1"}},
			&config.AuthConfig{JWT: &config.JWTAuthConfig{JWKSURL: "https://a", Issuer: "i2"}},
		); cls != AudienceDeltaUncertain {
			t.Fatalf("expected jwt issuer change uncertain, got %s", cls)
		}
		if cls, _ := classifyCredentialChange(
			&config.AuthConfig{Basic: &config.BasicAuthConfig{File: "/a"}},
			&config.AuthConfig{Basic: &config.BasicAuthConfig{File: "/a"}},
		); cls != AudienceDeltaUnchanged {
			t.Fatalf("expected identical basic auth unchanged, got %s", cls)
		}

		for _, tc := range []struct {
			b, a *config.CORSConfig
			want string
		}{
			{nil, nil, AudienceDeltaUnchanged},
			{&config.CORSConfig{Enabled: true, AllowedOrigins: []string{"${env:ORIG}"}}, &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://a"}}, AudienceDeltaUncertain},
			{&config.CORSConfig{Enabled: true, AllowedMethods: []string{"GET"}}, &config.CORSConfig{Enabled: true, AllowedMethods: []string{"GET", "POST"}}, AudienceDeltaUncertain},
			{&config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://a"}}, &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://b"}}, AudienceDeltaUncertain},
			{&config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://a"}}, &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://a", "https://b"}}, AudienceDeltaWidened},
			{&config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://a"}, AllowCredentials: true}, &config.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://a"}, AllowCredentials: false}, AudienceDeltaNarrowed},
		} {
			if got, _ := classifyCORSChange(tc.b, tc.a); got != tc.want {
				t.Fatalf("classifyCORSChange(%+v, %+v) = %s, want %s", tc.b, tc.a, got, tc.want)
			}
		}

		rawCtlCfg := &config.Config{WAF: config.WAFConfig{Enabled: true, Mode: "detect", DirectivesFiles: []string{"/etc/waf.conf"}}}
		rawOffCfg := &config.Config{WAF: config.WAFConfig{Enabled: false, DirectivesFiles: []string{"/etc/waf.conf"}}}
		rawBlkCfg := &config.Config{WAF: config.WAFConfig{Enabled: true, Mode: "block", DirectivesFiles: []string{"/etc/waf.conf"}}}
		if got, _ := classifyWAFChange(rawCtlCfg, rawOffCfg, nil, nil); got != AudienceDeltaWidened {
			t.Fatalf("WAF ctl detect -> disabled = %s, want widened", got)
		}
		if got, _ := classifyWAFChange(rawOffCfg, rawBlkCfg, nil, nil); got != AudienceDeltaNarrowed {
			t.Fatalf("WAF ctl disabled -> block = %s, want narrowed", got)
		}
		if got, _ := classifyWAFChange(rawBlkCfg, rawOffCfg, nil, nil); got != AudienceDeltaWidened {
			t.Fatalf("WAF ctl block -> disabled = %s, want widened", got)
		}
		rawRefWAF := &config.Config{WAF: config.WAFConfig{Enabled: true, Mode: "${env:WAF_MODE}"}}
		if got, _ := classifyWAFChange(rawRefWAF, rawBlkCfg, nil, nil); got != AudienceDeltaUncertain {
			t.Fatalf("WAF secret ref = %s, want uncertain", got)
		}

		// 3. upstreamsAccessEqual and hasFileSecretRefInEntry branches.
		uBase := config.UpstreamConfig{
			Name:      "u",
			Strategy:  "round_robin",
			Servers:   []config.UpstreamServer{{Address: "127.0.0.1:8080", Weight: 1}},
			Discovery: &config.DiscoveryConfig{Type: "dns", Target: "a.internal"},
		}
		if !upstreamsAccessEqual(uBase, uBase) {
			t.Fatal("expected identical upstreams to be equal")
		}
		uDiffDisc := uBase
		uDiffDisc.Discovery = &config.DiscoveryConfig{Type: "dns", Target: "b.internal"}
		if upstreamsAccessEqual(uBase, uDiffDisc) {
			t.Fatal("expected different discovery target to be unequal")
		}
		uNilDisc := uBase
		uNilDisc.Discovery = nil
		if upstreamsAccessEqual(uBase, uNilDisc) {
			t.Fatal("expected nil vs non-nil discovery to be unequal")
		}

		for _, loc := range []config.LocationConfig{
			{Match: config.MatchConfig{Path: "${file:/p}"}},
			{Sharing: &config.SharingConfig{Mode: "${file:/m}"}},
			{Auth: &config.AuthConfig{Allow: []string{"${file:/c}"}}},
			{Auth: &config.AuthConfig{Basic: &config.BasicAuthConfig{File: "${file:/b}"}}},
			{Auth: &config.AuthConfig{JWT: &config.JWTAuthConfig{JWKSURL: "${file:/j}"}}},
			{Auth: &config.AuthConfig{ForwardAuth: &config.ForwardAuthConfig{URL: "${file:/f}"}}},
			{WAF: &config.WAFConfig{Enabled: true, Mode: "${file:/w}"}},
			{WAF: &config.WAFConfig{Enabled: true, DirectivesFiles: []string{"${file:/d}"}}},
		} {
			if !hasFileSecretRefInEntry(&config.Config{}, config.ServerConfig{}, loc) {
				t.Fatalf("expected hasFileSecretRefInEntry=true for %+v", loc)
			}
		}

		// 4. Postcondition ref resolution, external notes, and unknown snapshot.
		sEmpty := newTestServer(t, config.AdminConfig{}, Deps{})
		if res := sEmpty.EvaluatePostcondition(SharingPostconditionEvaluateRequest{}, true); res.Result != PostconditionResultUnknown {
			t.Fatalf("expected unknown when no snapshot exists, got %+v", res)
		}
		notes := buildExternalInputNotes(
			[]string{"bind_scope", "network_check", "client_certificate", "declared_intent"},
			[]string{ExternalInputJWTKeySet, ExternalInputForwardAuth, ExternalInputProviderPolicy, ExternalInputFileContents},
			true,
		)
		if len(notes) != 8 {
			t.Fatalf("expected 8 external notes, got %d: %v", len(notes), notes)
		}

		sampleCfg := &config.Config{
			Plugins: map[string]config.PluginConfig{
				"mw":  {Path: "mw.wasm", Type: "middleware"},
				"hdl": {Path: "hdl.wasm", Type: "handler"},
			},
			Servers: []config.ServerConfig{{
				Listen: "${file:/listen}",
				TLS: &config.TLSConfig{
					Enabled:    true,
					ClientAuth: &config.ClientAuthConfig{Mode: "${file:/camode}", CAFile: "ca.pem"},
				},
				Locations: []config.LocationConfig{{
					RouteID: strPtrTest("r1"),
					Plugins: []string{"mw"},
					Plugin:  "hdl",
					Auth: &config.AuthConfig{
						Allow:       []string{"${file:/allow}"},
						ForwardAuth: &config.ForwardAuthConfig{URL: "http://auth.internal"},
					},
					Sharing: &config.SharingConfig{Mode: "${file:/smode}"},
				}},
			}},
		}
		expFacts, extIn := s.buildExpectedEntryFacts(sampleCfg, sampleCfg, 0, 0)
		if len(expFacts.OmittedFileFacts) != 4 || len(extIn) == 0 {
			t.Fatalf("expected all 4 file-dependent facts omitted, got %+v ext=%v", expFacts, extIn)
		}

		// Exercise resolvePostconditionRef edge cases.
		for _, tc := range []struct {
			state      string
			ref        SharingEntryRef
			expect     string
			wantStatus string
		}{
			{"serving", SharingEntryRef{Kind: "route_id", RouteID: ""}, "present", "unverifiable"},
			{"serving", SharingEntryRef{Kind: "position", Position: nil}, "present", "unverifiable"},
			{"serving", SharingEntryRef{Kind: "position", Position: &SharingEntryPosition{BlockIndex: 0, LocationIndex: 0}}, "absent", "not_found"},
			{"base_serving", SharingEntryRef{Kind: "position", Position: &SharingEntryPosition{BlockIndex: 0, LocationIndex: 0}}, "absent", "found"},
			{"other_revision", SharingEntryRef{Kind: "position", Position: &SharingEntryPosition{BlockIndex: 0, LocationIndex: 0}}, "absent", "unverifiable"},
			{"serving", SharingEntryRef{Kind: "position", Position: &SharingEntryPosition{Revision: "base", BlockIndex: 0, LocationIndex: 0}}, "present", "unverifiable"},
			{"serving", SharingEntryRef{Kind: "position", Position: &SharingEntryPosition{Revision: "candidate", BlockIndex: 99, LocationIndex: 0}}, "present", "unverifiable"},
			{"serving", SharingEntryRef{Kind: "bogus"}, "present", "unverifiable"},
		} {
			_, _, st, _ := resolvePostconditionRef(sampleCfg, tc.state, tc.ref, tc.expect)
			if st != tc.wantStatus {
				t.Fatalf("resolvePostconditionRef(%s, %+v, %s) = %s, want %s", tc.state, tc.ref, tc.expect, st, tc.wantStatus)
			}
		}

		// 5. SharingView handleSharingView stale cursor 409 & 503 when unavailable.
		rr503 := httptest.NewRecorder()
		sEmpty.handleSharingView(rr503, httptest.NewRequest(http.MethodGet, "/api/sharing", nil))
		if rr503.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 when snapshot unavailable, got %d", rr503.Code)
		}
		sWithSnap := newTestServer(t, config.AdminConfig{}, Deps{
			LiveSnapshot: func() server.LiveSnapshot {
				return server.LiveSnapshot{Generation: 1, RawConfig: sampleCfg, EffectiveConfig: sampleCfg}
			},
		})
		rr409 := httptest.NewRecorder()
		sWithSnap.handleSharingView(rr409, httptest.NewRequest(http.MethodGet, "/api/sharing?cursor=badcursor", nil))
		if rr409.Code != http.StatusConflict {
			t.Fatalf("expected 409 on bad cursor, got %d", rr409.Code)
		}

		// Additional postcondition & delta branches.
		if (SharingEntryRef{}).String() != "unknown" {
			t.Fatal("expected empty SharingEntryRef.String() == unknown")
		}
		if (SharingEntryRef{Kind: "position", Position: &SharingEntryPosition{BlockIndex: 1, LocationIndex: 2}}).String() != "servers[1].locations[2]" {
			t.Fatal("unexpected SharingEntryRef.String() without revision")
		}
		if repNil := s.BuildSharingPlanReport(nil, nil, nil, nil, true, nil, true); len(repNil.Entries) != 0 {
			t.Fatal("expected empty report on nil config")
		}
		_ = s.BuildSharingPlanReport(sampleCfg, nil, sampleCfg, nil, true, nil, true)

		sLoadOnly := newTestServer(t, config.AdminConfig{}, Deps{
			LoadConfig: func() (*config.Config, error) { return sampleCfg.Clone() },
		})
		lKeyID, _ := sLoadOnly.ensurePostconditionKey()
		lDig, _ := sLoadOnly.keyedConfigDigest(sampleCfg)
		fTrue := true
		resDiffs := sLoadOnly.EvaluatePostcondition(SharingPostconditionEvaluateRequest{
			PostconditionVersion:  1,
			KeyID:                 lKeyID,
			BaseConfigDigest:      lDig,
			CandidateConfigDigest: lDig,
			Repeatable:            false,
			Entries: []SharingPostconditionItem{
				{
					Ref:    SharingEntryRef{Kind: "route_id", RouteID: "r1"},
					Expect: "present",
					Expected: &SharingPostconditionExpected{
						BindScope:         "loopback",
						ClientCertificate: "required_by_listener",
						Withdrawn:         &fTrue,
						AccessFingerprint: "hmac-sha256:mismatch",
					},
				},
				{
					Ref:    SharingEntryRef{Kind: "route_id", RouteID: "missing-route"},
					Expect: "present",
				},
				{
					Ref:      SharingEntryRef{Kind: "route_id", RouteID: "r1"},
					Expect:   "present",
					Expected: nil,
				},
			},
		}, true)
		if resDiffs.Result != PostconditionResultDiverged {
			t.Fatalf("expected diverged result, got %+v", resDiffs)
		}
		resWrongKeyNonRep := sLoadOnly.EvaluatePostcondition(SharingPostconditionEvaluateRequest{
			PostconditionVersion: 1,
			KeyID:                "pk1-wrong",
			Repeatable:           false,
			Entries:              []SharingPostconditionItem{{Ref: SharingEntryRef{Kind: "route_id", RouteID: "r1"}, Expect: "present"}},
		}, true)
		if resWrongKeyNonRep.Result != PostconditionResultUnverifiable || !strings.Contains(resWrongKeyNonRep.RecoveryGuidance, "non-repeatable") {
			t.Fatalf("expected non-repeatable guidance on wrong key_id, got %+v", resWrongKeyNonRep)
		}
		if _, err := sLoadOnly.BuildSharingViewPage("", 10); err != nil {
			t.Fatalf("BuildSharingViewPage with LoadConfig fallback: %v", err)
		}
	})
}

func TestPR651ReviewFindingsRegressions(t *testing.T) {
	t.Run("Finding 1: postcondition fingerprint detects listener trusted_proxies and competing block host-dispatch changes", func(t *testing.T) {
		baseCfg := &config.Config{
			Servers: []config.ServerConfig{
				{
					Name:        "wildcard-block",
					Listen:      "127.0.0.1:8080",
					ServerNames: []string{"*.example.com"},
					ClientAddress: &config.ClientAddressConfig{
						TrustedProxies:   []string{"10.0.0.1/32"},
						ForwardedHeaders: []string{"x-forwarded-for"},
						MaxHops:          1,
					},
					Locations: []config.LocationConfig{{
						RouteID: strPtrTest("dash"),
						Match:   config.MatchConfig{Type: "prefix", Path: "/"},
						Return:  200,
						Sharing: &config.SharingConfig{Mode: "preview"},
					}},
				},
			},
		}
		candCfg, _ := baseCfg.Clone()
		candCfg.Servers[0].Locations[0].Sharing = &config.SharingConfig{Mode: "restricted"}
		candCfg.Servers[0].Locations[0].Auth = &config.AuthConfig{Allow: []string{"10.0.0.0/8"}}

		var serving *config.Config
		serving, _ = candCfg.Clone()
		s := newTestServer(t, config.AdminConfig{}, Deps{
			LiveSnapshot: func() server.LiveSnapshot {
				c, _ := serving.Clone()
				return server.LiveSnapshot{Generation: 1, RawConfig: c, EffectiveConfig: c}
			},
		})

		rep := s.BuildSharingPlanReport(baseCfg, baseCfg, candCfg, candCfg, true, nil, true)
		post := rep.Postcondition
		if post == nil || post.Status != "available" || len(post.Entries) != 1 {
			t.Fatalf("unexpected postcondition: %+v", post)
		}
		evalReq := SharingPostconditionEvaluateRequest{
			PostconditionVersion:  post.PostconditionVersion,
			KeyID:                 post.KeyID,
			BaseConfigDigest:      post.BaseConfigDigest,
			CandidateConfigDigest: post.CandidateConfigDigest,
			Repeatable:            post.Repeatable,
			Entries:               post.Entries,
		}

		// 1a. Mutate listener trusted_proxies on serving config -> must report diverged (never access_matches).
		servingTrustedProxyChanged, _ := candCfg.Clone()
		servingTrustedProxyChanged.Servers[0].ClientAddress.TrustedProxies = []string{"10.0.0.0/8"}
		serving = servingTrustedProxyChanged
		resTP := s.EvaluatePostcondition(evalReq, true)
		if resTP.Result != PostconditionResultDiverged || resTP.Access != "differs" {
			t.Fatalf("Finding 1a: trusted_proxies change must diverge postcondition, got %+v", resTP)
		}

		// 1b. Add a competing block on the same listener with overlapping pattern *.corp.example.com -> must report diverged.
		servingCompetingHost, _ := candCfg.Clone()
		servingCompetingHost.Servers = append(servingCompetingHost.Servers, config.ServerConfig{
			Name:        "competing-corp",
			Listen:      "127.0.0.1:8080",
			ServerNames: []string{"*.corp.example.com"},
			ClientAddress: &config.ClientAddressConfig{
				TrustedProxies:   []string{"10.0.0.1/32"},
				ForwardedHeaders: []string{"x-forwarded-for"},
				MaxHops:          1,
			},
			Locations: []config.LocationConfig{{
				RouteID: strPtrTest("other"),
				Match:   config.MatchConfig{Type: "prefix", Path: "/"},
				Return:  200,
			}},
		})
		serving = servingCompetingHost
		resHost := s.EvaluatePostcondition(evalReq, true)
		if resHost.Result != PostconditionResultDiverged || resHost.Access != "differs" {
			t.Fatalf("Finding 1b: competing block host-dispatch change must diverge postcondition, got %+v", resHost)
		}
	})

	t.Run("Finding 2: plan findings and preview lint never expose resolved secret references", func(t *testing.T) {
		t.Setenv("APP_LISTEN", "192.168.99.77:8080")
		t.Setenv("SECRET_ENFORCER", "internal-secret-gate-name")
		rawTOML := `
[cache]
enabled = true

[[servers]]
listen = "${env:APP_LISTEN}"
server_names = ["app.example.com"]
  [[servers.locations]]
  route_id = "r-preview"
  match = { type = "prefix", path = "/a" }
  return = 200
  cache = true
    [servers.locations.sharing]
    mode = "preview"

  [[servers.locations]]
  route_id = "r-restricted"
  match = { type = "prefix", path = "/b" }
  return = 200
    [servers.locations.sharing]
    mode = "restricted"
    external_enforcer = "${env:SECRET_ENFORCER}"

[[servers]]
listen = "${env:APP_LISTEN}"
server_names = ["app.example.com"]
  [[servers.locations]]
  route_id = "r-peer"
  match = { type = "prefix", path = "/a/sub" }
  return = 200
  cache = true
`
		rawCfg, err := config.Parse([]byte(rawTOML))
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		effCfg, _, _, err := config.Resolve(rawCfg)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}

		s := newTestServer(t, config.AdminConfig{}, Deps{
			LiveSnapshot: func() server.LiveSnapshot {
				return server.LiveSnapshot{Generation: 1, RawConfig: rawCfg, EffectiveConfig: effCfg}
			},
		})

		rep := s.BuildSharingPlanReport(rawCfg, effCfg, rawCfg, effCfg, true, nil, true)
		repBytes, _ := json.Marshal(rep)
		if strings.Contains(string(repBytes), "192.168.99.77") || strings.Contains(string(repBytes), "internal-secret-gate-name") {
			t.Fatalf("Finding 2: plan report leaked resolved reference value: %s", string(repBytes))
		}
		if !strings.Contains(string(repBytes), `"intent_preview_not_loopback"`) || !strings.Contains(string(repBytes), "${env:APP_LISTEN}") {
			t.Fatalf("Finding 2: expected intent_preview_not_loopback naming ${env:APP_LISTEN}, got: %s", string(repBytes))
		}

		_, live := s.patchRuntimeBaseline(nil, rawCfg)
		assessment, err := previewRawCandidate(t.Context(), rawCfg, effCfg, live, "v1", []byte(rawTOML))
		if err != nil {
			t.Fatalf("previewRawCandidate: %v", err)
		}
		lintBytes, _ := json.Marshal(assessment.Lint)
		if strings.Contains(string(lintBytes), "192.168.99.77") || strings.Contains(string(lintBytes), "internal-secret-gate-name") {
			t.Fatalf("Finding 2: previewRawCandidate lint leaked resolved reference value: %s", string(lintBytes))
		}

		viewPage, err := s.BuildSharingViewPage("", 50)
		if err != nil {
			t.Fatalf("BuildSharingViewPage: %v", err)
		}
		viewBytes, _ := json.Marshal(viewPage)
		if strings.Contains(string(viewBytes), "192.168.99.77") || strings.Contains(string(viewBytes), "internal-secret-gate-name") {
			t.Fatalf("Finding 2: sharing view leaked resolved reference value: %s", string(viewBytes))
		}

		// Listener-wide file-backed client_auth on a sibling block sharing the listener
		// must not change plan findings when the file-backed mode changes from require to request.
		sharedListenerRaw := &config.Config{
			Servers: []config.ServerConfig{
				{
					Listen:      "127.0.0.1:8443",
					ServerNames: []string{"tls-owner.example.com"},
					TLS: &config.TLSConfig{
						Enabled:    true,
						ClientAuth: &config.ClientAuthConfig{Mode: "${file:/ca_mode}", CAFile: "/ca.pem"},
					},
					Locations: []config.LocationConfig{{
						RouteID: strPtrTest("tls-owner-route"),
						Match:   config.MatchConfig{Type: "prefix", Path: "/"},
						Return:  200,
					}},
				},
				{
					Listen:      "127.0.0.1:8443",
					ServerNames: []string{"sibling.example.com"},
					Locations: []config.LocationConfig{{
						RouteID: strPtrTest("sibling-restricted"),
						Match:   config.MatchConfig{Type: "prefix", Path: "/"},
						Return:  200,
						Sharing: &config.SharingConfig{Mode: "restricted"},
					}},
				},
			},
		}
		effRequire, _ := sharedListenerRaw.Clone()
		effRequire.Servers[0].TLS.ClientAuth.Mode = "require"
		effRequest, _ := sharedListenerRaw.Clone()
		effRequest.Servers[0].TLS.ClientAuth.Mode = "request"

		diagsReq, completeReq := config.LintLocationSharingFindingsWithRaw(sharedListenerRaw, effRequire, 1, 0, true)
		diagsOpt, completeOpt := config.LintLocationSharingFindingsWithRaw(sharedListenerRaw, effRequest, 1, 0, true)
		if completeReq || completeOpt {
			t.Fatalf("expected complete=false when sibling block on listener uses file-backed client_auth.mode, got %v / %v", completeReq, completeOpt)
		}
		if !reflect.DeepEqual(diagsReq, diagsOpt) {
			t.Fatalf("listener-wide file-backed client_auth leaked into LintLocationSharingFindingsWithRaw: require=%+v vs request=%+v", diagsReq, diagsOpt)
		}

		repTransition := s.BuildSharingPlanReport(sharedListenerRaw, effRequire, sharedListenerRaw, effRequest, true, nil, true)
		for _, f := range repTransition.IntentFindings {
			if f.Created {
				t.Fatalf("changing another block's file-backed client_auth.mode from require to request created a plan finding: %+v", f)
			}
		}
	})

	t.Run("Finding 3: replacing an inline authorization plugin produces uncertain audience delta", func(t *testing.T) {
		before := &config.Config{
			Plugins: map[string]config.PluginConfig{
				"inline_authz": {
					Inline: "AGFzbQEAAA==",
					Type:   "middleware",
				},
			},
			Servers: []config.ServerConfig{{
				Listen: "127.0.0.1:8080",
				Locations: []config.LocationConfig{{
					RouteID: strPtrTest("protected"),
					Match:   config.MatchConfig{Type: "prefix", Path: "/"},
					Plugins: []string{"inline_authz"},
					Return:  200,
				}},
			}},
		}
		after, _ := before.Clone()
		after.Plugins["inline_authz"] = config.PluginConfig{
			Inline: "AGFzbQEBBB==",
			Type:   "middleware",
		}

		s := newTestServer(t, config.AdminConfig{}, Deps{})
		rep := s.BuildSharingPlanReport(before, before, after, after, true, nil, true)
		if len(rep.Entries) != 1 || rep.Entries[0].Class != AudienceDeltaUncertain || !rep.Entries[0].RequiresAcknowledgement || !rep.Entries[0].TriggersRetirement {
			t.Fatalf("Finding 3: replacing inline plugin bytes must classify as uncertain with ack and retirement, got %+v", rep.Entries)
		}
	})

	t.Run("Finding 5: 1 MiB page limit bounds complete serialized response including blocks and backend_groups", func(t *testing.T) {
		longHostPrefix := strings.Repeat("h", 220)
		longPathPrefix := "/" + strings.Repeat("p", 900)
		servers := make([]config.ServerConfig, 50)
		for i := range servers {
			names := make([]string, 100)
			for k := range names {
				names[k] = fmt.Sprintf("%s-%d-%d.example.com", longHostPrefix, i, k)
			}
			servers[i] = config.ServerConfig{
				Name:        fmt.Sprintf("block-%d-%s", i, strings.Repeat("n", 200)),
				Listen:      fmt.Sprintf("127.0.0.1:%d", 10000+i),
				ServerNames: names,
				Locations: []config.LocationConfig{{
					RouteID:   strPtrTest(fmt.Sprintf("route-%02d", i)),
					Match:     config.MatchConfig{Type: "prefix", Path: fmt.Sprintf("%s/%d", longPathPrefix, i)},
					ProxyPass: "http://shared-pool",
					Sharing: &config.SharingConfig{
						Mode:             "restricted",
						AudienceLabel:    strPtrTest(strings.Repeat("a", 60)),
						ExternalEnforcer: strPtrTest(strings.Repeat("e", 60)),
					},
				}},
			}
		}
		bigCfg := &config.Config{
			Upstreams: []config.UpstreamConfig{{
				Name:    "shared-pool",
				Servers: []config.UpstreamServer{{Address: "127.0.0.1:9000", Weight: 1}},
			}},
			Servers: servers,
		}

		s := newTestServer(t, config.AdminConfig{}, Deps{
			LiveSnapshot: func() server.LiveSnapshot {
				return server.LiveSnapshot{Generation: 1, RawConfig: bigCfg, EffectiveConfig: bigCfg}
			},
		})

		cursor := ""
		seenEntries := 0
		pages := 0
		for {
			page, err := s.BuildSharingViewPage(cursor, 200)
			if err != nil {
				t.Fatalf("BuildSharingViewPage(%q): %v", cursor, err)
			}
			pages++
			rawPage, err := json.Marshal(page)
			if err != nil {
				t.Fatalf("Marshal page: %v", err)
			}
			if len(rawPage) > SharingMaxPageBytes {
				t.Fatalf("Finding 5: page %d serialized to %d bytes, exceeding 1 MiB (%d bytes)", pages, len(rawPage), SharingMaxPageBytes)
			}
			if len(page.Entries) == 0 {
				t.Fatalf("page %d returned 0 entries", pages)
			}
			seenEntries += len(page.Entries)
			if page.NextCursor == "" {
				break
			}
			cursor = page.NextCursor
		}
		if seenEntries != 50 || pages < 2 {
			t.Fatalf("expected 50 entries across multiple <=1 MiB pages, got %d entries across %d page(s)", seenEntries, pages)
		}
	})
}

func TestCompleteWithdrawalAndKeepOpenEligibility(t *testing.T) {
	boolPtr := func(b bool) *bool { return &b }

	baseCfg := &config.Config{
		Servers: []config.ServerConfig{{
			Listen:      "127.0.0.1:8080",
			ServerNames: []string{"dash.example.com"},
			Locations: []config.LocationConfig{
				{
					RouteID:   strPtrTest("dash"),
					Match:     config.MatchConfig{Type: "prefix", Path: "/dash"},
					ProxyPass: "http://127.0.0.1:9001",
					Sharing:   &config.SharingConfig{Mode: "restricted"},
				},
				{
					Match:     config.MatchConfig{Type: "prefix", Path: "/no-id"},
					ProxyPass: "http://127.0.0.1:9001",
				},
			},
		}},
	}

	// 1. location_set_withdrawn is repeatable and works by route_id OR by selector without route_id.
	if !IsPatchOpRepeatable(patchRequest{Op: "location_set_withdrawn"}) {
		t.Fatal("location_set_withdrawn must be classified as repeatable")
	}
	c1, _ := baseCfg.Clone()
	msg1, err := applyPatch(c1, patchRequest{
		Op:        "location_set_withdrawn",
		RouteID:   strPtrTest("dash"),
		Withdrawn: boolPtr(true),
	})
	if err != nil || !c1.Servers[0].Locations[0].Withdrawn || !strings.Contains(msg1, "withdrawn gate enabled") {
		t.Fatalf("location_set_withdrawn by route_id failed: msg=%q err=%v", msg1, err)
	}
	// Works without route_id using selector coordinates.
	msg2, err := applyPatch(c1, patchRequest{
		Op:          "location_set_withdrawn",
		Listen:      "127.0.0.1:8080",
		ServerNames: []string{"dash.example.com"},
		MatchType:   "prefix",
		Path:        "/no-id",
		Withdrawn:   boolPtr(true),
	})
	if err != nil || !c1.Servers[0].Locations[1].Withdrawn || !strings.Contains(msg2, "withdrawn gate enabled") {
		t.Fatalf("location_set_withdrawn by selector without route_id failed: msg=%q err=%v", msg2, err)
	}
	// Clear withdrawn gate.
	msg3, err := applyPatch(c1, patchRequest{
		Op:        "location_set_withdrawn",
		RouteID:   strPtrTest("dash"),
		Withdrawn: boolPtr(false),
	})
	if err != nil || c1.Servers[0].Locations[0].Withdrawn || !strings.Contains(msg3, "withdrawn gate cleared") {
		t.Fatalf("location_set_withdrawn(false) failed: msg=%q err=%v", msg3, err)
	}
	// Error cases for location_set_withdrawn.
	if _, err := applyPatch(c1, patchRequest{Op: "location_set_withdrawn", RouteID: strPtrTest("dash")}); err == nil {
		t.Fatal("expected missing withdrawn payload to be rejected")
	}
	if _, err := applyPatch(c1, patchRequest{Op: "location_set_withdrawn", Withdrawn: boolPtr(true)}); err == nil {
		t.Fatal("expected missing target to be rejected")
	}

	// 2. Plan delta for withdrawn = true (narrowed, keep_open_eligible = false, retirement_bound = 2s)
	//    and withdrawn = false (widened, requires_acknowledgement = true).
	exReg := respwriter.NewExchangeRegistry()
	exReg.SetInitialGeneration(1)
	reqDummy, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://dash.example.com/dash", nil)
	_, _, _, relEx := exReg.Admit(httptest.NewRecorder(), reqDummy, respwriter.EntryCoord{
		GenID:         1,
		ListenAddr:    "127.0.0.1:8080",
		ServerIndex:   0,
		LocationIndex: 0,
		RouteID:       "dash",
	})
	defer relEx()

	s := newTestServer(t, config.AdminConfig{}, Deps{
		LiveSnapshot: func() server.LiveSnapshot {
			return server.LiveSnapshot{
				Generation:      1,
				RawConfig:       baseCfg,
				EffectiveConfig: baseCfg,
				Exchanges:       exReg,
			}
		},
	})

	withdrawnCand, _ := baseCfg.Clone()
	withdrawnCand.Servers[0].Locations[0].Withdrawn = true
	repWithdraw := s.BuildSharingPlanReport(baseCfg, baseCfg, withdrawnCand, withdrawnCand, true, nil, true)
	if len(repWithdraw.Entries) != 1 {
		t.Fatalf("expected 1 delta entry, got %+v", repWithdraw.Entries)
	}
	dWithdraw := repWithdraw.Entries[0]
	if dWithdraw.Class != AudienceDeltaNarrowed || !dWithdraw.TriggersRetirement || dWithdraw.KeepOpenEligible || dWithdraw.RetirementBound != "2s" || dWithdraw.OpenExchangesSnapshot != 1 {
		t.Fatalf("unexpected withdrawal delta: %+v", dWithdraw)
	}

	repRestore := s.BuildSharingPlanReport(withdrawnCand, withdrawnCand, baseCfg, baseCfg, true, nil, true)
	if len(repRestore.Entries) != 1 || repRestore.Entries[0].Class != AudienceDeltaWidened || !repRestore.Entries[0].RequiresAcknowledgement || repRestore.Entries[0].TriggersRetirement {
		t.Fatalf("unexpected restore delta: %+v", repRestore.Entries)
	}

	// 3. Point 1: Pure uncertain change (backend target change) sets KeepOpenEligible = true,
	//    while mixed change (adding CIDR restriction + backend target change) sets
	//    Class = uncertain AND KeepOpenEligible = false!
	pureUncertainCand, _ := baseCfg.Clone()
	pureUncertainCand.Servers[0].Locations[0].ProxyPass = "http://127.0.0.1:9002"
	repPure := s.BuildSharingPlanReport(baseCfg, baseCfg, pureUncertainCand, pureUncertainCand, true, nil, true)
	if len(repPure.Entries) != 1 || repPure.Entries[0].Class != AudienceDeltaUncertain || !repPure.Entries[0].TriggersRetirement || !repPure.Entries[0].KeepOpenEligible ||
		repPure.Entries[0].AudienceReasonCode != SharingAudienceReasonRouteTarget {
		t.Fatalf("pure uncertain change must have KeepOpenEligible=true, got %+v", repPure.Entries)
	}

	mixedCand, _ := pureUncertainCand.Clone()
	mixedCand.Servers[0].Locations[0].Auth = &config.AuthConfig{Allow: []string{"10.0.0.0/8"}}
	repMixed := s.BuildSharingPlanReport(baseCfg, baseCfg, mixedCand, mixedCand, true, nil, true)
	if len(repMixed.Entries) != 1 || repMixed.Entries[0].Class != AudienceDeltaUncertain || !repMixed.Entries[0].TriggersRetirement || repMixed.Entries[0].KeepOpenEligible ||
		repMixed.Entries[0].AudienceReasonCode != "" {
		t.Fatalf("Point 1: mixed narrowing + uncertain change must have Class=uncertain and KeepOpenEligible=false, got %+v", repMixed.Entries)
	}
	extraChange, _ := pureUncertainCand.Clone()
	extraChange.Servers[0].Locations[0].RateLimit = &config.RateLimitConfig{Enabled: true, Rate: 1, Burst: 2, Key: "ip"}
	repExtra := s.BuildSharingPlanReport(baseCfg, baseCfg, extraChange, extraChange, true, nil, true)
	if len(repExtra.Entries) != 1 || repExtra.Entries[0].AudienceReasonCode != SharingAudienceReasonRouteTarget {
		t.Fatalf("non-audience changes do not change the classified audience reason: %+v", repExtra.Entries)
	}
	extraUpstream, _ := pureUncertainCand.Clone()
	extraUpstream.Upstreams = append(extraUpstream.Upstreams, config.UpstreamConfig{Name: "other"})
	repUpstream := s.BuildSharingPlanReport(baseCfg, baseCfg, extraUpstream, extraUpstream, true, nil, true)
	if len(repUpstream.Entries) != 1 || repUpstream.Entries[0].AudienceReasonCode != SharingAudienceReasonRouteTarget {
		t.Fatalf("the reason does not certify unrelated upstream edits: %+v", repUpstream.Entries)
	}
	poolBefore, _ := baseCfg.Clone()
	poolBefore.Upstreams = []config.UpstreamConfig{{Name: "destination", Servers: []config.UpstreamServer{{Address: "127.0.0.1:9003"}}}}
	poolAfter, _ := poolBefore.Clone()
	poolAfter.Servers[0].Locations[0].ProxyPass = "http://destination"
	poolAfter.Upstreams[0].Servers[0].Address = "127.0.0.1:9004"
	repPool := s.BuildSharingPlanReport(poolBefore, poolBefore, poolAfter, poolAfter, true, nil, true)
	if len(repPool.Entries) != 1 || repPool.Entries[0].AudienceReasonCode != "" {
		t.Fatalf("a target change plus altered destination membership must not receive the reason: %+v", repPool.Entries)
	}

	// 4. diffConfigs covers Withdrawn false->true and true->false (with warning),
	//    plus location_set_withdrawn error branches and SharingView LastRetirement population.
	diffWithdraw := diffConfigs(baseCfg, withdrawnCand)
	if len(diffWithdraw.Modifications) == 0 {
		t.Fatalf("expected Modifications diff entry when setting Withdrawn=true, got %+v", diffWithdraw)
	}
	diffRestore := diffConfigs(withdrawnCand, baseCfg)
	if len(diffRestore.Modifications) == 0 || len(diffRestore.Warnings) == 0 {
		t.Fatalf("expected Modifications diff entry and warning when clearing Withdrawn=true, got %+v", diffRestore)
	}

	// Additional location_set_withdrawn branches (Enabled fallback, mismatched route_id, unknown route_id, bad location target).
	if _, err := applyPatch(c1, patchRequest{
		Op:      "location_set_withdrawn",
		RouteID: strPtrTest("dash"),
		Enabled: boolPtr(true),
	}); err != nil {
		t.Fatalf("location_set_withdrawn via Enabled fallback: %v", err)
	}
	if _, err := applyPatch(c1, patchRequest{
		Op:          "location_set_withdrawn",
		Listen:      "127.0.0.1:8080",
		ServerNames: []string{"dash.example.com"},
		MatchType:   "prefix",
		Path:        "/dash",
		RouteID:     strPtrTest("wrong-id"),
		Withdrawn:   boolPtr(true),
	}); err == nil {
		t.Fatal("expected mismatched route_id to fail")
	}
	if _, err := applyPatch(c1, patchRequest{
		Op:        "location_set_withdrawn",
		RouteID:   strPtrTest("nonexistent-id"),
		Withdrawn: boolPtr(true),
	}); err == nil {
		t.Fatal("expected unknown route_id to fail")
	}
	if _, err := applyPatch(c1, patchRequest{
		Op:        "location_set_withdrawn",
		Listen:    "127.0.0.1:9999",
		Path:      "/missing",
		Withdrawn: boolPtr(true),
	}); err == nil {
		t.Fatal("expected missing location target to fail")
	}

	// Populate LastRetirementResults on exReg and verify BuildSharingViewPage attaches LastRetirement
	// both by route_id ("dash") and by coordinate (0, 1 for "/no-id").
	waitRet := exReg.PublishGeneration(1, 2, []respwriter.EntryTransition{
		{
			FromServerIndex:   0,
			FromLocationIndex: 0,
			FromRouteID:       "dash",
			ToServerIndex:     0,
			ToLocationIndex:   0,
			ToRouteID:         "dash",
			Retire:            true,
			Mandatory:         true,
			DisplayLabel:      "dash",
		},
		{
			FromServerIndex:   0,
			FromLocationIndex: 1,
			ToServerIndex:     0,
			ToLocationIndex:   1,
			Retire:            true,
			Mandatory:         true,
			DisplayLabel:      "/no-id",
		},
	})
	go func() {
		relEx()
	}()
	_ = waitRet()

	sGen2 := newTestServer(t, config.AdminConfig{}, Deps{
		LiveSnapshot: func() server.LiveSnapshot {
			return server.LiveSnapshot{
				Generation:      2,
				RawConfig:       baseCfg,
				EffectiveConfig: baseCfg,
				Exchanges:       exReg,
			}
		},
	})
	viewWithRet, err := sGen2.BuildSharingViewPage("", 50)
	if err != nil {
		t.Fatalf("BuildSharingViewPage with LastRetirement: %v", err)
	}
	if len(viewWithRet.Entries) != 2 || viewWithRet.Entries[0].Serving.LastRetirement == nil || viewWithRet.Entries[1].Serving.LastRetirement == nil {
		t.Fatalf("expected LastRetirement on both entries in SharingViewPage, got %+v", viewWithRet.Entries)
	}
}

func TestAudit653ADRWithdrawalCoordinatesDecode(t *testing.T) {
	var req patchApplyRequest
	body := `{"base_version":"version","ops":[{"op":"location_set_withdrawn","withdrawn":true,"server_index":0,"location_index":0}]}`
	if err := decodePatchJSON(strings.NewReader(body), &req); err != nil {
		t.Fatalf("ADR 0026 withdrawal coordinate wire shape rejected: %v", err)
	}
	if len(req.Ops) != 1 || req.Ops[0].ServerIndex == nil || *req.Ops[0].ServerIndex != 0 || req.Ops[0].LocationIndex == nil || *req.Ops[0].LocationIndex != 0 {
		t.Fatalf("unexpected decoded op: %+v", req.Ops)
	}

	// Verify applyPatch works for both server_index+location_index and route_selector wire shapes.
	cfg := &config.Config{
		Servers: []config.ServerConfig{{
			Listen: "127.0.0.1:8080",
			Locations: []config.LocationConfig{{
				RouteID: strPtrTest("dash"),
				Match:   config.MatchConfig{Type: "prefix", Path: "/dash"},
				Return:  200,
			}},
		}},
	}
	if _, err := applyPatch(cfg, req.Ops[0]); err != nil || !cfg.Servers[0].Locations[0].Withdrawn {
		t.Fatalf("applyPatch with server_index+location_index failed: %v", err)
	}
	if id := resolvePatchOpAuditIdentity(cfg, req.Ops[0]); id.ResourceID != "dash" {
		t.Fatalf("expected resolvePatchOpAuditIdentity ResourceID=dash, got %+v", id)
	}
	if !req.Ops[0].usesPositionalCoordinates() {
		t.Fatal("expected usesPositionalCoordinates=true for server_index+location_index")
	}

	var reqSel patchApplyRequest
	bodySel := `{"base_version":"version","ops":[{"op":"location_set_withdrawn","withdrawn":false,"route_selector":{"route_id":"dash","server_index":0,"location_index":0}}]}`
	if err := decodePatchJSON(strings.NewReader(bodySel), &reqSel); err != nil {
		t.Fatalf("ADR 0026 route_selector wire shape rejected: %v", err)
	}
	if _, err := applyPatch(cfg, reqSel.Ops[0]); err != nil || cfg.Servers[0].Locations[0].Withdrawn {
		t.Fatalf("applyPatch with route_selector failed: %v", err)
	}

	// Out-of-bounds or partial server_index/location_index is rejected cleanly.
	idxZero := 0
	idxOOB := 9
	boolTrue := true
	if _, err := applyPatch(cfg, patchRequest{Op: "location_set_withdrawn", Withdrawn: &boolTrue, ServerIndex: &idxZero}); err == nil {
		t.Fatal("expected partial server_index without location_index to fail")
	}
	if _, err := applyPatch(cfg, patchRequest{Op: "location_set_withdrawn", Withdrawn: &boolTrue, ServerIndex: &idxOOB, LocationIndex: &idxZero}); err == nil {
		t.Fatal("expected out-of-range server_index to fail")
	}
	if _, err := applyPatch(cfg, patchRequest{Op: "location_set_withdrawn", Withdrawn: &boolTrue, ServerIndex: &idxZero, LocationIndex: &idxOOB}); err == nil {
		t.Fatal("expected out-of-range location_index to fail")
	}
}

func TestFifth653CORSMixedPreview(t *testing.T) {
	id := "api"
	before := &config.Config{
		Servers: []config.ServerConfig{{
			Listen: "127.0.0.1:8080",
			Locations: []config.LocationConfig{{
				RouteID:   &id,
				Match:     config.MatchConfig{Type: "prefix", Path: "/"},
				ProxyPass: "http://127.0.0.1:9001",
				CORS: &config.CORSConfig{
					Enabled:          true,
					AllowedOrigins:   []string{"https://old.example"},
					AllowCredentials: true,
				},
			}},
		}},
	}
	after, _ := before.Clone()
	after.Servers[0].Locations[0].CORS.AllowedOrigins = []string{"https://old.example", "https://new.example"}
	after.Servers[0].Locations[0].CORS.AllowCredentials = false

	s := newTestServer(t, config.AdminConfig{}, Deps{})
	rep := s.BuildSharingPlanReport(before, before, after, after, true, nil, true)
	if len(rep.Entries) != 1 {
		t.Fatalf("expected 1 delta entry, got %+v", rep.Entries)
	}
	d := rep.Entries[0]
	if d.Class != AudienceDeltaUncertain || !d.TriggersRetirement || d.KeepOpenEligible || d.RetirementBound != "2s" {
		t.Fatalf("expected mixed CORS change to be uncertain, triggers_retirement=true, keep_open_eligible=false, got %+v", d)
	}
	pub := server.ComputePublishEntryTransitions(before, before, nil, after, after, nil, nil, []string{"api"})
	if len(pub) != 1 || !pub[0].Retire || !pub[0].Mandatory || pub[0].KeepOpen {
		t.Fatalf("expected publish transition to enforce mandatory retirement even with keep_open_entries, got %+v", pub)
	}

	// Reverse mixed direction: remove origin while enabling credentials.
	repRev := s.BuildSharingPlanReport(after, after, before, before, true, nil, true)
	if len(repRev.Entries) != 1 || repRev.Entries[0].Class != AudienceDeltaUncertain || !repRev.Entries[0].TriggersRetirement || repRev.Entries[0].KeepOpenEligible {
		t.Fatalf("expected reverse mixed CORS change to be uncertain with keep_open_eligible=false, got %+v", repRev.Entries)
	}
	pubRev := server.ComputePublishEntryTransitions(after, after, nil, before, before, nil, nil, []string{"api"})
	if len(pubRev) != 1 || !pubRev[0].Retire || !pubRev[0].Mandatory || pubRev[0].KeepOpen {
		t.Fatalf("expected reverse mixed CORS publish transition to enforce mandatory retirement, got %+v", pubRev)
	}
}

func TestSixth653StatusDoesNotMisattributeRemovedExchanges(t *testing.T) {
	t.Run("removed-entry-and-still-draining-websocket-not-charged-to-replacement-or-idless", func(t *testing.T) {
		reg := respwriter.NewExchangeRegistry()
		reg.Grace = 500 * time.Millisecond
		reg.Bound = 1 * time.Second
		reg.SetInitialGeneration(1)

		req := httptest.NewRequest(http.MethodGet, "http://example.com/old", nil)
		_, _, _, releaseHTTP := reg.Admit(httptest.NewRecorder(), req, respwriter.EntryCoord{
			GenID:         1,
			ListenAddr:    "127.0.0.1:8080",
			ServerIndex:   0,
			LocationIndex: 0,
			RouteID:       "removed-entry",
		})

		// Also admit a hijacked WebSocket on a removed ID-less entry at (0, 1) that stays open while draining.
		cProxy, cPeer := net.Pipe()
		defer cProxy.Close()
		defer cPeer.Close()
		go func() { _, _ = io.Copy(io.Discard, cPeer) }()
		wsReq := httptest.NewRequest(http.MethodGet, "http://example.com/ws-old", nil)
		wsReq.Header.Set("Upgrade", "websocket")
		wWS, _, _, releaseWS := reg.Admit(&adminHijackRecorder{ResponseRecorder: httptest.NewRecorder(), conn: cProxy}, wsReq, respwriter.EntryCoord{
			GenID:         1,
			ListenAddr:    "127.0.0.1:8080",
			ServerIndex:   0,
			LocationIndex: 1,
		})
		if hj, ok := wWS.(http.Hijacker); ok {
			conn, _, err := hj.Hijack()
			if err != nil {
				t.Fatal(err)
			}
			_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n"))
		}

		wait := reg.PublishGeneration(1, 2, []respwriter.EntryTransition{
			{
				FromServerIndex:   0,
				FromLocationIndex: 0,
				FromRouteID:       "removed-entry",
				Removed:           true,
				Retire:            true,
				Mandatory:         true,
			},
			{
				FromServerIndex:   0,
				FromLocationIndex: 1,
				Removed:           true,
				Retire:            true,
				Mandatory:         true,
			},
		})

		newID := "new-entry"
		current := &config.Config{
			Servers: []config.ServerConfig{{
				Listen: "127.0.0.1:8080",
				Locations: []config.LocationConfig{
					{
						RouteID: &newID,
						Match:   config.MatchConfig{Type: "prefix", Path: "/new"},
						Return:  200,
					},
					{
						Match:  config.MatchConfig{Type: "prefix", Path: "/idless-replacement"},
						Return: 200,
					},
				},
			}},
		}
		s := newTestServer(t, config.AdminConfig{}, Deps{
			LiveSnapshot: func() server.LiveSnapshot {
				return server.LiveSnapshot{
					Generation:      2,
					RawConfig:       current,
					EffectiveConfig: current,
					Exchanges:       reg,
				}
			},
		})

		pageWhileRetiring, err := s.BuildSharingViewPage("", 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range pageWhileRetiring.Entries {
			if entry.Serving == nil || entry.Serving.OpenExchanges != 0 {
				t.Fatalf("expected 0 open exchanges on replacement entries while removed entries drain, got %+v", entry.Serving)
			}
		}

		_ = cPeer.Close()
		releaseWS()
		releaseHTTP()
		_ = wait()

		pageAfterRelease, err := s.BuildSharingViewPage("", 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range pageAfterRelease.Entries {
			if entry.Serving == nil || entry.Serving.OpenExchanges != 0 {
				t.Fatalf("expected 0 open exchanges after release, got %+v", entry.Serving)
			}
		}
	})

	t.Run("route-reorder-id-change-and-idless-surviving-exchanges", func(t *testing.T) {
		reg := respwriter.NewExchangeRegistry()
		reg.SetInitialGeneration(1)

		// Admit 1 exchange on route "alpha" at (0, 0), 0 on "beta" at (0, 1), and 1 on id-less "/anon" at (0, 2).
		_, _, _, relAlpha := reg.Admit(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://example.com/a", nil), respwriter.EntryCoord{
			GenID:         1,
			ListenAddr:    "127.0.0.1:8080",
			ServerIndex:   0,
			LocationIndex: 0,
			RouteID:       "alpha",
		})
		defer relAlpha()
		_, _, _, relAnon := reg.Admit(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://example.com/anon", nil), respwriter.EntryCoord{
			GenID:         1,
			ListenAddr:    "127.0.0.1:8080",
			ServerIndex:   0,
			LocationIndex: 2,
		})
		defer relAnon()

		// Generation 2 reorders: "beta" moves to (0, 0), "alpha" moves to (0, 2) and is renamed "alpha-v2",
		// and id-less "/anon" moves to (0, 1).
		_ = reg.PublishGeneration(1, 2, []respwriter.EntryTransition{
			{FromServerIndex: 0, FromLocationIndex: 0, FromRouteID: "alpha", ToServerIndex: 0, ToLocationIndex: 2, ToRouteID: "alpha-v2"},
			{FromServerIndex: 0, FromLocationIndex: 1, FromRouteID: "beta", ToServerIndex: 0, ToLocationIndex: 0, ToRouteID: "beta"},
			{FromServerIndex: 0, FromLocationIndex: 2, ToServerIndex: 0, ToLocationIndex: 1},
		})()

		betaID := "beta"
		alphaV2ID := "alpha-v2"
		current := &config.Config{
			Servers: []config.ServerConfig{{
				Listen: "127.0.0.1:8080",
				Locations: []config.LocationConfig{
					{RouteID: &betaID, Match: config.MatchConfig{Type: "prefix", Path: "/b"}, Return: 200},
					{Match: config.MatchConfig{Type: "prefix", Path: "/anon"}, Return: 200},
					{RouteID: &alphaV2ID, Match: config.MatchConfig{Type: "prefix", Path: "/a"}, Return: 200},
				},
			}},
		}
		s := newTestServer(t, config.AdminConfig{}, Deps{
			LiveSnapshot: func() server.LiveSnapshot {
				return server.LiveSnapshot{
					Generation:      2,
					RawConfig:       current,
					EffectiveConfig: current,
					Exchanges:       reg,
				}
			},
		})
		page, err := s.BuildSharingViewPage("", 50)
		if err != nil {
			t.Fatal(err)
		}
		gotByLocIdx := make(map[int]int)
		for _, e := range page.Entries {
			if e.Serving != nil {
				gotByLocIdx[e.Serving.Position.LocationIndex] = e.Serving.OpenExchanges
			}
		}
		if gotByLocIdx[0] != 0 || gotByLocIdx[1] != 1 || gotByLocIdx[2] != 1 {
			t.Fatalf("unexpected open exchange attribution after reorder/rename: %+v", gotByLocIdx)
		}
	})
}

type adminHijackRecorder struct {
	*httptest.ResponseRecorder
	conn net.Conn
}

func (r *adminHijackRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return r.conn, bufio.NewReadWriter(bufio.NewReader(r.conn), bufio.NewWriter(r.conn)), nil
}

func TestSixth653TLSRotationPreviewRuntimeParity(t *testing.T) {
	id := "api"
	siblingID := "sibling"
	before := &config.Config{
		Servers: []config.ServerConfig{
			{
				Listen:      "127.0.0.1:8443",
				ServerNames: []string{"a.example.test"},
				TLS:         &config.TLSConfig{Enabled: true, Cert: "/tmp/a.crt", Key: "/tmp/a.key"},
				Locations: []config.LocationConfig{{
					RouteID: &id,
					Match:   config.MatchConfig{Type: "prefix", Path: "/"},
					Return:  200,
				}},
			},
			{
				Listen:      "127.0.0.1:8443",
				ServerNames: []string{"b.example.test"},
				TLS:         &config.TLSConfig{Enabled: true, Cert: "/tmp/a.crt", Key: "/tmp/a.key"},
				Locations: []config.LocationConfig{{
					RouteID: &siblingID,
					Match:   config.MatchConfig{Type: "prefix", Path: "/"},
					Return:  200,
				}},
			},
		},
	}
	after, _ := before.Clone()
	after.Servers[0].TLS.Cert = "/tmp/b.crt"
	after.Servers[0].TLS.Key = "/tmp/b.key"

	s := newTestServer(t, config.AdminConfig{}, Deps{})
	plan := s.BuildSharingPlanReport(before, before, after, after, true, nil, true)
	pub := server.ComputePublishEntryTransitions(before, before, nil, after, after, nil, nil, nil)
	if len(plan.Entries) != 2 || len(pub) != 2 {
		t.Fatalf("expected 2 entries in plan and publish, got plan=%+v pub=%+v", plan.Entries, pub)
	}
	for i := range 2 {
		if plan.Entries[i].Class != AudienceDeltaUncertain || !plan.Entries[i].TriggersRetirement || !pub[i].Retire {
			t.Fatalf("entry %d preview/publish mismatch: plan=%+v pub=%+v", i, plan.Entries[i], pub[i])
		}
	}
}

func TestR1ShadowPoolPreviewAndPublishParity(t *testing.T) {
	for _, shadow := range []bool{false, true} {
		name := "ordinary-pool-control"
		if shadow {
			name = "pool-named-as-full-proxy-url"
		}
		t.Run(name, func(t *testing.T) {
			cfg := config.ProxyTarget("http://backend", "127.0.0.1:8080")
			rid := "private"
			cfg.Servers[0].Locations[0].RouteID = &rid
			cfg.Upstreams = []config.UpstreamConfig{{
				Name:    "backend",
				Servers: []config.UpstreamServer{{Address: "127.0.0.1:9001"}},
			}}
			if shadow {
				cfg.Upstreams = append(cfg.Upstreams, config.UpstreamConfig{
					Name:    "http://backend",
					Servers: []config.UpstreamServer{{Address: "127.0.0.1:9001"}},
				})
			}
			before, err := config.NewCandidate(cfg)
			if err != nil {
				t.Fatal(err)
			}
			next, _ := cfg.Clone()
			next.Upstreams[0].Servers[0].Address = "127.0.0.1:9002"
			after, err := config.NewCandidate(next)
			if err != nil {
				t.Fatal(err)
			}
			s := newTestServer(t, config.AdminConfig{}, Deps{})
			rep := s.BuildSharingPlanReport(before.Raw, before.Effective, after.Raw, after.Effective, true, nil, true)
			pub := server.ComputePublishEntryTransitions(before.Raw, before.Effective, nil, after.Raw, after.Effective, nil, nil, nil)
			if len(rep.Entries) != 1 || rep.Entries[0].Class != AudienceDeltaUncertain || !rep.Entries[0].TriggersRetirement {
				t.Fatalf("preview missed upstream membership change (shadow=%v): %+v", shadow, rep.Entries)
			}
			if len(pub) != 1 || !pub[0].Retire {
				t.Fatalf("publish missed upstream membership change (shadow=%v): %+v", shadow, pub)
			}
		})
	}
}

func TestFallbackDependencySharingPreviewPublishAndPostcondition(t *testing.T) {
	cfg := config.ProxyTarget("https://primary", "127.0.0.1:8080")
	cfg.Servers[0].Locations[0].RouteID = strPtrTest("app")
	cfg.Upstreams = []config.UpstreamConfig{
		{Name: "primary", Discovery: &config.DiscoveryConfig{Type: "dns", Target: "origin.example.test:443"}, FallbackUpstream: "reserve"},
		{Name: "reserve", Servers: []config.UpstreamServer{{Address: "127.0.0.1:8443"}},
			BackendTLS: &config.BackendTLSConfig{ServerName: "reserve.example.test"}},
		{Name: "other", Servers: []config.UpstreamServer{{Address: "127.0.0.1:9443"}}},
	}
	t.Setenv("JUL_TEST_FALLBACK_TARGET", "reserve")
	refFile := filepath.Join(t.TempDir(), "reserve.txt")
	if err := os.WriteFile(refFile, []byte("reserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name      string
		edit      func(*config.Config)
		want      bool
		reference string
	}{
		{"reserve reference", func(c *config.Config) { c.Upstreams[0].FallbackUpstream = "other" }, true, "reserve"},
		{"reserve removed", func(c *config.Config) { c.Upstreams[0].FallbackUpstream = "" }, true, "reserve"},
		{"reserve address", func(c *config.Config) { c.Upstreams[1].Servers[0].Address = "127.0.0.1:8444" }, true, "reserve"},
		{"reserve TLS identity", func(c *config.Config) { c.Upstreams[1].BackendTLS.ServerName = "new.example.test" }, true, "reserve"},
		{"unused pool", func(c *config.Config) { c.Upstreams[2].Servers[0].Address = "127.0.0.1:9444" }, false, "reserve"},
		{"environment-backed reserve", func(c *config.Config) { c.Upstreams[1].Servers[0].Address = "127.0.0.1:8444" }, true, "${env:JUL_TEST_FALLBACK_TARGET}"},
		{"file-backed potential destination", func(c *config.Config) { c.Upstreams[2].Servers[0].Address = "127.0.0.1:9444" }, true, "${file:" + refFile + "}"},
	} {
		t.Run(test.name, func(t *testing.T) {
			base, err := cfg.Clone()
			if err != nil {
				t.Fatal(err)
			}
			base.Upstreams[0].FallbackUpstream = test.reference
			before, err := config.NewCandidate(base)
			if err != nil {
				t.Fatal(err)
			}
			next, err := base.Clone()
			if err != nil {
				t.Fatal(err)
			}
			test.edit(next)
			after, err := config.NewCandidate(next)
			if err != nil {
				t.Fatal(err)
			}
			current := before.Raw
			s := newTestServer(t, config.AdminConfig{}, Deps{
				LiveSnapshot: func() server.LiveSnapshot {
					return server.LiveSnapshot{Generation: 1, RawConfig: current, EffectiveConfig: current}
				},
			})
			rep := s.BuildSharingPlanReport(before.Raw, before.Effective, after.Raw, after.Effective, true, nil, true)
			pub := server.ComputePublishEntryTransitions(before.Raw, before.Effective, nil, after.Raw, after.Effective, nil, nil, nil)
			if _, fileBacked := config.SecretRefSchemes(test.reference); fileBacked && rep.FileBackedEntryCount != 1 {
				t.Errorf("reference-backed destination missing file input notice: %+v", rep.FileBackedEntries)
			}
			if got := s.keyedAccessFingerprint(before.Raw, 0, 0) != s.keyedAccessFingerprint(after.Raw, 0, 0); got != test.want {
				t.Errorf("access fingerprint changed=%t, want %t", got, test.want)
			}
			if len(pub) != 1 || pub[0].Retire != test.want {
				t.Errorf("publish transitions = %+v, want retire=%t on app", pub, test.want)
			}
			if !test.want {
				if len(rep.Entries) != 0 || rep.RequiresAcknowledgement {
					t.Errorf("unused pool edit affected preview: %+v", rep)
				}
				return
			}
			if len(rep.Entries) != 1 || rep.Entries[0].Class != AudienceDeltaUncertain ||
				!rep.RequiresAcknowledgement || !rep.Entries[0].TriggersRetirement || !rep.Entries[0].KeepOpenEligible {
				t.Fatalf("preview missed an uncertain destination change: %+v", rep.Entries)
			}
			keep := server.ComputePublishEntryTransitions(before.Raw, before.Effective, nil, after.Raw, after.Effective, nil, nil, []string{"app"})
			if len(keep) != 1 || keep[0].Retire || !keep[0].KeepOpen {
				t.Errorf("keep-open override not honored: %+v", keep)
			}
			post := rep.Postcondition
			if post == nil || post.Status != "available" || len(post.Entries) != 1 {
				t.Fatalf("missing destination postcondition: %+v", post)
			}
			current, err = before.Raw.Clone()
			if err != nil {
				t.Fatal(err)
			}
			current.Global.LogLevel = "debug"
			eval := s.EvaluatePostcondition(SharingPostconditionEvaluateRequest{
				PostconditionVersion: post.PostconditionVersion, KeyID: post.KeyID,
				BaseConfigDigest: post.BaseConfigDigest, CandidateConfigDigest: post.CandidateConfigDigest,
				Repeatable: post.Repeatable, Entries: post.Entries,
			}, true)
			if eval.Result != PostconditionResultDiverged || eval.Access != "differs" {
				t.Fatalf("postcondition accepted a different destination: %+v", eval)
			}
		})
	}
}

func TestR3AuthDependencyExpansionPreviewPublishAndIdentity(t *testing.T) {
	for _, changedName := range []string{"unused", "authpool", "jwkspool"} {
		t.Run(changedName, func(t *testing.T) {
			ridFwd := "private-fwd"
			ridJWT := "private-jwt"
			ridPub := "public-unrelated"
			cfg := &config.Config{
				Upstreams: []config.UpstreamConfig{
					{Name: "authpool", Servers: []config.UpstreamServer{{Address: "127.0.0.1:9001"}}},
					{Name: "jwkspool", Servers: []config.UpstreamServer{{Address: "127.0.0.1:9002"}}},
					{Name: "unused", Servers: []config.UpstreamServer{{Address: "127.0.0.1:9011"}}},
				},
				Servers: []config.ServerConfig{{
					Listen: "127.0.0.1:8080",
					Locations: []config.LocationConfig{
						{
							RouteID:   &ridFwd,
							Match:     config.MatchConfig{Type: "prefix", Path: "/fwd"},
							ProxyPass: "http://127.0.0.1:9000",
							Auth:      &config.AuthConfig{ForwardAuth: &config.ForwardAuthConfig{URL: "http://authpool/check"}},
						},
						{
							RouteID:   &ridJWT,
							Match:     config.MatchConfig{Type: "prefix", Path: "/jwt"},
							ProxyPass: "http://127.0.0.1:9000",
							Auth:      &config.AuthConfig{JWT: &config.JWTAuthConfig{JWKSURL: "https://jwkspool/.well-known/jwks.json"}},
						},
						{
							RouteID:   &ridPub,
							Match:     config.MatchConfig{Type: "prefix", Path: "/pub"},
							ProxyPass: "http://127.0.0.1:9000",
						},
					},
				}},
			}
			before, err := config.NewCandidate(cfg)
			if err != nil {
				t.Fatal(err)
			}
			next, _ := cfg.Clone()
			for i := range next.Upstreams {
				if next.Upstreams[i].Name == changedName {
					next.Upstreams[i].Servers[0].Address = "127.0.0.1:9099"
				}
			}
			after, err := config.NewCandidate(next)
			if err != nil {
				t.Fatal(err)
			}

			s := newTestServer(t, config.AdminConfig{}, Deps{})
			rep := s.BuildSharingPlanReport(before.Raw, before.Effective, after.Raw, after.Effective, true, nil, true)
			pub := server.ComputePublishEntryTransitions(before.Raw, before.Effective, nil, after.Raw, after.Effective, nil, nil, nil)

			fwdFPChanged := s.keyedAccessFingerprint(before.Raw, 0, 0) != s.keyedAccessFingerprint(after.Raw, 0, 0)
			jwtFPChanged := s.keyedAccessFingerprint(before.Raw, 0, 1) != s.keyedAccessFingerprint(after.Raw, 0, 1)
			pubFPChanged := s.keyedAccessFingerprint(before.Raw, 0, 2) != s.keyedAccessFingerprint(after.Raw, 0, 2)

			wantFwd := changedName == "authpool"
			wantJWT := changedName == "jwkspool"

			if pubFPChanged {
				t.Fatal("unrelated public route access fingerprint must not change")
			}
			if fwdFPChanged != wantFwd {
				t.Fatalf("forward_auth fingerprint changed=%v, want %v", fwdFPChanged, wantFwd)
			}
			if jwtFPChanged != wantJWT {
				t.Fatalf("jwt fingerprint changed=%v, want %v", jwtFPChanged, wantJWT)
			}
			if len(pub) != 3 || pub[0].Retire != wantFwd || pub[1].Retire != wantJWT || pub[2].Retire {
				t.Fatalf("unexpected publish transitions for %s: %+v", changedName, pub)
			}
			if !wantFwd && !wantJWT {
				if len(rep.Entries) != 0 {
					t.Fatalf("expected 0 plan entries for unused pool change, got %+v", rep.Entries)
				}
			} else {
				if len(rep.Entries) != 1 || rep.Entries[0].Class != AudienceDeltaUncertain || !rep.Entries[0].TriggersRetirement || !rep.Entries[0].KeepOpenEligible {
					t.Fatalf("unexpected plan entries for %s: %+v", changedName, rep.Entries)
				}
				// Verify keep_open_entries is honoured when only the auth pool changed (pure uncertain),
				// and overridden when combined with a mandatory CIDR narrowing.
				targetID := ridFwd
				if wantJWT {
					targetID = ridJWT
				}
				pubKeep := server.ComputePublishEntryTransitions(before.Raw, before.Effective, nil, after.Raw, after.Effective, nil, nil, []string{targetID})
				idx := 0
				if wantJWT {
					idx = 1
				}
				if pubKeep[idx].Retire || !pubKeep[idx].KeepOpen {
					t.Fatalf("expected keep_open_entries to keep pure uncertain %s change open, got %+v", changedName, pubKeep[idx])
				}

				mixedNext, _ := next.Clone()
				mixedNext.Servers[0].Locations[idx].Auth.Allow = []string{"10.0.0.0/8"}
				mixedAfter, err := config.NewCandidate(mixedNext)
				if err != nil {
					t.Fatal(err)
				}
				repMixed := s.BuildSharingPlanReport(before.Raw, before.Effective, mixedAfter.Raw, mixedAfter.Effective, true, nil, true)
				pubMixed := server.ComputePublishEntryTransitions(before.Raw, before.Effective, nil, mixedAfter.Raw, mixedAfter.Effective, nil, nil, []string{targetID})
				if len(repMixed.Entries) != 1 || repMixed.Entries[0].KeepOpenEligible || !pubMixed[idx].Retire || !pubMixed[idx].Mandatory || pubMixed[idx].KeepOpen {
					t.Fatalf("expected mandatory narrowing to override keep_open_entries on %s: plan=%+v pub=%+v", changedName, repMixed.Entries, pubMixed[idx])
				}
			}
		})
	}
}

func TestR6R9R10SharingIsolationMetadataAndSavedWithdrawn(t *testing.T) {
	t.Run("sharing-snapshot-generation-isolation-on-interleaved-publish", func(t *testing.T) {
		for _, crossPublish := range []bool{false, true} {
			name := "stable-generation-control"
			if crossPublish {
				name = "publish-between-derivation-and-counts"
			}
			t.Run(name, func(t *testing.T) {
				oldCfg := &config.Config{Servers: []config.ServerConfig{{Listen: "127.0.0.1:8080", Locations: []config.LocationConfig{{Match: config.MatchConfig{Type: "prefix", Path: "/old"}, Return: 200}}}}}
				old, err := config.NewCandidate(oldCfg)
				if err != nil {
					t.Fatal(err)
				}
				newCfg, _ := oldCfg.Clone()
				newCfg.Servers[0].Locations[0].Match.Path = "/new"
				next, err := config.NewCandidate(newCfg)
				if err != nil {
					t.Fatal(err)
				}
				reg := respwriter.NewExchangeRegistry()
				reg.SetInitialGeneration(1)
				calls := 0
				armed := false
				release := func() {}
				defer func() { release() }()
				s := newTestServer(t, config.AdminConfig{}, Deps{LiveSnapshot: func() server.LiveSnapshot {
					if !armed {
						return server.LiveSnapshot{Generation: 1, RawConfig: old.Raw, EffectiveConfig: old.Effective, Exchanges: reg}
					}
					calls++
					if crossPublish && calls >= 3 {
						if calls == 3 {
							reg.PublishGeneration(1, 2, []respwriter.EntryTransition{{Removed: true, Retire: true, Mandatory: true}})()
							_, _, _, release = reg.Admit(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://example.test/new", nil), respwriter.EntryCoord{GenID: 2})
						}
						return server.LiveSnapshot{Generation: 2, RawConfig: next.Raw, EffectiveConfig: next.Effective, Exchanges: reg}
					}
					return server.LiveSnapshot{Generation: 1, RawConfig: old.Raw, EffectiveConfig: old.Effective, Exchanges: reg}
				}})
				armed = true
				page, err := s.BuildSharingViewPage("", 50)
				if err != nil {
					t.Fatal(err)
				}
				if len(page.Entries) != 1 || page.Entries[0].Serving == nil {
					t.Fatalf("page=%+v", page)
				}
				e := page.Entries[0].Serving
				if e.Path.Text == "/old" && e.OpenExchanges != 0 {
					t.Fatalf("generation-1 entry was assigned generation-2 replacement's live exchange: %+v", e)
				}
				if crossPublish && (e.Path.Text != "/new" || e.OpenExchanges != 1) {
					t.Fatalf("expected retried generation-2 projection with /new and open=1, got path=%q open=%d", e.Path.Text, e.OpenExchanges)
				}
			})
		}

		t.Run("paginated-cursor-mismatch-and-retry-exhaustion-never-join-revisions", func(t *testing.T) {
			r1 := "route-1"
			r2 := "route-2"
			oldCfg := &config.Config{
				Servers: []config.ServerConfig{{
					Listen: "127.0.0.1:8080",
					Locations: []config.LocationConfig{
						{RouteID: &r1, Match: config.MatchConfig{Type: "prefix", Path: "/first"}, Return: 200},
						{RouteID: &r2, Match: config.MatchConfig{Type: "prefix", Path: "/old"}, Return: 200},
					},
				}},
			}
			oldCand, err := config.NewCandidate(oldCfg)
			if err != nil {
				t.Fatal(err)
			}
			newCfg, _ := oldCfg.Clone()
			newCfg.Servers[0].Locations[1].Match.Path = "/new"
			newCand, err := config.NewCandidate(newCfg)
			if err != nil {
				t.Fatal(err)
			}

			// 1. Paginated cursor request where generation 2 publishes between derivation and count capture -> must reject cursor.
			regPage := respwriter.NewExchangeRegistry()
			regPage.SetInitialGeneration(1)
			pageCalls := 0
			interleaveCursor := false
			relPage := func() {}
			defer func() { relPage() }()
			sPage := newTestServer(t, config.AdminConfig{}, Deps{
				LiveSnapshot: func() server.LiveSnapshot {
					if !interleaveCursor {
						return server.LiveSnapshot{Generation: 1, RawConfig: oldCand.Raw, EffectiveConfig: oldCand.Effective, Exchanges: regPage}
					}
					pageCalls++
					if pageCalls >= 3 {
						if pageCalls == 3 {
							tr := server.ComputePublishEntryTransitions(oldCand.Raw, oldCand.Effective, nil, newCand.Raw, newCand.Effective, nil, nil, nil)
							regPage.PublishGeneration(1, 2, tr)()
							_, _, _, relPage = regPage.Admit(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://example.test/new", nil), respwriter.EntryCoord{
								GenID:         2,
								ServerIndex:   0,
								LocationIndex: 1,
								RouteID:       r2,
							})
						}
						return server.LiveSnapshot{Generation: 2, RawConfig: newCand.Raw, EffectiveConfig: newCand.Effective, Exchanges: regPage}
					}
					return server.LiveSnapshot{Generation: 1, RawConfig: oldCand.Raw, EffectiveConfig: oldCand.Effective, Exchanges: regPage}
				},
			})
			page1, err := sPage.BuildSharingViewPage("", 1)
			if err != nil || page1.NextCursor == "" {
				t.Fatalf("page1 err=%v next_cursor=%q", err, page1.NextCursor)
			}
			interleaveCursor = true
			if _, err := sPage.BuildSharingViewPage(page1.NextCursor, 1); err == nil || !strings.Contains(err.Error(), "the configuration changed") {
				t.Fatalf("expected stale-cursor error on mid-page generation change, got %v", err)
			}

			// 2. Registry ahead of runtime snapshot across all 4 retry attempts -> must return error rather than mixed-generation page.
			regAhead := respwriter.NewExchangeRegistry()
			regAhead.SetInitialGeneration(1)
			tr := server.ComputePublishEntryTransitions(oldCand.Raw, oldCand.Effective, nil, newCand.Raw, newCand.Effective, nil, nil, nil)
			regAhead.PublishGeneration(1, 2, tr)()
			_, _, _, relAhead := regAhead.Admit(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://example.test/new", nil), respwriter.EntryCoord{
				GenID:         2,
				ServerIndex:   0,
				LocationIndex: 1,
				RouteID:       r2,
			})
			defer relAhead()
			sAhead := newTestServer(t, config.AdminConfig{}, Deps{
				LiveSnapshot: func() server.LiveSnapshot {
					return server.LiveSnapshot{Generation: 1, RawConfig: oldCand.Raw, EffectiveConfig: oldCand.Effective, Exchanges: regAhead}
				},
			})
			if _, err := sAhead.BuildSharingViewPage("", 50); err == nil {
				t.Fatal("expected error when registry generation remains ahead of runtime snapshot across retries")
			}
		})
	})

	t.Run("metadata-only-edit-on-already-withdrawn-entry", func(t *testing.T) {
		cfg := &config.Config{Servers: []config.ServerConfig{{Listen: "127.0.0.1:8080", Locations: []config.LocationConfig{{RouteID: config.String("private"), Match: config.MatchConfig{Type: "prefix", Path: "/"}, Return: 200, Withdrawn: true, Sharing: &config.SharingConfig{Mode: "restricted"}}}}}}
		b, err := config.NewCandidate(cfg)
		if err != nil {
			t.Fatal(err)
		}
		next, _ := cfg.Clone()
		next.Servers[0].Locations[0].Sharing.AudienceLabel = config.String("new label")
		a, err := config.NewCandidate(next)
		if err != nil {
			t.Fatal(err)
		}
		s := newTestServer(t, config.AdminConfig{}, Deps{})
		rep := s.BuildSharingPlanReport(b.Raw, b.Effective, a.Raw, a.Effective, true, nil, true)
		pub := server.ComputePublishEntryTransitions(b.Raw, b.Effective, nil, a.Raw, a.Effective, nil, nil, nil)
		if len(rep.Entries) != 1 || rep.Entries[0].Class != AudienceDeltaMetadataOnly || rep.Entries[0].TriggersRetirement || len(pub) != 1 || pub[0].Retire {
			t.Fatalf("metadata-only change must not trigger a fresh retirement: plan=%+v pub=%+v", rep.Entries, pub)
		}
	})

	t.Run("literal-saved-withdrawal-gate-dominates-unresolved-cidr", func(t *testing.T) {
		t.Setenv("JUL_ADVERSARIAL653_ALLOW", "10.0.0.0/8")
		cfg := &config.Config{Servers: []config.ServerConfig{{Listen: "127.0.0.1:8080", Locations: []config.LocationConfig{{Match: config.MatchConfig{Type: "prefix", Path: "/"}, Return: 200, Auth: &config.AuthConfig{Allow: []string{"${env:JUL_ADVERSARIAL653_ALLOW}"}}}}}}}
		b, err := config.NewCandidate(cfg)
		if err != nil {
			t.Fatal(err)
		}
		next, _ := cfg.Clone()
		next.Servers[0].Locations[0].Withdrawn = true
		a, err := config.NewCandidate(next)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := config.Marshal(a.Raw)
		if err != nil {
			t.Fatal(err)
		}
		s := newTestServer(t, config.AdminConfig{}, Deps{
			LiveSnapshot: func() server.LiveSnapshot {
				return server.LiveSnapshot{Generation: 1, RawConfig: b.Raw, EffectiveConfig: b.Effective, EffectiveVersion: "serving"}
			},
			ReadConfigRaw: func() ([]byte, error) { return raw, nil },
		})
		page, err := s.BuildSharingViewPage("", 50)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Entries) != 1 || page.Entries[0].Saved == nil || page.Entries[0].Saved.Withdrawn != "yes" {
			t.Fatalf("literal true withdrawal gate was obscured by unrelated CIDR reference: %+v", page.Entries)
		}
	})
}
