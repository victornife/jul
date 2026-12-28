/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { Suspense, useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import {
  fetchStats,
  fetchTrafficControls,
  type PacingSubpoolRuntime,
  type TrafficControls,
} from "@/api/client.ts";
import { usePermission } from "@/auth/usePermission.ts";
import { GlobalSettingsEditor } from "@/features/config/GlobalSettingsEditor.tsx";
import {
  CacheInspectorPanel,
  TrafficControlEditor,
  type TrafficEditorKind,
} from "@/features/traffic-controls/TrafficControlEditor.tsx";
import { TracingEditor } from "@/features/traffic-controls/TracingEditor.tsx";
import { AccessLogEditor } from "@/features/traffic-controls/AccessLogEditor.tsx";
import { QuotaPolicyEditor } from "@/features/traffic-controls/QuotaPolicyEditor.tsx";
import { AdmissionPolicyEditor } from "@/features/traffic-controls/AdmissionPolicyEditor.tsx";
import { PacingSubpoolEditor } from "@/features/traffic-controls/PacingSubpoolEditor.tsx";
import { PanelError } from "@/components/PanelError.tsx";
import { Loading } from "@/components/ui.tsx";

function SectionCard({
  title,
  active,
  onEdit,
  unavailableReason,
  children,
}: {
  readonly title: string;
  readonly active?: boolean | undefined;
  readonly onEdit: () => void;
  readonly unavailableReason?: string | undefined;
  readonly children: ReactNode;
}) {
  const unavailableId = `${title.toLowerCase().replace(/[^a-z0-9]+/g, "-")}-unavailable`;
  return (
    <div className="rounded-lg border border-jul-border bg-jul-surface">
      <div className="flex items-center gap-3 border-b border-jul-border px-4 py-3">
        <span className="font-medium text-jul-text">{title}</span>
        {active !== undefined && (
          <span
            className={`rounded-full px-2 py-0.5 text-xs font-medium ${
              active ? "bg-jul-success/15 text-jul-success" : "bg-jul-border text-jul-muted"
            }`}
          >
            {active ? "enabled" : "disabled"}
          </span>
        )}
        <button
          type="button"
          onClick={onEdit}
          disabled={unavailableReason !== undefined}
          aria-describedby={unavailableReason !== undefined ? unavailableId : undefined}
          className="ml-auto rounded-md border border-jul-border px-2.5 py-1 text-xs text-jul-text hover:bg-jul-bg disabled:cursor-not-allowed disabled:opacity-40"
        >
          Edit
        </button>
      </div>
      <div className="px-4 py-3">
        {unavailableReason !== undefined && (
          <p id={unavailableId} className="mb-2 text-xs text-jul-muted">
            {unavailableReason}
          </p>
        )}
        {children}
      </div>
    </div>
  );
}

function KV({ k, v }: { readonly k: string; readonly v: string | number | undefined }) {
  if (v === undefined || v === "") return null;
  return (
    <div className="flex gap-3 text-sm">
      <span className="w-32 shrink-0 text-jul-muted">{k}</span>
      <span className="font-mono text-jul-text">{v}</span>
    </div>
  );
}

function AgentTraffic({
  policies,
}: {
  readonly policies: NonNullable<TrafficControls["agent_traffic"]>;
}) {
  const { data, isLoading, isError } = useQuery({
    queryKey: ["stats"],
    queryFn: fetchStats,
    refetchInterval: 5_000,
  });
  const decisions = data?.agentTraffic ?? [];
  const observed = decisions.filter((value) => value.action === "evaluated");
  const actions = decisions.filter(
    (value) => value.action !== "evaluated" && value.action !== "admitted",
  );
  const sources = data?.agentTrafficSources ?? [];
  const freshness = data?.agentTrafficHealth ?? [];
  const total = observed.reduce((sum, value) => sum + value.count, 0);
  return (
    <section
      aria-labelledby="agent-traffic-heading"
      className="space-y-3 rounded-lg border border-jul-border bg-jul-surface p-4"
    >
      <h2 id="agent-traffic-heading" className="font-medium">
        Browser-agent traffic
      </h2>
      <ul className="space-y-1 text-sm">
        {policies.map((policy) => (
          <li key={policy.name}>
            <strong>{policy.name}</strong> · {policy.mode} · {policy.routes} routes ·{" "}
            {policy.signers} signers · {policy.feeds} network feeds
            {policy.attachments && policy.attachments.length > 0 && (
              <details className="mt-1">
                <summary>Attached routes</summary>
                <ul className="ml-4">
                  {policy.attachments.map((route, index) => (
                    <li
                      key={
                        route.route_id ??
                        [route.listen, route.match_type, route.path, index].join(":")
                      }
                    >
                      {route.listen} · {route.match_type} · {route.path}
                    </li>
                  ))}
                </ul>
              </details>
            )}
          </li>
        ))}
      </ul>
      {isLoading ? (
        <Loading label="Loading agent traffic activity…" />
      ) : isError ? (
        <p role="status" className="text-sm text-jul-muted">
          Agent traffic activity is unavailable.
        </p>
      ) : (
        <>
          <p className="text-sm text-jul-muted">
            {total.toLocaleString()} eligible requests reached the verifier since this process
            started. Unsigned requests have unknown signer identity.
          </p>
          {observed.length > 0 && (
            <table className="w-full text-left text-sm">
              <caption className="sr-only">Observed browser-agent classifications</caption>
              <thead>
                <tr>
                  <th scope="col">Class</th>
                  <th scope="col">Verification</th>
                  <th scope="col">Network</th>
                  <th scope="col" className="text-right">
                    Requests
                  </th>
                </tr>
              </thead>
              <tbody>
                {observed.map((value) => (
                  <tr
                    key={[value.class, value.verification, value.reason, value.network].join(":")}
                  >
                    <td>{value.class.replaceAll("_", " ")}</td>
                    <td>
                      {value.verification.replaceAll("_", " ")}
                      {value.reason && (
                        <span className="block text-xs text-jul-muted">
                          {value.reason.replaceAll("_", " ")}
                        </span>
                      )}
                    </td>
                    <td>{value.network}</td>
                    <td className="text-right tabular-nums">{value.count.toLocaleString()}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          {actions.length > 0 && (
            <ul aria-label="Policy actions" className="space-y-1 text-sm">
              {actions.map((value) => (
                <li
                  key={[
                    value.class,
                    value.verification,
                    value.reason,
                    value.action,
                    value.network,
                  ].join(":")}
                >
                  {value.class.replaceAll("_", " ")} · {value.action.replaceAll("_", " ")} ·{" "}
                  {value.count.toLocaleString()}
                </li>
              ))}
            </ul>
          )}
          {freshness.length > 0 && (
            <ul aria-label="Source freshness" className="space-y-1 text-sm">
              {freshness.map((value) => (
                <li key={[value.policy, value.kind, value.ordinal].join(":")}>
                  {value.policy} · {value.kind.replaceAll("_", " ")} {value.ordinal} ·{" "}
                  {value.state.replaceAll("_", " ")}
                  {value.lastSuccess && (
                    <>
                      {" "}
                      · Last success{" "}
                      <time dateTime={value.lastSuccess}>
                        {new Date(value.lastSuccess).toLocaleString()}
                      </time>
                    </>
                  )}
                </li>
              ))}
            </ul>
          )}
          {sources.length > 0 && (
            <ul aria-label="Source refresh history" className="space-y-1 text-sm">
              {sources.map((value) => (
                <li key={value.source + ":" + value.state}>
                  {value.source.replaceAll("_", " ")} · {value.state.replaceAll("_", " ")} ·{" "}
                  {value.count.toLocaleString()} refreshes
                </li>
              ))}
            </ul>
          )}
        </>
      )}
    </section>
  );
}

function lendingState(enabled: boolean | undefined): string {
  return enabled === undefined ? "Unavailable" : enabled ? "on" : "off";
}

function PacingPoolActivity({
  direction,
  pools,
}: {
  readonly direction: "download" | "upload";
  readonly pools?: readonly PacingSubpoolRuntime[] | undefined;
}) {
  const { has } = usePermission();
  if (!pools?.length) return null;
  return (
    <details className="pt-2">
      <summary className="cursor-pointer text-sm text-jul-text">Observed for named pools</summary>
      <p className="py-1 text-xs text-jul-muted">
        Reserved-demand readiness is a scheduler observation, not proof of capacity reclaimed, a
        specific request outcome, or delivery rate. For a specific refusal, open{" "}
        <Link to="/operations/diagnose" className="text-jul-accent underline">
          Diagnose
        </Link>{" "}
        and run the traffic check with the request ID. Look for a matching parent or child pacing
        refusal.
      </p>
      <ul className="space-y-2">
        {pools.map((pool) => (
          <li key={pool.name}>
            <span className="text-sm font-medium text-jul-text">{pool.name}</span>
            {has("observability:read") && (
              <Link
                to={{ pathname: "/operations/diagnose", search: new URLSearchParams({
                  pacing_pool: pool.name,
                  pacing_direction: direction,
                }).toString() }}
                className="ml-2 text-sm text-jul-accent underline"
              >
                Diagnose {direction} pool {pool.name}
              </Link>
            )}
            <KV k="maximum bytes/s" v={pool.rate_bytes_per_second} />
            <KV k="burst bytes" v={pool.burst_bytes} />
            <KV k="saved reserve bytes/s" v={pool.reserved_rate_bytes_per_second} />
            <KV k="child waiters" v={pool.waiters} />
            <KV k="child grants" v={pool.outstanding} />
            <KV k="charged bytes" v={pool.charged_bytes} />
            <KV
              k="Settled throughput"
              v={
                pool.settled_bytes_per_second !== undefined &&
                pool.throughput_window_seconds !== undefined
                  ? `${String(pool.settled_bytes_per_second)} bytes/s (${String(pool.throughput_window_seconds)}s window)`
                  : "Insufficient samples"
              }
            />
            <KV k="child queue refusals" v={pool.queue_rejected} />
            <KV k="reserved demand ready events" v={pool.reserved_demand_ready_events} />
            <KV
              k="last reserved demand ready (UTC)"
              v={pool.last_reserved_demand_ready_at ?? "None observed"}
            />
          </li>
        ))}
      </ul>
    </details>
  );
}

export function TrafficControlsPanel() {
  const { data, isLoading, isError, error, refetch } = useQuery({
    queryKey: ["traffic-controls"],
    queryFn: fetchTrafficControls,
    refetchInterval: 5_000,
  });
  const [editing, setEditing] = useState<TrafficEditorKind | null>(null);
  const [quotaEditing, setQuotaEditing] = useState(false);
  const [admissionEditing, setAdmissionEditing] = useState(false);
  const [globalEditing, setGlobalEditing] = useState(false);
  const [tracingEditing, setTracingEditing] = useState(false);
  const [accessLogEditing, setAccessLogEditing] = useState(false);

  if (isLoading) return <Loading label="Loading traffic controls…" />;
  if (isError || !data) {
    return <PanelError error={error} resource="traffic controls" onRetry={() => void refetch()} />;
  }

  if (data.inspection_only) {
    return (
      <div className="space-y-6">
        <h1 className="text-xl font-semibold">Cache inspection</h1>
        <p>Enter a configured hostname to inspect cache metadata.</p>
        <Suspense fallback={<Loading label="Loading cache inspector…" />}>
          <CacheInspectorPanel serverNames={[]} />
        </Suspense>
      </div>
    );
  }

  const pacingEditUnavailable =
    data.config_authority === "file_owned"
      ? "File-owned configuration: edit the pacing settings in TOML."
      : undefined;

  return (
    <div className="space-y-6">
      <div className="space-y-1">
        <h1 className="text-xl font-semibold">Global & Traffic Controls</h1>
        <p className="max-w-3xl text-sm text-jul-muted">
          Guided global, compression, rate-limit, and server-limit edits use sparse typed patches.
          Cache stays a complete raw table; a scalar-only change applies live, while
          enabling/disabling the cache or changing its disk path is saved for the next restart.
          Every action is chosen from the server lifecycle assessment and finalized through the
          correlated Config workflow.
        </p>
        <a
          href="https://github.com/victornife/jul/blob/main/docs/traffic-protection.md"
          target="_blank"
          rel="noreferrer"
          className="text-sm text-jul-accent underline"
        >
          Single-node traffic protection guide
        </a>
      </div>

      {data.agent_traffic && data.agent_traffic.length > 0 && (
        <AgentTraffic policies={data.agent_traffic} />
      )}

      <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
        <SectionCard
          title="Global settings"
          unavailableReason={
            data.global === undefined
              ? "Unavailable on this server; no global projection was provided."
              : undefined
          }
          onEdit={() => {
            setGlobalEditing(true);
          }}
        >
          <div className="space-y-1">
            <KV k="worker threads" v={data.global?.worker_threads} />
            <KV k="log level" v={data.global?.log_level} />
            <KV k="log format" v={data.global?.log_format} />
            <KV k="reload timeout" v={data.global?.reload_timeout} />
          </div>
        </SectionCard>

        <SectionCard
          title="Compression"
          active={data.compression?.enabled}
          unavailableReason={
            data.compression === undefined
              ? "Unavailable on this server; no compression projection was provided."
              : undefined
          }
          onEdit={() => {
            setEditing("compression");
          }}
        >
          <div className="space-y-1">
            <KV k="encoders" v={(data.compression?.encoders ?? []).join(", ")} />
            <KV k="level" v={data.compression?.level} />
            <KV k="minimum size" v={data.compression?.min_size} />
          </div>
        </SectionCard>

        <SectionCard
          title="Rate limiting"
          active={data.rate_limit?.enabled}
          unavailableReason={
            data.rate_limit === undefined
              ? "Unavailable on this server; no rate-limit projection was provided."
              : undefined
          }
          onEdit={() => {
            setEditing("rate_limit");
          }}
        >
          <div className="space-y-1">
            <KV k="key" v={data.rate_limit?.key} />
            <KV k="rate" v={data.rate_limit?.rate} />
            <KV k="burst" v={data.rate_limit?.burst} />
            <KV k="max connections" v={data.rate_limit?.max_conns} />
          </div>
        </SectionCard>

        <SectionCard
          title="Download pacing"
          active={data.download_pacing?.enabled}
          unavailableReason={
            data.download_pacing === undefined
              ? "Unavailable on this server; no download-pacing projection was provided."
              : pacingEditUnavailable
          }
          onEdit={() => {
            setEditing("download_pacing");
          }}
        >
          <div className="space-y-1">
            {!data.download_pacing?.available && data.download_pacing !== undefined && (
              <p className="text-sm text-jul-muted">Enablement is not available on this server.</p>
            )}
            <KV k="bytes per second" v={data.download_pacing?.rate_bytes_per_second} />
            <KV k="burst bytes" v={data.download_pacing?.burst_bytes} />
            <KV k="scope" v="GET and opted-in POST responses" />
            {data.download_pacing_runtime !== undefined ? (
              <>
                <p className="pt-2 text-xs text-jul-muted">
                  Runtime budget (sampled; editable settings above may be staged for restart)
                </p>
                <KV k="runtime" v={data.download_pacing_runtime.enabled ? "enabled" : "disabled"} />
                <KV
                  k="effective lending"
                  v={lendingState(data.download_pacing_runtime.lend_unused_capacity)}
                />
                <KV k="effective scope" v="GET and opted-in POST responses" />
                <KV k="POST routes" v={data.download_pacing_runtime.post_routes} />
                <KV k="runtime bytes/s" v={data.download_pacing_runtime.rate_bytes_per_second} />
                <KV k="runtime burst" v={data.download_pacing_runtime.burst_bytes} />
                <KV k="available bytes" v={data.download_pacing_runtime.available_bytes} />
                <KV k="waiting" v={data.download_pacing_runtime.waiters} />
                <KV k="outstanding grants" v={data.download_pacing_runtime.outstanding} />
                <KV k="reserved bytes" v={data.download_pacing_runtime.reserved_bytes} />
                <KV k="charged bytes" v={data.download_pacing_runtime.charged_bytes} />
                <KV k="waits since start" v={data.download_pacing_runtime.waits} />
                <KV k="queue refusals" v={data.download_pacing_runtime.queue_rejected} />
                <KV k="POST refusals" v={data.download_pacing_runtime.post_admission_refusals} />
                <PacingPoolActivity direction="download" pools={data.download_pacing_runtime.subpools} />
              </>
            ) : (
              data.download_pacing !== undefined && (
                <p className="pt-2 text-xs text-jul-muted">
                  Runtime pacing activity is unavailable on this server or without status access.
                </p>
              )
            )}
          </div>
        </SectionCard>

        <SectionCard
          title="Upload pacing"
          active={data.upload_pacing?.enabled}
          unavailableReason={
            data.upload_pacing === undefined
              ? "Unavailable on this server; no upload-pacing projection was provided."
              : pacingEditUnavailable
          }
          onEdit={() => {
            setEditing("upload_pacing");
          }}
        >
          <div className="space-y-1">
            <KV k="bytes per second" v={data.upload_pacing?.rate_bytes_per_second} />
            <KV k="burst bytes" v={data.upload_pacing?.burst_bytes} />
            <KV k="admission timeout" v={data.upload_pacing?.admission_timeout} />
            <KV k="read stall timeout" v={data.upload_pacing?.read_stall_timeout} />
            <KV k="max upload duration" v={data.upload_pacing?.max_upload_duration} />
            <KV k="scope" v="opted-in POST, PUT and PATCH proxy request bodies" />
            {data.upload_pacing_runtime !== undefined ? (
              <>
                <p className="pt-2 text-xs text-jul-muted">
                  Runtime budget (sampled; editable settings above may be staged for restart)
                </p>
                <KV k="runtime" v={data.upload_pacing_runtime.enabled ? "enabled" : "disabled"} />
                <KV
                  k="effective lending"
                  v={lendingState(data.upload_pacing_runtime.lend_unused_capacity)}
                />
                <KV k="opted-in routes" v={data.upload_pacing_runtime.routes} />
                <KV k="runtime bytes/s" v={data.upload_pacing_runtime.rate_bytes_per_second} />
                <KV k="runtime burst" v={data.upload_pacing_runtime.burst_bytes} />
                <KV k="available bytes" v={data.upload_pacing_runtime.available_bytes} />
                <KV k="waiting" v={data.upload_pacing_runtime.waiters} />
                <KV k="outstanding grants" v={data.upload_pacing_runtime.outstanding} />
                <KV k="reserved bytes" v={data.upload_pacing_runtime.reserved_bytes} />
                <KV k="charged bytes" v={data.upload_pacing_runtime.charged_bytes} />
                <KV k="waits since start" v={data.upload_pacing_runtime.waits} />
                <KV k="queue refusals" v={data.upload_pacing_runtime.queue_rejected} />
                <KV k="refusals since start" v={data.upload_pacing_runtime.refusals} />
                <KV k="timeouts since start" v={data.upload_pacing_runtime.failures} />
                <PacingPoolActivity direction="upload" pools={data.upload_pacing_runtime.subpools} />
              </>
            ) : (
              data.upload_pacing !== undefined && (
                <p className="pt-2 text-xs text-jul-muted">
                  Runtime pacing activity is unavailable on this server or without status access.
                </p>
              )
            )}
          </div>
        </SectionCard>

        <SectionCard
          title="Early admission"
          active={
            data.admission_policies === undefined ? undefined : data.admission_policies.length > 0
          }
          unavailableReason={
            data.admission_policies === undefined
              ? "Unavailable on this server; no early-admission projection was provided."
              : undefined
          }
          onEdit={() => {
            setAdmissionEditing(true);
          }}
        >
          <div className="space-y-1">
            {data.admission_policies === undefined ? null : data.admission_policies.length === 0 ? (
              <p className="text-sm text-jul-muted">No early-admission policies are configured.</p>
            ) : (
              data.admission_policies.map((policy) => (
                <p key={policy.name} className="text-sm text-jul-text">
                  <span className="font-mono">{policy.name}</span> · {String(policy.classes.length)}{" "}
                  isolated classes ·
                  {String(policy.classes.reduce((total, item) => total + item.max_active, 0))}{" "}
                  active slots
                </p>
              ))
            )}
            <p className="text-xs text-jul-muted">
              Runs before authentication: attempt exhaustion is 429; class/caller saturation is 503.
              Public traffic cannot consume protected capacity.
            </p>
          </div>
        </SectionCard>

        <SectionCard
          title="Application quotas"
          active={data.quota_policies === undefined ? undefined : data.quota_policies.length > 0}
          unavailableReason={
            data.quota_policies === undefined
              ? "Unavailable on this server; no application-quota projection was provided."
              : undefined
          }
          onEdit={() => {
            setQuotaEditing(true);
          }}
        >
          <div className="space-y-1">
            {(data.quota_policies ?? []).length === 0 ? (
              <p className="text-sm text-jul-muted">
                No application quota policies are configured.
              </p>
            ) : (
              (data.quota_policies ?? []).map((policy) => (
                <p key={policy.name} className="text-sm text-jul-text">
                  <span className="font-mono">{policy.name}</span> · {policy.mode} ·{" "}
                  {String(policy.rate)}/s · {String(policy.classes.length)} classes
                </p>
              ))
            )}
            <p className="text-xs text-jul-muted">
              Application ceilings and fixed class allocations; routes opt in explicitly.
            </p>
          </div>
        </SectionCard>

        <SectionCard
          title="Cache"
          active={data.cache?.enabled}
          unavailableReason={
            data.cache === undefined
              ? "Unavailable on this server; no cache projection was provided."
              : undefined
          }
          onEdit={() => {
            setEditing("cache");
          }}
        >
          <div className="space-y-1">
            <KV k="default TTL" v={data.cache?.default_ttl} />
            <KV k="memory max" v={data.cache?.memory_max_size ?? data.cache?.memory_max} />
            <KV k="disk max" v={data.cache?.disk_max_size} />
            <KV k="max entry" v={data.cache?.max_entry_size} />
            <KV k="stale if error" v={data.cache?.stale_if_error} />
          </div>
        </SectionCard>

        <SectionCard
          title="Limits & Timeouts"
          unavailableReason={
            (data.servers?.length ?? 0) === 0
              ? "Unavailable on this server; no server-limit projection was provided."
              : undefined
          }
          onEdit={() => {
            setEditing("limits");
          }}
        >
          <p className="text-xs text-jul-muted">
            Per-server body/read/write/idle values are seeded from the selected server and sent only
            when changed. Listener-bound lifecycle remains authoritative on the server.
          </p>
        </SectionCard>

        <SectionCard
          title="Access Logging"
          active={data.access_log?.enabled}
          unavailableReason={
            data.access_log === undefined
              ? "Unavailable on this server; no access-log projection was provided."
              : undefined
          }
          onEdit={() => {
            setAccessLogEditing(true);
          }}
        >
          <div className="space-y-1">
            <KV k="sinks" v={(data.access_log?.sinks ?? []).join(", ")} />
            <KV k="format" v={data.access_log?.format} />
          </div>
        </SectionCard>

        <SectionCard
          title="Distributed Tracing"
          active={data.tracing?.enabled}
          unavailableReason={
            data.tracing === undefined
              ? "Unavailable on this server; no tracing projection was provided."
              : undefined
          }
          onEdit={() => {
            setTracingEditing(true);
          }}
        >
          <div className="space-y-1">
            <KV k="exporter" v={data.tracing?.exporter} />
            <KV k="endpoint" v={data.tracing?.endpoint} />
            <KV k="service" v={data.tracing?.service_name} />
          </div>
        </SectionCard>
      </div>

      <PacingSubpoolEditor current={data} />

      {globalEditing && data.global && (
        <GlobalSettingsEditor
          current={data.global}
          configAuthority={data.config_authority}
          baseVersion={data.base_version}
          onClose={() => {
            setGlobalEditing(false);
          }}
        />
      )}
      {editing && (
        <TrafficControlEditor
          kind={editing}
          current={data}
          onClose={() => {
            setEditing(null);
          }}
        />
      )}
      {quotaEditing && (
        <QuotaPolicyEditor
          current={data}
          onClose={() => {
            setQuotaEditing(false);
          }}
        />
      )}
      {admissionEditing && (
        <AdmissionPolicyEditor
          current={data}
          onClose={() => {
            setAdmissionEditing(false);
          }}
        />
      )}
      {tracingEditing && (
        <TracingEditor
          current={data}
          onClose={() => {
            setTracingEditing(false);
          }}
        />
      )}
      {accessLogEditing && (
        <AccessLogEditor
          current={data}
          onClose={() => {
            setAccessLogEditing(false);
          }}
        />
      )}
    </div>
  );
}
