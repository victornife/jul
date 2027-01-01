// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

// --- Duration MarshalText ---

func TestDurationMarshalText(t *testing.T) {
	d := Duration(30 * time.Second)
	b, err := d.MarshalText()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(b, []byte("30s")) {
		t.Fatalf("marshal = %q, want 30s", b)
	}
}

func TestDurationMarshalTextZero(t *testing.T) {
	d := Duration(0)
	b, err := d.MarshalText()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(b, []byte("0s")) {
		t.Fatalf("marshal = %q, want 0s", b)
	}
}

func TestDurationStd(t *testing.T) {
	d := Duration(5 * time.Minute)
	if d.Std() != 5*time.Minute {
		t.Fatalf("std = %v, want 5m", d.Std())
	}
}

func TestDurationRoundTrip(t *testing.T) {
	original := Duration(2*time.Hour + 30*time.Minute)
	b, _ := original.MarshalText()

	var parsed Duration
	if err := parsed.UnmarshalText(b); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed != original {
		t.Fatalf("round-trip failed: %v != %v", parsed, original)
	}
}

// --- Size MarshalText ---

func TestSizeMarshalTextBytes(t *testing.T) {
	s := Size(512)
	b, err := s.MarshalText()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(b, []byte("512")) {
		t.Fatalf("marshal = %q, want 512", b)
	}
}

func TestSizeMarshalTextKilo(t *testing.T) {
	s := Size(64 * 1024)
	b, err := s.MarshalText()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(b, []byte("64k")) {
		t.Fatalf("marshal = %q, want 64k", b)
	}
}

func TestSizeMarshalTextMega(t *testing.T) {
	s := Size(128 * 1024 * 1024)
	b, err := s.MarshalText()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(b, []byte("128m")) {
		t.Fatalf("marshal = %q, want 128m", b)
	}
}

func TestSizeMarshalTextGiga(t *testing.T) {
	s := Size(2 * 1024 * 1024 * 1024)
	b, err := s.MarshalText()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(b, []byte("2g")) {
		t.Fatalf("marshal = %q, want 2g", b)
	}
}

func TestSizeMarshalTextZero(t *testing.T) {
	s := Size(0)
	b, err := s.MarshalText()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(b, []byte("0")) {
		t.Fatalf("marshal = %q, want 0", b)
	}
}

func TestSizeBytes(t *testing.T) {
	s := Size(1024)
	if s.Bytes() != 1024 {
		t.Fatalf("bytes = %d, want 1024", s.Bytes())
	}
}

func TestSizeRoundTrip(t *testing.T) {
	cases := []string{"512", "64k", "128m", "2g", "0"}
	for _, c := range cases {
		var s Size
		if err := s.UnmarshalText([]byte(c)); err != nil {
			t.Fatalf("unmarshal %q: %v", c, err)
		}
		b, _ := s.MarshalText()
		if string(b) != c {
			t.Fatalf("round-trip %q -> %q", c, b)
		}
	}
}

// --- UpstreamServer MarshalText ---

func TestUpstreamServerMarshalTextDefaultWeight(t *testing.T) {
	u := UpstreamServer{Address: "127.0.0.1:3000", Weight: 1}
	b, err := u.MarshalText()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(b) != "127.0.0.1:3000" {
		t.Fatalf("marshal = %q, want 127.0.0.1:3000", b)
	}
}

func TestUpstreamServerMarshalTextWithWeight(t *testing.T) {
	u := UpstreamServer{Address: "127.0.0.1:3000", Weight: 5}
	b, err := u.MarshalText()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(b) != "127.0.0.1:3000 weight=5" {
		t.Fatalf("marshal = %q, want 127.0.0.1:3000 weight=5", b)
	}
}

func TestUpstreamServerMaintenanceOption(t *testing.T) {
	var u UpstreamServer
	if err := u.UnmarshalText([]byte("127.0.0.1:3000 maintenance weight=5")); err != nil {
		t.Fatal(err)
	}
	if want := (UpstreamServer{Address: "127.0.0.1:3000", Weight: 5, Maintenance: true}); u != want {
		t.Fatalf("parsed %+v, want %+v", u, want)
	}
	if b, _ := u.MarshalText(); string(b) != "127.0.0.1:3000 weight=5 maintenance" {
		t.Fatalf("marshal = %q", b)
	}

	member := UpstreamServer{Address: "127.0.0.1:3000", Maintenance: true}
	for name, tc := range map[string]struct {
		up   UpstreamConfig
		want string
	}{
		"static":    {up: UpstreamConfig{Servers: []UpstreamServer{member}}},
		"discovery": {up: UpstreamConfig{Servers: []UpstreamServer{member}, Discovery: &DiscoveryConfig{Type: "dns"}}, want: "static members only"},
		"duplicate": {up: UpstreamConfig{Servers: []UpstreamServer{member, {Address: member.Address}}}, want: "listed once"},
	} {
		got := errors.Join(validateUpstreamValues(tc.up, "upstreams[0]")...)
		if (got == nil) != (tc.want == "") || (got != nil && !strings.Contains(got.Error(), tc.want)) {
			t.Errorf("%s: error = %v, want %q", name, got, tc.want)
		}
	}
}

func TestUpstreamServerBackupOption(t *testing.T) {
	var u UpstreamServer
	if err := u.UnmarshalText([]byte("127.0.0.1:3000 backup maintenance weight=5")); err != nil {
		t.Fatal(err)
	}
	if want := (UpstreamServer{Address: "127.0.0.1:3000", Weight: 5, Maintenance: true, Backup: true}); u != want {
		t.Fatalf("parsed %+v, want %+v", u, want)
	}
	if b, _ := u.MarshalText(); string(b) != "127.0.0.1:3000 weight=5 backup maintenance" {
		t.Fatalf("marshal = %q", b)
	}

	primary := UpstreamServer{Address: "127.0.0.1:3000"}
	standby := UpstreamServer{Address: "127.0.0.1:3001", Backup: true}
	for name, tc := range map[string]struct {
		up   UpstreamConfig
		want string
	}{
		"static":     {up: UpstreamConfig{Servers: []UpstreamServer{primary, standby}}},
		"discovery":  {up: UpstreamConfig{Servers: []UpstreamServer{primary, standby}, Discovery: &DiscoveryConfig{Type: "dns"}}, want: "static members only"},
		"duplicate":  {up: UpstreamConfig{Servers: []UpstreamServer{standby, {Address: standby.Address}}}, want: "listed once"},
		"no primary": {up: UpstreamConfig{Servers: []UpstreamServer{standby}}, want: "must not be backup"},
	} {
		got := errors.Join(validateUpstreamValues(tc.up, "upstreams[0]")...)
		if (got == nil) != (tc.want == "") || (got != nil && !strings.Contains(got.Error(), tc.want)) {
			t.Errorf("%s: error = %v, want %q", name, got, tc.want)
		}
	}
}

func TestUpstreamServerRoundTrip(t *testing.T) {
	cases := []string{
		"127.0.0.1:3000",
		"127.0.0.1:3000 weight=5",
		"[::1]:8080",
	}
	for _, c := range cases {
		var u UpstreamServer
		if err := u.UnmarshalText([]byte(c)); err != nil {
			t.Fatalf("unmarshal %q: %v", c, err)
		}
		b, _ := u.MarshalText()
		var reparsed UpstreamServer
		if err := reparsed.UnmarshalText(b); err != nil {
			t.Fatalf("re-unmarshal %q: %v", string(b), err)
		}
		if u.Address != reparsed.Address || u.Weight != reparsed.Weight {
			t.Fatalf("round-trip mismatch for %q", c)
		}
	}
}

func TestMemberIntentRejectsUnqualifiedConsumers(t *testing.T) {
	for _, role := range []string{"maintenance", "backup", ""} {
		for _, tc := range []struct{ name, consumer string }{
			{"HTTP", `[[servers]]
listen = "127.0.0.1:8080"
[[servers.locations]]
proxy_pass = "http://api"`},
			{"TCP", `[[stream]]
listen = "127.0.0.1:9000"
proxy_pass = "api"`},
			{"SNI", `[[stream]]
listen = "127.0.0.1:9000"
sni_routes = {"example.com" = "api"}`},
			{"ALPN", `[[stream]]
listen = "127.0.0.1:9000"
alpn_routes = [{server_name="*",protocols=["h2"],proxy_pass="api"}]`},
			{"FastCGI", `[[servers]]
listen = "127.0.0.1:8080"
[[servers.locations]]
fastcgi_pass = "api"`},
			{"uWSGI", `[[servers]]
listen = "127.0.0.1:8080"
[[servers.locations]]
uwsgi_pass = "api"`},
			{"transcode", `[[servers]]
listen = "127.0.0.1:8080"
[[servers.locations]]
[servers.locations.grpc_transcode]
target = "api"`},
		} {
			t.Run(role+"/"+tc.name, func(t *testing.T) {
				suffix := ""
				if role != "" {
					suffix = " " + role
				}
				cfg, err := Parse([]byte(`[[upstreams]]
name="api"
servers=["127.0.0.1:9001` + suffix + `","127.0.0.1:9002"]
` + tc.consumer))
				if err != nil {
					t.Fatal(err)
				}
				errs := validateMemberIntentConsumers(cfg)
				want := role != "" && tc.name != "HTTP"
				if (len(errs) > 0) != want {
					t.Fatalf("errors=%v want rejection=%t", errs, want)
				}
			})
		}
	}
}
