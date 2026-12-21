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
test("Diagnose never shows a resolved secret in Console, API or CLI", async ({ page }, testInfo) => {
  test.setTimeout(180_000);
  page.setDefaultTimeout(15_000);
  const root = resolve(import.meta.dirname, "../../../..");
  const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-diagnose-e2e-"));
  const binary = resolve(dir, "jul");
  const token = `jul-diagnose-e2e-${randomUUID()}`;
  const statusToken = `jul-diagnose-status-${randomUUID()}`;
  const canary = `diag-e2e-canary-${randomUUID().slice(0, 8)}`;
  let probeStatus = 200;
  const origin = createServer((_req, res) => {
    if (_req.url === "/probe") res.statusCode = probeStatus;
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
  let deadPort = await freePort();
  while ([servingPort, adminPort].includes(deadPort)) deadPort = await freePort();
  const adminURL = `http://127.0.0.1:${adminPort}`;
  const env = {
    ...process.env,
    JUL_EFFECTIVE_VERSION_KEY_FILE: resolve(dir, "version.key"),
    DIAG_E2E_TARGET: `127.0.0.1:${originAddress.port}/${canary}`,
    DIAG_E2E_TOKEN: token,
    DIAG_E2E_STATUS_TOKEN: statusToken,
  };
  const api = await request.newContext({
    baseURL: adminURL,
    extraHTTPHeaders: { Authorization: `Bearer ${token}` },
  });
  const traffic = await request.newContext();
  let server: ReturnType<typeof spawn> | undefined;
  let output = "";
  try {
    const waf = process.env.JUL_DIAGNOSE_NO_WAF !== "1";
    execFileSync("go", ["build", "-tags", waf ? "console waf" : "console", "-o", binary, "./cmd/jul"], {
      cwd: root, env, timeout: 120_000, stdio: "pipe",
    });
    execFileSync(binary, ["version-key", "init"], { cwd: root, env, stdio: "pipe" });
    const configPath = resolve(dir, "jul.toml");
    await writeFile(configPath, `
${waf ? `[global.inspection]
max_buffered_bytes = "512m"
[waf]
enabled = true
mode = "block"
inline_rules = '''
SecRule REQUEST_HEADERS:X-Fixture-Marker "@streq diagnose" "id:100001,phase:1,deny,status:403,log"
SecRule REQUEST_HEADERS:X-Fixture-Marker "@streq response" "id:100002,phase:3,deny,status:403,log"
'''
` : ""}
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
${waf ? `[[servers.locations]]
match = { type = "exact", path = "/waf-override/" }
proxy_pass = "http://${plainBackend}"
[servers.locations.waf]
enabled = true
mode = "block"
inline_rules = '''
SecRule REQUEST_HEADERS:X-Fixture-Marker "@streq diagnose" "id:100003,phase:1,deny,status:403,log"
'''
` : ""}
[[servers.locations]]
match = { type = "exact", path = "/retry/" }
proxy_pass = "http://retry-pool"
[[servers.locations]]
match = { type = "exact", path = "/go/" }
redirect = "/login?next=${canary}#${canary}"
[[servers.locations]]
match = { type = "exact", path = "/rate/" }
return = 204
[servers.locations.rate_limit]
enabled = true
rate = 1
burst = 1
[[upstreams]]
name = "backend"
[[upstreams.servers]]
address = "127.0.0.1:${originAddress.port}"
[upstreams.health_check]
enabled = true
path = "/probe"
interval = "1s"
timeout = "500ms"
unhealthy_threshold = 1
healthy_threshold = 1
[[upstreams]]
name = "retry-pool"
strategy = "round_robin"
servers = ["127.0.0.1:${deadPort}", "${plainBackend}"]
[upstreams.resilience]
max_fails = 100
[admin]
enabled = true
listen = "127.0.0.1:${adminPort}"
console = true
[admin.rbac]
enabled = true
default_role = "viewer"
[[admin.rbac.roles]]
name = "status_only"
permissions = ["status:read"]
[[admin.rbac.principals]]
name = "diagnose-reader"
role = "admin"
token = "\${env:DIAG_E2E_TOKEN}"
[[admin.rbac.principals]]
name = "diagnose-status"
role = "status_only"
token = "\${env:DIAG_E2E_STATUS_TOKEN}"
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
    await tokenDialog.getByRole("button", { name: "Save & retry" }).press("Enter");
    await page.getByLabel("Host (with port when not 80/443)").fill(scope.host);
    await page.getByLabel("Path (no query)").fill("/");
    await page.getByLabel("Request ID (X-Request-ID)").fill("diag-e2e-1");
    const finding = page.waitForResponse((r) => r.url().endsWith("/api/v1/diagnose"));
    await page.getByRole("button", { name: "Diagnose" }).press("Enter");
    expect((await finding).status()).toBe(200);
    await expect(page.getByText("evidence.target_unattributed").first()).toBeVisible();
    await expect(page.getByText("${env:DIAG_E2E_TARGET}").first()).toBeVisible();
    expect(await page.content()).not.toContain(canary);
    expect(await page.content()).not.toContain(secretBackend);

    await page.getByLabel("Path (no query)").fill("/plain/x");
    await page.getByLabel("Request ID (X-Request-ID)").fill("diag-e2e-plain");
    const plainResponse = page.waitForResponse((r) => r.url().endsWith("/api/v1/diagnose"));
    await page.getByRole("button", { name: "Diagnose" }).press("Enter");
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
    await page.getByRole("button", { name: "Diagnose" }).press("Enter");
    expect((await redirect).status()).toBe(200);
    await expect(page.getByText("/login?REDACTED").first()).toBeVisible();
    const observedSection = page.getByRole("region", { name: "Observed request" });
    await expect(observedSection).toContainText("upstream attempt count unavailable");
    await expect(observedSection).not.toContainText("0 upstream attempt");
    expect(await page.content()).not.toContain(canary);

    await page.getByRole("radio", { name: "Is this upstream pool eligible to serve?" }).press("Space");
    await page.getByLabel("Request ID (X-Request-ID)").clear();
    await page.getByLabel("Upstream pool", { exact: true }).fill("backend");
    const poolScope = { question: "upstream", pool: "backend", pool_scheme: "http" };
    const poolFinding = async () => {
      const result = await api.post("/api/v1/diagnose", { data: poolScope });
      expect(result.status()).toBe(200);
      return result.json();
    };
    const normalizedPool = (data: { code: string; conclusion: string; scope: unknown; target: unknown; next_check: unknown; evidence: { time?: string }[] }) => ({
      code: data.code, conclusion: data.conclusion, scope: data.scope, target: data.target, next_check: data.next_check,
      evidence: data.evidence.map(({ time: _time, ...event }) => event),
    });
    for (const [status, memberState, code, verdict] of [
      [503, "health_unhealthy", "upstream.no_eligible_members", "unhealthy"],
      [200, "available", "upstream.eligible", "healthy"],
    ] as const) {
      probeStatus = status;
      await expect.poll(async () => {
        const response = await api.get("/api/v1/upstreams/backend");
        const result = (await response.json()) as { upstream?: { backends: { state: string }[] } };
        return result.upstream?.backends[0]?.state;
      }).toBe(memberState);
      const fromAPI = await poolFinding();
      expect(fromAPI).toMatchObject({ code, conclusion: "observed", scope: poolScope });
      const args = ["diagnose", "--endpoint", adminURL, "--question", "upstream", "--pool", "backend"];
      const opts = { cwd: root, env: { ...env, JUL_TOKEN: token }, timeout: 15_000, encoding: "utf8" as const };
      const fromCLI = JSON.parse(execFileSync(binary, [...args, "--json"], opts)).diagnosis;
      expect(normalizedPool(fromCLI)).toEqual(normalizedPool(fromAPI));
      expect(execFileSync(binary, args, opts)).toContain(`active ${verdict}; passive available`);
      const received = page.waitForResponse((r) => r.url().endsWith("/api/v1/diagnose"));
      await page.getByRole("button", { name: "Diagnose" }).press("Enter");
      expect(normalizedPool(await (await received).json())).toEqual(normalizedPool(fromAPI));
      await expect(page.getByLabel("Serving pool health")).toContainText(`active ${verdict}; circuit available`);
      await expect(page.getByLabel("Next check")).toContainText("GET /api/v1/upstreams/backend");
      await expect(page.getByRole("button", { name: "Open Ask Jul with this finding" })).toHaveCount(0);
      await testInfo.attach(`upstream-${verdict}`, {
        body: await page.getByRole("article", { name: "Diagnosis finding" }).ariaSnapshot(),
        contentType: "text/plain",
      });
      if (process.env.JUL_DIAGNOSE_CAPTURE === "1") {
        await testInfo.attach(`upstream-${verdict}.png`, {
          body: await page.screenshot({ timeout: 4_000 }), contentType: "image/png",
        });
      }
    }
    const trajectoryCase = async (label: string, conclusion: string, data: object, flags: string[], credential = token) => {
      const response = await api.post("/api/v1/diagnose", { data, headers: { Authorization: `Bearer ${credential}` } });
      expect(response.status()).toBe(200);
      const fromAPI = await response.json();
      expect(fromAPI).toMatchObject({ code: label, conclusion, provenance: { provider: "not_used" } });
      const args = ["diagnose", "--endpoint", adminURL, "--token-file", "-", ...flags];
      const opts = { cwd: root, env, input: credential, timeout: 15_000, encoding: "utf8" as const };
      const fromCLI = JSON.parse(execFileSync(binary, [...args, "--json"], opts)).diagnosis;
      expect(normalizedPool(fromCLI)).toEqual(normalizedPool(fromAPI));
      const text = execFileSync(binary, args, opts);
      expect(text).toContain(label);
      const received = page.waitForResponse((r) => r.url().endsWith("/api/v1/diagnose"));
      await page.getByRole("button", { name: "Diagnose" }).press("Enter");
      const fromConsole = await (await received).json();
      expect(normalizedPool(fromConsole)).toEqual(normalizedPool(fromAPI));
      const finding = page.getByLabel("Diagnosis finding");
      await expect(finding).toContainText(label);
      await expect(page.getByRole("button", { name: "Open Ask Jul with this finding" })).toHaveCount(0);
      await expect(page.getByRole("button", { name: "Review route correction" })).toHaveCount(0);
      if (label === "evidence.permission_denied") {
        expect(fromAPI).toMatchObject({ evidence: [], provenance: { evidence_reads: 0 } });
        expect(text).not.toContain("Observed (");
      }
      await testInfo.attach(`${flags[1]}-${label}.txt`, { body: text + "\n" + await finding.ariaSnapshot(), contentType: "text/plain" });
      if (process.env.JUL_DIAGNOSE_CAPTURE === "1" && label !== "evidence.permission_denied") {
        await testInfo.attach(`${flags[1]}-${label}.png`, {
          body: await page.screenshot({ timeout: 4_000 }), contentType: "image/png",
        });
      }
      return fromAPI;
    };
    const retryPath = "/retry/";
    for (let i = 0; i < 512; i++) {
      expect((await traffic.get(`http://${scope.host}/plain/x`)).status()).toBe(200);
    }
    for (const id of ["diag-full-retry-1", "diag-full-retry-2"]) {
      expect((await traffic.get(`http://${scope.host}${retryPath}`, { headers: { "X-Request-ID": id } })).status()).toBe(200);
    }
    const fullTail = async () => {
      const tail = await api.get("/api/observability/logs?limit=512");
      expect(tail.status()).toBe(200);
      return await tail.json() as { request_id?: string; attempts?: { backend: string }[]; responder?: string }[];
    };
    let retryID: string | undefined;
    await expect.poll(async () => {
      const rows = await fullTail();
      retryID = rows.find((row) => row.request_id?.startsWith("diag-full-retry-") &&
        row.attempts?.length === 2 && row.responder === plainBackend)?.request_id;
      return [rows.length, Boolean(retryID)];
    }).toEqual([512, true]);
    if (!retryID) throw new Error("full tail did not retain the completed retry");
    await page.getByLabel("Upstream pool", { exact: true }).fill("retry-pool");
    await page.getByLabel("Request ID (X-Request-ID)").fill(retryID);
    await page.getByLabel("Host (with port when not 80/443)").fill(scope.host);
    await page.getByLabel("Path (no query)").fill(retryPath);
    const retry = await trajectoryCase("upstream.retry_observed", "observed",
      { question: "upstream", pool: "retry-pool", host: scope.host, path: retryPath, request_id: retryID },
      ["--question", "upstream", "--pool", "retry-pool", "--host", scope.host, "--path", retryPath, "--request-id", retryID]);
    expect(retry).toMatchObject({ provenance: { records_read: 3 } });
    await expect(page.getByLabel("Serving pool health")).toContainText(plainBackend);

    const openTraffic = async (id: string) => {
      await page.getByRole("radio", { name: "Which traffic control refused this request?" }).press("Space");
      await page.getByLabel("Host (with port when not 80/443)").fill(scope.host);
      await page.getByLabel("Path (no query)").fill("/rate/");
      await page.getByLabel("Request ID (X-Request-ID)").fill(id);
    };
    const trafficCase = (id: string, code: string, conclusion: string, credential = token) => trajectoryCase(code, conclusion,
      { question: "traffic", method: "GET", host: scope.host, path: "/rate/", request_id: id },
      ["--question", "traffic", "--host", scope.host, "--path", "/rate/", "--request-id", id], credential);
    const rateID = "diag-console-rate";
    const rateURL = `http://${scope.host}/rate/`;
    expect((await traffic.get(rateURL)).status()).toBe(204);
    expect((await traffic.get(rateURL, { headers: { "X-Request-ID": rateID } })).status()).toBe(429);
    await openTraffic(rateID);
    const refusal = await trafficCase(rateID, "traffic.decision_observed", "observed");
    expect(refusal).toMatchObject({ evidence: [{ traffic_decision: { control: "rate_limit", decision: "refused" } }] });
    await expect(page.getByLabel("Traffic-control evidence")).toContainText("rate_limit");
    await openTraffic("diag-console-missing");
    await trafficCase("diag-console-missing", "traffic.no_decision_evidence", "unknown");

    const openWAF = async (id: string) => {
      await page.getByRole("radio", { name: "What did WAF record for this transaction?" }).press("Space");
      await page.getByLabel("WAF event ID", { exact: true }).fill(id);
    };
    const wafCase = (id: string, code: string, conclusion: string, credential = token) => trajectoryCase(code, conclusion,
      { question: "waf", event_id: id }, ["--question", "waf", "--event-id", id], credential);
    const absent = "wev_00000000000000000000000000000000";
    let wafID = absent;
    if (waf) {
      for (const [marker, outcome] of [["diagnose", "interrupted_request"], ["response", "interrupted_response"]] as const) {
        const sent = await traffic.get(`http://${scope.host}/plain/x`, { headers: { "X-Fixture-Marker": marker } });
        expect(sent.status()).toBe(403);
        wafID = sent.headers()["x-jul-waf-event"];
        expect(wafID).toMatch(/^wev_[0-9a-f]{32}$/);
        await openWAF(wafID);
        const found = await wafCase(wafID, "waf.event_observed", "observed");
        expect(found).toMatchObject({ evidence: [{ waf_event: { outcome, origin_reached: marker === "response" } }] });
        await expect(page.getByLabel("WAF event", { exact: true })).toContainText(outcome);
      }
      for (let i = 0; i < 256; i++) {
        expect((await traffic.get(`http://${scope.host}/plain/x`, { headers: { "X-Fixture-Marker": "diagnose" } })).status()).toBe(403);
      }
      const override = await traffic.get(`http://${scope.host}/waf-override/`, { headers: { "X-Fixture-Marker": "diagnose" } });
      expect(override.status()).toBe(403);
      wafID = override.headers()["x-jul-waf-event"];
      expect(wafID).toMatch(/^wev_[0-9a-f]{32}$/);
      await expect.poll(async () => {
        const native = await api.get(`/api/v1/waf/events?event_id=${wafID}`);
        return await native.json();
      }).toMatchObject({ stats: { retained_events: 256 }, events: [{ event_id: wafID, route: { scope: "override" } }] });
      await openWAF(wafID);
      const bound = await wafCase(wafID, "waf.event_observed", "observed");
      expect(bound).toMatchObject({
        evidence: [{ waf_event: { outcome: "interrupted_request", origin_reached: false } }],
        provenance: { records_read: 257 },
      });
      await expect(page.getByLabel("WAF event", { exact: true })).toContainText("interrupted_request");
    }
    await openWAF(absent);
    await wafCase(absent, waf ? "waf.no_event" : "waf.capability_unavailable", "unknown");
    await page.getByRole("radio", { name: "Is this upstream pool eligible to serve?" }).press("Space");
    await page.getByLabel("Request ID (X-Request-ID)").fill("");
    await page.getByLabel("Upstream pool", { exact: true }).fill("backend");
    const original = (await poolFinding() as { target: { serving_version: string; boot_id: string } }).target;
    const raw = await readFile(configPath, "utf8");
    const nextConfig = raw.replace("[upstreams.health_check]\nenabled = true", "[upstreams.health_check]\nenabled = false");
    await writeFile(configPath, waf ? nextConfig.replace('mode = "block"', 'mode = "detect"') : nextConfig);
    server.kill("SIGHUP");
    await expect.poll(async () => {
      const { serving_version } = await (await api.get("/api/v1/status")).json() as { serving_version: string };
      return serving_version;
    }).not.toBe(original.serving_version);

    const sharedCase = async (label: string, data: object, flags: string[], credential: string) => {
      const response = await api.post("/api/v1/diagnose", { data, headers: { Authorization: `Bearer ${credential}` } });
      expect(response.status()).toBe(200);
      const fromAPI = await response.json();
      expect(fromAPI).toMatchObject({ code: label, conclusion: "unknown", target: { boot_id: original.boot_id } });
      const args = ["diagnose", "--endpoint", adminURL, "--token-file", "-", "--question", "upstream", "--pool", "backend", ...flags];
      const opts = { cwd: root, env, input: credential, timeout: 15_000, encoding: "utf8" as const };
      const fromCLI = JSON.parse(execFileSync(binary, [...args, "--json"], opts)).diagnosis;
      expect(normalizedPool(fromCLI)).toEqual(normalizedPool(fromAPI));
      const text = execFileSync(binary, args, opts);
      expect(text).toContain(label);
      expect(text).not.toContain("Responded:");
      const received = page.waitForResponse((r) => r.url().endsWith("/api/v1/diagnose"));
      await page.getByRole("button", { name: "Diagnose" }).press("Enter");
      const fromConsole = await (await received).json();
      expect(normalizedPool(fromConsole)).toEqual(normalizedPool(fromAPI));
      await expect(page.getByLabel("Diagnosis finding")).toContainText(label);
      return fromAPI;
    };
    const disabled = await sharedCase("upstream.health_unknown", poolScope, [], token);
    expect(disabled).toMatchObject({ evidence: [expect.anything(), { member_health: { active: "disabled" } }] });
    await expect(page.getByLabel("Serving pool health")).toContainText("active disabled");

    const sentVersion = page.getByLabel("Sent under serving_version (optional)");
    await sentVersion.fill(original.serving_version);
    const stale = await sharedCase("evidence.stale_generation",
      { ...poolScope, sent_under: { serving_version: original.serving_version } },
      ["--sent-under-version", original.serving_version], token);
    expect(stale).toMatchObject({ evidence: [], provenance: { evidence_reads: 0 } });
    await expect(page.getByLabel("Serving pool health")).not.toContainText("active disabled");
    await sentVersion.fill("");
    await openTraffic(rateID);
    await trafficCase(rateID, "evidence.stale_generation", "unknown");
    if (waf) {
      await openWAF(wafID);
      const staleEvent = await wafCase(wafID, "evidence.stale_generation", "unknown");
      expect(staleEvent).toMatchObject({ evidence: [{ waf_event: { historical: true } }] });
      const detectID = "diag-console-detect";
      const passed = await traffic.get(`http://${scope.host}/plain/x`, {
        headers: { "X-Fixture-Marker": "diagnose", "X-Request-ID": detectID },
      });
      expect(passed.status()).toBe(200);
      let detected: { event_id: string }[] = [];
      await expect.poll(async () => {
        const result = await api.get(`/api/v1/waf/events?request_id=${detectID}`);
        expect(result.status()).toBe(200);
        ({ events: detected } = await result.json() as { events: { event_id: string }[] });
        return detected.length;
      }).toBe(1);
      await openWAF(detected[0].event_id);
      const observation = await wafCase(detected[0].event_id, "waf.event_observed", "observed");
      expect(observation).toMatchObject({ evidence: [{ waf_event: {
        outcome: "matched_observed", mode: "detect", origin_status: 200, client_status: 200,
      } }] });
    }

    await page.evaluate((value) => sessionStorage.setItem("jul_admin_token", value), statusToken);
    await page.reload();
    await page.getByRole("radio", { name: "Is this upstream pool eligible to serve?" }).press("Space");
    await page.getByLabel("Upstream pool", { exact: true }).fill("backend");
    await page.getByLabel("Request ID (X-Request-ID)").fill("diag-e2e-plain");
    await page.getByLabel("Host (with port when not 80/443)").fill(scope.host);
    await page.getByLabel("Path (no query)").fill("/plain/x");
    const denied = await sharedCase("evidence.permission_denied",
      { ...poolScope, method: "GET", request_id: "diag-e2e-plain", host: scope.host, path: "/plain/x" },
      ["--request-id", "diag-e2e-plain", "--host", scope.host, "--path", "/plain/x"], statusToken);
    expect(denied).toMatchObject({ provenance: { evidence_reads: 1 } });
    expect(denied.evidence.every((entry: { source: string }) => entry.source === "upstream.pool")).toBe(true);
    await expect(page.getByLabel("Next check")).not.toContainText("api/observability/logs");
    await openTraffic(rateID);
    await trafficCase(rateID, "evidence.permission_denied", "unknown", statusToken);
    await openWAF(wafID);
    await wafCase(wafID, "evidence.permission_denied", "unknown", statusToken);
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
