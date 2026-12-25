// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"net"
	"slices"
	"strings"
	"time"

	"jul/internal/adminapi"
	"jul/internal/redact"
	"jul/internal/server"
)

const maxHTTP3Listeners = 32

func validHTTP3Listener(s string) bool {
	return validTriageListener(s) && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.[]:%") == ""
}

func normalizeHTTP3DiagnosisScope(sc adminapi.DiagnosisScope, req adminapi.DiagnoseRequest) (adminapi.DiagnosisScope, string) {
	if sc.Method != "" || sc.Scheme != "" || sc.Path != "" || sc.RequestID != "" ||
		sc.IntendedTarget != "" || sc.Pool != "" || sc.PoolScheme != "" ||
		sc.EventID != "" || sc.TraceID != "" || req.SentUnder != nil {
		return sc, "http3 diagnosis accepts only listen, host and an optional target"
	}
	if sc.Listen != "" && !validHTTP3Listener(sc.Listen) {
		return sc, "listen must be a safe listener address"
	}
	sc.Host = strings.TrimSuffix(strings.ToLower(sc.Host), ".")
	if ip := http3HostIP(sc.Host); ip != nil && strings.Contains(sc.Host, ":") {
		sc.Host = "[" + strings.Trim(sc.Host, "[]") + "]"
	}
	if sc.Host != "" && (len(sc.Host) > 253 || redact.Global().Overlaps(sc.Host) ||
		http3HostIP(sc.Host) == nil && !validDiagnosisDNSName(sc.Host)) {
		return sc, "host must be a DNS name or IP address without a port"
	}
	return sc, ""
}

func http3HostIP(host string) net.IP {
	if ip, ok := strings.CutPrefix(host, "["); ok {
		if ip, ok = strings.CutSuffix(ip, "]"); ok && strings.Contains(ip, ":") {
			return net.ParseIP(ip)
		}
	}
	return net.ParseIP(host)
}

func (s *Server) readHTTP3Diagnosis(ctx context.Context, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool) adminapi.Diagnosis {
	d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "The listener is not present in the serving snapshot."
	d.NextCheck = adminapi.DiagnosisNextCheck{
		Confirm: "Identify the serving listener by its configured address. Recheck it after a native restart when QUIC cannot accept new connections.",
		Docs:    "docs/http3.md#diagnose-a-listener",
	}
	if live.ActivationID == 0 || ctx.Err() != nil || !authorized() {
		return d
	}
	out := &adminapi.DiagnosisHTTP3{
		ActivationID: live.ActivationID,
		Compiled:     s.deps.HTTP3Compiled,
		Listeners:    []string{},
	}
	d.HTTP3 = out
	d.Provenance.EvidenceReads++
	var candidates []string
	if d.Scope.Host != "" {
		rt, err := s.diagnoseRouters.get(live.Generation, live.EffectiveConfig)
		if err != nil {
			d.Summary = "The installed host selection could not be verified."
			return d
		}
		if d.Scope.Listen == "" {
			for _, addr := range rt.NamedListenersForHost(d.Scope.Host) {
				if _, installed := live.Listeners[addr]; installed {
					candidates = append(candidates, addr)
				}
			}
		}
		if len(candidates) == 0 {
			candidates = rt.ListenersForHost(d.Scope.Host)
		}
	} else {
		for addr := range live.Listeners {
			candidates = append(candidates, addr)
		}
		slices.Sort(candidates)
	}
	for _, addr := range candidates {
		if _, bound := live.Listeners[addr]; !bound || !validHTTP3Listener(addr) {
			continue
		}
		if len(out.Listeners) == maxHTTP3Listeners {
			out.MoreListeners = true
			break
		}
		out.Listeners = append(out.Listeners, addr)
	}
	addr := d.Scope.Listen
	if addr == "" {
		switch {
		case d.Scope.Host == "":
			d.Code, d.Summary = adminapi.DiagnosisHTTP3Listeners, "Select a bound listener to inspect its HTTP/3 state."
			d.Conclusion, d.Freshness.State = adminapi.ConclusionObserved, "current"
			return d
		case len(out.Listeners) == 1:
			addr = out.Listeners[0]
		case len(out.Listeners) > 1:
			d.Code, d.Summary = adminapi.DiagnosisAmbiguous, "Multiple serving listeners accept this host. Specify the listener address."
			return d
		default:
			d.Summary = "No bound listener accepting this host could be verified."
			return d
		}
	} else if d.Scope.Host != "" && !slices.Contains(candidates, addr) {
		d.Summary = "The listener does not accept the supplied host in the serving snapshot."
		return d
	}
	bound, ok := live.Listeners[addr]
	if !ok || ctx.Err() != nil || !authorized() {
		return d
	}
	d.Scope.Listen = addr
	if d.Scope.Host != "" && http3HostIP(d.Scope.Host) == nil {
		d.Scope.SNI = d.Scope.Host
	}
	state := bound.HTTP3State()
	view := &adminapi.DiagnosisHTTP3Listener{
		Source: "listener.quic", Listen: addr, TLS: bound.TLSEnabled, Configured: state.Configured,
		QUICState: "disabled", AltSvc: state.AltSvcMode, Failure: string(state.Failure),
		FailedAt: adminapi.Timestamp(state.FailedAt), WindowSeconds: int(server.ListenerProtocolWindow.Seconds()),
		TCPObservation: "quiet", HTTP3Observation: "quiet",
		Observations: []adminapi.DiagnosisHTTP3ProtocolObservation{},
	}
	if !bound.TLSEnabled {
		view.TCPObservation, view.HTTP3Observation = "unavailable", "unavailable"
	}
	out.Listener = view
	now := time.Now()
	for _, ev := range bound.ProtocolObservations(live.ActivationID, now) {
		observation := "current"
		switch {
		case ev.ActivationID != live.ActivationID:
			observation = "superseded"
		case ev.Protocol == "h3" && state.Failure != "":
			observation = "acceptor_degraded"
		case ev.Protocol == "h3" && ev.ConnectionActivation != ev.ActivationID:
			observation = "older_connection"
			if ev.ConnectionActivation == 0 {
				observation = "connection_activation_unknown"
			}
			view.HTTP3Observation = "fresh_connection_unverified"
		case ev.Protocol == "h3":
			view.HTTP3Observation = "observed"
		default:
			view.TCPObservation = "observed"
		}
		view.Observations = append(view.Observations, adminapi.DiagnosisHTTP3ProtocolObservation{
			Protocol: ev.Protocol, ActivationID: ev.ActivationID, ConnectionActivation: ev.ConnectionActivation,
			State: observation, Time: adminapi.Timestamp(ev.At),
		})
	}
	d.Provenance.RecordsRead += len(view.Observations)
	d.Limitations = []string{
		"Protocol samples cover local HTTP handler completions on the TLS listener, not successful delivery to the client or a particular route, SNI, response status or origin. Only a QUIC connection started in the current activation can verify fresh local H3 serving.",
		"One sample per protocol per activation is retained for up to two sampled activations and 60 seconds. Updates coalesce for one second; a fresh QUIC connection can immediately replace a reused one. A missing sample does not prove no traffic.",
		"TCP traffic alone cannot prove an H3 attempt or fallback by the same client. External UDP reachability, client Alt-Svc cache and external trust are unknown.",
		"Alt-Svc is the local TCP advertisement state, not proof of the header received by a client. Without a local advertisement an origin may send its own. The admission cap does not report QUIC library or network refusals.",
	}
	d.NextCheck = adminapi.DiagnosisNextCheck{
		Confirm: "From the affected network, independently check a new TLS-verified H3 exchange and a TCP/H2 control on this listener. Compare fresh samples and the current Alt-Svc after recovery.",
		Docs:    "docs/http3.md#diagnose-a-listener",
		Jul: []adminapi.DiagnosisNativeCheck{
			{CLI: "jul diagnose --question tls --listen " + addr + tlsSNISuffix(d.Scope.SNI), API: "POST /api/v1/diagnose", Permission: "status:read, observability:read", Purpose: "Inspect the installed TLS policy and local client-authentication evidence."},
			{CLI: "jul diagnose --question admission --listen " + addr, API: "POST /api/v1/diagnose", Permission: "status:read, observability:read", Purpose: "Inspect the native TCP and QUIC connection-cap owners."},
		},
	}
	admission := s.readAdmission(ctx, live, d, authorized)
	d.Admission = admission.Admission
	d.Provenance.EvidenceReads = admission.Provenance.EvidenceReads
	if bound.TLSEnabled {
		tls := s.readTLSDiagnosis(ctx, live, d, authorized, false, true)
		d.TLS = tls.TLS
		switch tls.Code {
		case adminapi.DiagnosisTLSMaterialObserved, adminapi.DiagnosisTLSExpired,
			adminapi.DiagnosisTLSNotYetValid, adminapi.DiagnosisTLSNameMismatch:
			view.CertificateVerdict = tls.Code
		}
		d.Provenance.EvidenceReads += tls.Provenance.EvidenceReads
		if tls.TLS.ClientAuth != nil {
			d.Provenance.RecordsRead += len(tls.TLS.ClientAuth.Observations)
		}
	}
	if bound.HTTP3State() != state {
		d.HTTP3, d.Admission, d.TLS = nil, nil, nil
		d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "The listener's QUIC state changed during the read. Diagnose again."
		return d
	}
	d.Code, d.Summary = classifyHTTP3(view, out.Compiled, state, d.Admission, d.TLS)
	d.Conclusion, d.Freshness.State, d.Freshness.ObservedAt = adminapi.ConclusionObserved, "current", adminapi.Timestamp(now)
	return d
}

func tlsSNISuffix(sni string) string {
	if sni != "" {
		return " --sni " + sni
	}
	return ""
}

func classifyHTTP3(v *adminapi.DiagnosisHTTP3Listener, compiled bool, state server.ListenerHTTP3State, admission *adminapi.DiagnosisAdmission, tls *adminapi.DiagnosisTLS) (code, summary string) {
	switch {
	case !compiled:
		v.QUICState, v.HTTP3Observation = "capability_unavailable", "unavailable"
		return adminapi.DiagnosisHTTP3Unavailable, "This build does not include HTTP/3."
	case !v.TLS || !state.Configured:
		v.HTTP3Observation = "unavailable"
		return adminapi.DiagnosisHTTP3Disabled, "HTTP/3 is not enabled on this listener."
	case state.Failure == server.HTTP3AddressInUse || state.Failure == server.HTTP3BindFailed:
		v.QUICState, v.HTTP3Observation = "bind_failed", "unavailable"
		return adminapi.DiagnosisHTTP3BindFailed, "Jul could not bind the local QUIC socket. TCP remains bound; clear the bind condition and restart Jul."
	case state.Failure != "":
		v.QUICState, v.HTTP3Observation = "degraded", "unavailable"
		return adminapi.DiagnosisHTTP3Degraded, "Jul stopped accepting QUIC connections. TCP remains bound; retry HTTP/3 after an authorized restart."
	case !state.Active:
		v.QUICState = "not_active"
		return adminapi.DiagnosisHTTP3NotActive, "HTTP/3 is configured but is not active on this listener."
	}
	v.QUICState = "accepting"
	if admission != nil {
		for _, gate := range admission.Transports {
			if gate.Transport == "quic" && gate.Queue != nil && gate.Queue.Waiting > 0 {
				return adminapi.DiagnosisHTTP3Queued, "The local QUIC connection cap is currently queueing connections before HTTP/3 serving."
			}
		}
	}
	if v.HTTP3Observation == "observed" {
		return adminapi.DiagnosisHTTP3Observed, "Jul observed a recent local HTTP/3 handler completion in this activation."
	}
	if v.HTTP3Observation == "fresh_connection_unverified" {
		return adminapi.DiagnosisHTTP3Quiet, "A local HTTP/3 handler completed, but Jul could not verify a QUIC connection started in this activation."
	}
	if tls != nil && tls.ClientAuth != nil {
		for _, ev := range tls.ClientAuth.Observations {
			switch ev.Outcome {
			case "client_certificate_required", "client_certificate_missing", "client_revoked", "client_san_mismatch",
				"client_unknown_authority", "client_invalid_validity_period", "client_invalid_chain":
				if ev.Transport == "quic" {
					return adminapi.DiagnosisHTTP3TLSRefused, "Jul recorded a local client-certificate refusal on QUIC."
				}
			}
		}
	}
	return adminapi.DiagnosisHTTP3Quiet, "HTTP/3 is active but no recent local H3 handler completion was retained for this activation."
}
