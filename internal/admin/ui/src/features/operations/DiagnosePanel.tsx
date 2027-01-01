/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */
import { lazy, Suspense, useEffect, useId, useRef, useState } from "react";
import { Link, useLocation, useNavigate } from "react-router-dom";
import {
  ApiError,
  FORBIDDEN_EVENT,
  UNAUTHORIZED_EVENT,
  allowsDiagnosisHandoff,
  diagnoseRequest,
  exportWAFEvaluationContext,
  fetchRoutes,
  routeCorrectionProposal,
  captureAdminIdentity,
  type DiagnoseInput,
  type ConfigPatch,
  type DiagnoseQuestion,
} from "@/api/client.ts";
import type {
  Diagnosis,
  DiagnosisEvidence,
  NativeStreamScope,
  WAFEvaluationContext,
} from "@/api/diagnosis.ts";
import { WAFVerificationFields, WAFVerificationFinding } from "./WAFVerification.tsx";
import { emptyWAFVerification, wafVerificationInput } from "./wafVerificationForm.ts";
import type {
  ProposalIntent,
  ProposalRecipe,
  RouteCorrectionProposal,
  RouteCorrectionProposalInput,
} from "@/api/routeCorrectionProposal.ts";
import { usePermission } from "@/auth/usePermission.ts";
import { AdmissionFinding, PressureFinding } from "./PressureFinding.tsx";
import { HTTP3Finding } from "./HTTP3Finding.tsx";
import { LongLivedFinding } from "./LongLivedFinding.tsx";
import {
  findingContextForAskJul,
  useDiagnosisHandoff,
} from "@/features/operations/diagnosisHandoff.ts";
import { setPendingDraft } from "@/lib/configDraftHandoff.ts";
import { restoreRouteSelection } from "@/lib/routePatch.ts";
import { previewPatchBatchDraft } from "@/lib/useRunPatchBatch.ts";
import { DiagnosticPicker } from "./DiagnosticPicker.tsx";
import { diagnosticTools } from "./diagnosticCatalog.ts";
import { Button } from "@/components/ui.tsx";

const CacheInvalidationPanel = lazy(() =>
  import("@/features/traffic-controls/CacheInvalidationPanel.tsx").then((m) => ({
    default: m.CacheInvalidationPanel,
  })),
);

function optionalTarget(version: string, boot: string) {
  const v = version.trim();
  const b = boot.trim();
  if (v === "" && b === "") return undefined;
  return { ...(v ? { serving_version: v } : {}), ...(b ? { boot_id: b } : {}) };
}

function cachePolicyText(p: NonNullable<DiagnosisEvidence["cache_policy"]>): string {
  return [
    `cache ${p.enabled ? "enabled" : "disabled"}`,
    `location cache ${p.route ? "on" : "off"}`,
    `action ${p.action_cacheable ? "cacheable" : "not cacheable"}`,
    `method ${p.method_cacheable ? "cacheable" : "not cacheable"}`,
    p.cookie_bypass ? "cookie bypass configured" : "no cookie bypass",
    `decision samples ${p.decision_samples ? "on" : "off"}`,
  ].join(", ");
}

function decisionOrigin(d: {
  readonly for_request?: boolean | undefined;
  readonly background?: boolean | undefined;
}): string {
  if (d.background) {
    return d.for_request
      ? " — made by a background refresh this request triggered"
      : " — made by a background refresh";
  }
  return d.for_request ? " — made for this request" : "";
}

function EvidenceLine({
  ev,
  intent,
  grpc = false,
}: {
  readonly ev: DiagnosisEvidence;
  readonly intent: string;
  readonly grpc?: boolean;
}) {
  if (ev.pacing_pool) {
    const pool = ev.pacing_pool;
    const rateReduction = pool.shared_rate_reduction_bytes_per_second;
    const reducedAt = pool.last_share_reduction_at;
    return (
      <li>
        {pool.direction} pool {pool.pool}, sampled at {ev.time}: lending{" "}
        {pool.lend_unused_capacity ? "on" : "off"}; configured reservation{" "}
        {pool.reserved_rate_bytes_per_second} B/s; {pool.reserved_demand_ready_events}{" "}
        reserved-demand readiness events
        {pool.last_reserved_demand_ready_at
          ? `; last ready at ${pool.last_reserved_demand_ready_at}`
          : ""}
        {pool.share_reduction_freshness === "current" && rateReduction !== undefined && reducedAt
          ? `; shared scheduler rate fell by ${String(rateReduction)} B/s at ${reducedAt}`
          : pool.share_reduction_freshness && pool.share_reduction_window_seconds !== undefined
            ? `; shared scheduler rate reduction evidence: ${pool.share_reduction_freshness === "stale" ? "stale" : "unavailable"} (${String(pool.share_reduction_window_seconds)}-second window)`
            : ""}
      </li>
    );
  }
  if (ev.traffic_decision) {
    const t = ev.traffic_decision;
    return (
      <li>
        {t.control}: {t.decision} ({t.category}) at {t.phase}; client status {ev.status ?? "-"}
        {t.tier ? `; budget tier ${t.tier}` : ""}
        {t.pool ? `; pacing pool ${t.pool}` : ""}
        {t.route_policy_bound
          ? "; current route rate policy matched the recorded local decision"
          : ""}
      </li>
    );
  }
  if (ev.waf_event) {
    const e = ev.waf_event;
    return (
      <li>
        {e.historical ? "Historical event: " : "Event: "}
        <code>{e.event_id}</code>; {e.outcome}, mode {e.mode}; policy <code>{e.policy_digest}</code>
        , generation {ev.generation}, at {ev.time}; phases {e.phases_evaluated.join(", ") || "-"};
        would interrupt {String(e.would_interrupt)}; origin reached {String(e.origin_reached)}{" "}
        (status {e.origin_status ?? "-"}); client status {e.client_status ?? "-"}; partial response{" "}
        {String(e.partial_response_delivered)}
        {e.enforcement ? `; transaction enforcement ${e.enforcement}` : ""}
        {e.decision ? `; decision ${e.decision.replaceAll("_", " ")}` : ""}
      </li>
    );
  }
  if (ev.grpc_outcome) {
    const g = ev.grpc_outcome;
    return (
      <li>
        {g.mode} gRPC {g.outcome}; route <code>{ev.route_id}</code>; RPC <code>{g.rpc ?? "-"}</code>
        ; descriptor <code>{g.descriptor_sha256 ?? "-"}</code>; backend {g.backend ?? "-"}; gRPC
        status {g.grpc_status ?? "-"}
      </li>
    );
  }
  if (ev.pool_health) {
    const pool = ev.pool_health;
    return (
      <li>
        {pool.members} serving members ({pool.dynamic ? "discovered" : "static"}); probe interval{" "}
        {pool.probe_interval_ms} ms
        {pool.fallback && (
          <>
            ; new dispatch policy: {pool.fallback.state.replaceAll("_", " ")} (fallback{" "}
            <code>{pool.fallback.upstream}</code>), sampled {pool.fallback.observed_at}
          </>
        )}
      </li>
    );
  }
  if (ev.plugin_outcome) {
    const p = ev.plugin_outcome;
    return (
      <li>
        WASM {p.outcome}; {p.plugin} <code>{p.digest}</code>; {p.abi}; {p.phase} phase; route{" "}
        {ev.route_id}; generation {ev.generation}
      </li>
    );
  }
  if (ev.member_health) {
    const member = ev.member_health;
    return (
      <li>
        <code>{member.backend}</code>: active {member.active}; circuit {member.circuit};{" "}
        {member.eligible ? "eligible" : "excluded"}
        {member.at_capacity ? " (at capacity)" : ""}
        {member.maintenance ? " (maintenance)" : ""}
        {member.backup ? " (standby)" : ""}
        {member.probe_passed !== undefined
          ? `; last probe ${member.probe_passed ? "passed" : "failed"} at ${ev.time ?? "unknown time"}`
          : ""}
        {member.probe_http_status !== undefined
          ? `; HTTP status ${String(member.probe_http_status)}`
          : ""}
        {member.probe_policy_bound
          ? `; current HTTP probe policy matched; direct passes ${String(member.probe_direct_passes ?? 0)} since ${member.probe_direct_pass_since ?? "—"}; direct failures ${String(member.probe_direct_failures ?? 0)} since ${member.probe_direct_fail_since ?? "—"}`
          : ""}
      </li>
    );
  }
  if (ev.cache_policy) {
    return <li>{cachePolicyText(ev.cache_policy)}</li>;
  }
  if (ev.decision) {
    return (
      <li>
        <code>{ev.decision.reason}</code> ({ev.decision.stage} stage) for {ev.host}{" "}
        <code>{ev.path}</code>
        {ev.decision.has_query ? " with a query" : ""}
        {ev.time ? ` at ${ev.time}` : ""}
        {decisionOrigin(ev.decision)}
      </li>
    );
  }
  if (ev.type === "simulated") {
    const s = ev.selected;
    if (!s) return <li>No route selected: {ev.detail}</li>;
    const dest = s.upstream ? `upstream ${s.upstream}` : (s.target ?? "-");
    return (
      <li>
        {s.match_type} <code>{s.match}</code> on {s.listen} → {s.action} <code>{dest}</code>
        {intent ? ` (intended target: ${intent})` : ""}
      </li>
    );
  }
  if (ev.fact === "attempt" && ev.attempt) {
    const at = ev.attempt;
    return (
      <li>
        Attempt {at.n}: <code>{at.backend}</code>{" "}
        {at.outcome === "response" ? (
          <>
            response <strong>{at.status}</strong>
          </>
        ) : (
          <>
            <code>{at.outcome}</code>
            {at.tls_failure && (
              <>
                ; backend TLS: <code>{at.tls_failure}</code>
              </>
            )}{" "}
            (no response)
          </>
        )}
      </li>
    );
  }
  if (ev.fact === "responder") {
    return (
      <li>
        Responded: <code>{ev.responder}</code>
      </li>
    );
  }
  if (
    ev.fact === "apply_receipt" ||
    ev.fact === "serving_status" ||
    ev.fact === "pending_restart" ||
    ev.fact === "certificate_selection" ||
    ev.fact === "handshake_check" ||
    ev.fact === "renewal_observation"
  ) {
    return (
      <li>
        Observed ({ev.source}): {ev.detail}
        {ev.time ? ` at ${ev.time}` : ""}
      </li>
    );
  }
  if (ev.type === "observed") {
    return (
      <li>
        {ev.method} {ev.host} <code>{ev.path}</code> status <strong>{ev.status}</strong>
        {ev.upstream_reason ? (
          <>
            {" "}
            upstream_reason <code>{ev.upstream_reason}</code>
          </>
        ) : null}
        {ev.time ? ` at ${ev.time}` : ""}
        {ev.generation
          ? ` in generation ${String(ev.generation)}${
              grpc
                ? ""
                : ev.attempts_total != null && ev.attempts_total > 0
                  ? `; ${String(ev.attempts_total)} upstream attempt(s)${
                      ev.attempts_truncated ? " (truncated)" : ""
                    }`
                  : ev.upstream_not_attempted
                    ? `; 0 upstream attempts (${ev.upstream_not_attempted})`
                    : "; upstream attempt count unavailable"
            }`
          : ""}
      </li>
    );
  }
  return (
    <li>
      Unavailable ({ev.source}): {ev.detail}
    </li>
  );
}

function Finding({
  d,
  selectListener,
  onStreamSelect,
}: {
  readonly d: Diagnosis;
  readonly selectListener: (listen: string) => void;
  readonly onStreamSelect?: (scope: NativeStreamScope) => void;
}) {
  const { has } = usePermission();
  const cacheQuestion = d.scope.question === "cache";
  const poolQuestion = d.scope.question === "upstream";
  const reloadQuestion = d.scope.question === "reload";
  const diskQuestion = d.scope.question === "disk";
  const requestQuestion =
    d.scope.question !== "traffic" && allowsDiagnosisHandoff(d.scope.question);
  const evidenceLabel = poolQuestion
    ? "Serving pool health"
    : reloadQuestion
      ? "Reload evidence"
      : diskQuestion
        ? "Disk evidence reads"
        : d.scope.question === "waf"
          ? "WAF event"
          : d.scope.question === "traffic"
            ? "Traffic-control evidence"
            : d.scope.question === "pacing_pool"
              ? "Observed pool activity"
              : d.scope.question === "tls"
                ? "Installed listener evidence"
                : d.scope.question === "backend_tls"
                  ? "Installed backend evidence"
                  : "Observed request";
  const isPolicy = (e: DiagnosisEvidence) => e.cache_policy !== undefined;
  const isDecision = (e: DiagnosisEvidence) => e.fact === "decision";
  const simulated = d.evidence.filter((e) => e.type === "simulated" && !isPolicy(e));
  const isAttempt = (e: DiagnosisEvidence) => e.fact === "attempt" || e.fact === "responder";
  const observed = d.evidence.filter(
    (e) => e.type !== "simulated" && !isAttempt(e) && !isDecision(e),
  );
  const attempts = d.evidence.filter(isAttempt);
  const policies = d.evidence.filter(isPolicy);
  const decisions = d.evidence.filter(isDecision);
  // The cache question takes no intended target, so it has no comparison to show.
  const intent = cacheQuestion ? "" : d.simulation.intent;
  const clientAuth = d.tls?.client_auth;
  const backendTLS = d.backend_tls;
  return (
    <article id="diagnosis-finding" aria-label="Diagnosis finding" className="space-y-3 text-sm">
      <header className="space-y-1">
        <p>
          <code>{d.code}</code> · conclusion <strong>{d.conclusion}</strong>
        </p>
        <p>{d.summary}</p>
      </header>
      <section aria-label="Next check">
        <h3 className="font-medium">Next check</h3>
        <p>{d.next_check.confirm}</p>
        {d.next_check.request ? (
          <p>
            Request to send yourself (Jul sends nothing): <code>{d.next_check.request}</code>
          </p>
        ) : null}
        <ul className="list-disc pl-5">
          {(d.next_check.jul ?? []).map((c) => (
            <li key={`${c.api}:${c.cli ?? ""}`}>
              {c.cli ? <code>{c.cli}</code> : null} <code>{c.api}</code> [{c.permission}]:{" "}
              {c.purpose}
              {d.scope.question === "auth" &&
              c.api === "GET /api/security" &&
              has("status:read") ? (
                <>
                  {" "}
                  <Link className="underline" to="/security">
                    Open Security
                  </Link>
                </>
              ) : null}
              {c.api === "GET /api/runtime/overview" && has("status:read") ? (
                <>
                  {" "}
                  <Link className="underline" to="/">
                    Open Overview
                  </Link>
                </>
              ) : null}
            </li>
          ))}
        </ul>
        {d.next_check.docs ? <p>Docs: {d.next_check.docs}</p> : null}
      </section>
      {d.triage ? <TriageFinding d={d.triage} /> : null}
      {d.change ? <ChangeFinding d={d.change} /> : null}
      {d.waf_verification ? <WAFVerificationFinding result={d.waf_verification} /> : null}
      {d.lifecycle ? <LifecycleFinding d={d.lifecycle} /> : null}
      {d.auth ? <AuthFinding route={d.scope.route_id ?? ""} d={d.auth} /> : null}
      {d.pressure ? <PressureFinding d={d.pressure} /> : null}
      {d.admission ? <AdmissionFinding listen={d.scope.listen ?? ""} d={d.admission} /> : null}
      {d.discovery ? <DiscoveryFinding finding={d} /> : null}
      {d.http3 ? <HTTP3Finding d={d.http3} select={selectListener} /> : null}
      {d.tls ? (
        <p>
          Listener {d.scope.listen}, SNI {d.scope.sni}: intent {d.tls.intent}; handshake{" "}
          {d.tls.handshake}.
          {d.tls.leaf_sha256
            ? ` Installed leaf SHA-256: ${d.tls.leaf_sha256}; validity ${d.tls.not_before ?? "unknown"} to ${d.tls.not_after ?? "unknown"}.`
            : ""}
        </p>
      ) : null}
      {clientAuth ? (
        <section aria-label="Inbound client authentication" className="space-y-1">
          <h3 className="font-medium">Inbound client authentication</h3>
          <p>
            Installed mode {clientAuth.mode}; CA entries {clientAuth.ca_entries}, CRLs{" "}
            {clientAuth.crls}, SAN entries {clientAuth.san_entries}; HTTP/3 {clientAuth.http3}.
          </p>
          <p>
            Shared listener: {String(clientAuth.shared_listener)}. Protected locations:{" "}
            {String(clientAuth.has_protected_locations)}.
          </p>
          {clientAuth.route_requires_client_cert !== undefined ? (
            <p>
              Route {d.scope.route_id} requires a client certificate:{" "}
              {String(clientAuth.route_requires_client_cert)}.
            </p>
          ) : null}
          <p>
            Local evidence: {clientAuth.state}.
            {clientAuth.truncated ? " History was truncated." : ""}
          </p>
          {clientAuth.observations?.length ? (
            <ol className="list-decimal space-y-1 pl-5">
              {clientAuth.observations.map((event, index) => (
                <li key={`${event.time}-${String(index)}`}>
                  {event.time}: {event.stage} on {event.transport} {event.protocol} —{" "}
                  {event.outcome}
                </li>
              ))}
            </ol>
          ) : null}
        </section>
      ) : null}
      {backendTLS ? (
        <section aria-label="Backend mutual TLS" className="space-y-1">
          <h3 className="font-medium">Backend mutual TLS</h3>
          <p>
            {d.scope.route_id ?? d.scope.pool}: {backendTLS.source} on {backendTLS.transport},{" "}
            {backendTLS.policy_source} policy, trust mode {backendTLS.ca_mode}, minimum TLS{" "}
            {backendTLS.min_version}. Verification disabled:{" "}
            {String(backendTLS.verification_disabled)}.
          </p>
          {backendTLS.server_name ? <p>Expected server name: {backendTLS.server_name}.</p> : null}
          <p>
            Peer identity requirements: {backendTLS.peer_identity_count}. Client credential
            installed: {String(backendTLS.client_installed)}.
          </p>
          {backendTLS.client_not_after ? (
            <p>
              Client credential validity: {backendTLS.client_not_before} to{" "}
              {backendTLS.client_not_after}.
            </p>
          ) : null}
          <p>
            Recent backend evidence: {backendTLS.state}.
            {backendTLS.truncated ? " History was truncated." : ""}
          </p>
          {backendTLS.observations?.length ? (
            <ol className="list-decimal space-y-1 pl-5">
              {backendTLS.observations.map((event, index) => (
                <li key={`${event.time}-${String(index)}`}>
                  {event.time}: {event.source} {event.member}: {event.outcome}
                </li>
              ))}
            </ol>
          ) : null}
        </section>
      ) : null}
      {d.reload ? (
        <section aria-label="Exact apply receipt" className="space-y-2">
          <h3 className="font-medium">
            {d.reload.failed_phase === "preflight"
              ? "Managed preflight rejection"
              : "Exact managed-apply receipt"}
          </h3>
          <dl className="grid grid-cols-[max-content_1fr] gap-x-3 gap-y-1">
            <dt>{d.reload.failed_phase === "preflight" ? "Diagnosis reference" : "Apply ID"}</dt>
            <dd>
              <code>{d.reload.apply_id}</code>
            </dd>
            <dt>State / outcome</dt>
            <dd>
              {d.reload.receipt_available
                ? `${d.reload.state} / ${d.reload.outcome ?? "not recorded"}`
                : "receipt unavailable"}
            </dd>
            <dt>Mode</dt>
            <dd>{d.reload.mode ?? "—"}</dd>
            {d.reload.receipt_available ? (
              <>
                <dt>Persisted / published</dt>
                <dd>
                  {String(d.reload.persisted)} / {String(d.reload.published)}
                </dd>
                <dt>Receipt serving_version</dt>
                <dd>
                  <code>{d.reload.serving_version ?? "—"}</code>
                </dd>
              </>
            ) : null}
            <dt>Current relation</dt>
            <dd>{d.reload.serving_relation}</dd>
            {d.reload.plugin_failure ? (
              <>
                <dt>Rejected WASM candidate</dt>
                <dd>
                  {d.reload.plugin_failure.plugin}: {d.reload.plugin_failure.outcome}; ABI{" "}
                  {d.reload.plugin_failure.abi ?? "-"}; digest{" "}
                  <code>{d.reload.plugin_failure.digest ?? "-"}</code>
                </dd>
              </>
            ) : null}
            {d.reload.current_authority ? (
              <>
                <dt>Current config authority</dt>
                <dd>
                  {d.reload.current_authority} ({d.reload.authority_source ?? "source unknown"})
                  {d.reload.authority_state ? ` · ${d.reload.authority_state}` : ""}
                </dd>
              </>
            ) : null}
            {d.reload.deadline ? (
              <>
                <dt>Deadline</dt>
                <dd>{d.reload.deadline}</dd>
              </>
            ) : null}
            {d.reload.pending_restart ? (
              <>
                <dt>Current pending restart</dt>
                <dd>
                  {d.reload.pending_restart.state}
                  {d.reload.pending_restart.staged_version
                    ? ` · staged ${d.reload.pending_restart.staged_version}`
                    : ""}
                  {d.reload.pending_restart.subsystems?.length
                    ? ` · ${d.reload.pending_restart.subsystems.join(", ")}`
                    : ""}
                </dd>
              </>
            ) : null}
          </dl>
          {(["http", "stream", "admin"] as const).some((name) => d.reload?.[name]) ? (
            <ul className="list-disc pl-5">
              {(["http", "stream", "admin"] as const)
                .flatMap((name) => {
                  const phase = d.reload?.[name];
                  return phase
                    ? [
                        `${name}: ${phase.status}${phase.duration_ms === undefined ? "" : ` (${String(phase.duration_ms)} ms)`}`,
                      ]
                    : [];
                })
                .map((phase) => (
                  <li key={phase}>{phase}</li>
                ))}
            </ul>
          ) : null}
        </section>
      ) : null}
      {d.disk ? (
        <section aria-label="Configured source comparison" className="space-y-2">
          <h3 className="font-medium">Configured source vs serving route</h3>
          <dl className="grid grid-cols-[max-content_1fr] gap-x-3 gap-y-1">
            <dt>Authority / source</dt>
            <dd>
              {d.disk.config_authority} · {d.disk.source}
            </dd>
            <dt>Route relation</dt>
            <dd>{d.disk.relation}</dd>
            <dt>Source selection</dt>
            <dd>{selectionText(d.disk.source_state, d.disk.source_selection)}</dd>
            <dt>Serving selection</dt>
            <dd>{selectionText(d.disk.serving_state, d.disk.serving_selection)}</dd>
            {d.disk.source_version ? (
              <>
                <dt>Source version</dt>
                <dd>
                  <code>{d.disk.source_version}</code>
                </dd>
              </>
            ) : null}
            {d.disk.serving_base_version ? (
              <>
                <dt>Serving base version</dt>
                <dd>
                  <code>{d.disk.serving_base_version}</code>
                </dd>
              </>
            ) : null}
          </dl>
        </section>
      ) : null}
      {d.long_lived ? (
        <LongLivedFinding
          d={d.long_lived}
          {...(onStreamSelect ? { onSelect: onStreamSelect } : {})}
        />
      ) : null}
      {requestQuestion || d.scope.question === "grpc" ? (
        <section aria-label="Simulated route">
          <h3 className="font-medium">Simulated route (serving configuration)</h3>
          <ul className="list-disc pl-5">
            {simulated.map((ev, i) => (
              <EvidenceLine key={i} ev={ev} intent={intent} />
            ))}
          </ul>
        </section>
      ) : null}
      {policies.length > 0 ? (
        <section aria-label="Cache policy">
          <h3 className="font-medium">Cache policy (serving configuration)</h3>
          <ul className="list-disc pl-5">
            {policies.map((ev, i) => (
              <EvidenceLine key={i} ev={ev} intent={intent} />
            ))}
          </ul>
        </section>
      ) : null}
      <section aria-label={evidenceLabel}>
        <h3 className="font-medium">
          {poolQuestion
            ? `Serving pool ${d.scope.pool ?? ""} (${d.scope.pool_scheme ?? "http"})`
            : requestQuestion
              ? "Observed request (access-log tail)"
              : evidenceLabel}
        </h3>
        <ul className="list-disc pl-5">
          {observed.map((ev, i) => (
            <EvidenceLine key={i} ev={ev} intent={intent} grpc={d.scope.question === "grpc"} />
          ))}
        </ul>
      </section>
      {decisions.length > 0 ? (
        <section aria-label="Cache decisions">
          <h3 className="font-medium">
            {d.lifecycle
              ? "Cache decisions for this exchange"
              : "Cache decisions (sampled for this path, newest first)"}
          </h3>
          <ul className="list-disc pl-5">
            {decisions.map((ev, i) => (
              <EvidenceLine key={i} ev={ev} intent={intent} />
            ))}
          </ul>
        </section>
      ) : null}
      {attempts.length > 0 ? (
        <section aria-label="Upstream attempts">
          <h3 className="font-medium">Upstream attempts (access-log tail)</h3>
          <ul className="list-disc pl-5">
            {attempts.map((ev, i) => (
              <EvidenceLine key={i} ev={ev} intent={intent} />
            ))}
          </ul>
        </section>
      ) : null}
      {cacheQuestion || (!poolQuestion && !requestQuestion) ? null : (
        <p>
          Upstream attribution: <strong>{d.attribution}</strong>
        </p>
      )}
      <p className="text-xs text-jul-muted">
        Target serving_version {d.target.serving_version ?? "-"}, boot_id {d.target.boot_id ?? "-"}
        {d.target.generation ? `, generation ${String(d.target.generation)}` : ""} · freshness{" "}
        {d.freshness.state}
      </p>
      {d.limitations && d.limitations.length > 0 ? (
        <section aria-label="Limitations">
          <h3 className="font-medium">Limitations</h3>
          <ul className="list-disc pl-5">
            {d.limitations.map((l) => (
              <li key={l}>{l}</li>
            ))}
          </ul>
        </section>
      ) : null}
      <p className="text-xs text-jul-muted">
        Read {d.provenance.evidence_reads} sources, {d.provenance.records_read} records,{" "}
        {d.provenance.bytes_read} bytes in {d.provenance.duration_ms} ms · provider{" "}
        {d.provenance.provider}
      </p>
    </article>
  );
}

function DiscoveryFinding({ finding }: { readonly finding: Diagnosis }) {
  const d = finding.discovery;
  if (!d) return null;
  return (
    <section aria-label="Pool discovery evidence" className="space-y-2">
      <p>
        Pool <code>{finding.scope.pool}</code> ({finding.scope.pool_scheme}); provider{" "}
        <code>{d.provider ?? "unavailable"}</code>; activation {d.activation_id}.
      </p>
      <p>
        Source <code>{d.source}</code>; sampled {d.sampled_at}. Consul:{" "}
        {d.consul_compiled ? "compiled" : "not compiled"}; Kubernetes:{" "}
        {d.kubernetes_compiled ? "compiled" : "not compiled"}.
      </p>
      {d.worker === undefined ? null : (
        <p>
          Worker {d.worker}; last result: <code>{d.latest_outcome ?? "pending"}</code>{" "}
          {d.latest_finished_at}; refresh {d.refreshing ? "in flight" : "not in flight"}.
          {d.egress_generation === undefined
            ? null
            : ` Egress generation ${String(d.egress_generation)}.`}
        </p>
      )}
      {d.accepted_at ? (
        <p>
          Last accepted: {d.accepted_at} ({d.accepted_age_ms} ms ago); membership{" "}
          {d.accepted_membership_changed ? "changed" : "unchanged"}.
        </p>
      ) : null}
      {d.recovered_at ? <p>Recovered at {d.recovered_at}.</p> : null}
      {d.fallback && (
        <p>
          Fallback <code>{d.fallback.upstream}</code>; new dispatch policy:{" "}
          {d.fallback.state.replaceAll("_", " ")}; sampled {d.fallback.observed_at}.
        </p>
      )}
      {d.membership ? (
        <>
          {d.membership.empty_installed_at && (
            <p>Authoritative empty membership installed at {d.membership.empty_installed_at}.</p>
          )}
          <p>
            Members: {d.membership.total} ({d.membership.source});{" "}
            {d.membership.retained ? "retained" : "not retained"};{" "}
            {d.membership.eligible === undefined
              ? "full eligibility unavailable (sample truncated)"
              : d.membership.ordinary_eligible === undefined ||
                  d.membership.probe_eligible === undefined
                ? `${String(d.membership.eligible)} eligible`
                : `${String(d.membership.ordinary_eligible)} ordinary eligible; ${String(d.membership.probe_eligible)} recovery probe eligible`}
            .
          </p>
          <ol className="list-decimal pl-5">
            {d.membership.samples.map((m, i) => (
              <li key={i}>
                Active health {m.active}; circuit {m.circuit};{" "}
                {m.at_capacity ? "at capacity" : "capacity available"};{" "}
                {m.eligible && m.circuit === "circuit_half_open"
                  ? "eligible for a recovery probe"
                  : m.eligible
                    ? "eligible"
                    : "not eligible"}
                .
              </li>
            ))}
          </ol>
        </>
      ) : null}
    </section>
  );
}

function AuthFinding({
  route,
  d,
}: {
  readonly route: string;
  readonly d: NonNullable<Diagnosis["auth"]>;
}) {
  return (
    <section aria-label="Route authentication evidence" className="space-y-2">
      <p>
        Route <code>{route}</code>
        {d.listener ? (
          <>
            {" "}
            on <code>{d.listener}</code>
          </>
        ) : null}
        ; owner <code>{d.owner}</code>; activation {d.activation_id}: {d.state}.
      </p>
      <p>
        Window {d.window_start} to {d.window_end} (up to {d.retention_seconds}s retained).
      </p>
      {d.egress_policy ? (
        <p>
          Egress policy: {d.egress_policy}
          {d.egress_generation ? ` (generation ${String(d.egress_generation)})` : ""}
        </p>
      ) : null}
      {d.checks.map((check) => (
        <div key={check.stage} aria-label={check.stage}>
          <strong>{check.stage}</strong>:{" "}
          {check.state === "not_observed" ? "not observed" : check.state}
          <ul className="list-disc pl-5">
            {check.outcomes.map((outcome) => (
              <li key={outcome.reason}>
                <code>{outcome.reason}</code>: {outcome.count}
              </li>
            ))}
          </ul>
        </div>
      ))}
    </section>
  );
}

function ChangeFinding({ d }: { readonly d: NonNullable<Diagnosis["change"]> }) {
  const { has } = usePermission();
  const navigate = useNavigate();
  return (
    <section aria-label="Change investigation evidence" className="space-y-2">
      <p>
        {d.state.replaceAll("_", " ")} · {d.config_authority} authority · activation{" "}
        {d.activation_id}
      </p>
      {(
        [
          ["Original operation", d.original],
          ["Recovery operation", d.recovery],
        ] as const
      ).map(([label, receipt]) =>
        receipt ? (
          <p key={label}>
            {label}: <code>{receipt.apply_id}</code> · {receipt.outcome ?? receipt.state} ·{" "}
            {receipt.serving_relation}
            {receipt.publication_activation
              ? ` · activation ${String(receipt.publication_activation)}`
              : ""}
          </p>
        ) : null,
      )}
      {d.disk ? (
        <p>
          Persisted source <code>{d.disk.source_version ?? "unknown"}</code> · serving source{" "}
          <code>{d.disk.serving_base_version ?? "unknown"}</code> · {d.disk.relation}
        </p>
      ) : null}
      {d.history ? (
        <p>
          History snapshot <code>{d.history.snapshot_id}</code>{" "}
          {has("history:read") ? (
            <button type="button" onClick={() => void navigate("/history")}>
              Open Configuration History
            </button>
          ) : null}
        </p>
      ) : null}
      {d.route ? <TriageFinding d={d.route} /> : null}
      {d.control ? <TriageFinding d={d.control} /> : null}
      {(
        [
          ["Prior", d.prior_check],
          ["Current", d.route_check],
          ["Control", d.control_check],
        ] as const
      ).map(([label, check]) =>
        check ? (
          <p key={label}>
            {label} {check.route_id}: HTTP {check.status} at {check.completed_at ?? check.time}{" "}
            (generation {check.generation}, request {check.request_id})
            {check.response_source ? ` — ${check.response_source} response` : ""}
          </p>
        ) : null,
      )}
    </section>
  );
}

function LifecycleFinding({ d }: { readonly d: NonNullable<Diagnosis["lifecycle"]> }) {
  const label = (value: string) => value.replaceAll("_", " ");
  return (
    <section aria-label="Exact request lifecycle" className="space-y-2">
      <p>
        Resolved route: <code>{d.route_id ?? "not observed"}</code>
      </p>
      <p>Last observed stage: {label(d.last_observed_stage)}</p>
      <p>
        WAF: {label(d.waf_state)} · Cache: {label(d.cache_state)} · Upstream dispatch:{" "}
        {label(d.dispatch_state)}
      </p>
      {d.attempts?.length ? (
        <ol className="list-decimal pl-5" aria-label="Observed upstream attempts">
          {d.attempts.map((a) => (
            <li key={a.n}>
              <code>{a.backend}</code>: {label(a.outcome)}
              {a.status ? ` (${String(a.status)})` : ""}
              {a.tls_failure ? `; ${label(a.tls_failure)}` : ""}
            </li>
          ))}
        </ol>
      ) : null}
      {d.responder ? (
        <p>
          Recorded responder: <code>{d.responder}</code>
        </p>
      ) : null}
      <p>
        Terminal evidence: {label(d.terminal_state)}
        {d.status ? ` (${String(d.status)})` : ""}
      </p>
    </section>
  );
}

function CacheToolShortcut({ finding }: { readonly finding: Diagnosis }) {
  const { has } = usePermission();
  const [context, setContext] = useState<Diagnosis["cache_tool_context"]>();
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const pending = useRef<AbortController | null>(null);
  useEffect(() => () => pending.current?.abort(), []);
  const offered = finding.cache_tool_context;
  if (!offered || !has("cache:purge")) return null;

  async function openTool() {
    if (!offered || pending.current || !has("cache:purge")) return;
    const controller = new AbortController();
    pending.current = controller;
    setError("");
    setLoading(true);
    const { question, host, path, method, scheme, listen, request_id } = finding.scope;
    try {
      const current = await diagnoseRequest(
        {
          host,
          path,
          method,
          sent_under: finding.target,
          ...(question ? { question } : {}),
          ...(scheme ? { scheme } : {}),
          ...(listen ? { listen } : {}),
          ...(request_id ? { request_id } : {}),
        },
        controller.signal,
      );
      if (controller.signal.aborted) return;
      const verified = current.cache_tool_context;
      if (
        current.freshness.state !== "current" ||
        !verified ||
        verified.host !== offered.host ||
        verified.route_id !== offered.route_id
      ) {
        setError(
          "The cache context is stale, no longer available, or no longer authorized. Diagnose again.",
        );
        return;
      }
      setContext(verified);
    } catch (e) {
      if (!controller.signal.aborted)
        setError(e instanceof Error ? e.message : "Unable to verify cache context.");
    } finally {
      pending.current = null;
      if (!controller.signal.aborted) setLoading(false);
    }
  }

  return (
    <div className="space-y-2">
      {error ? <p role="alert">{error}</p> : null}
      {context ? (
        <Suspense fallback={null}>
          <CacheInvalidationPanel
            cacheEnabled
            tagIngestionEnabled={
              context.tag_ingestion_enabled === undefined ? null : context.tag_ingestion_enabled
            }
            displayContext={{ host: context.host, route_id: context.route_id }}
          />
        </Suspense>
      ) : (
        <button
          type="button"
          onClick={() => void openTool()}
          disabled={loading}
          className="rounded border border-jul-border px-3 py-1 text-sm"
        >
          Open Cache Invalidation
        </button>
      )}
    </div>
  );
}

function TriageFinding({ d }: { readonly d: NonNullable<Diagnosis["triage"]> }) {
  const scopeText = (scope: typeof d.scope) =>
    [scope.kind, scope.name, scope.scheme, scope.listener].filter(Boolean).join(" ");
  const window = d.window;
  const pool = d.pool;
  return (
    <section aria-label="Route triage evidence" className="space-y-2">
      <p>
        Scope: <strong>{scopeText(d.scope)}</strong> · {d.state} · {d.population} · activation{" "}
        {d.activation_id} ({d.owner})
      </p>
      {d.fallback ? <p>Scope fallback: {d.fallback}</p> : null}
      {window ? (
        <>
          <p>
            Sampled window: {window.start} to {window.end}
          </p>
          <p>
            {window.impact.requests} completed, {window.impact.affected} affected,{" "}
            {window.impact.http_5xx} HTTP 5xx
          </p>
          {window.impact.last_classified_failure ? (
            <p>
              Last classified failure: {window.impact.last_classified_failure} at{" "}
              {window.impact.last_failure_at}
            </p>
          ) : null}
          {window.impact.failures.length ? (
            <ul aria-label="Classified failures">
              {window.impact.failures.map((failure) => (
                <li key={failure.class}>
                  {failure.class}: {failure.requests}
                </li>
              ))}
            </ul>
          ) : null}
          {window.ranking_state ? <p>Ranking: {window.ranking_state}</p> : null}
          {window.ranked?.length || window.buckets?.length ? (
            <ul aria-label="Ranked scopes and traffic buckets">
              {[...(window.ranked ?? []), ...(window.buckets ?? [])].map((row) => (
                <li key={scopeText(row.scope)}>
                  {scopeText(row.scope)}: {row.impact.requests} completed, {row.impact.affected}{" "}
                  affected, {row.impact.http_5xx} HTTP 5xx
                  {row.impact.failures.map((failure) => (
                    <span key={failure.class}>
                      {" "}
                      · {failure.class}: {failure.requests}
                    </span>
                  ))}
                  {row.impact.last_classified_failure ? (
                    <span>
                      {" "}
                      · Last classified failure at {row.impact.last_failure_at}:{" "}
                      {row.impact.last_classified_failure}
                    </span>
                  ) : null}
                </li>
              ))}
            </ul>
          ) : null}
        </>
      ) : null}
      {pool ? (
        <p>
          Current pool {pool.name} ({pool.scheme}) at {pool.captured_at} ({pool.owner}, {pool.state}
          ): {pool.eligible ?? "unknown"} eligible of {pool.members}; active {pool.active} (limit{" "}
          {pool.max_active || "unlimited"}), pending {pool.pending} (
          {pool.max_pending ? `limit ${String(pool.max_pending)}` : "no queue"}).
        </p>
      ) : null}
    </section>
  );
}

function selectiveRecipe(d: Diagnosis): ProposalRecipe | undefined {
  if (d.freshness.state !== "current") return undefined;
  if (
    !d.scope.question &&
    d.scope.request_id &&
    !d.scope.intended_target &&
    d.evidence.some((ev) => ev.plugin_outcome?.outcome === "guest_exit")
  ) {
    return "plugin_revision";
  }
  if (
    d.scope.question === "grpc" &&
    d.code === "grpc.application_status" &&
    d.evidence.some(
      (ev) =>
        ev.route_id &&
        ev.grpc_outcome?.mode === "transcoded" &&
        ev.grpc_outcome.rpc &&
        ev.grpc_outcome.descriptor_sha256,
    )
  ) {
    return "grpc_unary_mapping";
  }
  if (
    !d.scope.question &&
    d.code === "upstream.error_observed" &&
    d.evidence.some((ev) => ev.fact === "outcome" && ev.route_id && ev.attempts_total === 1) &&
    d.evidence.some((ev) => ev.attempt?.tls_failure === "hostname_mismatch")
  ) {
    return "backend_tls_server_name";
  }
  if (
    d.code === "route.unexpected_selection" &&
    /^[a-zA-Z0-9_.-]{1,128}$/.test(d.scope.intended_target?.replace(/^https?:\/\//, "") ?? "") &&
    d.evidence.some((ev) => ev.fact === "outcome" && ev.route_id)
  ) {
    return "route_target";
  }
  if (
    (d.code === "upstream.no_eligible_members" || d.code === "upstream.eligible") &&
    d.evidence.some(
      ({ member_health: h }) =>
        h?.probe_policy_bound &&
        h.probe_passed === false &&
        h.active === "unhealthy" &&
        (h.probe_http_status === 404 || h.probe_http_status === 410),
    )
  ) {
    return "http_health_path";
  }
  if (
    d.code === "traffic.decision_observed" &&
    d.evidence.some(
      (ev) =>
        ev.traffic_decision?.route_policy_bound &&
        !(ev.traffic_decision.decision === "allowed" && ev.status === 429),
    )
  ) {
    return "route_rate_limit";
  }
  return undefined;
}

function SelectiveProposalForm({
  recipe,
  finding,
  onIntent,
}: {
  readonly recipe: ProposalRecipe;
  readonly finding: Diagnosis;
  readonly onIntent: (intent: ProposalIntent | undefined) => void;
}) {
  const id = useId();
  const [owner, setOwner] = useState("");
  const [value, setValue] = useState("");
  const [rate, setRate] = useState("");
  const [member, setMember] = useState("");
  const [revision, setRevision] = useState({ history_id: "", filename: "", digest: "" });
  const pool = finding.scope.intended_target?.replace(/^https?:\/\//, "") ?? "";
  const tls = recipe === "backend_tls_server_name";
  const members = finding.evidence.flatMap(({ member_health: h, attempt }) => {
    if (tls) return attempt?.tls_failure === "hostname_mismatch" ? [attempt.backend] : [];
    return h?.probe_policy_bound &&
      h.probe_passed === false &&
      h.active === "unhealthy" &&
      (h.probe_http_status === 404 || h.probe_http_status === 410)
      ? [h.backend]
      : [];
  });
  function change(
    nextOwner: string,
    nextValue: string,
    nextRate: string,
    nextMember: string,
    nextRevision = revision,
  ) {
    const ref = nextOwner.trim();
    if (!ref) {
      onIntent(undefined);
      return;
    }
    switch (recipe) {
      case "plugin_revision":
        onIntent(
          nextRevision.history_id.trim() &&
            nextRevision.filename.endsWith(".wasm") &&
            /^(sha256:)?[0-9a-f]{64}$/.test(nextRevision.digest)
            ? { owner_reference: ref, plugin_revision: nextRevision }
            : undefined,
        );
        break;
      case "route_target":
        onIntent(/^[a-zA-Z0-9_.-]{1,128}$/.test(pool) ? { owner_reference: ref, pool } : undefined);
        break;
      case "http_health_path":
        onIntent(
          nextValue.startsWith("/") && nextMember
            ? { owner_reference: ref, readiness_path: nextValue, member: nextMember }
            : undefined,
        );
        break;
      case "backend_tls_server_name":
        onIntent(
          nextValue.trim() && nextMember
            ? { owner_reference: ref, server_name: nextValue.trim(), member: nextMember }
            : undefined,
        );
        break;
      case "grpc_unary_mapping":
        onIntent(
          /^[A-Za-z_]\w*(\.[A-Za-z_]\w*)+$/.test(nextValue.trim())
            ? { owner_reference: ref, rpc: nextValue.trim() }
            : undefined,
        );
        break;
      case "route_rate_limit":
        onIntent(
          /^[1-9][0-9]*$/.test(nextRate) && Number.isSafeInteger(Number(nextRate))
            ? { owner_reference: ref, rate: Number(nextRate) }
            : undefined,
        );
        break;
    }
  }
  return (
    <div className="grid gap-2 text-sm">
      {recipe === "route_target" ? (
        <p>
          Intended existing pool: <code>{pool || "Diagnose again with the intended pool"}</code>
        </p>
      ) : null}
      <label htmlFor={`${id}-owner`}>Operator-confirmed owner or approval reference</label>
      <input
        id={`${id}-owner`}
        value={owner}
        maxLength={128}
        className="rounded border border-jul-border bg-transparent px-2 py-1"
        onChange={(e) => {
          const next = e.target.value;
          setOwner(next);
          change(next, value, rate, member);
        }}
      />
      {recipe === "plugin_revision"
        ? (
            [
              ["history_id", "Prior managed History snapshot ID", 64],
              ["filename", "Staged WASM filename", 255],
              ["digest", "Approved module SHA-256 digest", 71],
            ] as const
          ).map(([field, label, maxLength]) => (
            <label key={field}>
              {label}
              <input
                value={revision[field]}
                maxLength={maxLength}
                className="block rounded border border-jul-border bg-transparent px-2 py-1"
                onChange={(e) => {
                  const next = { ...revision, [field]: e.target.value.trim() };
                  setRevision(next);
                  change(owner, value, rate, member, next);
                }}
              />
            </label>
          ))
        : null}
      {recipe === "http_health_path" || tls ? (
        <>
          <label htmlFor={`${id}-member`}>
            {tls ? "Confirm the failed backend" : "Failed member"}
          </label>
          <select
            id={`${id}-member`}
            value={member}
            className="rounded border border-jul-border bg-transparent px-2 py-1"
            onChange={(e) => {
              const next = e.target.value;
              setMember(next);
              change(owner, value, rate, next);
            }}
          >
            <option value="">Select the exact member</option>
            {members.map((backend) => (
              <option key={backend} value={backend}>
                {backend}
              </option>
            ))}
          </select>
          <label htmlFor={`${id}-path`}>
            {tls ? "Owner-confirmed backend server name" : "Owner-confirmed readiness path"}
          </label>
          <input
            id={`${id}-path`}
            value={value}
            maxLength={tls ? 253 : 256}
            className="rounded border border-jul-border bg-transparent px-2 py-1"
            onChange={(e) => {
              const next = e.target.value;
              setValue(next);
              change(owner, next, rate, member);
            }}
          />
        </>
      ) : null}
      {recipe === "grpc_unary_mapping" ? (
        <>
          <label htmlFor={`${id}-rpc`}>Owner-confirmed replacement RPC</label>
          <input
            id={`${id}-rpc`}
            value={value}
            maxLength={256}
            className="rounded border border-jul-border bg-transparent px-2 py-1"
            onChange={(e) => {
              const next = e.target.value;
              setValue(next);
              change(owner, next, rate, member);
            }}
          />
        </>
      ) : null}
      {recipe === "route_rate_limit" ? (
        <>
          <label htmlFor={`${id}-rate`}>Owner-confirmed requests per second</label>
          <input
            id={`${id}-rate`}
            value={rate}
            inputMode="numeric"
            className="rounded border border-jul-border bg-transparent px-2 py-1"
            onChange={(e) => {
              const next = e.target.value;
              setRate(next);
              change(owner, value, next, member);
            }}
          />
        </>
      ) : null}
    </div>
  );
}

function RouteProposal({
  finding,
  proposal,
  loading,
  error,
  canPropose,
  recipe,
  intentReady,
  children,
  onReview,
  onExport,
  onNativeReview,
  onCancel,
  onReject,
}: {
  readonly finding: Diagnosis;
  readonly proposal: RouteCorrectionProposal | undefined;
  readonly loading: boolean;
  readonly error: string;
  readonly canPropose: boolean;
  readonly recipe?: ProposalRecipe | undefined;
  readonly intentReady?: boolean;
  readonly children?: React.ReactNode;
  readonly onReview: () => void;
  readonly onExport: () => void;
  readonly onNativeReview: () => void;
  readonly onCancel: () => void;
  readonly onReject: () => void;
}) {
  const [copyMessage, setCopyMessage] = useState("");
  const selective = proposal?.schema === "jul.selective-proposal.v1" ? proposal : undefined;
  const operation =
    proposal?.schema === "jul.route-correction-proposal.v1"
      ? proposal.operation
      : selective?.patch_operation;
  const handoff =
    selective?.native_intent ??
    (operation && proposal
      ? {
          base_version: proposal.base_version,
          ops: [operation],
          ...(selective ? { proposal_review: selectiveExportBinding(selective, finding) } : {}),
        }
      : undefined);
  const modifications = proposal?.assessment.diff.modifications ?? [];
  const valueFreeLifecycleProjections =
    modifications.length > 0 &&
    modifications.every(
      (entry) =>
        entry.before === "" &&
        entry.after === "" &&
        entry.name?.startsWith("servers.*.locations.*.") === true,
    );

  async function copyPatch() {
    if (!handoff) return;
    try {
      const assertIdentity = captureAdminIdentity();
      await navigator.clipboard.writeText(JSON.stringify(handoff, null, 2));
      assertIdentity();
      setCopyMessage(
        selective?.native_intent
          ? "Review-only intent copied. It cannot be applied."
          : "Typed patch copied. It remains a review artifact.",
      );
    } catch (err) {
      setCopyMessage(
        err instanceof Error
          ? `Copy failed: ${err.message}`
          : "Copy failed. Select the patch JSON below.",
      );
    }
  }

  function selectiveExportBinding(
    proposal: Extract<RouteCorrectionProposal, { schema: "jul.selective-proposal.v1" }>,
    finding: Diagnosis,
  ): RouteCorrectionProposalInput {
    return {
      action: "export",
      finding,
      base_version: proposal.base_version,
      authority: proposal.authority,
      selective: {
        recipe: proposal.selective.recipe,
        intent: proposal.selective.intent,
        review_id: proposal.selective.review_id,
      },
    };
  }

  return (
    <section
      aria-label="Route correction proposal"
      className="space-y-3 rounded border border-jul-border p-3"
    >
      <h3 className="font-medium">
        {recipe ? "Review a bounded correction" : "Review one route correction"}
      </h3>
      <p className="text-sm">
        {recipe ? (
          "Jul revalidates the finding and native plan. Review and export never publish configuration or send traffic."
        ) : (
          <>
            The bounded S1 proposal removes only the competing exact <code>/api/</code> route on{" "}
            <code>127.0.0.1:18081</code>. Jul revalidates the finding and native plan before export.
          </>
        )}
      </p>
      {children}
      {!canPropose ? (
        <p role="status" className="text-sm text-jul-muted">
          Review/export needs status:read, observability:read, config:write and config:raw.
        </p>
      ) : null}
      {!proposal ? (
        <>
          <button
            type="button"
            onClick={onReview}
            disabled={loading || !canPropose || Boolean(recipe && !intentReady)}
            className="rounded border border-jul-border px-3 py-1 text-sm disabled:opacity-50"
          >
            {recipe ? "Review correction" : "Review route correction"}
          </button>
          {recipe && !intentReady ? (
            <p role="status" className="text-sm">
              Complete the owner-confirmed intent before review.
            </p>
          ) : null}
        </>
      ) : (
        <div className="space-y-3 text-sm">
          <p>
            Proposal state: <strong>{proposal.state}</strong> · authority{" "}
            <strong>{proposal.authority.config_authority}</strong> (
            {proposal.authority.config_authority_source})
          </p>
          <p>
            Base version <code>{proposal.base_version}</code> · serving generation{" "}
            <code>{String(proposal.target.generation ?? "-")}</code>
          </p>
          <p>{proposal.assessment.summary}</p>
          <p aria-label="Native diff">{proposal.assessment.diff.summary}</p>
          {selective ? (
            <>
              <p aria-label="Exact semantic diff">
                <code>
                  {selective.selective.edit.resource} {selective.selective.edit.field}
                </code>
                : <code>{selective.selective.edit.before}</code> →{" "}
                <code>{selective.selective.edit.after}</code>
              </p>
              <p>
                Intent: operator-confirmed reference{" "}
                <code>{selective.selective.intent.owner_reference}</code>.
              </p>
              <p>
                Evidence expires at <time>{selective.selective.evidence_expires_at}</time>.
              </p>
              <ul aria-label="Proposal evidence">
                {selective.selective.evidence.map((ev, index) => (
                  <EvidenceLine key={index} ev={ev} intent="unknown" />
                ))}
              </ul>
              {selective.selective.route_consumers?.map((c, index) => (
                <p key={index}>
                  {selective.selective.recipe === "backend_tls_server_name"
                    ? "Affected route:"
                    : "Pool consumer:"}{" "}
                  <code>
                    {c.listen} {c.match} {c.path}; server names:{" "}
                    {c.server_names.length > 0
                      ? c.server_names.join(", ")
                      : "(unnamed virtual host)"}
                    {c.route_id ? `; route ID: ${c.route_id}` : ""}
                  </code>
                </p>
              ))}
              <p>Verify: {selective.selective.verification}</p>
              <p>Recover: {selective.selective.recovery}</p>
            </>
          ) : null}
          {proposal.assessment.diff.removals?.map((entry, index) => (
            <p key={`${entry.name ?? entry.kind}-${String(index)}`}>
              Removal: <code>{entry.name ?? entry.kind}</code> — {entry.detail}
            </p>
          ))}
          {modifications.length > 0 ? (
            <p>
              Native diff also contains {modifications.length} modification entries
              {valueFreeLifecycleProjections
                ? " — value-free wildcard lifecycle projections with empty before/after values."
                : "; inspect each entry in the full diff below."}
            </p>
          ) : null}
          {proposal.assessment.diff.warnings?.map((warning) => (
            <p key={warning} role="note" className="text-jul-warning">
              Plan warning: {warning}
            </p>
          ))}
          {selective?.selective.recipe === "route_target" &&
            selective.assessment.sharing?.entries.map((entry, index) => (
              <p key={entry.ref.route_id ?? index} role="note">
                Native sharing review required: {entry.reasons?.join("; ")}. Old-target exchanges
                retire within {entry.retirement_bound} by default.
              </p>
            ))}
          <p>
            Lifecycle metadata: hot={String(proposal.assessment.lifecycle.can_apply_hot)}, restart
            staging={String(proposal.assessment.lifecycle.can_stage_restart)}. Sharing
            acknowledgement required=
            {String(proposal.assessment.sharing?.requires_acknowledgement ?? false)}.
          </p>
          <details>
            <summary>Full native diff, validation and lifecycle</summary>
            <pre className="max-h-80 overflow-auto whitespace-pre-wrap text-xs">
              {JSON.stringify(
                {
                  diff: proposal.assessment.diff,
                  validation_errors: proposal.assessment.validation_errors,
                  lifecycle: proposal.assessment.lifecycle,
                  sharing: proposal.assessment.sharing,
                },
                null,
                2,
              )}
            </pre>
          </details>
          <p>{proposal.handoff}</p>
          {handoff ? (
            <div className="space-y-2">
              <p>
                {selective?.native_intent
                  ? "Native sharing review required (not an apply payload):"
                  : "Typed patch handoff (no candidate source bytes are included):"}
              </p>
              <pre
                aria-label={
                  selective?.native_intent ? "Typed native sharing intent" : "Typed patch export"
                }
                className="overflow-auto whitespace-pre-wrap text-xs"
              >
                {JSON.stringify(handoff, null, 2)}
              </pre>
              <button
                type="button"
                onClick={() => void copyPatch()}
                className="rounded border border-jul-border px-3 py-1 text-sm"
              >
                {selective?.native_intent ? "Copy review intent JSON" : "Copy patch JSON"}
              </button>
              {copyMessage ? <p role="status">{copyMessage}</p> : null}
            </div>
          ) : null}
          <div className="flex gap-2">
            {proposal.state === "reviewed" ? (
              <button
                type="button"
                onClick={onExport}
                disabled={loading || !canPropose || !proposal.assessment.valid}
                className="rounded bg-jul-accent px-3 py-1 text-sm text-white disabled:opacity-50"
              >
                {recipe === "route_target"
                  ? "Revalidate and export review intent"
                  : "Revalidate and export patch"}
              </button>
            ) : null}
            {selective && handoff ? (
              <button
                type="button"
                onClick={onNativeReview}
                disabled={loading || !canPropose}
                className="rounded border border-jul-border px-3 py-1 text-sm disabled:opacity-50"
              >
                {selective.native_intent
                  ? "Open native sharing review"
                  : "Open native configuration review"}
              </button>
            ) : null}
            <button
              type="button"
              onClick={onReject}
              className="rounded border border-jul-border px-3 py-1 text-sm"
            >
              Reject proposal
            </button>
            <a href="#diagnosis-finding" className="self-center text-sm underline">
              Back to finding
            </a>
          </div>
        </div>
      )}
      {loading ? (
        <div className="flex items-center gap-2">
          <p role="status">Revalidating proposal…</p>
          <button
            type="button"
            onClick={onCancel}
            className="rounded border border-jul-border px-3 py-1 text-sm"
          >
            Cancel
          </button>
        </div>
      ) : null}
      {error ? <p role="alert">{error}</p> : null}
      <p className="text-xs text-jul-muted">
        Review/export never applies, stages, reloads or persists a candidate.
      </p>
    </section>
  );
}

function selectionText(
  state: string,
  selection: NonNullable<Diagnosis["disk"]>["source_selection"],
) {
  if (!selection) return state === "no_match" ? "No route selected" : state;
  return [
    selection.listen,
    selection.server_names?.join(", "),
    selection.route_id,
    selection.server_index !== undefined && selection.location_index !== undefined
      ? `server ${String(selection.server_index)} / location ${String(selection.location_index)}`
      : undefined,
    selection.match_type,
    selection.match || "(listener)",
    selection.action,
    selection.upstream ?? selection.target,
  ]
    .filter(Boolean)
    .join(" · ");
}

// DiagnosePanel explains one request against the serving configuration. It
// reads evidence only: it sends no traffic and changes nothing.
function WAFEvaluationHandoff({
  finding,
  event,
  onVerify,
}: {
  readonly finding: Diagnosis;
  readonly event: NonNullable<DiagnosisEvidence["waf_event"]>;
  readonly onVerify: () => void;
}) {
  const [benign, setBenign] = useState(false);
  const [context, setContext] = useState<WAFEvaluationContext>();
  const [problem, setProblem] = useState("");
  const [working, setWorking] = useState(false);
  const flight = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => flight.current?.abort(), []);

  const run = async () => {
    flight.current?.abort();
    const control = new AbortController();
    flight.current = control;
    setWorking(true);
    setContext(undefined);
    setProblem("");
    try {
      const result = await exportWAFEvaluationContext(
        {
          target: finding.target,
          event_id: event.event_id,
          policy_digest: event.policy_digest,
          operator_classified_benign: benign,
        },
        control.signal,
      );
      if (control.signal.aborted) return;
      if (
        result.event_id !== event.event_id ||
        result.policy_digest !== event.policy_digest ||
        result.scope !== event.evaluation_scope ||
        result.target.serving_version !== finding.target.serving_version ||
        result.target.boot_id !== finding.target.boot_id ||
        result.target.generation !== finding.target.generation
      )
        throw new Error("The exported scope differs from this finding. Run Diagnose again.");
      setContext(result);
    } catch (error) {
      if (!control.signal.aborted)
        setProblem(error instanceof Error ? error.message : "WAF context export failed.");
    } finally {
      if (!control.signal.aborted) setWorking(false);
    }
  };

  return (
    <section className="space-y-2" aria-label="WAF evaluation handoff">
      <p>Review scope: {event.evaluation_scope}. Export supplies local evaluation context only.</p>
      <label className="block">
        <input
          type="checkbox"
          className="size-4 accent-jul-accent"
          checked={benign}
          disabled={working}
          onChange={(e) => {
            setBenign(e.target.checked);
            setContext(undefined);
            setProblem("");
          }}
        />{" "}
        I classify this benign application request as a suspected false positive.
      </label>
      <button
        type="button"
        disabled={!benign || working}
        onClick={() => void run()}
        className="rounded border border-jul-border px-3 py-1 text-sm disabled:opacity-50"
      >
        Export WAF evaluation context
      </button>
      {working ? <p role="status">Rechecking WAF evidence…</p> : null}
      {problem ? <p role="alert">{problem}</p> : null}
      {context ? (
        <pre aria-label="WAF evaluation context" className="whitespace-pre-wrap">
          {JSON.stringify(context, null, 2)}
        </pre>
      ) : null}
      {context?.before ? (
        <>
          <p>
            Save this context and a protected copy of the original configuration, assets and native
            WAF manifest. Use the local evaluator to issue a signed candidate review.
          </p>
          <button type="button" onClick={onVerify}>
            Continue to WAF verification
          </button>
        </>
      ) : null}
    </section>
  );
}

export function DiagnosePanel() {
  const { has, identity } = usePermission();
  const navigate = useNavigate();
  const location = useLocation();
  const query = new URLSearchParams(location.search);
  const linkedPool = query.get("pacing_pool") ?? "";
  const linkedDirection = query.get("pacing_direction");
  const linkedPacing =
    /^[a-z][a-z0-9_-]{0,31}$/.test(linkedPool) &&
    (linkedDirection === "upload" || linkedDirection === "download");
  const {
    diagnosis: handoffDiagnosis,
    clearDiagnosis,
    setDiagnosis: saveDiagnosis,
  } = useDiagnosisHandoff();
  const id = useId();
  const identityKey =
    identity === null
      ? "anonymous"
      : JSON.stringify([
          identity.principal,
          identity.token_id,
          identity.role,
          [...identity.permissions].sort(),
        ]);
  const previousIdentity = useRef(identityKey);
  const [question, setQuestion] = useState<DiagnoseQuestion>(() =>
    linkedPacing ? "pacing_pool" : (handoffDiagnosis?.scope.question ?? "route"),
  );
  const [selected, setSelected] = useState(linkedPacing || Boolean(handoffDiagnosis));
  const [pickerOpen, setPickerOpen] = useState(!linkedPacing && !handoffDiagnosis);
  const changeButton = useRef<HTMLButtonElement>(null);
  const formHeading = useRef<HTMLHeadingElement>(null);
  const focusOnClose = useRef<"change" | "heading" | undefined>(undefined);
  useEffect(() => {
    if (!pickerOpen && focusOnClose.current) {
      (focusOnClose.current === "change" ? changeButton.current : formHeading.current)?.focus();
      focusOnClose.current = undefined;
    }
  }, [pickerOpen]);
  const [method, setMethod] = useState(() => handoffDiagnosis?.scope.method ?? "GET");
  const [scheme, setScheme] = useState<"http" | "https">(
    () => handoffDiagnosis?.scope.scheme ?? "http",
  );
  const [host, setHost] = useState(() => handoffDiagnosis?.scope.host ?? "");
  const [path, setPath] = useState(() => handoffDiagnosis?.scope.path ?? "/");
  const [listen, setListen] = useState(() => handoffDiagnosis?.scope.listen ?? "");
  const [requestId, setRequestId] = useState(() => handoffDiagnosis?.scope.request_id ?? "");
  const [intended, setIntended] = useState(() => handoffDiagnosis?.scope.intended_target ?? "");
  const [pool, setPool] = useState("");
  const [pacingPool, setPacingPool] = useState(linkedPacing ? linkedPool : "");
  const [pacingDirection, setPacingDirection] = useState<"download" | "upload">(
    linkedPacing && linkedDirection === "upload" ? "upload" : "download",
  );
  const [nativeListen, setNativeListen] = useState("");
  const [nativeRoute, setNativeRoute] = useState("");
  const [nativePool, setNativePool] = useState("");
  const [nativeScheme, setNativeScheme] = useState<"" | "http" | "https">("");
  const [nativeTransport, setNativeTransport] = useState<"" | "tcp" | "udp">("");
  const [nativeRef, setNativeRef] = useState("");
  const [backendRouteId, setBackendRouteId] = useState("");
  const [tlsRouteId, setTLSRouteId] = useState("");
  const [backendPool, setBackendPool] = useState("");
  const [triageScope, setTriageScope] = useState<"node" | "route" | "pool" | "listener">("node");
  const [triageRoute, setTriageRoute] = useState("");
  const [triageListen, setTriageListen] = useState("");
  const [triageWindow, setTriageWindow] = useState("10");
  const [authRoute, setAuthRoute] = useState("");
  const [eventId, setEventId] = useState("");
  const [traceId, setTraceId] = useState("");
  const [wafRequestId, setWafRequestId] = useState("");
  const [wafVerification, setWAFVerification] = useState(emptyWAFVerification);
  const [applyId, setApplyId] = useState(() => handoffDiagnosis?.scope.apply_id ?? "");
  const [changeRoute, setChangeRoute] = useState("");
  const [recoveryApply, setRecoveryApply] = useState("");
  const [restoredVersion, setRestoredVersion] = useState("");
  const [priorActivation, setPriorActivation] = useState("");
  const [restoredActivation, setRestoredActivation] = useState("");
  const [controlRoute, setControlRoute] = useState("");
  const [routeRequest, setRouteRequest] = useState("");
  const [priorRequest, setPriorRequest] = useState("");
  const [controlRequest, setControlRequest] = useState("");
  const [poolScheme, setPoolScheme] = useState<"http" | "https">("http");
  const [sentVersion, setSentVersion] = useState("");
  const [sentBoot, setSentBoot] = useState("");
  const [targetVersion, setTargetVersion] = useState("");
  const [targetBoot, setTargetBoot] = useState("");
  const [finding, setFinding] = useState<Diagnosis | undefined>(() =>
    linkedPacing ? undefined : handoffDiagnosis,
  );
  const [proposal, setProposal] = useState<RouteCorrectionProposal>();
  const [proposalIntent, setProposalIntent] = useState<ProposalIntent>();
  const [error, setError] = useState("");
  const [proposalError, setProposalError] = useState("");
  const [loading, setLoading] = useState(false);
  const [proposalLoading, setProposalLoading] = useState(false);
  const request = useRef<AbortController | null>(null);
  const proposalRequest = useRef<AbortController | null>(null);
  const recipe = finding ? selectiveRecipe(finding) : undefined;

  useEffect(() => {
    const revoke = () => {
      request.current?.abort();
      proposalRequest.current?.abort();
      setFinding(undefined);
      clearDiagnosis();
      setProposal(undefined);
      setProposalIntent(undefined);
      setLoading(false);
      setProposalLoading(false);
      setError("Access changed. Refresh your credentials and diagnose again.");
      setProposalError("");
    };
    const identityChanged = () => {
      request.current?.abort();
      proposalRequest.current?.abort();
      setFinding(undefined);
      clearDiagnosis();
      setProposal(undefined);
      setProposalIntent(undefined);
      setLoading(false);
      setProposalLoading(false);
      setError("Credentials changed. Diagnose again before reviewing or exporting.");
      setProposalError("");
    };
    window.addEventListener(FORBIDDEN_EVENT, revoke);
    window.addEventListener(UNAUTHORIZED_EVENT, revoke);
    window.addEventListener("jul:credential-changed", identityChanged);
    return () => {
      request.current?.abort();
      proposalRequest.current?.abort();
      window.removeEventListener(FORBIDDEN_EVENT, revoke);
      window.removeEventListener(UNAUTHORIZED_EVENT, revoke);
      window.removeEventListener("jul:credential-changed", identityChanged);
    };
  }, [clearDiagnosis]);

  useEffect(() => {
    if (previousIdentity.current === identityKey) return;
    previousIdentity.current = identityKey;
    setWAFVerification(emptyWAFVerification);
    request.current?.abort();
    proposalRequest.current?.abort();
    setFinding(undefined);
    clearDiagnosis();
    setProposal(undefined);
    setProposalIntent(undefined);
    setLoading(false);
    setProposalLoading(false);
    setError("Access identity changed. Diagnose again before reviewing or exporting.");
    setProposalError("");
  }, [clearDiagnosis, identityKey]);

  if (!has("status:read")) {
    return (
      <p role="status">
        Permission denied: diagnosis needs status:read; request evidence also needs
        observability:read.
      </p>
    );
  }

  const poolQuestion = question === "upstream";
  const pacingPoolQuestion = question === "pacing_pool";
  const wafQuestion = question === "waf";
  const wafVerifyQuestion = question === "waf_verify";
  const reloadQuestion = question === "reload";
  const diskQuestion = question === "disk";
  const tlsQuestion = question === "tls";
  const backendTLSQuestion = question === "backend_tls";
  const triageQuestion = question === "triage";
  const changeQuestion = question === "change";
  const authQuestion = question === "auth";
  const admissionQuestion = question === "admission";
  const pressureQuestion = question === "pressure";
  const discoveryQuestion = question === "discovery";
  const http3Question = question === "http3";
  const l4Question = question === "stream";
  const longLived = l4Question || question === "grpc_stream";
  const selectsPool =
    poolQuestion || discoveryQuestion || (triageQuestion && triageScope === "pool");
  const expectedTarget =
    reloadQuestion ||
    diskQuestion ||
    tlsQuestion ||
    backendTLSQuestion ||
    triageQuestion ||
    changeQuestion ||
    authQuestion ||
    admissionQuestion ||
    pressureQuestion ||
    pacingPoolQuestion ||
    discoveryQuestion ||
    http3Question ||
    longLived ||
    wafVerifyQuestion;
  const needsRoute =
    !reloadQuestion &&
    !wafQuestion &&
    !wafVerifyQuestion &&
    !tlsQuestion &&
    !backendTLSQuestion &&
    !triageQuestion &&
    !authQuestion &&
    !admissionQuestion &&
    !pressureQuestion &&
    !pacingPoolQuestion &&
    !discoveryQuestion &&
    !http3Question &&
    !longLived &&
    (!poolQuestion || Boolean(requestId.trim()));
  const invalidPool =
    selectsPool &&
    (!/^[a-zA-Z0-9_.-]{1,128}$/.test(pool.trim()) || [".", ".."].includes(pool.trim()));
  const invalidWAF =
    wafQuestion &&
    ([eventId, traceId, wafRequestId].filter((id) => id.trim() !== "").length !== 1 ||
      (eventId.trim() !== "" && !/^wev_[0-9a-f]{32}$/.test(eventId.trim())) ||
      (traceId.trim() !== "" && !/^[0-9a-f]{32}$/.test(traceId.trim())));
  const invalid =
    invalidPool ||
    (pacingPoolQuestion && !/^[a-z][a-z0-9_-]{0,31}$/.test(pacingPool.trim())) ||
    invalidWAF ||
    (authQuestion && !/^[a-z0-9][a-z0-9_-]{0,63}$/.test(authRoute.trim())) ||
    (backendTLSQuestion && (backendRouteId.trim() === "") === (backendPool.trim() === "")) ||
    (reloadQuestion && (applyId.trim() === "" || applyId.trim().length > 64)) ||
    (changeQuestion &&
      (!/^[a-z0-9][a-z0-9_-]{0,63}$/.test(changeRoute.trim()) ||
        [priorActivation, restoredActivation].some(
          (v) => v.trim() && (!/^[1-9][0-9]*$/.test(v.trim()) || !Number.isSafeInteger(Number(v))),
        ))) ||
    (diskQuestion && !has("diagnose:disk")) ||
    ((tlsQuestion || admissionQuestion) && listen.trim() === "") ||
    (triageQuestion &&
      ((triageScope === "route" && !/^[a-z0-9][a-z0-9_-]{0,63}$/.test(triageRoute.trim())) ||
        (triageScope === "listener" && triageListen.trim() === ""))) ||
    ((question === "traffic" || question === "grpc" || question === "lifecycle") &&
      requestId.trim() === "") ||
    (needsRoute && (host.trim() === "" || path.trim() === ""));

  const canCheckTLS = tlsQuestion && host.trim() !== "" && has("diagnose:tls-check");

  async function submit(tlsCheck = false) {
    if (invalid || (tlsCheck && !canCheckTLS)) return;
    let wafInput: DiagnoseInput["waf_verification"];
    if (wafVerifyQuestion) {
      try {
        wafInput = wafVerificationInput(wafVerification);
      } catch {
        setFinding(undefined);
        setError("Enter valid signed WAF artifact JSON and numeric references.");
        return;
      }
    }
    request.current?.abort();
    proposalRequest.current?.abort();
    proposalRequest.current = null;
    const controller = new AbortController();
    request.current = controller;
    setLoading(true);
    setProposalLoading(false);
    setError("");
    setProposalError("");
    setFinding(undefined);
    clearDiagnosis();
    setProposal(undefined);
    setProposalIntent(undefined);
    const sentUnder = optionalTarget(sentVersion, sentBoot);
    const target = optionalTarget(targetVersion, targetBoot);
    const input: DiagnoseInput = {
      ...(question !== "route" ? { question } : {}),
      ...(wafInput ? { waf_verification: wafInput } : {}),
      ...(reloadQuestion || (changeQuestion && applyId.trim()) ? { apply_id: applyId.trim() } : {}),
      ...(expectedTarget && target ? { target } : {}),
      ...(pacingPoolQuestion ? { pool: pacingPool.trim(), pacing_direction: pacingDirection } : {}),
      ...(longLived
        ? {
            ...(nativeListen.trim() ? { listen: nativeListen.trim() } : {}),
            ...(nativeRoute.trim() ? { route_id: nativeRoute.trim() } : {}),
            ...(nativePool.trim() ? { pool: nativePool.trim() } : {}),
            ...(l4Question && nativeTransport ? { transport: nativeTransport } : {}),
            ...(!l4Question && nativeScheme ? { pool_scheme: nativeScheme } : {}),
            ...(!l4Question && nativeRef.trim() ? { stream_ref: nativeRef.trim() } : {}),
          }
        : {}),
      ...(authQuestion ? { route_id: authRoute.trim() } : {}),
      ...(changeQuestion
        ? {
            route_id: changeRoute.trim(),
            change: {
              ...(recoveryApply.trim() ? { recovery_apply_id: recoveryApply.trim() } : {}),
              ...(restoredVersion.trim()
                ? { restored_source_version: restoredVersion.trim() }
                : {}),
              ...(priorActivation.trim() ? { prior_activation: Number(priorActivation) } : {}),
              ...(restoredActivation.trim()
                ? { restored_activation: Number(restoredActivation) }
                : {}),
              ...(controlRoute.trim() ? { control_route_id: controlRoute.trim() } : {}),
              ...(routeRequest.trim() ? { route_request_id: routeRequest.trim() } : {}),
              ...(priorRequest.trim() ? { prior_request_id: priorRequest.trim() } : {}),
              ...(controlRequest.trim() ? { control_request_id: controlRequest.trim() } : {}),
            },
          }
        : {}),
      ...(tlsQuestion
        ? {
            listen: listen.trim(),
            sni: host.trim(),
            ...(tlsRouteId.trim() ? { route_id: tlsRouteId.trim() } : {}),
          }
        : {}),
      ...(admissionQuestion ? { listen: listen.trim() } : {}),
      ...(http3Question ? { listen: listen.trim(), host: host.trim() } : {}),
      ...(tlsCheck ? { tls_check: true } : {}),
      ...(selectsPool ? { pool: pool.trim(), pool_scheme: poolScheme } : {}),
      ...(backendTLSQuestion
        ? backendRouteId.trim()
          ? { route_id: backendRouteId.trim() }
          : { pool: backendPool.trim() }
        : {}),
      ...(triageQuestion
        ? {
            window_seconds: Number(triageWindow),
            ...(triageScope === "route" ? { route_id: triageRoute.trim() } : {}),
            ...(triageScope === "listener" ? { listen: triageListen.trim() } : {}),
          }
        : {}),
      ...(needsRoute
        ? {
            method: method.trim().toUpperCase(),
            ...(scheme === "https" ? { scheme } : {}),
            host: host.trim(),
            path: path.trim(),
            ...(listen.trim() ? { listen: listen.trim() } : {}),
          }
        : {}),
      ...(wafQuestion
        ? {
            ...(eventId.trim() ? { event_id: eventId.trim() } : {}),
            ...(traceId.trim() ? { trace_id: traceId.trim() } : {}),
            ...(wafRequestId.trim() ? { request_id: wafRequestId.trim() } : {}),
          }
        : !expectedTarget && requestId.trim()
          ? { request_id: requestId.trim() }
          : {}),
      ...(question === "route" && intended.trim() ? { intended_target: intended.trim() } : {}),
      ...(!expectedTarget && sentUnder ? { sent_under: sentUnder } : {}),
    };
    try {
      const d = await diagnoseRequest(input, controller.signal);
      if (!controller.signal.aborted) {
        if ((d.scope.question ?? "route") !== question) {
          setError("Diagnosis unavailable: the response answered a different question.");
          return;
        }
        if (
          pacingPoolQuestion &&
          (d.scope.pool !== input.pool || d.scope.pacing_direction !== input.pacing_direction)
        ) {
          setError("Diagnosis unavailable: the response described a different pacing pool.");
          return;
        }
        setFinding(d);
        if (
          allowsDiagnosisHandoff(question) &&
          allowsDiagnosisHandoff(d.scope.question) &&
          (question !== "traffic" || findingContextForAskJul(d))
        )
          saveDiagnosis(d);
      }
    } catch (err) {
      if (controller.signal.aborted) return;
      setError(
        err instanceof ApiError
          ? err.message
          : "Diagnosis unavailable: the response was not a jul.diagnosis.v1 finding.",
      );
    } finally {
      if (request.current === controller) {
        request.current = null;
        setLoading(false);
      }
    }
  }

  function cancel() {
    request.current?.abort();
    request.current = null;
    setLoading(false);
    setError("Cancelled. No finding was produced and nothing was changed.");
  }

  function openRollbackReview() {
    if (
      !finding ||
      finding.disk?.relation !== "route_divergent" ||
      finding.disk.config_authority !== "managed"
    ) {
      return;
    }
    void navigate("/history", {
      state: {
        diagnosisRollbackReview: {
          target: finding.target,
          authority: finding.disk.config_authority,
          source_version: finding.disk.source_version,
          scope: finding.scope,
        },
      },
    });
  }

  async function runProposal(action: RouteCorrectionProposalInput["action"]) {
    if (!finding || (recipe && !proposalIntent)) return;
    const binding = action !== "review" ? proposal : undefined;
    if (action !== "review" && !binding) return;
    if (action === "native_review" && binding?.schema !== "jul.selective-proposal.v1") return;
    proposalRequest.current?.abort();
    const controller = new AbortController();
    proposalRequest.current = controller;
    setProposalLoading(true);
    setProposalError("");
    try {
      const assertIdentity = captureAdminIdentity();
      const input: RouteCorrectionProposalInput = {
        action: action === "native_review" && recipe !== "route_target" ? "export" : action,
        finding,
        ...(binding ? { base_version: binding.base_version, authority: binding.authority } : {}),
        ...(recipe && proposalIntent
          ? {
              selective: {
                recipe,
                intent: proposalIntent,
                ...(binding?.schema === "jul.selective-proposal.v1"
                  ? { review_id: binding.selective.review_id }
                  : {}),
              },
            }
          : {}),
      };
      if (action === "native_review" && binding?.schema === "jul.selective-proposal.v1") {
        const nativeIntent = binding.native_intent;
        let op: ConfigPatch | undefined = binding.patch_operation;
        if (nativeIntent) {
          const selection = restoreRouteSelection(await fetchRoutes(), {
            version: 3,
            route_id: nativeIntent.route_id,
          });
          controller.signal.throwIfAborted();
          assertIdentity();
          if (
            selection?.loc.action !== "proxy" ||
            selection.loc.target !== binding.selective.edit.before
          ) {
            setProposal(undefined);
            setProposalError(
              "The reviewed route no longer matches. Run Diagnose and review again.",
            );
            return;
          }
          op = {
            op: "route_set_target",
            listen: selection.route.listen,
            server_names: selection.route.server_names ?? [],
            match_type: selection.loc.type,
            path: selection.loc.match,
            target: binding.selective.edit.after,
          };
        }
        if (!op) throw new Error("Export the reviewed handoff before opening native review.");
        const draft = await previewPatchBatchDraft(
          [op],
          binding.base_version,
          input,
          controller.signal,
        );
        controller.signal.throwIfAborted();
        if (proposalRequest.current !== controller) return;
        assertIdentity();
        setPendingDraft(draft);
        void navigate("/config");
        return;
      }
      const next = await routeCorrectionProposal(input, controller.signal);
      if (controller.signal.aborted || proposalRequest.current !== controller) return;
      assertIdentity();
      if (
        next.schema === "jul.selective-proposal.v1" &&
        (next.selective.recipe !== recipe ||
          next.action !== action ||
          next.target.boot_id !== finding.target.boot_id ||
          next.target.serving_version !== finding.target.serving_version ||
          next.target.generation !== finding.target.generation ||
          next.finding_code !== finding.code ||
          next.request_id !== (finding.scope.request_id ?? "") ||
          next.selective.intent.owner_reference !== proposalIntent?.owner_reference ||
          next.selective.intent.pool !== proposalIntent.pool ||
          next.selective.intent.member !== proposalIntent.member ||
          next.selective.intent.readiness_path !== proposalIntent.readiness_path ||
          next.selective.intent.rate !== proposalIntent.rate ||
          next.selective.intent.rpc !== proposalIntent.rpc ||
          next.selective.intent.plugin_revision?.history_id !==
            proposalIntent.plugin_revision?.history_id ||
          next.selective.intent.plugin_revision?.filename !==
            proposalIntent.plugin_revision?.filename ||
          next.selective.intent.plugin_revision?.digest !==
            proposalIntent.plugin_revision?.digest ||
          (binding?.schema === "jul.selective-proposal.v1" &&
            (next.base_version !== binding.base_version ||
              next.authority.config_authority !== binding.authority.config_authority ||
              next.authority.config_authority_source !==
                binding.authority.config_authority_source ||
              next.authority.config_state !== binding.authority.config_state ||
              next.authority.drift !== binding.authority.drift ||
              next.selective.review_id !== binding.selective.review_id)))
      ) {
        throw new Error("The proposal response did not match the requested binding.");
      }
      if (
        next.schema === "jul.selective-proposal.v1" &&
        next.patch_operation?.op === "route_set_grpc_unary_mapping"
      ) {
        const mapping = next.patch_operation.unary_mapping;
        const observed = finding.evidence.find((ev) => ev.fact === "grpc_outcome")?.grpc_outcome;
        if (
          mapping.method !== finding.scope.method ||
          mapping.path !== finding.scope.path ||
          observed?.mode !== "transcoded" ||
          mapping.descriptor_sha256 !== observed.descriptor_sha256 ||
          mapping.from_rpc !== observed.rpc
        ) {
          throw new Error("The unary mapping does not match the diagnosed request.");
        }
      }
      setProposal(next);
    } catch (err) {
      if (controller.signal.aborted) return;
      if (recipe) setProposal(undefined);
      setProposalError(
        err instanceof ApiError
          ? err.message
          : "Proposal unavailable: Jul could not revalidate the finding and native plan.",
      );
    } finally {
      if (proposalRequest.current === controller) {
        proposalRequest.current = null;
        setProposalLoading(false);
      }
    }
  }

  function cancelProposal() {
    proposalRequest.current?.abort();
    proposalRequest.current = null;
    setProposalLoading(false);
    setProposalError("Cancelled. No patch was exported and nothing was changed.");
  }

  function rejectProposal() {
    proposalRequest.current?.abort();
    proposalRequest.current = null;
    setProposal(undefined);
    setProposalLoading(false);
    setProposalError("");
  }

  const resetFinding = () => {
    request.current?.abort();
    proposalRequest.current?.abort();
    request.current = null;
    proposalRequest.current = null;
    setLoading(false);
    setProposalLoading(false);
    setFinding(undefined);
    clearDiagnosis();
    setProposal(undefined);
    setProposalIntent(undefined);
    setProposalError("");
  };

  function selectQuestion(next: DiagnoseQuestion) {
    const same = selected && next === question;
    if (selected && next !== question) {
      resetFinding();
      setError("");
    }
    setQuestion(next);
    setSelected(true);
    setPickerOpen(false);
    focusOnClose.current = same ? "change" : "heading";
  }

  const field = (label: string, key: string, value: string, set: (v: string) => void) => (
    <div className="flex min-w-0 flex-col gap-1">
      <label htmlFor={`${id}-${key}`} className="text-xs text-jul-muted">
        {label}
      </label>
      <input
        id={`${id}-${key}`}
        value={value}
        onChange={(e) => {
          set(e.target.value);
          resetFinding();
        }}
        className="min-w-0 rounded border border-jul-border bg-transparent px-2 py-1 text-sm"
      />
    </div>
  );

  return (
    <div className="space-y-4">
      <div className="flex min-h-8 flex-wrap items-center justify-between gap-2">
        <h2 className="text-lg font-semibold">Diagnose</h2>
        {selected ? (
          <Button
            compact
            buttonRef={changeButton}
            icon={
              pickerOpen ? (
                <svg
                  className="h-3.5 w-3.5"
                  viewBox="0 0 24 24"
                  fill="none"
                  stroke="currentColor"
                  strokeWidth="2"
                  strokeLinecap="round"
                >
                  <path d="m6 6 12 12M18 6 6 18" />
                </svg>
              ) : (
                <svg
                  className="h-3.5 w-3.5"
                  viewBox="0 0 24 24"
                  fill="none"
                  stroke="currentColor"
                  strokeWidth="2"
                  strokeLinecap="round"
                  strokeLinejoin="round"
                >
                  <path d="M4 7h14m-4-4 4 4-4 4M20 17H6m4-4-4 4 4 4" />
                </svg>
              )
            }
            onClick={() => {
              if (pickerOpen) {
                focusOnClose.current = "change";
                setPickerOpen(false);
              } else {
                setPickerOpen(true);
              }
            }}
          >
            {pickerOpen ? "Close picker" : "Change diagnostic"}
          </Button>
        ) : null}
      </div>
      <div hidden={!pickerOpen}>
        <DiagnosticPicker
          onSelect={selectQuestion}
          canCompareSource={has("diagnose:disk")}
          focusSearch={pickerOpen && selected}
        />
      </div>
      <div hidden={pickerOpen || !selected} className="min-w-0 space-y-4 [overflow-wrap:anywhere]">
        <h3 ref={formHeading} tabIndex={-1} className="text-base font-semibold">
          {diagnosticTools.find((tool) => tool.id === question)?.label}
        </h3>
        <form
          className="grid max-w-3xl grid-cols-1 gap-3 sm:grid-cols-2"
          onSubmit={(e) => {
            e.preventDefault();
            void submit();
          }}
        >
          <p className="text-xs text-jul-muted sm:col-span-2">
            Diagnose is read-only. Only the explicit TLS check opens a connection; no provider is
            used. Required inputs are identified below. Request IDs come from X-Request-ID; route
            and apply IDs are available in Routes and Configuration History.
          </p>
          {needsRoute ||
          reloadQuestion ||
          changeQuestion ||
          authQuestion ||
          admissionQuestion ||
          tlsQuestion ||
          backendTLSQuestion ||
          selectsPool ||
          wafQuestion ? (
            <p className="text-xs text-jul-muted sm:col-span-2">
              Required: {needsRoute ? "host and path; " : ""}
              {reloadQuestion ? "managed apply ID; " : ""}
              {authQuestion ? "route ID; " : ""}
              {changeQuestion ? "affected route ID; " : ""}
              {wafQuestion ? "one event ID, request ID or trace ID; " : ""}
              {admissionQuestion || tlsQuestion ? "listener; " : ""}
              {backendTLSQuestion ? "a route ID or probe pool; " : ""}
              {selectsPool ? "upstream pool; " : ""}
              {question === "traffic" || question === "grpc" || question === "lifecycle"
                ? "request ID."
                : ""}
            </p>
          ) : null}
          {pacingPoolQuestion ? (
            <>
              <p className="text-xs text-jul-muted sm:col-span-2">
                Select one named pool and direction. This check needs observability:read and does
                not read request history.
              </p>
              {field("Pacing pool", "pacing-pool", pacingPool, setPacingPool)}
              <label className="flex flex-col gap-1 text-xs text-jul-muted">
                Pacing direction
                <select
                  value={pacingDirection}
                  onChange={(e) => {
                    setPacingDirection(e.target.value === "upload" ? "upload" : "download");
                    resetFinding();
                  }}
                >
                  <option value="download">Download</option>
                  <option value="upload">Upload</option>
                </select>
              </label>
            </>
          ) : null}
          {longLived ? (
            <>
              <p role="note" className="text-sm text-jul-muted sm:col-span-2">
                Leave selectors blank to discover installed scopes, then select a scope and diagnose
                again. Native evidence requires status:read and observability:read.
              </p>
              {field("Native listener", "native-listen", nativeListen, setNativeListen)}
              {field("Native route ID", "native-route", nativeRoute, setNativeRoute)}
              {field("Native upstream pool", "native-pool", nativePool, setNativePool)}
              {l4Question ? (
                <label className="flex flex-col gap-1 text-xs text-jul-muted">
                  L4 transport
                  <select
                    value={nativeTransport}
                    onChange={(e) => {
                      const value = e.target.value;
                      setNativeTransport(value === "tcp" || value === "udp" ? value : "");
                      resetFinding();
                    }}
                  >
                    <option value="">TCP and UDP</option>
                    <option value="tcp">TCP</option>
                    <option value="udp">UDP</option>
                  </select>
                </label>
              ) : (
                <>
                  <label className="flex flex-col gap-1 text-xs text-jul-muted">
                    Native pool scheme
                    <select
                      value={nativeScheme}
                      onChange={(e) => {
                        const value = e.target.value;
                        setNativeScheme(value === "http" || value === "https" ? value : "");
                        resetFinding();
                      }}
                    >
                      <option value="">Either</option>
                      <option value="http">HTTP</option>
                      <option value="https">HTTPS</option>
                    </select>
                  </label>
                  {field("Jul-Stream-Reference", "native-ref", nativeRef, setNativeRef)}
                </>
              )}
            </>
          ) : null}
          {diskQuestion && !has("diagnose:disk") ? (
            <p role="note" className="text-xs text-jul-muted sm:col-span-2">
              Configured-source comparison requires the opt-in diagnose:disk permission.
            </p>
          ) : null}
          {question === "cache" && !has("cache:inspect") ? (
            <p role="note" className="text-xs text-jul-muted sm:col-span-2">
              Without cache:inspect the finding shows the serving cache policy only, not the cache's
              sampled decisions.
            </p>
          ) : null}
          {triageQuestion ? (
            <>
              <div className="flex flex-col gap-1">
                <label htmlFor={`${id}-triage-scope`} className="text-xs text-jul-muted">
                  Triage scope
                </label>
                <select
                  id={`${id}-triage-scope`}
                  value={triageScope}
                  onChange={(e) => {
                    const scope = e.target.value;
                    if (
                      scope === "node" ||
                      scope === "route" ||
                      scope === "pool" ||
                      scope === "listener"
                    ) {
                      setTriageScope(scope);
                      resetFinding();
                    }
                  }}
                  className="rounded border border-jul-border bg-transparent px-2 py-1 text-sm"
                >
                  <option value="node">Node</option>
                  <option value="route">Stable route</option>
                  <option value="pool">Named pool</option>
                  <option value="listener">Bound HTTP listener</option>
                </select>
              </div>
              <div className="flex flex-col gap-1">
                <label htmlFor={`${id}-triage-window`} className="text-xs text-jul-muted">
                  Recent window
                </label>
                <select
                  id={`${id}-triage-window`}
                  value={triageWindow}
                  onChange={(e) => {
                    setTriageWindow(e.target.value);
                    resetFinding();
                  }}
                  className="rounded border border-jul-border bg-transparent px-2 py-1 text-sm"
                >
                  {Array.from({ length: 12 }, (_, i) => 5 * (i + 1)).map((seconds) => (
                    <option key={seconds} value={seconds}>
                      {seconds} seconds
                    </option>
                  ))}
                </select>
              </div>
              {triageScope === "route"
                ? field("Stable route ID", "triage-route", triageRoute, setTriageRoute)
                : null}
              {triageScope === "listener"
                ? field("Bound listener", "triage-listen", triageListen, setTriageListen)
                : null}
              {!has("observability:read") ? (
                <p role="note" className="text-xs text-jul-muted sm:col-span-2">
                  Sampled traffic requires observability:read. Current pool gauges may still be
                  available.
                </p>
              ) : null}
            </>
          ) : null}
          {selectsPool ? (
            <>
              {field("Upstream pool", "pool", pool, setPool)}
              <div className="flex flex-col gap-1">
                <label htmlFor={`${id}-pool-scheme`} className="text-xs text-jul-muted">
                  Pool scheme
                </label>
                <select
                  id={`${id}-pool-scheme`}
                  value={poolScheme}
                  onChange={(e) => {
                    setPoolScheme(e.target.value === "https" ? "https" : "http");
                    resetFinding();
                  }}
                  className="rounded border border-jul-border bg-transparent px-2 py-1 text-sm"
                >
                  <option value="http">HTTP</option>
                  <option value="https">HTTPS</option>
                </select>
              </div>
            </>
          ) : null}
          {needsRoute ? (
            <>
              {field("Method", "method", method, setMethod)}
              <div className="flex flex-col gap-1">
                <label htmlFor={`${id}-scheme`} className="text-xs text-jul-muted">
                  Scheme
                </label>
                <select
                  id={`${id}-scheme`}
                  value={scheme}
                  onChange={(e) => {
                    if (e.target.value === "http" || e.target.value === "https") {
                      setScheme(e.target.value);
                    }
                    resetFinding();
                  }}
                  className="rounded border border-jul-border bg-transparent px-2 py-1 text-sm"
                >
                  <option value="http">HTTP</option>
                  <option value="https">HTTPS (TLS)</option>
                </select>
              </div>
              {field("Host (with port when not 80/443)", "host", host, setHost)}
              {field("Path (no query)", "path", path, setPath)}
              {field("Listener (optional)", "listen", listen, setListen)}
            </>
          ) : null}
          {reloadQuestion ? (
            <>
              {field("Exact managed apply ID", "apply-id", applyId, setApplyId)}
              <p className="text-xs text-jul-muted sm:col-span-2">
                A preflight diagnosis reference also works here.
              </p>
            </>
          ) : changeQuestion ? (
            <>
              {field("Stable affected route ID", "change-route", changeRoute, setChangeRoute)}
              {field("Original managed apply ID (optional)", "apply-id", applyId, setApplyId)}
              {field(
                "Managed rollback apply ID (optional)",
                "recovery-apply",
                recoveryApply,
                setRecoveryApply,
              )}
              {field(
                "Expected restored source fingerprint",
                "restored-version",
                restoredVersion,
                setRestoredVersion,
              )}
              {field(
                "Prior file-owned activation",
                "prior-activation",
                priorActivation,
                setPriorActivation,
              )}
              {field(
                "Expected restored file-owned activation",
                "restored-activation",
                restoredActivation,
                setRestoredActivation,
              )}
              {field("Control route ID", "control-route", controlRoute, setControlRoute)}
              {field(
                "Current affected route request ID",
                "route-request",
                routeRequest,
                setRouteRequest,
              )}
              {field(
                "Prior affected route request ID",
                "prior-request",
                priorRequest,
                setPriorRequest,
              )}
              {field(
                "Fresh control route request ID",
                "control-request",
                controlRequest,
                setControlRequest,
              )}
              <p className="text-xs text-jul-muted sm:col-span-2">
                Recover separately through History or the file owner. File-owned verification also
                requires the original boot ID. Diagnose does not issue the verification traffic.
              </p>
            </>
          ) : authQuestion ? (
            <>
              {field("Stable authentication route ID", "auth-route", authRoute, setAuthRoute)}
              <p className="text-xs text-jul-muted sm:col-span-2">
                Reads recent authentication and guarded dependency decisions without a request ID.
                Requires status:read and observability:read.
              </p>
            </>
          ) : http3Question ? (
            <>
              {field("Configured listener address (optional)", "http3-listen", listen, setListen)}
              {field("Serving host (optional)", "http3-host", host, setHost)}
              <p className="text-xs text-jul-muted sm:col-span-2">
                Leave both empty to find a bound listener. Requires status:read and
                observability:read.
              </p>
            </>
          ) : pressureQuestion || admissionQuestion ? (
            <>
              {admissionQuestion
                ? field("Configured listener address", "admission-listen", listen, setListen)
                : null}
              <p className="text-xs text-jul-muted sm:col-span-2">
                No HTTP request ID is needed. Requires status:read and observability:read.
              </p>
            </>
          ) : tlsQuestion ? (
            <>
              {field("TLS listener", "tls-listen", listen, setListen)}
              {field("TLS server name (SNI)", "tls-sni", host, setHost)}
              {field("TLS route ID (optional)", "tls-route", tlsRouteId, setTLSRouteId)}
            </>
          ) : backendTLSQuestion ? (
            <>
              {field(
                "Backend TLS route ID",
                "backend-tls-route",
                backendRouteId,
                setBackendRouteId,
              )}
              {field("HTTPS probe pool", "backend-tls-pool", backendPool, setBackendPool)}
              <p className="text-xs text-jul-muted sm:col-span-2">
                Enter a route ID for traffic evidence or a pool name for active probe evidence.
              </p>
            </>
          ) : wafQuestion ? (
            <>
              {field("WAF event ID", "event-id", eventId, setEventId)}
              {field("WAF request ID hint", "waf-request-id", wafRequestId, setWafRequestId)}
              {field("WAF trace ID hint", "trace-id", traceId, setTraceId)}
              <p className="text-xs text-jul-muted sm:col-span-2">
                Enter one selector. Only a Jul-issued event ID can establish the transaction
                outcome.
              </p>
            </>
          ) : wafVerifyQuestion ? (
            <WAFVerificationFields form={wafVerification} setForm={setWAFVerification} />
          ) : discoveryQuestion ? (
            <p className="text-xs text-jul-muted sm:col-span-2">
              Reads the current discovery worker and pool health without calling the provider.
              Requires status:read and observability:read.
            </p>
          ) : !diskQuestion && !triageQuestion ? (
            field("Request ID (X-Request-ID)", "request-id", requestId, setRequestId)
          ) : null}
          {expectedTarget ? (
            <>
              {field(
                "Expected serving_version (optional)",
                "target-version",
                targetVersion,
                setTargetVersion,
              )}
              {field("Expected boot_id (optional)", "target-boot", targetBoot, setTargetBoot)}
            </>
          ) : null}
          {question === "route"
            ? field("Intended target (optional)", "intended", intended, setIntended)
            : null}
          {!expectedTarget ? (
            <>
              {field(
                "Sent under serving_version (optional)",
                "sent-version",
                sentVersion,
                setSentVersion,
              )}
              {field("Sent under boot_id (optional)", "sent-boot", sentBoot, setSentBoot)}
            </>
          ) : null}
          <div className="flex gap-2 sm:col-span-2">
            <button
              type="submit"
              disabled={loading || invalid}
              className="rounded bg-jul-accent px-3 py-1 text-sm text-white disabled:opacity-50"
            >
              Diagnose
            </button>
            {canCheckTLS ? (
              <button
                type="button"
                disabled={loading || invalid}
                onClick={() => void submit(true)}
                className="rounded border border-jul-border px-3 py-1 text-sm disabled:opacity-50"
              >
                Run local TLS check
              </button>
            ) : null}
            {loading ? (
              <button
                type="button"
                onClick={cancel}
                className="rounded border border-jul-border px-3 py-1 text-sm"
              >
                Cancel
              </button>
            ) : null}
          </div>
        </form>
        {pacingPoolQuestion ? (
          <p role="status" className={loading ? undefined : "sr-only"}>
            {loading ? "Diagnosing…" : finding ? "Pool diagnosis ready." : ""}
          </p>
        ) : loading ? (
          <p role="status">Diagnosing…</p>
        ) : null}
        {error ? <p role="alert">{error}</p> : null}
        {finding ? (
          <Finding
            d={finding}
            selectListener={setListen}
            onStreamSelect={(scope) => {
              setNativeListen(scope.listen);
              setNativeRoute(scope.route_id ?? "");
              setNativePool(scope.pool ?? "");
              setNativeScheme(scope.pool_scheme ?? "");
              setNativeTransport(scope.transport === "grpc" ? "" : scope.transport);
              setNativeRef("");
              resetFinding();
            }}
          />
        ) : null}
        {finding?.scope.question === "lifecycle" &&
        !finding.lifecycle &&
        has("observability:read") ? (
          <button
            type="button"
            onClick={() => {
              setQuestion("triage");
            }}
            className="rounded border border-jul-border px-3 py-1 text-sm"
          >
            Investigate with route triage
          </button>
        ) : null}
        {finding?.cache_tool_context ? <CacheToolShortcut finding={finding} /> : null}
        {finding?.code === "waf.event_observed" &&
        finding.evidence[0]?.waf_event?.evaluation_scope &&
        has("status:read") &&
        has("observability:read") &&
        has("config:write") ? (
          <WAFEvaluationHandoff
            finding={finding}
            event={finding.evidence[0].waf_event}
            onVerify={() => {
              setQuestion("waf_verify");
            }}
          />
        ) : null}
        {finding?.cache_purge_review && has("cache:purge") ? (
          <details>
            <summary>Review exact URL cache invalidation</summary>
            <p>Confirm the exact URL before preview. Invalidation does not change cache policy.</p>
            <Suspense fallback={null}>
              <CacheInvalidationPanel
                cacheEnabled
                tagHeaders={[]}
                initialExactURL={finding.cache_purge_review.selector}
                diagnosisToken={finding.cache_purge_review.token}
              />
            </Suspense>
          </details>
        ) : null}
        {finding?.disk?.relation === "route_divergent" &&
        finding.disk.config_authority === "managed" ? (
          <div className="space-y-2">
            <p className="text-xs text-jul-muted">
              Review a retained revision in Configuration History. The native preview is read-only;
              rollback remains a separate operator action.
            </p>
            <button
              type="button"
              disabled={!has("history:rollback") || !has("config:raw")}
              onClick={openRollbackReview}
              className="rounded border border-jul-border px-3 py-1 text-sm disabled:opacity-50"
              title={
                !has("history:rollback") || !has("config:raw")
                  ? "The native rollback preview requires history:rollback and config:raw."
                  : undefined
              }
            >
              Review retained rollback revisions
            </button>
          </div>
        ) : null}
        {finding &&
        allowsDiagnosisHandoff(question) &&
        allowsDiagnosisHandoff(finding.scope.question) &&
        (finding.scope.question !== "traffic" || findingContextForAskJul(finding)) ? (
          <button
            type="button"
            onClick={() => {
              saveDiagnosis(finding);
              void navigate("/help");
            }}
            className="rounded border border-jul-border px-3 py-1 text-sm"
          >
            Open Ask Jul with this finding
          </button>
        ) : null}
        {finding &&
        (recipe ||
          (question === "route" &&
            (finding.scope.question === undefined || finding.scope.question === "route") &&
            finding.code === "route.unexpected_selection")) ? (
          <RouteProposal
            finding={finding}
            proposal={proposal}
            loading={proposalLoading}
            error={proposalError}
            recipe={recipe}
            intentReady={Boolean(proposalIntent)}
            canPropose={
              has("status:read") &&
              has("observability:read") &&
              has("config:write") &&
              has("config:raw")
            }
            onReview={() => void runProposal("review")}
            onExport={() => void runProposal("export")}
            onNativeReview={() => void runProposal("native_review")}
            onCancel={cancelProposal}
            onReject={rejectProposal}
          >
            {recipe ? (
              <SelectiveProposalForm
                recipe={recipe}
                finding={finding}
                onIntent={(intent) => {
                  rejectProposal();
                  setProposalIntent(intent);
                }}
              />
            ) : null}
          </RouteProposal>
        ) : null}
      </div>
    </div>
  );
}
