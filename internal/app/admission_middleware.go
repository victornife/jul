// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package app

import (
	"crypto/sha256"
	"log/slog"
	"net/http"

	"jul/internal/clientaddr"
	"jul/internal/middleware"
)

func admissionMiddleware(binding *admissionBinding, fallback middleware.ClientCertVerifier, logger *slog.Logger, observe func(string)) middleware.Middleware {
	if binding == nil {
		return nil
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			class, caller := binding.classify(r, fallback)
			release, decision, result, err := binding.admit(class, caller)
			outcome := binding.state.recordDecision(result, err)
			if observe != nil {
				observe(outcome)
			}
			if err != nil {
				if logger != nil {
					logger.Error("early admission failed", "policy", binding.name, "error", err)
				}
				http.Error(w, "500 Internal Server Error", http.StatusInternalServerError)
				return
			}
			switch result {
			case admissionRateLimited:
				middleware.RecordHTTPOutcome(r.Context(), middleware.HTTPAdmissionRefused, http.StatusTooManyRequests)
				middleware.RecordTrafficDecision(r.Context(), middleware.TrafficAdmissionRate)
				admissionRetryAfter(w, decision.RetryAfter)
				http.Error(w, "429 Too Many Requests", http.StatusTooManyRequests)
				return
			case admissionOverloaded:
				middleware.RecordHTTPOutcome(r.Context(), middleware.HTTPAdmissionRefused, http.StatusServiceUnavailable)
				middleware.RecordTrafficDecision(r.Context(), middleware.TrafficAdmissionCapacity)
				http.Error(w, "503 Service Unavailable", http.StatusServiceUnavailable)
				return
			case admissionStale:
				middleware.RecordHTTPOutcome(r.Context(), middleware.HTTPAdmissionRefused, http.StatusServiceUnavailable)
				middleware.RecordTrafficDecision(r.Context(), middleware.TrafficAdmissionStale)
				w.Header().Set("Retry-After", "1")
				http.Error(w, "503 Service Unavailable", http.StatusServiceUnavailable)
				return
			}
			defer release()
			next.ServeHTTP(w, r)
		})
	}
}

func (b *admissionBinding) classify(r *http.Request, fallback middleware.ClientCertVerifier) (string, string) {
	if len(b.certificates) > 0 && r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
		verifier := middleware.ClientCertVerifierFrom(r.Context())
		if verifier == nil {
			verifier = fallback
		}
		if verifier != nil {
			verified, err := verifier(r.TLS, false)
			if err == nil && verified {
				sum := sha256.Sum256(r.TLS.PeerCertificates[0].Raw)
				if class := admissionClassForCertificate(b, sum); class != "" {
					return class, "certificate:" + admissionCertificateKey(sum)
				}
			}
		}
	}

	if id, ok := clientaddr.FromContext(r.Context()); ok {
		if id.Attributed() && id.Client.IsValid() {
			return "public", "client:" + id.Client.String()
		}
		if id.Peer.IsValid() {
			return "public", "unattributed:" + id.Peer.String()
		}
	}
	if peer := clientaddr.PeerFromRemoteAddr(r.RemoteAddr); peer.IsValid() {
		return "public", "unattributed:" + peer.String()
	}
	return "public", "unknown:" + r.RemoteAddr
}
