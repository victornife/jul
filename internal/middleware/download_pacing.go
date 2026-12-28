// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package middleware

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"jul/internal/downloadbudget"
	"jul/internal/reqdeadline"
	"jul/internal/respwriter"
	"jul/internal/websocketx"
)

// RefuseNamedPacingRequest writes a bodyless named-policy refusal without
// dispatching the action or triggering a read of the request body.
func RefuseNamedPacingRequest(w http.ResponseWriter, r *http.Request, log *slog.Logger, status int, direction, pool, allow string, observe func(string)) {
	reason := "unsupported_request"
	if status == http.StatusMethodNotAllowed {
		w.Header().Set("Allow", allow)
		reason = "unsupported_method"
	}
	SetPacingReason(r.Context(), direction+"_"+reason)
	SetPacingRouteBinding(r.Context(), direction, pool)
	if err := BoundPacingRefusalCleanup(w, r); err != nil {
		if log != nil {
			log.Error("named pacing could not bound request cleanup", "error", err)
		}
		panic(http.ErrAbortHandler)
	}
	if observe != nil {
		observe(reason)
	}
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(status)
}

// DownloadPacingOptions describes ownership of the response write deadline.
// WriteTimeout and WaitTimeout must be positive. WaitTimeout bounds each
// individual wait for a budget grant; WriteTimeout bounds wrapped I/O
// operations. No-body status writes and flushes pass through without that
// additional deadline to preserve the underlying no-body behavior.
// AbsoluteDeadline must be the deadline already installed by the caller (zero
// only if there is none). It remains a ceiling
// on deadlines set through the wrapped writer. All subsequent deadline changes
// must use that writer's ResponseController, not an independently held writer.
// In particular, respwriter.WithSendTimeout underneath this middleware rewrites
// deadlines during I/O and requires integration with a single deadline owner.
type DownloadPacingOptions struct {
	WriteTimeout     time.Duration
	WaitTimeout      time.Duration
	AbsoluteDeadline time.Time
	// PostAdmissionTimeout bounds the pre-dispatch credit probe for opted-in
	// POST proxies. Zero leaves admission to the caller.
	PostAdmissionTimeout time.Duration
	// RouteGETAdmission defers GET transfer admission to the matched action.
	// The route chain must call AdmitDownloadGET after its security checks.
	RouteGETAdmission bool
	// A retained selection may be refused for lack of capacity. Defer this
	// refusal to admission so route authentication and inspection still run.
	SelectionAdmissionError error
	ReleaseSelectedBudget   func()
	// ConfiguredBurstFloor means every serving policy and reload validates
	// both tiers against MaxChunk, so no per-request burst lease is needed.
	ConfiguredBurstFloor   bool
	OnPostAdmissionRefusal func(reason string)
	OnFailure              func(reason, phase string)
	OnRefusalError         func(error)
	// PreserveServerDeadline avoids replacing an opaque server-owned deadline
	// during successful operations. It requires a verified underlying writer
	// that supports per-stream write deadlines and reports deadline errors.
	PreserveServerDeadline bool
	// OnSelection is required and must be concurrency-safe. It runs once per
	// request before any writer wrapping, and must not mutate the request.
	OnSelection func(DownloadPacingSelection)
	// RouteEligible identifies an eligible route using the router's
	// authoritative selection, not client-controlled request headers. When
	// set, an eligible request that cannot safely be paced is rejected rather
	// than passed through unpaced. The callback must be concurrency-safe and
	// must not mutate the request. Nil retains the experimental selection.
	RouteEligible func(*http.Request) bool
	// RouteSupported must be paired with RouteEligible. It rejects an eligible
	// route whose handlers, plugins, or transforms do not satisfy the writer
	// contract for body-bearing requests; it must use the same authoritative
	// routing snapshot, be concurrency-safe, and not mutate the request.
	// Absence of plugins alone does not establish handler or transform
	// compatibility.
	RouteSupported func(*http.Request) bool
	// AllowHTTP1WebSocket permits an HTTP/1 WebSocket handshake through the
	// paced writer. A rejected handshake remains paced; a successful hijack
	// transfers the connection outside the body budget.
	AllowHTTP1WebSocket bool
	// AllowExtendedWebSocket identifies proxy routes that support an extended
	// CONNECT handshake. The handler must signal acceptance after flushing the
	// 200 response; only subsequent tunnel bytes bypass the budget.
	AllowExtendedWebSocket func(*http.Request) bool
	// HTTP3Eligible explicitly opts in requests from the pinned quic-go
	// HTTP/3 server. It must use authoritative route information to exclude
	// gRPC, unsupported tunnels, stream takeover, and incompatible handlers.
	// It must be concurrency-safe and must not mutate the request. Nil keeps
	// HTTP/3 disabled; a false result bypasses pacing for that request.
	HTTP3Eligible func(*http.Request) bool
	// HTTP3Contract is required whenever HTTP3Eligible is set.
	HTTP3Contract *DownloadPacingHTTP3Contract
}

// DownloadPacingHTTP3Contract is the caller's assertion that pacing is
// immediately outside compression and every response policy runs before it.
// Between pacing and the pinned quic-go HTTP/3 writer there must be at least
// one middleware.Recorder and only those recorders; no wrapper may mutate
// headers, transform or inject body bytes, or commit independently. Routes
// must never return 101 or take over the stream, except an explicitly permitted
// extended WebSocket whose handler signals the successful transition.
// ConfiguredBurst must be the actual configured budget burst, at least 4096,
// on construction and reload. The caller must enforce this relationship; this
// assertion is not a runtime verification of the chain.
type DownloadPacingHTTP3Contract struct {
	ConfiguredBurst int64
}

const (
	pacingHTTP3BufferSize         int64 = 4096
	pacingHTTP1DuplexWriteTimeout       = 30 * time.Second
)

// ErrDownloadPacingWaitTimeout distinguishes grant exhaustion from I/O timeouts.
var ErrDownloadPacingWaitTimeout = errors.New("download pacing: grant wait timed out")

var errDownloadPolicyWait = errors.New("download pacing: local policy response grant wait timed out")

// DownloadPacingSelection describes eligibility, not bytes actually written.
type DownloadPacingSelection uint8

const (
	DownloadPacingSelected DownloadPacingSelection = iota
	DownloadPacingBypassedExpect
	DownloadPacingBypassedRequestBody
	// The protocol did not expose the framing required for safe selection.
	DownloadPacingBypassedUnverifiedFraming
	DownloadPacingBypassedUpgrade
	DownloadPacingBypassedGRPC
	DownloadPacingBypassedScope
	DownloadPacingBypassedHEAD
	DownloadPacingRejectedUnsupportedDeadline
	DownloadPacingRejectedUnavailableBudget
	DownloadPacingRejectedUnsupportedRequest
	DownloadPacingRejectedUnsupportedRoute
)

// DownloadPacing returns middleware for accounting response body
// bytes accepted by the underlying writer, not a wire-emission guarantee.
// It must be outside compression so encoder finalization is also accounted
// for and observed before this middleware completes. Its underlying writer
// must implement working write deadlines; unsupported deadlines fail closed.
// Flush also requires an error-reporting FlushError on the first flush-capable
// underlying writer; a void-only Flusher cannot report a failed stream.
// HTTP/1 ordinarily requires a bodyless request because net/http may drain an
// unread request body while writing the response. Explicitly eligible HTTP/1.1
// POST bodies use full duplex and close the connection unless request EOF is
// known before response commitment. HTTP/2 supports request bodies: Go's HTTP/2
// server writes responses independently of request-body reads.
// HTTP/3 is disabled unless HTTP3Eligible opts in a verified ordinary route;
// its pinned quic-go server also writes independently of request-body reads.
// HEAD bypasses the wrapper because an HTTP server sends no response body.
// Without RouteEligible, visible Expect headers, upgrades, gRPC Content-Types
// and ambiguous framing bypass pacing. With RouteEligible, those requests are
// rejected on an eligible route, except HEAD requests without an upgrade and
// bodyless HTTP/1 WebSocket and explicitly permitted extended CONNECT
// handshakes. A successful hijack or signaled extended tunnel leaves the body
// budget; an ordinary refusal remains paced. Go's
// HTTP/2 server consumes Expect: 100-continue before the handler sees it, so
// those requests can be selected. Integrators must exclude gRPC routes even
// for missing or malformed Content-Types; headers cannot identify such routes.
// Selection must run on the original server request, before any middleware can
// change its body or framing. HTTP/2 selection assumes Go's net/http server.
// HTTP/3 selection relies on quic-go v0.66.0's independent stream-read and
// stream-write behavior, not on request-body identity.
// The underlying Header map and trailer behavior are unchanged. Explicit
// final statuses are forwarded immediately; failure before any final header
// can produce 503, while failure after commitment aborts the stream.
// Implicit writes are forwarded only after acquiring a grant, so the first
// grant can fail before the server chooses its implicit status.
// HTTP/3 additionally requires HTTP3Contract. It preserves quic-go v0.66.0's
// first 4096-byte serialization boundary and caches its Content-Length check.
// The caller must enforce the contract across every listener and reload; it
// cannot be verified solely from an http.ResponseWriter.
// quic-go may serialize late mutations of the shared header map after
// WriteHeader, including a cookie removed by ResponsePolicy; pacing preserves
// that existing unpaced behavior rather than enforcing a new header policy.
// Count selection separately from bytes actually shaped; hijacks and empty
// responses may emit no budgeted bytes.
// An arbitrary wrapper can advertise FlushError while suppressing errors;
// HTTP/1 POST body handling leaves a bounded deadline installed for server-owned
// post-handler finalization, including buffered bytes and trailers.
// HTTP/1 whole-write Content-Length checks assume Go's net/http server and
// a transparent writer chain below pacing. HTTP/2 writes with Content-Length
// stay atomic. The request carries a MaxChunk write limit for cooperating
// buffered producers; unframed buffered writes may split at the same boundary.
// Bypassed requests retain all existing downstream behavior, including any
// compression/Expect interaction.
// Hijack requires a deadline-aware writer whose successful hijack clears the
// temporary deadline, as Go's HTTP/1 server does. After takeover, a connection
// is outside the budget. As with net/http writers, the wrapped writer must not
// be used concurrently or after ServeHTTP returns.
func DownloadPacing(budget downloadbudget.PacingBudget, opts DownloadPacingOptions) (Middleware, error) {
	if budget == nil || opts.WriteTimeout <= 0 || opts.WaitTimeout <= 0 || opts.OnSelection == nil {
		return nil, downloadbudget.ErrInvalid
	}
	if (opts.HTTP3Eligible == nil) != (opts.HTTP3Contract == nil) ||
		(opts.RouteEligible == nil) != (opts.RouteSupported == nil) ||
		(opts.HTTP3Contract != nil && (opts.HTTP3Contract.ConfiguredBurst < pacingHTTP3BufferSize ||
			opts.HTTP3Contract.ConfiguredBurst > downloadbudget.MaxBurst)) {
		return nil, downloadbudget.ErrInvalid
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			selection := DownloadPacingBypassedScope
			var h1BodyOwner *reqdeadline.Owner
			if opts.RouteEligible == nil || opts.RouteEligible(r) {
				allowExtended := opts.AllowExtendedWebSocket != nil && opts.AllowExtendedWebSocket(r) && websocketx.ValidExtendedRequest(r)
				allowH1PostBody := opts.RouteEligible != nil && r.Method == http.MethodPost && pacingHTTP1PostBodySupported(r)
				selection = downloadPacingSelectionWithWebSocket(r, opts.HTTP3Eligible, opts.AllowHTTP1WebSocket, allowExtended, allowH1PostBody)
				if opts.RouteEligible != nil && !pacingKnownProtocol(r) && !allowExtended {
					opts.OnSelection(DownloadPacingRejectedUnsupportedRequest)
					refuseDownloadPacingRequest(w, r, opts)
					return
				}
				if opts.RouteEligible != nil && r.Method == http.MethodHead && !pacingUpgradeRequest(r) {
					selection = DownloadPacingBypassedHEAD
				}
				if opts.RouteEligible != nil && selection != DownloadPacingSelected && selection != DownloadPacingBypassedHEAD {
					opts.OnSelection(DownloadPacingRejectedUnsupportedRequest)
					refuseDownloadPacingRequest(w, r, opts)
					return
				}
				if selection == DownloadPacingSelected && opts.RouteSupported != nil && !opts.RouteSupported(r) {
					opts.OnSelection(DownloadPacingRejectedUnsupportedRoute)
					refuseDownloadPacingRequest(w, r, opts)
					return
				}
				if selection == DownloadPacingSelected && allowH1PostBody {
					h1BodyOwner = reqdeadline.From(r.Context())
					if h1BodyOwner == nil {
						h1BodyOwner = reqdeadline.NewForRequest(w, r)
						defer h1BodyOwner.End()
					}
					if !h1BodyOwner.Supported() {
						opts.OnSelection(DownloadPacingRejectedUnsupportedDeadline)
						refuseDownloadPacingRequest(w, r, opts)
						return
					}
					if err := http.NewResponseController(w).EnableFullDuplex(); err != nil {
						opts.OnSelection(DownloadPacingRejectedUnsupportedRequest)
						if opts.OnRefusalError != nil {
							opts.OnRefusalError(fmt.Errorf("enable HTTP/1 full duplex: %w", err))
						}
						refuseDownloadPacingRequest(w, r, opts)
						return
					}
				}
			}
			if selection == DownloadPacingSelected && opts.PreserveServerDeadline && !pacingCanSetWriteDeadline(w) {
				opts.OnSelection(DownloadPacingRejectedUnsupportedDeadline)
				refuseDownloadPacingRequest(w, r, opts)
				return
			}
			var slot downloadbudget.PacingTransferSlot
			defer func() {
				if slot != nil {
					slot.Release()
				}
			}()
			trackedSelection, hasTrackedSelection := downloadbudget.SelectionFromContext(r.Context())
			reserve := selection == DownloadPacingSelected && hasTrackedSelection && trackedSelection.Pacer != nil
			if _, flat := budget.(*downloadbudget.Budget); flat {
				reserve = false
			}
			deferGETAdmission := reserve && opts.RouteGETAdmission && r.Method == http.MethodGet
			if reserve {
				if trackedSelection.Lease != nil && !opts.RouteGETAdmission {
					if err := trackedSelection.Lease.Begin(); err != nil {
						opts.OnSelection(DownloadPacingRejectedUnavailableBudget)
						refuseDownloadPacingRequest(w, r, opts)
						return
					}
					defer trackedSelection.Lease.Done()
				}
				if !deferGETAdmission && (r.Method != http.MethodPost || opts.PostAdmissionTimeout <= 0) {
					var err error
					slot, err = budget.PacingReserveTransfer()
					if err != nil {
						opts.OnSelection(DownloadPacingRejectedUnavailableBudget)
						writeDownloadAdmissionRefusal(w, r, budget, opts, err)
						return
					}
					if trackedSelection.Lease != nil && !opts.RouteGETAdmission {
						trackedSelection.Lease.Done()
					}
				}
			}
			if !opts.ConfiguredBurstFloor && selection == DownloadPacingSelected && (r.ProtoMajor == 2 || r.ProtoMajor == 3) {
				minimum := downloadbudget.MaxChunk
				if r.ProtoMajor == 3 {
					minimum = pacingHTTP3BufferSize
				}
				// A closed budget cannot be reconfigured; let the writer
				// preserve its existing pre/post-commit error semantics.
				lease, err := budget.PacingProtectMinimumBurst(minimum)
				if err != nil && !errors.Is(err, downloadbudget.ErrClosed) {
					opts.OnSelection(DownloadPacingRejectedUnavailableBudget)
					refuseDownloadPacingRequest(w, r, opts)
					return
				}
				if lease != nil {
					defer lease.Release()
				}
			}
			opts.OnSelection(selection)
			if selection != DownloadPacingSelected {
				next.ServeHTTP(w, r)
				return
			}
			serverHeaders := w.Header().Clone()
			pw := &downloadPacingWriter{
				ResponseWriter: w, ctx: r.Context(), budget: budget, slot: slot, opts: opts,
				reserveTransfer: reserve && !deferGETAdmission, beforeGETAdmission: deferGETAdmission,
				beforePostProbe: reserve && r.Method == http.MethodPost && opts.PostAdmissionTimeout > 0,
				releaseBudget:   opts.ReleaseSelectedBudget, unbudgetedRefusal: opts.SelectionAdmissionError != nil,
				controller: http.NewResponseController(w), h3: r.ProtoMajor == 3,
				h1: r.ProtoMajor == 1, h2: r.ProtoMajor == 2, h1Length: -1, h2Length: -1, h3Length: -1,
			}
			slot = nil
			defer func() {
				pw.releaseTransferSlot()
				if pw.releaseBudget != nil {
					pw.releaseBudget()
				}
			}()
			if h1BodyOwner != nil {
				pw.h1BodyStop = &pacingHTTP1BodyStop{owner: h1BodyOwner}
				pw.opts.WriteTimeout = min(pw.opts.WriteTimeout, pacingHTTP1DuplexWriteTimeout)
			}
			if h1BodyOwner != nil {
				defer pw.stopHTTP1RequestBody()
			}
			defer pw.recordFailure()
			absolute := opts.AbsoluteDeadline
			if opts.PreserveServerDeadline {
				if deadline, ok := respwriter.RequestWriteDeadline(r); ok {
					absolute = earlierPacingDeadline(absolute, deadline)
				}
			}
			pw.deadlines = newPacingDeadlines(pw.ctx, pw.controller, absolute, opts.PreserveServerDeadline)
			defer pw.deadlines.close()
			if h1BodyOwner != nil {
				defer func() {
					pw.boundHTTP1Finalization()
					if pw.hijacked {
						return
					}
					respwriter.ObserveHTTP1Finalization(r, func(err error) {
						if err != nil && pw.err == nil {
							// net/http cancels the request before its final flush.
							// That cancellation is not the cause of a socket failure.
							pw.recordFailureWithError(err, nil)
						}
					})
				}()
			}
			if r.Method == http.MethodPost && (opts.PostAdmissionTimeout > 0 || h1BodyOwner != nil) {
				r = r.WithContext(context.WithValue(r.Context(), pacingPostAdmissionKey{}, pw))
			}
			_, trackedGETStart := r.Context().Value(pacingGETStartKey{}).(pacingGETStart)
			if deferGETAdmission || trackedGETStart {
				r = r.WithContext(context.WithValue(r.Context(), pacingGETAdmissionKey{}, pw))
			}
			r = respwriter.WithSendTimeoutWait(r, func(timeout time.Duration, absolute time.Time) {
				pw.deadlines.capAbsolute(absolute)
				if pw.h1 {
					pw.sendTimeout = timeout
				}
			})
			if pw.h2 {
				r = respwriter.WithWriteChunkLimit(r, int(downloadbudget.MaxChunk))
			}
			if websocketx.ValidExtendedRequest(r) && opts.AllowExtendedWebSocket != nil && opts.AllowExtendedWebSocket(r) {
				r = respwriter.WithResponseTunnel(r, func() bool {
					if pw.err != nil || pw.status != http.StatusOK || !pw.committed {
						return false
					}
					pw.tunnel = true
					pw.releaseTransferSlot()
					return true
				})
			}
			next.ServeHTTP(pw.writer(), r)
			if pw.hijacked {
				return
			}
			if pw.err != nil {
				if pw.committed || pw.interimUncertain {
					panic(http.ErrAbortHandler)
				}
				clear(w.Header())
				for key, values := range serverHeaders {
					w.Header()[key] = values
				}
				pw.closeHTTP1AfterResponse()
				writePacingRefusal(w)
				return
			}
		})
	}, nil
}

func refuseDownloadPacingRequest(w http.ResponseWriter, r *http.Request, opts DownloadPacingOptions) {
	if err := BoundPacingRefusalCleanup(w, r); err != nil {
		SetPacingReason(r.Context(), "download_unsupported_deadline")
		if opts.OnRefusalError != nil {
			opts.OnRefusalError(err)
		}
		panic(http.ErrAbortHandler)
	}
	writePacingRefusal(w)
}

// BoundPacingRefusalCleanup stops HTTP/1 request-body cleanup from waiting for
// a client that continues to send after a pacing refusal.
func BoundPacingRefusalCleanup(w http.ResponseWriter, r *http.Request) error {
	// Middleware can wrap http.NoBody. Use the HTTP/1 framing, not the
	// reader's identity, to avoid interrupting a bodyless request.
	if r.ProtoMajor != 1 ||
		(r.ContentLength == 0 && len(r.TransferEncoding) == 0) {
		return nil
	}
	w.Header().Set("Connection", "close")
	owner := reqdeadline.From(r.Context())
	if owner == nil {
		owner = reqdeadline.NewForRequest(w, r)
		defer owner.End()
	}
	return owner.AbortForConnectionClose()
}

// NamedPacingModeUnsupported excludes tunnels and gRPC from named budgets.
func NamedPacingModeUnsupported(r *http.Request) bool {
	return !pacingKnownProtocol(r) || pacingUpgradeRequest(r) || unsupportedUpload(r)
}

// NamedDownloadFramingUnsupported identifies framing refusals that a named
// route must send after its own header-phase policies.
func NamedDownloadFramingUnsupported(r *http.Request) bool {
	if r.Method == http.MethodHead {
		if r.ContentLength > 0 || len(r.TransferEncoding) != 0 || (r.ProtoMajor == 2 && r.ContentLength < 0) {
			return true
		}
		// HEAD bypasses response pacing, not the request-framing checks.
		head := *r
		head.Method = http.MethodGet
		r = &head
	}
	allowPost := r.Method == http.MethodPost && pacingHTTP1PostBodySupported(r)
	switch downloadPacingSelectionWithWebSocket(r, func(*http.Request) bool { return true }, false, false, allowPost) {
	case DownloadPacingBypassedExpect, DownloadPacingBypassedRequestBody, DownloadPacingBypassedUnverifiedFraming:
		return true
	default:
		return false
	}
}

func pacingGRPCRequest(r *http.Request) bool {
	for key, values := range r.Header {
		if !strings.EqualFold(key, "Content-Type") {
			continue
		}
		for _, value := range values {
			for _, item := range strings.Split(value, ",") {
				mediaType, _, _ := strings.Cut(item, ";")
				if strings.HasPrefix(strings.ToLower(strings.TrimSpace(mediaType)), "application/grpc") {
					return true
				}
			}
		}
	}
	return false
}

type pacingPostAdmissionKey struct{}
type pacingGETAdmissionKey struct{}
type pacingGETCaptureKey struct{}
type pacingGETStartKey struct{}

type pacingGETStart struct {
	lease  *downloadbudget.UnpacedLease
	refuse func(http.ResponseWriter, *http.Request, error)
}

type pacingGETCapture struct {
	writer  http.ResponseWriter
	request *http.Request
	refused bool
}

func WithDownloadGETStart(ctx context.Context, lease *downloadbudget.UnpacedLease, refuse func(http.ResponseWriter, *http.Request, error)) context.Context {
	return context.WithValue(ctx, pacingGETStartKey{}, pacingGETStart{lease: lease, refuse: refuse})
}

// BeginDownloadGET checks a scoped lease at the point a GET can do serving
// work, not while it is queued, matching a route, or running header policies.
func BeginDownloadGET(w http.ResponseWriter, r *http.Request) bool {
	if start, ok := r.Context().Value(pacingGETStartKey{}).(pacingGETStart); ok {
		if err := start.lease.Begin(); err != nil {
			if pw, _ := r.Context().Value(pacingGETAdmissionKey{}).(*downloadPacingWriter); pw != nil {
				pw.unbudgetedRefusal = true
			}
			w, r = downloadGETRefusalTarget(w, r)
			start.refuse(w, r, err)
			return false
		}
	}
	return true
}

// BeginDownloadDeliveryGET records local delivery when a scoped lease refuses
// the request before the router reaches transfer admission.
func BeginDownloadDeliveryGET(w http.ResponseWriter, r *http.Request) bool {
	if BeginDownloadGET(w, r) {
		return true
	}
	markDownloadDeliveryRefusal(r)
	return false
}

func downloadGETRefusalTarget(w http.ResponseWriter, r *http.Request) (http.ResponseWriter, *http.Request) {
	if capture, _ := r.Context().Value(pacingGETCaptureKey{}).(*pacingGETCapture); capture != nil {
		capture.refused = true
		return capture.writer, capture.request
	}
	return w, r
}

// AdmitDownloadGET reserves the transfer before origin dispatch or cached response delivery.
func AdmitDownloadGET(w http.ResponseWriter, r *http.Request) bool {
	if !BeginDownloadGET(w, r) {
		return false
	}
	pw, ok := r.Context().Value(pacingGETAdmissionKey{}).(*downloadPacingWriter)
	if !ok || pw == nil || !pw.beforeGETAdmission {
		return true
	}
	pw.reserveTransfer = true
	if err := pw.ensureTransferSlot(); err != nil {
		pw.reserveTransfer = false
		pw.unbudgetedRefusal = true
		w, r = downloadGETRefusalTarget(w, r)
		ClearUpstreamResponder(r.Context())
		writeDownloadAdmissionRefusal(w, r, pw.budget, pw.opts, err)
		return false
	}
	pw.beforeGETAdmission = false
	if pw.releaseBudget != nil {
		pw.releaseBudget()
		pw.releaseBudget = nil
	}
	return true
}

// AdmitDownloadDeliveryGET records local or cached delivery as the refusal checkpoint.
func AdmitDownloadDeliveryGET(w http.ResponseWriter, r *http.Request) bool {
	if AdmitDownloadGET(w, r) {
		return true
	}
	markDownloadDeliveryRefusal(r)
	return false
}

func markDownloadDeliveryRefusal(r *http.Request) {
	if scope := requestScopeFrom(r.Context()); scope != nil {
		scope.downloadDeliveryRefusal.Store(true)
	}
}

// DownloadGETCapture shares one admission between a synchronous cache fetch
// and its delivery. A pacing refusal goes to the client, not into the cache.
func DownloadGETCapture(w http.ResponseWriter, request, fetch *http.Request) (*http.Request, func() bool) {
	pw, _ := request.Context().Value(pacingGETAdmissionKey{}).(*downloadPacingWriter)
	start, tracked := request.Context().Value(pacingGETStartKey{}).(pacingGETStart)
	if (pw == nil || !pw.beforeGETAdmission) && !tracked {
		return fetch, func() bool { return false }
	}
	capture := &pacingGETCapture{writer: w, request: request}
	ctx := context.WithValue(fetch.Context(), pacingGETCaptureKey{}, capture)
	if pw != nil {
		ctx = context.WithValue(ctx, pacingGETAdmissionKey{}, pw)
	}
	if tracked {
		ctx = context.WithValue(ctx, pacingGETStartKey{}, start)
	}
	return fetch.WithContext(ctx), func() bool { return capture.refused }
}

// DownloadPacingPostSelected reports whether this request uses the POST
// response pacing path, including its body-cleanup behavior.
func DownloadPacingPostSelected(ctx context.Context) bool {
	_, ok := ctx.Value(pacingPostAdmissionKey{}).(*downloadPacingWriter)
	return ok
}

// AdmitDownloadPacing performs the bounded POST credit probe after the
// caller's security and upstream admission checks, but before dispatch.
func AdmitDownloadPacing(w http.ResponseWriter, r *http.Request) bool {
	pw, ok := r.Context().Value(pacingPostAdmissionKey{}).(*downloadPacingWriter)
	if !ok || pw.opts.PostAdmissionTimeout <= 0 {
		return true
	}
	pw.beforePostProbe = false
	ctx, cancel := context.WithTimeout(r.Context(), pw.opts.PostAdmissionTimeout)
	grant, err := pw.acquire(ctx, 1)
	if grant != nil {
		err = errors.Join(err, grant.Settle(0))
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && pw.slot != nil && pw.releaseBudget == nil {
		var retained downloadbudget.PacingBudget
		retained, pw.releaseBudget, err = downloadbudget.RetainDeferredResponse(pw.slot)
		if retained != nil {
			pw.budget = retained
		}
	}
	cancel()
	pw.releaseTransferSlot()
	if err == nil {
		return true
	}
	if r.Context().Err() != nil {
		SetPacingReason(r.Context(), "download_canceled")
		return false
	}
	if pw.committed {
		pw.err = err
		return false
	}
	writeDownloadAdmissionRefusal(w, r, pw.budget, pw.opts, err)
	return false
}

func writeDownloadAdmissionRefusal(w http.ResponseWriter, r *http.Request, budget downloadbudget.PacingBudget, opts DownloadPacingOptions, err error) {
	reason, status := "unavailable", http.StatusServiceUnavailable
	transition := errors.Is(err, downloadbudget.ErrTransition)
	if transition {
		SetPacingReason(r.Context(), "download_transition")
	} else {
		switch {
		case errors.Is(err, downloadbudget.ErrQueueFull):
			reason, status = "queue_full", http.StatusTooManyRequests
		case errors.Is(err, context.DeadlineExceeded):
			reason, status = "timeout", http.StatusTooManyRequests
		}
		SetPacingReason(r.Context(), "download_admission_"+reason)
		recordPacingBudgetFailure(r.Context(), "download", budget, err)
		if r.Method == http.MethodPost && opts.OnPostAdmissionRefusal != nil {
			opts.OnPostAdmissionRefusal(reason)
		}
	}
	if status == http.StatusTooManyRequests || transition {
		w.Header().Set("Retry-After", "1")
	}
	clearPacingBodyHeaders(w.Header())
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(status)
}

func writePacingRefusal(w http.ResponseWriter) {
	clearPacingBodyHeaders(w.Header())
	w.WriteHeader(http.StatusServiceUnavailable)
}

func clearPacingBodyHeaders(header http.Header) {
	for _, value := range header.Values("Trailer") {
		for _, name := range strings.Split(value, ",") {
			header.Del(strings.TrimSpace(name))
		}
	}
	for key := range header {
		if strings.HasPrefix(key, http.TrailerPrefix) {
			delete(header, key)
		}
	}
	for _, key := range []string{"Content-Length", "Content-Encoding", "Content-Range", "ETag", "Last-Modified", "Trailer", "Transfer-Encoding"} {
		header.Del(key)
	}
}

type downloadPacingWriter struct {
	http.ResponseWriter
	ctx                context.Context
	budget             downloadbudget.PacingBudget
	releaseBudget      func()
	slot               downloadbudget.PacingTransferSlot
	reserveTransfer    bool
	unbudgetedRefusal  bool
	beforeGETAdmission bool
	beforePostProbe    bool
	opts               DownloadPacingOptions
	controller         *http.ResponseController
	deadlines          *pacingDeadlines
	status             int
	noBody             bool
	committed          bool
	hijacked           bool
	tunnel             bool
	err                error
	interimUncertain   bool
	h1                 bool
	h2                 bool
	h1Length           int64
	h1Written          int64
	h2Length           int64
	h2Written          int64
	h2Flushed          bool
	h3                 bool
	h3Length           int64
	h3Written          int64
	h3Serialized       bool
	sendTimeout        time.Duration
	h1BodyStop         *pacingHTTP1BodyStop
}

type compoundPacingGrant struct {
	grants []downloadbudget.PacingGrant
	size   int64
}

func (g *compoundPacingGrant) Size() int64 { return g.size }

func (g *compoundPacingGrant) Settle(written int64) error {
	var errs []error
	remaining := written
	for _, grant := range g.grants {
		charge := min(remaining, grant.Size())
		remaining -= charge
		errs = append(errs, grant.Settle(charge))
	}
	if remaining != 0 {
		errs = append(errs, http.ErrContentLength)
	}
	return errors.Join(errs...)
}

func (w *downloadPacingWriter) acquire(ctx context.Context, want int64) (downloadbudget.PacingGrant, error) {
	if err := w.ensureTransferSlot(); err != nil {
		return nil, err
	}
	if w.slot != nil {
		return w.slot.Acquire(ctx, want)
	}
	return w.budget.PacingAcquire(ctx, want)
}

func (w *downloadPacingWriter) acquireH2FramingGrant(ctx context.Context, want int64) (downloadbudget.PacingGrant, error) {
	compound := &compoundPacingGrant{}
	for compound.size < want {
		remaining := min(downloadbudget.MaxChunk, want-compound.size)
		waitTimeout, waitCause := w.opts.WaitTimeout, error(ErrDownloadPacingWaitTimeout)
		if w.sendTimeout > 0 && w.sendTimeout < waitTimeout {
			waitTimeout, waitCause = w.sendTimeout, context.DeadlineExceeded
		}
		if w.beforeGETAdmission && w.status >= http.StatusBadRequest {
			waitTimeout = min(waitTimeout, 100*time.Millisecond)
			waitCause = errDownloadPolicyWait
		}
		waitCtx, cancel := context.WithTimeoutCause(ctx, waitTimeout, waitCause)
		grant, err := w.budget.PacingAcquireAtLeast(waitCtx, remaining, remaining)
		waitErr := waitCtx.Err()
		waitCause = context.Cause(waitCtx)
		cancel()
		if err == nil && waitErr != nil {
			err = errors.Join(waitErr, grant.Settle(0))
		}
		if err != nil && waitCause != nil &&
			(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			err = errors.Join(err, waitCause)
		}
		if err != nil {
			return nil, errors.Join(err, compound.Settle(0))
		}
		compound.grants = append(compound.grants, grant)
		compound.size += grant.Size()
	}
	return compound, nil
}

func (w *downloadPacingWriter) ensureTransferSlot() error {
	if w.opts.SelectionAdmissionError != nil {
		return w.opts.SelectionAdmissionError
	}
	if w.slot == nil && w.reserveTransfer {
		slot, err := w.budget.PacingReserveTransfer()
		if err != nil {
			return err
		}
		w.slot = slot
	}
	return nil
}

func (w *downloadPacingWriter) releaseTransferSlot() {
	if w.slot != nil {
		w.slot.Release()
		w.slot = nil
	}
}

func (w *downloadPacingWriter) recordFailure() {
	w.recordFailureWithError(w.err, w.ctx.Err())
}

func (w *downloadPacingWriter) recordFailureWithError(err, cancellation error) {
	if err == nil {
		return
	}
	reason := "stream_failure"
	var networkError net.Error
	switch {
	// net/http cancels the request context after a socket write fails, so a
	// concrete socket timeout takes precedence over the resulting cancellation.
	// Context errors also report Timeout and keep cancellation precedence.
	case pacingSocketTimeout(err):
		reason = "write_timeout"
	case cancellation != nil:
		reason = "canceled"
	case errors.Is(err, ErrDownloadPacingWaitTimeout):
		reason = "wait_timeout"
	case errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &networkError) && networkError.Timeout()):
		reason = "write_timeout"
	}
	if PacingReasonFrom(w.ctx) == "" {
		SetPacingReason(w.ctx, "download_"+reason)
	}
	if w.opts.OnFailure != nil {
		phase := "pre_commit"
		if w.committed || w.interimUncertain {
			phase = "committed"
		}
		w.opts.OnFailure(reason, phase)
	}
}

// pacingSocketTimeout reports a non-context timeout anywhere in err's tree,
// such as a socket timeout joined with the cancellation it caused.
func pacingSocketTimeout(err error) bool {
	switch e := err.(type) {
	case nil:
		return false
	case interface{ Unwrap() []error }:
		return slices.ContainsFunc(e.Unwrap(), pacingSocketTimeout)
	}
	if err == context.DeadlineExceeded || err == context.Canceled {
		return false
	}
	if networkError, ok := err.(net.Error); ok && networkError.Timeout() {
		return true
	}
	return pacingSocketTimeout(errors.Unwrap(err))
}

type pacingHTTP1BodyStop struct {
	owner    *reqdeadline.Owner
	complete atomic.Bool
	once     sync.Once
	err      error
}

func (s *pacingHTTP1BodyStop) stop() error {
	s.once.Do(func() {
		if !s.complete.Load() {
			s.err = s.owner.AbortForConnectionClose()
		}
	})
	return s.err
}

type pacingHTTP1ProxyBody struct {
	io.ReadCloser
	stop     *pacingHTTP1BodyStop
	expected int64
	read     atomic.Int64
	once     sync.Once
	err      error
}

func (b *pacingHTTP1ProxyBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	total := b.read.Add(int64(n))
	if errors.Is(err, io.EOF) || (b.expected > 0 && total >= b.expected) {
		b.stop.complete.Store(true)
	}
	return n, err
}

func (b *pacingHTTP1ProxyBody) Close() error {
	b.once.Do(func() {
		b.err = errors.Join(b.stop.stop(), b.ReadCloser.Close())
	})
	return b.err
}

// GuardDownloadPacingProxyBody ensures proxy-owned body cleanup interrupts a
// concurrent HTTP/1 read before closing the body.
func GuardDownloadPacingProxyBody(r *http.Request) *http.Request {
	pw, ok := r.Context().Value(pacingPostAdmissionKey{}).(*downloadPacingWriter)
	if !ok || pw.h1BodyStop == nil || r.Body == nil || r.Body == http.NoBody {
		return r
	}
	clone := *r
	clone.Body = &pacingHTTP1ProxyBody{ReadCloser: r.Body, stop: pw.h1BodyStop, expected: r.ContentLength}
	return &clone
}

func downloadPacingSelection(r *http.Request, h3Eligible func(*http.Request) bool) DownloadPacingSelection {
	return downloadPacingSelectionWithWebSocket(r, h3Eligible, false, false, false)
}

func downloadPacingSelectionWithWebSocket(r *http.Request, h3Eligible func(*http.Request) bool, allowHTTP1WebSocket, allowExtendedWebSocket, allowHTTP1PostBody bool) DownloadPacingSelection {
	for key := range r.Header {
		if strings.EqualFold(key, "Expect") && !allowHTTP1PostBody {
			return DownloadPacingBypassedExpect
		}
	}
	if pacingUpgradeRequest(r) && (!allowHTTP1WebSocket || !websocketx.IsHTTP1Upgrade(r)) && !allowExtendedWebSocket {
		return DownloadPacingBypassedUpgrade
	}
	if pacingGRPCRequest(r) {
		return DownloadPacingBypassedGRPC
	}
	if r.Method == http.MethodHead {
		return DownloadPacingBypassedHEAD
	}
	if allowExtendedWebSocket {
		if r.Body == nil || r.Body == http.NoBody || len(r.TransferEncoding) != 0 ||
			(r.ProtoMajor == 3 && (h3Eligible == nil || !h3Eligible(r))) {
			return DownloadPacingBypassedUnverifiedFraming
		}
		return DownloadPacingSelected
	}
	if r.ProtoMajor == 3 {
		if !pacingHTTP3FramingValid(r) {
			return DownloadPacingBypassedUnverifiedFraming
		}
		if h3Eligible == nil || !h3Eligible(r) {
			return DownloadPacingBypassedScope
		}
		return DownloadPacingSelected
	}
	if r.ProtoMajor == 2 {
		return DownloadPacingSelected
	}
	if allowHTTP1PostBody {
		return DownloadPacingSelected
	}
	if r.ContentLength > 0 || len(r.TransferEncoding) != 0 {
		return DownloadPacingBypassedRequestBody
	}
	if r.ContentLength < 0 {
		return DownloadPacingBypassedRequestBody
	}
	for key, values := range r.Header {
		if strings.EqualFold(key, "Transfer-Encoding") {
			return DownloadPacingBypassedRequestBody
		}
		if strings.EqualFold(key, "Content-Length") {
			if len(values) != 1 || strings.TrimSpace(values[0]) != "0" {
				return DownloadPacingBypassedRequestBody
			}
		}
	}
	if r.Body != nil && r.Body != http.NoBody {
		return DownloadPacingBypassedRequestBody
	}
	return DownloadPacingSelected
}

func pacingHTTP1PostBodySupported(r *http.Request) bool {
	if r.Proto != "HTTP/1.1" || r.ProtoMajor != 1 || r.ProtoMinor != 1 || r.Body == nil || r.Body == http.NoBody {
		return false
	}
	chunked := len(r.TransferEncoding) == 1 && strings.EqualFold(r.TransferEncoding[0], "chunked") && r.ContentLength == -1
	if !chunked && (len(r.TransferEncoding) != 0 || r.ContentLength <= 0) {
		return false
	}
	for key, values := range r.Header {
		switch {
		case strings.EqualFold(key, "Transfer-Encoding"):
			return false
		case strings.EqualFold(key, "Content-Length"):
			if chunked || len(values) != 1 {
				return false
			}
			length, err := strconv.ParseInt(strings.TrimSpace(values[0]), 10, 64)
			if err != nil || length != r.ContentLength {
				return false
			}
		case strings.EqualFold(key, "Expect"):
			if len(values) != 1 || !strings.EqualFold(strings.TrimSpace(values[0]), "100-continue") {
				return false
			}
		}
	}
	return true
}

func pacingKnownProtocol(r *http.Request) bool {
	switch {
	case r.ProtoMajor == 1 && r.ProtoMinor == 0:
		return r.Proto == "HTTP/1.0"
	case r.ProtoMajor == 1 && r.ProtoMinor == 1:
		return r.Proto == "HTTP/1.1"
	case r.ProtoMajor == 2 && r.ProtoMinor == 0:
		return r.Proto == "HTTP/2.0"
	case r.ProtoMajor == 3 && r.ProtoMinor == 0:
		return r.Proto == "HTTP/3.0"
	default:
		return false
	}
}

func pacingUpgradeRequest(r *http.Request) bool {
	if strings.EqualFold(r.Method, http.MethodConnect) || websocketx.IsExtendedRequest(r) {
		return true
	}
	for key, values := range r.Header {
		if strings.EqualFold(key, "Upgrade") || strings.EqualFold(key, ":protocol") {
			return true
		}
		if strings.EqualFold(key, "Connection") {
			for _, value := range values {
				for _, token := range strings.Split(value, ",") {
					if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
						return true
					}
				}
			}
		}
	}
	return false
}

func pacingHTTP3FramingValid(r *http.Request) bool {
	if r.Proto != "HTTP/3.0" || r.ProtoMinor != 0 || r.Body == nil || r.Body == http.NoBody ||
		len(r.TransferEncoding) != 0 {
		return false
	}
	hasLength := false
	for key, values := range r.Header {
		if strings.EqualFold(key, "Transfer-Encoding") {
			return false
		}
		if strings.EqualFold(key, "Content-Length") {
			if hasLength || len(values) != 1 {
				return false
			}
			hasLength = true
			length, err := strconv.ParseUint(strings.TrimSpace(values[0]), 10, 63)
			if err != nil || int64(length) != r.ContentLength {
				return false
			}
		}
	}
	return hasLength || r.ContentLength == -1
}

func (w *downloadPacingWriter) WriteHeader(status int) {
	if w.hijacked || w.err != nil || w.status != 0 {
		return
	}
	if status < 100 || status > 999 {
		panic("invalid WriteHeader code")
	}
	if w.h3 && status == http.StatusSwitchingProtocols {
		w.err = fmt.Errorf("download pacing: HTTP/3 101 violates the integration contract: %w", http.ErrNotSupported)
		return
	}
	final := status >= 200 || status == http.StatusSwitchingProtocols
	if final {
		w.closeHTTP1AfterResponse()
	}
	if status == http.StatusNoContent || status == http.StatusNotModified {
		w.status, w.committed, w.noBody = status, true, true
		w.ResponseWriter.WriteHeader(status)
		return
	}
	attempted := false
	defer func() {
		if value := recover(); value != nil {
			w.err = io.ErrUnexpectedEOF
			w.interimUncertain = attempted && !final
			panic(value)
		}
	}()
	err := w.deadlines.withIO(w.opts.WriteTimeout, func() error {
		attempted = true
		if final {
			w.captureHTTP1Length()
			w.captureHTTP2Length()
			w.captureHTTP3Length()
			w.status, w.committed = status, true
		}

		w.ResponseWriter.WriteHeader(status)
		return nil
	})
	if err != nil {
		w.err = err
		w.interimUncertain = attempted && !final
	}
}

func (w *downloadPacingWriter) stopHTTP1RequestBody() {
	if w.h1BodyStop == nil {
		return
	}
	w.closeHTTP1AfterResponse()
	if err := w.h1BodyStop.stop(); err != nil {
		// A failed response already owns the attribution; a deadline reset on
		// its broken connection is a consequence, not the cause.
		if PacingReasonFrom(w.ctx) == "" {
			SetPacingReason(w.ctx, "download_unsupported_deadline")
		}
		if w.opts.OnRefusalError != nil {
			w.opts.OnRefusalError(err)
		}
		panic(http.ErrAbortHandler)
	}
}

func (w *downloadPacingWriter) closeHTTP1AfterResponse() {
	if w.h1BodyStop != nil && !w.h1BodyStop.complete.Load() {
		w.Header().Set("Connection", "close")
	}
}

func (w *downloadPacingWriter) boundHTTP1Finalization() {
	if w.hijacked {
		return
	}
	timeout := w.opts.WriteTimeout
	if w.sendTimeout > 0 {
		timeout = min(timeout, w.sendTimeout)
	}
	w.deadlines.mu.Lock()
	deadline := earlierPacingDeadline(w.deadlines.persistentLocked(), time.Now().Add(timeout))
	// net/http clears this only after finishRequest flushes framing and trailers.
	err := w.controller.SetWriteDeadline(deadline)
	w.deadlines.mu.Unlock()
	if err != nil {
		w.err = errors.Join(w.err, err)
		panic(http.ErrAbortHandler)
	}
}

func (w *downloadPacingWriter) captureHTTP1Length() {
	if !w.h1 {
		return
	}
	w.h1Length = -1
	if length, err := strconv.ParseInt(w.Header().Get("Content-Length"), 10, 64); err == nil && length >= 0 {
		w.h1Length = length
	}
}

func (w *downloadPacingWriter) captureHTTP2Length() {
	if !w.h2 {
		return
	}
	w.h2Length = -1
	length, err := strconv.ParseUint(w.Header().Get("Content-Length"), 10, 63)
	if err == nil {
		w.h2Length = int64(length)
	}
}

func (w *downloadPacingWriter) captureHTTP3Length() {
	if !w.h3 {
		return
	}
	w.h3Length = -1
	length, err := strconv.ParseUint(w.Header().Get("Content-Length"), 10, 63)
	if err == nil {
		w.h3Length = int64(length)
	}
}

// pacingDeadlines owns deadline changes made through the wrapped writer.
// The timer also bounds budget waits, which do not themselves perform I/O.
type pacingDeadlines struct {
	mu         sync.Mutex
	controller *http.ResponseController
	ctx        context.Context
	cancel     context.CancelCauseFunc
	absolute   time.Time
	handler    time.Time
	operation  time.Time
	timer      *time.Timer
	generation uint64
	preserve   bool
}

func newPacingDeadlines(ctx context.Context, controller *http.ResponseController, absolute time.Time, preserve bool) *pacingDeadlines {
	ctx, cancel := context.WithCancelCause(ctx)
	d := &pacingDeadlines{controller: controller, ctx: ctx, cancel: cancel, absolute: absolute, preserve: preserve}
	d.mu.Lock()
	d.scheduleLocked()
	d.mu.Unlock()
	return d
}

func earlierPacingDeadline(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

func (d *pacingDeadlines) persistentLocked() time.Time {
	return earlierPacingDeadline(d.absolute, d.handler)
}

func (d *pacingDeadlines) effectiveLocked() time.Time {
	return earlierPacingDeadline(d.persistentLocked(), d.operation)
}

func (d *pacingDeadlines) expireLocked() {
	deadline := d.persistentLocked()
	if !deadline.IsZero() && !time.Now().Before(deadline) {
		d.cancel(context.DeadlineExceeded)
	}
}

func (d *pacingDeadlines) scheduleLocked() {
	d.generation++
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.expireLocked()
	deadline := d.persistentLocked()
	if deadline.IsZero() || context.Cause(d.ctx) != nil {
		return
	}
	generation := d.generation
	d.timer = time.AfterFunc(time.Until(deadline), func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if generation == d.generation {
			d.expireLocked()
		}
	})
}

func (d *pacingDeadlines) capAbsolute(deadline time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.absolute = earlierPacingDeadline(d.absolute, deadline)
	d.scheduleLocked()
}

func (d *pacingDeadlines) setHandler(deadline time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.expireLocked()
	if err := context.Cause(d.ctx); err != nil {
		return err
	}
	if !d.preserve {
		effective := earlierPacingDeadline(earlierPacingDeadline(d.absolute, deadline), d.operation)
		if err := d.controller.SetWriteDeadline(effective); err != nil {
			return err
		}
	}
	// A deadline that expired while SetWriteDeadline was running cannot safely
	// be extended, even if its timer callback has not yet acquired the mutex.
	d.expireLocked()
	if err := context.Cause(d.ctx); err != nil {
		_ = d.controller.SetWriteDeadline(time.Now())
		return err
	}
	d.handler = deadline
	d.scheduleLocked()
	return nil
}

func (d *pacingDeadlines) ioError() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.expireLocked()
	if err := context.Cause(d.ctx); err != nil {
		return err
	}
	if !d.operation.IsZero() && !time.Now().Before(d.operation) {
		return context.DeadlineExceeded
	}
	return nil
}

func (d *pacingDeadlines) withIO(timeout time.Duration, fn func() error) (err error) {
	return d.withIOTransfer(timeout, fn, nil)
}

func (d *pacingDeadlines) withIOTransfer(timeout time.Duration, fn func() error, transferred func() bool) (err error) {
	d.mu.Lock()
	d.expireLocked()
	if err = context.Cause(d.ctx); err != nil {
		d.mu.Unlock()
		return err
	}
	d.operation = time.Now().Add(timeout)
	operationDeadline := d.operation
	if !d.preserve {
		if err = d.controller.SetWriteDeadline(d.effectiveLocked()); err != nil {
			d.operation = time.Time{}
			d.mu.Unlock()
			return err
		}
	}
	d.mu.Unlock()

	done := make(chan struct{})
	var cancelErr error
	var timer *time.Timer
	var timerDone chan struct{}
	var timeoutErr error
	if d.preserve {
		timerDone = make(chan struct{})
		timer = time.AfterFunc(time.Until(operationDeadline), func() {
			d.mu.Lock()
			timeoutErr = d.controller.SetWriteDeadline(time.Now())
			d.mu.Unlock()
			close(timerDone)
		})
	}
	stop := context.AfterFunc(d.ctx, func() {
		d.mu.Lock()
		deadline := earlierPacingDeadline(d.effectiveLocked(), time.Now())
		cancelErr = d.controller.SetWriteDeadline(deadline)
		d.mu.Unlock()
		close(done)
	})
	defer func() {
		if !stop() {
			<-done
			err = errors.Join(err, context.Cause(d.ctx))
		}
		if timer != nil && !timer.Stop() {
			<-timerDone
			err = errors.Join(err, context.DeadlineExceeded, timeoutErr)
		}
		d.mu.Lock()
		d.operation = time.Time{}
		var restoreErr error
		if !d.preserve && (transferred == nil || !transferred()) {
			restoreErr = d.controller.SetWriteDeadline(d.persistentLocked())
		}
		d.mu.Unlock()
		if cancelErr != nil || restoreErr != nil {
			err = errors.Join(err, cancelErr, restoreErr)
		}
	}()
	if err = d.ioError(); err != nil {
		return err
	}
	err = fn()
	if err == nil {
		err = d.ioError()
	}
	return err
}

func (d *pacingDeadlines) close() {
	d.mu.Lock()
	d.generation++
	if d.timer != nil {
		d.timer.Stop()
	}
	d.cancel(context.Canceled)
	d.mu.Unlock()
}

func (w *downloadPacingWriter) Write(p []byte) (int, error) {
	if w.hijacked {
		return 0, http.ErrHijacked
	}
	if w.err != nil {
		return 0, w.err
	}
	if w.tunnel {
		return w.ResponseWriter.Write(p)
	}
	if w.noBody {
		return w.ResponseWriter.Write(p)
	}
	if w.status == 0 {
		w.closeHTTP1AfterResponse()
	}
	if w.h1 && len(p) > 0 && (w.status == 0 || bodyAllowed(w.status)) {
		if w.status == 0 {
			w.captureHTTP1Length()
		}
		exceeds := w.h1Length >= 0 && (w.h1Written > w.h1Length || int64(len(p)) > w.h1Length-w.h1Written)
		w.h1Written += int64(len(p))
		if exceeds {
			if w.status == 0 {
				w.WriteHeader(http.StatusOK)
				if w.err != nil {
					return 0, w.err
				}
			}
			return 0, http.ErrContentLength
		}
	}
	if w.h3 && (w.status == 0 || bodyAllowed(w.status)) {
		length := w.h3Length
		if w.status == 0 {
			length = -1
			if parsed, err := strconv.ParseUint(w.Header().Get("Content-Length"), 10, 63); err == nil {
				length = int64(parsed)
			}
		}
		if length >= 0 && (w.h3Written > length || int64(len(p)) > length-w.h3Written) {
			if w.status == 0 {
				w.WriteHeader(http.StatusOK)
				if w.err != nil {
					return 0, w.err
				}
			}
			return 0, http.ErrContentLength
		}
	}
	if w.unbudgetedRefusal || (w.beforePostProbe && w.status >= http.StatusBadRequest) ||
		(w.status != 0 && !bodyAllowed(w.status)) || len(p) == 0 {
		return w.writeUnbudgeted(p)
	}
	if w.h2 && w.status == 0 {
		w.captureHTTP2Length()
	}
	if w.h2 && w.h2Length >= 0 {
		remaining := max(w.h2Length-w.h2Written, 0)
		overlong := int64(len(p)) > remaining
		switch {
		case overlong && int64(len(p)) > downloadbudget.MaxChunk:
			return w.writeH2FramingCall(p, remaining)
		case overlong && remaining == 0:
			return w.writeNativeFramingError(p)
		case !overlong && int64(len(p)) > downloadbudget.MaxChunk:
			grant, err := w.acquireH2FramingGrant(w.deadlines.ctx, int64(len(p)))
			if err != nil {
				if w.beforeGETAdmission && w.status >= http.StatusBadRequest {
					w.unbudgetedRefusal = true
					return w.writeUnbudgeted(p)
				}
				w.err = err
				return 0, err
			}
			return w.writeH2FramingCallWithGrant(p, grant, false)
		}
	}
	total := 0
	for total < len(p) {
		want := int64(len(p) - total)
		if w.h2 && want > downloadbudget.MaxChunk {
			want = downloadbudget.MaxChunk
		}
		var grant downloadbudget.PacingGrant
		var err error
		waitTimeout, waitCause := w.opts.WaitTimeout, error(ErrDownloadPacingWaitTimeout)
		if w.sendTimeout > 0 && w.sendTimeout < waitTimeout {
			waitTimeout, waitCause = w.sendTimeout, context.DeadlineExceeded
		}
		if w.beforeGETAdmission && w.status >= http.StatusBadRequest {
			waitTimeout = min(waitTimeout, 100*time.Millisecond)
			waitCause = errDownloadPolicyWait
		}
		waitCtx, cancel := context.WithTimeoutCause(w.deadlines.ctx, waitTimeout, waitCause)
		if w.h3 && !w.h3Serialized {
			minimum := min(want, pacingHTTP3BufferSize-w.h3Written)
			grant, err = w.acquireAtLeast(waitCtx, want, minimum)
		} else if w.h2 {
			grant, err = w.acquireAtLeast(waitCtx, want, want)
		} else {
			grant, err = w.acquire(waitCtx, want)
		}
		waitCause = context.Cause(waitCtx)
		waitErr := waitCtx.Err()
		cancel()
		if err == nil && waitErr != nil {
			err = errors.Join(waitErr, grant.Settle(0))
		}
		if err != nil {
			if w.beforeGETAdmission && w.status >= http.StatusBadRequest &&
				(errors.Is(waitCause, errDownloadPolicyWait) ||
					errors.Is(err, downloadbudget.ErrQueueFull) || errors.Is(err, downloadbudget.ErrTransition)) {
				// A local policy refusal takes precedence over saturated
				// admission; it must not be replaced by a pacing refusal.
				w.unbudgetedRefusal = true
				n, writeErr := w.writeUnbudgeted(p[total:])
				return total + n, writeErr
			}
			if waitCause != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
				err = errors.Join(err, waitCause)
			}
			w.err = err
			return total, err
		}
		n, err := w.writeGrant(p[total:total+int(grant.Size())], grant)
		total += n
		if err != nil {
			w.err = err
			return total, err
		}
	}
	return total, nil
}

func (w *downloadPacingWriter) writeNativeFramingError(p []byte) (n int, err error) {
	err = w.deadlines.withIO(w.opts.WriteTimeout, func() error {
		w.implicitCommit()
		var writeErr error
		n, writeErr = w.ResponseWriter.Write(p)
		if n < 0 || n > len(p) {
			n = 0
			return io.ErrShortWrite
		}
		return writeErr
	})
	return n, err
}

func (w *downloadPacingWriter) writeH2FramingCall(p []byte, declared int64) (int, error) {
	if declared == 0 {
		return w.writeNativeFramingError(p)
	}
	grant, err := w.acquireH2FramingGrant(w.deadlines.ctx, declared)
	if err != nil {
		if w.beforeGETAdmission && w.status >= http.StatusBadRequest {
			w.unbudgetedRefusal = true
			return w.writeUnbudgeted(p)
		}
		w.err = err
		return 0, err
	}
	return w.writeH2FramingCallWithGrant(p, grant, true)
}

func (w *downloadPacingWriter) writeH2FramingCallWithGrant(
	p []byte,
	grant downloadbudget.PacingGrant,
	overlong bool,
) (n int, err error) {
	settled := false
	defer func() {
		if !settled {
			if settleErr := grant.Settle(0); settleErr != nil {
				err = errors.Join(err, settleErr)
			}
		}
	}()
	err = w.deadlines.withIO(w.opts.WriteTimeout, func() error {
		w.implicitCommit()
		var writeErr error
		n, writeErr = w.ResponseWriter.Write(p)
		if n < 0 || n > len(p) {
			n = 0
			return io.ErrShortWrite
		}
		return writeErr
	})
	charge := min(int64(n), grant.Size())
	if overlong && n == 0 && err != nil && !w.h2Flushed {
		charge = grant.Size()
	}
	if settleErr := grant.Settle(charge); settleErr != nil {
		err = errors.Join(err, settleErr)
	}
	settled = true
	if w.h2 {
		w.h2Written += charge
	}
	return n, err
}

func (w *downloadPacingWriter) implicitCommit() {
	if w.status == 0 {
		w.captureHTTP1Length()
		w.captureHTTP2Length()
		w.captureHTTP3Length()
		w.status, w.committed = http.StatusOK, true
	}
}

func (w *downloadPacingWriter) writeUnbudgeted(p []byte) (n int, err error) {
	defer func() {
		if value := recover(); value != nil {
			w.err = io.ErrUnexpectedEOF
			panic(value)
		}
	}()
	var writeErr error
	err = w.deadlines.withIO(w.opts.WriteTimeout, func() error {
		w.implicitCommit()
		n, writeErr = w.ResponseWriter.Write(p)
		if w.h3 {
			w.h3Written += int64(n)
		}
		if writeErr == http.ErrBodyNotAllowed && !bodyAllowed(w.status) {
			return nil
		}
		return writeErr
	})
	if err != nil {
		w.err = err
		return n, err
	}
	return n, writeErr
}

func (w *downloadPacingWriter) acquireAtLeast(ctx context.Context, want, minimum int64) (downloadbudget.PacingGrant, error) {
	if err := w.ensureTransferSlot(); err != nil {
		return nil, err
	}
	if w.slot != nil {
		return w.slot.AcquireAtLeast(ctx, want, minimum)
	}
	return w.budget.PacingAcquireAtLeast(ctx, want, minimum)
}

func (w *downloadPacingWriter) writeGrant(p []byte, grant downloadbudget.PacingGrant) (n int, err error) {
	// If the underlying writer panics, conservatively charge the whole grant.
	settle := grant.Size()
	defer func() {
		panicValue := recover()
		if panicValue != nil {
			w.err = io.ErrUnexpectedEOF
		}
		if settleErr := grant.Settle(settle); settleErr != nil {
			panic(http.ErrAbortHandler)
		}
		if panicValue != nil {
			panic(panicValue)
		}
	}()
	settle = 0
	err = w.deadlines.withIO(w.opts.WriteTimeout, func() error {
		w.implicitCommit()
		settle = grant.Size()
		var writeErr error
		n, writeErr = w.ResponseWriter.Write(p)
		if w.h2 {
			w.h2Written += int64(n)
		}
		if n < 0 || n > len(p) {
			panic(http.ErrAbortHandler)
		}
		settle = int64(n)
		if w.h3 {
			w.h3Written += int64(n)
			if w.h3Written >= pacingHTTP3BufferSize {
				w.h3Serialized = true
			}
		}
		if writeErr == nil && n != len(p) {
			writeErr = io.ErrShortWrite
		}
		return writeErr
	})
	return n, err
}

func (w *downloadPacingWriter) Flush() { _ = w.FlushError() }

func (w *downloadPacingWriter) FlushError() error {
	if w.hijacked {
		return http.ErrHijacked
	}
	if w.err != nil {
		return w.err
	}
	if w.tunnel {
		return w.controller.Flush()
	}
	if w.noBody {
		return w.controller.Flush()
	}
	if w.status == 0 {
		w.closeHTTP1AfterResponse()
	}
	canFlush, reportsError := pacingFlushCapability(w.ResponseWriter)
	if !canFlush {
		return http.ErrNotSupported
	}
	if !reportsError {
		w.err = fmt.Errorf("download pacing: flush cannot report errors: %w", http.ErrNotSupported)
		return w.err
	}
	defer func() {
		if value := recover(); value != nil {
			w.err = io.ErrUnexpectedEOF
			panic(value)
		}
	}()
	err := w.deadlines.withIO(w.opts.WriteTimeout, func() error {
		w.implicitCommit()
		err := w.controller.Flush()
		if err == nil && w.h3 {
			w.h3Serialized = true
		}
		if err == nil && w.h2 {
			w.h2Flushed = true
		}
		return err
	})
	if err != nil {
		w.err = err
	}
	return err
}

func (w *downloadPacingWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if w.hijacked {
		return nil, nil, http.ErrHijacked
	}
	if w.err != nil {
		return nil, nil, w.err
	}
	if !pacingCanHijack(w.ResponseWriter) {
		return nil, nil, http.ErrNotSupported
	}
	var conn net.Conn
	var buf *bufio.ReadWriter
	attempted := false
	defer func() {
		if value := recover(); value != nil {
			w.err = io.ErrUnexpectedEOF
			w.interimUncertain = attempted
			panic(value)
		}
	}()
	err := w.deadlines.withIOTransfer(w.opts.WriteTimeout, func() error {
		attempted = true
		var hijackErr error
		conn, buf, hijackErr = w.controller.Hijack()
		if hijackErr == nil {
			w.hijacked = true
		}
		return hijackErr
	}, func() bool { return w.hijacked })
	if err != nil {
		if w.hijacked && conn != nil {
			_ = conn.Close()
		}
		w.err = err
		w.interimUncertain = attempted
		return nil, nil, err
	}
	w.releaseTransferSlot()
	if selection, ok := downloadbudget.SelectionFromContext(w.ctx); ok && selection.Lease != nil {
		selection.Lease.Done()
	}
	return conn, buf, nil
}

// The controller proxy intercepts capabilities discovered only through Unwrap
// without adding classic optional interfaces to the handler-facing writer.
func (w *downloadPacingWriter) writer() http.ResponseWriter {
	wrapped := respwriter.Wrap(w, w.ResponseWriter)
	base := pacingControllerWriter{ResponseWriter: wrapped, pacing: w}
	_, h := wrapped.(http.Hijacker)
	_, p := wrapped.(http.Pusher)
	_, r := wrapped.(io.ReaderFrom)
	var result http.ResponseWriter
	switch {
	case h && p && r:
		result = pacingHPR{base}
	case h && p:
		result = pacingHP{base}
	case h && r:
		result = pacingHR{base}
	case p && r:
		result = pacingPR{base}
	case h:
		result = pacingH{base}
	case p:
		result = pacingP{base}
	case r:
		result = pacingR{base}
	default:
		result = base
	}
	if _, ok := wrapped.(http.Flusher); !ok {
		return result
	}
	flusher := pacingFlusher{w}
	switch v := result.(type) {
	case pacingHPR:
		return struct {
			pacingHPR
			pacingFlusher
		}{v, flusher}
	case pacingHP:
		return struct {
			pacingHP
			pacingFlusher
		}{v, flusher}
	case pacingHR:
		return struct {
			pacingHR
			pacingFlusher
		}{v, flusher}
	case pacingPR:
		return struct {
			pacingPR
			pacingFlusher
		}{v, flusher}
	case pacingH:
		return struct {
			pacingH
			pacingFlusher
		}{v, flusher}
	case pacingP:
		return struct {
			pacingP
			pacingFlusher
		}{v, flusher}
	case pacingR:
		return struct {
			pacingR
			pacingFlusher
		}{v, flusher}
	default:
		return struct {
			pacingControllerWriter
			pacingFlusher
		}{base, flusher}
	}
}

type pacingFlusher struct{ pacing *downloadPacingWriter }

func (w pacingFlusher) Flush() { w.pacing.Flush() }

func pacingFlushCapability(w http.ResponseWriter) (bool, bool) {
	for i := 0; i < 64 && w != nil; i++ {
		if _, ok := w.(interface{ FlushError() error }); ok {
			return true, true
		}
		if _, ok := w.(http.Flusher); ok {
			return true, false
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return false, false
		}
		w = u.Unwrap()
	}
	return false, false
}

func pacingCanHijack(w http.ResponseWriter) bool {
	for i := 0; i < 64 && w != nil; i++ {
		if _, ok := w.(http.Hijacker); ok {
			return true
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return false
		}
		w = u.Unwrap()
	}
	return false
}

func pacingCanSetWriteDeadline(w http.ResponseWriter) bool {
	for i := 0; i < 64 && w != nil; i++ {
		if _, ok := w.(interface{ SetWriteDeadline(time.Time) error }); ok {
			if reporter, ok := w.(interface{ SupportsWriteDeadline() bool }); ok && !reporter.SupportsWriteDeadline() {
				return false
			}
			return true
		}
		unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return false
		}
		w = unwrapper.Unwrap()
	}
	return false
}

type pacingControllerWriter struct {
	http.ResponseWriter
	pacing *downloadPacingWriter
}

func (w pacingControllerWriter) FlushError() error { return w.pacing.FlushError() }
func (w pacingControllerWriter) Unwrap() http.ResponseWriter {
	return pacingControlProxy{ResponseWriter: w.pacing, pacing: w.pacing}
}
func (w pacingControllerWriter) hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.ResponseWriter.(http.Hijacker).Hijack()
}
func (w pacingControllerWriter) push(t string, o *http.PushOptions) error {
	return w.ResponseWriter.(http.Pusher).Push(t, o)
}
func (w pacingControllerWriter) readFrom(r io.Reader) (int64, error) {
	return w.ResponseWriter.(io.ReaderFrom).ReadFrom(r)
}

type pacingControlProxy struct {
	http.ResponseWriter
	pacing *downloadPacingWriter
}

func (w pacingControlProxy) Unwrap() http.ResponseWriter { return w.pacing.ResponseWriter }
func (w pacingControlProxy) FlushError() error           { return w.pacing.FlushError() }
func (w pacingControlProxy) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.pacing.Hijack()
}
func (w pacingControlProxy) SetWriteDeadline(deadline time.Time) error {
	if w.pacing.tunnel {
		return w.pacing.controller.SetWriteDeadline(deadline)
	}
	return w.pacing.deadlines.setHandler(deadline)
}

type pacingH struct{ pacingControllerWriter }
type pacingP struct{ pacingControllerWriter }
type pacingR struct{ pacingControllerWriter }
type pacingHP struct{ pacingControllerWriter }
type pacingHR struct{ pacingControllerWriter }
type pacingPR struct{ pacingControllerWriter }
type pacingHPR struct{ pacingControllerWriter }

func (w pacingH) Hijack() (net.Conn, *bufio.ReadWriter, error)   { return w.hijack() }
func (w pacingHP) Hijack() (net.Conn, *bufio.ReadWriter, error)  { return w.hijack() }
func (w pacingHR) Hijack() (net.Conn, *bufio.ReadWriter, error)  { return w.hijack() }
func (w pacingHPR) Hijack() (net.Conn, *bufio.ReadWriter, error) { return w.hijack() }
func (w pacingP) Push(t string, o *http.PushOptions) error       { return w.push(t, o) }
func (w pacingHP) Push(t string, o *http.PushOptions) error      { return w.push(t, o) }
func (w pacingPR) Push(t string, o *http.PushOptions) error      { return w.push(t, o) }
func (w pacingHPR) Push(t string, o *http.PushOptions) error     { return w.push(t, o) }
func (w pacingR) ReadFrom(r io.Reader) (int64, error)            { return w.readFrom(r) }
func (w pacingHR) ReadFrom(r io.Reader) (int64, error)           { return w.readFrom(r) }
func (w pacingPR) ReadFrom(r io.Reader) (int64, error)           { return w.readFrom(r) }
func (w pacingHPR) ReadFrom(r io.Reader) (int64, error)          { return w.readFrom(r) }
