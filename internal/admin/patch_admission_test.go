// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"strings"
	"testing"

	"jul/internal/config"
)

func TestAdmissionPolicyPatchSetAttachAndRemove(t *testing.T) {
	cfg := config.Config{
		Servers: []config.ServerConfig{{
			Listen: "127.0.0.1:8080",
			Locations: []config.LocationConfig{{
				Match: config.MatchConfig{Type: "prefix", Path: "/"},
			}},
		}},
	}
	patch := &admissionPolicyPatch{
		Name:       "edge",
		MaxCallers: 64,
		Classes: map[string]admissionClassPatch{
			"public":  {Attempts: admissionLimitPatch{Rate: 100, Burst: 200}, MaxActive: 80},
			"ingress": {Attempts: admissionLimitPatch{Rate: 20, Burst: 40}, MaxActive: 16},
		},
		Certificates: []admissionCertificatePatch{{SHA256: strings.Repeat("a", 64), Class: "ingress"}},
	}
	if _, err := applyPatch(&cfg, patchRequest{Op: "admission_policy_set", AdmissionPolicy: patch}); err != nil {
		t.Fatalf("set policy: %v", err)
	}
	if got := cfg.AdmissionPolicies["edge"].Classes["ingress"].MaxActive; got != 16 {
		t.Fatalf("ingress max_active = %d, want 16", got)
	}

	req := patchRequest{
		Op:             "route_set_admission_policy",
		Listen:         "127.0.0.1:8080",
		MatchType:      "prefix",
		Path:           "/",
		RouteAdmission: &routeAdmissionPatch{Policy: "edge"},
	}
	if _, err := applyPatch(&cfg, req); err != nil {
		t.Fatalf("attach policy: %v", err)
	}
	if cfg.Servers[0].Locations[0].AdmissionPolicy != "edge" {
		t.Fatalf("route policy = %q, want edge", cfg.Servers[0].Locations[0].AdmissionPolicy)
	}
	if _, err := applyPatch(&cfg, patchRequest{Op: "admission_policy_remove", AdmissionPolicyName: "edge"}); err == nil {
		t.Fatal("remove attached policy succeeded")
	}

	req.RouteAdmission.Policy = ""
	if _, err := applyPatch(&cfg, req); err != nil {
		t.Fatalf("detach policy: %v", err)
	}
	if _, err := applyPatch(&cfg, patchRequest{Op: "admission_policy_remove", AdmissionPolicyName: "edge"}); err != nil {
		t.Fatalf("remove detached policy: %v", err)
	}
	if _, ok := cfg.AdmissionPolicies["edge"]; ok {
		t.Fatal("removed policy remains configured")
	}
}

func validAdmissionPolicyPatch() *admissionPolicyPatch {
	return &admissionPolicyPatch{
		Name:       "edge",
		MaxCallers: 64,
		Classes: map[string]admissionClassPatch{
			"public":  {Attempts: admissionLimitPatch{Rate: 100, Burst: 200}, MaxActive: 80},
			"ingress": {Attempts: admissionLimitPatch{Rate: 20, Burst: 40}, MaxActive: 16},
		},
		Certificates: []admissionCertificatePatch{{SHA256: strings.Repeat("a", 64), Class: "ingress"}},
	}
}

func TestAdmissionPolicyPatchRejectsInvalidInputs(t *testing.T) {
	tests := []struct {
		name  string
		edit  func(*admissionPolicyPatch)
		patch bool
		want  string
	}{
		{name: "missing payload", patch: true, want: "payload is required"},
		{name: "invalid policy name", edit: func(p *admissionPolicyPatch) { p.Name = "bad.name" }, want: "name must contain"},
		{name: "policy name too long", edit: func(p *admissionPolicyPatch) { p.Name = strings.Repeat("a", 65) }, want: "name must contain"},
		{name: "caller bound", edit: func(p *admissionPolicyPatch) { p.MaxCallers = 0 }, want: "max_callers"},
		{name: "empty classes", edit: func(p *admissionPolicyPatch) { p.Classes = nil }, want: "classes must contain"},
		{
			name: "class count",
			edit: func(p *admissionPolicyPatch) {
				for i := 0; i < 7; i++ {
					p.Classes[strings.Repeat("x", i+1)] = admissionClassPatch{
						Attempts:  admissionLimitPatch{Rate: 1, Burst: 1},
						MaxActive: 1,
					}
				}
			},
			want: "classes must contain",
		},
		{
			name: "certificate count",
			edit: func(p *admissionPolicyPatch) {
				p.Certificates = make([]admissionCertificatePatch, 257)
			},
			want: "at most 256",
		},
		{
			name: "invalid class name",
			edit: func(p *admissionPolicyPatch) {
				p.Classes["bad.class"] = admissionClassPatch{
					Attempts:  admissionLimitPatch{Rate: 1, Burst: 1},
					MaxActive: 1,
				}
			},
			want: "invalid class name",
		},
		{
			name: "invalid attempts",
			edit: func(p *admissionPolicyPatch) {
				class := p.Classes["public"]
				class.Attempts.Rate = 0
				p.Classes["public"] = class
			},
			want: "attempts rate and burst",
		},
		{
			name: "invalid active bound",
			edit: func(p *admissionPolicyPatch) {
				class := p.Classes["public"]
				class.MaxActive = 0
				p.Classes["public"] = class
			},
			want: "max_active must be between",
		},
		{
			name: "per-caller active bound",
			edit: func(p *admissionPolicyPatch) {
				class := p.Classes["public"]
				class.MaxActivePerCaller = class.MaxActive + 1
				p.Classes["public"] = class
			},
			want: "max_active_per_caller",
		},
		{
			name: "per-caller attempts exceed class",
			edit: func(p *admissionPolicyPatch) {
				class := p.Classes["public"]
				class.PerCallerAttempts = &admissionLimitPatch{Rate: 101, Burst: 200}
				p.Classes["public"] = class
			},
			want: "per_caller_attempts",
		},
		{
			name: "total active bound",
			edit: func(p *admissionPolicyPatch) {
				class := p.Classes["public"]
				class.MaxActive = 10_000_000
				p.Classes["public"] = class
			},
			want: "total class max_active",
		},
		{
			name: "total attempts bound",
			edit: func(p *admissionPolicyPatch) {
				class := p.Classes["public"]
				class.Attempts = admissionLimitPatch{Rate: 1_000_000_000, Burst: 1_000_000_000}
				p.Classes["public"] = class
			},
			want: "total class attempts",
		},
		{
			name: "missing public class",
			edit: func(p *admissionPolicyPatch) {
				delete(p.Classes, "public")
			},
			want: "required public class",
		},
		{
			name: "uppercase fingerprint",
			edit: func(p *admissionPolicyPatch) {
				p.Certificates[0].SHA256 = strings.Repeat("A", 64)
			},
			want: "lowercase 64-character hexadecimal",
		},
		{
			name: "non-hex fingerprint",
			edit: func(p *admissionPolicyPatch) {
				p.Certificates[0].SHA256 = strings.Repeat("z", 64)
			},
			want: "must be hexadecimal",
		},
		{
			name: "duplicate fingerprint",
			edit: func(p *admissionPolicyPatch) {
				p.Certificates = append(p.Certificates, p.Certificates[0])
			},
			want: "assigned more than once",
		},
		{
			name: "certificate class is public",
			edit: func(p *admissionPolicyPatch) {
				p.Certificates[0].Class = "public"
			},
			want: "non-public class",
		},
		{
			name: "certificate class is unknown",
			edit: func(p *admissionPolicyPatch) {
				p.Certificates[0].Class = "missing"
			},
			want: "unknown class",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.Config{}
			var patch *admissionPolicyPatch
			if !tt.patch {
				patch = validAdmissionPolicyPatch()
				if tt.edit != nil {
					tt.edit(patch)
				}
			}
			if _, err := applyAdmissionPolicySet(&cfg, patch); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want text containing %q", err, tt.want)
			}
			if len(cfg.AdmissionPolicies) != 0 {
				t.Fatal("invalid policy was stored")
			}
		})
	}
}

func TestAdmissionPolicyPatchRejectsUnmappedProtectedClass(t *testing.T) {
	cfg := config.Config{}
	patch := &admissionPolicyPatch{
		Name:       "edge",
		MaxCallers: 64,
		Classes: map[string]admissionClassPatch{
			"public":  {Attempts: admissionLimitPatch{Rate: 100, Burst: 200}, MaxActive: 80},
			"ingress": {Attempts: admissionLimitPatch{Rate: 20, Burst: 40}, MaxActive: 16},
		},
	}
	if _, err := applyPatch(&cfg, patchRequest{Op: "admission_policy_set", AdmissionPolicy: patch}); err == nil || !strings.Contains(err.Error(), "no certificate mapping") {
		t.Fatalf("expected missing certificate mapping error, got %v", err)
	}
	if len(cfg.AdmissionPolicies) != 0 {
		t.Fatal("invalid policy was stored")
	}
}
