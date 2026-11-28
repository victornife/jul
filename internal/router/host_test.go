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

func TestServerNamesMayCompete(t *testing.T) {
	tests := []struct {
		target, competitor []string
		want               bool
	}{
		{[]string{"b.example"}, []string{"*.example"}, false},
		{[]string{"*.example"}, []string{"b.example"}, true},
		{[]string{"B.Example."}, []string{"b.example"}, true},
		{[]string{"*.sub.example"}, []string{"*.example"}, true},
		{[]string{"*.example"}, []string{"example"}, false},
		{[]string{"a.example"}, []string{"b.example"}, false},
		{nil, []string{"b.example"}, false},
	}
	for _, tt := range tests {
		if got := ServerNamesMayCompete(tt.target, tt.competitor); got != tt.want {
			t.Errorf("ServerNamesMayCompete(%q, %q) = %v, want %v", tt.target, tt.competitor, got, tt.want)
		}
	}
}

func TestServerNamesMayCompeteCoversRouterScores(t *testing.T) {
	names := [][]string{
		nil, {""}, {"a.example"}, {"b.example"}, {"B.Example."},
		{"*.example"}, {"*.a.example"}, {"*.other"},
		{"a.example", "*.example"}, {"b.example", "*.a.example"},
		{"*.example", "*.a.example"}, {"*.a.example", "*.example", "b.example"},
	}
	hosts := []string{"", "a.example", "b.example", "x.a.example", "*.example", "*.a.example", "other"}
	for _, target := range names {
		for _, competitor := range names {
			for _, host := range hosts {
				targetScore := hostScore(target, host)
				competitorScore := hostScore(competitor, host)
				if targetScore > 0 && competitorScore >= targetScore &&
					!ServerNamesMayCompete(target, competitor) {
					t.Fatalf("%q can tie or beat %q for %q but was not treated as a competitor", competitor, target, host)
				}
				if targetScore > 0 && competitorScore == targetScore && !ServerNamesMayTie(target, competitor) {
					t.Fatalf("%q can tie %q for %q but was not treated as order-sensitive", competitor, target, host)
				}
			}
		}
	}
}
