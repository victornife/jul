/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import type { Diagnosis } from "../../api/diagnosis.ts";

export function HTTP3Finding({ d, select }: {
  readonly d: NonNullable<Diagnosis["http3"]>;
  readonly select: (listen: string) => void;
}) {
  const v = d.listener;
  return (
    <section aria-label="HTTP/3 listener evidence" className="space-y-1">
      <p>HTTP/3 compiled: {String(d.compiled)}; activation {d.activation_id}.</p>
      {v ? (
        <>
          <p>
            Listener {v.listen}: TLS {String(v.tls)}, HTTP/3 configured {String(v.configured)};
            QUIC {v.quic_state}; Alt-Svc {v.alt_svc}.
          </p>
          {v.failure ? <p>Local QUIC failure: {v.failure} at {v.failed_at}.</p> : null}
          {v.certificate_verdict ? <p>Installed certificate verdict: {v.certificate_verdict}.</p> : null}
          <p>Local protocol observations ({v.window_seconds}s): TCP {v.tcp_observation}; HTTP/3 {v.http3_observation}.</p>
          {v.observations.length ? <ul>
            {v.observations.map((s) => (
              <li key={`${s.protocol}-${String(s.activation_id)}`}>
                {s.time}: {s.protocol}, activation {s.activation_id} ({s.state})
                {s.connection_activation_id ? `; QUIC connection activation ${String(s.connection_activation_id)}` : null}
              </li>
            ))}
          </ul> : null}
        </>
      ) : (
        <>
          {d.listeners.length ? <ul aria-label="Bound listeners">
            {d.listeners.map((listen) => (
              <li key={listen}>
                <button type="button" onClick={() => { select(listen); }}>Select {listen}</button>
              </li>
            ))}
          </ul> : null}
          {d.more_listeners ? <p>Only the first 32 matching listeners are listed. Enter a known address to inspect it.</p> : null}
        </>
      )}
    </section>
  );
}
