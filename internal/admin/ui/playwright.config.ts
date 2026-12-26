/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { defineConfig, devices } from "@playwright/test";

// vite preview serves the already-built SPA from the dist directory at a stable
// URL so the Playwright test can intercept every API call via page.route() and
// exercise the full rendered SPA without starting the Go server.
const PREVIEW_PORT = Number(process.env.JUL_CONSOLE_PREVIEW_PORT ?? 4173);
const baseURL = `http://127.0.0.1:${String(PREVIEW_PORT)}`;

// Real-server project: a real jul binary serves the admin API on loopback so
// real-server.spec.ts can validate that the Go admin API response shapes match
// the Zod schemas in client.ts without any mocking. Playwright rebuilds the
// console-enabled binary after the SPA build so Go embeds the exact frontend
// under test. Include the "grpc" tag so the gRPC passthrough tests can hot-reload.
const REAL_SERVER_PORT = 9291;
const realServerURL = `http://127.0.0.1:${String(REAL_SERVER_PORT)}`;

// Determine whether the real-server project is selected so the browser-smoke
// job does not need Go or a jul binary (exit 127).
const selectedProjects = process.argv
  .filter((arg) => arg.startsWith("--project="))
  .map((arg) => arg.slice("--project=".length));
const runRealServer = selectedProjects.length === 0 || selectedProjects.includes("real-server");
const runMocked = selectedProjects.length === 0 || selectedProjects.includes("chromium");

export default defineConfig({
  testDir: "./e2e",
  timeout: 30_000,
  expect: { timeout: 10_000 },
  reporter: process.env.CI ? "github" : "list",
  // CI runners are shared and occasionally slower than a fixed local wait
  // anticipates; retrying absorbs that noise without masking a deterministic
  // failure, which would still fail on every retry.
  retries: process.env.CI ? 2 : 0,
  // Establishes the managed baseline for the real-server project once, after
  // its webServer entry is confirmed healthy and before any spec runs; a
  // no-op for the mocked chromium project. See e2e/global-setup.ts.
  globalSetup: "./e2e/global-setup.ts",
  // The real-server files share one mutable jul process/config/history store.
  // Run them sequentially so stateful lifecycle tests cannot invalidate each
  // other's pending drafts, snapshots, or live configuration mid-assertion.
  workers: runRealServer ? 1 : undefined,
  use: {
    headless: true,
    // Suppress verbose browser logs in CI but keep them locally for debugging.
    video: process.env.CI ? "retain-on-failure" : "off",
    screenshot: "only-on-failure",
  },
  projects: [
    {
      name: "chromium",
      testMatch: ["e2e/smoke.spec.ts", "e2e/issue160-degraded-health.spec.ts"],
      use: { ...devices["Desktop Chrome"], baseURL },
    },
    {
      // real-server project: API-level and browser tests against a real jul binary.
      name: "real-server",
      testMatch: [
        "e2e/diagnose-real-server.spec.ts",
        "e2e/diagnose-auth-real-server.spec.ts",
        "e2e/inspection-real-server.spec.ts",
        "e2e/real-server.spec.ts",
        "e2e/quota-real-server.spec.ts",
        "e2e/issue82-phase5.spec.ts",
        "e2e/issue157-admin-runtime.spec.ts",
        "e2e/issue158-admin-runtime.spec.ts",
        "e2e/issue160-audit-sink.spec.ts",
        "e2e/issue160-transition-event.spec.ts",
        "e2e/issue160-mixed-resources.spec.ts",
      ],
      use: {
        baseURL: realServerURL,
        extraHTTPHeaders: { Authorization: "Bearer jul-e2e-test-token" },
      },
    },
    {
      name: "diagnose-real-server",
      testMatch: [
        "e2e/diagnose-real-server.spec.ts",
        "e2e/diagnose-waf-verification-real-server.spec.ts",
        "e2e/diagnose-admission-real-server.spec.ts",
        "e2e/diagnose-http3-real-server.spec.ts",
        "e2e/diagnose-auth-real-server.spec.ts",
        "e2e/diagnose-grpc-real-server.spec.ts",
        "e2e/diagnose-long-lived-real-server.spec.ts",
      ],
      use: { ...devices["Desktop Chrome"] },
    },
    {
      name: "inspection-real-server",
      testMatch: ["e2e/inspection-real-server.spec.ts"],
      use: { ...devices["Desktop Chrome"] },
    },
    {
      name: "dns-real-server",
      testMatch: ["e2e/dns-real-server.spec.ts"],
      use: { ...devices["Desktop Chrome"] },
    },
    {
      name: "discovery-real-server",
      testMatch: ["e2e/diagnose-discovery-real-server.spec.ts"],
      use: { ...devices["Desktop Chrome"] },
      workers: 1,
    },
    {
      name: "websocket-real-server",
      testMatch: ["e2e/websocket-real-server.spec.ts"],
      use: { ...devices["Desktop Chrome"] },
    },
    {
      name: "quota-workload",
      testMatch: ["e2e/quota-workload-real-server.spec.ts"],
      use: { ...devices["Desktop Chrome"] },
    },
  ],
  // webServer entries: the mocked-API smoke test uses vite preview; the
  // real-server project rebuilds jul at launch so the binary embeds the SPA that
  // the job just produced, rather than an older committed dist snapshot.
  webServer: [
    ...(runMocked
      ? [
          {
            command: `node node_modules/vite/bin/vite.js preview --host 127.0.0.1 --strictPort --port ${String(PREVIEW_PORT)}`,
            url: baseURL,
            reuseExistingServer: !process.env.CI,
            timeout: 30_000,
          },
        ]
      : []),
    ...(runRealServer
      ? [
          {
            command: "cd ../../../ && bash scripts/console-e2e-server.sh",
            url: `${realServerURL}/healthz`,
            reuseExistingServer: !process.env.CI,
            timeout: 60_000,
          },
        ]
      : []),
  ],
});
