// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package auth

import (
	"context"
	"net/http"
	"strings"

	"jul/internal/config"
)

const maxPrincipalBytes = 1024

// PrincipalOptions selects the explicit authority that may supply quota
// principals. ForwardResponseHeader is read from the auth service response,
// independently of the headers copied to the upstream request.
type PrincipalOptions struct {
	Domain                string
	ForwardResponseHeader string
}

// PrincipalOptionsFromConfig applies the same configured identity source in
// preflight and handler construction.
func PrincipalOptionsFromConfig(cfg *config.AuthQuotaPrincipalConfig) *PrincipalOptions {
	if cfg == nil {
		return nil
	}
	return &PrincipalOptions{Domain: cfg.Domain, ForwardResponseHeader: cfg.ResponseHeader}
}

// Principal is an authenticated identity, not an authorization decision.
// Issuer is populated for JWT so equal subjects from different issuers remain
// distinct even if a domain is accidentally reused.
type Principal struct {
	Method  string
	Domain  string
	Issuer  string
	Subject string
}

type principalKey struct{}

// PrincipalFromContext returns only identities published after successful
// authentication by a configured authenticator.
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok && p.Method != ""
}

func validatePrincipalOptions(cfg config.AuthConfig, opts *PrincipalOptions) error {
	if opts == nil {
		return nil
	}
	cfg.QuotaPrincipal = &config.AuthQuotaPrincipalConfig{
		Domain: opts.Domain, ResponseHeader: opts.ForwardResponseHeader,
	}
	return config.ValidateQuotaPrincipalAuthority(cfg)
}

func validPrincipalValue(value string) bool {
	return len(value) > 0 && len(value) <= maxPrincipalBytes
}

func (a *Authenticator) withPrincipal(r *http.Request, method, issuer, subject string) *http.Request {
	if a.principal == nil || !validPrincipalValue(subject) {
		return r
	}
	if method == "forward" && strings.Contains(subject, ",") {
		return r
	}
	p := Principal{Method: method, Domain: a.principal.Domain, Issuer: issuer, Subject: subject}
	return r.WithContext(context.WithValue(r.Context(), principalKey{}, p))
}
