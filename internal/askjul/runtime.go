// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul

package askjul

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"regexp"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"jul/internal/config"
)

const (
	settingsEnvironment  = "JUL_ASK_JUL_SETTINGS"
	maxSettingsBytes     = 8 << 10
	credentialOwnerLocal = "operator-local"
)

var credentialReferencePattern = regexp.MustCompile(`^\$\{(env|file):([^{}]+)\}$`)

type Runtime struct {
	path            string
	credentialOwner string
	service         *service
}

type privateSettings struct {
	Enabled       bool   `toml:"enabled"`
	Endpoint      string `toml:"endpoint"`
	AllowedHost   string `toml:"allowed_host"`
	Model         string `toml:"model"`
	CredentialRef string `toml:"credential_ref"`
}

type referencedCredential struct {
	reference string
}

func (c referencedCredential) Read(ctx context.Context) ([]byte, error) {
	value, err := config.ResolveSecretReference(ctx, c.reference, 8<<10)
	if err != nil {
		return nil, err
	}
	if len(value) == 0 {
		wipe(value)
		return nil, errors.New("credential is empty")
	}
	return value, nil
}

func NewRuntimeFromEnvironment() (*Runtime, error) {
	return NewRuntime(os.Getenv(settingsEnvironment))
}

func NewRuntime(path string) (*Runtime, error) {
	return newRuntime(path, currentBuildIdentity(), processRunner{})
}

func NewOperatorRuntime(path string) (*Runtime, error) {
	return newRuntimeWithOwner(path, currentBuildIdentity(), processRunner{}, credentialOwnerLocal)
}

func newRuntime(path string, build buildIdentity, helper helperRunner) (*Runtime, error) {
	return newRuntimeWithOwner(path, build, helper, credentialOwnerDeploymentAdmin)
}

func newRuntimeWithOwner(path string, build buildIdentity, helper helperRunner, owner string) (*Runtime, error) {
	service, err := newService(build, settings{}, nil, helper)
	if err != nil {
		return nil, err
	}
	return &Runtime{path: path, credentialOwner: owner, service: service}, nil
}

func (r *Runtime) BuildInfo() BuildInfo {
	return r.service.BuildInfo()
}

func (r *Runtime) Prepare(ctx context.Context, questionID, principal string) (Preview, Result) {
	ctx, cancel := context.WithTimeout(ctx, requestDeadline)
	defer cancel()
	cfg, credential, digest, err := r.loadSettings(ctx)
	if err != nil {
		return Preview{}, r.failure("settings_invalid")
	}
	if err := r.service.reconfigure(cfg, credential, digest); err != nil {
		return Preview{}, r.failure("settings_invalid")
	}
	return r.service.prepare(questionID, r.service.build, principal)
}

func (r *Runtime) Confirm(
	ctx context.Context,
	token, principal string,
	confirmed bool,
	authorize func(context.Context, string) bool,
) Result {
	ctx, cancel := context.WithTimeout(ctx, requestDeadline)
	defer cancel()
	cfg, credential, digest, err := r.loadSettings(ctx)
	if err != nil {
		_ = r.service.reconfigure(settings{}, nil, "invalid-settings")
		return r.failure("settings_invalid")
	}
	if err := r.service.reconfigure(cfg, credential, digest); err != nil {
		_ = r.service.reconfigure(settings{}, nil, "invalid-settings")
		return r.failure("settings_invalid")
	}
	if !cfg.Enabled {
		return r.failure("feature_disabled")
	}
	currentAuthorization := func(checkCtx context.Context, checkPrincipal string) bool {
		return authorize != nil && authorize(checkCtx, checkPrincipal)
	}
	return r.service.confirmWithSettingsCheck(ctx, token, principal, confirmed, currentAuthorization,
		func(ctx context.Context, approvedDigest string) bool {
			cfg, _, digest, err := r.loadSettings(ctx)
			return err == nil && cfg.Enabled && digest == approvedDigest
		})
}

func (r *Runtime) loadSettings(ctx context.Context) (settings, credentialSource, string, error) {
	if r.path == "" {
		sum := sha256.Sum256(nil)
		return settings{}, nil, hex.EncodeToString(sum[:]), nil
	}
	data, err := config.ReadBoundedRegularFile(ctx, r.path, maxSettingsBytes, true)
	if err != nil {
		return settings{}, nil, "", err
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	var parsed privateSettings
	decoder := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields()
	if err := decoder.Decode(&parsed); err != nil {
		return settings{}, nil, digest, err
	}
	if !parsed.Enabled {
		return settings{}, nil, digest, nil
	}
	ref := credentialReferencePattern.FindStringSubmatch(parsed.CredentialRef)
	if len(ref) != 3 || strings.TrimSpace(ref[2]) == "" {
		return settings{}, nil, digest, errors.New("credential_ref must be one env or file reference")
	}
	cfg := settings{
		Enabled:         true,
		Endpoint:        parsed.Endpoint,
		Model:           parsed.Model,
		AllowedHost:     parsed.AllowedHost,
		CredentialOwner: r.credentialOwner,
	}
	if err := validateSettings(cfg); err != nil {
		return settings{}, nil, digest, err
	}
	return cfg, referencedCredential{reference: parsed.CredentialRef}, digest, nil
}

func (r *Runtime) failure(reason string) result {
	status := statusUnavailable
	if reason == "feature_disabled" {
		status = statusDisabled
	}
	return result{
		Status:         status,
		Reason:         reason,
		ProviderEgress: egressNotSent,
		Build:          r.BuildInfo(),
		ManifestDigest: r.service.corpus.digest,
		NativeHelp:     []nativeHelp{{Command: "jul help", Source: "docs/cli.md"}},
	}
}
