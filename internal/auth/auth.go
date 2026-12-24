// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package auth

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"

	"jul/internal/upstream"

	"jul/internal/config"
	"jul/internal/middleware"
)

// DialFunc matches net.Dialer.DialContext. When set on Options.DialContext it is
// installed on the transport of the default JWKS and forward-auth clients so an
// egress allow-list is enforced at connect time. It is an alias so a value from
// internal/egress passes through without this package importing it.
type DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error)

// Options configures an Authenticator. All fields are optional: a nil HTTPClient
// uses sensible per-method defaults, a nil Logger silences diagnostics, and a nil
// OnDecision disables metrics accounting.
type Options struct {
	// HTTPClient is used for JWKS fetches and forward-auth subrequests. When set
	// it takes precedence over DialContext (the caller owns the whole client).
	HTTPClient *http.Client
	// DialContext, when non-nil and HTTPClient is nil, guards the default JWKS and
	// forward-auth clients' outbound connections (the [egress] allow-list).
	DialContext DialFunc
	// Logger records non-fatal diagnostics (for example, a forward-auth service
	// that is unreachable).
	Logger *slog.Logger
	// OnDecision, when non-nil, is invoked for each access-control decision with
	// the method ("cidr"/"basic"/"jwt"/"forward") and result ("allow"/"deny").
	OnDecision func(method, result string)
	// ForwardPool and JWKSPool bound and balance the outbound auth dependency.
	// nil keeps the bare client, which is exactly the previous behaviour.
	ForwardPool *upstream.Pool
	JWKSPool    *upstream.Pool
	// Principal enables publication of a verified principal for quota
	// classification. It does not authorize any traffic class.
	Principal *PrincipalOptions
	// Observe retains bounded decision counts for a published stable route.
	Observe bool
}

// Authenticator enforces a location's access-control policy: a CIDR allow/deny
// gate followed by at most one credential method. It is built once from config
// and its Wrap method is installed as a per-location middleware that composes
// around the location's action.
type Authenticator struct {
	cidr    cidrGate
	basic   *basicAuth
	jwt     *jwtAuth
	forward *forwardAuth

	logger     *slog.Logger
	onDecision func(method, result string)
	principal  *PrincipalOptions
	evidence   *DecisionEvidence

	// ownedClient is non-nil only for the default JWT/forward-auth client this
	// Authenticator created. It is generation-owned and its idle H1/H2 pools are
	// retired when the handler generation drains (#94). A caller-supplied client
	// remains caller-owned and is never closed here.
	ownedClient *http.Client
}

// New builds an Authenticator from a validated AuthConfig. It returns an error
// only when a credential method cannot be initialized (for example, an htpasswd
// file that cannot be read); CIDR-only policies never fail. ctx bounds any
// I/O done during construction (currently file reads; future JWKS fetches).
func New(ctx context.Context, cfg config.AuthConfig, opts Options) (*Authenticator, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validatePrincipalOptions(cfg, opts.Principal); err != nil {
		return nil, err
	}
	a := &Authenticator{
		cidr:       newCIDRGate(cfg.Allow, cfg.Deny),
		logger:     opts.Logger,
		onDecision: opts.OnDecision,
	}
	if opts.Principal != nil {
		p := *opts.Principal
		a.principal = &p
	}
	switch {
	case cfg.Basic != nil:
		b, err := newBasicAuth(cfg.Basic.File, cfg.Basic.Realm)
		if err != nil {
			return nil, err
		}
		a.basic = b
	case cfg.JWT != nil:
		client := opts.HTTPClient
		if client == nil {
			client = jwksHTTPClient(opts.DialContext, cfg.JWT.Timeout.Std())
			a.ownedClient = client
		}
		a.jwt = newJWTAuth(cfg.JWT.JWKSURL, cfg.JWT.Issuer, cfg.JWT.Audience, cfg.JWT.Algorithms, client, opts.JWKSPool)
	case cfg.ForwardAuth != nil:
		client := opts.HTTPClient
		if client == nil {
			client = forwardHTTPClient(opts.DialContext, cfg.ForwardAuth.Timeout.Std())
			a.ownedClient = client
		}
		a.forward = newForwardAuth(cfg.ForwardAuth.URL, cfg.ForwardAuth.AuthResponseHeaders, client, opts.ForwardPool)
	}
	if opts.Observe {
		a.evidence = newDecisionEvidence(a)
	}
	return a, nil
}

func (a *Authenticator) Evidence() *DecisionEvidence { return a.evidence }

// Close retires idle connections owned by this authenticator's generation.
// Active exchanges are not cancelled: GenerationResources calls Close only
// after the old handler generation has drained. Caller-supplied HTTP clients
// remain caller-owned and are deliberately untouched.
func (a *Authenticator) Close() error {
	if a != nil && a.ownedClient != nil {
		a.ownedClient.CloseIdleConnections()
	}
	return nil
}

// BasicFileBytes returns a copy of the exact htpasswd bytes loaded when this
// Authenticator was constructed, or nil when Basic auth is not used (#642, #563).
func (a *Authenticator) BasicFileBytes() []byte {
	if a == nil || a.basic == nil || len(a.basic.raw) == 0 {
		return nil
	}
	out := make([]byte, len(a.basic.raw))
	copy(out, a.basic.raw)
	return out
}

// Wrap returns middleware that enforces the policy ahead of next. The CIDR gate
// runs first (deny wins), then the configured credential method. On success the
// request proceeds to next, with JWT claims attached to the request context and
// forward-auth response headers merged into the request headers.
func (a *Authenticator) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := PrincipalFromContext(r.Context()); ok {
			r = r.WithContext(context.WithValue(r.Context(), principalKey{}, Principal{}))
		}
		var cidr reason
		if !a.cidr.empty() {
			if !cidrAllows(a.cidr, r) {
				a.evidence.record(cidrDenied, noDecision, noDecision)
				a.decide("cidr", "deny")
				http.Error(w, "403 Forbidden", http.StatusForbidden)
				return
			}
			cidr = cidrAllowed
		}

		switch {
		case a.basic != nil:
			account, ok := a.basic.check(r)
			if !ok {
				a.evidence.record(cidr, credentialFailure(r), noDecision)
				a.decide("basic", "deny")
				a.basic.challenge(w)
				return
			}
			a.evidence.record(cidr, credentialAllowed, noDecision)
			a.decide("basic", "allow")
			r = a.withPrincipal(r, "basic", "", account)

		case a.jwt != nil:
			claims, decision, refresh, err := a.jwt.validateObserved(r)
			a.evidence.record(cidr, decision, refresh)
			if err != nil {
				a.decide("jwt", "deny")
				a.logFailure("jwt validation failed", decision)
				w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
				http.Error(w, "401 Unauthorized", http.StatusUnauthorized)
				return
			}
			a.decide("jwt", "allow")
			r = r.WithContext(middleware.WithClaims(r.Context(), claims))
			subject, _ := claims["sub"].(string)
			r = a.withPrincipal(r, "jwt", a.jwt.issuer, subject)

		case a.forward != nil:
			res, err := a.forward.decide(r.Context(), r)
			if err != nil {
				decision := dependencyFailure(err)
				a.evidence.record(cidr, decision, noDecision)
				a.decide("forward", "deny")
				a.logFailure("forward-auth request failed", decision)
				http.Error(w, "503 Service Unavailable", http.StatusServiceUnavailable)
				return
			}
			if !res.ok {
				a.evidence.record(cidr, res.reason, noDecision)
				a.decide("forward", "deny")
				writeForwardDenied(w, res)
				return
			}
			a.evidence.record(cidr, credentialAllowed, noDecision)
			a.decide("forward", "allow")
			if a.principal != nil {
				values := res.header.Values(a.principal.ForwardResponseHeader)
				if len(values) == 1 && !connectionScopedHeaders(res.header)[http.CanonicalHeaderKey(a.principal.ForwardResponseHeader)] {
					r = a.withPrincipal(r, "forward", "", values[0])
				}
			}
			// Strip any client-supplied copies of the auth headers first, then
			// apply the values the auth service vouched for, so a client cannot
			// spoof an identity header the service did not return.
			for _, name := range a.forward.headers {
				r.Header.Del(name)
			}
			for name, vals := range res.copyHeaders {
				r.Header[http.CanonicalHeaderKey(name)] = vals
			}

		default:
			// CIDR-only policy (or no rules at all): the gate above already
			// authorized the request.
			if cidr == cidrAllowed {
				a.evidence.record(cidr, noDecision, noDecision)
				a.decide("cidr", "allow")
			}
		}

		next.ServeHTTP(w, r)
	})
}

func (a *Authenticator) decide(method, result string) {
	if a.onDecision != nil {
		a.onDecision(method, result)
	}
}

func (a *Authenticator) logFailure(msg string, decision reason) {
	if a.logger != nil {
		a.logger.Warn(msg, "reason", reasonCodes[decision])
	}
}

// writeForwardDenied relays the auth service's denial response to the client so
// that flows such as redirect-to-login work transparently. Hop-by-hop headers
// are stripped and a non-error status is normalized to 403.
func writeForwardDenied(w http.ResponseWriter, res forwardResult) {
	hop := connectionScopedHeaders(res.header)
	for name, vals := range res.header {
		if hop[http.CanonicalHeaderKey(name)] {
			continue
		}
		w.Header()[http.CanonicalHeaderKey(name)] = vals
	}
	status := res.statusCode
	if status < 400 && !forwardLoginRedirect(status, res.header.Get("Location")) {
		status = http.StatusForbidden
	}
	w.WriteHeader(status)
	_, _ = w.Write(res.body)
}

// Preserve an auth service's explicit browser redirect without treating a
// non-error response with no destination as an authorization decision.
func forwardLoginRedirect(status int, location string) bool {
	if location == "" {
		return false
	}
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

// readBoundedBody reads at most max bytes from resp.Body without waiting on
// byte max+1, and reports whether the full HTTP body completed within max.
func readBoundedBody(resp *http.Response, max int64) ([]byte, bool, error) {
	b, err := io.ReadAll(io.LimitReader(resp.Body, max))
	if err != nil {
		return nil, false, err
	}
	owed := upstream.OwedBodyLength(resp)
	if owed >= 0 {
		want := min(owed, max)
		if int64(len(b)) < want {
			return nil, false, io.ErrUnexpectedEOF
		}
		return b, owed <= max, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotModified {
		return b, true, nil
	}
	return b, int64(len(b)) < max, nil
}

// guardedTransport clones the default transport and installs dial. With an
// enabled egress guard the proxy must be disabled: otherwise DialContext sees
// the environment proxy address instead of the configured dependency target.
// Disabled egress supplies no dial and keeps the default proxy behaviour.
func guardedTransport(dial DialFunc) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.DialContext = dial
	return t
}
