// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package auth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"jul/internal/upstream"

	"github.com/golang-jwt/jwt/v5"
)

// jwtClaimLeeway absorbs small clock differences between this server and the
// token issuer when validating time-based claims (exp/nbf/iat).
const jwtClaimLeeway = 60 * time.Second

const maxJWKSBytes = 1 << 20

var errJWKSResponse = errors.New("invalid JWKS response")

// jwtAuth validates RFC 7519 bearer tokens against keys published at a JWKS
// endpoint, enforcing an algorithm allow-list plus issuer/audience/expiry.
type jwtAuth struct {
	issuer     string
	audience   string
	algorithms []string
	parser     *jwt.Parser
	jwks       *jwksCache
}

// newJWTAuth builds a JWT validator. The algorithm list is the allow-list used
// for signature verification; the symmetric "none" method is never accepted.
func newJWTAuth(jwksURL, issuer, audience string, algorithms []string, client *http.Client, pool *upstream.Pool) *jwtAuth {
	opts := []jwt.ParserOption{
		jwt.WithValidMethods(algorithms),
		jwt.WithLeeway(jwtClaimLeeway),
		jwt.WithExpirationRequired(),
	}
	if issuer != "" {
		opts = append(opts, jwt.WithIssuer(issuer))
	}
	if audience != "" {
		opts = append(opts, jwt.WithAudience(audience))
	}
	return &jwtAuth{
		issuer:     issuer,
		audience:   audience,
		algorithms: algorithms,
		parser:     jwt.NewParser(opts...),
		jwks:       newJWKSCache(jwksURL, client, pool),
	}
}

// validate parses and verifies the request's bearer token, returning its claims
// on success.
func (j *jwtAuth) validate(r *http.Request) (map[string]any, error) {
	claims, _, _, err := j.validateObserved(r)
	return claims, err
}

func (j *jwtAuth) validateObserved(r *http.Request) (map[string]any, reason, reason, error) {
	raw, ok := bearerToken(r)
	if !ok {
		return nil, credentialFailure(r), noDecision, errors.New("missing bearer token")
	}
	claims := jwt.MapClaims{}
	var observed keyObservation
	_, err := j.parser.ParseWithClaims(raw, claims, func(t *jwt.Token) (any, error) {
		return j.keyFuncObserved(r.Context(), t, &observed)
	})
	if err != nil {
		decision := credentialInvalid
		if observed.unavailable {
			decision = jwksKeyUnavailable
		}
		return nil, decision, observed.refresh, err
	}
	decision := credentialAllowed
	if observed.cached {
		decision = cachedKeyAllowed
	}
	return map[string]any(claims), decision, observed.refresh, nil
}

// keyFunc selects the verification key for a token by its "kid" header,
// confirming the token's algorithm family matches the key type.
func (j *jwtAuth) keyFuncContext(ctx context.Context, t *jwt.Token) (any, error) {
	return j.keyFuncObserved(ctx, t, nil)
}

func (j *jwtAuth) keyFuncObserved(ctx context.Context, t *jwt.Token, observed *keyObservation) (any, error) {
	kid, _ := t.Header["kid"].(string)
	key, err := j.jwks.keyByIDObserved(ctx, kid, observed)
	if err != nil {
		return nil, err
	}
	switch t.Method.(type) {
	case *jwt.SigningMethodRSA, *jwt.SigningMethodRSAPSS:
		if _, ok := key.(*rsa.PublicKey); !ok {
			return nil, fmt.Errorf("jwt: key %q is not RSA", kid)
		}
	case *jwt.SigningMethodECDSA:
		if _, ok := key.(*ecdsa.PublicKey); !ok {
			return nil, fmt.Errorf("jwt: key %q is not ECDSA", kid)
		}
	default:
		return nil, fmt.Errorf("jwt: unsupported signing method %v", t.Header["alg"])
	}
	return key, nil
}

// bearerToken extracts the token from an "Authorization: Bearer <token>" header.
func bearerToken(r *http.Request) (string, bool) {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return "", false
	}
	h := values[0]
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return "", false
	}
	return strings.TrimSpace(h[len(prefix):]), true
}

// jwksCache fetches and caches the JWKS document, refreshing it periodically and
// serving stale keys within a grace window when the endpoint is unreachable.
type jwksCache struct {
	url string
	dep dependency

	refreshAfter time.Duration
	staleGrace   time.Duration
	minRefresh   time.Duration

	mu        sync.RWMutex
	keys      map[string]crypto.PublicKey
	fetchedAt time.Time

	// refreshMu serializes network fetches and guards lastAttempt so a flood of
	// tokens bearing unknown key ids cannot amplify into unbounded outbound JWKS
	// requests.
	refreshMu   sync.Mutex
	lastAttempt time.Time
	lastRefresh reason
}

func newJWKSCache(url string, client *http.Client, pool *upstream.Pool) *jwksCache {
	if client == nil {
		client = jwksHTTPClient(nil, 0)
	}
	return &jwksCache{
		url:          url,
		dep:          dependency{pool: pool, client: client},
		refreshAfter: 15 * time.Minute,
		staleGrace:   1 * time.Hour,
		minRefresh:   30 * time.Second,
	}
}

// jwksHTTPClient builds the default JWKS HTTP client. When dial is non-nil its
// transport enforces the egress allow-list at connect time; redirects never
// downgrade an HTTPS JWKS fetch to cleartext HTTP.
func jwksHTTPClient(dial DialFunc, timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = DefaultDependencyTimeout
	}
	c := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return authPolicyError{msg: "stopped after 10 redirects"}
			}
			if len(via) > 0 {
				if strings.EqualFold(via[0].URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
					return authPolicyError{msg: "jwks: refusing redirect from https to non-https"}
				}
				setCrossHostRedirect(req.Context(), !strings.EqualFold(via[0].URL.Host, req.URL.Host))
			}
			return nil
		},
	}
	if dial != nil {
		c.Transport = guardedTransport(dial)
	}
	return c
}

// keyByID returns the public key for the given key id, refreshing the cache when
// the requested key is unknown or the cache is stale. Network refreshes are
// throttled to at most one per minRefresh so unknown-kid floods cannot amplify
// into a storm of JWKS fetches; within the throttle window a stale key is served
// while it remains inside the grace window.
func (c *jwksCache) keyByID(kid string) (crypto.PublicKey, error) {
	return c.keyByIDObserved(context.Background(), kid, nil)
}

type keyObservation struct {
	cached      bool
	unavailable bool
	refresh     reason
}

func (c *jwksCache) keyByIDObserved(ctx context.Context, kid string, observed *keyObservation) (crypto.PublicKey, error) {
	c.mu.RLock()
	key, known := c.keys[kid]
	fresh := time.Since(c.fetchedAt) < c.refreshAfter
	c.mu.RUnlock()
	if known && fresh {
		if observed != nil {
			observed.cached = true
		}
		return key, nil
	}

	// A miss or an aged cache warrants a refresh, subject to throttling.
	refresh, attempted := c.tryRefreshContext(ctx)
	if observed != nil && attempted {
		observed.refresh = refresh
	}
	if attempted && refresh == jwksAccepted {
		c.mu.RLock()
		key, known = c.keys[kid]
		c.mu.RUnlock()
		if known {
			return key, nil
		}
		return nil, fmt.Errorf("jwt: no key for kid %q", kid)
	}

	// Refresh was throttled or failed: serve a stale key within the grace window.
	c.mu.RLock()
	key, known = c.keys[kid]
	withinGrace := time.Since(c.fetchedAt) < c.staleGrace
	c.mu.RUnlock()
	if known && withinGrace {
		if observed != nil {
			observed.cached = true
		}
		return key, nil
	}
	if observed != nil && refresh != noDecision && refresh != jwksAccepted {
		observed.unavailable = true
	}
	return nil, fmt.Errorf("jwt: no key for kid %q", kid)
}

// tryRefreshContext returns the last result and whether this call performed it.
func (c *jwksCache) tryRefreshContext(ctx context.Context) (reason, bool) {
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	if !c.lastAttempt.IsZero() && time.Since(c.lastAttempt) < c.minRefresh {
		return c.lastRefresh, false
	}
	c.lastAttempt = time.Now()
	c.lastRefresh = jwksAccepted
	if err := c.refreshContext(ctx); err != nil {
		c.lastRefresh = dependencyFailure(err)
	}
	return c.lastRefresh, true
}

func (c *jwksCache) refresh() error { return c.refreshContext(context.Background()) }
func (c *jwksCache) refreshContext(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return err
	}
	var parsedKeys map[string]crypto.PublicKey
	err = c.dep.doEvaluated(req, func(_ context.Context, attemptHost string, resp *http.Response, retryOn upstream.OutcomeMask) (authAttemptEvaluation, error) {
		crossHostRedirect := resp.Request != nil && resp.Request.URL != nil && !strings.EqualFold(resp.Request.URL.Host, attemptHost)
		if resp.StatusCode != http.StatusOK {
			outClass := upstream.HTTPOutcomeClass(resp.StatusCode)
			retryable := outClass != upstream.OutcomeNone && retryOn.Contains(outClass)
			recordedClass := outClass
			if crossHostRedirect {
				recordedClass = upstream.OutcomeNone
			}
			var hint upstream.RetryAfterHint
			if retryable {
				hint = upstream.ParseRetryAfter(resp.Header.Values("Retry-After"), c.dep.nowTime())
			}
			return authAttemptEvaluation{
				outcomeClass: recordedClass,
				fallback:     upstream.ApplicationNeutral(),
				retryOutcome: retryable,
				retryAfter:   hint,
				onRetain: func() (upstream.OutcomeClass, upstream.AttemptClassification, error) {
					_ = resp.Body.Close()
					return recordedClass, upstream.ApplicationNeutral(), nil
				},
			}, fmt.Errorf("%w: status %d", errJWKSResponse, resp.StatusCode)
		}

		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxJWKSBytes+1))
		_ = resp.Body.Close()
		if readErr != nil {
			if crossHostRedirect {
				return authAttemptEvaluation{
					fallback: upstream.ApplicationNeutral(),
				}, readErr
			}
			return authAttemptEvaluation{transportErr: readErr}, readErr
		}
		if len(body) > maxJWKSBytes {
			return authAttemptEvaluation{
				fallback: upstream.ApplicationNeutral(),
			}, fmt.Errorf("%w: exceeds %d bytes", errJWKSResponse, maxJWKSBytes)
		}
		keys, parseErr := parseJWKS(body)
		if parseErr != nil {
			return authAttemptEvaluation{
				fallback: upstream.ApplicationNeutral(),
			}, fmt.Errorf("%w: %w", errJWKSResponse, parseErr)
		}
		parsedKeys = keys
		return authAttemptEvaluation{
			fallback: upstream.SuccessfulAttempt(),
		}, nil
	})
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.keys = parsedKeys
	c.fetchedAt = time.Now()
	c.mu.Unlock()
	return nil
}

// jwkSet / jwk model the subset of RFC 7517 fields needed to reconstruct RSA and
// EC public keys.
type jwkSet struct {
	Keys []jwk `json:"keys"`
}

type jwk struct {
	Kty    string   `json:"kty"`
	Use    string   `json:"use"`
	Alg    string   `json:"alg"`
	KeyOps []string `json:"key_ops"`
	Kid    string   `json:"kid"`
	Crv    string   `json:"crv"`
	N      string   `json:"n"`
	E      string   `json:"e"`
	X      string   `json:"x"`
	Y      string   `json:"y"`
}

func parseJWKS(body []byte) (map[string]crypto.PublicKey, error) {
	var set jwkSet
	if err := json.Unmarshal(body, &set); err != nil {
		return nil, fmt.Errorf("decode JWKS: %w", err)
	}
	if len(set.Keys) > 128 {
		return nil, errors.New("JWKS exceeds 128 keys")
	}
	keys := make(map[string]crypto.PublicKey, len(set.Keys))
	for _, k := range set.Keys {
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		if len(k.KeyOps) > 0 && !slices.Contains(k.KeyOps, "verify") {
			continue
		}
		if _, duplicate := keys[k.Kid]; duplicate {
			return nil, errors.New("duplicate JWKS key identifier")
		}
		pub, err := k.publicKey()
		if err != nil {
			// Skip keys we cannot model rather than rejecting the whole set.
			continue
		}
		keys[k.Kid] = pub
	}
	if len(keys) == 0 {
		return nil, errors.New("JWKS contains no usable RSA or EC keys")
	}
	return keys, nil
}

// publicKey reconstructs the crypto public key described by a JWK.
func (k jwk) publicKey() (crypto.PublicKey, error) {
	switch k.Kty {
	case "RSA":
		return k.rsaKey()
	case "EC":
		return k.ecKey()
	default:
		return nil, fmt.Errorf("unsupported kty %q", k.Kty)
	}
}

func (k jwk) rsaKey() (*rsa.PublicKey, error) {
	nBytes, err := base64.RawURLEncoding.DecodeString(k.N)
	if err != nil {
		return nil, fmt.Errorf("RSA n: %w", err)
	}
	eBytes, err := base64.RawURLEncoding.DecodeString(k.E)
	if err != nil {
		return nil, fmt.Errorf("RSA e: %w", err)
	}
	if len(eBytes) == 0 || len(eBytes) > 4 || len(nBytes) < 128 || len(nBytes) > 1024 {
		return nil, errors.New("invalid RSA key size or exponent")
	}
	e := 0
	for _, b := range eBytes {
		e = e<<8 | int(b)
	}
	if e == 0 {
		// Some encoders pad the exponent; fall back to a fixed-width decode.
		var buf [8]byte
		copy(buf[len(buf)-len(eBytes):], eBytes)
		e = int(binary.BigEndian.Uint64(buf[:]))
	}
	if e <= 0 {
		return nil, errors.New("RSA exponent out of range")
	}
	return &rsa.PublicKey{N: new(big.Int).SetBytes(nBytes), E: e}, nil
}

func (k jwk) ecKey() (*ecdsa.PublicKey, error) {
	var curve elliptic.Curve
	switch k.Crv {
	case "P-256":
		curve = elliptic.P256()
	case "P-384":
		curve = elliptic.P384()
	case "P-521":
		curve = elliptic.P521()
	default:
		return nil, fmt.Errorf("unsupported EC curve %q", k.Crv)
	}
	xBytes, err := base64.RawURLEncoding.DecodeString(k.X)
	if err != nil {
		return nil, fmt.Errorf("EC x: %w", err)
	}
	yBytes, err := base64.RawURLEncoding.DecodeString(k.Y)
	if err != nil {
		return nil, fmt.Errorf("EC y: %w", err)
	}
	x := new(big.Int).SetBytes(xBytes)
	y := new(big.Int).SetBytes(yBytes)
	if !curve.IsOnCurve(x, y) {
		return nil, errors.New("EC point is not on curve")
	}
	return &ecdsa.PublicKey{Curve: curve, X: x, Y: y}, nil
}
