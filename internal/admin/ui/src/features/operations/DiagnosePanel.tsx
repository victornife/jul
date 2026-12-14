/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */
import { useEffect, useId, useRef, useState, type SyntheticEvent } from "react";
import {
  ApiError,
  FORBIDDEN_EVENT,
  UNAUTHORIZED_EVENT,
  diagnoseRequest,
  type DiagnoseInput,
  type Diagnosis,
  type DiagnosisEvidence,
} from "@/api/client.ts";
import { usePermission } from "@/auth/usePermission.ts";

function optionalTarget(version: string, boot: string) {
  const v = version.trim();
  const b = boot.trim();
  if (v === "" && b === "") return undefined;
  return { ...(v ? { serving_version: v } : {}), ...(b ? { boot_id: b } : {}) };
}

function EvidenceLine({ ev, intent }: { readonly ev: DiagnosisEvidence; readonly intent: string }) {
  if (ev.type === "simulated") {
    const s = ev.selected;
    if (!s) return <li>No route selected: {ev.detail}</li>;
    const dest = s.upstream ? `upstream ${s.upstream}` : (s.target ?? "-");
    return (
      <li>
        {s.match_type} <code>{s.match}</code> on {s.listen} → {s.action} <code>{dest}</code>{" "}
        (intended target: {intent})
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
            <code>{at.outcome}</code> (no response)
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
              ev.attempts_total != null && ev.attempts_total > 0
                ? `; ${String(ev.attempts_total)} upstream attempt(s)${
                    ev.attempts_truncated ? " (truncated)" : ""
                  }`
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

function Finding({ d }: { readonly d: Diagnosis }) {
  const simulated = d.evidence.filter((e) => e.type === "simulated");
  const isAttempt = (e: DiagnosisEvidence) => e.fact === "attempt" || e.fact === "responder";
  const observed = d.evidence.filter((e) => e.type !== "simulated" && !isAttempt(e));
  const attempts = d.evidence.filter(isAttempt);
  return (
    <article aria-label="Diagnosis finding" className="space-y-3 text-sm">
      <header className="space-y-1">
        <p>
          <code>{d.code}</code> · conclusion <strong>{d.conclusion}</strong>
        </p>
        <p>{d.summary}</p>
      </header>
      <section aria-label="Simulated route">
        <h3 className="font-medium">Simulated route (serving configuration)</h3>
        <ul className="list-disc pl-5">
          {simulated.map((ev, i) => (
            <EvidenceLine key={i} ev={ev} intent={d.simulation.intent} />
          ))}
        </ul>
      </section>
      <section aria-label="Observed request">
        <h3 className="font-medium">Observed request (access-log tail)</h3>
        <ul className="list-disc pl-5">
          {observed.map((ev, i) => (
            <EvidenceLine key={i} ev={ev} intent={d.simulation.intent} />
          ))}
        </ul>
      </section>
      {attempts.length > 0 ? (
        <section aria-label="Upstream attempts">
          <h3 className="font-medium">Upstream attempts (access-log tail)</h3>
          <ul className="list-disc pl-5">
            {attempts.map((ev, i) => (
              <EvidenceLine key={i} ev={ev} intent={d.simulation.intent} />
            ))}
          </ul>
        </section>
      ) : null}
      <p>
        Upstream attribution: <strong>{d.attribution}</strong>
      </p>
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
            <li key={c.api}>
              {c.cli ? <code>{c.cli}</code> : null} <code>{c.api}</code> [{c.permission}]:{" "}
              {c.purpose}
            </li>
          ))}
        </ul>
        {d.next_check.docs ? <p>Docs: {d.next_check.docs}</p> : null}
      </section>
      <p className="text-xs text-jul-muted">
        Read {d.provenance.evidence_reads} sources, {d.provenance.records_read} records,{" "}
        {d.provenance.bytes_read} bytes in {d.provenance.duration_ms} ms · provider{" "}
        {d.provenance.provider}
      </p>
    </article>
  );
}

// DiagnosePanel explains one request against the serving configuration. It
// reads evidence only: it sends no traffic and changes nothing.
export function DiagnosePanel() {
  const { has } = usePermission();
  const id = useId();
  const [method, setMethod] = useState("GET");
  const [host, setHost] = useState("");
  const [path, setPath] = useState("/");
  const [listen, setListen] = useState("");
  const [requestId, setRequestId] = useState("");
  const [intended, setIntended] = useState("");
  const [sentVersion, setSentVersion] = useState("");
  const [sentBoot, setSentBoot] = useState("");
  const [finding, setFinding] = useState<Diagnosis>();
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const request = useRef<AbortController | null>(null);

  useEffect(() => {
    const revoke = () => {
      request.current?.abort();
      setFinding(undefined);
      setLoading(false);
      setError("Access changed. Refresh your credentials and diagnose again.");
    };
    window.addEventListener(FORBIDDEN_EVENT, revoke);
    window.addEventListener(UNAUTHORIZED_EVENT, revoke);
    return () => {
      request.current?.abort();
      window.removeEventListener(FORBIDDEN_EVENT, revoke);
      window.removeEventListener(UNAUTHORIZED_EVENT, revoke);
    };
  }, []);

  if (!has("status:read")) {
    return (
      <p role="status">
        Permission denied: diagnosis needs status:read; request evidence also needs
        observability:read.
      </p>
    );
  }

  async function submit(e: SyntheticEvent) {
    e.preventDefault();
    request.current?.abort();
    const controller = new AbortController();
    request.current = controller;
    setLoading(true);
    setError("");
    setFinding(undefined);
    const sentUnder = optionalTarget(sentVersion, sentBoot);
    const input: DiagnoseInput = {
      method: method.trim().toUpperCase(),
      host: host.trim(),
      path: path.trim(),
      ...(listen.trim() ? { listen: listen.trim() } : {}),
      ...(requestId.trim() ? { request_id: requestId.trim() } : {}),
      ...(intended.trim() ? { intended_target: intended.trim() } : {}),
      ...(sentUnder ? { sent_under: sentUnder } : {}),
    };
    try {
      const d = await diagnoseRequest(input, controller.signal);
      if (!controller.signal.aborted) setFinding(d);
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

  const field = (label: string, key: string, value: string, set: (v: string) => void) => (
    <div className="flex flex-col gap-1">
      <label htmlFor={`${id}-${key}`} className="text-xs text-jul-muted">
        {label}
      </label>
      <input
        id={`${id}-${key}`}
        value={value}
        onChange={(e) => {
          set(e.target.value);
        }}
        className="rounded border border-jul-border bg-transparent px-2 py-1 text-sm"
      />
    </div>
  );

  return (
    <div className="space-y-4">
      <div className="space-y-1">
        <h2 className="text-lg font-semibold">Diagnose a request</h2>
        <p className="max-w-3xl text-sm text-jul-muted">
          Shows which route the serving configuration selects for a request and what the access-log
          tail recorded for its request ID. Diagnosis reads evidence only: it sends no traffic,
          changes nothing, and uses no provider.
        </p>
      </div>
      <form
        className="grid max-w-3xl grid-cols-2 gap-3"
        onSubmit={(e) => {
          void submit(e);
        }}
      >
        {field("Method", "method", method, setMethod)}
        {field("Host (with port when not 80/443)", "host", host, setHost)}
        {field("Path (no query)", "path", path, setPath)}
        {field("Listener (optional)", "listen", listen, setListen)}
        {field("Request ID (X-Request-ID)", "request-id", requestId, setRequestId)}
        {field("Intended target (optional)", "intended", intended, setIntended)}
        {field(
          "Sent under serving_version (optional)",
          "sent-version",
          sentVersion,
          setSentVersion,
        )}
        {field("Sent under boot_id (optional)", "sent-boot", sentBoot, setSentBoot)}
        <div className="col-span-2 flex gap-2">
          <button
            type="submit"
            disabled={loading || host.trim() === "" || path.trim() === ""}
            className="rounded bg-jul-accent px-3 py-1 text-sm text-white disabled:opacity-50"
          >
            Diagnose
          </button>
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
      {loading ? <p role="status">Diagnosing…</p> : null}
      {error ? <p role="alert">{error}</p> : null}
      {finding ? <Finding d={finding} /> : null}
    </div>
  );
}
