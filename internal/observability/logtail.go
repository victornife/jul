// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package observability

import (
	"strings"
	"sync"
	"time"

	"jul/internal/backendtls"
	"jul/internal/middleware"
	"jul/internal/redact"
	"jul/internal/upstream"
)

// logTailCap bounds the number of recent access-log entries retained in the
// ring buffer for the Console v2 Operations Log tab (Phase 4g). The buffer is
// fixed-size so memory stays bounded regardless of traffic volume.
const logTailCap = 512

// LogEntry is one completed request rendered for the Console Operations Log
// tail. It mirrors the access-log seam (middleware.AccessRecord) but is
// privacy-preserving for browser display: the path has identifier/email/token
// segments redacted to placeholders (SanitizePath), the query string is never
// retained, and the User-Agent is reduced to a coarse family. The client IP is
// kept because the log tail is the operator's access log — they need it to
// diagnose — and the admin surface is loopback- and token-gated.
type LogEntry struct {
	Time                    time.Time `json:"time"`
	CompletedAt             time.Time `json:"-"`
	Method                  string    `json:"method"`
	Host                    string    `json:"host"`
	Path                    string    `json:"path"`
	Status                  int       `json:"status"`
	Bytes                   int64     `json:"bytes"`
	DurationMs              float64   `json:"duration_ms"`
	ClientIP                string    `json:"client_ip,omitempty"`
	PeerIP                  string    `json:"peer_ip,omitempty"`
	RequestID               string    `json:"request_id,omitempty"`
	TraceID                 string    `json:"trace_id,omitempty"`
	UpstreamReason          string    `json:"upstream_reason,omitempty"`
	PacingReason            string    `json:"pacing_reason,omitempty"`
	PacingDirection         string    `json:"pacing_direction,omitempty"`
	PacingTier              string    `json:"pacing_tier,omitempty"`
	PacingPool              string    `json:"pacing_pool,omitempty"`
	DownloadDeliveryRefusal bool      `json:"-"`
	TrafficControl          string    `json:"traffic_control,omitempty"`
	TrafficReason           string    `json:"traffic_reason,omitempty"`
	UserAgent               string    `json:"user_agent,omitempty"` // coarse family only
	Proto                   string    `json:"proto,omitempty"`
	// Generation is the serving handler generation that dispatched the request.
	Generation uint64 `json:"generation,omitempty"`
	// Attempts are the first middleware.MaxRecordedAttempts upstream attempts in
	// order; AttemptsTotal counts every attempt and AttemptsTruncated marks a
	// history the entry does not fully describe.
	Attempts             []UpstreamAttemptEntry             `json:"attempts,omitempty"`
	AttemptsTotal        int                                `json:"attempts_total,omitempty"`
	AttemptsTruncated    bool                               `json:"attempts_truncated,omitempty"`
	UpstreamNotAttempted string                             `json:"upstream_not_attempted,omitempty"`
	GRPC                 middleware.GRPCRequestOutcome      `json:"-"`
	Plugin               middleware.PluginInvocationOutcome `json:"-"`
	// Responder is the backend whose response Jul relayed. It is empty when Jul
	// generated the response or no upstream answered.
	Responder string `json:"responder,omitempty"`
	// ClientPath is the sanitized path the client sent when a location rewrite
	// changed it to Path, or "". It is kept for request correlation and is not
	// part of the tail's wire form.
	ClientPath      string                             `json:"-"`
	Traffic         middleware.TrafficDecision         `json:"-"`
	RateDecision    *middleware.RateDecision           `json:"-"`
	RouteID         string                             `json:"-"`
	Route           middleware.ServingRouteCoordinates `json:"-"`
	ServingListener string                             `json:"-"`
	TLS             bool                               `json:"-"`
	CacheExchange   uint64                             `json:"-"`
	WAFEventID      string                             `json:"-"`
}

// UpstreamAttemptEntry is one upstream attempt in a log-tail entry. Outcome is
// "response" (with Status) or a reason from the upstream taxonomy.
type UpstreamAttemptEntry struct {
	N          int    `json:"n"`
	Backend    string `json:"backend"`
	Outcome    string `json:"outcome"`
	Status     int    `json:"status,omitempty"`
	TLSFailure string `json:"tls_failure,omitempty"`
}

// LogTail is a fixed-size circular buffer of the most recent access-log entries
// plus a set of live followers for the Operations Log stream. It implements
// middleware.AccessSink, so the composition root adds it to the access-log sink
// set alongside the stdout/file/syslog sinks. It is safe for concurrent use and
// never blocks request handling: a slow stream follower has entries dropped
// rather than back-pressuring the access path.
type LogTail struct {
	mu   sync.Mutex
	buf  []LogEntry
	next int
	full bool
	subs map[chan LogEntry]struct{}
	byID map[string]requestSlots
}

type requestSlots struct {
	count int
	// XOR permits recovering the sole slot after a duplicate is overwritten.
	xor int
}

// NewLogTail returns a LogTail retaining the most recent capacity entries. A
// non-positive capacity uses the default bound.
func NewLogTail(capacity int) *LogTail {
	if capacity <= 0 {
		capacity = logTailCap
	}
	return &LogTail{
		buf:  make([]LogEntry, capacity),
		subs: make(map[chan LogEntry]struct{}),
		byID: make(map[string]requestSlots, capacity),
	}
}

// Log records one completed request, redacting and normalizing sensitive fields
// before the entry ever enters the buffer or reaches a follower. It satisfies
// middleware.AccessSink.
func (t *LogTail) Log(rec middleware.AccessRecord) {
	reason := rec.UpstreamReason
	if reason != "" && !upstream.Reason(reason).Valid() {
		reason = "unrecognized"
	}
	pacingReason := rec.PacingReason
	if pacingReason != "" && !middleware.ValidPacingReason(pacingReason) {
		pacingReason = "unrecognized"
	}
	attribution, attributionOK := middleware.PacingAttribution{
		Direction: rec.PacingDirection,
		Tier:      rec.PacingTier,
		Pool:      rec.PacingPool,
	}, rec.PacingDirection != "" || rec.PacingTier != "" || rec.PacingPool != ""
	if attributionOK && !validPacingAttribution(attribution, pacingReason) {
		attribution = middleware.PacingAttribution{}
		attributionOK = false
	}
	// Draining generations keep their secrets in the installed union, so the
	// state current at completion covers the generation that served the request.
	secrets := redact.Global()
	if attributionOK && attribution.Pool != "" && secrets.Overlaps(attribution.Pool) {
		attribution = middleware.PacingAttribution{}
		attributionOK = false
	}
	listener := rec.ServingListener
	if len(listener) > 261 || secrets.Overlaps(listener) {
		listener = ""
	}
	rateDecision := rec.RateDecision
	if rateDecision != nil && (len(rateDecision.RouteID()) > 64 || secrets.Overlaps(rateDecision.RouteID())) {
		rateDecision = nil
	}
	routeID := rec.Upstream.RouteID
	if len(routeID) > 64 || secrets.Overlaps(routeID) {
		routeID = ""
	}
	grpc := rec.Upstream.GRPC
	if len(grpc.RPC) > 256 || secrets.Overlaps(grpc.RPC) {
		grpc.RPC = ""
	}
	if len(grpc.Backend) > 261 {
		grpc.Backend = ""
	} else {
		grpc.Backend = backendLabel(secrets, grpc.Backend)
	}
	if len(grpc.Descriptor) != 64 || secrets.Overlaps(grpc.Descriptor) {
		grpc.Descriptor = ""
	}
	plugin := rec.Upstream.Plugin
	if len(plugin.Plugin) > 128 || len(plugin.Digest) != 71 ||
		secrets.Overlaps(plugin.Plugin) || secrets.Overlaps(plugin.Digest) {
		plugin = middleware.PluginInvocationOutcome{}
	}
	wafEventID := rec.Upstream.WAFEventID
	if hexID, ok := strings.CutPrefix(wafEventID, "wev_"); !ok || len(hexID) != 32 ||
		strings.Trim(hexID, "0123456789abcdef") != "" || secrets.Overlaps(wafEventID) {
		wafEventID = ""
	}
	t.record(LogEntry{
		Time:                    rec.Time.UTC(),
		CompletedAt:             rec.CompletedAt.UTC(),
		Method:                  rec.Method,
		Host:                    hostLabel(rec.Host),
		Path:                    SanitizePath(rec.Path),
		Status:                  rec.Status,
		Bytes:                   rec.Bytes,
		DurationMs:              float64(rec.Duration.Microseconds()) / 1000.0,
		ClientIP:                rec.Client,
		PeerIP:                  peerIfDifferent(rec),
		RequestID:               rec.RequestID,
		TraceID:                 rec.TraceID,
		UpstreamReason:          reason,
		PacingReason:            pacingReason,
		PacingDirection:         pacingDirection(attribution, attributionOK),
		PacingTier:              pacingTier(attribution, attributionOK),
		PacingPool:              pacingPool(attribution, attributionOK),
		DownloadDeliveryRefusal: rec.DownloadDeliveryRefusal,
		TrafficControl:          trafficControl(rec.Traffic),
		TrafficReason:           trafficReason(rec.Traffic),
		UserAgent:               userAgentFamily(rec.UserAgent),
		Proto:                   rec.Proto,
		Generation:              rec.Generation,
		Attempts:                attemptEntries(&rec.Upstream, secrets),
		AttemptsTotal:           rec.Upstream.Total,
		AttemptsTruncated:       rec.Upstream.Truncated(),
		UpstreamNotAttempted:    rec.Upstream.NotAttempted,
		GRPC:                    grpc,
		Plugin:                  plugin,
		Responder:               backendLabel(secrets, rec.Upstream.Responder),
		ClientPath:              sanitizedClientPath(rec.ClientPath),
		Traffic:                 rec.Traffic & middleware.TrafficDecisionMask,
		RateDecision:            rateDecision,
		RouteID:                 routeID,
		Route:                   rec.Upstream.Route,
		ServingListener:         listener,
		TLS:                     rec.TLS,
		CacheExchange:           rec.Upstream.CacheExchange,
		WAFEventID:              wafEventID,
	})
}

func validPacingAttribution(a middleware.PacingAttribution, reason string) bool {
	if a.Direction != "download" && a.Direction != "upload" {
		return false
	}
	if a.Tier == "" {
		return middleware.ValidPacingPoolName(a.Pool) &&
			(reason == a.Direction+"_unsupported_request" || reason == a.Direction+"_unsupported_method" || reason == a.Direction+"_transition")
	}
	if a.Tier != "parent" && a.Tier != "child" {
		return false
	}
	return a.Pool == "" || middleware.ValidPacingPoolName(a.Pool)
}

func pacingDirection(a middleware.PacingAttribution, ok bool) string {
	if ok {
		return a.Direction
	}
	return ""
}

func pacingTier(a middleware.PacingAttribution, ok bool) string {
	if ok {
		return a.Tier
	}
	return ""
}

func pacingPool(a middleware.PacingAttribution, ok bool) string {
	if !ok || a.Pool == "" {
		return ""
	}
	return a.Pool
}

func trafficControl(decision middleware.TrafficDecision) string {
	control, _ := middleware.TrafficDecisionLabels(decision)
	return control
}

func trafficReason(decision middleware.TrafficDecision) string {
	_, reason := middleware.TrafficDecisionLabels(decision)
	return reason
}

func sanitizedClientPath(p string) string {
	if p == "" {
		return ""
	}
	return SanitizePath(p)
}

// attemptEntries renders the recorded attempts, replacing an outcome outside
// the closed set so a malformed value cannot reach a reader as a reason.
func attemptEntries(a *middleware.UpstreamAttempts, secrets redact.State) []UpstreamAttemptEntry {
	recorded := a.Recorded()
	if len(recorded) == 0 {
		return nil
	}
	out := make([]UpstreamAttemptEntry, len(recorded))
	for i, at := range recorded {
		outcome := at.Outcome
		if outcome != middleware.AttemptOutcomeResponse && !upstream.Reason(outcome).Valid() {
			outcome = "unrecognized"
		}
		entry := UpstreamAttemptEntry{N: i + 1, Backend: backendLabel(secrets, at.Backend), Outcome: outcome, Status: at.Status}
		if outcome != middleware.AttemptOutcomeResponse && backendtls.ValidFailureCategory(at.TLSFailure) {
			entry.TLSFailure = at.TLSFailure
		}
		out[i] = entry
	}
	return out
}

// backendLabel masks a backend label resolved from a secret reference. The
// label is host:port, so it can be a fragment of the secret value rather than
// contain it; any overlap with a live secret masks the whole label.
func backendLabel(secrets redact.State, label string) string {
	if secrets.Overlaps(label) {
		return redact.Mask
	}
	return label
}

// TailForm returns host and path as the tail records them: the host without
// its port and the path redacted, so a caller can correlate a request with a
// tail entry without reproducing the redaction.
func TailForm(host, path string) (string, string) {
	return hostLabel(host), SanitizePath(path)
}

// peerIfDifferent returns the direct transport peer only when it differs from
// the canonical client, so an ordinary direct request carries one address
// rather than the same value twice.
func peerIfDifferent(rec middleware.AccessRecord) string {
	if rec.Peer == rec.Client {
		return ""
	}
	return rec.Peer
}

// record appends one entry to the ring and fans it out to live followers. The
// fan-out is non-blocking: a follower whose buffer is full drops the entry, so
// a slow SSE reader never stalls the access-log path.
func (t *LogTail) record(e LogEntry) {
	t.mu.Lock()
	old := t.buf[t.next].RequestID
	if old != "" && old != e.RequestID {
		slots := t.byID[old]
		if slots.count == 1 {
			delete(t.byID, old)
		} else {
			t.byID[old] = requestSlots{count: slots.count - 1, xor: slots.xor ^ t.next}
		}
	}
	if e.RequestID != "" && e.RequestID != old {
		slots := t.byID[e.RequestID]
		t.byID[e.RequestID] = requestSlots{count: slots.count + 1, xor: slots.xor ^ t.next}
	}
	t.buf[t.next] = e
	t.next = (t.next + 1) % len(t.buf)
	if t.next == 0 {
		t.full = true
	}
	for ch := range t.subs {
		select {
		case ch <- e:
		default: // slow follower: drop
		}
	}
	t.mu.Unlock()
}

// LookupRequest checks the entire retained identity index. It returns a record
// only for a unique ID, plus the retained match count.
func (t *LogTail) LookupRequest(id string) (LogEntry, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	slots := t.byID[id]
	if slots.count != 1 {
		return LogEntry{}, slots.count
	}
	return t.buf[slots.xor], 1
}

// Snapshot returns up to limit retained entries, newest-first. A non-positive
// limit returns every retained entry.
func (t *LogTail) Snapshot(limit int) []LogEntry {
	t.mu.Lock()
	defer t.mu.Unlock()

	n := t.next
	if t.full {
		n = len(t.buf)
	}
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]LogEntry, 0, n)
	// Walk backwards from the most recently written slot so the newest entry is
	// first; the first n of that walk are the newest n.
	for i := 0; i < n; i++ {
		idx := (t.next - 1 - i + len(t.buf)) % len(t.buf)
		out = append(out, t.buf[idx])
	}
	return out
}

// Subscribe registers a live follower for the Operations Log stream. It returns
// a receive channel of new entries and an unsubscribe function the caller must
// invoke when done (e.g. on SSE disconnect). The channel is buffered and lossy
// by design — entries are dropped for a slow reader rather than blocking the
// access path. Calling the returned function more than once is safe.
func (t *LogTail) Subscribe() (<-chan LogEntry, func()) {
	ch := make(chan LogEntry, 64)
	t.mu.Lock()
	t.subs[ch] = struct{}{}
	t.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			t.mu.Lock()
			delete(t.subs, ch)
			t.mu.Unlock()
			close(ch)
		})
	}
	return ch, cancel
}
