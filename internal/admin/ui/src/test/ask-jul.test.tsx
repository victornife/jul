/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import { DiagnosisSchema } from "@/api/diagnosis.ts";
import { PermissionContext, type PermissionState } from "@/auth/usePermission.ts";
import { AskJulPanel } from "@/features/help/AskJulPanel.tsx";
import { citationProvenance, fitConversation } from "@/features/help/askJulConversation.ts";
import { findingContextForAskJul } from "@/features/operations/diagnosisHandoff.ts";
import { DiagnosisHandoffProvider } from "@/features/operations/DiagnosisHandoffProvider.tsx";
import { DiagnosePanel } from "@/features/operations/DiagnosePanel.tsx";

const build = {
  product: "Jul.IA",
  version: "v2.5.0",
  commit: "a".repeat(40),
  dirty: false,
  os: "linux",
  arch: "amd64",
  manifest_digest: "b".repeat(64),
  capabilities: { ask_jul: true, importer: false },
};

const overview = {
  build,
  manifest_digest: build.manifest_digest,
  topics: 270,
  provider: {
    state: "enabled",
    destination: "https://api.example.test/v1/chat/completions",
    model: "test-model",
    credential_owner: "deployment-admin",
  },
  starters: [{ id: "first-proxy", text: "How do I start a first reverse proxy?" }],
  limits: {
    question_bytes: 2048,
    context_turns: 3,
    carried_answer_bytes: 600,
    context_bytes: 4096,
    carried_topics: 6,
    preview_seconds: 120,
    deadline_seconds: 15,
  },
};

function providerQuestion() {
  return {
    question: "Why does my request match this route?",
    conversation: [],
    build,
    sources: [
      {
        topic_id: "route-selection",
        source: "docs/core-http.md",
        anchor: "location-selection",
        digest: "c".repeat(64),
        content: "Route selection is evaluated in a fixed order.",
      },
    ],
  };
}

const preview = {
  token: "preview-token",
  expires_at: "2026-12-11T12:02:00Z",
  question_id: "",
  destination: overview.provider.destination,
  model: overview.provider.model,
  credential_owner: "deployment-admin",
  question: "Why does my request match this route?",
  conversation: [],
  carried_topic_ids: ["route-selection"],
  payload: {
    model: overview.provider.model,
    messages: [
      { role: "system", content: "fixed" },
      { role: "user", content: JSON.stringify(providerQuestion()) },
    ],
    stream: false,
    max_tokens: 1024,
  },
  request_bytes: 512,
  sources: [
    {
      topic_id: "route-selection",
      heading: "Location selection",
      source: "docs/core-http.md",
      anchor: "location-selection",
      source_digest: "c".repeat(64),
      source_commit: build.commit,
      source_pinned: true,
      release: build.version,
      verified_release: false,
    },
  ],
  build,
  manifest_digest: build.manifest_digest,
};

const answer = {
  status: "available",
  question: "Why does my request match this route?",
  build,
  manifest_digest: build.manifest_digest,
  answer: "Exact matches are checked before prefix matches.",
  citations: preview.sources,
  native_help: [{ command: "jul help", source: "docs/cli.md" }],
  provider_egress: "sent",
};

function routeFinding() {
  return {
    schema: "jul.diagnosis.v1",
    code: "route.unexpected_selection",
    conclusion: "likely",
    summary: "The serving route differs from the intended target.",
    scope: {
      method: "GET",
      host: "127.0.0.1:18081",
      path: "/api/",
      request_id: "private-diagnosis-id",
    },
    simulation: { intent: "differs" },
    attribution: "unknown",
    target: { kind: "serving", serving_version: "ev1:abc", boot_id: "boot-1" },
    evidence: [],
    limitations: [],
    freshness: {
      observed_at: "2026-12-15T12:00:00Z",
      generation_activated_at: "2026-12-15T11:00:00Z",
      state: "current",
    },
    provenance: {
      producer: "jul",
      evidence_reads: 1,
      records_read: 0,
      bytes_read: 0,
      duration_ms: 1,
      provider: "not_used",
    },
    next_check: { confirm: "Compare the selected route with the intended target." },
  };
}

it("projects only categorical Diagnose fields and rejects stale or unknown findings", () => {
  const diagnosis = DiagnosisSchema.parse({
    ...routeFinding(),
    evidence: [
      {
        type: "simulated",
        source: "router.explain",
        selected: {
          listen: "127.0.0.1:18081",
          match_type: "prefix",
          match: "/private/",
          action: "proxy",
          upstream: "secret-upstream",
        },
      },
      {
        type: "observed",
        source: "access_log.tail",
        fact: "outcome",
        request_id: "private-diagnosis-id",
        method: "GET",
        host: "private.example",
        path: "/private/",
        status: 502,
        upstream_reason: "secret-reason",
      },
      {
        type: "observed",
        source: "cache.decisions",
        fact: "decision",
        decision: { reason: "cookie_bypass", stage: "request" },
      },
    ],
  });

  expect(findingContextForAskJul(diagnosis)).toEqual({
    schema: "jul.diagnosis.v1",
    code: "route.unexpected_selection",
    conclusion: "likely",
    freshness: "current",
    evidence: [
      { kind: "simulated", source_id: "router.explain", fact_code: "route_selection" },
      { kind: "observed", source_id: "access_log.tail", fact_code: "response_outcome" },
      { kind: "observed", source_id: "cache.decisions", fact_code: "cache_decision" },
    ],
  });
  const serialized = JSON.stringify(findingContextForAskJul(diagnosis));
  for (const forbidden of [
    "127.0.0.1:18081",
    "/private/",
    "secret-upstream",
    "private-diagnosis-id",
    "private.example",
    "secret-reason",
    "cookie_bypass",
  ]) {
    expect(serialized).not.toContain(forbidden);
  }
  expect(
    findingContextForAskJul({
      ...diagnosis,
      freshness: { ...diagnosis.freshness, state: "stale" },
    }),
  ).toBeUndefined();
  expect(findingContextForAskJul({ ...diagnosis, code: "unexpected.freeform" })).toBeUndefined();
  const many = {
    ...diagnosis,
    evidence: [
      ...diagnosis.evidence,
      ...Array.from({ length: 8 }).flatMap(() => diagnosis.evidence.slice(2)),
    ],
  };
  expect(findingContextForAskJul(many)?.evidence).toHaveLength(8);
  expect(many.evidence).toHaveLength(11);
});

it("hands off pacing tier categories without the request, reason, or pool", () => {
  const base = routeFinding();
  const diagnosis = DiagnosisSchema.parse({
    ...base,
    scope: { ...base.scope, question: "traffic" },
    code: "traffic.decision_observed",
    conclusion: "observed",
    evidence: [
      {
        type: "observed",
        source: "access_log.tail",
        traffic_decision: {
          control: "download_pacing",
          phase: "before_upstream_dispatch",
          decision: "refused",
          category: "queue_full",
          direction: "download",
          tier: "child",
          reason: "download_admission_queue_full",
          pool: "private-pool",
          freshness: "current",
        },
        request_id: "private-request",
      },
      {
        type: "observed",
        source: "pacing.runtime",
        fact: "pool_sample",
        time: "2026-01-01T00:00:00Z",
        pacing_pool: {
          direction: "download",
          pool: "private-pool",
          lend_unused_capacity: true,
          reserved_rate_bytes_per_second: 9876,
          reserved_demand_ready_events: 42,
        },
      },
    ],
  });
  expect(findingContextForAskJul(diagnosis)).toEqual({
    schema: "jul.diagnosis.v1",
    code: "traffic.decision_observed",
    conclusion: "observed",
    freshness: "current",
    evidence: [
      { kind: "observed", source_id: "access_log.tail", fact_code: "pacing_child_refusal" },
    ],
  });
});

function response(data: unknown, status = 200): Response {
  return new Response(JSON.stringify(data), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function pathFromInput(input: RequestInfo | URL): string {
  const value = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
  return new URL(value, "http://console.test").pathname;
}

function requestBody(body: BodyInit | null | undefined): string {
  if (typeof body !== "string") throw new Error("expected a JSON request body");
  return body;
}

function renderPanel(state?: unknown, permission?: PermissionState) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const defaultPermission: PermissionState = {
    identity: null,
    isLoading: false,
    ready: false,
    has: () => true,
  };
  return render(
    <QueryClientProvider client={queryClient}>
      <PermissionContext.Provider value={permission ?? defaultPermission}>
        <MemoryRouter initialEntries={[{ pathname: "/help", state }]}>
          <DiagnosisHandoffProvider>
            <AskJulPanel />
          </DiagnosisHandoffProvider>
        </MemoryRouter>
      </PermissionContext.Provider>
    </QueryClientProvider>,
  );
}

function renderDiagnosisFlow(permission: PermissionState) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const tree = (currentPermission: PermissionState) => (
    <QueryClientProvider client={queryClient}>
      <PermissionContext.Provider value={currentPermission}>
        <MemoryRouter initialEntries={["/operations/diagnose"]}>
          <DiagnosisHandoffProvider>
            <Routes>
              <Route path="/operations/diagnose" element={<DiagnosePanel />} />
              <Route path="/help" element={<AskJulPanel />} />
            </Routes>
          </DiagnosisHandoffProvider>
        </MemoryRouter>
      </PermissionContext.Provider>
    </QueryClientProvider>
  );
  const result = render(tree(permission));
  if (permission.has("status:read")) {
    fireEvent.change(screen.getByRole("combobox", { name: "Find a diagnostic" }), {
      target: { value: "Route and upstream" },
    });
    fireEvent.click(screen.getByRole("option", { name: /^Route and upstream/ }));
  }
  return { ...result, tree };
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("Ask Jul Help", () => {
  it("renders safe GitHub-flavored Markdown in answers", async () => {
    const markdown = [
      "## Steps",
      "",
      "- Check the route",
      "- Run `jul check`",
      "",
      "[Console docs](https://example.test/console)",
      "",
      "| Mode | Result |",
      "| --- | --- |",
      "| cache | inspected |",
      "",
      "![tracker](https://tracker.test/image.png)",
      "",
      '<img src="https://tracker.test/raw.png" onerror="alert(1)">',
      "<script>unsafeMarkup()</script>",
    ].join("\n");
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare")
          return Promise.resolve(response({ result: localAnswer({ answer: markdown }) }));
        return Promise.resolve(response({ error: "not_found" }, 404));
      }),
    );

    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "How should I inspect the cache?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));

    expect(await screen.findByRole("heading", { name: "Steps" })).toBeInTheDocument();
    expect(screen.getByText("Check the route")).toBeInTheDocument();
    expect(screen.getAllByText("jul check", { selector: "code" }).length).toBeGreaterThan(0);
    expect(screen.getByRole("table")).toHaveTextContent("cache");
    expect(screen.getByRole("link", { name: "Console docs" })).toHaveAttribute(
      "rel",
      "noopener noreferrer",
    );
    expect(screen.getByText("[image omitted: tracker]")).toBeInTheDocument();
    expect(document.querySelector(".ask-jul-markdown img")).toBeNull();
    expect(screen.queryByText("unsafeMarkup()")).toBeNull();
  });

  it("renders local guidance excerpts as safe Markdown without a provider", async () => {
    const excerpt = [
      "A request is resolved in order:",
      "",
      "| Tier | Match type |",
      "| --- | --- |",
      "| 1 | `exact` |",
      "",
      "- **Path specificity** comes first.",
      "",
      "![tracker](https://tracker.test/image.png)",
      "",
      "<script>unsafeMarkup()</script>",
      "",
      "```toml",
      'listen = ":8080"',
    ].join("\n");
    const guidance = [
      {
        topic_id: "route-selection",
        heading: "Location selection",
        source: "docs/core-http.md",
        anchor: "location-selection",
        excerpt,
      },
    ];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare")
          return Promise.resolve(response({ result: localAnswer({ guidance }) }));
        return Promise.resolve(response({ error: "not_found" }, 404));
      }),
    );

    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "How are locations selected?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));

    expect(await screen.findByText(/Location selection · docs\/core-http.md/)).toBeInTheDocument();
    expect(screen.getByRole("table")).toHaveTextContent("exact");
    expect(screen.getByText("Path specificity", { selector: "strong" })).toBeInTheDocument();
    expect(screen.getByText(/listen = ":8080"/, { selector: "code" })).toBeInTheDocument();
    expect(screen.getByText("[image omitted: tracker]")).toBeInTheDocument();
    expect(document.querySelector(".ask-jul-markdown img")).toBeNull();
    expect(screen.queryByText("unsafeMarkup()")).toBeNull();
  });

  it("renders provider-review excerpts and retains the exact outgoing source text", async () => {
    const content = "| Tier | Match |\n| --- | --- |\n| 1 | `exact` |\n\n<script>raw()</script>";
    const request = providerQuestion();
    const reviewedPreview = {
      ...preview,
      payload: {
        ...preview.payload,
        messages: [
          preview.payload.messages[0],
          {
            role: "user",
            content: JSON.stringify({
              ...request,
              sources: [{ ...request.sources[0], content }],
            }),
          },
        ],
      },
    };
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare")
          return Promise.resolve(response({ preview: reviewedPreview, result: answer }));
        return Promise.resolve(response({ error: "not_found" }, 404));
      }),
    );

    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: preview.question },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    fireEvent.click(await screen.findByText(/route-selection · docs\/core-http.md/));
    expect(screen.getByRole("table")).toHaveTextContent("exact");
    const raw = screen.getByText("Show exact source text sent").closest("details");
    expect(raw?.querySelector("pre")?.textContent).toBe(content);
    expect(document.querySelector(".ask-jul-markdown script")).toBeNull();
  });

  it("shows the exact bounded finding projection before provider confirmation", async () => {
    const finding_context = {
      schema: "jul.diagnosis.v1",
      code: "cache.bypass_observed",
      conclusion: "likely",
      freshness: "current",
      evidence: [{ kind: "observed", source_id: "cache.decisions", fact_code: "cache_decision" }],
    };
    const question = "Why does my request match this route?";
    const projectedQuestion = { ...providerQuestion(), finding_context };
    const projectedPreview = {
      ...preview,
      question,
      payload: {
        ...preview.payload,
        messages: [
          preview.payload.messages[0],
          { role: "user", content: JSON.stringify(projectedQuestion) },
        ],
      },
    };
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare")
          return Promise.resolve(response({ preview: projectedPreview, result: answer }));
        return Promise.resolve(response({ error: "not_found" }, 404));
      }),
    );
    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: question },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    expect(
      await screen.findByRole("heading", { name: "Review before sending" }),
    ).toBeInTheDocument();
    expect(screen.getByText("Bounded Diagnose finding")).toBeInTheDocument();
    expect(
      screen.getByText(/cache\.bypass_observed · likely · freshness current/),
    ).toBeInTheDocument();
    expect(screen.getByText("observed · cache.decisions · cache_decision")).toBeInTheDocument();
    expect(screen.getByText(/Nothing has been sent yet/)).toBeInTheDocument();
  });

  it("attaches cache guidance and projects only allowlisted finding categories", async () => {
    const permissions = ["status:read", "observability:read", "cache:inspect", "ask:use"];
    const permission: PermissionState = {
      identity: {
        principal: "operator-c",
        role: "admin",
        token_id: "t",
        permissions,
        legacy: false,
      },
      isLoading: false,
      ready: true,
      has: (value) => permissions.includes(value),
    };
    const diagnosis = {
      ...routeFinding(),
      code: "cache.bypass_observed",
      summary: "The newest cache decision for this path is cookie_bypass.",
      scope: { method: "GET", host: "127.0.0.1:18081", path: "/api/", question: "cache" },
    };
    const prepareBodies: Record<string, unknown>[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/v1/diagnose") return Promise.resolve(response(diagnosis));
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          prepareBodies.push(JSON.parse(requestBody(init?.body)) as Record<string, unknown>);
          return Promise.resolve(response({ error: "unavailable" }, 503));
        }
        return Promise.resolve(response({ error: "not_found" }, 404));
      }),
    );
    renderDiagnosisFlow(permission);
    fireEvent.click(screen.getByRole("button", { name: "Change diagnostic" }));
    fireEvent.change(screen.getByRole("combobox", { name: "Find a diagnostic" }), {
      target: { value: "Cache decision" },
    });
    fireEvent.click(screen.getByRole("option", { name: /^Cache decision/ }));
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "127.0.0.1:18081" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    await screen.findByLabelText("Diagnosis finding");
    fireEvent.click(screen.getByRole("button", { name: "Open Ask Jul with this finding" }));
    expect(await screen.findByLabelText("Related diagnosis")).toHaveTextContent(
      "cache.bypass_observed",
    );
    expect(screen.queryByRole("button", { name: "Ask about route selection" })).toBeNull();
    fireEvent.click(await screen.findByRole("button", { name: "Ask about cache decisions" }));
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await waitFor(() => {
      expect(prepareBodies).toHaveLength(1);
    });
    expect(prepareBodies[0]).toMatchObject({
      question: "How do I read Jul's recent cache decisions?",
      context: { turns: [], topic_ids: ["cache-observed-decisions"] },
      finding_context: {
        schema: "jul.diagnosis.v1",
        code: "cache.bypass_observed",
        conclusion: "likely",
        freshness: "current",
        evidence: [],
      },
      finding_binding: {
        question: "cache",
        target: routeFinding().target,
        activated_at: routeFinding().freshness.generation_activated_at,
      },
    });
    const serialized = JSON.stringify(prepareBodies[0]);
    expect(serialized).not.toContain("127.0.0.1:18081");
    expect(serialized).not.toContain("cookie_bypass");
    expect(serialized).not.toContain("private-diagnosis-id");

    fireEvent.click(screen.getByRole("button", { name: "Return to Diagnose" }));
    expect(await screen.findByRole("heading", { name: "Cache decision" })).toBeVisible();
    expect(screen.getByLabelText("Host (with port when not 80/443)")).toHaveValue(
      "127.0.0.1:18081",
    );
    expect(screen.getByLabelText("Path (no query)")).toHaveValue("/api/");
  });

  it("does not prepare a provider request from a stale finding", async () => {
    const permissions = ["status:read", "observability:read", "ask:use"];
    const permission: PermissionState = {
      identity: {
        principal: "operator-stale",
        role: "admin",
        token_id: "stale-token",
        permissions,
        legacy: false,
      },
      isLoading: false,
      ready: true,
      has: (value) => permissions.includes(value),
    };
    const staleDiagnosis = {
      ...routeFinding(),
      freshness: { observed_at: "2026-12-15T12:00:00Z", state: "stale" },
    };
    const prepareRequests: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/v1/diagnose") return Promise.resolve(response(staleDiagnosis));
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          prepareRequests.push(path);
          return Promise.resolve(response({ error: "unexpected" }, 503));
        }
        return Promise.resolve(response({ error: "not_found" }, 404));
      }),
    );
    renderDiagnosisFlow(permission);
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "127.0.0.1:18081" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    await screen.findByLabelText("Diagnosis finding");
    fireEvent.click(screen.getByRole("button", { name: "Open Ask Jul with this finding" }));
    fireEvent.click(await screen.findByRole("button", { name: "Ask about route selection" }));
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    expect(
      await screen.findByText(/This finding is stale or cannot be safely projected/),
    ).toBeInTheDocument();
    expect(prepareRequests).toEqual([]);
  });

  it("keeps a route finding local while moving between Diagnose and provider-off Ask Jul", async () => {
    const permissions = ["status:read", "observability:read", "ask:use"];
    const permission: PermissionState = {
      identity: {
        principal: "operator-a",
        role: "admin",
        token_id: "token-a",
        permissions,
        legacy: false,
      },
      isLoading: false,
      ready: true,
      has: (value) => permissions.includes(value),
    };
    const disabledOverview = {
      ...overview,
      provider: { state: "not_configured", credential_owner: "deployment-admin" },
    };
    const diagnosis = routeFinding();
    const prepareBodies: Record<string, unknown>[] = [];
    const requestPaths: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        requestPaths.push(path);
        if (path === "/api/v1/diagnose") return Promise.resolve(response(diagnosis));
        if (path === "/api/ask-jul") return Promise.resolve(response(disabledOverview));
        if (path === "/api/ask-jul/prepare") {
          prepareBodies.push(JSON.parse(requestBody(init?.body)) as Record<string, unknown>);
          return Promise.resolve(
            response({
              result: {
                ...answer,
                status: "disabled",
                reason: "provider_not_configured",
                provider_egress: "not_sent",
                guidance: [],
                citations: [],
              },
            }),
          );
        }
        return Promise.resolve(response({ error: "not_found" }, 404));
      }),
    );

    const flow = renderDiagnosisFlow(permission);
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "127.0.0.1:18081" },
    });
    fireEvent.change(screen.getByLabelText("Path (no query)"), {
      target: { value: "/api/" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    await screen.findByLabelText("Diagnosis finding");
    fireEvent.click(screen.getByRole("button", { name: "Open Ask Jul with this finding" }));

    expect(await screen.findByLabelText("Related diagnosis")).toHaveTextContent(
      "The serving route differs from the intended target.",
    );
    expect(screen.getByLabelText("Related diagnosis")).toHaveTextContent(
      "freshness at capture: current",
    );
    expect(screen.getByRole("note")).toHaveTextContent("Jul checks the serving target");
    expect(screen.getByLabelText("Related diagnosis")).toHaveTextContent(
      "Only its allowlisted code, conclusion, freshness and evidence categories can be sent.",
    );
    expect(screen.queryByText(/Ask Jul requires an explicit ask:use/)).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Ask about route selection" }));
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    expect(await screen.findByText("Provider egress:")).toHaveTextContent("not sent");
    expect(prepareBodies).toHaveLength(1);
    expect(prepareBodies[0]).toMatchObject({
      question: "How does Jul select a route?",
      context: { turns: [], topic_ids: ["route-selection"] },
      finding_context: {
        schema: "jul.diagnosis.v1",
        code: "route.unexpected_selection",
        conclusion: "likely",
        freshness: "current",
        evidence: [],
      },
      finding_binding: {
        question: "route",
        target: routeFinding().target,
        activated_at: routeFinding().freshness.generation_activated_at,
      },
    });
    const serializedRequest = JSON.stringify(prepareBodies[0]);
    expect(serializedRequest).not.toContain("private-diagnosis-id");
    expect(serializedRequest).not.toContain("127.0.0.1:18081");
    expect(requestPaths).not.toContain("/api/ask-jul/confirm");

    fireEvent.click(screen.getByRole("button", { name: "Return to Diagnose" }));
    expect(await screen.findByLabelText("Diagnosis finding")).toHaveTextContent(
      "The serving route differs from the intended target.",
    );
    expect(screen.getByLabelText("Host (with port when not 80/443)")).toHaveValue(
      "127.0.0.1:18081",
    );

    const deniedPermission: PermissionState = {
      identity: {
        principal: "operator-b",
        role: "viewer",
        token_id: "token-b",
        permissions: ["observability:read"],
        legacy: false,
      },
      isLoading: false,
      ready: true,
      has: (value) => value === "observability:read",
    };
    flow.rerender(flow.tree(deniedPermission));
    await waitFor(() => {
      expect(screen.queryByLabelText("Diagnosis finding")).not.toBeInTheDocument();
      expect(screen.getByRole("status")).toHaveTextContent("status:read");
    });
  });

  it("keeps Diagnose usable and offers return when Ask Jul permission is absent", async () => {
    const permissions = ["status:read", "observability:read"];
    const permission: PermissionState = {
      identity: {
        principal: "diagnose-only",
        role: "diagnose",
        token_id: "diagnose-token",
        permissions,
        legacy: false,
      },
      isLoading: false,
      ready: true,
      has: (value) => permissions.includes(value),
    };
    const requestPaths: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        requestPaths.push(path);
        if (path === "/api/v1/diagnose") return Promise.resolve(response(routeFinding()));
        return Promise.resolve(response({ error: "not_found" }, 404));
      }),
    );

    renderDiagnosisFlow(permission);
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "127.0.0.1:18081" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    await screen.findByLabelText("Diagnosis finding");
    fireEvent.click(screen.getByRole("button", { name: "Open Ask Jul with this finding" }));

    expect(await screen.findByLabelText("Related diagnosis")).toBeInTheDocument();
    expect(screen.getByText(/requires an explicit/)).toBeInTheDocument();
    expect(requestPaths).toEqual(["/api/v1/diagnose"]);
    fireEvent.click(screen.getByRole("button", { name: "Return to Diagnose" }));
    expect(await screen.findByLabelText("Diagnosis finding")).toBeInTheDocument();
  });

  it("keeps the ordinary Help path and performs no request without ask:use", () => {
    const fetch = vi.fn();
    vi.stubGlobal("fetch", fetch);
    renderPanel(undefined, {
      identity: {
        principal: "operator",
        role: "viewer",
        token_id: "",
        permissions: [],
        legacy: false,
      },
      isLoading: false,
      ready: true,
      has: () => false,
    });

    expect(screen.getByText(/requires an explicit/)).toBeInTheDocument();
    expect(screen.getByText(/direct workflows remain available/)).toBeInTheDocument();
    expect(fetch).not.toHaveBeenCalled();
  });

  it("reports expired, denied and unavailable Ask Jul endpoints", async () => {
    const cases = [
      [401, "Your Console session expired. Sign in again to continue."],
      [403, "Ask Jul requires an explicit ask:use permission."],
      [503, "Ask Jul is unavailable in this build or its help runtime could not start."],
    ] as const;
    for (const [status, message] of cases) {
      vi.stubGlobal(
        "fetch",
        vi.fn(() => Promise.resolve(response({ error: "request_failed" }, status))),
      );
      const { unmount } = renderPanel();
      expect(await screen.findByText(message)).toBeInTheDocument();
      unmount();
      vi.unstubAllGlobals();
    }
  });

  it("reviews the exact approved question, topic context, build and excerpts before sending", async () => {
    const calls: { path: string; init?: RequestInit }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        calls.push(init === undefined ? { path } : { path, init });
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          return Promise.resolve(response({ preview, result: answer }));
        }
        if (path === "/api/ask-jul/confirm") return Promise.resolve(response(answer));
        return Promise.resolve(response({ error: "not_found" }, 404));
      }),
    );

    renderPanel({ askJulTopic: "route-selection", routePath: "/private/path" });
    const question = await screen.findByLabelText("Your question");
    fireEvent.change(question, { target: { value: "Why does my request match this route?" } });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));

    expect(
      await screen.findByRole("heading", { name: "Review before sending" }),
    ).toBeInTheDocument();
    expect(screen.getByText("https://api.example.test/v1/chat/completions")).toBeInTheDocument();
    expect(screen.getByText(/Location selection/)).toBeInTheDocument();
    expect(screen.getByText(/Exact question/)).toBeInTheDocument();
    fireEvent.click(screen.getByText("Build facts sent with request"));
    expect(screen.getByText("Build facts sent with request").closest("details")).toHaveTextContent(
      build.manifest_digest,
    );
    expect(screen.getByText("Build facts sent with request").closest("details")).toHaveTextContent(
      "importer: not included",
    );
    fireEvent.click(screen.getByText("Compiled capabilities"));
    expect(screen.getAllByText("ask_jul: included")).toHaveLength(2);
    expect(screen.getAllByText("importer: not included")).toHaveLength(2);
    expect(calls.some((call) => call.path === "/api/ask-jul/confirm")).toBe(false);

    const prepareCall = calls.find((call) => call.path === "/api/ask-jul/prepare");
    expect(prepareCall?.init?.body).toBeDefined();
    const body = JSON.parse(requestBody(prepareCall?.init?.body)) as {
      question: string;
      context: { topic_ids: string[] };
    };
    expect(body.question).toBe("Why does my request match this route?");
    expect(body.context.topic_ids).toEqual(["route-selection"]);
    expect(JSON.stringify(body)).not.toContain("/private/path");

    fireEvent.click(screen.getByRole("button", { name: "Send to provider" }));
    expect(
      await screen.findByText("Exact matches are checked before prefix matches."),
    ).toBeInTheDocument();
    expect(screen.getByText("sent", { selector: "code" }).parentElement).toHaveTextContent(
      "Provider egress: sent",
    );
    expect(
      screen.getByRole("link", { name: "docs/core-http.md#location-selection" }),
    ).toHaveAttribute(
      "href",
      `https://github.com/victornife/jul/blob/${build.commit}/docs/core-http.md#location-selection`,
    );
    expect(calls.some((call) => call.path === "/api/ask-jul/confirm")).toBe(true);
    expect(calls.every((call) => call.path.startsWith("/api/ask-jul"))).toBe(true);
  });

  it("cancels the prepared request without sending and keeps the ordinary Help fallback", async () => {
    const confirm = vi.fn((_input: RequestInfo | URL, _init?: RequestInit) =>
      Promise.resolve(response({ ...answer, status: "cancelled", provider_egress: "not_sent" })),
    );
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          return Promise.resolve(response({ preview, result: answer }));
        }
        if (path === "/api/ask-jul/confirm") return confirm(input, init);
        return Promise.resolve(response({ error: "not_found" }, 404));
      }),
    );

    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "Why does my request match this route?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await screen.findByRole("heading", { name: "Review before sending" });
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));

    await waitFor(() => {
      expect(confirm).toHaveBeenCalled();
    });
    expect(confirm).toHaveBeenCalledWith(
      expect.anything(),
      expect.objectContaining({
        body: JSON.stringify({ token: "preview-token", confirmed: false }),
      }),
    );
    expect(await screen.findByRole("status")).toHaveTextContent(
      "Cancelled. No provider request was sent. Jul withdrew the earlier review",
    );
  });

  it("reports when Jul does not confirm a withdrawal and keeps Send removed", async () => {
    const confirms: { token: string; confirmed: boolean }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          return Promise.resolve(response({ preview, result: answer }));
        }
        if (path === "/api/ask-jul/confirm") {
          confirms.push(JSON.parse(requestBody(init?.body)) as (typeof confirms)[number]);
          return Promise.resolve(response({ error: "unavailable" }, 503));
        }
        return Promise.resolve(response({ error: "not_found" }, 404));
      }),
    );

    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "Why does my request match this route?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await screen.findByRole("heading", { name: "Review before sending" });
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));

    // Send is gone at once, before Jul answers.
    expect(screen.queryByRole("button", { name: "Send to provider" })).toBeNull();
    expect(screen.getByRole("status")).toHaveTextContent("asking Jul to withdraw it");
    await waitFor(() => {
      expect(screen.getByRole("status")).toHaveTextContent("Jul did not confirm the withdrawal");
    });
    expect(screen.getByRole("status")).not.toHaveTextContent("Jul withdrew");
    expect(confirms).toEqual([
      { token: "preview-token", confirmed: false },
      { token: "preview-token", confirmed: false },
    ]);
    expect(screen.queryByRole("button", { name: "Send to provider" })).toBeNull();
  });

  it("withdraws an open review when the operator navigates away", async () => {
    const confirms: { body: { token: string; confirmed: boolean }; keepalive?: boolean }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          return Promise.resolve(response({ preview, result: answer }));
        }
        if (path === "/api/ask-jul/confirm") {
          confirms.push({
            body: JSON.parse(requestBody(init?.body)) as { token: string; confirmed: boolean },
            ...(init?.keepalive !== undefined ? { keepalive: init.keepalive } : {}),
          });
          return Promise.resolve(response({ ...answer, provider_egress: "not_sent" }));
        }
        return Promise.resolve(response({ error: "not_found" }, 404));
      }),
    );

    const view = renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "Why does my request match this route?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await screen.findByRole("heading", { name: "Review before sending" });
    view.unmount();

    await waitFor(() => {
      expect(confirms).toEqual([
        { body: { token: "preview-token", confirmed: false }, keepalive: true },
      ]);
    });
  });

  for (const withdrawal of ["acknowledged", "unconfirmed"] as const) {
    it(`clears a ${withdrawal} review when restored from browser history`, async () => {
      const confirmations: { body: { token: string; confirmed: boolean }; keepalive?: boolean }[] =
        [];
      let preparations = 0;
      vi.stubGlobal(
        "fetch",
        vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
          const path = pathFromInput(input);
          if (path === "/api/ask-jul") return Promise.resolve(response(overview));
          if (path === "/api/ask-jul/prepare") {
            preparations += 1;
            return Promise.resolve(response({ preview, result: answer }));
          }
          if (path === "/api/ask-jul/confirm") {
            confirmations.push({
              body: JSON.parse(requestBody(init?.body)) as { token: string; confirmed: boolean },
              ...(init?.keepalive !== undefined ? { keepalive: init.keepalive } : {}),
            });
            return Promise.resolve(
              withdrawal === "acknowledged"
                ? response({ ...answer, provider_egress: "not_sent" })
                : response({ error: "unavailable" }, 503),
            );
          }
          return Promise.resolve(response({ error: "not_found" }, 404));
        }),
      );

      renderPanel();
      fireEvent.change(await screen.findByLabelText("Your question"), {
        target: { value: "Why does my request match this route?" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
      await screen.findByRole("heading", { name: "Review before sending" });

      fireEvent(window, new Event("pagehide"));
      expect(screen.queryByRole("button", { name: "Send to provider" })).toBeNull();
      await waitFor(() => {
        expect(confirmations).toEqual(
          Array.from({ length: withdrawal === "acknowledged" ? 1 : 2 }, () => ({
            body: { token: "preview-token", confirmed: false },
            keepalive: true,
          })),
        );
      });
      const pageshow = new Event("pageshow");
      Object.defineProperty(pageshow, "persisted", { value: true });
      fireEvent(window, pageshow);

      expect(screen.queryByRole("heading", { name: "Review before sending" })).toBeNull();
      expect(screen.getByRole("status")).toHaveTextContent("Any earlier review was cleared");
      fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
      await screen.findByRole("heading", { name: "Review before sending" });
      expect(preparations).toBe(2);
    });
  }

  it("explains disabled provider state and still shows local guidance", async () => {
    const disabled = {
      ...overview,
      provider: { state: "not_configured", credential_owner: "deployment-admin" },
    };
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(disabled));
        return Promise.resolve(
          response({
            result: {
              ...answer,
              status: "disabled",
              reason: "feature_disabled",
              provider_egress: "not_sent",
              guidance: [
                {
                  topic_id: "first-proxy",
                  heading: "Proxy to a backend",
                  source: "docs/getting-started.md",
                  anchor: "proxy-to-a-backend",
                  excerpt: "Run Jul with --proxy.",
                },
              ],
              citations: [],
            },
          }),
        );
      }),
    );

    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "How do I start a first proxy?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    expect(await screen.findByText("disabled")).toBeInTheDocument();
    expect(screen.getByText("Run Jul with --proxy.")).toBeInTheDocument();
    expect(screen.getByText("not sent", { selector: "code" }).parentElement).toHaveTextContent(
      "Provider egress: not sent",
    );
  });

  it("fails closed when the prepared provider payload is malformed", async () => {
    const invalidPreview = {
      ...preview,
      payload: {
        ...preview.payload,
        messages: [{ role: "user", content: "not JSON" }],
      },
    };
    const confirmPaths: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          return Promise.resolve(response({ preview: invalidPreview, result: answer }));
        }
        confirmPaths.push(path);
        return Promise.resolve(response(answer));
      }),
    );

    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "Why does my request match this route?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await screen.findByRole("heading", { name: "Review before sending" });

    expect(screen.getByRole("alert")).toHaveTextContent(
      "Jul could not validate the exact outgoing request. It will not be sent.",
    );
    expect(screen.getByRole("button", { name: "Send to provider" })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Send to provider" }));
    expect(confirmPaths).toEqual([]);
  });

  it("fails closed when review metadata does not match the provider payload", async () => {
    const mismatchedPreview = {
      ...preview,
      payload: {
        ...preview.payload,
        messages: [
          preview.payload.messages[0],
          {
            role: "user",
            content: JSON.stringify({ ...providerQuestion(), question: "Different question" }),
          },
        ],
      },
    };
    const calls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        calls.push(path);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          return Promise.resolve(response({ preview: mismatchedPreview, result: answer }));
        }
        return Promise.resolve(response(answer));
      }),
    );

    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "Why does my request match this route?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await screen.findByRole("heading", { name: "Review before sending" });

    expect(screen.getByRole("alert")).toHaveTextContent(
      "Jul could not validate the exact outgoing request. It will not be sent.",
    );
    expect(screen.getByRole("button", { name: "Send to provider" })).toBeDisabled();
    expect(calls).toEqual(["/api/ask-jul", "/api/ask-jul/prepare"]);
  });

  it("validates empty and oversized questions before preparing", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        throw new Error(`unexpected API call: ${path}`);
      }),
    );
    renderPanel();

    fireEvent.click(await screen.findByRole("button", { name: "Prepare answer" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Enter a question or choose a suggested question.",
    );
    fireEvent.change(screen.getByLabelText("Your question"), {
      target: { value: "x".repeat(overview.limits.question_bytes + 1) },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      `Keep the question under ${String(overview.limits.question_bytes)} bytes.`,
    );
  });

  it("cancels a pending source preparation without attempting provider confirmation", async () => {
    let aborted = false;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path !== "/api/ask-jul/prepare") throw new Error(`unexpected API call: ${path}`);
        return new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener(
            "abort",
            () => {
              aborted = true;
              reject(new DOMException("Aborted", "AbortError"));
            },
            { once: true },
          );
        });
      }),
    );
    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "How do I validate a configuration?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    fireEvent.click(await screen.findByRole("button", { name: "Cancel request" }));

    expect(
      await screen.findByText("Preparation cancelled; no provider request was sent."),
    ).toBeInTheDocument();
    expect(aborted).toBe(true);
  });

  it("discards and withdraws a preparation that completes after browser Back", async () => {
    let resolvePreparation: ((value: Response) => void) | undefined;
    let preparationSignal: AbortSignal | undefined;
    const confirmations: { token: string; confirmed: boolean }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          preparationSignal = init?.signal ?? undefined;
          return new Promise<Response>((resolve) => {
            resolvePreparation = resolve;
          });
        }
        if (path === "/api/ask-jul/confirm") {
          confirmations.push(
            JSON.parse(requestBody(init?.body)) as { token: string; confirmed: boolean },
          );
          return Promise.resolve(response({ ...answer, provider_egress: "not_sent" }));
        }
        return Promise.resolve(response({ error: "not_found" }, 404));
      }),
    );

    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "How do I validate a configuration?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await screen.findByRole("button", { name: "Cancel request" });

    fireEvent(window, new Event("pagehide"));
    expect(preparationSignal?.aborted).toBe(true);
    const pageshow = new Event("pageshow");
    Object.defineProperty(pageshow, "persisted", { value: true });
    fireEvent(window, pageshow);

    resolvePreparation?.(response({ preview, result: answer }));
    await waitFor(() => {
      expect(confirmations).toEqual([{ token: "preview-token", confirmed: false }]);
    });
    expect(screen.queryByRole("heading", { name: "Review before sending" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Send to provider" })).toBeNull();
  });

  for (const outcome of ["success", "failure"] as const) {
    it(`keeps a newer review when an earlier confirmation returns ${outcome}`, async () => {
      const nextQuestion = "How do I validate a configuration?";
      const nextProviderQuestion = { ...providerQuestion(), question: nextQuestion };
      const nextPreview = {
        ...preview,
        token: "next-preview-token",
        question: nextQuestion,
        payload: {
          ...preview.payload,
          messages: [
            preview.payload.messages[0],
            { ...preview.payload.messages[1], content: JSON.stringify(nextProviderQuestion) },
          ],
        },
      };
      const nextAnswer = {
        ...answer,
        question: nextQuestion,
        answer: "Configuration validation uses jul check.",
      };
      let preparations = 0;
      let completeOldConfirmation: (() => void) | undefined;
      vi.stubGlobal(
        "fetch",
        vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
          const path = pathFromInput(input);
          if (path === "/api/ask-jul") return Promise.resolve(response(overview));
          if (path === "/api/ask-jul/prepare") {
            preparations += 1;
            return Promise.resolve(
              preparations === 1
                ? response({ preview: { ...preview, token: "old-preview-token" }, result: answer })
                : response({ preview: nextPreview, result: nextAnswer }),
            );
          }
          if (path === "/api/ask-jul/confirm") {
            const body = JSON.parse(requestBody(init?.body)) as {
              token: string;
              confirmed: boolean;
            };
            if (!body.confirmed) {
              return Promise.resolve(response({ ...answer, provider_egress: "not_sent" }));
            }
            return new Promise<Response>((resolve, reject) => {
              completeOldConfirmation = () => {
                if (outcome === "success") resolve(response(answer));
                else reject(new Error("stale confirmation failed"));
              };
            });
          }
          return Promise.resolve(response({ error: "not_found" }, 404));
        }),
      );

      renderPanel();
      fireEvent.change(await screen.findByLabelText("Your question"), {
        target: { value: "Why does my request match this route?" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
      await screen.findByRole("heading", { name: "Review before sending" });
      fireEvent.click(screen.getByRole("button", { name: "Send to provider" }));
      await waitFor(() => {
        expect(completeOldConfirmation).toBeDefined();
      });

      fireEvent(window, new Event("pagehide"));
      const pageshow = new Event("pageshow");
      Object.defineProperty(pageshow, "persisted", { value: true });
      fireEvent(window, pageshow);
      fireEvent.change(screen.getByLabelText("Your question"), {
        target: { value: nextQuestion },
      });
      fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));

      await screen.findByRole("heading", { name: "Review before sending" });
      expect(preparations).toBe(2);
      expect(screen.getByText(nextQuestion)).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Send to provider" })).toBeEnabled();
      await act(async () => {
        completeOldConfirmation?.();
        await new Promise((resolve) => setTimeout(resolve, 0));
      });

      expect(screen.getByRole("heading", { name: "Review before sending" })).toBeInTheDocument();
      expect(screen.getByText(nextQuestion)).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Send to provider" })).toBeEnabled();
      expect(screen.queryByText(answer.answer)).toBeNull();
      expect(screen.queryByRole("alert")).toBeNull();
    });
  }

  it("shows a clear fallback when the binary has no Ask Jul endpoint", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(() => Promise.resolve(response({ error: "not_found" }, 404))),
    );
    renderPanel();

    expect(
      await screen.findByText(
        "Ask Jul is not included in this build. Use the local Help links below.",
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "the CLI reference" })).toHaveAttribute(
      "href",
      "https://github.com/victornife/jul/blob/main/docs/cli.md",
    );
  });

  it("explains an unsupported build capability without contacting a provider", async () => {
    const calls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        calls.push(path);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        return Promise.resolve(
          response({
            result: {
              ...answer,
              status: "unsupported",
              reason: "required_capability_not_compiled",
              missing_capabilities: ["importer"],
              suggestions: [{ id: "first-proxy", text: "Try the first proxy guide" }],
              provider_egress: "not_sent",
            },
          }),
        );
      }),
    );
    renderPanel();
    fireEvent.click(
      await screen.findByRole("button", { name: "How do I start a first reverse proxy?" }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));

    expect(await screen.findByText("unsupported")).toBeInTheDocument();
    expect(screen.getByText("This build does not include: importer.")).toBeInTheDocument();
    expect(calls).toEqual(["/api/ask-jul", "/api/ask-jul/prepare"]);
    fireEvent.click(screen.getByRole("button", { name: "Try the first proxy guide" }));
    expect(screen.getByLabelText("Your question")).toHaveValue("Try the first proxy guide");
  });

  it("clears preview and answer state when provider confirmation fails", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          return Promise.resolve(response({ preview, result: answer }));
        }
        return Promise.resolve(response({ error: "provider unavailable" }, 500));
      }),
    );
    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "Why does my request match this route?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await screen.findByRole("heading", { name: "Review before sending" });
    fireEvent.click(screen.getByRole("button", { name: "Send to provider" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Ask Jul request failed (500). Your normal Console workflows are unaffected.",
    );
    expect(screen.queryByRole("heading", { name: "Review before sending" })).toBeNull();
    expect(screen.queryByText("Exact matches are checked before prefix matches.")).toBeNull();
  });

  it("renders invalid citation paths as text rather than an unsafe source link", async () => {
    const unsafeAnswer = {
      ...answer,
      citations: [
        {
          ...preview.sources[0],
          source: "docs/../../private.md",
        },
      ],
    };
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          return Promise.resolve(response({ preview, result: answer }));
        }
        return Promise.resolve(response(unsafeAnswer));
      }),
    );
    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "Why does my request match this route?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await screen.findByRole("heading", { name: "Review before sending" });
    fireEvent.click(screen.getByRole("button", { name: "Send to provider" }));

    expect(
      await screen.findByText("Exact matches are checked before prefix matches."),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("link", { name: "docs/../../private.md#location-selection" }),
    ).toBeNull();
    expect(screen.getByText(/docs\/\.\.\/\.\.\/private\.md/)).toBeInTheDocument();
  });

  it("keeps follow-up context editable and sends only the edited bounded turn", async () => {
    const prepareBodies: Record<string, unknown>[] = [];
    let prepareCount = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          prepareBodies.push(JSON.parse(requestBody(init?.body)) as Record<string, unknown>);
          prepareCount += 1;
          return Promise.resolve(
            response({
              result: {
                ...answer,
                status: "clarification",
                answer: "Which first-proxy detail should we clarify?",
                carry_forward: {
                  question: "How do I start a first proxy?",
                  answer: "Use jul run --proxy.",
                  topic_ids: ["first-proxy"],
                },
              },
            }),
          );
        }
        return Promise.resolve(response(answer));
      }),
    );

    renderPanel();
    const question = await screen.findByLabelText("Your question");
    fireEvent.change(question, { target: { value: "How do I start a first proxy?" } });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    fireEvent.change(await screen.findByLabelText("Prior question 1"), {
      target: { value: "Edited previous question" },
    });
    fireEvent.change(screen.getByLabelText("Carried answer 1"), {
      target: { value: "Edited safe excerpt" },
    });
    fireEvent.change(screen.getByLabelText("Your question"), {
      target: { value: "What about the backend target?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));

    await waitFor(() => {
      expect(prepareCount).toBe(2);
    });
    expect(prepareBodies[1]).toMatchObject({
      question: "What about the backend target?",
      context: {
        turns: [
          {
            question: "Edited previous question",
            answer: "Edited safe excerpt",
            topic_ids: ["first-proxy"],
          },
        ],
      },
    });
    fireEvent.click(screen.getByRole("button", { name: "New conversation" }));
    expect(screen.queryByLabelText("Prior question 1")).toBeNull();
  });
});

interface AskJulTurnLike {
  readonly question: string;
}

const firstProxyCarry = {
  question: "How do I start and validate a first reverse proxy?",
  answer: "Local guidance: Proxy to a backend; `jul check`",
  topic_ids: ["first-proxy", "cli-check"],
};

function localAnswer(extra: Record<string, unknown> = {}) {
  return {
    ...answer,
    status: "disabled",
    reason: "feature_disabled",
    provider_egress: "not_sent",
    answer: undefined,
    guidance: [
      {
        topic_id: "first-proxy",
        heading: "Proxy to a backend",
        source: "docs/getting-started.md",
        anchor: "proxy-to-a-backend",
        excerpt: "Run Jul with --proxy, then validate with jul check.",
      },
    ],
    citations: [],
    carry_forward: firstProxyCarry,
    ...extra,
  };
}

function previewFor(token: string, questionText: string, conversation: object[] = []) {
  const payload = { ...providerQuestion(), question: questionText, conversation };
  return {
    ...preview,
    token,
    question: questionText,
    conversation,
    payload: {
      ...preview.payload,
      messages: [preview.payload.messages[0], { role: "user", content: JSON.stringify(payload) }],
    },
  };
}

async function askFirstQuestion(text: string) {
  fireEvent.change(await screen.findByLabelText("Your question"), { target: { value: text } });
  fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
}

describe("Ask Jul conversations", () => {
  const findingPermissions = ["status:read", "observability:read", "ask:use"];
  const findingPermission: PermissionState = {
    identity: {
      principal: "operator-a",
      role: "admin",
      token_id: "token-a",
      permissions: findingPermissions,
      legacy: false,
    },
    isLoading: false,
    ready: true,
    has: (value) => findingPermissions.includes(value),
  };

  async function openFinding() {
    fireEvent.change(screen.getByLabelText("Host (with port when not 80/443)"), {
      target: { value: "127.0.0.1:18081" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Diagnose" }));
    await screen.findByLabelText("Diagnosis finding");
    fireEvent.click(screen.getByRole("button", { name: "Open Ask Jul with this finding" }));
    await screen.findByLabelText("Related diagnosis");
  }

  function stubFindingFetch(
    prepare: (body: { question?: string }) => unknown,
    diagnosis: () => unknown = routeFinding,
  ) {
    const bodies: { question?: string; context?: unknown }[] = [];
    const confirms: unknown[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/v1/diagnose") return Promise.resolve(response(diagnosis()));
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/confirm") {
          confirms.push(JSON.parse(requestBody(init?.body)));
          return Promise.resolve(
            response({ ...localAnswer(), status: "cancelled", carry_forward: undefined }),
          );
        }
        const body = JSON.parse(requestBody(init?.body)) as (typeof bodies)[number];
        bodies.push(body);
        return Promise.resolve(response(prepare(body)));
      }),
    );
    return { bodies, confirms };
  }

  it("invalidates the prior finding retry when Diagnose returns another finding in the same family", async () => {
    let runs = 0;
    const { bodies } = stubFindingFetch(
      () => ({
        result: localAnswer({ context_use: "included", context_use_source: "automatic" }),
      }),
      () => ({
        ...routeFinding(),
        code: ++runs === 1 ? "route.unexpected_selection" : "route.selection_observed",
      }),
    );
    renderDiagnosisFlow(findingPermission);
    await openFinding();
    await askFirstQuestion("What should I check next?");
    expect(
      await screen.findByRole("button", { name: "Leave out earlier conversation" }),
    ).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Return to Diagnose" }));
    fireEvent.click(await screen.findByRole("button", { name: "Diagnose" }));
    await waitFor(() => {
      expect(screen.getByLabelText("Diagnosis finding")).toHaveTextContent(
        "route.selection_observed",
      );
    });
    fireEvent.click(screen.getByRole("button", { name: "Open Ask Jul with this finding" }));
    expect(await screen.findByLabelText("Related diagnosis")).toHaveTextContent(
      "route.selection_observed",
    );
    expect(screen.queryByRole("button", { name: "Leave out earlier conversation" })).toBeNull();
    expect(bodies).toHaveLength(1);
  });

  it("keeps the conversation across a Diagnose round trip and when the finding is removed", async () => {
    const { bodies } = stubFindingFetch((body) => ({
      result: localAnswer({ carry_forward: { ...firstProxyCarry, question: body.question } }),
    }));
    renderDiagnosisFlow(findingPermission);
    await openFinding();
    await askFirstQuestion(firstProxyCarry.question);
    expect(await screen.findByLabelText("Prior question 1")).toHaveValue(firstProxyCarry.question);
    expect(screen.getByText(/Run Jul with --proxy, then validate/)).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Return to Diagnose" }));
    fireEvent.click(await screen.findByRole("button", { name: "Open Ask Jul with this finding" }));
    expect(await screen.findByLabelText("Prior question 1")).toHaveValue(firstProxyCarry.question);
    expect(screen.getByText(/Run Jul with --proxy, then validate/)).toBeInTheDocument();
    expect(screen.getByLabelText("Related diagnosis")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Remove local finding" }));
    expect(screen.queryByLabelText("Related diagnosis")).not.toBeInTheDocument();
    expect(screen.getByLabelText("Prior question 1")).toHaveValue(firstProxyCarry.question);
    expect(screen.getByText(/Run Jul with --proxy, then validate/)).toBeInTheDocument();
    expect(screen.getByText("route-selection")).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText("Your question"), {
      target: { value: "How do I validate that?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await waitFor(() => {
      expect(bodies).toHaveLength(2);
    });
    expect(bodies[1]).toEqual({
      question: "How do I validate that?",
      context: { turns: [firstProxyCarry], topic_ids: ["route-selection"] },
    });
    expect(await screen.findByLabelText("Prior question 2")).toHaveValue("How do I validate that?");
  });

  it("attaches the finding topic to a kept conversation only within the topic limit", async () => {
    const sixTopics = ["first-proxy", "cli-check", "tls", "cache", "waf", "upstreams"];
    const { bodies } = stubFindingFetch((body) => ({
      result: localAnswer({
        carry_forward: { ...firstProxyCarry, question: body.question, topic_ids: sixTopics },
      }),
    }));
    renderDiagnosisFlow(findingPermission);
    await openFinding();
    fireEvent.click(await screen.findByRole("button", { name: "Clear context" }));
    await askFirstQuestion(firstProxyCarry.question);
    await screen.findByLabelText("Prior question 1");
    fireEvent.click(screen.getByRole("button", { name: "Return to Diagnose" }));
    fireEvent.click(await screen.findByRole("button", { name: "Open Ask Jul with this finding" }));

    expect(await screen.findByText(/route-selection topic was not added/)).toBeInTheDocument();
    expect(screen.getByLabelText("Prior question 1")).toHaveValue(firstProxyCarry.question);
    expect(screen.queryByText("route-selection")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Ask about route selection" }));
    expect(screen.queryByText("route-selection")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await waitFor(() => {
      expect(bodies).toHaveLength(2);
    });
    expect(bodies[1]).toEqual({
      question: "How does Jul select a route?",
      context: { turns: [{ ...firstProxyCarry, topic_ids: sixTopics }], topic_ids: [] },
      finding_context: {
        schema: "jul.diagnosis.v1",
        code: "route.unexpected_selection",
        conclusion: "likely",
        freshness: "current",
        evidence: [],
      },
      finding_binding: {
        question: "route",
        target: routeFinding().target,
        activated_at: routeFinding().freshness.generation_activated_at,
      },
    });
  });

  it("adds the finding topic back to a kept conversation when it fits", async () => {
    const { bodies } = stubFindingFetch((body) => ({
      result: localAnswer({ carry_forward: { ...firstProxyCarry, question: body.question } }),
    }));
    renderDiagnosisFlow(findingPermission);
    await openFinding();
    fireEvent.click(await screen.findByRole("button", { name: "Clear context" }));
    await askFirstQuestion(firstProxyCarry.question);
    await screen.findByLabelText("Prior question 1");
    expect(bodies[0]).toMatchObject({ context: { topic_ids: [] } });
    fireEvent.click(screen.getByRole("button", { name: "Return to Diagnose" }));
    fireEvent.click(await screen.findByRole("button", { name: "Open Ask Jul with this finding" }));

    expect(await screen.findByText("route-selection")).toBeInTheDocument();
    expect(screen.getByLabelText("Prior question 1")).toHaveValue(firstProxyCarry.question);
  });

  it("does not show a kept conversation to a different Console identity", async () => {
    stubFindingFetch((body) => ({
      result: localAnswer({ carry_forward: { ...firstProxyCarry, question: body.question } }),
    }));
    const flow = renderDiagnosisFlow(findingPermission);
    await openFinding();
    await askFirstQuestion(firstProxyCarry.question);
    await screen.findByLabelText("Prior question 1");
    fireEvent.click(screen.getByRole("button", { name: "Return to Diagnose" }));
    await screen.findByLabelText("Diagnosis finding");

    const otherPermission: PermissionState = {
      ...findingPermission,
      identity: {
        principal: "operator-b",
        role: "admin",
        token_id: "token-b",
        permissions: findingPermissions,
        legacy: false,
      },
    };
    flow.rerender(flow.tree(otherPermission));
    await waitFor(() => {
      expect(screen.queryByLabelText("Diagnosis finding")).not.toBeInTheDocument();
    });
    await openFinding();
    expect(await screen.findByLabelText("Your question")).toHaveValue("");
    expect(screen.queryByLabelText("Prior question 1")).toBeNull();
    expect(screen.queryByText(/Run Jul with --proxy, then validate/)).toBeNull();
  });

  it("withdraws an open review on leaving and keeps the earlier conversation", async () => {
    const { confirms } = stubFindingFetch((body) =>
      body.question === firstProxyCarry.question
        ? { result: localAnswer() }
        : {
            preview: previewFor("open-review", body.question ?? "", []),
            result: answer,
          },
    );
    renderDiagnosisFlow(findingPermission);
    await openFinding();
    await askFirstQuestion(firstProxyCarry.question);
    await screen.findByLabelText("Prior question 1");
    await askFirstQuestion("Why does my request match this route?");
    expect(await screen.findByRole("button", { name: "Send to provider" })).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Return to Diagnose" }));
    await waitFor(() => {
      expect(confirms).toEqual([
        expect.objectContaining({ token: "open-review", confirmed: false }),
      ]);
    });
    fireEvent.click(await screen.findByRole("button", { name: "Open Ask Jul with this finding" }));
    expect(await screen.findByLabelText("Prior question 1")).toHaveValue(firstProxyCarry.question);
    expect(screen.queryByRole("button", { name: "Send to provider" })).toBeNull();
    expect(screen.getByText(/The review you had open was withdrawn/)).toBeInTheDocument();
    expect(screen.getByLabelText("Your question")).toHaveValue(
      "Why does my request match this route?",
    );
  });

  it("asks a follow-up with the generated carry-forward and no manual editing", async () => {
    const bodies: { question?: string; context?: { turns?: unknown[] } }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        bodies.push(JSON.parse(requestBody(init?.body)) as (typeof bodies)[number]);
        return Promise.resolve(
          response({
            result: localAnswer({
              carry_forward: {
                ...firstProxyCarry,
                question: bodies.at(-1)?.question ?? "",
              },
            }),
          }),
        );
      }),
    );
    renderPanel();
    await askFirstQuestion(firstProxyCarry.question);
    expect(await screen.findByLabelText("Prior question 1")).toHaveValue(firstProxyCarry.question);
    fireEvent.change(screen.getByLabelText("Your question"), {
      target: { value: "How do I validate that?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await waitFor(() => {
      expect(bodies).toHaveLength(2);
    });
    expect(bodies[1]).toEqual({
      question: "How do I validate that?",
      context: { turns: [firstProxyCarry], topic_ids: [] },
    });
    expect(await screen.findByLabelText("Prior question 2")).toHaveValue("How do I validate that?");
  });

  it("keeps focus while typing in a carried question and previews the edited text", async () => {
    const bodies: { context?: { turns?: { question: string }[] } }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        const body = JSON.parse(requestBody(init?.body)) as (typeof bodies)[number];
        bodies.push(body);
        if (bodies.length === 1) return Promise.resolve(response({ result: localAnswer() }));
        const carried = (body.context?.turns ?? []).map((turn) => ({ question: turn.question }));
        return Promise.resolve(
          response({
            preview: previewFor("p2", "How do I validate that?", carried),
            result: answer,
          }),
        );
      }),
    );
    renderPanel();
    await askFirstQuestion(firstProxyCarry.question);
    const editor = await screen.findByLabelText("Prior question 1");
    editor.focus();
    let typed = "";
    for (const character of "First proxy") {
      typed += character;
      fireEvent.change(document.activeElement as HTMLTextAreaElement, {
        target: { value: typed },
      });
      expect(document.activeElement).toBe(editor);
      expect(editor.isConnected).toBe(true);
    }
    expect(editor).toHaveValue("First proxy");
    fireEvent.change(screen.getByLabelText("Your question"), {
      target: { value: "How do I validate that?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await screen.findByRole("heading", { name: "Review before sending" });
    expect(bodies[1]?.context?.turns?.[0]?.question).toBe("First proxy");
    expect(screen.getByRole("heading", { name: "Carried turn 1" }).parentElement).toHaveTextContent(
      "First proxy",
    );
  });

  it("withdraws a reviewed request when context changes and never resurrects it", async () => {
    const confirms: { token: string; confirmed: boolean }[] = [];
    let prepares = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/confirm") {
          confirms.push(JSON.parse(requestBody(init?.body)) as (typeof confirms)[number]);
          return Promise.resolve(
            response({ ...answer, status: "cancelled", provider_egress: "not_sent" }),
          );
        }
        prepares += 1;
        if (prepares === 1) return Promise.resolve(response({ result: localAnswer() }));
        return Promise.resolve(
          response({
            preview: previewFor(`token-${String(prepares)}`, "Follow-up"),
            result: answer,
          }),
        );
      }),
    );
    renderPanel({ askJulTopic: "route-selection" });
    await askFirstQuestion(firstProxyCarry.question);
    await screen.findByLabelText("Prior question 1");

    for (const [index, change] of [
      () => {
        fireEvent.change(screen.getByLabelText("Carried answer 1"), {
          target: { value: "Edited after review" },
        });
      },
      () => {
        fireEvent.click(
          screen.getByRole("button", { name: "Remove topic route-selection from context" }),
        );
      },
      () => {
        fireEvent.click(screen.getByRole("button", { name: "Clear context" }));
      },
    ].entries()) {
      fireEvent.change(screen.getByLabelText("Your question"), { target: { value: "Follow-up" } });
      fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
      await screen.findByRole("heading", { name: "Review before sending" });
      change();
      expect(screen.queryByRole("heading", { name: "Review before sending" })).toBeNull();
      expect(screen.queryByRole("button", { name: "Send to provider" })).toBeNull();
      expect(screen.getByRole("status")).toHaveTextContent("dismissed here and cannot be sent");
      await waitFor(() => {
        expect(confirms).toHaveLength(index + 1);
      });
      await waitFor(() => {
        expect(screen.getByRole("status")).toHaveTextContent("Jul withdrew the earlier review");
      });
      expect(confirms[index]).toEqual({ token: `token-${String(index + 2)}`, confirmed: false });
    }
    expect(confirms.every((call) => !call.confirmed)).toBe(true);
  });

  it("discards a preparation that finishes after the context was edited", async () => {
    let releasePrepare: (() => void) | undefined;
    const confirms: { token: string; confirmed: boolean }[] = [];
    let prepares = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/confirm") {
          confirms.push(JSON.parse(requestBody(init?.body)) as (typeof confirms)[number]);
          return Promise.resolve(response({ ...answer, provider_egress: "not_sent" }));
        }
        prepares += 1;
        if (prepares === 1) return Promise.resolve(response({ result: localAnswer() }));
        return new Promise<Response>((resolve) => {
          releasePrepare = () => {
            resolve(response({ preview: previewFor("stale", "Follow-up"), result: answer }));
          };
        });
      }),
    );
    renderPanel({ askJulTopic: "route-selection" });
    await askFirstQuestion(firstProxyCarry.question);
    await screen.findByLabelText("Prior question 1");
    fireEvent.change(screen.getByLabelText("Your question"), { target: { value: "Follow-up" } });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await waitFor(() => {
      expect(releasePrepare).toBeDefined();
    });
    // Starting over abandons the preparation; a late response must not become reviewable.
    fireEvent.click(screen.getByRole("button", { name: "New conversation" }));
    releasePrepare?.();
    expect(await screen.findByText(/that preparation was discarded/)).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Review before sending" })).toBeNull();
    await waitFor(() => {
      expect(confirms).toEqual([{ token: "stale", confirmed: false }]);
    });
  });

  it("cancels an in-flight provider send, reports unknown egress and keeps the conversation", async () => {
    let prepares = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          prepares += 1;
          if (prepares === 1) return Promise.resolve(response({ result: localAnswer() }));
          return Promise.resolve(
            response({ preview: previewFor("send", "Follow-up"), result: answer }),
          );
        }
        return new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener(
            "abort",
            () => {
              reject(new DOMException("Aborted", "AbortError"));
            },
            { once: true },
          );
        });
      }),
    );
    renderPanel();
    await askFirstQuestion(firstProxyCarry.question);
    await screen.findByLabelText("Prior question 1");
    fireEvent.change(screen.getByLabelText("Your question"), { target: { value: "Follow-up" } });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    fireEvent.click(await screen.findByRole("button", { name: "Send to provider" }));
    fireEvent.click(await screen.findByRole("button", { name: "Cancel request" }));
    expect(await screen.findByText(/Provider egress: unknown/)).toHaveTextContent(
      "Your conversation is kept",
    );
    expect(screen.getByLabelText("Prior question 1")).toHaveValue(firstProxyCarry.question);
    expect(screen.getByLabelText("Your question")).toBeEnabled();
  });

  it("switches the earlier conversation on a review and never sends a replaced approval", async () => {
    const prepares: { question?: string; context?: { turns?: unknown[] }; context_use?: string }[] =
      [];
    const confirms: { token: string; confirmed: boolean }[] = [];
    const carried = [{ question: firstProxyCarry.question, answer: firstProxyCarry.answer }];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        const body = JSON.parse(requestBody(init?.body)) as Record<string, unknown>;
        if (path === "/api/ask-jul/confirm") {
          confirms.push(body as (typeof confirms)[number]);
          return Promise.resolve(
            response(
              body.confirmed
                ? answer
                : { ...answer, status: "consent_required", provider_egress: "not_sent" },
            ),
          );
        }
        prepares.push(body);
        if (prepares.length === 1) return Promise.resolve(response({ result: localAnswer() }));
        const included = body.context_use !== "omit";
        const token = `preview-${String(prepares.length)}`;
        return Promise.resolve(
          response({
            preview: {
              ...previewFor(token, "Why does that route have priority?", included ? carried : []),
              context_use: included ? "included" : "omitted",
              context_use_source: body.context_use ? "operator" : "automatic",
            },
            result: answer,
          }),
        );
      }),
    );
    renderPanel();
    await askFirstQuestion(firstProxyCarry.question);
    await screen.findByLabelText("Prior question 1");
    await askFirstQuestion("Why does that route have priority?");
    expect(await screen.findByText("included (chosen by Jul)")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Carried turn 1" })).toBeInTheDocument();

    const leaveOut = screen.getByRole("button", { name: "Leave out earlier conversation" });
    leaveOut.focus();
    fireEvent.click(leaveOut);
    expect(await screen.findByText("not included (chosen by you)")).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Carried turn 1" })).not.toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveTextContent(
      "Prepared again with the earlier conversation not included (chosen by you). Review the new request before sending.",
    );
    // Focus returns to the decision line rather than being lost with the unmounted control.
    const include = screen.getByRole("button", { name: "Include earlier conversation" });
    expect(include.parentElement).toHaveFocus();

    include.focus();
    fireEvent.click(include);
    expect(await screen.findByText("included (chosen by you)")).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: "Leave out earlier conversation" }).parentElement,
    ).toHaveFocus();
    fireEvent.click(screen.getByRole("button", { name: "Send to provider" }));
    expect(await screen.findByText(answer.answer)).toBeInTheDocument();

    expect(prepares.slice(1).map((body) => body.context_use)).toEqual([
      undefined,
      "omit",
      "include",
    ]);
    // Every preparation of the switched turn carries the conversation as it was before it.
    for (const body of prepares.slice(1)) {
      expect(body.question).toBe("Why does that route have priority?");
      expect(body.context?.turns).toEqual([firstProxyCarry]);
    }
    expect(confirms).toEqual([
      { token: "preview-2", confirmed: false },
      { token: "preview-3", confirmed: false },
      { token: "preview-4", confirmed: true },
    ]);
  });

  it("includes the earlier conversation for a short follow-up in one step and replaces that turn", async () => {
    const prepares: {
      question?: string;
      context?: { turns?: AskJulTurnLike[] };
      context_use?: string;
    }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        const body = JSON.parse(requestBody(init?.body)) as (typeof prepares)[number];
        prepares.push(body);
        if (prepares.length === 1) return Promise.resolve(response({ result: localAnswer() }));
        const included = body.context_use === "include";
        return Promise.resolve(
          response({
            result: localAnswer({
              question: "Why?",
              context_use: included ? "included" : "omitted",
              context_use_source: included ? "operator" : "automatic",
              carry_forward: { ...firstProxyCarry, question: "Why?" },
            }),
          }),
        );
      }),
    );
    renderPanel();
    await askFirstQuestion(firstProxyCarry.question);
    await screen.findByLabelText("Prior question 1");
    await askFirstQuestion("Why?");
    expect(await screen.findByText("not included (chosen by Jul)")).toBeInTheDocument();
    expect(await screen.findByLabelText("Prior question 2")).toHaveValue("Why?");

    fireEvent.click(screen.getByRole("button", { name: "Include earlier conversation" }));
    expect(await screen.findByText("included (chosen by you)")).toBeInTheDocument();
    expect(prepares[2]).toMatchObject({ question: "Why?", context_use: "include" });
    expect(prepares[2]?.context?.turns).toEqual([firstProxyCarry]);
    // The repeated turn replaced the one it corrected.
    expect(screen.getByLabelText("Prior question 2")).toHaveValue("Why?");
    expect(screen.queryByLabelText("Prior question 3")).not.toBeInTheDocument();
  });

  it("looks a clarification up as a standalone question with the same text", async () => {
    const prepares: { question?: string; context?: { turns?: unknown[] }; context_use?: string }[] =
      [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        const body = JSON.parse(requestBody(init?.body)) as (typeof prepares)[number];
        prepares.push(body);
        if (prepares.length === 1)
          return Promise.resolve(
            response({
              result: {
                ...answer,
                status: "clarification_needed",
                reason: "ambiguous_reference",
                answer: 'What does "that" refer to?',
                provider_egress: "not_sent",
                citations: [],
                context_use: "none",
                context_use_source: "automatic",
              },
            }),
          );
        return Promise.resolve(
          response({
            result: localAnswer({ context_use: "none", context_use_source: "operator" }),
          }),
        );
      }),
    );
    renderPanel();
    await askFirstQuestion("How do I validate that?");
    expect(await screen.findByText("none in this conversation")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Look this up as a standalone question" }));
    expect(
      await screen.findByText("Proxy to a backend · docs/getting-started.md#proxy-to-a-backend"),
    ).toBeInTheDocument();
    expect(prepares[1]).toEqual({
      question: "How do I validate that?",
      context: { turns: [], topic_ids: [] },
      context_use: "omit",
    });
  });

  it("shows a failed standalone lookup instead of restoring the clarification", async () => {
    let prepares = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        prepares += 1;
        if (prepares === 1)
          return Promise.resolve(
            response({
              result: localAnswer({
                question: "Why?",
                status: "clarification_needed",
                reason: "ambiguous_reference",
                context_use: "none",
                context_use_source: "automatic",
                carry_forward: undefined,
              }),
            }),
          );
        return Promise.resolve(
          response({
            result: localAnswer({
              question: "Why?",
              status: "insufficient_evidence",
              reason: "no_matching_sources",
              context_use: "none",
              context_use_source: "operator",
              carry_forward: undefined,
            }),
          }),
        );
      }),
    );
    renderPanel();
    await askFirstQuestion("Why?");
    fireEvent.click(
      await screen.findByRole("button", { name: "Look this up as a standalone question" }),
    );
    expect(await screen.findByText("Reason: no_matching_sources")).toBeInTheDocument();
    expect(screen.queryByText(/added no turn/)).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Look this up as a standalone question" }),
    ).not.toBeInTheDocument();
  });

  it("does not label a first turn that had no earlier conversation", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        return Promise.resolve(
          response({
            result: localAnswer({ context_use: "none", context_use_source: "automatic" }),
          }),
        );
      }),
    );
    renderPanel();
    await askFirstQuestion(firstProxyCarry.question);
    await screen.findByLabelText("Prior question 1");
    expect(screen.queryByText("Earlier conversation:")).not.toBeInTheDocument();
  });

  it("repeats a switch's pending withdrawal with keepalive when the page is left", async () => {
    const confirms: { token: string; keepalive: boolean }[] = [];
    let prepares = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/confirm") {
          const body = JSON.parse(requestBody(init?.body)) as { token: string };
          confirms.push({ token: body.token, keepalive: init?.keepalive === true });
          // The in-page withdrawal never settles, as when the page unloads mid-request.
          if (init?.keepalive !== true) return new Promise<Response>(() => undefined);
          return Promise.resolve(response({ ...answer, provider_egress: "not_sent" }));
        }
        prepares += 1;
        if (prepares === 1) return Promise.resolve(response({ result: localAnswer() }));
        return Promise.resolve(
          response({
            preview: {
              ...previewFor(`preview-${String(prepares)}`, "Follow-up"),
              context_use: prepares === 2 ? "included" : "omitted",
              context_use_source: prepares === 2 ? "automatic" : "operator",
            },
            result: answer,
          }),
        );
      }),
    );
    renderPanel();
    await askFirstQuestion(firstProxyCarry.question);
    await screen.findByLabelText("Prior question 1");
    await askFirstQuestion("Follow-up");
    fireEvent.click(await screen.findByRole("button", { name: "Leave out earlier conversation" }));
    await waitFor(() => {
      expect(prepares).toBe(3);
    });
    expect(confirms).toEqual([{ token: "preview-2", keepalive: false }]);
    // The new review stays hidden until Jul confirms the old one was withdrawn.
    expect(screen.queryByRole("button", { name: "Send to provider" })).not.toBeInTheDocument();

    window.dispatchEvent(new Event("pagehide"));
    await waitFor(() => {
      expect(confirms).toEqual(
        expect.arrayContaining([
          { token: "preview-2", keepalive: true },
          { token: "preview-3", keepalive: true },
        ]),
      );
    });
  });

  it("shows no new review when a switch cannot withdraw the one it replaces", async () => {
    const confirms: { token: string; confirmed: boolean }[] = [];
    let prepares = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/confirm") {
          const body = JSON.parse(requestBody(init?.body)) as (typeof confirms)[number];
          confirms.push(body);
          if (body.token === "preview-2")
            return Promise.resolve(response({ error: "admin unavailable" }, 503));
          return Promise.resolve(response({ ...answer, provider_egress: "not_sent" }));
        }
        prepares += 1;
        if (prepares === 1) return Promise.resolve(response({ result: localAnswer() }));
        return Promise.resolve(
          response({
            preview: {
              ...previewFor(`preview-${String(prepares)}`, "Follow-up"),
              context_use: prepares === 2 ? "included" : "omitted",
              context_use_source: prepares === 2 ? "automatic" : "operator",
            },
            result: answer,
          }),
        );
      }),
    );
    renderPanel();
    await askFirstQuestion(firstProxyCarry.question);
    await screen.findByLabelText("Prior question 1");
    await askFirstQuestion("Follow-up");
    fireEvent.click(await screen.findByRole("button", { name: "Leave out earlier conversation" }));

    await waitFor(() => {
      expect(screen.getByRole("status")).toHaveTextContent(
        "Jul did not confirm that the earlier review was withdrawn",
      );
    });
    expect(screen.getByRole("status")).toHaveTextContent("the new request was not shown");
    expect(screen.queryByRole("button", { name: "Send to provider" })).not.toBeInTheDocument();
    expect(screen.queryByText("not included (chosen by you)")).not.toBeInTheDocument();
    // The prepared replacement is withdrawn rather than left sendable on Jul.
    await waitFor(() => {
      expect(confirms).toContainEqual({ token: "preview-3", confirmed: false });
    });
    expect(confirms.filter((c) => c.confirmed)).toEqual([]);
    // The corrected turn is back, so the switch can be tried again.
    expect(screen.getByLabelText("Prior question 1")).toBeInTheDocument();
    expect(
      await screen.findByRole("button", { name: "Leave out earlier conversation" }),
    ).toBeInTheDocument();
  });

  it("puts the corrected turn back when its repeat fails", async () => {
    let prepares = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        prepares += 1;
        if (prepares === 1) return Promise.resolve(response({ result: localAnswer() }));
        if (prepares === 3) return Promise.resolve(response({ error: "admin unavailable" }, 503));
        return Promise.resolve(
          response({
            result: localAnswer({
              question: "Why?",
              context_use: "omitted",
              context_use_source: "automatic",
              carry_forward: { ...firstProxyCarry, question: "Why?" },
            }),
          }),
        );
      }),
    );
    renderPanel();
    await askFirstQuestion(firstProxyCarry.question);
    await screen.findByLabelText("Prior question 1");
    await askFirstQuestion("Why?");
    expect(await screen.findByLabelText("Prior question 2")).toHaveValue("Why?");

    fireEvent.click(screen.getByRole("button", { name: "Include earlier conversation" }));
    await waitFor(() => {
      expect(prepares).toBe(3);
    });
    expect(await screen.findByLabelText("Prior question 2")).toHaveValue("Why?");
    expect(screen.getByText("not included (chosen by Jul)")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Include earlier conversation" })).toBeEnabled();
  });

  it("keeps the corrected turn when its repeat is declined or the page is left", async () => {
    for (const ending of ["decline", "pagehide", "back"] as const) {
      let prepares = 0;
      vi.stubGlobal(
        "fetch",
        vi.fn((input: RequestInfo | URL) => {
          const path = pathFromInput(input);
          if (path === "/api/ask-jul") return Promise.resolve(response(overview));
          if (path === "/api/ask-jul/prepare") {
            prepares += 1;
            if (prepares === 1) return Promise.resolve(response({ result: localAnswer() }));
            if (prepares === 2)
              return Promise.resolve(
                response({
                  result: localAnswer({
                    question: "Why?",
                    context_use: "omitted",
                    context_use_source: "automatic",
                    carry_forward: { ...firstProxyCarry, question: "Why?" },
                  }),
                }),
              );
            // The repeat needs the provider, so it stops at a review.
            if (ending !== "decline") return new Promise<Response>(() => undefined);
            return Promise.resolve(
              response({
                preview: {
                  ...previewFor("send", "Why?"),
                  context_use: "included",
                  context_use_source: "operator",
                },
                result: answer,
              }),
            );
          }
          return Promise.resolve(response({ ...answer, provider_egress: "not_sent" }));
        }),
      );
      const { unmount } = renderPanel();
      await askFirstQuestion(firstProxyCarry.question);
      await screen.findByLabelText("Prior question 1");
      await askFirstQuestion("Why?");
      expect(await screen.findByLabelText("Prior question 2")).toHaveValue("Why?");

      fireEvent.click(screen.getByRole("button", { name: "Include earlier conversation" }));
      await waitFor(() => {
        expect(screen.queryByLabelText("Prior question 2")).not.toBeInTheDocument();
      });
      if (ending === "decline") {
        fireEvent.click(await screen.findByRole("button", { name: "Cancel" }));
        expect(
          await screen.findByText(/No provider request was sent, and the earlier turn is kept\./),
        ).toBeInTheDocument();
      } else {
        await screen.findByRole("button", { name: "Cancel request" });
        fireEvent(window, new Event("pagehide"));
        if (ending === "back") {
          // Browser Back restores the page from BFCache after it was hidden.
          const pageshow = new Event("pageshow");
          Object.defineProperty(pageshow, "persisted", { value: true });
          fireEvent(window, pageshow);
          expect(screen.getByRole("status")).toHaveTextContent("Any earlier review was cleared");
        }
      }
      expect(await screen.findByLabelText("Prior question 2")).toHaveValue("Why?");
      expect(
        screen.getByText("Run Jul with --proxy, then validate with jul check."),
      ).toBeInTheDocument();
      expect(screen.getByText("not included (chosen by Jul)")).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Include earlier conversation" })).toBeEnabled();
      unmount();
    }
  });

  it("keeps the corrected turn when its repeat carries nothing forward", async () => {
    let prepares = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        prepares += 1;
        if (prepares === 1) return Promise.resolve(response({ result: localAnswer() }));
        if (prepares === 3)
          return Promise.resolve(
            response({
              result: localAnswer({
                question: "Why?",
                status: "clarification_needed",
                reason: "ambiguous_reference",
                context_use: "none",
                context_use_source: "operator",
                carry_forward: undefined,
              }),
            }),
          );
        return Promise.resolve(
          response({
            result: localAnswer({
              question: "Why?",
              context_use: "included",
              context_use_source: "automatic",
              carry_forward: { ...firstProxyCarry, question: "Why?" },
            }),
          }),
        );
      }),
    );
    renderPanel();
    await askFirstQuestion(firstProxyCarry.question);
    await screen.findByLabelText("Prior question 1");
    await askFirstQuestion("Why?");
    expect(await screen.findByLabelText("Prior question 2")).toHaveValue("Why?");

    fireEvent.click(screen.getByRole("button", { name: "Leave out earlier conversation" }));
    expect(
      await screen.findByText(
        "Asking again ended with clarification needed and added no turn, so the earlier turn and its answer are kept.",
      ),
    ).toBeInTheDocument();
    expect(screen.getByLabelText("Prior question 2")).toHaveValue("Why?");
    // The decision line and its action describe the kept turn.
    expect(screen.getByText("included (chosen by Jul)")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Leave out earlier conversation" })).toBeEnabled();
  });

  it("keeps the context switch unavailable while a provider send is in flight", async () => {
    let prepares = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          prepares += 1;
          if (prepares === 1) return Promise.resolve(response({ result: localAnswer() }));
          return Promise.resolve(
            response({
              preview: {
                ...previewFor("send", "Follow-up"),
                context_use: "included",
                context_use_source: "automatic",
              },
              result: answer,
            }),
          );
        }
        return new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener(
            "abort",
            () => {
              reject(new DOMException("Aborted", "AbortError"));
            },
            { once: true },
          );
        });
      }),
    );
    renderPanel();
    await askFirstQuestion(firstProxyCarry.question);
    await screen.findByLabelText("Prior question 1");
    await askFirstQuestion("Follow-up");
    fireEvent.click(await screen.findByRole("button", { name: "Send to provider" }));
    const toggle = await screen.findByRole("button", { name: "Leave out earlier conversation" });
    await waitFor(() => {
      expect(toggle).toBeDisabled();
    });
    fireEvent.click(toggle);
    expect(prepares).toBe(2);
    fireEvent.click(screen.getByRole("button", { name: "Cancel request" }));
    expect(await screen.findByText(/Provider egress: unknown/)).toBeInTheDocument();
  });

  it("accepts the anchor-free generated build source in the preview", async () => {
    const buildQuestion = {
      ...providerQuestion(),
      question: "Does this build include the NGINX importer?",
      sources: [
        {
          topic_id: "build-capabilities",
          source: "jul capabilities --json",
          anchor: "",
          digest: "d".repeat(64),
          content: "importer (importer): not compiled",
        },
      ],
    };
    const buildPreview = {
      ...preview,
      question: buildQuestion.question,
      payload: {
        ...preview.payload,
        messages: [
          preview.payload.messages[0],
          { role: "user", content: JSON.stringify(buildQuestion) },
        ],
      },
    };
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        return Promise.resolve(response({ preview: buildPreview, result: answer }));
      }),
    );
    renderPanel();
    await askFirstQuestion(buildQuestion.question);
    await screen.findByRole("heading", { name: "Review before sending" });
    expect(screen.queryByText(/could not validate/)).toBeNull();
    expect(screen.getByText(/build-capabilities · jul capabilities --json ·/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Send to provider" })).toBeEnabled();
  });

  it("refuses an anchor-free source that is not the generated build topic", async () => {
    const forged = {
      ...providerQuestion(),
      sources: [{ ...providerQuestion().sources[0], anchor: "" }],
    };
    const forgedPreview = {
      ...preview,
      payload: {
        ...preview.payload,
        messages: [preview.payload.messages[0], { role: "user", content: JSON.stringify(forged) }],
      },
    };
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        return Promise.resolve(response({ preview: forgedPreview, result: answer }));
      }),
    );
    renderPanel();
    await askFirstQuestion("Why does my request match this route?");
    await screen.findByRole("heading", { name: "Review before sending" });
    expect(screen.getByRole("alert")).toHaveTextContent(
      "could not validate the exact outgoing request",
    );
    expect(screen.getByRole("button", { name: "Send to provider" })).toBeDisabled();
  });

  it("labels clean, dirty and generated citations without overstating provenance", async () => {
    const citations = [
      { ...preview.sources[0], topic_id: "clean", source_pinned: true, verified_release: false },
      { ...preview.sources[0], topic_id: "dirty", source_pinned: false, verified_release: false },
      {
        ...preview.sources[0],
        topic_id: "build-capabilities",
        source: "jul capabilities --json",
        anchor: "",
        source_pinned: false,
      },
    ];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        return Promise.resolve(
          response({ result: { ...localAnswer(), citations, carry_forward: undefined } }),
        );
      }),
    );
    renderPanel();
    await askFirstQuestion("How does route selection work?");
    expect(
      await screen.findAllByRole("link", { name: "docs/core-http.md#location-selection" }),
    ).toHaveLength(1);
    expect(screen.getByText(/source pinned to commit/)).toBeInTheDocument();
    expect(
      screen.getByText(/local source reference; this build is not pinned/),
    ).toBeInTheDocument();
    expect(screen.getByText(/generated from this binary/)).toHaveTextContent(
      "jul capabilities --json",
    );
    expect(screen.queryByText(/jul capabilities --json#/)).toBeNull();
  });

  it("labels provenance and fits generated context to its limits", () => {
    const base = {
      topic_id: "x",
      release: "v1",
      source_commit: "abc1234",
      source_pinned: false,
      verified_release: false,
    };
    expect(citationProvenance({ ...base, verified_release: true })).toBe(
      "Jul v1 · package verified",
    );
    expect(citationProvenance({ ...base, source_pinned: true })).toContain(
      "source pinned to commit abc1234",
    );
    expect(citationProvenance(base)).toContain("not pinned to a clean commit");
    const turn = (key: number, topics: string[]) => ({
      key,
      turn: { question: "q".repeat(900), answer: "a".repeat(600), topic_ids: topics },
    });
    const fitted = fitConversation(
      {
        turns: [turn(1, ["a", "b", "c"]), turn(2, ["d", "e"]), turn(3, ["f", "g"])],
        topic_ids: [],
      },
      overview.limits,
    );
    expect(fitted.dropped).toBe(1);
    expect(fitted.state.turns.map((item) => item.key)).toEqual([2, 3]);
  });
});
