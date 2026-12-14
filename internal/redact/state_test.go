// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package redact

import (
	"bytes"
	"strings"
	"testing"
)

func TestStateApply(t *testing.T) {
	s := NewState([]string{"secret", "token"}, DefaultMinLen)

	got := s.Apply("request with secret and token")
	want := "request with *** and ***"
	if got != want {
		t.Fatalf("Apply = %q, want %q", got, want)
	}
}

func TestStateIgnoresShortValues(t *testing.T) {
	s := NewState([]string{"ab", "longsecret"}, DefaultMinLen)

	got := s.Apply("ab and longsecret")
	want := "ab and ***"
	if got != want {
		t.Fatalf("Apply = %q, want %q", got, want)
	}
}

func TestStateWithValue(t *testing.T) {
	s := NewState([]string{"first"}, DefaultMinLen).WithValue("second")
	got := s.Apply("first second")
	want := "*** ***"
	if got != want {
		t.Fatalf("Apply = %q, want %q", got, want)
	}
}

func TestStateWithMinLen(t *testing.T) {
	s := NewState([]string{"abc"}, 3)
	got := s.Apply("abc")
	want := "***"
	if got != want {
		t.Fatalf("Apply = %q, want %q", got, want)
	}

	s2 := s.WithMinLen(4)
	// Existing values remain registered even if they are shorter than the new
	// floor; WithMinLen only filters newly added values.
	got2 := s2.Apply("abc")
	if got2 != "***" {
		t.Fatalf("Apply after raising minLen = %q, want %q", got2, "***")
	}
	// New values shorter than the raised floor are ignored.
	s3 := s2.WithValue("xyz")
	if s3.Apply("xyz") != "xyz" {
		t.Fatal("new value shorter than raised minLen was registered")
	}

	// Original state is unmodified.
	if s.Apply("abc") != "***" {
		t.Fatal("original State was mutated by WithMinLen")
	}
}

func TestStateWriter(t *testing.T) {
	var buf bytes.Buffer
	s := NewState([]string{"hunter2"}, DefaultMinLen)
	n, err := s.Writer(&buf).Write([]byte("password is hunter2"))
	if err != nil {
		t.Fatal(err)
	}
	if n != len("password is hunter2") {
		t.Fatalf("Writer reported %d bytes, want %d", n, len("password is hunter2"))
	}
	if got, want := buf.String(), "password is ***"; got != want {
		t.Fatalf("Writer output = %q, want %q", got, want)
	}
}

func TestInstallIsAtomic(t *testing.T) {
	empty := EmptyState()
	Install(empty)

	s1 := NewState([]string{"alpha"}, DefaultMinLen)
	s2 := NewState([]string{"beta"}, DefaultMinLen)

	Install(s1)
	if Global().Count() != 1 || Global().Apply("alpha") != "***" {
		t.Fatal("first install did not take effect")
	}

	Install(s2)
	if Global().Apply("alpha") != "alpha" {
		t.Fatal("old secret still masked after replacing state")
	}
	if Global().Apply("beta") != "***" {
		t.Fatal("new secret not masked after replacing state")
	}
}

func TestLegacyAPIUsesLiveState(t *testing.T) {
	Install(EmptyState())
	SetMinLen(3)
	Add("abc")
	if Global().Apply("abc") != "***" {
		t.Fatal("Add did not update live state")
	}
	if Global().MinLen() != 3 {
		t.Fatalf("live minLen = %d, want 3", Global().MinLen())
	}
}

// TestDynamicWriterObservesLaterInstalls verifies that a Writer created before
// any secrets are installed still masks values added by later redact.Install
// calls (R6-01).
func TestStateUnion(t *testing.T) {
	s1 := NewState([]string{"alpha"}, DefaultMinLen)
	s2 := NewState([]string{"beta"}, DefaultMinLen)
	u := s1.Union(s2)
	if u.Apply("alpha beta gamma") != "*** *** gamma" {
		t.Fatalf("union did not mask both secrets: %q", u.Apply("alpha beta gamma"))
	}
	// Originals unmodified.
	if s1.Apply("beta") != "beta" {
		t.Fatal("first state mutated by Union")
	}
	if s2.Apply("alpha") != "alpha" {
		t.Fatal("second state mutated by Union")
	}
}

func TestStateRetain(t *testing.T) {
	original := NewState([]string{"keep-secret", "drop-secret"}, DefaultMinLen)
	retained := original.Retain(func(value string) bool { return value == "keep-secret" })
	if got := retained.Apply("keep-secret drop-secret"); got != "*** drop-secret" {
		t.Fatalf("Retain result = %q, want %q", got, "*** drop-secret")
	}
	if original.Apply("drop-secret") != "***" {
		t.Fatal("Retain mutated the original state")
	}
}

func TestDynamicWriterObservesLaterInstalls(t *testing.T) {
	Install(EmptyState())

	var buf bytes.Buffer
	w := Writer(&buf)

	// Writer created before secret exists.
	if _, err := w.Write([]byte("password is hunter2")); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "password is hunter2"; got != want {
		t.Fatalf("before install: %q, want %q", got, want)
	}

	// Install a secret; the same writer must now mask it.
	Install(NewState([]string{"hunter2"}, DefaultMinLen))
	buf.Reset()
	if _, err := w.Write([]byte("password is hunter2")); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "password is ***"; got != want {
		t.Fatalf("after install: %q, want %q", got, want)
	}

	// Rotate to a different secret; the same writer must observe the new state.
	Install(NewState([]string{"battery-horse-staple"}, DefaultMinLen))
	buf.Reset()
	if _, err := w.Write([]byte("password is hunter2")); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "password is hunter2"; got != want {
		t.Fatalf("after rotation (old secret): %q, want %q", got, want)
	}
	buf.Reset()
	if _, err := w.Write([]byte("token is battery-horse-staple")); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), "token is ***"; got != want {
		t.Fatalf("after rotation (new secret): %q, want %q", got, want)
	}
}

// TestStateApplyOverlappingLongestFirst verifies that when one registered value
// is a substring of another, the longer value is masked first so its suffix is
// not leaked (R7-08).
func TestStateApplyOverlappingLongestFirst(t *testing.T) {
	s := NewState([]string{"token1234", "token123456"}, DefaultMinLen)
	got := s.Apply("value is token123456")
	want := "value is ***"
	if got != want {
		t.Fatalf("Apply = %q, want %q", got, want)
	}
}

// TestStateApplyPrefixValue verifies that a shorter secret which is a prefix of
// a non-secret string does not corrupt the longer non-secret string.
func TestStateApplyPrefixValue(t *testing.T) {
	s := NewState([]string{"token"}, DefaultMinLen)
	got := s.Apply("value is tokenExtra")
	want := "value is ***Extra"
	if got != want {
		t.Fatalf("Apply = %q, want %q", got, want)
	}
}

// TestStateSortedPrecomputed (R8-15) verifies that the longest-first ordering
// used by Apply is precomputed at construction time and preserved by Clone and
// Union, so Apply does not allocate or sort per call.
func TestStateSortedPrecomputed(t *testing.T) {
	equal := func(a, b []string) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
		return true
	}

	s := NewState([]string{"aaaa", "bbbbb", "cccccc"}, DefaultMinLen)
	want := []string{"cccccc", "bbbbb", "aaaa"}
	if got := s.sortedValues(); !equal(got, want) {
		t.Fatalf("sortedValues = %v, want %v", got, want)
	}

	cloned := s.Clone()
	if got := cloned.sortedValues(); !equal(got, want) {
		t.Fatalf("Clone sortedValues = %v, want %v", got, want)
	}

	added := s.WithValue("ddddddd")
	wantAdded := []string{"ddddddd", "cccccc", "bbbbb", "aaaa"}
	if got := added.sortedValues(); !equal(got, wantAdded) {
		t.Fatalf("WithValue sortedValues = %v, want %v", got, wantAdded)
	}

	union := s.Union(NewState([]string{"mmmmmmmm"}, DefaultMinLen))
	wantUnion := []string{"mmmmmmmm", "cccccc", "bbbbb", "aaaa"}
	if got := union.sortedValues(); !equal(got, wantUnion) {
		t.Fatalf("Union sortedValues = %v, want %v", got, wantUnion)
	}
}

func TestStateApplyQuotedAndEqualLengthOrder(t *testing.T) {
	if got := EmptyState().ApplyQuoted("unchanged"); got != "unchanged" {
		t.Fatalf("EmptyState.ApplyQuoted = %q", got)
	}

	// Deterministic equal-length tie-breaker across NewState and WithValue.
	s := NewState([]string{"bbbb", "aaaa"}, DefaultMinLen).WithValue("cccc").WithValue("0000")
	want := []string{"0000", "aaaa", "bbbb", "cccc"}
	for i := range want {
		if s.sortedValues()[i] != want[i] {
			t.Fatalf("sortedValues = %v, want %v", s.sortedValues(), want)
		}
	}

	rich := NewState([]string{
		"  \"./missing\\\\secret-dir-758/../secret-leaf-758/rules.conf\"  ",
		"tok\"quote\\tab\tunicode-π-758",
		"https://secuser758:secpass758@secret-upstream-758.internal:8443/api",
		"schemeless-upstream-758.internal:9443/v1",
		"SecretScheme758://custom-host-758/v1",
		"ARGS:secret bad key 758",
		"CustomCol758:customval758",
		"# header\nSecRule ARGS:x \"@streq multiline-line2-758\" bad_action\n",
		"MixedCaseCanary758",
	}, DefaultMinLen)

	samples := []string{
		`open missing/secret-leaf-758/rules.conf: no such file`,
		`bad "tok\"quote\\tab\tunicode-π-758"`,
		`ascii "tok\"quote\\tab\tunicode-\u03c0-758"`,
		`unknown upstream "secret-upstream-758.internal:8443"`,
		`dial secret-upstream-758.internal failed for secuser758 / secpass758`,
		`unknown upstream "schemeless-upstream-758.internal:9443"`,
		`scheme "secretscheme758" is invalid for custom-host-758`,
		`invalid exception key "secret bad key 758" in ARGS`,
		`unknown collection "customcol758" value "customval758"`,
		`failed to compile rule: SecRule ARGS:x "@streq multiline-line2-758" bad_action`,
		`unknown directive "mixedcasecanary758" and header "X-Mixedcasecanary758"`,
	}
	for _, sample := range samples {
		masked := rich.ApplyQuoted(sample)
		for _, canary := range []string{
			"secret-leaf-758", "quote", "758", "secuser758", "secpass758",
			"secret-upstream-758", "schemeless-upstream", "secretscheme",
			"multiline-line2", "mixedcasecanary", "Mixedcasecanary",
		} {
			if strings.Contains(masked, canary) {
				t.Fatalf("ApplyQuoted(%q) = %q still contains %q", sample, masked, canary)
			}
		}
	}
	// Ensure standard collection/scheme words were not over-masked.
	if got := rich.ApplyQuoted("scheme must be https and collection ARGS"); got != "scheme must be https and collection ARGS" {
		t.Fatalf("standard tokens over-masked: %q", got)
	}
}

func TestStateApplyQuotedPreservesUnicodeDiagnosticOffsets(t *testing.T) {
	state := NewState([]string{"sample-marker"}, DefaultMinLen)
	for _, prefix := range []string{"Résumé ", "İ/O ", "Ⱥudit "} {
		input := prefix + "SAMPLE-MARKER and sample-MARKER"
		want := prefix + Mask + " and " + Mask
		if got := state.ApplyQuoted(input); got != want {
			t.Errorf("ApplyQuoted(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestStateOverlaps(t *testing.T) {
	s := NewState([]string{"db.internal", "10.0.0.5:8080/path"}, 0)
	for in, want := range map[string]bool{
		"db.internal:5432": true,  // contains a secret
		"10.0.0.5:8080":    true,  // a fragment of a secret
		"127.0.0.1:8080":   false, // unrelated
		"":                 false,
	} {
		if got := s.Overlaps(in); got != want {
			t.Errorf("Overlaps(%q) = %v, want %v", in, got, want)
		}
	}
	if EmptyState().Overlaps("db.internal") {
		t.Error("empty state overlaps")
	}
}
