// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package auth

import (
	"context"
	"net/http"
	"strings"
	"time"

	"jul/internal/clientaddr"
	"jul/internal/upstream"
)

// forwardAuth delegates the authentication decision to an external service. The
// configured URL receives a subrequest carrying the original request's method,
// path, and a curated set of forwarded headers. A 2xx response authorizes the
// request and selected response headers are copied onto the upstream request;
// any other status is propagated back to the client.
type forwardAuth struct {
	url     string
	headers []string // response headers to copy on success
	dep     dependency
}

func newForwardAuth(url string, responseHeaders []string, client *http.Client, pool *upstream.Pool) *forwardAuth {
	if client == nil {
		client = forwardHTTPClient(nil, 0)
	}
	return &forwardAuth{url: url, headers: responseHeaders, dep: dependency{pool: pool, client: client}}
}

// forwardHTTPClient builds the default forward-auth HTTP client. It does not
// follow redirects (the auth service's redirect response is relayed to the
// client). When dial is non-nil its transport enforces the egress allow-list at
// connect time. A zero timeout keeps the historical 10s bound.
func forwardHTTPClient(dial DialFunc, timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = DefaultDependencyTimeout
	}
	c := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	if dial != nil {
		c.Transport = guardedTransport(dial)
	}
	return c
}

// forwardResult carries the outcome of a forward-auth subrequest.
type forwardResult struct {
	ok         bool
	reason     reason
	statusCode int
	body       []byte
	header     http.Header
	// copyHeaders are the AuthResponseHeaders to apply to the upstream request.
	copyHeaders http.Header
}

// decide performs the forward-auth subrequest for r.
func (f *forwardAuth) decide(ctx context.Context, r *http.Request) (forwardResult, error) {
	if id, ok := clientaddr.FromContext(r.Context()); ok && !id.Attributed() {
		return forwardResult{statusCode: http.StatusForbidden, reason: forwardClientUnknown}, nil
	}
	if len(r.Header.Values("Authorization")) > 1 {
		// The auth service and the eventual backend may choose different values.
		// Refuse the request before either dependency sees ambiguous credentials.
		return forwardResult{statusCode: http.StatusUnauthorized, reason: forwardAmbiguousCredential}, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.url, nil)
	if err != nil {
		return forwardResult{}, err
	}
	copyForwardHeaders(req.Header, r.Header)
	// These fields claim a TLS client certificate, but the request header is
	// never proof that the listener verified one. Do not pass a forged claim to
	// an authorization service.
	for _, name := range []string{"Client-Cert", "Client-Cert-Chain", "X-Forwarded-Client-Cert"} {
		req.Header.Del(name)
	}
	// The inbound forwarding fields are client-controlled unless the listener's
	// address policy has attributed them. Send only the resolved identity.
	req.Header.Del("Forwarded")
	req.Header.Del("X-Forwarded-For")
	req.Header.Del("X-Real-Ip")
	if addr := clientaddr.Client(r); addr.IsValid() {
		req.Header.Set("X-Forwarded-For", addr.String())
		req.Header.Set("X-Real-Ip", addr.String())
	}
	proto := "http"
	if r.TLS != nil {
		proto = "https"
	}
	req.Header.Set("X-Forwarded-Proto", proto)
	// Replace client-supplied context after copying headers. A duplicate value
	// could otherwise be interpreted differently by the auth service.
	req.Header.Set("X-Forwarded-Method", r.Method)
	req.Header.Set("X-Forwarded-Uri", r.URL.RequestURI())
	if host := r.Host; host != "" {
		req.Header.Set("X-Forwarded-Host", host)
	} else {
		req.Header.Del("X-Forwarded-Host")
	}

	var res forwardResult
	err = f.dep.doEvaluated(req, func(actx context.Context, _ string, resp *http.Response, retryOn upstream.OutcomeMask) (authAttemptEvaluation, error) {
		outClass := upstream.HTTPOutcomeClass(resp.StatusCode)
		retryable := outClass != upstream.OutcomeNone && retryOn.Contains(outClass)
		fallback := upstream.BackendApplicationResult()
		if retryable {
			fallback = upstream.ApplicationNeutral()
		}
		var hint upstream.RetryAfterHint
		if retryable {
			hint = upstream.ParseRetryAfter(resp.Header.Values("Retry-After"), f.dep.nowTime())
		}
		return authAttemptEvaluation{
			outcomeClass: outClass,
			fallback:     fallback,
			retryOutcome: retryable,
			retryAfter:   hint,
			onRetain: func() (upstream.OutcomeClass, upstream.AttemptClassification, error) {
				body, complete, bodyErr := readBoundedBody(resp, 64<<10)
				_ = resp.Body.Close()
				fb := fallback
				if bodyErr != nil {
					if resp.StatusCode >= 200 && resp.StatusCode < 300 {
						// Never authorize a request on a mid-stream read error.
						return outClass, fb, bodyErr
					}
					body = nil
					fb = upstream.ClassifyAttemptError(bodyErr, ctx, actx)
				} else if !complete && fb.Health() == upstream.HealthSuccess {
					// Preserves default-off authorization for complete >64 KiB 2xx
					// bodies without waiting on byte 65,537 while keeping capped
					// early-closed bodies neutral on half-open probes.
					fb = upstream.ApplicationNeutral()
				}

				cur := forwardResult{
					statusCode: resp.StatusCode,
					reason:     dependencyResponseError,
					body:       body,
					header:     resp.Header.Clone(),
				}
				if resp.StatusCode >= 200 && resp.StatusCode < 300 {
					cur.ok = true
					cur.copyHeaders = make(http.Header)
					hop := connectionScopedHeaders(resp.Header)
					for _, name := range f.headers {
						if hop[http.CanonicalHeaderKey(name)] {
							continue
						}
						if v := resp.Header.Values(name); len(v) > 0 {
							for _, vv := range v {
								cur.copyHeaders.Add(name, vv)
							}
						}
					}
				} else if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden ||
					forwardLoginRedirect(resp.StatusCode, resp.Header.Get("Location")) {
					cur.reason = forwardRefused
				} else if resp.StatusCode == http.StatusTooManyRequests {
					cur.reason = forwardThrottled
				}
				res = cur
				return outClass, fb, nil
			},
		}, nil
	})
	if err != nil {
		return forwardResult{}, err
	}
	return res, nil
}

// copyForwardHeaders copies identity-relevant request headers to the subrequest
// while dropping hop-by-hop headers that must not be forwarded.
func copyForwardHeaders(dst, src http.Header) {
	hop := connectionScopedHeaders(src)
	for name, vals := range src {
		if strings.HasPrefix(name, ":") || hop[http.CanonicalHeaderKey(name)] {
			continue
		}
		for _, v := range vals {
			dst.Add(name, v)
		}
	}
}

// Connection can nominate additional hop-by-hop fields. Dropping only the
// fixed names would let a client pass a connection-scoped field to auth.
func connectionScopedHeaders(header http.Header) map[string]bool {
	hop := make(map[string]bool, len(hopByHopHeaders))
	for name := range hopByHopHeaders {
		hop[name] = true
	}
	for _, line := range header.Values("Connection") {
		for _, token := range strings.Split(line, ",") {
			if name := http.CanonicalHeaderKey(strings.TrimSpace(token)); name != "" {
				hop[name] = true
			}
		}
	}
	return hop
}

// hopByHopHeaders are connection-scoped headers that must not be forwarded to
// the auth service (RFC 7230 §6.1).
var hopByHopHeaders = map[string]bool{
	"Connection":          true,
	"Proxy-Connection":    true,
	"Keep-Alive":          true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Te":                  true,
	"Trailer":             true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
	"Content-Length":      true,
}
