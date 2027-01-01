/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

/**
 * Vitest component & unit tests for Console v2 (Phase 3).
 *
 * Coverage:
 *  - api/client.ts: Zod schema parse / reject
 *  - features/overview: groupBy helper + rendering
 *  - features/routes: action badge logic
 *  - features/apps: health aggregation
 *  - features/tls: days-left colour thresholds
 */

import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import type { ReactNode } from "react";

// ── test wrapper ──────────────────────────────────────────────────────────────

function Wrapper({ children }: { readonly children: ReactNode }) {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return (
    <QueryClientProvider client={qc}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>
  );
}

// ── api/client schemas ────────────────────────────────────────────────────────

import {
  OverviewSchema,
  RouteProjectionSchema,
  AppProjectionSchema,
  CertProjectionSchema,
  SecurityProjectionSchema,
  TrafficControlsSchema,
  HistoryEntrySchema,
  ConfigDiffSchema,
  StatsSnapshotSchema,
  type ConfigPatch,
} from "@/api/client.ts";

describe("OverviewSchema", () => {
  it("parses a valid overview payload", () => {
    const raw = {
      product: "Jul.IA",
      version: "1.0.0",
      status: [{ group: "Traffic", name: "TLS", active: true, detail: "2 servers" }],
    };
    const result = OverviewSchema.parse(raw);
    expect(result.product).toBe("Jul.IA");
    expect(result.status).toHaveLength(1);
    expect(result.status[0]?.active).toBe(true);
  });

  it("rejects a payload missing required fields", () => {
    expect(() => OverviewSchema.parse({ product: "x" })).toThrow();
  });

  it("treats a null capability list as an empty status inventory", () => {
    const result = OverviewSchema.parse({
      product: "Jul.IA",
      version: "1.0.0",
      status: null,
    });
    expect(result.status).toEqual([]);
  });

  it("parses an optional stream_status reload outcome", () => {
    const result = OverviewSchema.parse({
      product: "Jul.IA",
      version: "1.0.0",
      status: [],
      stream_status: "failed: stream: listen tcp :5353: address already in use",
    });
    expect(result.stream_status).toMatch(/^failed:/);
  });

  it("parses a degraded audit_sink health report", () => {
    const result = OverviewSchema.parse({
      product: "Jul.IA",
      version: "1.0.0",
      status: [],
      audit_sink: {
        configured: true,
        active: true,
        healthy: false,
        write_failures: 3,
        rotate_failures: 1,
        cleanup_failures: 0,
        retirement_failures: 0,
        last_failure_category: "write",
      },
    });
    expect(result.audit_sink?.configured).toBe(true);
    expect(result.audit_sink?.active).toBe(true);
    expect(result.audit_sink?.healthy).toBe(false);
    expect(result.audit_sink?.last_failure_category).toBe("write");
    expect(result.audit_sink?.write_failures).toBe(3);
  });
});

describe("RouteProjectionSchema", () => {
  it("parses a route with TLS", () => {
    const raw = {
      listen: ":443",
      server_names: ["example.com"],
      tls: { enabled: true, acme: false },
      http3: false,
      h2c: false,
      locations: [
        { match: "/", type: "prefix", action: "proxy", target: "http://backend", auth: false, cache: false, secure: true },
      ],
    };
    const r = RouteProjectionSchema.parse(raw);
    expect(r.listen).toBe(":443");
    expect(r.tls?.enabled).toBe(true);
    expect(r.locations[0]?.action).toBe("proxy");
  });

  it("parses a per-location WAF override and defaults crs_enabled", () => {
    const raw = {
      listen: ":8080",
      http3: false,
      h2c: false,
      locations: [
        {
          match: "/admin",
          type: "prefix",
          action: "proxy",
          auth: false,
          cache: false,
          secure: false,
          waf: { enabled: true, mode: "detect" },
        },
      ],
    };
    const r = RouteProjectionSchema.parse(raw);
    expect(r.locations[0]?.waf?.enabled).toBe(true);
    expect(r.locations[0]?.waf?.mode).toBe("detect");
    expect(r.locations[0]?.waf?.crs_enabled).toBe(false);
  });
});

describe("AppProjectionSchema", () => {
  it("parses an app with discovery", () => {
    const raw = {
      name: "api",
      strategy: "round_robin",
      backends: [{ address: "10.0.0.1:80", weight: 1, state: "available", inflight: 0 }],
      health_check: true,
      discovery: "consul",
    };
    const a = AppProjectionSchema.parse(raw);
    expect(a.discovery).toBe("consul");
    expect(a.backends[0]?.state).toBe("available");
  });
});

describe("CertProjectionSchema", () => {
  it("accepts optional fields", () => {
    const c = CertProjectionSchema.parse({
      server_names: ["example.com"],
      source: "file",
    });
    expect(c.days_left).toBeUndefined();
  });

  it("parses days_left as number", () => {
    const c = CertProjectionSchema.parse({
      server_names: ["x.com"],
      source: "acme",
      days_left: 14,
      not_after: "2026-07-07T00:00:00Z",
    });
    expect(c.days_left).toBe(14);
  });
});

describe("SecurityProjectionSchema", () => {
  it("parses auth + cert count", () => {
    const s = SecurityProjectionSchema.parse({
      auth_enabled: true,
      client_auth: "require",
      require_cert_count: 3,
      waf_enabled: true,
      waf_mode: "block",
      waf_locations: 2,
      secret_refs: 1,
    });
    expect(s.auth_enabled).toBe(true);
    expect(s.require_cert_count).toBe(3);
    expect(s.waf_enabled).toBe(true);
    expect(s.secret_refs).toBe(1);
  });

  it("parses per-location WAF overrides with a CRS default", () => {
    const s = SecurityProjectionSchema.parse({
      auth_enabled: false,
      require_cert_count: 0,
      waf_enabled: true,
      waf_locations: 1,
      secret_refs: 0,
      location_wafs: [
        { listen: ":8080", path: "/admin", enabled: true, mode: "block", crs_enabled: true },
        { listen: ":8080", path: "/public", enabled: false },
      ],
    });
    expect(s.location_wafs).toHaveLength(2);
    expect(s.location_wafs?.[0]?.mode).toBe("block");
    expect(s.location_wafs?.[0]?.crs_enabled).toBe(true);
    // crs_enabled defaults to false when the server omits it.
    expect(s.location_wafs?.[1]?.crs_enabled).toBe(false);
  });
});

describe("TrafficControlsSchema", () => {
  it("accepts all optional sections missing", () => {
    const t = TrafficControlsSchema.parse({});
    expect(t.compression).toBeUndefined();
    expect(t.rate_limit).toBeUndefined();
  });

  it("parses full payload", () => {
    const raw = {
      compression: { enabled: true, encoders: ["gzip", "br"] },
      rate_limit: { enabled: true, rate: 100, burst: 200, key: "ip" },
      cache: { enabled: true, default_ttl: "5m", memory_max: "128MiB" },
    };
    const t = TrafficControlsSchema.parse(raw);
    expect(t.compression?.encoders).toContain("gzip");
    expect(t.rate_limit?.rate).toBe(100);
  });
});

describe("HistoryEntrySchema", () => {
  it("parses a history entry", () => {
    const e = HistoryEntrySchema.parse({ id: "20260623T120000.000Z", time: "2026-06-23T12:00:00Z", size: 1024 });
    expect(e.id).toContain("2026");
  });
});

describe("ConfigDiffSchema", () => {
  it("parses a diff with modifications", () => {
    const raw = {
      summary: "1 server changed",
      modifications: [{ kind: "server", name: ":443", before: "8 locations", after: "9 locations" }],
    };
    const d = ConfigDiffSchema.parse(raw);
    expect(d.modifications).toHaveLength(1);
    expect(d.explanations).toBeUndefined();
  });

  it("parses the additive consequence contract", () => {
    const d = ConfigDiffSchema.parse({
      summary: "1 route changed",
      explanations: [{
        code: "access.route_auth_removed",
        kind: "critical",
        scope: "example /admin",
        evidence_source: "candidate_configuration",
        evidence_state: "candidate_only",
        message: "The route authentication check is removed.",
        next_action: "Confirm the intended audience.",
        documentation: "docs/auth.md",
      }],
    });
    expect(d.explanations?.[0]?.kind).toBe("critical");
    expect(d.explanations?.[0]?.evidence_state).toBe("candidate_only");
  });
});

// ── OverviewPanel rendering ───────────────────────────────────────────────────

import { OverviewPanel } from "@/features/overview/OverviewPanel.tsx";

describe("OverviewPanel", () => {
  beforeEach(() => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue({
        ok: true,
        json: () =>
          Promise.resolve({
            product: "Jul.IA",
            version: "2.0.0",
            status: [
              { group: "Traffic", name: "TLS", active: true, detail: "2 servers" },
              { group: "Traffic", name: "HTTP/3", active: false },
              { group: "Security", name: "Auth", active: true },
            ],
          }),
      }),
    );
  });
  afterEach(() => vi.restoreAllMocks());

  const retirementStats = (graceful: number, forced: number) => ({
    available: true,
    uptimeSeconds: 10,
    requestsTotal: 0,
    requestsPerSec: 0,
    inFlight: 0,
    connections: 0,
    errorRate: 0,
    latencyAvgMs: 0,
    latencyP50Ms: 0,
    latencyP95Ms: 0,
    latencyP99Ms: 0,
    cacheHitRatio: 0,
    generationRetirements: { graceful, forced },
  });

  it("shows the full download pacing activity without truncating it", async () => {
    const detail =
      "262144 bytes/s; waiting: 2, outstanding grants: 1; waits: 9, queue rejections: 3 (since start)";
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue({
        ok: true,
        json: () =>
          Promise.resolve({
            product: "Jul.IA",
            version: "test",
            status: [{ group: "Traffic", name: "Download pacing", active: true, detail }],
          }),
      }),
    );
    render(<OverviewPanel />, { wrapper: Wrapper });
    const activity = await screen.findByText(detail);
    expect(activity).not.toHaveClass("truncate");
    expect(activity).toHaveClass("break-words");
  });

  it("shows process-lifetime totals with resource-cleanup and attribution limits", async () => {
    vi.stubGlobal(
      "fetch",
      vi
        .fn()
        .mockResolvedValue({
          ok: true,
          json: () =>
            Promise.resolve({
              product: "Jul.IA",
              version: "test",
              status: [],
              stats: retirementStats(12, 3),
            }),
        }),
    );
    render(<OverviewPanel />, { wrapper: Wrapper });
    const card = await screen.findByRole("region", { name: "Connection lifecycle across reloads" });
    expect(within(card).getByText("12")).toBeInTheDocument();
    expect(within(card).getByText("3")).toBeInTheDocument();
    expect(within(card).getByText(/totals since process start/)).toBeInTheDocument();
    expect(within(card).getByText(/does not prove requests were dropped/)).toBeInTheDocument();
    expect(within(card).getByText(/cannot identify which reload/)).toBeInTheDocument();
    expect(within(card).getByRole("link", { name: "Lifecycle documentation" })).toHaveAttribute(
      "href",
      "https://github.com/victornife/jul/blob/main/docs/reload-semantics.md#long-lived-connection-matrix",
    );
    expect(card.querySelector("svg")).toBeNull();
  });

  it("distinguishes zero totals from unavailable stats and old API payloads", async () => {
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    });
    const base = { product: "Jul.IA", version: "test", status: [], stats: retirementStats(0, 0) };
    queryClient.setQueryData(["overview"], base);
    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <OverviewPanel />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const card = await screen.findByRole("region", { name: "Connection lifecycle across reloads" });
    expect(within(card).getAllByText("0")).toHaveLength(2);
    expect(within(card).queryByText("Unavailable")).toBeNull();
    queryClient.setQueryData(["overview"], { ...base, stats: { ...base.stats, available: false } });
    await waitFor(() => {
      expect(within(card).getAllByText("Unavailable")).toHaveLength(2);
    });
    queryClient.setQueryData(["overview"], { ...base, stats: undefined });
    await waitFor(() => {
      expect(within(card).getAllByText("Unavailable")).toHaveLength(2);
    });
    queryClient.setQueryData(["overview"], {
      ...base,
      stats: { ...base.stats, generationRetirements: undefined },
    });
    await waitFor(() => {
      expect(within(card).getAllByText("Unavailable")).toHaveLength(2);
    });
  });

  it("replaces totals after process-counter reset rather than calculating a negative delta", async () => {
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    });
    const base = { product: "Jul.IA", version: "test", status: [], stats: retirementStats(12, 3) };
    queryClient.setQueryData(["overview"], base);
    render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <OverviewPanel />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const card = await screen.findByRole("region", { name: "Connection lifecycle across reloads" });
    expect(within(card).getByText("12")).toBeInTheDocument();
    queryClient.setQueryData(["overview"], {
      ...base,
      stats: { ...retirementStats(0, 0), uptimeSeconds: 1 },
    });
    await waitFor(() => {
      expect(within(card).getAllByText("0")).toHaveLength(2);
    });
    expect(within(card).queryByText("12")).toBeNull();
    queryClient.setQueryData(["overview"], { ...base, stats: retirementStats(1, 0) });
    await waitFor(() => {
      expect(within(card).getByText("1")).toBeInTheDocument();
    });
    expect(within(card).getByText("0")).toBeInTheDocument();
  });

  it("validates the additive stats schema without defaulting missing retirement data to zero", () => {
    expect(StatsSnapshotSchema.parse(retirementStats(0, 0)).generationRetirements).toEqual({
      graceful: 0,
      forced: 0,
    });
    expect(
      StatsSnapshotSchema.parse({ ...retirementStats(0, 0), generationRetirements: undefined })
        .generationRetirements,
    ).toBeUndefined();
    expect(() => StatsSnapshotSchema.parse(retirementStats(-1, 0))).toThrow();
    expect(() => StatsSnapshotSchema.parse(retirementStats(0, Number.POSITIVE_INFINITY))).toThrow();
  });

  it("renders product name and grouped status rows", async () => {
    render(<OverviewPanel />, { wrapper: Wrapper });
    expect(await screen.findByText(/Jul\.IA/)).toBeInTheDocument();
    fireEvent.click(screen.getByText("Show capabilities and configuration"));
    expect(await screen.findByText("TLS")).toBeInTheDocument();
    expect(await screen.findByText("HTTP/3")).toBeInTheDocument();
    // Group header
    expect(await screen.findByText("Traffic")).toBeInTheDocument();
    expect(await screen.findByText("Security")).toBeInTheDocument();
  });

  it("shows active badges for active features", async () => {
    render(<OverviewPanel />, { wrapper: Wrapper });
    fireEvent.click(await screen.findByText("Show capabilities and configuration"));
    const badges = await screen.findAllByText("active");
    expect(badges.length).toBeGreaterThanOrEqual(2);
  });

  it("shows inactive badge for inactive features", async () => {
    render(<OverviewPanel />, { wrapper: Wrapper });
    fireEvent.click(await screen.findByText("Show capabilities and configuration"));
    expect(await screen.findByText("inactive")).toBeInTheDocument();
  });
});

// ── RoutesPanel rendering ─────────────────────────────────────────────────────

import { RoutesPanel } from "@/features/routes/RoutesPanel.tsx";

function HelpLocationStateProbe() {
  const location = useLocation();
  return <output data-testid="help-context">{JSON.stringify(location.state)}</output>;
}

describe("RoutesPanel", () => {
  beforeEach(() => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue({
        ok: true,
        json: () =>
          Promise.resolve([
            {
              listen: ":443",
              server_names: ["example.com"],
              tls: { enabled: true, acme: true },
              http3: true,
              h2c: false,
              locations: [
                { match: "/api", type: "prefix", action: "grpc_transcode", target: "backend:50051", auth: true, cache: false, secure: true },
                { match: "/", type: "prefix", action: "proxy", target: "http://web", auth: false, cache: true, secure: true },
              ],
            },
          ]),
      }),
    );
  });
  afterEach(() => vi.restoreAllMocks());

  it("renders listen address and TLS/HTTP3 tags", async () => {
    render(<RoutesPanel />, { wrapper: Wrapper });
    expect(await screen.findByText(":443")).toBeInTheDocument();
    expect(await screen.findByText("TLS")).toBeInTheDocument();
    expect(await screen.findByText("ACME")).toBeInTheDocument();
    expect(await screen.findByText("HTTP/3")).toBeInTheDocument();
  });

  it("renders action badges for each location", async () => {
    render(<RoutesPanel />, { wrapper: Wrapper });
    expect(await screen.findByText("grpc_transcode")).toBeInTheDocument();
    expect(await screen.findByText("proxy")).toBeInTheDocument();
  });

  it("opens a route row from the keyboard", async () => {
    render(<RoutesPanel />, { wrapper: Wrapper });
    const row = await screen.findByRole("row", { name: "Open prefix /api" });
    expect(row).toHaveAttribute("tabindex", "0");
    fireEvent.keyDown(row, { key: "Enter" });
    expect(await screen.findByRole("dialog", { name: "prefix /api" })).toBeVisible();
  });

  it("renders auth badge where configured", async () => {
    render(<RoutesPanel />, { wrapper: Wrapper });
    expect(await screen.findByText("auth")).toBeInTheDocument();
  });

  it("filters by protocol-adapter actions (grpc_transcode)", async () => {
    render(<RoutesPanel />, { wrapper: Wrapper });
    expect(await screen.findByText("grpc_transcode")).toBeInTheDocument();
    expect(screen.getByText("proxy")).toBeInTheDocument();
    fireEvent.change(screen.getByRole("combobox", { name: /Action/ }), {
      target: { value: "grpc_transcode" },
    });
    expect(screen.getByText("grpc_transcode")).toBeInTheDocument();
    expect(screen.queryByText("proxy")).not.toBeInTheDocument();
  });

  it("navigates to Ask Jul with only the vetted documentation topic", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={["/routes"]}>
          <Routes>
            <Route path="/routes" element={<RoutesPanel />} />
            <Route path="/help" element={<HelpLocationStateProbe />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );

    fireEvent.click(await screen.findByRole("button", { name: "Ask Jul about route selection" }));
    expect(await screen.findByTestId("help-context")).toHaveTextContent(
      JSON.stringify({ askJulTopic: "route-selection" }),
    );
  });
});

// ── AppsPanel health aggregation ──────────────────────────────────────────────

import { AppsPanel } from "@/features/apps/AppsPanel.tsx";
import { AppResilience } from "@/features/apps/AppDetail.tsx";

describe("GA resilience operability", () => {
  afterEach(() => vi.restoreAllMocks());
  const pool = {
    name: "api", scheme: "http", verdict: "degraded", active: 9, pending: 2, eligible: 1,
    limits: { max_active_requests: 10, max_active_per_backend: 6, max_pending_requests: 3, pending_timeout: "2s", retry_attempts: 2, retry_budget_percent: 10, retry_on: ["http_503", "http_429"], circuit_on: ["http_500", "http_503"], circuit_max_fails: 3, circuit_fail_timeout: "30s", circuit_half_open_probes: 1 },
    retry_budget: { percent: 10, remaining: 0 }, by_state: { available: 1, circuit_open: 1 },
  };
  it("shows effective pressure, circuit state and an exhausted retry budget", async () => {
    const fetch = vi.fn().mockResolvedValue({ok: true, json: () => Promise.resolve([pool])});
    vi.stubGlobal("fetch", fetch);
    render(<AppResilience name="api" />, {wrapper: Wrapper});
    expect(await screen.findByText("9 / 10")).toBeInTheDocument();
    expect(screen.getByText("2 / 3")).toBeInTheDocument();
    expect(screen.getByText("0 remaining (10%)")).toBeInTheDocument();
    expect(screen.getByText("http_503, http_429")).toBeInTheDocument();
    expect(screen.getByText("http_500, http_503")).toBeInTheDocument();
    expect(screen.getByText(/circuit open: 1/)).toBeInTheDocument();
    expect(screen.getByRole("link", {name: "Edit resilience configuration"})).toHaveAttribute("href", "/config");
    expect(fetch).toHaveBeenCalledWith("/api/upstreams/api/resilience", expect.anything());
  });
  it("distinguishes unbounded admission and disabled budgets from unavailable data", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue({ok: true, json: () => Promise.resolve([{...pool, active: 0, pending: 0, limits: {...pool.limits, max_active_requests: 0, max_active_per_backend: 0, max_pending_requests: 0, retry_on: undefined, circuit_on: []}, retry_budget: {percent: 0, remaining: 0}}])}));
    render(<AppResilience name="api" />, {wrapper: Wrapper});
    expect(await screen.findByText("0 / unlimited")).toBeInTheDocument();
    expect(screen.getByText("0 / 0")).toBeInTheDocument();
    expect(screen.getByText("disabled")).toBeInTheDocument();
    expect(screen.getAllByText("none (transport only)")).toHaveLength(2);
    expect(screen.queryByText("Live resilience unavailable")).toBeNull();
  });
  it("shows a probe-ready pool as recovering without counting it as ordinarily eligible", async () => {
    const recovering = {
      ...pool, verdict: "recovering", eligible: 0, probe_eligible: 1, by_state: { circuit_half_open: 1 },
    };
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue({ ok: true, json: () => Promise.resolve([recovering]) }));
    render(<AppResilience name="api" />, { wrapper: Wrapper });
    expect(await screen.findByText("http: recovering")).toBeInTheDocument();
    expect(screen.getByText("Ordinary eligible backends").nextElementSibling).toHaveTextContent(/^0$/);
    expect(screen.getByText("Recovery probe eligible backends").nextElementSibling).toHaveTextContent(/^1$/);
  });
  it("reports a missing live pool without inventing healthy or zero state", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue({ok: true, json: () => Promise.resolve([])}));
    render(<AppResilience name="api" />, {wrapper: Wrapper});
    expect(await screen.findByText("Live resilience unavailable")).toBeInTheDocument();
    expect(screen.queryByText("0 / unlimited")).toBeNull();
  });
  it("reports transport errors as unavailable", async () => {
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new Error("offline")));
    render(<AppResilience name="api" />, {wrapper: Wrapper});
    expect(await screen.findByText("Live resilience unavailable")).toBeInTheDocument();
  });
});

describe("AppsPanel", () => {
  beforeEach(() => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue({
        ok: true,
        json: () =>
          Promise.resolve([
            {
              name: "api",
              strategy: "round_robin",
              backends: [
                { address: "10.0.0.1:80", weight: 1, state: "available", inflight: 2 },
                { address: "10.0.0.2:80", weight: 1, state: "health_unhealthy", inflight: 0 },
              ],
              health_check: true,
              discovery: "consul",
            },
          ]),
      }),
    );
  });
  afterEach(() => vi.restoreAllMocks());

  it("renders pool name and strategy", async () => {
    render(<AppsPanel />, { wrapper: Wrapper });
    expect(await screen.findByText("api")).toBeInTheDocument();
    expect(await screen.findByText("round_robin")).toBeInTheDocument();
  });

  it("shows correct available/total count", async () => {
    render(<AppsPanel />, { wrapper: Wrapper });
    expect(await screen.findByText("1/2 available · 1 out of rotation")).toBeInTheDocument();
  });

  it("does not describe an idle standby as serving capacity during primary saturation", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue({
      ok: true,
      json: () => Promise.resolve([{
        name: "api", strategy: "round_robin", serving_group: "primary", verdict: "down", health_check: false,
        backends: [
          {address: "10.0.0.1:80", weight: 1, state: "at_capacity"},
          {address: "10.0.0.2:80", weight: 1, state: "available", backup: true},
        ],
      }]),
    }));
    render(<AppsPanel />, { wrapper: Wrapper });
    expect(await screen.findByText("Serving group: primary · down")).toBeInTheDocument();
    expect(screen.queryByText(/1\/2 available/)).not.toBeInTheDocument();
  });

  it("shows discovery badge", async () => {
    render(<AppsPanel />, { wrapper: Wrapper });
    expect(await screen.findByText("discovery:consul")).toBeInTheDocument();
  });

  it("marks backend state unknown when no live status is present", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue({
        ok: true,
        json: () =>
          Promise.resolve([
            {
              name: "api",
              strategy: "round_robin",
              backends: [
                { address: "10.0.0.1:80", weight: 1 },
                { address: "10.0.0.2:80", weight: 1 },
              ],
              health_check: false,
            },
          ]),
      }),
    );
    render(<AppsPanel />, { wrapper: Wrapper });
    expect(await screen.findByText("2 backends · state unknown")).toBeInTheDocument();
  });
});

// ── TLSPanel expiry colour logic ──────────────────────────────────────────────

import { TLSPanel } from "@/features/tls/TLSPanel.tsx";
import { Layout } from "@/app/Layout.tsx";

describe("TLSPanel", () => {
  beforeEach(() => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue({
        ok: true,
        json: () =>
          Promise.resolve([
            { server_names: ["example.com"], source: "acme", days_left: 5, not_after: "2026-06-28T00:00:00Z" },
            { server_names: ["other.com"], source: "file", days_left: 90 },
          ]),
      }),
    );
  });
  afterEach(() => vi.restoreAllMocks());

  it("shows expiring soon warning when a cert has <=30 days left", async () => {
    render(<TLSPanel />, { wrapper: Wrapper });
    expect(await screen.findByText(/expiring within 30 days/i)).toBeInTheDocument();
  });

  it("renders both certs", async () => {
    render(<TLSPanel />, { wrapper: Wrapper });
    expect(await screen.findByText("example.com")).toBeInTheDocument();
    expect(await screen.findByText("other.com")).toBeInTheDocument();
  });

  it("shows acme badge", async () => {
    render(<TLSPanel />, { wrapper: Wrapper });
    expect(await screen.findByText("acme")).toBeInTheDocument();
  });

  it("shows the listener, zero-day expiry and safe renewal failure", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((url: string) =>
        Promise.resolve({
          ok: true,
          json: () =>
            Promise.resolve(
              url.includes("/mtls")
                ? { servers: [] }
                : [
                    {
                      listen: ":8443",
                      server_names: ["example.com"],
                      source: "acme",
                      state: "available",
                      days_left: 0,
                      not_after: "2026-06-28T00:00:00Z",
                      error: "DNS-01 renewal failed; check the DNS server",
                      variants: [
                        { algorithm: "ecdsa-p256", state: "available", cleanup_warning: "DNS-01 cleanup pending" },
                        { algorithm: "rsa-2048", state: "failed", error: "DNS update refused" },
                      ],
                    },
                  ],
            ),
        }),
      ),
    );
    render(<TLSPanel />, { wrapper: Wrapper });
    expect(await screen.findByText(":8443")).toBeInTheDocument();
    expect(screen.getByText("available")).toBeInTheDocument();
    expect(screen.getByText("0")).toBeInTheDocument();
    expect(screen.getByText(/DNS-01 renewal failed/)).toBeInTheDocument();
    expect(screen.getByText(/ECDSA P-256: available/)).toBeInTheDocument();
    expect(screen.getByText("DNS-01 cleanup pending", { exact: false })).toBeInTheDocument();
    expect(screen.getByText(/RSA-2048: failed/)).toHaveTextContent("DNS update refused");
  });

  it("distinguishes a pending DNS certificate from a missing expiry", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((url: string) =>
        Promise.resolve({
          ok: true,
          json: () =>
            Promise.resolve(
              url.includes("/mtls")
                ? { servers: [] }
                : [
                    {
                      listen: ":443",
                      server_names: ["example.test"],
                      source: "acme",
                      state: "pending",
                    },
                  ],
            ),
        }),
      ),
    );
    render(<TLSPanel />, { wrapper: Wrapper });
    expect(await screen.findByText("pending")).toBeInTheDocument();
    expect(screen.queryByText("Days left")).not.toBeInTheDocument();
  });

  it("shows DNS issuance and renewal states in the sortable table", async () => {
    localStorage.removeItem("jul_pref:tls_view");
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((url: string) =>
        Promise.resolve({
          ok: true,
          json: () =>
            Promise.resolve(
              url.includes("/mtls")
                ? { servers: [] }
                : [
                    { listen: ":443", server_names: ["pending.test"], source: "acme", state: "pending" },
                    { server_names: ["failed.test"], source: "acme", state: "failed", error: "DNS update refused" },
                    { server_names: ["valid.test"], source: "acme", state: "available", not_after: "2027-01-01", days_left: 90 },
                    { server_names: ["expired.test"], source: "acme", state: "failed", not_after: "2026-01-01", days_left: -1 },
                  ],
            ),
        }),
      ),
    );
    render(<TLSPanel />, { wrapper: Wrapper });
    expect(await screen.findByText("pending.test")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Table" }));
    const table = screen.getByRole("table");
    const row = (name: string) => {
      const result = within(table).getByText(new RegExp(name)).closest("tr");
      if (!result) throw new Error(`Missing row for ${name}`);
      return result;
    };
    expect(within(row("pending.test")).getByText("pending")).toBeInTheDocument();
    expect(within(row("failed.test")).getByText("DNS update refused")).toBeInTheDocument();
    expect(within(row("valid.test")).getByText("ok")).toBeInTheDocument();
    expect(within(row("expired.test")).getByText("expired")).toBeInTheDocument();
    expect(within(table).getAllByRole("row")[1]).toHaveTextContent("expired.test");
    const sort = within(table).getByRole("button", { name: "Sort by days left" });
    fireEvent.click(sort);
    expect(sort.closest("th")).toHaveAttribute("aria-sort", "descending");
    expect(within(table).getAllByRole("row").at(-1)).toHaveTextContent("expired.test");
    fireEvent.click(screen.getByRole("button", { name: "Cards" }));
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
    expect(screen.getByText("pending")).toBeInTheDocument();
  });
});

describe("Console layout scrolling", () => {
  it("keeps page scrolling inside one main region in the top layout", () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue({
        ok: true,
        json: () =>
          Promise.resolve({
            product: "Jul.IA",
            version: "test",
            status: [],
          }),
      }),
    );
    localStorage.setItem("jul_pref:nav_layout", JSON.stringify("top"));
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <Routes>
            <Route element={<Layout />}>
              <Route index element={<div>Overview content</div>} />
            </Route>
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );

    const main = screen.getByRole("main");
    expect(main).toHaveClass("min-h-0", "overflow-auto");
    expect(main.parentElement).toHaveClass("h-screen", "overflow-hidden");
  });
});

// ── SecurityPanel ─────────────────────────────────────────────────────────────

import { SecurityPanel } from "@/features/security/SecurityPanel.tsx";

describe("SecurityPanel", () => {
  beforeEach(() => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue({
        ok: true,
        json: () =>
          Promise.resolve({
            auth_enabled: true,
            client_auth: "require",
            require_cert_count: 2,
            waf_enabled: true,
            waf_mode: "detect",
            waf_locations: 3,
            secret_refs: 2,
          }),
      }),
    );
  });
  afterEach(() => vi.restoreAllMocks());

  it("renders auth enabled", async () => {
    render(<SecurityPanel />, { wrapper: Wrapper });
    expect(await screen.findByText("enabled")).toBeInTheDocument();
  });

  it("renders mTLS mode", async () => {
    render(<SecurityPanel />, { wrapper: Wrapper });
    expect(await screen.findByText("require")).toBeInTheDocument();
  });

  it("renders require cert count", async () => {
    render(<SecurityPanel />, { wrapper: Wrapper });
    expect(await screen.findByText(/2 locations require cert/i)).toBeInTheDocument();
  });

  it("renders WAF mode and location count", async () => {
    render(<SecurityPanel />, { wrapper: Wrapper });
    expect(await screen.findByText("detect")).toBeInTheDocument();
    expect(await screen.findByText(/3 locations/i)).toBeInTheDocument();
  });

  it("renders secret reference count", async () => {
    render(<SecurityPanel />, { wrapper: Wrapper });
    expect(await screen.findByText(/2 references/i)).toBeInTheDocument();
  });
});

describe("SecurityPanel per-location WAF disclosure", () => {
  afterEach(() => vi.restoreAllMocks());

  function stubSecurity(payload: Record<string, unknown>) {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue({
        ok: true,
        json: () => Promise.resolve(payload),
      }),
    );
  }

  it("lists per-location overrides and labels the global edit truthfully", async () => {
    stubSecurity({
      auth_enabled: false,
      require_cert_count: 0,
      waf_enabled: true,
      waf_mode: "block",
      waf_locations: 2,
      waf_block_locs: 2,
      secret_refs: 0,
      location_wafs: [
        { listen: ":8080", path: "/admin", enabled: true, mode: "block", crs_enabled: true },
        { listen: ":8080", path: "/public", enabled: false },
      ],
    });
    render(<SecurityPanel />, { wrapper: Wrapper });
    // The override rows are shown so the operator sees routes run their own policy.
    expect(await screen.findByText(/:8080 \/admin — block, CRS/)).toBeInTheDocument();
    expect(await screen.findByText(/:8080 \/public — disabled/)).toBeInTheDocument();
    // The disclosure makes clear editing changes only the global policy, and the
    // button is relabelled accordingly so it is not mistaken for a per-route edit.
    expect(await screen.findByText(/2 locations override the global policy/i)).toBeInTheDocument();
    expect(await screen.findByRole("button", { name: "Edit global" })).toBeInTheDocument();
  });

  it("does not show the disclosure when no per-location overrides exist", async () => {
    stubSecurity({
      auth_enabled: false,
      require_cert_count: 0,
      waf_enabled: true,
      waf_mode: "block",
      waf_locations: 1,
      waf_block_locs: 1,
      secret_refs: 0,
    });
    render(<SecurityPanel />, { wrapper: Wrapper });
    // The plain "Edit" label confirms the global-only path; no override notice.
    expect(await screen.findByRole("button", { name: "Edit" })).toBeInTheDocument();
    expect(screen.queryByText(/override the global policy/i)).not.toBeInTheDocument();
  });
});

describe("SecurityPanel per-location WAF editor", () => {
  afterEach(() => vi.restoreAllMocks());

  const override = {
    listen: ":8080",
    path: "/admin",
    match_type: "prefix",
    server_names: [],
    enabled: true,
    mode: "block",
    crs_enabled: true,
  };

  // stubSecurityAndPatch routes the security GET to a projection carrying one
  // per-location override, and captures the body of the ordered batch preview
  // so a test can assert the exact structured op the editor dispatched.
  function stubSecurityAndPatch(onPatch: (body: string) => void) {
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string, init?: RequestInit) => {
        if (url === "/api/config/patch/preview") {
          const requestBody = init?.body;
          if (typeof requestBody !== "string") {
            throw new Error("expected string request body");
          }
          onPatch(requestBody);
          return Promise.resolve({
            ok: true,
            json: () =>
              Promise.resolve({
                ok: true,
                summary: "ok",
                operation_summaries: [{ op_index: 0, op: "location_waf_set", summary: "ok" }],
                diff: { summary: "1 change" },
                base_version: "v1",
                valid: true,
                validation_errors: [],
                lifecycle: {
                  changes: [],
                  can_apply_hot: true,
                  can_stage_restart: true,
                  hot_paths: [],
                  restart_required_paths: [],
                  new_listener_only_paths: [],
                  ignored_deprecated_paths: [],
                  validation_rejected_paths: [],
                  pending_subsystems: [],
                },
              }),
          });
        }
        return Promise.resolve({
          ok: true,
          json: () =>
            Promise.resolve({
              auth_enabled: false,
              require_cert_count: 0,
              waf_enabled: true,
              waf_mode: "block",
              waf_locations: 1,
              waf_block_locs: 1,
              secret_refs: 0,
              location_wafs: [override],
            }),
        });
      }),
    );
  }

  it("opens the editor seeded from the override and saves a location_waf_set", async () => {
    let body = "";
    stubSecurityAndPatch((b) => {
      body = b;
    });
    render(<SecurityPanel />, { wrapper: Wrapper });

    // The per-location row carries its own Edit button (the global one is
    // relabelled "Edit global" while overrides exist), so "Edit" resolves to the
    // single override row.
    fireEvent.click(await screen.findByRole("button", { name: "Edit" }));

    // The drawer identifies the exact route it targets.
    expect(await screen.findByText(/Override for :8080 \/admin/)).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /Review lifecycle and diff/ }));

    await waitFor(() => {
      expect(body).not.toBe("");
    });
    // The seeded values round-trip into a structured set op on the right target.
    expect((JSON.parse(body) as { ops: ConfigPatch[] }).ops[0]).toMatchObject({
      op: "location_waf_set",
      listen: ":8080",
      path: "/admin",
      match_type: "prefix",
      waf: { enabled: true, mode: "block", crs_enabled: true },
    });
  });

  it("clears the override with a location_waf_clear op", async () => {
    let body = "";
    stubSecurityAndPatch((b) => {
      body = b;
    });
    render(<SecurityPanel />, { wrapper: Wrapper });

    fireEvent.click(await screen.findByRole("button", { name: "Edit" }));
    fireEvent.click(await screen.findByRole("button", { name: "Clear override" }));

    await waitFor(() => {
      expect(body).not.toBe("");
    });
    expect((JSON.parse(body) as { ops: ConfigPatch[] }).ops[0]).toMatchObject({
      op: "location_waf_clear",
      listen: ":8080",
      path: "/admin",
    });
  });
});

// ── RouteDetail per-location WAF ───────────────────────────────────────────────

import { RouteDetail } from "@/features/routes/RouteDetail.tsx";
import type { RouteProjection, LocationProjection } from "@/api/client.ts";

describe("RouteDetail per-location WAF", () => {
  afterEach(() => vi.restoreAllMocks());

  const route: RouteProjection = {
    listen: ":8080",
    server_names: [],
    http3: false,
    h2c: false,
    locations: [],
  };

  function loc(over?: LocationProjection["waf"]): LocationProjection {
    return {
      index: 0,
      match: "/admin",
      type: "prefix",
      action: "deny",
      auth: false,
      cache: false,
      compression: false,
      rate_limit: false,
      secure: false,
      require_client_cert: false,
      waf: over,
    };
  }

  // stubPatch captures the body of the ordered batch preview the editor fires.
  function stubPatch(onPatch: (body: string) => void) {
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string, init?: RequestInit) => {
        if (url !== "/api/config/patch/preview") {
          if (url === "/api/config/pending-restart") {
  return Promise.resolve(
    new Response(JSON.stringify({ pending: false }), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    }),
  );
}
throw new Error(`unexpected fetch: ${url}`);
        }
        const requestBody = init?.body;
        if (typeof requestBody !== "string") {
          throw new Error("expected string request body");
        }
        onPatch(requestBody);
        return Promise.resolve({
          ok: true,
          json: () =>
            Promise.resolve({
              ok: true,
              summary: "ok",
              operation_summaries: [{ op_index: 0, op: "route edit", summary: "ok" }],
              diff: { summary: "1 change" },
              base_version: "v1",
              valid: true,
              validation_errors: [],
              lifecycle: {
                changes: [],
                can_apply_hot: true,
                can_stage_restart: true,
                hot_paths: [],
                restart_required_paths: [],
                new_listener_only_paths: [],
                ignored_deprecated_paths: [],
                validation_rejected_paths: [],
                pending_subsystems: [],
              },
            }),
        });
      }),
    );
  }

  it("offers to add an override on an inheriting route and seeds detect defaults", async () => {
    let body = "";
    stubPatch((b) => {
      body = b;
    });
    render(<RouteDetail route={route} loc={loc()} onClose={vi.fn()} onEdit={vi.fn()} />, {
      wrapper: Wrapper,
    });

    // An inheriting location offers "Add"; opening it shows the create copy and
    // hides the clear action (nothing to clear yet).
    fireEvent.click(screen.getByRole("button", { name: /Add WAF override/ }));
    expect(await screen.findByText("Add per-location WAF")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Clear override" })).not.toBeInTheDocument();

    // The detect-first default seeds an enabled override with no rules, which is
    // invalid (it would inspect nothing), so the save stays blocked until rules
    // are supplied — enabling the CRS unblocks it.
    expect(screen.getByRole("button", { name: /Review lifecycle and diff/ })).toBeDisabled();
    fireEvent.click(screen.getByRole("checkbox", { name: /Core Rule Set/ }));

    fireEvent.click(screen.getByRole("button", { name: /Review lifecycle and diff/ }));
    await waitFor(() => {
      expect(body).not.toBe("");
    });
    expect((JSON.parse(body) as { ops: ConfigPatch[] }).ops[0]).toMatchObject({
      op: "location_waf_set",
      listen: ":8080",
      path: "/admin",
      match_type: "prefix",
      waf: { enabled: true, mode: "detect", crs_enabled: true },
    });
  });

  it("offers to edit an existing override seeded from its state", async () => {
    stubPatch(() => {
      /* not exercised here */
    });
    render(
      <RouteDetail
        route={route}
        loc={loc({ enabled: true, mode: "block", crs_enabled: true })}
        onClose={vi.fn()}
        onEdit={vi.fn()}
      />,
      { wrapper: Wrapper },
    );

    // An override present ⇒ the button says "Edit" and the editor exposes Clear.
    fireEvent.click(screen.getByRole("button", { name: /Edit WAF override/ }));
    expect(await screen.findByText("Edit per-location WAF")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Clear override" })).toBeInTheDocument();
  });
});

// ── RouteDetail server-scope protocol toggles ──────────────────────────────────

describe("RouteDetail server toggles", () => {
  afterEach(() => vi.restoreAllMocks());

  function loc(): LocationProjection {
    return {
      index: 0,
      match: "/",
      type: "prefix",
      action: "proxy",
      auth: false,
      cache: false,
      compression: false,
      rate_limit: false,
      secure: false,
      require_client_cert: false,
    };
  }

  function stubPatch(onPatch: (body: string) => void) {
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string, init?: RequestInit) => {
        if (url !== "/api/config/patch/preview") {
          if (url === "/api/config/pending-restart") {
  return Promise.resolve(
    new Response(JSON.stringify({ pending: false }), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    }),
  );
}
throw new Error(`unexpected fetch: ${url}`);
        }
        const requestBody = init?.body;
        if (typeof requestBody !== "string") {
          throw new Error("expected string request body");
        }
        onPatch(requestBody);
        return Promise.resolve({
          ok: true,
          json: () =>
            Promise.resolve({
              ok: true,
              summary: "ok",
              operation_summaries: [{ op_index: 0, op: "route edit", summary: "ok" }],
              diff: { summary: "1 change" },
              base_version: "v1",
              valid: true,
              validation_errors: [],
              lifecycle: {
                changes: [],
                can_apply_hot: true,
                can_stage_restart: true,
                hot_paths: [],
                restart_required_paths: [],
                new_listener_only_paths: [],
                ignored_deprecated_paths: [],
                validation_rejected_paths: [],
                pending_subsystems: [],
              },
            }),
        });
      }),
    );
  }

  it("enables h2c on a plaintext listener and disables the HTTP/3 toggle", async () => {
    let body = "";
    stubPatch((b) => {
      body = b;
    });
    const route: RouteProjection = {
      listen: ":8080",
      server_names: [],
      http3: false,
      h2c: false,
      locations: [],
    };
    render(<RouteDetail route={route} loc={loc()} onClose={vi.fn()} onEdit={vi.fn()} />, {
      wrapper: Wrapper,
    });

    // Plaintext listener ⇒ h2c is offered, HTTP/3 is gated behind TLS.
    expect(screen.getByRole("button", { name: /Enable HTTP\/3/ })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: /Enable h2c/ }));
    await waitFor(() => {
      expect(body).not.toBe("");
    });
    expect((JSON.parse(body) as { ops: ConfigPatch[] }).ops[0]).toMatchObject({
      op: "server_toggle_h2c",
      listen: ":8080",
      enabled: true,
    });
  });

  it("enables HTTP/3 on a TLS listener and disables the h2c toggle", async () => {
    let body = "";
    stubPatch((b) => {
      body = b;
    });
    const route: RouteProjection = {
      listen: ":443",
      server_names: [],
      tls: { enabled: true, acme: false },
      http3: false,
      h2c: false,
      locations: [],
    };
    render(<RouteDetail route={route} loc={loc()} onClose={vi.fn()} onEdit={vi.fn()} />, {
      wrapper: Wrapper,
    });

    // TLS listener ⇒ HTTP/3 is offered, h2c does not apply.
    expect(screen.getByRole("button", { name: /Enable h2c/ })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: /Enable HTTP\/3/ }));
    await waitFor(() => {
      expect(body).not.toBe("");
    });
    expect((JSON.parse(body) as { ops: ConfigPatch[] }).ops[0]).toMatchObject({
      op: "server_toggle_http3",
      listen: ":443",
      enabled: true,
    });
  });
});

// ── RouteDetail generated TOML: rate_limit projection ──────────────────────────

describe("RouteDetail rate_limit generated TOML", () => {
  afterEach(() => vi.restoreAllMocks());

  const route: RouteProjection = {
    listen: ":8080",
    server_names: [],
    http3: false,
    h2c: false,
    locations: [],
  };

  function rlLoc(detail: LocationProjection["rate_limit_detail"]): LocationProjection {
    return {
      index: 0,
      match: "/api",
      type: "prefix",
      action: "proxy",
      target: "http://app",
      auth: false,
      cache: false,
      compression: false,
      rate_limit: true,
      rate_limit_detail: detail,
      secure: false,
      require_client_cert: false,
    };
  }

  it("emits only the fields the detail carries and never literal undefined", () => {
    render(
      <RouteDetail route={route} loc={rlLoc({ enabled: true, rate: 10 })} onClose={vi.fn()} onEdit={vi.fn()} />,
      { wrapper: Wrapper },
    );
    const toml = screen.getByText(/\[\[servers\]\]/);
    expect(toml).toHaveTextContent("rate_limit = { enabled = true, rate = 10 }");
    expect(toml).not.toHaveTextContent("undefined");
    expect(toml).not.toHaveTextContent("burst");
    expect(toml).not.toHaveTextContent("key");
  });

  it("emits every field when all are present", () => {
    render(
      <RouteDetail
        route={route}
        loc={rlLoc({ enabled: true, rate: 100, burst: 200, key: "ip" })}
        onClose={vi.fn()}
        onEdit={vi.fn()}
      />,
      { wrapper: Wrapper },
    );
    const toml = screen.getByText(/\[\[servers\]\]/);
    expect(toml).toHaveTextContent('rate_limit = { enabled = true, rate = 100, burst = 200, key = "ip" }');
  });

  it("falls back to enabled-only when no detail is present", () => {
    render(
      <RouteDetail route={route} loc={rlLoc(undefined)} onClose={vi.fn()} onEdit={vi.fn()} />,
      { wrapper: Wrapper },
    );
    const toml = screen.getByText(/\[\[servers\]\]/);
    expect(toml).toHaveTextContent("rate_limit = { enabled = true }");
    expect(toml).not.toHaveTextContent("undefined");
  });
});
