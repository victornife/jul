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
	"jul/internal/versionid"
)

const (
	HeaderWAFObservation     = "X-Jul-Waf-Observation"
	VerificationOriginDomain = "waf-verification-origin-v1"
	MaxVerificationExchanges = 64
	VerificationExchangeTTL  = 2 * time.Minute
	MaxVerificationRoutes    = 64
	MaxVerificationRouteID   = 128
	MaxVerificationListen    = 261
)

// InstalledVerification is immutable and retained for only the current and
// immediately previous native activations. Route keys and asset paths are not
// returned by the verification endpoint.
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
	ResponderBinding                                                        string
	ControlBinding, RuleBinding, Enforcement, Decision                      string
	Time                                                                    time.Time
	Generation                                                              uint64
	Status, OriginStatus                                                    int
	EnteredHandler, UpstreamResponse, PartialOrHijacked, Incomplete         bool
}

// verificationControl binds the complete supported synthetic request
// projection, before Coraza or an inner handler can change it. Neither values
// nor an unkeyed digest survive. We do not compare peer identity, generated Jul
// correlation headers, or bodies; ambiguous/over-budget inputs have no binding.
func verificationControl(r *http.Request, versions *versionid.Context) string {
	if r.URL == nil || r.ContentLength != 0 || len(r.TransferEncoding) != 0 || r.Body != nil && r.Body != http.NoBody ||
		len(r.Header) > 32 || versions == nil {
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
