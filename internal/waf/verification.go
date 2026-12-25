// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package waf

import (
	"encoding/binary"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/respwriter"
	"jul/internal/versionid"
)

const (
	HeaderWAFObservation     = "X-Jul-Waf-Observation"
	VerificationOriginDomain = "waf-verification-origin-v1"
	VerificationUnprotected  = "unprotected"
	MaxVerificationExchanges = 64
	VerificationExchangeTTL  = 2 * time.Minute
	MaxVerificationRouteID   = 128
	MaxVerificationListen    = 261
	maxVerificationBody      = 64 << 10
)

// InstalledVerification is immutable and retained for only the current and
// immediately previous native activations, with one fixed-size proof per
// configured protected route. Route keys and asset paths are not returned by
// the verification endpoint.
type InstalledVerification struct {
	Generation uint64
	Routes     map[string]VerificationRoute
}

type VerificationRoute struct {
	Listen, Scope, Binding string
	Policy                 VerificationPolicy
}

type VerificationPolicy struct{ Mode, Policy, External, AssetState, AssetSet string }

// VerificationRouteBinding identifies a route's effective selector, not a
// policy or its stable ID in isolation. Selector values stay private.
func VerificationRouteBinding(versions *versionid.Context, srv config.ServerConfig, loc config.LocationConfig) string {
	binding, err := json.Marshal(struct {
		Listen string
		Names  []string
		Match  config.MatchConfig
	}{srv.Listen, srv.ServerNames, loc.Match})
	if err != nil || versions == nil {
		return ""
	}
	return versions.Digest("waf-verification-route-v1", binding)
}

// VerificationExchange is a native WAF decision for an explicitly referenced
// exchange. It contains no request or response content or client identifier.
type VerificationExchange struct {
	ID, RouteID, Listen, Scope, Mode, PolicyDigest, ExternalDigest, Outcome string
	ResponderBinding, PoolBinding                                           string
	RequestHeadBinding                                                      string
	ControlBinding, RuleBinding, Enforcement, Decision                      string
	Time                                                                    time.Time
	Generation                                                              uint64
	Status, OriginStatus                                                    int
	EnteredHandler, UpstreamResponse, PartialOrHijacked, Incomplete         bool
}

func verificationControl(r *http.Request, versions *versionid.Context) string {
	if r.ContentLength != 0 || r.Body != nil && r.Body != http.NoBody {
		return ""
	}
	return verificationControlHead(r, versions)
}

func verificationBodyRequestHead(controlHead string, length int64, versions *versionid.Context) string {
	return versions.Digest("waf-reviewed-body-head-v1", binary.BigEndian.AppendUint64([]byte(controlHead), uint64(length)))
}

// Bind the supported synthetic request projection before inner handlers can
// change it. A body-bearing control additionally requires a complete body read.
func verificationControlHead(r *http.Request, versions *versionid.Context) string {
	if r.URL == nil || r.ContentLength < 0 || r.ContentLength > maxVerificationBody ||
		len(r.TransferEncoding) != 0 || len(r.Trailer) != 0 || len(r.Header) > 32 || versions == nil {
		return ""
	}
	var headers [][2]string
	generated := middleware.GeneratedRequestIDFrom(r.Context())
	for k, vs := range r.Header {
		if len(k) > 4096 || len(vs) != 1 {
			return ""
		}
		name := strings.ToLower(k)
		switch name {
		case "x-jul-waf-observation", "x-jul-waf-event":
			continue
		case "x-request-id":
			if generated != "" && vs[0] == generated {
				continue
			}
		}
		headers = append(headers, [2]string{name, vs[0]})
	}
	slices.SortFunc(headers, func(a, b [2]string) int {
		return strings.Compare(a[0], b[0])
	})
	buf := make([]byte, 0, 512)
	add := func(s string) bool {
		if len(s) > 4096 || len(buf)+len(s)+2 > 4096 {
			return false
		}
		buf = append(binary.BigEndian.AppendUint16(buf, uint16(len(s))), s...)
		return true
	}
	for _, field := range []string{r.Method, r.Proto, r.Host, r.URL.RequestURI()} {
		if !add(field) {
			return ""
		}
	}
	var last string
	for _, field := range headers {
		if field[0] == last || !add(field[0]) || !add(field[1]) {
			return ""
		}
		last = field[0]
	}
	return versions.Digest("waf-reviewed-control-v1", buf)
}

func verificationResponder(r *http.Request, versions *versionid.Context) (responder, pool string, status int) {
	backend, name, scheme, status := middleware.ObservedHTTPUpstreamResponse(r.Context())
	if backend != "" && versions != nil {
		responder = versions.Digest(VerificationOriginDomain, []byte(backend))
		pool = VerificationPoolBinding(versions, name, scheme)
	}
	return responder, pool, status
}

// VerificationPoolBinding identifies the configured logical HTTP upstream.
func VerificationPoolBinding(versions *versionid.Context, name, scheme string) string {
	if versions == nil || name == "" || scheme == "" {
		return ""
	}
	return versions.Digest("waf-verification-pool-v1", []byte(scheme+"\x00"+name))
}

// UnprotectedVerificationMiddleware observes ordinary origin responses where
// the installed route intentionally has no policy. These are sibling-only
// evidence, never an enforced control or a policy decision.
func UnprotectedVerificationMiddleware(store *VerificationStore, versions *versionid.Context, route RouteAttribution, generation func() uint64) middleware.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			values := r.Header.Values(HeaderWAFObservation)
			if len(values) == 0 {
				next.ServeHTTP(w, r)
				return
			}
			r.Header.Del(HeaderWAFObservation)
			if len(values) != 1 || values[0] != "1" {
				next.ServeHTTP(w, r)
				return
			}
			start, gen := time.Now().UTC(), generation()
			id := "wob_" + strings.TrimPrefix((*InvestigationStore)(nil).NewEventID(), "wev_")
			r = middleware.EnableUpstreamResponseObservation(r)
			r.Header.Del(HeaderWAFEvent)
			rec := &verificationResponse{Recorder: middleware.NewRecorder(w), id: id}
			next.ServeHTTP(respwriter.Wrap(rec, w), r)
			rec.stamp(true)
			responder, pool, status := verificationResponder(r, versions)
			store.Record(VerificationExchange{
				ID: id, Time: start, Generation: gen, RouteID: route.RouteID, Listen: route.Listen, Scope: route.Scope,
				Mode: VerificationUnprotected, Enforcement: VerificationUnprotected, Outcome: OutcomeClean,
				EnteredHandler: true, Status: rec.Status(), OriginStatus: status, ResponderBinding: responder,
				PoolBinding: pool, UpstreamResponse: responder != "", PartialOrHijacked: rec.Hijacked() || rec.failed || r.Context().Err() != nil,
			})
		})
	}
}

type verificationResponse struct {
	*middleware.Recorder
	id                string
	committed, failed bool
}

func (r *verificationResponse) stamp(final bool) {
	if !r.committed {
		r.Header().Del(HeaderWAFEvent)
		if final {
			r.Header().Set(HeaderWAFObservation, r.id)
		} else {
			r.Header().Del(HeaderWAFObservation)
		}
		r.committed = final
	}
}

func (r *verificationResponse) WriteHeader(status int) {
	r.stamp(status == http.StatusSwitchingProtocols || status >= 200)
	r.Recorder.WriteHeader(status)
}

func (r *verificationResponse) Write(p []byte) (int, error) {
	r.stamp(true)
	n, err := r.Recorder.Write(p)
	r.failed = r.failed || err != nil || n != len(p)
	return n, err
}

func (r *verificationResponse) Flush() { _ = r.FlushError() }

func (r *verificationResponse) FlushError() error {
	r.stamp(true)
	err := r.Recorder.FlushError()
	r.failed = r.failed || err != nil
	return err
}

// VerificationStore is separate from the incident ring: opt-in traffic cannot
// evict the original interruptions. Reads do not mutate retention.
type VerificationStore struct {
	mu    sync.Mutex
	slots [MaxVerificationExchanges]VerificationExchange
	next  int
}

func (s *VerificationStore) Record(ev VerificationExchange) {
	if s == nil || ev.ID == "" {
		return
	}
	// Routes without a bounded stable coordinate must not become proof.
	if len(ev.RouteID) > MaxVerificationRouteID || len(ev.Listen) > MaxVerificationListen {
		ev.RouteID, ev.Listen, ev.Incomplete = "", "", true
	}
	s.mu.Lock()
	s.slots[s.next] = ev
	s.next = (s.next + 1) % len(s.slots)
	s.mu.Unlock()
}

func (s *VerificationStore) Lookup(id string, now time.Time) (event VerificationExchange, state string) {
	if s == nil {
		return event, "unavailable"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state = "missing_or_evicted"
	for i := range s.slots {
		ev := &s.slots[i]
		if ev.ID != id {
			continue
		}
		if now.Sub(ev.Time) > VerificationExchangeTTL {
			state = "expired"
			continue
		}
		if event.ID != "" {
			return VerificationExchange{}, "ambiguous"
		}
		event = *ev
	}
	if event.ID != "" {
		state = "observed"
	}
	return event, state
}
