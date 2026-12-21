/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { DiagnosePanel } from "@/features/operations/DiagnosePanel.tsx";
import { OperationsPanel } from "@/features/operations/OperationsPanel.tsx";
import { DiagnosisHandoffProvider } from "@/features/operations/DiagnosisHandoffProvider.tsx";
import { PermissionContext } from "@/auth/usePermission.ts";
import { authToken, type Diagnosis, type Identity } from "@/api/client.ts";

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
  return render(
    <MemoryRouter>
      <DiagnosisHandoffProvider>
        <DiagnosePanel />
      </DiagnosisHandoffProvider>
    </MemoryRouter>,
  );
}

describe("diagnose panel", () => {
  it("requires exactly one WAF selector and suppresses a forged route handoff", async () => {
    const api = vi.fn((_input: RequestInfo | URL, init?: RequestInit) => {
      expect(requestBody(init)).toEqual({ question: "waf", event_id: eventID });
      return Promise.resolve(json(s1Finding()));
    });
    const eventID = "wev_0123456789abcdef0123456789abcdef";
    globalThis.fetch = api;
    renderDiagnosePanel();
    fireEvent.click(screen.getByLabelText("What did WAF record for this transaction?"));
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

  it("requires a traffic request ID and renders only its authorized owner evidence", async () => {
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
              status: 429,
              traffic_decision: {
                control: "rate_limit",
                phase: "request",
                decision: "refused",
                category: "rate",
              },
            },
          ],
        }),
      );
    });
    renderDiagnosePanel();
    fireEvent.click(screen.getByLabelText("Which traffic control refused this request?"));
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
      "rate_limit: refused (rate) at request; client status 429",
    );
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
    fireEvent.click(screen.getByLabelText("Is this upstream pool eligible to serve?"));
    const button = screen.getByRole("button", { name: "Diagnose" });
    fireEvent.change(screen.getByLabelText("Upstream pool"), { target: { value: "not/a/pool" } });
    expect(button).toBeDisabled();
    fireEvent.change(screen.getByLabelText("Upstream pool"), { target: { value: "api" } });
    fireEvent.click(button);
    expect(await screen.findByLabelText("Serving pool health")).toHaveTextContent(
      "127.0.0.1:18083: active healthy; circuit available; eligible; last probe passed",
    );
    expect(screen.getByLabelText("Next check")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Open Ask Jul/ })).not.toBeInTheDocument();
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
    fireEvent.click(screen.getByLabelText("Why did the cache bypass, store or reuse it?"));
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

    fireEvent.click(screen.getByLabelText("Which route and upstream handled it?"));
    expect(screen.queryByLabelText("Diagnosis finding")).not.toBeInTheDocument();
    expect(screen.getByLabelText("Intended target (optional)")).toHaveValue(
      "http://127.0.0.1:18083",
    );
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
    fireEvent.click(screen.getByLabelText("Why did the cache bypass, store or reuse it?"));
    expect(screen.getByRole("note")).toHaveTextContent(
      "Without cache:inspect the finding shows the serving cache policy only",
    );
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
    expect(await screen.findByRole("heading", { name: "Diagnose a request" })).toBeInTheDocument();
  });
});
