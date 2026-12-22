/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { useEffect, useRef, useState } from "react";
import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { useLocation } from "react-router-dom";
import {
  fetchHistory,
  fetchHistorySnapshot,
  deleteHistorySnapshots,
  diffHistorySnapshot,
  rollback,
  describeApiError,
  ConfigAdminChangeError,
  ConfigConflictError,
  type HistoryEntry,
  type CacheCutoverMode,
  type DiagnosisHistoryBinding,
} from "@/api/client.ts";
import { ConfirmDialog } from "@/components/ConfirmDialog.tsx";
import { PanelError } from "@/components/PanelError.tsx";
import { EmptyState, Loading } from "@/components/ui.tsx";
import { CacheCutoverChoice } from "@/features/config/CacheCutoverChoice.tsx";
import { DiffView } from "@/features/config/DiffView.tsx";
import { usePermission } from "@/auth/usePermission.ts";
import { useManagedApplyRecord } from "@/lib/useManagedApplyRecord.ts";
import {
  deriveFinalizationAdvisory,
  type FinalizationAdvisory,
} from "@/lib/finalizationAdvisory.ts";

type DiagnosisRollbackReview = {
  readonly binding: DiagnosisHistoryBinding;
  readonly scope?: { readonly method: string; readonly host: string; readonly path: string };
};

function readDiagnosisRollbackReview(state: unknown): DiagnosisRollbackReview | undefined {
  if (!state || typeof state !== "object" || !("diagnosisRollbackReview" in state)) return;
  const value = (state as Record<string, unknown>).diagnosisRollbackReview;
  if (!value || typeof value !== "object") return;
  const review = value as Record<string, unknown>;
  const target = review.target;
  if (!target || typeof target !== "object" || review.authority !== "managed") return;
  const targetFields = target as Record<string, unknown>;
  if (
    typeof targetFields.serving_version !== "string" ||
    targetFields.serving_version === "" ||
    typeof targetFields.boot_id !== "string" ||
    targetFields.boot_id === "" ||
    typeof targetFields.generation !== "number" ||
    !Number.isSafeInteger(targetFields.generation) ||
    targetFields.generation <= 0
  ) {
    return;
  }
  const scope = review.scope;
  let boundScope: DiagnosisRollbackReview["scope"];
  if (scope && typeof scope === "object") {
    const scopeFields = scope as Record<string, unknown>;
    if (
      typeof scopeFields.method === "string" &&
      typeof scopeFields.host === "string" &&
      typeof scopeFields.path === "string"
    ) {
      boundScope = {
        method: scopeFields.method,
        host: scopeFields.host,
        path: scopeFields.path,
      };
    }
  }
  return {
    binding: {
      serving_version: targetFields.serving_version,
      boot_id: targetFields.boot_id,
      generation: targetFields.generation,
      authority: "managed",
    },
    ...(boundScope ? { scope: boundScope } : {}),
  };
}

function formatBytes(n: number): string {
  if (n < 1024) return `${String(n)} B`;
  return `${(n / 1024).toFixed(1)} KB`;
}

function formatTime(iso: string): string {
  try {
    return new Date(iso).toLocaleString();
  } catch {
    return iso;
  }
}

// ReasonBadge renders the snapshot's provenance reason. A recovery snapshot —
// written when a failed apply's restoration also failed, so the prior config
// stays recoverable while the candidate lingers on disk — is visually prominent
// (danger) and distinct from the ordinary pre-apply snapshot (muted).
function ReasonBadge({ reason }: { readonly reason: string }) {
  if (reason === "recovery") {
    return (
      <span className="inline-flex items-center rounded border border-jul-danger/50 bg-jul-danger/10 px-1.5 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-jul-danger">
        Recovery
      </span>
    );
  }
  if (reason === "pre_apply") {
    return (
      <span className="inline-flex items-center rounded border border-jul-border px-1.5 py-0.5 text-[10px] uppercase tracking-wide text-jul-muted">
        Pre-apply
      </span>
    );
  }
  return (
    <span className="inline-flex items-center rounded border border-jul-border px-1.5 py-0.5 text-[10px] uppercase tracking-wide text-jul-muted">
      {reason}
    </span>
  );
}

// ProvenanceCell projects the redacted attribution carried on a snapshot entry
// (AC-05). Raw-only snapshots (older releases) render an em dash; a malformed
// metadata sidecar degrades this single row to an inline notice without failing
// the listing.
function ProvenanceCell({ entry }: { readonly entry: HistoryEntry }) {
  if (entry.metadata_error) {
    return (
      <span className="text-xs text-jul-danger" title={entry.metadata_error}>
        Metadata unavailable
      </span>
    );
  }
  const hasProvenance =
    entry.reason !== undefined ||
    entry.operation !== undefined ||
    entry.actor !== undefined ||
    entry.outcome !== undefined ||
    entry.apply_id !== undefined;
  if (!hasProvenance) {
    return <span className="text-xs text-jul-muted">—</span>;
  }
  return (
    <div className="flex flex-col gap-1">
      <div className="flex flex-wrap items-center gap-2">
        {entry.reason !== undefined && <ReasonBadge reason={entry.reason} />}
        {entry.operation !== undefined && (
          <span className="font-mono text-xs text-jul-text">{entry.operation}</span>
        )}
        {entry.outcome !== undefined && (
          <span className="text-xs text-jul-muted">{entry.outcome}</span>
        )}
      </div>
      <div className="flex flex-wrap items-center gap-2 text-[11px] text-jul-muted">
        {entry.actor !== undefined && <span>by {entry.actor}</span>}
        {entry.apply_id !== undefined && <span className="font-mono">{entry.apply_id}</span>}
      </div>
    </div>
  );
}

function SnapshotViewer({ id, onClose }: { readonly id: string; readonly onClose: () => void }) {
  const { data, isLoading, isError, error } = useQuery({
    queryKey: ["history-snap", id],
    queryFn: () => fetchHistorySnapshot(id),
  });

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4">
      <div className="flex w-full max-w-3xl flex-col gap-4 rounded-lg border border-jul-border bg-jul-bg p-6 shadow-xl">
        <div className="flex items-center justify-between">
          <span className="font-mono text-sm text-jul-muted">{id}</span>
          <button
            onClick={onClose}
            className="text-jul-muted hover:text-jul-text text-lg leading-none"
          >
            ✕
          </button>
        </div>
        {isLoading && <div className="text-jul-muted text-sm">Loading…</div>}
        {isError && (
          <div className="text-jul-danger text-sm">
            {describeApiError(error, "the snapshot").message}
          </div>
        )}
        {data && (
          <pre className="max-h-96 overflow-auto rounded-md border border-jul-border bg-jul-surface p-4 text-xs text-jul-text">
            {data.raw}
          </pre>
        )}
      </div>
    </div>
  );
}

function RollbackConfirm({
  id,
  busy,
  diagnosisReview,
  onConfirm,
  onCancel,
  adminChallenge,
  error,
  pending,
  pollingExpired,
}: {
  readonly id: string;
  readonly busy: boolean;
  readonly diagnosisReview?: DiagnosisRollbackReview;
  readonly onConfirm: (
    baseVersion: string | undefined,
    confirmed: boolean,
    cacheCutover: CacheCutoverMode,
    diagnosisReview?: DiagnosisHistoryBinding,
  ) => void;
  readonly onCancel: () => void;
  readonly adminChallenge: AdminChallenge | null;
  readonly error: Error | null;
  readonly pending: boolean;
  readonly pollingExpired: boolean;
}) {
  const { has } = usePermission();
  const [cacheCutover, setCacheCutover] = useState<CacheCutoverMode>("");
  const canRollback = has("history:rollback");
  const canPreview = canRollback && has("config:raw");
  // The preview reads the snapshot server-side and diffs it against the
  // persisted config through the rollback-scoped endpoint, so a least-privilege
  // rollback-only role can review the change without config:write (N-02). It
  // also carries base_version, the exact configuration the operator reviews
  // here, which is submitted with the rollback so the server rejects a stale
  // rollback with 409 rather than reverting a concurrent change (Net-new issue 1).
  const diff = useQuery({
    queryKey: [
      "history-rollback-diff",
      id,
      cacheCutover,
      diagnosisReview?.binding.serving_version,
      diagnosisReview?.binding.boot_id,
      diagnosisReview?.binding.generation,
    ],
    queryFn: () => diffHistorySnapshot(id, cacheCutover, diagnosisReview?.binding),
    enabled: canPreview,
    staleTime: 0,
    refetchInterval: false,
    refetchOnWindowFocus: false,
    retry: false,
  });
  // An admin-reachability challenge authorizes exactly the preview version that
  // produced it. When a concurrent change refreshes the preview to a new
  // base_version, a challenge raised against the old version must not carry over
  // and silently confirm the new one, so confirmation is offered only while the
  // challenge still matches the live preview (R-01).
  const challengeActive =
    adminChallenge !== null &&
    adminChallenge.baseVersion === diff.data?.base_version &&
    (adminChallenge.cacheCutover ?? "") === cacheCutover;
  const adminChanges = challengeActive ? adminChallenge.changes : [];
  const [revalidatingReview, setRevalidatingReview] = useState(false);
  const [reviewError, setReviewError] = useState("");

  async function confirmRollback() {
    if (!canPreview || !diff.data) return;
    if (!diagnosisReview) {
      onConfirm(diff.data.base_version, challengeActive, cacheCutover);
      return;
    }
    setRevalidatingReview(true);
    setReviewError("");
    try {
      const current = await diffHistorySnapshot(
        id,
        cacheCutover,
        diagnosisReview.binding,
        diff.data.base_version,
      );
      onConfirm(current.base_version, challengeActive, cacheCutover, diagnosisReview.binding);
    } catch (error) {
      setReviewError(describeApiError(error, "the diagnosis-bound preview").message);
    } finally {
      setRevalidatingReview(false);
    }
  }
  return (
    <ConfirmDialog
      title={challengeActive ? "Confirm admin access rollback?" : "Roll back to this snapshot?"}
      confirmLabel={challengeActive ? "Confirm and roll back" : "Roll back"}
      danger
      busy={busy || revalidatingReview}
      // Keep confirmation disabled while a fresh preview is in flight: React
      // Query can serve the previous successful preview during a background
      // refetch, so gating on diff.isSuccess alone could confirm against a stale
      // baseline (Net-new issue 1, cached-preview manifestation).
      confirmDisabled={
        !canPreview || pending || diff.isFetching || !diff.isSuccess || revalidatingReview
      }
      cancelDisabled={pending && !pollingExpired}
      onConfirm={() => {
        if (!canPreview) return;
        void confirmRollback();
      }}
      onCancel={onCancel}
    >
      <p>
        Re-applies snapshot <span className="font-mono text-jul-text">{id}</span> as the live
        configuration and triggers a reload. The current configuration is retained for recovery and
        recorded in configuration history during terminal finalization. If history storage is
        unavailable, the rollback can still apply and the Console will show a recovery warning.
      </p>
      {diagnosisReview ? (
        <p role="note" className="text-xs text-jul-muted">
          This preview is bound to the Diagnose route
          {diagnosisReview.scope
            ? ` ${diagnosisReview.scope.method} ${diagnosisReview.scope.host}${diagnosisReview.scope.path}`
            : ""}{" "}
          and managed serving target <code>{diagnosisReview.binding.serving_version}</code> on boot{" "}
          <code>{diagnosisReview.binding.boot_id}</code> (generation{" "}
          {String(diagnosisReview.binding.generation)}). The preview is refused if the target,
          authority, reviewed base, or selected revision changes.
        </p>
      ) : null}
      <div className="mt-3">
        <CacheCutoverChoice
          value={cacheCutover}
          onChange={setCacheCutover}
          disabled={busy || pending}
        />
        {!canRollback && (
          <p className="text-xs text-jul-warning">Requires the history:rollback permission.</p>
        )}
        {!has("config:raw") && (
          <p role="note">
            Rollback previews also require config:raw. Ask an administrator to review this revision.
          </p>
        )}
        {adminChanges.length > 0 && (
          <ul className="mb-3 list-disc space-y-1 pl-5 text-xs text-jul-warning">
            {adminChanges.map((change) => (
              <li key={change}>{change}</li>
            ))}
          </ul>
        )}
        {diff.isFetching && (
          <p className="text-xs text-jul-muted">Computing changes vs persisted configuration…</p>
        )}
        {diff.data && <DiffView diff={diff.data} />}
        {diff.isError && (
          <p className="text-xs text-jul-danger">
            Unable to compute the rollback preview. Confirmation stays disabled until the preview
            loads.
          </p>
        )}
        {reviewError ? (
          <p role="alert" className="text-xs text-jul-danger">
            {reviewError}
          </p>
        ) : null}
        {error && <p className="mt-2 text-xs text-jul-danger">{error.message}</p>}
        {pending && !pollingExpired && (
          <p className="mt-2 text-xs text-jul-warning">
            The rollback was saved, but its live result is still pending. This dialog will stay open
            until the matching operation finishes.
          </p>
        )}
        {pollingExpired && (
          <p className="mt-2 text-xs text-jul-warning">
            The final rollback result is still unavailable. Check Runtime Overview before making
            another configuration change.
          </p>
        )}
      </div>
    </ConfirmDialog>
  );
}

function EntryRow({
  entry,
  onView,
  onRollback,
  onDelete,
  onSelect,
  selected,
  canDelete,
  deleting,
  rolling,
}: {
  readonly entry: HistoryEntry;
  readonly onView: (id: string) => void;
  readonly onRollback: (id: string) => void;
  readonly onDelete: (id: string) => void;
  readonly onSelect: (id: string, selected: boolean) => void;
  readonly selected: boolean;
  readonly canDelete: boolean;
  readonly deleting: boolean;
  readonly rolling: boolean;
}) {
  const isRecovery = entry.reason === "recovery";
  const { has, ready } = usePermission();
  const canRollback = has("history:rollback");
  return (
    <tr
      className={`border-b border-jul-border last:border-b-0 hover:bg-jul-surface/60${
        isRecovery ? " bg-jul-danger/5" : ""
      }`}
    >
      <td className="px-4 py-3">
        <input
          type="checkbox"
          aria-label={`Select snapshot ${entry.id}`}
          checked={selected}
          disabled={!canDelete || deleting}
          onChange={(e) => {
            onSelect(entry.id, e.target.checked);
          }}
        />
      </td>
      <td className="px-4 py-3 font-mono text-xs text-jul-muted">{entry.id}</td>
      <td className="px-4 py-3 text-sm text-jul-text">{formatTime(entry.time)}</td>
      <td className="px-4 py-3">
        <ProvenanceCell entry={entry} />
      </td>
      <td className="px-4 py-3 text-sm text-jul-muted">{formatBytes(entry.size)}</td>
      <td className="px-4 py-3">
        <div className="flex gap-2">
          <button
            onClick={() => {
              onView(entry.id);
            }}
            className="rounded-md border border-jul-border px-2 py-0.5 text-xs text-jul-muted hover:text-jul-text"
          >
            View
          </button>
          <button
            onClick={() => {
              onDelete(entry.id);
            }}
            disabled={!canDelete || deleting}
            title={ready && !canDelete ? "Requires the admin:manage permission." : undefined}
            className="rounded-md border border-jul-danger/40 px-2 py-0.5 text-xs text-jul-danger hover:bg-jul-danger/10 disabled:opacity-50"
          >
            Delete
          </button>
          <button
            onClick={() => {
              onRollback(entry.id);
            }}
            disabled={rolling || !canRollback}
            title={
              ready && !canRollback
                ? "Requires the history:rollback permission; your role does not grant it."
                : undefined
            }
            className="rounded-md border border-jul-danger/40 px-2 py-0.5 text-xs text-jul-danger hover:bg-jul-danger/10 disabled:opacity-50"
          >
            {rolling ? "Rolling back…" : "Rollback"}
          </button>
        </div>
      </td>
    </tr>
  );
}

// TrackedRollback tracks a submitted rollback so its exact-ID ledger record can
// be fetched. pendingRuntime is true only for a saved_not_live result whose
// runtime outcome is still in flight (keeps the dialog open); immediate results
// are tracked solely to retrieve finalization provenance. attempt guards against
// a late record from a superseded rollback attempt updating the current UI.
interface TrackedRollback {
  readonly applyID: string;
  readonly attempt: number;
  readonly pendingRuntime: boolean;
}

// AdminChallenge is a pending admin-reachability confirmation bound to the exact
// preview version that raised it. baseVersion is undefined only in the legacy
// no-optimistic-concurrency path (no version to bind to); otherwise a mismatch
// against the live preview version invalidates the challenge so a stale
// confirmation can never authorize a configuration the operator did not review.
interface AdminChallenge {
  readonly baseVersion: string | undefined;
  readonly changes: readonly string[];
  cacheCutover?: CacheCutoverMode;
}

export function HistoryPanel() {
  const qc = useQueryClient();
  const location = useLocation();
  const { has } = usePermission();
  const diagnosisReview = readDiagnosisRollbackReview(location.state);
  const [viewing, setViewing] = useState<string | null>(null);
  const [selected, setSelected] = useState<string[]>([]);
  const [deleteIds, setDeleteIds] = useState<string[] | null>(null);
  const [deleteFailures, setDeleteFailures] = useState<{ id: string; message: string }[]>([]);
  const [confirmId, setConfirmId] = useState<string | null>(null);
  const [rollingId, setRollingId] = useState<string | null>(null);
  const [adminChallenge, setAdminChallenge] = useState<AdminChallenge | null>(null);
  const [trackedRollback, setTrackedRollback] = useState<TrackedRollback | null>(null);
  // A saved_not_live rollback still has a pending RUNTIME outcome that keeps the
  // dialog open; an immediate result is tracked only to fetch finalization
  // provenance, so it never gates the pending/expired dialog UI.
  const pendingApplyID = trackedRollback?.pendingRuntime === true ? trackedRollback.applyID : null;
  const [terminalError, setTerminalError] = useState<Error | null>(null);
  // AC-10: a committed-but-degraded rollback surfaces here as a persistent,
  // dismissable warning banner (distinct from an error) with no retry action.
  const [degradedNotice, setDegradedNotice] = useState<string | null>(null);
  // AC-14: advisory finalization/history-sidecar provenance, orthogonal to the
  // reload outcome. Rendered as a non-blocking banner. Never affects readiness.
  const [finalizationNotice, setFinalizationNotice] = useState<FinalizationAdvisory | null>(null);
  const rollbackAttemptRef = useRef(0);

  const { data, isLoading, isError, error, refetch } = useQuery({
    queryKey: ["history"],
    queryFn: fetchHistory,
  });

  const deleteMutation = useMutation({
    mutationFn: async (ids: string[]) => {
      try {
        const results = await deleteHistorySnapshots(ids);
        const byId = new Map(results.map((result) => [result.id, result]));
        return ids.flatMap((id) => {
          const result = byId.get(id);
          if (!result) return [{ id, message: "No deletion result was returned." }];
          return result.error ? [{ id, message: result.error }] : [];
        });
      } catch (error) {
        const message = describeApiError(error, "the snapshots").message;
        return ids.map((id) => ({ id, message }));
      }
    },
    onSuccess: (failed, ids) => {
      const failedIds = failed.map((failure) => failure.id);
      setSelected((previous) =>
        previous.filter((id) => !ids.includes(id) || failedIds.includes(id)),
      );
      setDeleteIds(failed.length ? failedIds : null);
      setDeleteFailures(failed);
      void qc.invalidateQueries({ queryKey: ["history"] });
      for (const id of ids) {
        qc.removeQueries({ queryKey: ["history-snap", id] });
        qc.removeQueries({ queryKey: ["history-rollback-diff", id] });
      }
    },
  });

  const rollbackMutation = useMutation({
    mutationFn: ({
      id,
      confirmed,
      baseVersion,
      cacheCutover,
      diagnosisReview,
    }: {
      id: string;
      confirmed: boolean;
      baseVersion: string | undefined;
      attempt: number;
      cacheCutover: CacheCutoverMode;
      diagnosisReview?: DiagnosisHistoryBinding;
    }) =>
      rollback(id, confirmed, baseVersion, cacheCutover, diagnosisReview),
    onMutate: ({ id }) => {
      setRollingId(id);
      setTerminalError(null);
    },
    onSuccess: (result, variables) => {
      if (rollbackAttemptRef.current !== variables.attempt) return;
      setRollingId(null);

      // Track every managed rollback (immediate or deferred) that carries an
      // apply id so its exact-ID ledger record can be fetched for finalization
      // provenance. Only a saved_not_live result still has a pending RUNTIME
      // outcome that keeps the dialog open (pendingRuntime); immediate results
      // are already terminal at runtime and tracked for provenance only.
      if (result.apply_id !== undefined) {
        setTrackedRollback({
          applyID: result.apply_id,
          attempt: variables.attempt,
          pendingRuntime: result.reload?.outcome === "saved_not_live",
        });
      } else {
        setTrackedRollback(null);
      }

      if (result.reload?.outcome === "saved_not_live" && result.apply_id) {
        // The dialog stays open because pendingRuntime is true; the terminal
        // record effect drives the rest of the lifecycle.
        setTerminalError(null);
        return;
      }
      const cutover = result.reload?.cache_cutover ?? result.cache_cutover_result;
      if (
        result.reload?.outcome === "applied_degraded" ||
        (cutover && cutover.invalidation_effective !== "effective")
      ) {
        // AC-10: applied_degraded is a COMMITTED rollback, not a failure. The
        // snapshot is now live; some subsystems reloaded degraded. Close the
        // dialog (and its repeatable rollback action), refresh dependent views,
        // and leave a separate, persistent warning banner — never a retry.
        // trackedRollback is intentionally NOT cleared: its exact-ID lookup is
        // still needed for finalization provenance.
        setConfirmId(null);
        setAdminChallenge(null);
        setTerminalError(null);
        setDegradedNotice(
          cutover?.recovery_guidance ??
            result.reload?.error ??
            "Rollback applied with a degraded reload. The snapshot is now the live configuration, but one or more subsystems reloaded degraded — review Runtime Overview.",
        );
        void qc.invalidateQueries();
        return;
      }
      // Immediate applied_live or no_change: close the dialog and refresh, but
      // keep trackedRollback until the exact ledger record is retrieved.
      setConfirmId(null);
      setAdminChallenge(null);
      void qc.invalidateQueries();
    },
    onError: (error, variables) => {
      if (rollbackAttemptRef.current !== variables.attempt) return;
      setRollingId(null);
      if (error instanceof ConfigAdminChangeError) {
        // Bind the challenge to the exact preview version it was raised for so a
        // later preview refresh cannot silently reuse this confirmation (R-01).
        setAdminChallenge({
          baseVersion: variables.baseVersion,
          cacheCutover: variables.cacheCutover,
          changes: [...error.changes],
        });
        return;
      }
      if (error instanceof ConfigConflictError) {
        // The persisted config changed since the preview was computed. Drop the
        // prior admin confirmation — it approved a now-superseded version — and
        // refetch the preview so the operator reviews and re-confirms the fresh
        // baseline before retrying (R-01, Net-new issue 1).
        setAdminChallenge(null);
        setTerminalError(
          new Error(
            "The configuration changed after this rollback was reviewed. " +
              "Review the refreshed preview and confirm again.",
          ),
        );
        void qc.invalidateQueries({ queryKey: ["history-rollback-diff", variables.id] });
      }
    },
  });

  // AC-09: poll the terminal ledger by the EXACT apply ID rather than reading
  // the runtime overview's global last_managed_apply. The overview reflects the
  // most recent managed apply process-wide, so a newer, unrelated apply could
  // masquerade as this rollback's result; the exact-ID endpoint cannot. The
  // shared useManagedApplyRecord hook owns the read-after-write 404 grace,
  // deadline-bounded cadence, and expiry so this panel and ConfigPanel observe
  // one lifecycle. A missing record is never mistaken for success.
  const rollbackManaged = useManagedApplyRecord(trackedRollback?.applyID ?? undefined);
  // The rollback did not reach a terminal RUNTIME result. Gated on a pending
  // apply id so the idle hook never trips the UI. A poll that expires OR that
  // repeatedly errors (e.g. an authorization failure fetching the exact record)
  // is treated the same way: re-enable Cancel and show the advisory, so the
  // dialog can never trap the operator with Cancel disabled forever (N-01).
  const pollingExpired =
    pendingApplyID !== null &&
    (rollbackManaged.status === "expired" || rollbackManaged.status === "error");

  useEffect(() => {
    if (trackedRollback === null) return;
    // Ignore a ledger record belonging to a superseded rollback attempt.
    if (rollbackAttemptRef.current !== trackedRollback.attempt) return;

    const record = rollbackManaged.record;
    if (record === null || record.id !== trackedRollback.applyID || record.state !== "terminal") {
      return;
    }

    // AC-14: always retrieve and render finalization provenance from the exact
    // terminal record, including for an immediate 200 rollback. It is advisory
    // and independent of the reload outcome (a committed rollback can be ok=true
    // while its history sidecar degraded). Never readiness-affecting.
    setFinalizationNotice(deriveFinalizationAdvisory(record));

    // Supplemental lookup for an already-handled immediate result: the runtime
    // UI was driven in onSuccess, so do not replay the rollback state machine.
    if (!trackedRollback.pendingRuntime) {
      setTrackedRollback(null);
      return;
    }

    // The remainder handles a rollback that originally returned 202 saved_not_live.
    setAdminChallenge(null);
    const result = record.result;
    const cutover = result.reload?.cache_cutover ?? result.cache_cutover_result;
    if (
      result.ok &&
      (!cutover || cutover.invalidation_effective === "effective") &&
      (result.reload?.outcome === "applied_live" || result.reload?.outcome === "no_change")
    ) {
      setConfirmId(null);
      setTerminalError(null);
      setTrackedRollback(null);
      void qc.invalidateQueries();
      return;
    }
    if (result.ok) {
      // AC-10: committed-but-degraded. Dismiss the dialog and its retry action,
      // refresh dependent views, and leave a persistent, separate warning
      // banner rather than presenting a committed rollback as a failure.
      setConfirmId(null);
      setTerminalError(null);
      setDegradedNotice(
        cutover?.recovery_guidance ??
          result.reload?.error ??
          "Rollback applied with a degraded reload. The snapshot is now the live configuration, but one or more subsystems reloaded degraded — review Runtime Overview.",
      );
      setTrackedRollback(null);
      void qc.invalidateQueries();
      return;
    }
    setTerminalError(
      new Error(
        result.restore_error
          ? `Rollback failed and restoration failed: ${result.restore_error}`
          : result.restored
            ? "Rollback was rejected; the previous configuration was restored."
            : "Rollback was rejected and restoration could not be confirmed. Check Runtime Overview.",
      ),
    );
    setTrackedRollback(null);
    void qc.invalidateQueries();
  }, [trackedRollback, rollbackManaged.record, qc]);

  // AC-14: for an immediate rollback whose supplemental provenance lookup expires
  // before the terminal record is retrieved, the runtime outcome is already
  // known — keep it and surface a distinct advisory rather than a rollback
  // failure. A persistently erroring lookup (e.g. a 403) is treated like an
  // expiry so the tracker is cleared instead of polling forever (N-01).
  useEffect(() => {
    if (
      trackedRollback !== null &&
      !trackedRollback.pendingRuntime &&
      rollbackAttemptRef.current === trackedRollback.attempt &&
      (rollbackManaged.status === "expired" || rollbackManaged.status === "error")
    ) {
      setFinalizationNotice({
        title: "Rollback applied, but finalization status is unavailable",
        messages: [
          "The exact terminal ledger record was not available before its deadline. Check Runtime Overview and configuration history before relying on rollback history.",
        ],
      });
      setTrackedRollback(null);
    }
  }, [trackedRollback, rollbackManaged.status]);

  if (isLoading) return <Loading label="Loading history…" />;
  if (isError || !data)
    return <PanelError error={error} resource="the history" onRetry={() => void refetch()} />;

  const canDelete = has("admin:manage");
  const selectedVisible = data
    .filter((entry) => selected.includes(entry.id))
    .map((entry) => entry.id);

  return (
    <div className="space-y-6">
      <div className="space-y-1">
        <h1 className="text-xl font-semibold">Config History</h1>
        <p className="max-w-3xl text-sm text-jul-muted">
          Saved configuration snapshots with diffs, attribution, and one-click rollback. Review what
          changed, who changed it, and restore a previous working state safely.
        </p>
      </div>
      {diagnosisReview ? (
        <div role="note" className="rounded border border-jul-border p-3 text-xs text-jul-muted">
          Rollback previews opened from Diagnose are bound to its managed serving target and route.
          Select a retained revision to compare; the preview will not perform a rollback.
        </div>
      ) : null}

      {degradedNotice && (
        <div className="flex items-start justify-between gap-4 rounded-lg border border-jul-warning/40 bg-jul-warning/5 p-4">
          <div className="space-y-1">
            <p className="text-sm font-semibold text-jul-warning">
              Rollback applied — degraded reload
            </p>
            <p className="text-xs text-jul-muted">{degradedNotice}</p>
            {finalizationNotice?.messages.map((m, i) => (
              <p key={`fin-degraded-${String(i)}`} className="text-xs text-jul-muted">
                {m}
              </p>
            ))}
          </div>
          <button
            onClick={() => {
              setDegradedNotice(null);
              setFinalizationNotice(null);
            }}
            className="text-jul-muted hover:text-jul-text text-lg leading-none"
            aria-label="Dismiss"
          >
            ✕
          </button>
        </div>
      )}

      {!degradedNotice && finalizationNotice && (
        <div className="flex items-start justify-between gap-4 rounded-lg border border-jul-warning/40 bg-jul-warning/5 p-4">
          <div className="space-y-1">
            <p className="text-sm font-semibold text-jul-warning">{finalizationNotice.title}</p>
            {finalizationNotice.messages.map((m, i) => (
              <p key={`fin-${String(i)}`} className="text-xs text-jul-muted">
                {m}
              </p>
            ))}
            {finalizationNotice.historySnapshotID && (
              <p className="text-xs text-jul-muted">
                History snapshot:{" "}
                <span className="font-mono text-jul-text">
                  {finalizationNotice.historySnapshotID}
                </span>
              </p>
            )}
          </div>
          <button
            onClick={() => {
              setFinalizationNotice(null);
            }}
            className="text-jul-muted hover:text-jul-text text-lg leading-none"
            aria-label="Dismiss"
          >
            ✕
          </button>
        </div>
      )}

      {viewing && (
        <SnapshotViewer
          id={viewing}
          onClose={() => {
            setViewing(null);
          }}
        />
      )}

      {data.length > 0 && (
        <button
          type="button"
          disabled={!canDelete || selectedVisible.length === 0 || deleteMutation.isPending}
          title={!canDelete ? "Requires the admin:manage permission." : undefined}
          onClick={() => {
            setDeleteFailures([]);
            setDeleteIds(selectedVisible);
          }}
          className="rounded-md border border-jul-danger/40 px-3 py-1 text-sm text-jul-danger hover:bg-jul-danger/10 disabled:opacity-50"
        >
          Delete selected ({selectedVisible.length})
        </button>
      )}

      {data.length === 0 ? (
        <EmptyState
          title="No snapshots yet"
          description="Apply a config change to create the first snapshot. Snapshots let you review and roll back to any previous configuration."
        />
      ) : (
        <div className="rounded-lg border border-jul-border bg-jul-surface overflow-hidden">
          <table className="w-full text-left text-sm">
            <thead>
              <tr className="border-b border-jul-border text-xs text-jul-muted">
                <th className="px-4 py-2">
                  <input
                    type="checkbox"
                    aria-label="Select all snapshots"
                    checked={selectedVisible.length === data.length}
                    disabled={!canDelete || deleteMutation.isPending}
                    onChange={(e) => {
                      setSelected(e.target.checked ? data.map((entry) => entry.id) : []);
                    }}
                  />
                </th>
                <th className="px-4 py-2">ID</th>
                <th className="px-4 py-2">Time</th>
                <th className="px-4 py-2">Origin</th>
                <th className="px-4 py-2">Size</th>
                <th className="px-4 py-2">Actions</th>
              </tr>
            </thead>
            <tbody>
              {data.map((entry) => (
                <EntryRow
                  key={entry.id}
                  entry={entry}
                  onView={(id) => {
                    setViewing(id);
                  }}
                  onRollback={(id) => {
                    rollbackAttemptRef.current += 1;
                    setConfirmId(id);
                    setAdminChallenge(null);
                    setTrackedRollback(null);
                    setTerminalError(null);
                    setDegradedNotice(null);
                    setFinalizationNotice(null);
                    rollbackMutation.reset();
                  }}
                  onDelete={(id) => {
                    setDeleteFailures([]);
                    setDeleteIds([id]);
                  }}
                  onSelect={(id, checked) => {
                    setSelected((previous) =>
                      checked ? [...previous, id] : previous.filter((value) => value !== id),
                    );
                  }}
                  selected={selected.includes(entry.id)}
                  canDelete={canDelete}
                  deleting={deleteMutation.isPending}
                  rolling={rollingId === entry.id}
                />
              ))}
            </tbody>
          </table>
        </div>
      )}

      {deleteIds && (
        <ConfirmDialog
          title={deleteIds.length === 1 ? "Delete this snapshot?" : "Delete selected snapshots?"}
          confirmLabel={deleteIds.length === 1 ? "Delete snapshot" : "Delete snapshots"}
          danger
          busy={deleteMutation.isPending}
          confirmDisabled={!canDelete}
          onConfirm={() => {
            if (canDelete) deleteMutation.mutate(deleteIds);
          }}
          onCancel={() => {
            setDeleteIds(null);
            setDeleteFailures([]);
          }}
        >
          <p>
            Permanently delete{" "}
            {deleteIds.length === 1 ? "this snapshot" : `${String(deleteIds.length)} snapshots`}.
            Deleted snapshots cannot be viewed or used for rollback. The current configuration and
            audit records are not affected.
          </p>
          {deleteIds.some((id) => data.find((entry) => entry.id === id)?.reason === "recovery") && (
            <p className="mt-2 text-jul-danger">This selection includes a recovery snapshot.</p>
          )}
          {!canDelete && (
            <p className="mt-2 text-jul-warning">Requires the admin:manage permission.</p>
          )}
          {deleteFailures.length > 0 && (
            <div role="alert" className="mt-2 text-jul-danger">
              <p>Some deletions could not be confirmed. Refresh history before retrying.</p>
              <ul>
                {deleteFailures.map((failure) => (
                  <li key={failure.id}>
                    {failure.id}: {failure.message}
                  </li>
                ))}
              </ul>
            </div>
          )}
        </ConfirmDialog>
      )}

      {confirmId && (
        <RollbackConfirm
          id={confirmId}
          busy={rollbackMutation.isPending}
          {...(diagnosisReview ? { diagnosisReview } : {})}
          onConfirm={(baseVersion, confirmed, cacheCutover, diagnosisReviewBinding) => {
            if (!has("history:rollback")) return;
            rollbackMutation.mutate({
              id: confirmId,
              confirmed,
              baseVersion,
              cacheCutover,
              ...(diagnosisReviewBinding ? { diagnosisReview: diagnosisReviewBinding } : {}),
              attempt: rollbackAttemptRef.current,
            });
          }}
          onCancel={() => {
            rollbackAttemptRef.current += 1;
            setConfirmId(null);
            setAdminChallenge(null);
            setTrackedRollback(null);
            setTerminalError(null);
            rollbackMutation.reset();
          }}
          adminChallenge={adminChallenge}
          error={
            terminalError ??
            (rollbackMutation.error instanceof ConfigAdminChangeError
              ? null
              : rollbackMutation.error instanceof Error
                ? rollbackMutation.error
                : null)
          }
          pending={pendingApplyID !== null}
          pollingExpired={pollingExpired}
        />
      )}
    </div>
  );
}
