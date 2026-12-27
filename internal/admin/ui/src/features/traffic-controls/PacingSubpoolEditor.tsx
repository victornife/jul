/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useLocation } from "react-router-dom";
import { usePermission } from "@/auth/usePermission.ts";
import {
  fetchRoutes,
  type ConfigPatch,
  type RouteProjection,
  type TrafficControls,
} from "@/api/client.ts";
import { routeTargetFromProjection } from "@/lib/routePatch.ts";
import { buildPacingSubpoolPatch, type PacingSubpoolDraft } from "@/lib/trafficPatchBuilders.ts";
import { describePatchBatchError, useRunPatchBatch } from "@/lib/useRunPatchBatch.ts";
import { NumberField, TextField } from "./TrafficFormFields.tsx";

type Direction = "download" | "upload";

function poolMap(current: TrafficControls, direction: Direction) {
  return direction === "download"
    ? (current.download_pacing?.subpools ?? {})
    : (current.upload_pacing?.subpools ?? {});
}

function routeBinding(route: RouteProjection, index: number, direction: Direction): string {
  const location = route.locations[index];
  return direction === "download"
    ? (location?.download_pacing_subpool ?? "")
    : (location?.upload_pacing_subpool ?? "");
}

function eligible(route: RouteProjection, index: number, direction: Direction): boolean {
  const location = route.locations[index];
  if (!location) return false;
  if (direction === "download") {
    return location.action === "proxy" || location.action === "static";
  }
  return location.action === "proxy" && (location.upload_pacing_methods?.length ?? 0) > 0;
}

function RouteBindingEditor({
  current,
  direction,
  routes,
  canWrite,
  onError,
}: {
  readonly current: TrafficControls;
  readonly direction: Direction;
  readonly routes: readonly RouteProjection[];
  readonly canWrite: boolean;
  readonly onError: (message: string | null) => void;
}) {
  const pools = poolMap(current, direction);
  const eligibleRoutes = routes.flatMap((route) =>
    route.locations.flatMap((location, index) =>
      eligible(route, index, direction) || routeBinding(route, index, direction) !== ""
        ? [{
            route, location, index,
            key: location.route_id ? `id:${location.route_id}` : JSON.stringify(routeTargetFromProjection(route, location)),
          }]
        : [],
    ),
  );
  const [selectedKey, setSelectedKey] = useState("");
  const [selectedVersion, setSelectedVersion] = useState<string | undefined>(undefined);
  const [selectedPool, setSelectedPool] = useState("");
  const batch = useRunPatchBatch();
  const selected = eligibleRoutes.find((item) => item.key === selectedKey);
  const previousBinding =
    selected === undefined ? "" : routeBinding(selected.route, selected.index, direction);
  const dirty = selected !== undefined && selectedPool !== previousBinding;
  const stale =
    selected !== undefined &&
    (selectedVersion === undefined ||
      selected.route.base_version !== selectedVersion ||
      current.base_version !== selectedVersion);

  const save = (): void => {
    if (!canWrite || batch.busy || selected === undefined || !dirty || stale || !selected.route.base_version) return;
    const target = routeTargetFromProjection(selected.route, selected.location);
    const identity = selected.location.route_id ? { route_id: selected.location.route_id } : {};
    let op: ConfigPatch;
    if (selectedPool === "") {
      op = {
        op:
          direction === "download"
            ? "location_clear_download_pacing_subpool"
            : "location_clear_upload_pacing_subpool",
        ...target,
        ...identity,
      };
    } else {
      op = {
        op:
          direction === "download"
            ? "location_set_download_pacing_subpool"
            : "location_set_upload_pacing_subpool",
        ...target,
        ...identity,
        subpool_name: selectedPool,
      };
    }
    onError(null);
    void batch.run([op], selected.route.base_version).catch((error: unknown) => {
      onError(error instanceof Error ? error.message : "Route binding could not be previewed.");
    });
  };

  return (
    <div className="space-y-3 rounded-md border border-jul-border p-3">
      <h3 className="text-sm font-medium text-jul-text">
        {direction === "download" ? "Download" : "Upload"} route bindings
      </h3>
      {eligibleRoutes.length === 0 ? (
        <p className="text-xs text-jul-muted">No eligible opted-in routes are projected.</p>
      ) : (
        <>
          <label className="block space-y-1">
            <span className="text-xs font-medium text-jul-text">Route</span>
            <select
              value={selectedKey}
              onChange={(event) => {
                const key = event.target.value;
                const choice = eligibleRoutes.find((item) => item.key === key);
                setSelectedKey(key);
                setSelectedVersion(
                  choice?.route.base_version === current.base_version ? current.base_version : undefined,
                );
                setSelectedPool(
                  choice === undefined ? "" : routeBinding(choice.route, choice.index, direction),
                );
                onError(null);
              }}
              className="w-full rounded-md border border-jul-border bg-jul-surface px-3 py-1.5 text-sm text-jul-text"
            >
              <option value="">Select a route</option>
              {eligibleRoutes.map(({ route, location, index, key }) => (
                <option key={key} value={key}>
                  {route.listen} — {(route.server_names ?? []).join(", ") || "(any host)"} —{" "}
                  {location.type} {location.match}
                  {location.predicates ? ` (${location.predicates})` : ""}
                  {` — ${location.route_id ?? `match ${String((location.match_ordinal ?? index) + 1)}`}`}
                </option>
              ))}
            </select>
          </label>
          {selected !== undefined && (
            <>
              <label className="block space-y-1">
                <span className="text-xs font-medium text-jul-text">Subpool</span>
                <select
                  value={selectedPool}
                  disabled={stale}
                  onChange={(event) => {
                    setSelectedPool(event.target.value);
                    onError(null);
                  }}
                  className="w-full rounded-md border border-jul-border bg-jul-surface px-3 py-1.5 text-sm text-jul-text"
                >
                  <option value="">No subpool</option>
                  {Object.keys(pools)
                    .sort()
                    .map((name) => (
                      <option key={name} value={name}>
                        {name}
                      </option>
                    ))}
                </select>
              </label>
              {!selected.route.base_version && (
                <p role="alert" className="text-xs text-jul-warning">
                  The route revision is unavailable. Reload before changing this binding.
                </p>
              )}
              {stale && selected.route.base_version && (
                <p role="alert" className="text-xs text-jul-warning">
                  The route and pool revisions must match. Reselect the route after both views refresh.
                </p>
              )}
              <button
                type="button"
                disabled={
                  !canWrite || !dirty || stale || !selected.route.base_version || batch.busy
                }
                onClick={save}
                className="rounded-md border border-jul-border px-3 py-1.5 text-xs text-jul-text disabled:opacity-40"
              >
                Save route binding
              </button>
            </>
          )}
          {batch.error && (
            <p role="alert" className="text-xs text-jul-danger">
              {describePatchBatchError(batch.error)}
            </p>
          )}
        </>
      )}
    </div>
  );
}

export function PacingSubpoolEditor({ current }: { readonly current: TrafficControls }) {
  const { hash } = useLocation();
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    if (hash === "#pacing-pools") heading.current?.focus();
  }, [hash]);
  const { has, isLoading: permissionsLoading } = usePermission();
  const fileOwned = current.config_authority === "file_owned";
  const canWrite = !fileOwned && has("config:write");
  const canReadRoutes = !permissionsLoading && has("status:read");
  const routes = useQuery({ queryKey: ["routes"], queryFn: fetchRoutes, enabled: !fileOwned && canReadRoutes });
  const [direction, setDirection] = useState<Direction>("download");
  const [poolName, setPoolName] = useState("");
  const [newPoolName, setNewPoolName] = useState("");
  const [baseline, setBaseline] = useState<PacingSubpoolDraft | null>(null);
  const [selectedBaseVersion, setSelectedBaseVersion] = useState<string | undefined>(undefined);
  const [renameName, setRenameName] = useState("");
  const [draft, setDraft] = useState<PacingSubpoolDraft>({
    rateBytesPerSecond: 0,
    burstBytes: 0,
    reservedRateBytesPerSecond: 0,
  });
  const [localError, setLocalError] = useState<string | null>(null);
  const batch = useRunPatchBatch();
  const policyKey = direction === "download" ? "download_pacing" : "upload_pacing";
  const policy = current[policyKey];
  const pools = poolMap(current, direction);
  const selectedPool = Object.hasOwn(pools, poolName) ? pools[poolName] : undefined;
  const saveName = selectedPool === undefined ? newPoolName.trim() : poolName;
  const duplicateName = selectedPool === undefined && Object.hasOwn(pools, saveName);
  const adjustDormantReservation = !policy?.lend_unused_capacity && baseline !== null &&
    draft.rateBytesPerSecond < baseline.reservedRateBytesPerSecond;
  const reservationVisible = policy?.lend_unused_capacity || adjustDormantReservation;
  const invalidDormantReservation = adjustDormantReservation &&
    draft.reservedRateBytesPerSecond > draft.rateBytesPerSecond;
  const poolPatch = buildPacingSubpoolPatch(baseline, draft);
  if (!reservationVisible) delete poolPatch.reserved_rate_bytes_per_second;
  const poolDirty = Object.keys(poolPatch).length > 0;
  const stalePool = baseline !== null && selectedBaseVersion !== current.base_version;
  const bound = (name: string): boolean =>
    canReadRoutes && (routes.data ?? []).some((route) =>
      route.locations.some((_, index) => routeBinding(route, index, direction) === name),
    );

  const selectPool = (name: string): void => {
    const selected = Object.hasOwn(pools, name) ? pools[name] : undefined;
    setPoolName(name);
    setNewPoolName("");
    setRenameName("");
    setSelectedBaseVersion(current.base_version);
    if (selected === undefined) {
      setBaseline(null);
      setDraft({ rateBytesPerSecond: 0, burstBytes: 0, reservedRateBytesPerSecond: 0 });
    } else {
      const next = {
        rateBytesPerSecond: selected.rate_bytes_per_second,
        burstBytes: selected.burst_bytes,
        reservedRateBytesPerSecond: selected.reserved_rate_bytes_per_second,
      };
      setBaseline(next);
      setDraft(next);
    }
    setLocalError(null);
  };

  const savePool = (): void => {
    if (
      !saveName ||
      duplicateName ||
      invalidDormantReservation ||
      !poolDirty ||
      !current.base_version ||
      stalePool
    )
      return;
    const op: ConfigPatch = {
      op: direction === "download" ? "download_pacing_subpool_set" : "upload_pacing_subpool_set",
      subpool_name: saveName,
      subpool: poolPatch,
    };
    setLocalError(null);
    void batch.run([op], current.base_version).catch((error: unknown) => {
      setLocalError(error instanceof Error ? error.message : "Subpool could not be previewed.");
    });
  };

  const removePool = (): void => {
    if (!poolName || !current.base_version || bound(poolName) || stalePool) return;
    const op: ConfigPatch = {
      op:
        direction === "download"
          ? "download_pacing_subpool_remove"
          : "upload_pacing_subpool_remove",
      subpool_name: poolName,
    };
    setLocalError(null);
    void batch.run([op], current.base_version).catch((error: unknown) => {
      setLocalError(error instanceof Error ? error.message : "Subpool could not be removed.");
    });
  };

  const renamePool = (): void => {
    const destination = renameName.trim();
    if (
      selectedPool === undefined ||
      !destination ||
      destination === poolName ||
      Object.hasOwn(pools, destination) ||
      poolDirty ||
      stalePool ||
      !current.base_version
    )
      return;
    const op: ConfigPatch = {
      op: direction === "download" ? "download_pacing_subpool_rename" : "upload_pacing_subpool_rename",
      subpool_name: poolName,
      new_subpool_name: destination,
    };
    setLocalError(null);
    void batch.run([op], current.base_version).catch((error: unknown) => {
      setLocalError(error instanceof Error ? error.message : "Subpool could not be renamed.");
    });
  };

  const changeDirection = (next: Direction): void => {
    setDirection(next);
    selectPool("");
  };

  return (
    <section className="space-y-4 rounded-lg border border-jul-border bg-jul-surface p-4">
      <div>
        <h2 id="pacing-pools" ref={heading} tabIndex={-1} className="font-medium text-jul-text">
          Hard-capped pacing subpools
        </h2>
        <p className="mt-1 text-xs text-jul-muted">
          Named pools and route bindings are enforced at runtime. Lending and saved reservations are
          not active until the direction's lending option is enabled in a supported build.
        </p>
      </div>
      <div className="flex flex-wrap gap-2">
        {(["download", "upload"] as const).map((value) => (
          <button
            key={value}
            type="button"
            aria-pressed={direction === value}
            onClick={() => {
              changeDirection(value);
            }}
            className="rounded-md border border-jul-border px-3 py-1.5 text-xs text-jul-text aria-pressed:bg-jul-accent/15"
          >
            {value === "download" ? "Download pools" : "Upload pools"}
          </button>
        ))}
      </div>
      {!policy ? (
        <p className="text-sm text-jul-muted">The directional pacing projection is unavailable.</p>
      ) : fileOwned ? (
        <div className="space-y-2 text-sm text-jul-text">
          <p>
            File-owned configuration: set <code>lend_unused_capacity</code> in <code>[{policyKey}]</code>,
            define pools in <code>[{policyKey}.subpools.NAME]</code>, and bind routes with{" "}
            <code>{policyKey}_subpool</code>. Validate the source with <code>jul check</code>, then reload.
          </p>
          <p>Saved lending policy: {policy.lend_unused_capacity ? "on" : "off"}</p>
          {Object.keys(pools).length === 0 ? (
            <p>No named pools configured.</p>
          ) : (
            <ul className="list-inside list-disc">
              {Object.entries(pools).sort(([a], [b]) => a.localeCompare(b)).map(([name, pool]) => (
                <li key={name}>
                  {name}: maximum {pool.rate_bytes_per_second} bytes/s, burst {pool.burst_bytes} bytes,
                  saved reservation {pool.reserved_rate_bytes_per_second} bytes/s
                </li>
              ))}
            </ul>
          )}
        </div>
      ) : (
        <div className="grid gap-4 lg:grid-cols-2">
          <div className="space-y-3">
            <label className="block space-y-1">
              <span className="text-xs font-medium text-jul-text">Pool definition</span>
              <select
                value={poolName}
                onChange={(event) => {
                  selectPool(event.target.value);
                }}
                className="w-full rounded-md border border-jul-border bg-jul-surface px-3 py-1.5 text-sm text-jul-text"
              >
                <option value="">Create a new pool</option>
                {Object.keys(pools)
                  .sort()
                  .map((name) => (
                    <option key={name} value={name}>
                      {name}
                    </option>
                  ))}
              </select>
            </label>
            {selectedPool === undefined && (
              <TextField
                label="Pool name (lowercase letters, digits, _ or -)"
                value={newPoolName}
                onChange={(value) => {
                  setNewPoolName(value);
                  setLocalError(null);
                }}
              />
            )}
            {duplicateName && (
              <p role="alert" className="text-xs text-jul-warning">
                This pool already exists. Select it to edit its settings.
              </p>
            )}
            <NumberField
              label="Rate (bytes per second)"
              value={draft.rateBytesPerSecond}
              onChange={(value) => {
                setDraft((previous) => ({ ...previous, rateBytesPerSecond: value }));
              }}
            />
            <NumberField
              label="Burst (bytes)"
              value={draft.burstBytes}
              onChange={(value) => {
                setDraft((previous) => ({ ...previous, burstBytes: value }));
              }}
            />
            {adjustDormantReservation && (
              <p role="status" className="text-xs text-jul-muted">
                To lower the cap below the saved reservation, lower the reservation too or set it to zero.
                Lending stays off.
              </p>
            )}
            {reservationVisible ? (
              <NumberField
                label="Reserved rate (bytes per second)"
                value={draft.reservedRateBytesPerSecond}
                onChange={(value) => {
                  setDraft((previous) => ({ ...previous, reservedRateBytesPerSecond: value }));
                }}
              />
            ) : (
              <p className="text-xs text-jul-muted">
                Saved reservations are dormant while lending is off.
              </p>
            )}
            <div className="flex gap-2">
              <button
                type="button"
                disabled={
                  !canWrite ||
                  !saveName ||
                  duplicateName ||
                  invalidDormantReservation ||
                  !poolDirty ||
                  stalePool ||
                  !current.base_version ||
                  batch.busy
                }
                onClick={savePool}
                className="rounded-md border border-jul-border px-3 py-1.5 text-xs text-jul-text disabled:opacity-40"
              >
                Save pool
              </button>
              {selectedPool !== undefined && (
                <>
                  <button
                    type="button"
                    disabled={
                      !canWrite ||
                      bound(poolName) ||
                      stalePool ||
                      !current.base_version ||
                      routes.isLoading ||
                      routes.isError ||
                      batch.busy
                    }
                    onClick={removePool}
                    className="rounded-md border border-jul-border px-3 py-1.5 text-xs text-jul-text disabled:opacity-40"
                  >
                    Remove pool
                  </button>
                  <TextField
                    label="Rename pool to"
                    value={renameName}
                    onChange={(value) => {
                      setRenameName(value);
                    }}
                  />
                  <button
                    type="button"
                    disabled={
                      !canWrite ||
                      !renameName.trim() ||
                      poolDirty ||
                      stalePool ||
                      !current.base_version ||
                      batch.busy
                    }
                    onClick={renamePool}
                    className="rounded-md border border-jul-border px-3 py-1.5 text-xs text-jul-text disabled:opacity-40"
                  >
                    Rename pool and rebind routes
                  </button>
                </>
              )}
            </div>
            {!current.base_version && (
              <p role="alert" className="text-xs text-jul-warning">
                The configuration revision is unavailable. Reload before editing pool definitions.
              </p>
            )}
            {stalePool && (
              <p role="alert" className="text-xs text-jul-warning">
                The configuration revision changed. Reselect the pool before editing or renaming it.
              </p>
            )}
            {selectedPool !== undefined && bound(poolName) && (
              <p className="text-xs text-jul-muted">
                This pool is bound to a route. Rebind or clear those routes before removal.
              </p>
            )}
            {localError && (
              <p role="alert" className="text-xs text-jul-danger">
                {localError}
              </p>
            )}
            {batch.error && (
              <p role="alert" className="text-xs text-jul-danger">
                {describePatchBatchError(batch.error)}
              </p>
            )}
          </div>
          {permissionsLoading ? (
            <p className="text-sm text-jul-muted">Checking route access…</p>
          ) : !canReadRoutes ? (
            <p className="text-sm text-jul-muted">Route bindings require status:read.</p>
          ) : routes.isLoading ? (
            <p className="text-sm text-jul-muted">Loading routes…</p>
          ) : routes.isError ? (
            <p role="alert" className="text-sm text-jul-warning">
              Routes could not be loaded; bindings cannot be edited.
            </p>
          ) : (
            <RouteBindingEditor
              key={direction}
              current={current}
              direction={direction}
              routes={routes.data ?? []}
              canWrite={canWrite}
              onError={setLocalError}
            />
          )}
        </div>
      )}
    </section>
  );
}
