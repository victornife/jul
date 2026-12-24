/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import type { Diagnosis } from "@/api/diagnosis.ts";

export function PressureFinding({ d }: { readonly d: NonNullable<Diagnosis["pressure"]> }) {
  const p = d.process;
  const i = d.inspection;
  return (
    <section className="space-y-2" aria-label="Resource pressure evidence">
      {p ? (
        <div aria-label="Process">
          <p>{p.source} at {p.sampled_at}: resident memory {p.rss_bytes ?? "unavailable"} bytes; no RSS limit measured.</p>
          <p>
            {p.descriptor_kind}: {p.open_descriptors ?? "unavailable"} open;
            limit {p.descriptor_limit ?? "unavailable"} ({p.descriptor_limit_source});
            headroom {p.descriptor_headroom ?? "unavailable"}; {p.descriptor_state}.
          </p>
        </div>
      ) : <p>Process capacity unavailable.</p>}
      {i ? (
        <div aria-label="Inspection governor">
          <p>{i.source} at {i.sampled_at}; policy {i.mode} version {i.limits_version}.</p>
          <p>{i.used_accounted_bytes}/{i.max_accounted_bytes} accounted bytes.</p>
          <p>{i.active_evaluations}/{i.max_evaluations} active evaluations, {i.queued_evaluations} waiting.</p>
          <ul className="list-disc pl-5">
            {i.decisions_since_boot.map((e) => (
              <li key={e.reason}>{e.reason} since boot: {e.refused} refused, {e.would_refuse} would refuse.</li>
            ))}
          </ul>
        </div>
      ) : <p>Inspection evidence unavailable.</p>}
    </section>
  );
}

export function AdmissionFinding({ listen, d }: { readonly listen: string; readonly d: NonNullable<Diagnosis["admission"]> }) {
  return (
    <section className="space-y-2" aria-label="Listener admission evidence">
      <p>Listener <code>{listen}</code>; activation {d.activation_id}.</p>
      {d.transports.map(({ transport, source, state, queue }) => (
        <div key={transport} aria-label={transport}>
          <p>{transport.toUpperCase()} ({source}): {state}.</p>
          {queue ? <>
            <p>{queue.active} active, {queue.waiting} waiting; cap {queue.limit} (0 = unlimited). Sample {queue.sampled_at}.</p>
            <p>{queue.queued} queued since {queue.window_start}. These are waits, not refusals.</p>
          </> : null}
        </div>
      ))}
    </section>
  );
}
