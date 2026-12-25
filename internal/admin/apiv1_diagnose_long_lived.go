// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"context"
	"encoding/hex"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/redact"
	"jul/internal/server"
	"jul/internal/streamevidence"
	"jul/internal/upstream"
)

const (
	streamScopeLimit        = 64
	streamSelectorLabelSize = 512
	streamObserved          = "stream.observed"
)

func normalizeLongLivedScope(sc adminapi.DiagnosisScope, req adminapi.DiagnoseRequest) (adminapi.DiagnosisScope, string) {
	sc.Transport, sc.StreamRef = strings.ToLower(strings.TrimSpace(req.Transport)), strings.TrimSpace(req.StreamRef)
	if sc.Method != "" || sc.Host != "" || sc.Path != "" || sc.Scheme != "" || sc.RequestID != "" ||
		sc.IntendedTarget != "" || sc.EventID != "" || sc.TraceID != "" || sc.WindowSec != 0 ||
		req.Change != nil || req.SNI != "" || req.TLSCheck || req.ApplyID != "" || req.SentUnder != nil {
		return sc, "long-lived diagnosis accepts only a native scope, gRPC stream reference and optional target"
	}
	validPool := validDiagnosisPool
	if sc.Question == adminapi.DiagnosisQuestionStream {
		validPool = validStreamDiagnosisPool
	}
	if len(sc.Listen) > 256 || strings.ContainsAny(sc.Listen, "\x00\r\n\t") ||
		(sc.RouteID != "" && !validTriageRouteID(sc.RouteID)) || (sc.Pool != "" && !validPool(sc.Pool)) {
		return sc, "invalid long-lived listener, route ID or upstream name"
	}

	if sc.Question == adminapi.DiagnosisQuestionStream {
		if sc.StreamRef != "" || sc.PoolScheme != "" || (sc.Transport != "" && sc.Transport != "tcp" && sc.Transport != "udp") {
			return sc, "L4 diagnosis accepts tcp or udp transport and does not support exact references or pool schemes"
		}
		return sc, ""
	}
	if sc.Transport != "" || (sc.PoolScheme != "" && sc.PoolScheme != "http" && sc.PoolScheme != "https") {
		return sc, "gRPC diagnosis accepts optional http or https pool scheme, not an L4 transport"
	}
	if sc.StreamRef != "" && !validGRPCStreamReference(sc.StreamRef) {
		return sc, "invalid Jul-Stream-Reference"
	}
	return sc, ""
}

func validStreamDiagnosisPool(name string) bool {
	return len(name) <= streamSelectorLabelSize && utf8.ValidString(name) &&
		strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) == -1 &&
		!redact.Global().Overlaps(name)
}

func validGRPCStreamReference(ref string) bool {
	rest, ok := strings.CutPrefix(ref, "gs_")
	prefix, serial, split := strings.Cut(rest, "_")
	if !ok || !split || len(prefix) != 16 || len(serial) < 1 || len(serial) > 16 || ref != strings.ToLower(ref) {
		return false
	}
	_, e1 := hex.DecodeString(prefix)
	n, e2 := strconv.ParseUint(serial, 16, 64)
	return e1 == nil && e2 == nil && n > 0 && strconv.FormatUint(n, 16) == serial
}

func (s *Server) readLongLivedDiagnosis(ctx context.Context, live server.LiveSnapshot, d adminapi.Diagnosis, authorized func() bool, pin *func() func()) adminapi.Diagnosis {
	grpc := d.Scope.Question == adminapi.DiagnosisQuestionGRPCStream
	caps := s.buildCapabilities()
	owner, docs, capability := "l4_stream_server", "docs/stream.md", "stream_proxy"
	if grpc {
		owner, docs, capability = "native_grpc_proxy", "docs/grpc-proxy.md", "grpc"
	}
	l := &adminapi.DiagnosisLongLived{
		Owner: owner, State: "unavailable", ActiveCapacity: streamevidence.Capacity,
		RecentCapacity: streamevidence.Capacity, WindowSeconds: int(streamevidence.Window.Seconds()),
		Installed: []adminapi.DiagnosisStreamScope{}, Population: []adminapi.DiagnosisStreamPopulation{},
	}
	d.LongLived = l
	d.NextCheck.Docs = docs
	if (!grpc && !caps.StreamProxy) || (grpc && !caps.GRPC) {
		l.State, d.Code, d.Summary = "unsupported", "stream.capability_unavailable", "This build has no "+capability+" runtime owner."
		d.NextCheck.Confirm = "Check the capabilities of the binary serving this node before selecting a scope."
		d.NextCheck.Jul = []adminapi.DiagnosisNativeCheck{
			{CLI: "jul status --json", API: "GET /api/v1/status", Permission: "status:read", Purpose: "Identify the serving build and capabilities."},
			{CLI: "jul capabilities --json", Purpose: "Identify the local binary's optional runtimes."},
		}
		return d
	}
	d.Code, d.Summary = adminapi.DiagnosisObservationUnavailable, "The native evidence owner did not provide a serving snapshot."
	d.Limitations = []string{
		"Retained units are a bounded sample, not a rate, a health-check denominator or proof of peer delivery. Missing evidence is unknown.",
		"Active entries may outlive the recent terminal window. Older publications are shown separately and do not establish recovery.",
	}
	d.NextCheck.Confirm = "After clearing the owning condition, originate separate traffic on the intended current scope and a healthy control. Verify what the peer received."
	d.NextCheck.Jul = []adminapi.DiagnosisNativeCheck{
		{CLI: "jul diagnose --question " + d.Scope.Question + " --json", API: "POST /api/v1/diagnose", Permission: "status:read, observability:read", Purpose: "Discover installed scopes and read passive evidence."},
		{CLI: "jul status --json", API: "GET /api/v1/status", Permission: "status:read", Purpose: "Confirm node boot and current serving target."},
	}
	filter := streamevidence.Scope{Protocol: d.Scope.Transport, Listen: d.Scope.Listen, Pool: d.Scope.Pool, Route: d.Scope.RouteID, Scheme: d.Scope.PoolScheme}
	var inv streamevidence.Inventory
	var ownerNotCurrent bool
	if grpc {
		d.Limitations = append(d.Limitations,
			"Observed wire messages do not prove application delivery. Input EOF is a read-direction event, not cancellation. A grpc-timeout advertisement does not prove why a local context ended.",
			"Native passthrough does not know RPC cardinality. The population includes unary native calls, not transcoded calls or HTTP/2 sockets. Pool admission, where shown, includes other work on that pool.",
			"Admission or selection that overlaps a reused pool publication has unknown decision provenance, even when the handler activation is known.")
		d.NextCheck.Confirm = "Use a new native gRPC call on the intended route and a healthy control. Check message progress and expected terminal trailers at the client, and independently verify backend receipt."
		if live.NativeGRPC == nil || live.EffectiveConfig == nil || live.ActivationID == 0 || ctx.Err() != nil || !authorized() {
			return d
		}
		filter.Protocol = "grpc"
		inv = s.grpcStreamInventory(live, filter, d.Scope.StreamRef)
	} else {
		d.Limitations = append(d.Limitations,
			"L4 activation is the listener owner's publication, not an HTTP activation. UDP sessions are listener-scoped state, not connections; a UDP socket write cannot prove peer receipt.",
			"ClientHello only affects TCP route selection. TCP read EOF cannot distinguish a peer half-close from a full close, and forwarded bytes cannot establish backend TLS or application success.",
			"An older route can remain in use while a reused pool changes policy. Unknown decision provenance does not identify the pool policy in force or prove recovery.")
		if s.deps.ReadStreamEvidence == nil || s.deps.TryPinStreamPublication == nil || ctx.Err() != nil || !authorized() {
			return d
		}
		inv = s.deps.ReadStreamEvidence(filter)
		revision := inv.Publication.Revision
		*pin = func() func() { return s.deps.TryPinStreamPublication(revision) }
		ownerNotCurrent = live.ActivationID == 0 || inv.Publication.InstalledUnder != live.ActivationID || inv.Publication.Failed
		if ownerNotCurrent {
			inv.Installed = nil
		}
	}
	l.Activation, l.ActiveOmitted, l.RecentRingWrapped = inv.Activation, inv.ActiveOmitted, inv.RecentFull
	l.ScopeLimitReached = inv.Truncated
	if inv.ActiveOmitted > 0 {
		d.Limitations = append(d.Limitations, "The owner omitted active units at capacity; their scopes are not known.")
	}
	if inv.RecentOverwritten {
		d.Limitations = append(d.Limitations, "The owner overwrote terminal observations within the retention window; their scopes are not known.")
	}
	d.Provenance.EvidenceReads, d.Provenance.RecordsRead = 1, len(inv.Records)
	for _, inst := range inv.Installed {
		scope := projectStreamScope(inst.Scope)
		scope.Withdrawn = inst.Withdrawn
		if !grpc && strings.HasPrefix(inst.Match, "sni=") {
			scope.Match = redact.Global().ApplyQuoted(inst.Match)
			if len(scope.Match) > streamSelectorLabelSize {
				scope.Match = scope.Match[:streamSelectorLabelSize-3] + "..."
			}
		} else {
			scope.Match = redact.Apply(inst.Match)
		}
		if inst.OccupancyKnown {
			scope.Occupancy = &adminapi.DiagnosisStreamOccupancy{Active: inst.Active, Pending: inst.Pending, Cap: inst.Cap}
		}
		if inst.PoolStateKnown {
			scope.PoolState = &adminapi.DiagnosisStreamPoolState{Members: inst.Members, Active: inst.PoolActive, Pending: inst.PoolPending, Cap: inst.PoolCap}
		}
		l.Installed = append(l.Installed, scope)
	}
	l.State, d.Code, d.Summary = "quiet", "stream.quiet", "No retained observations match this scope."
	d.Freshness.State = "current"
	if len(l.Installed) == 0 {
		l.State, d.Code, d.Summary = "uninstalled", "stream.not_installed", "No current installed scope matches the selection."
	} else if len(inv.Records) == 0 && (inv.ActiveOmitted > 0 || inv.RecentOverwritten) {
		l.State, d.Code, d.Summary, d.Freshness.State = "unverified", adminapi.DiagnosisObservationUnavailable,
			"No retained observations match this scope, but capacity limits may have hidden matching work.", "unknown"
	}
	if d.Scope.StreamRef != "" && !inv.ReferenceLocal {
		l.State, d.Code, d.Summary, d.Freshness.State = "superseded", adminapi.DiagnosisStaleGeneration, "The native reference was not issued by this boot.", "stale"
		return d
	}
	if d.Scope.StreamRef != "" && len(inv.Records) == 0 {
		l.State, d.Code, d.Summary = "unavailable", adminapi.DiagnosisObservationUnavailable, "This reference is not retained in the selected scope; it may be expired, evicted or out of scope."
		d.Freshness.State = "unknown"
		d.NextCheck.Confirm = "Drop the exact reference and read the installed route or pool. Missing retained evidence neither proves refusal nor proves dispatch."
		return d
	}
	if len(inv.Records) != 0 {
		l.State, d.Code, d.Summary = "observed", streamObserved, "Read recent native decisions and current retained work in the selected scope."
		d.Conclusion = adminapi.ConclusionObserved
		activation := inv.Activation
		if ownerNotCurrent {
			activation = 0
		}
		l.Population = summarizeStreamPopulation(inv.Records, activation, live.Generation)
		if !slices.ContainsFunc(l.Population, func(row adminapi.DiagnosisStreamPopulation) bool { return row.Freshness == "current" }) {
			if slices.ContainsFunc(l.Population, func(row adminapi.DiagnosisStreamPopulation) bool { return row.Freshness == "unknown" }) {
				l.State, d.Code, d.Summary, d.Freshness.State = "unverified", adminapi.DiagnosisObservationUnavailable, "The retained evidence cannot be bound to a known serving activation.", "unknown"
			} else {
				l.State, d.Code, d.Summary, d.Freshness.State = "superseded", adminapi.DiagnosisStaleGeneration, "Only superseded observations match this scope. They do not establish recovery.", "stale"
			}
		}
		if d.Scope.StreamRef != "" && len(inv.Records) == 1 {
			r := inv.Records[0]
			l.Exact = &adminapi.DiagnosisStreamRecord{
				DiagnosisStreamPopulation: streamPopulationKey(r, inv.Activation, live.Generation),
				Reference:                 r.Reference, Backend: r.Backend, InputEOF: r.InputEOF, UpstreamHeaders: r.Headers,
				TimeoutAdvertised: r.TimeoutAdvertised, StartedAt: adminapi.Timestamp(r.Started),
			}
			addStreamPopulation(&l.Exact.DiagnosisStreamPopulation, r)
			if !r.Ended.IsZero() {
				l.Exact.EndedAt = adminapi.Timestamp(r.Ended)
			}
			if l.Exact.Freshness == "superseded" {
				l.State, d.Code, d.Summary, d.Freshness.State = "superseded", adminapi.DiagnosisStaleGeneration, "This call belongs to a previous serving activation; it does not verify recovery.", "stale"
			}
		}
	}
	if ownerNotCurrent {
		d.Freshness.State, d.Conclusion = "stale", adminapi.ConclusionUnknown
		if inv.Publication.AttemptedUnder == live.ActivationID && inv.Publication.Failed {
			l.State, d.Code, d.Summary = "degraded", "stream.installation_degraded", "The L4 publication failed for this serving target. Previous observations do not establish that its listener configuration is installed."
			d.NextCheck.Confirm = "Read the native publication result and use the deployment's configuration authority to review the failure before originating any recovery traffic."
		} else {
			l.State, d.Code, d.Summary = "pending", adminapi.DiagnosisObservationUnavailable, "The L4 owner has not confirmed installation for this serving target."
			d.NextCheck.Confirm = "Refresh the diagnosis after the L4 owner completes the serving publication."
		}
	} else if grpc && d.Scope.StreamRef == "" && !inv.Truncated && len(inv.Installed) > 0 &&
		!slices.ContainsFunc(inv.Installed, func(inst streamevidence.Installed) bool { return !inst.Withdrawn }) {
		l.State, d.Code, d.Summary = "withdrawn", "stream.route_withdrawn", "The current gRPC route is withdrawn; new calls are rejected before stream recording. Retained observations describe earlier calls."
		d.Freshness.State, d.Conclusion = "current", adminapi.ConclusionObserved
		d.NextCheck.Confirm = "Review the current route withdrawal before making another call. Earlier stream observations do not prove the route is available."
	} else {
		addLongLivedNextCheck(&d)
	}
	return d
}

func addLongLivedNextCheck(d *adminapi.Diagnosis) {
	active := d.LongLived
	native := ""
	if r := active.Exact; r != nil && r.Freshness == "current" {
		switch r.Outcome {
		case "admission_refused", "no_eligible_backend":
			native = "Check the selected pool's current admission and eligibility before changing traffic or policy."
			if r.Scope.Pool != "" {
				d.NextCheck.Jul = append(d.NextCheck.Jul, adminapi.DiagnosisNativeCheck{
					CLI: "jul diagnose --question upstream --pool " + r.Scope.Pool + " --pool-scheme " + r.Scope.PoolScheme + " --json",
					API: "POST /api/v1/diagnose", Permission: "status:read", Purpose: "Read the selected native upstream's independent pool state.",
				})
			}
		case "local_context_canceled", "local_context_deadline":
			native = "Compare the caller's RPC outcome with the local context observation; neither identifies a backend application status."
		case "local_request_body_limit":
			native = "Compare the encoded request size with the serving route's client_max_body_size. This local limit is not a backend failure."
		case "route_withdrawn":
			native = "Check the serving route's withdrawal in status before making a new call. The owning exchange ended locally."
		case "admission_retired":
			native = "Refresh the installed route and serving activation before using a new native call. A retired waiter did not dispatch."
		case "local_dispatch_failure":
			native = "Check the node's resource pressure first; this is a Jul-owned dispatch failure, not a backend health verdict."
		case "upstream_transport_failure", "upstream_identity_failure":
			native = "Check the selected backend's transport and, if applicable, use the backend_tls question. Do not infer application status."
		case "upstream_status":
			if r.Status != "OK" {
				native = "Confirm the recorded application status at the backend and the response seen by the client."
			}
		}
	} else if active.Owner == "l4_stream_server" {
		for _, row := range active.Population {
			if row.Freshness != "current" {
				continue
			}
			switch row.Outcome {
			case "admission_refused":
				native = "Check pool admission occupancy and use a newly established connection after the held work releases."
			case "backend_dial_failed", "backend_datagram_read_failed", "backend_datagram_write_failed":
				native = "Check the selected pool and the origin socket independently before attempting a new connection or session."
			case "shutdown_admission_canceled", "shutdown_dial_canceled", "shutdown_drain_deadline":
				native = "Check the process shutdown or drain. These local teardown observations do not identify a peer failure."
			case "datagram_dropped_at_active_cap", "datagram_dropped_at_reserved_cap":
				native = "Check listener session occupancy and wait for capacity; existing source sockets can reuse an older session."
			}
			if native != "" {
				break
			}
		}
	}
	if native != "" {
		d.NextCheck.Confirm = native + " " + d.NextCheck.Confirm
	}
}

func (s *Server) grpcStreamInventory(live server.LiveSnapshot, filter streamevidence.Scope, ref string) streamevidence.Inventory {
	out := streamevidence.Inventory{Activation: live.ActivationID, Snapshot: live.NativeGRPC.Read(filter, ref, time.Now())}
	names := make(map[string]bool, len(live.EffectiveConfig.Upstreams))
	for _, pool := range live.EffectiveConfig.Upstreams {
		names[pool.Name] = true
	}
	h2c := make(map[string]bool)
	for _, srv := range live.EffectiveConfig.Servers {
		if srv.H2C {
			h2c[srv.Listen] = true
		}
	}
	for _, srv := range live.EffectiveConfig.Servers {
		bound, ok := live.Listeners[srv.Listen]
		if !ok || (!h2c[srv.Listen] && !bound.TLSEnabled) {
			continue
		}
		for _, loc := range srv.Locations {
			if !loc.GRPC {
				continue
			}
			id := config.NativeGRPCRouteID(srv, loc)
			sc := streamevidence.Scope{Protocol: "grpc", Listen: srv.Listen, Route: id}
			if u, err := url.Parse(loc.ProxyPass); err == nil {
				sc.Scheme = u.Scheme
				if names[u.Host] {
					sc.Pool = u.Host
				}
			}
			if !filter.Matches(sc) {
				continue
			}
			if len(out.Installed) == streamScopeLimit {
				out.Truncated = true
				return out
			}
			row := streamevidence.Installed{Scope: sc, Match: loc.Match.Path, Withdrawn: loc.Withdrawn}
			if sc.Pool != "" && s.deps.PoolHealth != nil {
				state, found, current := s.deps.PoolHealth(live.Generation, upstream.PoolSnapshotKey{Name: sc.Pool, Scheme: sc.Scheme}, 0)
				if found && !state.Superseded && current() {
					row.PoolStateKnown, row.Members = true, state.Total
					row.PoolActive, row.PoolPending, row.PoolCap = state.ActiveRequests, state.PendingRequests, state.MaxActiveRequests
				}
			}
			out.Installed = append(out.Installed, row)
		}
	}
	return out
}

func projectStreamScope(sc streamevidence.Scope) adminapi.DiagnosisStreamScope {
	return adminapi.DiagnosisStreamScope{
		Transport: sc.Protocol, Listen: redact.Apply(sc.Listen), RouteID: redact.Apply(sc.Route),
		Pool: redact.Apply(sc.Pool), PoolScheme: sc.Scheme,
	}
}

func streamPopulationKey(r streamevidence.Record, activation, generation uint64) adminapi.DiagnosisStreamPopulation {
	row := adminapi.DiagnosisStreamPopulation{
		Scope:     projectStreamScope(r.Scope),
		Transport: r.Protocol, Activation: r.Activation, Generation: r.Generation, Freshness: "current",
		Phase: "active", Stage: r.Stage, Outcome: r.Outcome, Reason: r.Reason, Selection: r.Selection,
		Status: r.Status, Dispatched: r.Dispatched,
		LastDialFailure: r.LastDialFailure,
	}
	if r.DecisionUncertain {
		row.DecisionProvenance = "unknown"
	}
	switch {
	case r.Activation == 0 || (r.Protocol == "grpc" && (r.Generation == 0 || (r.Activation == activation && r.Generation != generation))):
		row.Freshness = "unknown"
	case r.Activation != activation:
		row.Freshness = "superseded"
	}
	if !r.Ended.IsZero() {
		row.Phase = "terminal"
	}
	return row
}

func addStreamPopulation(row *adminapi.DiagnosisStreamPopulation, record streamevidence.Record) {
	row.Count++
	row.Up += record.Up
	row.Down += record.Down
	row.Reused += record.Reused
	row.DialAttempts += record.DialAttempts
	row.DialFailures += record.DialFailures
}

func summarizeStreamPopulation(records []streamevidence.Record, activation, generation uint64) []adminapi.DiagnosisStreamPopulation {
	groups := make(map[adminapi.DiagnosisStreamPopulation]int)
	rows := make([]adminapi.DiagnosisStreamPopulation, 0, len(records))
	for _, r := range records {
		key := streamPopulationKey(r, activation, generation)
		i, found := groups[key]
		if !found {
			i = len(rows)
			groups[key] = i
			rows = append(rows, key)
		}
		addStreamPopulation(&rows[i], r)
	}
	slices.SortFunc(rows, func(a, b adminapi.DiagnosisStreamPopulation) int {
		if a.Activation != b.Activation {
			if a.Activation > b.Activation {
				return -1
			}
			return 1
		}
		key := func(row adminapi.DiagnosisStreamPopulation) string {
			return strings.Join([]string{row.Transport, row.Scope.Listen, row.Scope.RouteID, row.Scope.Pool, row.Scope.PoolScheme,
				row.Phase, row.Stage, row.Outcome, row.Reason, row.Selection, row.Status, row.DecisionProvenance, row.LastDialFailure, strconv.FormatBool(row.Dispatched)}, "\x00")
		}
		return strings.Compare(key(a), key(b))
	})
	return rows
}
