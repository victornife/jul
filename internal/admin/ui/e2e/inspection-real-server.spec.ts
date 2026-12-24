/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { execFileSync, spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import { mkdtemp, realpath, rm, writeFile } from "node:fs/promises";
import { createServer, type ServerResponse } from "node:http";
import { tmpdir } from "node:os";
import { resolve } from "node:path";
import { test, expect, request } from "@playwright/test";
import { OverviewSchema, RawConfigSchema } from "../src/api/client.ts";
import { DiagnosisSchema, type Diagnosis } from "../src/api/diagnosis.ts";

test.use({ extraHTTPHeaders: {} });

function stablePressure(d: Diagnosis) {
  const p = d.pressure?.process;
  const i = d.pressure?.inspection;
  return {
    ...d,
    freshness: { ...d.freshness, observed_at: "" },
    provenance: { ...d.provenance, duration_ms: 0 },
    pressure: {
      process: p && { ...p, sampled_at: "", rss_bytes: undefined, open_descriptors: undefined, descriptor_headroom: undefined },
      inspection: i && { ...i, sampled_at: "" },
    },
  };
}

test("packaged inspection and guest capacity agree across API, CLI and Overview", async ({ page }) => {
  test.setTimeout(180_000);
  page.setDefaultTimeout(12_000);
  const root = resolve(import.meta.dirname, "../../../..");
  const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-inspection-e2e-"));
  const packagedBinary = process.env.JUL_INSPECTION_CONSOLE_BIN;
  const binary = packagedBinary ?? resolve(dir, "jul");
  const token = `jul-inspection-e2e-${randomUUID()}`;
  const env = { ...process.env, JUL_EFFECTIVE_VERSION_KEY_FILE: resolve(dir, "version.key") };
  const held: ServerResponse[] = [];
  let originCalls = 0;
  const origin = createServer((_req, res) => {
    originCalls++;
    held.push(res);
  });
  await new Promise<void>((ok) => origin.listen(0, "127.0.0.1", ok));
  const originAddress = origin.address();
  if (!originAddress || typeof originAddress === "string") throw new Error("origin has no TCP address");
  const freePort = async () => {
    const listener = createServer();
    await new Promise<void>((ok) => listener.listen(0, "127.0.0.1", ok));
    const address = listener.address();
    if (!address || typeof address === "string") throw new Error("listener has no TCP address");
    await new Promise<void>((ok, fail) => listener.close((err) => err ? fail(err) : ok()));
    return address.port;
  };
  const adminPort = await freePort();
  let servingPort = await freePort();
  while (servingPort === adminPort) servingPort = await freePort();
  const adminURL = `http://127.0.0.1:${adminPort}`;
  const servingURL = `http://127.0.0.1:${servingPort}`;
  const api = await request.newContext({
    baseURL: adminURL,
    extraHTTPHeaders: { Authorization: `Bearer ${token}` },
    timeout: 150_000,
  });
  const traffic = await request.newContext({ timeout: 150_000 });
  let server: ReturnType<typeof spawn> | undefined;
  let output = "";
  const pending: Promise<{ status: number; plugin: string | undefined } | { error: unknown }>[] = [];
  const sendTraffic = () => {
    pending.push(traffic.get(servingURL).then(
      (response) => ({ status: response.status(), plugin: response.headers()["x-plugin"] }),
      (error: unknown) => ({ error }),
    ));
  };
  try {
    if (!packagedBinary) {
      execFileSync("go", ["build", "-tags", "console waf wasmplugins", "-o", binary, "./cmd/jul"], {
        cwd: root, env, timeout: 120_000, stdio: "pipe",
      });
    }
    execFileSync(binary, ["version-key", "init"], { cwd: root, env, stdio: "pipe" });
    const configPath = resolve(dir, "jul.toml");
    await writeFile(configPath, `
[global]
config_authority = "managed"
[global.inspection]
mode = "enforce"
max_buffered_bytes = "64m"
max_response_header_bytes = "8k"
max_guest_capacity_bytes = "64m"
[plugins.p]
path = ${JSON.stringify(resolve(root, "testdata/plugins/header-inject.wasm"))}
memory_limit = "16m"
max_instances = 4
max_request_body = "1k"
max_response_body = "1k"
[waf]
enabled = true
mode = "block"
request_body_limit = "1k"
inline_rules = """
SecArgumentsLimit 1
SecResponseBodyLimit 1024
"""
[[servers]]
listen = "127.0.0.1:${servingPort}"
server_names = ["localhost"]
max_header_bytes = "8k"
[[servers.locations]]
match = { type = "prefix", path = "/" }
proxy_pass = "http://127.0.0.1:${originAddress.port}"
plugins = ["p"]
[observability.access_log]
enabled = false
[observability.metrics]
route_label = false
[observability.tracing]
enabled = false
[admin]
enabled = true
listen = "127.0.0.1:${adminPort}"
token = "${token}"
console = true
history_dir = ${JSON.stringify(resolve(dir, "history"))}
`);
    server = spawn(binary, ["serve", "-config", configPath], { cwd: root, env });
    const recordOutput = (chunk: Buffer) => { output = (output + chunk.toString()).slice(-65_536); };
    server.stdout?.on("data", recordOutput);
    server.stderr?.on("data", recordOutput);
    await expect.poll(async () => {
      if (server?.exitCode !== null || server.signalCode !== null) throw new Error(`jul exited: ${output}`);
      try {
        return (await api.get("/healthz", { timeout: 500 })).status();
      } catch {
        return 0;
      }
    }, { timeout: 30_000 }).toBe(200);
    const adoption = await api.get("/api/config/adopt-external/preview");
    expect(adoption.status(), await adoption.text()).toBe(200);
    const preview = await adoption.json() as { observed_digest: string; base_version: string };
    const adopted = await api.post("/api/config/adopt-external", {
      data: { mode: "hot", confirm: true, ...preview },
    });
    expect(adopted.status(), await adopted.text()).toBe(200);

    const snapshot = async () => {
      const response = await api.get("/api/runtime/overview");
      expect(response.status(), await response.text()).toBe(200);
      const inspection = OverviewSchema.parse(await response.json()).inspection;
      if (!inspection) throw new Error("inspection projection unavailable");
      return inspection;
    };
    const checkStatusAgreement = async (overview: Awaited<ReturnType<typeof snapshot>>) => {
      const response = await api.get("/api/v1/status");
      expect(response.status(), await response.text()).toBe(200);
      type Status = { inspection: {
        effective: { mode: string };
        draining: boolean;
        active_leases: number;
        plugin_guest_reserved_bytes: number;
        plugin_guest_capacity_limit_bytes: number;
        plugin_guest_failed_teardowns: number;
        plugin_guest_admission_blocked_reason: string;
        plugin_guest_actual_bytes_state: string;
      } };
      const apiStatus = await response.json() as Status;
      const cliStatus = JSON.parse(execFileSync(binary, ["status", "--endpoint", adminURL, "--json"], {
        cwd: root, env: { ...env, JUL_TOKEN: token }, timeout: 15_000, encoding: "utf8",
      })) as Status;
      for (const status of [apiStatus.inspection, cliStatus.inspection]) {
        expect(status.effective.mode).toBe(overview.effective.mode);
        expect(status.draining).toBe(overview.draining);
        expect(status.active_leases).toBe(overview.active_leases);
        expect(status.plugin_guest_reserved_bytes).toBe(overview.plugin_guest_reserved_bytes);
        expect(status.plugin_guest_capacity_limit_bytes).toBe(overview.plugin_guest_capacity_limit_bytes);
        expect(status.plugin_guest_failed_teardowns).toBe(overview.plugin_guest_failed_teardowns);
        expect(status.plugin_guest_admission_blocked_reason).toBe(overview.plugin_guest_admission_blocked_reason);
        expect(status.plugin_guest_actual_bytes_state).toBe(overview.plugin_guest_actual_bytes_state);
      }
    };
    const initial = await snapshot();
    expect(initial.minimum_request_bytes).toBeGreaterThan(0);
    expect(initial.plugin_guest_reserved_bytes).toBe(16 * 1024 * 1024);
    expect(initial.plugin_guest_capacity_limit_bytes).toBe(64 * 1024 * 1024);
    expect(initial.plugin_guest_failed_teardowns).toBe(0);
    expect(initial.plugin_guest_admission_blocked_reason).toBe("");
    expect(initial.plugin_guest_actual_bytes_state).toBe("unavailable_engine_measurement");
    await checkStatusAgreement(initial);
    const cliText = execFileSync(binary, ["status", "--endpoint", adminURL], {
      cwd: root, env: { ...env, JUL_TOKEN: token }, timeout: 15_000, encoding: "utf8",
    });
    expect(cliText).toContain("inspection guest admission: failed_teardowns=0 blocked_reason=none");
    const beforeInvalid = RawConfigSchema.parse(await (await api.get("/api/config")).json());
    const invalid = await api.post("/api/config/patch/apply", {
      data: {
        base_version: beforeInvalid.base_version,
        ops: [{ op: "global_set", global: { inspection: { max_guest_capacity_bytes: "1m" } } }],
      },
    });
    const invalidBody = await invalid.text();
    expect(invalid.ok(), invalidBody).toBe(false);
    expect(invalidBody).toMatch(/guest|capacity/i);
    const afterInvalid = await snapshot();
    expect(afterInvalid.plugin_guest_reserved_bytes).toBe(initial.plugin_guest_reserved_bytes);
    expect(afterInvalid.plugin_guest_capacity_limit_bytes).toBe(initial.plugin_guest_capacity_limit_bytes);
    await checkStatusAgreement(afterInvalid);
    let active = initial;
    for (let count = 1; count <= 64 && !active.draining; count++) {
      sendTraffic();
      await expect.poll(() => originCalls).toBe(count);
      active = await snapshot();
      const used = active.usage.base_bytes + active.usage.buffer_bytes +
        active.usage.waf_state_bytes + (active.usage.audit_bytes ?? 0);
      if (used > (initial.minimum_request_bytes ?? 0)) break;
    }
    const used = active.usage.base_bytes + active.usage.buffer_bytes +
      active.usage.waf_state_bytes + (active.usage.audit_bytes ?? 0);
    expect(used).toBeGreaterThan(initial.minimum_request_bytes ?? 0);
    const baselineResponse = await api.get("/api/config");
    const baseline = RawConfigSchema.parse(await baselineResponse.json());
    const apply = await api.post("/api/config/patch/apply", {
      data: {
        base_version: baseline.base_version,
        ops: [{ op: "global_set", global: { inspection: {
          max_buffered_bytes: String(used - 1),
        } } }],
      },
    });
    expect(apply.status(), await apply.text()).toBe(200);
    await expect.poll(async () => (await snapshot()).draining).toBe(true);
    await checkStatusAgreement(await snapshot());

    await page.goto(`${adminURL}/?inspection=1`);
    const tokenDialog = page.getByRole("dialog", { name: "Admin token required" });
    await tokenDialog.getByLabel("Token").fill(token);
    await tokenDialog.getByRole("button", { name: "Save & retry" }).press("Enter");
    const card = page.getByRole("region", { name: "Inspection resources" });
    await expect(card.getByText(/Mode: enforce\..*Draining\./)).toBeVisible();
    await expect(card.getByText("16.0 MiB / 64.0 MiB")).toBeVisible();
    await expect(card.getByText("unavailable_engine_measurement")).toBeVisible();
    await expect(card.getByText("Unresolved guest teardowns").locator("..").getByText("0", { exact: true })).toBeVisible();
    await expect(card.getByText("Guest admission safety gate").locator("..").getByText("Clear")).toBeVisible();
    const callsBefore = originCalls;
    const refused = await traffic.get(servingURL);
    expect(refused.status()).toBe(503);
    expect(refused.headers()["retry-after"]).toBe("1");
    expect((await refused.text()).trim()).toBe("inspection_overloaded");
    expect(originCalls).toBe(callsBefore);

    const pressure = async (expectedMode: "enforce" | "observe") => {
      const path = "/api/v1/diagnose";
      const nativeResponse = await api.post(path, { data: { question: "pressure" } });
      expect(nativeResponse.status(), await nativeResponse.text()).toBe(200);
      const native = DiagnosisSchema.parse(await nativeResponse.json());
      expect(native).toMatchObject({ code: "pressure.sampled", scope: { question: "pressure" }, provenance: { provider: "not_used" } });
      expect(native.scope.request_id).toBeUndefined();
      expect(native.pressure?.inspection?.mode).toBe(expectedMode);
      if (process.platform === "linux") {
        expect(native.pressure?.process?.rss_bytes).toBeGreaterThan(0);
        expect(native.pressure?.process?.open_descriptors).toBeGreaterThan(0);
        expect(native.pressure?.process?.descriptor_limit).toBeGreaterThan(0);
        expect(native.pressure?.process?.descriptor_limit_source).toBe("process_soft_limit");
        expect(native.pressure?.process?.descriptor_headroom).toBe(
          (native.pressure?.process?.descriptor_limit ?? 0) - (native.pressure?.process?.open_descriptors ?? 0),
        );
      }
      const cli = JSON.parse(execFileSync(binary, ["diagnose", "--question", "pressure", "--endpoint", adminURL, "--json"], {
        cwd: root, env: { ...env, JUL_TOKEN: token }, timeout: 15_000, encoding: "utf8",
      })) as { diagnosis: unknown };
      expect(stablePressure(DiagnosisSchema.parse(cli.diagnosis))).toEqual(stablePressure(native));
      await page.goto(`${adminURL}/operations/diagnose`);
      await page.getByRole("radio", { name: "Is this Jul process running out of headroom?" }).press("Space");
      const [result] = await Promise.all([
        page.waitForResponse((res) => res.url().endsWith(path)),
        page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter"),
      ]);
      expect(stablePressure(DiagnosisSchema.parse(await result.json()))).toEqual(stablePressure(native));
      const finding = page.getByRole("article", { name: "Diagnosis finding" });
      await expect(finding).toContainText("pressure.sampled");
      await expect(finding.getByLabel("Next check")).toContainText(native.next_check.confirm);
      await expect(finding.getByLabel("Inspection governor")).toContainText("bytes since boot: 1 refused");
      await expect(finding.getByRole("link", { name: "Open Overview" })).toHaveAttribute("href", "/");
      await page.goto(`${adminURL}/?inspection=1`);
      return native.pressure?.inspection;
    };
    const saturated = await pressure("enforce");
    expect(saturated?.used_accounted_bytes).toBe(used);
    expect(saturated?.decisions_since_boot.find((event) => event.reason === "bytes")).toMatchObject({ refused: 1, would_refuse: 0 });

    const currentResponse = await api.get("/api/config");
    const current = RawConfigSchema.parse(await currentResponse.json());
    const observe = await api.post("/api/config/patch/apply", {
      data: {
        base_version: current.base_version,
        ops: [{ op: "global_set", global: { inspection: { mode: "observe" } } }],
      },
    });
    expect(observe.status(), await observe.text()).toBe(200);
    await expect.poll(async () => (await snapshot()).effective.mode).toBe("observe");
    await checkStatusAgreement(await snapshot());
    sendTraffic();
    await expect.poll(() => originCalls).toBe(callsBefore + 1);
    await expect(card.getByText(/Mode: observe\..*Draining\./)).toBeVisible();
    await expect(card.getByText(/configured-limit pressure without refusing it/)).toBeVisible();
    for (const response of held) response.writeHead(204).end();
    expect(await Promise.all(pending)).toEqual(
      Array<{ status: number; plugin: string }>(pending.length).fill({ status: 204, plugin: "header-inject" }),
    );
    await expect.poll(async () => {
      const state = await snapshot();
      return { draining: state.draining, leases: state.active_leases, usage: state.usage };
    }).toEqual({
      draining: false,
      leases: 0,
      usage: { base_bytes: 0, buffer_bytes: 0, waf_state_bytes: 0, audit_bytes: 0 },
    });
    await checkStatusAgreement(await snapshot());
    await expect(card.getByText(/Mode: observe\./)).toBeVisible();
    await expect(card.getByText(/Draining\./)).toHaveCount(0);

    await expect(card.getByRole("img", { name: /Accounted inspection bytes across/ })).toBeVisible();
    let releasePoll = () => {};
    const pollGate = new Promise<void>((resolvePoll) => { releasePoll = resolvePoll; });
    let finishPoll = () => {};
    const pollFinished = new Promise<void>((resolvePoll) => { finishPoll = resolvePoll; });
    let pollBlocked = false;
    const overviewURL = `${adminURL}/api/runtime/overview`;
    const stallPoll = async (route: import("@playwright/test").Route) => {
      const response = await route.fetch();
      const data = await response.json() as { inspection: { usage: { base_bytes: number } } };
      data.inspection.usage.base_bytes = 24_680;
      pollBlocked = true;
      await pollGate;
      try {
        await route.fulfill({ response, json: data });
      } finally {
        finishPoll();
      }
    };
    await page.route(overviewURL, stallPoll);
    try {
      await expect.poll(() => pollBlocked).toBe(true);
      await expect(card.getByText(/Inspection data may be stale/)).toBeVisible({ timeout: 12_000 });
      await expect(card.getByRole("img", { name: /Accounted inspection bytes across/ })).toHaveCount(0);
      releasePoll();
      await pollFinished;
      await expect(card.getByText("24.1 KiB")).toBeVisible();
      await expect(card.getByText(/Inspection data may be stale/)).toBeVisible();
    } finally {
      releasePoll();
      if (pollBlocked) await pollFinished;
      await page.unroute(overviewURL, stallPoll);
    }
    await expect(card.getByText(/Inspection data may be stale/)).toHaveCount(0);
    await expect(card.getByText(/Mode: observe\./)).toBeVisible();

    const summary = page.locator("summary").filter({ hasText: "Show inspection resources" });
    await summary.press("Enter");
    let missingResponses = 0;
    const omitInspection = async (route: import("@playwright/test").Route) => {
      const response = await route.fetch();
      const data = await response.json() as Record<string, unknown>;
      expect(data.inspection).toBeTruthy();
      delete data.inspection;
      delete data.inspection_error;
      missingResponses++;
      await route.fulfill({ response, json: data });
    };
    await page.route(overviewURL, omitInspection);
    try {
      await expect.poll(() => missingResponses).toBeGreaterThan(0);
      await expect(summary.getByText("Inspection status unavailable")).toBeVisible();
      await summary.press("Enter");
      await expect(card.getByText("Inspection status unavailable.")).toBeVisible();
      await expect(card.getByText(/Mode: observe\./)).toHaveCount(0);
    } finally {
      await page.unroute(overviewURL, omitInspection);
    }
    const recovered = await pressure("observe");
    expect(recovered?.used_accounted_bytes).toBe(0);
    expect(recovered?.decisions_since_boot.find((event) => event.reason === "bytes")).toMatchObject({ refused: 1, would_refuse: 1 });
    await expect(card.getByText(/Mode: observe\./)).toBeVisible();
    await expect(summary.getByText("Inspection status unavailable")).toHaveCount(0);

    await page.route("**/TrafficControlsPanel-*.js", (route) => route.abort());
    await card.getByRole("link", { name: "Configure inspection in Global settings" }).press("Enter");
    await expect(page.getByRole("alert")).toContainText("This page could not be loaded");
    await expect(page.getByRole("button", { name: "Reload Console" })).toBeVisible();
    await expect(page.getByRole("link", { name: "Overview", exact: true })).toBeVisible();
    await page.getByRole("link", { name: "History", exact: true }).press("Enter");
    await expect(page.getByRole("heading", { name: "Config History" })).toBeVisible();

    await page.unroute("**/TrafficControlsPanel-*.js");
    await page.goto(`${adminURL}/?inspection=1`);
    await card.getByRole("link", { name: "Configure inspection in Global settings" }).press("Enter");
    const globalCard = page.locator(".rounded-lg").filter({ hasText: "Global settings" }).first();
    await globalCard.getByRole("button", { name: "Edit" }).press("Enter");
    const editor = page.getByRole("dialog", { name: "Edit global settings" });
    await editor.getByLabel(/Guest capacity budget/).fill("96m");
    const previewResponse = page.waitForResponse((response) =>
      response.url().includes("/api/config/patch/preview") && response.request().method() === "POST",
    );
    await editor.getByRole("button", { name: "Review changes" }).press("Enter");
    const reviewedPreview = await previewResponse;
    expect(reviewedPreview.status(), await reviewedPreview.text()).toBe(200);
    const previewBody = reviewedPreview.request().postDataJSON() as { ops: unknown };
    expect(previewBody.ops).toEqual([
      { op: "global_set", global: { inspection: { max_guest_capacity_bytes: "96m" } } },
    ]);
    await expect(page).toHaveURL(/\/config$/);
    const applyButton = page.getByRole("button", { name: "Apply live", exact: true });
    await expect(applyButton).toBeEnabled();
    await applyButton.press("Enter");
    const applyDialog = page.getByRole("dialog", { name: "Apply live?" });
    await expect(applyDialog).toBeVisible();
    const acknowledgment = applyDialog.getByRole("checkbox");
    if (await acknowledgment.count() > 0 && !(await acknowledgment.isChecked())) await acknowledgment.press("Space");
    const confirm = applyDialog.getByRole("button", { name: "Apply live", exact: true });
    await expect(confirm).toBeEnabled();
    const applyResponse = page.waitForResponse((response) =>
      response.url().includes("/api/config/patch/apply") && response.request().method() === "POST",
    );
    await confirm.press("Enter");
    const applied = await applyResponse;
    expect(applied.ok(), await applied.text()).toBe(true);
    await expect(applyDialog).not.toBeVisible();
    await expect.poll(async () => (await snapshot()).plugin_guest_capacity_limit_bytes).toBe(96 * 1024 * 1024);
    const updated = await snapshot();
    expect(updated.plugin_guest_reserved_bytes).toBe(initial.plugin_guest_reserved_bytes);
    await checkStatusAgreement(updated);
  } finally {
    for (const response of held) {
      if (!response.writableEnded) response.end();
    }
    await traffic.dispose();
    await Promise.all(pending);
    await api.dispose();
    if (server && server.exitCode === null && server.signalCode === null) {
      const exited = new Promise<void>((ok) => server?.once("exit", () => ok()));
      server.kill("SIGTERM");
      await exited;
    }
    await new Promise<void>((ok, fail) => origin.close((err) => err ? fail(err) : ok()));
    await rm(dir, { recursive: true, force: true });
  }
});
