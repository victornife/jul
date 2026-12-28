/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { lazy, Suspense, useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link, useLocation, useNavigate } from "react-router-dom";
import {
  fetchOverview,
  type FeatureStatus,
  type TrafficSources,
  type StatsSnapshot,
  type Overview,
} from "@/api/client.ts";
import { Sparkline } from "@/components/Sparkline";
import { formatBytes, formatBytesPerSec, formatCores } from "@/lib/formatBytes.ts";
import type { MetricsHistory } from "@/lib/useMetricsHistory";
import { PanelError } from "@/components/PanelError.tsx";
import { Button, Loading } from "@/components/ui.tsx";
import { INSPECTION_STALE_MS, useInspectionHistory, useMetricsHistory } from "@/lib/useMetricsHistory";
import { METRIC_META_LIST, type MetricKey } from "@/lib/metricMeta";
import { resolveFeatureRoute } from "@/lib/featureRoutes";
import { StorageSection } from "./StorageSection.tsx";
import { DiagnosticsGuidanceSection } from "./DiagnosticsGuidanceSection.tsx";
import { STORAGE_CATEGORY_META, storageLabel, storageSummary } from "@/lib/storage.ts";
import { buildGuidance } from "@/lib/diagnostics.ts";
import { openResourceDisclosure } from "./resourceDisclosure.ts";

const ChartDetailPanel = lazy(() =>
  import("@/components/ChartDetailPanel").then((module) => ({
    default: module.ChartDetailPanel,
  })),
);

// Compact a large number into human-readable SI form (e.g., 1,234,567 → 1.2 M).
function compactNumber(n: number): string {
  if (n >= 1_000_000_000) return `${(n / 1_000_000_000).toFixed(1)} B`;
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)} M`;
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)} k`;
  return n.toLocaleString();
}

// Group status rows by their `group` field.
function groupBy<T>(items: T[], key: (item: T) => string): Map<string, T[]> {
  const m = new Map<string, T[]>();
  for (const item of items) {
    const k = key(item);
    const existing = m.get(k) ?? [];
    existing.push(item);
    m.set(k, existing);
  }
  return m;
}

function StatusBadge({
  active,
  buildDependent,
}: {
  readonly active: boolean;
  readonly buildDependent: boolean;
}) {
  const configured = buildDependent && active;
  const tone =
    active && !buildDependent
      ? "bg-jul-success/15 text-jul-success"
      : configured
        ? "border border-jul-accent/40 bg-jul-accent/15 text-jul-accent"
        : "bg-jul-border text-jul-muted";
  return (
    <span
      className={`inline-flex items-center gap-1.5 rounded-full px-2 py-0.5 text-xs font-medium ${tone}`}
      title={
        configured
          ? "Configured in Jul; build availability is reported separately."
          : buildDependent
            ? "Not configured in Jul."
            : active
              ? "Active in the running configuration."
              : "Inactive in the running configuration."
      }
    >
      {/* A filled dot distinguishes configured/active states from an empty inactive ring. */}
      <span
        className={`h-1.5 w-1.5 rounded-full ${
          configured
            ? "bg-jul-accent"
            : active && !buildDependent
              ? "bg-jul-success"
              : "border border-jul-muted"
        }`}
        aria-hidden="true"
      />
      {buildDependent ? (active ? "configured" : "not configured") : active ? "active" : "inactive"}
    </span>
  );
}

// HealthChip is one signal in the at-a-glance summary band (P3-14): a coarse
// healthy/warn/down tone plus a one-line value, so an operator sees "is anything
// on fire?" before scrolling into the dense metric grids below.
type Tone = "ok" | "warn" | "down" | "idle";

const TONE_CLASS: Record<Tone, string> = {
  ok: "border-jul-success/40 bg-jul-success/10 text-jul-success",
  warn: "border-jul-warning/40 bg-jul-warning/10 text-jul-warning",
  down: "border-jul-danger/40 bg-jul-danger/10 text-jul-danger",
  idle: "border-jul-border bg-jul-surface text-jul-muted",
};

function HealthChip({
  label,
  value,
  tone,
  tooltip,
  onClick,
}: {
  readonly label: string;
  readonly value: string;
  readonly tone: Tone;
  readonly tooltip?: string;
  readonly onClick?: (() => void) | undefined;
}) {
  const interactive = onClick !== undefined;
  return (
    <div
      className={`rounded-lg border px-4 py-3 ${TONE_CLASS[tone]} ${interactive ? "cursor-pointer focus:outline-none focus-visible:ring-2 focus-visible:ring-jul-accent" : ""}`}
      title={tooltip}
      onClick={onClick}
      role={interactive ? "button" : undefined}
      tabIndex={interactive ? 0 : undefined}
      aria-label={interactive ? `${label}: ${value}${tooltip ? `. ${tooltip}` : ""}` : undefined}
      onKeyDown={
        interactive
          ? (e) => {
              if (e.key === "Enter" || e.key === " ") {
                e.preventDefault();
                onClick();
              }
            }
          : undefined
      }
    >
      <div className="text-[10px] font-semibold uppercase tracking-wider opacity-80">{label}</div>
      <div className="mt-1 text-sm font-semibold">{value}</div>
    </div>
  );
}

function GenerationRetirementCard({ stats }: { readonly stats: StatsSnapshot | undefined }) {
  const totals = stats?.available ? stats.generationRetirements : undefined;
  return (
    <section
      aria-labelledby="generation-retirement-title"
      className="rounded-lg border border-jul-border bg-jul-surface p-4"
    >
      <h2 id="generation-retirement-title" className="text-sm font-semibold text-jul-text">
        Connection lifecycle across reloads
      </h2>
      <p className="mt-1 text-xs text-jul-muted">
        Generation retirement totals since process start. Reset on process restart.
      </p>
      <dl className="my-3 grid grid-cols-2 gap-4">
        <div className="min-w-0">
          <dt className="text-xs text-jul-muted">Graceful</dt>
          <dd className="mt-1 break-words text-xl font-semibold tabular-nums text-jul-text">
            {totals?.graceful.toLocaleString() ?? "Unavailable"}
          </dd>
        </div>
        <div className="min-w-0">
          <dt className="text-xs text-jul-muted">Forced</dt>
          <dd className="mt-1 break-words text-xl font-semibold tabular-nums text-jul-text">
            {totals?.forced.toLocaleString() ?? "Unavailable"}
          </dd>
        </div>
      </dl>
      <p className="text-xs text-jul-muted">
        Forced means resource cleanup after grace; it does not prove requests were dropped.
      </p>
      <p className="mt-1 text-xs text-jul-muted">
        Aggregate totals cannot identify which reload caused a retirement.
      </p>
      <a
        className="mt-2 inline-block text-xs text-jul-accent underline"
        href="https://github.com/victornife/jul/blob/main/docs/reload-semantics.md#long-lived-connection-matrix"
        target="_blank"
        rel="noopener noreferrer"
      >
        Lifecycle documentation
      </a>
    </section>
  );
}

function InspectionCard({
  inspection,
  error,
  history,
  stale,
  retrying,
}: {
  readonly inspection: Overview["inspection"];
  readonly error: string | undefined;
  readonly history: ReturnType<typeof useInspectionHistory>;
  readonly stale: boolean;
  readonly retrying: boolean;
}) {
  const firstSample = history?.timestamps.at(0);
  const lastSample = history?.timestamps.at(-1);
  return (
    <section
      aria-labelledby="inspection-title"
      className="rounded-lg border border-jul-border bg-jul-surface p-4"
    >
      <h2 id="inspection-title" className="text-sm font-semibold text-jul-text">
        Inspection resources
      </h2>
      <Link to="/traffic" className="mt-2 inline-block text-xs text-jul-accent underline">
        Configure inspection in Global settings
      </Link>
      {stale && (
        <p className="mt-2 text-sm text-jul-warning">
          Inspection data may be stale: the last successful overview request started over 6 seconds ago.
        </p>
      )}
      {retrying && (
        <p className="mt-2 text-sm text-jul-warning">
          The last overview poll failed and is being retried; inspection data may be stale.
        </p>
      )}
      {error ? (
        <p className="mt-2 text-sm text-jul-danger">Inspection status unavailable: {error}</p>
      ) : !inspection ? (
        <p className="mt-2 text-sm text-jul-muted">Inspection status unavailable.</p>
      ) : (
        <>
          <p className="mt-2 text-sm">
            Mode: {inspection.effective.mode}. Integration: {inspection.request_path_integration}.
            {inspection.draining ? " Draining." : ""}
          </p>
          {inspection.effective.mode === "observe" && (
            <p className="mt-1 text-sm">
              Observe mode reports configured-limit pressure without refusing it. Unresolved guest
              teardowns can still block new instances; audit records can be dropped when output is full.
            </p>
          )}
          <dl className="mt-3 grid grid-cols-2 gap-3 text-sm">
            <div>
              <dt>Base</dt>
              <dd>{formatBytes(inspection.usage.base_bytes)}</dd>
            </div>
            <div>
              <dt>Buffers</dt>
              <dd>{formatBytes(inspection.usage.buffer_bytes)}</dd>
            </div>
            <div>
              <dt>WAF state estimate</dt>
              <dd>{formatBytes(inspection.usage.waf_state_bytes)}</dd>
            </div>
            <div>
              <dt>Audit</dt>
              <dd>
                {inspection.usage.audit_bytes === undefined
                  ? "Unavailable"
                  : formatBytes(inspection.usage.audit_bytes)}
              </dd>
            </div>
            <div>
              <dt>Accounted-byte limit</dt>
              <dd>{formatBytes(inspection.effective.max_buffered_bytes)}</dd>
            </div>
            <div>
              <dt>Active leases</dt>
              <dd>{inspection.active_leases.toLocaleString()}</dd>
            </div>
            <div>
              <dt>Evaluations active / limit</dt>
              <dd>
                {inspection.active_evaluations.toLocaleString()} /{" "}
                {inspection.effective.max_concurrent_evaluations.toLocaleString()}
              </dd>
            </div>
            <div>
              <dt>Evaluations waiting</dt>
              <dd>{inspection.waiting_evaluations.toLocaleString()}</dd>
            </div>
          </dl>
          {history && history.bytes.length > 1 && firstSample !== undefined && lastSample !== undefined ? (
            <div className="mt-3">
              <p className="text-sm">Accounted bytes: browser-local samples</p>
              <Sparkline data={history.bytes} width={180} height={40}
                ariaLabel="Accounted inspection bytes across browser-local samples" />
              <p className="text-xs text-jul-muted">
                {history.bytes.length} samples; request-start window:{" "}
                {Math.round((lastSample - firstSample) / 1000)} s.
                Actual sample times are unknown.
                First sample: {history.bytes[0]?.toLocaleString()} B; latest sample:{" "}
                {history.bytes.at(-1)?.toLocaleString()} B.
                Minimum: {Math.min(...history.bytes).toLocaleString()} B; maximum:{" "}
                {Math.max(...history.bytes).toLocaleString()} B.
                Samples are equally spaced in the chart, not time-scaled. This is not a process
                high-water mark.
              </p>
            </div>
          ) : (
            <p className="mt-3 text-xs text-jul-muted">Inspection trend unavailable or awaiting samples.</p>
          )}
          <p className="mt-3 text-sm">
            Single-request minimum:{" "}
            {inspection.minimum_request_bytes === undefined
              ? "unavailable"
              : inspection.minimum_request_bytes === 0
                ? "no inspected routes"
                : `${formatBytes(inspection.minimum_request_bytes)} (${inspection.minimum_request_bytes.toLocaleString()} B)`}
            {inspection.minimum_request_bytes !== undefined &&
              inspection.minimum_request_bytes > 0 &&
              `. Limiting route: ${inspection.minimum_request_route || "unavailable or restricted"}`}
            .
          </p>
          <p className="mt-1 text-xs text-jul-muted">
            This compiled minimum is not a concurrency or process-memory recommendation.
          </p>
          <p className="mt-3 text-xs text-jul-muted">
            Configured byte limit:{" "}
            {inspection.configured
              ? formatBytes(inspection.configured.max_buffered_bytes)
              : "unavailable"}
            . Configured evaluation slots:{" "}
            {inspection.configured
              ? inspection.configured.max_concurrent_evaluations === 0
                ? "automatic"
                : inspection.configured.max_concurrent_evaluations.toLocaleString()
              : "unavailable"}
            .
          </p>
          <h3 className="mt-3 text-sm font-semibold">Audit output</h3>
          {inspection.audit_output ? (
            <>
              <p className="mt-1 text-sm">
                {inspection.audit_output.in_flight_calls.toLocaleString()} within deadline;{" "}
                {inspection.audit_output.abandoned_calls.toLocaleString()} past deadline and still
                running. Call limit: {inspection.audit_output.max_calls.toLocaleString()}; byte
                threshold: {formatBytes(inspection.audit_output.max_bytes)}.
              </p>
              <p className="mt-1 text-sm">
                Retained abandoned bytes: {formatBytes(inspection.audit_output.abandoned_bytes)}.
                Governor-dropped audit records since process start:{" "}
                {inspection.audit_output.drops.toLocaleString()}.
              </p>
              <p className="mt-1 text-xs text-jul-muted">
                Abandoned bytes remain charged as audit bytes until their writers return; they are
                not an additional charge. The output threshold counts detached record bytes held by
                both in-flight and abandoned writers; it is not the same measure as the audit
                charge. One oversized record may exceed the threshold when the output set is empty.
                The drop count excludes formatter and writer failures.
              </p>
            </>
          ) : (
            <p className="mt-1 text-sm text-jul-muted">Audit output status unavailable.</p>
          )}
          <p className="mt-3 text-xs text-jul-muted">
            Accounted charges are not process memory. Guest capacity is a Jul-managed logical
            reservation; actual engine memory and aggregate temporary-file quotas are unavailable.
          </p>
          <h3 className="mt-3 text-sm font-semibold">Managed guest capacity</h3>
          <dl className="mt-2 grid grid-cols-2 gap-3 text-sm">
            <div>
              <dt>Reserved / limit</dt>
              <dd>
                {inspection.plugin_guest_reserved_bytes === undefined
                  ? "Unavailable"
                  : formatBytes(inspection.plugin_guest_reserved_bytes)}
                {" / "}
                {inspection.plugin_guest_capacity_limit_bytes === undefined
                  ? "Unavailable"
                  : formatBytes(inspection.plugin_guest_capacity_limit_bytes)}
              </dd>
            </div>
            <div>
              <dt>Live / configured maximum instances</dt>
              <dd>
                {inspection.plugin_guest_live_instances?.toLocaleString() ?? "Unavailable"}
                {" / "}
                {inspection.plugin_guest_max_instances?.toLocaleString() ?? "Unavailable"}
              </dd>
            </div>
            <div>
              <dt>Actual guest memory</dt>
              <dd>{inspection.plugin_guest_actual_bytes_state ?? "Unavailable"}</dd>
            </div>
            <div>
              <dt>Unresolved guest teardowns</dt>
              <dd>{inspection.plugin_guest_failed_teardowns?.toLocaleString() ?? "Unavailable"}</dd>
            </div>
            <div>
              <dt>Guest admission safety gate</dt>
              <dd>
                {inspection.plugin_guest_admission_blocked_reason === undefined
                  ? "Unavailable"
                  : inspection.plugin_guest_admission_blocked_reason === ""
                    ? "Clear"
                    : `Blocked: ${inspection.plugin_guest_admission_blocked_reason === "unresolved_teardowns"
                      ? "unresolved teardowns"
                      : inspection.plugin_guest_admission_blocked_reason}`}
              </dd>
            </div>
          </dl>
          {inspection.plugin_guest_admission_blocked_reason === "unresolved_teardowns" && (
            <p className="mt-2 text-sm text-jul-warning">
              New guest reservations are blocked in all modes; a restart may be needed.
            </p>
          )}
          <p className="mt-2 text-xs text-jul-muted">
            The logical reservation excludes engine-internal references that Wazero may retain
            asynchronously; it is not heap or RSS. Jul does not enforce an aggregate Coraza
            temporary-file quota.
          </p>
        </>
      )}
    </section>
  );
}

function MetricCard({
  label,
  value,
  unit,
  subtext,
}: {
  readonly label: string;
  readonly value: number | string;
  readonly unit?: string;
  readonly subtext?: string;
}) {
  const display = typeof value === "number" ? compactNumber(value) : value;
  const raw = typeof value === "number" ? value.toLocaleString() : value;
  return (
    <div
      className="rounded-lg border border-jul-border bg-jul-surface p-4"
      title={`${label}: ${raw}`}
    >
      <div className="text-xs font-semibold uppercase tracking-wider text-jul-muted">{label}</div>
      <div className="mt-2 flex items-baseline gap-2">
        <div className="text-2xl font-bold text-jul-text">{display}</div>
        {unit && <div className="text-sm text-jul-muted">{unit}</div>}
      </div>
      {subtext && <div className="mt-1 text-xs text-jul-muted">{subtext}</div>}
    </div>
  );
}

// ── Runtime resources and capacity (#431) ──────────────────────────────────
//
// ResourceCard renders one resource reading with an explicit "unavailable"
// state distinct from zero (#431 §9): when value is undefined the card shows
// "unavailable", never a bare 0 or a fabricated percentage. warn applies local
// UX-only styling — a threshold band, not an SLO or paging condition.
function ResourceCard({
  label,
  value,
  subtext,
  warn,
  trend,
  trendColor,
}: {
  readonly label: string;
  readonly value: string | undefined;
  readonly subtext?: string;
  readonly warn?: boolean;
  readonly trend?: number[];
  readonly trendColor?: string;
}) {
  const unavailable = value === undefined;
  return (
    <div
      className={`rounded-lg border p-4 ${
        warn ? "border-jul-warning/50 bg-jul-warning/5" : "border-jul-border bg-jul-surface"
      }`}
      title={unavailable ? `${label}: unavailable on this platform` : `${label}: ${value}`}
    >
      <div className="text-xs font-semibold uppercase tracking-wider text-jul-muted">{label}</div>
      <div className="mt-2 flex items-baseline gap-2">
        <div
          className={`text-2xl font-bold ${unavailable ? "text-jul-muted italic" : "text-jul-text"}`}
        >
          {unavailable ? "unavailable" : value}
        </div>
        {warn && (
          <span
            className="rounded-full bg-jul-warning/20 px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-jul-warning"
            aria-label="approaching configured guidance threshold"
          >
            Watch
          </span>
        )}
      </div>
      {subtext && <div className="mt-1 text-xs text-jul-muted">{subtext}</div>}
      {trend && trend.some((v) => Number.isFinite(v)) && (
        <div className="mt-2 h-8">
          <Sparkline
            data={trend.map((v) => (Number.isFinite(v) ? v : 0))}
            height={32}
            width={100}
            color={trendColor ?? "rgb(148, 163, 184)"}
            className="w-full"
            ariaLabel={`${label} trend`}
          />
        </div>
      )}
    </div>
  );
}

// WarningList renders a bounded list of pool names sharing one condition
// (e.g. "no eligible backend"). It is local operator guidance, not an alert
// or an SLO — see #431 §29.
function WarningList({ title, pools }: { readonly title: string; readonly pools: string[] }) {
  if (pools.length === 0) return null;
  return (
    <div className="rounded-lg border border-jul-warning/50 bg-jul-warning/5 p-4" role="status">
      <div className="text-xs font-semibold uppercase tracking-wider text-jul-warning">{title}</div>
      <ul className="mt-2 space-y-1">
        {pools.map((pool) => (
          <li key={pool} className="font-mono text-sm text-jul-text">
            {pool}
          </li>
        ))}
      </ul>
    </div>
  );
}

// RuntimeResourcesSection surfaces Jul's own process/Go resources — data
// already collected by the standard Prometheus process/Go collectors,
// projected server-side (#431). CPU is deliberately "N cores used", never a
// percentage with an ambiguous denominator (#431 §10); RSS and Go heap are
// labelled distinctly because Go heap is not total process memory (#431 §12).
function RuntimeResourcesSection({
  stats,
  history,
}: {
  readonly stats: StatsSnapshot;
  readonly history: MetricsHistory;
}) {
  const fdWarn =
    stats.openFDs !== undefined && stats.maxFDs !== undefined && stats.maxFDs > 0
      ? stats.openFDs / stats.maxFDs >= 0.8
      : false;
  return (
    <div className="space-y-4">
      <h2 className="text-sm font-semibold text-jul-muted">Runtime Resources</h2>
      <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <ResourceCard
          label="CPU"
          value={stats.cpuCores !== undefined ? formatCores(stats.cpuCores) : undefined}
          subtext="cores used, not a percentage"
          trend={history.cpuCores}
          trendColor="rgb(168, 85, 247)"
        />
        <ResourceCard
          label="Memory (RSS)"
          value={stats.rssBytes !== undefined ? formatBytes(stats.rssBytes) : undefined}
          subtext="whole process, resident"
          trend={history.rssBytes}
          trendColor="rgb(236, 72, 153)"
        />
        <ResourceCard
          label="Go Heap"
          value={
            stats.goHeapAllocBytes !== undefined ? formatBytes(stats.goHeapAllocBytes) : undefined
          }
          subtext="Go runtime heap only, not total memory"
        />
        <ResourceCard
          label="Goroutines"
          value={stats.goroutines !== undefined ? stats.goroutines.toLocaleString() : undefined}
          trend={history.goroutines}
          trendColor="rgb(20, 184, 166)"
        />
        <ResourceCard
          label="Open File Descriptors"
          value={stats.openFDs !== undefined ? stats.openFDs.toLocaleString() : undefined}
          subtext={
            stats.maxFDs !== undefined
              ? `limit ${stats.maxFDs.toLocaleString()}`
              : "limit unavailable on this platform"
          }
          warn={fdWarn}
        />
        <ResourceCard label="Uptime" value={`${String(Math.floor(stats.uptimeSeconds))}s`} />
      </div>
    </div>
  );
}

// CapacitySection surfaces bounded server-owned capacity/pressure — never an
// aggregate divided by a mismatched per-listener/per-pool limit (#431 §15-16),
// and never a percentage where the denominator is unbounded or unknown.
function CapacitySection({
  stats,
  history,
}: {
  readonly stats: StatsSnapshot;
  readonly history: MetricsHistory;
}) {
  const cacheWarn = (stats.cacheTiers ?? []).some(
    (t) => t.occupancyRatio !== undefined && t.occupancyRatio >= 0.9,
  );
  return (
    <div className="space-y-4">
      <h2 className="text-sm font-semibold text-jul-muted">Capacity</h2>
      <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <ResourceCard
          label="Listener Connections"
          value={Math.round(stats.connections || 0).toLocaleString()}
          subtext="aggregate across listeners — no single per-listener limit to divide by"
        />
        <ResourceCard
          label="HTTP Outbound Throughput"
          value={formatBytesPerSec(history.httpBytesPerSec.at(-1) ?? 0)}
          subtext="response-body bytes, post-compression"
          trend={history.httpBytesPerSec}
          trendColor="rgb(34, 197, 94)"
        />
        {(stats.cacheTiers ?? []).map((tier) => (
          <ResourceCard
            key={tier.tier}
            label={`Cache (${tier.tier})`}
            value={formatBytes(tier.bytes)}
            subtext={
              tier.occupancyRatio !== undefined
                ? `${formatBytes(tier.maxBytes ?? 0)} configured — ${(tier.occupancyRatio * 100).toFixed(0)}% full`
                : "unbounded/unavailable — no configured cap"
            }
            warn={tier.occupancyRatio !== undefined && tier.occupancyRatio >= 0.9}
          />
        ))}
        {stats.upstreamWorstActive && (
          <ResourceCard
            label="Worst Upstream Active Pressure"
            value={`${(stats.upstreamWorstActive.ratio * 100).toFixed(0)}%`}
            subtext={`pool ${stats.upstreamWorstActive.pool}: ${String(Math.round(stats.upstreamWorstActive.current))} / ${String(Math.round(stats.upstreamWorstActive.max))}`}
            warn={stats.upstreamWorstActive.ratio >= 0.9}
          />
        )}
        {stats.upstreamWorstPending && (
          <ResourceCard
            label="Worst Upstream Pending Pressure"
            value={`${(stats.upstreamWorstPending.ratio * 100).toFixed(0)}%`}
            subtext={`pool ${stats.upstreamWorstPending.pool}: ${String(Math.round(stats.upstreamWorstPending.current))} / ${String(Math.round(stats.upstreamWorstPending.max))}`}
            warn={stats.upstreamWorstPending.ratio >= 0.9}
          />
        )}
      </div>
      <WarningList title="No eligible backend" pools={stats.upstreamNoEligible ?? []} />
      <WarningList title="Retry budget exhausted" pools={stats.upstreamBudgetExhausted ?? []} />
      {cacheWarn && (
        <p className="text-xs text-jul-warning">
          A cache tier is near its configured capacity. This is local UX guidance, not an alert.
        </p>
      )}
    </div>
  );
}

// TrafficSourcesPanel renders the bounded top-N rollups of where traffic is
// coming from (Milestone 1.4): top hosts, origins, referer hosts, the CORS
// preflight count, and the same/cross-origin split. It answers "who is calling
// me?" without exposing full URLs or any credential.
function TopList({
  title,
  data,
}: {
  readonly title: string;
  readonly data: Record<string, number> | undefined;
}) {
  const entries = Object.entries(data ?? {})
    .sort((a, b) => b[1] - a[1])
    .slice(0, 8);
  return (
    <div className="rounded-lg border border-jul-border bg-jul-surface">
      <div className="border-b border-jul-border px-4 py-2">
        <span className="text-xs font-semibold uppercase tracking-wider text-jul-muted">
          {title}
        </span>
      </div>
      {entries.length === 0 ? (
        <p className="px-4 py-3 text-xs text-jul-muted">No data yet.</p>
      ) : (
        <ul>
          {entries.map(([key, count]) => (
            <li
              key={key}
              className="flex items-center gap-3 border-b border-jul-border px-4 py-2 last:border-b-0"
            >
              <span className="flex-1 truncate font-mono text-xs text-jul-text" title={key}>
                {key}
              </span>
              <span className="text-xs text-jul-muted">{compactNumber(Math.round(count))}</span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

function TrafficSourcesPanel({ sources }: { readonly sources: TrafficSources }) {
  const preflight = sources.preflight_count ?? 0;
  const same = sources.same_origin ?? 0;
  const cross = sources.cross_origin ?? 0;
  return (
    <div className="space-y-4">
      <h2 className="text-sm font-semibold text-jul-muted">Traffic Sources</h2>
      <div className="grid gap-4 sm:grid-cols-3">
        <MetricCard
          label="CORS Preflight (OPTIONS)"
          value={Math.round(preflight)}
          unit="requests"
        />
        <MetricCard label="Same-origin" value={Math.round(same)} unit="requests" />
        <MetricCard label="Cross-origin" value={Math.round(cross)} unit="requests" />
      </div>
      <div className="grid gap-4 lg:grid-cols-3">
        <TopList title="Top Hosts" data={sources.hosts} />
        <TopList title="Top Origins" data={sources.origins} />
        <TopList title="Top Referer Hosts" data={sources.referers} />
      </div>
    </div>
  );
}

function ActionableStatusGroup({
  name,
  rows,
  pluginsCompiled,
}: {
  readonly name: string;
  readonly rows: FeatureStatus[];
  readonly pluginsCompiled: boolean | undefined;
}) {
  const navigate = useNavigate();
  return (
    <div className="rounded-lg border border-jul-border bg-jul-surface">
      <div className="border-b border-jul-border px-4 py-2">
        <span className="text-xs font-semibold uppercase tracking-wider text-jul-muted">
          {name}
        </span>
      </div>
      <ul>
        {rows.map((row) => {
          const target = resolveFeatureRoute(name, row.name);
          const buildDependent = [
            "WASM plugins",
            "L4 stream proxy",
            "Web application firewall (WAF)",
            "Distributed tracing",
          ].includes(row.name);
          return (
            <li
              key={row.name}
              className="flex flex-wrap items-center gap-3 border-b border-jul-border px-4 py-3 last:border-b-0"
            >
              <StatusBadge active={row.active} buildDependent={buildDependent} />
              {row.name === "WASM plugins" && pluginsCompiled !== undefined && (
                <span className="text-xs text-jul-muted">
                  {pluginsCompiled ? "build available" : "build unavailable"}
                </span>
              )}
              <span className="min-w-0 flex-1 text-sm text-jul-text">{row.name}</span>
              {row.detail !== undefined && (
                <span
                  className={`max-w-[12rem] text-xs text-jul-muted ${
                    row.name === "Download pacing" ? "break-words" : "truncate"
                  }`}
                  title={row.detail}
                >
                  {row.detail}
                </span>
              )}
              {target !== undefined && (
                <Button
                  compact
                  variant="ghost"
                  icon={<span>→</span>}
                  ariaLabel={`${target.label} — ${row.name}`}
                  title={target.label}
                  onClick={() => {
                    void navigate(target.route);
                  }}
                >
                  {target.label}
                </Button>
              )}
            </li>
          );
        })}
      </ul>
    </div>
  );
}

export function OverviewPanel() {
  const navigate = useNavigate();
  const { search, key: locationKey } = useLocation();
  const { data, dataUpdatedAt, isLoading, isError, error, failureCount, refetch } = useQuery({
    queryKey: ["overview"],
    queryFn: fetchOverview,
    refetchInterval: 2000, // Poll every 2 seconds per Milestone 1.1
  });

  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const timer = window.setInterval(() => { setNow(Date.now()); }, 2000);
    return () => { window.clearInterval(timer); };
  }, []);
  const inspectionSampledAt = data?.clientRequestStartedAt ?? dataUpdatedAt;
  const inspectionStale = inspectionSampledAt > 0 &&
    Math.max(now, dataUpdatedAt) - inspectionSampledAt > INSPECTION_STALE_MS;
  const history = useMetricsHistory(data?.stats, 60, dataUpdatedAt);
  const inspectionHistory = useInspectionHistory(
    data?.inspection, data?.boot_id, inspectionSampledAt,
    isError || failureCount > 0 || !!data?.inspection_error || inspectionStale,
    dataUpdatedAt,
  );

  const [activeMetric, setActiveMetric] = useState<{
    key: MetricKey;
    data: number[];
    timestamps: number[];
  } | null>(null);
  const resourcesRef = useRef<HTMLDetailsElement>(null);
  const inspectionRef = useRef<HTMLDetailsElement>(null);
  const handledInspectionLink = useRef<string | null>(null);
  const [inspectionOpen, setInspectionOpen] = useState(false);
  const overviewAvailable = !!data && !isError;

  const rawStats = data?.stats;
  const stats = rawStats && {
    ...rawStats,
    storage: rawStats.storage?.filter((item) =>
      Object.hasOwn(STORAGE_CATEGORY_META, item.category),
    ),
  };
  const resourceWarnings: string[] = [];
  if (stats?.available) {
    for (const item of buildGuidance(stats, history)) {
      if (item.signal === "elevated") resourceWarnings.push(`${item.title}: ${item.observation}`);
    }
    for (const tier of stats.cacheTiers ?? []) {
      if ((tier.occupancyRatio ?? 0) >= 0.9)
        resourceWarnings.push(`Cache ${tier.tier} is near capacity.`);
    }
    if ((stats.upstreamWorstActive?.ratio ?? 0) >= 0.9)
      resourceWarnings.push("Upstream active pressure is near its configured limit.");
    if ((stats.upstreamWorstPending?.ratio ?? 0) >= 0.9)
      resourceWarnings.push("Upstream pending pressure is near its configured limit.");
    if (stats.upstreamNoEligible?.length)
      resourceWarnings.push(`No eligible backend: ${stats.upstreamNoEligible.join(", ")}.`);
    if (stats.upstreamBudgetExhausted?.length)
      resourceWarnings.push(`Retry budget exhausted: ${stats.upstreamBudgetExhausted.join(", ")}.`);
    for (const item of stats.storage ?? []) {
      if (item.state === "error")
        resourceWarnings.push(`${storageLabel(item.category)} storage: capacity error.`);
      if (item.writesFailing && (item.state === "critical" || item.state === "low"))
        resourceWarnings.push(`${storageLabel(item.category)} storage: ${item.state} headroom.`);
    }
  }
  const resourceAttention = resourceWarnings.length > 0;
  useEffect(() => {
    if (resourceAttention) openResourceDisclosure(resourcesRef.current);
  }, [resourceAttention]);
  useEffect(() => {
    if (
      !overviewAvailable ||
      handledInspectionLink.current === locationKey ||
      new URLSearchParams(search).get("inspection") !== "1"
    ) return;
    const details = inspectionRef.current;
    if (!details) return;
    handledInspectionLink.current = locationKey;
    setInspectionOpen(true);
    if (document.activeElement === document.body) details.querySelector("summary")?.focus();
  }, [overviewAvailable, search, locationKey]);

  if (isLoading) {
    return <Loading label="Loading overview…" />;
  }
  if (isError || !data) {
    return <PanelError error={error} resource="the overview" onRetry={() => void refetch()} />;
  }

  const groups = groupBy(data.status, (r) => r.group);

  // Derive the coarse health signals for the summary band. Each is intentionally
  // simple and defensive (stats may be unavailable): the band answers "healthy /
  // degraded / action needed" at a glance; details live in the grids below.
  const errRate = stats?.errorRate ?? 0;
  const p95 = stats?.latencyP95Ms ?? 0;
  const summary: Array<{
    label: string;
    value: string;
    tone: Tone;
    tooltip?: string;
    onClick?: () => void;
  }> = [];
  if (stats?.available) {
    summary.push({
      label: "Traffic",
      value: `${(stats.requestsPerSec || 0).toFixed(1)} req/s`,
      tone: (stats.requestsPerSec || 0) > 0 ? "ok" : "idle",
    });
    summary.push({
      label: "Errors (5xx)",
      value: `${(errRate * 100).toFixed(1)}%`,
      tone: errRate >= 0.05 ? "down" : errRate > 0 ? "warn" : "ok",
      tooltip: "Error thresholds: 0% = OK, > 0% = Warn, ≥ 5% = Down",
    });
    summary.push({
      label: "Latency p95",
      value: `${p95.toFixed(0)} ms`,
      tone: p95 >= 1000 ? "down" : p95 >= 250 ? "warn" : "ok",
      tooltip: "Latency thresholds: < 250 ms = OK, 250–999 ms = Warn, ≥ 1000 ms = Down",
    });
    if (stats.storage && stats.storage.length > 0) {
      summary.push({
        label: "Storage",
        ...storageSummary(stats.storage),
        onClick: () => {
          openResourceDisclosure(resourcesRef.current);
          requestAnimationFrame(() => {
            document.getElementById("storage-heading")?.scrollIntoView({ behavior: "smooth" });
          });
        },
      });
    }
  }
  // Backend health from the Upstreams status group (counts only; coarse tone).
  const upstreamRows = data.status.filter((r) => r.group === "Upstreams");
  if (upstreamRows.length > 0) {
    const healthyCount = upstreamRows.filter((r) => r.active).length;
    const unhealthyCount = upstreamRows.filter((r) => !r.active).length;
    const anyInactive = upstreamRows.some((r) => !r.active);
    summary.push({
      label: "Backends",
      value: anyInactive ? "attention" : "healthy",
      tone: anyInactive ? "warn" : "ok",
      tooltip: `${String(healthyCount)} healthy / ${String(unhealthyCount)} unhealthy`,
      onClick: () => {
        void navigate("/apps");
      },
    });
  }
  // Certificate risk from the real cert health data returned by the overview.
  if (data.cert_risk) {
    const cr = data.cert_risk;
    let value: string;
    let tone: Tone;
    let detailText: string;
    if (cr.expired > 0) {
      value = "expired";
      tone = "down";
      detailText = `${String(cr.expired)} expired, ${String(cr.expiring_soon)} expiring ≤ 7d`;
    } else if (cr.expiring_soon > 0) {
      value = "renew soon";
      tone = "warn";
      detailText = `${String(cr.expiring_soon)} expiring ≤ 7d`;
    } else if (cr.errors > 0) {
      value = "unknown";
      tone = "warn";
      detailText = `${String(cr.errors)} with no live expiry data`;
    } else {
      value = "ok";
      tone = "ok";
      detailText = "all certs valid";
    }
    summary.push({
      label: "Certificates",
      value,
      tone,
      tooltip: `${String(cr.count)} certs — ${detailText}`,
      onClick: () => {
        void navigate("/tls");
      },
    });
  }

  // Format uptime
  const uptimeHours = Math.floor((stats?.uptimeSeconds ?? 0) / 3600);
  const uptimeMinutes = Math.floor(((stats?.uptimeSeconds ?? 0) % 3600) / 60);
  const uptimeDisplay =
    uptimeHours > 0
      ? `${String(uptimeHours)}h ${String(uptimeMinutes)}m`
      : `${String(uptimeMinutes)}m`;

  // Calculate percentage for error rate
  const errorRatePercent = ((stats?.errorRate ?? 0) * 100).toFixed(1);

  // Calculate cache hit percentage
  const cacheHitPercent = ((stats?.cacheHitRatio ?? 0) * 100).toFixed(1);

  return (
    <div className="space-y-6">
      <div className="space-y-1">
        <h1 className="text-xl font-semibold">Overview</h1>
        <p className="max-w-3xl text-sm text-jul-muted">
          Real-time health, traffic, and feature-status snapshot of this Jul.IA node.
        </p>
      </div>

      {/* L4 stream-proxy reload failure (Fix2): stream listeners reload
          asynchronously after the HTTP swap, so a rejected stream config cannot
          surface in the apply response. The prior listeners keep serving, so
          this is a degraded-but-serving warning, not an outage. */}
      {data.stream_status?.startsWith("failed:") && (
        <div
          role="alert"
          className="rounded-lg border border-jul-warning/40 bg-jul-warning/10 px-4 py-3 text-sm text-jul-warning"
        >
          <span className="font-semibold">L4 stream proxy reload failed.</span> The previously bound
          stream listeners are still serving the last good configuration.{" "}
          <span className="text-jul-muted">{data.stream_status.replace(/^failed:\s*/, "")}</span>
        </div>
      )}

      {/* Admin subsystem degraded (C1/M-05): a post-Publish admin reload
          failed. Hot applies are still possible but the admin subsystem
          (RBAC, config endpoints) may be running stale policy. Surface as
          a persistent warning so operators don't miss it via /readyz alone. */}
      {data.admin_health && !data.admin_health.healthy && (
        <div
          role="alert"
          className="rounded-lg border border-jul-warning/40 bg-jul-warning/10 px-4 py-3 text-sm text-jul-warning"
        >
          <span className="font-semibold">Admin subsystem degraded.</span> The admin reload failed
          after the last configuration apply. The server is still running but the admin subsystem
          may be serving stale policy.{" "}
          {data.admin_health.detail && (
            <span className="text-jul-muted">{data.admin_health.detail}</span>
          )}
        </div>
      )}

      {/* Durable audit-trail degraded (Fix8/P3-08): the audit sink could not be
          opened or a write failed, so the compliance trail is not being
          persisted. Recording still works in memory, so this is degraded — not
          an outage — but it must be loud, not silent. */}
      {data.audit_sink?.configured && !data.audit_sink.healthy && (
        <div
          role="alert"
          className="rounded-lg border border-jul-danger/40 bg-jul-danger/10 px-4 py-3 text-sm text-jul-danger"
        >
          <span className="font-semibold">Durable audit trail degraded.</span> Audit events are
          still recorded in memory, but the durable log is not being written, so the trail will not
          survive a restart.{" "}
          {data.audit_sink.last_failure_category && (
            <span className="text-jul-muted">
              Failure category: {data.audit_sink.last_failure_category}.
            </span>
          )}
        </div>
      )}

      {/* Managed planned-restart banner (P2-04 / H-05): surfaced whenever the
          staged configuration on disk differs from what the running process was
          built from. Inconsistent state is shown as a blocking error (manual
          recovery); external divergence and managed staged restarts as warnings. */}
      {data.pending_restart_status?.inconsistent && (
        <div
          role="alert"
          className="rounded-lg border border-jul-danger/40 bg-jul-danger/10 px-4 py-3 text-sm text-jul-danger"
        >
          <span className="font-semibold">Inconsistent staged-restart state.</span> The staged
          configuration and backup files are in an inconsistent state. Hot applies are blocked.
          Check the server logs and see the troubleshooting guide for recovery steps.
        </div>
      )}
      {!data.pending_restart_status?.inconsistent &&
        data.pending_restart_status?.staged &&
        !data.pending_restart_status.managed && (
          <div
            role="alert"
            className="rounded-lg border border-jul-warning/40 bg-jul-warning/10 px-4 py-3 text-sm text-jul-warning"
          >
            <span className="font-semibold">Configuration on disk differs from runtime.</span> The
            process was not built from the current on-disk config. Restart the server to apply the
            changes.
            {(data.pending_restart_status.subsystems?.length ?? 0) > 0 && (
              <span className="ml-1 text-jul-muted">
                Affected:{" "}
                <span className="font-mono">
                  {data.pending_restart_status.subsystems?.join(", ")}
                </span>
                .
              </span>
            )}
          </div>
        )}
      {!data.pending_restart_status?.inconsistent &&
        data.pending_restart_status?.staged &&
        data.pending_restart_status.managed && (
          <div
            role="alert"
            className="rounded-lg border border-jul-warning/40 bg-jul-warning/10 px-4 py-3 text-sm"
          >
            <div className="flex flex-wrap items-center justify-between gap-3">
              <div>
                <span className="font-semibold text-jul-warning">
                  Restart required — configuration staged.
                </span>{" "}
                <span className="text-jul-muted">
                  A configuration requiring a process restart has been saved. The running server
                  will continue serving the previous config until restarted.
                </span>
                {(data.pending_restart_status.subsystems?.length ?? 0) > 0 && (
                  <span className="ml-1 text-jul-muted">
                    Pending:{" "}
                    <span className="font-mono">
                      {data.pending_restart_status.subsystems?.join(", ")}
                    </span>
                    .
                  </span>
                )}
              </div>
              <a
                href="/config"
                className="flex-shrink-0 rounded-md border border-jul-border px-2.5 py-1 text-xs text-jul-text hover:bg-jul-surface"
              >
                Open Config editor →
              </a>
            </div>
          </div>
        )}

      <section className="space-y-3" aria-labelledby="at-a-glance-heading">
        <div>
          <h2 id="at-a-glance-heading" className="text-base font-semibold">
            At a glance
          </h2>
          <p className="text-sm text-jul-muted">
            Current health and conditions that need attention. Zero traffic can mean the node is
            idle.
          </p>
        </div>
        {summary.length > 0 && (
          <div className="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-5">
            {summary.map((s) => (
              <HealthChip
                key={s.label}
                label={s.label}
                value={s.value}
                tone={s.tone}
                tooltip={s.tooltip ?? ""}
                {...(s.onClick ? { onClick: s.onClick } : {})}
              />
            ))}
          </div>
        )}
        {resourceAttention && (
          <div
            className="rounded-lg border border-jul-warning/50 bg-jul-warning/5 px-4 py-3 text-sm text-jul-warning"
            role="status"
          >
            <ul className="list-disc space-y-1 pl-4">
              {resourceWarnings.map((warning) => (
                <li key={warning}>{warning}</li>
              ))}
            </ul>
            <button
              type="button"
              className="mt-2 underline focus-visible:outline focus-visible:outline-2 focus-visible:outline-jul-accent"
              onClick={() => {
                openResourceDisclosure(resourcesRef.current);
                document
                  .getElementById("resources-heading")
                  ?.scrollIntoView({ behavior: "smooth" });
              }}
            >
              View resource details and diagnostics
            </button>
          </div>
        )}
        {data.last_managed_apply && (
          <div className="rounded-lg border border-jul-border bg-jul-surface px-4 py-3 text-sm">
            <div className="flex flex-wrap items-center gap-3">
              <span className="text-xs font-semibold uppercase tracking-wider text-jul-muted">
                Last apply
              </span>
              <span
                className={`rounded-full px-2 py-0.5 text-xs font-medium ${
                  data.last_managed_apply.ok
                    ? "bg-jul-success/15 text-jul-success"
                    : data.last_managed_apply.restored
                      ? "bg-jul-warning/15 text-jul-warning"
                      : "bg-jul-danger/15 text-jul-danger"
                }`}
              >
                {data.last_managed_apply.ok
                  ? data.last_managed_apply.outcome
                  : data.last_managed_apply.restored
                    ? "failed — restored"
                    : "failed"}
              </span>
              {data.last_managed_apply.final_disk_version && (
                <span className="break-all font-mono text-xs text-jul-muted">
                  {data.last_managed_apply.final_disk_version}
                </span>
              )}
              <span className="ml-auto text-xs text-jul-muted">
                {new Date(data.last_managed_apply.completed_at).toLocaleString()}
              </span>
            </div>
            {data.last_managed_apply.restore_error && (
              <p className="mt-1 text-xs text-jul-danger">
                Restore error: {data.last_managed_apply.restore_error}
              </p>
            )}
          </div>
        )}
      </section>

      <section className="space-y-4" aria-labelledby="traffic-heading">
        <div>
          <h2 id="traffic-heading" className="text-base font-semibold">
            Traffic and connections
          </h2>
          <p className="text-sm text-jul-muted">
            See the live snapshot, recent trends, and connection lifecycle across reloads.
          </p>
        </div>
        {stats?.available ? (
          <div className="space-y-4">
            <h3 className="text-sm font-semibold text-jul-muted">Live Traffic</h3>

            {/* Top Row: Key Metrics */}
            <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
              <MetricCard
                label="Uptime"
                value={uptimeDisplay}
                subtext={`${(stats.uptimeSeconds || 0).toFixed(0)}s`}
              />
              <MetricCard
                label="Requests/sec"
                value={(stats.requestsPerSec || 0).toFixed(2)}
                unit="req/s"
                subtext={`${(stats.requestsTotal || 0).toLocaleString()} total`}
              />
              <MetricCard
                label="In-flight"
                value={Math.round(stats.inFlight || 0)}
                unit="requests"
              />
              <MetricCard
                label="Active Connections"
                value={Math.round(stats.connections || 0)}
                unit="conns"
              />
            </div>

            {/* Latency Row */}
            <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
              <MetricCard
                label="Avg Latency"
                value={(stats.latencyAvgMs || 0).toFixed(1)}
                unit="ms"
              />
              <MetricCard
                label="P50 Latency"
                value={(stats.latencyP50Ms || 0).toFixed(1)}
                unit="ms"
              />
              <MetricCard
                label="P95 Latency"
                value={(stats.latencyP95Ms || 0).toFixed(1)}
                unit="ms"
              />
              <MetricCard
                label="P99 Latency"
                value={(stats.latencyP99Ms || 0).toFixed(1)}
                unit="ms"
              />
            </div>

            {/* Error Rate and Status Classes */}
            <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
              <MetricCard
                label="Error Rate (5xx)"
                value={errorRatePercent}
                unit="%"
                subtext={`${Math.round(stats.statusClasses?.["5xx"] || 0).toLocaleString()} errors`}
              />
              <MetricCard
                label="2xx Success"
                value={Math.round(stats.statusClasses?.["2xx"] || 0).toLocaleString()}
                unit="responses"
              />
              <MetricCard
                label="4xx Client Errors"
                value={Math.round(stats.statusClasses?.["4xx"] || 0).toLocaleString()}
                unit="responses"
              />
              <MetricCard
                label="3xx Redirects"
                value={Math.round(stats.statusClasses?.["3xx"] || 0).toLocaleString()}
                unit="responses"
              />
            </div>

            {/* Cache Stats */}
            <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
              <MetricCard
                label="Cache Hit Ratio"
                value={cacheHitPercent}
                unit="%"
                subtext={`${Math.round(stats.cacheEvents?.["HIT"] || 0).toLocaleString()} hits`}
              />
              <MetricCard
                label="Cache Misses"
                value={Math.round(stats.cacheEvents?.["MISS"] || 0).toLocaleString()}
                unit="events"
              />
              <MetricCard
                label="Cache Bypasses"
                value={Math.round(stats.cacheEvents?.["BYPASS"] || 0).toLocaleString()}
                unit="events"
              />
            </div>

            {/* HTTP Method Breakdown */}
            {stats.methods && Object.keys(stats.methods).length > 0 && (
              <div className="space-y-4">
                <h3 className="text-xs font-semibold uppercase tracking-wider text-jul-muted">
                  Requests by HTTP Method
                </h3>
                <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-6">
                  {Object.entries(stats.methods)
                    .sort((a, b) => b[1] - a[1])
                    .map(([method, count]) => (
                      <MetricCard
                        key={method}
                        label={method}
                        value={Math.round(count)}
                        unit="requests"
                      />
                    ))}
                </div>
              </div>
            )}

            {history.requestsPerSec.length > 0 && (
              <details className="rounded-lg border border-jul-border">
                <summary className="cursor-pointer px-4 py-3 text-sm font-semibold focus-visible:outline focus-visible:outline-2 focus-visible:outline-jul-accent">
                  2-Minute Trends
                </summary>
                <div className="space-y-4 border-t border-jul-border p-4">
                  <p className="text-xs text-jul-muted">
                    Browser-local history, up to 60 samples. Select a chart for detail and CSV
                    export.
                  </p>
                  <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
                    {METRIC_META_LIST.map((meta) => {
                      const metricData = history[meta.key];
                      return (
                        <button
                          key={meta.key}
                          type="button"
                          className="cursor-pointer rounded-lg border border-jul-border bg-jul-surface p-4 text-left hover:border-jul-accent/50 focus:outline-none focus-visible:ring-2 focus-visible:ring-jul-accent"
                          aria-label={`${meta.name} trend. ${String(metricData.length)} samples. Click to expand.`}
                          onClick={() => {
                            setActiveMetric({
                              key: meta.key,
                              data: metricData,
                              timestamps: history.timestamps,
                            });
                          }}
                        >
                          <div className="text-xs font-semibold uppercase tracking-wider text-jul-muted">
                            {meta.name} Trend
                          </div>
                          <div className="mt-2 h-12">
                            <Sparkline
                              data={metricData}
                              height={48}
                              width={100}
                              color={meta.color}
                              className="w-full"
                              ariaLabel={`${meta.name} sparkline`}
                            />
                          </div>
                          <div className="mt-1 text-xs text-jul-muted">
                            {String(metricData.length)} samples
                          </div>
                        </button>
                      );
                    })}
                  </div>
                </div>
              </details>
            )}
          </div>
        ) : (
          <p className="text-sm text-jul-muted">Live traffic statistics are unavailable.</p>
        )}
        <GenerationRetirementCard stats={stats} />
        {data.traffic_sources && (
          <details className="rounded-lg border border-jul-border">
            <summary className="cursor-pointer px-4 py-3 text-sm font-semibold focus-visible:outline focus-visible:outline-2 focus-visible:outline-jul-accent">
              Traffic Sources
            </summary>
            <div className="border-t border-jul-border p-4">
              <TrafficSourcesPanel sources={data.traffic_sources} />
            </div>
          </details>
        )}
      </section>

      <section className="space-y-4" aria-labelledby="resources-heading">
        <div>
          <h2 id="resources-heading" className="text-base font-semibold">
            Resources and storage
          </h2>
          <p className="text-sm text-jul-muted">
            Inspect process resources, capacity, and Jul-owned storage headroom.
          </p>
        </div>
        <details
          ref={inspectionRef}
          open={inspectionOpen}
          onToggle={(event) => { setInspectionOpen(event.currentTarget.open); }}
          className="rounded-lg border border-jul-border"
        >
          <summary className="cursor-pointer px-4 py-3 text-sm font-semibold focus-visible:outline focus-visible:outline-2 focus-visible:outline-jul-accent">
            Show inspection resources
            {(data.inspection_error || !data.inspection) && (
              <span className="ml-2 text-jul-danger">Inspection status unavailable</span>
            )}
          </summary>
          <InspectionCard inspection={data.inspection} error={data.inspection_error}
            history={inspectionHistory} stale={inspectionStale} retrying={failureCount > 0} />
        </details>
        {stats?.available ? (
          <>
            {buildGuidance(stats, history).some((item) => item.signal === "unknown") && (
              <p className="text-xs text-jul-muted">
                Some readings are unavailable or cannot be judged; open the details and guidance to
                review them.
              </p>
            )}
            <details ref={resourcesRef} className="rounded-lg border border-jul-border">
              <summary className="cursor-pointer px-4 py-3 text-sm font-semibold focus-visible:outline focus-visible:outline-2 focus-visible:outline-jul-accent">
                Show resource and storage details
              </summary>
              <div id="resource-details" className="space-y-6 border-t border-jul-border p-4">
                <RuntimeResourcesSection stats={stats} history={history} />
                <CapacitySection stats={stats} history={history} />
                <StorageSection storage={stats.storage} hints={stats.storageHints} />
                {rawStats?.storage && rawStats.storage.length !== (stats.storage?.length ?? 0) && (
                  <p className="text-xs text-jul-muted">
                    Unrecognized storage categories are not shown.
                  </p>
                )}
              </div>
            </details>
          </>
        ) : (
          <p className="text-sm text-jul-muted">Resource and storage statistics are unavailable.</p>
        )}
      </section>

      {stats?.available ? (
        <DiagnosticsGuidanceSection
          stats={stats}
          history={history}
          pprofEnabled={data.admin_runtime?.pprof_enabled}
        />
      ) : (
        <section className="space-y-1" aria-labelledby="diagnostics-unavailable-heading">
          <h2 id="diagnostics-unavailable-heading" className="text-base font-semibold">
            Diagnostics and next steps
          </h2>
          <p className="text-sm text-jul-muted">
            Guidance cannot be judged while statistics are unavailable.
          </p>
        </section>
      )}

      <section className="space-y-3" aria-labelledby="capabilities-heading">
        <div>
          <h2 id="capabilities-heading" className="text-base font-semibold">
            Capabilities &amp; Configuration
          </h2>
          <p className="text-sm text-jul-muted">
            Review running configuration and open the relevant Console panel.
          </p>
        </div>
        <details className="rounded-lg border border-jul-border">
          <summary className="cursor-pointer px-4 py-3 text-sm font-semibold focus-visible:outline focus-visible:outline-2 focus-visible:outline-jul-accent">
            Show capabilities and configuration
          </summary>
          <div className="space-y-4 border-t border-jul-border p-4">
            <p className="text-xs text-jul-muted">
              Status reflects configuration, not build support. WASM plugin build availability is
              shown when reported; without it, plugin declarations are rejected by apply preflight.
              WASM plugins, L4 streams, WAF and tracing require build tags; check their panels and
              apply preflight for limitations. Without the otel tag, tracing configuration is
              accepted but does not export spans. Server-side validation remains authoritative.
            </p>
            {groups.size === 0 ? (
              <p className="text-jul-muted text-sm">No status rows available.</p>
            ) : (
              <div className="grid gap-4 lg:grid-cols-2">
                {Array.from(groups.entries()).map(([group, rows]) => (
                  <ActionableStatusGroup
                    key={group}
                    name={group}
                    rows={rows}
                    pluginsCompiled={data.admin_runtime?.plugins_compiled}
                  />
                ))}
              </div>
            )}
          </div>
        </details>
      </section>

      {activeMetric !== null && (
        <Suspense fallback={<Loading label="Loading chart detail…" />}>
          <ChartDetailPanel
            metricKey={activeMetric.key}
            data={activeMetric.data}
            timestamps={activeMetric.timestamps}
            onClose={() => {
              setActiveMetric(null);
            }}
          />
        </Suspense>
      )}
    </div>
  );
}
