/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 *
 * Browser-level smoke test for the Jul.IA Console SPA (Finding UI-1).
 *
 * Architecture
 * ────────────
 * The test mounts the built SPA via `vite preview` (see playwright.config.ts)
 * and intercepts every `/api/*` call with `page.route()` so no Go server is
 * needed. This lets the test validate:
 *   • the SPA boots and renders correctly against valid API fixture data,
 *   • every Zod schema in client.ts accepts the exact field shapes the mocked
 *     responses carry (schema-vs-projection drift would throw a ZodError and
 *     land in a panel-error boundary, failing the assertions below), and
 *   • the core operator flow — overview → edit route → diff → apply → rollback
 *     — completes end-to-end in the real browser engine.
 *
 * Mock contract
 * ─────────────
 * Fixture objects are typed inline to match the Zod schemas exported from
 * client.ts; an intentional field rename in either the schema or the fixture
 * will surface as a parse error (ZodError thrown inside the SPA) that the test
 * catches via the panel-error assertion fallback.
 */

import { test, expect, type Page, type Route } from "@playwright/test";
import { selectDiagnostic } from "./diagnostic-picker";
import { diagnosticTopics, diagnosticTools } from "../src/features/operations/diagnosticCatalog";

// ── Shared fixture data ───────────────────────────────────────────────────────

/** Minimal valid Overview payload (mirrors OverviewSchema). */
const OVERVIEW = {
  product: "Jul.IA",
  version: "0.0.0-smoke",
  status: [
    { group: "core", name: "HTTP server", active: true },
    { group: "core", name: "Config watcher", active: true },
  ],
};

const OVERVIEW_STATS = {
  available: true,
  uptimeSeconds: 30,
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
  httpResponseBytesTotal: 0,
  cpuCores: 0.1,
  goMaxProcs: 2,
  rssBytes: 100,
  goHeapAllocBytes: 80,
  goroutines: 2,
  openFDs: 5,
  maxFDs: 100,
  generationRetirements: { graceful: 2, forced: 1 },
};

const OVERVIEW_ADMIN_RUNTIME = {
  generation: "test",
  console_compiled: true,
  console_configured: true,
  console_effective: true,
  plugins_compiled: false,
  upload_enabled: false,
  upload_max_size_mb: 1,
  upload_directory_health: "ok",
  pprof_enabled: true,
  rate_limit_read_per_min: 0,
  rate_limit_write_per_min: 0,
  rate_limit_apply_per_min: 0,
  max_event_conns: 1,
  tracked_limiter_clients: 0,
  sse_active_total: 0,
  sse_active_clients: 0,
  sse_over_cap_clients: 0,
  sse_max_per_client: 0,
  rate_read_rejected: 0,
  rate_write_rejected: 0,
  rate_apply_rejected: 0,
  sse_rejected: 0,
};

/** Single proxy route used throughout the flow. */
const ROUTES = [
  {
    listen: ":8080",
    server_names: [],
    http3: false,
    h2c: false,
    locations: [
      {
        index: 0,
        match: "/",
        type: "prefix",
        action: "proxy",
        target: "http://app:3000",
        auth: false,
        cache: false,
        compression: false,
        rate_limit: false,
        secure: false,
        require_client_cert: false,
      },
    ],
  },
];

const RAW_CONFIG = {
  raw: `[[servers]]\nlisten = ":8080"\n\n  [[servers.locations]]\n  match = { type = "prefix", path = "/" }\n  proxy_pass = "http://app:3000"\n`,
  base_version: "v1",
};

const TRAFFIC_CONTROLS = {
  access_log: {
    enabled: true,
    sinks: ["stdout"],
    format: "text",
    rotate_max_mb: 100,
    rotate_keep: 7,
  },
  cache: {
    enabled: true,
    memory_max_size: "64m",
    disk_path: "/var/cache/jul",
    disk_max_size: "1g",
    max_entry_size: "16m",
    default_ttl: "60s",
    stale_while_revalidate: "10s",
    stale_if_error: "30s",
    lock: false,
    lock_timeout: "",
    range_enabled: false,
    max_ranges: 0,
    tag_headers: ["Cache-Tag"],
    strip_tag_headers: true,
  },
  servers: [
    {
      listen: ":8080",
      server_names: ["portal.example.com"],
      client_max_body_size: "10m",
      read_timeout: "15s",
      write_timeout: "15s",
      idle_timeout: "60s",
    },
  ],
};

const PATCH_CANDIDATE = `[[servers]]\nlisten = ":8080"\n\n  [[servers.locations]]\n  match = { type = "prefix", path = "/" }\n  proxy_pass = "http://new-app:4000"\n`;

/** PatchResult returned for POST /api/config/patch/preview. */
const PATCH_RESULT = {
  ok: true,
  summary: "route :8080 / target changed",
  operation_summaries: [],
  base_version: "v1",
  valid: true,
  validation_errors: [],
  lifecycle: {
    changes: [],
    can_apply_hot: true,
    can_stage_restart: true,
    hot_paths: ["servers.locations"],
    restart_required_paths: [],
    new_listener_only_paths: [],
    ignored_deprecated_paths: [],
    validation_rejected_paths: [],
    pending_subsystems: [],
  },
  diff: {
    summary: "1 modification",
    modifications: [
      {
        kind: "route",
        name: ":8080 /",
        before: 'proxy_pass = "http://app:3000"',
        after: 'proxy_pass = "http://new-app:4000"',
      },
    ],
    explanations: [
      {
        code: "routing.target_retargeted",
        kind: "warning",
        scope: ":8080 /",
        evidence_source: "candidate_configuration",
        evidence_state: "candidate_only",
        message: "Matching traffic will use a different backend; reachability is not verified.",
        next_action: "Verify the destination service.",
        documentation: "docs/upstreams.md",
      },
      {
        code: "waf.request_outcome_unobserved",
        kind: "information",
        scope: ":8080 /",
        evidence_source: "request_event_producer",
        evidence_state: "not_observed",
        message: "This preview contains no request-level evidence.",
      },
      {
        code: "resilience.retry_repeats_work",
        kind: "tradeoff",
        scope: ":8080 /",
        evidence_source: "candidate_configuration",
        evidence_state: "candidate_only",
        message: "A retry can repeat upstream work.",
      },
    ],
  },
};

/** PatchApplyResult returned for POST /api/config/patch/apply. */
const PATCH_APPLY_RESULT = {
  ok: true,
  pending_reload: false,
  version: "v2",
  summary: ["target changed from http://app:3000 to http://new-app:4000"],
  diff: {
    summary: "1 modification",
    modifications: [
      {
        kind: "route",
        name: ":8080 /",
        before: 'proxy_pass = "http://app:3000"',
        after: 'proxy_pass = "http://new-app:4000"',
      },
    ],
  },
  status: [{ group: "core", name: "HTTP server", active: true }],
};

/** History entry — represents the snapshot taken just before our apply. */
const HISTORY_ENTRY = {
  id: "snap-001",
  time: "2026-07-13T20:00:00Z",
  size: 256,
};

const HISTORY_SNAPSHOT = {
  id: "snap-001",
  raw: RAW_CONFIG.raw,
};

const ASKJUL_BUILD = {
  product: "Jul.IA",
  version: "v2.5.0",
  commit: "a".repeat(40),
  dirty: false,
  os: "linux",
  arch: "amd64",
  manifest_digest: "b".repeat(64),
  capabilities: { ask_jul: true, importer: false },
};

const ASKJUL_OVERVIEW = {
  build: ASKJUL_BUILD,
  manifest_digest: ASKJUL_BUILD.manifest_digest,
  topics: 270,
  provider: { state: "not_configured", credential_owner: "deployment-admin" },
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

const ASKJUL_LOCAL_RESULT = {
  status: "disabled",
  reason: "feature_disabled",
  question: "How do I start and validate a first reverse proxy?",
  build: ASKJUL_BUILD,
  manifest_digest: ASKJUL_BUILD.manifest_digest,
  provider_egress: "not_sent",
  guidance: [
    {
      topic_id: "first-proxy",
      heading: "Proxy to a backend",
      source: "docs/getting-started.md",
      anchor: "proxy-to-a-backend",
      excerpt: "Start Jul with --proxy, then verify the response with curl.",
    },
  ],
  citations: [
    {
      topic_id: "first-proxy",
      heading: "Proxy to a backend",
      source: "docs/getting-started.md",
      anchor: "proxy-to-a-backend",
      source_digest: "c".repeat(64),
      source_commit: ASKJUL_BUILD.commit,
      source_pinned: true,
      release: ASKJUL_BUILD.version,
      verified_release: false,
    },
  ],
  native_help: [{ command: "jul help run", source: "docs/cli.md", anchor: "jul-run" }],
};

// ── API mock helpers ──────────────────────────────────────────────────────────

function json(route: Route, body: unknown, status = 200): Promise<void> {
  return route.fulfill({
    status,
    contentType: "application/json",
    body: JSON.stringify(body),
  });
}

test.describe("Overview operator layout", () => {
  test("keyboard trends, CSV export, and build-tag degradation", async ({ page }) => {
    await setupApiMocks(page);
    await page.route("/api/runtime/overview", (route) =>
      json(route, {
        ...OVERVIEW,
        stats: OVERVIEW_STATS,
        admin_runtime: OVERVIEW_ADMIN_RUNTIME,
        status: [{ group: "Extensibility", name: "WASM plugins", active: true }],
        traffic_sources: { preflight_count: 2, hosts: { "client.example": 3 } },
      }),
    );
    await page.addInitScript(() => {
      Object.defineProperty(navigator, "clipboard", {
        configurable: true,
        value: {
          writeText: (text: string) => {
            (window as Window & { copiedCsv?: string }).copiedCsv = text;
            return Promise.resolve();
          },
        },
      });
    });
    const calls: string[] = [];
    const assets: string[] = [];
    page.on("request", (request) => {
      if (request.url().includes("/api/")) calls.push(request.url());
      if (request.url().includes("/assets/")) assets.push(new URL(request.url()).pathname);
    });
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "At a glance" })).toBeVisible();
    const resources = page.locator("details").filter({
      has: page.locator("summary", { hasText: "Show resource and storage details" }),
    });
    await expect(resources).not.toHaveAttribute("open", "");
    await resources.locator("summary").focus();
    await page.keyboard.press("Enter");
    await expect(resources).toHaveAttribute("open", "");
    await expect(resources.getByText("Runtime Resources", { exact: true })).toBeVisible();
    await page.keyboard.press("Enter");
    await expect(resources).not.toHaveAttribute("open", "");
    const trends = page.getByText("2-Minute Trends", { exact: true });
    await trends.focus();
    await page.keyboard.press("Enter");
    const trigger = page.getByRole("button", { name: /Request Rate trend/ });
    await expect(trigger).toBeVisible();
    await expect(
      page.getByRole("button", { name: /trend\..*samples\. Click to expand/ }),
    ).toHaveCount(6);
    await expect(trigger).toHaveAttribute("aria-label", /[2-9] samples/, { timeout: 8000 });
    expect(assets.some((path) => /\/ChartDetailPanel-/.test(path))).toBe(false);
    await trigger.focus();
    await page.keyboard.press("Enter");
    const dialog = page.getByRole("dialog", { name: "Request Rate" });
    await expect(dialog).toBeVisible();
    expect(assets.some((path) => /\/ChartDetailPanel-/.test(path))).toBe(true);
    await expect(dialog.getByText("Hover or use arrow keys to inspect values")).toBeVisible();
    await dialog.getByRole("img", { name: /Request Rate detail chart/ }).focus();
    await page.keyboard.press("ArrowRight");
    await expect(dialog.locator('[aria-live="polite"]')).toContainText("0.0 req/s");
    await dialog.getByRole("button", { name: "Export CSV" }).focus();
    await page.keyboard.press("Enter");
    expect(
      await page.evaluate(() => (window as Window & { copiedCsv?: string }).copiedCsv),
    ).toMatch(/^timestamp_ms,timestamp_local,value\n/);
    await page.keyboard.press("Escape");
    await expect(trigger).toBeFocused();
    await page.getByText("Traffic Sources", { exact: true }).first().focus();
    await page.keyboard.press("Enter");
    await expect(page.getByText("client.example")).toBeVisible();
    await page.getByText("Show capabilities and configuration").focus();
    await page.keyboard.press("Enter");
    await expect(page.getByText("build unavailable")).toBeVisible();
    await expect(page.getByText("configured", { exact: true })).toBeVisible();
    await expect(
      page.getByText(/plugin declarations are rejected by apply preflight/),
    ).toBeVisible();
    expect(calls.some((url) => new URL(url).pathname === "/api/stats")).toBe(false);
    expect(assets.some((path) => /\/WizardPanel-/.test(path))).toBe(false);
    await page.goto("/wizard");
    await expect(page.getByRole("heading", { name: "Setup Wizard" })).toBeVisible();
    expect(assets.some((path) => /\/WizardPanel-/.test(path))).toBe(true);
  });

  for (const layout of ["top", "side"] as const) {
    test(`${layout} navigation fits a narrow viewport and retains warnings`, async ({ page }) => {
      await page.setViewportSize({ width: 375, height: 812 });
      await page.addInitScript(
        (value) => localStorage.setItem("jul_pref:nav_layout", JSON.stringify(value)),
        layout,
      );
      await setupApiMocks(page);
      await page.route("/api/runtime/overview", (route) =>
        json(route, {
          ...OVERVIEW,
          stats: {
            ...OVERVIEW_STATS,
            storage: [{ category: "cache", state: "critical", writesFailing: true }],
          },
        }),
      );
      await page.goto("/");
      await expect(page.getByText(/Disk cache \(writes failing\)/).first()).toBeVisible();
      const resourceDetails = page.locator("details").filter({
        has: page.locator("summary", { hasText: "Show resource and storage details" }),
      });
      await expect(resourceDetails).toHaveAttribute("open", "");
      await resourceDetails.locator("summary").focus();
      await page.keyboard.press("Enter");
      await expect(resourceDetails).not.toHaveAttribute("open", "");
      await expect(page.getByText(/Disk cache \(writes failing\)/).first()).toBeVisible();
      await page.getByRole("button", { name: /Storage: writes failing/ }).focus();
      await page.keyboard.press("Enter");
      await expect(
        page.getByRole("heading", { name: "Storage", exact: true, level: 2 }),
      ).toBeVisible();
      const sizes = await page.evaluate(() => ({
        document: document.documentElement.scrollWidth,
        viewport: document.documentElement.clientWidth,
        mainOverflow: (() => {
          const main = document.querySelector("main");
          return main ? main.scrollWidth - main.clientWidth : 0;
        })(),
        trailingSpace: (() => {
          const main = document.querySelector("main");
          const content = main?.firstElementChild;
          if (!main || !content) return Infinity;
          return (
            main.scrollHeight -
            (content.getBoundingClientRect().bottom -
              main.getBoundingClientRect().top +
              main.scrollTop)
          );
        })(),
      }));
      expect(sizes.document).toBeLessThanOrEqual(sizes.viewport);
      expect(sizes.mainOverflow).toBeLessThanOrEqual(1);
      expect(sizes.trailingSpace).toBeLessThanOrEqual(32);
    });
  }

  for (const scenario of ["disabled", "denied"] as const) {
    test(`does not offer pprof when ${scenario}`, async ({ page }) => {
      await setupApiMocks(page);
      if (scenario === "denied") {
        await page.route("/api/admin/me", (route) =>
          json(route, {
            principal: "viewer",
            role: "admin",
            token_id: "synthetic-viewer",
            legacy: false,
            permissions: ["status:read"],
          }),
        );
      }
      await page.route("/api/runtime/overview", (route) =>
        json(route, {
          ...OVERVIEW,
          stats: { ...OVERVIEW_STATS, cpuCores: 2 },
          admin_runtime: { ...OVERVIEW_ADMIN_RUNTIME, pprof_enabled: scenario !== "disabled" },
        }),
      );
      await page.goto("/");
      const guidance = page.getByRole("listitem", { name: "CPU guidance" });
      await expect(guidance.getByText("Elevated now")).toBeVisible();
      await expect(guidance).toContainText(
        scenario === "disabled" ? "Profiling is turned off" : "your identity does not have",
      );
      await expect(guidance.getByText("/debug/pprof", { exact: false })).toHaveCount(0);
      await expect(page.getByText("jul support-bundle --config", { exact: false })).toBeVisible();
      await expect(page.getByRole("button", { name: /support.bundle/i })).toHaveCount(0);
    });
  }
});

/**
 * Registers the baseline API mocks for every test. Only endpoints that the
 * smoke touches need a handler; any unmatched request that the SPA happens to
 * fire (e.g. /api/admin/health) is fulfilled with an empty 404 that the client
 * treats as "feature unavailable" without crashing.
 */
async function setupApiMocks(page: Page): Promise<void> {
  // Catch-all: fulfil with 404 so optional panels degrade gracefully instead
  // of turning into a failed network request (which would cause the test to
  // see unexpected error banners).
  await page.route("/api/**", (route) => json(route, { error: "not found" }, 404));

  // Identity is verified before panels mount; these default smoke journeys
  // exercise the privileged comparison workflow. Role tests override it below.
  await page.route("/api/admin/me", (route) =>
    json(route, {
      principal: "smoke-admin",
      role: "admin",
      token_id: "synthetic-smoke",
      legacy: false,
      permissions: [
        "status:read",
        "metrics:read",
        "config:read",
        "config:raw",
        "config:write",
        "config:apply",
        "config:trust",
        "config:adopt",
        "history:read",
        "history:raw",
        "history:rollback",
        "plugins:upload",
        "observability:read",
        "audit:read",
        "audit:export",
        "cache:purge",
        "reload:trigger",
        "admin:manage",
      ],
    }),
  );
  await page.route("/api/runtime/overview", (route) => json(route, OVERVIEW));
  await page.route("/api/routes", (route) => json(route, ROUTES));
  await page.route("/api/config", (route) => json(route, RAW_CONFIG));
  await page.route("/api/config/pending-restart", (route) => json(route, { pending: false }));
  await page.route("/api/config/validate", (route) =>
    json(route, { ok: true, message: "Configuration is valid." }),
  );
  await page.route("/api/config/preview", (route) =>
    json(route, {
      ...PATCH_RESULT,
      diff: {
        summary: "1 modification",
        modifications: [
          {
            kind: "access_log",
            name: "observability.access_log",
            before: "enabled = true",
            after: "enabled = false",
          },
        ],
      },
    }),
  );
  await page.route("/api/traffic-controls", (route) => json(route, TRAFFIC_CONTROLS));
  await page.route("/api/config/history", (route) => json(route, [HISTORY_ENTRY]));
  await page.route("/api/config/history/snap-001", (route) => json(route, HISTORY_SNAPSHOT));

  // Write endpoints — handled per-step so we can await them explicitly.
  await page.route("/api/config/patch/preview", (route) => {
    const body = route.request().postDataJSON() as {
      ops?: Array<{ readonly op: string }>;
    };
    const ops = body.ops ?? [];
    return json(route, {
      ...PATCH_RESULT,
      operation_summaries: ops.map((operation, opIndex) => ({
        op_index: opIndex,
        op: operation.op,
        summary: `${operation.op} previewed`,
      })),
    });
  });
  await page.route("/api/config/patch/candidate", (route) =>
    json(route, {
      ok: true,
      candidate: PATCH_CANDIDATE,
      base_version: PATCH_RESULT.base_version,
    }),
  );
  await page.route("/api/config/patch/apply", (route) => json(route, PATCH_APPLY_RESULT));
  await page.route("/api/config/rollback", (route) => json(route, { ok: true }));
  await page.route("/api/v1/cache/purge/preview", (route) =>
    json(route, {
      api_version: "v1",
      cache_enabled: true,
      tag_ingestion_enabled: true,
      selector: {
        kind: "tag",
        host: "portal.example.com",
        tags: ["article:42"],
        tag_match: "any",
      },
      selector_digest: "smoke-digest-42",
      preview_token: "v1.smoke.token",
      matched_resources: 2,
      matched_representations: 4,
      memory_entries: 4,
      disk_entries: 2,
      matched_bytes: 8192,
      memory_bytes: 4096,
      disk_bytes: 4096,
      inflight_fills_matched: 0,
      count_accuracy: "exact",
      truncated: false,
      scan_limit: 10000,
      scanned_entries: 8,
      source: "live_cache_index",
      as_of: "2026-10-25T12:00:00Z",
      cache_sequence: 11,
      execution_mode_contract: "reevaluate_selector_with_fence",
      broad_scope: false,
      warnings: [
        {
          code: "JUL_LOCAL_SCOPE_ONLY",
          severity: "info",
          scope: "cache",
          summary: "Cache invalidation applies only to this Jul instance.",
        },
      ],
      samples: [
        {
          host: "portal.example.com",
          path: "/articles/42",
          methods: ["GET", "HEAD"],
          representations: 2,
          tiers: ["memory", "disk"],
          body_bytes: 2048,
          tags: ["article:42"],
          freshness_state: "fresh",
        },
      ],
      config_authority: "managed",
    }),
  );
  await page.route("/api/v1/cache/purge", (route) =>
    json(route, {
      api_version: "v1",
      operation_id: "cp_1_smoke42",
      state: "succeeded",
      terminal: true,
      outcome: "succeeded",
      invalidation_effective: "effective",
      selector: {
        kind: "tag",
        host: "portal.example.com",
        tags: ["article:42"],
        tag_match: "any",
      },
      selector_digest: "smoke-digest-42",
      fence_sequence: 12,
      invalidated_resources: 2,
      invalidated_representations: 4,
      memory_entries_removed: 4,
      disk_entries_removed: 2,
      active_readers_retired: 0,
      fenced_inflight_ops: 0,
      failed_entries: 0,
      remaining_entries: 0,
      started_at: "2026-10-25T12:00:01Z",
      completed_at: "2026-10-25T12:00:01Z",
      warnings: [],
      boot_id: "boot-smoke",
      config_authority: "managed",
    }),
  );

  // Silence the console-health poller that fires on every page mount.
  await page.route("/api/admin/health", (route) => json(route, { status: "ok", latency_ms: 1 }));
}

test.describe("WebSocket Extended CONNECT status", () => {
  const scenarios = [
    {
      protocol: 2,
      active: false,
      detail:
        "inactive; set GODEBUG=http2xconnect=1 before startup and restart; data listeners only",
    },
    {
      protocol: 2,
      active: false,
      detail: "startup switch enabled; no HTTP/2-capable data listener is configured",
    },
    {
      protocol: 2,
      active: true,
      detail: "1 HTTP/2 data listener; process-wide startup switch; restart required to change",
    },
    { protocol: 3, active: false, detail: "unavailable in this build; build with -tags http3" },
    {
      protocol: 3,
      active: false,
      detail: "available in this build; no HTTP/3 listener is configured",
    },
    {
      protocol: 3,
      active: true,
      detail: "1 HTTP/3 listener; Extended CONNECT is advertised by the HTTP/3 server",
    },
  ];
  for (const scenario of scenarios) {
    test(scenario.detail, async ({ page }) => {
      await setupApiMocks(page);
      const name = `WebSocket Extended CONNECT (HTTP/${String(scenario.protocol)})`;
      await page.route("/api/runtime/overview", (route) =>
        json(route, {
          ...OVERVIEW,
          status: [{ group: "Protocols", name, active: scenario.active, detail: scenario.detail }],
        }),
      );
      await page.goto("/");
      await page.getByText("Show capabilities and configuration").focus();
      await page.keyboard.press("Enter");
      const row = page.getByRole("listitem").filter({ has: page.getByText(name, { exact: true }) });
      await expect(row).toBeVisible();
      await expect(
        row.getByText(scenario.active ? "active" : "inactive", { exact: true }),
      ).toBeVisible();
      await expect(row.locator("[title]").filter({ hasText: scenario.detail })).toHaveAttribute(
        "title",
        scenario.detail,
      );
      await expect(page.getByRole("alert").filter({ hasText: /error/i })).toHaveCount(0);
    });
  }

  test("HTTP/3 WebSocket upstream status is separate from the frontend listener", async ({
    page,
  }) => {
    await setupApiMocks(page);
    const name = "WebSocket upstream HTTP/3";
    const detail = "1 HTTP/3 WebSocket upstream pool; backend hop only; outbound UDP required";
    await page.route("/api/runtime/overview", (route) =>
      json(route, {
        ...OVERVIEW,
        status: [{ group: "Upstreams", name, active: true, detail }],
      }),
    );
    await page.goto("/");
    await page.getByText("Show capabilities and configuration").focus();
    await page.keyboard.press("Enter");
    const row = page.getByRole("listitem").filter({ has: page.getByText(name, { exact: true }) });
    await expect(row).toBeVisible();
    await expect(row.getByText("active", { exact: true })).toBeVisible();
    await expect(row.locator("[title]").filter({ hasText: detail })).toHaveAttribute(
      "title",
      detail,
    );
  });
});

// ── Test ──────────────────────────────────────────────────────────────────────

test.describe("Console SPA smoke (UI-1)", () => {
  test("load overview → edit route → diff → apply → rollback", async ({ page }) => {
    await setupApiMocks(page);

    // ── 1. Overview ────────────────────────────────────────────────────────────
    // Navigate to the root; the SPA mounts, queries /api/runtime/overview, and
    // renders the OverviewPanel. Assert the heading is visible — this confirms
    // the SPA bootstrapped, the Zod parse of OverviewSchema succeeded, and the
    // component rendered without hitting an error boundary.
    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Overview" })).toBeVisible();

    // The product name comes from the Overview fixture; seeing it confirms the
    // API response was parsed and threaded into the rendered output.
    await expect(page.getByText(OVERVIEW.product).first()).toBeVisible();

    // ── 2. Routes panel ────────────────────────────────────────────────────────
    await page.getByRole("link", { name: "Routes" }).click();
    await expect(page.getByRole("heading", { name: "Routes" })).toBeVisible();

    // The listen address from the ROUTES fixture must appear in the table,
    // confirming that RouteProjectionSchema was satisfied by the mock data and
    // the table row rendered.
    await expect(page.getByText(":8080")).toBeVisible();

    // ── 3. Open route detail and edit the proxy target ─────────────────────────
    // Click the location row to open the RouteDetail drawer. The RoutesPanel
    // renders rows as <tr> elements with onClick; select the one that contains
    // the current proxy target to be specific.
    await page.getByText("http://app:3000").click();

    // RouteDetail opens in a Drawer. The "Quick edits" section is always visible
    // for a proxy location and contains the "Proxy target" input.
    await expect(page.getByPlaceholder("http://app")).toBeVisible();

    // Change the proxy target to a new value.
    const targetInput = page.getByPlaceholder("http://app");
    await targetInput.fill("http://new-app:4000");

    // The "Set target →" button is now enabled (value differs from current).
    // Clicking it sends POST /api/config/patch/preview and then navigates to /config.
    const patchRequest = page.waitForRequest("/api/config/patch/preview");
    await page.getByRole("button", { name: "Set target →" }).click();
    await patchRequest;

    // ── 4. Config panel — diff visible ─────────────────────────────────────────
    // The SPA navigated to /config after the patch was previewed. ConfigPanel
    // picks up the pending draft from the in-memory handoff, loads the raw
    // config from /api/config, and shows the pre-computed diff. The "atomic
    // patch" badge signals we are in patch mode, and the "Pending changes"
    // section shows the diff.
    await expect(page.getByText("atomic patch", { exact: true })).toBeVisible();
    await expect(page.getByText("Pending changes", { exact: true })).toBeVisible();

    // The diff summary line from the fixture must be rendered by DiffView.
    await expect(page.getByText("1 modification", { exact: true })).toBeVisible();

    // ── 5. Apply the patch ─────────────────────────────────────────────────────
    // #81 standardizes the hot-path primary action on "Apply live". Clicking it
    // opens a ConfirmDialog with the same action label.
    await page.getByRole("button", { name: "Apply live" }).click();

    const applyDialog = page.getByRole("dialog", { name: "Apply live?" });
    await expect(applyDialog).toBeVisible();

    // Intercept the apply request so we can assert it was sent.
    const applyRequest = page.waitForRequest("/api/config/patch/apply");
    await applyDialog.getByRole("button", { name: "Apply live" }).click();
    await applyRequest;

    // After a successful apply, ConfigPanel shows the ApplyOutcomeBanner. The
    // outcome for a non-pending-reload apply with runtimeObserved=false is
    // "reload-pending" ("Applied — runtime reloading"). The banner has
    // role=status per ApplyOutcomeBanner's implementation.
    await expect(page.getByRole("status")).toBeVisible();

    // ── 6. History panel — rollback ────────────────────────────────────────────
    await page.getByRole("link", { name: "History" }).click();
    await expect(page.getByRole("heading", { name: "History" })).toBeVisible();

    // The single history entry from our fixture appears in the table.
    await expect(page.getByText("snap-001")).toBeVisible();

    // "Rollback" initiates a rollback for this snapshot. Clicking it opens a
    // ConfirmDialog that fetches the snapshot and shows a diff.
    await page.route("/api/config/history/snap-001/diff", (route) =>
      json(route, {
        summary: "rollback to snap-001",
        modifications: [],
        base_version: "v1",
      }),
    );
    await page.getByRole("button", { name: "Rollback" }).click();

    // The rollback ConfirmDialog appears.
    await expect(page.getByText("Roll back to this snapshot?")).toBeVisible();

    // Intercept the rollback request.
    const rollbackRequest = page.waitForRequest("/api/config/rollback");
    await page.getByRole("button", { name: "Roll back" }).click();
    await rollbackRequest;

    // The dialog is dismissed after the rollback POST returns.
    await expect(page.getByText("Roll back to this snapshot?")).not.toBeVisible();
  });

  test("raw config preview exposes server consequences with keyboard disclosure", async ({
    page,
  }) => {
    await setupApiMocks(page);
    await page.route("/api/config/preview", (route) => json(route, PATCH_RESULT));
    await page.goto("/config");

    const editor = page.locator(".cm-content");
    await expect(editor).toContainText('proxy_pass = "http://app:3000"');
    await editor.focus();
    const previewRequest = page.waitForRequest("/api/config/preview");
    await page.keyboard.press("ControlOrMeta+End");
    await page.keyboard.type(" # changed");
    expect((await previewRequest).headers()["x-jul-base-version"]).toBe("v1");

    const consequences = page.getByRole("region", { name: "Configuration consequences" });
    await expect(
      consequences.getByText(
        "Matching traffic will use a different backend; reachability is not verified.",
      ),
    ).toBeVisible();
    await expect(consequences.getByText("docs/upstreams.md")).toBeVisible();
    await expect(consequences.getByText("Evidence: not observed")).toBeVisible();

    const supporting = consequences.getByText("A retry can repeat upstream work.");
    await expect(supporting).toBeHidden();
    const disclosure = consequences.getByText("More consequences (1)");
    await disclosure.focus();
    await page.keyboard.press("Enter");
    await expect(supporting).toBeVisible();
    await page.keyboard.press("Enter");
    await expect(supporting).toBeHidden();
  });

  test("creates routes with deterministic existing-server and new-server batches", async ({
    page,
  }) => {
    await setupApiMocks(page);
    await page.goto("/routes");

    await page.getByRole("button", { name: "New route" }).first().click();
    await expect(page.getByRole("heading", { name: "Create route" })).toBeVisible();
    await page.getByLabel("Path").fill("/api");
    await page.getByLabel("HTTP upstream target").fill("http://api:3000");

    const existingPreview = page.waitForRequest("/api/config/patch/preview");
    await page.getByRole("button", { name: "Review lifecycle and diff →" }).click();
    const existingBody = (await existingPreview).postDataJSON() as {
      ops: Array<Record<string, unknown>>;
    };
    expect(existingBody.ops.map((operation) => operation.op)).toEqual(["location_add"]);
    expect(existingBody.ops[0]).toMatchObject({
      op: "location_add",
      listen: ":8080",
      server_names: [],
      match_set: { type: "prefix", path: "/api" },
      action: { kind: "proxy", target: "http://api:3000" },
    });
    await expect(page).toHaveURL(/\/config$/);

    await page.getByRole("link", { name: "Routes" }).click();
    await page.getByRole("button", { name: "New route" }).first().click();
    await page.getByRole("radio", { name: /Create a new server/ }).check();
    await page.getByLabel("New listener").fill(":9090");
    await page.getByLabel("New server names (optional)").fill("b.example, a.example");
    await page.getByLabel("Path").fill("/v2");
    await page.getByLabel("HTTP upstream target").fill("http://v2:3000");

    const newServerPreview = page.waitForRequest("/api/config/patch/preview");
    await page.getByRole("button", { name: "Review lifecycle and diff →" }).click();
    const newServerBody = (await newServerPreview).postDataJSON() as {
      ops: Array<Record<string, unknown>>;
    };
    expect(newServerBody.ops.map((operation) => operation.op)).toEqual([
      "server_add",
      "location_add",
    ]);
    expect(newServerBody.ops[0]).toMatchObject({
      op: "server_add",
      listen: ":9090",
      server_names: ["a.example", "b.example"],
    });
    expect(newServerBody.ops[1]).toMatchObject({
      op: "location_add",
      listen: ":9090",
      server_names: ["a.example", "b.example"],
      match_set: { type: "prefix", path: "/v2" },
    });
    await expect(page).toHaveURL(/\/config$/);
  });

  test("previews exact route deletion and cancel performs no handoff or apply", async ({
    page,
  }) => {
    await setupApiMocks(page);
    let applyCalls = 0;
    await page.route("/api/config/patch/apply", (route) => {
      applyCalls += 1;
      return json(route, PATCH_APPLY_RESULT);
    });

    await page.goto("/routes");
    await page.getByText("http://app:3000").click();

    const deletePreview = page.waitForRequest("/api/config/patch/preview");
    await page.getByRole("button", { name: /Delete route prefix \/ from/ }).click();
    const deletionBody = (await deletePreview).postDataJSON() as {
      ops: Array<Record<string, unknown>>;
    };
    expect(deletionBody.ops).toEqual([
      {
        op: "location_remove",
        listen: ":8080",
        server_names: [],
        match_type: "prefix",
        path: "/",
      },
    ]);

    await expect(page.getByRole("dialog", { name: "Remove this exact route?" })).toBeVisible();
    await expect(page.getByText(/does not cascade to upstreams/)).toBeVisible();
    await page.getByRole("button", { name: "Cancel" }).click();
    await expect(page.getByRole("dialog", { name: "Remove this exact route?" })).not.toBeVisible();
    await expect(page).toHaveURL(/\/routes$/);
    expect(applyCalls).toBe(0);
  });
});

test("traffic controls exposes the access-log editor", async ({ page }) => {
  await setupApiMocks(page);
  await page.goto("/traffic");

  await expect(page.getByRole("heading", { name: "Traffic Controls" })).toBeVisible();
  const accessCard = page
    .getByText("Access Logging", { exact: true })
    .locator("..", { hasText: "enabled" });
  await expect(accessCard).toBeVisible();
  await accessCard.getByRole("button", { name: "Edit" }).click();

  await expect(page.getByText("Edit access logging")).toBeVisible();
  await expect(page.getByRole("checkbox", { name: "Enable request access logging" })).toBeChecked();

  await page.getByRole("checkbox", { name: "Enable request access logging" }).uncheck();
  await page.getByRole("button", { name: "Review in editor →" }).click();

  await expect(page).toHaveURL(/\/config$/);
  await expect(page.getByText("Pending changes", { exact: true })).toBeVisible();
});

// ── Role-based gating (P3-04) ─────────────────────────────────────────────────
//
// These scenarios mock GET /api/admin/me with a concrete identity so the
// PermissionProvider resolves a role and the Console gates controls proactively.
// The server remains authoritative (proven by the Go role-matrix E2E); here we
// assert only the browser-visible half: the identity is shown and mutating
// controls the caller cannot use are disabled, with the reason surfaced.

/** Identity fixtures mirror IdentitySchema; permission sets match the predefined roles. */
const VIEWER_IDENTITY = {
  principal: "auditbot",
  role: "viewer",
  token_id: "0f1e2d3c",
  permissions: [
    "status:read",
    "metrics:read",
    "config:read",
    "history:read",
    "observability:read",
    "audit:read",
  ],
  legacy: false,
};

const OPERATOR_IDENTITY = {
  principal: "op",
  role: "operator",
  token_id: "a1b2c3d4",
  permissions: [
    "status:read",
    "metrics:read",
    "config:read",
    "config:write",
    "config:apply",
    "history:read",
    "history:rollback",
    "plugins:upload",
    "observability:read",
    "audit:read",
    "audit:export",
    "cache:purge",
    "reload:trigger",
  ],
  legacy: false,
};

/** mockIdentity overrides GET /api/admin/me with a concrete identity fixture. */
async function mockIdentity(page: Page, identity: unknown): Promise<void> {
  await page.route("/api/admin/me", (route) => json(route, identity));
}

test.describe("Diagnose discovery", () => {
  test.use({ hasTouch: true });
  for (const [width, height] of [[1280, 800], [390, 844]] as const) {
    test(`fits discovery and findings at ${width}×${height}`, async ({ page }, testInfo) => {
      test.setTimeout(60_000);
      const capture = async (label: string) => {
        if (process.env.JUL_DIAGNOSE_CAPTURE === "1") {
          await testInfo.attach(label, { body: await page.screenshot({ timeout: 10_000 }), contentType: "image/png" });
        }
      };
      await page.setViewportSize({ width, height });
      await setupApiMocks(page);
      await mockIdentity(page, VIEWER_IDENTITY);
      const diagnosis = {
        schema: "jul.diagnosis.v1",
        code: "evidence.target_unattributed",
        conclusion: "unknown",
        summary: "No upstream responder was attributed.",
        scope: { method: "GET", host: "catalog.test", path: "/browse" },
        simulation: { intent: "unknown" },
        attribution: "unknown",
        target: {},
        evidence: [],
        limitations: [],
        freshness: { observed_at: "2026-12-15T12:00:00Z", state: "current" },
        provenance: { producer: "jul", evidence_reads: 1, records_read: 0, bytes_read: 0, duration_ms: 1, provider: "not_used" },
        next_check: { confirm: "Compare the serving route with the intended target." },
      };
      await page.route("/api/v1/diagnose", (route) => json(route, diagnosis));
      await page.goto("/operations/diagnose");
      const search = page.getByRole("combobox", { name: "Find a diagnostic" });
      const shortcut = page.getByRole("button", { name: "No request ID? Find the affected scope" });
      const topicButtons = page.getByLabel("Diagnostic topics").getByRole("button");
      const fitPage = async () => {
        expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
      };
      await expect(search).toBeVisible();
      await expect(topicButtons).toHaveCount(6);
      for (const control of [search, shortcut, ...(width === 1280 ? await topicButtons.all() : [])]) {
        const rect = await control.boundingBox();
        expect(rect).not.toBeNull();
        if (rect) {
          expect(rect.y).toBeGreaterThanOrEqual(0);
          expect(rect.y + rect.height).toBeLessThanOrEqual(height);
        }
      }
      const first = await topicButtons.nth(0).boundingBox();
      const second = await topicButtons.nth(1).boundingBox();
      expect(first).not.toBeNull();
      expect(second).not.toBeNull();
      expect(first?.x === second?.x).toBe(width === 390);
      await fitPage();
      await capture("landing");

      for (const action of ["Clear search", "Browse topics"]) {
        await search.fill("no-such-diagnostic");
        await page.getByRole("button", { name: action }).press("Enter");
        await expect(search).toBeFocused();
        await expect(search).toHaveValue("");
      }

      await search.fill("e");
      await expect(page.getByRole("option")).toHaveCount(6);
      await search.press("Enter");
      await expect(search).toBeVisible();
      await search.press("Tab");
      const showAll = page.getByRole("button", { name: "Show all matching tools" });
      await expect(showAll).toBeFocused();
      await showAll.press("Enter");
      const expandedToolCount = 22;
      await expect(page.getByRole("option")).toHaveCount(expandedToolCount);
      await expect(page.getByRole("option", { name: /^Pacing pool activity/ })).toBeVisible();
      for (const key of ["ArrowDown", "ArrowUp"]) {
        for (let i = 0; i < expandedToolCount; i++) {
          await page.keyboard.press(key);
          const option = page.getByRole("option", { selected: true });
          const bounds = await option.boundingBox();
          expect(bounds).not.toBeNull();
          if (bounds) {
            expect(bounds.y).toBeGreaterThanOrEqual(0);
            expect(bounds.y + bounds.height).toBeLessThanOrEqual(height);
          }
        }
      }
      for (let i = 0; i < 12; i++) await page.keyboard.press("ArrowDown");
      const selectedLabel = await page.getByRole("option", { selected: true }).locator("span").first().innerText();
      await page.keyboard.press("Enter");
      await expect(page.getByRole("heading", { name: selectedLabel, exact: true })).toBeFocused();
      await page.getByRole("button", { name: "Change diagnostic" }).press("Enter");
      await expect(search).toBeFocused();
      const searchBounds = await search.boundingBox();
      expect(searchBounds).not.toBeNull();
      if (searchBounds) {
        expect(searchBounds.y).toBeGreaterThanOrEqual(0);
        expect(searchBounds.y + searchBounds.height).toBeLessThanOrEqual(height);
      }
      await expect(search).toHaveValue("e");
      await expect(search).not.toHaveAttribute("aria-activedescendant");
      await expect(page.getByRole("option", { selected: true })).toHaveCount(0);
      await page.keyboard.press("Enter");
      await expect(search).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(search).toHaveValue("e");
      await expect(page.getByRole("listbox")).toHaveCount(0);
      await search.fill("request ID");
      await capture("autocomplete");
      await search.fill("Route and upstream");
      if (width === 390) {
        const option = page.getByRole("option", { name: /^Route and upstream/ });
        if (process.env.JUL_DIAGNOSE_CAPTURE === "1") {
          await option.tap();
        } else {
          await option.dispatchEvent("click");
        }
      } else {
        await search.press("ArrowDown");
        await search.press("Enter");
      }
      await expect(page.getByRole("heading", { name: "Route and upstream", exact: true })).toBeFocused();
      await page.getByLabel("Host (with port when not 80/443)").fill("catalog.test");
      await page.getByLabel("Path (no query)").fill("/browse");
      await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
      const finding = page.getByRole("article", { name: "Diagnosis finding" });
      await expect(finding).toContainText(diagnosis.summary);
      await fitPage();
      if (process.env.JUL_DIAGNOSE_CAPTURE === "1") await finding.scrollIntoViewIfNeeded();
      await capture("completed");
      const change = page.getByRole("button", { name: "Change diagnostic" });
      await change.press("Enter");
      await page.getByRole("button", { name: "Close picker" }).press("Enter");
      await expect(change).toBeFocused();
      await expect(finding).toBeVisible();
      await expect(page.getByLabel("Path (no query)")).toHaveValue("/browse");

      await change.press("Enter");
      await search.fill("");
      await topicButtons.first().press("Enter");
      await search.fill("no-such-diagnostic");
      await expect(search).toBeFocused();
      await page.getByRole("button", { name: "Clear search" }).press("Enter");
      await expect(search).toBeFocused();
      await expect(page.getByRole("region", { name: diagnosticTopics[0].label })).toBeVisible();
      await search.fill("no-such-diagnostic");
      await page.getByRole("button", { name: "Browse topics" }).press("Enter");
      await expect(search).toBeFocused();
      await expect(topicButtons).toHaveCount(6);
      for (const [index, topic] of diagnosticTopics.entries()) {
        await topicButtons.nth(index).press("Enter");
        const rows = page.getByRole("region", { name: topic.label }).getByRole("button");
        await expect(page.getByRole("button", { name: "Back to all topics" })).toBeFocused();
        const tools = diagnosticTools.filter((tool) => tool.topic === topic.id);
        await expect(rows).toHaveCount(tools.length + 1);
        for (const tool of tools) await expect(rows.filter({ hasText: tool.label })).toBeVisible();
        await page.getByRole("button", { name: "Back to all topics" }).press("Enter");
        await expect(topicButtons.nth(index)).toBeFocused();
      }
    });
  }
});

test.describe("Ask Jul Help (browser)", () => {
  test("opens a route finding in Ask Jul with only its bounded projection", async ({ page }) => {
    await setupApiMocks(page);
    await mockIdentity(page, {
      ...VIEWER_IDENTITY,
      permissions: [...VIEWER_IDENTITY.permissions, "ask:use"],
    });

    const finding = {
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
    const prepared: unknown[] = [];
    let confirmations = 0;
    await page.route("/api/v1/diagnose", (route) => json(route, finding));
    await page.route("/api/ask-jul", (route) => json(route, ASKJUL_OVERVIEW));
    await page.route("/api/ask-jul/prepare", async (route) => {
      prepared.push(route.request().postDataJSON());
      return json(route, {
        result: {
          ...ASKJUL_LOCAL_RESULT,
          question: "How does Jul select a route?",
          guidance: [],
          citations: [],
        },
      });
    });
    await page.route("/api/ask-jul/confirm", async (route) => {
      confirmations += 1;
      return json(route, { error: "unexpected_provider_confirmation" }, 500);
    });

    await page.goto("/operations/diagnose");
    await selectDiagnostic(page, "route");
    await page.getByLabel("Host (with port when not 80/443)").fill("127.0.0.1:18081");
    await page.getByLabel("Path (no query)").fill("/api/");
    await page.getByLabel("Path (no query)").press("Enter");
    await expect(page.getByLabel("Diagnosis finding")).toContainText(
      "The serving route differs from the intended target.",
    );
    await page.getByRole("button", { name: "Open Ask Jul with this finding" }).press("Enter");

    const related = page.getByLabel("Related diagnosis");
    await expect(related).toContainText("route.unexpected_selection");
    await expect(related).toContainText("freshness at capture: current");
    await expect(related.getByRole("note")).toContainText("run Diagnose again");
    await expect(related).toContainText("Only its allowlisted code, conclusion, freshness");
    await page.getByRole("button", { name: "Ask about route selection" }).press("Enter");
    await expect(page.getByLabel("Your question")).toHaveValue("How does Jul select a route?");
    await page.getByRole("button", { name: "Prepare answer" }).press("Enter");
    await expect(page.locator("p").filter({ hasText: "Provider egress:" })).toContainText(
      "not sent",
    );
    expect(prepared).toEqual([
      {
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
          target: finding.target,
          activated_at: finding.freshness.generation_activated_at,
        },
      },
    ]);
    expect(JSON.stringify(prepared)).not.toContain("private-diagnosis-id");
    expect(JSON.stringify(prepared)).not.toContain("127.0.0.1:18081");
    expect(
      JSON.stringify((prepared[0] as { finding_context: unknown }).finding_context),
    ).not.toContain("ev1:abc");
    expect(confirmations).toBe(0);

    await page.getByRole("button", { name: "Return to Diagnose" }).press("Enter");
    await expect(page.getByRole("heading", { name: "Route and upstream", exact: true })).toBeVisible();
    await expect(page.getByLabel("Path (no query)")).toHaveValue("/api/");
    await expect(page.getByLabel("Request ID (X-Request-ID)")).toHaveValue("private-diagnosis-id");
    await expect(page.getByLabel("Diagnosis finding")).toContainText(
      "The serving route differs from the intended target.",
    );
    await expect(page.getByLabel("Host (with port when not 80/443)")).toHaveValue(
      "127.0.0.1:18081",
    );

    await page.getByRole("button", { name: "Open Ask Jul with this finding" }).press("Enter");
    await expect(page.locator("p").filter({ hasText: "Provider egress:" })).toContainText(
      "not sent",
    );
    await expect(page.getByLabel("Your question")).toHaveValue("How does Jul select a route?");
    await page.getByRole("button", { name: "Remove local finding" }).press("Enter");
    await expect(page.getByLabel("Related diagnosis")).toHaveCount(0);
    await expect(page.locator("p").filter({ hasText: "Provider egress:" })).toContainText(
      "not sent",
    );
    await expect(page.getByText("route-selection", { exact: true })).toBeVisible();
    expect(prepared).toHaveLength(1);
  });

  test("opens by keyboard, gives local guidance, and reports no provider egress", async ({
    page,
  }) => {
    await setupApiMocks(page);
    await mockIdentity(page, {
      ...VIEWER_IDENTITY,
      permissions: [...VIEWER_IDENTITY.permissions, "ask:use"],
    });

    let preparedRequest: unknown;
    let confirmationCalls = 0;
    await page.route("/api/ask-jul", (route) => json(route, ASKJUL_OVERVIEW));
    await page.route("/api/ask-jul/prepare", async (route) => {
      preparedRequest = route.request().postDataJSON();
      return json(route, { result: ASKJUL_LOCAL_RESULT });
    });
    await page.route("/api/ask-jul/confirm", async (route) => {
      confirmationCalls += 1;
      return json(route, { error: "unexpected_provider_confirmation" }, 500);
    });

    await page.goto("/");
    const helpLink = page.getByRole("link", { name: "Ask Jul" });
    await helpLink.focus();
    await expect(helpLink).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("heading", { name: "Ask Jul" })).toBeVisible();

    await page.getByLabel("Your question").fill(ASKJUL_LOCAL_RESULT.question);
    await page.getByRole("button", { name: "Prepare answer" }).click();
    await expect(
      page.getByText("Start Jul with --proxy, then verify the response with curl."),
    ).toBeVisible();
    const egress = page.locator("p").filter({ hasText: "Provider egress:" });
    await expect(egress).toContainText("not sent");
    await expect(
      page.getByRole("link", { name: "docs/getting-started.md#proxy-to-a-backend" }),
    ).toHaveAttribute(
      "href",
      `https://github.com/victornife/jul/blob/${ASKJUL_BUILD.commit}/docs/getting-started.md#proxy-to-a-backend`,
    );
    expect(preparedRequest).toEqual({
      question: ASKJUL_LOCAL_RESULT.question,
      context: { turns: [], topic_ids: [] },
    });
    expect(confirmationCalls).toBe(0);
  });

  test("asks a follow-up from generated context, keeps typing focus, and withdraws stale reviews", async ({
    page,
  }) => {
    await setupApiMocks(page);
    await mockIdentity(page, {
      ...VIEWER_IDENTITY,
      permissions: [...VIEWER_IDENTITY.permissions, "ask:use"],
    });
    const carry = {
      question: ASKJUL_LOCAL_RESULT.question,
      answer: "Local guidance: Proxy to a backend; `jul check`",
      topic_ids: ["first-proxy", "cli-check"],
    };
    const prepared: { question?: string; context?: { turns?: { question: string }[] } }[] = [];
    const confirmations: unknown[] = [];
    await page.route("/api/ask-jul", (route) =>
      json(route, {
        ...ASKJUL_OVERVIEW,
        provider: { ...ASKJUL_OVERVIEW.provider, state: "enabled" },
      }),
    );
    await page.route("/api/ask-jul/prepare", async (route) => {
      const body = route.request().postDataJSON() as (typeof prepared)[number];
      prepared.push(body);
      if (prepared.length === 1) {
        return json(route, { result: { ...ASKJUL_LOCAL_RESULT, carry_forward: carry } });
      }
      const payload = {
        question: body.question,
        conversation: (body.context?.turns ?? []).map((turn) => ({ question: turn.question })),
        build: ASKJUL_BUILD,
        sources: [
          {
            topic_id: "cli-check",
            source: "docs/cli.md",
            anchor: "jul-check",
            digest: "c".repeat(64),
            content: "Run jul check --config FILE before serving.",
          },
        ],
      };
      return json(route, {
        result: { ...ASKJUL_LOCAL_RESULT, status: "available", provider_egress: "not_sent" },
        preview: {
          token: `token-${String(prepared.length)}`,
          expires_at: "2026-12-11T12:02:00Z",
          question_id: "",
          destination: "https://api.example.test/v1/chat/completions",
          model: "test-model",
          credential_owner: "deployment-admin",
          question: body.question,
          conversation: payload.conversation,
          payload: {
            model: "test-model",
            messages: [
              { role: "system", content: "fixed" },
              { role: "user", content: JSON.stringify(payload) },
            ],
            stream: false,
            max_tokens: 1024,
          },
          request_bytes: 512,
          sources: [],
          build: ASKJUL_BUILD,
          manifest_digest: ASKJUL_BUILD.manifest_digest,
        },
      });
    });
    await page.route("/api/ask-jul/confirm", async (route) => {
      confirmations.push(route.request().postDataJSON());
      return json(route, {
        ...ASKJUL_LOCAL_RESULT,
        status: "cancelled",
        provider_egress: "not_sent",
      });
    });

    await page.goto("/");
    await page.getByRole("link", { name: "Ask Jul" }).click();
    await page.getByLabel("Your question").fill(ASKJUL_LOCAL_RESULT.question);
    await page.getByRole("button", { name: "Prepare answer" }).click();
    await expect(page.getByLabel("Prior question 1")).toHaveValue(carry.question);

    await page.getByLabel("Your question").fill("How do I validate that?");
    await page.getByRole("button", { name: "Prepare answer" }).click();
    await expect(page.getByRole("heading", { name: "Review before sending" })).toBeVisible();
    expect(prepared[1]).toEqual({
      question: "How do I validate that?",
      context: { turns: [carry], topic_ids: [] },
    });

    // Typing in carried context withdraws the review and keeps keyboard focus.
    const editor = page.getByLabel("Prior question 1");
    await editor.click();
    await editor.press("End");
    await page.keyboard.type(" (edited)");
    await expect(editor).toBeFocused();
    await expect(editor).toHaveValue(`${carry.question} (edited)`);
    await expect(page.getByRole("heading", { name: "Review before sending" })).toHaveCount(0);
    await expect(page.getByText(/Jul withdrew the earlier review/)).toBeVisible();
    await expect.poll(() => confirmations).toEqual([{ token: "token-2", confirmed: false }]);

    await page.getByRole("button", { name: "Prepare answer" }).click();
    await expect(page.getByRole("heading", { name: "Carried turn 1" }).locator("..")).toContainText(
      "(edited)",
    );
  });
});

for (const withdrawal of ["acknowledged", "unconfirmed"] as const) {
  test(`Ask Jul Back navigation clears an ${withdrawal} review`, async ({ page }) => {
    await page.route("**/__askjul_bfcache_away", (route) =>
      route.fulfill({ contentType: "text/html", body: "<title>Away</title><p>away page</p>" }),
    );
    await setupApiMocks(page);
    await mockIdentity(page, {
      ...VIEWER_IDENTITY,
      permissions: [...VIEWER_IDENTITY.permissions, "ask:use"],
    });
    await page.route("/api/ask-jul", (route) =>
      json(route, {
        ...ASKJUL_OVERVIEW,
        provider: { ...ASKJUL_OVERVIEW.provider, state: "enabled" },
      }),
    );
    let prepares = 0;
    const confirmations: { token: string; confirmed: boolean }[] = [];
    await page.route("/api/ask-jul/prepare", async (route) => {
      prepares += 1;
      const question = route.request().postDataJSON().question as string;
      const providerQuestion = {
        question,
        conversation: [],
        build: ASKJUL_BUILD,
        sources: [
          {
            topic_id: "first-proxy",
            source: "docs/getting-started.md",
            anchor: "proxy-to-a-backend",
            digest: "d".repeat(64),
            content: "Start Jul with --proxy and check its response.",
          },
        ],
      };
      return json(route, {
        result: { ...ASKJUL_LOCAL_RESULT, status: "available", provider_egress: "not_sent" },
        preview: {
          token: `back-token-${String(prepares)}`,
          expires_at: "2026-12-11T12:02:00Z",
          question_id: "",
          destination: "https://api.example.test/v1/chat/completions",
          model: "test-model",
          credential_owner: "deployment-admin",
          question,
          conversation: [],
          payload: {
            model: "test-model",
            messages: [
              { role: "system", content: "fixed" },
              { role: "user", content: JSON.stringify(providerQuestion) },
            ],
            stream: false,
            max_tokens: 1024,
          },
          request_bytes: 512,
          sources: [],
          build: ASKJUL_BUILD,
          manifest_digest: ASKJUL_BUILD.manifest_digest,
        },
      });
    });
    await page.route("/api/ask-jul/confirm", async (route) => {
      confirmations.push(route.request().postDataJSON() as { token: string; confirmed: boolean });
      if (withdrawal === "unconfirmed") return json(route, { error: "unavailable" }, 503);
      return json(route, {
        ...ASKJUL_LOCAL_RESULT,
        status: "cancelled",
        provider_egress: "not_sent",
      });
    });

    await page.goto("/");
    await page.getByRole("link", { name: "Ask Jul" }).click();
    await page.getByLabel("Your question").fill(ASKJUL_LOCAL_RESULT.question);
    await page.getByRole("button", { name: "Prepare answer" }).click();
    await expect(page.getByRole("heading", { name: "Review before sending" })).toBeVisible();

    await page.goto("/__askjul_bfcache_away");
    await expect(page.getByText("away page")).toBeVisible();
    await page.goBack();
    await expect(page.getByRole("heading", { name: "Ask Jul" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Send to provider" })).toHaveCount(0);
    await expect(page.getByRole("heading", { name: "Review before sending" })).toHaveCount(0);
    await expect
      .poll(() => confirmations.length)
      .toBeGreaterThanOrEqual(withdrawal === "unconfirmed" ? 2 : 1);
    expect(
      confirmations.every(({ token, confirmed }) => token.startsWith("back-token-") && !confirmed),
    ).toBe(true);

    const questionField = page.getByLabel("Your question");
    if ((await questionField.inputValue()) === "")
      await questionField.fill(ASKJUL_LOCAL_RESULT.question);
    await page.getByRole("button", { name: "Prepare answer" }).click();
    await expect(page.getByRole("heading", { name: "Review before sending" })).toBeVisible();
    expect(prepares).toBe(2);
  });
}

test.describe("Console RBAC gating (P3-04)", () => {
  test("viewer sees its identity and cannot roll back", async ({ page }) => {
    await setupApiMocks(page);
    await mockIdentity(page, VIEWER_IDENTITY);

    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Overview" })).toBeVisible();

    // The identity badge reflects the authenticated principal and role.
    await expect(page.locator('[title*="role: viewer"]').first()).toBeVisible();

    // History: a viewer lacks history:rollback, so the control is disabled and
    // the required permission is surfaced as its title. The server would reject
    // the call too — this only avoids leading the operator into a certain 403.
    await page.getByRole("link", { name: "History" }).click();
    await expect(page.getByRole("heading", { name: "History" })).toBeVisible();
    await expect(page.getByText("snap-001")).toBeVisible();
    const rollback = page.getByRole("button", { name: "Rollback" });
    await expect(rollback).toBeDisabled();
    await expect(rollback).toHaveAttribute("title", /history:rollback permission/);

    // Route authoring is independently gated by config:write.
    await page.getByRole("link", { name: "Routes" }).click();
    const newRoute = page.getByRole("button", { name: "New route" }).first();
    await expect(newRoute).toBeDisabled();
    await expect(newRoute).toHaveAttribute("title", /config:write/);
  });

  test("operator identity enables the rollback control", async ({ page }) => {
    await setupApiMocks(page);
    await mockIdentity(page, OPERATOR_IDENTITY);

    await page.goto("/");
    await expect(page.getByRole("heading", { name: "Overview" })).toBeVisible();
    await expect(page.locator('[title*="role: operator"]').first()).toBeVisible();

    // An operator holds history:rollback, so the same control is enabled.
    await page.getByRole("link", { name: "History" }).click();
    await expect(page.getByRole("heading", { name: "History" })).toBeVisible();
    await expect(page.getByText("snap-001")).toBeVisible();
    await expect(page.getByRole("button", { name: "Rollback" })).toBeEnabled();
  });
});

// #645: run against the shipped SPA, including identity and browser storage.
test.describe("Configuration comparison confidentiality", () => {
  test("writer without raw cannot restore a stored privileged comparison", async ({ page }) => {
    await setupApiMocks(page);
    await mockIdentity(page, OPERATOR_IDENTITY);
    let rawRequests = 0;
    await page.route("/api/config", (route) => {
      rawRequests += 1;
      return json(route, { raw: "SYNTHETIC_PRIVILEGED_645", base_version: "private" });
    });
    await page.addInitScript(() => {
      sessionStorage.setItem(
        "__jul_config_pending_draft_v4",
        JSON.stringify({
          kind: "patch",
          ops: [{ op: "compression_set" }],
          previewDiff: { summary: "SYNTHETIC_PRIVILEGED_645" },
        }),
      );
    });
    await page.goto("/config");
    await expect(
      page.getByRole("note").filter({ hasText: "Configuration previews require config:raw" }),
    ).toBeVisible();
    await expect(page.locator("body")).not.toContainText("SYNTHETIC_PRIVILEGED_645");
    expect(rawRequests).toBe(0);
    expect(
      await page.evaluate(() => sessionStorage.getItem("__jul_config_pending_draft_v4")),
    ).toBeNull();
  });

  test("verified permission loss removes an already rendered raw configuration", async ({
    page,
  }) => {
    await setupApiMocks(page);
    await page.route("/api/config", (route) =>
      json(route, { raw: "# SYNTHETIC_PRIVILEGED_645", base_version: "v1" }),
    );
    await page.goto("/config");
    await expect(page.locator(".cm-content")).toContainText("SYNTHETIC_PRIVILEGED_645");
    await mockIdentity(page, OPERATOR_IDENTITY);
    await page.evaluate(() => {
      window.dispatchEvent(new CustomEvent("jul:forbidden"));
    });
    await expect(
      page.getByRole("note").filter({ hasText: "Configuration previews require config:raw" }),
    ).toBeVisible();
    await expect(page.locator("body")).not.toContainText("SYNTHETIC_PRIVILEGED_645");
  });

  test("an initial rejected identity keeps token recovery operable", async ({ page }) => {
    await setupApiMocks(page);
    await page.route("/api/admin/me", (route) => json(route, { error: "unauthorized" }, 401));
    await page.goto("/");
    await expect(page.getByRole("dialog", { name: "Admin token required" })).toBeVisible();
    await expect(page.getByLabel("Token", { exact: true })).toBeEditable();
    await expect(page.getByRole("heading", { name: "Overview" })).not.toBeVisible();
  });

  test("scoped cache invalidation workflow: select scope -> preview -> confirm -> execute and viewer RBAC gating (#621)", async ({
    page,
  }) => {
    await setupApiMocks(page);
    await page.goto("/traffic");
    await expect(page.getByRole("heading", { name: "Global & Traffic Controls" })).toBeVisible();

    const cacheHeading = page.getByText("Cache", { exact: true }).first();
    await cacheHeading.locator("..").getByRole("button", { name: "Edit" }).click();

    const dialog = page.getByRole("dialog", { name: "Edit cache" });
    await expect(dialog).toBeVisible();

    await dialog.getByLabel("Invalidation selector kind").selectOption("tag");
    await dialog.getByLabel("Origin grouping tags").fill("article:42");
    await dialog.getByRole("button", { name: "Preview invalidation scope" }).click();

    const previewRegion = dialog.getByRole("region", { name: "Invalidation preview" });
    await expect(previewRegion).toBeVisible();
    await expect(previewRegion).toContainText("portal.example.com/articles/42");

    await previewRegion.getByRole("button", { name: "Confirm & invalidate" }).click();

    const resultBanner = dialog.getByLabel("Invalidation execution result");
    await expect(resultBanner).toBeVisible();
    await expect(resultBanner).toContainText("cp_1_smoke42");
    await expect(resultBanner).toContainText("effective");

    // Verify viewer identity cannot preview or execute purge (requires cache:purge).
    await mockIdentity(page, VIEWER_IDENTITY);
    await page.goto("/traffic");
    await page
      .getByText("Cache", { exact: true })
      .first()
      .locator("..")
      .getByRole("button", { name: "Edit" })
      .click();
    const viewerDialog = page.getByRole("dialog", { name: "Edit cache" });
    await viewerDialog.getByLabel("Invalidation selector kind").selectOption("tag");
    await viewerDialog.getByLabel("Origin grouping tags").fill("article:42");
    await expect(
      viewerDialog.getByRole("button", { name: "Preview invalidation scope" }),
    ).toBeDisabled();
  });
});

for (const inspectionOnly of [false, true]) {
  test(`bounded cache inspection is keyboard-operable with ${inspectionOnly ? "cache:inspect only" : "configuration read"} (#622)`, async ({
    page,
  }) => {
    await setupApiMocks(page);
    await page.route("/api/admin/me", (route) =>
      json(route, {
        principal: "cache-reader",
        role: "inspect",
        legacy: false,
        permissions: inspectionOnly
          ? ["cache:inspect"]
          : ["status:read", "config:read", "cache:inspect"],
      }),
    );
    const privilegedReads: string[] = [];
    page.on("request", (request) => {
      if (
        /\/api\/(runtime\/overview|admin\/health|routes|stats|config)(?:\?|$)/.test(
          new URL(request.url()).pathname,
        )
      )
        privilegedReads.push(request.url());
    });
    if (inspectionOnly)
      await page.route("/api/traffic-controls", (route) => json(route, { inspection_only: true }));
    let purges = 0;
    let reads = 0;
    await page.route("/api/v1/cache/purge", (route) => {
      purges++;
      return json(route, {}, 403);
    });
    await page.route("/api/v1/cache/inspect", (route) => {
      reads++;
      return json(route, {
        api_version: "v1",
        expires_at: new Date(Date.now() + 60000).toISOString(),
        consistency: "bounded_metadata_capture_not_global_snapshot",
        concurrent_change: "unknown_after_capture",
        policy_source: "global inherited",
        route_cache_state: "host scope",
        inspection: {
          state: "empty",
          captured_at: new Date().toISOString(),
          count_accuracy: "exact",
          truncated: false,
          matched_resources: 0,
          matched_representations: 0,
          memory_entries: 0,
          disk_entries: 0,
          matched_body_bytes: 0,
          resources: [],
          decisions: [],
          evidence_state: "disabled",
          warnings: [],
          memory_occupancy: { bytes: 0, max_bytes: 64000000, entries: 0, evictions: 0 },
          disk_occupancy: null,
          policy: {
            default_ttl_seconds: 60,
            swr_seconds: 10,
            sie_seconds: 5,
            max_entry_bytes: 64000000,
            range_enabled: false,
            fill_lock_enabled: false,
            tag_ingestion_enabled: false,
          },
        },
      });
    });
    await page.goto("/traffic");
    if (!inspectionOnly) {
      await page
        .getByText("Cache", { exact: true })
        .first()
        .locator("..")
        .getByRole("button", { name: "Edit" })
        .click();
    }
    const inspector = page.getByRole("region", { name: "Cache inspector" });
    await expect(inspector).toBeVisible();
    const host = inspector.getByLabel("Configured hostname");
    await host.focus();
    await expect(host).toBeFocused();
    await host.fill("portal.example.com");
    const inspect = inspector.getByRole("button", { name: "Inspect / refresh" });
    await inspect.focus();
    await page.keyboard.press("Enter");
    await expect(inspector.getByText(/No resource metadata/)).toBeVisible();
    await expect(inspector.getByText(/Current global fallback/)).toBeVisible();
    await expect(inspector.getByText(/Memory occupancy/)).toBeVisible();
    await expect(inspector.getByText(/live entries may have changed/)).toBeVisible();
    expect(reads).toBe(1);
    expect(purges).toBe(0);
    if (inspectionOnly) {
      expect(privilegedReads).toEqual([]);
      await expect(page.getByRole("button", { name: "Preview invalidation scope" })).toHaveCount(0);
      await expect(page.getByRole("button", { name: "Review changes" })).toHaveCount(0);
    } else {
      await expect(
        page
          .getByRole("dialog", { name: "Edit cache" })
          .getByRole("button", { name: "Preview invalidation scope" }),
      ).toBeDisabled();
    }
  });
}

for (const viewport of [
  { width: 1280, height: 720 },
  { width: 1440, height: 900 },
  { width: 768, height: 1024 },
  { width: 390, height: 844 },
]) {
  test(`shared drawers fit ${String(viewport.width)}x${String(viewport.height)}`, async ({
    page,
  }) => {
    await page.setViewportSize(viewport);
    await setupApiMocks(page);
    await page.route("/api/admin/me", (route) =>
      json(route, {
        principal: "layout-admin",
        role: "admin",
        legacy: false,
        permissions: [
          "status:read",
          "metrics:read",
          "config:read",
          "config:raw",
          "config:write",
          "cache:inspect",
          "cache:purge",
        ],
      }),
    );
    await page.route("/api/traffic-controls", (route) =>
      json(route, { ...TRAFFIC_CONTROLS, compression: { enabled: true } }),
    );
    await page.route("/api/v1/cache/inspect", (route) =>
      json(route, {
        api_version: "v1",
        expires_at: new Date(Date.now() + 60000).toISOString(),
        consistency: "bounded_metadata_capture_not_global_snapshot",
        concurrent_change: "unknown_after_capture",
        policy_source: "global inherited",
        route_cache_state: "host scope",
        inspection: {
          state: "empty",
          captured_at: new Date().toISOString(),
          count_accuracy: "exact",
          truncated: false,
          matched_resources: 0,
          matched_representations: 0,
          memory_entries: 0,
          disk_entries: 0,
          matched_body_bytes: 0,
          resources: [],
          decisions: [],
          evidence_state: "disabled",
          warnings: [],
          memory_occupancy: { bytes: 0, max_bytes: 64000000, entries: 0, evictions: 0 },
          disk_occupancy: null,
          policy: {
            default_ttl_seconds: 60,
            swr_seconds: 10,
            sie_seconds: 5,
            max_entry_bytes: 64000000,
            range_enabled: false,
            fill_lock_enabled: false,
            tag_ingestion_enabled: false,
          },
        },
      }),
    );
    await page.route("/api/security", (route) =>
      json(route, {
        auth_enabled: false,
        require_cert_count: 0,
        waf_enabled: true,
        waf_global_enabled: true,
        waf_locations: 1,
        waf_mode: "block",
        secret_refs: 0,
        base_version: "v1",
      }),
    );

    async function checkDrawer(name: string) {
      const dialog = page.getByRole("dialog", { name });
      await expect(dialog).toBeVisible();
      const result = await dialog.evaluate((element) => {
        const body = element.querySelector<HTMLElement>(".drawer-body");
        if (!body) throw new Error("Missing shared drawer body");
        const bodyRect = body.getBoundingClientRect();
        const clipped = Array.from(body.querySelectorAll<HTMLElement>("*"))
          .filter((child) => {
            const rect = child.getBoundingClientRect();
            return (
              rect.width > 0 &&
              rect.height > 0 &&
              (rect.left < bodyRect.left - 1 || rect.right > bodyRect.right + 1)
            );
          })
          .slice(0, 5)
          .map((child) => `${child.tagName} ${child.className} ${child.textContent?.slice(0, 60)}`);
        const controls = Array.from(
          body.querySelectorAll<HTMLElement>("button, input, select, textarea"),
        ).filter(
          (child) =>
            child.getBoundingClientRect().width > 0 && child.getBoundingClientRect().height > 0,
        );
        const overlapping: string[] = [];
        controls.forEach((first, index) => {
          const a = first.getBoundingClientRect();
          for (const second of controls.slice(index + 1)) {
            const b = second.getBoundingClientRect();
            if (
              Math.min(a.right, b.right) - Math.max(a.left, b.left) > 1 &&
              Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 1
            ) {
              overlapping.push(`${first.tagName} ${second.tagName}`);
            }
          }
        });
        return {
          viewportOverflow:
            document.documentElement.scrollWidth - document.documentElement.clientWidth,
          bodyOverflow: body.scrollWidth - body.clientWidth,
          clipped,
          overlapping,
          scrollable: body.scrollHeight > body.clientHeight,
          bodyOverflowY: getComputedStyle(body).overflowY,
        };
      });
      expect(result.viewportOverflow).toBeLessThanOrEqual(1);
      expect(result.bodyOverflow).toBeLessThanOrEqual(1);
      expect(result.clipped).toEqual([]);
      expect(result.overlapping).toEqual([]);
      if (result.scrollable) expect(result.bodyOverflowY).toBe("auto");
      return dialog;
    }

    await page.goto("/traffic");
    await page
      .getByText("Cache", { exact: true })
      .first()
      .locator("..")
      .getByRole("button", { name: "Edit" })
      .focus();
    await page.keyboard.press("Enter");
    const cache = page.getByRole("dialog", { name: "Edit cache" });
    const inspector = cache.getByRole("region", { name: "Cache inspector" });
    await expect(inspector.getByLabel("Configured hostname")).toBeVisible();
    for (const kind of ["exact_url", "prefix", "glob", "tag"]) {
      await inspector.getByLabel("Filter", { exact: true }).selectOption(kind);
      await expect(inspector.getByLabel("Filter value")).toBeVisible();
      await checkDrawer("Edit cache");
    }
    await inspector.getByLabel("Filter value").fill("article:42");
    await inspector.getByRole("button", { name: "Inspect / refresh" }).focus();
    await page.keyboard.press("Enter");
    await expect(inspector.getByText(/Current global fallback/)).toBeVisible();
    await expect(cache.getByLabel("Configured route helper")).toBeVisible();
    const documentation = inspector.getByRole("link", {
      name: "Policy, limits and evidence documentation",
    });
    await expect(documentation).toHaveAttribute("href", /docs\/cache\.md#bounded-cache-inspection/);
    await expect(documentation).toHaveCSS("text-decoration-line", /underline/);
    await checkDrawer("Edit cache");
    await documentation.focus();
    expect(
      await documentation.evaluate((element) => {
        const rect = element.getBoundingClientRect();
        const body = element.closest(".drawer-body")?.getBoundingClientRect();
        return !!body && rect.top >= body.top && rect.bottom <= body.bottom;
      }),
    ).toBe(true);
    await cache.getByRole("button", { name: "Close", exact: true }).last().focus();
    await page.keyboard.press("Enter");

    await page
      .getByText("Compression", { exact: true })
      .first()
      .locator("..")
      .getByRole("button", { name: "Edit" })
      .focus();
    await page.keyboard.press("Enter");
    const compression = await checkDrawer("Edit compression");
    await expect(compression.getByText("Enable compression")).toBeVisible();
    await compression.getByRole("button", { name: "Close", exact: true }).last().focus();
    await page.keyboard.press("Enter");

    await page.goto("/security");
    await page
      .getByText("Web app firewall", { exact: true })
      .locator("..")
      .getByRole("button", { name: "Edit", exact: true })
      .focus();
    await page.keyboard.press("Enter");
    const waf = page.getByRole("dialog", { name: "Edit web application firewall" });
    await waf.getByRole("button", { name: "+ Add exception" }).focus();
    await page.keyboard.press("Enter");
    await expect(waf.getByLabel("Global exception 1 target")).toBeVisible();
    await checkDrawer("Edit web application firewall");
    await waf.getByRole("button", { name: "Review in editor →" }).focus();
    expect(
      await waf.getByRole("button", { name: "Review in editor →" }).evaluate((element) => {
        const rect = element.getBoundingClientRect();
        return rect.top >= 0 && rect.bottom <= window.innerHeight;
      }),
    ).toBe(true);
  });
}

test.describe("Route cache policy starters, failed/staged/denied flows, and accessibility (#623)", () => {
  test("keyboard-activates starters, surfaces validation/server alerts, hands off staged preview, and enforces RBAC", async ({
    page,
  }) => {
    await setupApiMocks(page);
    await page.route("/api/routes", (route) =>
      json(route, [
        {
          base_version: "v1",
          listen: ":8080",
          server_names: ["portal.example.com"],
          http3: false,
          h2c: false,
          locations: [
            {
              index: 0,
              route_id: "portal-api",
              match: "/api",
              type: "prefix",
              action: "proxy",
              target: "http://app:3000",
              auth: false,
              cache: true,
              compression: false,
              rate_limit: false,
              secure: false,
              require_client_cert: false,
              cache_policy: {
                default_ttl: "5m0s",
                stale_while_revalidate: "30s",
                stale_if_error: "5m0s",
                bypass_cookies: ["session_id"],
                bypass_any_cookie: false,
              },
              cache_effective: {
                global_enabled: true,
                default_ttl: "5m0s",
                default_ttl_source: "route_override",
                max_ttl_source: "none",
                stale_while_revalidate: "30s",
                swr_source: "route_override",
                stale_if_error: "5m0s",
                sie_source: "route_override",
                bypass_mode: "selected_cookies",
                bypass_cookies: ["session_id"],
                lock_enabled: true,
                range_enabled: true,
                memory_max_size: "64m",
                disk_enabled: true,
                max_entry_size: "16m",
              },
            },
          ],
        },
      ]),
    );

    await page.goto("/routes");
    await page.getByText("http://app:3000").click();
    await expect(page.getByText("Cache policy", { exact: true })).toBeVisible();

    // Open the Route cache policy editor via keyboard
    const editPolicyBtn = page.getByRole("button", { name: "Edit cache policy →" });
    await editPolicyBtn.focus();
    await expect(editPolicyBtn).toBeFocused();
    await page.keyboard.press("Enter");

    const editorDialog = page.getByRole("dialog", { name: "Route cache policy" });
    await expect(editorDialog).toBeVisible();
    await expect(editorDialog.getByLabel("Effective route cache posture")).toContainText(
      "selected_cookies (session_id)",
    );

    // 1. Validation error & dormant warning accessibility regions + aria-invalid state
    const defaultTTLInput = editorDialog.getByLabel("Default TTL override");
    const maxTTLInput = editorDialog.getByLabel("Max TTL cap");
    const swrInput = editorDialog.getByLabel("Stale-while-revalidate");
    const sieInput = editorDialog.getByLabel("Stale-if-error");
    const cookieInput = editorDialog.getByLabel(/Cookie names/);
    await defaultTTLInput.fill("10m");
    await maxTTLInput.fill("1m");
    await swrInput.fill("-1s");
    await sieInput.fill("bad");
    await cookieInput.fill("bad name=1");
    await expect(defaultTTLInput).toHaveAttribute("aria-invalid", "true");
    await expect(maxTTLInput).toHaveAttribute("aria-invalid", "true");
    await expect(swrInput).toHaveAttribute("aria-invalid", "true");
    await expect(sieInput).toHaveAttribute("aria-invalid", "true");
    await expect(cookieInput).toHaveAttribute("aria-invalid", "true");
    await expect(editorDialog.getByRole("alert", { name: "Cache policy errors" })).toContainText(
      "default_ttl (10m) must not exceed max_ttl (1m).",
    );
    await expect(editorDialog.getByRole("button", { name: "Preview change →" })).toBeDisabled();

    await editorDialog.getByLabel("Enable caching on this route (cache = true)").uncheck();
    await expect(editorDialog.getByRole("status", { name: "Cache policy warnings" })).toContainText(
      "Route cache is disabled",
    );

    // 2. Keyboard activation of the Conservative dynamic / API starter + failed preview flow
    let failPreview = true;
    await page.route("/api/config/patch/preview", (route) => {
      const body = route.request().postDataJSON() as {
        ops?: Array<{ readonly op: string }>;
      };
      if (failPreview) {
        return json(
          route,
          {
            ok: false,
            message: "Preview rejected by policy guard",
            errors: [
              {
                code: "cache_policy_conflict",
                path: "servers[0].locations[0].cache_policy",
                summary: "Simulated server-side preview failure",
                severity: "error",
              },
            ],
            op_index: 0,
            op: body.ops?.[0]?.op ?? "location_cache_policy_set",
          },
          400,
        );
      }
      return json(route, {
        ...PATCH_RESULT,
        summary: "route :8080/api cache policy set",
        operation_summaries: (body.ops ?? []).map((op, idx) => ({
          op_index: idx,
          op: op.op,
          summary: `${op.op} previewed`,
        })),
        lifecycle: {
          changes: [
            {
              path: "servers.0.locations.0.cache_policy.max_ttl",
              declared: "hot_reload",
              effective: "restart_required",
              subsystem: "cache",
              reason: "staged for restart in test fixture",
              ignored: false,
              reserved: false,
            },
          ],
          can_apply_hot: false,
          can_stage_restart: true,
          hot_paths: [],
          restart_required_paths: ["servers.0.locations.0.cache_policy.max_ttl"],
          new_listener_only_paths: [],
          ignored_deprecated_paths: [],
          validation_rejected_paths: [],
          pending_subsystems: ["cache"],
        },
        diff: {
          summary: "1 modification",
          modifications: [
            {
              kind: "cache",
              name: "portal.example.com :8080 /api",
              before: "max_ttl = none",
              after: "max_ttl = 1m0s",
              detail: "Change cache_policy.max_ttl on route /api",
            },
          ],
        },
      });
    });

    const conservativeStarter = editorDialog.getByRole("button", {
      name: /Conservative dynamic \/ API/i,
    });
    await conservativeStarter.focus();
    await page.keyboard.press("Enter");
    await expect(editorDialog.getByLabel("Default TTL override")).toHaveValue("0s");
    await expect(editorDialog.getByLabel("Max TTL cap")).toHaveValue("1m");

    const previewBtn = editorDialog.getByRole("button", { name: "Preview change →" });
    await expect(previewBtn).toBeEnabled();
    await previewBtn.click();
    await expect(editorDialog.getByRole("alert")).toContainText(
      /Simulated server-side preview failure|Preview rejected/i,
    );

    // 3. Staged restart handoff flow
    failPreview = false;
    await previewBtn.click();
    await expect(page.getByText("atomic patch", { exact: true })).toBeVisible();
    await expect(page.getByText("Change cache_policy.max_ttl on route /api")).toBeVisible();
    await expect(page.getByRole("button", { name: "Save for next restart" })).toBeVisible();

    // 4. Denied / viewer RBAC flow
    await mockIdentity(page, VIEWER_IDENTITY);
    await page.goto("/routes");
    await page.getByText("http://app:3000").click();
    await expect(page.getByRole("button", { name: "Edit cache policy →" })).toBeDisabled();
    await expect(page.getByRole("button", { name: "Disable cache →" })).toBeDisabled();
  });
});
