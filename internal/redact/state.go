// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package redact

import (
	"io"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
)

// State is an immutable, self-contained redaction configuration: the set of
// secret values to mask and the minimum length a value must have to be worth
// masking. It is returned by secret resolution and installed as the live global
// state only at the reload commit boundary, so validation/preflight cannot
// mutate the serving redaction behavior.
type State struct {
	values map[string]struct{}
	sorted []string // values sorted longest-first, precomputed for Apply
	minLen int
}

// NewState returns a redaction state that masks the supplied values and treats
// values shorter than minLen as non-secret. A minLen below 1 is normalized to
// DefaultMinLen. Values are stored sorted longest-first so Apply always masks
// the longest match before shorter substrings can corrupt it (R7-08).
func NewState(values []string, minLen int) State {
	if minLen < 1 {
		minLen = DefaultMinLen
	}
	m := make(map[string]struct{}, len(values))
	for _, v := range values {
		if len(v) >= minLen {
			m[v] = struct{}{}
		}
	}
	return State{values: m, sorted: sortedLongestFirst(m), minLen: minLen}
}

// sortedLongestFirst returns the keys of m sorted by length descending.
func sortedLongestFirst(m map[string]struct{}) []string {
	vals := make([]string, 0, len(m))
	for v := range m {
		vals = append(vals, v)
	}
	sort.Slice(vals, func(i, j int) bool {
		if len(vals[i]) != len(vals[j]) {
			return len(vals[i]) > len(vals[j])
		}
		return vals[i] < vals[j]
	})
	return vals
}

// sortedValues returns the registered values sorted longest-first. It is used
// by Apply so overlapping secrets are masked deterministically.
func (s State) sortedValues() []string { return s.sorted }

// EmptyState returns a redaction state with no registered secrets and the
// default minimum length.
func EmptyState() State {
	return State{values: map[string]struct{}{}, minLen: DefaultMinLen}
}

// WithValue returns a new State that also masks value. Values shorter than the
// state's minimum length are ignored.
func (s State) WithValue(value string) State {
	if len(value) < s.minLen {
		return s
	}
	if _, ok := s.values[value]; ok {
		return s
	}
	out := s.Clone()
	out.values[value] = struct{}{}
	out.sorted = append(out.sorted, value)
	sort.Slice(out.sorted, func(i, j int) bool {
		if len(out.sorted[i]) != len(out.sorted[j]) {
			return len(out.sorted[i]) > len(out.sorted[j])
		}
		return out.sorted[i] < out.sorted[j]
	})
	return out
}

// WithMinLen returns a new State with the given minimum length. Existing values
// shorter than the new floor remain in the registry (they were already deemed
// secret under a stricter policy), but future values added via WithValue will
// be filtered by the new floor. The pre-sorted slice is unchanged because the
// existing values remain in the set.
func (s State) WithMinLen(minLen int) State {
	if minLen < 1 {
		minLen = DefaultMinLen
	}
	out := s.Clone()
	out.minLen = minLen
	return out
}

// Apply returns input with every registered secret value replaced by Mask.
// Overlapping values are applied longest-first so that a shorter value never
// leaves a suffix of a longer value unmasked.
func (s State) Apply(input string) string {
	if len(s.values) == 0 {
		return input
	}
	for _, v := range s.sortedValues() {
		if strings.Contains(input, v) {
			input = strings.ReplaceAll(input, v, Mask)
		}
	}
	return input
}

// Overlaps reports whether input contains a registered secret value or is
// itself part of one. A derived label such as a backend's host:port can be a
// fragment of a longer secret that Apply would leave visible.
func (s State) Overlaps(input string) bool {
	if input == "" {
		return false
	}
	for _, v := range s.sortedValues() {
		if strings.Contains(input, v) || strings.Contains(v, input) {
			return true
		}
	}
	return false
}

// ApplyQuoted returns input with every registered secret value and its Go
// %q / QuoteToASCII interior form replaced by Mask, longest-first. It is used
// on formatted error strings where %q escaping would otherwise leave quotes,
// backslashes, tabs, or newlines in a secret unmasked without altering Count.
func (s State) ApplyQuoted(input string) string {
	if len(s.values) == 0 {
		return input
	}
	expanded := s
	addVariant := func(cand string) {
		if cand == "" {
			return
		}
		expanded = expanded.WithValue(cand)
		if q := strconvQuoteInterior(cand, false); q != cand {
			expanded = expanded.WithValue(q)
		}
		if qa := strconvQuoteInterior(cand, true); qa != cand {
			expanded = expanded.WithValue(qa)
		}
	}
	addURLVariants := func(rawURL string) {
		u, err := url.Parse(rawURL)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return
		}
		if !isStandardURLScheme(u.Scheme) {
			addVariant(u.Scheme)
		}
		addVariant(u.Host)
		addVariant(u.Hostname())
		if u.User != nil {
			addVariant(u.User.Username())
			if pw, ok := u.User.Password(); ok {
				addVariant(pw)
			}
		}
	}
	var seeds []string
	pushSeed := func(val string) {
		if val == "" {
			return
		}
		seeds = append(seeds, val)
		if trimmed := strings.TrimSpace(val); trimmed != val && trimmed != "" {
			seeds = append(seeds, trimmed)
		}
	}
	for _, v := range s.sorted {
		pushSeed(v)
		if strings.ContainsAny(v, "\r\n") {
			for _, line := range strings.FieldsFunc(v, func(r rune) bool { return r == '\r' || r == '\n' }) {
				pushSeed(line)
			}
		}
	}
	for _, seed := range seeds {
		addVariant(seed)
		unq := strings.Trim(seed, `"`)
		addVariant(unq)
		slashed := strings.ReplaceAll(unq, "\\", "/")
		addVariant(slashed)
		if strings.Contains(slashed, "/") {
			cleaned := path.Clean(slashed)
			if cleaned != "." && cleaned != "/" {
				addVariant(cleaned)
			}
		}
		if strings.Contains(unq, "://") {
			addURLVariants(unq)
		} else {
			addURLVariants("http://" + strings.TrimLeft(slashed, "/"))
			if lhs, rhs, ok := strings.Cut(unq, ":"); ok {
				if !isStandardURLScheme(lhs) && !isStandardWAFCollection(lhs) {
					addVariant(strings.TrimSpace(lhs))
				}
				addVariant(strings.TrimSpace(rhs))
			}
		}
	}
	out := expanded.Apply(input)
	return applyFoldASCII(out, expanded.sortedValues())
}

func isStandardURLScheme(scheme string) bool {
	switch strings.ToLower(strings.TrimSpace(scheme)) {
	case "http", "https", "ws", "wss", "grpc", "grpcs", "unix", "tcp", "udp", "file", "env", "secret":
		return true
	default:
		return false
	}
}

func isStandardWAFCollection(col string) bool {
	switch strings.ToUpper(strings.TrimSpace(col)) {
	case "ARGS", "ARGS_GET", "ARGS_POST", "ARGS_NAMES", "REQUEST_HEADERS", "REQUEST_COOKIES", "REQUEST_COOKIES_NAMES", "XML":
		return true
	default:
		return false
	}
}

func applyFoldASCII(input string, sorted []string) string {
	if input == "" || len(sorted) == 0 {
		return input
	}
	lowerInput := lowerASCII(input)
	for _, needle := range sorted {
		if needle == "" {
			continue
		}
		lowerNeedle := lowerASCII(needle)
		if !strings.Contains(lowerInput, lowerNeedle) {
			continue
		}
		var b strings.Builder
		b.Grow(len(input))
		pos := 0
		for {
			idx := strings.Index(lowerInput[pos:], lowerNeedle)
			if idx < 0 {
				b.WriteString(input[pos:])
				break
			}
			b.WriteString(input[pos : pos+idx])
			b.WriteString(Mask)
			pos += idx + len(needle)
		}
		input = b.String()
		lowerInput = lowerASCII(input)
	}
	return input
}

// lowerASCII preserves every byte offset, including offsets after Unicode
// characters whose lowercase representation has a different UTF-8 length.
func lowerASCII(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] < 'A' || s[i] > 'Z' {
			continue
		}
		out := []byte(s)
		for j := i; j < len(out); j++ {
			if out[j] >= 'A' && out[j] <= 'Z' {
				out[j] += 'a' - 'A'
			}
		}
		return string(out)
	}
	return s
}

func strconvQuoteInterior(s string, asciiOnly bool) string {
	var q string
	if asciiOnly {
		q = strconv.QuoteToASCII(s)
	} else {
		q = strconv.Quote(s)
	}
	if len(q) >= 2 && q[0] == '"' && q[len(q)-1] == '"' {
		return q[1 : len(q)-1]
	}
	return s
}

// Writer returns an io.Writer that masks registered secrets before forwarding
// to w. It always reports len(p) bytes consumed so callers that check n ==
// len(p) remain satisfied even when masking shortens the output.
func (s State) Writer(w io.Writer) io.Writer {
	return &stateRedactingWriter{state: s, w: w}
}

// Count returns the number of distinct registered secret values.
func (s State) Count() int {
	return len(s.values)
}

// MinLen returns the state's minimum maskable length.
func (s State) MinLen() int {
	return s.minLen
}

// Clone returns a deep copy of the state. The cloned values and sorted slice
// are preserved so Apply remains deterministic without re-sorting.
func (s State) Clone() State {
	out := State{minLen: s.minLen}
	if len(s.values) == 0 {
		out.values = map[string]struct{}{}
	} else {
		out.values = make(map[string]struct{}, len(s.values))
		for k := range s.values {
			out.values[k] = struct{}{}
		}
		out.sorted = make([]string, len(s.sorted))
		copy(out.sorted, s.sorted)
	}
	return out
}

// Union returns a new State that masks every value in either s or other. The
// minimum length is the minimum of the two states so that secrets already
// registered under a lower floor remain masked.
func (s State) Union(other State) State {
	minLen := s.minLen
	if other.minLen < minLen {
		minLen = other.minLen
	}
	out := NewState(nil, minLen)
	for v := range s.values {
		out.values[v] = struct{}{}
	}
	for v := range other.values {
		out.values[v] = struct{}{}
	}
	out.sorted = sortedLongestFirst(out.values)
	return out
}

// Retain returns a new State containing only values for which keep returns
// true. It is used when accepted metadata changes without replacing its
// handler generation: obsolete metadata-only secrets can be dropped while
// values still present in the effective configuration remain masked.
func (s State) Retain(keep func(string) bool) State {
	out := NewState(nil, s.minLen)
	for value := range s.values {
		if keep(value) {
			out.values[value] = struct{}{}
		}
	}
	out.sorted = sortedLongestFirst(out.values)
	return out
}

type stateRedactingWriter struct {
	state State
	w     io.Writer
}

func (rw *stateRedactingWriter) Write(p []byte) (int, error) {
	out := rw.state.Apply(string(p))
	if out == string(p) {
		return rw.w.Write(p)
	}
	if _, err := rw.w.Write([]byte(out)); err != nil {
		return 0, err
	}
	return len(p), nil
}
