/**
 * Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { fetchMemberDrain, operateMemberDrain } from "@/api/client.ts";
import { usePermission } from "@/auth/usePermission.ts";
import { ConfirmDialog } from "@/components/ConfirmDialog.tsx";

export function MemberDrainControls({
  pool,
  address,
}: {
  readonly pool: string;
  readonly address: string;
}) {
  const { has, ready, identity } = usePermission();
  const canRead = has("status:read");
  const canOperate = has("config:apply");
  const canForce =
    ready &&
    identity !== null &&
    !(identity.legacy && identity.principal === "anonymous") &&
    has("upstream:force-drain") &&
    canOperate;
  const query = useQuery({
    queryKey: ["member-drain", pool, address],
    queryFn: () => fetchMemberDrain(pool, address),
    enabled: canRead,
    refetchInterval: 1000,
    retry: false,
  });
  const [timeout, setTimeout] = useState("30s");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [confirm, setConfirm] = useState<{
    generation: string;
    timeout: string;
    previous?: string;
  } | null>(null);
  const status = query.isSuccess ? query.data : undefined;
  const canEscalate =
    status?.mode === "observe" &&
    (status.state === "incomplete" || status.state === "cancelled") &&
    !!status.operation;
  async function operate(
    mode: "observe" | "force" | "cancel",
    generation: string,
    duration?: string,
    operation?: string,
  ) {
    if (
      busy ||
      !canOperate ||
      !status ||
      status.generation !== generation ||
      (mode === "force" &&
        (!canForce ||
          (status.operation !== operation && !!status.operation) ||
          (!!operation && !canEscalate)))
    )
      return;
    setBusy(true);
    setError("");
    try {
      await operateMemberDrain(pool, {
        address,
        generation,
        mode,
        ...(mode === "cancel"
          ? { operation: operation ?? "" }
          : {
              drain_timeout: duration ?? "",
              confirm_force: mode === "force",
              ...(operation ? { operation } : {}),
            }),
      });
      await query.refetch();
    } catch (e) {
      setError(e instanceof Error ? e.message : "Drain operation failed.");
    } finally {
      setBusy(false);
      setConfirm(null);
    }
  }
  if (!canRead)
    return (
      <p role="status" className="text-xs text-jul-muted">
        Drain status requires status:read.
      </p>
    );
  if (!status)
    return (
      <p role="status" className="text-xs text-jul-muted">
        {query.isPending
          ? "Reading member drain…"
          : "Drain evidence unavailable; do not assume safe to stop."}
      </p>
    );
  return (
    <section
      aria-label={`Drain status for ${address}`}
      className="mt-2 space-y-2 text-xs text-jul-text"
    >
      <p role="status">
        {status.safe_to_stop
          ? "Zero admitted exchanges — safe to stop at this observation."
          : `Not safe to stop: ${String(status.in_flight)} admitted exchanges.`}{" "}
        State: {status.state.replaceAll("_", " ")}.
      </p>
      <p>
        Natural: {status.natural_completions}; targeted completions: {status.forced_completions}
        {status.remaining_ms === undefined
          ? ""
          : `; remaining: ${String(Math.ceil(status.remaining_ms / 1000))}s`}
      </p>
      {status.reason && <p>{status.reason.replaceAll("_", " ")}</p>}
      {(!status.operation || (canEscalate && canForce && status.force_supported)) &&
        !status.safe_to_stop &&
        canOperate && (
          <div className="flex flex-wrap items-end gap-2">
            <label className="flex flex-col gap-1">
              Wait duration
              <input
                aria-label={`Drain timeout for ${address}`}
                className="w-24 rounded border border-jul-border bg-jul-bg p-1"
                value={timeout}
                onChange={(e) => {
                  setTimeout(e.target.value);
                }}
              />
            </label>
            {!status.operation && (
              <button
                type="button"
                className="rounded border border-jul-border px-2 py-1"
                disabled={busy || !timeout.trim()}
                onClick={() => {
                  void operate("observe", status.generation, timeout);
                }}
              >
                Observe only
              </button>
            )}
            {status.force_supported && canForce && (
              <button
                type="button"
                className="rounded border border-jul-danger px-2 py-1 text-jul-danger"
                disabled={busy || !timeout.trim()}
                onClick={() => {
                  setConfirm({
                    generation: status.generation,
                    timeout,
                    ...(canEscalate && status.operation ? { previous: status.operation } : {}),
                  });
                }}
              >
                {canEscalate ? "Escalate to forced drain…" : "Force after wait…"}
              </button>
            )}
            {!status.force_supported && <p>Forced drain unsupported for this pool.</p>}
          </div>
        )}
      {status.state === "waiting" && status.operation && canOperate && (
        <button
          type="button"
          className="rounded border border-jul-border px-2 py-1"
          disabled={busy}
          onClick={() => {
            void operate("cancel", status.generation, undefined, status.operation);
          }}
        >
          Cancel drain deadline
        </button>
      )}
      {error && (
        <p role="alert" className="text-jul-danger">
          {error}
        </p>
      )}
      {confirm && (
        <ConfirmDialog
          title="Confirm disruptive member drain"
          danger
          confirmLabel="Authorize forced drain"
          busy={busy}
          confirmDisabled={
            !canForce ||
            status.generation !== confirm.generation ||
            status.operation !== confirm.previous ||
            (!!confirm.previous && !canEscalate)
          }
          onCancel={() => {
            setConfirm(null);
          }}
          onConfirm={() => {
            void operate("force", confirm.generation, confirm.timeout, confirm.previous);
          }}
        >
          <p>
            After {confirm.timeout}, Jul will attempt to close remaining exchanges owned by{" "}
            {address}. Active requests and streams may be interrupted. Maintenance stays in
            configuration; this deadline does not survive restart.
          </p>
        </ConfirmDialog>
      )}
    </section>
  );
}
