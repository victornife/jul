/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { execFile, execFileSync, spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import { mkdtemp, readFile, realpath, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { resolve } from "node:path";
import { promisify } from "node:util";
import { test, expect, request } from "@playwright/test";

test.use({ extraHTTPHeaders: {} });

test("S1 Console reviews without mutation and explains correction and recovery in both authorities", async ({
  page,
}) => {
  test.setTimeout(180_000);
  const root = resolve(import.meta.dirname, "../../../..");
  const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-proposal-e2e-"));
  const packagedBinary = process.env.JUL_S1_CONSOLE_BIN;
  const binary = resolve(packagedBinary ?? resolve(dir, "jul"));
  const token = randomUUID();
  const env = {
    ...Object.fromEntries(
      Object.entries(process.env).filter(
        ([key]) => !key.startsWith("JUL_") && !/^(https?|all|no)_proxy$/i.test(key),
      ),
    ),
    FIXTURE_ADMIN_TOKEN: token,
    FIXTURE_READER_TOKEN: randomUUID(),
    FIXTURE_STATUS_TOKEN: randomUUID(),
    FIXTURE_CACHE_TOKEN: randomUUID(),
    FIXTURE_ASK_TOKEN: randomUUID(),
  };
  const origins: ReturnType<typeof createServer>[] = [];
  let server: ReturnType<typeof spawn> | undefined;
  const stop = async () => {
    if (server && server.exitCode === null && server.signalCode === null) {
      const exited = new Promise<void>((ok) => server?.once("exit", () => ok()));
      server.kill("SIGTERM");
      await exited;
    }
    server = undefined;
  };
  try {
    for (const port of [18081, 18082, 18083, 18090]) {
      const probe = createServer();
      await new Promise<void>((ok, fail) => {
        probe.once("error", fail);
        probe.listen(port, "127.0.0.1", ok);
      });
      await new Promise<void>((ok, fail) => probe.close((err) => (err ? fail(err) : ok())));
    }
    if (!packagedBinary) {
      execFileSync("go", ["build", "-tags", "console", "-o", binary, "./cmd/jul"], {
        cwd: root,
        env,
        timeout: 120_000,
        stdio: "pipe",
      });
    }
    for (const [port, source] of [
      [18082, "portal"],
      [18083, "api"],
    ] as const) {
      const body = await readFile(resolve(root, `examples/ask-jul-baseline/${source}/api/index.html`));
      const origin = createServer((_req, res) => res.end(body));
      await new Promise<void>((ok, fail) => {
        origin.once("error", fail);
        origin.listen(port, "127.0.0.1", ok);
      });
      origins.push(origin);
    }
    const base = await readFile(resolve(root, "examples/ask-jul-baseline/jul.toml"), "utf8");
    const overlayTemplate = await readFile(
      resolve(root, "examples/ask-jul-baseline/diagnose/lab-overlay.toml.in"), "utf8",
    );
    for (const mode of ["file_owned", "managed"]) {
      const lab = await mkdtemp(resolve(dir, `${mode}-`));
      const overlay = overlayTemplate.replaceAll("@LAB@", lab).replace(
        "[admin]\n", `[admin]\nconsole = true\nhistory_dir = ${JSON.stringify(resolve(lab, "history"))}\n`,
      );
      const source = (raw: string) => {
        const cut = raw.indexOf("[[servers]]");
        return (raw.slice(0, cut) + overlay + "\n" + raw.slice(cut)).replace(
          'config_authority = "file_owned"', `config_authority = "${mode}"`,
        );
      };
      const sourceBefore = source(base);
      const configPath = resolve(lab, "server.toml");
      const key = resolve(lab, "version.key");
      execFileSync(binary, ["version-key", "init", "-file", key], { env, stdio: "pipe" });
      const adminURL = "http://127.0.0.1:18090";
      const api = await request.newContext({
        baseURL: adminURL,
        extraHTTPHeaders: { Authorization: `Bearer ${token}` },
      });
      try {
        const deploy = async (raw: string) => {
          await stop();
          await writeFile(configPath, raw, { mode: 0o600 });
          execFileSync(binary, ["check", "-config", configPath], { env, stdio: "pipe" });
          const proc = spawn(binary, ["serve", "-config", configPath, "-effective-version-key-file", key], {
            env, stdio: "ignore",
          });
          server = proc;
          await expect.poll(async () => {
            if (proc.exitCode !== null || proc.signalCode !== null) throw new Error("S1 Jul exited before ready");
            try {
              return (await api.get("/readyz", { timeout: 500 })).status();
            } catch {
              return 0;
            }
          }, { timeout: 15_000 }).toBe(200);
        };
        const cli = (verb: string, ...args: string[]) => JSON.parse(execFileSync(binary, [
          verb, "--endpoint", adminURL, "--token-file", "-", "--json", "--timeout", "5s", ...args,
        ], { env, input: token, timeout: 20_000, encoding: "utf8" })) as Record<string, unknown>;
        const status = async () => (await (await api.get("/api/v1/status")).json()) as Record<string, unknown>;
        const sample = async (marker: string) => {
          const id = `s1-console-${randomUUID()}`;
          const { stdout } = await promisify(execFile)("python3", [
            "-B", "-c",
            "from pathlib import Path; import runpy,sys,json; " +
              "print(json.dumps(runpy.run_path(sys.argv[1])['probe'](sys.argv[2], Path(sys.argv[3]))))",
            resolve(root, "scripts/askjul-verify-fixture.py"), id, lab,
          ], { env, timeout: 5_000 });
          expect(JSON.parse(stdout)).toMatchObject({ status: 200, marker, echo_matches: true, curl_exit: 0 });
          return id;
        };
        await deploy(sourceBefore);
        if (mode === "managed") {
          const route = await api.post("/api/v1/routes/test", {
            data: { method: "GET", host: "127.0.0.1:18081", path: "/api/" },
          });
          expect(route.status()).toBe(200);
          const { base_version: baseVersion } = (await route.json()) as { base_version: string };
          expect(cli("apply", "--adopt-external", "--base-version", baseVersion, "--poll-timeout", "10s")).toMatchObject({
            terminal: true, outcome: "no_change",
          });
        }
        const requestID = await sample("PORTAL-FALLBACK");
        const before = await status();
        const scope = {
          host: "127.0.0.1:18081",
          path: "/api/",
          request_id: requestID,
          intended_target: "http://127.0.0.1:18083",
        };
        await expect
          .poll(async () => {
            const response = await api.post("/api/v1/diagnose", { data: scope });
            return ((await response.json()) as { code: string }).code;
          })
          .toBe("route.unexpected_selection");
        await page.addInitScript((value) => sessionStorage.setItem("jul_admin_token", value), token);
        await page.goto(`${adminURL}/operations/diagnose`);
        await page.getByLabel("Host (with port when not 80/443)").fill(scope.host);
        await page.getByLabel("Path (no query)").fill(scope.path);
        await page.getByLabel("Request ID (X-Request-ID)").fill(requestID);
        await page.getByLabel("Intended target (optional)").fill(scope.intended_target);
        await page.getByRole("button", { name: "Diagnose", exact: true }).click();
        await expect(page.getByRole("article", { name: "Diagnosis finding" })).toContainText(
          "route.unexpected_selection",
        );
        await page.getByRole("button", { name: "Review route correction" }).click();
        const proposal = page.getByRole("region", { name: "Route correction proposal" });
        await expect(proposal).toContainText(`authority ${mode}`);
        await expect(proposal).toContainText("65 modification entries");
        await proposal.getByText("Full native diff, validation and lifecycle").click();
        await expect(proposal).toContainText("servers.*.locations.*.");
        await proposal.getByRole("button", { name: "Revalidate and export patch" }).click();
        const patchText = await proposal.getByLabel("Typed patch export").textContent();
        const patch = JSON.parse(patchText ?? "") as { base_version: string; ops: unknown[] };
        expect(patch.base_version).not.toBe("");
        expect(patch.ops).toEqual([
          {
            op: "location_remove",
            listen: "127.0.0.1:18081",
            server_names: [],
            match_type: "exact",
            path: "/api/",
          },
        ]);
        const after = await status();
        for (const key of [
          "serving_version",
          "persisted_version",
          "boot_id",
          "pending_restart",
          "last_apply",
        ]) {
          expect(after[key], key).toEqual(before[key]);
        }
        expect(await readFile(configPath, "utf8")).toBe(sourceBefore);
        await proposal.getByRole("button", { name: "Reject proposal" }).click();
        await expect(proposal.getByLabel("Typed patch export")).toHaveCount(0);

        const explain = async (marker: string, port: number) => {
          const current = await status();
          const id = await sample(marker);
          await page.goto(`${adminURL}/operations/diagnose`);
          await page.getByLabel("Host (with port when not 80/443)").fill(scope.host);
          await page.getByLabel("Path (no query)").fill(scope.path);
          await page.getByLabel("Request ID (X-Request-ID)").fill(id);
          await page.getByLabel("Intended target (optional)").fill(`http://127.0.0.1:${port}`);
          await page.getByRole("button", { name: "Diagnose", exact: true }).click();
          const finding = page.getByRole("article", { name: "Diagnosis finding" });
          await expect(finding).toContainText("route.selection_observed");
          await expect(finding).toContainText(`Responded: 127.0.0.1:${port}`);
          await expect(finding).toContainText(`boot_id ${String(current.boot_id)}`);
          await expect(finding).toContainText(String(current.serving_version));
          expect(await status()).toMatchObject({
            boot_id: current.boot_id, serving_version: current.serving_version,
          });
        };

        if (mode === "managed") {
          const prepared = await api.post("/api/config/patch/candidate", { data: patch });
          expect(prepared.status()).toBe(200);
          const candidate = resolve(lab, "candidate.toml");
          await writeFile(candidate, ((await prepared.json()) as { candidate: string }).candidate, { mode: 0o600 });
          const applied = cli("apply", "--config", candidate, "--base-version", patch.base_version, "--poll-timeout", "10s");
          expect(applied).toMatchObject({ terminal: true, outcome: "applied_live" });
          await explain("API-EXPECTED", 18083);
          const history = (await (await api.get("/api/v1/config/history")).json()) as {
            entries: { id: string; apply_id: string; previous_version: string }[];
          };
          const restore = history.entries.find((row) => row.apply_id === applied.apply_id);
          if (!restore) throw new Error("Managed S1 history did not record the pre-apply source");
          expect(restore.previous_version).toBe(patch.base_version);
          await page.goto(`${adminURL}/history`);
          const row = page.getByRole("row").filter({ hasText: restore.id });
          await row.getByRole("button", { name: "Rollback", exact: true }).click();
          const dialog = page.getByRole("dialog");
          await expect(dialog).toContainText("exact /api/");
          const rollback = page.waitForResponse(`${adminURL}/api/config/rollback`);
          await dialog.getByRole("button", { name: "Roll back", exact: true }).click();
          expect((await rollback).ok()).toBe(true);
          await expect.poll(async () => (await status()).serving_version).toBe(before.serving_version);
        } else {
          const fixed = await readFile(resolve(root, "examples/ask-jul-baseline/fixed.toml"), "utf8");
          await deploy(source(fixed));
          await explain("API-EXPECTED", 18083);
          await deploy(sourceBefore);
        }
        await explain("PORTAL-FALLBACK", 18082);
      } finally {
        await api.dispose();
        await stop();
      }
    }
  } finally {
    await stop();
    for (const origin of origins) {
      await new Promise<void>((ok, fail) => origin.close((err) => (err ? fail(err) : ok())));
    }
    await rm(dir, { recursive: true, force: true });
  }
});

// A serving target expanded from a secret reference must never reach the
// Console finding, the API body or the CLI: Diagnose shows only the
// published, unresolved form.
test("Diagnose never shows a resolved secret in Console, API or CLI", async ({ page }) => {
  test.setTimeout(180_000);
  const root = resolve(import.meta.dirname, "../../../..");
  const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-diagnose-e2e-"));
  const binary = resolve(dir, "jul");
  const token = `jul-diagnose-e2e-${randomUUID()}`;
  const canary = `diag-e2e-canary-${randomUUID().slice(0, 8)}`;
  const origin = createServer((_req, res) => {
    res.end("ok");
  });
  await new Promise<void>((ok) => origin.listen(0, "127.0.0.1", ok));
  const originAddress = origin.address();
  if (!originAddress || typeof originAddress === "string") throw new Error("origin has no TCP address");
  const plain = createServer((_req, res) => {
    res.end("plain");
  });
  await new Promise<void>((ok) => plain.listen(0, "127.0.0.1", ok));
  const plainAddress = plain.address();
  if (!plainAddress || typeof plainAddress === "string") throw new Error("plain origin has no TCP address");
  const plainBackend = `127.0.0.1:${String(plainAddress.port)}`;
  const secretBackend = `127.0.0.1:${String(originAddress.port)}`;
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
  const env = {
    ...process.env,
    JUL_EFFECTIVE_VERSION_KEY_FILE: resolve(dir, "version.key"),
    DIAG_E2E_TARGET: `127.0.0.1:${originAddress.port}/${canary}`,
  };
  const api = await request.newContext({
    baseURL: adminURL,
    extraHTTPHeaders: { Authorization: `Bearer ${token}` },
  });
  const traffic = await request.newContext();
  let server: ReturnType<typeof spawn> | undefined;
  let output = "";
  try {
    execFileSync("go", ["build", "-tags", "console", "-o", binary, "./cmd/jul"], {
      cwd: root, env, timeout: 120_000, stdio: "pipe",
    });
    execFileSync(binary, ["version-key", "init"], { cwd: root, env, stdio: "pipe" });
    const configPath = resolve(dir, "jul.toml");
    await writeFile(configPath, `
[observability.access_log]
sinks = ["file"]
file = ${JSON.stringify(resolve(dir, "access.log"))}
format = "json"
[[servers]]
listen = "127.0.0.1:${servingPort}"
[[servers.locations]]
match = { type = "prefix", path = "/" }
proxy_pass = "http://\${env:DIAG_E2E_TARGET}"
[[servers.locations]]
match = { type = "exact", path = "/pool/" }
proxy_pass = "http://backend?token=${canary}"
[[servers.locations]]
match = { type = "prefix", path = "/plain/" }
proxy_pass = "http://${plainBackend}"
[[servers.locations]]
match = { type = "exact", path = "/go/" }
redirect = "/login?next=${canary}#${canary}"
[[upstreams]]
name = "backend"
[[upstreams.servers]]
address = "127.0.0.1:${originAddress.port}"
[admin]
enabled = true
listen = "127.0.0.1:${adminPort}"
token = "${token}"
console = true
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
    const sent = await traffic.get(`http://127.0.0.1:${servingPort}/`, {
      headers: { "X-Request-ID": "diag-e2e-1" },
    });
    expect(sent.status()).toBe(200);

    const scope = { host: `127.0.0.1:${servingPort}`, path: "/", request_id: "diag-e2e-1" };
    await expect.poll(async () => {
      const response = await api.post("/api/v1/diagnose", { data: scope });
      const body = await response.text();
      expect(response.status(), body).toBe(200);
      expect(body).not.toContain(canary);
      return (JSON.parse(body) as { evidence: { type: string }[] }).evidence.map((e) => e.type);
    }, { timeout: 10_000 }).toContain("observed");
    // The attempt label is a fragment of the secret-sourced target, so the
    // tail and the finding mask it rather than show the resolved address.
    const masked = await (await api.post("/api/v1/diagnose", { data: scope })).text();
    expect(masked).not.toContain(secretBackend);
    expect((JSON.parse(masked) as { evidence: { fact?: string; attempt?: { backend: string } }[] }).evidence
      .find((e) => e.fact === "attempt")?.attempt?.backend).toBe("***");
    const tail = await (await api.get("/api/observability/logs?limit=50")).text();
    expect(tail).not.toContain(secretBackend);
    expect(tail).not.toContain(canary);
    const cli = execFileSync(binary, [
      "diagnose", "--endpoint", adminURL, "--host", scope.host, "--path", "/", "--request-id", "diag-e2e-1",
    ], { cwd: root, env: { ...env, JUL_TOKEN: token }, timeout: 15_000, encoding: "utf8" });
    expect(cli).toContain("${env:DIAG_E2E_TARGET}");
    expect(cli).not.toContain(canary);
    expect(cli).not.toContain(secretBackend);

    // A plain route is attributed: the attempt and the responder are the
    // backend the request reached, and CLI JSON states the same finding.
    expect((await traffic.get(`http://127.0.0.1:${servingPort}/plain/x`, {
      headers: { "X-Request-ID": "diag-e2e-plain" },
    })).status()).toBe(200);
    const plainScope = { host: scope.host, path: "/plain/x", request_id: "diag-e2e-plain", intended_target: `http://${plainBackend}` };
    type Finding = { code: string; attribution: string; evidence: { fact?: string; responder?: string; attempt?: { backend: string; status?: number } }[] };
    let plainFinding: Finding | undefined;
    await expect.poll(async () => {
      plainFinding = JSON.parse(await (await api.post("/api/v1/diagnose", { data: plainScope })).text()) as Finding;
      return plainFinding.code;
    }, { timeout: 10_000 }).toBe("route.selection_observed");
    expect(plainFinding?.attribution).toBe("observed");
    expect(plainFinding?.evidence.find((e) => e.fact === "attempt")?.attempt).toMatchObject({ backend: plainBackend, status: 200 });
    expect(plainFinding?.evidence.find((e) => e.fact === "responder")?.responder).toBe(plainBackend);
    const plainCLI = (JSON.parse(execFileSync(binary, [
      "diagnose", "--endpoint", adminURL, "--host", scope.host, "--path", "/plain/x", "--request-id", "diag-e2e-plain",
      "--intended-target", `http://${plainBackend}`, "--json",
    ], { cwd: root, env: { ...env, JUL_TOKEN: token }, timeout: 15_000, encoding: "utf8" })) as { diagnosis: Finding }).diagnosis;
    expect([plainCLI.code, plainCLI.attribution, plainCLI.evidence.filter((e) => e.fact)])
      .toEqual([plainFinding?.code, plainFinding?.attribution, plainFinding?.evidence.filter((e) => e.fact)]);

    for (const [path, target, upstream] of [
      ["/pool/", "http://backend?REDACTED", "backend"],
      ["/go/", "/login?REDACTED", undefined],
    ] as const) {
      const response = await api.post("/api/v1/diagnose", { data: { host: scope.host, path } });
      const body = await response.text();
      expect(response.status(), body).toBe(200);
      expect(body).not.toContain(canary);
      const selected = (JSON.parse(body) as { evidence: { selected?: { target?: string; upstream?: string } }[] })
        .evidence[0].selected;
      expect(selected?.target).toBe(target);
      expect(selected?.upstream).toBe(upstream);
    }

    await page.goto(`${adminURL}/operations/diagnose`);
    const tokenDialog = page.getByRole("dialog", { name: "Admin token required" });
    await tokenDialog.getByLabel("Token").fill(token);
    await tokenDialog.getByRole("button", { name: "Save & retry" }).click();
    await page.getByLabel("Host (with port when not 80/443)").fill(scope.host);
    await page.getByLabel("Path (no query)").fill("/");
    await page.getByLabel("Request ID (X-Request-ID)").fill("diag-e2e-1");
    const finding = page.waitForResponse((r) => r.url().endsWith("/api/v1/diagnose"));
    await page.getByRole("button", { name: "Diagnose" }).click();
    expect((await finding).status()).toBe(200);
    await expect(page.getByText("evidence.target_unattributed").first()).toBeVisible();
    await expect(page.getByText("${env:DIAG_E2E_TARGET}").first()).toBeVisible();
    expect(await page.content()).not.toContain(canary);
    expect(await page.content()).not.toContain(secretBackend);

    await page.getByLabel("Path (no query)").fill("/plain/x");
    await page.getByLabel("Request ID (X-Request-ID)").fill("diag-e2e-plain");
    const plainResponse = page.waitForResponse((r) => r.url().endsWith("/api/v1/diagnose"));
    await page.getByRole("button", { name: "Diagnose" }).click();
    expect((await plainResponse).status()).toBe(200);
    await expect(page.getByText("route.selection_observed").first()).toBeVisible();
    const attemptsSection = page.getByRole("region", { name: "Upstream attempts" });
    await expect(attemptsSection).toContainText(`Attempt 1: ${plainBackend} response 200`);
    await expect(attemptsSection).toContainText(`Responded: ${plainBackend}`);

    const redirectID = "diag-e2e-redirect";
    const redirectTraffic = await traffic.get(`http://127.0.0.1:${servingPort}/go/`, {
      headers: { "X-Request-ID": redirectID }, maxRedirects: 0,
    });
    expect(redirectTraffic.status()).toBe(302);
    await expect.poll(async () => {
      const response = await api.post("/api/v1/diagnose", {
        data: { host: scope.host, path: "/go/", request_id: redirectID },
      });
      return (await response.json() as Finding).code;
    }).toBe("evidence.target_unattributed");
    await page.getByLabel("Path (no query)").fill("/go/");
    await page.getByLabel("Request ID (X-Request-ID)").fill(redirectID);
    const redirect = page.waitForResponse((r) => r.url().endsWith("/api/v1/diagnose"));
    await page.getByRole("button", { name: "Diagnose" }).click();
    expect((await redirect).status()).toBe(200);
    await expect(page.getByText("/login?REDACTED").first()).toBeVisible();
    const observedSection = page.getByRole("region", { name: "Observed request" });
    await expect(observedSection).toContainText("upstream attempt count unavailable");
    await expect(observedSection).not.toContainText("0 upstream attempt");
    expect(await page.content()).not.toContain(canary);
  } finally {
    await traffic.dispose();
    await api.dispose();
    if (server && server.exitCode === null && server.signalCode === null) {
      const exited = new Promise<void>((ok) => server?.once("exit", () => ok()));
      server.kill("SIGTERM");
      await exited;
    }
    await new Promise<void>((ok, fail) => origin.close((err) => err ? fail(err) : ok()));
    await new Promise<void>((ok, fail) => plain.close((err) => err ? fail(err) : ok()));
    await rm(dir, { recursive: true, force: true });
  }
});
