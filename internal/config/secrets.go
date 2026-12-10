// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"

	"jul/internal/redact"
)

// secretRefRE matches a single secret reference embedded in a configuration
// string: ${env:NAME} (an environment variable) or ${file:/path} (the contents
// of a file). A string may contain several references and surrounding literal
// text. The scheme and body are captured; an unknown scheme is reported as an
// error rather than silently passed through.
var secretRefRE = regexp.MustCompile(`\$\{(env|file|secret):([^}]*)\}`)

// secretRefAnyRE detects a reference of any scheme so that a malformed or
// unknown scheme can be flagged instead of being left in place verbatim (which
// would leak the literal "${...}" into, say, a token field).
var secretRefAnyRE = regexp.MustCompile(`\$\{([A-Za-z_]+):([^}]*)\}`)

// Resolve resolves secret references (${env:NAME}, ${file:/path}) in a deep
// copy of c and returns the expanded configuration, a self-contained redaction
// State covering all resolved values, and a digest map keyed by the original
// reference string (e.g. "${file:/path}") whose value is a SHA-256 digest of
// the bytes actually consumed. It does not mutate the live redaction registry.
//
// The returned redaction state should be installed with redact.Install only at
// the reload commit boundary. Validation and preflight can call Resolve and
// discard the state on failure.
//
// If c is already resolved (contains no secret references), Resolve returns a
// deep copy and an empty redaction state. This lets multiple consumers call
// Resolve on the same effective candidate without re-reading secret sources or
// changing the candidate between validation and publication (R6-07).
func Resolve(c *Config) (*Config, redact.State, map[string]string, error) {
	return ResolveContext(context.Background(), c)
}

// ResolveSecretReference reads one environment or file reference under a
// caller-supplied byte limit. Unlike Resolve, it does not register the value
// for config redaction because the result is intended for a short-lived,
// out-of-band consumer rather than a configuration snapshot.
func ResolveSecretReference(ctx context.Context, reference string, maxBytes int) ([]byte, error) {
	if maxBytes <= 0 {
		return nil, errors.New("secret reference byte limit must be positive")
	}
	match := secretRefRE.FindStringSubmatch(reference)
	if len(match) != 3 || match[0] != reference || strings.TrimSpace(match[2]) == "" {
		return nil, errors.New("expected one ${env:NAME} or ${file:/path} reference")
	}
	if match[1] != "env" && match[1] != "file" {
		return nil, errors.New("only ${env:NAME} and ${file:/path} references are supported")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	body := strings.TrimSpace(match[2])
	if match[1] == "file" {
		data, err := ReadBoundedRegularFile(ctx, body, maxBytes, false)
		if err != nil {
			return nil, err
		}
		value := bytes.TrimRight(data, "\r\n")
		clear(data[len(value):])
		if !utf8.Valid(value) {
			clear(value)
			return nil, errors.New("secret file contains invalid UTF-8 bytes")
		}
		return value, nil
	}
	value, err := resolveOneLimit(match[1], body, maxBytes)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len([]byte(value)) > maxBytes {
		return nil, fmt.Errorf("secret reference exceeds %d bytes", maxBytes)
	}
	return []byte(value), nil
}

// ResolveContext is Resolve bounded by ctx. Secret providers (env lookups and
// file reads) are consulted while walking the configuration; when ctx is
// cancelled or its deadline expires the walk stops and ctx.Err() is returned so
// a stalled provider (e.g. a blocked network mount backing ${file:...}) cannot
// hang a managed apply past reload_timeout. Cancellation leaves no partial
// state visible to the caller: the cloned working config is discarded and an
// error is returned instead of a Config.
func ResolveContext(ctx context.Context, c *Config) (*Config, redact.State, map[string]string, error) {
	clone, err := c.Clone()
	if err != nil {
		return nil, redact.State{}, nil, fmt.Errorf("clone config for secret resolution: %w", err)
	}

	minLen := redact.DefaultMinLen
	if clone.Global.RedactMinSecretLength > 0 {
		minLen = clone.Global.RedactMinSecretLength
	}

	var dnsSecrets []*RFC2136Config
	for i := range clone.Servers {
		tls := clone.Servers[i].TLS
		if tls == nil || tls.ACME == nil || tls.ACME.RFC2136 == nil {
			continue
		}
		dns := tls.ACME.RFC2136
		if dns.TSIGSecret == "" || dns.secretResolved {
			continue
		}
		if !isSingleSecretRef(dns.TSIGSecret) {
			return nil, redact.State{}, nil, fmt.Errorf("servers[%d].tls.acme.rfc2136.tsig_secret must be a single ${env:NAME} or ${file:/path} reference", i)
		}
		dnsSecrets = append(dnsSecrets, dns)
	}

	// Short-circuit if the config is already resolved: return the clone and its
	// preserved redaction state so the candidate does not change between phases,
	// resolved secret payloads containing "${...}" are never re-expanded, and
	// downstream preflight errors remain redacted.
	if clone.secretsResolved || IsResolved(clone) {
		clone.secretsResolved = true
		if clone.redaction.Count() > 0 {
			return clone, clone.redaction.Clone(), map[string]string{}, nil
		}
		return clone, redact.NewState(nil, minLen), map[string]string{}, nil
	}

	var errs []error
	active := make(map[string]struct{})
	digests := make(map[string]string)

	walkConfigStrings(clone, func(s string) string {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			return s
		}
		out, err := resolveSecretRefs(s, active, digests, minLen)
		if err != nil {
			errs = append(errs, err)
			return s
		}
		return out
	})

	// A cancelled or deadline-exceeded context takes precedence over any
	// provider errors accumulated after the context fired, and never yields a
	// usable config.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, redact.State{}, nil, ctxErr
	}
	if err := errors.Join(errs...); err != nil {
		return nil, redact.State{}, nil, err
	}
	for _, dns := range dnsSecrets {
		dns.secretResolved = true
	}
	clone.secretsResolved = true

	values := make([]string, 0, len(active))
	for v := range active {
		values = append(values, v)
	}
	state := redact.NewState(values, minLen)
	if state.Count() > 0 {
		clone.redaction = state.Clone()
	}
	return clone, state, digests, nil
}

// RedactError returns err with any secret values registered in state masked in
// its error text. When no secret appears in err, err is returned unchanged so
// sentinel identity (errors.Is / errors.As) is preserved. Multi-error trees
// (Unwrap() []error) are redacted element-by-element so callers that flatten
// joined validation errors still receive individual findings.
func RedactError(state StateAlias, err error) error {
	out, _ := redactErrorTracked(state, err)
	return out
}

func redactErrorTracked(state StateAlias, err error) (error, bool) {
	if err == nil || state.Count() == 0 {
		return err, false
	}
	if u, ok := err.(interface{ Unwrap() []error }); ok {
		children := u.Unwrap()
		if len(children) > 0 && err.Error() == errors.Join(children...).Error() {
			out := make([]error, len(children))
			changed := false
			for i, child := range children {
				var cChanged bool
				out[i], cChanged = redactErrorTracked(state, child)
				changed = changed || cChanged
			}
			if !changed {
				return err, false
			}
			return errors.Join(out...), true
		}
	}
	raw := err.Error()
	masked := state.ApplyQuoted(raw)
	if masked == raw {
		return err, false
	}
	return &redactedError{msg: masked, cause: safeErrorCause(err)}, true
}

// StateAlias avoids importing internal/redact in callers that only pass states
// produced by Resolve / ResolveContext.
type StateAlias = redact.State

type redactedError struct {
	msg   string
	cause error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.cause }

func safeErrorCause(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// ExpandSecrets resolves secret references in every string field of c in place,
// replacing each reference with its resolved value, and installs the resulting
// redaction State as the live global state. Resolved values are masked from
// logs. It joins errors across fields; within a string it reports the first
// failed reference from that resolution attempt.
//
// This compatibility helper resolves and installs in one step. Production
// startup and reload paths use Resolve to keep resolution separate from the
// publish or no-change metadata-adoption boundary. The on-disk and admin-facing
// representations keep unresolved references, so secrets are never written
// back to disk or surfaced through the console.
//
// Deprecated: prefer Resolve for new code and call redact.Install only at the
// reload commit boundary.
func ExpandSecrets(c *Config) error {
	expanded, state, _, err := Resolve(c)
	if err != nil {
		return err
	}
	*c = *expanded
	redact.Install(state)
	return nil
}

// CountSecretRefs reports how many secret references appear across all string
// fields of the configuration. It is used by the console Status panel to show
// that secret references are in use without resolving (or exposing) them.
func CountSecretRefs(c *Config) int {
	n := 0
	walkConfigStrings(c, func(s string) string {
		n += len(secretRefRE.FindAllStringIndex(s, -1))
		return s
	})
	return n
}

// IsResolved reports whether c contains no unresolved secret references.
// A resolved config can be passed to consumers that would otherwise resolve
// again, ensuring one immutable effective candidate per transaction (R6-07).
func IsResolved(c *Config) bool {
	if c != nil && c.secretsResolved {
		return true
	}
	resolved := true
	walkConfigStrings(c, func(s string) string {
		if strings.Contains(s, "${") {
			resolved = false
		}
		return s
	})
	return resolved
}

// ContainsStringValue reports whether needle occurs in any string field of c.
// It shares the secret walker's reflection traversal so newly added config
// fields cannot be omitted accidentally. Callers use it only with an already
// resolved candidate; it never resolves or exposes secret references itself.
func ContainsStringValue(c *Config, needle string) bool {
	if c == nil || needle == "" {
		return false
	}
	found := false
	walkConfigStrings(c, func(value string) string {
		if strings.Contains(value, needle) {
			found = true
		}
		return value
	})
	return found
}

// ContainsSecretRef reports whether s carries at least one supported secret
// reference (${env:...}, ${file:...}, ${secret:...}) or any ${scheme:...}
// reference token.
func ContainsSecretRef(s string) bool {
	return secretRefAnyRE.MatchString(s)
}

// SecretRefSchemes returns the distinct reference schemes ("env", "file")
// appearing in s, normalizing "secret" to "file".
func SecretRefSchemes(s string) (hasEnv, hasFile bool) {
	for _, m := range secretRefRE.FindAllStringSubmatch(s, -1) {
		switch m[1] {
		case "env":
			hasEnv = true
		case "file", "secret":
			hasFile = true
		}
	}
	return hasEnv, hasFile
}

// containsSecretRef reports whether s carries at least one supported secret
// reference (${env:...}, ${file:...}). Lint uses it to tell a literal secret
// from one already externalized.
func containsSecretRef(s string) bool {
	return secretRefRE.MatchString(s)
}

func isSingleSecretRef(s string) bool {
	match := secretRefRE.FindStringSubmatch(s)
	return len(match) == 3 && match[0] == s && strings.TrimSpace(match[2]) != ""
}

// resolveSecretRefs replaces every recognized secret reference in s with its
// resolved value, registering the value for log redaction and recording a
// digest of the consumed secret. A reference using an unknown scheme (e.g.
// ${vault:...}) is an error so typos fail loudly.
func resolveSecretRefs(s string, active map[string]struct{}, digests map[string]string, minLen int) (string, error) {
	if !strings.Contains(s, "${") {
		return s, nil
	}
	// Reject an unknown scheme up front so a typo (${evn:...}, ${vault:...})
	// fails loudly instead of leaking the literal "${...}" into a secret field.
	for _, m := range secretRefAnyRE.FindAllStringSubmatch(s, -1) {
		switch m[1] {
		case "env", "file", "secret":
		default:
			return s, fmt.Errorf("unknown secret reference scheme %q in %q (want env or file)", m[1], m[0])
		}
	}
	var resolveErr error
	out := secretRefRE.ReplaceAllStringFunc(s, func(match string) string {
		m := secretRefRE.FindStringSubmatch(match)
		scheme, body := m[1], strings.TrimSpace(m[2])
		val, err := resolveOne(scheme, body)
		if err != nil {
			if resolveErr == nil {
				resolveErr = err
			}
			return match
		}
		if len(val) >= minLen {
			active[val] = struct{}{}
		}
		digests[match] = digestBytes([]byte(val))
		return val
	})
	if resolveErr != nil {
		return s, resolveErr
	}
	return out, nil
}

// resolveOne resolves a single reference body for a scheme.
func resolveOne(scheme, body string) (string, error) {
	return resolveOneLimit(scheme, body, 1<<20)
}

func resolveOneLimit(scheme, body string, maxBytes int) (string, error) {
	switch scheme {
	case "env":
		if body == "" {
			return "", errors.New("empty ${env:} reference (want ${env:NAME})")
		}
		val, ok := os.LookupEnv(body)
		if !ok {
			return "", fmt.Errorf("environment variable %q referenced by ${env:%s} is not set", body, body)
		}
		if !utf8.ValidString(val) {
			return "", fmt.Errorf("environment variable %q referenced by ${env:%s} contains invalid UTF-8 bytes", body, body)
		}
		if len([]byte(val)) > maxBytes {
			return "", fmt.Errorf("environment variable %q exceeds %d bytes", body, maxBytes)
		}
		return val, nil
	case "file", "secret":
		if body == "" {
			return "", errors.New("empty ${file:} reference (want ${file:/path})")
		}
		file, err := os.Open(body)
		if err != nil {
			return "", fmt.Errorf("reading ${file:%s}: %w", body, err)
		}
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			_ = file.Close()
			return "", fmt.Errorf("${file:%s} must be a regular file", body)
		}
		if info.Size() > int64(maxBytes) {
			_ = file.Close()
			return "", fmt.Errorf("${file:%s} exceeds %d bytes", body, maxBytes)
		}
		data, readErr := io.ReadAll(io.LimitReader(file, int64(maxBytes)+1))
		closeErr := file.Close()
		if readErr != nil {
			return "", fmt.Errorf("reading ${file:%s}: %w", body, readErr)
		}
		if closeErr != nil {
			return "", fmt.Errorf("closing ${file:%s}: %w", body, closeErr)
		}
		if len(data) > maxBytes {
			return "", fmt.Errorf("${file:%s} exceeds %d bytes", body, maxBytes)
		}
		// Trim all trailing CR/LF characters so a
		// secret stored one-per-file does not carry the editor's newline.
		val := strings.TrimRight(string(data), "\r\n")
		if !utf8.ValidString(val) {
			return "", fmt.Errorf("${file:%s} contains invalid UTF-8 bytes", body)
		}
		return val, nil
	default:
		return "", fmt.Errorf("unknown secret reference scheme %q (want env or file)", scheme)
	}
}

func digestBytes(b []byte) string {
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

// walkConfigStrings visits every settable string in the configuration —
// including strings nested in structs, pointers, slices, arrays, and string-
// valued maps — and replaces each with fn(value). It uses reflection so new
// string fields are covered automatically without touching this walker.
func walkConfigStrings(c *Config, fn func(string) string) {
	walkValue(reflect.ValueOf(c), fn)
}

// walkValue returns whether a string changed. Map entries are addressable
// copies because reflection cannot set a struct field in a map value. Pure
// inspection callbacks never write maps, so CountSecretRefs/IsResolved remain
// safe for immutable serving snapshots.
func walkValue(v reflect.Value, fn func(string) string) bool {
	changed := false
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			changed = walkValue(v.Elem(), fn)
		}
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < v.NumField(); i++ {
			if !t.Field(i).IsExported() {
				continue
			}
			changed = walkValue(v.Field(i), fn) || changed
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			changed = walkValue(v.Index(i), fn) || changed
		}
	case reflect.Map:
		// Keys are configuration identities/names, never secret values. Descend
		// into values including structs, such as map[string]PluginConfig.
		for _, k := range v.MapKeys() {
			value := reflect.New(v.Type().Elem()).Elem()
			value.Set(v.MapIndex(k))
			if walkValue(value, fn) {
				v.SetMapIndex(k, value)
				changed = true
			}
		}
	case reflect.String:
		if v.CanSet() {
			if nv := fn(v.String()); nv != v.String() {
				v.SetString(nv)
				changed = true
			}
		}
	}
	return changed
}
