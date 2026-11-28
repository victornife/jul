// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package router

import "testing"

func TestNormalizeHost(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Example.COM", "example.com"},
		{"example.com:8080", "example.com"},
		{"  EXAMPLE.COM  ", "example.com"},
		{"[::1]:8080", "[::1]"},
		{"[2001:db8::1]", "[2001:db8::1]"},
		{"[::1]attacker:8080", ""},
		{"[::1]:invalid", ""},
		{"example.com:bad", ""},
		{"example.com:99999", ""},
		{"192.168.1.1:9090", "192.168.1.1"},
		{"localhost", "localhost"},
		{"Example.COM.:443", "example.com"},
		{"a..example.com", ""},
		{".example.com", ""},
		{"a.example.com..", ""},
		{":8080", ""},
		{"", ""},
	}

	for _, c := range cases {
		got := normalizeHost(c.in)
		if got != c.want {
			t.Fatalf("normalizeHost(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestHostScoreExact(t *testing.T) {
	names := []string{"example.com", "api.example.com"}
	score := hostScore(names, "example.com")
	if score != 3 {
		t.Fatalf("score = %d, want 3 (exact)", score)
	}
}

func TestHostScoreWildcard(t *testing.T) {
	names := []string{"*.example.com"}
	score := hostScore(names, "www.example.com")
	if score != 2 {
		t.Fatalf("score = %d, want 2 (wildcard)", score)
	}
}

func TestHostScoreWildcardNoMatchForRoot(t *testing.T) {
	names := []string{"*.example.com"}
	score := hostScore(names, "example.com")
	if score != 0 {
		t.Fatalf("score = %d, want 0 (wildcard should not match root domain)", score)
	}
}

func TestHostScoreNoMatch(t *testing.T) {
	names := []string{"other.com"}
	score := hostScore(names, "example.com")
	if score != 0 {
		t.Fatalf("score = %d, want 0", score)
	}
}

func TestHostScoreBestOfMultiple(t *testing.T) {
	names := []string{"*.example.com", "example.com"}
	score := hostScore(names, "example.com")
	if score != 3 {
		t.Fatalf("score = %d, want 3 (exact beats wildcard)", score)
	}
}

func TestHostScoreCaseInsensitive(t *testing.T) {
	names := []string{"EXAMPLE.COM"}
	score := hostScore(names, "example.com")
	if score != 3 {
		t.Fatalf("score = %d, want 3 (case-insensitive)", score)
	}
}

func TestHostScoreCanonicalizesDNSRootDot(t *testing.T) {
	if score := hostScore([]string{"example.com."}, normalizeHost("EXAMPLE.COM.")); score != 3 {
		t.Fatalf("absolute DNS name routed with score %d", score)
	}
	if score := hostScore([]string{"*.example.com"}, normalizeHost("API.EXAMPLE.COM.")); score != 2 {
		t.Fatalf("absolute wildcard DNS name routed with score %d", score)
	}
}

func TestHostScoreEmptyNames(t *testing.T) {
	score := hostScore([]string{}, "example.com")
	if score != 0 {
		t.Fatalf("score = %d, want 0", score)
	}

	if score := hostScore([]string{""}, "example.com"); score != 0 {
		t.Fatalf("score for blank server_name = %d, want 0", score)
	}
}

func TestServerNamesMayOverlap(t *testing.T) {
	tests := []struct {
		a, b []string
		want bool
	}{
		{nil, []string{"example.com"}, true},
		{[]string{"Example.COM."}, []string{"example.com"}, true},
		{[]string{"a.example.com"}, []string{"b.example.com"}, false},
		{[]string{"*.example.com"}, []string{"example.com"}, false},
		{[]string{"*.example.com"}, []string{"x.example.com"}, true},
		{[]string{"*.example.com"}, []string{"*.x.example.com"}, true},
		{[]string{"*.a.example.com"}, []string{"*.b.example.com"}, false},
		{[]string{"a.example", "*.example.com"}, []string{"x.example.com"}, true},
	}
	for _, tt := range tests {
		for _, pair := range [][2][]string{{tt.a, tt.b}, {tt.b, tt.a}} {
			if got := ServerNamesMayOverlap(pair[0], pair[1]); got != tt.want {
				t.Errorf("ServerNamesMayOverlap(%q, %q) = %v, want %v", pair[0], pair[1], got, tt.want)
			}
		}
	}
}
