// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package cache

import (
	"context"
	"io"
	"net/http"
	"time"

	"jul/internal/background"
	"jul/internal/middleware"
	"jul/internal/respwriter"
)

// validateAndServeWithPolicy is mandatory synchronous validation: the stored entry may
// only answer this request after the origin has confirmed or replaced it.
//
// It is entered when the request said no-cache or max-age=0, when the stored
// response said no-cache, when must-revalidate/proxy-revalidate forbids serving
// the entry stale, or when the entry has aged out of its stale window but still
// has a validator worth spending a conditional request on. Background
// stale-while-revalidate is never a substitute: nothing is written to the client
// before the origin answers.
//
// Deduplication reuses #131's call state, so a burst of concurrent validators
// for one (effective key, generation) produces exactly one origin request.
func (c *Cache) validateAndServeWithPolicy(w http.ResponseWriter, r *http.Request, next http.Handler, stored *Entry, effKey string, pol CachePolicy, now time.Time) {
	gen, _ := background.Generation(r.Context())
	k := revalidateKey{
		key:         effKey,
		gen:         gen,
		route:       pol.RouteScope,
		routeConfig: routeConfigDigest(pol),
	}

	if call, leader := c.beginRevalidate(k); leader {
		c.leadValidation(w, r, next, stored, k, call, pol)
	} else {
		c.awaitValidation(w, r, next, call, pol)
	}
}

// leadValidation runs the one origin request the joined validators share.
//
// The conditional request runs on the generation's background lease when one is
// installed. That is what decouples the leader from its own client: a waiter
// that goes away cancels only its wait, and the leader keeps running under the
// generation's bounded operation deadline for the waiters that remain. Without a
// lease there is no owner for detached work, so the request context is used and
// this client simply is the leader.
func (c *Cache) leadValidation(w http.ResponseWriter, r *http.Request, next http.Handler, stored *Entry, k revalidateKey, call *revalidateCall, pol CachePolicy) {
	vctx := r.Context()
	if ctx, release, ok := background.Acquire(r.Context(), background.OpCacheRevalidate); ok {
		defer release()
		vctx = withExchangeOf(middleware.CarryUpstreamAttempts(ctx, r.Context()), r.Context())
	}

	defer func() {
		// Ordering matters: drop the call state first so a later request can
		// start a fresh validation the instant a waiter is released.
		c.endRevalidate(k, call)
		if v := recover(); v != nil {
			// Waiters must not be stranded by a panic, and must not receive the
			// panic value: it is unbounded, request-influenced data. The panic
			// itself continues to the server's recoverer, which owns the
			// client-visible outcome.
			call.finish(nil, outcomePanic, errRevalidatePanic)
			c.observeRevalidation(outcomePanic)
			panic(v)
		}
		// A leader that returned without publishing an outcome must still
		// release its waiters rather than strand them.
		call.finish(nil, outcomeCanceled, context.Canceled)
	}()

	opID, startGen := c.beginInflightOriginOp()
	defer c.endInflightOriginOp(opID)

	vreq := conditionalRequest(r.Clone(vctx), stored)
	rec := c.newRecorder(pol)
	c.observeRecorder(rec, r)
	rec.headerCheck = func(code int, h http.Header) bool {
		if code == http.StatusNotModified {
			return true
		}
		if reason := varyRejectionHeader(r, pol.varyGuard, h); reason != "" {
			c.recordDecision(r, reason)
			return false
		}
		if pol.TagHeaderCount > 0 {
			if _, _, skip := extractOriginTags(h, pol.TagHeaderSlice()); skip != "" {
				rec.disk = nil
				return true
			}
		}
		if c.storageReason(vreq, code, h, c.clock(), pol) != "" {
			// Never create a temporary disk capture file for an uncacheable
			// replacement response; keep only bounded in-memory buffering for the
			// validation leader when it fits within effMemLimit().
			rec.disk = nil
		}
		return true
	}
	defer rec.releaseCapture()
	fetch, refused := middleware.DownloadGETCapture(w, r, vreq)
	next.ServeHTTP(rec, fetch)
	if refused() {
		call.finish(nil, outcomeAdmissionRefused, nil)
		return
	}
	now := c.clock()

	_, isRange := rangeSpecFromRequest(r)
	fallbackAfterValidation := func() {
		middleware.ClearUpstreamResponder(r.Context())
		if isRange {
			c.observeRange(rangeOutcomeFallback)
			w.Header().Set("X-Cache", stateBypass)
			c.serveDownstreamWithStrip(w, r, next)
			return
		}
		c.fetchAndStoreWithPolicy(w, r, next, c.clock(), pol, nil)
	}

	switch {
	case rec.status == http.StatusNotModified:
		middleware.ClearUpstreamResponder(r.Context())
		refreshed, action, reason := c.merge304DecisionWithPolicy(r, stored, rec.header, now, pol)
		if reason != "" {
			c.recordDecision(r, reason)
		}
		if action == mergeDiscard {
			c.deleteAtMostGen(baseKeyOf(k.key), startGen)
			c.delOneIfGenAtMost(k.key, startGen)
			c.finishValidation(call, nil, outcomeUncacheable)
			fallbackAfterValidation()
			return
		}
		if c.setIfNotFenced(k.key, refreshed, startGen, stored.Tags) {
			c.delOneIfGenAtMost(k.key, startGen)
			c.finishValidation(call, nil, outcomeUncacheable)
			fallbackAfterValidation()
			return
		}
		c.finishValidation(call, refreshed, outcomeNotModified)
		if !c.serve(w, r, refreshed, stateRevalidated, now) {
			fallbackAfterValidation()
		}

	case rec.status >= 500:
		// Validation failed. Serving the stored copy anyway is only permitted by
		// an explicit stale-if-error window, and never when the origin said
		// must-revalidate or proxy-revalidate or when Vary/policy forbids reuse.
		errVaryReason := varyRejectionEntry(r, pol.varyGuard, stored)
		if errVaryReason == "" {
			errVaryReason = varyRejectionHeader(r, pol.varyGuard, rec.header)
		}
		p5xx := parseResponsePolicy(rec.header)
		if errVaryReason != "" {
			c.recordDecision(r, errVaryReason)
			c.deleteAtMostGen(baseKeyOf(k.key), startGen)
			c.delOneIfGenAtMost(k.key, startGen)
		} else if !p5xx.NoStore && !p5xx.Private && !hasHeaderField(rec.header, "Set-Cookie") {
			if sie := c.staleOnErrorWindowWithPolicy(stored, pol); sie > 0 {
				c.recordDecision(r, "stale_if_error")
				refreshed := stored.Clone()
				refreshed.StaleUntil = now.Add(sie)
				markStaleIfError(refreshed)
				if !c.setIfNotFenced(k.key, refreshed, startGen, stored.Tags) {
					c.recordDecision(r, "stale_if_error_extended")
					c.finishValidation(call, refreshed, outcomeOriginError)
					middleware.ClearUpstreamResponder(r.Context())
					if c.serve(w, r, refreshed, stateStale, now) {
						return
					}
					fallbackAfterValidation()
					return
				}
			}
		}
		c.finishValidation(call, nil, outcomeOriginError)
		if isRange || !rec.storable() || errVaryReason != "" || !varyCompatibleWithModifiedRequest(rec.header, vreq, r) || !writeRecorded(w, r, rec, nil, stateMiss) {
			fallbackAfterValidation()
		}

	case !rec.storable():
		// The origin's answer could not be buffered whole — it exceeded
		// max_entry_size, or it is a stream, or its Vary was rejected. The
		// captured bytes are incomplete or unsafe to share, so they must not be
		// sent. Re-fetch and stream instead.
		c.deleteAtMostGen(baseKeyOf(k.key), startGen)
		c.delOneIfGenAtMost(k.key, startGen)
		c.finishValidation(call, nil, outcomeUncacheable)
		fallbackAfterValidation()

	default:
		e := c.buildEntryFromCapture(vreq, rec.status, rec.header, rec.body.Bytes(), rec.bodyLen, rec.diskStream != nil, now, pol)
		if !c.captureMatchesRequest(e, r) || !c.storeCapturedWithPolicy(key(vreq), vreq, e, rec.diskStream, pol, startGen, true) {
			// The origin replaced the representation with one that must not be
			// stored or that varies on a header modified for conditional/range
			// validation. The old copy described something that no longer exists.
			c.delOneIfGenAtMost(k.key, startGen)
			c.finishValidation(call, nil, outcomeUncacheable)
			if isRange || (e != nil && !e.matchesVary(r)) || !varyCompatibleWithModifiedRequest(rec.header, vreq, r) || !writeRecorded(w, r, rec, nil, stateMiss) {
				fallbackAfterValidation()
			}
		} else {
			c.finishValidation(call, e, outcomeStored)
			if isRange {
				middleware.ClearUpstreamResponder(r.Context())
				if !c.serve(w, r, e, stateMiss, now) {
					fallbackAfterValidation()
				}
			} else if !writeRecorded(w, r, rec, e, stateMiss) {
				fallbackAfterValidation()
			}
		}
	}
}

// awaitValidation waits for the leader's result instead of issuing a second
// origin request. The wait honors this client's own cancellation and nothing
// else, so giving up here never affects the leader or the other waiters.
func (c *Cache) awaitValidation(w http.ResponseWriter, r *http.Request, next http.Handler, call *revalidateCall, pol CachePolicy) {
	entry, outcome, _ := call.wait(r.Context())
	if r.Context().Err() != nil {
		// This client is gone. Nothing to serve, and nothing to clean up: the
		// call state belongs to the leader.
		return
	}
	if entry != nil && c.validatedReusableWithPolicy(entry, r, pol) {
		switch outcome {
		case outcomeNotModified, outcomeStored:
			if c.serve(w, r, entry, stateRevalidated, c.clock()) {
				return
			}
		case outcomeOriginError:
			// The leader's stale-if-error decision already applied the policy
			// this entry carries; a waiter inherits it rather than re-deciding.
			if c.serve(w, r, entry, stateStale, c.clock()) {
				return
			}
		}
	}
	// Origin error without a servable entry, uncacheable, canceled, panic, or a
	// result this request may not reuse: fetch a response of its own.
	if _, isRange := rangeSpecFromRequest(r); isRange {
		c.observeRange(rangeOutcomeFallback)
		w.Header().Set("X-Cache", stateBypass)
		c.serveDownstreamWithStrip(w, r, next)
		return
	}
	c.fetchAndStoreWithPolicy(w, r, next, c.clock(), pol, nil)
}

// validatedReusable reports whether a just-validated entry may answer r. The
// freshness question is already settled — the origin was contacted during this
// request — so only the keying and the shared-cache authorization rule remain.
func validatedReusable(e *Entry, r *http.Request) bool {
	if e.IsVaryStub || !e.matchesVary(r) {
		return false
	}
	return !hasHeaderField(r.Header, "Authorization") || e.SharedAuthReuse
}

func (c *Cache) validatedReusableWithPolicy(e *Entry, r *http.Request, pol CachePolicy) bool {
	if !validatedReusable(e, r) {
		return false
	}
	if reason := varyRejectionEntry(r, pol.varyGuard, e); reason != "" {
		c.recordDecision(r, reason)
		return false
	}
	if pol.RouteScope != "" || e.RouteScope != "" {
		if e.RouteScope != pol.RouteScope || e.RouteEpoch != pol.RouteEpoch {
			c.recordDecision(r, "route_ownership_mismatch")
			return false
		}
	}
	if pol.BypassAnyCookie || pol.BypassCookieCount > 0 {
		if (e.Evidence == nil || e.Evidence.Flags&evidenceNoRequestCookies == 0) && e.BypassDigest != bypassPolicyDigest(pol) {
			c.recordDecision(r, "route_policy_mismatch")
			return false
		}
	}
	return true
}

func (c *Cache) finishValidation(call *revalidateCall, e *Entry, outcome revalidateOutcome) {
	call.finish(e, outcome, nil)
	c.observeRevalidation(outcome)
}

func openRecordedDiskBody(rec *recorder, published *Entry) (io.ReadCloser, bool) {
	if published != nil && published.diskBody != nil {
		if br, err := published.OpenBody(); err == nil {
			return br, true
		}
	}
	if rec.diskStream != nil {
		return openStreamBody(rec.diskStream, rec.bodyLen)
	}
	return nil, false
}

// writeRecorded forwards a buffered or disk-captured origin response to the
// client. When the response was captured to disk and no readable body handle
// can be opened, it returns false before committing response headers so the
// caller can fall back to streaming from the origin.
func writeRecorded(w http.ResponseWriter, r *http.Request, rec *recorder, published *Entry, state string) bool {
	var diskBody io.ReadCloser
	if r.Method != http.MethodHead && (rec.diskStream != nil || (published != nil && published.diskBody != nil)) {
		var ok bool
		diskBody, ok = openRecordedDiskBody(rec, published)
		if !ok {
			return false
		}
		defer func() { _ = diskBody.Close() }()
	}
	if !middleware.AdmitDownloadDeliveryGET(w, r) {
		return true
	}

	h := w.Header()
	// Set on the first value, Add on the rest — see the identical rule in
	// Cache.serve: a multi-value field still reproduces in full, but a
	// recorded field cannot stack beside a value an outer layer already set on
	// this same map (#332).
	for name, values := range rec.header {
		for i, v := range values {
			if i == 0 {
				h.Set(name, v)
			} else {
				h.Add(name, v)
			}
		}
	}
	if rec.stripTagHeaders && len(rec.tagHeaders) > 0 {
		stripConfiguredTagHeaders(h, rec.tagHeaders)
	}
	h.Del("X-Jul-WAF-Event")
	h.Set("X-Cache", state)
	status := rec.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		if diskBody != nil {
			_, _ = copyWithPooledBuffer(w, diskBody)
			return true
		}
		// lgtm[go/reflected-xss] – This forwards the upstream response body
		// unchanged, together with its own Content-Type. User input flows to the
		// upstream application, which is responsible for sanitizing any output it
		// generates. Buffering it to decide whether a 304 could be served instead
		// does not make the cache the origin of the bytes.
		_, _ = respwriter.WriteBufferedBody(w, r, rec.body.Bytes())
	}
	return true
}
