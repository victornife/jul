// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"net"
	"net/http"
	"strings"
	"time"

	"jul/internal/adminapi"
	"jul/internal/rbac"
	"jul/internal/redact"
	"jul/internal/server"
)

func (s *Server) mayCheckClientTLS(r *http.Request) bool {
	auth := s.requestAdminSnapshot(r)
	return auth.mode != authModeOpen && auth == s.currentAuth() && callerHas(r, rbac.DiagnoseTLSCheck)
}

func normalizeTLSDiagnosisScope(sc adminapi.DiagnosisScope, req adminapi.DiagnoseRequest) (adminapi.DiagnosisScope, string) {
	if sc.Method != "" || sc.Scheme != "" || sc.Host != "" || sc.Path != "" ||
		sc.RequestID != "" || sc.IntendedTarget != "" || sc.Pool != "" || sc.PoolScheme != "" ||
		sc.EventID != "" || sc.TraceID != "" || req.SentUnder != nil {
		return sc, "tls diagnosis accepts only listen, sni, tls_check and an optional target"
	}
	sc.SNI = strings.ToLower(strings.TrimSpace(req.SNI))
	if _, port, err := net.SplitHostPort(sc.Listen); err != nil || port == "" || len(sc.Listen) > 261 ||
		strings.ContainsAny(sc.Listen, " \t\r\n") || redact.Global().Overlaps(sc.Listen) {
		return sc, "tls diagnosis requires an explicit listener address"
	}
	sc.RouteID = strings.TrimSpace(req.RouteID)
	if sc.RouteID != "" && !validDiagnosisTLSName(sc.RouteID) {
		return sc, "tls diagnosis requires a safe native route ID"
	}
	if sc.SNI == "" {
		if req.TLSCheck {
			return sc, "tls_check requires a DNS name for sni"
		}
		return sc, ""
	}
	if len(sc.SNI) > 253 || net.ParseIP(sc.SNI) != nil || redact.Global().Overlaps(sc.SNI) {
		return sc, "tls diagnosis requires a DNS name for sni"
	}
	if !validDiagnosisDNSName(sc.SNI) {
		return sc, "sni must be a DNS name without a port or wildcard"
	}
	sc.TLSCheck = req.TLSCheck
	return sc, ""
}

func validDiagnosisDNSName(name string) bool {
	for label := range strings.SplitSeq(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' ||
			strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return false
		}
	}
	return true
}

func (s *Server) readTLSDiagnosis(ctx context.Context, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool, mayCheck, mayReadHistory bool) adminapi.Diagnosis {
	d.Code = adminapi.DiagnosisObservationUnavailable
	d.Summary = "The selected listener is not bound in the serving snapshot."
	d.TLS = &adminapi.DiagnosisTLS{Intent: "unknown", Handshake: "not_observed"}
	d.Limitations = []string{"Installed material does not prove an earlier client handshake or trust-chain verification."}
	d.NextCheck = adminapi.DiagnosisNextCheck{
		Confirm: "Inspect the listener in Certificates. Verify client trust and SNI separately.",
		Jul: []adminapi.DiagnosisNativeCheck{
			{API: "GET /api/certs", Permission: "status:read", Purpose: "Inspect native certificate inventory."},
		},
		Docs: "docs/reload-semantics.md#tls-pki-acme-and-http3",
	}
	d.Provenance.EvidenceReads = 1
	bound, ok := live.Listeners[d.Scope.Listen]
	if !ok {
		if live.EffectiveConfig != nil {
			for _, stream := range live.EffectiveConfig.Streams {
				if stream.Listen == d.Scope.Listen {
					d.TLS.Intent = "configured_stream"
					d.Summary = "This address is configured for stream forwarding. Jul does not terminate TLS on stream listeners."
					d.Limitations = append(d.Limitations, "This does not verify a stream bind or a TLS handshake with the downstream endpoint.")
					break
				}
			}
		}
		return d
	}
	if !bound.TLSEnabled {
		d.TLS.Intent = "plaintext"
		d.Summary = "The selected listener does not terminate TLS."
		return d
	}
	var routeRequiresClientCert *bool
	if d.Scope.RouteID != "" {
		i, j, ok := proposalRouteIndex(live.EffectiveConfig, d.Scope.RouteID)
		if !ok || live.EffectiveConfig.Servers[i].Listen != d.Scope.Listen {
			d.Summary = "The route ID does not identify one serving location on the selected TLS listener."
			return d
		}
		routeRequiresClientCert = new(live.EffectiveConfig.Servers[i].Locations[j].RequireClientCert)
		d.Limitations = append(d.Limitations, "The route policy does not correlate listener observations to that route or prove that a request selected it.")
	}
	policy := bound.ClientAuthPolicy()
	d.TLS.ClientAuth = &adminapi.DiagnosisClientAuth{
		Mode: policy.Mode, CAEntries: policy.CAEntries, CRLs: policy.CRLs, SANEntries: policy.SANEntries,
		State: "not_observed", HTTP3: "disabled", RouteRequiresClientCert: routeRequiresClientCert,
	}
	h3 := bound.HTTP3State()
	switch {
	case !server.HTTP3Compiled():
		d.TLS.ClientAuth.HTTP3 = "not_compiled"
	case h3.Failure != "":
		d.TLS.ClientAuth.HTTP3 = "degraded"
	case h3.Active:
		d.TLS.ClientAuth.HTTP3 = "serving"
	}
	clientAuth := policy.Mode != "none"
	renewalDomain := false
	vhosts := 0
	if live.EffectiveConfig != nil {
		for _, vhost := range live.EffectiveConfig.Servers {
			if vhost.Listen != d.Scope.Listen {
				continue
			}
			vhosts++
			for _, loc := range vhost.Locations {
				d.TLS.ClientAuth.HasProtectedLocations = d.TLS.ClientAuth.HasProtectedLocations || loc.RequireClientCert
			}
			if vhost.TLS == nil || !vhost.TLS.Enabled {
				continue
			}
			if ca := vhost.TLS.ClientAuth; ca != nil && ca.Mode != "" && ca.Mode != "none" {
				clientAuth = true
			}
			if vhost.TLS.ACME != nil && vhost.TLS.ACME.Enabled {
				d.TLS.Intent = "acme"
				for _, domain := range vhost.TLS.ACME.Domains {
					renewalDomain = renewalDomain || strings.EqualFold(strings.TrimSuffix(domain, "."), d.Scope.SNI)
				}
			} else if d.TLS.Intent != "acme" {
				d.TLS.Intent = "file"
			}
		}
		d.TLS.ClientAuth.SharedListener = vhosts > 1
		if !mayReadHistory {
			d.TLS.ClientAuth.State = "permission_denied"
		} else if !clientAuth {
			d.TLS.ClientAuth.State = "disabled"
		} else if ctx.Err() == nil && authorized() {
			d.Provenance.EvidenceReads++
			events, truncated := bound.ClientAuthObservations(live.ActivationID, d.Scope.SNI, time.Now())
			d.TLS.ClientAuth.Truncated = truncated
			for _, event := range events {
				d.TLS.ClientAuth.State = "observed"
				d.TLS.ClientAuth.Observations = append(d.TLS.ClientAuth.Observations, adminapi.DiagnosisClientAuthObservation{
					Time: adminapi.Timestamp(event.At), Stage: event.Stage, Transport: event.Transport,
					Protocol: event.Protocol, Outcome: event.Outcome,
				})
			}
			d.Provenance.RecordsRead += len(events)
		}
		d.Limitations = append(d.Limitations,
			"Client authentication observations cover up to 32 recent local outcomes in the current activation, not all connections or an exact request. They do not establish remote client trust in Jul.")
	}
	if d.Scope.SNI == "" {
		d.Code, d.Summary = adminapi.DiagnosisTLSClientAuthObserved, "Read the installed listener client-authentication policy."
		d.Conclusion, d.Freshness.State = adminapi.ConclusionObserved, "current"
		d.Limitations = append(d.Limitations, "Without SNI, recent outcomes span the listener. No SNI-specific server certificate was selected.")
		return d
	}
	material, ok := bound.ClientTLSMaterial(d.Scope.SNI)
	if !ok {
		d.Summary = "No installed static leaf can be established for the selected listener and SNI."
		if d.TLS.ClientAuth.State == "observed" {
			d.Code = adminapi.DiagnosisTLSClientAuthObserved
			d.Conclusion, d.Freshness.State = adminapi.ConclusionObserved, "current"
			d.Limitations = append(d.Limitations, d.Summary)
			d.Summary = "Read recent local client-authentication outcomes for this listener and SNI."
		}
		if d.TLS.Intent == "acme" {
			d.Limitations = append(d.Limitations, "ACME inventory and domain renewal history do not identify the leaf selected for an individual handshake. Diagnose does not trigger issuance.")
			if renewalDomain && mayReadHistory && s.deps.CertRenewalObservation != nil && ctx.Err() == nil && authorized() {
				d.Provenance.EvidenceReads++
				at, success := s.deps.CertRenewalObservation(d.Scope.SNI)
				if !at.IsZero() {
					detail := "Latest process-local domain renewal failed."
					if success {
						detail = "Latest process-local domain renewal succeeded."
					}
					d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{
						Type: "observed", Source: "tls.renewal_history", Fact: "renewal_observation",
						Detail: detail, Time: adminapi.Timestamp(at),
					})
				}
			}
		}
		return d
	}
	d.TLS.Fingerprint = material.Fingerprint
	d.TLS.NotBefore, d.TLS.NotAfter = adminapi.Timestamp(material.NotBefore), adminapi.Timestamp(material.NotAfter)
	d.TLS.NameMatches = &material.NameMatches
	d.Conclusion, d.Freshness.State = adminapi.ConclusionObserved, "current"
	d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{
		Type: "observed", Source: "tls.installed_provider", Fact: "certificate_selection",
		Generation: live.Generation, Detail: "Selected the installed file leaf using Jul's SNI policy.",
	})
	now := time.Now()
	switch {
	case now.After(material.NotAfter):
		d.Code, d.Summary = adminapi.DiagnosisTLSExpired, "The installed leaf selected for this SNI has expired."
	case now.Before(material.NotBefore):
		d.Code, d.Summary = adminapi.DiagnosisTLSNotYetValid, "The installed leaf selected for this SNI is not yet valid."
	case !material.NameMatches:
		d.Code, d.Summary = adminapi.DiagnosisTLSNameMismatch, "The installed leaf selected for this SNI does not cover that name."
	default:
		d.Code, d.Summary = adminapi.DiagnosisTLSMaterialObserved, "The installed leaf covers the SNI and is within its validity period."
	}
	if d.Code != adminapi.DiagnosisTLSMaterialObserved {
		d.NextCheck.Confirm = "Check the listener's certificate binding and SNI. If the file certificate needs rotation, replace the approved pair and perform the native reload separately."
	}
	if d.Scope.TLSCheck && ctx.Err() == nil && authorized() {
		if s.liveSnapshot().ActivationID != live.ActivationID {
			return d
		}
		d.TLS.Handshake = "unsupported_listener"
		if !clientAuth {
			d.TLS.Handshake = bound.CheckClientTLS(ctx, d.Scope.SNI, material)
		}
		switch d.TLS.Handshake {
		case "unsupported_listener":
			d.Limitations = append(d.Limitations, "The check is restricted to direct, loopback TCP TLS listeners without configured client authentication.")
		case "material_changed":
			d.Limitations = append(d.Limitations, "The peer leaf did not match the pinned installed material; no handshake result is attributed to it.")
		case "unattributed_handshake_failure":
			d.Limitations = append(d.Limitations, "The handshake failed without verified peer material; the cause is unknown.")
		case "connection_failed":
			d.Limitations = append(d.Limitations, "The TCP connection failed before a TLS handshake could be observed.")
		default:
			d.Code = adminapi.DiagnosisTLSHandshakeObserved
			d.Summary = "The explicitly requested TCP TLS check returned a result before any HTTP request."
			d.Provenance.EvidenceReads++
			d.Evidence = append(d.Evidence, adminapi.DiagnosisEvidence{
				Type: "observed", Source: "tls.local_check", Fact: "handshake_check",
				Detail: d.TLS.Handshake, Generation: live.Generation, Time: adminapi.Timestamp(time.Now()),
			})
		}
		d.Limitations = append(d.Limitations, "The local check uses system trust, no client certificate, and no HTTP or QUIC. It cannot reproduce an external client's network or trust store.")
	} else if mayCheck && !clientAuth && bound.CanCheckClientTLS() {
		d.NextCheck.Jul = append(d.NextCheck.Jul, adminapi.DiagnosisNativeCheck{
			CLI: "jul diagnose --question tls --listen LISTEN --sni NAME --tls-check",
			API: "POST /api/v1/diagnose", Permission: string(rbac.DiagnoseTLSCheck),
			Purpose: "Explicitly run one eligible local TLS check.",
		})
	}
	return d
}
