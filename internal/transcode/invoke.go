// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build grpc

package transcode

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"jul/internal/backendtls"
	"jul/internal/config"
	"jul/internal/middleware"
	"jul/internal/upstream"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

// maxBodyBytes bounds the JSON request body the transcoder reads. The body-limit
// middleware may impose a smaller cap; this is a defensive ceiling.
const maxBodyBytes = 4 << 20 // 4 MiB

// Options carries optional hooks for a Transcoder.
type Options struct {
	Logger   *slog.Logger
	OnResult func(method, code string)
	// BackendTLS is the resolved outbound trust policy for the gRPC backend.
	// nil keeps the language defaults, which is what a target with no
	// backend_tls block gets. The transcoder never parses public
	// configuration: it consumes only this resolved value.
	BackendTLS *backendtls.Policy
	// OnStreamMsg, when set, is called once per streamed message with the gRPC
	// method full name and direction ("sent"/"recv").
	OnStreamMsg func(method, direction string)
	// Retry carries the location's retry overrides. A zero field inherits the
	// pool policy, which is read per request so a reload takes effect without
	// rebuilding the transcoder.
	Retry upstream.RetryOverride
	// reflectTimeout bounds the reflection fetch at construction (default 10s).
	// It is unexported and used only by tests.
	reflectTimeout time.Duration
}

// Transcoder maps REST/JSON requests to gRPC calls on a backend — unary and,
// when streaming is enabled, server/client/bidi streaming. It implements
// http.Handler and io.Closer; closing it releases all backend connections when
// the configuration is replaced.
type Transcoder struct {
	routes             []*route
	descriptorIdentity string
	pool               *upstream.Pool
	useTLS             bool
	tlsPolicy          *backendtls.Policy
	tlsEvidence        *backendtls.TransportEvidence
	// connMu makes each active/retired lifecycle transition atomic. sync.Map
	// still supplies safe observability to package tests, but production never
	// composes multiple map operations without this lock.
	connMu        sync.Mutex
	conns         sync.Map // connectionIdentity -> *cachedConn
	closed        bool
	retry         upstream.RetryOverride
	preserveNames bool
	streaming     bool
	streamMode    string
	maxMsg        int
	log           *slog.Logger
	onResult      func(method, code string)
	onStreamMsg   func(method, direction string)
	// dialConn is an injectable seam for deterministic cache-transition tests.
	// Production instances leave it nil and use dial.
	dialConn func(string, bool, *backendtls.Policy) (*grpc.ClientConn, error)
	// now is injectable so retirement/expiry tests never synchronize with
	// sleeps. Production instances leave it nil and use time.Now.
	now func() time.Time
	// closeConn observes ownership in tests. Production instances leave it nil
	// and close grpc.ClientConn directly.
	closeConn func(*grpc.ClientConn) error

	// evictStop is closed by Close to stop the stale-connection eviction
	// goroutine. It is nil when the pool has no dynamic backend set.
	evictStop chan struct{}
	// evictOnce ensures evictStop is closed at most once.
	evictOnce sync.Once

	// retired holds connections whose backend has left the pool but which are
	// kept alive for a grace period so in-flight requests and streams can
	// finish (R11-05).
	retired sync.Map // connectionIdentity -> retiredConn
}

// connectionIdentity binds the transport destination to the discovered
// workload identity. Dial identity alone is insufficient because an address
// can be recycled while requests from an older generation are still draining.
type connectionIdentity struct {
	dial      upstream.BackendIdentity
	logicalID string
}

func (t *Transcoder) dialBackend(id upstream.BackendIdentity) (*grpc.ClientConn, error) {
	if t.dialConn != nil {
		return t.dialConn(id.Address, t.useTLS, t.tlsPolicy)
	}
	return dialObserved(id.Address, t.useTLS, t.tlsPolicy, t.tlsEvidence, upstream.AttemptLabel(id), false)
}

func (t *Transcoder) cacheNow() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

func (t *Transcoder) closeBackendConn(conn *grpc.ClientConn) error {
	if t.closeConn != nil {
		return t.closeConn(conn)
	}
	return conn.Close()
}

// cachedConn is a live connection plus the logical identity of the workload it
// was dialled to. The identity is carried because the key is the dial address,
// and an address can outlive the process behind it: a replacement pod at a
// recycled IP is a different peer and must not inherit a connection
// established to its predecessor.
type cachedConn struct {
	conn *grpc.ClientConn
	id   string
}

// retiredConn is a connection that has left the active pool but is still
// usable until its grace period expires.
type retiredConn struct {
	conn      *grpc.ClientConn
	id        string
	retiredAt time.Time
}

const (
	// maxRetiredConns is a hard per-transcoder ownership bound. The normal
	// retirement contract is time based, but an attacker-controlled stream of
	// logical identities must not turn the grace map into unbounded storage.
	// Once the bound is reached, the oldest retired generation is closed early.
	maxRetiredConns = 256
)

// retiredConnGrace is how long a removed backend's connection remains usable
// before it is closed. It is a variable so tests can shorten it.
var retiredConnGrace = 30 * time.Second

// New builds a Transcoder from a location's grpc_transcode config. It loads the
// method routing table from the configured descriptor source, dials the gRPC
// backend (h2c or TLS), and returns a handler. The caller closes the handler to
// release the connection when the configuration is replaced.
//
// reflectSnap, when non-nil, is the candidate-generation snapshot used for
// server reflection at build time. This ensures reflection sees the candidate
// backend set rather than the previous generation's live backends (R9-06). When
// nil, the pool's current snapshot is used as a fallback (test convenience).
func New(ctx context.Context, cfg config.GRPCTranscodeConfig, pool *upstream.Pool, reflectSnap *upstream.PoolSnapshot, opts Options) (*Transcoder, error) {
	var routes []*route
	var descriptorIdentity string
	var err error

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("grpc_transcode %s: %w", cfg.Target, err)
	}
	var tlsEvidence *backendtls.TransportEvidence
	if cfg.TLS {
		tlsEvidence = backendtls.NewTransportEvidence(opts.BackendTLS, "grpc_transcode")
	}

	if cfg.UseReflection {
		if cfg.UnaryMapping != nil {
			return nil, fmt.Errorf("grpc_transcode %s: unary_mapping requires a file-backed descriptor_set", cfg.Target)
		}
		timeout := opts.reflectTimeout
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		reflectCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		// Reflection needs one connection to discover methods. Use the candidate
		// snapshot when provided so the build sees the new generation's backends
		// (R9-06); fall back to the live pool snapshot for test convenience.
		snap := reflectSnap
		if snap == nil {
			snap = pool.Snapshot()
		}
		b, berr := snap.Pick()
		if berr != nil {
			return nil, fmt.Errorf("grpc_transcode %s: no available backend for reflection: %w", cfg.Target, berr)
		}
		defer b.Release()

		conn, derr := dialObserved(b.Address, cfg.TLS, opts.BackendTLS, tlsEvidence, upstream.AttemptLabel(b.Identity()), true)
		if derr != nil {
			return nil, fmt.Errorf("grpc_transcode %s: dial %s for reflection: %w", cfg.Target, b.Address, derr)
		}
		routes, descriptorIdentity, err = loadRoutesViaReflection(reflectCtx, conn)
		_ = conn.Close()
		if err != nil {
			return nil, fmt.Errorf("grpc_transcode %s: %w", cfg.Target, err)
		}
	} else {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("grpc_transcode %s: %w", cfg.Target, err)
		}
		routes, descriptorIdentity, err = loadRoutesFromFile(ctx, cfg.DescriptorSet, cfg.UnaryMapping)
		if err != nil {
			return nil, fmt.Errorf("grpc_transcode %s: %w", cfg.Target, err)
		}
	}

	tr := &Transcoder{
		routes:             routes,
		descriptorIdentity: descriptorIdentity,
		pool:               pool,
		useTLS:             cfg.TLS,
		tlsPolicy:          opts.BackendTLS,
		tlsEvidence:        tlsEvidence,
		retry:              opts.Retry,
		preserveNames:      cfg.PreserveNames,
		streaming:          cfg.Streaming,
		streamMode:         normalizeStreamMode(cfg.StreamMode),
		maxMsg:             maxMessageBytes(cfg.MaxMessageSize),
		log:                opts.Logger,
		onResult:           opts.OnResult,
		onStreamMsg:        opts.OnStreamMsg,
		evictStop:          make(chan struct{}),
	}
	go tr.evictLoop()
	return tr, nil
}

// DescriptorIdentity identifies the descriptors loaded for this transcoder.
func (t *Transcoder) DescriptorIdentity() string { return t.descriptorIdentity }

func (t *Transcoder) InstalledBackendTLS() *backendtls.TransportEvidence { return t.tlsEvidence }

// evictLoop periodically removes cached connections whose backend address is no
// longer in the pool. This matters for dynamic upstreams (service discovery),
// where a removed backend would otherwise keep a gRPC connection open until the
// transcoder is closed on the next reload (R10-06).
func (t *Transcoder) evictLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-t.evictStop:
			return
		case <-ticker.C:
			t.evictStaleConns()
		}
	}
}

// evictStaleConns moves cached connections for addresses that are no longer in
// the pool into a retired grace-period map. Connections whose backend address
// becomes valid again are re-promoted to the active cache. Connections that
// have been retired for longer than retiredConnGrace are closed and removed.
// This keeps in-flight streams alive during backend churn (R11-05, R12-02).
func (t *Transcoder) evictStaleConns() {
	if t.pool == nil {
		return
	}
	valid := make(map[upstream.BackendIdentity]string, 16)
	for _, b := range t.pool.Backends() {
		valid[b.Identity()] = b.LogicalID()
	}

	now := t.cacheNow()
	var closeAfter []*grpc.ClientConn
	t.connMu.Lock()
	if t.closed {
		t.connMu.Unlock()
		return
	}

	// A backend still at the same address but with a different logical identity
	// counts as stale. Composite keys let multiple draining generations coexist
	// without ever making one generation visible to another.
	t.conns.Range(func(key, value any) bool {
		id, keyOK := key.(connectionIdentity)
		cc, ok := value.(*cachedConn)
		if !keyOK || !ok {
			t.conns.Delete(key)
			return true
		}
		if liveID, live := valid[id.dial]; live && liveID == id.logicalID && cc.id == id.logicalID {
			return true
		}
		closeAfter = append(closeAfter, t.retireConnLocked(id, cc, now)...)
		return true
	})

	// Re-promote retired connections whose backend is valid again, or close
	// those whose grace period has expired.
	t.retired.Range(func(key, value any) bool {
		id, keyOK := key.(connectionIdentity)
		rc, valueOK := value.(retiredConn)
		if !keyOK || !valueOK {
			t.retired.Delete(key)
			return true
		}
		expired := now.Sub(rc.retiredAt) >= retiredConnGrace
		if liveID, live := valid[id.dial]; live && liveID == id.logicalID && rc.id == id.logicalID && !expired {
			if _, loaded := t.conns.Load(id); loaded {
				// The exact same identity is already active under a
				// different connection. This should not occur once dial
				// revalidation enforces one connection per identity, but
				// defensively: the retired twin may still have in-flight
				// streams, so it is left to expire through the normal grace
				// path rather than closed early just because an active twin
				// exists (R13-01 defensive eviction).
				return true
			}
			// The same workload reappeared with no active twin. The lock
			// makes removal and promotion one transition, so stale
			// retirement cannot delete a genuine replacement.
			t.retired.Delete(key)
			t.conns.Store(id, &cachedConn{conn: rc.conn, id: rc.id})
			return true
		}
		if expired {
			t.retired.Delete(key)
			closeAfter = append(closeAfter, rc.conn)
		}
		return true
	})
	t.connMu.Unlock()
	t.closeConnections(closeAfter)
}

// retireConnLocked moves one exact logical identity out of the active cache.
// connMu must be held. Different logical generations have different keys, so
// all of them retain their own grace deadline until expiry or the hard cache
// bound evicts the oldest retired generation.
func (t *Transcoder) retireConnLocked(id connectionIdentity, cc *cachedConn, now time.Time) []*grpc.ClientConn {
	var closeAfter []*grpc.ClientConn
	if prev, loaded := t.retired.Load(id); loaded {
		if rc, ok := prev.(retiredConn); ok && rc.conn != cc.conn {
			closeAfter = append(closeAfter, rc.conn)
		}
	}
	t.retired.Store(id, retiredConn{conn: cc.conn, id: cc.id, retiredAt: now})
	t.conns.Delete(id)
	closeAfter = append(closeAfter, t.trimRetiredLocked()...)
	return closeAfter
}

// trimRetiredLocked enforces a hard ownership ceiling independently of churn
// rate. It deliberately sacrifices the oldest generation's remaining grace
// under pathological identity churn rather than allowing an attacker to retain
// an unbounded number of HTTP/2 transports. connMu must be held.
func (t *Transcoder) trimRetiredLocked() []*grpc.ClientConn {
	var closeAfter []*grpc.ClientConn
	for {
		count := 0
		var oldestID connectionIdentity
		var oldest retiredConn
		haveOldest := false
		t.retired.Range(func(key, value any) bool {
			id, keyOK := key.(connectionIdentity)
			rc, valueOK := value.(retiredConn)
			if !keyOK || !valueOK {
				t.retired.Delete(key)
				return true
			}
			count++
			if !haveOldest || rc.retiredAt.Before(oldest.retiredAt) {
				oldestID, oldest, haveOldest = id, rc, true
			}
			return true
		})
		if count <= maxRetiredConns || !haveOldest {
			return closeAfter
		}
		t.retired.Delete(oldestID)
		closeAfter = append(closeAfter, oldest.conn)
	}
}

// retireOtherActiveLocked keeps one active logical generation per dial
// identity. Callers that already hold an older *grpc.ClientConn keep using it;
// only cache visibility moves to the per-generation grace map.
func (t *Transcoder) retireOtherActiveLocked(identity connectionIdentity, now time.Time) []*grpc.ClientConn {
	var closeAfter []*grpc.ClientConn
	t.conns.Range(func(otherKey, value any) bool {
		other, ok := otherKey.(connectionIdentity)
		if !ok || other == identity || other.dial != identity.dial {
			return true
		}
		if cc, ok := value.(*cachedConn); ok {
			closeAfter = append(closeAfter, t.retireConnLocked(other, cc, now)...)
		}
		return true
	})
	return closeAfter
}

// normalizeStreamMode lower-cases the configured stream mode and defaults a
// blank value to "ndjson".
func normalizeStreamMode(mode string) string {
	if m := strings.ToLower(strings.TrimSpace(mode)); m != "" {
		return m
	}
	return "ndjson"
}

// maxMessageBytes resolves the per-message ceiling, applying the default when
// the configured size is non-positive.
func maxMessageBytes(s config.Size) int {
	if n := s.Bytes(); n > 0 && n <= 16<<20 {
		return int(n)
	}
	return maxBodyBytes
}

// Close stops the eviction goroutine and releases all cached backend
// connections.
func (t *Transcoder) Close() error {
	t.evictOnce.Do(func() {
		if t.evictStop != nil {
			close(t.evictStop)
		}
	})
	owned := make(map[*grpc.ClientConn]struct{})
	t.connMu.Lock()
	if t.closed {
		t.connMu.Unlock()
		return nil
	}
	t.closed = true
	t.conns.Range(func(k, v any) bool {
		if c, ok := v.(*cachedConn); ok {
			owned[c.conn] = struct{}{}
		}
		t.conns.Delete(k)
		return true
	})
	t.retired.Range(func(k, v any) bool {
		if rc, ok := v.(retiredConn); ok {
			owned[rc.conn] = struct{}{}
		}
		t.retired.Delete(k)
		return true
	})
	t.connMu.Unlock()
	for conn := range owned {
		_ = t.closeBackendConn(conn)
	}
	return nil
}

// connFor returns a cached gRPC connection for a backend, creating and caching
// one if absent. Connections survive across requests to the same backend, and
// during the retired grace period a connection for a removed backend is
// re-promoted so in-flight streams can continue (R11-05).
//
// The cache key contains both dial and logical identity. connMu serializes the
// whole active/retired transition, while dialing remains outside the lock so an
// unrelated slow backend cannot stop cache progress.
func (t *Transcoder) connFor(key upstream.BackendIdentity, id string) (*grpc.ClientConn, error) {
	identity := connectionIdentity{dial: key, logicalID: id}
	now := t.cacheNow()
	var closeAfter []*grpc.ClientConn

	t.connMu.Lock()
	if t.closed {
		t.connMu.Unlock()
		return nil, errors.New("grpc transcoder is closed")
	}
	if v, ok := t.conns.Load(identity); ok {
		conn := v.(*cachedConn).conn
		closeAfter = append(closeAfter, t.retireOtherActiveLocked(identity, now)...)
		t.connMu.Unlock()
		t.closeConnections(closeAfter)
		return conn, nil
	}
	if v, ok := t.retired.Load(identity); ok {
		rc := v.(retiredConn)
		if now.Sub(rc.retiredAt) < retiredConnGrace {
			t.retired.Delete(identity)
			t.conns.Store(identity, &cachedConn{conn: rc.conn, id: id})
			closeAfter = append(closeAfter, t.retireOtherActiveLocked(identity, now)...)
			t.connMu.Unlock()
			t.closeConnections(closeAfter)
			return rc.conn, nil
		}
		t.retired.Delete(identity)
		closeAfter = append(closeAfter, rc.conn)
	}
	t.connMu.Unlock()
	t.closeConnections(closeAfter)
	closeAfter = nil

	conn, err := t.dialBackend(key)
	if err != nil {
		return nil, err
	}

	// Revalidate after the speculative dial. A same-identity winner is reused;
	// other identities remain isolated under their own keys. Both the active
	// AND retired maps must be checked: another goroutine racing the same
	// identity may have published its own dial as active and then, before
	// this goroutine reacquires the lock, had that active entry retired by an
	// unrelated identity change at the same dial address (R13-01). Checking
	// only the active map would miss that still-unexpired winner and publish
	// a redundant second connection for the same identity.
	t.connMu.Lock()
	if t.closed {
		t.connMu.Unlock()
		_ = t.closeBackendConn(conn)
		return nil, errors.New("grpc transcoder is closed")
	}
	if actual, loaded := t.conns.Load(identity); loaded {
		t.connMu.Unlock()
		_ = t.closeBackendConn(conn)
		return actual.(*cachedConn).conn, nil
	}
	now = t.cacheNow()
	if v, ok := t.retired.Load(identity); ok {
		rc := v.(retiredConn)
		if now.Sub(rc.retiredAt) < retiredConnGrace {
			// An unexpired same-identity connection already exists (a raced
			// speculative dial that lost the active slot to a retirement in
			// flight). Promote and reuse it instead of publishing a second,
			// redundant connection for the same identity; the losing
			// speculative dial is closed below like any other loser.
			t.retired.Delete(identity)
			t.conns.Store(identity, &cachedConn{conn: rc.conn, id: id})
			closeAfter = t.retireOtherActiveLocked(identity, now)
			t.connMu.Unlock()
			t.closeConnections(closeAfter)
			_ = t.closeBackendConn(conn)
			return rc.conn, nil
		}
		t.retired.Delete(identity)
		closeAfter = append(closeAfter, rc.conn)
	}
	// A request for a replacement identity retires active predecessors at the
	// same dial destination, but never deletes their composite cache entries by
	// address alone. Their in-flight streams retain the grace contract.
	closeAfter = append(closeAfter, t.retireOtherActiveLocked(identity, now)...)
	t.conns.Store(identity, &cachedConn{conn: conn, id: id})
	t.connMu.Unlock()
	t.closeConnections(closeAfter)
	return conn, nil
}

func (t *Transcoder) closeConnections(conns []*grpc.ClientConn) {
	seen := make(map[*grpc.ClientConn]struct{}, len(conns))
	for _, conn := range conns {
		if conn == nil {
			continue
		}
		if _, ok := seen[conn]; ok {
			continue
		}
		seen[conn] = struct{}{}
		_ = t.closeBackendConn(conn)
	}
}

// firstConn returns a connection to the first available backend. It is used by
// benchmarks that need a native gRPC baseline without the HTTP routing
// overhead.
func (t *Transcoder) firstConn() (*grpc.ClientConn, error) {
	b, err := t.pool.Pick()
	if err != nil {
		return nil, err
	}
	defer t.pool.Release(b.Backend)
	return t.connFor(b.Identity(), b.LogicalID())
}

type grpcWireKey struct{}
type grpcWireEvidence struct {
	trailer atomic.Bool
	details atomic.Bool
}

type grpcWireStats struct{}

func (grpcWireStats) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context {
	return ctx
}

func (grpcWireStats) HandleRPC(ctx context.Context, event stats.RPCStats) {
	if trailer, ok := event.(*stats.InTrailer); ok {
		if evidence, ok := ctx.Value(grpcWireKey{}).(*grpcWireEvidence); ok {
			evidence.details.Store(len(trailer.Trailer.Get("grpc-status-details-bin")) > 0)
			evidence.trailer.Store(true)
		}
	}
}

func (grpcWireStats) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	return ctx
}

func (grpcWireStats) HandleConn(context.Context, stats.ConnStats) {}

// grpc-go's stats handler sees trailers but not the wire status. Only codes
// reserved for applications can be attributed from the returned error.
func applicationOnlyGRPCStatus(code codes.Code) bool {
	switch code {
	case codes.InvalidArgument, codes.NotFound, codes.AlreadyExists, codes.FailedPrecondition,
		codes.Aborted, codes.OutOfRange, codes.DataLoss:
		return true
	default:
		return false
	}
}

// dial creates a lazy gRPC client connection over TLS or h2c. The passthrough
// scheme dials the address directly; the TLS policy determines who must answer.
func dial(addr string, useTLS bool, policy *backendtls.Policy) (*grpc.ClientConn, error) {
	return dialObserved(addr, useTLS, policy, nil, "", false)
}

func dialObserved(addr string, useTLS bool, policy *backendtls.Policy, evidence *backendtls.TransportEvidence, member string, reflection bool) (*grpc.ClientConn, error) {
	var creds credentials.TransportCredentials
	if useTLS {
		creds = backendtls.ObserveGRPC(credentials.NewTLS(policy.ClientConfig()), evidence, member, reflection)
	} else {
		creds = insecure.NewCredentials()
	}
	conn, err := grpc.NewClient("passthrough:///"+addr, grpc.WithTransportCredentials(creds),
		grpc.WithStatsHandler(grpcWireStats{}))
	if err != nil {
		return nil, fmt.Errorf("dial grpc backend %q: %w", addr, err)
	}
	return conn, nil
}

func (t *Transcoder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	diagnostic := middleware.GRPCRequestOutcome{Mode: "transcoded", Descriptor: t.descriptorIdentity}
	if len(r.Header.Values("Authorization")) > 1 {
		diagnostic.Outcome = "mapping_rejected"
		middleware.RecordGRPCOutcome(r.Context(), diagnostic)
		t.writeError(w, http.StatusBadRequest, "ambiguous Authorization fields")
		t.report("", http.StatusBadRequest)
		return
	}
	rt, vars := t.match(r.Method, r.URL.Path)
	if rt == nil {
		diagnostic.Outcome = "mapping_rejected"
		middleware.RecordGRPCOutcome(r.Context(), diagnostic)
		t.writeError(w, http.StatusNotFound, "no transcoding route matches "+r.Method+" "+r.URL.Path)
		t.report("", http.StatusNotFound)
		return
	}
	method := string(rt.method.FullName())

	if rt.streaming {
		diagnostic.Outcome = "unqualified_streaming"
		diagnostic.RPC = method
		middleware.RecordGRPCOutcome(r.Context(), diagnostic)
		t.serveStreamingRoute(w, r, rt, vars, method)
		return
	}
	t.serveUnary(w, r, rt, vars, method)
}

// serveStreamingRoute selects one backend and serves a streaming method on it.
//
// Streaming is never retried: by the time a stream can fail, framing has
// already been written, and re-running the call would replay it into a client
// that has begun consuming the first one.
func (t *Transcoder) serveStreamingRoute(w http.ResponseWriter, r *http.Request, rt *route, vars map[string]string, method string) {
	if !t.streaming {
		t.writeError(w, http.StatusNotImplemented, "streaming methods require streaming = true on this grpc_transcode location")
		t.report(method, http.StatusNotImplemented)
		return
	}
	// Prefer the generation-scoped snapshot when present so reloads cannot
	// shift an in-flight request to a newer backend set.
	backend, err := t.pool.PickKeyed(r.Context(), t.pool.AffinityKey(r), nil)
	if err != nil {
		code := http.StatusServiceUnavailable
		t.writeError(w, code, "no available gRPC backend: "+err.Error())
		t.report(method, code)
		return
	}
	defer t.pool.Release(backend.Backend)

	conn, err := t.connFor(backend.Identity(), backend.LogicalID())
	if err != nil {
		code := http.StatusBadGateway
		t.writeError(w, code, "grpc backend unreachable: "+err.Error())
		t.report(method, code)
		t.pool.RecordAttempt(backend, upstream.ClassifyAttemptError(err, r.Context(), r.Context()))
		return
	}
	t.serveStreaming(w, r, rt, vars, conn, backend)
}

// serveUnary performs a transcoded unary call, retrying it when the route is
// idempotent and the failure was a failure to reach a backend.
//
// Unary transcoding is the one gRPC surface Jul can retry honestly. The request
// is an in-memory dynamicpb.Message, so replay costs nothing and cannot fail;
// the response is fully unmarshalled before a byte is written, so the retry
// boundary is the whole call rather than a point inside a stream.
func (t *Transcoder) serveUnary(w http.ResponseWriter, r *http.Request, rt *route, vars map[string]string, method string) {
	diagnostic := middleware.GRPCRequestOutcome{Mode: "transcoded", RPC: method, Descriptor: t.descriptorIdentity}
	defer func() { middleware.RecordGRPCOutcome(r.Context(), diagnostic) }()
	req := dynamicpb.NewMessage(rt.method.Input())
	if err := t.buildRequest(req, rt, vars, r); err != nil {
		diagnostic.Outcome = "mapping_rejected"
		code := requestErrorStatus(err)
		t.writeError(w, code, err.Error())
		t.report(method, code)
		return
	}

	var resp *dynamicpb.Message
	rr := t.pool.RetryRequestFor(t.retry, retryableRoute(rt))
	rr.Key = t.pool.AffinityKey(r)
	_, err := t.pool.Do(r.Context(), rr,
		func(ctx context.Context, b upstream.Attempt, n int) upstream.AttemptResult {
			diagnostic.Backend, diagnostic.Outcome, diagnostic.Status = b.Address, "transport_failure", ""
			conn, cerr := t.connFor(b.Identity(), b.LogicalID())
			if cerr != nil {
				t.pool.RecordAttempt(b, upstream.ClassifyAttemptError(cerr, r.Context(), ctx))
				return upstream.AttemptResult{Err: &backendDialError{err: cerr}}
			}
			// A fresh output message per attempt: reusing one would let a
			// partially unmarshalled failed response merge into the next.
			out := dynamicpb.NewMessage(rt.method.Output())
			wire := &grpcWireEvidence{}
			call := context.WithValue(outgoingContext(r.WithContext(ctx)), grpcWireKey{}, wire)
			if ierr := conn.Invoke(call, grpcMethodPath(rt.method), req, out); ierr != nil {
				code := status.Code(ierr)
				switch {
				case ctx.Err() != nil:
					diagnostic.Outcome = "unattributed"
				case wire.trailer.Load() && !wire.details.Load() && applicationOnlyGRPCStatus(code):
					diagnostic.Outcome, diagnostic.Status = "application_status", code.String()
				case wire.trailer.Load() || code != codes.Unavailable:
					diagnostic.Outcome = "unattributed"
				}
				t.pool.RecordAttempt(b, classifyGRPCAttempt(ierr, r.Context(), ctx))
				// Only Unavailable means "this backend could not take the
				// call". Every other code is the application's answer, and
				// asking a different backend the same question would just get
				// the same answer more expensively.
				return upstream.AttemptResult{Err: ierr, Terminal: code != codes.Unavailable}
			}
			t.pool.RecordAttempt(b, upstream.SuccessfulAttempt())
			diagnostic.Outcome, diagnostic.Status = "application_status", codes.OK.String()
			resp = out
			return upstream.AttemptResult{}
		})
	if err != nil {
		if diagnostic.Outcome == "" {
			diagnostic.Outcome = "no_eligible_backend"
		}
		code, msg := unaryErrorResponse(err)
		t.writeError(w, code, msg)
		t.report(method, code)
		return
	}

	body, err := protojson.MarshalOptions{
		UseProtoNames:   t.preserveNames,
		EmitUnpopulated: true,
	}.Marshal(resp)
	if err != nil {
		t.writeError(w, http.StatusInternalServerError, "encode response: "+err.Error())
		t.report(method, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
	t.report(method, http.StatusOK)
}

// retryableRoute applies ADR 0017's idempotency gate for transcoded unary
// calls: the HTTP method is retry-safe, or the method itself declares that
// repeating it is harmless.
//
// The proto annotation is consulted because the HTTP binding alone is too
// coarse. A method mapped to POST purely because it takes a request body may
// still be declared NO_SIDE_EFFECTS, and refusing to retry it would waste the
// author's explicit statement. The default, IDEMPOTENCY_UNKNOWN, is never
// retried: silence is not a promise.
func retryableRoute(rt *route) bool {
	if upstream.RetrySafeMethod(rt.httpMethod) {
		return true
	}
	opts, _ := rt.method.Options().(*descriptorpb.MethodOptions)
	switch opts.GetIdempotencyLevel() {
	case descriptorpb.MethodOptions_NO_SIDE_EFFECTS, descriptorpb.MethodOptions_IDEMPOTENT:
		return true
	default:
		return false
	}
}

// backendDialError marks a failure to establish a connection, which is distinct
// from a gRPC status: nothing was invoked, so it maps to 502 rather than to
// whatever code an absent response would decode as.
type backendDialError struct{ err error }

func (e *backendDialError) Error() string { return e.err.Error() }
func (e *backendDialError) Unwrap() error { return e.err }

// unaryErrorResponse maps a failed call to a client status. Backend supply,
// connection establishment and application errors are three different answers
// and are not collapsed into one.
func unaryErrorResponse(err error) (int, string) {
	var dial *backendDialError
	switch {
	case errors.Is(err, upstream.ErrNoAvailableBackend), errors.Is(err, upstream.ErrBackendAtCapacity):
		return http.StatusServiceUnavailable, "no available gRPC backend: " + err.Error()
	case errors.As(err, &dial):
		return http.StatusBadGateway, "grpc backend unreachable: " + err.Error()
	default:
		return httpStatusFromCode(status.Code(err)), status.Convert(err).Message()
	}
}

// match returns the first route whose HTTP method and path template match the
// request, along with the captured path variables.
func (t *Transcoder) match(httpMethod, path string) (*route, map[string]string) {
	for _, rt := range t.routes {
		if rt.httpMethod != httpMethod {
			continue
		}
		if vars, ok := rt.template.match(path); ok {
			return rt, vars
		}
	}
	return nil, nil
}

// buildRequest populates a dynamic request message from the HTTP request: the
// JSON body (per the binding's body mapping), then path variables (which
// override the body), then query parameters (when the body is not the whole
// message).
func (t *Transcoder) buildRequest(msg *dynamicpb.Message, rt *route, vars map[string]string, r *http.Request) error {
	switch rt.body {
	case "":
		// No body mapping.
	case "*":
		body, err := readBody(r, t.maxMsg)
		if err != nil {
			return err
		}
		if len(body) > 0 {
			if err := protojson.Unmarshal(body, msg); err != nil {
				return fmt.Errorf("decode JSON body: %w", err)
			}
		}
	default:
		body, err := readBody(r, t.maxMsg)
		if err != nil {
			return err
		}
		if len(body) > 0 {
			sub, err := mutableMessageField(msg, rt.body)
			if err != nil {
				return err
			}
			if err := protojson.Unmarshal(body, sub); err != nil {
				return fmt.Errorf("decode JSON body into %q: %w", rt.body, err)
			}
		}
	}

	for field, value := range vars {
		if err := setFieldByPath(msg.ProtoReflect(), strings.Split(field, "."), value); err != nil {
			return fmt.Errorf("path variable %q: %w", field, err)
		}
	}

	if rt.body != "*" {
		if err := validateTranscodeQuery(r.URL.RawQuery); err != nil {
			return err
		}
		for key, values := range r.URL.Query() {
			if _, captured := vars[key]; captured {
				continue
			}
			path := strings.Split(key, ".")
			for _, v := range values {
				// Query parameters that don't map to a field are ignored for
				// leniency rather than failing the request.
				if err := setFieldByPath(msg.ProtoReflect(), path, v); err != nil {
					break
				}
			}
		}
	}
	return nil
}

// net/url allocates a map and value slice for each decoded query pair. Reject
// oversized queries before that allocation on public transcoding routes.
func validateTranscodeQuery(raw string) error {
	if len(raw) > 64<<10 || strings.Count(raw, "&") >= 1024 {
		return fmt.Errorf("transcoding query exceeds 64 KiB or 1024 pairs")
	}
	return nil
}

func readBody(r *http.Request, limit int) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	// Read one byte past the limit so an oversize body is rejected (413) rather
	// than silently truncated into a malformed, partially decoded message.
	body, err := io.ReadAll(io.LimitReader(r.Body, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("read request body: %w", err)
	}
	if len(body) > limit {
		return nil, errBodyTooLarge
	}
	return body, nil
}

// errBodyTooLarge marks a request body that exceeds the transcoder's per-message
// limit so callers can map it to 413 Request Entity Too Large.
var errBodyTooLarge = errors.New("request body exceeds max_message_size")

// requestErrorStatus maps a request-construction error to an HTTP status: an
// oversize body is 413, anything else is a 400 decode/validation error.
func requestErrorStatus(err error) int {
	if errors.Is(err, errBodyTooLarge) {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}

// mutableMessageField returns the singular message field named name as a
// proto.Message ready for protojson decoding.
func mutableMessageField(msg *dynamicpb.Message, name string) (proto.Message, error) {
	m := msg.ProtoReflect()
	fd := m.Descriptor().Fields().ByName(protoreflect.Name(name))
	if fd == nil {
		return nil, fmt.Errorf("body field %q not found in %s", name, m.Descriptor().FullName())
	}
	if fd.IsList() || fd.IsMap() || fd.Message() == nil {
		return nil, fmt.Errorf("body field %q must be a singular message", name)
	}
	return m.Mutable(fd).Message().Interface(), nil
}

// setFieldByPath sets a scalar (or appends to a repeated scalar) at the given
// proto field path, descending into singular message fields and converting the
// string value to the leaf field's type.
func setFieldByPath(m protoreflect.Message, path []string, value string) error {
	for i := 0; i < len(path)-1; i++ {
		fd := m.Descriptor().Fields().ByName(protoreflect.Name(path[i]))
		if fd == nil {
			return fmt.Errorf("unknown field %q", path[i])
		}
		if fd.IsList() || fd.IsMap() || fd.Message() == nil {
			return fmt.Errorf("field %q is not a singular message", path[i])
		}
		m = m.Mutable(fd).Message()
	}
	leaf := path[len(path)-1]
	fd := m.Descriptor().Fields().ByName(protoreflect.Name(leaf))
	if fd == nil {
		return fmt.Errorf("unknown field %q", leaf)
	}
	if fd.IsMap() {
		return fmt.Errorf("field %q is a map and cannot be set from a path or query", leaf)
	}
	v, err := parseScalar(fd, value)
	if err != nil {
		return err
	}
	if fd.IsList() {
		m.Mutable(fd).List().Append(v)
		return nil
	}
	m.Set(fd, v)
	return nil
}

// parseScalar converts a string to a protoreflect.Value for a scalar (or enum)
// field.
func parseScalar(fd protoreflect.FieldDescriptor, s string) (protoreflect.Value, error) {
	switch fd.Kind() {
	case protoreflect.BoolKind:
		b, err := strconv.ParseBool(s)
		if err != nil {
			return protoreflect.Value{}, fmt.Errorf("invalid bool %q", s)
		}
		return protoreflect.ValueOfBool(b), nil
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		n, err := strconv.ParseInt(s, 10, 32)
		if err != nil {
			return protoreflect.Value{}, fmt.Errorf("invalid int32 %q", s)
		}
		return protoreflect.ValueOfInt32(int32(n)), nil
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return protoreflect.Value{}, fmt.Errorf("invalid int64 %q", s)
		}
		return protoreflect.ValueOfInt64(n), nil
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		n, err := strconv.ParseUint(s, 10, 32)
		if err != nil {
			return protoreflect.Value{}, fmt.Errorf("invalid uint32 %q", s)
		}
		return protoreflect.ValueOfUint32(uint32(n)), nil
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return protoreflect.Value{}, fmt.Errorf("invalid uint64 %q", s)
		}
		return protoreflect.ValueOfUint64(n), nil
	case protoreflect.FloatKind:
		f, err := strconv.ParseFloat(s, 32)
		if err != nil {
			return protoreflect.Value{}, fmt.Errorf("invalid float %q", s)
		}
		return protoreflect.ValueOfFloat32(float32(f)), nil
	case protoreflect.DoubleKind:
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return protoreflect.Value{}, fmt.Errorf("invalid double %q", s)
		}
		return protoreflect.ValueOfFloat64(f), nil
	case protoreflect.StringKind:
		return protoreflect.ValueOfString(s), nil
	case protoreflect.BytesKind:
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return protoreflect.Value{}, fmt.Errorf("invalid base64 bytes %q", s)
		}
		return protoreflect.ValueOfBytes(b), nil
	case protoreflect.EnumKind:
		if ev := fd.Enum().Values().ByName(protoreflect.Name(s)); ev != nil {
			return protoreflect.ValueOfEnum(ev.Number()), nil
		}
		n, err := strconv.ParseInt(s, 10, 32)
		if err != nil {
			return protoreflect.Value{}, fmt.Errorf("invalid enum value %q", s)
		}
		return protoreflect.ValueOfEnum(protoreflect.EnumNumber(n)), nil
	default:
		return protoreflect.Value{}, fmt.Errorf("unsupported field kind %v for path/query mapping", fd.Kind())
	}
}

// outgoingContext forwards a small set of request headers to the gRPC backend as
// metadata, preserving the request deadline already present on the context.
// The Authorization header and any "Grpc-Metadata-<key>" headers are mapped to
// gRPC metadata (the latter following the grpc-gateway convention).
func outgoingContext(r *http.Request) context.Context {
	md := metadata.MD{}
	if a := r.Header.Get("Authorization"); a != "" {
		md.Set("authorization", a)
	}
	for key, values := range r.Header {
		rest, ok := cutPrefixFold(key, "Grpc-Metadata-")
		if !ok || rest == "" {
			continue
		}
		if strings.EqualFold(rest, "authorization") || strings.HasPrefix(strings.ToLower(rest), "grpc-") {
			// Authorization has exactly one forwarding channel. Letting an
			// arbitrary metadata header append a second value makes the
			// backend's choice of identity dependent on its parser. grpc-*
			// metadata is reserved for transport status and deadlines.
			continue
		}
		md.Append(strings.ToLower(rest), values...)
	}
	if len(md) == 0 {
		return r.Context()
	}
	return metadata.NewOutgoingContext(r.Context(), md)
}

// cutPrefixFold reports whether s starts with prefix (case-insensitively) and
// returns the remainder. It avoids allocating a lower-cased copy of s.
func cutPrefixFold(s, prefix string) (string, bool) {
	if len(s) < len(prefix) {
		return "", false
	}
	if !strings.EqualFold(s[:len(prefix)], prefix) {
		return "", false
	}
	return s[len(prefix):], true
}

// grpcMethodPath builds the "/package.Service/Method" path for a unary call.
func grpcMethodPath(md protoreflect.MethodDescriptor) string {
	return "/" + string(md.Parent().FullName()) + "/" + string(md.Name())
}

func (t *Transcoder) report(method string, code int) {
	if t.onResult != nil {
		t.onResult(method, strconv.Itoa(code))
	}
}

// writeError renders an RFC 7807-style problem document.
func (t *Transcoder) writeError(w http.ResponseWriter, code int, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": code,
		"title":  http.StatusText(code),
		"detail": detail,
	})
}

// httpStatusFromCode maps a gRPC status code to an HTTP status, following the
// standard transcoding conventions.
func httpStatusFromCode(c codes.Code) int {
	switch c {
	case codes.OK:
		return http.StatusOK
	case codes.Canceled:
		return 499 // client closed request
	case codes.InvalidArgument, codes.FailedPrecondition, codes.OutOfRange:
		return http.StatusBadRequest
	case codes.DeadlineExceeded:
		return http.StatusGatewayTimeout
	case codes.NotFound:
		return http.StatusNotFound
	case codes.AlreadyExists, codes.Aborted:
		return http.StatusConflict
	case codes.PermissionDenied:
		return http.StatusForbidden
	case codes.Unauthenticated:
		return http.StatusUnauthorized
	case codes.ResourceExhausted:
		return http.StatusTooManyRequests
	case codes.Unimplemented:
		return http.StatusNotImplemented
	case codes.Unavailable:
		return http.StatusServiceUnavailable
	case codes.Unknown, codes.Internal, codes.DataLoss:
		return http.StatusInternalServerError
	default:
		return http.StatusInternalServerError
	}
}

// isBackendFailure checks if a gRPC status code indicates a backend failure
// that should be recorded by the pool's passive health mechanism.
func isBackendFailure(c codes.Code) bool {
	switch c {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Internal, codes.Unknown, codes.DataLoss:
		return true
	}
	return false
}
