// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build grpc

package handler

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"strings"

	"golang.org/x/net/http2"

	"jul/internal/respwriter"
	"jul/internal/streamevidence"
	"jul/internal/upstream"
)

type nativeGRPCKey struct{}

func nativeGRPCFrom(ctx context.Context) *streamevidence.Handle {
	h, _ := ctx.Value(nativeGRPCKey{}).(*streamevidence.Handle)
	return h
}

func observeNativeGRPC(route, pool, scheme string) func(http.ResponseWriter, *http.Request) (*http.Request, func(error)) {
	return func(w http.ResponseWriter, req *http.Request) (*http.Request, func(error)) {
		source := streamevidence.SourceFrom(req.Context())
		if source.Store == nil {
			return req, nil
		}
		h := beginNativeGRPC(w, req, source, route, pool, scheme, "route_admission")
		ctx := req.Context()
		source.FenceDecision(h)
		if h.Retained() {
			req = req.WithContext(context.WithValue(ctx, nativeGRPCKey{}, h))
			if req.Body != nil && req.Body != http.NoBody {
				req.Body = &grpcMessageReader{ReadCloser: req.Body, observation: h, up: true}
			}
		}
		return req, func(admissionErr error) {
			if admissionErr != nil {
				switch {
				case errors.Is(admissionErr, upstream.ErrRetired):
					grpcEvidenceOutcome(h, "admission_retired", "", "admission_waiter_retired")
				case ctx.Err() != nil:
					grpcEvidenceAttempt(h, upstream.ClassifyAttemptError(admissionErr, ctx, ctx), admissionErr, false)
				default:
					grpcEvidenceOutcome(h, "admission_refused", "", string(upstream.ReasonFor(admissionErr, ctx)))
				}
			} else {
				h.Update(func(r *streamevidence.Record) {
					if r.Outcome == "" && r.Headers {
						r.Outcome = "no_attributable_status"
						switch ctx.Err() {
						case context.Canceled:
							r.Outcome, r.Reason = "local_context_canceled", string(upstream.ReasonClientCancelled)
						case context.DeadlineExceeded:
							r.Outcome, r.Reason = "local_context_deadline", string(upstream.ReasonClientDeadline)
						}
					}
				})
			}
			if respwriter.EntryWithdrawalCanceled(ctx) {
				grpcEvidenceOutcome(h, "route_withdrawn", "", "serving_entry_withdrawn")
			}
			h.Finish("", "", "")
		}
	}
}

func beginNativeGRPC(w http.ResponseWriter, req *http.Request, source streamevidence.Source, route, pool, scheme, stage string) *streamevidence.Handle {
	h := source.Store.Start(streamevidence.Record{
		Scope:      streamevidence.Scope{Protocol: "grpc", Listen: source.Listen, Route: route, Pool: pool, Scheme: scheme},
		Generation: source.Generation, Activation: source.Activation, Stage: stage,
		TimeoutAdvertised: validGRPCTimeout(req.Header.Values("Grpc-Timeout")),
	}, true)
	if h.Retained() {
		w.Header().Set(streamevidence.GRPCReferenceHeader, h.Reference())
	}
	return h
}

func observeNativeGRPCBodyLimit(route, pool, scheme string) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		source := streamevidence.SourceFrom(req.Context())
		if source.Store != nil {
			h := beginNativeGRPC(w, req, source, route, pool, scheme, "request_body_limit")
			h.Finish("", "local_request_body_limit", "client_max_body_size")
		}
	}
}
func validGRPCTimeout(values []string) bool {
	if len(values) != 1 {
		return false
	}
	v := values[0]
	return len(v) >= 2 && len(v) <= 9 &&
		strings.ContainsRune("HMSmun", rune(v[len(v)-1])) &&
		strings.Trim(v[:len(v)-1], "0123456789") == ""
}

func grpcEvidenceOutcome(h *streamevidence.Handle, outcome, status, reason string) {
	h.Update(func(r *streamevidence.Record) {
		if outcome == "local_request_body_limit" || (r.Outcome != "upstream_status" && r.Outcome != "local_request_body_limit") {
			r.Outcome, r.Status, r.Reason = outcome, status, reason
		}
	})
}

func grpcEvidenceAttempt(h *streamevidence.Handle, classification upstream.AttemptClassification, err error, body bool) {
	if !h.Retained() {
		return
	}
	outcome, reason := "no_attributable_status", string(classification.Reason())
	switch classification.Origin() {
	case upstream.OriginClientCancellation:
		outcome = "local_context_canceled"
	case upstream.OriginClientDeadline:
		outcome = "local_context_deadline"
	case upstream.OriginClientRequest:
		outcome = "client_request_body_failed"
	case upstream.OriginJulTimeout:
		outcome = "local_attempt_timeout"
	case upstream.OriginJulPolicy:
		outcome = "local_dispatch_failure"
	case upstream.OriginBackendIdentity:
		outcome = "upstream_identity_failure"
	case upstream.OriginBackendTransport, upstream.OriginBackendProtocol:
		outcome = "upstream_transport_failure"
		var reset http2.StreamError
		if errors.As(err, &reset) {
			reason = "http2_stream_reset"
		} else if body {
			reason = "upstream_body_ended"
		}
	}
	grpcEvidenceOutcome(h, outcome, "", reason)
}

// grpcMessageReader observes complete wire envelopes without decoding,
// buffering or retaining message data. Read and Close remain transport owned.
type grpcMessageReader struct {
	io.ReadCloser
	observation *streamevidence.Handle
	response    *http.Response
	context     context.Context
	remaining   uint32
	header      [5]byte
	used        int
	up, invalid bool
}

func (r *grpcMessageReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	eof := err == io.EOF
	if eof && r.response != nil {
		r.response.Trailer.Del(streamevidence.GRPCReferenceHeader)
	}
	if !r.observation.Retained() {
		return n, err
	}
	if r.up && err != nil && !eof {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			grpcEvidenceOutcome(r.observation, "local_request_body_limit", "", "client_max_body_size")
		}
	}
	var messages uint64
	for b := p[:n]; len(b) > 0 && !r.invalid; {
		if r.remaining > 0 {
			take := min(uint64(len(b)), uint64(r.remaining))
			r.remaining -= uint32(take)
			b = b[take:]
			if r.remaining == 0 {
				messages++
			}
			continue
		}
		copied := copy(r.header[r.used:], b)
		b, r.used = b[copied:], r.used+copied
		if r.used == len(r.header) {
			r.invalid = r.header[0] > 1
			r.remaining, r.used = binary.BigEndian.Uint32(r.header[1:]), 0
			if !r.invalid && r.remaining == 0 {
				messages++
			}
		}
	}
	if messages > 0 {
		r.observation.Progress(r.up, messages)
	}
	if r.up && eof {
		r.observation.InputEnded()
	} else if r.response != nil {
		if eof {
			if status, ok := nativeGRPCStatusAtEnd(r.response); ok {
				grpcEvidenceOutcome(r.observation, "upstream_status", status.String(), "")
			} else if localErr := r.context.Err(); localErr != nil {
				grpcEvidenceAttempt(r.observation, upstream.ClassifyAttemptError(localErr, r.context, r.context), localErr, true)
			} else {
				grpcEvidenceOutcome(r.observation, "no_attributable_status", "", "")
			}
		} else if err != nil {
			grpcEvidenceAttempt(r.observation, upstream.ClassifyAttemptError(err, r.context, r.context), err, true)
		}
	}
	return n, err
}
