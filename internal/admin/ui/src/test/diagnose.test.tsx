/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import { DiagnosePanel } from "@/features/operations/DiagnosePanel.tsx";
import { diagnosticTools } from "@/features/operations/diagnosticCatalog.ts";
import { OperationsPanel } from "@/features/operations/OperationsPanel.tsx";
import { DiagnosisHandoffProvider } from "@/features/operations/DiagnosisHandoffProvider.tsx";
import { findingContextForAskJul } from "@/features/operations/diagnosisHandoff.ts";
import { PermissionContext } from "@/auth/usePermission.ts";
import { authToken, type Identity } from "@/api/client.ts";
import type { Diagnosis } from "@/api/diagnosis.ts";
import { RouteCorrectionProposalSchema } from "@/api/routeCorrectionProposal.ts";
import { takePendingDraft } from "@/lib/configDraftHandoff.ts";

function finding(): Diagnosis {
  return {
    schema: "jul.diagnosis.v1",
    code: "evidence.target_unattributed",
    conclusion: "unknown",
    summary: "Jul answered 200; the access log names no upstream.",
    scope: { method: "GET", host: "127.0.0.1", path: "/api/", request_id: "diag-s1" },
    simulation: { intent: "differs" },
    attribution: "unattributed",
    target: { kind: "serving", serving_version: "ev1:abc", boot_id: "boot-1" },
    evidence: [
      {
        type: "simulated",
        source: "router.explain",
        against: "serving",
        selected: {
          listen: "127.0.0.1:18081",
          match_type: "exact",
          match: "/api/",
          action: "proxy",
          target: "http://127.0.0.1:18082",
        },
      },
      {
        type: "observed",
        source: "access_log.tail",
        method: "GET",
        host: "127.0.0.1",
        path: "/api/",
        status: 502,
        upstream_reason: "upstream_connect_failed",
        time: "2026-12-13T20:00:00Z",
      },
      { type: "unavailable", source: "access_log.tail", detail: "tail evicted older records" },
    ],
    limitations: ["The access-log tail records no upstream identity."],
    freshness: { observed_at: "2026-12-13T20:00:01Z", state: "current" },
    provenance: {
      producer: "jul",
      evidence_reads: 2,
      records_read: 3,
      bytes_read: 900,
      duration_ms: 1,
      provider: "not_used",
    },
    next_check: {
      confirm: "Search the upstream's own log for request ID diag-s1.",
      request: "curl -H 'X-Request-ID: diag-1' http://127.0.0.1:18081/api/",
      jul: [
        {
          cli: "jul status --json",
          api: "GET /api/v1/status",
          permission: "status:read",
          purpose: "compare serving_version and boot_id",
        },
      ],
      docs: "docs/ask-jul.md#diagnose-a-request",
    },
  };
}

function s1Finding(): Diagnosis {
  const d = finding();
  d.code = "route.unexpected_selection";
  d.conclusion = "likely";
  d.scope = {
    method: "GET",
    host: "127.0.0.1:18081",
    path: "/api/",
    listen: "127.0.0.1:18081",
    request_id: "diag-s1",
    intended_target: "http://127.0.0.1:18083",
  };
  d.simulation = { intent: "differs" };
  d.attribution = "observed";
  d.target = { kind: "serving", serving_version: "ev1:abc", boot_id: "boot-1", generation: 3 };
  d.evidence = [
    {
      type: "simulated",
      source: "router.explain",
      against: "serving",
      selected: {
        listen: "127.0.0.1:18081",
        match_type: "exact",
        match: "/api/",
        action: "proxy",
        target: "http://127.0.0.1:18082",
      },
    },
    {
      type: "observed",
      source: "access_log.tail",
      fact: "outcome",
      method: "GET",
      host: "127.0.0.1",
      path: "/api/",
      status: 200,
      generation: 3,
      attempts_total: 1,
      attempts_truncated: false,
    },
    {
      type: "observed",
      source: "access_log.tail",
      fact: "attempt",
      attempt: { n: 1, backend: "127.0.0.1:18082", outcome: "response", status: 200 },
    },
    {
      type: "observed",
      source: "access_log.tail",
      fact: "responder",
      responder: "127.0.0.1:18082",
    },
  ];
  d.freshness = { observed_at: "2026-12-13T20:00:01Z", state: "current" };
  return d;
}

function cacheFinding(): Diagnosis {
  const d = finding();
  d.code = "cache.bypass_observed";
  d.conclusion = "likely";
  d.summary = "The newest cache decision for this path is cookie_bypass (bypass stage).";
  d.scope = { method: "GET", host: "127.0.0.1:18081", path: "/api/", question: "cache" };
  d.simulation = { intent: "unknown" };
  d.attribution = "unknown";
  d.evidence = [
    ...d.evidence.slice(0, 1),
    {
      type: "simulated",
      source: "cache.policy",
      against: "serving",
      cache_policy: {
        enabled: true,
        route: true,
        action_cacheable: true,
        method_cacheable: true,
        cookie_bypass: true,
        decision_samples: true,
      },
    },
    {
      type: "observed",
      source: "cache.decisions",
      fact: "decision",
      host: "127.0.0.1:18081",
      path: "/api/",
      time: "2026-12-13T20:00:00Z",
      decision: { reason: "cookie_bypass", stage: "bypass", has_query: true, for_request: true },
    },
    {
      type: "observed",
      source: "cache.decisions",
      fact: "decision",
      host: "127.0.0.1:18081",
      path: "/api/",
      decision: {
        reason: "response_stored",
        stage: "publication",
        for_request: true,
        background: true,
      },
    },
    {
      type: "observed",
      source: "cache.decisions",
      fact: "decision",
      host: "127.0.0.1:18081",
      path: "/api/",
      decision: { reason: "response_stored", stage: "publication", background: true },
    },
  ];
  d.limitations = ["Cache decisions are sampled per host and path for 60 seconds."];
  d.next_check = {
    confirm: "Inspect the route's cache_policy.bypass_cookies.",
    jul: [
      {
        cli: "jul cache inspect --host 127.0.0.1:18081 --prefix /api/ --json",
        api: "POST /api/v1/cache/inspect",
        permission: "cache:inspect",
        purpose: "read the sampled decisions",
      },
    ],
    docs: "docs/cache.md#diagnose-a-cache-outcome",
  };
  return d;
}

function diskFinding(): Diagnosis {
  const d = finding();
  d.code = "config.file_active_divergence";
  d.conclusion = "observed";
  d.summary = "The configured source and serving snapshot select different routes.";
  d.scope = {
    question: "disk",
    method: "GET",
    scheme: "http",
    host: "127.0.0.1:18081",
    path: "/api/",
  };
  d.target = {
    kind: "serving",
    serving_version: "ev1:disk-target",
    boot_id: "boot-disk",
    generation: 7,
  };
  d.evidence = [];
  d.disk = {
    relation: "route_divergent",
    source: "saved_configuration",
    config_authority: "managed",
    source_version: "base:source",
    serving_base_version: "base:serving",
    source_state: "selected",
    serving_state: "selected",
    source_selection: {
      listen: "127.0.0.1:18081",
      match_type: "prefix",
      match: "/api/",
      action: "proxy",
      upstream: "api",
    },
    serving_selection: {
      listen: "127.0.0.1:18081",
      match_type: "exact",
      match: "/api/",
      action: "proxy",
      upstream: "portal",
    },
  };
  return d;
}

function routeProposal(action: "review" | "export" = "review") {
  return {
    schema: "jul.route-correction-proposal.v1",
    action,
    state: action === "export" ? "exported" : "reviewed",
    finding_code: "route.unexpected_selection",
    request_id: "diag-s1",
    target: { kind: "serving", serving_version: "ev1:abc", boot_id: "boot-1", generation: 3 },
    authority: {
      config_authority: "file_owned",
      config_authority_source: "file",
      drift: false,
    },
    base_version: "base-123",
    ...(action === "export"
      ? {
          operation: {
            op: "location_remove",
            listen: "127.0.0.1:18081",
            server_names: [],
            match_type: "exact",
            path: "/api/",
          },
        }
      : {}),
    assessment: {
      ok: true,
      summary: "The S1 route can be removed without validation errors.",
      operation_summaries: [],
      base_version: "base-123",
      valid: true,
      diff: {
        summary: "1 route removal; 65 value-free lifecycle projections.",
        removals: [{ kind: "location", name: "127.0.0.1:18081 exact /api/" }],
        modifications: Array.from({ length: 65 }, (_, i) => ({
          kind: "lifecycle",
          name: `servers.*.locations.*.projection_${String(i)}`,
          before: "",
          after: "",
        })),
      },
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
    },
    handoff:
      "This proposal is review-only and must be applied through a separate approved workflow.",
  };
}

const realFetch = globalThis.fetch;
beforeEach(() => {
  authToken.set("diagnose-test-token");
});
afterEach(() => {
  cleanup();
  globalThis.fetch = realFetch;
  authToken.clear();
  vi.restoreAllMocks();
});
function json(value: unknown, status = 200) {
  return new Response(JSON.stringify(value), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function requestPath(input: RequestInfo | URL): string {
  if (typeof input === "string") return input;
  if (input instanceof URL) return input.href;
  return input.url;
}

function requestBody(init?: RequestInit): Record<string, unknown> {
  if (typeof init?.body !== "string") throw new Error("expected JSON request body");
  return JSON.parse(init.body) as Record<string, unknown>;
}

function renderDiagnosePanel() {
  const result = render(
    <MemoryRouter>
      <DiagnosisHandoffProvider>
        <DiagnosePanel />
      </DiagnosisHandoffProvider>
    </MemoryRouter>,
  );
  selectDiagnostic("Which route and upstream handled it?");
  return result;
}

function selectDiagnostic(question: string) {
  const tool = diagnosticTools.find((item) => item.aliases.includes(question));
  if (!tool) throw new Error(`Unknown diagnostic: ${question}`);
  const change = screen.queryByRole("button", { name: "Change diagnostic" });
  if (change) fireEvent.click(change);
  fireEvent.change(screen.getByRole("combobox", { name: "Find a diagnostic" }), {
    target: { value: tool.label },
  });
  fireEvent.click(screen.getByRole("option", { name: new RegExp(`^${tool.label}`) }));
}

describe("diagnose panel", () => {
  it.each(diagnosticTools)("opens $label directly from expanded autocomplete without submitting", (tool) => {
    const send = vi.fn();
    globalThis.fetch = send;
    renderDiagnosePanel();
    const formFields = {
      route: "Intended target (optional)",
      triage: "Triage scope",
      lifecycle: "Request ID (X-Request-ID)",
      auth: "Stable authentication route ID",
      traffic: "Request ID (X-Request-ID)",
      pacing_pool: "Pacing pool",
      waf: "WAF event ID",
      waf_verify: "Signed WAF review JSON",
      upstream: "Upstream pool",
      discovery: "Upstream pool",
      cache: "Host (with port when not 80/443)",
      admission: "Configured listener address",
      http3: "Serving host (optional)",
      tls: "TLS server name (SNI)",
      backend_tls: "Backend TLS route ID",
      pressure: "Expected boot_id (optional)",
      grpc: "Request ID (X-Request-ID)",
      grpc_stream: "Jul-Stream-Reference",
      stream: "L4 transport",
      reload: "Exact managed apply ID",
      change: "Stable affected route ID",
      disk: "Expected serving_version (optional)",
    };
    fireEvent.click(screen.getByRole("button", { name: "Change diagnostic" }));
    const search = screen.getByRole("combobox", { name: "Find a diagnostic" });
    fireEvent.change(search, { target: { value: "" } });
    fireEvent.change(search, { target: { value: "e" } });
    fireEvent.click(screen.getByRole("button", { name: "Show all matching tools" }));
    fireEvent.click(screen.getByRole("option", { name: new RegExp(`^${tool.label}`) }));
    expect(screen.getByRole("heading", { name: tool.label })).toBeVisible();
    expect(screen.getByLabelText(formFields[tool.id], { exact: true })).toBeVisible();
    expect(send).not.toHaveBeenCalled();
  });

  it("preserves the form and finding when the picker is closed or the same tool is selected", async () => {
    globalThis.fetch = vi.fn(() => Promise.resolve(json(finding())));
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), { target: { value: "example.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    await screen.findByLabelText("Diagnosis finding");
    const toolbar = screen.getByRole("heading", { name: "Diagnose" }).parentElement;
    const change = within(toolbar as HTMLElement).getByRole("button", {
      name: "Change diagnostic",
    });
    expect(change.querySelector("svg")).not.toBeNull();
    fireEvent.click(change);
    const close = within(toolbar as HTMLElement).getByRole("button", { name: "Close picker" });
    expect(close.querySelector("svg")).not.toBeNull();
    fireEvent.click(close);
    expect(screen.getByLabelText("Host (with port when not 80/443)")).toHaveValue("example.test");
    expect(screen.getByLabelText("Diagnosis finding")).toBeVisible();
    selectDiagnostic("Which route and upstream handled it?");
    expect(screen.getByLabelText("Diagnosis finding")).toBeVisible();
  });

  it("diagnoses the linked pool without a request ID or Ask handoff", async () => {
    const time = "2026-12-13T19:00:07Z";
    const send = vi.spyOn(globalThis, "fetch").mockImplementation((_input, init) => {
      expect(requestBody(init)).toEqual({ question: "pacing_pool", pool: "media", pacing_direction: "upload" });
      return Promise.resolve(json({
        ...finding(),
        code: "pacing.pool_observed",
        scope: { question: "pacing_pool", pool: "media", pacing_direction: "upload", method: "", host: "", path: "" },
        evidence: [{ type: "observed", source: "pacing.runtime", fact: "pool_sample", time,
          pacing_pool: {
            direction: "upload", pool: "media", lend_unused_capacity: true,
            reserved_rate_bytes_per_second: 6000, reserved_demand_ready_events: 1,
            share_reduction_freshness: "current", share_reduction_window_seconds: 30,
            shared_rate_reduction_bytes_per_second: 6000, last_share_reduction_at: time,
          },
        }],
      }));
    });
    render(
      <MemoryRouter initialEntries={["/operations/diagnose?pacing_pool=media&pacing_direction=upload"]}>
        <DiagnosisHandoffProvider><DiagnosePanel /></DiagnosisHandoffProvider>
      </MemoryRouter>,
    );
    expect(screen.getByRole("heading", { name: "Pacing pool activity" })).toBeVisible();
    expect(screen.getByLabelText("Pacing pool")).toHaveValue("media");
    expect(screen.getByLabelText("Pacing direction")).toHaveValue("upload");
    expect(send).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    expect(await screen.findByText(/shared scheduler rate fell by 6000 B\/s/)).toBeVisible();
    expect(screen.getByRole("status")).toHaveTextContent("Pool diagnosis ready.");
    expect(screen.queryByRole("button", { name: /Open Ask Jul/ })).toBeNull();
  });

  it("discards a late finding after selecting a different tool", async () => {
    let finish: ((response: Response) => void) | undefined;
    globalThis.fetch = vi.fn(() => new Promise<Response>((resolve) => { finish = resolve; }));
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), { target: { value: "example.test" } });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    selectDiagnostic("Which scope is affected without a request ID?");
    await act(async () => { finish?.(json(finding())); await Promise.resolve(); });
    expect(screen.getByRole("heading", { name: "Find the affected scope" })).toBeVisible();
    expect(screen.queryByLabelText("Diagnosis finding")).not.toBeInTheDocument();
    expect(screen.queryByText("Diagnosing…")).not.toBeInTheDocument();
  });

  it("discovers a native route and keeps exact old stream progress separate from current recovery", async () => {
    const scope = { transport: "grpc", listen: "127.0.0.1:18081", route_id: "rpc", pool: "origins", pool_scheme: "http", match: "/diagnose.Echo/Bidi",
      pool_state: { members: 1, active: 2, pending: 0, cap: 3 } } as const;
    const row = { transport: "grpc", phase: "active", freshness: "superseded", activation: 6, stage: "upstream_headers",
      dispatched: true, count: 1, up: 2, down: 1, reused: 0 } as const;
    const ref = "gs_0123456789abcdef_1";
    vi.spyOn(globalThis, "fetch").mockImplementation((_input, init) => {
      const body = requestBody(init);
      const exact = body.stream_ref === ref;
      expect(body).toEqual(exact ? {
        question: "grpc_stream", listen: scope.listen, route_id: "rpc", pool: "origins", pool_scheme: "http", stream_ref: ref,
      } : { question: "grpc_stream" });
      const d: Diagnosis = {
        ...finding(),
        code: exact ? "evidence.stale_generation" : "stream.quiet",
        summary: exact ? "This call does not verify recovery." : "No retained observations match this scope.",
        scope: { method: "", host: "", path: "", question: "grpc_stream" },
        evidence: [],
        long_lived: {
          owner: "native_grpc_proxy", state: exact ? "superseded" : "quiet", activation: 7,
          active_capacity: 256, recent_capacity: 256, window_seconds: 60, active_omitted: 0,
          recent_ring_wrapped: false, scope_limit_reached: false, installed: [scope], population: exact ? [{ ...row, scope }] : [],
          ...(exact ? { exact: { ...row, scope, reference: ref, backend: "member:123", started_at: "2026-12-13T19:00:00Z",
            input_eof: false, upstream_headers: true, timeout_advertised: true } } : {}),
        },
      };
      return Promise.resolve(json(d));
    });
    renderDiagnosePanel();
    selectDiagnostic("What is happening to native gRPC streams?");
    const run = screen.getByRole("button", { name: /^Diagnose$/ });
    fireEvent.click(run);
    fireEvent.click(await screen.findByRole("button", { name: "Select origins" }));
    expect(screen.getByLabelText("Native route ID")).toHaveValue("rpc");
    fireEvent.change(screen.getByLabelText("Jul-Stream-Reference"), { target: { value: ref } });
    fireEvent.click(run);
    await screen.findByText("This call does not verify recovery.");
    const evidence = within(screen.getByRole("region", { name: "Native stream evidence" }));
    expect(evidence.getByLabelText("Exact native gRPC call")).toHaveTextContent("superseded active activation=6");
    expect(evidence.getByLabelText("Exact native gRPC call")).toHaveTextContent("timeout advertised=true");
    expect(screen.queryByRole("button", { name: /Review correction|Open Ask Jul/ })).toBeNull();
  });

  it("renders L4 occupancy and a native datagram cap drop without implying dispatch", async () => {
    const fetch = vi.spyOn(globalThis, "fetch").mockImplementation((_input, init) => {
      expect(requestBody(init)).toEqual({ question: "stream", transport: "udp", listen: "127.0.0.1:5353",
        ...(fetch.mock.calls.length === 2 ? { pool: "edge:read" } : {}) });
      const d: Diagnosis = {
        ...finding(), scope: { method: "", host: "", path: "", question: "stream", transport: "udp" }, evidence: [],
        long_lived: {
          owner: "l4_stream_server", state: "observed", activation: 3, active_capacity: 256, recent_capacity: 256,
          window_seconds: 60, active_omitted: 0, recent_ring_wrapped: false, scope_limit_reached: false,
          installed: [{ transport: "udp", listen: "127.0.0.1:5353", pool: "edge:read", occupancy: { active: 1, pending: 0, cap: 1 } }],
          population: [{ scope: { transport: "udp", listen: "127.0.0.1:5353" },
            transport: "udp", phase: "terminal", freshness: "current", activation: 3, stage: "session_admission",
            outcome: "datagram_dropped_at_active_cap", dispatched: false, count: 1, up: 0, down: 0, reused: 0 },
          { scope: { transport: "udp", listen: "127.0.0.1:5353" },
            transport: "udp", phase: "active", freshness: "superseded", activation: 2, stage: "session_installed",
            dispatched: true, count: 1, up: 1, down: 1, reused: 0, dial_attempts: 2, dial_failures: 1,
            last_dial_failure: "connection_refused", decision_provenance: "unknown" }],
        },
      };
      return Promise.resolve(json(d));
    });
    renderDiagnosePanel();
    selectDiagnostic("What is happening to TCP or UDP traffic?");
    fireEvent.change(screen.getByLabelText("L4 transport"), { target: { value: "udp" } });
    fireEvent.change(screen.getByLabelText("Native listener"), { target: { value: "127.0.0.1:5353" } });
    expect(screen.queryByLabelText("Jul-Stream-Reference")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /^Diagnose$/ }));
    const evidence = await screen.findByRole("region", { name: "Native stream evidence" });
    expect(evidence).toHaveTextContent("listener active=1 pending=0 cap=1");
    expect(evidence).toHaveTextContent("datagram_dropped_at_active_cap; dispatch=false");
    expect(evidence).toHaveTextContent("dial attempts=2 failures=1; last dial failure=connection_refused; pool decision provenance=unknown");
    expect(within(evidence).getByLabelText("Retained native population")).toHaveTextContent("listener=127.0.0.1:5353");
    fireEvent.click(within(evidence).getByRole("button", { name: "Select edge:read" }));
    fireEvent.click(screen.getByRole("button", { name: /^Diagnose$/ }));
    expect(await screen.findByRole("region", { name: "Native stream evidence" })).toHaveTextContent("pool=edge:read");
    expect(fetch).toHaveBeenCalledTimes(2);
  });

  it("reads a stable route auth window without requesting or proposing a transaction", async () => {
    const d: Diagnosis = {
      ...finding(),
      code: "auth.decisions_observed",
      scope: { question: "auth", route_id: "catalog", method: "", host: "", path: "" },
      evidence: [],
      auth: {
        owner: "auth.route", state: "observed", activation_id: 7, retention_seconds: 60,
        listener: "127.0.0.1:18081", egress_policy: "enforced", egress_generation: 4,
        window_start: "2026-12-13T19:00:00Z", window_end: "2026-12-13T19:00:04Z",
        checks: [{ stage: "cidr", state: "observed", outcomes: [{ reason: "cidr_denied", count: 3 }] },
          { stage: "forward_auth", state: "not_observed", outcomes: [] }],
      },
    };
    d.next_check.jul = [{ api: "GET /api/security", permission: "status:read", purpose: "Review security." }];
    vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      expect(requestPath(input)).toContain("/v1/diagnose");
      expect(requestBody(init)).toEqual({ question: "auth", route_id: "catalog" });
      return Promise.resolve(json(d));
    });
    renderDiagnosePanel();
    selectDiagnostic("Why is this route rejecting authentication?");
    const run = screen.getByRole<HTMLButtonElement>("button", { name: /^Diagnose$/ });
    expect(run.disabled).toBe(true);
    fireEvent.change(screen.getByLabelText("Stable authentication route ID"), { target: { value: "catalog" } });
    expect(screen.queryByLabelText("Request ID (X-Request-ID)")).toBeNull();
    fireEvent.click(run);
    const evidence = within(await screen.findByLabelText("Route authentication evidence"));
    expect(evidence.getByLabelText("cidr").textContent).toContain("cidr_denied: 3");
    expect(evidence.getByLabelText("forward_auth").textContent).toContain("not observed");
    expect(screen.getByRole("link", { name: "Open Security" }).getAttribute("href")).toBe("/security");
    expect(screen.queryByRole("button", { name: /Review correction|Open Ask Jul/ })).toBeNull();
  });

  it("shows missing process denominators separately from inspection enforcement", async () => {
    const d: Diagnosis = {
      ...finding(),
      code: "pressure.sampled",
      scope: { question: "pressure", method: "", host: "", path: "" },
      evidence: [],
      pressure: {
        process: {
          source: "process.collector", sampled_at: "2026-12-13T19:00:00Z", rss_bytes: 1024,
          descriptor_kind: "handles", open_descriptors: 0, descriptor_state: "limit_unavailable",
          descriptor_limit_source: "unavailable",
        },
        inspection: {
          source: "inspection.governor", sampled_at: "2026-12-13T19:00:00Z", mode: "enforce",
          limits_version: 4, used_accounted_bytes: 0, max_accounted_bytes: 4096,
          active_evaluations: 0, max_evaluations: 1, queued_evaluations: 0,
          decisions_since_boot: [{ reason: "bytes", refused: 2, would_refuse: 0 }],
        },
      },
    };
    d.next_check.jul = [{ api: "GET /api/runtime/overview", permission: "status:read", purpose: "Review Overview." }];
    vi.spyOn(globalThis, "fetch").mockImplementation((_input, init) => {
      expect(requestBody(init)).toEqual({ question: "pressure" });
      return Promise.resolve(json(d));
    });
    renderDiagnosePanel();
    selectDiagnostic("Is this Jul process running out of headroom?");
    expect(screen.queryByLabelText("Request ID (X-Request-ID)")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /^Diagnose$/ }));
    const evidence = within(await screen.findByLabelText("Resource pressure evidence"));
    expect(evidence.getByLabelText("Process").textContent).toContain("handles: 0 open");
    expect(evidence.getByLabelText("Process").textContent).toContain("headroom unavailable");
    expect(evidence.getByLabelText("Inspection governor").textContent).toContain("bytes since boot: 2 refused, 0 would refuse");
    expect(screen.getByRole("link", { name: "Open Overview" }).getAttribute("href")).toBe("/");
  });

  it("keeps an observed TCP wait distinct from an unavailable QUIC owner", async () => {
    const listen = "127.0.0.1:18081";
    const d: Diagnosis = {
      ...finding(),
      code: "admission.queue_observed",
      scope: { question: "admission", listen, method: "", host: "", path: "" },
      evidence: [],
      admission: {
        activation_id: 4,
        transports: [
          { transport: "tcp", source: "listener.tcp_cap", state: "capped", queue: {
            active: 1, limit: 1, waiting: 0, queued: 2,
            window_start: "2026-12-13T19:00:00Z", sampled_at: "2026-12-13T19:00:01Z",
          } },
          { transport: "quic", source: "listener.quic_cap", state: "capability_unavailable" },
        ],
      },
    };
    vi.spyOn(globalThis, "fetch").mockImplementation((_input, init) => {
      expect(requestBody(init)).toEqual({ question: "admission", listen });
      return Promise.resolve(json(d));
    });
    renderDiagnosePanel();
    selectDiagnostic("Did the listener queue a connection before HTTP?");
    const button = screen.getByRole<HTMLButtonElement>("button", { name: /^Diagnose$/ });
    expect(button.disabled).toBe(true);
    fireEvent.change(screen.getByLabelText("Configured listener address"), { target: { value: listen } });
    fireEvent.click(button);
    const evidence = within(await screen.findByLabelText("Listener admission evidence"));
    expect(evidence.getByLabelText("tcp", { exact: true }).textContent).toContain("These are waits, not refusals.");
    expect(evidence.getByLabelText("quic", { exact: true }).textContent).toContain("capability_unavailable");
    expect(evidence.getByLabelText("quic", { exact: true }).textContent).not.toContain("0 queued");
  });

  it("selects a bound HTTP/3 listener, then separates degradation from an earlier exchange", async () => {
    const listen = "127.0.0.1:18443";
    const at = "2026-12-25T10:20:00Z";
    const inventory: Diagnosis = {
      ...finding(), code: "http3.listeners",
      scope: { question: "http3", method: "", host: "", path: "" },
      http3: { compiled: true, activation_id: 4, listeners: [listen], more_listeners: true },
    };
    const degraded: Diagnosis = {
      ...inventory, code: "http3.degraded",
      scope: { ...inventory.scope, listen },
      http3: {
        compiled: true, activation_id: 4, listeners: [listen],
        listener: {
          source: "listener.quic", listen, tls: true, configured: true, quic_state: "degraded",
          alt_svc: "clear", failure: "accept_loop_failed", failed_at: at, window_seconds: 60,
          tcp_observation: "observed", http3_observation: "unavailable",
          observations: [
            { protocol: "h2", activation_id: 4, state: "current", time: at },
            { protocol: "h3", activation_id: 3, state: "superseded", time: at },
          ],
        },
      },
    };
    const fetch = vi.spyOn(globalThis, "fetch").mockImplementation((_input, init) => {
      const body = requestBody(init);
      if (body.listen === "") {
        expect(body).toEqual({ question: "http3", listen: "", host: "" });
        return Promise.resolve(json(inventory));
      }
      expect(body).toEqual({ question: "http3", listen, host: "" });
      return Promise.resolve(json(degraded));
    });
    renderDiagnosePanel();
    selectDiagnostic("Is this listener serving HTTP/3?");
    const submit = screen.getByRole("button", { name: /^Diagnose$/ });
    fireEvent.click(submit);
    expect(await screen.findByText("Only the first 32 matching listeners are listed.", { exact: false })).toBeTruthy();
    fireEvent.click(await screen.findByRole("button", { name: `Select ${listen}` }));
    expect(fetch).toHaveBeenCalledTimes(1);
    fireEvent.click(submit);
    const evidence = within(await screen.findByLabelText("HTTP/3 listener evidence"));
    expect(await evidence.findByText("QUIC degraded; Alt-Svc clear.", { exact: false })).toBeTruthy();
    expect(evidence.getByText(/accept_loop_failed/)).toBeTruthy();
    expect(evidence.getByText(/h3, activation 3 \(superseded\)/)).toBeTruthy();
    expect(evidence.getByText(/TCP observed; HTTP\/3 unavailable/)).toBeTruthy();
  });

  it("does not send pacing transitions to Ask Jul as parent exhaustion", () => {
    const diagnosis = finding();
    diagnosis.code = "traffic.decision_observed";
    diagnosis.conclusion = "observed";
    diagnosis.scope.question = "traffic";
    const traffic = {
      control: "download_pacing", phase: "before_upstream_dispatch",
      category: "transition", decision: "refused", tier: "parent", reason: "download_transition",
    } as const;
    diagnosis.evidence = [{ type: "observed", source: "access_log.tail", traffic_decision: traffic }];
    expect(findingContextForAskJul(diagnosis)).toBeUndefined();
    diagnosis.evidence = [{
      type: "observed", source: "access_log.tail",
      traffic_decision: { ...traffic, category: "queue_full", reason: "download_admission_queue_full" },
    }];
    expect(findingContextForAskJul(diagnosis)?.evidence[0]?.fact_code).toBe("pacing_parent_refusal");
  });

  it.each([
    {
      eligibility: "full eligibility unavailable (sample truncated)", total: 17, truncated: true,
      sample: { active: "unhealthy", circuit: "circuit_open", at_capacity: false, eligible: false },
      memberText: /Active health unhealthy; circuit circuit_open;.*not eligible/,
    },
    {
      eligibility: "0 ordinary eligible; 1 recovery probe eligible", total: 1, truncated: false,
      counts: { eligible: 1, ordinary_eligible: 0, probe_eligible: 1 },
      sample: { active: "healthy", circuit: "circuit_half_open", at_capacity: false, eligible: true },
      memberText: /Active health healthy; circuit circuit_half_open;.*eligible for a recovery probe/,
    },
  ])("reports discovery retention and $eligibility without a request handoff", async ({
    eligibility, total, truncated, counts, sample, memberText,
  }) => {
    const d: Diagnosis = {
      ...finding(),
      code: "discovery.refresh_empty",
      scope: { question: "discovery", pool: "catalog", pool_scheme: "https", method: "", host: "", path: "" },
      evidence: [],
      discovery: {
        source: "upstream.discovery_worker", provider: "dns_srv", worker: 3,
        activation_id: 7, sampled_at: "2026-12-13T19:00:07Z",
        consul_compiled: false, kubernetes_compiled: true, refreshing: true, latest_outcome: "empty",
        accepted_at: "2026-12-13T19:00:04Z", accepted_age_ms: 3000, accepted_membership_changed: false,
        membership: {
          source: "worker", retained: true, total, truncated, ...counts, samples: [sample],
        },
      },
    };
    d.next_check = { confirm: "Compare worker outcome with health.", jul: [
      { api: "GET /api/runtime/overview", permission: "status:read", purpose: "Review native runtime health." },
    ] };
    vi.spyOn(globalThis, "fetch").mockImplementation((_input, init) => {
      expect(requestBody(init)).toEqual({ question: "discovery", pool: "catalog", pool_scheme: "https" });
      return Promise.resolve(json(d));
    });
    renderDiagnosePanel();
    selectDiagnostic("Why is this upstream pool not refreshing?");
    const run = screen.getByRole<HTMLButtonElement>("button", { name: /^Diagnose$/ });
    expect(run.disabled).toBe(true);
    fireEvent.change(screen.getByRole("textbox", { name: /^Upstream pool$/ }), { target: { value: "catalog" } });
    fireEvent.change(screen.getByLabelText("Pool scheme"), { target: { value: "https" } });
    expect(screen.queryByLabelText("Request ID (X-Request-ID)")).toBeNull();
    fireEvent.click(run);
    const evidence = within(await screen.findByLabelText("Pool discovery evidence"));
    expect(evidence.getByText(`Members: ${String(total)} (worker); retained; ${eligibility}.`)).toBeTruthy();
    expect(evidence.getByText(memberText)).toBeTruthy();
    expect(evidence.getByText(/membership unchanged/)).toBeTruthy();
    expect(screen.getByRole("link", { name: "Open Overview" }).getAttribute("href")).toBe("/");
    expect(screen.queryByRole("button", { name: /Review correction|Open Ask Jul/ })).toBeNull();
  });

  it("renders the native recovery conclusion and clears it when the evidence changes", async () => {
    const recovered: Diagnosis = {
      ...finding(),
      code: "change.recovery_verified",
      conclusion: "observed",
      scope: { question: "change", method: "GET", host: "example.test", path: "/", route_id: "catalog" },
      evidence: [],
      change: {
        config_authority: "file_owned", state: "recovery_verified", activation_id: 4,
        disk: {
          relation: "route_equivalent", source: "configuration_source", config_authority: "file_owned",
          source_version: "0123456789abcdef", serving_base_version: "0123456789abcdef",
          source_state: "selected", serving_state: "selected",
        },
        history: { snapshot_id: "snap-1", apply_id: "rl_1" },
        route_check: { time: "2026-12-13T20:00:00Z", route_id: "catalog", request_id: "affected", status: 200, generation: 4 },
        control_check: { time: "2026-12-13T20:00:00Z", route_id: "control", request_id: "control", status: 204, generation: 4 },
      },
    };
    const fetcher = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      expect(requestBody(init)).toEqual({
        question: "change", method: "GET", host: "example.test", path: "/", route_id: "catalog",
        target: { boot_id: "fixture-boot" },
        change: {
          prior_activation: 3, restored_activation: 4, restored_source_version: "0123456789abcdef",
          control_route_id: "control", route_request_id: "affected", control_request_id: "control",
        },
      });
      return Promise.resolve(json(recovered));
    });
    globalThis.fetch = fetcher;
    renderDiagnosePanel();
    selectDiagnostic("What changed, and is recovery verified?");
    const fill = (label: string, value: string) =>
      fireEvent.change(screen.getByLabelText(label), { target: { value } });
    fill("Host (with port when not 80/443)", "example.test");
    fill("Stable affected route ID", "catalog");
    fill("Expected boot_id (optional)", "fixture-boot");
    fill("Prior file-owned activation", "3");
    fill("Expected restored file-owned activation", "4");
    fill("Expected restored source fingerprint", "0123456789abcdef");
    fill("Control route ID", "control");
    fill("Current affected route request ID", "affected");
    fill("Fresh control route request ID", "control");
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    const result = await screen.findByLabelText("Change investigation evidence");
    expect(result).toHaveTextContent("recovery verified");
    expect(result).toHaveTextContent("Control control: HTTP 204");
    expect(result).toHaveTextContent("History snapshot snap-1");
    fill("Current affected route request ID", "different");
    expect(screen.queryByLabelText("Change investigation evidence")).not.toBeInTheDocument();
    expect(fetcher).toHaveBeenCalledTimes(1);
  });

  it("renders native triage fallback and does not retain a superseded scope", async () => {
    const impact = {
      requests: 4,
      http_5xx: 1,
      affected: 1,
      failures: [{ class: "upstream_timeout", requests: 1 }],
      last_classified_failure: "upstream_timeout",
      last_failure_at: "2026-12-13T20:00:00Z",
    };
    const d: Diagnosis = {
      ...finding(),
      code: "triage.population_observed",
      conclusion: "observed",
      scope: { method: "", host: "", path: "", question: "triage", route_id: "catalog", window_seconds: 15 },
      evidence: [],
      triage: {
        scope: { kind: "pool", name: "catalog-pool", scheme: "https" },
        state: "sampled",
        fallback: "route_labels_disabled",
        owner: "observability.http",
        population: "completed_http_exchanges_entering_named_proxy_pool",
        activation_id: 4,
        window: {
          start: "2026-12-13T19:59:50Z",
          end: "2026-12-13T20:00:05Z",
          impact,
        },
        pool: {
          name: "catalog-pool", scheme: "https", owner: "upstream.pool", state: "current",
          captured_at: "2026-12-13T20:00:06Z", members: 1, eligible: 1, active: 2,
          max_active: 0, pending: 0, max_pending: 0,
        },
      },
    };
    let complete = () => {};
    let signal: AbortSignal | null | undefined;
    const api = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      const body = requestBody(init);
      if (body.route_id === "catalog") {
        expect(body).toEqual({ question: "triage", route_id: "catalog", window_seconds: 15 });
        return Promise.resolve(json(d));
      }
      expect(body).toEqual({ question: "triage", pool: "catalog-pool", pool_scheme: "https", window_seconds: 15 });
      signal = init?.signal;
      return new Promise<Response>((resolve) => {
        complete = () => { resolve(json(d)); };
      });
    });
    globalThis.fetch = api;
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Request ID (X-Request-ID)"), { target: { value: "not-reused" } });
    selectDiagnostic("Which scope is affected without a request ID?");
    const button = screen.getByRole("button", { name: "Diagnose" });
    const selector = screen.getByLabelText("Triage scope");
    fireEvent.change(selector, { target: { value: "route" } });
    expect(button).toBeDisabled();
    fireEvent.change(screen.getByLabelText("Stable route ID"), { target: { value: "catalog" } });
    fireEvent.change(screen.getByLabelText("Recent window"), { target: { value: "15" } });
    fireEvent.click(button);
    const evidence = await screen.findByLabelText("Route triage evidence");
    expect(evidence).toHaveTextContent("pool catalog-pool https");
    expect(evidence).toHaveTextContent("route_labels_disabled");
    expect(evidence).toHaveTextContent("4 completed, 1 affected, 1 HTTP 5xx");
    expect(evidence).toHaveTextContent("upstream_timeout: 1");
    expect(evidence).toHaveTextContent("active 2 (limit unlimited), pending 0 (no queue)");
    expect(screen.queryByRole("button", { name: /Open Ask Jul/ })).not.toBeInTheDocument();
    fireEvent.change(selector, { target: { value: "pool" } });
    expect(screen.queryByLabelText("Route triage evidence")).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Upstream pool"), { target: { value: "catalog-pool" } });
    fireEvent.change(screen.getByLabelText("Pool scheme"), { target: { value: "https" } });
    fireEvent.click(button);
    await waitFor(() => { expect(signal?.aborted).toBe(false); });
    fireEvent.change(selector, { target: { value: "listener" } });
    expect(signal?.aborted).toBe(true);
    await act(() => {
      complete();
      return Promise.resolve();
    });
    expect(screen.queryByLabelText("Route triage evidence")).not.toBeInTheDocument();
    expect(api).toHaveBeenCalledTimes(2);
  });

  it("ranks affected configured scopes without treating unclassified 5xx as transport failures", async () => {
    const d: Diagnosis = {
      ...finding(),
      code: "triage.population_observed",
      scope: { method: "", host: "", path: "", question: "triage", window_seconds: 10 },
      evidence: [],
      triage: {
        scope: { kind: "node" },
        state: "sampled",
        owner: "observability.http",
        population: "completed_http_exchanges",
        activation_id: 4,
        window: {
          start: "2026-12-13T19:59:50Z", end: "2026-12-13T20:00:00Z",
          impact: { requests: 3, affected: 3, http_5xx: 2, failures: [] },
          ranking_state: "partial",
          ranked: [{
            scope: { kind: "route", name: "catalog", listener: "127.0.0.1:8443" },
            impact: {
              requests: 2, affected: 2, http_5xx: 1,
              failures: [{ class: "pre_dispatch_admission_refused", requests: 1 }],
              last_classified_failure: "pre_dispatch_admission_refused",
              last_failure_at: "2026-12-13T19:59:59Z",
            },
          }],
          buckets: [{
            scope: { kind: "bucket", name: "_unidentified" },
            impact: { requests: 1, affected: 1, http_5xx: 1, failures: [] },
          }],
        },
      },
    };
    globalThis.fetch = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      expect(requestBody(init)).toEqual({ question: "triage", window_seconds: 10 });
      return Promise.resolve(json(d));
    });
    renderDiagnosePanel();
    selectDiagnostic("Which scope is affected without a request ID?");
    fireEvent.click(screen.getByRole("button", { name: /^Diagnose$/ }));
    const evidence = await screen.findByLabelText("Route triage evidence");
    expect(evidence).toHaveTextContent("Ranking: partial");
    const [ranked, bucket] = screen.getByLabelText("Ranked scopes and traffic buckets").children;
    expect(ranked).toHaveTextContent("route catalog 127.0.0.1:8443");
    expect(ranked).toHaveTextContent("pre_dispatch_admission_refused: 1");
    expect(bucket).toHaveTextContent("bucket _unidentified: 1 completed, 1 affected, 1 HTTP 5xx");
    expect(bucket).not.toHaveTextContent("Last classified failure");
  });

  it("keeps TLS inventory passive and sends an explicit check without old request fields", async () => {
    const listen = "127.0.0.1:8443";
    const sni = "client.fixture";
    const route_id = "client-guard";
    const payload = { question: "tls", listen, sni, route_id };
    const api = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      const body = requestBody(init);
      const checked = body.tls_check === true;
      expect(body).toEqual(checked ? { ...payload, tls_check: true } : payload);
      const d: Diagnosis = {
        ...finding(),
        code: checked ? "tls.handshake_observed" : "tls.material_observed",
        conclusion: "observed",
        scope: { method: "", host: "", path: "", question: "tls", listen, sni, route_id },
        tls: {
          intent: "file",
          handshake: checked ? "hostname_mismatch" : "not_observed",
          client_auth: {
            mode: "request", ca_entries: 2, crls: 1, san_entries: 3,
            shared_listener: true, has_protected_locations: true, http3: "not_compiled",
            route_requires_client_cert: true,
            state: "observed", truncated: true,
            observations: [{
              time: "2026-01-01T00:00:00Z", stage: "handshake", transport: "tcp",
              protocol: "h2", outcome: "client_revoked",
            }],
          },
        },
        evidence: [
          {
            type: "observed",
            source: "tls.installed_provider",
            fact: "certificate_selection",
            detail: "Installed leaf",
          },
        ],
      };
      return Promise.resolve(json(d));
    });
    globalThis.fetch = api;
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Request ID (X-Request-ID)"), {
      target: { value: "previous-request" },
    });
    selectDiagnostic("Which certificate is installed for this listener and SNI?");
    fireEvent.change(screen.getByLabelText("TLS listener"), { target: { value: listen } });
    fireEvent.change(screen.getByLabelText("TLS server name (SNI)"), { target: { value: sni } });
    fireEvent.change(screen.getByLabelText("TLS route ID (optional)"), { target: { value: route_id } });
    fireEvent.click(screen.getByRole("button", { name: /^Diagnose$/ }));
    expect(await screen.findByText("tls.material_observed")).toBeVisible();
    expect(screen.getByLabelText("Installed listener evidence")).toHaveTextContent(
      "Installed leaf",
    );
    expect(screen.getByText(/client_revoked/)).toHaveTextContent("tcp h2");
    expect(screen.getByLabelText("Inbound client authentication")).toHaveTextContent(
      "Route client-guard requires a client certificate: true.",
    );
    fireEvent.click(screen.getByRole("button", { name: "Run local TLS check" }));
    expect(await screen.findByText("tls.handshake_observed")).toBeVisible();
    expect(api).toHaveBeenCalledTimes(2);
  });

  it("keeps route traffic and pool probes distinct and refuses two backend TLS selectors", async () => {
    const send = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      const body = requestBody(init);
      const pooled = body.pool === "api";
      const d: Diagnosis = {
        ...finding(),
        code: "backend_tls.observed",
        conclusion: "observed",
        scope: {
          method: "", host: "", path: "", question: "backend_tls",
          ...(pooled ? { pool: "api", pool_scheme: "https" } : { route_id: "catalog" }),
        },
        backend_tls: {
          source: pooled ? "probe" : "traffic", transport: "https",
          policy_source: pooled ? "pool" : "route", ca_mode: "file_only", min_version: "1.3",
          verification_disabled: false, client_installed: true, server_name: "backend.fixture",
          peer_identity_count: 1, client_not_before: "2026-01-01T00:00:00Z", client_not_after: "2027-01-01T00:00:00Z",
          state: "observed", truncated: true,
          observations: [{
            time: "2026-01-01T00:00:00Z", source: pooled ? "probe" : "traffic",
            member: "127.0.0.1:8443", outcome: pooled ? "verified_server" : "hostname_mismatch",
          }],
        },
      };
      return Promise.resolve(json(d));
    });
    globalThis.fetch = send;
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Request ID (X-Request-ID)"), { target: { value: "not-carried" } });
    selectDiagnostic("What TLS policy and outcomes are observed at the backend?");
    const route = screen.getByLabelText("Backend TLS route ID");
    const pool = screen.getByLabelText("HTTPS probe pool");
    const run = screen.getByRole("button", { name: /^Diagnose$/ });
    expect(run).toBeDisabled();
    fireEvent.change(route, { target: { value: "catalog" } });
    fireEvent.change(pool, { target: { value: "api" } });
    expect(run).toBeDisabled();
    fireEvent.change(pool, { target: { value: "" } });
    fireEvent.click(run);
    const traffic = await screen.findByRole("region", { name: "Backend mutual TLS" });
    expect(traffic).toHaveTextContent("traffic 127.0.0.1:8443: hostname_mismatch");
    expect(traffic).toHaveTextContent("Expected server name: backend.fixture");
    expect(requestBody(send.mock.calls[0]?.[1])).toEqual({ question: "backend_tls", route_id: "catalog" });
    fireEvent.change(route, { target: { value: "" } });
    fireEvent.change(pool, { target: { value: "api" } });
    expect(screen.queryByRole("region", { name: "Backend mutual TLS" })).not.toBeInTheDocument();
    fireEvent.click(run);
    const probe = await screen.findByRole("region", { name: "Backend mutual TLS" });
    expect(probe).toHaveTextContent("probe 127.0.0.1:8443: verified_server");
    expect(requestBody(send.mock.calls[1]?.[1])).toEqual({ question: "backend_tls", pool: "api" });
  });

  it("builds a disk question without carrying the previous request ID", async () => {
    let submitted: Record<string, unknown> | undefined;
    globalThis.fetch = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      submitted = requestBody(init);
      return Promise.resolve(json(diskFinding()));
    });
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "127.0.0.1:18081" },
    });
    fireEvent.change(screen.getByLabelText("Request ID (X-Request-ID)"), {
      target: { value: "previous-request" },
    });
    selectDiagnostic("Does the configured source route differently than serving?");
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    await screen.findByRole("region", { name: "Configured source comparison" });
    expect(submitted).toMatchObject({
      question: "disk",
      method: "GET",
      host: "127.0.0.1:18081",
      path: "/",
    });
    for (const field of ["request_id", "intended_target", "sent_under", "apply_id", "pool"]) {
      expect(submitted).not.toHaveProperty(field);
    }
    expect(screen.getByText("route_divergent")).toBeInTheDocument();
  });

  it("carries the exact diagnosis target and authority into the history preview", async () => {
    globalThis.fetch = vi.fn((_input: RequestInfo | URL) => Promise.resolve(json(diskFinding())));
    function StateProbe() {
      const location = useLocation();
      return <output data-testid="history-state">{JSON.stringify(location.state)}</output>;
    }
    render(
      <MemoryRouter initialEntries={["/operations/diagnose"]}>
        <DiagnosisHandoffProvider>
          <Routes>
            <Route path="/operations/diagnose" element={<DiagnosePanel />} />
            <Route path="/history" element={<StateProbe />} />
          </Routes>
        </DiagnosisHandoffProvider>
      </MemoryRouter>,
    );
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "127.0.0.1:18081" },
    });
    fireEvent.change(screen.getByLabelText("Path (no query)"), {
      target: { value: "/api/" },
    });
    selectDiagnostic("Does the configured source route differently than serving?");
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    fireEvent.click(
      await screen.findByRole("button", { name: "Review retained rollback revisions" }),
    );
    expect(screen.getByTestId("history-state")).toHaveTextContent(
      '"serving_version":"ev1:disk-target"',
    );
    expect(screen.getByTestId("history-state")).toHaveTextContent('"authority":"managed"');
    expect(screen.getByTestId("history-state")).toHaveTextContent('"generation":7');
  });

  it.each([false, true])(
    "opens native sharing review only for the same route (changed: %s)",
    async (changed) => {
      const d = s1Finding();
      d.scope.intended_target = "http://pool";
      d.evidence = d.evidence.map((ev) =>
        ev.fact === "outcome" ? { ...ev, route_id: "route-id" } : ev,
      );
      const start = routeProposal();
      const intent = { owner_reference: "routing-owner", pool: "pool" };
      const warning = "entry target or upstream backend configuration changed";
      const edit = {
        resource: "route-id",
        field: "proxy_pass",
        before: "http://127.0.0.1:18082",
        after: "http://pool",
      };
      const assessment = {
        ...start.assessment,
        diff: {
          summary: "One target change",
          modifications: [{ kind: "location", before: edit.before, after: edit.after }],
        },
        sharing: {
          requires_acknowledgement: true,
          entries: [
            {
              ref: { kind: "route_id", route_id: "route-id" },
              display_label: "Route",
              expect: "present",
              class: "uncertain",
              declared_mode_before: "not_declared",
              declared_mode_after: "not_declared",
              requires_acknowledgement: true,
              triggers_retirement: true,
              reasons: [warning],
              retirement_bound: "2s",
            },
          ],
        },
      };
      const expires = "2099-01-01T00:00:00Z";
      const review = {
        ...start,
        schema: "jul.selective-proposal.v1",
        assessment,
        selective: {
          recipe: "route_target",
          intent,
          review_id: "prv2_fixture",
          edit,
          evidence: d.evidence,
          evidence_expires_at: expires,
          verification: "Read the exact responder.",
          recovery: "Review History.",
        },
      };
      const native = {
        schema: "jul.native-sharing-review-intent.v1",
        route_id: "route-id",
        pool: "pool",
        base_version: review.base_version,
        authority: review.authority,
        target: review.target,
        evidence_expires_at: expires,
        review_id: review.selective.review_id,
        warning,
        retirement_bound: "2s",
      };
      const api = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        switch (requestPath(input)) {
          case "/api/v1/diagnose":
            return Promise.resolve(json(d));
          case "/api/v1/diagnose/proposal": {
            const body = requestBody(init);
            expect(body).toMatchObject({ selective: { recipe: "route_target", intent } });
            return Promise.resolve(
              json(
                body.action === "review"
                  ? review
                  : { ...review, action: "export", state: "exported", native_intent: native },
              ),
            );
          }
          case "/api/routes":
            return Promise.resolve(
              json([
                {
                  listen: "127.0.0.1:18081",
                  http3: false,
                  h2c: false,
                  locations: [
                    {
                      route_id: native.route_id,
                      type: "exact",
                      match: "/api/",
                      action: "proxy",
                      auth: false,
                      cache: false,
                      secure: false,
                      target: changed ? "http://another-pool" : edit.before,
                    },
                  ],
                },
              ]),
            );
          case "/api/config/pending-restart":
            return Promise.resolve(json({ pending: false }));
          case "/api/config/patch/preview":
            expect(requestBody(init)).toMatchObject({
              base_version: review.base_version,
              ops: [{ op: "route_set_target", server_names: [], target: edit.after }],
              proposal_review: {
                action: "native_review",
                selective: { review_id: native.review_id, intent },
              },
            });
            return Promise.resolve(
              json({
                ...assessment,
                diff: { ...assessment.diff, sharing: assessment.sharing },
                proposal_sharing_acknowledgement: "psa1_fixture",
              }),
            );
          default:
            throw new Error(`Unexpected request ${requestPath(input)}`);
        }
      });
      globalThis.fetch = api;
      renderDiagnosePanel();
      fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
        target: { value: d.scope.host },
      });
      fireEvent.change(screen.getByLabelText("Path (no query)"), {
        target: { value: d.scope.path },
      });
      fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
      fireEvent.change(
        await screen.findByLabelText("Operator-confirmed owner or approval reference"),
        { target: { value: intent.owner_reference } },
      );
      fireEvent.click(screen.getByRole("button", { name: "Review correction" }));
      expect(await screen.findByText(/Old-target exchanges retire within 2s/)).toHaveTextContent(
        warning,
      );
      fireEvent.click(screen.getByRole("button", { name: "Revalidate and export review intent" }));
      const exported = await screen.findByLabelText("Typed native sharing intent");
      expect(JSON.parse(exported.textContent)).toMatchObject(native);
      expect(JSON.parse(exported.textContent)).not.toHaveProperty("ops");
      fireEvent.click(screen.getByRole("button", { name: "Open native sharing review" }));
      if (changed) {
        expect(await screen.findByText(/reviewed route no longer matches/)).toBeVisible();
        expect(takePendingDraft()).toBeNull();
        expect(api).toHaveBeenCalledTimes(4);
      } else {
        await waitFor(() => {
          expect(api).toHaveBeenCalledTimes(6);
          expect(screen.queryByText("Revalidating proposal…")).not.toBeInTheDocument();
        });
        expect(takePendingDraft()).toMatchObject({
          proposalReview: { action: "native_review" },
          proposalSharingAcknowledgement: "psa1_fixture",
        });
      }
    },
  );

  it("exports an exact health edit with its pool consumers, but withholds a mismatched binding", async () => {
    const d = s1Finding();
    d.code = "upstream.no_eligible_members";
    d.scope = { method: "", host: "", path: "", question: "upstream", pool: "healthpool" };
    d.evidence = [
      {
        type: "observed",
        source: "upstream.pool",
        member_health: {
          backend: "127.0.0.1:18082",
          active: "unhealthy",
          eligible: false,
          at_capacity: false,
          circuit: "available",
          probe_policy_bound: true,
          probe_passed: false,
          probe_http_status: 404,
          probe_direct_failures: 2,
        },
      },
    ];
    const intent = {
      owner_reference: "service-owner",
      member: "127.0.0.1:18082",
      readiness_path: "/ready",
    };
    const review = {
      ...routeProposal(),
      schema: "jul.selective-proposal.v1",
      finding_code: d.code,
      request_id: "",
      selective: {
        recipe: "http_health_path",
        intent,
        review_id: "prv2_fixture",
        evidence: d.evidence,
        edit: {
          resource: "healthpool",
          field: "health_check.path",
          before: "/old",
          after: "/ready",
        },
        evidence_expires_at: "2099-01-01T00:00:00Z",
        verification: "Wait for 3 scheduled passes.",
        recovery: "Restore source.",
        route_consumers: [
          {
            route_id: "health-route",
            listen: "127.0.0.1:18081",
            server_names: ["health.test"],
            match: "prefix",
            path: "/",
          },
        ],
      },
    };
    const patch = {
      op: "upstream_set_health_check",
      upstream: "healthpool",
      health_check: {
        enabled: true,
        type: "http",
        path: "/ready",
        interval: "750ms",
        timeout: "300ms",
        healthy_threshold: 3,
        unhealthy_threshold: 2,
        expect_status: [202],
      },
    };
    let exports = 0;
    globalThis.fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      if (requestPath(input) === "/api/v1/diagnose") return Promise.resolve(json(d));
      expect(requestPath(input)).toBe("/api/v1/diagnose/proposal");
      const body = requestBody(init);
      expect(body).toMatchObject({ selective: { recipe: "http_health_path", intent } });
      return Promise.resolve(
        json(
          body.action === "review"
            ? review
            : {
                ...review,
                action: "export",
                state: "exported",
                patch_operation: patch,
                base_version: ++exports === 1 ? review.base_version : "unreviewed-base",
              },
        ),
      );
    });
    renderDiagnosePanel();
    selectDiagnostic("Is this upstream pool eligible to serve?");
    fireEvent.change(screen.getByLabelText("Upstream pool", { exact: true }), {
      target: { value: "healthpool" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    fireEvent.change(await screen.findByLabelText("Failed member"), {
      target: { value: intent.member },
    });
    fireEvent.change(screen.getByLabelText("Owner-confirmed readiness path"), {
      target: { value: intent.readiness_path },
    });
    expect(screen.getByRole("button", { name: "Review correction" })).toBeDisabled();
    fireEvent.change(screen.getByLabelText("Operator-confirmed owner or approval reference"), {
      target: { value: intent.owner_reference },
    });
    const exportPatch = async () => {
      fireEvent.click(screen.getByRole("button", { name: "Review correction" }));
      expect(await screen.findByText("Pool consumer:", { exact: false })).toHaveTextContent(
        "server names: health.test; route ID: health-route",
      );
      fireEvent.click(screen.getByRole("button", { name: "Revalidate and export patch" }));
    };
    await exportPatch();
    expect(
      JSON.parse((await screen.findByLabelText("Typed patch export")).textContent),
    ).toMatchObject({
      ops: [patch],
      proposal_review: { selective: { intent, review_id: review.selective.review_id } },
    });
    fireEvent.click(screen.getByRole("button", { name: "Reject proposal" }));
    await exportPatch();
    expect(await screen.findByText(/Proposal unavailable/)).toBeVisible();
    expect(screen.queryByLabelText("Typed patch export")).not.toBeInTheDocument();
  });

  it("binds the confirmed TLS member and name, and refuses an altered export", async () => {
    const d = s1Finding();
    delete d.scope.intended_target;
    d.code = "upstream.error_observed";
    d.conclusion = "observed";
    const intent = {
      owner_reference: "fixture-owner",
      member: "127.0.0.1:18443",
      server_name: "reviewed.example",
    };
    d.evidence = [
      {
        type: "observed",
        source: "access_log.tail",
        fact: "outcome",
        route_id: "tls-route",
        status: 502,
        attempts_total: 1,
      },
      {
        type: "observed",
        source: "access_log.tail",
        fact: "attempt",
        attempt: {
          n: 1,
          backend: intent.member,
          outcome: "upstream_tls_identity",
          tls_failure: "hostname_mismatch",
        },
      },
    ];
    const start = routeProposal();
    const exported = {
      ...start,
      schema: "jul.selective-proposal.v1",
      action: "export",
      state: "exported",
      finding_code: d.code,
      operation: undefined,
      selective: {
        recipe: "backend_tls_server_name",
        intent,
        review_id: "prv2_fixture",
        edit: {
          resource: "tls-route",
          field: "backend_tls.server_name",
          before: "old.example",
          after: "reviewed.example",
        },
        route_consumers: [
          {
            route_id: "tls-route",
            listen: "127.0.0.1:18081",
            server_names: [],
            match: "exact",
            path: "/api/",
          },
        ],
        evidence: d.evidence,
        evidence_expires_at: "2099-01-01T00:00:00Z",
        verification: "Observe the expected responder.",
        recovery: "Review History.",
      },
      patch_operation: {
        op: "route_set_backend_tls_server_name",
        listen: "127.0.0.1:18081",
        server_names: [],
        match_type: "exact",
        path: "/api/",
        server_name: "reviewed.example",
      },
    };
    expect(RouteCorrectionProposalSchema.parse(exported)).toMatchObject({
      patch_operation: exported.patch_operation,
    });
    globalThis.fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      if (requestPath(input) === "/api/v1/diagnose") return Promise.resolve(json(d));
      expect(requestPath(input)).toBe("/api/v1/diagnose/proposal");
      const body = requestBody(init);
      expect(body).toMatchObject({ selective: { recipe: "backend_tls_server_name", intent } });
      if (body.action === "review") {
        return Promise.resolve(
          json({ ...exported, action: "review", state: "reviewed", patch_operation: undefined }),
        );
      }
      expect(body).toMatchObject({
        action: "export",
        selective: { review_id: exported.selective.review_id },
      });
      return Promise.resolve(
        json({
          ...exported,
          patch_operation: { ...exported.patch_operation, server_name: "unreviewed.example" },
        }),
      );
    });
    renderDiagnosePanel();
    for (const [label, value] of [
      ["Host (with port when not 80/443)", d.scope.host],
      ["Path (no query)", d.scope.path],
      ["Request ID (X-Request-ID)", d.scope.request_id],
    ] as const)
      fireEvent.change(screen.getByLabelText(label), { target: { value } });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    fireEvent.change(await screen.findByLabelText("Owner-confirmed backend server name"), {
      target: { value: intent.server_name },
    });
    fireEvent.change(screen.getByLabelText("Operator-confirmed owner or approval reference"), {
      target: { value: intent.owner_reference },
    });
    expect(screen.getByRole("button", { name: "Review correction" })).toBeDisabled();
    fireEvent.change(screen.getByLabelText("Confirm the failed backend"), {
      target: { value: intent.member },
    });
    fireEvent.click(screen.getByRole("button", { name: "Review correction" }));
    expect(await screen.findByText("Affected route:", { exact: false })).toHaveTextContent(
      "tls-route",
    );
    fireEvent.click(screen.getByRole("button", { name: "Revalidate and export patch" }));
    expect(await screen.findByText(/Proposal unavailable/)).toBeVisible();
    expect(screen.queryByLabelText("Typed patch export")).not.toBeInTheDocument();
  });

  it.each(["descriptor", "method", "RPC intent"])("refuses a gRPC handoff with changed %s", async (changed) => {
    const d = s1Finding();
    delete d.scope.intended_target;
    d.scope.question = "grpc";
    d.code = "grpc.application_status";
    d.conclusion = "observed";
    const from = "echo.EchoService.Echo";
    const sha = "a".repeat(64);
    const intent = { owner_reference: "fixture-owner", rpc: "echo.EchoService.Replacement" };
    const observed = {
      type: "observed",
      source: "access_log.tail",
      fact: "grpc_outcome",
      route_id: "grpc-route",
      grpc_outcome: { mode: "transcoded", outcome: "application_status", rpc: from, descriptor_sha256: sha },
    } satisfies Diagnosis["evidence"][number];
    d.evidence = [observed];
    const review = {
      ...routeProposal(),
      schema: "jul.selective-proposal.v1",
      action: "review",
      state: "reviewed",
      finding_code: d.code,
      operation: undefined,
      selective: {
        recipe: "grpc_unary_mapping",
        intent,
        review_id: "prv2_fixture",
        edit: { resource: "grpc-route", field: "grpc_transcode.unary_mapping", before: from, after: intent.rpc },
        route_consumers: [{ route_id: "grpc-route", listen: "127.0.0.1:18081", server_names: [], match: "exact", path: "/api/" }],
        evidence: d.evidence,
        evidence_expires_at: "2099-01-01T00:00:00Z",
        verification: "Observe the expected application response.",
        recovery: "Review History.",
      },
    };
    const op = {
      op: "route_set_grpc_unary_mapping",
      listen: "127.0.0.1:18081",
      server_names: [],
      match_type: "exact",
      path: "/api/",
      unary_mapping: { descriptor_sha256: sha, method: "GET", path: "/api/", from_rpc: from, to_rpc: intent.rpc },
    };
    const exported = { ...review, action: "export", state: "exported", patch_operation: op };
    expect(RouteCorrectionProposalSchema.parse(exported)).toMatchObject({ patch_operation: op });
    const api = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      if (requestPath(input) === "/api/v1/diagnose") return Promise.resolve(json(d));
      expect(requestPath(input)).toBe("/api/v1/diagnose/proposal");
      const body = requestBody(init);
      expect(body).toMatchObject({ selective: { recipe: "grpc_unary_mapping", intent } });
      if (body.action === "review") return Promise.resolve(json(review));
      const nextIntent = changed === "RPC intent" ? { ...intent, rpc: "echo.EchoService.Other" } : intent;
      const nextDescriptor = changed === "descriptor" ? "b".repeat(64) : sha;
      return Promise.resolve(json({
        ...exported,
        selective: {
          ...review.selective,
          intent: nextIntent,
          evidence: [{
            ...observed,
            grpc_outcome: { ...observed.grpc_outcome, descriptor_sha256: nextDescriptor },
          }],
        },
        patch_operation: {
          ...op,
          unary_mapping: {
            ...op.unary_mapping,
            method: changed === "method" ? "POST" : "GET",
            to_rpc: nextIntent.rpc,
            descriptor_sha256: nextDescriptor,
          },
        },
      }));
    });
    globalThis.fetch = api;
    renderDiagnosePanel();
    selectDiagnostic("What happened to this gRPC request?");
    for (const [label, value] of [
      ["Host (with port when not 80/443)", d.scope.host],
      ["Path (no query)", d.scope.path],
      ["Request ID (X-Request-ID)", d.scope.request_id],
    ] as const) fireEvent.change(screen.getByLabelText(label), { target: { value } });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    fireEvent.change(await screen.findByLabelText("Owner-confirmed replacement RPC"), { target: { value: "not an RPC" } });
    fireEvent.change(screen.getByLabelText("Operator-confirmed owner or approval reference"), { target: { value: intent.owner_reference } });
    const reviewButton = screen.getByRole("button", { name: "Review correction" });
    expect(reviewButton).toBeDisabled();
    fireEvent.change(screen.getByLabelText("Owner-confirmed replacement RPC"), { target: { value: intent.rpc } });
    fireEvent.click(reviewButton);
    fireEvent.click(await screen.findByRole("button", { name: "Revalidate and export patch" }));
    expect(await screen.findByText(/Proposal unavailable/)).toBeVisible();
    expect(screen.queryByLabelText("Typed patch export")).not.toBeInTheDocument();
    expect(api).toHaveBeenCalledTimes(3);
  });

  it.each(["staged filename", "History ID"])("does not hand off a WASM revision with a substituted %s", async (changed) => {
    const d = s1Finding();
    delete d.scope.intended_target;
    d.conclusion = "observed";
    const installed = `sha256:${"a".repeat(64)}`;
    const pin = "b".repeat(64);
    const intent = {
      owner_reference: "fixture-owner",
      plugin_revision: {
        history_id: "prior-history",
        filename: "prior.wasm",
        digest: `sha256:${pin}`,
      },
    };
    d.evidence = [
      {
        type: "observed",
        source: "access_log.tail",
        fact: "plugin_outcome",
        route_id: "plugin-route",
        plugin_outcome: {
          plugin: "guest",
          digest: installed,
          abi: "jul-abi/v1",
          phase: "request",
          outcome: "guest_exit",
        },
      },
    ];
    const review = {
      ...routeProposal(),
      schema: "jul.selective-proposal.v1",
      action: "review",
      state: "reviewed",
      operation: undefined,
      finding_code: d.code,
      selective: {
        recipe: "plugin_revision",
        intent,
        review_id: "prv2_fixture",
        edit: {
          resource: "plugin-route",
          field: "plugin.module_revision",
          before: installed,
          after: intent.plugin_revision.digest,
        },
        route_consumers: [
          {
            route_id: "plugin-route",
            listen: "127.0.0.1:18081",
            server_names: [],
            match: "exact",
            path: "/api/",
          },
        ],
        evidence: d.evidence,
        evidence_expires_at: "2099-01-01T00:00:00Z",
        verification: "Observe the expected application response.",
        recovery: "Review History.",
      },
    };
    globalThis.fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      if (requestPath(input) === "/api/v1/diagnose") return Promise.resolve(json(d));
      expect(requestPath(input)).toBe("/api/v1/diagnose/proposal");
      const body = requestBody(init);
      expect(body).toMatchObject({ selective: { recipe: "plugin_revision", intent } });
      if (body.action === "review") return Promise.resolve(json(review));
      expect(body).toMatchObject({
        action: "export",
        selective: { review_id: review.selective.review_id },
      });
      return Promise.resolve(
        json({
          ...review,
          action: "export",
          state: "exported",
          selective: {
            ...review.selective,
            intent: {
              ...intent,
              plugin_revision: {
                ...intent.plugin_revision,
                history_id: changed === "History ID" ? "other-history" : intent.plugin_revision.history_id,
              },
            },
          },
          patch_operation: {
            op: "plugin_set_revision",
            plugin_revision: {
              name: "guest",
              path: changed === "staged filename" ? "/staged/substituted.wasm" : "/staged/prior.wasm",
              sha256: pin,
            },
          },
        }),
      );
    });
    renderDiagnosePanel();
    for (const [label, value] of [
      ["Host (with port when not 80/443)", d.scope.host],
      ["Path (no query)", d.scope.path],
      ["Request ID (X-Request-ID)", d.scope.request_id],
    ] as const)
      fireEvent.change(screen.getByLabelText(label), { target: { value } });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    expect(await screen.findByText(/WASM guest_exit/)).toBeVisible();
    for (const [label, value] of [
      ["Operator-confirmed owner or approval reference", intent.owner_reference],
      ["Prior managed History snapshot ID", intent.plugin_revision.history_id],
      ["Staged WASM filename", intent.plugin_revision.filename],
      ["Approved module SHA-256 digest", intent.plugin_revision.digest],
    ] as const)
      fireEvent.change(screen.getByLabelText(label), { target: { value } });
    fireEvent.click(screen.getByRole("button", { name: "Review correction" }));
    fireEvent.click(await screen.findByRole("button", { name: "Revalidate and export patch" }));
    expect(await screen.findByText(/Proposal unavailable/)).toBeVisible();
    expect(screen.queryByLabelText("Typed patch export")).not.toBeInTheDocument();
  });

  it("revalidates a typed rate export, then rejects it without making a native request", async () => {
    const d = s1Finding();
    d.code = "traffic.decision_observed";
    d.conclusion = "observed";
    d.scope.question = "traffic";
    d.evidence = [
      {
        type: "observed",
        source: "access_log.tail",
        route_id: "route-rate",
        traffic_decision: {
          control: "rate_limit",
          phase: "request",
          decision: "allowed",
          category: "rate",
          route_policy_bound: true,
        },
      },
    ];
    const start = routeProposal();
    const intent = { owner_reference: "fixture-owner", rate: 1 };
    const review = {
      ...start,
      schema: "jul.selective-proposal.v1",
      finding_code: d.code,
      selective: {
        recipe: "route_rate_limit",
        intent,
        review_id: "prv2_fixture",
        edit: { resource: "route-rate", field: "rate_limit.rate", before: "2/s", after: "1/s" },
        evidence: d.evidence,
        evidence_expires_at: "2099-01-01T00:00:00Z",
        verification: "Observe local decisions.",
        recovery: "Review History.",
      },
      assessment: {
        ...start.assessment,
        diff: {
          summary: "One edit",
          modifications: [{ kind: "location", before: "2/s", after: "1/s" }],
        },
      },
    };
    const patch = {
      op: "route_set_rate_limit",
      listen: "127.0.0.1:18081",
      server_names: [],
      match_type: "exact",
      path: "/api/",
      rate_limit: { enabled: true, rate: 1, burst: 2, key: "ip" },
    };
    const api = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      if (requestPath(input) === "/api/v1/diagnose") return Promise.resolve(json(d));
      expect(requestPath(input)).toBe("/api/v1/diagnose/proposal");
      const body = requestBody(init);
      if (body.action === "review") {
        expect(body).toMatchObject({ selective: { recipe: "route_rate_limit", intent } });
        return Promise.resolve(json(review));
      }
      expect(body).toMatchObject({
        action: "export",
        base_version: review.base_version,
        authority: review.authority,
        selective: { recipe: "route_rate_limit", intent, review_id: review.selective.review_id },
      });
      return Promise.resolve(
        json({ ...review, action: "export", state: "exported", patch_operation: patch }),
      );
    });
    globalThis.fetch = api;
    renderDiagnosePanel();
    selectDiagnostic("Which traffic control decided this request?");
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: d.scope.host },
    });
    fireEvent.change(screen.getByLabelText("Path (no query)"), { target: { value: d.scope.path } });
    fireEvent.change(screen.getByLabelText("Request ID (X-Request-ID)"), {
      target: { value: d.scope.request_id },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    const button = await screen.findByRole("button", { name: "Review correction" });
    expect(button).toBeDisabled();
    fireEvent.change(screen.getByLabelText("Operator-confirmed owner or approval reference"), {
      target: { value: intent.owner_reference },
    });
    const rate = screen.getByLabelText("Owner-confirmed requests per second");
    fireEvent.change(rate, { target: { value: "0" } });
    expect(button).toBeDisabled();
    fireEvent.change(rate, { target: { value: "1" } });
    fireEvent.click(button);
    expect(await screen.findByLabelText("Exact semantic diff")).toHaveTextContent("2/s → 1/s");
    expect(screen.queryByLabelText("Typed patch export")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Revalidate and export patch" }));
    const exported = await screen.findByLabelText("Typed patch export");
    expect(JSON.parse(exported.textContent)).toMatchObject({
      base_version: review.base_version,
      ops: [patch],
      proposal_review: {
        action: "export",
        selective: { intent, review_id: review.selective.review_id },
      },
    });
    fireEvent.click(screen.getByRole("button", { name: "Reject proposal" }));
    expect(exported).not.toBeInTheDocument();
    expect(api).toHaveBeenCalledTimes(3);
  });

  it.each(["intent", "cancel", "credential"])(
    "ignores a late denial after changing %s",
    async (change) => {
      const d = s1Finding();
      d.scope.intended_target = "http://pool";
      const observed = d.evidence.find((e) => e.fact === "outcome");
      if (!observed) throw new Error("missing route fixture evidence");
      observed.route_id = "route-id";
      let resolveDenied: (response: Response) => void = () => {
        throw new Error("denial fixture was not started");
      };
      const deferred = new Promise<Response>((resolve) => {
        resolveDenied = resolve;
      });
      const api = vi.fn((input: RequestInfo | URL) => {
        if (requestPath(input) === "/api/v1/diagnose") return Promise.resolve(json(d));
        expect(requestPath(input)).toBe("/api/v1/diagnose/proposal");
        return deferred;
      });
      globalThis.fetch = api;
      renderDiagnosePanel();
      fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
        target: { value: d.scope.host },
      });
      fireEvent.change(screen.getByLabelText("Path (no query)"), {
        target: { value: d.scope.path },
      });
      fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
      const owner = await screen.findByLabelText("Operator-confirmed owner or approval reference");
      fireEvent.change(owner, { target: { value: "first-owner" } });
      fireEvent.click(screen.getByRole("button", { name: "Review correction" }));
      await screen.findByText("Revalidating proposal…");
      if (change === "credential") {
        act(() => {
          authToken.set("replacement-test-token");
        });
      } else if (change === "intent") {
        fireEvent.change(owner, { target: { value: "second-owner" } });
      } else {
        fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
      }
      await act(async () => {
        resolveDenied(json({ error: { code: "forbidden", message: "old denial" } }, 403));
        await deferred;
      });
      expect(screen.queryByText(/old denial|Access changed/)).not.toBeInTheDocument();
      expect(screen.queryByLabelText("Exact semantic diff")).not.toBeInTheDocument();
      if (change !== "credential")
        expect(screen.getByLabelText("Diagnosis finding")).toBeInTheDocument();
      expect(api).toHaveBeenCalledTimes(2);
    },
  );

  it("requires exactly one WAF selector and suppresses a forged route handoff", async () => {
    const api = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      expect(requestBody(init)).toEqual({ question: "waf", event_id: eventID });
      return Promise.resolve(json(s1Finding()));
    });
    const eventID = "wev_0123456789abcdef0123456789abcdef";
    globalThis.fetch = api;
    renderDiagnosePanel();
    selectDiagnostic("What did WAF record for this transaction?");
    const button = screen.getByRole("button", { name: "Diagnose" });
    const event = screen.getByLabelText("WAF event ID");
    const hint = screen.getByLabelText("WAF request ID hint");
    expect(button).toBeDisabled();
    fireEvent.change(event, { target: { value: "not-issued" } });
    expect(button).toBeDisabled();
    fireEvent.change(event, { target: { value: eventID } });
    fireEvent.change(hint, { target: { value: "client-request" } });
    expect(button).toBeDisabled();
    expect(api).not.toHaveBeenCalled();
    fireEvent.change(hint, { target: { value: "" } });
    fireEvent.click(button);
    expect(await screen.findByRole("alert")).toHaveTextContent("answered a different question");
    expect(screen.queryByLabelText("Diagnosis finding")).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: /Open Ask Jul|Review route correction/ }),
    ).not.toBeInTheDocument();
  });

  it("exports WAF context only after classification and refuses a mismatched scope", async () => {
    const eventId = "wev_0123456789abcdef0123456789abcdef";
    const policyDigest = `ev1:${"1".repeat(32)}:${"2".repeat(64)}`;
    const scope = "route-waf";
    const d = s1Finding();
    d.scope = { question: "waf", event_id: eventId, method: "", host: "", path: "" };
    d.code = "waf.event_observed";
    d.conclusion = "observed";
    d.evidence = [
      {
        type: "observed",
        source: "waf.investigation",
        waf_event: {
          event_id: eventId,
          outcome: "interrupted_request",
          mode: "block",
          enforcement: "enforced",
          decision: "policy_interruption",
          policy_digest: policyDigest,
          evaluation_scope: scope,
          phases_evaluated: ["request_headers"],
          would_interrupt: true,
          origin_reached: false,
          partial_response_delivered: false,
        },
      },
    ];
    let exportedScope = scope;
    const api = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      if (requestPath(input) === "/api/v1/diagnose") return Promise.resolve(json(d));
      expect(requestPath(input)).toBe("/api/v1/diagnose/waf-evaluation-context");
      expect(requestBody(init)).toEqual({
        target: d.target,
        event_id: eventId,
        policy_digest: policyDigest,
        operator_classified_benign: true,
      });
      return Promise.resolve(
        json({
          schema: "jul.waf-evaluation-context.v1",
          target: d.target,
          event_id: eventId,
          policy_digest: policyDigest,
          scope: exportedScope,
          expires_at: "2099-01-01T00:00:00Z",
          binding: "fixture-binding",
        }),
      );
    });
    globalThis.fetch = api;
    renderDiagnosePanel();
    selectDiagnostic("What did WAF record for this transaction?");
    fireEvent.change(screen.getByLabelText("WAF event ID"), { target: { value: eventId } });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    const exportButton = await screen.findByRole("button", { name: "Export WAF evaluation context" });
    expect(screen.getByText(/transaction enforcement enforced; decision policy interruption/)).toBeVisible();
    const classify = screen.getByRole("checkbox", { name: /suspected false positive/ });
    expect(exportButton).toBeDisabled();
    expect(api).toHaveBeenCalledTimes(1);
    fireEvent.click(classify);
    fireEvent.click(exportButton);
    expect(await screen.findByLabelText("WAF evaluation context")).toHaveTextContent(scope);
    fireEvent.click(classify);
    expect(screen.queryByLabelText("WAF evaluation context")).not.toBeInTheDocument();
    exportedScope = "global";
    fireEvent.click(classify);
    fireEvent.click(exportButton);
    expect(await screen.findByText(/exported scope differs/)).toBeVisible();
    expect(screen.queryByLabelText("WAF evaluation context")).not.toBeInTheDocument();
    expect(api).toHaveBeenCalledTimes(3);
  });

  it("keeps an incomplete WAF live check separate from evaluation and refuses malformed review input", async () => {
    const d = finding();
    d.scope = { question: "waf_verify", method: "", host: "", path: "" };
    d.code = "waf.verification_incomplete";
    d.waf_verification = {
      state: "unverified", authority: "managed", activation: 2, evaluation: "verified",
      publication: "confirmed", installed_policy: "matched", assets: "not_required",
      benign_exchange: "missing", protection_control: "expected_waf_interruption_missing", sibling_control: "not_checked",
    };
    const api = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      expect(requestBody(init)).toEqual({
        question: "waf_verify", waf_verification: { recovery: false, expected_benign_status: 200 },
      });
      return Promise.resolve(json(d));
    });
    globalThis.fetch = api;
    renderDiagnosePanel();
    selectDiagnostic("Is the reviewed WAF policy change or recovery verified?");
    const review = screen.getByLabelText("Signed WAF review JSON");
    expect(review.closest("label")).toHaveClass("sm:col-span-2");
    expect(screen.getByText(/Use the signed review from jul waf evaluate/)).toHaveClass(
      "sm:col-span-2",
    );
    expect(screen.getByLabelText("Verify exact recovery").closest("label")).toHaveClass(
      "sm:col-span-2",
    );
    const submit = screen.getByRole("button", { name: "Diagnose" });
    fireEvent.change(review, { target: { value: "not JSON" } });
    fireEvent.click(submit);
    expect(await screen.findByRole("alert")).toBeVisible();
    expect(api).not.toHaveBeenCalled();
    fireEvent.change(review, { target: { value: "" } });
    fireEvent.change(screen.getByLabelText("Expected benign HTTP status"), { target: { value: "200" } });
    fireEvent.click(submit);
    expect(await screen.findByRole("heading", { name: "WAF verification: unverified" })).toBeVisible();
    expect(screen.getByText("expected waf interruption missing")).toBeVisible();
  });

  it.each([
    { control: "rate_limit", phase: "request", category: "rate", status: 429,
      route_policy_bound: true },
    { control: "upstream_admission", phase: "before_upstream_dispatch", category: "refused",
      status: 503, reason: "admission_rejected" },
    { control: "download_pacing", phase: "before_upstream_dispatch", category: "transition",
      status: 503, reason: "download_transition" },
    { control: "upload_pacing", phase: "before_upstream_dispatch", category: "unsupported_method",
      status: 405, reason: "upload_unsupported_method" },
    { control: "upload_pacing", phase: "before_upstream_dispatch", category: "unsupported_deadline",
      status: 503, reason: "upload_unsupported_deadline" },
  ])("requires a traffic request ID and renders $control $category evidence", async ({ status, ...evidence }) => {
    globalThis.fetch = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      expect(requestBody(init)).toEqual({
        question: "traffic",
        method: "GET",
        host: "127.0.0.1:18081",
        path: "/rate/",
        request_id: "traffic-id",
      });
      return Promise.resolve(
        json({
          ...finding(),
          scope: {
            question: "traffic",
            method: "GET",
            host: "127.0.0.1:18081",
            path: "/rate/",
            request_id: "traffic-id",
          },
          code: "traffic.decision_observed",
          conclusion: "observed",
          evidence: [
            {
              type: "observed",
              source: "access_log.tail",
              status,
              traffic_decision: {
                decision: "refused",
                ...evidence,
              },
            },
          ],
        }),
      );
    });
    renderDiagnosePanel();
    selectDiagnostic("Which traffic control decided this request?");
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "127.0.0.1:18081" },
    });
    fireEvent.change(screen.getByLabelText("Path (no query)"), { target: { value: "/rate/" } });
    const button = screen.getByRole("button", { name: "Diagnose" });
    expect(button).toBeDisabled();
    fireEvent.change(screen.getByLabelText("Request ID (X-Request-ID)"), {
      target: { value: "traffic-id" },
    });
    fireEvent.click(button);
    expect(await screen.findByLabelText("Traffic-control evidence")).toHaveTextContent(
      `${evidence.control}: refused (${evidence.category}) at ${evidence.phase}; client status ${String(status)}`,
    );
    if (evidence.route_policy_bound) {
      expect(screen.getByLabelText("Traffic-control evidence")).toHaveTextContent(
        "current route rate policy matched the recorded local decision",
      );
    }
    expect(screen.getByLabelText("Next check")).toBeInTheDocument();
    expect(screen.queryByLabelText("Simulated route")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Open Ask Jul/ })).not.toBeInTheDocument();
  });

  it("diagnoses a standalone upstream pool without route fields or Ask Jul handoff", async () => {
    const d: Diagnosis = {
      ...finding(),
      code: "upstream.eligible",
      conclusion: "observed",
      scope: {
        question: "upstream",
        pool: "api",
        pool_scheme: "http",
        method: "",
        host: "",
        path: "",
      },
      evidence: [
        {
          type: "observed",
          source: "upstream.pool",
          member_health: {
            backend: "127.0.0.1:18083",
            eligible: true,
            active: "healthy",
            circuit: "available",
            at_capacity: false,
            probe_passed: true,
            probe_http_status: 200,
            probe_policy_bound: true,
            probe_direct_passes: 2,
            probe_direct_pass_since: "2026-12-13T19:59:59Z",
          },
          time: "2026-12-13T20:00:00Z",
        },
      ],
    };
    const api = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      expect(requestBody(init)).toEqual({ question: "upstream", pool: "api", pool_scheme: "http" });
      return Promise.resolve(json(d));
    });
    globalThis.fetch = api;
    renderDiagnosePanel();
    selectDiagnostic("Is this upstream pool eligible to serve?");
    const button = screen.getByRole("button", { name: "Diagnose" });
    fireEvent.change(screen.getByLabelText("Upstream pool"), { target: { value: "not/a/pool" } });
    expect(button).toBeDisabled();
    fireEvent.change(screen.getByLabelText("Upstream pool"), { target: { value: "api" } });
    fireEvent.click(button);
    expect(await screen.findByLabelText("Serving pool health")).toHaveTextContent(
      "127.0.0.1:18083: active healthy; circuit available; eligible; last probe passed",
    );
    expect(screen.getByLabelText("Serving pool health")).toHaveTextContent("HTTP status 200");
    expect(screen.getByLabelText("Serving pool health")).toHaveTextContent(
      "current HTTP probe policy matched; direct passes 2 since 2026-12-13T19:59:59Z",
    );
    expect(screen.getByLabelText("Next check")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Open Ask Jul/ })).not.toBeInTheDocument();
  });

  it("diagnoses one exact managed apply without request fields or provider handoff", async () => {
    const d: Diagnosis = {
      ...finding(),
      code: "reload.outcome_observed",
      conclusion: "observed",
      summary: "The exact receipt matches current serving status.",
      scope: {
        question: "reload",
        apply_id: "rl_abcdef123456_4",
        method: "",
        host: "",
        path: "",
      },
      evidence: [
        {
          type: "observed",
          source: "managed_apply.ledger",
          fact: "apply_receipt",
          detail: "The exact apply ID was read from the native process-local ledger.",
        },
        {
          type: "observed",
          source: "runtime.status",
          fact: "serving_status",
          detail: "Current serving identity was read independently.",
        },
      ],
      reload: {
        apply_id: "rl_abcdef123456_4",
        receipt_available: true,
        state: "terminal",
        mode: "hot",
        outcome: "applied_live",
        terminal: true,
        persisted: true,
        published: true,
        serving_version: "ev1:abc",
        serving_relation: "current",
        http: { status: "ok", duration_ms: 10 },
      },
    };
    const api = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      const body = requestBody(init);
      if (body.question !== "reload") {
        expect(body.request_id).toBe("previous-request");
        return Promise.resolve(json(finding()));
      }
      expect(body).toEqual({ question: "reload", apply_id: "rl_abcdef123456_4" });
      return Promise.resolve(json(d));
    });
    globalThis.fetch = api;
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "127.0.0.1" },
    });
    fireEvent.change(screen.getByLabelText("Path (no query)"), {
      target: { value: "/api/" },
    });
    fireEvent.change(screen.getByLabelText("Request ID (X-Request-ID)"), {
      target: { value: "previous-request" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    await screen.findByText("evidence.target_unattributed");
    selectDiagnostic("What happened to this exact managed apply?");
    expect(screen.getByText("A preflight diagnosis reference also works here.")).toHaveClass(
      "sm:col-span-2",
      "text-xs",
      "text-jul-muted",
    );
    expect(screen.getByLabelText("Exact managed apply ID").closest("form")).toHaveClass(
      "grid-cols-1",
      "sm:grid-cols-2",
    );
    fireEvent.change(screen.getByLabelText("Exact managed apply ID"), {
      target: { value: "rl_abcdef123456_4" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    expect(await screen.findByLabelText("Exact apply receipt")).toHaveTextContent(
      "terminal / applied_live",
    );
    expect(screen.getByLabelText("Reload evidence")).toHaveTextContent("managed_apply.ledger");
    expect(screen.getByText("current", { exact: true })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Open Ask Jul/ })).not.toBeInTheDocument();
    expect(api).toHaveBeenCalledTimes(2);
  });

  it("sends the scope and renders simulation, observation and attribution separately", async () => {
    const bodies: unknown[] = [];
    globalThis.fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      expect(input).toBe("/api/v1/diagnose");
      if (typeof init?.body !== "string") throw new Error("expected JSON body");
      bodies.push(JSON.parse(init.body));
      return Promise.resolve(json(finding()));
    });
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Method"), { target: { value: "get" } });
    fireEvent.change(screen.getByLabelText("Scheme"), { target: { value: "https" } });
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: " 127.0.0.1:18081 " },
    });
    fireEvent.change(screen.getByLabelText("Path (no query)"), { target: { value: "/api/" } });
    fireEvent.change(screen.getByLabelText("Request ID (X-Request-ID)"), {
      target: { value: "diag-s1" },
    });
    fireEvent.change(screen.getByLabelText("Intended target (optional)"), {
      target: { value: "http://127.0.0.1:18083" },
    });
    fireEvent.change(screen.getByLabelText("Sent under boot_id (optional)"), {
      target: { value: "boot-1" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    await screen.findByLabelText("Diagnosis finding");
    expect(bodies[0]).toEqual({
      method: "GET",
      scheme: "https",
      host: "127.0.0.1:18081",
      path: "/api/",
      request_id: "diag-s1",
      intended_target: "http://127.0.0.1:18083",
      sent_under: { boot_id: "boot-1" },
    });
    expect(screen.getByText("evidence.target_unattributed")).toBeInTheDocument();
    expect(screen.getByLabelText("Simulated route")).toHaveTextContent(
      "exact /api/ on 127.0.0.1:18081 → proxy http://127.0.0.1:18082 (intended target: differs)",
    );
    expect(screen.getByLabelText("Observed request")).toHaveTextContent(
      "status 502 upstream_reason upstream_connect_failed",
    );
    expect(screen.getByLabelText("Observed request")).toHaveTextContent(
      "tail evicted older records",
    );
    expect(screen.getByText("unattributed")).toBeInTheDocument();
    expect(screen.getByLabelText("Limitations")).toHaveTextContent("no upstream identity");
    expect(screen.getByLabelText("Next check")).toHaveTextContent("Jul sends nothing");
    expect(screen.getByLabelText("Next check")).toHaveTextContent("[status:read]");
    expect(screen.getByText(/provider not_used/)).toBeInTheDocument();
  });

  it("asks the cache question and renders policy and decisions apart from the route", async () => {
    const bodies: unknown[] = [];
    globalThis.fetch = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      bodies.push(requestBody(init));
      return Promise.resolve(json(cacheFinding()));
    });
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Intended target (optional)"), {
      target: { value: "http://127.0.0.1:18083" },
    });
    selectDiagnostic("Why did the cache bypass, store or reuse it?");
    expect(screen.queryByLabelText("Intended target (optional)")).not.toBeInTheDocument();
    expect(screen.queryByRole("note")).not.toBeInTheDocument();
    // The freshness binding applies to an earlier request on either question.
    fireEvent.change(screen.getByLabelText("Request ID (X-Request-ID)"), {
      target: { value: "diag-c1" },
    });
    fireEvent.change(screen.getByLabelText("Sent under serving_version (optional)"), {
      target: { value: "ev1:abc" },
    });
    fireEvent.change(screen.getByLabelText("Sent under boot_id (optional)"), {
      target: { value: "boot-1" },
    });
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "127.0.0.1:18081" },
    });
    fireEvent.change(screen.getByLabelText("Path (no query)"), { target: { value: "/api/" } });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    await screen.findByLabelText("Diagnosis finding");
    expect(bodies[0]).toEqual({
      question: "cache",
      method: "GET",
      host: "127.0.0.1:18081",
      path: "/api/",
      request_id: "diag-c1",
      sent_under: { serving_version: "ev1:abc", boot_id: "boot-1" },
    });
    expect(screen.getByLabelText("Simulated route")).toHaveTextContent("exact /api/");
    expect(screen.getByLabelText("Simulated route")).not.toHaveTextContent("cache enabled");
    expect(screen.getByLabelText("Simulated route")).not.toHaveTextContent("intended target");
    expect(screen.getByLabelText("Cache policy")).toHaveTextContent(
      "cache enabled, location cache on, action cacheable, method cacheable, cookie bypass configured, decision samples on",
    );
    expect(screen.getByLabelText("Cache decisions")).toHaveTextContent(
      "cookie_bypass (bypass stage) for 127.0.0.1:18081 /api/ with a query at 2026-12-13T20:00:00Z — made for this request",
    );
    expect(screen.getByLabelText("Cache decisions")).toHaveTextContent(
      "response_stored (publication stage) for 127.0.0.1:18081 /api/ — made by a background refresh this request triggered",
    );
    expect(screen.getByLabelText("Cache decisions")).toHaveTextContent(
      /response_stored \(publication stage\) for 127\.0\.0\.1:18081 \/api\/ — made by a background refresh$/,
    );
    expect(screen.queryByText(/Upstream attribution/)).not.toBeInTheDocument();
    expect(screen.getByLabelText("Next check")).toHaveTextContent("[cache:inspect]");
    expect(screen.queryByLabelText("Route correction proposal")).toBeNull();

    selectDiagnostic("Which route and upstream handled it?");
    expect(screen.queryByLabelText("Diagnosis finding")).not.toBeInTheDocument();
    expect(screen.getByLabelText("Intended target (optional)")).toHaveValue(
      "http://127.0.0.1:18083",
    );
  });

  it("offers a scoped cache preview only while the exact finding is current", async () => {
    const selector = { kind: "exact_url" as const, url: "http://127.0.0.1:18081/api/", route_id: "api" };
    globalThis.fetch = vi.fn(() => Promise.resolve(json({
      ...cacheFinding(),
      code: "cache.reuse_refused_observed",
      cache_purge_review: { selector, token: "diagnosis-token" },
    })));
    renderDiagnosePanel();
    selectDiagnostic("Why did the cache bypass, store or reuse it?");
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "127.0.0.1:18081" },
    });
    fireEvent.change(screen.getByLabelText("Path (no query)"), { target: { value: "/api/" } });
    fireEvent.change(screen.getByLabelText("Request ID (X-Request-ID)"), {
      target: { value: "diag-c1" },
    });
    fireEvent.click(screen.getByRole("button", { name: /^Diagnose$/ }));
    expect(await screen.findByText("Review exact URL cache invalidation")).toBeInTheDocument();
    expect(await screen.findByText(selector.url)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Confirm & invalidate" })).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Path (no query)"), { target: { value: "/other" } });
    expect(screen.queryByText("Review exact URL cache invalidation")).not.toBeInTheDocument();
  });

  it("explains that a cache diagnosis without cache:inspect shows the policy only", () => {
    const permissions = ["status:read", "observability:read"];
    render(
      <PermissionContext.Provider
        value={{
          identity: null,
          isLoading: false,
          ready: true,
          has: (p) => permissions.includes(p),
        }}
      >
        <MemoryRouter>
          <DiagnosisHandoffProvider>
            <DiagnosePanel />
          </DiagnosisHandoffProvider>
        </MemoryRouter>
      </PermissionContext.Provider>,
    );
    selectDiagnostic("Why did the cache bypass, store or reuse it?");
    expect(screen.getByRole("note")).toHaveTextContent(
      "Without cache:inspect the finding shows the serving cache policy only",
    );
  });

  it.each(["current", "stale"] as const)("rechecks a %s lifecycle cache shortcut without selecting a purge", async (freshness) => {
    const d: Diagnosis = {
      ...finding(),
      code: "lifecycle.exchange_observed",
      conclusion: "observed",
      scope: { method: "GET", host: "127.0.0.1:18081", path: "/api/", request_id: "diag-c1", question: "lifecycle" },
      lifecycle: {
        route_id: "api", status: 200, last_observed_stage: "cache",
        terminal_state: "response_status_recorded", dispatch_state: "not_run",
        cache_state: "observed", waf_state: "unavailable", attempts_total: 0,
      },
      cache_tool_context: { host: "127.0.0.1:18081", route_id: "api" },
    };
    const fetcher = vi.fn<(input: RequestInfo | URL, init?: RequestInit) => Promise<Response>>()
      .mockResolvedValueOnce(json(d))
      .mockResolvedValueOnce(json(freshness === "current" ? d : {
        ...d, code: "evidence.stale_generation", freshness: { ...d.freshness, state: freshness }, cache_tool_context: undefined,
      }));
    globalThis.fetch = fetcher;
    renderDiagnosePanel();
    selectDiagnostic("What happened in this exact request?");
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), { target: { value: d.scope.host } });
    fireEvent.change(screen.getByLabelText("Path (no query)"), { target: { value: d.scope.path } });
    fireEvent.change(screen.getByLabelText("Request ID (X-Request-ID)"), { target: { value: d.scope.request_id } });
    fireEvent.click(screen.getByRole("button", { name: /^Diagnose$/ }));
    expect(await screen.findByLabelText("Exact request lifecycle")).toHaveTextContent("Upstream dispatch: not run");
    fireEvent.click(await screen.findByRole("button", { name: "Open Cache Invalidation" }));
    if (freshness === "current") {
      const panel = await screen.findByLabelText("Scoped cache invalidation");
      expect(panel).toHaveTextContent("Diagnosed host 127.0.0.1:18081, route api");
      for (const input of within(panel).getAllByRole("textbox")) expect(input).toHaveValue("");
    } else {
      expect(await screen.findByRole("alert")).toHaveTextContent("cache context is stale");
      expect(screen.queryByLabelText("Scoped cache invalidation")).not.toBeInTheDocument();
    }
    expect(fetcher.mock.calls.map(([input]) => requestPath(input))).toEqual(["/api/v1/diagnose", "/api/v1/diagnose"]);
    expect(requestBody(fetcher.mock.calls[1]?.[1])).toMatchObject({ sent_under: d.target, path: "/api/" });
  });

  it("shows an upstream pool and a missing route without inventing a target", async () => {
    const d = finding();
    d.evidence = [
      {
        type: "simulated",
        source: "router.explain",
        against: "serving",
        selected: {
          listen: "l",
          match_type: "prefix",
          match: "/",
          action: "proxy",
          upstream: "pool",
        },
      },
      { type: "simulated", source: "router.explain", detail: "no listener accepts the host" },
    ];
    d.limitations = null;
    d.next_check = { confirm: "Check the listener.", jul: null };
    globalThis.fetch = vi.fn(() => Promise.resolve(json(d)));
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "h" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    await screen.findByLabelText("Diagnosis finding");
    expect(screen.getByLabelText("Simulated route")).toHaveTextContent("upstream pool");
    expect(screen.getByLabelText("Simulated route")).toHaveTextContent(
      "No route selected: no listener accepts the host",
    );
    expect(screen.queryByLabelText("Limitations")).not.toBeInTheDocument();
  });

  it("renders attempts and the responder apart from the outcome", async () => {
    const d = finding();
    d.code = "route.selection_observed";
    d.conclusion = "observed";
    d.attribution = "observed";
    d.target = { ...d.target, generation: 3 };
    d.evidence = [
      {
        type: "observed",
        source: "access_log.tail",
        fact: "outcome",
        method: "GET",
        host: "127.0.0.1",
        path: "/api/v1",
        status: 200,
        generation: 3,
        attempts_total: 5,
        attempts_truncated: true,
      },
      {
        type: "observed",
        source: "access_log.tail",
        fact: "attempt",
        attempt: { n: 1, backend: "127.0.0.1:18083", outcome: "upstream_connect_failed" },
      },
      {
        type: "observed",
        source: "access_log.tail",
        fact: "attempt",
        attempt: { n: 2, backend: "127.0.0.1:18084", outcome: "response", status: 200 },
      },
      {
        type: "observed",
        source: "access_log.tail",
        fact: "responder",
        responder: "127.0.0.1:18084",
      },
    ];
    globalThis.fetch = vi.fn(() => Promise.resolve(json(d)));
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "h" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    await screen.findByLabelText("Diagnosis finding");
    const observed = screen.getByLabelText("Observed request");
    expect(observed).toHaveTextContent(
      "status 200 in generation 3; 5 upstream attempt(s) (truncated)",
    );
    expect(observed).not.toHaveTextContent("127.0.0.1:18084");
    const attempts = screen.getByLabelText("Upstream attempts");
    expect(attempts).toHaveTextContent(
      "Attempt 1: 127.0.0.1:18083 upstream_connect_failed (no response)",
    );
    expect(attempts).toHaveTextContent("Attempt 2: 127.0.0.1:18084 response 200");
    expect(attempts).toHaveTextContent("Responded: 127.0.0.1:18084");
    expect(screen.getByText(/generation 3 · freshness/)).toBeInTheDocument();
  });

  it("renders a correlated backend TLS failure without a responder", async () => {
    const d = finding();
    d.evidence = [
      {
        type: "observed",
        source: "access_log.tail",
        fact: "attempt",
        attempt: {
          n: 1,
          backend: "127.0.0.1:8443",
          outcome: "upstream_tls_identity",
          tls_failure: "hostname_mismatch",
        },
      },
    ];
    globalThis.fetch = vi.fn(() => Promise.resolve(json(d)));
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "h" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    const attempts = await screen.findByLabelText("Upstream attempts");
    expect(attempts).toHaveTextContent(
      "127.0.0.1:8443 upstream_tls_identity; backend TLS: hostname_mismatch (no response)",
    );
    expect(attempts).not.toHaveTextContent("Responded:");
  });

  it("does not render a missing attempt count as zero", async () => {
    const d = finding();
    d.evidence = [
      {
        type: "observed",
        source: "access_log.tail",
        fact: "outcome",
        method: "GET",
        host: "127.0.0.1",
        path: "/api/v1",
        status: 200,
        generation: 3,
      },
    ];
    globalThis.fetch = vi.fn(() => Promise.resolve(json(d)));
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "h" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    await screen.findByLabelText("Diagnosis finding");
    const observed = screen.getByLabelText("Observed request");
    expect(observed).toHaveTextContent(
      "status 200 in generation 3; upstream attempt count unavailable",
    );
    expect(observed).not.toHaveTextContent("0 upstream attempt(s)");
  });

  it.each(["admission_rejected", "no_eligible_backend"] as const)(
    "renders explicit %s evidence as zero attempts",
    async (reason) => {
      const d = finding();
      d.evidence = [
        {
          type: "observed",
          source: "access_log.tail",
          fact: "outcome",
          method: "GET",
          host: "127.0.0.1",
          path: "/api/v1",
          status: 503,
          generation: 3,
          upstream_not_attempted: reason,
        },
      ];
      globalThis.fetch = vi.fn(() => Promise.resolve(json(d)));
      renderDiagnosePanel();
      fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
        target: { value: "h" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
      const observed = await screen.findByLabelText("Observed request");
      expect(observed).toHaveTextContent(`0 upstream attempts (${reason})`);
      expect(observed).not.toHaveTextContent("upstream attempt count unavailable");
    },
  );

  it("reports server errors and rejects responses that are not a finding", async () => {
    globalThis.fetch = vi.fn(() =>
      Promise.resolve(
        json({ error: { code: "rate_limited", message: "a diagnosis is already running" } }, 429),
      ),
    );
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "h" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("already running");

    globalThis.fetch = vi.fn(() => Promise.resolve(json({ schema: "other" })));
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    await waitFor(() => {
      expect(screen.getByRole("alert")).toHaveTextContent("not a jul.diagnosis.v1 finding");
    });
  });

  it("cancels an in-flight diagnosis without producing a finding", async () => {
    let aborted = false;
    globalThis.fetch = vi.fn(
      (_input: RequestInfo | URL, init?: RequestInit) =>
        new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener("abort", () => {
            aborted = true;
            reject(new DOMException("aborted", "AbortError"));
          });
        }),
    );
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "h" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    expect(screen.getByRole("status")).toHaveTextContent("Diagnosing");
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => {
      expect(aborted).toBe(true);
    });
    expect(screen.getByRole("alert")).toHaveTextContent("No finding was produced");
    expect(screen.queryByLabelText("Diagnosis finding")).not.toBeInTheDocument();
  });

  it("revalidates, displays the full native assessment, and exports only the typed patch", async () => {
    const calls: Array<{ path: string; body: Record<string, unknown> }> = [];
    globalThis.fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const path = requestPath(input);
      const body = requestBody(init);
      calls.push({ path, body });
      if (path === "/api/v1/diagnose") return Promise.resolve(json(s1Finding()));
      return Promise.resolve(json(routeProposal(body.action as "review" | "export")));
    });
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "127.0.0.1:18081" },
    });
    fireEvent.change(screen.getByLabelText("Path (no query)"), { target: { value: "/api/" } });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    await screen.findByLabelText("Diagnosis finding");
    fireEvent.click(screen.getByRole("button", { name: "Review route correction" }));
    expect(
      await screen.findAllByText(/1 route removal; 65 value-free lifecycle projections/),
    ).not.toHaveLength(0);
    expect(
      screen.getByText(/Native diff also contains 65 modification entries/),
    ).toBeInTheDocument();
    expect(screen.getByText(/value-free wildcard lifecycle projections/)).toBeInTheDocument();
    expect(screen.getByText("Full native diff, validation and lifecycle")).toBeInTheDocument();
    expect(screen.getByText(/never applies, stages, reloads or persists/)).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Revalidate and export patch" }));
    expect(await screen.findByLabelText("Typed patch export")).toHaveTextContent(
      '"op": "location_remove"',
    );
    expect(calls.map((call) => call.path)).toEqual([
      "/api/v1/diagnose",
      "/api/v1/diagnose/proposal",
      "/api/v1/diagnose/proposal",
    ]);
    expect(calls[1]?.body).toMatchObject({ action: "review" });
    expect(calls[2]?.body).toMatchObject({
      action: "export",
      base_version: "base-123",
      authority: { config_authority: "file_owned", drift: false },
    });
    expect(calls.some((call) => call.path.includes("/apply") || call.path.includes("/stage"))).toBe(
      false,
    );
  });

  it("invalidates proposal evidence when diagnosis inputs change", async () => {
    globalThis.fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const path = requestPath(input);
      if (path === "/api/v1/diagnose") return Promise.resolve(json(s1Finding()));
      const body = requestBody(init) as { action: "review" | "export" };
      return Promise.resolve(json(routeProposal(body.action)));
    });
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "127.0.0.1:18081" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    await screen.findByLabelText("Diagnosis finding");
    fireEvent.click(screen.getByRole("button", { name: "Review route correction" }));
    await screen.findByLabelText("Route correction proposal");
    fireEvent.change(screen.getByLabelText("Path (no query)"), { target: { value: "/other/" } });
    expect(screen.queryByLabelText("Route correction proposal")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Diagnosis finding")).not.toBeInTheDocument();
  });

  it("reports stale export evidence without exposing a patch", async () => {
    globalThis.fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      if (requestPath(input) === "/api/v1/diagnose") return Promise.resolve(json(s1Finding()));
      if (requestBody(init).action === "export") {
        return Promise.resolve(
          json({ error: { code: "stale_evidence", message: "Run Diagnose again." } }, 409),
        );
      }
      return Promise.resolve(json(routeProposal("review")));
    });
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "127.0.0.1:18081" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    fireEvent.click(await screen.findByRole("button", { name: "Review route correction" }));
    fireEvent.click(await screen.findByRole("button", { name: "Revalidate and export patch" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Run Diagnose again.");
    expect(screen.queryByLabelText("Typed patch export")).not.toBeInTheDocument();
  });

  it("cancels a pending proposal and can reject a later review without exporting", async () => {
    let aborted = false;
    let pending = true;
    const calls: string[] = [];
    globalThis.fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      if (requestPath(input) === "/api/v1/diagnose") return Promise.resolve(json(s1Finding()));
      calls.push(String(requestBody(init).action));
      if (pending) {
        return new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener("abort", () => {
            aborted = true;
            reject(new DOMException("aborted", "AbortError"));
          });
        });
      }
      return Promise.resolve(json(routeProposal("review")));
    });
    renderDiagnosePanel();
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "127.0.0.1:18081" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    fireEvent.click(await screen.findByRole("button", { name: "Review route correction" }));
    fireEvent.click(await screen.findByRole("button", { name: "Cancel" }));
    await waitFor(() => {
      expect(aborted).toBe(true);
    });
    expect(screen.getByRole("alert")).toHaveTextContent("No patch was exported");
    pending = false;
    fireEvent.click(screen.getByRole("button", { name: "Review route correction" }));
    fireEvent.click(await screen.findByRole("button", { name: "Reject proposal" }));
    expect(
      screen.queryByRole("button", { name: "Revalidate and export patch" }),
    ).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Typed patch export")).not.toBeInTheDocument();
    expect(calls).toEqual(["review", "review"]);
  });

  it.each(["review", "export"] as const)(
    "discards a pending %s when Diagnose runs again",
    async (action) => {
      let diagnoses = 0;
      let aborted = false;
      let release: (() => void) | undefined;
      globalThis.fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        if (requestPath(input) === "/api/v1/diagnose") {
          diagnoses++;
          const next = s1Finding();
          next.target = { ...next.target, generation: 3 + diagnoses };
          return Promise.resolve(json(next));
        }
        const requested = requestBody(init).action as "review" | "export";
        if (requested !== action) return Promise.resolve(json(routeProposal(requested)));
        init?.signal?.addEventListener("abort", () => {
          aborted = true;
        });
        // The stale response still arrives after the new finding.
        return new Promise<Response>((resolve) => {
          release = () => {
            resolve(json(routeProposal(action)));
          };
        });
      });
      renderDiagnosePanel();
      fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
        target: { value: "127.0.0.1:18081" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
      fireEvent.click(await screen.findByRole("button", { name: "Review route correction" }));
      if (action === "export") {
        fireEvent.click(await screen.findByRole("button", { name: "Revalidate and export patch" }));
      }
      await waitFor(() => {
        expect(release).toBeDefined();
      });
      fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
      await waitFor(() => {
        expect(diagnoses).toBe(2);
      });
      expect(aborted).toBe(true);
      await screen.findByRole("button", { name: "Review route correction" });
      release?.();
      await new Promise((resolve) => setTimeout(resolve, 0));
      expect(
        screen.queryByText("Full native diff, validation and lifecycle"),
      ).not.toBeInTheDocument();
      expect(
        screen.queryByRole("button", { name: "Revalidate and export patch" }),
      ).not.toBeInTheDocument();
      expect(screen.queryByLabelText("Typed patch export")).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Review route correction" })).toBeEnabled();
    },
  );

  it("clears a reviewed proposal when the permission identity changes", async () => {
    const makeIdentity = (principal: string, permissions: string[]): Identity => ({
      principal,
      role: "operator",
      token_id: principal,
      permissions,
      legacy: false,
    });
    const renderAs = (identity: Identity) => (
      <PermissionContext.Provider
        value={{
          identity,
          isLoading: false,
          ready: true,
          has: (permission) => identity.permissions.includes(permission),
        }}
      >
        <MemoryRouter>
          <DiagnosisHandoffProvider>
            <DiagnosePanel />
          </DiagnosisHandoffProvider>
        </MemoryRouter>
      </PermissionContext.Provider>
    );
    globalThis.fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const path = requestPath(input);
      if (path === "/api/v1/diagnose") return Promise.resolve(json(s1Finding()));
      const body = requestBody(init) as { action: "review" | "export" };
      return Promise.resolve(json(routeProposal(body.action)));
    });
    const { rerender } = render(
      renderAs(
        makeIdentity("operator-a", [
          "status:read",
          "observability:read",
          "config:write",
          "config:raw",
        ]),
      ),
    );
    selectDiagnostic("Which route and upstream handled it?");
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "127.0.0.1:18081" },
    });
    fireEvent.change(screen.getByLabelText("Path (no query)"), { target: { value: "/api/" } });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    await screen.findByLabelText("Diagnosis finding");
    fireEvent.click(screen.getByRole("button", { name: "Review route correction" }));
    await screen.findByLabelText("Route correction proposal");

    rerender(renderAs(makeIdentity("operator-b", ["status:read", "observability:read"])));
    await waitFor(() => {
      expect(screen.queryByLabelText("Route correction proposal")).not.toBeInTheDocument();
      expect(screen.queryByLabelText("Diagnosis finding")).not.toBeInTheDocument();
    });
  });

  it("is denied without status:read and sends nothing", () => {
    const f = vi.fn();
    globalThis.fetch = f;
    render(
      <MemoryRouter>
        <PermissionContext.Provider
          value={{ identity: null, isLoading: false, ready: true, has: () => false }}
        >
          <DiagnosisHandoffProvider>
            <DiagnosePanel />
          </DiagnosisHandoffProvider>
        </PermissionContext.Provider>
      </MemoryRouter>,
    );
    expect(screen.getByRole("status")).toHaveTextContent("status:read");
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
    expect(f).not.toHaveBeenCalled();
  });

  it("loads Diagnose as an Operations tab", async () => {
    globalThis.fetch = vi.fn(() => Promise.resolve(json({})));
    render(
      <MemoryRouter>
        <DiagnosisHandoffProvider>
          <OperationsPanel tab="diagnose" />
        </DiagnosisHandoffProvider>
      </MemoryRouter>,
    );
    expect(screen.getByRole("link", { name: "Diagnose" })).toHaveAttribute("aria-current", "page");
    expect(await screen.findByRole("heading", { name: "Diagnose" })).toBeInTheDocument();
  });
});
