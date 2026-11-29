// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package resilience

import "fmt"

// OutcomeClass is the closed, protocol-neutral set of dependency-failure
// outcomes that application-level retry and circuit-breaker policy may act on.
//
// Wire protocols map their own status representations into this enum at the
// adapter boundary rather than exposing raw HTTP status codes as the internal
// resilience contract.
type OutcomeClass uint8

const (
	// OutcomeNone is the zero value: a completed application exchange outside
	// the failure vocabulary (for example HTTP 2xx, 3xx, 401, 403 or 404).
	OutcomeNone OutcomeClass = 0

	// OutcomeServerError corresponds to public token "http_500".
	OutcomeServerError OutcomeClass = 1 << iota
	// OutcomeBadGateway corresponds to public token "http_502".
	OutcomeBadGateway
	// OutcomeUnavailable corresponds to public token "http_503".
	OutcomeUnavailable
	// OutcomeGatewayTimeout corresponds to public token "http_504".
	OutcomeGatewayTimeout
	// OutcomeTooManyRequests corresponds to public token "http_429".
	OutcomeTooManyRequests
)

// Public configuration tokens for retry_on and circuit_on.
const (
	TokenHTTP500 = "http_500"
	TokenHTTP502 = "http_502"
	TokenHTTP503 = "http_503"
	TokenHTTP504 = "http_504"
	TokenHTTP429 = "http_429"
)

type outcomeEntry struct {
	token string
	class OutcomeClass
}

var outcomeTable = [...]outcomeEntry{
	{TokenHTTP500, OutcomeServerError},
	{TokenHTTP502, OutcomeBadGateway},
	{TokenHTTP503, OutcomeUnavailable},
	{TokenHTTP504, OutcomeGatewayTimeout},
	{TokenHTTP429, OutcomeTooManyRequests},
}

// OutcomeMask is an immutable bitset of OutcomeClass values stored on a
// resolved Policy so hot-path checks perform a single bit test with zero
// allocation.
type OutcomeMask uint8

// Contains reports whether m includes c. OutcomeNone is never contained.
func (m OutcomeMask) Contains(c OutcomeClass) bool {
	return c != OutcomeNone && m&OutcomeMask(c) != 0
}

// Empty reports whether no outcome classes are selected.
func (m OutcomeMask) Empty() bool { return m == 0 }

// Tokens returns the selected public tokens in canonical table order, or nil
// when empty.
func (m OutcomeMask) Tokens() []string {
	if m == 0 {
		return nil
	}
	out := make([]string, 0, len(outcomeTable))
	for _, e := range outcomeTable {
		if m.Contains(e.class) {
			out = append(out, e.token)
		}
	}
	return out
}

// OutcomeTokens returns the complete closed list of supported outcome tokens.
func OutcomeTokens() []string {
	out := make([]string, len(outcomeTable))
	for i, e := range outcomeTable {
		out[i] = e.token
	}
	return out
}

// ParseOutcomeToken maps one public token to its OutcomeClass.
func ParseOutcomeToken(token string) (OutcomeClass, bool) {
	for _, e := range outcomeTable {
		if e.token == token {
			return e.class, true
		}
	}
	return OutcomeNone, false
}

// ParseOutcomes validates and resolves a list of public outcome tokens into a
// bitmask, rejecting unknown or duplicate entries.
func ParseOutcomes(field string, tokens []string) (OutcomeMask, error) {
	var mask OutcomeMask
	for _, tok := range tokens {
		c, ok := ParseOutcomeToken(tok)
		if !ok {
			return 0, fmt.Errorf("%s: invalid outcome %q (want http_500|http_502|http_503|http_504|http_429)", field, tok)
		}
		if mask.Contains(c) {
			return 0, fmt.Errorf("%s: duplicate outcome %q", field, tok)
		}
		mask |= OutcomeMask(c)
	}
	return mask, nil
}
