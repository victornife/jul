/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */
import type { LongLivedDiagnosis, NativeStreamPopulation, NativeStreamScope } from "@/api/diagnosis.ts";

function streamPopulationText(row: NativeStreamPopulation) {
  const unit = row.transport === "grpc" ? "messages" : row.transport === "tcp" ? "bytes" : "datagrams";
  return [
    `${row.transport} ${row.freshness} ${row.phase} activation=${String(row.activation ?? "unknown")}`,
    row.stage, row.outcome, row.reason, row.selection, row.grpc_status,
    `dispatch=${String(row.dispatched)}; ${unit} up=${String(row.up)} down=${String(row.down)}`,
    row.transport === "udp" ? `reuse=${String(row.reused)}` : undefined,
    row.dial_attempts ? `dial attempts=${String(row.dial_attempts)} failures=${String(row.dial_failures ?? 0)}` : undefined,
    row.last_dial_failure && `last dial failure=${row.last_dial_failure}`,
    row.decision_provenance && `pool decision provenance=${row.decision_provenance}`,
  ].filter(Boolean).join("; ");
}

export function LongLivedFinding({
  d, onSelect,
}: {
  readonly d: LongLivedDiagnosis;
  readonly onSelect?: (scope: NativeStreamScope) => void;
}) {
  return (
    <section aria-label="Native stream evidence" className="space-y-2">
      <h3 className="font-medium">Native evidence: {d.owner} ({d.state})</h3>
      {d.activation ? <p>Activation {d.activation}</p> : null}
      <p>
        Retention: terminal {d.window_seconds}s, up to {d.active_capacity} active and {d.recent_capacity} recent;
        {" "}omitted active={d.active_omitted}, ring wrapped={String(d.recent_ring_wrapped)},
        {" "}scope limit reached={String(d.scope_limit_reached)}
      </p>
      {d.installed.length ? (
        <>
          <h4 className="font-medium">Installed scopes</h4>
          <ul className="list-disc pl-5">
            {d.installed.map((scope, i) => (
              <li key={i}>
                {scope.transport} {scope.listen} {scope.route_id ? `route=${scope.route_id} ` : ""}
                {scope.pool ? `pool=${scope.pool} ` : ""}{scope.pool_scheme ? `scheme=${scope.pool_scheme} ` : ""}
                {scope.match ? `match=${scope.match} ` : ""}
                {scope.withdrawn ? "withdrawn " : ""}
                {scope.occupancy ?
                  `listener active=${String(scope.occupancy.active)} pending=${String(scope.occupancy.pending)} cap=${String(scope.occupancy.cap ?? 0)} ` : ""}
                {scope.pool_state ?
                  `pool members=${String(scope.pool_state.members)} active=${String(scope.pool_state.active)} pending=${String(scope.pool_state.pending)} cap=${String(scope.pool_state.cap ?? 0)} ` : ""}
                {onSelect ? (
                  <button type="button" onClick={() => { onSelect(scope); }} className="text-jul-accent underline">
                    Select {scope.pool ?? scope.route_id ?? scope.listen}
                  </button>
                ) : null}
              </li>
            ))}
          </ul>
        </>
      ) : null}
      {d.population.length ? (
        <ul aria-label="Retained native population" className="list-disc pl-5">
          {d.population.map((row, i) => (
            <li key={i}>
              {streamPopulationText(row)} (count {row.count}) listener={row.scope.listen}
              {row.scope.route_id ? ` route=${row.scope.route_id}` : ""}
              {row.scope.pool ? ` pool=${row.scope.pool}` : ""}
              {row.scope.pool_scheme ? ` scheme=${row.scope.pool_scheme}` : ""}
            </li>
          ))}
        </ul>
      ) : null}
      {d.exact ? (
        <div aria-label="Exact native gRPC call">
          <p>
            Exact {d.exact.reference}: route={d.exact.scope.route_id}, pool={d.exact.scope.pool},
            {" "}listener={d.exact.scope.listen}, backend={d.exact.backend ?? "unknown"}
          </p>
          <p>
            {streamPopulationText(d.exact)}; upstream headers={String(d.exact.upstream_headers)};
            {" "}input EOF={String(d.exact.input_eof)}; timeout advertised={String(d.exact.timeout_advertised)};
            {" "}started={d.exact.started_at}; ended={d.exact.ended_at ?? "not observed"}
          </p>
        </div>
      ) : null}
    </section>
  );
}
