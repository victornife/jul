/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Drawer } from "@/components/Drawer.tsx";
import { usePermission } from "@/auth/usePermission.ts";
import {
  fetchRoutes,
  fetchStats,
  type AdmissionPolicyProjection,
  type ConfigPatch,
  type RouteProjection,
  type RouteTarget,
  type TrafficControls,
} from "@/api/client.ts";
import { useRunPatchBatch } from "@/lib/useRunPatchBatch.ts";
import { NumberField, TextField } from "./TrafficFormFields.tsx";

interface AdmissionClassDraft {
  name: string;
  rate: number;
  burst: number;
  perCallerRate: number;
  perCallerBurst: number;
  maxActive: number;
  maxActivePerCaller: number;
}

interface AdmissionCertificateDraft {
  sha256: string;
  class: string;
}

interface AdmissionPolicyDraft {
  name: string;
  maxCallers: number;
  classes: AdmissionClassDraft[];
  certificates: AdmissionCertificateDraft[];
}

interface AdmissionRouteChoice {
  key: string;
  label: string;
  target: RouteTarget;
  policy: string;
}

function seedPolicy(policy?: AdmissionPolicyProjection): AdmissionPolicyDraft {
  if (policy === undefined) {
    return {
      name: "",
      maxCallers: 1024,
      classes: [
        {
          name: "public",
          rate: 100,
          burst: 100,
          perCallerRate: 0,
          perCallerBurst: 0,
          maxActive: 64,
          maxActivePerCaller: 0,
        },
      ],
      certificates: [],
    };
  }
  return {
    name: policy.name,
    maxCallers: policy.max_callers,
    classes: policy.classes.map((item) => ({
      name: item.name,
      rate: item.attempts.rate,
      burst: item.attempts.burst,
      perCallerRate: item.per_caller_attempts?.rate ?? 0,
      perCallerBurst: item.per_caller_attempts?.burst ?? 0,
      maxActive: item.max_active,
      maxActivePerCaller: item.max_active_per_caller ?? 0,
    })),
    certificates: (policy.certificates ?? []).map((item) => ({ ...item })),
  };
}

function admissionRouteChoices(routes: readonly RouteProjection[]): AdmissionRouteChoice[] {
  const choices: AdmissionRouteChoice[] = [];
  for (const route of routes) {
    for (const location of route.locations) {
      const target: RouteTarget = {
        listen: route.listen,
        server_names: route.server_names ?? [],
        match_type: location.type,
        path: location.match,
        ...(location.match_ordinal !== undefined ? { match_ordinal: location.match_ordinal } : {}),
        ...(location.selector_version !== undefined
          ? { selector_version: location.selector_version }
          : {}),
      };
      const key = JSON.stringify([
        target.listen,
        target.server_names,
        target.match_type,
        target.path,
        target.match_ordinal,
      ]);
      const hosts = target.server_names.length > 0 ? target.server_names.join(", ") : "(any host)";
      choices.push({
        key,
        label: `${route.listen} — ${hosts} — ${location.type} ${location.match}`,
        target,
        policy: location.admission_policy ?? "",
      });
    }
  }
  return choices;
}

function policyPatch(draft: AdmissionPolicyDraft): ConfigPatch {
  const classes = Object.fromEntries(
    draft.classes.map((item) => [
      item.name.trim(),
      {
        attempts: { rate: item.rate, burst: item.burst },
        ...(item.perCallerRate > 0 && item.perCallerBurst > 0
          ? { per_caller_attempts: { rate: item.perCallerRate, burst: item.perCallerBurst } }
          : {}),
        max_active: item.maxActive,
        ...(item.maxActivePerCaller > 0 ? { max_active_per_caller: item.maxActivePerCaller } : {}),
      },
    ]),
  );
  return {
    op: "admission_policy_set",
    admission_policy: {
      name: draft.name.trim(),
      max_callers: draft.maxCallers,
      classes,
      certificates: draft.certificates
        .filter((item) => item.sha256.trim() !== "" || item.class.trim() !== "")
        .map((item) => ({ sha256: item.sha256.trim(), class: item.class.trim() })),
    },
  };
}

function validDraft(draft: AdmissionPolicyDraft): boolean {
  const classNames = draft.classes.map((item) => item.name.trim());
  const unique = (values: readonly string[]) => new Set(values).size === values.length;
  const protectedClasses = new Set(classNames.filter((name) => name !== "public"));
  const mappedClasses = new Set(draft.certificates.map((item) => item.class.trim()));
  const certificateFingerprints = draft.certificates.map((item) => item.sha256.trim());
  return (
    draft.name.trim() !== "" &&
    draft.maxCallers > 0 &&
    draft.maxCallers <= 4096 &&
    unique(classNames) &&
    draft.classes.some((item) => item.name.trim() === "public") &&
    draft.classes.length <= 8 &&
    draft.classes.every(
      (item) =>
        item.name.trim() !== "" &&
        item.rate > 0 &&
        item.burst > 0 &&
        item.maxActive > 0 &&
        ((item.perCallerRate === 0 && item.perCallerBurst === 0) ||
          (item.perCallerRate > 0 &&
            item.perCallerRate <= item.rate &&
            item.perCallerBurst > 0 &&
            item.perCallerBurst <= item.burst)) &&
        item.maxActivePerCaller >= 0 &&
        item.maxActivePerCaller <= item.maxActive,
    ) &&
    [...protectedClasses].every((name) => mappedClasses.has(name)) &&
    unique(certificateFingerprints) &&
    draft.certificates.every(
      (item) =>
        /^[0-9a-f]{64}$/.test(item.sha256.trim()) && protectedClasses.has(item.class.trim()),
    )
  );
}

export function AdmissionPolicyEditor({
  current,
  onClose,
}: {
  readonly current: TrafficControls;
  readonly onClose: () => void;
}) {
  const { has } = usePermission();
  const canWrite = has("config:write");
  const batch = useRunPatchBatch();
  const policyList = current.admission_policies ?? [];
  const [selectedPolicyName, setSelectedPolicyName] = useState(policyList[0]?.name ?? "");
  const [baseline, setBaseline] = useState(() => seedPolicy(policyList[0]));
  const [draft, setDraft] = useState(() => seedPolicy(policyList[0]));
  const [routeKey, setRouteKey] = useState("");
  const [routePolicy, setRoutePolicy] = useState("");
  const routes = useQuery({ queryKey: ["routes"], queryFn: fetchRoutes });
  const stats = useQuery({ queryKey: ["stats"], queryFn: fetchStats, refetchInterval: 5_000 });
  const choices = useMemo(() => admissionRouteChoices(routes.data ?? []), [routes.data]);
  const selectedRoute = choices.find((item) => item.key === routeKey);
  const selectedPolicy = policyList.find((item) => item.name === selectedPolicyName);
  const selectedPolicyRoutes = choices.filter((item) => item.policy === selectedPolicyName);
  const dirty = JSON.stringify(draft) !== JSON.stringify(baseline);
  const valid =
    validDraft(draft) &&
    (selectedPolicy !== undefined || !policyList.some((item) => item.name === draft.name.trim()));
  const operations: ConfigPatch[] = [];
  if (dirty && valid) operations.push(policyPatch(draft));
  if (selectedRoute !== undefined && selectedRoute.policy !== routePolicy) {
    operations.push({
      op: "route_set_admission_policy",
      ...selectedRoute.target,
      route_admission: { policy: routePolicy },
    });
  }
  const counts = stats.data?.admissionDecisions?.[selectedPolicy?.name ?? draft.name] ?? {};
  const decisionSnapshot = stats.data?.admissionDecisions?.[selectedPolicy?.name ?? draft.name];
  const capacities = stats.data?.admissionCapacity?.[selectedPolicy?.name ?? draft.name] ?? {};
  const policyCapacity = stats.data?.admissionPolicyCapacity?.[selectedPolicy?.name ?? draft.name];

  function choosePolicy(name: string): void {
    setSelectedPolicyName(name);
    const next = seedPolicy(policyList.find((item) => item.name === name));
    setBaseline(next);
    setDraft(next);
    batch.clearError();
  }

  function updateClass(index: number, patch: Partial<AdmissionClassDraft>): void {
    setDraft((previous) => ({
      ...previous,
      classes: previous.classes.map((item, currentIndex) =>
        currentIndex === index ? { ...item, ...patch } : item,
      ),
      certificates:
        patch.name === undefined
          ? previous.certificates
          : previous.certificates.map((item) =>
              item.class === previous.classes[index]?.name
                ? { ...item, class: patch.name ?? item.class }
                : item,
            ),
    }));
    batch.clearError();
  }

  function selectRoute(key: string): void {
    setRouteKey(key);
    setRoutePolicy(choices.find((item) => item.key === key)?.policy ?? "");
    batch.clearError();
  }

  return (
    <Drawer
      title="Early admission"
      subtitle="Configure pre-authentication attempt limits and class-isolated active slots."
      onClose={onClose}
    >
      <div className="space-y-5 p-4">
        <p className="text-sm text-jul-muted">
          This guard runs before route middleware, authentication, and upstream dispatch. Attempt
          limits return 429; exhausted class or caller slots return 503. Public traffic can never
          consume protected-class slots. A protected certificate identifies the authorized ingress
          peer, not individual end users behind that peer.
        </p>

        <label className="block space-y-1">
          <span className="text-sm font-medium text-jul-text">Policy</span>
          <select
            value={selectedPolicyName}
            onChange={(event) => {
              choosePolicy(event.target.value);
            }}
            className="w-full rounded-md border border-jul-border bg-jul-surface px-3 py-1.5 text-sm text-jul-text"
          >
            <option value="">Create a policy</option>
            {policyList.map((policy) => (
              <option key={policy.name} value={policy.name}>
                {policy.name}
              </option>
            ))}
          </select>
        </label>

        <section className="space-y-3 rounded-md border border-jul-border p-3">
          {selectedPolicy === undefined ? (
            <TextField
              label="Policy name"
              value={draft.name}
              onChange={(name) => {
                setDraft((value) => ({ ...value, name }));
              }}
            />
          ) : (
            <p className="text-sm">
              Policy name: <span className="font-mono">{draft.name}</span>
            </p>
          )}
          <NumberField
            label="Maximum attempt callers retained"
            value={draft.maxCallers}
            onChange={(maxCallers) => {
              setDraft((value) => ({ ...value, maxCallers }));
            }}
          />
        </section>

        <section className="space-y-3">
          {policyCapacity && (
            <div className="text-xs text-jul-muted">
              <p>
                Policy active slots: {String(policyCapacity.active)} /{" "}
                {String(policyCapacity.limit)}
              </p>
              {Object.entries(policyCapacity.drainingClasses ?? {}).map(([name, active]) => (
                <p key={name}>
                  Draining removed class {name}: {String(active)} active
                </p>
              ))}
            </div>
          )}
          <div className="flex items-center justify-between">
            <h2 className="text-sm font-semibold">Class allocations</h2>
            <button
              type="button"
              disabled={draft.classes.length >= 8}
              onClick={() => {
                setDraft((value) => ({
                  ...value,
                  classes: [
                    ...value.classes,
                    {
                      name: "",
                      rate: 10,
                      burst: 10,
                      perCallerRate: 0,
                      perCallerBurst: 0,
                      maxActive: 8,
                      maxActivePerCaller: 0,
                    },
                  ],
                }));
              }}
              className="rounded border border-jul-border px-2 py-1 text-xs disabled:opacity-50"
            >
              Add class
            </button>
          </div>
          {draft.classes.map((item, index) => {
            const capacity = capacities[item.name];
            return (
              <div
                key={String(index)}
                className="space-y-3 rounded-md border border-jul-border p-3"
              >
                <div className="flex items-end gap-2">
                  <div className="min-w-0 flex-1">
                    <TextField
                      label="Class name"
                      value={item.name}
                      onChange={(name) => {
                        updateClass(index, { name });
                      }}
                    />
                  </div>
                  {item.name !== "public" && (
                    <button
                      type="button"
                      className="rounded border border-jul-border px-2 py-1.5 text-xs"
                      onClick={() => {
                        setDraft((value) => ({
                          ...value,
                          classes: value.classes.filter((_, classIndex) => classIndex !== index),
                          certificates: value.certificates.filter(
                            (certificate) => certificate.class !== item.name,
                          ),
                        }));
                      }}
                    >
                      Remove
                    </button>
                  )}
                </div>
                <div className="grid gap-3 sm:grid-cols-2">
                  <NumberField
                    label="Shared attempts / second"
                    value={item.rate}
                    onChange={(rate) => {
                      updateClass(index, { rate });
                    }}
                  />
                  <NumberField
                    label="Shared attempt burst"
                    value={item.burst}
                    onChange={(burst) => {
                      updateClass(index, { burst });
                    }}
                  />
                  <NumberField
                    label="Per-caller attempts / second (0 = off)"
                    value={item.perCallerRate}
                    onChange={(perCallerRate) => {
                      updateClass(index, { perCallerRate });
                    }}
                  />
                  <NumberField
                    label="Per-caller attempt burst (0 = off)"
                    value={item.perCallerBurst}
                    onChange={(perCallerBurst) => {
                      updateClass(index, { perCallerBurst });
                    }}
                  />
                  <NumberField
                    label="Reserved active slots"
                    value={item.maxActive}
                    onChange={(maxActive) => {
                      updateClass(index, { maxActive });
                    }}
                  />
                  <NumberField
                    label="Active slots per caller (0 = off)"
                    value={item.maxActivePerCaller}
                    onChange={(maxActivePerCaller) => {
                      updateClass(index, { maxActivePerCaller });
                    }}
                  />
                </div>
                {capacity && (
                  <p className="text-xs text-jul-muted">
                    Live active slots: {String(capacity.active)} / {String(capacity.limit)}
                    {capacity.perCallerLimit
                      ? ` · per caller ${String(capacity.perCallerLimit)}`
                      : ""}
                  </p>
                )}
                {!capacity && (
                  <p className="text-xs text-jul-muted">
                    Live slot usage unavailable for this policy/class.
                  </p>
                )}
              </div>
            );
          })}
        </section>

        <section className="space-y-3 rounded-md border border-jul-border p-3">
          <div className="flex items-center justify-between">
            <h2 className="text-sm font-semibold">Authorized ingress certificates</h2>
            <button
              type="button"
              onClick={() => {
                setDraft((value) => ({
                  ...value,
                  certificates: [...value.certificates, { sha256: "", class: "" }],
                }));
              }}
              className="rounded border border-jul-border px-2 py-1 text-xs"
            >
              Add mapping
            </button>
          </div>
          {draft.certificates.length === 0 && (
            <p className="text-xs text-jul-muted">No protected classes are mapped.</p>
          )}
          {draft.certificates.map((item, index) => (
            <div key={String(index)} className="grid gap-2 sm:grid-cols-[1fr_12rem_auto]">
              <TextField
                label="Lowercase SHA-256 leaf fingerprint"
                value={item.sha256}
                onChange={(sha256) => {
                  setDraft((value) => ({
                    ...value,
                    certificates: value.certificates.map((entry, currentIndex) =>
                      currentIndex === index ? { ...entry, sha256 } : entry,
                    ),
                  }));
                }}
              />
              <label className="block space-y-1">
                <span className="text-sm font-medium">Class</span>
                <select
                  value={item.class}
                  onChange={(event) => {
                    const className = event.target.value;
                    setDraft((value) => ({
                      ...value,
                      certificates: value.certificates.map((entry, currentIndex) =>
                        currentIndex === index ? { ...entry, class: className } : entry,
                      ),
                    }));
                  }}
                  className="w-full rounded-md border border-jul-border bg-jul-surface px-3 py-1.5 text-sm"
                >
                  <option value="">Select class</option>
                  {draft.classes
                    .filter((classItem) => classItem.name && classItem.name !== "public")
                    .map((classItem) => (
                      <option key={classItem.name} value={classItem.name}>
                        {classItem.name}
                      </option>
                    ))}
                </select>
              </label>
              <button
                type="button"
                className="self-end rounded border border-jul-border px-2 py-1.5 text-xs"
                onClick={() => {
                  setDraft((value) => ({
                    ...value,
                    certificates: value.certificates.filter(
                      (_, currentIndex) => currentIndex !== index,
                    ),
                  }));
                }}
              >
                Remove
              </button>
            </div>
          ))}
        </section>

        <section className="space-y-2 rounded-md border border-jul-border p-3">
          <h2 className="text-sm font-semibold">Live outcomes</h2>
          <p className="text-xs text-jul-muted">
            Counters are cumulative for this process and contain no caller identities.
          </p>
          {stats.isError && (
            <p role="alert" className="text-xs text-jul-danger">
              Admission metrics could not be loaded: {stats.error.message}
            </p>
          )}
          {decisionSnapshot ? (
            <div className="grid gap-2 text-sm sm:grid-cols-3">
              <p>Admitted: {String(counts.admitted)}</p>
              <p>Early attempt limit · 429: {String(counts.attempt_limited)}</p>
              <p>Capacity saturation · 503: {String(counts.overloaded)}</p>
            </div>
          ) : (
            <p className="text-sm text-jul-muted">
              Live outcome counters are unavailable until this policy is published.
            </p>
          )}
        </section>

        <section className="space-y-2 rounded-md border border-jul-border p-3">
          <h2 className="text-sm font-semibold">Route attachment</h2>
          {routes.isLoading && <p className="text-xs text-jul-muted">Loading routes…</p>}
          {routes.isError && (
            <p role="alert" className="text-xs text-jul-danger">
              Routes could not be loaded.
            </p>
          )}
          <label className="block space-y-1">
            <span className="text-sm font-medium">Route</span>
            <select
              value={routeKey}
              onChange={(event) => {
                selectRoute(event.target.value);
              }}
              className="w-full rounded-md border border-jul-border bg-jul-surface px-3 py-1.5 text-sm"
            >
              <option value="">Choose a route</option>
              {choices.map((choice) => (
                <option key={choice.key} value={choice.key}>
                  {choice.label}
                </option>
              ))}
            </select>
          </label>
          {selectedRoute && (
            <label className="block space-y-1">
              <span className="text-sm font-medium">Early admission policy</span>
              <select
                value={routePolicy}
                onChange={(event) => {
                  setRoutePolicy(event.target.value);
                }}
                className="w-full rounded-md border border-jul-border bg-jul-surface px-3 py-1.5 text-sm"
              >
                <option value="">Not attached</option>
                {policyList.map((policy) => (
                  <option key={policy.name} value={policy.name}>
                    {policy.name}
                  </option>
                ))}
                {draft.name.trim() &&
                  !policyList.some((policy) => policy.name === draft.name.trim()) && (
                    <option value={draft.name.trim()}>{draft.name.trim()} (new)</option>
                  )}
              </select>
            </label>
          )}
          {selectedPolicyRoutes.length > 0 && (
            <p className="text-xs text-jul-muted">
              Attached routes: {selectedPolicyRoutes.map((item) => item.label).join("; ")}
            </p>
          )}
        </section>

        {batch.error && (
          <p role="alert" className="text-sm text-jul-danger">
            {batch.error.message}
          </p>
        )}
        {!valid && (
          <p role="alert" className="text-xs text-jul-danger">
            Use unique class names, a public class, positive limits, and one valid certificate
            mapping for every protected class.
          </p>
        )}
        <div className="flex flex-wrap justify-end gap-2 border-t border-jul-border pt-3">
          {selectedPolicy !== undefined && selectedPolicyRoutes.length === 0 && (
            <button
              type="button"
              disabled={!canWrite || batch.busy}
              onClick={() => {
                void batch.run(
                  [
                    {
                      op: "admission_policy_remove",
                      admission_policy_name: selectedPolicy.name,
                    },
                  ],
                  current.base_version,
                );
              }}
              className="mr-auto rounded-md border border-jul-border px-3 py-1.5 text-sm disabled:opacity-50"
            >
              Remove policy
            </button>
          )}
          <button
            type="button"
            onClick={onClose}
            className="rounded-md border border-jul-border px-3 py-1.5 text-sm"
          >
            Close
          </button>
          <button
            type="button"
            disabled={!canWrite || operations.length === 0 || !valid || batch.busy}
            onClick={() => {
              void batch.run(operations, current.base_version);
            }}
            className="rounded-md bg-jul-accent px-3 py-1.5 text-sm font-medium text-white disabled:opacity-50"
          >
            {batch.busy ? "Reviewing…" : "Review and apply"}
          </button>
        </div>
      </div>
    </Drawer>
  );
}
