/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { execFileSync, spawn, type ChildProcess } from "node:child_process";
import { randomUUID } from "node:crypto";
import { mkdtemp, readFile, realpath, rm, writeFile } from "node:fs/promises";
import { createServer as createHTTPServer, type ServerResponse } from "node:http";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { resolve } from "node:path";
import {
  expect,
  request,
  test,
  type APIRequestContext,
  type BrowserContext,
} from "@playwright/test";

test("operation caps preserve account progress during an authenticated export flood", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const root = resolve(import.meta.dirname, "../../../..");
  const example = resolve(root, "examples/application-quotas");
  const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-quota-workload-e2e-"));
  const binary = resolve(dir, "jul");
  const env = {
    ...process.env,
    JUL_EFFECTIVE_VERSION_KEY_FILE: resolve(dir, "version.key"),
  };
  const freePort = async () => {
    const listener = createServer();
    await new Promise<void>((ok) => listener.listen(0, "127.0.0.1", ok));
    const address = listener.address();
    if (!address || typeof address === "string") throw new Error("listener has no TCP address");
    await new Promise<void>((ok, fail) => listener.close((err) => (err ? fail(err) : ok())));
    return address.port;
  };
  const servingPort = await freePort();
  let backendPort = await freePort();
  while (backendPort === servingPort) backendPort = await freePort();
  let adminPort = await freePort();
  while (adminPort === servingPort || adminPort === backendPort) adminPort = await freePort();
  const backendURL = `http://127.0.0.1:${backendPort}`;
  const servingURL = `http://127.0.0.1:${servingPort}`;
  const adminURL = `http://127.0.0.1:${adminPort}`;
  const adminToken = `quota-workload-${randomUUID()}`;
  const heldResponses = new Set<ServerResponse>();
  const slowBackend = createHTTPServer((_req, res) => {
    heldResponses.add(res);
    res.on("close", () => heldResponses.delete(res));
  });
  await new Promise<void>((ok) => slowBackend.listen(0, "127.0.0.1", ok));
  const slowAddress = slowBackend.address();
  if (!slowAddress || typeof slowAddress === "string") throw new Error("backend has no TCP address");
  let backend: ChildProcess | undefined;
  let jul: ChildProcess | undefined;
  let adminAPI: APIRequestContext | undefined;
  let output = "";
  const record = (child: ChildProcess) => {
    const append = (data: Buffer) => {
      output = (output + data.toString()).slice(-65_536);
    };
    child.stdout?.on("data", append);
    child.stderr?.on("data", append);
  };
  const stop = async (child: ChildProcess | undefined) => {
    if (!child || child.exitCode !== null || child.signalCode !== null) return;
    const exited = new Promise<void>((ok) => child.once("exit", () => ok()));
    child.kill("SIGTERM");
    await Promise.race([exited, new Promise<void>((ok) => setTimeout(ok, 5_000))]);
    if (child.exitCode === null && child.signalCode === null) {
      child.kill("SIGKILL");
      await Promise.race([exited, new Promise<void>((ok) => setTimeout(ok, 5_000))]);
    }
  };
  const contexts: BrowserContext[] = [];

  try {
    execFileSync("go", ["build", "-tags", "console", "-o", binary, "./cmd/jul"], {
      cwd: root,
      env,
      timeout: 240_000,
      stdio: "pipe",
    });
    execFileSync(binary, ["version-key", "init"], { cwd: root, env, stdio: "pipe" });

    const sourceCredentials = (await readFile(resolve(root, "testdata/htpasswd"), "utf8")).trim();
    const hash = sourceCredentials.slice(sourceCredentials.indexOf(":") + 1);
    const credentialsPath = resolve(dir, "users.htpasswd");
    await writeFile(
      credentialsPath,
      ["alice", "bob", "carol"].map((user) => `${user}:${hash}`).join("\n") + "\n",
    );

    backend = spawn(
      "python3",
      [
        resolve(example, "db_backend.py"),
        "--address",
        `127.0.0.1:${backendPort}`,
        "--database",
        resolve(dir, "workload.sqlite3"),
        "--rows",
        "100000",
        "--db-slots",
        "6",
        "--export-slots",
        "2",
        "--export-passes",
        "20",
      ],
      { cwd: root },
    );
    record(backend);
    await expect
      .poll(
        async () => {
          if (backend?.exitCode !== null || backend.signalCode !== null) throw new Error(output);
          try {
            return (await fetch(`${backendURL}/healthz`, { signal: AbortSignal.timeout(500) }))
              .status;
          } catch {
            return 0;
          }
        },
        { timeout: 30_000 },
      )
      .toBe(200);

    const configPath = resolve(dir, "jul.toml");
    const sample = Buffer.alloc(4 * 1024 * 1024, 120);
    await writeFile(resolve(dir, "sample.bin"), sample);
    await writeFile(
      configPath,
      `
[global]
config_authority = "managed"
shutdown_timeout = "3s"

[[upstreams]]
name = "slow-pool"
servers = ["127.0.0.1:${slowAddress.port}"]
  [upstreams.resilience]
  max_active_requests = 1
  max_pending_requests = 0

[quota_policies.workload]
mode = "enforce"
rate = 20000
burst = 20000
max_callers = 4096

  [quota_policies.workload.classes.public]
  shared = { rate = 10000, burst = 10000 }
  per_caller = { rate = 10000, burst = 10000 }

  [quota_policies.workload.classes.account]
  shared = { rate = 10000, burst = 10000 }
  per_caller = { rate = 10000, burst = 10000 }
  principals = [
    { method = "basic", domain = "local-accounts", subject = "alice" },
    { method = "basic", domain = "local-accounts", subject = "bob" },
    { method = "basic", domain = "local-accounts", subject = "carol" },
  ]

  [quota_policies.workload.operations.export]
  shared = { rate = 10000, burst = 10000 }
  per_caller = { rate = 10000, burst = 10000 }
  max_in_flight = 4
  max_in_flight_per_caller = 1

[admission_policies.workload]
max_callers = 4096

  [admission_policies.workload.classes.public]
  attempts = { rate = 10000, burst = 10000 }
  max_active = 64
  max_active_per_caller = 64

[[servers]]
listen = "127.0.0.1:${servingPort}"
server_names = ["localhost"]

  [[servers.locations]]
  match = { type = "exact", path = "/sample.bin" }
  root = ${JSON.stringify(dir)}

  [[servers.locations]]
  match = { type = "exact", path = "/slow" }
  proxy_pass = "http://slow-pool"

  [[servers.locations]]
  match = { type = "exact", path = "/quota-probe" }
  return = 204
  quota_policy = "workload"
  quota_operation = "export"

  [[servers.locations]]
  match = { type = "prefix", path = "/account" }
  proxy_pass = "http://127.0.0.1:${backendPort}"
  quota_policy = "workload"
  admission_policy = "workload"

    [servers.locations.auth]
    quota_principal = { domain = "local-accounts" }

      [servers.locations.auth.basic]
      file = ${JSON.stringify(credentialsPath)}
      realm = "Quota workload fixture"

  [[servers.locations]]
  match = { type = "prefix", path = "/export" }
  proxy_pass = "http://127.0.0.1:${backendPort}"
  quota_policy = "workload"
  quota_operation = "export"
  admission_policy = "workload"

    [servers.locations.auth]
    quota_principal = { domain = "local-accounts" }

      [servers.locations.auth.basic]
      file = ${JSON.stringify(credentialsPath)}
      realm = "Quota workload fixture"

[admin]
enabled = true
listen = "127.0.0.1:${adminPort}"
token = "${adminToken}"
console = true
history_dir = ${JSON.stringify(resolve(dir, "history"))}
`,
    );
    jul = spawn(binary, ["serve", "-config", configPath], { cwd: root, env });
    record(jul);
    await expect
      .poll(
        async () => {
          if (jul?.exitCode !== null || jul.signalCode !== null) throw new Error(output);
          try {
            return (await fetch(`${servingURL}/account/`, { signal: AbortSignal.timeout(500) }))
              .status;
          } catch {
            return 0;
          }
        },
        { timeout: 30_000 },
      )
      .toBe(401);

    const adminClient = await request.newContext({
      baseURL: adminURL,
      extraHTTPHeaders: { Authorization: `Bearer ${adminToken}` },
    });
    adminAPI = adminClient;
    await expect
      .poll(async () => {
        try {
          return (await adminClient.get("/healthz", { timeout: 500 })).status();
        } catch {
          return 0;
        }
      })
      .toBe(200);
    const adoptionPreview = await adminClient.get("/api/config/adopt-external/preview");
    expect(adoptionPreview.status(), await adoptionPreview.text()).toBe(200);
    const adoption = (await adoptionPreview.json()) as {
      observed_digest: string;
      base_version?: string;
    };
    const adopted = await adminClient.post("/api/config/adopt-external", {
      data: {
        mode: "hot",
        confirm: true,
        observed_digest: adoption.observed_digest,
        base_version: adoption.base_version,
      },
    });
    expect(adopted.status(), await adopted.text()).toBe(200);

    const openAccount = async (username: string) => {
      const context = await browser.newContext({
        httpCredentials: { username, password: "soakpass" },
      });
      contexts.push(context);
      const page = await context.newPage();
      await page.goto(`${servingURL}/account/`);
      await expect(page.getByRole("heading", { name: "Account overview" })).toBeVisible();
      return page;
    };
    const [alice, bob, carol] = await test.step("open three authenticated accounts", async () =>
      Promise.all([openAccount("alice"), openAccount("bob"), openAccount("carol")]));
    await test.step("preserve ordinary-account progress during the export flood", async () => {
      const flood = alice.evaluate(async () =>
        Promise.all(
          Array.from({ length: 16 }, async () => {
            const response = await fetch("/export/", {
              cache: "no-store",
              signal: AbortSignal.timeout(15_000),
            });
            await response.text();
            return response.status;
          }),
        ),
      );
      const normalStart = Date.now();
      const accountAction = (page: typeof bob) =>
        page.evaluate(async () => {
          const response = await fetch("/account/data", {
            cache: "no-store",
            signal: AbortSignal.timeout(10_000),
          });
          const value: unknown = await response.json();
          if (
            typeof value !== "object" ||
            value === null ||
            !("record_count" in value) ||
            typeof value.record_count !== "number"
          ) {
            throw new Error("account endpoint returned an invalid response");
          }
          const output = document.querySelector("#result");
          if (output) output.textContent = JSON.stringify(value);
          return { status: response.status, recordCount: value.record_count };
        });
      const [bobAction, carolAction] = await Promise.all([
        accountAction(bob),
        accountAction(carol),
      ]);
      expect(bobAction.status).toBe(200);
      expect(bobAction.recordCount).toBeGreaterThan(0);
      expect(carolAction.status).toBe(200);
      expect(carolAction.recordCount).toBeGreaterThan(0);
      await expect(bob.locator("#result")).toContainText("record_count");
      await expect(carol.locator("#result")).toContainText("record_count");
      expect(Date.now() - normalStart).toBeLessThan(5_000);

      let floodTimer: ReturnType<typeof setTimeout> | undefined;
      let responses: number[];
      try {
        responses = await Promise.race([
          flood,
          new Promise<never>((_, reject) => {
            floodTimer = setTimeout(
              () => reject(new Error("export flood did not settle within 30 seconds")),
              30_000,
            );
          }),
        ]);
      } finally {
        if (floodTimer) clearTimeout(floodTimer);
      }
      expect(responses).toContain(200);
      expect(responses).toContain(503);
      const diagnostics = (await (await fetch(`${backendURL}/diag`)).json()) as {
        max_active_db_work: number;
        max_active_exports: number;
        export_requests: number;
        account_requests: number;
      };
      expect(diagnostics.max_active_db_work).toBeLessThanOrEqual(6);
      expect(diagnostics.max_active_db_work).toBeGreaterThan(0);
      expect(diagnostics.max_active_exports).toBeLessThanOrEqual(2);
      expect(diagnostics.max_active_exports).toBeGreaterThan(0);
      expect(diagnostics.export_requests).toBeGreaterThan(0);
      expect(diagnostics.account_requests).toBeGreaterThan(0);
      return responses;
    });

    await test.step("edit capacity in Console and distinguish 429 from 503", async () => {
      const adminContext = await browser.newContext({
        extraHTTPHeaders: { Authorization: `Bearer ${adminToken}` },
      });
      contexts.push(adminContext);
      const adminPage = await adminContext.newPage();
      adminPage.setDefaultTimeout(10_000);
      adminPage.setDefaultNavigationTimeout(15_000);
      await adminPage.goto(`${adminURL}/traffic`, { timeout: 15_000 });
      await expect(
        adminPage.getByRole("heading", { name: "Global & Traffic Controls" }),
      ).toBeVisible();
      await expect(
        adminPage.getByRole("link", { name: "Single-node traffic protection guide" }),
      ).toBeVisible();
      const admissionCard = adminPage
        .getByText("Early admission", { exact: true })
        .first()
        .locator("..");
      await admissionCard.getByRole("button", { name: "Edit" }).press("Enter");
      const admissionEditor = adminPage.getByRole("dialog", { name: "Early admission" });
      await admissionEditor.getByRole("button", { name: "Add class" }).press("Enter");
      const className = admissionEditor.getByLabel("Class name").last();
      await className.pressSequentially("ingress");
      await expect(className).toHaveValue("ingress");
      await expect(className).toBeFocused();
      await adminPage.keyboard.press("Escape");
      await expect(admissionEditor).not.toBeVisible();

      const policyCard = adminPage
        .getByText("Application quotas", { exact: true })
        .first()
        .locator("..");
      await policyCard.getByRole("button", { name: "Edit" }).press("Enter");
      const editor = adminPage.getByRole("dialog", { name: "Application quotas" });
      await expect(editor).toBeVisible();
      await editor.getByRole("button", { name: "Add operation" }).press("Enter");
      const operationName = editor.getByLabel("Operation name").last();
      await operationName.pressSequentially("search");
      await expect(operationName).toHaveValue("search");
      await expect(operationName).toBeFocused();
      await operationName.locator("..").locator("..").locator("..")
        .getByRole("button", { name: "Remove" }).press("Enter");
      await editor.getByLabel("Shared operation rate").fill("1");
      await editor.getByLabel("Shared operation burst").fill("1");
      await editor.getByLabel("Per-caller operation rate").fill("1");
      await editor.getByLabel("Per-caller operation burst").fill("1");
      await editor.getByLabel("Maximum in-flight operations").fill("3");
      await editor.getByLabel("Maximum in-flight per caller").fill("1");
      const previewResponse = adminPage.waitForResponse(
        (response) =>
          response.url().includes("/api/config/patch/preview") &&
          response.request().method() === "POST",
        { timeout: 15_000 },
      );
      await editor.getByRole("button", { name: "Review changes" }).press("Enter");
      expect((await previewResponse).status()).toBe(200);
      await expect(adminPage).toHaveURL(/\/config$/);
      const applyButton = adminPage.getByRole("button", { name: "Apply live", exact: true });
      await expect(applyButton).toBeEnabled();
      await applyButton.press("Enter");
      const confirm = adminPage.getByRole("dialog", { name: "Apply live?" });
      await expect(confirm).toBeVisible();
      const applyResponse = adminPage.waitForResponse(
        (response) =>
          response.url().includes("/api/config/patch/apply") &&
          response.request().method() === "POST",
        { timeout: 15_000 },
      );
      await confirm.getByRole("button", { name: "Apply live", exact: true }).press("Enter");
      expect((await applyResponse).status()).toBe(200);

      const statusCodes = await alice.evaluate(async () => {
        const first = await fetch("/export/", {
          cache: "no-store",
          signal: AbortSignal.timeout(10_000),
        });
        await first.text();
        const second = await fetch("/export/", {
          cache: "no-store",
          signal: AbortSignal.timeout(10_000),
        });
        await second.text();
        return [first.status, second.status];
      });
      expect(statusCodes).toEqual([200, 429]);
      await adminPage.goto(`${adminURL}/traffic`);
      const updatedPolicyCard = adminPage
        .getByText("Application quotas", { exact: true })
        .first()
        .locator("..");
      await updatedPolicyCard.getByRole("button", { name: "Edit" }).press("Enter");
      const updatedEditor = adminPage.getByRole("dialog", { name: "Application quotas" });
      await expect(
        updatedEditor.getByText("workload / export: 0 active / 3; per caller 1", {
          exact: true,
        }),
      ).toBeVisible();
    });

    await test.step("distinguish pacing, quota rejection and upstream saturation in Console", async () => {
      const context = await browser.newContext({
        extraHTTPHeaders: { Authorization: `Bearer ${adminToken}` },
      });
      contexts.push(context);
      const page = await context.newPage();
      page.setDefaultTimeout(10_000);
      page.setDefaultNavigationTimeout(15_000);
      await page.goto(`${adminURL}/traffic`);
      await page.getByText("Download pacing", { exact: true }).first().locator("..")
        .getByRole("button", { name: "Edit" }).press("Enter");
      const editor = page.getByRole("dialog", { name: "Edit download pacing" });
      await editor.getByRole("checkbox", { name: "Enable download pacing" }).press("Space");
      await editor.getByLabel("Shared rate (bytes per second)").fill("262144");
      await editor.getByLabel("Shared burst (bytes)").fill("65536");
      await editor.getByRole("button", { name: "Review changes" }).press("Enter");
      const applyPacing = page.getByRole("button", { name: "Apply live", exact: true });
      await expect(applyPacing).toBeEnabled();
      await applyPacing.press("Enter");
      const confirm = page.getByRole("dialog", { name: "Apply live?" });
      if (await confirm.getByRole("checkbox").count()) await confirm.getByRole("checkbox").press("Space");
      const applied = page.waitForResponse((response) =>
        response.url().includes("/api/config/patch/apply") && response.request().method() === "POST",
      );
      await confirm.getByRole("button", { name: "Apply live", exact: true }).press("Enter");
      expect((await applied).status()).toBe(200);
      await expect(confirm).not.toBeVisible();

      await page.goto(`${adminURL}/`);
      const pacingRow = page.getByText("Download pacing", { exact: true }).locator("..");
      const download = fetch(`${servingURL}/sample.bin`, { signal: AbortSignal.timeout(60_000) });
      try {
        await expect(pacingRow).toContainText(/waiting: [1-9][0-9]*/, { timeout: 10_000 });

        await new Promise((ok) => setTimeout(ok, 1100));
        expect((await fetch(`${servingURL}/quota-probe`)).status).toBe(204);
        expect((await fetch(`${servingURL}/quota-probe`)).status).toBe(429);
        await page.goto(`${adminURL}/traffic`);
        await page.getByText("Application quotas", { exact: true }).first().locator("..")
          .getByRole("button", { name: "Edit" }).press("Enter");
        await expect(page.getByRole("dialog", { name: "Application quotas" })
          .getByText(/enforce:operation [1-9]/)).toBeVisible();

        const logs = await context.newPage();
        await logs.goto(`${adminURL}/operations/logs`);
        await expect(logs.getByText("live", { exact: true })).toBeVisible();
        const held = fetch(`${servingURL}/slow`, { signal: AbortSignal.timeout(30_000) });
        try {
          await expect.poll(() => heldResponses.size).toBe(1);
          const rejected = await fetch(`${servingURL}/slow`, { signal: AbortSignal.timeout(10_000) });
          expect(rejected.status).toBe(503);
          expect(rejected.headers.get("retry-after")).toBe("1");
          await expect.poll(() => output).toContain("upstream_reason=proxy_overloaded");
          await expect(logs.locator("li").filter({ hasText: "/slow" })
            .filter({ hasText: "503" }).filter({ hasText: "proxy_overloaded" })).toBeVisible();
          await page.goto(`${adminURL}/apps`);
          await page.getByRole("button", { name: "Open App slow-pool" }).press("Enter");
          const resilience = page.getByRole("region", { name: "Upstream resilience" });
          await expect(resilience).toContainText("Active / pool limit");
          await expect(resilience).toContainText("1 / 1");
          await expect(resilience).toContainText("Pending / queue limit");
          await expect(resilience).toContainText("0 / 0");
        } finally {
          for (const response of heldResponses) response.end("ok");
          expect((await held).status).toBe(200);
        }
      } finally {
        const response = await download;
        expect(response.status).toBe(200);
        expect(Buffer.compare(Buffer.from(await response.arrayBuffer()), sample)).toBe(0);
      }
    });
  } finally {
    for (const response of heldResponses) response.end();
    await stop(jul);
    await stop(backend);
    await new Promise<void>((ok, fail) => slowBackend.close((err) => (err ? fail(err) : ok())));
    for (const context of contexts) await context.close();
    await adminAPI?.dispose();
    await rm(dir, { recursive: true, force: true });
  }
});
