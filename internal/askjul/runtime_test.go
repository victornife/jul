// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
)

func TestRuntimeLoadsPrivateSettingsOnDemandAndReadsCredentialAfterConsent(t *testing.T) {
	t.Setenv("ASKJUL_TEST_CREDENTIAL", "test-secret")
	path := writePrivateSettings(t, `enabled = true
endpoint = "https://api.openai.com/v1/chat/completions"
allowed_host = "api.openai.com"
model = "qualification-model"
credential_ref = "${env:ASKJUL_TEST_CREDENTIAL}"
`)
	credential := &fakeHelper{result: helperResponse{Content: `{"answer":"Grounded answer.","citation_topic_ids":["first-proxy"],"insufficient_evidence":false}`, Egress: egressSent}}
	runtime, err := newRuntime(path, testBuildIdentity(), credential)
	if err != nil {
		t.Fatal(err)
	}

	preview, status := runtime.Prepare(context.Background(), "first-proxy", "operator-1")
	if status.Status != statusAvailable || preview.Model != "qualification-model" {
		t.Fatalf("preview = %+v, status = %+v", preview, status)
	}
	if credential.calls != 0 {
		t.Fatal("opening the preview read a credential or invoked the helper")
	}
	if string(credential.request.Credential) != "" {
		t.Fatal("preview exposed a credential")
	}

	result := runtime.Confirm(context.Background(), preview.Token, "operator-1", true, func(context.Context, string) bool { return true })
	if result.Status != statusAvailable || result.Answer != "Grounded answer." {
		t.Fatalf("confirmed result = %+v", result)
	}
	if credential.calls != 1 || string(credential.request.Credential) != "test-secret" {
		t.Fatalf("credential/helper invocation = %d, secret = %q", credential.calls, credential.request.Credential)
	}
}

func TestRuntimeOverviewIsSecretFreeAndDoesNotResolveCredential(t *testing.T) {
	const credentialName = "ASKJUL_OVERVIEW_CREDENTIAL_DO_NOT_RESOLVE"
	t.Setenv(credentialName, "")
	path := writePrivateSettings(t, `enabled = true
endpoint = "https://api.openai.com/v1/chat/completions"
allowed_host = "api.openai.com"
model = "overview-model"
credential_ref = "${env:`+credentialName+`}"
`)
	runtime, err := newRuntime(path, testBuildIdentity(), &fakeHelper{})
	if err != nil {
		t.Fatal(err)
	}
	overview := runtime.Overview(t.Context())
	if overview.Provider.State != "enabled" || overview.Provider.Model != "overview-model" ||
		overview.Provider.Destination != "https://api.openai.com/v1/chat/completions" ||
		overview.Provider.CredentialOwner != credentialOwnerDeploymentAdmin {
		t.Fatalf("provider overview = %+v", overview.Provider)
	}
	encoded, err := json.Marshal(overview)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte(path)) || bytes.Contains(encoded, []byte(credentialName)) ||
		bytes.Contains(encoded, []byte("credential_ref")) {
		t.Fatalf("overview disclosed settings details: %s", encoded)
	}
	if overview.Topics == 0 || overview.ManifestDigest == "" || len(overview.Starters) == 0 ||
		overview.Limits.QuestionBytes != maxQuestionBytes {
		t.Fatalf("overview omitted release or request metadata: %+v", overview)
	}
}

func TestRuntimeSettingsChangeInvalidatesConfirmation(t *testing.T) {
	path := writePrivateSettings(t, privateSettingsText("model-one"))
	helper := &fakeHelper{}
	runtime, err := newRuntime(path, testBuildIdentity(), helper)
	if err != nil {
		t.Fatal(err)
	}
	preview, status := runtime.Prepare(context.Background(), "first-proxy", "operator-1")
	if status.Status != statusAvailable {
		t.Fatalf("preview = %+v", status)
	}
	if err := os.WriteFile(path, []byte(privateSettingsText("model-two")), 0o600); err != nil {
		t.Fatal(err)
	}
	result := runtime.Confirm(context.Background(), preview.Token, "operator-1", true, func(context.Context, string) bool { return true })
	if result.Status != statusUnavailable || result.Reason != "settings_changed" || helper.calls != 0 {
		t.Fatalf("changed settings did not invalidate confirmation: %+v helper=%d", result, helper.calls)
	}
}

func TestRuntimeDeclineRetiresPreviewWhateverTheSettings(t *testing.T) {
	for name, replacement := range map[string]string{
		"invalid":  "enabled = [\n",
		"disabled": "enabled = false\n",
		"missing":  "",
	} {
		t.Run(name, func(t *testing.T) {
			path := writePrivateSettings(t, privateSettingsText("model-one"))
			helper := &fakeHelper{}
			runtime, err := newRuntime(path, testBuildIdentity(), helper)
			if err != nil {
				t.Fatal(err)
			}
			preview, status := runtime.Prepare(t.Context(), "first-proxy", "operator-1")
			if status.Status != statusAvailable {
				t.Fatalf("preview = %+v", status)
			}
			if replacement == "" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, []byte(replacement), 0o600); err != nil {
				t.Fatal(err)
			}
			for attempt := range 2 {
				// A repeated withdrawal is a no-op, so clients can retry safely.
				result := runtime.Confirm(t.Context(), preview.Token, "operator-1", false, nil)
				if result.Status != statusConsentRequired || result.ProviderEgress != egressNotSent {
					t.Fatalf("decline %d = %+v", attempt, result)
				}
			}
			runtime.service.mu.Lock()
			_, pending := runtime.service.pending[preview.Token]
			runtime.service.mu.Unlock()
			if pending || helper.calls != 0 {
				t.Fatalf("declined preview still pending=%v helper calls=%d", pending, helper.calls)
			}
		})
	}
}

func TestRuntimeRereadsSettingsBeforeDispatch(t *testing.T) {
	t.Setenv("ASKJUL_TEST_CREDENTIAL", "old-test-credential")
	path := writePrivateSettings(t, privateSettingsText("original-model"))
	helper := &fakeHelper{}
	runtime, err := newRuntime(path, testBuildIdentity(), helper)
	if err != nil {
		t.Fatal(err)
	}
	preview, prepared := runtime.Prepare(t.Context(), "first-proxy", "operator")
	if prepared.Status != statusAvailable {
		t.Fatal(prepared)
	}
	authChecks := 0
	result := runtime.Confirm(t.Context(), preview.Token, "operator", true, func(context.Context, string) bool {
		authChecks++
		if authChecks == 2 {
			// Change the file after the initial confirmation load, without a
			// concurrent Prepare/Confirm to advance the in-memory epoch.
			if err := os.WriteFile(path, []byte("enabled = false\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return true
	})
	if result.Reason != "settings_changed" || helper.calls != 0 {
		t.Fatalf("changed file did not block dispatch: %+v; helper calls=%d", result, helper.calls)
	}
}

func TestRuntimeDetectsSettingsChangedDuringFinalAuthorization(t *testing.T) {
	t.Setenv("ASKJUL_TEST_CREDENTIAL", "old-test-credential")
	path := writePrivateSettings(t, privateSettingsText("original-model"))
	helper := &fakeHelper{}
	runtime, err := newRuntime(path, testBuildIdentity(), helper)
	if err != nil {
		t.Fatal(err)
	}
	preview, prepared := runtime.Prepare(t.Context(), "first-proxy", "operator")
	if prepared.Status != statusAvailable {
		t.Fatal(prepared)
	}
	authChecks := 0
	result := runtime.Confirm(t.Context(), preview.Token, "operator", true, func(context.Context, string) bool {
		authChecks++
		if authChecks == 3 {
			// The authorization check immediately before the final settings reread.
			if err := os.WriteFile(path, []byte(privateSettingsText("changed-model")), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return true
	})
	if authChecks != 4 || result.Reason != "settings_changed" || result.ProviderEgress != egressNotSent || helper.calls != 0 {
		t.Fatalf("edit during final authorization was not detected: %+v; auth checks=%d helper calls=%d", result, authChecks, helper.calls)
	}
}

func TestRuntimeRejectsNonPrivateAndMalformedSettings(t *testing.T) {
	path := writePrivateSettings(t, privateSettingsText("qualification-model"))
	runtime, err := newRuntime(path, testBuildIdentity(), &fakeHelper{})
	if err != nil {
		t.Fatal(err)
	}
	// Windows ACL privacy is an operator responsibility; mode bits are not enforced there.
	if goruntime.GOOS != "windows" {
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, result := runtime.Prepare(context.Background(), "first-proxy", "operator-1"); result.Reason != "settings_invalid" {
			t.Fatalf("world-readable settings accepted: %+v", result)
		}
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, []byte("unknown = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, result := runtime.Prepare(context.Background(), "first-proxy", "operator-1"); result.Reason != "settings_invalid" {
		t.Fatalf("unknown settings field accepted: %+v", result)
	}
}

func TestRuntimeSettingsBoundariesAndCredentialReferences(t *testing.T) {
	runtime, err := newRuntime("", testBuildIdentity(), &fakeHelper{})
	if err != nil {
		t.Fatal(err)
	}
	cfg, credential, digest, err := runtime.loadSettings(context.Background())
	if err != nil || cfg.Enabled || credential != nil || digest == "" {
		t.Fatalf("empty settings path = cfg=%+v credential=%v digest=%q err=%v", cfg, credential, digest, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelledRuntime := &Runtime{path: filepath.Join(t.TempDir(), "settings.toml")}
	if _, _, _, err := cancelledRuntime.loadSettings(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled settings load error = %v", err)
	}

	dir := t.TempDir()
	missing := &Runtime{path: filepath.Join(dir, "missing.toml")}
	if _, _, _, err := missing.loadSettings(context.Background()); err == nil {
		t.Fatal("missing settings file accepted")
	}
	directory := &Runtime{path: dir}
	if _, _, _, err := directory.loadSettings(context.Background()); err == nil {
		t.Fatal("directory accepted as settings file")
	}
	largePath := filepath.Join(dir, "large.toml")
	if err := os.WriteFile(largePath, []byte(strings.Repeat("x", maxSettingsBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := (&Runtime{path: largePath}).loadSettings(context.Background()); err == nil {
		t.Fatal("oversized settings file accepted")
	}

	disabledPath := writePrivateSettings(t, "enabled = false\n")
	disabled, _, disabledDigest, err := (&Runtime{path: disabledPath}).loadSettings(context.Background())
	if err != nil || disabled.Enabled || disabledDigest == "" {
		t.Fatalf("disabled settings = %+v digest=%q err=%v", disabled, disabledDigest, err)
	}

	for _, settingsText := range []string{
		"enabled = true\n",
		`enabled = true
	endpoint = "http://api.openai.com/v1/chat/completions"
	allowed_host = "api.openai.com"
	model = "m"
	credential_ref = "${env:TEST_CREDENTIAL}"
	`,
	} {
		path := writePrivateSettings(t, settingsText)
		if _, _, _, err := (&Runtime{path: path}).loadSettings(context.Background()); err == nil {
			t.Fatalf("invalid enabled settings accepted: %q", settingsText)
		}
	}

	t.Setenv("ASKJUL_CREDENTIAL_TEST", "credential-value")
	got, err := (referencedCredential{reference: "${env:ASKJUL_CREDENTIAL_TEST}"}).Read(context.Background())
	if err != nil || string(got) != "credential-value" {
		t.Fatalf("environment credential = %q, err=%v", got, err)
	}
	t.Setenv("ASKJUL_EMPTY_CREDENTIAL_TEST", "")
	if _, err := (referencedCredential{reference: "${env:ASKJUL_EMPTY_CREDENTIAL_TEST}"}).Read(context.Background()); err == nil {
		t.Fatal("empty environment credential accepted")
	}
	if _, err := (referencedCredential{reference: "${env:ASKJUL_MISSING_CREDENTIAL_TEST}"}).Read(context.Background()); err == nil {
		t.Fatal("missing environment credential accepted")
	}
}

func TestPublicRuntimeWrappersAndExplicitDisabledStatus(t *testing.T) {
	path := writePrivateSettings(t, "enabled = false\n")
	t.Setenv(settingsEnvironment, path)
	fromEnv, err := NewRuntimeFromEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	if fromEnv.BuildInfo().Product != "Jul.IA" {
		t.Fatalf("runtime build identity = %+v", fromEnv.BuildInfo())
	}
	empty, err := NewRuntime("")
	if err != nil {
		t.Fatal(err)
	}
	preview, result := empty.Prepare(context.Background(), "first-proxy", "operator")
	if preview.Token != "" || result.Reason != "feature_disabled" || result.Status != statusDisabled {
		t.Fatalf("disabled runtime preview/result = %+v/%+v", preview, result)
	}
	result = fromEnv.Confirm(context.Background(), "token", "operator", true, nil)
	if result.Reason != "feature_disabled" || result.Status != statusDisabled {
		t.Fatalf("disabled runtime confirm = %+v", result)
	}
	if got := NewProcessRunner(); got == nil {
		t.Fatal("NewProcessRunner returned nil")
	}
}

func TestRuntimeRefusesWhitespaceCredentialBeforeDispatch(t *testing.T) {
	// net/http would send "sk-echo-token"; refusing the credential means the
	// echo guard never has to match bytes that differ from what was sent.
	t.Setenv("ASKJUL_TEST_CREDENTIAL", "sk-echo-token \t")
	path := writePrivateSettings(t, privateSettingsText("qualification-model"))
	helper := &fakeHelper{result: helperResponse{
		Content: `{"answer":"sk-echo-token","citation_topic_ids":["first-proxy"],"insufficient_evidence":false}`,
		Egress:  egressSent,
	}}
	runtime, err := newRuntime(path, testBuildIdentity(), helper)
	if err != nil {
		t.Fatal(err)
	}
	preview, prepared := runtime.Prepare(t.Context(), "first-proxy", "operator")
	if prepared.Status != statusAvailable {
		t.Fatal(prepared)
	}
	result := runtime.Confirm(t.Context(), preview.Token, "operator", true, allow)
	encoded, _ := json.Marshal(result)
	if result.Reason != "credential_invalid" || result.ProviderEgress != egressNotSent || helper.calls != 0 ||
		bytes.Contains(encoded, []byte("sk-echo-token")) {
		t.Fatalf("whitespace credential = %s; helper calls = %d", encoded, helper.calls)
	}
}

func TestOperatorAndDeploymentRuntimesShareProviderContract(t *testing.T) {
	t.Setenv("ASKJUL_OPERATOR_CREDENTIAL", "operator-local-secret")

	deploymentCredential := filepath.Join(t.TempDir(), "deployment-credential")
	if err := os.WriteFile(deploymentCredential, []byte("deployment-admin-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		owner      string
		credential string
		wantSecret string
	}{
		{
			name:       "operator-local environment reference",
			owner:      credentialOwnerLocal,
			credential: "${env:ASKJUL_OPERATOR_CREDENTIAL}",
			wantSecret: "operator-local-secret",
		},
		{
			name:       "deployment-admin file reference",
			owner:      credentialOwnerDeploymentAdmin,
			credential: "${file:" + deploymentCredential + "}",
			wantSecret: "deployment-admin-secret",
		},
	}

	var firstPayload []byte
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writePrivateSettings(t, privateSettingsWithCredential("qualification-model", tt.credential))
			helper := &fakeHelper{result: helperResponse{
				Content: `{"answer":"Grounded answer.","citation_topic_ids":["first-proxy"],"insufficient_evidence":false}`,
				Egress:  egressSent,
			}}
			runtime, err := newRuntimeWithOwner(path, testBuildIdentity(), helper, tt.owner)
			if err != nil {
				t.Fatal(err)
			}

			preview, prepared := runtime.Prepare(context.Background(), "first-proxy", "operator-1")
			if prepared.Status != statusAvailable || preview.CredentialOwner != tt.owner {
				t.Fatalf("preview = %+v, prepared result = %+v", preview, prepared)
			}
			if helper.calls != 0 {
				t.Fatal("preparing help invoked the provider helper")
			}

			result := runtime.Confirm(context.Background(), preview.Token, "operator-1", true, allow)
			if result.Status != statusAvailable || helper.calls != 1 {
				t.Fatalf("confirmed result = %+v, helper calls = %d", result, helper.calls)
			}
			if string(helper.request.Credential) != tt.wantSecret {
				t.Fatalf("provider credential = %q, want the scoped reference value", helper.request.Credential)
			}
			if helper.request.Endpoint != preview.Destination || helper.request.Model != preview.Model {
				t.Fatalf("provider request differs from the preview destination/model: %+v", helper.request)
			}
			if firstPayload == nil {
				firstPayload = append([]byte(nil), helper.request.Payload...)
			} else if string(helper.request.Payload) != string(firstPayload) {
				t.Fatal("operator and deployment runtimes used different serialized provider payloads")
			}
		})
	}
}

func TestRuntimeSurfacesReconfigurationFailures(t *testing.T) {
	path := writePrivateSettings(t, privateSettingsText("qualification-model"))
	runtime, err := newRuntime(path, testBuildIdentity(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, result := runtime.Prepare(context.Background(), "first-proxy", "operator"); result.Reason != "settings_invalid" {
		t.Fatalf("prepare without helper = %+v", result)
	}
	if result := runtime.Confirm(context.Background(), "token", "operator", true, allow); result.Reason != "settings_invalid" {
		t.Fatalf("confirm without helper = %+v", result)
	}
}

func testBuildIdentity() buildIdentity {
	return buildIdentity{
		Product: "Jul.IA", Version: "test-version",
		Commit: "0123456789abcdef0123456789abcdef01234567",
		OS:     "linux", Arch: "amd64",
		Capabilities: map[string]bool{"importer": true, "ask_jul": true},
	}
}

func privateSettingsText(model string) string {
	return privateSettingsWithCredential(model, "${env:ASKJUL_TEST_CREDENTIAL}")
}

func privateSettingsWithCredential(model, credentialRef string) string {
	return `enabled = true
endpoint = "https://api.openai.com/v1/chat/completions"
allowed_host = "api.openai.com"
model = "` + model + `"
credential_ref = '` + credentialRef + `'
`
}

func writePrivateSettings(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ask-jul.toml")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
