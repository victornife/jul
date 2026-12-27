// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package agenttraffic

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"strconv"
	"strings"
	"time"

	"jul/internal/clientaddr"
	"jul/internal/config"
	"jul/internal/middleware"
)

const (
	ClassVerified  = "verified_agent"
	ClassSuspected = "suspected_agent"
	ClassBot       = "bot"
	ClassUnknown   = "unknown"
)

type Policy struct {
	cfg      config.AgentTrafficPolicy
	signers  map[string]*signer
	networks *networkSnapshot
	feeds    []*networkSource
	secret   [32]byte
	slots    chan struct{}
}

type stateKey struct{}

type state struct {
	class            string
	verdict          result
	allowPropagation bool
	forward          bool
	network          string
}

// Class returns the gateway-derived class if the operator enabled enforcement
// on this policy. Observe-only decisions are available through metrics.
func Class(ctx context.Context) string {
	st, _ := ctx.Value(stateKey{}).(state)
	if !st.allowPropagation {
		return ""
	}
	return st.class
}

// ProxyClass controls the reserved outbound header independently of Wasm.
func ProxyClass(ctx context.Context) string {
	st, _ := ctx.Value(stateKey{}).(state)
	if !st.forward {
		return ""
	}
	return Class(ctx)
}

func (p *Policy) verify(r *http.Request, now time.Time) result {
	if !hasSignatureAgent(r.Header) {
		return unsigned
	}
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	default:
		return unavailable
	}
	return verifyRequest(r, now, func(directory, keyID string, now time.Time) (ed25519.PublicKey, result) {
		signer := p.signers[directory]
		if signer == nil {
			return nil, unconfigured
		}
		snapshot := signer.current.Load()
		if snapshot == nil || !snapshot.expires.IsZero() && !now.Before(snapshot.expires) {
			return nil, unavailable
		}
		key := snapshot.keys[keyID]
		if key == nil {
			return nil, invalid
		}
		return key, verified
	})
}

// Observe evaluates the request before plugins or proxy rewrites can mutate
// signed headers. Handle is the later action point, inside existing controls.
func (d *Dispatcher) Observe(next http.Handler) http.Handler {
	p := d.policy
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect || r.Header.Get("Upgrade") != "" ||
			r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			r.Header.Del(config.AgentClassHeader)
			next.ServeHTTP(w, r)
			return
		}
		now := time.Now()
		if (p.cfg.Probe || p.cfg.Decoy) && r.TLS != nil {
			if _, valid := p.open(r, "signal", r.URL.Query().Get(signalParameter), now); valid {
				r.Header.Del(config.AgentClassHeader)
				next.ServeHTTP(w, r)
				return
			}
		}
		verdict := p.verify(r, now)
		matched, network := p.networkContext(r, now)
		class := ClassVerified
		if verdict != verified {
			class = p.heuristic(r, now, matched)
		}
		r.Header.Del(config.AgentClassHeader)
		st := state{class: class, verdict: verdict, allowPropagation: p.cfg.Mode == "enforce", forward: p.cfg.ForwardClass, network: network}
		d.record(st, "evaluated")
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), stateKey{}, st)))
	})
}

func (p *Policy) networkContext(r *http.Request, now time.Time) (bool, string) {
	ip := clientaddr.Client(r)
	if identity, ok := clientaddr.FromContext(r.Context()); ok && !identity.Attributed() {
		return false, "unattributed"
	}
	if !ip.IsValid() {
		return false, "unattributed"
	}
	best, _ := p.networks.match(ip)
	for _, feed := range p.feeds {
		snapshot := feed.current.Load()
		if snapshot == nil || !now.Before(snapshot.expires) {
			continue
		}
		if bits, _ := snapshot.match(ip); bits > best {
			best = bits
		}
	}
	if best >= 0 {
		return true, "matched"
	}
	return false, "unmatched"
}

func (p *Policy) heuristic(r *http.Request, now time.Time, network bool) string {
	var flags byte
	if p.cfg.Probe || p.cfg.Decoy {
		flags = p.browserFlags(r, now)
	}
	automated := flags&probeAutomated != 0
	decoy := flags&decoyVisited != 0
	switch {
	case network && automated && decoy && flags&probeInteraction == 0:
		return ClassBot
	case network && (automated || decoy), automated && decoy:
		return ClassSuspected
	default:
		return ClassUnknown
	}
}

type action struct {
	limiter      middleware.Limiter
	hasAlternate bool
}

// Dispatcher is built once per attached route. The alternate proxies are
// attached at the reverse-proxy builder, provisioned and retired like the main
// upstream transport.
func (p *Policy) Dispatcher(name string, store *middleware.RateLimiterStore, observe Counter, allowHTML bool) *Dispatcher {
	dispatch := &Dispatcher{policy: p, actions: make(map[string]action), observe: observe, allowHTML: allowHTML}
	for _, cfg := range p.cfg.Actions {
		var limiter middleware.Limiter
		if cfg.Rate > 0 && store != nil {
			limiter = store.Scoped("agent_traffic:"+name+":"+p.cfg.Mode+":"+cfg.Class, cfg.Rate, cfg.Burst)
		}
		dispatch.actions[cfg.Class] = action{limiter, cfg.Alternate != ""}
	}
	return dispatch
}

type Dispatcher struct {
	allowHTML bool
	policy    *Policy
	actions   map[string]action
	observe   Counter
}

func (d *Dispatcher) Handle(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st, ok := r.Context().Value(stateKey{}).(state)
		p := d.policy
		if d.allowHTML && p.handleBrowserSignal(w, r) {
			return
		}
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		configured := d.actions[st.class]
		if configured.limiter != nil {
			ip := clientaddr.Client(r).String()
			if ok, retry := configured.limiter.Allow(ip); !ok {
				if p.cfg.Mode == "enforce" {
					d.record(st, "rate_limited")
					seconds := max(int((retry+time.Second-1)/time.Second), 1)
					w.Header().Set("Retry-After", strconv.Itoa(seconds))
					http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
					return
				}
				d.record(st, "would_rate_limit")
				d.serveHTML(next, w, r)
				return
			}
		}

		decision := "admitted"
		if configured.hasAlternate && alternateEligible(r) {
			decision = "would_route"
			if p.cfg.Mode == "enforce" {
				decision = "routed"
			}
		}
		d.record(st, decision)
		if decision == "routed" {
			next.ServeHTTP(w, r)
			return
		}
		d.serveHTML(next, w, r)
	})
}

func (d *Dispatcher) serveHTML(next http.Handler, w http.ResponseWriter, r *http.Request) {
	if !d.allowHTML {
		next.ServeHTTP(w, r)
		return
	}
	d.policy.serveHTML(next, w, r)
}

func (d *Dispatcher) record(st state, action string) {
	if d.observe != nil {
		d.observe(st.class, string(st.verdict), action, st.network)
	}
}

// Alternate selects exactly one proxy action. The alternate is called with
// a minimal request and sends a sandboxed response to the original client.
func Alternate(primary http.Handler, alternates map[string]http.Handler) http.Handler {
	if len(alternates) == 0 {
		return primary
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		alternate := alternates[Class(r.Context())]
		if alternate == nil || !alternateEligible(r) {
			primary.ServeHTTP(w, r)
			return
		}
		ctx := clientaddr.NewContext(r.Context(), clientaddr.Identity{})
		clean := r.Clone(context.WithValue(ctx, stateKey{}, state{}))
		clean.RemoteAddr = ""
		clean.TLS = nil
		clean.Header = make(http.Header)
		clean.URL.RawQuery = ""
		clean.URL.ForceQuery = false
		clean.RequestURI = clean.URL.EscapedPath()
		alternate.ServeHTTP(&alternateWriter{ResponseWriter: w}, clean)
	})
}

func alternateEligible(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.ContentLength == 0 &&
		len(r.TransferEncoding) == 0 && r.Header.Get("Upgrade") == "" &&
		!strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade")
}

type alternateWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *alternateWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *alternateWriter) WriteHeader(code int) {
	if code < 200 || w.wroteHeader {
		return
	}
	w.wroteHeader = true
	h := w.Header()
	for _, name := range []string{"Set-Cookie", "Location", "Refresh", "Link", "Content-Location", "Clear-Site-Data", "WWW-Authenticate", "Reporting-Endpoints", "Report-To", "NEL"} {
		h.Del(name)
	}
	h.Set("Cache-Control", "private, no-store")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'; base-uri 'none'; form-action 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	w.ResponseWriter.WriteHeader(code)
}

func (w *alternateWriter) Write(data []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.ResponseWriter.Write(data)
}
