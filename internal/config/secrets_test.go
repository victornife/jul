// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"jul/internal/redact"
)

func TestExpandSecretsEnvAndFile(t *testing.T) {
	t.Setenv("JUL_TEST_TOKEN", "s3cr3t-token-value")
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "k8s-token")
	if err := os.WriteFile(secretFile, []byte("file-secret-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	c := &Config{
		Admin: AdminConfig{Enabled: true, Token: "${env:JUL_TEST_TOKEN}"},
		Servers: []ServerConfig{{
			Listen: "127.0.0.1:8080",
			Locations: []LocationConfig{{
				Headers: map[string]string{"X-Api-Key": "Bearer ${env:JUL_TEST_TOKEN}"},
			}},
		}},
		Upstreams: []UpstreamConfig{{
			Name: "k8s",
			Discovery: &DiscoveryConfig{
				Type:       "kubernetes",
				Kubernetes: &KubernetesDiscovery{Token: "${file:" + secretFile + "}"},
			},
		}},
	}

	if err := ExpandSecrets(c); err != nil {
		t.Fatalf("ExpandSecrets: %v", err)
	}
	if c.Admin.Token != "s3cr3t-token-value" {
		t.Errorf("admin token = %q, want resolved env value", c.Admin.Token)
	}
	if got := c.Servers[0].Locations[0].Headers["X-Api-Key"]; got != "Bearer s3cr3t-token-value" {
		t.Errorf("header = %q, want embedded env value", got)
	}
	if got := c.Upstreams[0].Discovery.Kubernetes.Token; got != "file-secret-value" {
		t.Errorf("k8s token = %q, want trimmed file value", got)
	}
	// Resolved values must be registered for redaction.
	if masked := redact.Apply("token=s3cr3t-token-value end"); !strings.Contains(masked, redact.Mask) {
		t.Errorf("resolved env secret not redacted: %q", masked)
	}
	if masked := redact.Apply("k8s=file-secret-value end"); !strings.Contains(masked, redact.Mask) {
		t.Errorf("resolved file secret not redacted: %q", masked)
	}
}

func TestResolveSecretReferenceIsBoundedAndStrict(t *testing.T) {
	t.Setenv("ASKJUL_TEST_SECRET", "fake-secret")
	file := filepath.Join(t.TempDir(), "credential")
	if err := os.WriteFile(file, []byte("file-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for reference, want := range map[string]string{
		"${env:ASKJUL_TEST_SECRET}": "fake-secret",
		"${file:" + file + "}":      "file-secret",
	} {
		got, err := ResolveSecretReference(context.Background(), reference, 64)
		if err != nil || string(got) != want {
			t.Errorf("ResolveSecretReference(%q) = %q, %v", reference, got, err)
		}
	}
	for _, reference := range []string{
		"literal-secret",
		"${env:ASKJUL_TEST_SECRET}${env:ASKJUL_TEST_SECRET}",
		"${secret:" + file + "}",
	} {
		if got, err := ResolveSecretReference(context.Background(), reference, 64); err == nil || len(got) != 0 {
			t.Errorf("invalid reference %q returned %q, %v", reference, got, err)
		}
		if got, err := ResolveSecretReference(context.Background(), "${env:ASKJUL_TEST_SECRET}", 0); err == nil || len(got) != 0 {
			t.Errorf("non-positive byte limit returned %q, %v", got, err)
		}
	}
	if got, err := ResolveSecretReference(context.Background(), "${env:ASKJUL_TEST_SECRET}", 4); err == nil || len(got) != 0 {
		t.Errorf("oversized environment secret returned %q, %v", got, err)
	}
	if got, err := ResolveSecretReference(context.Background(), "${file:"+file+"}", 4); err == nil || len(got) != 0 {
		t.Errorf("oversized file secret returned %q, %v", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := ResolveSecretReference(ctx, "${env:ASKJUL_TEST_SECRET}", 64); !errors.Is(err, context.Canceled) || len(got) != 0 {
		t.Errorf("cancelled reference resolution returned %q, %v", got, err)
	}
}

func TestExpandSecretsErrors(t *testing.T) {
	cases := map[string]*Config{
		"missing env":    {Admin: AdminConfig{Token: "${env:JUL_DOES_NOT_EXIST_XYZ}"}},
		"missing file":   {Admin: AdminConfig{Token: "${file:/no/such/secret/file}"}},
		"unknown scheme": {Admin: AdminConfig{Token: "${vault:secret/data}"}},
		"empty env":      {Admin: AdminConfig{Token: "${env:}"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if err := ExpandSecrets(c); err == nil {
				t.Fatalf("expected error for %s", name)
			}
		})
	}
}

func TestExpandSecretsAppliesRedactFloor(t *testing.T) {
	// The redact registry is a process-global; restore the default floor and use
	// distinctive short values that cannot collide with other tests' Apply input.
	defer redact.SetMinLen(redact.DefaultMinLen)
	t.Setenv("JUL_TEST_SHORT", "Xq7") // 3 chars, below the default floor of 4

	// Default floor (4): a 3-char resolved secret is not registered for masking.
	c := &Config{Admin: AdminConfig{Token: "${env:JUL_TEST_SHORT}"}}
	if err := ExpandSecrets(c); err != nil {
		t.Fatalf("ExpandSecrets: %v", err)
	}
	if masked := redact.Apply("v=Xq7 w"); strings.Contains(masked, redact.Mask) {
		t.Errorf("short secret masked at the default floor: %q", masked)
	}

	// Lowering redact_min_secret_length registers and masks the short secret.
	c2 := &Config{
		Global: GlobalConfig{RedactMinSecretLength: 3},
		Admin:  AdminConfig{Token: "${env:JUL_TEST_SHORT}"},
	}
	if err := ExpandSecrets(c2); err != nil {
		t.Fatalf("ExpandSecrets: %v", err)
	}
	if masked := redact.Apply("v=Xq7 w"); !strings.Contains(masked, redact.Mask) {
		t.Errorf("short secret not masked after lowering the floor: %q", masked)
	}
}

func TestExpandSecretsNoRefIsNoop(t *testing.T) {
	c := &Config{Admin: AdminConfig{Token: "literal-token"}}
	if err := ExpandSecrets(c); err != nil {
		t.Fatalf("ExpandSecrets: %v", err)
	}
	if c.Admin.Token != "literal-token" {
		t.Errorf("token changed: %q", c.Admin.Token)
	}
}

func TestContainsStringValueUsesSecretTraversal(t *testing.T) {
	c := &Config{
		Admin: AdminConfig{Token: "prefix-needle-suffix"},
		Servers: []ServerConfig{{Locations: []LocationConfig{{
			Headers: map[string]string{"X-Token": "map-secret"},
		}}}},
	}
	for _, value := range []string{"needle", "map-secret"} {
		if !ContainsStringValue(c, value) {
			t.Fatalf("ContainsStringValue(%q) = false, want true", value)
		}
	}
	for _, value := range []string{"", "absent"} {
		if ContainsStringValue(c, value) {
			t.Fatalf("ContainsStringValue(%q) = true, want false", value)
		}
	}
	if ContainsStringValue(nil, "needle") {
		t.Fatal("ContainsStringValue(nil) = true, want false")
	}
}

// TestExpandSecretsResolvesEgressAllow proves a secret-referenced [egress].allow
// entry resolves through the same reflection walk as every other string field,
// so a startup-bound egress policy sees consistent, resolved destinations. The
// resolved allow-list must then validate as an ordinary host entry.
func TestExpandSecretsResolvesEgressAllow(t *testing.T) {
	t.Setenv("JUL_TEST_EGRESS_IDP", "idp.example.com")
	c := &Config{
		Egress: EgressConfig{Enabled: true, Allow: []string{"${env:JUL_TEST_EGRESS_IDP}", "10.0.0.0/8"}},
	}
	if err := ExpandSecrets(c); err != nil {
		t.Fatalf("ExpandSecrets: %v", err)
	}
	if c.Egress.Allow[0] != "idp.example.com" {
		t.Errorf("egress.allow[0] = %q, want the resolved env value", c.Egress.Allow[0])
	}
	if errs := validateEgress(c.Egress); len(errs) != 0 {
		t.Errorf("validateEgress after secret resolution: %v", errs)
	}
}

func TestCountSecretRefs(t *testing.T) {
	c := &Config{
		Admin: AdminConfig{Token: "${env:A}"},
		Servers: []ServerConfig{{
			Locations: []LocationConfig{{
				Headers: map[string]string{"H": "${file:/x} and ${env:B}"},
			}},
		}},
	}
	if got := CountSecretRefs(c); got != 3 {
		t.Errorf("CountSecretRefs = %d, want 3", got)
	}
}

func TestContainsSecretRef(t *testing.T) {
	if !containsSecretRef("${env:X}") {
		t.Error("env ref not detected")
	}
	if containsSecretRef("literal") {
		t.Error("literal flagged as ref")
	}
	if containsSecretRef("${vault:x}") {
		t.Error("unknown scheme should not count as a supported ref")
	}
}

func TestResolveDoesNotMutateLiveRedaction(t *testing.T) {
	redact.Install(redact.EmptyState())
	t.Setenv("JUL_RESOLVE_TEST", "resolve-secret")

	c := &Config{Admin: AdminConfig{Token: "${env:JUL_RESOLVE_TEST}"}}
	expanded, state, digests, err := Resolve(c)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if expanded.Admin.Token != "resolve-secret" {
		t.Fatalf("expanded token = %q, want resolve-secret", expanded.Admin.Token)
	}
	if state.Count() != 1 {
		t.Fatalf("state count = %d, want 1", state.Count())
	}
	if digests["${env:JUL_RESOLVE_TEST}"] == "" {
		t.Fatal("expected digest for env reference")
	}
	if redact.Apply("resolve-secret") != "resolve-secret" {
		t.Fatal("Resolve mutated the live redaction registry")
	}
	// After explicit install the secret is masked.
	redact.Install(state)
	if redact.Apply("resolve-secret") != "***" {
		t.Fatal("installed state does not mask the secret")
	}
}

func TestResolveReturnsFileDigest(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "secret")
	if err := os.WriteFile(secretFile, []byte("file-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	c := &Config{Admin: AdminConfig{Token: "${file:" + secretFile + "}"}}
	_, _, digests, err := Resolve(c)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	ref := "${file:" + secretFile + "}"
	if digests[ref] == "" {
		t.Fatal("expected digest for file reference")
	}
}

func TestSecretFileRejectsOversizedAndNonregularSources(t *testing.T) {
	if _, err := resolveOne("file", t.TempDir()); err == nil {
		t.Fatal("directory accepted as secret")
	}
	path := filepath.Join(t.TempDir(), "oversized-secret")
	if err := os.WriteFile(path, []byte("credential"+strings.Repeat(" ", 1<<20)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveOne("file", path); err == nil {
		t.Fatal("oversized secret file accepted")
	}
}

func TestRedactErrorAndPreflightCloneMaskResolvedSecrets(t *testing.T) {
	const secret = "canary-secret-token-758"
	state := redact.NewState([]string{secret}, 4)

	if RedactError(state, nil) != nil {
		t.Fatal("RedactError(nil) != nil")
	}
	plain := errors.New("plain failure")
	if got := RedactError(state, plain); got != plain {
		t.Fatalf("unchanged error was wrapped: %v", got)
	}
	if got := RedactError(redact.EmptyState(), errors.New(secret)); got.Error() != secret {
		t.Fatalf("empty state masked secret: %v", got)
	}

	joinedUnchanged := errors.Join(errors.New("first"), errors.New("second"))
	if got := RedactError(state, joinedUnchanged); got != joinedUnchanged {
		t.Fatal("unchanged joined error was rebuilt")
	}

	joinedSecret := errors.Join(errors.New("ok"), fmt.Errorf("bad %s", secret))
	redactedJoined := RedactError(state, joinedSecret)
	if strings.Contains(redactedJoined.Error(), secret) || !strings.Contains(redactedJoined.Error(), redact.Mask) {
		t.Fatalf("joined secret was not masked: %v", redactedJoined)
	}

	for _, sentinel := range []error{context.Canceled, context.DeadlineExceeded} {
		wrapped := fmt.Errorf("provider %s: %w", secret, sentinel)
		got := RedactError(state, wrapped)
		if strings.Contains(got.Error(), secret) || !errors.Is(got, sentinel) {
			t.Fatalf("sentinel %v lost or unmasked: %v", sentinel, got)
		}
	}

	t.Setenv("JUL_PREFLIGHT_SECRET_758", secret)
	badValidate := &Config{
		Servers: []ServerConfig{{
			Listen: "127.0.0.1:8080",
			TLS: &TLSConfig{
				Enabled:    true,
				Cert:       "/nonexistent/cert.pem",
				Key:        "/nonexistent/key.pem",
				ClientAuth: &ClientAuthConfig{Mode: "require", CAFile: "/nonexistent/${env:JUL_PREFLIGHT_SECRET_758}/ca.pem"},
			},
			Locations: []LocationConfig{{Match: MatchConfig{Type: "prefix", Path: "/"}, Return: 200}},
		}},
	}
	err := PreflightClone(badValidate)
	if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), redact.Mask) {
		t.Fatalf("PreflightClone Validate error leaked secret: %v", err)
	}

	goodValidate := &Config{
		Admin:   AdminConfig{Token: "${env:JUL_PREFLIGHT_SECRET_758}"},
		Servers: []ServerConfig{{Listen: "127.0.0.1:8080", Locations: []LocationConfig{{Match: MatchConfig{Type: "prefix", Path: "/"}, Return: 200}}}},
	}
	err = PreflightClone(goodValidate, func(expanded *Config) error {
		return fmt.Errorf("runtime check failed for %s", expanded.Admin.Token)
	})
	if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), redact.Mask) {
		t.Fatalf("PreflightClone extra validator leaked secret: %v", err)
	}

	// Regression (Pass 1 #6): fmt.Errorf("%s: %w: %w", secret, e1, e2) carries secret in outer text,
	// and non-comparable error types must not panic during RedactError.
	multiWrap := fmt.Errorf("outer %s: %w: %w", secret, errors.New("child1"), errors.New("child2"))
	gotMulti := RedactError(state, multiWrap)
	if strings.Contains(gotMulti.Error(), secret) || !strings.Contains(gotMulti.Error(), redact.Mask) {
		t.Fatalf("fmt multi-wrap outer secret leaked: %v", gotMulti)
	}
	nonCmp := errors.Join(nonComparableErr{parts: []string{"ok"}}, nonComparableErr{parts: []string{secret}})
	gotNonCmp := RedactError(state, nonCmp)
	if strings.Contains(gotNonCmp.Error(), secret) {
		t.Fatalf("non-comparable error leaked secret: %v", gotNonCmp)
	}

	// Regression (Pass 1 #4): resolved secret containing "${...}" must not undergo second-order expansion.
	const dollarSecret = "p@ss${foo:bar}123"
	t.Setenv("JUL_DOLLAR_SECRET_758", dollarSecret)
	dollarCfg := &Config{
		Admin:   AdminConfig{Enabled: true, Listen: "127.0.0.1:9090", Token: "${env:JUL_DOLLAR_SECRET_758}"},
		Servers: []ServerConfig{{Listen: "127.0.0.1:8080", Locations: []LocationConfig{{Match: MatchConfig{Type: "prefix", Path: "/"}, Return: 200}}}},
	}
	resolvedOnce, _, _, err := Resolve(dollarCfg)
	if err != nil {
		t.Fatalf("first Resolve failed on dollar-brace secret: %v", err)
	}
	if err := PreflightClone(resolvedOnce); err != nil {
		t.Fatalf("PreflightClone re-evaluated resolved dollar-brace secret: %v", err)
	}
	// Regression (Pass 2 #2): passing an already-resolved *Config to PreflightClone must still redact errors.
	err = PreflightClone(resolvedOnce, func(expanded *Config) error {
		return fmt.Errorf("already-resolved check failed for %q", expanded.Admin.Token)
	})
	if err == nil || strings.Contains(err.Error(), dollarSecret) || !strings.Contains(err.Error(), redact.Mask) {
		t.Fatalf("PreflightClone on already-resolved config leaked secret: %v", err)
	}

	// Regression (Pass 2 #3): secrets containing quotes, backslashes, or tabs formatted via %q must be masked.
	const quotedSecret = "tok\"sec\\ret\t758"
	quotedState := redact.NewState([]string{quotedSecret}, 4)
	if quotedState.Count() != 1 {
		t.Fatalf("Count = %d, want 1", quotedState.Count())
	}
	qErr := fmt.Errorf("static root %q: open %s: no such file", "/missing/"+quotedSecret+"/pub", "/missing/"+quotedSecret+"/pub")
	gotQ := RedactError(quotedState, qErr)
	if strings.Contains(gotQ.Error(), "tok") || strings.Contains(gotQ.Error(), "758") {
		t.Fatalf("%%q-formatted secret leaked in RedactError: %v", gotQ)
	}

	// Regression (Pass 3 #1): raw parsed vs cloned Config must satisfy both reflect.DeepEqual and SameValues,
	// and SameValues must also equate resolved configs regardless of equal-length secret map ordering.
	rawParsed, err := Parse([]byte("[global]\nlog_level = \"info\"\n[[servers]]\nlisten = \"127.0.0.1:8080\"\n[[servers.locations]]\nmatch = { type = \"prefix\", path = \"/\" }\nreturn = 200\n"))
	if err != nil {
		t.Fatal(err)
	}
	marshaled, err := Marshal(rawParsed)
	if err != nil {
		t.Fatal(err)
	}
	reparsed, err := Parse(marshaled)
	if err != nil {
		t.Fatal(err)
	}
	rawCloned, err := rawParsed.Clone()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reparsed, rawCloned) || !SameValues(reparsed, rawCloned) {
		t.Fatalf("reparsed and cloned Configs are not DeepEqual / SameValues:\nreparsed=%#v\ncloned=%#v", reparsed, rawCloned)
	}
	t.Setenv("JUL_EQ_SEC_A", "equal-len-aaaa")
	t.Setenv("JUL_EQ_SEC_B", "equal-len-bbbb")
	eqCfg := &Config{
		Admin: AdminConfig{Enabled: true, Listen: "127.0.0.1:9090", Token: "${env:JUL_EQ_SEC_A}"},
		Servers: []ServerConfig{{
			Listen:    "127.0.0.1:8080",
			Locations: []LocationConfig{{Match: MatchConfig{Type: "prefix", Path: "/"}, Headers: map[string]string{"X-Sec": "${env:JUL_EQ_SEC_B}"}, Return: 200}},
		}},
	}
	eq1, _, _, err := Resolve(eqCfg)
	if err != nil {
		t.Fatal(err)
	}
	eq2, _, _, err := Resolve(eqCfg)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(eq1, eq2) || !SameValues(eq1, eq2) {
		t.Fatal("resolved configs with equal-length secrets differed in redaction ordering")
	}
	if SameValues(nil, rawParsed) || !SameValues(nil, nil) {
		t.Fatal("SameValues nil handling broken")
	}

	// Regression (Pass 3 #4): whitespace-padded secret trimmed by validators must remain masked.
	const paddedSecret = "  padded-canary-758  "
	t.Setenv("JUL_PADDED_SECRET_758", paddedSecret)
	paddedCfg := &Config{
		Servers: []ServerConfig{{
			Listen:    "127.0.0.1:8080",
			Locations: []LocationConfig{{Match: MatchConfig{Type: "prefix", Path: "/"}, ProxyPass: "https://up"}},
		}},
		Upstreams: []UpstreamConfig{{
			Name:    "up",
			Servers: []UpstreamServer{{Address: "127.0.0.1:9000", Weight: 1}},
			BackendTLS: &BackendTLSConfig{
				CAFile: "${env:JUL_PADDED_SECRET_758}",
			},
		}},
	}
	if err := PreflightClone(paddedCfg); err == nil || strings.Contains(err.Error(), "padded-canary-758") {
		t.Fatalf("whitespace-trimmed secret leaked in PreflightClone: %v", err)
	}

	// Regression (Pass 3 #5): invalid UTF-8 secret bytes are rejected without leaking raw bytes.
	badUTF8File := filepath.Join(t.TempDir(), "bad-utf8.sec")
	if err := os.WriteFile(badUTF8File, []byte("bad\xffsecret758\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	badUTF8Cfg := &Config{Admin: AdminConfig{Token: "${file:" + badUTF8File + "}"}}
	if _, _, _, err := Resolve(badUTF8Cfg); err == nil || strings.Contains(err.Error(), "secret758") {
		t.Fatalf("invalid UTF-8 file secret accepted or leaked: %v", err)
	}
	if runtime.GOOS != "windows" {
		// Windows UTF-16 environment APIs coerce invalid UTF-8 bytes to U+FFFD on Setenv.
		t.Setenv("JUL_BAD_UTF8_758", "bad\xffenvsecret758")
		badUTF8EnvCfg := &Config{Admin: AdminConfig{Token: "${env:JUL_BAD_UTF8_758}"}}
		if _, _, _, err := Resolve(badUTF8EnvCfg); err == nil || strings.Contains(err.Error(), "envsecret758") {
			t.Fatalf("invalid UTF-8 env secret accepted or leaked: %v", err)
		}
	}

	// validateWAF rejects newline, trailing backslash, and trailing backtick in directives_files.
	for _, df := range []string{"rules.conf\nSecAuditLog /tmp/x", `rules.conf\`, "rules.conf`"} {
		badWAF := &Config{
			WAF:     WAFConfig{Enabled: true, DirectivesFiles: []string{df}},
			Servers: []ServerConfig{{Listen: "127.0.0.1:8080", Locations: []LocationConfig{{Match: MatchConfig{Type: "prefix", Path: "/"}, Return: 200}}}},
		}
		if err := Validate(badWAF); err == nil {
			t.Fatalf("Validate accepted unsafe directives_files %q", df)
		}
	}
}

type nonComparableErr struct {
	parts []string
}

func (e nonComparableErr) Error() string { return strings.Join(e.parts, ":") }
