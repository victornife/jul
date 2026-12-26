/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { selectDiagnostic } from "./diagnostic-picker";
import { execFile, execFileSync, spawn, spawnSync } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import { mkdtemp, readFile, realpath, rename, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { connect as connectH2 } from "node:http2";
import { Agent as TLSAgent, createServer as createTLSServer, request as tlsRequest } from "node:https";
import { tmpdir } from "node:os";
import { resolve } from "node:path";
import { TLSSocket } from "node:tls";
import { promisify } from "node:util";
import { test, expect, request, type APIRequestContext, type Page, type TestInfo } from "@playwright/test";
import type { Diagnosis, DiagnosisReload } from "../src/api/diagnosis";
import { DiagnosisSchema } from "../src/api/diagnosis";
import { RouteCorrectionProposalSchema } from "../src/api/routeCorrectionProposal";

test.use({ extraHTTPHeaders: {} });

const targetVersionLabel = "Expected serving_version (optional)";
const diagnoseURL = "/api/v1/diagnose";

function stableReload(finding: Diagnosis) {
  return {
    ...finding,
    freshness: { ...finding.freshness, observed_at: "" },
    provenance: { ...finding.provenance, duration_ms: 0 },
    next_check: { ...finding.next_check, request: "" },
  };
}

async function checkReload(
  page: Page,
  api: APIRequestContext,
  cli: (verb: string, ...args: string[]) => Record<string, unknown>,
  id: string,
  code: string,
  conclusion: Diagnosis["conclusion"],
  receipt: Partial<DiagnosisReload> | null,
  servingVersion?: string,
) {
  const data = {
    question: "reload",
    apply_id: id,
    ...(servingVersion ? { target: { serving_version: servingVersion } } : {}),
  };
  const response = await api.post(diagnoseURL, { data });
  expect(response.status()).toBe(200);
  const native = DiagnosisSchema.parse(await response.json());
  expect(native).toMatchObject({
    code,
    conclusion,
    scope: { question: "reload", apply_id: id },
    provenance: { provider: "not_used" },
  });
  if (receipt) expect(native.reload).toMatchObject({ apply_id: id, ...receipt });
  else expect(native.reload).toBeUndefined();
  const flags = servingVersion ? ["--target-version", servingVersion] : [];
  const remote = cli("diagnose", "--question", "reload", "--apply-id", id, ...flags);
  expect(stableReload(DiagnosisSchema.parse(remote.diagnosis))).toEqual(stableReload(native));

  await selectDiagnostic(page, "reload");
  await page.getByLabel("Exact managed apply ID").fill(id);
  await page.getByLabel(targetVersionLabel).fill(servingVersion ?? "");
  const received = page.waitForResponse((res) => res.url().endsWith(diagnoseURL));
  await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
  const consoleResponse = await received;
  expect(consoleResponse.status()).toBe(200);
  expect(consoleResponse.request().postDataJSON()).toEqual(data);
  expect(stableReload(DiagnosisSchema.parse(await consoleResponse.json()))).toEqual(
    stableReload(native),
  );
  const finding = page.getByRole("article", { name: "Diagnosis finding" });
  await expect(finding).toContainText(code);
  await expect(finding).toContainText(`conclusion ${conclusion}`);
  const region = finding.getByRole("region", { name: "Exact apply receipt" });
  if (receipt) await expect(region).toContainText(id);
  else await expect(region).toHaveCount(0);
  if (!native.target.serving_version) throw new Error("Missing independent serving version");
  await expect(finding).toContainText(native.target.serving_version);
  await expect(page.getByLabel("Next check")).toContainText(native.next_check.confirm);
  await expect(page.getByRole("button", { name: "Open Ask Jul with this finding" })).toHaveCount(0);
  return native;
}

test("Reload Diagnose tracks delayed publication, rejection and degradation via native receipts", async ({
  page,
}) => {
  test.setTimeout(180_000);
  page.setDefaultTimeout(12_000);
  const root = resolve(import.meta.dirname, "../../../..");
  const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-reload-e2e-"));
  const leanBinary = process.env.JUL_SELECTIVE_LEAN_BIN;
  const binary = resolve(leanBinary ?? resolve(dir, "jul"));
  const fixture = resolve(dir, "app.test");
  const token = randomUUID();
  const env = {
    ...Object.fromEntries(
      Object.entries(process.env).filter(
        ([key]) => !key.startsWith("JUL_") && !/^(https?|all|no)_proxy$/i.test(key),
      ),
    ),
    FIXTURE_ADMIN_TOKEN: token,
  };
  let proc: ReturnType<typeof spawn> | undefined;
  let api: APIRequestContext | undefined;
  let output = "";
  try {
    if (!leanBinary) {
      execFileSync("go", ["build", "-o", binary, "./cmd/jul"], {
        cwd: root,
        env,
        timeout: 120_000,
      });
    }
    execFileSync("go", ["test", "-c", "-tags", "console", "-o", fixture, "./internal/app"], {
      cwd: root,
      env,
      timeout: 120_000,
    });

    const listener = createServer();
    await new Promise<void>((ok, fail) => {
      listener.once("error", fail);
      listener.listen(0, "127.0.0.1", ok);
    });
    const addr = listener.address();
    await new Promise<void>((ok, fail) => listener.close((err) => (err ? fail(err) : ok())));
    if (!addr || typeof addr === "string")
      throw new Error("No loopback address for the reload fixture");
    const seed = await readFile(
      resolve(root, "examples/ask-jul-baseline/diagnose/reload.toml"),
      "utf8",
    );
    const listen = `127.0.0.1:${addr.port}`;
    const source = seed.replace("127.0.0.1:18087", listen)
      .replace('match = { type = "exact", path = "/version" }',
        'route_id = "version"\nmatch = { type = "exact", path = "/version" }');
    const configPath = resolve(dir, "server.toml");
    await writeFile(configPath, source, { mode: 0o600 });
    execFileSync(binary, ["check", "-config", configPath], { env, timeout: 10_000 });

    const child = spawn(fixture, ["-test.run=^TestReloadDiagnoseFixture$", "-test.timeout=90s"], {
      cwd: dir,
      env: { ...env, JUL_RELOAD_DIAGNOSE_FIXTURE: dir },
    });
    proc = child;
    for (const stream of [child.stdout, child.stderr]) {
      stream.on("data", (chunk: Buffer) => {
        output = (output + chunk.toString()).slice(-16_384);
      });
    }
    const ready = resolve(dir, "admin-url");
    await expect
      .poll(async () => {
        if (child.exitCode !== null || child.signalCode !== null) throw new Error(output);
        try {
          return await readFile(ready, "utf8");
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
          return "";
        }
      })
      .toMatch(/^http:\/\/127\.0\.0\.1:/);
    const adminURL = await readFile(ready, "utf8");
    const client = await request.newContext({
      baseURL: adminURL,
      extraHTTPHeaders: { Authorization: `Bearer ${token}` },
    });
    api = client;
    const cli = (verb: string, ...args: string[]) =>
      JSON.parse(
        execFileSync(
          binary,
          [verb, "--endpoint", adminURL, "--token-file", "-", "--json", "--timeout", "5s", ...args],
          { env, input: token, timeout: 10_000, encoding: "utf8" },
        ),
      ) as Record<string, unknown>;
    const status = async () => {
      const response = await client.get("/api/v1/status");
      expect(response.status()).toBe(200);
      return (await response.json()) as { serving_version: string; boot_id: string };
    };
    const serving = async (code: number, marker: string) => {
      const url = `http://127.0.0.1:${addr.port}`;
      const response = await client.get(`${url}/version`);
      expect(response.status()).toBe(code);
      expect(response.headers()["x-fixture-route"]).toBe(marker);
      const control = await client.get(`${url}/control`);
      expect(control.status()).toBe(204);
      expect(control.headers()["x-fixture-route"]).toBe("control");
    };
    const candidate = (code: number, marker: string) =>
      source
        .replace("return = 200", `return = ${code}`)
        .replace('value = "baseline"', `value = "${marker}"`);
    const submit = async (body: string, httpStatus: number) => {
      const response = await client.post("/api/config/apply", {
        data: body,
        headers: { "Content-Type": "application/toml" },
      });
      expect(response.status(), await response.text()).toBe(httpStatus);
      const result = (await response.json()) as { apply_id: string; reload: { outcome: string } };
      expect(result.apply_id).toMatch(/^rl_[0-9a-f]{12}_\d+$/);
      return result;
    };
    const exact = async (id: string, httpStatus: number) => {
      const response = await client.get(`/api/v1/config/applies/${id}`);
      expect(response.status()).toBe(httpStatus);
      return await response.json();
    };
    await page.addInitScript((value) => sessionStorage.setItem("jul_admin_token", value), token);
    await page.goto(`${adminURL}/operations/diagnose`);
    const boot = await status();
    await serving(200, "baseline");

    const rejected = await submit(candidate(203, "rejected"), 409);
    expect(await exact(rejected.apply_id, 200)).toMatchObject({
      apply_id: rejected.apply_id,
      outcome: "not_applied",
      terminal: true,
      restored: true,
    });
    await checkReload(
      page,
      client,
      cli,
      rejected.apply_id,
      "evidence.observation_unavailable",
      "unknown",
      {
        outcome: "not_applied",
        failed_phase: "prepare",
        terminal: true,
        published: false,
        serving_relation: "unknown",
      },
      boot.serving_version,
    );
    expect(await readFile(configPath, "utf8")).toBe(source);
    expect(await status()).toMatchObject(boot);
    await serving(200, "baseline");

    const rejectedScope = {
      question: "change", apply_id: rejected.apply_id, host: listen, listen, path: "/version", route_id: "version",
    };
    const rejection = await client.post(diagnoseURL, { data: rejectedScope });
    expect(rejection.status(), await rejection.text()).toBe(200);
    const native = DiagnosisSchema.parse(await rejection.json());
    expect(native).toMatchObject({
      target: { serving_version: boot.serving_version },
      change: { state: "not_published", original: {
        apply_id: rejected.apply_id, outcome: "not_applied", terminal: true, published: false,
      } },
    });
    const command = cli("diagnose", "--question", "change", "--apply-id", rejected.apply_id,
      "--host", listen, "--listen", listen, "--path", "/version", "--route-id", "version");
    expect(stableReload(DiagnosisSchema.parse(command.diagnosis))).toEqual(stableReload(native));
    await selectDiagnostic(page, "change");
    for (const [label, value] of [
      ["Host (with port when not 80/443)", listen], ["Listener (optional)", listen],
      ["Path (no query)", "/version"], ["Stable affected route ID", "version"],
      ["Original managed apply ID (optional)", rejected.apply_id], [targetVersionLabel, ""],
    ] as const) {
      await page.getByLabel(label, { exact: true }).fill(value);
    }
    const readRejection = page.waitForResponse((r) => r.url().endsWith(diagnoseURL) && r.request().method() === "POST");
    await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
    expect(stableReload(DiagnosisSchema.parse(await (await readRejection).json()))).toEqual(stableReload(native));
    await expect(page.getByLabel("Change investigation evidence")).toContainText("not published");
    expect(await readFile(configPath, "utf8")).toBe(source);
    expect(await status()).toMatchObject(boot);
    await serving(200, "baseline");

    const degradedSource = candidate(201, "degraded");
    const degraded = await submit(degradedSource, 200);
    const published = await status();
    expect(published.serving_version).not.toBe(boot.serving_version);
    expect(published.boot_id).toBe(boot.boot_id);
    await checkReload(
      page,
      client,
      cli,
      degraded.apply_id,
      "reload.outcome_observed",
      "observed",
      {
        terminal: true,
        outcome: "applied_degraded",
        published: true,
        serving_relation: "current",
        http: { status: "ok" },
        stream: { status: "failed" },
      },
      published.serving_version,
    );
    await expect(page.getByLabel("Exact apply receipt")).toContainText("stream: failed");
    expect(await readFile(configPath, "utf8")).toBe(degradedSource);
    await serving(201, "degraded");

    const delayedSource = candidate(202, "delayed");
    const delayed = await submit(delayedSource, 202);
    expect(await exact(delayed.apply_id, 202)).toMatchObject({
      apply_id: delayed.apply_id,
      outcome: "saved_not_live",
      terminal: false,
      deadline: expect.any(String),
    });
    await checkReload(
      page,
      client,
      cli,
      delayed.apply_id,
      "reload.in_progress",
      "unknown",
      {
        state: "pending",
        terminal: false,
        outcome: "saved_not_live",
        persisted: true,
        published: false,
        serving_relation: "not_terminal",
        deadline: expect.any(String),
      },
      published.serving_version,
    );
    expect(await readFile(configPath, "utf8")).toBe(delayedSource);
    expect(await status()).toMatchObject(published);
    await serving(201, "degraded");

    // Delay delivery of a real provisional finding, then switch the Console
    // target to the newly published version before releasing that response.
    const captured = Promise.withResolvers<Diagnosis>();
    const deliver = Promise.withResolvers<void>();
    const delivered = Promise.withResolvers<void>();
    await page.route(
      `**${diagnoseURL}`,
      async (route) => {
        try {
          const response = await route.fetch();
          captured.resolve(DiagnosisSchema.parse(await response.json()));
          await deliver.promise;
          await route.fulfill({ response });
        } catch (error) {
          captured.reject(error);
          throw error;
          child.stdin.end();
          const exited = new Promise<number | null>((ok) => child.once("exit", ok));
          const exitCode = child.exitCode ?? (child.signalCode === null ? await exited : null);
          expect(exitCode, output).toBe(0);
        } finally {
          delivered.resolve();
        }
      },
      { times: 1 },
    );
    try {
      await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
      expect(await captured.promise).toMatchObject({
        code: "reload.in_progress",
        target: { serving_version: published.serving_version },
      });
      child.stdin.write("\n");
      await expect
        .poll(async () => (await client.get(`/api/v1/config/applies/${delayed.apply_id}`)).status())
        .toBe(200);
      expect(await exact(delayed.apply_id, 200)).toMatchObject({
        apply_id: delayed.apply_id,
        outcome: "applied_live",
        terminal: true,
      });
      const current = await status();
      expect(current.serving_version).not.toBe(published.serving_version);
      const cancelled = page.waitForEvent("requestfailed", (req) =>
        req.url().endsWith(diagnoseURL),
      );
      await page.getByLabel(targetVersionLabel).fill(current.serving_version);
      await cancelled;
      deliver.resolve();
      await delivered.promise;
      await expect(page.getByRole("article", { name: "Diagnosis finding" })).toHaveCount(0);
      await checkReload(
        page,
        client,
        cli,
        delayed.apply_id,
        "reload.outcome_observed",
        "observed",
        {
          terminal: true,
          outcome: "applied_live",
          published: true,
          serving_relation: "current",
        },
        current.serving_version,
      );
      await checkReload(
        page,
        client,
        cli,
        degraded.apply_id,
        "reload.historical",
        "unknown",
        {
          terminal: true,
          outcome: "applied_degraded",
          published: true,
          serving_relation: "historical",
        },
        current.serving_version,
      );
      expect(await status()).toMatchObject(current);
      expect(await readFile(configPath, "utf8")).toBe(delayedSource);
      await serving(202, "delayed");
    } finally {
      deliver.resolve();
    }
  } finally {
    try {
      await api?.dispose();
      if (proc && proc.exitCode === null && proc.signalCode === null) {
        const child = proc;
        const exited = new Promise<number | null>((ok) => child.once("exit", ok));
        child.stdin?.end();
        await exited;
      }
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  }
});

test("S1 Console reviews without mutation and explains correction and recovery in both authorities", async ({
  page,
}) => {
  test.setTimeout(180_000);
  page.setDefaultTimeout(12_000);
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
      const body = await readFile(
        resolve(root, `examples/ask-jul-baseline/${source}/api/index.html`),
      );
      const origin = createServer((_req, res) => res.end(body));
      await new Promise<void>((ok, fail) => {
        origin.once("error", fail);
        origin.listen(port, "127.0.0.1", ok);
      });
      origins.push(origin);
    }
    const base = await readFile(resolve(root, "examples/ask-jul-baseline/jul.toml"), "utf8");
    const overlayTemplate = await readFile(
      resolve(root, "examples/ask-jul-baseline/diagnose/lab-overlay.toml.in"),
      "utf8",
    );
    for (const mode of ["file_owned", "managed"]) {
      const lab = await mkdtemp(resolve(dir, `${mode}-`));
      const overlay = overlayTemplate
        .replaceAll("@LAB@", lab)
        .replace(
          "[admin]\n",
          `[admin]\nconsole = true\nhistory_dir = ${JSON.stringify(resolve(lab, "history"))}\n`,
        );
      const source = (raw: string) => {
        const cut = raw.indexOf("[[servers]]");
        return (raw.slice(0, cut) + overlay + "\n" + raw.slice(cut)).replace(
          'config_authority = "file_owned"',
          `config_authority = "${mode}"`,
        );
      };
      let sourceBefore = source(base);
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
          const proc = spawn(
            binary,
            ["serve", "-config", configPath, "-effective-version-key-file", key],
            {
              cwd: lab,
              env,
              stdio: "ignore",
            },
          );
          server = proc;
          await expect
            .poll(
              async () => {
                if (proc.exitCode !== null || proc.signalCode !== null)
                  throw new Error("S1 Jul exited before ready");
                try {
                  return (await api.get("/readyz", { timeout: 500 })).status();
                } catch {
                  return 0;
                }
              },
              { timeout: 15_000 },
            )
            .toBe(200);
        };
        const cli = (verb: string, ...args: string[]) =>
          JSON.parse(
            execFileSync(
              binary,
              [
                verb,
                "--endpoint",
                adminURL,
                "--token-file",
                "-",
                "--json",
                "--timeout",
                "5s",
                ...args,
              ],
              { env, input: token, timeout: 20_000, encoding: "utf8" },
            ),
          ) as Record<string, unknown>;
        const status = async () =>
          (await (await api.get("/api/v1/status")).json()) as Record<string, unknown>;
        const sample = async (marker: string) => {
          const id = `s1-console-${randomUUID()}`;
          const { stdout } = await promisify(execFile)(
            "python3",
            [
              "-B",
              "-c",
              "from pathlib import Path; import runpy,sys,json; " +
                "print(json.dumps(runpy.run_path(sys.argv[1])['probe'](sys.argv[2], Path(sys.argv[3]))))",
              resolve(root, "scripts/askjul-verify-fixture.py"),
              id,
              lab,
            ],
            { env, timeout: 5_000 },
          );
          expect(JSON.parse(stdout)).toMatchObject({
            status: 200,
            marker,
            echo_matches: true,
            curl_exit: 0,
          });
          return id;
        };
        await deploy(sourceBefore);
        await page.addInitScript(
          (value) => sessionStorage.setItem("jul_admin_token", value),
          token,
        );
        if (mode === "managed") {
          const route = await api.post("/api/v1/routes/test", {
            data: { method: "GET", host: "127.0.0.1:18081", path: "/api/" },
          });
          expect(route.status()).toBe(200);
          const { base_version: baseVersion } = (await route.json()) as { base_version: string };
          const adoption = cli(
            "apply",
            "--adopt-external",
            "--base-version",
            baseVersion,
            "--poll-timeout",
            "10s",
          ) as {
            apply_id: string;
          };
          expect(adoption).toMatchObject({ terminal: true, outcome: "no_change" });
          const initialServing = String((await status()).serving_version);
          const commented = resolve(lab, "comment-only.toml");
          sourceBefore +=
            "\n# Equivalent source: this comment does not affect the serving configuration.\n";
          await writeFile(commented, sourceBefore, { mode: 0o600 });
          const noChange = cli(
            "apply",
            "--config",
            commented,
            "--base-version",
            baseVersion,
            "--poll-timeout",
            "10s",
          );
          expect(noChange).toMatchObject({ terminal: true, outcome: "no_change" });
          expect(await readFile(configPath, "utf8")).toBe(sourceBefore);
          await page.goto(`${adminURL}/operations/diagnose`);
          await checkReload(
            page,
            api,
            cli,
            String(noChange.apply_id),
            "reload.outcome_observed",
            "observed",
            {
              outcome: "no_change",
              published: false,
              serving_relation: "fingerprint_matches",
            },
            initialServing,
          );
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
        await page.goto(`${adminURL}/operations/diagnose`);
        await selectDiagnostic(page, "route");
        await page.getByLabel("Host (with port when not 80/443)").fill(scope.host);
        await page.getByLabel("Path (no query)").fill(scope.path);
        await page.getByLabel("Request ID (X-Request-ID)").fill(requestID);
        await page.getByLabel("Intended target (optional)").fill(scope.intended_target);
        await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
        await expect(page.getByRole("article", { name: "Diagnosis finding" })).toContainText(
          "route.unexpected_selection",
        );
        await page.getByRole("button", { name: "Open Ask Jul with this finding" }).press("Enter");
        await page.getByRole("button", { name: "Return to Diagnose" }).press("Enter");
        await expect(page.getByRole("heading", { name: "Route and upstream", exact: true })).toBeVisible();
        await expect(page.getByLabel("Host (with port when not 80/443)")).toHaveValue(scope.host);
        await expect(page.getByLabel("Path (no query)")).toHaveValue(scope.path);
        await expect(page.getByLabel("Request ID (X-Request-ID)")).toHaveValue(requestID);
        await expect(page.getByLabel("Intended target (optional)")).toHaveValue(scope.intended_target);
        const [reviewResponse] = await Promise.all([
          page.waitForResponse((response) => response.url().endsWith(`${diagnoseURL}/proposal`)),
          page.getByRole("button", { name: "Review route correction" }).press("Enter"),
        ]);
        expect(reviewResponse.status(), await reviewResponse.text()).toBe(200);
        const { assessment } = RouteCorrectionProposalSchema.parse(await reviewResponse.json());
        const nativeModifications = assessment.diff.modifications?.length ?? 0;
        expect(nativeModifications).toBeGreaterThan(0);
        const proposal = page.getByRole("region", { name: "Route correction proposal" });
        await expect(proposal).toContainText(`authority ${mode}`);
        await expect(proposal).toContainText(`${nativeModifications} modification entries`);
        await proposal.getByText("Full native diff, validation and lifecycle").press("Enter");
        await expect(proposal).toContainText("servers.*.locations.*.");
        await proposal.getByRole("button", { name: "Revalidate and export patch" }).press("Enter");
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
        await proposal.getByRole("button", { name: "Reject proposal" }).press("Enter");
        await expect(proposal.getByLabel("Typed patch export")).toHaveCount(0);

        const explain = async (marker: string, port: number) => {
          const current = await status();
          const id = await sample(marker);
          await page.goto(`${adminURL}/operations/diagnose`);
          await selectDiagnostic(page, "route");
          await page.getByLabel("Host (with port when not 80/443)").fill(scope.host);
          await page.getByLabel("Path (no query)").fill(scope.path);
          await page.getByLabel("Request ID (X-Request-ID)").fill(id);
          await page.getByLabel("Intended target (optional)").fill(`http://127.0.0.1:${port}`);
          await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
          const finding = page.getByRole("article", { name: "Diagnosis finding" });
          await expect(finding).toContainText("route.selection_observed");
          await expect(finding).toContainText(`Responded: 127.0.0.1:${port}`);
          await expect(finding).toContainText(`boot_id ${String(current.boot_id)}`);
          await expect(finding).toContainText(String(current.serving_version));
          expect(await status()).toMatchObject({
            boot_id: current.boot_id,
            serving_version: current.serving_version,
          });
        };

        if (mode === "managed") {
          const prepared = await api.post("/api/config/patch/candidate", { data: patch });
          expect(prepared.status()).toBe(200);
          const candidate = resolve(lab, "candidate.toml");
          await writeFile(candidate, ((await prepared.json()) as { candidate: string }).candidate, {
            mode: 0o600,
          });
          const applied = cli(
            "apply",
            "--config",
            candidate,
            "--base-version",
            patch.base_version,
            "--poll-timeout",
            "10s",
          );
          expect(applied).toMatchObject({ terminal: true, outcome: "applied_live" });
          const servingAfterApply = await status();
          await page.goto(`${adminURL}/operations/diagnose`);
          await checkReload(
            page,
            api,
            cli,
            String(applied.apply_id),
            "reload.outcome_observed",
            "observed",
            {
              outcome: "applied_live",
              serving_relation: "current",
            },
            String(servingAfterApply.serving_version),
          );
          const missingApplyID = String(applied.apply_id).replace(/_[0-9]+$/, "_999999999");
          await checkReload(
            page,
            api,
            cli,
            missingApplyID,
            "evidence.observation_unavailable",
            "unknown",
            {
              receipt_available: false,
              serving_relation: "unknown",
            },
          );
          await explain("API-EXPECTED", 18083);
          // The route form still has its request ID when the question switches.
          await checkReload(
            page,
            api,
            cli,
            String(applied.apply_id),
            "reload.outcome_observed",
            "observed",
            {
              outcome: "applied_live",
              serving_relation: "current",
            },
          );
          const history = (await (await api.get("/api/v1/config/history")).json()) as {
            entries: { id: string; apply_id: string; previous_version: string }[];
          };
          const restore = history.entries.find((row) => row.apply_id === applied.apply_id);
          if (!restore) throw new Error("Managed S1 history did not record the pre-apply source");
          expect(restore.previous_version).toBe(patch.base_version);
          await page.goto(`${adminURL}/history`);
          const row = page.getByRole("row").filter({ hasText: restore.id });
          await row.getByRole("button", { name: "Rollback", exact: true }).press("Enter");
          const dialog = page.getByRole("dialog");
          await expect(dialog).toContainText("exact /api/");
          const rollback = page.waitForResponse(`${adminURL}/api/config/rollback`);
          await dialog.getByRole("button", { name: "Roll back", exact: true }).press("Enter");
          expect((await rollback).ok()).toBe(true);
          await expect
            .poll(async () => (await status()).serving_version)
            .toBe(before.serving_version);
          await page.goto(`${adminURL}/operations/diagnose`);
          await checkReload(
            page,
            api,
            cli,
            String(applied.apply_id),
            "reload.historical",
            "unknown",
            {
              outcome: "applied_live",
              serving_relation: "historical",
            },
            String(before.serving_version),
          );

          const reapplied = cli(
            "apply",
            "--config",
            candidate,
            "--base-version",
            patch.base_version,
            "--poll-timeout",
            "10s",
          );
          expect(reapplied).toMatchObject({ terminal: true, outcome: "applied_live" });
          expect(reapplied.apply_id).not.toBe(applied.apply_id);
          expect((await status()).serving_version).toBe(servingAfterApply.serving_version);
          await checkReload(
            page,
            api,
            cli,
            String(applied.apply_id),
            "reload.historical",
            "unknown",
            {
              outcome: "applied_live",
              serving_relation: "historical",
            },
            String(servingAfterApply.serving_version),
          );
          const updatedHistory = (await (await api.get("/api/v1/config/history")).json()) as {
            entries: { id: string; apply_id: string }[];
          };
          const secondRestore = updatedHistory.entries.find(
            (row) => row.apply_id === reapplied.apply_id,
          );
          if (!secondRestore) throw new Error("Managed S1 history did not record the second apply");
          await page.goto(`${adminURL}/history`);
          await page
            .getByRole("row")
            .filter({ hasText: secondRestore.id })
            .getByRole("button", { name: "Rollback", exact: true })
            .press("Enter");
          await expect(page.getByRole("dialog")).toContainText("exact /api/");
          const secondRollback = page.waitForResponse(`${adminURL}/api/config/rollback`);
          await page
            .getByRole("dialog")
            .getByRole("button", { name: "Roll back", exact: true })
            .press("Enter");
          const secondRollbackResponse = await secondRollback;
          expect(secondRollbackResponse.ok()).toBe(true);
          const secondRollbackResult = (await secondRollbackResponse.json()) as {
            apply_id?: string;
          };
          expect(secondRollbackResult.apply_id).toBeTruthy();
          await expect
            .poll(async () => (await status()).serving_version)
            .toBe(before.serving_version);

          await test.step("a reader loses status:read in a real managed publication", async () => {
            const id = String(applied.apply_id);
            const data = { question: "reload", apply_id: id };
            const auth = { Authorization: `Bearer ${env.FIXTURE_READER_TOKEN}` };
            const reader = await page.context().newPage();
            try {
              await reader.addInitScript(
                (value) => sessionStorage.setItem("jul_admin_token", value),
                env.FIXTURE_READER_TOKEN,
              );
              const allowed = await api.post(diagnoseURL, { data, headers: auth });
              expect(allowed.status()).toBe(200);
              expect(await allowed.json()).toMatchObject({
                reload: { apply_id: id, receipt_available: true },
              });
              await reader.goto(`${adminURL}/operations/diagnose`);
              await selectDiagnostic(reader, "reload");
              await reader.getByLabel("Exact managed apply ID").fill(id);
              await reader.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
              await expect(reader.getByLabel("Exact apply receipt")).toContainText(id);

              const reduced = resolve(lab, "reader-revoked.toml");
              await writeFile(
                reduced,
                (await readFile(configPath, "utf8")).replace(
                  'name = "diagnose_reader"\npermissions = ["status:read", "observability:read"]',
                  'name = "diagnose_reader"\npermissions = ["observability:read"]',
                ),
                { mode: 0o600 },
              );
              const change = cli(
                "apply",
                "--config",
                reduced,
                "--base-version",
                String((await status()).persisted_version),
              );
              expect(change).toMatchObject({ terminal: true, outcome: "applied_live" });
              const refused = await api.post(diagnoseURL, { data, headers: auth });
              expect(refused.status()).toBe(403);
              expect(await refused.json()).toMatchObject({ error: { code: "forbidden" } });
              const remote = spawnSync(
                binary,
                [
                  "diagnose",
                  "--endpoint",
                  adminURL,
                  "--token-file",
                  "-",
                  "--json",
                  "--timeout",
                  "5s",
                  "--question",
                  "reload",
                  "--apply-id",
                  id,
                ],
                { env, input: env.FIXTURE_READER_TOKEN, timeout: 10_000, encoding: "utf8" },
              );
              expect(remote.error).toBeUndefined();
              expect(remote.status).not.toBe(0);
              expect(JSON.parse(remote.stdout)).toMatchObject({
                ok: false,
                error: { code: "forbidden" },
              });
              await reader.reload();
              await expect(
                reader.getByText("Permission denied: diagnosis needs status:read", {
                  exact: false,
                }),
              ).toBeVisible();
              await expect(reader.getByLabel("Exact apply receipt")).toHaveCount(0);
              const restored = resolve(lab, "reader-restored.toml");
              await writeFile(restored, sourceBefore, { mode: 0o600 });
              const restoreGrant = cli(
                "apply",
                "--config",
                restored,
                "--base-version",
                String((await status()).persisted_version),
              );
              expect(restoreGrant).toMatchObject({ terminal: true, outcome: "applied_live" });
              expect((await api.post(diagnoseURL, { data, headers: auth })).status()).toBe(200);
            } finally {
              await reader.close();
            }
          });

          const stage = async (size: string, raw = sourceBefore) => {
            const stagedCandidate = resolve(lab, `stage-${size}.toml`);
            await writeFile(
              stagedCandidate,
              raw.replace(
                "\n[[servers]]\n",
                `\n[cache]\nenabled = true\nmemory_max_size = "${size}"\n\n[[servers]]\n`,
              ),
              { mode: 0o600 },
            );
            const baseVersion = String((await status()).persisted_version);
            const command = spawnSync(
              binary,
              [
                "stage",
                "--endpoint",
                adminURL,
                "--token-file",
                "-",
                "--json",
                "--timeout",
                "5s",
                "--config",
                stagedCandidate,
                "--base-version",
                baseVersion,
                "--poll-timeout",
                "10s",
              ],
              { env, input: token, timeout: 20_000, encoding: "utf8" },
            );
            expect(command.error).toBeUndefined();
            expect(command.status, `${command.stderr}\n${command.stdout}`).toBe(3);
            return JSON.parse(command.stdout) as {
              apply_id: string;
              outcome: string;
              terminal: boolean;
            };
          };
          const routeCorrected = sourceBefore.replace(
            'match = { type = "exact", path = "/api/" }',
            'match = { type = "prefix", path = "/api/" }',
          );
          expect(routeCorrected).not.toBe(sourceBefore);
          const firstStage = await stage("8MB", routeCorrected);
          expect(firstStage).toMatchObject({ outcome: "staged", terminal: true });

          const stagedTarget = await status();
          const diskRequest = {
            question: "disk",
            method: "GET",
            host: scope.host,
            path: scope.path,
            target: {
              serving_version: stagedTarget.serving_version,
              boot_id: stagedTarget.boot_id,
            },
          };
          const diskResponse = await api.post(diagnoseURL, { data: diskRequest });
          expect(diskResponse.status()).toBe(200);
          const diskFinding = DiagnosisSchema.parse(await diskResponse.json());
          expect(diskFinding).toMatchObject({
            code: "config.file_active_divergence",
            conclusion: "observed",
            scope: { question: "disk", path: scope.path },
            disk: { relation: "route_divergent", config_authority: "managed" },
          });
          const cliDisk = cli(
            "diagnose",
            "--question",
            "disk",
            "--host",
            scope.host,
            "--path",
            scope.path,
            "--target-version",
            String(stagedTarget.serving_version),
            "--target-boot",
            String(stagedTarget.boot_id),
          ) as { diagnosis: Diagnosis };
          expect(cliDisk.diagnosis.code).toBe(diskFinding.code);
          expect(cliDisk.diagnosis.disk).toEqual(diskFinding.disk);

          await page.goto(`${adminURL}/operations/diagnose`);
          await selectDiagnostic(page, "disk");
          await page.getByLabel("Host (with port when not 80/443)").fill(scope.host);
          await page.getByLabel("Path (no query)").fill(scope.path);
          await page
            .getByLabel("Expected serving_version (optional)")
            .fill(String(stagedTarget.serving_version));
          await page.getByLabel("Expected boot_id (optional)").fill(String(stagedTarget.boot_id));
          const consoleDiskResponse = page.waitForResponse((response) =>
            response.url().endsWith(diagnoseURL) &&
            response.request().postDataJSON().question === "disk",
          );
          await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
          const consoleDisk = await consoleDiskResponse;
          expect(consoleDisk.status()).toBe(200);
          expect(consoleDisk.request().postDataJSON()).toEqual(diskRequest);
          expect(DiagnosisSchema.parse(await consoleDisk.json()).disk).toEqual(diskFinding.disk);
          await expect(page.getByRole("article", { name: "Diagnosis finding" })).toContainText(
            "config.file_active_divergence",
          );
          await expect(
            page.getByRole("region", { name: "Configured source comparison" }),
          ).toContainText("route_divergent");

          const stagedHistory = (await (await api.get("/api/v1/config/history")).json()) as {
            entries: { id: string; apply_id: string }[];
          };
          const stagedRestore = stagedHistory.entries.find(
            (row) => row.apply_id === firstStage.apply_id,
          );
          if (!stagedRestore)
            throw new Error("Restart-stage history did not retain the prior source");
          await page
            .getByRole("button", { name: "Review retained rollback revisions" })
            .press("Enter");
          const stagedRow = page.getByRole("row").filter({ hasText: stagedRestore.id });
          const previewResponse = page.waitForResponse((response) =>
            response.url().includes(`/api/v1/config/history/${stagedRestore.id}/diff?`),
          );
          await stagedRow.getByRole("button", { name: "Rollback", exact: true }).press("Enter");
          const preview = await previewResponse;
          expect(preview.status()).toBe(200);
          const previewURL = new URL(preview.url());
          expect(previewURL.searchParams.get("diagnosis_serving_version")).toBe(
            String(stagedTarget.serving_version),
          );
          expect(previewURL.searchParams.get("diagnosis_boot_id")).toBe(
            String(stagedTarget.boot_id),
          );
          expect(previewURL.searchParams.get("diagnosis_generation")).toBe(
            String(diskFinding.target.generation),
          );
          expect(previewURL.searchParams.get("diagnosis_authority")).toBe("managed");
          const rollbackDialog = page.getByRole("dialog");
          await expect(rollbackDialog).toContainText("ev1:");
          await rollbackDialog.getByRole("button", { name: "Cancel" }).press("Enter");
          const afterPreviewStatus = await status();
          expect(afterPreviewStatus).toMatchObject({
            serving_version: stagedTarget.serving_version,
            persisted_version: stagedTarget.persisted_version,
          });

          await page.goto(`${adminURL}/operations/diagnose`);
          await checkReload(
            page,
            api,
            cli,
            firstStage.apply_id,
            "reload.restart_staged",
            "observed",
            {
              outcome: "staged",
              serving_relation: "restart_required",
            },
          );
          const secondStage = await stage("9MB");
          expect(secondStage).toMatchObject({ outcome: "staged", terminal: true });
          expect(secondStage.apply_id).not.toBe(firstStage.apply_id);
          await checkReload(page, api, cli, firstStage.apply_id, "reload.historical", "unknown", {
            outcome: "staged",
            serving_relation: "historical",
          });
          const staged = await checkReload(
            page,
            api,
            cli,
            secondStage.apply_id,
            "reload.restart_staged",
            "observed",
            {
              outcome: "staged",
              serving_relation: "restart_required",
            },
          );
          await deploy(await readFile(configPath, "utf8"));
          await page.goto(`${adminURL}/operations/diagnose`);
          const restarted = await checkReload(
            page,
            api,
            cli,
            secondStage.apply_id,
            "evidence.stale_generation",
            "unknown",
            null,
          );
          expect(restarted.target.boot_id).not.toBe(staged.target.boot_id);

          const restartedSource = await readFile(configPath, "utf8");
          const fixedWithCache = restartedSource.replace(
            'match = { type = "exact", path = "/api/" }',
            'match = { type = "prefix", path = "/api/" }',
          );
          expect(fixedWithCache).not.toBe(restartedSource);
          const fixedWithCachePath = resolve(lab, "fixed-with-cache.toml");
          await writeFile(fixedWithCachePath, fixedWithCache, { mode: 0o600 });
          const fixedWithCacheApply = cli(
            "apply",
            "--config",
            fixedWithCachePath,
            "--base-version",
            String((await status()).persisted_version),
            "--idempotency-key",
            "s1-fixed-with-cache-1",
            "--poll-timeout",
            "10s",
          );
          expect(fixedWithCacheApply).toMatchObject({
            terminal: true,
            outcome: "applied_live",
          });
          const wrongWithCache = fixedWithCache.replace(
            'match = { type = "prefix", path = "/api/" }',
            'match = { type = "exact", path = "/api/" }',
          );
          const wrongWithCachePath = resolve(lab, "wrong-with-cache.toml");
          await writeFile(wrongWithCachePath, wrongWithCache, { mode: 0o600 });
          const wrongWithCacheApply = cli(
            "apply",
            "--config",
            wrongWithCachePath,
            "--base-version",
            String((await status()).persisted_version),
            "--idempotency-key",
            "s1-wrong-with-cache-1",
            "--poll-timeout",
            "10s",
          );
          expect(wrongWithCacheApply).toMatchObject({
            terminal: true,
            outcome: "applied_live",
          });

          const rollbackStage = await stage("10MB", routeCorrected);
          expect(rollbackStage).toMatchObject({ outcome: "staged", terminal: true });
          const rollbackTarget = await status();
          const rollbackDiskRequest = {
            question: "disk",
            method: "GET",
            host: scope.host,
            path: "/api/health",
            target: {
              serving_version: rollbackTarget.serving_version,
              boot_id: rollbackTarget.boot_id,
            },
          };
          const rollbackDiskResponse = await api.post(diagnoseURL, {
            data: rollbackDiskRequest,
          });
          expect(rollbackDiskResponse.status()).toBe(200);
          const rollbackDisk = DiagnosisSchema.parse(await rollbackDiskResponse.json());
          expect(rollbackDisk.disk?.relation).toBe("route_divergent");

          const rollbackHistory = (await (
            await api.get("/api/v1/config/history")
          ).json()) as { entries: { id: string; apply_id: string }[] };
          const rollbackRestore = rollbackHistory.entries.find(
            (row) => row.apply_id === fixedWithCacheApply.apply_id,
          );
          if (!rollbackRestore)
            throw new Error("Managed rollback history did not retain the corrected route");
          await page.goto(`${adminURL}/operations/diagnose`);
          await selectDiagnostic(page, "disk");
          await page.getByLabel("Host (with port when not 80/443)").fill(scope.host);
          await page.getByLabel("Path (no query)").fill(rollbackDiskRequest.path);
          await page
            .getByLabel("Expected serving_version (optional)")
            .fill(String(rollbackTarget.serving_version));
          await page
            .getByLabel("Expected boot_id (optional)")
            .fill(String(rollbackTarget.boot_id));
          const consoleRollbackDiskResponse = page.waitForResponse((response) =>
            response.url().endsWith(diagnoseURL) &&
            response.request().postDataJSON().question === "disk",
          );
          await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
          const consoleRollbackDisk = await consoleRollbackDiskResponse;
          expect(consoleRollbackDisk.status()).toBe(200);
          expect(DiagnosisSchema.parse(await consoleRollbackDisk.json()).disk).toEqual(
            rollbackDisk.disk,
          );
          await page
            .getByRole("button", { name: "Review retained rollback revisions" })
            .press("Enter");
          const rollbackRow = page
            .getByRole("row")
            .filter({ hasText: rollbackRestore.id });
          const boundPreviewResponse = page.waitForResponse((response) =>
            response.url().includes(
              `/api/v1/config/history/${rollbackRestore.id}/diff?`,
            ),
          );
          await rollbackRow
            .getByRole("button", { name: "Rollback", exact: true })
            .press("Enter");
          const boundPreview = await boundPreviewResponse;
          expect(boundPreview.status()).toBe(200);
          const boundPreviewURL = new URL(boundPreview.url());
          expect(boundPreviewURL.searchParams.get("diagnosis_serving_version")).toBe(
            String(rollbackTarget.serving_version),
          );
          expect(boundPreviewURL.searchParams.get("diagnosis_boot_id")).toBe(
            String(rollbackTarget.boot_id),
          );
          expect(boundPreviewURL.searchParams.get("diagnosis_generation")).toBe(
            String(rollbackDisk.target.generation),
          );
          expect(boundPreviewURL.searchParams.get("diagnosis_authority")).toBe("managed");
          const boundPreviewBody = (await boundPreview.json()) as { base_version: string };
          expect(boundPreviewBody.base_version).not.toBe("");
          const discardResponse = await api.post("/api/config/pending-restart/discard");
          expect(discardResponse.status()).toBe(200);
          await expect.poll(async () => (await status()).pending_restart.pending).toBe(false);
          expect((await status()).serving_version).toBe(rollbackTarget.serving_version);
          await page.reload();
          const refreshedRollbackRow = page
            .getByRole("row")
            .filter({ hasText: rollbackRestore.id });
          await expect(refreshedRollbackRow).toBeVisible();
          const refreshedPreviewResponse = page.waitForResponse((response) =>
            response.url().includes(
              `/api/v1/config/history/${rollbackRestore.id}/diff?`,
            ),
          );
          await refreshedRollbackRow
            .getByRole("button", { name: "Rollback", exact: true })
            .press("Enter");
          const refreshedPreview = await refreshedPreviewResponse;
          expect(refreshedPreview.status()).toBe(200);
          const refreshedPreviewBody = (await refreshedPreview.json()) as {
            base_version: string;
          };
          expect(refreshedPreviewBody.base_version).not.toBe("");
          const boundRollbackDialog = page.getByRole("dialog");
          const reviewedPreviewResponse = page.waitForResponse((response) => {
            const url = new URL(response.url());
            return (
              url.pathname.endsWith(
                `/api/v1/config/history/${rollbackRestore.id}/diff`,
              ) && url.searchParams.has("diagnosis_base_version")
            );
          });
          const boundRollbackResponse = page.waitForResponse((response) =>
            response.url().endsWith("/api/v1/config/rollback"),
          );
          await boundRollbackDialog
            .getByRole("button", { name: "Roll back", exact: true })
            .press("Enter");
          const reviewedPreview = await reviewedPreviewResponse;
          expect(reviewedPreview.status()).toBe(200);
          expect(
            new URL(reviewedPreview.url()).searchParams.get("diagnosis_base_version"),
          ).toBe(refreshedPreviewBody.base_version);
          const boundRollback = await boundRollbackResponse;
          const boundRollbackText = await boundRollback.text();
          expect(boundRollback.status(), boundRollbackText).toBe(200);
          const boundRollbackBody = JSON.parse(boundRollbackText) as {
            apply_id?: string;
            terminal?: boolean;
            outcome?: string;
          };
          expect(boundRollbackBody.apply_id).toBeTruthy();
          expect(boundRollback.request().postDataJSON()).toMatchObject({
            id: rollbackRestore.id,
            base_version: refreshedPreviewBody.base_version,
            diagnosis_review: {
              serving_version: rollbackTarget.serving_version,
              boot_id: rollbackTarget.boot_id,
              generation: rollbackDisk.target.generation,
              authority: "managed",
            },
          });
          await expect
            .poll(async () => {
              const receipt = await api.get(
                `/api/v1/config/applies/${boundRollbackBody.apply_id}`,
              );
              if (!receipt.ok()) return null;
              return receipt.json();
            })
            .toMatchObject({
              apply_id: boundRollbackBody.apply_id,
              terminal: true,
            });
          const terminalRollbackReceipt = await (
            await api.get(`/api/v1/config/applies/${boundRollbackBody.apply_id}`)
          ).json();
          expect(terminalRollbackReceipt).toMatchObject({
            apply_id: boundRollbackBody.apply_id,
            terminal: true,
            outcome: "applied_live",
          });
          expect(boundRollbackBody.terminal).toBe(true);

          const recoveredTarget = await status();
          const recoveredDiskRequest = {
            ...rollbackDiskRequest,
            target: {
              serving_version: recoveredTarget.serving_version,
              boot_id: recoveredTarget.boot_id,
            },
          };
          const recoveredDiskResponse = await api.post(diagnoseURL, {
            data: recoveredDiskRequest,
          });
          expect(recoveredDiskResponse.status()).toBe(200);
          const recoveredDisk = DiagnosisSchema.parse(await recoveredDiskResponse.json());
          expect(recoveredDisk).toMatchObject({
            code: "route.selection_observed",
            disk: { relation: "route_equivalent", config_authority: "managed" },
          });
          const recoveredByCLI = cli(
            "diagnose",
            "--question",
            "disk",
            "--host",
            scope.host,
            "--path",
            rollbackDiskRequest.path,
            "--target-version",
            String(recoveredTarget.serving_version),
            "--target-boot",
            String(recoveredTarget.boot_id),
          ) as { diagnosis: Diagnosis };
          expect(recoveredByCLI.diagnosis.disk).toEqual(recoveredDisk.disk);
        } else {
          const fixed = await readFile(
            resolve(root, "examples/ask-jul-baseline/fixed.toml"),
            "utf8",
          );
          const publishFile = async (content: string, previous: Record<string, unknown>) => {
            await writeFile(configPath, source(content), { mode: 0o600 });
            if (!server?.kill("SIGHUP"))
              throw new Error("Could not signal the owner-operated reload");
            await expect
              .poll(async () => (await status()).serving_version)
              .not.toBe(previous.serving_version);
            expect((await status()).boot_id).toBe(previous.boot_id);
          };

          const unpublishedRequest = {
            question: "disk",
            method: "GET",
            host: scope.host,
            path: scope.path,
          };
          await page.goto(`${adminURL}/operations/diagnose`);
          await selectDiagnostic(page, "disk");
          await page.getByLabel("Host (with port when not 80/443)").fill(scope.host);
          await page.getByLabel("Path (no query)").fill(scope.path);
          const unpublishedConsoleResponse = page.waitForResponse((response) =>
            response.url().endsWith(diagnoseURL) &&
            response.request().postDataJSON().question === "disk",
          );
          await writeFile(configPath, source(fixed), { mode: 0o600 });
          const consoleDiagnose = page
            .getByRole("button", { name: "Diagnose", exact: true })
            .press("Enter");
          const [unpublishedResponse, unpublishedConsole] = await Promise.all([
            api.post(diagnoseURL, { data: unpublishedRequest }),
            unpublishedConsoleResponse,
          ]);
          await consoleDiagnose;
          expect(unpublishedResponse.status()).toBe(200);
          const unpublishedFinding = DiagnosisSchema.parse(await unpublishedResponse.json());
          expect(unpublishedFinding).toMatchObject({
            code: "config.file_active_divergence",
            conclusion: "observed",
            disk: {
              relation: "route_divergent",
              config_authority: "file_owned",
              source: "configuration_source",
            },
          });
          expect(unpublishedConsole.status()).toBe(200);
          expect(DiagnosisSchema.parse(await unpublishedConsole.json()).disk).toEqual(
            unpublishedFinding.disk,
          );
          await expect(
            page.getByRole("button", { name: "Review retained rollback revisions" }),
          ).toHaveCount(0);
          await expect(
            page.getByRole("region", { name: "Configured source comparison" }),
          ).toContainText("route_divergent");

          await publishFile(fixed, before);
          const fileOwnedTarget = await status();
          const diskRequest = {
            question: "disk",
            method: "GET",
            host: scope.host,
            path: scope.path,
            target: {
              serving_version: fileOwnedTarget.serving_version,
              boot_id: fileOwnedTarget.boot_id,
            },
          };
          const diskResponse = await api.post(diagnoseURL, { data: diskRequest });
          expect(diskResponse.status()).toBe(200);
          const diskFinding = DiagnosisSchema.parse(await diskResponse.json());
          expect(diskFinding).toMatchObject({
            code: "route.selection_observed",
            conclusion: "observed",
            disk: {
              relation: "route_equivalent",
              config_authority: "file_owned",
              source: "configuration_source",
            },
          });
          const cliDisk = cli(
            "diagnose",
            "--question",
            "disk",
            "--host",
            scope.host,
            "--path",
            scope.path,
            "--target-version",
            String(fileOwnedTarget.serving_version),
            "--target-boot",
            String(fileOwnedTarget.boot_id),
          ) as { diagnosis: Diagnosis };
          expect(cliDisk.diagnosis.code).toBe(diskFinding.code);
          expect(cliDisk.diagnosis.disk).toEqual(diskFinding.disk);
          await page.goto(`${adminURL}/operations/diagnose`);
          await selectDiagnostic(page, "disk");
          await page.getByLabel("Host (with port when not 80/443)").fill(scope.host);
          await page.getByLabel("Path (no query)").fill(scope.path);
          await page
            .getByLabel("Expected serving_version (optional)")
            .fill(String(fileOwnedTarget.serving_version));
          await page
            .getByLabel("Expected boot_id (optional)")
            .fill(String(fileOwnedTarget.boot_id));
          const consoleDiskResponse = page.waitForResponse((response) =>
            response.url().endsWith(diagnoseURL) &&
            response.request().postDataJSON().question === "disk",
          );
          await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
          const consoleDisk = await consoleDiskResponse;
          expect(consoleDisk.status()).toBe(200);
          expect(consoleDisk.request().postDataJSON()).toEqual(diskRequest);
          expect(DiagnosisSchema.parse(await consoleDisk.json()).disk).toEqual(diskFinding.disk);
          await expect(
            page.getByRole("button", { name: "Review retained rollback revisions" }),
          ).toHaveCount(0);
          await expect(
            page.getByRole("region", { name: "Configured source comparison" }),
          ).toContainText("route_equivalent");

          await explain("API-EXPECTED", 18083);
          const current = await status();
          const unavailableID = `rl_${String(current.boot_id)}_999999999`;
          await checkReload(
            page,
            api,
            cli,
            unavailableID,
            "evidence.observation_unavailable",
            "unknown",
            {
              receipt_available: false,
              current_authority: "file_owned",
            },
            String(current.serving_version),
          );
          await expect(page.getByRole("article", { name: "Diagnosis finding" })).toContainText(
            "file_owned",
          );
          await writeFile(configPath, source(base), { mode: 0o600 });
          const recoveryRequest = {
            question: "disk",
            method: "GET",
            host: scope.host,
            path: scope.path,
          };
          const recoveryResponse = await api.post(diagnoseURL, {
            data: recoveryRequest,
          });
          expect(recoveryResponse.status()).toBe(200);
          const recoveryFinding = DiagnosisSchema.parse(await recoveryResponse.json());
          expect(recoveryFinding.disk).toMatchObject({
            relation: "route_divergent",
            config_authority: "file_owned",
          });
          const recoveryByCLI = cli(
            "diagnose",
            "--question",
            "disk",
            "--host",
            scope.host,
            "--path",
            scope.path,
            "--target-version",
            String(current.serving_version),
            "--target-boot",
            String(current.boot_id),
          ) as { diagnosis: Diagnosis };
          expect(recoveryByCLI.diagnosis.disk).toEqual(recoveryFinding.disk);

          await publishFile(base, current);
          const recoveredFileTarget = await status();
          const recoveredFileResponse = await api.post(diagnoseURL, {
            data: {
              ...recoveryRequest,
              target: {
                serving_version: recoveredFileTarget.serving_version,
                boot_id: recoveredFileTarget.boot_id,
              },
            },
          });
          expect(recoveredFileResponse.status()).toBe(200);
          expect(DiagnosisSchema.parse(await recoveredFileResponse.json()).disk).toMatchObject({
            relation: "route_equivalent",
            config_authority: "file_owned",
          });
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

test("native selective reviews preserve their authority and scope", async ({ page }, testInfo) => {
  test.setTimeout(240_000);
  page.setDefaultTimeout(10_000);
  const root = resolve(import.meta.dirname, "../../../..");
  const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-target-review-"));
  const binary = resolve(process.env.JUL_S1_CONSOLE_BIN ?? resolve(dir, "jul"));
  const lean = resolve(dir, "jul-lean");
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
    FIXTURE_ROLLBACK_TOKEN: randomUUID(),
  };
  const origins: (ReturnType<typeof createServer> | ReturnType<typeof createTLSServer>)[] = [];
  let originRequests = 0;
  let destinationReady = true;
  let oldProbeStatus = 404;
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
    if (!process.env.JUL_S1_CONSOLE_BIN) {
      execFileSync("go", ["build", "-tags", "console", "-o", binary, "./cmd/jul"], {
        cwd: root,
        env,
        timeout: 120_000,
        stdio: "pipe",
      });
    }
    if (!process.env.JUL_SELECTIVE_LEAN_BIN) {
      execFileSync("go", ["build", "-o", lean, "./cmd/jul"], {
        cwd: root,
        env,
        timeout: 120_000,
        stdio: "pipe",
      });
    }
    for (const [port, marker] of [
      [18082, "WRONG-ORIGIN"],
      [18083, "INTENDED-POOL"],
    ] as const) {
      const origin = createServer((req, res) => {
        if (req.url === "/old-ready" || req.url === "/new-ready") {
          const ready =
            req.url === "/new-ready" &&
            req.headers.host === "health.fixture" &&
            req.headers["x-fixture-probe"] === "scheduled";
          res.statusCode = ready ? 202 : req.url === "/old-ready" ? oldProbeStatus : 404;
          res.end();
          return;
        }
        if (req.url === "/ready") {
          res.statusCode = destinationReady ? 200 : 503;
          res.end("READY");
          return;
        }
        originRequests++;
        res.end(marker);
      });
      await new Promise<void>((ok, fail) => {
        origin.once("error", fail);
        origin.listen(port, "127.0.0.1", ok);
      });
      origins.push(origin);
    }
    const tlsName = "backend.fixture";
    const makeCertificate = (id: string) => {
      const cert = resolve(dir, `${id}.pem`);
      const key = resolve(dir, `${id}.key`);
      execFileSync("openssl", [
        "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes",
        "-keyout", key, "-out", cert, "-days", "1", "-subj", `/CN=${tlsName}`,
        "-addext", `subjectAltName=DNS:${tlsName}`,
      ], { timeout: 10_000, stdio: "pipe" });
      return { cert, key };
    };
    const { cert: tlsCert, key: tlsKey } = makeCertificate("origin");
    const rotatedTrust = await readFile(makeCertificate("rotated").cert);
    let tlsConnections = 0;
    const tlsOrigin = createTLSServer({ cert: await readFile(tlsCert), key: await readFile(tlsKey) }, (req, res) => {
      originRequests++;
      res.end(`VERIFIED:${req.socket instanceof TLSSocket ? req.socket.servername : ""}`);
    });
    tlsOrigin.on("connection", () => { tlsConnections++; });
    await new Promise<void>((ok, fail) => {
      tlsOrigin.once("error", fail);
      tlsOrigin.listen(0, "127.0.0.1", ok);
    });
    origins.push(tlsOrigin);
    const socket = tlsOrigin.address();
    if (!socket || typeof socket === "string") throw new Error("Missing TLS fixture address");
    const tlsMember = `127.0.0.1:${socket.port}`;
    const tlsControlOrigin = createTLSServer({ cert: await readFile(tlsCert), key: await readFile(tlsKey) }, (req, res) => {
      res.end(req.url === "/tls-ready" ? "READY" : `VERIFIED:${req.socket instanceof TLSSocket ? req.socket.servername : ""}`);
    });
    await new Promise<void>((ok, fail) => {
      tlsControlOrigin.once("error", fail);
      tlsControlOrigin.listen(0, "127.0.0.1", ok);
    });
    origins.push(tlsControlOrigin);
    const controlSocket = tlsControlOrigin.address();
    if (!controlSocket || typeof controlSocket === "string") throw new Error("Missing control TLS fixture address");
    const controlMember = `127.0.0.1:${controlSocket.port}`;
    const base = await readFile(resolve(root, "examples/ask-jul-baseline/fixed.toml"), "utf8");
    const overlayTemplate = await readFile(
      resolve(root, "examples/ask-jul-baseline/diagnose/lab-overlay.toml.in"),
      "utf8",
    );
    const adminURL = "http://127.0.0.1:18090";
    await page.addInitScript((value) => sessionStorage.setItem("jul_admin_token", value), token);
    for (const mode of ["file_owned", "managed"]) {
      const lab = await mkdtemp(resolve(dir, `${mode}-`));
      const controlCA = resolve(lab, "control-ca.pem");
      const probeCA = resolve(lab, "probe-ca.pem");
      await writeFile(controlCA, await readFile(tlsCert));
      await writeFile(probeCA, await readFile(tlsCert));
      const overlay = overlayTemplate
        .replaceAll("@LAB@", lab)
        .replace(
          "[admin]\n",
          `[admin]\nconsole = true\nhistory_dir = ${JSON.stringify(resolve(lab, "history"))}\n`,
        );
      const source =
        base
          .replace('config_authority = "file_owned"', `config_authority = "${mode}"`)
          .replace(
            "[[servers]]",
            `${overlay}
[[admin.rbac.roles]]
name = "fixture_recovery"
permissions = ["status:read", "history:rollback", "config:raw"]

[[admin.rbac.principals]]
name = "fixture-rollback"
role = "fixture_recovery"
token = "\${env:FIXTURE_ROLLBACK_TOKEN}"

[[upstreams]]
name = "apipool"
servers = ["127.0.0.1:18083"]
[upstreams.health_check]
enabled = true
type = "http"
path = "/ready"
interval = "1s"
timeout = "500ms"
healthy_threshold = 1
unhealthy_threshold = 1

[[upstreams]]
name = "healthpool"
servers = ["127.0.0.1:18082"]
[upstreams.health_check]
enabled = true
type = "http"
path = "/old-ready"
host = "health.fixture"
headers = { X-Fixture-Probe = "scheduled" }
interval = "750ms"
timeout = "300ms"
healthy_threshold = 3
unhealthy_threshold = 2
expect_status = [202]

[[upstreams]]
name = "tlscontrol"
servers = ["${controlMember}"]
[upstreams.backend_tls]
server_name = "${tlsName}"
ca_mode = "file_only"
ca_file = ${JSON.stringify(probeCA)}
[upstreams.health_check]
enabled = true
type = "http"
path = "/tls-ready"
interval = "1s"
timeout = "500ms"
healthy_threshold = 1
unhealthy_threshold = 1

[[servers]]`,
          )
          .replace(
            'match = { type = "prefix", path = "/api/" }\n  proxy_pass = "http://127.0.0.1:18083"',
            'match = { type = "prefix", path = "/api/" }\n  route_id = "api-route"\n  proxy_pass = "http://127.0.0.1:18082"',
          ) +
        `
  [[servers.locations]]
  match = { type = "prefix", path = "/control/" }
  route_id = "pool-control"
  proxy_pass = "http://apipool"
  [[servers.locations]]
  match = { type = "exact", path = "/backend-tls/" }
  route_id = "backend-tls-fixture"
  proxy_pass = "https://${tlsMember}"
  [servers.locations.backend_tls]
  server_name = "wrong.fixture"
  ca_mode = "file_only"
  ca_file = ${JSON.stringify(tlsCert)}
  min_version = "1.3"
  [[servers.locations]]
  match = { type = "exact", path = "/backend-tls-control/" }
  route_id = "backend-tls-control"
  proxy_pass = "https://tlscontrol"
  [servers.locations.backend_tls]
  server_name = "${tlsName}"
  ca_mode = "file_only"
  ca_file = ${JSON.stringify(controlCA)}
  [[servers.locations]]
  match = { type = "prefix", path = "/health-fixture/" }
  route_id = "health-fixture"
  proxy_pass = "http://healthpool"
  [[servers.locations]]
  match = { type = "exact", path = "/rate-fixture/" }
  route_id = "rate-fixture"
  return = 204
  [servers.locations.rate_limit]
  enabled = true
  rate = 2
  burst = 2
  key = "ip"
` +
        (mode === "file_owned"
          ? ["docs.fixture", "status.fixture"]
              .map(
                (host) => `
[[servers]]
listen = "127.0.0.1:18081"
server_names = ["${host}"]
  [[servers.locations]]
  match = { type = "prefix", path = "/ready-consumer/" }
  proxy_pass = "http://healthpool"
`,
              )
              .join("")
          : "");
      const configPath = resolve(lab, "server.toml");
      const key = resolve(lab, "version.key");
      execFileSync(binary, ["version-key", "init", "-file", key], { env, stdio: "pipe" });
      const api = await request.newContext({
        baseURL: adminURL,
        extraHTTPHeaders: { Authorization: `Bearer ${token}` },
      });
      const traffic = await request.newContext();
      try {
        const deploy = async (raw: string, reviewedSource?: string) => {
          const toCheck = resolve(lab, "checked-source.toml");
          await writeFile(toCheck, raw, { mode: 0o600 });
          execFileSync(binary, ["check", "-config", toCheck], { env, stdio: "pipe" });
          if (
            reviewedSource !== undefined &&
            (await readFile(configPath, "utf8")) !== reviewedSource
          ) {
            throw new Error(
              "Source owner base moved; review the current source before publication.",
            );
          }
          await stop();
          await writeFile(configPath, raw, { mode: 0o600 });
          const proc = spawn(
            binary,
            ["serve", "-config", configPath, "-effective-version-key-file", key],
            {
              env,
              stdio: "ignore",
            },
          );
          server = proc;
          await expect
            .poll(
              async () => {
                if (proc.exitCode !== null || proc.signalCode !== null)
                  throw new Error("Jul exited before ready");
                try {
                  return (await api.get("/readyz", { timeout: 500 })).status();
                } catch {
                  return 0;
                }
              },
              { timeout: 15_000 },
            )
            .toBe(200);
        };
        const cliTextAs = (credential: string, verb: string, ...args: string[]) =>
          execFileSync(
            process.env.JUL_SELECTIVE_LEAN_BIN ?? lean,
            [verb, "--endpoint", adminURL, "--token-file", "-", "--timeout", "5s", ...args],
            { env, input: credential, timeout: 20_000, encoding: "utf8" },
          );
        const cliText = (verb: string, ...args: string[]) => cliTextAs(token, verb, ...args);
        const cli = (verb: string, ...args: string[]) =>
          JSON.parse(cliText(verb, "--json", ...args)) as Record<string, unknown>;
        const recoveryCLI = (verb: string, ...args: string[]) =>
          JSON.parse(cliTextAs(env.FIXTURE_ROLLBACK_TOKEN, verb, "--json", ...args)) as Record<
            string,
            unknown
          >;
        const status = async () =>
          (await (await api.get("/api/v1/status")).json()) as Record<string, unknown>;
        const currentBase = async () => {
          const response = await api.post("/api/v1/routes/test", {
            data: { method: "GET", host: "127.0.0.1:18081", path: "/api/" },
          });
          expect(response.ok()).toBe(true);
          return ((await response.json()) as { base_version: string }).base_version;
        };
        const sourceDigest = async () =>
          createHash("sha256")
            .update(await readFile(configPath))
            .digest("hex");
        const observationState = async () => {
          const current = await status();
          return {
            base_version: await currentBase(),
            source_digest: await sourceDigest(),
            boot_id: current.boot_id,
            serving_version: current.serving_version,
          };
        };
        const terminalApply = async (response: { json: () => Promise<unknown> }) => {
          const submitted = (await response.json()) as { apply_id: string };
          expect(submitted.apply_id).toBeTruthy();
          let result: { persisted_version?: string; serving_version?: string } | undefined;
          await expect
            .poll(async () => {
              const receipt = await api.get(`/api/config/applies/${submitted.apply_id}`);
              const payload = await receipt.json();
              if (receipt.status() !== 200 || payload.state !== "terminal") return payload.state;
              expect(payload.id).toBe(submitted.apply_id);
              expect(payload.result).toMatchObject({ reload: { outcome: "applied_live" } });
              result = payload.result;
              return payload.state;
            })
            .toBe("terminal");
          expect(await currentBase()).toBe(result?.persisted_version);
          expect((await status()).serving_version).toBe(result?.serving_version);
          return { apply_id: submitted.apply_id, ...result };
        };
        const observe = async (marker: string, responder: string, code: string) => {
          const beforeRequest = await status();
          const requestID = `target-review-${randomUUID()}`;
          const result = await traffic.get("http://127.0.0.1:18081/api/", {
            headers: { "X-Request-ID": requestID },
          });
          expect(result.status()).toBe(200);
          expect(await result.text()).toBe(marker);
          let observed: unknown;
          await expect
            .poll(async () => {
              const response = await api.post("/api/v1/diagnose", {
                data: {
                  host: "127.0.0.1:18081",
                  path: "/api/",
                  request_id: requestID,
                  intended_target: "http://apipool",
                },
              });
              expect(response.status()).toBe(200);
              const finding = (await response.json()) as {
                code: string;
                attribution: string;
                freshness: { state: string };
                target: { boot_id: string; serving_version: string };
                evidence: {
                  fact?: string;
                  responder?: string;
                  selected?: { match?: string; upstream?: string };
                }[];
              };
              if (finding.code !== code) return finding.code;
              observed = finding;
              expect(finding.attribution).toBe("observed");
              expect(finding.freshness.state).toBe("current");
              expect(finding.target).toMatchObject({
                boot_id: beforeRequest.boot_id,
                serving_version: beforeRequest.serving_version,
              });
              expect(finding.evidence).toContainEqual(
                expect.objectContaining({ fact: "responder", responder }),
              );
              expect(finding.evidence).toContainEqual(
                expect.objectContaining({ fact: "outcome", route_id: "api-route" }),
              );
              expect(finding.evidence).toContainEqual(
                expect.objectContaining({
                  selected: expect.objectContaining({
                    match: "/api/",
                    ...(marker === "INTENDED-POOL" ? { upstream: "apipool" } : {}),
                  }),
                }),
              );
              return finding.code;
            })
            .toBe(code);
          expect((await status()).serving_version).toBe(beforeRequest.serving_version);
          return observed;
        };
        const observeControl = async () => {
          const response = await traffic.get("http://127.0.0.1:18081/control/");
          expect(response.status()).toBe(200);
          expect(await response.text()).toBe("INTENDED-POOL");
        };
        oldProbeStatus = 202;
        await deploy(source);
        const baseVersion = await currentBase();
        if (mode === "managed") {
          const adoption = cli(
              "apply",
              "--adopt-external",
              "--base-version",
              baseVersion,
              "--poll-timeout",
              "10s",
          );
          expect(adoption).toMatchObject({ terminal: true });
          expect(["no_change", "applied_live"]).toContain(adoption.outcome);
          expect(await currentBase()).toBe(baseVersion);
        }
        const diagnose = async (data: object) => {
          const response = await api.post("/api/v1/diagnose", { data });
          expect(response.status(), await response.text()).toBe(200);
          return response.json();
        };
        const exercisePropose = async (
          recipe: string,
          expectedReview: { selective: { edit: { after: string } } },
          expectedExport: { patch_operation?: unknown; native_intent?: { route_id: string } },
          diagFlags: string[],
          intentFlags: string[],
          fill: () => Promise<void>,
        ) => {
          const before = await status();
          const history = await (await api.get("/api/v1/config/history?limit=16")).json();
          const raw = await readFile(configPath, "utf8");
          const count = originRequests;
          const accessLog = resolve(lab, "access.log");
          const trafficLog = await readFile(accessLog, "utf8");
          const diagnosisFile = resolve(lab, `${recipe}-diagnosis.json`);
          const reviewFile = resolve(lab, `${recipe}-review.json`);
          const diagnosis = cli("diagnose", ...diagFlags);
          await writeFile(diagnosisFile, JSON.stringify(diagnosis), { mode: 0o600 });
          const args = [
            "--diagnosis-file",
            diagnosisFile,
            "--recipe",
            recipe,
            "--owner-reference",
            "fixture-owner",
            ...intentFlags,
          ];
          const fromCLI = cli("propose", ...args);
          expect(fromCLI).toMatchObject({
            ok: true,
            proposal: {
              base_version: baseVersion,
              state: "reviewed",
              authority: { config_authority: mode },
              selective: { edit: expectedReview.selective.edit },
            },
          });
          await writeFile(reviewFile, JSON.stringify(fromCLI), { mode: 0o600 });
          const exportedCLI = cli(
            "propose",
            "--diagnosis-file",
            diagnosisFile,
            "--review-file",
            reviewFile,
            "--export",
          );
          expect(exportedCLI).toMatchObject({
            ok: true,
            proposal: {
              base_version: baseVersion,
              state: "exported",
              ...(expectedExport.patch_operation
                ? { patch_operation: expectedExport.patch_operation }
                : {
                    native_intent: {
                      route_id: expectedExport.native_intent?.route_id,
                      warning: "entry target or upstream backend configuration changed",
                      retirement_bound: "2s",
                    },
                  }),
            },
          });
          if (expectedExport.patch_operation) {
            expect(exportedCLI.patch).toMatchObject({
              base_version: baseVersion,
              ops: [expectedExport.patch_operation],
              proposal_review: {
                action: "export",
                base_version: baseVersion,
                finding: diagnosis.diagnosis,
                selective: { recipe, review_id: expect.stringMatching(/^prv2_/) },
              },
            });
          }
          if (expectedExport.native_intent) {
            expect(
              cli(
                "propose",
                "--diagnosis-file",
                diagnosisFile,
                "--review-file",
                reviewFile,
                "--native-review",
              ),
            ).toMatchObject({ proposal: { state: "native_reviewed" } });
          }
          const text = cliText("propose", ...args);
          expect(text).toContain(expectedReview.selective.edit.after);
          expect(text).toContain(`Authority: ${mode}`);
          expect(text).toContain("Jul did not apply, stage, or reload configuration.");
          const namedConsumers =
            recipe === "http_health_path" && mode === "file_owned"
              ? ["docs.fixture", "status.fixture"].map((host) => ({
                  listen: "127.0.0.1:18081",
                  server_names: [host],
                  match: "prefix",
                  path: "/ready-consumer/",
                }))
              : [];
          for (const consumer of namedConsumers) {
            expect(text).toContain(`server names: ${consumer.server_names[0]}`);
          }
          if (namedConsumers.length > 0) {
            expect(fromCLI).toMatchObject({
              proposal: {
                selective: {
                  route_consumers: expect.arrayContaining(namedConsumers),
                },
              },
            });
          }
          await page.goto(`${adminURL}/operations/diagnose`);
          await selectDiagnostic(page, "route");
          await fill();
          const diagnoseFromPage = page.waitForResponse(
            (response) =>
              response.url().endsWith("/api/v1/diagnose") &&
              response.request().method() === "POST",
          );
          await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
          expect((await diagnoseFromPage).status()).toBe(200);
          await expect(page.getByRole("article", { name: "Diagnosis finding" })).toBeVisible();
          const openReview = page.getByRole("button", { name: "Review correction", exact: true });
          const owner = page.getByLabel("Operator-confirmed owner or approval reference");
          await owner.fill("fixture-owner");
          if (recipe === "http_health_path") {
            await page.getByLabel("Failed member").selectOption("127.0.0.1:18082");
            await page.getByLabel("Owner-confirmed readiness path").fill("/new-ready");
          } else if (recipe === "route_rate_limit") {
            await page.getByLabel("Owner-confirmed requests per second").fill("1");
          } else if (recipe === "backend_tls_server_name") {
            await page.getByLabel("Confirm the failed backend").selectOption(tlsMember);
            await page.getByLabel("Owner-confirmed backend server name").fill(tlsName);
          }
          const proposalResponse = () =>
            page.waitForResponse(
              (response) =>
                response.url().endsWith("/api/v1/diagnose/proposal") &&
                response.request().method() === "POST",
            );
          const reviewFromPage = proposalResponse();
          await expect(openReview).toBeEnabled();
          await expect(page.getByRole("article", { name: "Diagnosis finding" })).toContainText(
            recipe === "http_health_path" || recipe === "backend_tls_server_name"
              ? "upstream."
              : recipe === "route_rate_limit"
                ? "traffic."
                : "route.",
          );
          await openReview.press("Enter");
          expect((await reviewFromPage).status(), await (await reviewFromPage).text()).toBe(200);
          expect(await (await reviewFromPage).json()).toMatchObject({
            base_version: baseVersion,
            authority: { config_authority: mode },
            selective: { edit: expectedReview.selective.edit },
          });
          for (const consumer of namedConsumers) {
            await expect(
              page.getByText(
                `${consumer.listen} ${consumer.match} ${consumer.path}; server names: ${consumer.server_names[0]}`,
                { exact: true },
              ),
            ).toBeVisible();
          }
          const exportFromPage = proposalResponse();
          await page.getByRole("button", { name: /Revalidate and export/ }).press("Enter");
          expect((await exportFromPage).status(), await (await exportFromPage).text()).toBe(200);
          expect(await (await exportFromPage).json()).toMatchObject(
            expectedExport.patch_operation
              ? { patch_operation: expectedExport.patch_operation }
              : { native_intent: { route_id: expectedExport.native_intent?.route_id } },
          );
          const exported = page.getByLabel(
            expectedExport.native_intent ? "Typed native sharing intent" : "Typed patch export",
          );
          await expect(exported).toBeVisible();
          await page
            .context()
            .grantPermissions(["clipboard-read", "clipboard-write"], { origin: adminURL });
          await page
            .getByRole("button", {
              name: expectedExport.native_intent ? "Copy review intent JSON" : "Copy patch JSON",
            })
            .press("Enter");
          await expect
            .poll(() => page.evaluate(() => navigator.clipboard.readText()))
            .toBe(await exported.textContent());
          await testInfo.attach(`${mode}-${recipe}.txt`, {
            body: `${text}\n${(await exported.textContent()) ?? ""}`,
            contentType: "text/plain",
          });
          const after = await status();
          for (const field of ["boot_id", "serving_version", "persisted_version", "last_apply"]) {
            expect(after[field], field).toEqual(before[field]);
          }
          expect(await readFile(configPath, "utf8")).toBe(raw);
          expect(await (await api.get("/api/v1/config/history?limit=16")).json()).toEqual(history);
          expect(originRequests).toBe(count);
          expect(await readFile(accessLog, "utf8")).toBe(trafficLog);
        };
        const healthScope = { question: "upstream", pool: "healthpool", pool_scheme: "http" };
        const healthObservation = async (ready: boolean) => {
          const serving = await status();
          let observed: unknown;
          await expect
            .poll(
              async () => {
                const f = await diagnose(healthScope);
                const h = f.evidence.find(
                  (e: { member_health?: { backend: string } }) =>
                    e.member_health?.backend === "127.0.0.1:18082",
                )?.member_health;
                if (!h?.probe_policy_bound || h.probe_http_status !== (ready ? 202 : 404))
                  return false;
                if ((ready ? h.probe_direct_passes : h.probe_direct_failures) < (ready ? 3 : 2))
                  return false;
                if (h.eligible !== ready || h.active !== (ready ? "healthy" : "unhealthy"))
                  return false;
                expect(f.target).toMatchObject({
                  boot_id: serving.boot_id,
                  serving_version: serving.serving_version,
                });
                observed = f;
                return true;
              },
              { timeout: 12_000 },
            )
            .toBe(true);
          expect((await status()).serving_version).toBe(serving.serving_version);
          return observed;
        };
        const rateScope = (requestID: string) => ({
          question: "traffic",
          method: "GET",
          host: "127.0.0.1:18081",
          path: "/rate-fixture/",
          request_id: requestID,
        });
        const rateRequest = async (id: string) =>
          traffic.get("http://127.0.0.1:18081/rate-fixture/", {
            headers: { "X-Request-ID": id },
            timeout: 300,
          });
        const rateObservation = async (limited: boolean) => {
          const serving = await status();
          const routes = await api.get("/api/routes");
          expect(routes.status()).toBe(200);
          const inventory = (await routes.json()) as {
            locations: { route_id?: string; rate_limit_detail?: unknown }[];
          }[];
          expect(
            inventory
              .flatMap((server) => server.locations)
              .find((route) => route.route_id === "rate-fixture"),
          ).toMatchObject({
            rate_limit_detail: { enabled: true, key: "ip", rate: limited ? 1 : 2, burst: 2 },
          });
          await new Promise<void>((ok) => setTimeout(ok, 2_100));
          const ids = Array.from({ length: 3 }, () => `rate-observe-${randomUUID()}`);
          const start = performance.now();
          expect((await rateRequest(ids[0]!)).status()).toBe(204);
          expect((await rateRequest(ids[1]!)).status()).toBe(204);
          const spent = performance.now();
          await new Promise<void>((ok) => setTimeout(ok, 650));
          expect((await rateRequest(ids[2]!)).status()).toBe(limited ? 429 : 204);
          expect(performance.now() - start).toBeLessThan(1_000);
          expect(performance.now() - spent).toBeGreaterThanOrEqual(500);
          const decisions: unknown[] = [];
          for (const [i, id] of ids.entries()) {
            await expect
              .poll(async () => {
                const f = await diagnose(rateScope(id));
                if (f.code !== "traffic.decision_observed") return f.code;
                expect(f.target).toMatchObject({
                  boot_id: serving.boot_id,
                  serving_version: serving.serving_version,
                });
                expect(f.evidence).toMatchObject([
                  {
                    route_id: "rate-fixture",
                    traffic_decision: {
                      control: "rate_limit",
                      decision: i === 2 && limited ? "refused" : "allowed",
                      route_policy_bound: true,
                    },
                  },
                ]);
                decisions.push(f);
                return f.code;
              })
              .toBe("traffic.decision_observed");
          }
          expect((await status()).serving_version).toBe(serving.serving_version);
          return { requestId: ids[2]!, decisions };
        };
        const recover = async (
          previous: string,
          published: string,
          edit: { before: string; after: string },
        ) => {
          let receipt: Record<string, unknown> | undefined;
          let preview: Record<string, unknown> | undefined;
          const before = await observationState();
          if (mode === "managed") {
            const history = (await (await api.get("/api/v1/config/history")).json()) as {
              entries: { id: string; candidate_version: string; previous_version: string }[];
            };
            const restore = history.entries.find((entry) =>
              entry.previous_version === baseVersion && entry.candidate_version === before.base_version);
            if (!restore) throw new Error("Missing native recovery history");
            preview = recoveryCLI("diff", "--history-id", restore.id);
            expect(preview).toMatchObject({
              base_version: before.base_version,
              history_id: restore.id,
            });
            expect(preview.modifications).toContainEqual(
              expect.objectContaining({ before: edit.after, after: edit.before }),
            );
            const refused = await api.post("/api/v1/config/rollback", {
              data: { base_version: before.base_version, history_id: restore.id },
              headers: { Authorization: `Bearer ${env.FIXTURE_STATUS_TOKEN}` },
            });
            expect(refused.status()).toBe(403);
            expect(await observationState()).toEqual(before);
            receipt = recoveryCLI(
              "rollback",
              "--history-id",
              restore.id,
              "--base-version",
              before.base_version,
              "--poll-timeout",
              "10s",
            );
            expect(receipt).toMatchObject({ terminal: true, outcome: "applied_live" });
          } else {
            await expect(deploy(previous, previous)).rejects.toThrow("Source owner base moved");
            expect(await observationState()).toEqual(before);
            await deploy(previous, published);
            expect(await readFile(configPath, "utf8")).toBe(previous);
          }
          expect(await currentBase()).toBe(baseVersion);
          return { ...(await observationState()), preview, receipt };
        };
        const deniedObservation = async (scope: object) => {
          const before = await observationState();
          const count = originRequests;
          const trafficLog = await readFile(resolve(lab, "access.log"), "utf8");
          const response = await api.post("/api/v1/diagnose", {
            data: scope,
            headers: { Authorization: `Bearer ${env.FIXTURE_ASK_TOKEN}` },
          });
          expect(response.status()).toBe(403);
          const body = await response.json();
          expect(body).toMatchObject({ error: { code: "forbidden" } });
          expect(body).not.toHaveProperty("evidence");
          expect(await observationState()).toEqual(before);
          expect(originRequests).toBe(count);
          expect(await readFile(resolve(lab, "access.log"), "utf8")).toBe(trafficLog);
          return { outcome: "denied", status: response.status(), ...before };
        };
        const tlsPath = "/backend-tls/";
        const observeTLS = async (healthy: boolean) => {
          const scope = { host: "127.0.0.1:18081", path: tlsPath, request_id: `tls-${randomUUID()}` };
          const current = await status();
          const client = await traffic.get(`http://${scope.host}${tlsPath}`, {
            headers: { "X-Request-ID": scope.request_id },
          });
          expect(client.status()).toBe(healthy ? 200 : 502);
          if (healthy) expect(await client.text()).toBe(`VERIFIED:${tlsName}`);
          const code = healthy ? "route.selection_observed" : "upstream.error_observed";
          let observed: Diagnosis | undefined;
          await expect.poll(async () => {
            observed = DiagnosisSchema.parse(await diagnose(scope));
            return observed.code;
          }).toBe(code);
          if (!observed) throw new Error("Missing TLS diagnosis");
          expect(observed.target).toMatchObject({
            boot_id: current.boot_id, serving_version: current.serving_version,
          });
          expect(observed.evidence).toContainEqual(expect.objectContaining({
            fact: "outcome", route_id: "backend-tls-fixture", attempts_total: 1,
          }));
          expect(observed.evidence.filter((e) => e.fact === "attempt")).toMatchObject([
            { attempt: healthy ? { backend: tlsMember, outcome: "response", status: 200 } :
              { backend: tlsMember, outcome: "upstream_tls_identity", tls_failure: "hostname_mismatch" } },
          ]);
          expect(observed.evidence.filter((e) => e.fact === "responder")).toMatchObject(
            healthy ? [{ responder: tlsMember }] : [],
          );
          return observed;
        };
        const runTLSReview = async () => {
          const original = await readFile(configPath, "utf8");
          const canonical = () => execFileSync(binary, ["fmt", "-config", configPath], { env, encoding: "utf8" });
          const canonicalSource = canonical();
          const expected = canonicalSource.replace("server_name = 'wrong.fixture'", `server_name = '${tlsName}'`);
          expect(expected).not.toBe(canonicalSource);
          await observeControl();
          const finding = await observeTLS(false);
          const beforeReview = await observationState();
          const tlsConnectionsBefore = tlsConnections;
          const recipe = "backend_tls_server_name";
          const selective = { recipe, intent: { owner_reference: "fixture-owner", member: tlsMember, server_name: tlsName } };
          const reviewBody = { action: "review", finding, selective };
          const wrongIdentity = await api.post("/api/v1/diagnose/proposal", {
            data: { ...reviewBody, selective: { recipe, intent: { ...selective.intent, member: "127.0.0.1:18082" } } },
          });
          expect(wrongIdentity.status()).toBe(409);
          expect(await wrongIdentity.json(), await wrongIdentity.text()).toMatchObject({ error: { code: "stale_evidence" } });
          const reviewed = await api.post("/api/v1/diagnose/proposal", { data: reviewBody });
          expect(reviewed.status(), await reviewed.text()).toBe(200);
          const review = await reviewed.json();
          const edit = { resource: "backend-tls-fixture", field: "backend_tls.server_name", before: "wrong.fixture", after: tlsName };
          expect(review.selective).toMatchObject({
            edit, route_consumers: [{ route_id: edit.resource, listen: finding.scope.host, path: tlsPath }],
          });
          expect(review.assessment.diff.explanations).toContainEqual(expect.objectContaining({ code: "tls.backend_trust_changed" }));
          expect(review.assessment.lifecycle.changes).toMatchObject([
            { path: "servers.*.locations.*.backend_tls.server_name", effective: "hot_reload" },
          ]);
          const binding = {
            action: "export", finding, base_version: baseVersion, authority: review.authority,
            selective: { ...selective, review_id: review.selective.review_id },
          };
          const exported = await api.post("/api/v1/diagnose/proposal", { data: binding });
          expect(exported.status(), await exported.text()).toBe(200);
          const exportBody = await exported.json();
          const op = {
            op: "route_set_backend_tls_server_name", listen: finding.scope.host, server_names: [],
            match_type: "exact", path: tlsPath, server_name: tlsName,
          };
          expect(exportBody.patch_operation).toEqual(op);
          const { host, request_id } = finding.scope;
          await exercisePropose(recipe, review, exportBody,
            ["--host", host, "--path", tlsPath, "--request-id", request_id!],
            ["--member", tlsMember, "--server-name", tlsName], async () => {
              await page.getByLabel("Host (with port when not 80/443)").fill(host!);
              await page.getByLabel("Path (no query)").fill(tlsPath);
              await page.getByLabel("Request ID (X-Request-ID)").fill(request_id!);
            });
          const nativePreview = page.waitForResponse((response) =>
            response.url().endsWith("/api/config/patch/preview") && response.request().method() === "POST");
          await page.getByRole("button", { name: "Open native configuration review" }).press("Enter");
          const previewRes = await nativePreview;
          expect(previewRes.status(), await previewRes.text()).toBe(200);
          expect(previewRes.request().postDataJSON()).toMatchObject({
            ops: [op], proposal_review: { action: "export", selective: { recipe } },
          });
          const preview = await previewRes.json();
          const ack = preview.proposal_sharing_acknowledgement;
          expect(ack).toMatch(/^psa1_[0-9a-f]{64}$/);
          const patch = { base_version: baseVersion, ops: [op], proposal_review: binding };
          const candidate = await api.post("/api/config/patch/candidate", { data: patch });
          expect(candidate.status(), await candidate.text()).toBe(200);
          const plan = await candidate.json();
          expect(plan.candidate).toBe(expected);
          expect(await readFile(configPath, "utf8")).toBe(original);
          expect(await observationState()).toEqual(beforeReview);
          expect(tlsConnections).toBe(tlsConnectionsBefore);
          const wrongName = await api.post("/api/config/patch/preview", {
            data: { ...patch, ops: [{ ...op, server_name: "unreviewed.fixture" }] },
          });
          expect(wrongName.status()).toBe(409);
          expect(await wrongName.json()).toMatchObject({ error: { code: "stale_evidence" } });
          const unbound = await api.post("/api/config/patch/preview", {
            data: { base_version: baseVersion, ops: [op] },
          });
          expect(unbound.status()).toBe(400);
          for (const changed of [
            original.replace(/min_version = ["']1\.3["']/, 'min_version = "1.2"'),
            original.replace(`https://${tlsMember}`, "https://127.0.0.1:18082"),
          ]) {
            expect(changed).not.toBe(original);
            await writeFile(configPath, changed);
            try {
              const stale = await api.post("/api/config/patch/preview", { data: patch });
              expect(stale.status()).toBe(409);
              expect(["stale_base_version", "drift_detected"]).toContain((await stale.json()).error.code);
            } finally {
              await writeFile(configPath, original);
            }
          }
          const ca = await readFile(tlsCert);
          await writeFile(tlsCert, rotatedTrust);
          try {
            const staleTrust = await api.post("/api/config/patch/preview", { data: patch });
            expect(staleTrust.status()).toBe(409);
            const refusal = (await staleTrust.json()).error;
            expect(["drift_detected", "stale_evidence"]).toContain(refusal.code);
            if (refusal.code === "stale_evidence") expect(refusal.message).toContain("trust material");
          } finally {
            await writeFile(tlsCert, ca);
          }
          if (mode === "managed") {
            const controlRequest = async () => {
              const response = await traffic.get("http://127.0.0.1:18081/backend-tls-control/");
              expect(response.status()).toBe(200);
              expect(await response.text()).toBe(`VERIFIED:${tlsName}`);
            };
            const probePasses = async () => {
              const finding = DiagnosisSchema.parse(await diagnose({
                question: "upstream", pool: "tlscontrol", pool_scheme: "https",
              }));
              const health = finding.evidence.find((e) => e.member_health?.backend === controlMember)?.member_health;
              return health?.eligible && health.active === "healthy" ? health.probe_direct_passes : 0;
            };
            await expect.poll(probePasses).toBeGreaterThan(0);
            await controlRequest();
            for (const changedCA of [controlCA, probeCA]) {
              const beforePasses = await probePasses();
              await writeFile(changedCA, rotatedTrust);
              try {
                const rejected = await api.post("/api/config/patch/apply", {
                  data: { ...patch, proposal_sharing_acknowledgement: plan.proposal_sharing_acknowledgement },
                  headers: { "Idempotency-Key": randomUUID() },
                });
                expect(rejected.status()).toBe(409);
                expect(await rejected.json()).toMatchObject({
                  ok: false, persisted: true, restored: true,
                  reload: { outcome: "not_applied", failed_phase: "prepare", published: false },
                });
                expect(await observationState()).toEqual(beforeReview);
                expect(await readFile(configPath, "utf8")).toBe(original);
                await controlRequest();
              } finally {
                await writeFile(changedCA, ca);
              }
              await expect.poll(probePasses).toBeGreaterThan(beforePasses + 1);
            }
          }
          const before = await observationState();
          const apply = await api.post("/api/v1/config/patch/apply", {
            data: patch, headers: { "Idempotency-Key": randomUUID() },
          });
          let receipt: Awaited<ReturnType<typeof terminalApply>> | undefined;
          if (mode === "managed") {
            expect(apply.status()).toBe(400);
            expect(await apply.json()).toMatchObject({ error: { details: { field: "proposal_sharing_acknowledgement" } } });
            await page.getByRole("button", { name: "Apply live", exact: true }).click({ force: true });
            const dialog = page.getByRole("dialog", { name: "Apply live?" });
            const confirm = dialog.getByRole("button", { name: "Apply live", exact: true });
            await expect(confirm).toBeDisabled();
            await dialog.getByRole("checkbox", { name: /I acknowledge the audience change/ }).check({ force: true });
            await expect(confirm).toBeEnabled();
            const submitted = page.waitForResponse((response) =>
              response.url().endsWith("/api/config/patch/apply") && response.request().method() === "POST");
            await confirm.click({ force: true });
            const accepted = await submitted;
            expect(accepted.ok(), await accepted.text()).toBe(true);
            expect(accepted.request().postDataJSON()).toMatchObject({
              ops: [op], proposal_sharing_acknowledgement: ack,
            });
            receipt = await terminalApply(accepted);
          } else {
            expect(apply.status()).toBe(409);
            expect(await apply.json()).toMatchObject({ error: { code: "config_authority_read_only" } });
            expect(await observationState()).toEqual(before);
            await deploy(plan.candidate, original);
          }
          expect((await status()).serving_version).not.toBe(before.serving_version);
          const staleTarget = await api.post("/api/config/patch/preview", { data: patch });
          expect(staleTarget.status()).toBe(409);
          expect(await staleTarget.json()).toMatchObject({ error: { code: "stale_evidence" } });
          const verified = await observeTLS(true);
          await observeControl();
          const recovery = await recover(original, plan.candidate, edit);
          const recovered = await observeTLS(false);
          await observeControl();

          // Review binds the operator's intent, not the correctness of that name.
          const incorrectName = "incorrect.fixture";
          const incorrectIntent = { ...selective, intent: { ...selective.intent, server_name: incorrectName } };
          const incorrectReview = await api.post("/api/v1/diagnose/proposal", {
            data: { action: "review", finding: recovered, selective: incorrectIntent },
          });
          expect(incorrectReview.ok(), await incorrectReview.text()).toBe(true);
          const incorrect = await incorrectReview.json();
          const incorrectPatch = {
            base_version: baseVersion,
            ops: [{ ...op, server_name: incorrectName }],
            proposal_review: {
              action: "export", finding: recovered, base_version: baseVersion, authority: incorrect.authority,
              selective: { ...incorrectIntent, review_id: incorrect.selective.review_id },
            },
          };
          const incorrectCandidate = await api.post("/api/config/patch/candidate", { data: incorrectPatch });
          expect(incorrectCandidate.ok(), await incorrectCandidate.text()).toBe(true);
          const incorrectPlan = await incorrectCandidate.json();
          expect(incorrectPlan.candidate).toBe(expected.replace(`'${tlsName}'`, `'${incorrectName}'`));
          if (mode === "managed") {
            const accepted = await api.post("/api/v1/config/patch/apply", {
              data: { ...incorrectPatch, proposal_sharing_acknowledgement: incorrectPlan.proposal_sharing_acknowledgement },
              headers: { "Idempotency-Key": randomUUID() },
            });
            expect(accepted.ok(), await accepted.text()).toBe(true);
            await terminalApply(accepted);
          } else {
            await deploy(incorrectPlan.candidate, original);
          }
          const refusedByTLS = await observeTLS(false);
          await observeControl();
          await recover(original, incorrectPlan.candidate, { ...edit, after: incorrectName });
          await testInfo.attach(`${mode}-${recipe}-lifecycle.json`, {
            body: JSON.stringify({ edit, before, finding, receipt, verified, recovery, recovered, refusedByTLS }, null, 2),
            contentType: "application/json",
          });
        };
        await runTLSReview();
        // Start the health recipe's decisive failure streak in the serving
        // generation, not in a pool reused by an earlier TLS publication.
        await healthObservation(true);
        oldProbeStatus = 404;
        for (const [recipe, intent, edit, patchOp] of [
          [
            "http_health_path",
            { member: "127.0.0.1:18082", readiness_path: "/new-ready" },
            {
              resource: "healthpool",
              field: "health_check.path",
              before: "/old-ready",
              after: "/new-ready",
            },
            {
              op: "upstream_set_health_check",
              upstream: "healthpool",
              health_check: {
                enabled: true,
                type: "http",
                path: "/new-ready",
                host: "health.fixture",
                interval: "750ms",
                timeout: "300ms",
                healthy_threshold: 3,
                unhealthy_threshold: 2,
                expect_status: [202],
              },
            },
          ],
          [
            "route_rate_limit",
            { rate: 1 },
            { resource: "rate-fixture", field: "rate_limit.rate", before: "2/s", after: "1/s" },
            {
              op: "route_set_rate_limit",
              listen: "127.0.0.1:18081",
              server_names: [],
              match_type: "exact",
              path: "/rate-fixture/",
              rate_limit: { enabled: true, rate: 1, burst: 2, key: "ip" },
            },
          ],
        ] as const) {
          const isHealth = recipe === "http_health_path";
          const baselineRate = isHealth ? undefined : await rateObservation(false);
          const requestScope = rateScope(baselineRate?.requestId ?? "");
          const exactFinding = isHealth
            ? await healthObservation(false)
            : await diagnose(requestScope);
          const sourceBefore = await readFile(configPath, "utf8");
          await observeControl();
          const selective = { recipe, intent: { ...intent, owner_reference: "fixture-owner" } };
          const reviewResponse = await api.post("/api/v1/diagnose/proposal", {
            data: { action: "review", finding: exactFinding, selective },
          });
          expect(reviewResponse.status(), await reviewResponse.text()).toBe(200);
          const review = await reviewResponse.json();
          expect(review).toMatchObject({
            base_version: baseVersion,
            authority: { config_authority: mode },
            state: "reviewed",
            selective: { edit },
          });
          if (isHealth && mode === "file_owned") {
            expect(review.selective.route_consumers).toEqual(
              expect.arrayContaining(
                ["docs.fixture", "status.fixture"].map((host) => ({
                  listen: "127.0.0.1:18081",
                  server_names: [host],
                  match: "prefix",
                  path: "/ready-consumer/",
                })),
              ),
            );
          }
          expect(review).not.toHaveProperty("patch_operation");
          const exportResponse = await api.post("/api/v1/diagnose/proposal", {
            data: {
              action: "export",
              finding: exactFinding,
              base_version: baseVersion,
              authority: review.authority,
              selective: { ...selective, review_id: review.selective.review_id },
            },
          });
          expect(exportResponse.status(), await exportResponse.text()).toBe(200);
          const exported = await exportResponse.json();
          expect(exported.patch_operation).toEqual(patchOp);
          await exercisePropose(
            recipe,
            review,
            exported,
            isHealth
              ? ["--question", "upstream", "--pool", "healthpool"]
              : [
                  "--question",
                  "traffic",
                  "--host",
                  requestScope.host,
                  "--path",
                  requestScope.path,
                  "--request-id",
                  requestScope.request_id,
                ],
            isHealth
              ? ["--member", "127.0.0.1:18082", "--readiness-path", "/new-ready"]
              : ["--rate", "1"],
            async () => {
              if (isHealth) {
                await selectDiagnostic(page, "upstream");
                await page.getByLabel("Upstream pool", { exact: true }).fill("healthpool");
              } else {
                await selectDiagnostic(page, "traffic");
                await page.getByLabel("Host (with port when not 80/443)").fill(requestScope.host);
                await page.getByLabel("Path (no query)").fill(requestScope.path);
                await page.getByLabel("Request ID (X-Request-ID)").fill(requestScope.request_id);
              }
            },
          );
          const previewFromPage = page.waitForResponse(
            (response) =>
              response.url().endsWith("/api/config/patch/preview") &&
              response.request().method() === "POST",
          );
          const candidateFromPage = page.waitForResponse(
            (response) =>
              response.url().endsWith("/api/config/patch/candidate") &&
              response.request().method() === "POST",
          );
          await page
            .getByRole("button", { name: "Open native configuration review" })
            .press("Enter");
          const consolePlan = await previewFromPage;
          expect(consolePlan.status(), await consolePlan.text()).toBe(200);
          expect(consolePlan.request().postDataJSON()).toMatchObject({
            base_version: baseVersion,
            ops: [patchOp],
            proposal_review: { action: "export", selective: { recipe } },
          });
          expect(await consolePlan.json()).toMatchObject({
            diff: { modifications: review.assessment.diff.modifications },
          });
          await expect(page).toHaveURL(/\/config$/);
          const patch = {
            base_version: baseVersion,
            ops: [exported.patch_operation],
            proposal_review: {
              action: "export",
              finding: exactFinding,
              base_version: baseVersion,
              authority: review.authority,
              selective: { ...selective, review_id: review.selective.review_id },
            },
          };
          const candidate = await candidateFromPage;
          expect(candidate.status(), await candidate.text()).toBe(200);
          expect(candidate.request().postDataJSON()).toMatchObject({
            base_version: baseVersion,
            ops: [patchOp],
            proposal_review: { action: "export", selective: { recipe } },
          });
          const plan = await candidate.json();
          expect(plan).toMatchObject({
            valid: true,
            base_version: baseVersion,
            lifecycle: { can_apply_hot: true },
          });
          expect(plan.diff.modifications).toEqual(review.assessment.diff.modifications);
          expect(await currentBase()).toBe(baseVersion);
          if (isHealth) {
            const refused = await api.post("/api/config/patch/candidate", {
              data: {
                ...patch,
                ops: [{ ...patchOp, health_check: { ...patchOp.health_check, timeout: "1s" } }],
              },
            });
            expect(refused.status()).toBe(409);
            expect(await refused.json()).toMatchObject({ error: { code: "stale_evidence" } });
            expect(await readFile(configPath, "utf8")).toBe(sourceBefore);
          }
          const servingBefore = await status();
          const apply = await api.post("/api/config/patch/apply", { data: patch });
          let receipt: Awaited<ReturnType<typeof terminalApply>> | undefined;
          if (mode === "managed") {
            expect(apply.ok(), await apply.text()).toBe(true);
            receipt = await terminalApply(apply);
          } else {
            expect(apply.status()).toBe(409);
            expect((await apply.json()).error.code).toBe("config_authority_read_only");
            await deploy(plan.candidate, sourceBefore);
            expect(await readFile(configPath, "utf8")).toBe(plan.candidate);
          }
          expect((await status()).serving_version).not.toBe(servingBefore.serving_version);
          expect(await currentBase()).not.toBe(baseVersion);
          const stale = await api.post("/api/config/patch/preview", { data: patch });
          expect(stale.status()).toBe(409);
          expect((await stale.json()).error.code).toBe("stale_evidence");
          const published = await observationState();
          const denial = await deniedObservation(isHealth ? healthScope : requestScope);
          const verified = isHealth ? await healthObservation(true) : await rateObservation(true);
          await observeControl();
          const recovery = await recover(sourceBefore, plan.candidate, edit);
          const recovered = isHealth
            ? await healthObservation(false)
            : await rateObservation(false);
          if (isHealth) {
            const wrongMember = await api.post("/api/v1/diagnose/proposal", {
              data: {
                action: "review",
                finding: recovered,
                selective: {
                  ...selective,
                  intent: { ...selective.intent, member: "127.0.0.1:18083" },
                },
              },
            });
            expect(wrongMember.status()).toBe(409);
            expect(await wrongMember.json()).toMatchObject({ error: { code: "stale_evidence" } });
            const response = await api.post("/api/v1/diagnose/proposal", {
              data: { action: "review", finding: recovered, selective },
            });
            expect(response.status(), await response.text()).toBe(200);
            const newReview = await response.json();
            const newBinding = {
              action: "export",
              finding: recovered,
              base_version: baseVersion,
              authority: newReview.authority,
              selective: { ...selective, review_id: newReview.selective.review_id },
            };
            oldProbeStatus = 503;
            try {
              await expect
                .poll(async () => {
                  const f = await diagnose(healthScope);
                  return f.evidence.find(
                    (e: { member_health?: { backend: string } }) =>
                      e.member_health?.backend === "127.0.0.1:18082",
                  )?.member_health?.probe_http_status;
                })
                .toBe(503);
              const rejected = await api.post("/api/config/patch/candidate", {
                data: { ...patch, proposal_review: newBinding },
              });
              expect(rejected.status()).toBe(409);
              expect(await rejected.json()).toMatchObject({ error: { code: "stale_evidence" } });
              expect(await currentBase()).toBe(baseVersion);
              expect(await readFile(configPath, "utf8")).toBe(sourceBefore);
            } finally {
              oldProbeStatus = 404;
            }
          }
          await observeControl();
          await testInfo.attach(`${mode}-${recipe}-verification.json`, {
            body: JSON.stringify(
              {
                edit,
                base_version: baseVersion,
                pre_change: baselineRate ?? exactFinding,
                published,
                receipt,
                denial,
                verified,
                recovery,
                recovered,
              },
              null,
              2,
            ),
            contentType: "application/json",
          });
        }
        const finding = await observe(
          "WRONG-ORIGIN",
          "127.0.0.1:18082",
          "route.unexpected_selection",
        );
        await expect
          .poll(
            async () => {
              const response = await api.post("/api/v1/diagnose", {
                data: { question: "upstream", pool: "apipool", pool_scheme: "http" },
              });
              expect(response.status()).toBe(200);
              const finding = (await response.json()) as {
                code: string;
                freshness: { state: string };
                evidence: { member_health?: { eligible: boolean } }[];
              };
              if (finding.code === "upstream.eligible") {
                expect(finding.freshness.state).toBe("current");
                expect(finding.evidence.some((item) => item.member_health?.eligible)).toBe(true);
              }
              return finding.code;
            },
            { timeout: 15_000 },
          )
          .toBe("upstream.eligible");
        await observeControl();
        const before = await status();
        const sourceBeforeRoute = await readFile(configPath, "utf8");
        const historyBefore = await (await api.get("/api/v1/config/history?limit=16")).json();
        const requestsBeforeReview = originRequests;
        const selective = {
          recipe: "route_target",
          intent: { pool: "apipool", owner_reference: "fixture-owner" },
        };
        const propose = (action: string, binding = {}) =>
          api.post("/api/v1/diagnose/proposal", {
            data: { action, finding, selective, ...binding },
          });
        const reviewResponse = await propose("review");
        if (!reviewResponse.ok()) {
          const native = await api.post("/api/config/patch/preview", {
            data: {
              base_version: baseVersion,
              ops: [
                {
                  op: "route_set_target",
                  listen: "127.0.0.1:18081",
                  server_names: [],
                  match_type: "prefix",
                  path: "/api/",
                  target: "http://apipool",
                },
              ],
            },
          });
          throw new Error(
            `Proposal review: ${await reviewResponse.text()}; native preview: ${await native.text()}`,
          );
        }
        expect(reviewResponse.status(), await reviewResponse.text()).toBe(200);
        const review = await reviewResponse.json();
        expect(review).toMatchObject({
          schema: "jul.selective-proposal.v1",
          state: "reviewed",
          base_version: baseVersion,
          selective: {
            edit: {
              resource: "api-route",
              field: "proxy_pass",
              before: "http://127.0.0.1:18082",
              after: "http://apipool",
            },
          },
        });
        expect(review.operation ?? review.patch_operation ?? review.native_intent).toBeUndefined();
        const binding = {
          base_version: baseVersion,
          authority: review.authority,
          selective: { ...selective, review_id: review.selective.review_id },
        };
        const exportResponse = await propose("export", binding);
        expect(exportResponse.status(), await exportResponse.text()).toBe(200);
        const exported = await exportResponse.json();
        expect(exported.native_intent).toMatchObject({
          schema: "jul.native-sharing-review-intent.v1",
          route_id: "api-route",
          pool: "apipool",
          base_version: baseVersion,
          warning: "entry target or upstream backend configuration changed",
          retirement_bound: "2s",
        });
        expect(exported.native_intent).not.toHaveProperty("ops");
        const confirmedResponse = await propose("native_review", binding);
        expect(confirmedResponse.status(), await confirmedResponse.text()).toBe(200);
        expect(await confirmedResponse.json()).toMatchObject({
          state: "native_reviewed",
          native_intent: exported.native_intent,
        });
        const patch = {
          base_version: baseVersion,
          ops: [
            {
              op: "route_set_target",
              listen: "127.0.0.1:18081",
              server_names: [],
              match_type: "prefix",
              path: "/api/",
              target: "http://apipool",
            },
          ],
        };
        const preview = await api.post("/api/config/patch/candidate", { data: patch });
        expect(preview.status()).toBe(200);
        const plan = (await preview.json()) as {
          valid: boolean;
          candidate: string;
          diff: {
            additions?: unknown[];
            removals?: unknown[];
            modifications?: { name: string; before?: string; after?: string }[];
          };
          lifecycle: { can_apply_hot: boolean };
          sharing: {
            requires_acknowledgement: boolean;
            entries: {
              ref: { route_id?: string };
              class: string;
              reasons: string[];
              triggers_retirement: boolean;
              retirement_bound: string;
            }[];
          };
        };
        expect(plan.valid).toBe(true);
        expect(plan.lifecycle.can_apply_hot).toBe(true);
        expect(plan.diff.additions ?? []).toHaveLength(0);
        expect(plan.diff.removals ?? []).toHaveLength(0);
        const modifications = plan.diff.modifications ?? [];
        expect(modifications.filter((change) => change.before || change.after)).toEqual([
          expect.objectContaining({
            name: "127.0.0.1:18081 prefix /api/",
            before: "http://127.0.0.1:18082",
            after: "http://apipool",
          }),
        ]);
        for (const change of modifications.filter((entry) => !entry.before && !entry.after)) {
          expect(change.name).toMatch(/^servers\.\*\.locations\.\*\./);
        }
        expect(plan.sharing.requires_acknowledgement).toBe(true);
        expect(plan.sharing.entries).toHaveLength(1);
        expect(plan.sharing.entries[0]).toMatchObject({
          ref: { route_id: "api-route" },
          class: "uncertain",
          audience_reason_code: "route_target_changed",
          reasons: ["entry target or upstream backend configuration changed"],
          triggers_retirement: true,
          retirement_bound: "2s",
        });
        const candidate = resolve(lab, "candidate.toml");
        await writeFile(candidate, plan.candidate, { mode: 0o600 });
        execFileSync(binary, ["check", "-config", candidate], { env, stdio: "pipe" });
        const nativePlan = cli("plan", "--config", candidate, "--base-version", baseVersion);
        expect(nativePlan.sharing).toMatchObject({
          requires_acknowledgement: true,
          entries: plan.sharing.entries,
        });
        await exercisePropose(
          "route_target",
          review,
          exported,
          [
            "--host",
            "127.0.0.1:18081",
            "--path",
            "/api/",
            "--request-id",
            review.request_id,
            "--intended-target",
            "http://apipool",
          ],
          ["--pool", "apipool"],
          async () => {
            await page.getByLabel("Host (with port when not 80/443)").fill("127.0.0.1:18081");
            await page.getByLabel("Path (no query)").fill("/api/");
            await page.getByLabel("Request ID (X-Request-ID)").fill(review.request_id);
            await page.getByLabel("Intended target (optional)").fill("http://apipool");
          },
        );
        const nativeReview = page.getByRole("button", { name: "Open native sharing review" });
        await expect(nativeReview).toBeEnabled();
        const previewed = page.waitForResponse(
          (response) =>
            response.url().endsWith("/api/config/patch/preview") &&
            response.request().method() === "POST",
        );
        const candidateFromPage = page.waitForResponse(
          (response) =>
            response.url().endsWith("/api/config/patch/candidate") &&
            response.request().method() === "POST",
        );
        await nativeReview.press("Enter");
        const nativeResponse = await previewed;
        expect(nativeResponse.status(), await nativeResponse.text()).toBe(200);
        expect(nativeResponse.request().postDataJSON()).toMatchObject({
          proposal_review: { action: "native_review" },
        });
        const uiPreview = (await nativeResponse.json()) as {
          base_version: string;
          diff: unknown;
          sharing: { requires_acknowledgement: boolean; entries: unknown[] };
          proposal_sharing_acknowledgement: string;
        };
        expect(uiPreview.base_version).toBe(baseVersion);
        expect(uiPreview.diff).toEqual(plan.diff);
        expect(uiPreview.sharing).toMatchObject({
          requires_acknowledgement: true,
          entries: plan.sharing.entries,
        });
        expect(uiPreview.proposal_sharing_acknowledgement).toMatch(/^psa1_[0-9a-f]{64}$/);
        const uiCandidate = await candidateFromPage;
        expect(uiCandidate.status(), await uiCandidate.text()).toBe(200);
        expect(await uiCandidate.json()).toMatchObject({
          candidate: plan.candidate,
          proposal_sharing_acknowledgement: uiPreview.proposal_sharing_acknowledgement,
        });
        const sharing = page.getByLabel("Sharing and audience assessment");
        await expect(sharing).toContainText("api-route");
        await expect(sharing).toContainText("Uncertain audience change");
        await expect(sharing).toContainText(
          "entry target or upstream backend configuration changed",
        );
        await expect(sharing).toContainText("Open connections ended within 2s");
        const boundPatch = {
          ...patch,
          proposal_review: { action: "native_review", finding, ...binding },
        };
        const extra = await api.post("/api/config/patch/preview", {
          data: {
            ...boundPatch,
            ops: [
              ...boundPatch.ops,
              {
                op: "route_toggle_cache",
                listen: "127.0.0.1:18081",
                server_names: [],
                match_type: "prefix",
                path: "/api/",
                enabled: true,
              },
            ],
          },
        });
        expect(extra.status()).toBe(409);
        expect((await extra.json()).error.code).toBe("stale_evidence");
        const denied = await api.post("/api/config/patch/preview", {
          data: boundPatch,
          headers: { Authorization: `Bearer ${env.FIXTURE_READER_TOKEN}` },
        });
        expect(denied.status()).toBe(403);
        if (mode === "managed") {
          const notAcknowledged = await api.post("/api/v1/config/patch/apply", {
            data: boundPatch,
          });
          expect(notAcknowledged.status()).toBe(400);
          expect(await notAcknowledged.json()).toMatchObject({
            error: {
              code: "invalid_request",
              details: { field: "proposal_sharing_acknowledgement" },
            },
          });
        }
        const afterReview = await status();
        for (const field of ["boot_id", "serving_version", "persisted_version", "last_apply"]) {
          expect(afterReview[field], field).toEqual(before[field]);
        }
        expect(await readFile(configPath, "utf8")).toBe(sourceBeforeRoute);
        expect(await (await api.get("/api/v1/config/history?limit=16")).json()).toEqual(
          historyBefore,
        );
        expect(originRequests).toBe(requestsBeforeReview);
        let receipt: Awaited<ReturnType<typeof terminalApply>> | undefined;
        if (mode === "managed") {
          await page
            .getByRole("button", { name: "Apply live", exact: true })
            .click({ force: true });
          const dialog = page.getByRole("dialog", { name: "Apply live?" });
          const confirm = dialog.getByRole("button", { name: "Apply live", exact: true });
          await expect(confirm).toBeDisabled();
          await dialog
            .getByRole("checkbox", { name: /I acknowledge the audience change/ })
            .check({ force: true });
          await expect(confirm).toBeEnabled();
          const apply = page.waitForResponse(
            (response) =>
              response.url().endsWith("/api/config/patch/apply") &&
              response.request().method() === "POST",
          );
          await confirm.click({ force: true });
          const applied = await apply;
          expect(applied.ok(), await applied.text()).toBe(true);
          expect(applied.request().postDataJSON()).toMatchObject({
            proposal_review: { action: "native_review" },
            proposal_sharing_acknowledgement: uiPreview.proposal_sharing_acknowledgement,
          });
          receipt = await terminalApply(applied);
        } else {
          const refused = await api.post("/api/v1/config/patch/apply", { data: boundPatch });
          expect(refused.status()).toBe(409);
          expect(((await refused.json()) as { error: { code: string } }).error.code).toBe(
            "config_authority_read_only",
          );
          const refreshed = await api.post("/api/config/patch/candidate", { data: boundPatch });
          expect(refreshed.status(), await refreshed.text()).toBe(200);
          expect(await refreshed.json()).toMatchObject({
            candidate: plan.candidate,
            sharing: plan.sharing,
          });
          expect(await currentBase()).toBe(baseVersion);
          await deploy(plan.candidate, sourceBeforeRoute);
        }
        const published = await observationState();
        const denial = await deniedObservation({
          host: "127.0.0.1:18081",
          path: "/api/",
          request_id: review.request_id,
          intended_target: "http://apipool",
        });
        const verified = await observe(
          "INTENDED-POOL",
          "127.0.0.1:18083",
          "route.selection_observed",
        );
        await observeControl();
        const recovery = await recover(sourceBeforeRoute, plan.candidate, review.selective.edit);
        await expect
          .poll(async () => (await diagnose({ question: "upstream", pool: "apipool" })).code)
          .toBe("upstream.eligible");
        const recovered = await observe(
          "WRONG-ORIGIN",
          "127.0.0.1:18082",
          "route.unexpected_selection",
        );
        await observeControl();
        await testInfo.attach(`${mode}-route_target-verification.json`, {
          body: JSON.stringify(
            {
              edit: review.selective.edit,
              base_version: baseVersion,
              pre_change: finding,
              published,
              receipt,
              denial,
              verified,
              recovery,
              recovered,
            },
            null,
            2,
          ),
          contentType: "application/json",
        });
        const lostFinding = await observe(
          "WRONG-ORIGIN",
          "127.0.0.1:18082",
          "route.unexpected_selection",
        );
        const lostReviewResponse = await api.post("/api/v1/diagnose/proposal", {
          data: { action: "review", finding: lostFinding, selective },
        });
        expect(lostReviewResponse.status(), await lostReviewResponse.text()).toBe(200);
        const lostReview = await lostReviewResponse.json();
        const unchanged = await readFile(configPath, "utf8");
        destinationReady = false;
        try {
          await expect
            .poll(async () => (await diagnose({ question: "upstream", pool: "apipool" })).code)
            .toBe("upstream.no_eligible_members");
          const stale = await api.post("/api/config/patch/preview", {
            data: {
              ...boundPatch,
              proposal_review: {
                action: "native_review",
                finding: lostFinding,
                base_version: baseVersion,
                authority: lostReview.authority,
                selective: { ...selective, review_id: lostReview.selective.review_id },
              },
            },
          });
          expect(stale.status()).toBe(409);
          expect(await stale.json()).toMatchObject({
            error: { code: "stale_evidence", message: expect.stringContaining("eligible") },
          });
          expect(await currentBase()).toBe(baseVersion);
          expect(await readFile(configPath, "utf8")).toBe(unchanged);
        } finally {
          destinationReady = true;
        }
      } finally {
        await traffic.dispose();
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

for (const labels of [true, false]) {
  test(`Logs-off route triage distinguishes failure owners (route labels ${labels ? "on" : "off"})`, async ({ page }) => {
    test.setTimeout(125_000);
    const root = resolve(import.meta.dirname, "../../../..");
    const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-triage-"));
    const binary = resolve(process.env.JUL_S1_CONSOLE_BIN ?? resolve(dir, "jul"));
    const token = randomUUID();
    const statusOnly = randomUUID();
    const env = {
      ...Object.fromEntries(
        Object.entries(process.env).filter(([key]) => !key.startsWith("JUL_") && !/^(https?|all|no)_proxy$/i.test(key)),
      ),
      TRIAGE_FIXTURE_TOKEN: token,
      TRIAGE_FIXTURE_STATUS: statusOnly,
    };
    const bind = async (socket: ReturnType<typeof createServer>) => {
      await new Promise<void>((ok, reject) => {
        socket.once("error", reject);
        socket.listen(0, "127.0.0.1", ok);
      });
      const addr = socket.address();
      if (!addr || typeof addr === "string") throw new Error("Fixture has no numeric listener");
      return `127.0.0.1:${addr.port}`;
    };
    const close = (socket: ReturnType<typeof createServer>) =>
      new Promise<void>((ok, reject) => socket.close((err) => (err ? reject(err) : ok())));
    let appHits = 0;
    let admissionStarted = false;
    let releaseAdmission = () => {};
    const admissionGate = new Promise<void>((ok) => { releaseAdmission = ok; });
    let healthy = false;
    const origin = createServer(async (req, res) => {
      if (req.url === "/ready") {
        res.writeHead(healthy ? 200 : 503).end();
        return;
      }
      appHits++;
      if (req.url === "/admission") {
        admissionStarted = true;
        await admissionGate;
      }
      if (req.url === "/timeout" && !healthy) return;
      res.writeHead(req.url === "/backend" && !healthy ? 500 : 200).end("origin\n");
    });
    const repairedOrigin = createServer((_req, res) => {
      appHits++;
      res.writeHead(200).end("repaired\n");
    });
    let child: ReturnType<typeof spawn> | undefined;
    let api: APIRequestContext | undefined;
    try {
      if (!process.env.JUL_S1_CONSOLE_BIN) {
        execFileSync("go", ["build", "-tags", "console", "-o", binary, "./cmd/jul"], {
          cwd: root, env, timeout: 60_000,
        });
      }
      const upstream = await bind(origin);
      const ingress = createServer();
      const admin = createServer();
      const listen = await bind(ingress);
      const adminAddr = await bind(admin);
      await Promise.all([close(ingress), close(admin)]);
      const adminURL = `http://${adminAddr}`;
      const configPath = resolve(dir, "jul.toml");
      const versionKey = resolve(dir, "version.key");
      const missingSocket = resolve(dir, "u");
      execFileSync(binary, ["version-key", "init", "-file", versionKey], { env });
      const cases = [
        ["admission", "admission-pool", "pre_dispatch_admission_refused", 503],
        ["selection", "selection-pool", "no_eligible_backend", 503],
        ["connection", "connection-pool", "upstream_connection_failed", 502],
        ["timeout", "timeout-pool", "upstream_timeout", 504],
        ["backend", "backend-pool", "relayed_backend_5xx", 500],
      ] as const;
      const source = `
[global]
config_authority = "file_owned"
[observability.access_log]
enabled = false
[observability.metrics]
route_label = ${labels}
[admin]
enabled = true
listen = "${adminAddr}"
[admin.rbac]
enabled = true
[[admin.rbac.roles]]
name = "status_only"
permissions = ["status:read"]
[[admin.rbac.principals]]
name = "fixture-admin"
role = "admin"
token = "\${env:TRIAGE_FIXTURE_TOKEN}"
[[admin.rbac.principals]]
name = "fixture-status"
role = "status_only"
token = "\${env:TRIAGE_FIXTURE_STATUS}"
[admission_policies.triage]
max_callers = 16
[admission_policies.triage.classes.public]
attempts = { rate = 100, burst = 100 }
max_active = 1
${cases.map(([, pool]) => `
[[upstreams]]
name = "${pool}"
servers = [${JSON.stringify(pool === "connection-pool" ? `unix:${missingSocket}` : upstream)}]
${pool === "admission-pool" ? `
[upstreams.resilience]
max_active_requests = 1
max_pending_requests = 0
` : ""}
${pool === "selection-pool" ? `
[upstreams.health_check]
enabled = true
path = "/ready"
interval = "200ms"
timeout = "150ms"
healthy_threshold = 1
unhealthy_threshold = 1
` : ""}
`).join("")}
[[servers]]
listen = "${listen}"
server_names = ["127.0.0.1"]
${cases.map(([route, pool]) => `
[[servers.locations]]
route_id = "${route}"
match = { type = "exact", path = "/${route}" }
proxy_pass = "http://${pool}"
${route === "admission" ? 'admission_policy = "triage"' : ""}
${route === "timeout" ? 'proxy_read_timeout = "250ms"' : ""}
`).join("")}
[[servers.locations]]
route_id = "control"
match = { type = "exact", path = "/control" }
proxy_pass = "http://${upstream}"
[[servers.locations]]
match = { type = "exact", path = "/unnamed" }
return = 503
`;
      await writeFile(configPath, source, { mode: 0o600 });
      child = spawn(binary, ["serve", "-config", configPath, "-effective-version-key-file", versionKey], {
        cwd: dir, env, stdio: ["ignore", "ignore", "pipe"],
      });
      let logs = "";
      child.stderr?.on("data", (data: Buffer) => { logs = (logs + data.toString()).slice(-16384); });
      api = await request.newContext({ baseURL: adminURL, extraHTTPHeaders: { Authorization: `Bearer ${token}` } });
      const client = api;
      await expect.poll(async () => {
        if (child?.exitCode !== null) throw new Error(logs);
        try {
          return (await client.get("/readyz", { timeout: 500 })).status();
        } catch {
          return 0;
        }
      }, { timeout: 15_000, intervals: [100] }).toBe(200);
      const cli = async (flags: string[], credential = token) => {
        const result = await new Promise<string>((ok, reject) => {
          const proc = execFile(binary, [
            "diagnose", "--endpoint", adminURL, "--token-file", "-", "--json", "--timeout", "5s",
            "--question", "triage", ...flags,
          ], { env, encoding: "utf8", timeout: 10_000 }, (err, stdout) => err ? reject(err) : ok(stdout));
          proc.stdin?.end(credential);
        });
        return DiagnosisSchema.parse(JSON.parse(result).diagnosis);
      };
      const read = async (scope: object, credential = token) => {
        const res = await client.post(diagnoseURL, {
          data: { question: "triage", ...scope },
          headers: { Authorization: `Bearer ${credential}` },
        });
        expect(res.status(), await res.text()).toBe(200);
        return DiagnosisSchema.parse(await res.json());
      };
      const enter = async (credential: string) => {
        await page.setExtraHTTPHeaders({ Authorization: `Bearer ${credential}` });
        await page.goto(`${adminURL}/operations/diagnose`);
        await page.getByRole("button", { name: "No request ID? Find the affected scope" }).press("Enter");
        await expect(page.getByRole("heading", { name: "Find the affected scope" })).toBeVisible();
        await expect(page.getByLabel("Request ID (X-Request-ID)")).toHaveCount(0);
      };
      const browserRead = async () => {
        const res = page.waitForResponse((r) => r.url().endsWith(diagnoseURL) && r.request().method() === "POST");
        await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
        return DiagnosisSchema.parse(await (await res).json());
      };
      const parity = async (scope: object, flags: string[], verify: (finding: Diagnosis) => void, credential = token) => {
        await expect(async () => {
          const [native, command, browser] = await Promise.all([read(scope, credential), cli(flags, credential), browserRead()]);
          verify(native);
          const stable = (d: Diagnosis) => ({
            ...stableReload(d),
            triage: d.triage && {
              ...d.triage,
              pool: d.triage.pool && { ...d.triage.pool, captured_at: "" },
            },
          });
          expect(stable(command)).toEqual(stable(native));
          expect(stable(browser)).toEqual(stable(native));
          await expect(page.getByLabel("Diagnosis finding")).toContainText(native.code);
        }).toPass({ timeout: 3500, intervals: [100] });
      };
      const send = async (path: string) => {
        const response = await fetch(`http://${listen}/${path}`, { signal: AbortSignal.timeout(5000) });
        await response.text();
        return response.status;
      };
      const status = async () => (await (await client.get("/api/v1/status")).json()) as { serving_version: string };
      const history = async () => {
        const res = await client.get("/api/v1/config/history");
        expect(res.status(), await res.text()).toBe(200);
        return res.json();
      };
      const start = await status();
      const originalHistory = await history();
      await enter(token);
      expect((await read({})).triage?.state).toBe("insufficient_samples");
      await expect.poll(async () => (await read({})).triage?.state, { timeout: 20_000 }).toBe("no_traffic");
      await parity({}, [], (d) => expect(d.triage?.window?.impact.requests).toBe(0));
      if (labels) {
        // Hold a real server response until a different tool has produced its finding.
        let release!: () => void;
        const held = new Promise<void>((done) => { release = done; });
        let received!: () => void;
        const captured = new Promise<void>((done) => { received = done; });
        let finish!: () => void;
        const finished = new Promise<void>((done) => { finish = done; });
        const holdTriage = async (route: import("@playwright/test").Route) => {
          if (route.request().postDataJSON()?.question !== "triage") return route.fallback();
          const response = await route.fetch();
          received();
          await held;
          try {
            await route.fulfill({ response });
          } catch (error) {
            // Playwright may already have disposed the interception after fetch was aborted.
            if (!(error instanceof Error) || !error.message.includes("Route is already handled")) throw error;
          } finally {
            finish();
          }
        };
        await page.route(`**${diagnoseURL}`, holdTriage);
        try {
          await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
          await captured;
          await selectDiagnostic(page, "route");
          await page.getByLabel("Host (with port when not 80/443)").fill(listen);
          await page.getByLabel("Path (no query)").fill("/control");
          await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
          await expect(page.getByLabel("Diagnosis finding")).toContainText("/control");
          release();
          await finished;
        } finally {
          release();
          await page.unroute(`**${diagnoseURL}`, holdTriage);
        }
        await expect(page.getByLabel("Diagnosis finding")).toContainText("/control");
        await expect(page.getByLabel("Route triage evidence")).toHaveCount(0);
        await enter(token);
      }
      await expect.poll(async () => (await read({ pool: "selection-pool" })).triage?.pool?.eligible).toBe(0);

      const leader = send("admission");
      try {
        await expect.poll(() => admissionStarted).toBe(true);
        expect((await read({ pool: "admission-pool" })).triage?.pool).toMatchObject({ active: 1, max_active: 1, pending: 0 });
        expect(await send("admission")).toBe(503);
      } finally {
        releaseAdmission();
        expect(await leader).toBe(200);
      }
      expect(await Promise.all([
        ...cases.slice(1).map(([route]) => send(route)), send("control"), send("unnamed"), send("unmatched"),
      ])).toEqual([...cases.slice(1).map(([, , , code]) => code), 200, 503, 404]);
      const failureHits = appHits;
      expect(failureHits).toBe(4);
      await expect.poll(async () => (await read({})).triage?.window?.impact.requests, { timeout: 8000, intervals: [100] }).toBe(9);
      await parity({}, [], (d) => {
        expect(d.triage?.window?.impact).toMatchObject({ requests: 9, affected: 6, http_5xx: 6 });
        expect(d.triage?.window?.impact.failures).toEqual(cases.map(([, , name]) => ({ class: name, requests: 1 })));
        expect(d.triage?.window?.ranked?.map((r) => r.scope.kind)).toEqual(
          labels ? Array(5).fill("route") : Array(4).fill("pool"),
        );
        if (labels) {
          expect(d.triage?.window?.buckets).toEqual(expect.arrayContaining([
            expect.objectContaining({ scope: { kind: "bucket", name: "_unidentified" }, impact: expect.objectContaining({ requests: 1, failures: [] }) }),
            expect.objectContaining({ scope: { kind: "bucket", name: "_unmatched" }, impact: expect.objectContaining({ requests: 1, affected: 0 }) }),
          ]));
        }
      });
      await expect(page.getByLabel("Route triage evidence")).toContainText("9 completed, 6 affected, 6 HTTP 5xx");
      await page.getByLabel("Triage scope").selectOption("route");
      await expect(page.getByLabel("Route triage evidence")).toHaveCount(0);
      for (const [route, pool, reason] of cases) {
        await page.getByLabel("Stable route ID").fill(route);
        await parity({ route_id: route }, ["--route-id", route], (d) => {
          expect(d.triage?.scope).toMatchObject(labels ? { kind: "route", name: route } : { kind: "pool", name: pool });
          expect(d.triage?.fallback).toBe(labels ? undefined : "route_labels_disabled");
          expect(d.triage?.pool).toMatchObject({ name: pool, eligible: route === "selection" ? 0 : 1 });
          if (labels || route !== "admission") {
            expect(d.triage?.window?.impact).toMatchObject({ failures: [{ class: reason, requests: 1 }], last_classified_failure: reason });
          } else {
            expect(d.triage?.window?.impact).toMatchObject({ requests: 1, affected: 0, failures: [] });
          }
        });
        await expect(page.getByLabel("Next check")).toBeVisible();
      }
      await page.getByLabel("Triage scope").selectOption("listener");
      await page.getByLabel("Bound listener").fill(listen);
      await parity({ listen }, ["--listen", listen], (d) => {
        expect(d.triage?.scope).toEqual({ kind: "listener", name: listen });
        expect(d.triage?.window?.ranking_state).toBe(labels ? "top_routes" : "route_labels_disabled");
      });
      expect(appHits).toBe(failureHits);
      expect(await history()).toEqual(originalHistory);
      expect(await status()).toMatchObject({ serving_version: start.serving_version });
      expect(await readFile(configPath, "utf8")).toBe(source);

      await enter(statusOnly);
      await page.getByLabel("Triage scope").selectOption("route");
      await page.getByLabel("Stable route ID").fill("selection");
      await parity({ route_id: "selection" }, ["--route-id", "selection"], (d) => {
        expect(d).toMatchObject({ code: "evidence.permission_denied", conclusion: "unknown", triage: { state: "denied", pool: { eligible: 0 } } });
        expect(d.triage?.window).toBeUndefined();
      }, statusOnly);
      expect(appHits).toBe(failureHits);

      const changed = source.replace('return = 503', 'return = 204');
      await writeFile(configPath, changed, { mode: 0o600 });
      expect(child.kill("SIGHUP")).toBe(true);
      await expect.poll(async () => (await status()).serving_version).not.toBe(start.serving_version);
      await enter(token);
      await page.getByLabel(targetVersionLabel).fill(start.serving_version);
      await parity({ target: { serving_version: start.serving_version } }, ["--target-version", start.serving_version], (d) => {
        expect(d).toMatchObject({ code: "target.mismatch", conclusion: "unknown", evidence: [] });
        expect(d.triage).toBeUndefined();
      });
      await page.getByLabel(targetVersionLabel).clear();
      expect((await read({})).triage?.state).toBe("insufficient_samples");
      healthy = true;
      await new Promise<void>((ok, reject) => {
        repairedOrigin.once("error", reject);
        repairedOrigin.listen(missingSocket, ok);
      });
      await expect.poll(async () => (await read({ pool: "selection-pool" })).triage?.pool?.eligible).toBe(1);
      await expect.poll(async () => (await read({})).triage?.state, { timeout: 20_000 }).toBe("no_traffic");
      expect(await Promise.all([...cases.map(([route]) => send(route)), send("control")])).toEqual(Array(6).fill(200));
      const recoveredHits = appHits;
      await enter(token);
      await expect.poll(async () => (await read({})).triage?.window?.impact.requests, { timeout: 8000 }).toBe(6);
      await parity({}, [], (d) => expect(d.triage?.window?.impact).toMatchObject({ requests: 6, affected: 0, http_5xx: 0, failures: [] }));
      expect(appHits).toBe(recoveredHits);
      await expect(page.getByLabel("Route triage evidence")).toContainText("6 completed, 0 affected, 0 HTTP 5xx");
    } finally {
      releaseAdmission();
      await api?.dispose();
      if (child && child.exitCode === null) {
        const exited = new Promise<void>((ok) => child?.once("exit", () => ok()));
        child.kill("SIGTERM");
        const timer = setTimeout(() => child?.kill("SIGKILL"), 5000);
        await exited;
        clearTimeout(timer);
      }
      if (origin.listening) await close(origin);
      if (repairedOrigin.listening) await close(repairedOrigin);
      await rm(dir, { recursive: true, force: true });
    }
  });
}

for (const authority of ["file_owned", "managed"] as const) {
  test(`Change Diagnose independently verifies native recovery (${authority})`, async ({ page }) => {
    test.setTimeout(150_000);
    const root = resolve(import.meta.dirname, "../../../..");
    const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-change-e2e-"));
    const packaged = process.env.JUL_S1_CONSOLE_BIN;
    const binary = resolve(packaged ?? resolve(dir, "jul"));
    const path = "/app/page";
    const sentPath = "/app//page";
    const token = randomUUID();
    const statusToken = randomUUID();
    const env = {
      ...Object.fromEntries(
        Object.entries(process.env).filter(([key]) => !key.startsWith("JUL_") && !/^(https?|all|no)_proxy$/i.test(key)),
      ),
      CHANGE_FIXTURE_TOKEN: token,
      CHANGE_FIXTURE_STATUS: statusToken,
    };
    const configPath = resolve(dir, "jul.toml");
    const candidate = resolve(dir, "candidate.toml");
    const versionKey = resolve(dir, "version.key");
    let traffic = 0;
    let originUnavailable = false;
    const origin = (status: number) => createServer((req, res) => {
      traffic++;
      const code = originUnavailable && status === 200 && req.url?.startsWith(path) ? 503 : status;
      res.writeHead(code, { "Cache-Control": "public, max-age=60" }).end("fixture\n");
    });
    const bind = async (socket: ReturnType<typeof createServer>) => {
      await new Promise<void>((ok, fail) => {
        socket.once("error", fail);
        socket.listen(0, "127.0.0.1", ok);
      });
      const address = socket.address();
      if (!address || typeof address === "string") throw new Error("expected loopback TCP socket");
      return `127.0.0.1:${String(address.port)}`;
    };
    const close = (socket: ReturnType<typeof createServer>) =>
      new Promise<void>((ok) => socket.close(() => ok()));
    const sockets = [origin(200), origin(502), createServer(), createServer(), createServer()] as const;
    let child: ReturnType<typeof spawn> | undefined;
    let api: APIRequestContext | undefined;
    let childLog = "";
    const stopServer = async () => {
      const process = child;
      if (process && process.exitCode === null && process.signalCode === null) {
        const stopped = new Promise<void>((ok) => process.once("exit", () => ok()));
        process.kill("SIGTERM");
        await stopped;
      }
    };
    try {
      if (!packaged) {
        execFileSync("go", ["build", "-tags", "console", "-o", binary, "./cmd/jul"], {
          cwd: root, env, timeout: 60_000,
        });
      }
      const [healthy, failing, listen, admin, occupied] = await Promise.all(sockets.map(bind));
      await Promise.all([close(sockets[2]), close(sockets[3])]);
      const adminURL = `http://${admin}`;
      const source = `
[global]
config_authority = "${authority}"
[admin]
enabled = true
listen = "${admin}"
history_dir = ${JSON.stringify(resolve(dir, "history"))}
[admin.rbac]
enabled = true
[[admin.rbac.principals]]
name = "change-fixture"
role = "admin"
token = "\${env:CHANGE_FIXTURE_TOKEN}"
[[admin.rbac.roles]]
name = "change_status"
permissions = ["status:read"]
[[admin.rbac.principals]]
name = "change-status"
role = "change_status"
token = "\${env:CHANGE_FIXTURE_STATUS}"
[observability.access_log]
enabled = true
[observability.metrics]
route_label = true
[cache]
enabled = true
memory_max_size = "8MB"
[[servers]]
listen = "${listen}"
server_names = ["127.0.0.1"]
[[servers.locations]]
route_id = "affected"
match = { type = "exact", path = "${path}" }
proxy_pass = "http://${healthy}"
cache = true
[[servers.locations]]
route_id = "control"
match = { type = "exact", path = "/control" }
proxy_pass = "http://${healthy}"
[[servers.locations]]
route_id = "unrelated"
match = { type = "exact", path = "/unrelated" }
proxy_pass = "http://${failing}"
`;
      const broken = source.replace(`proxy_pass = "http://${healthy}"`, `proxy_pass = "http://${failing}"`);
      await writeFile(configPath, source, { mode: 0o600 });
      await writeFile(candidate, broken, { mode: 0o600 });
      execFileSync(binary, ["version-key", "init", "-file", versionKey], { env });
      api = await request.newContext({ baseURL: adminURL, extraHTTPHeaders: { Authorization: `Bearer ${token}` } });
      const client = api;
      const startServer = async () => {
        const process = spawn(binary, ["serve", "-config", configPath, "-effective-version-key-file", versionKey], {
          cwd: dir, env, stdio: ["ignore", "ignore", "pipe"],
        });
        child = process;
        childLog = "";
        process.stderr?.on("data", (data: Buffer) => { childLog = (childLog + data.toString()).slice(-8192); });
        await expect.poll(async () => {
          if (process.exitCode !== null || process.signalCode !== null) throw new Error(childLog);
          try {
            return (await client.get("/readyz", { timeout: 500 })).status();
          } catch {
            return 0;
          }
        }, { timeout: 15_000 }).toBe(200);
      };
      await startServer();
      const cli = (verb: string, ...args: string[]) => JSON.parse(execFileSync(binary, [
        verb, "--endpoint", adminURL, "--token-file", "-", "--json", "--timeout", "5s", ...args,
      ], { input: token, env, timeout: 20_000, encoding: "utf8" })) as {
        diagnosis?: Diagnosis; apply_id?: string; outcome?: string; terminal?: boolean;
      };
      const status = async () => (await (await client.get("/api/v1/status")).json()) as {
        persisted_version: string; serving_version: string; boot_id: string;
      };
      const history = async () => {
        const result = await client.get("/api/v1/config/history");
        expect(result.status(), await result.text()).toBe(200);
        return result.json();
      };
      const base = { question: "change", host: listen, listen, path: sentPath, route_id: "affected" };
      const change = async (overrides: object = {}) => {
        const response = await client.post(diagnoseURL, { data: { ...base, ...overrides } });
        expect(response.status(), await response.text()).toBe(200);
        return DiagnosisSchema.parse(await response.json());
      };
      const send = async (target: string, id: string, cache?: string) => {
        const response = await fetch(`http://${listen}${target}`, {
          headers: { "X-Request-ID": id }, signal: AbortSignal.timeout(5000),
        });
        await response.text();
        if (cache) expect(response.headers.get("x-cache")).toBe(cache);
        return response.status;
      };
      const publish = async (contents: string) => {
        const previous = await status();
        await writeFile(configPath, contents, { mode: 0o600 });
        expect(child?.kill("SIGHUP")).toBe(true);
        await expect.poll(async () => (await status()).serving_version).not.toBe(previous.serving_version);
      };
      if (authority === "managed") {
        const baseVersion = (await change()).change?.disk?.source_version;
        if (!baseVersion) throw new Error("missing reviewed source version");
        expect(cli("apply", "--adopt-external", "--base-version", baseVersion, "--poll-timeout", "10s").terminal).toBe(true);
      }
      const start = await change();
      const sourceVersion = start.change?.disk?.source_version;
      if (!sourceVersion) throw new Error("missing original source identity");
      expect(await send(`${sentPath}?qualification=before`, "before-change")).toBe(200);
      expect(await send("/unrelated", "unrelated-before")).toBe(502);
      let operation: string | undefined;
      let recovery: string | undefined;
      if (authority === "managed") {
        const applied = cli("apply", "--config", candidate, "--base-version", sourceVersion,
          "--idempotency-key", "change-fixture-apply", "--poll-timeout", "10s");
        expect(applied).toMatchObject({ terminal: true, outcome: "applied_live" });
        operation = applied.apply_id;
        if (!operation) throw new Error("missing exact apply ID");
      } else {
        await writeFile(configPath, broken.replace(`listen = "${listen}"`, `listen = "${occupied}"`), { mode: 0o600 });
        expect(child?.kill("SIGHUP")).toBe(true);
        await expect.poll(() => childLog, { timeout: 7_500 }).toContain("stage_listeners");
        expect((await status()).serving_version).toBe(start.target.serving_version);
        await publish(broken);
      }
      const original = operation ? { apply_id: operation } : {};
      await expect.poll(async () => (await change(original)).change?.route?.state, {
        timeout: 20_000, intervals: [500, 1000],
      }).toBe("no_traffic");
      expect(await send(sentPath, "failed-change")).toBe(502);
      expect(await send("/control", "control-during")).toBe(200);
      expect(await send("/unrelated", "unrelated-after")).toBe(502);
      let fileComparison;
      if (authority === "file_owned") {
        const current = await change();
        expect(current.change?.activation_id).toBe(start.change!.activation_id + 1);
        const publishedSource = current.change?.disk?.source_version;
        if (!publishedSource) throw new Error("missing source identity after file publication");
        fileComparison = {
          prior_activation: start.change!.activation_id, restored_activation: current.change!.activation_id,
          restored_source_version: publishedSource,
        };
      }
      const duringInput = { ...original, ...(!operation ? { target: { boot_id: start.target.boot_id } } : {}), change: {
        route_request_id: "failed-change",
        prior_request_id: "before-change",
        ...(fileComparison || {}),
      } };
      await expect.poll(async () => (await change(duringInput)).change?.route_check?.status, {
        timeout: 7500, intervals: [500],
      }).toBe(502);
      const during = await change(duringInput);
      expect(during.change?.prior_check).toMatchObject({ status: 200, generation: start.target.generation });
      if (!operation) expect(during.target.generation).toBeGreaterThan(start.target.generation! + 1);
      const wrongRoute = await change({ ...duringInput, change: { route_request_id: "unrelated-after" } });
      expect(wrongRoute.change?.route_check).toBeUndefined();
      if (operation) {
        const unrelated = await change({
          ...original, path: "/unrelated", route_id: "unrelated",
          change: { prior_request_id: "unrelated-before", route_request_id: "unrelated-after" },
        });
        expect(unrelated.change).toMatchObject({ prior_check: { status: 502 }, route_check: { status: 502 } });
        expect(unrelated.summary).toContain("does not attribute");
      }
      const prior = during.change?.activation_id;
      if (!prior) throw new Error("missing activation of the regression");
      if (authority === "managed") {
        expect(during.change).toMatchObject({
          state: "failure_observed_after_publication",
          prior_check: { status: 200 },
          original: { published: true, publication_activation: prior, apply_id: operation },
        });
        expect(during.summary).toContain("does not attribute");
        const snapshot = during.change?.history?.snapshot_id;
        if (!snapshot) throw new Error("missing authorized History reference");
        const result = cli("rollback", "--history-id", snapshot, "--base-version", (await status()).persisted_version,
          "--idempotency-key", "change-fixture-rollback", "--poll-timeout", "10s");
        expect(result).toMatchObject({ terminal: true, outcome: "applied_live" });
        recovery = result.apply_id;
        if (!recovery) throw new Error("missing exact rollback ID");
      } else {
        await writeFile(configPath, source, { mode: 0o600 });
        expect((await change({
          target: { boot_id: start.target.boot_id },
          change: { prior_activation: prior, restored_activation: prior + 1, restored_source_version: sourceVersion },
        })).change?.state).toBe("source_only");
        await publish(source);
      }
      const refs = {
        restored_source_version: sourceVersion, control_route_id: "control",
        ...(recovery ? { recovery_apply_id: recovery } : { prior_activation: prior, restored_activation: prior + 1 }),
      };
      const expected = { ...original, target: { boot_id: start.target.boot_id }, change: refs };
      expect((await change(expected)).change?.state).toBe("recovery_partial");
      await expect.poll(async () => (await change(expected)).change?.route?.state, {
        timeout: 20_000, intervals: [500, 1000],
      }).toBe("no_traffic");
      const cachePath = `${sentPath}?qualification=restore`;
      expect(await send(cachePath, "cache-recovery-warm", "MISS")).toBe(200);
      expect(await send("/control", "control-after")).toBe(200);
      originUnavailable = true;
      const health = await fetch(`http://${healthy}${path}`);
      expect(health.status).toBe(503);
      await health.text();
      const beforeHit = traffic;
      expect(await send(cachePath, "cached-recovery", "HIT")).toBe(200);
      expect(traffic).toBe(beforeHit);
      const cached = { ...expected, change: { ...refs, route_request_id: "cached-recovery", control_request_id: "control-after" } };
      await expect.poll(async () => (await change(cached)).change?.route_check?.status, {
        timeout: 7500, intervals: [500],
      }).toBe(200);
      expect((await change(cached)).change).toMatchObject({
        state: "recovery_partial", route_check: { status: 200 }, control_check: { response_source: "upstream" },
      });
      expect((await change(cached)).change?.route_check?.response_source).toBeUndefined();
      originUnavailable = false;
      expect(await send(`${sentPath}?qualification=origin`, "recovered-change", "MISS")).toBe(200);
      expect(await send("/control", "control-confirmed")).toBe(200);
      const post = { ...expected, change: { ...refs, route_request_id: "recovered-change", control_request_id: "control-confirmed" } };
      await expect.poll(async () => (await change(post)).code, { timeout: 7500, intervals: [500] }).toBe("change.recovery_verified");
      const [observedHistory, observedSource, observedStatus] = await Promise.all([history(), readFile(configPath, "utf8"), status()]);
      const hits = traffic;
      await page.setExtraHTTPHeaders({ Authorization: `Bearer ${token}` });
      await page.goto(`${adminURL}/operations/diagnose`);
      await selectDiagnostic(page, "change");
      for (const [label, value] of [
        ["Host (with port when not 80/443)", listen], ["Listener (optional)", listen],
        ["Path (no query)", sentPath], ["Stable affected route ID", "affected"],
        ["Original managed apply ID (optional)", operation ?? ""], ["Managed rollback apply ID (optional)", recovery ?? ""],
        ["Expected restored source fingerprint", sourceVersion], ["Expected boot_id (optional)", start.target.boot_id],
        ["Prior file-owned activation", recovery ? "" : String(prior)],
        ["Expected restored file-owned activation", recovery ? "" : String(prior + 1)],
        ["Control route ID", "control"], ["Current affected route request ID", "recovered-change"], ["Fresh control route request ID", "control-confirmed"],
      ] as const) {
        await page.getByLabel(label, { exact: true }).fill(value);
      }
      const native = await change(post);
      const readByBrowser = page.waitForResponse((r) => r.url().endsWith(diagnoseURL) && r.request().method() === "POST", { timeout: 7_000 });
      await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
      const browser = DiagnosisSchema.parse(await (await readByBrowser).json());
      const command = cli("diagnose", "--question", "change", "--host", listen, "--listen", listen,
        "--path", sentPath, "--route-id", "affected", "--target-boot", start.target.boot_id,
        "--restored-source-version", sourceVersion, "--control-route-id", "control",
        "--route-request-id", "recovered-change", "--control-request-id", "control-confirmed",
        ...(operation && recovery ? ["--apply-id", operation, "--recovery-apply-id", recovery] :
          ["--prior-activation", String(prior), "--restored-activation", String(prior + 1)])).diagnosis;
      if (!command) throw new Error("missing CLI diagnosis");
      expect(native).toMatchObject({ code: "change.recovery_verified", change: {
        route_check: { request_id: "recovered-change", status: 200, response_source: "upstream" },
        control_check: { request_id: "control-confirmed", status: 200, response_source: "upstream" },
      } });
      expect(stableReload(command)).toEqual(stableReload(native));
      expect(stableReload(browser)).toEqual(stableReload(native));
      await expect(page.getByLabel("Change investigation evidence")).toContainText("recovery verified");
      await page.getByLabel("Current affected route request ID").fill("wrong-reference");
      await expect(page.getByLabel("Change investigation evidence")).toHaveCount(0);
      expect((await change({ ...post, target: { boot_id: "different-boot" } })).code).toBe("target.mismatch");
      const denied = await client.post(diagnoseURL, {
        data: { ...base, ...post },
        headers: { Authorization: `Bearer ${statusToken}` },
      });
      expect(denied.status(), await denied.text()).toBe(200);
      const limited = DiagnosisSchema.parse(await denied.json());
      expect(limited.code).not.toBe("change.recovery_verified");
      expect(limited.change?.disk).toBeUndefined();
      expect(limited.change?.history).toBeUndefined();
      expect(limited.change?.route_check).toBeUndefined();
      expect(await history()).toEqual(observedHistory);
      expect(await readFile(configPath, "utf8")).toBe(observedSource);
      expect(await status()).toMatchObject(observedStatus);
      expect(traffic).toBe(hits);
      if (authority === "file_owned") {
        await publish(broken);
        await publish(source);
        const superseded = await change(post);
        expect(superseded.change).toMatchObject({ state: "recovery_superseded" });
        expect(superseded.change?.disk?.source_version).toBe(sourceVersion);
        expect(await send(path, "after-competing-publication")).toBe(200);
        expect(await send("/control", "control-after-competing-publication")).toBe(200);
        await stopServer();
        await startServer();
        expect((await status()).boot_id).not.toBe(start.target.boot_id);
        expect(await change(post)).toMatchObject({ code: "target.mismatch", provenance: { evidence_reads: 0 } });
        expect((await change(post)).change).toBeUndefined();
        expect(await send(path, "after-restart")).toBe(200);
        expect(await send("/control", "control-after-restart")).toBe(200);
      }
    } finally {
      await api?.dispose();
      await stopServer();
      await Promise.all(sockets.map(close));
      await rm(dir, { recursive: true, force: true });
    }
  });
}

for (const authority of ["file_owned", "managed"] as const) {
  test(`Cache Diagnose reviews and independently approves one live exact URL (${authority})`, async ({ page }) => {
    await cachePurgeJourney(page, authority);
  });
}

async function cachePurgeJourney(page: Page, authority: "file_owned" | "managed") {
  test.setTimeout(150_000);
  const root = resolve(import.meta.dirname, "../../../..");
  const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-cache-diagnose-"));
  const binary = resolve(process.env.JUL_S1_CONSOLE_BIN ?? resolve(dir, "jul"));
  const token = randomUUID();
  const inspectToken = randomUUID();
  const purgeToken = randomUUID();
  const env = {
    ...Object.fromEntries(
      Object.entries(process.env).filter(([key]) => !key.startsWith("JUL_") && !/^(https?|all|no)_proxy$/i.test(key)),
    ),
    CACHE_FIXTURE_TOKEN: token,
    CACHE_FIXTURE_INSPECT: inspectToken,
    CACHE_FIXTURE_PURGE: purgeToken,
  };
  const bind = async (socket: ReturnType<typeof createServer>) => {
    await new Promise<void>((ok, reject) => {
      socket.once("error", reject);
      socket.listen(0, "127.0.0.1", ok);
    });
    const addr = socket.address();
    if (!addr || typeof addr === "string") throw new Error("Fixture has no numeric listener");
    return `127.0.0.1:${addr.port}`;
  };
  const close = (socket: ReturnType<typeof createServer>) =>
    new Promise<void>((ok, reject) => socket.close((err) => (err ? reject(err) : ok())));
  let copies = 0;
  const stalePath = "/stale-after-error";
  let staleFailures = 0;
  let failStaleOrigin = false;
  let rangeLeaderStarted = false;
  let releaseRangeLeader = () => {};
  const rangeLeader = new Promise<void>((release) => { releaseRangeLeader = release; });
  const origin = createServer(async (req, res) => {
    if (req.url === stalePath) {
      if (failStaleOrigin) {
        staleFailures++;
        res.writeHead(503).end("origin down\n");
      } else {
        res.writeHead(200, { "Cache-Control": "max-age=1, stale-if-error=60", ETag: '"stale-fixture"' });
        res.end("cached before failure\n");
      }
      return;
    }
    if (req.url === "/range-refusal") {
      if (req.headers.range) {
        res.writeHead(206, { "Content-Range": "bytes 0-3/7", "Cache-Control": "no-store" });
        res.end("rang");
        return;
      }
      rangeLeaderStarted = true;
      await rangeLeader;
      res.writeHead(200, { "Cache-Control": "max-age=60" });
      res.end("range!\n");
      return;
    }
    const policy = req.headers.authorization
      ? "no-store"
      : req.url === "/review" && ++copies === 1 ? "max-age=1, stale-while-revalidate=60" : "max-age=60";
    res.writeHead(200, { "Cache-Control": policy, "Content-Type": "text/plain" });
    res.end("cache fixture\n");
  });
  let child: ReturnType<typeof spawn> | undefined;
  let api: APIRequestContext | undefined;
  try {
    if (!process.env.JUL_S1_CONSOLE_BIN) {
      execFileSync("go", ["build", "-tags", "console", "-o", binary, "./cmd/jul"], {
        cwd: root, env, timeout: 120_000,
      });
    }
    const upstream = await bind(origin);
    const ingress = createServer();
    const admin = createServer();
    const listen = await bind(ingress);
    const adminAddr = await bind(admin);
    await Promise.all([close(ingress), close(admin)]);
    const adminURL = `http://${adminAddr}`;
    const config = resolve(dir, "jul.toml");
    const versionKey = resolve(dir, "version.key");
    execFileSync(binary, ["version-key", "init", "-file", versionKey], { env });
    const source = `
[global]
config_authority = "${authority}"
[cache]
enabled = true
decision_samples = true
tag_headers = ["Cache-Tag"]
memory_max_size = "8MB"
lock = true
lock_timeout = "10s"
range_enabled = true
[observability.access_log]
format = "json"
sinks = ["file"]
file = ${JSON.stringify(resolve(dir, "access.jsonl"))}
[admin]
enabled = true
listen = "${adminAddr}"
[admin.rbac]
enabled = true
[[admin.rbac.roles]]
name = "cache_inspector"
permissions = ["status:read", "observability:read", "cache:inspect"]
[[admin.rbac.roles]]
name = "cache_operator"
permissions = ["status:read", "observability:read", "cache:purge"]
[[admin.rbac.principals]]
name = "fixture-admin"
role = "admin"
token = "\${env:CACHE_FIXTURE_TOKEN}"
[[admin.rbac.principals]]
name = "fixture-inspector"
role = "cache_inspector"
token = "\${env:CACHE_FIXTURE_INSPECT}"
[[admin.rbac.principals]]
name = "fixture-operator"
role = "cache_operator"
token = "\${env:CACHE_FIXTURE_PURGE}"
[[servers]]
listen = "${listen}"
server_names = ["127.0.0.1"]
[[servers.locations]]
route_id = "cache-review"
match = { type = "prefix", path = "/" }
proxy_pass = "http://${upstream}"
cache = true
`;
    await writeFile(config, source, { mode: 0o600 });
    child = spawn(binary, ["serve", "-config", config, "-effective-version-key-file", versionKey], {
      cwd: dir, env, stdio: ["ignore", "ignore", "pipe"],
    });
    let logs = "";
    child.stderr?.on("data", (data: Buffer) => { logs = (logs + data.toString()).slice(-16384); });
    api = await request.newContext({ baseURL: adminURL, extraHTTPHeaders: { Authorization: `Bearer ${token}` } });
    const client = api;
    await expect.poll(async () => {
      if (child?.exitCode !== null) throw new Error(logs);
      try {
        return (await client.get("/readyz", { timeout: 500 })).status();
      } catch {
        return 0;
      }
    }, { timeout: 15_000 }).toBe(200);
    const cli = (verb: string, ...args: string[]): unknown => JSON.parse(execFileSync(binary, [
      verb, "--endpoint", adminURL, "--token-file", "-", "--json", "--timeout", "5s", ...args,
    ], { env, input: token, encoding: "utf8", timeout: 15_000 }));
    const managedApply = async (...args: string[]) => {
      const route = await client.post("/api/v1/routes/test", {
        data: { method: "GET", host: listen, path: "/review" },
      });
      expect(route.status(), await route.text()).toBe(200);
      const { base_version: baseVersion } = (await route.json()) as { base_version: string };
      expect(baseVersion).toBeTruthy();
      return cli("apply", "--base-version", baseVersion, "--poll-timeout", "10s", ...args);
    };
    if (authority === "managed") {
      expect(await managedApply("--adopt-external")).toMatchObject({ terminal: true, outcome: "no_change" });
    }
    const send = (path: string, id: string, auth = false) =>
      fetch(`http://${listen}${path}`, {
        headers: { "X-Request-ID": id, ...(auth ? { Authorization: "Bearer fixture-only" } : {}) },
      });
    const seed = await send("/review", "cache-review-seed");
    expect(await seed.text()).toBe("cache fixture\n");
    expect(await (await send("/control", "cache-control-seed")).text()).toBe("cache fixture\n");
    const url = `http://${listen}/review`;
    const selector = { kind: "exact_url", url, route_id: "cache-review" };
    await expect.poll(async () => {
      const inspected = await client.post("/api/v1/cache/inspect", { data: { selector } });
      expect(inspected.status()).toBe(200);
      return (await inspected.json()).inspection.resources.map((r: { freshness_state: string }) => r.freshness_state);
    }).toEqual(["stale"]);
    await page.setExtraHTTPHeaders({ Authorization: `Bearer ${token}` });
    await page.goto(`${adminURL}/operations/diagnose`);
    await selectDiagnostic(page, "cache");
    await page.getByLabel("Host (with port when not 80/443)").fill(listen);
    const leader = send("/range-refusal", "range-leader");
    await expect.poll(() => rangeLeaderStarted).toBe(true);
    const waiter = fetch(`http://${listen}/range-refusal`, {
      headers: {
        "X-Request-ID": "range-waiter",
        Authorization: "Bearer fixture-only",
        Range: "bytes=0-3",
      },
    });
    try {
      await expect.poll(async () => {
        const metrics = await client.get("/metrics");
        expect(metrics.status()).toBe(200);
        return (await metrics.text()).includes('jul_cache_fill_locks_total{outcome="wait"} 1');
      }, { timeout: 4_000 }).toBe(true);
    } finally {
      releaseRangeLeader();
      await Promise.allSettled([leader, waiter]);
    }
    expect(await (await leader).text()).toBe("range!\n");
    const partial = await waiter;
    expect(partial.status).toBe(206);
    expect(await partial.text()).toBe("rang");
    await page.getByLabel("Path (no query)").fill("/range-refusal");
    await page.getByLabel("Request ID (X-Request-ID)").fill("range-waiter");
    const refused = page.waitForResponse((res) => res.url().endsWith(diagnoseURL));
    await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
    const refusal = DiagnosisSchema.parse(await (await refused).json());
    expect(refusal.code).toBe("cache.reuse_refused_observed");
    await expect(page.getByLabel("Diagnosis finding")).toContainText(refusal.code);
    await expect(page.getByLabel("Cache decisions")).toContainText("fill_lock_not_reusable");
    expect(cli("diagnose", "--question", "cache", "--host", listen, "--path", "/range-refusal",
      "--request-id", "range-waiter")).toMatchObject({
      diagnosis: { code: refusal.code, scope: refusal.scope, target: refusal.target },
    });
    const lifecycleInput = { question: "lifecycle", method: "GET", host: listen, path: "/range-refusal", request_id: "range-waiter" };
    const followed = await client.post(diagnoseURL, { data: lifecycleInput });
    expect(followed.status(), await followed.text()).toBe(200);
    const lifecycleRefusal = DiagnosisSchema.parse(await followed.json());
    expect(lifecycleRefusal).toMatchObject({
      lifecycle: { route_id: "cache-review", status: 206, dispatch_state: "observed", cache_state: "observed" },
      evidence: expect.arrayContaining([
        expect.objectContaining({ decision: expect.objectContaining({ reason: "fill_lock_not_reusable", for_request: true }) }),
        expect.objectContaining({ decision: expect.objectContaining({ reason: "range_bypass", for_request: true }) }),
      ]),
    });
    expect(await (await send(stalePath, "stale-warm")).text()).toBe("cached before failure\n");
    await expect.poll(async () => {
      const inspected = await client.post("/api/v1/cache/inspect", {
        data: { selector: { ...selector, url: `http://${listen}${stalePath}` } },
      });
      expect(inspected.status()).toBe(200);
      return (await inspected.json()).inspection.resources.map((r: { freshness_state: string }) => r.freshness_state);
    }).toEqual(["expired"]);
    failStaleOrigin = true;
    const staleReply = await send(stalePath, "stale-after-error");
    expect(staleReply.status).toBe(200);
    expect(staleReply.headers.get("x-cache")).toBe("STALE");
    expect(await staleReply.text()).toBe("cached before failure\n");
    expect(staleFailures).toBe(1);
    const staleResult = await client.post(diagnoseURL, {
      data: { ...lifecycleInput, path: stalePath, request_id: "stale-after-error" },
    });
    expect(staleResult.status(), await staleResult.text()).toBe(200);
    expect(DiagnosisSchema.parse(await staleResult.json())).toMatchObject({
      lifecycle: { last_observed_stage: "cache", status: 200, dispatch_state: "observed", attempts_total: 1 },
      evidence: expect.arrayContaining([
        expect.objectContaining({ decision: expect.objectContaining({ reason: "stale_if_error_reuse", for_request: true }) }),
      ]),
    });
    for (let i = 0; i <= 256; i++) {
      const unrelated = await send("/control", "unrelated-cache-wrap");
      expect(unrelated.headers.get("x-cache")).toBe("HIT");
      await unrelated.text();
    }
    const queryCanary = "short-cut-private-query";
    const shortcutPath = "/shortcut//article";
    expect(await (await send(`${shortcutPath}?private=${queryCanary}`, "lifecycle-warm")).text()).toBe("cache fixture\n");
    const hit = await send(`${shortcutPath}?private=${queryCanary}`, "lifecycle-hit");
    expect(hit.headers.get("x-cache")).toBe("HIT");
    expect(await hit.text()).toBe("cache fixture\n");
    const hitInput = { ...lifecycleInput, path: shortcutPath, request_id: "lifecycle-hit" };
    const hitFinding = await client.post(diagnoseURL, { data: hitInput });
    expect(hitFinding.status(), await hitFinding.text()).toBe(200);
    const lifecycleHit = DiagnosisSchema.parse(await hitFinding.json());
    expect(lifecycleHit).toMatchObject({
      lifecycle: { route_id: "cache-review", status: 200, last_observed_stage: "cache", dispatch_state: "not_run", attempts_total: 0, cache_state: "observed" },
      cache_tool_context: { route_id: "cache-review", tag_ingestion_enabled: true },
      evidence: expect.arrayContaining([
        expect.objectContaining({ decision: expect.objectContaining({ reason: "fresh_hit", has_query: true, for_request: true }) }),
      ]),
    });
    expect(lifecycleHit.limitations).toEqual(expect.arrayContaining([expect.stringContaining("overwrote recent entries")]));
    expect(await hitFinding.text()).not.toContain(queryCanary);
    expect(cli("diagnose", "--question", "lifecycle", "--host", listen, "--path", shortcutPath,
      "--request-id", "lifecycle-hit")).toMatchObject({
      diagnosis: { scope: lifecycleHit.scope, target: lifecycleHit.target, lifecycle: lifecycleHit.lifecycle },
    });
    const cacheHitInput = { ...hitInput, question: "cache" };
    const cacheHitFinding = await client.post(diagnoseURL, { data: cacheHitInput });
    const directHit = DiagnosisSchema.parse(await cacheHitFinding.json());
    expect(directHit.cache_tool_context).toEqual(lifecycleHit.cache_tool_context);
    expect(directHit.limitations).toEqual(expect.arrayContaining([expect.stringContaining("overwrote decisions")]));
    const readOnlyHit = await client.post(diagnoseURL, {
      data: cacheHitInput, headers: { Authorization: `Bearer ${inspectToken}` },
    });
    expect(DiagnosisSchema.parse(await readOnlyHit.json()).cache_tool_context).toBeUndefined();
    await selectDiagnostic(page, "lifecycle");
    await page.getByLabel("Path (no query)").fill(hitInput.path);
    await page.getByLabel("Request ID (X-Request-ID)").fill(hitInput.request_id);
    await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
    await expect(page.getByLabel("Exact request lifecycle")).toContainText("Upstream dispatch: not run");
    await selectDiagnostic(page, "cache");
    await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
    const shortcutRequests: string[] = [];
    const purgePaths = /\/api\/v1\/cache\/purge(?:\/|$)/;
    await page.route(purgePaths, (route) => {
      shortcutRequests.push(route.request().url());
      return route.abort();
    });
    const [revalidated] = await Promise.all([
      page.waitForResponse((res) => res.url().endsWith(diagnoseURL), { timeout: 7_000 }),
      page.getByRole("button", { name: "Open Cache Invalidation" }).press("Enter"),
    ]);
    expect(revalidated.request().postData()).not.toContain(queryCanary);
    const invalidation = page.getByLabel("Scoped cache invalidation");
    await expect(invalidation).toContainText("cache-review");
    await expect(invalidation).toContainText(lifecycleHit.cache_tool_context!.host);
    for (const input of await invalidation.getByRole("textbox").all()) {
      await expect(input).toHaveValue("");
    }
    await invalidation.getByRole("combobox", { name: "Invalidation selector kind" }).selectOption("tag");
    await expect(invalidation.getByRole("textbox", { name: "Origin grouping tags" })).toHaveValue("");
    await expect(invalidation.getByText(/TAG_INGESTION_DISABLED/)).toHaveCount(0);
    expect(page.url()).not.toContain(queryCanary);
    expect(await page.evaluate(() => JSON.stringify(window.history.state))).not.toContain(queryCanary);
    expect(shortcutRequests).toEqual([]);
    await page.unroute(purgePaths);
    expect(await (await send("/review", "cache-review-request", true)).text()).toBe("cache fixture\n");
    await page.getByLabel("Path (no query)").fill("/review");
    await page.getByLabel("Request ID (X-Request-ID)").fill("cache-review-request");
    const diagnosed = page.waitForResponse((res) => res.url().endsWith(diagnoseURL));
    await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
    const observed = DiagnosisSchema.parse(await (await diagnosed).json());
    const cliResult = cli("diagnose", "--question", "cache", "--host", listen, "--path", "/review",
      "--request-id", "cache-review-request");
    expect(cliResult).toMatchObject({
      diagnosis: {
        code: observed.code, scope: observed.scope, target: observed.target,
        cache_purge_review: { selector }, provenance: { provider: "not_used" },
      },
    });
    const scoped = { question: "cache", method: "GET", host: listen, path: "/review", request_id: "cache-review-request" };
    const inspector = { Authorization: `Bearer ${inspectToken}` };
    const operator = { Authorization: `Bearer ${purgeToken}` };
    const inspectOnly = await client.post(diagnoseURL, { headers: inspector, data: scoped });
    expect(inspectOnly.status()).toBe(200);
    const inspectFinding = DiagnosisSchema.parse(await inspectOnly.json());
    expect(inspectFinding.code).toBe(observed.code);
    expect(inspectFinding.cache_purge_review).toBeUndefined();
    expect((await client.post("/api/v1/cache/purge/preview", { headers: inspector, data: { selector } })).status()).toBe(403);
    const purgeOnly = await client.post(diagnoseURL, { headers: operator, data: scoped });
    expect(purgeOnly.status()).toBe(200);
    const purgeFinding = DiagnosisSchema.parse(await purgeOnly.json());
    expect(purgeFinding.code).toBe("evidence.permission_denied");
    expect(purgeFinding.cache_purge_review).toBeUndefined();
    expect((await client.post("/api/v1/cache/inspect", { headers: operator, data: { selector } })).status()).toBe(403);
    const insufficient = await client.post(diagnoseURL, { data: { ...scoped, request_id: "missing-cache-request" } });
    expect(insufficient.status()).toBe(200);
    expect(DiagnosisSchema.parse(await insufficient.json()).cache_purge_review).toBeUndefined();
    for (let i = 0; i < 2; i++) {
      expect(await (await send("/ambiguous", "cache-duplicate", true)).text()).toBe("cache fixture\n");
    }
    const ambiguous = await client.post(diagnoseURL, {
      data: { ...scoped, path: "/ambiguous", request_id: "cache-duplicate" },
    });
    expect(ambiguous.status(), await ambiguous.text()).toBe(200);
    const ambiguousFinding = DiagnosisSchema.parse(await ambiguous.json());
    expect(ambiguousFinding).toMatchObject({ code: "evidence.ambiguous", conclusion: "unknown" });
    expect(ambiguousFinding.cache_purge_review).toBeUndefined();
    await expect(page.getByLabel("Diagnosis finding")).toContainText("cache.not_stored_observed");
    await expect(page.getByLabel("Cache decisions")).toContainText("auth_reuse_restricted");
    await expect(page.getByLabel("Cache decisions")).toContainText("response_no_store");
    await page.getByText("Review exact URL cache invalidation", { exact: true }).press("Enter");
    const preview = page.waitForResponse((res) => res.url().endsWith("/cache/purge/preview"));
    await page.getByRole("button", { name: "Preview invalidation scope" }).press("Enter");
    const reviewed = await preview;
    expect(reviewed.status()).toBe(200);
    const diagnosisToken = observed.cache_purge_review?.token;
    expect(diagnosisToken).toBeTruthy();
    expect(reviewed.request().postDataJSON()).toMatchObject({ selector, diagnosis_token: diagnosisToken });
    const prepared: { preview_token: string } = await reviewed.json();
    expect(prepared).toMatchObject({ broad_scope: false, matched_resources: 1 });
    const broadened = await client.post("/api/v1/cache/purge", {
      headers: { "Idempotency-Key": randomUUID() },
      data: {
        selector: { kind: "host", host: listen },
        preview_token: prepared.preview_token,
        confirm_broad: true,
      },
    });
    expect(broadened.status(), await broadened.text()).toBe(409);
    expect(await broadened.json()).toMatchObject({ error: { code: "stale_evidence" } });
    const broadWithoutOptIn = await client.post("/api/v1/cache/purge", {
      headers: { "Idempotency-Key": randomUUID() },
      data: { selector: { kind: "host", host: listen } },
    });
    expect(broadWithoutOptIn.status(), await broadWithoutOptIn.text()).toBe(400);
    expect(await broadWithoutOptIn.json()).toMatchObject({ error: { details: { field: "confirm_broad" } } });
    const purged = page.waitForResponse((res) => res.url().endsWith("/cache/purge"));
    await page.getByRole("button", { name: "Confirm & invalidate" }).press("Enter");
    const applied = await purged;
    expect(applied.status()).toBe(200);
    expect(applied.request().postDataJSON()).toMatchObject({ selector, preview_token: prepared.preview_token });
    expect(applied.request().headers()["idempotency-key"]).toBeTruthy();
    expect(await applied.json()).toMatchObject({ state: "succeeded", terminal: true });
    await expect(page.getByLabel("Invalidation execution result")).toContainText("effective");
    for (const [path, id, expected] of [
      ["/review", "cache-review-refill", "MISS"],
      ["/review", "cache-review-hit", "HIT"],
      ["/control", "cache-control-hit", "HIT"],
    ]) {
      const sent = await send(path, id);
      expect(await sent.text()).toBe("cache fixture\n");
      expect(sent.headers.get("x-cache")).toBe(expected);
    }
    const nativePreview = () => client.post("/api/v1/cache/purge/preview", {
      data: { selector, diagnosis_token: diagnosisToken },
    });
    const beforeReload = await nativePreview();
    expect(beforeReload.status(), await beforeReload.text()).toBe(200);
    const approval = await beforeReload.json();
    const changedSource = source.replace(`proxy_pass = "http://${upstream}"`, `proxy_pass = "http://${upstream}/changed"`);
    if (authority === "managed") {
      const candidate = resolve(dir, "candidate.toml");
      await writeFile(candidate, changedSource, { mode: 0o600 });
      expect(await managedApply("--config", candidate)).toMatchObject({ terminal: true, outcome: "applied_live" });
    } else {
      await writeFile(config, changedSource, { mode: 0o600 });
      expect(child.kill("SIGHUP")).toBe(true);
    }
    const staleFinding = async () => {
      const response = await client.post(diagnoseURL, { data: scoped });
      expect(response.status(), await response.text()).toBe(200);
      return DiagnosisSchema.parse(await response.json());
    };
    await expect.poll(async () => (await staleFinding()).target.generation).not.toBe(observed.target.generation);
    const stalePreview = await nativePreview();
    expect(stalePreview.status(), await stalePreview.text()).toBe(409);
    expect(await stalePreview.json()).toMatchObject({ error: { code: "stale_evidence" } });
    const staleApproval = await client.post("/api/v1/cache/purge", {
      headers: { "Idempotency-Key": randomUUID() },
      data: { selector, preview_token: approval.preview_token },
    });
    expect(staleApproval.status(), await staleApproval.text()).toBe(409);
    expect(await staleApproval.json()).toMatchObject({ error: { code: "stale_evidence" } });
    const stale = await staleFinding();
    expect(stale.code).toBe("evidence.stale_generation");
    expect(stale.cache_purge_review).toBeUndefined();
  } finally {
    await api?.dispose();
    if (child && child.exitCode === null) {
      const exited = new Promise<void>((ok) => child?.once("exit", () => ok()));
      child.kill("SIGTERM");
      const timer = setTimeout(() => child?.kill("SIGKILL"), 5000);
      await exited;
      clearTimeout(timer);
    }
    if (origin.listening) await close(origin);
    await rm(dir, { recursive: true, force: true });
  }
}

for (const authority of ["file_owned", "managed"] as const) {
  test(`Client TLS Diagnose separates installed material and an explicit handshake (${authority})`, async ({ page }, testInfo) => {
    await clientTLSJourney(page, testInfo, authority);
  });
}

for (const authority of ["managed", "file_owned"] as const)
test(`WASM revision review and native publication (${authority})`, async ({ page }) => {
  test.setTimeout(150_000);
  page.setDefaultTimeout(12_000);
  const root = resolve(import.meta.dirname, "../../../..");
  const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-wasm-review-"));
  const binary = resolve(process.env.JUL_WASM_CONSOLE_BIN ?? resolve(dir, "jul"));
  const token = randomUUID();
  const reader = randomUUID();
  const env = {
    ...Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith("JUL_"))),
    JUL_EFFECTIVE_VERSION_KEY_FILE: resolve(dir, "version.key"),
    WASM_FIXTURE_TOKEN: token,
    WASM_FIXTURE_READER: reader,
  };
  const freeAddress = async () => {
    const socket = createServer();
    await new Promise<void>((ok, fail) => {
      socket.once("error", fail);
      socket.listen(0, "127.0.0.1", ok);
    });
    const addr = socket.address();
    await new Promise<void>((ok, fail) => socket.close((err) => err ? fail(err) : ok()));
    if (!addr || typeof addr === "string") throw new Error("Fixture listener has no address");
    return `127.0.0.1:${addr.port}`;
  };
  const host = await freeAddress();
  let adminAddr = await freeAddress();
  while (adminAddr === host) adminAddr = await freeAddress();
  const adminURL = `http://${adminAddr}`;
  const api = await request.newContext({ baseURL: adminURL, extraHTTPHeaders: { Authorization: `Bearer ${token}` } });
  const traffic = await request.newContext({ baseURL: `http://${host}` });
  let child: ReturnType<typeof spawn> | undefined;
  let logs = "";
  try {
    if (!process.env.JUL_WASM_CONSOLE_BIN) {
      execFileSync("go", ["build", "-tags", "console wasmplugins", "-o", binary, "./cmd/jul"], { cwd: root, env, timeout: 120_000 });
    }
    const run = (args: string[]) => execFileSync(binary, args, { cwd: dir, env, input: token, encoding: "utf8", timeout: 15_000 });
    const remoteArgs = (command: string, ...args: string[]) => [
      command, "--endpoint", adminURL, "--token-file", "-", "--json", ...args,
    ];
    const remote = (command: string, ...args: string[]) => JSON.parse(run(remoteArgs(command, ...args)));
    run(["version-key", "init"]);
    // Minimal jul-abi/v1 guests: continue normally, or exit during handle_request.
    const header = "0061736d01000000";
    const exported = "0712010e68616e646c655f7265717565737400";
    const priorBytes = Buffer.from(header + "0105016000017f030201000503010001" + exported + "000a0601040041010b", "hex");
    const failedBytes = Buffer.from(header + "01090260017f006000017f02240116776173695f736e617073686f745f70726576696577310970726f635f657869740000030201010503010001" + exported + "010a0a0108004107100041000b", "hex");
    expect(WebAssembly.validate(priorBytes)).toBe(true);
    expect(WebAssembly.validate(failedBytes)).toBe(true);
    const digest = (buf: Buffer) => `sha256:${createHash("sha256").update(buf).digest("hex")}`;
    const uploadDir = resolve(dir, "uploads");
    const seed = resolve(dir, "seed.wasm");
    await writeFile(seed, priorBytes, { mode: 0o600 });
    const configPath = resolve(dir, "jul.toml");
    const source = (path: string, pin: string, mode: "managed" | "file_owned" = "managed", accessLog = true) => `
[global]
config_authority = "${mode}"
[admin]
enabled = true
listen = "${adminAddr}"
console = true
history_dir = ${JSON.stringify(resolve(dir, "history"))}
plugin_upload_enabled = true
plugin_upload_dir = ${JSON.stringify(uploadDir)}
plugin_upload_max_size = 1
rate_limit_read_per_min = 6000
[admin.rbac]
enabled = true
[[admin.rbac.roles]]
name = "fixture-reader"
permissions = ["status:read", "observability:read"]
[[admin.rbac.principals]]
name = "fixture-admin"
role = "admin"
token = "\${env:WASM_FIXTURE_TOKEN}"
[[admin.rbac.principals]]
name = "fixture-reader"
role = "fixture-reader"
token = "\${env:WASM_FIXTURE_READER}"
[observability.access_log]
${accessLog ? "" : "enabled = false"}
sinks = ["file"]
file = ${JSON.stringify(resolve(dir, "access.log"))}
format = "json"
[plugins.guest]
path = ${JSON.stringify(path)}
sha256 = "${pin}"
type = "middleware"
[[servers]]
listen = "${host}"
[[servers.locations]]
match = { type = "exact", path = "/guest" }
route_id = "guest-route"
plugins = ["guest"]
return = 204
[[servers.locations]]
match = { type = "exact", path = "/control" }
route_id = "control-route"
return = 203
`;
    await writeFile(configPath, source(seed, digest(priorBytes)), { mode: 0o600 });
    const start = async () => {
      child = spawn(binary, ["serve", "-config", configPath], { cwd: dir, env, stdio: ["ignore", "ignore", "pipe"] });
      child.stderr?.on("data", (data: Buffer) => { logs = (logs + data.toString()).slice(-16384); });
      await expect.poll(async () => {
        if (child?.exitCode !== null) throw new Error(logs);
        return (await api.get("/readyz", { timeout: 500 }).catch(() => undefined))?.status();
      }, { timeout: 15_000 }).toBe(200);
    };
    await start();
    const base = async () => {
      const result = await api.post("/api/v1/routes/test", { data: { method: "GET", host, path: "/guest" } });
      expect(result.status(), await result.text()).toBe(200);
      return (await result.json()).base_version as string;
    };
    const apply = async (...args: string[]) => remote("apply", "--base-version", await base(), "--poll-timeout", "10s", ...args);
    const publish = async (path: string, pin: string, accessLog = true) => {
      const candidate = resolve(dir, "candidate.toml");
      await writeFile(candidate, source(path, pin, "managed", accessLog), { mode: 0o600 });
      const receipt = await apply("--config", candidate);
      expect(receipt).toMatchObject({ terminal: true, outcome: "applied_live" });
      return receipt;
    };
    const upload = async (name: string, buffer: Buffer) => {
      const result = await api.post("/api/plugins/upload", { multipart: { wasm: { name, mimeType: "application/wasm", buffer } } });
      expect(result.ok(), await result.text()).toBe(true);
      return (await result.json()).path as string;
    };
    expect(await apply("--adopt-external")).toMatchObject({ terminal: true });
    const prior = await upload("prior.wasm", priorBytes);
    const failed = await upload("failed.wasm", failedBytes);
    await publish(prior, digest(priorBytes));
    expect((await traffic.get("/guest")).status()).toBe(204);
    const replaced = await publish(failed, digest(failedBytes));
    const history = await (await api.get("/api/v1/config/history")).json();
    const historyID = history.entries.find((item: { apply_id?: string }) => item.apply_id === replaced.apply_id)?.id;
    expect(historyID).toBeTruthy();
    if (authority === "file_owned") {
      const stopped = new Promise<void>((ok) => child?.once("exit", () => ok()));
      expect(child?.kill("SIGTERM")).toBe(true);
      await stopped;
      await writeFile(configPath, source(failed, digest(failedBytes), authority), { mode: 0o600 });
      await start();
    }
    const failure = await traffic.get("/guest");
    const requestID = failure.headers()["x-request-id"];
    expect(failure.status()).toBe(500);
    expect(requestID).toBeTruthy();
    expect((await traffic.get("/control")).status()).toBe(203);
    const accessLog = resolve(dir, "access.log");
    const accessBeforeReview = await readFile(accessLog, "utf8");
    const stateBeforeReview = await readFile(configPath, "utf8");
    const cli = remote("diagnose", "--host", host, "--path", "/guest", "--request-id", requestID);
    const finding = DiagnosisSchema.parse(cli.diagnosis);
    expect(finding).toMatchObject({ provenance: { provider: "not_used" } });
    expect(finding.evidence).toEqual(expect.arrayContaining([expect.objectContaining({
      plugin_outcome: expect.objectContaining({ digest: digest(failedBytes), outcome: "guest_exit" }),
    })]));
    const selective = {
      recipe: "plugin_revision",
      intent: { owner_reference: "fixture-owner", plugin_revision: {
        history_id: historyID, filename: "prior.wasm", digest: digest(priorBytes),
      } },
    };
    const reviewReq = { action: "review", finding, selective };
    const proposalURL = "/api/v1/diagnose/proposal";
    const denied = await api.post(proposalURL, { data: reviewReq, headers: { Authorization: `Bearer ${reader}` } });
    expect(denied.status(), await denied.text()).toBe(403);
    for (const invalid of [{ filename: "missing.wasm" }, { digest: digest(failedBytes) }]) {
      const refusal = await api.post(proposalURL, { data: {
        ...reviewReq, selective: { ...selective, intent: {
          ...selective.intent, plugin_revision: { ...selective.intent.plugin_revision, ...invalid },
        } },
      } });
      expect(refusal.status(), await refusal.text()).toBe(409);
    }
    const reviewResp = await api.post(proposalURL, { data: reviewReq });
    expect(reviewResp.status(), await reviewResp.text()).toBe(200);
    const review = await reviewResp.json();
    const diagnosisFile = resolve(dir, "diagnosis.json");
    const reviewFile = resolve(dir, "review.json");
    await writeFile(diagnosisFile, JSON.stringify(cli), { mode: 0o600 });
    const cliReview = remote("propose", "--diagnosis-file", diagnosisFile, "--recipe", "plugin_revision",
      "--owner-reference", "fixture-owner", "--history-id", historyID, "--staged-module", "prior.wasm", "--module-digest", digest(priorBytes));
    expect(cliReview.proposal.assessment.diff).toEqual(review.assessment.diff);
    await writeFile(reviewFile, JSON.stringify(cliReview), { mode: 0o600 });
    const cliExport = remote("propose", "--diagnosis-file", diagnosisFile, "--review-file", reviewFile, "--export");
    await page.setExtraHTTPHeaders({ Authorization: `Bearer ${token}` });
    await page.goto(`${adminURL}/operations/diagnose`);
    await selectDiagnostic(page, "route");
    await page.getByLabel("Host (with port when not 80/443)").fill(host);
    await page.getByLabel("Path (no query)").fill("/guest");
    await page.getByLabel("Request ID (X-Request-ID)").fill(requestID);
    const lifecycleRequest = await api.post(diagnoseURL, {
      data: { question: "lifecycle", method: "GET", host, path: "/guest", request_id: requestID },
    });
    expect(lifecycleRequest.status(), await lifecycleRequest.text()).toBe(200);
    const lifecycle = DiagnosisSchema.parse(await lifecycleRequest.json());
    expect(lifecycle).toMatchObject({
      lifecycle: { route_id: "guest-route", status: 500, last_observed_stage: "wasm" },
      evidence: expect.arrayContaining([
        expect.objectContaining({ plugin_outcome: expect.objectContaining({
          plugin: "guest", digest: digest(failedBytes), outcome: "guest_exit",
        }) }),
      ]),
    });
    const lifecycleCLI = remote("diagnose", "--question", "lifecycle", "--host", host, "--path", "/guest", "--request-id", requestID);
    const fields = { scope: lifecycle.scope, target: lifecycle.target, evidence: lifecycle.evidence, lifecycle: lifecycle.lifecycle };
    expect(lifecycleCLI.diagnosis).toMatchObject(fields);
    await selectDiagnostic(page, "lifecycle");
    const lifecycleConsole = page.waitForResponse((res) => res.url().endsWith(diagnoseURL));
    await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
    expect(DiagnosisSchema.parse(await (await lifecycleConsole).json())).toMatchObject(fields);
    await expect(page.getByLabel("Exact request lifecycle")).toContainText("500");
    await expect(page.getByLabel("Exact request lifecycle")).toContainText("Last observed stage: wasm");
    await expect(page.getByText(/WASM guest_exit/)).toBeVisible();
    await selectDiagnostic(page, "route");
    await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
    await expect(page.getByText(/WASM guest_exit/)).toBeVisible();
    await page.getByLabel("Operator-confirmed owner or approval reference").fill("fixture-owner");
    await page.getByLabel("Prior managed History snapshot ID").fill(historyID);
    await page.getByLabel("Staged WASM filename").fill("prior.wasm");
    await page.getByLabel("Approved module SHA-256 digest").fill(digest(priorBytes));
    const browserProposal = (button: string) => Promise.all([
      page.waitForResponse((res) => res.url().endsWith(proposalURL)),
      page.getByRole("button", { name: button, exact: true }).press("Enter"),
    ]).then(([res]) => res);
    const browserReview = await browserProposal("Review correction");
    expect(browserReview.status(), await browserReview.text()).toBe(200);
    expect((await browserReview.json()).assessment.diff).toEqual(review.assessment.diff);
    const browserExport = await browserProposal("Revalidate and export patch");
    expect(browserExport.status(), await browserExport.text()).toBe(200);
    const handoff = await browserExport.json();
    expect(handoff.patch_operation).toEqual(cliExport.proposal.patch_operation);
    expect(await base()).toBe(review.base_version);
    expect(await readFile(accessLog, "utf8")).toBe(accessBeforeReview);
    expect(await readFile(configPath, "utf8")).toBe(stateBeforeReview);
    expect(await (await api.get("/api/v1/config/history")).json()).toEqual(history);
    const [nativePreview] = await Promise.all([
      page.waitForResponse((res) => res.url().endsWith("/api/config/patch/preview")),
      page.getByRole("button", { name: "Open native configuration review" }).press("Enter"),
    ]);
    expect(nativePreview.status(), await nativePreview.text()).toBe(200);
    expect((await nativePreview.json()).diff.modifications).toEqual(review.assessment.diff.modifications);
    await expect(page).toHaveURL(/\/config$/);
    const patch = {
      base_version: review.base_version,
      ops: [handoff.patch_operation],
      proposal_review: browserExport.request().postDataJSON(),
    };
    const preview = await api.post("/api/config/patch/preview", { data: patch });
    expect(preview.status(), await preview.text()).toBe(200);
    const plan = await preview.json();
    expect(plan.diff.modifications).toEqual(review.assessment.diff.modifications);
    expect(plan.proposal_sharing_acknowledgement).toBeTruthy();
    await writeFile(prior, failedBytes, { mode: 0o600 });
    const changed = await api.post("/api/config/patch/preview", { data: patch });
    expect(changed.status(), await changed.text()).toBe(409);
    await writeFile(prior, priorBytes, { mode: 0o600 });
    const publication = await api.post("/api/v1/config/patch/apply", {
      data: { ...patch, proposal_sharing_acknowledgement: plan.proposal_sharing_acknowledgement },
    });
    const ownerPublish = async (text: string, status: number) => {
      const next = resolve(dir, "next.toml");
      await writeFile(next, text, { mode: 0o600 });
      run(["check", "-config", next]);
      await rename(next, configPath);
      expect(child?.kill("SIGHUP")).toBe(true);
      await expect.poll(async () => (await traffic.get("/guest")).status(), { timeout: 10_000 }).toBe(status);
    };
    if (authority === "managed") {
      expect(publication.ok(), await publication.text()).toBe(true);
      const { apply_id: applyID } = await publication.json();
      expect(applyID).toBeTruthy();
      await expect.poll(async () => (await (await api.get(`/api/v1/config/applies/${applyID}`)).json()).outcome).toBe("applied_live");
    } else {
      expect(publication.status(), await publication.text()).toBe(409);
      expect(await publication.json()).toMatchObject({ error: { code: "config_authority_read_only" } });
      expect(await readFile(configPath, "utf8")).toBe(stateBeforeReview);
      const candidate = await api.post("/api/config/patch/candidate", { data: patch });
      expect(candidate.status(), await candidate.text()).toBe(200);
      await ownerPublish((await candidate.json()).candidate, 204);
    }
    const installed = async (pin: string) => {
      const result = await api.get("/api/plugins");
      expect(result.status(), await result.text()).toBe(200);
      expect((await result.json()).plugins).toEqual(expect.arrayContaining([
        expect.objectContaining({ name: "guest", pinned: true, digest: pin }),
      ]));
    };
    await installed(digest(priorBytes));
    expect((await traffic.get("/guest")).status()).toBe(204);
    expect((await traffic.get("/control")).status()).toBe(203);
    const stale = await api.post("/api/config/patch/preview", { data: patch });
    expect(stale.status(), await stale.text()).toBe(409);
    if (authority === "managed") {
      await publish(failed, digest(failedBytes));
    } else {
      await ownerPublish(stateBeforeReview, 500);
    }
    await installed(digest(failedBytes));
    expect((await traffic.get("/guest")).status()).toBe(500);
    expect((await traffic.get("/control")).status()).toBe(203);
    const diagnosePluginRequest = async (id: string) => {
      const result = await api.post(diagnoseURL, {
        data: { method: "GET", host, path: "/guest", request_id: id },
      });
      expect(result.status(), await result.text()).toBe(200);
      return DiagnosisSchema.parse(await result.json());
    };
    const compareWithoutHandoff = async (id: string, expectedText: RegExp) => {
      const native = await diagnosePluginRequest(id);
      const cli = DiagnosisSchema.parse(remote("diagnose", "--host", host, "--path", "/guest", "--request-id", id).diagnosis);
      const evidence = { code: native.code, conclusion: native.conclusion, evidence: native.evidence };
      expect(cli).toMatchObject(evidence);
      await page.goto(`${adminURL}/operations/diagnose`);
      await selectDiagnostic(page, "route");
      await page.getByLabel("Host (with port when not 80/443)").fill(host);
      await page.getByLabel("Path (no query)").fill("/guest");
      await page.getByLabel("Request ID (X-Request-ID)").fill(id);
      const [result] = await Promise.all([
        page.waitForResponse((res) => res.url().endsWith(diagnoseURL)),
        page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter"),
      ]);
      expect(result.status(), await result.text()).toBe(200);
      expect(DiagnosisSchema.parse(await result.json())).toMatchObject(evidence);
      await expect(page.getByRole("article", { name: "Diagnosis finding" })).toContainText(expectedText);
      await expect(page.getByRole("button", { name: "Review correction" })).toHaveCount(0);
      const refused = await api.post(proposalURL, { data: { ...reviewReq, finding: native } });
      expect(refused.status(), await refused.text()).toBe(409);
      return native;
    };
    const missingRequest = randomUUID();
    const missing = await compareWithoutHandoff(missingRequest, /no access record carries request ID/);
    expect(missing.code).toBe("evidence.observation_unavailable");
    expect(missing.evidence.some((ev) => ev.plugin_outcome)).toBe(false);

    // A plain trap has no typed guest exit; it cannot qualify a revision.
    const trapBytes = Buffer.from(header + "0105016000017f030201000503010001" + exported + "000a05010300000b", "hex");
    expect(WebAssembly.validate(trapBytes)).toBe(true);
    const trap = await upload("trap.wasm", trapBytes);
    if (authority === "managed") {
      await publish(trap, digest(trapBytes));
    } else {
      await ownerPublish(source(trap, digest(trapBytes), authority), 500);
    }
    const runtimeFailure = async () => {
      const response = await traffic.get("/guest");
      expect(response.status()).toBe(500);
      const id = response.headers()["x-request-id"];
      if (!id) throw new Error("Guest response did not include a request ID");
      return id;
    };
    await expect.poll(async () => (await diagnosePluginRequest(await runtimeFailure())).evidence
      .find((ev) => ev.plugin_outcome)?.plugin_outcome?.outcome).toBe("unattributed_call_failure");
    const unattributed = await compareWithoutHandoff(await runtimeFailure(), /WASM unattributed_call_failure/);
    expect(unattributed.evidence).toEqual(expect.arrayContaining([expect.objectContaining({
      plugin_outcome: expect.objectContaining({ digest: digest(trapBytes), outcome: "unattributed_call_failure" }),
    })]));
    if (authority === "managed") {
      await publish(failed, digest(failedBytes), false);
    } else {
      await ownerPublish(source(failed, digest(failedBytes), authority, false), 500);
    }
    await expect.poll(async () => (await diagnosePluginRequest(missingRequest)).summary).toContain("access records are disabled");
    const disabled = await compareWithoutHandoff(await runtimeFailure(), /access records are disabled/);
    expect(disabled.code).toBe("evidence.observation_unavailable");
    expect(disabled.evidence.some((ev) => ev.plugin_outcome)).toBe(false);
    await installed(digest(failedBytes));
    expect((await traffic.get("/control")).status()).toBe(203);
    if (authority === "file_owned") return;
    // This valid v1 module compiles but traps at native activation.
    const activationBytes = Buffer.from(header + "0108026000006000017f03030200010503010001" + exported + "010801000a0a020300000b040041010b", "hex");
    expect(WebAssembly.validate(activationBytes)).toBe(true);
    const activation = await upload("activation.wasm", activationBytes);
    const rejectedCandidate = resolve(dir, "rejected.toml");
    await writeFile(rejectedCandidate, source(activation, digest(activationBytes)), { mode: 0o600 });
    const rejected = spawnSync(binary, remoteArgs("apply", "--base-version", await base(),
      "--poll-timeout", "10s", "--config", rejectedCandidate), { cwd: dir, env, input: token, encoding: "utf8", timeout: 15_000 });
    expect(rejected.error).toBeUndefined();
    expect(rejected.status).not.toBe(0);
    const refusal = JSON.parse(rejected.stdout);
    expect(refusal).toMatchObject({ ok: false, outcome: null, error: { code: "invalid_request" } });
    expect(refusal).not.toHaveProperty("apply_id");
    const ref = refusal.error.details.diagnosis_ref;
    expect(ref).toMatch(/^preflight_[a-f0-9]{32}$/);
    const query = { question: "reload", apply_id: ref };
    const answer = await api.post("/api/v1/diagnose", { data: query });
    expect(answer.status(), await answer.text()).toBe(200);
    const rejectionFinding = DiagnosisSchema.parse(await answer.json());
    expect(rejectionFinding).toMatchObject({
      code: "reload.preflight_rejected", conclusion: "observed",
      reload: {
        apply_id: ref, terminal: true, persisted: false, published: false, failed_phase: "preflight",
        plugin_failure: { plugin: "guest", digest: digest(activationBytes), outcome: "module_activation_failed" },
      },
    });
    expect(rejectionFinding.evidence.some((ev) => ev.plugin_outcome)).toBe(false);
    expect(remote("diagnose", "--question", "reload", "--apply-id", ref)).toMatchObject({
      diagnosis: { code: rejectionFinding.code, reload: rejectionFinding.reload },
    });
    const deniedPreflight = await api.post("/api/v1/diagnose", {
      headers: { Authorization: `Bearer ${reader}` }, data: query,
    });
    expect(DiagnosisSchema.parse(await deniedPreflight.json()).reload?.plugin_failure).toBeUndefined();
    await page.goto(`${adminURL}/operations/diagnose`);
    await selectDiagnostic(page, "reload");
    await page.getByLabel("Exact managed apply ID").fill(ref);
    await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
    await expect(page.getByLabel("Exact apply receipt")).toContainText("Managed preflight rejection");
    await expect(page.getByLabel("Exact apply receipt")).toContainText("module_activation_failed");
    await installed(digest(failedBytes));
    expect((await traffic.get("/guest")).status()).toBe(500);
    expect((await traffic.get("/control")).status()).toBe(203);
  } finally {
    if (child && child.exitCode === null && child.signalCode === null) {
      const closed = new Promise<void>((ok) => child?.once("exit", () => ok()));
      child.kill("SIGTERM");
      await closed;
    }
    await api.dispose();
    await traffic.dispose();
    await rm(dir, { recursive: true, force: true });
  }
});

async function clientTLSJourney(page: Page, testInfo: TestInfo, authority: "file_owned" | "managed") {
  test.setTimeout(150_000);
  page.setDefaultTimeout(12_000);
  const root = resolve(import.meta.dirname, "../../../..");
  const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-client-tls-"));
  const binary = resolve(process.env.JUL_S1_CONSOLE_BIN ?? resolve(dir, "jul"));
  const lean = resolve(process.env.JUL_SELECTIVE_LEAN_BIN ?? resolve(dir, "jul-lean"));
  const token = randomUUID();
  const reader = randomUUID();
  const env = {
    ...Object.fromEntries(
      Object.entries(process.env).filter(
        ([name]) => !name.startsWith("JUL_") && !/^(https?|all|no)_proxy$/i.test(name),
      ),
    ),
    TLS_FIXTURE_ADMIN: token,
    TLS_FIXTURE_READER: reader,
  };
  const ports = new Set<number>();
  const address = async () => {
    const socket = createServer();
    await new Promise<void>((ok, fail) => {
      socket.once("error", fail);
      socket.listen(0, "127.0.0.1", ok);
    });
    const addr = socket.address();
    await new Promise<void>((ok, fail) => socket.close((err) => (err ? fail(err) : ok())));
    if (!addr || typeof addr === "string") throw new Error("Missing fixture listener");
    if (ports.has(addr.port)) throw new Error("Fixture ports collided");
    ports.add(addr.port);
    return `127.0.0.1:${addr.port}`;
  };
  let child: ReturnType<typeof spawn> | undefined;
  let api: APIRequestContext | undefined;
  let statusOnly: APIRequestContext | undefined;
  const sni = "client-tls.fixture";
  try {
    for (const [path, tagged, supplied] of [
      [binary, true, process.env.JUL_S1_CONSOLE_BIN],
      [lean, false, process.env.JUL_SELECTIVE_LEAN_BIN],
    ] as const) {
      if (!supplied) {
        execFileSync("go", ["build", ...(tagged ? ["-tags", "console"] : []), "-o", path, "./cmd/jul"], {
          cwd: root, env, timeout: 120_000,
        });
      }
    }
    const listen = await address();
    const adminURL = `http://${await address()}`;
    const cert = resolve(dir, "leaf.pem");
    const key = resolve(dir, "leaf.key");
    const rotate = () =>
      execFileSync("openssl", [
        "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes",
        "-keyout", key, "-out", cert, "-days", "1", "-subj", `/CN=${sni}`,
        "-addext", `subjectAltName=DNS:${sni}`,
      ], { timeout: 10_000, stdio: "pipe" });
    rotate();
    const configPath = resolve(dir, "jul.toml");
    const versionKey = resolve(dir, "version.key");
    execFileSync(binary, ["version-key", "init", "-file", versionKey], { env });
    const source = `
[global]
config_authority = "${authority}"
[admin]
enabled = true
listen = "${adminURL.slice(7)}"
rate_limit_read_per_min = 6000
[admin.rbac]
enabled = true
[[admin.rbac.roles]]
name = "tls_reader"
permissions = ["status:read"]
[[admin.rbac.principals]]
name = "fixture-admin"
role = "admin"
token = "\${env:TLS_FIXTURE_ADMIN}"
[[admin.rbac.principals]]
name = "fixture-reader"
role = "tls_reader"
token = "\${env:TLS_FIXTURE_READER}"
[[servers]]
listen = "${listen}"
server_names = ["${sni}"]
[servers.tls]
enabled = true
cert = ${JSON.stringify(cert)}
key = ${JSON.stringify(key)}
[[servers.locations]]
match = { type = "prefix", path = "/" }
return = 204
`;
    await writeFile(configPath, source, { mode: 0o600 });
    execFileSync(binary, ["check", "-config", configPath], { env, timeout: 10_000 });
    child = spawn(binary, ["serve", "-config", configPath, "-effective-version-key-file", versionKey], {
      cwd: dir, env, stdio: ["ignore", "ignore", "pipe"],
    });
    let logs = "";
    child.stderr?.on("data", (data: Buffer) => { logs = (logs + data.toString()).slice(-16384); });
    const client = await request.newContext({ baseURL: adminURL, timeout: 5000, extraHTTPHeaders: { Authorization: `Bearer ${token}` } });
    api = client;
    statusOnly = await request.newContext({ baseURL: adminURL, extraHTTPHeaders: { Authorization: `Bearer ${reader}` } });
    await expect.poll(async () => {
      if (child?.exitCode !== null) throw new Error(logs);
      try {
        return (await client.get("/readyz", { timeout: 500 })).status();
      } catch {
        return 0;
      }
    }, { timeout: 15_000 }).toBe(200);
    const managedApply = async (...args: string[]) => {
      const route = await client.post("/api/v1/routes/test", {
        data: { method: "GET", host: sni, path: "/" },
      });
      expect(route.status(), await route.text()).toBe(200);
      const { base_version: baseVersion } = (await route.json()) as { base_version: string };
      expect(baseVersion).toBeTruthy();
      return JSON.parse(execFileSync(lean, [
        "apply", "--endpoint", adminURL, "--token-file", "-", "--json", "--timeout", "5s",
        "--base-version", baseVersion, "--poll-timeout", "10s", ...args,
      ], { env, input: token, timeout: 15_000, encoding: "utf8" })) as {
        apply_id: string; terminal: boolean; outcome: string;
      };
    };
    if (authority === "managed") {
      expect(await managedApply("--adopt-external")).toMatchObject({ terminal: true, outcome: "no_change" });
    }
    const capabilities = await client.get("/api/v1/capabilities");
    expect(capabilities.status()).toBe(200);
    expect(await capabilities.json()).toMatchObject({ build: { acme: false } });
    const native = async (name: string, check = false, listener = listen) => {
      const data = { question: "tls", listen: listener, sni: name, ...(check ? { tls_check: true } : {}) };
      const response = await client.post(diagnoseURL, { data });
      expect(response.status(), await response.text()).toBe(200);
      return DiagnosisSchema.parse(await response.json());
    };
    const cli = (name: string, check: boolean, listener: string) => {
      const raw = execFileSync(lean, [
        "diagnose", "--endpoint", adminURL, "--token-file", "-", "--timeout", "5s", "--json",
        "--question", "tls", "--listen", listener, "--sni", name, ...(check ? ["--tls-check"] : []),
      ], { env, input: token, timeout: 10_000, encoding: "utf8" });
      return DiagnosisSchema.parse(JSON.parse(raw).diagnosis);
    };
    await page.setExtraHTTPHeaders({ Authorization: `Bearer ${token}` });
    await page.goto(`${adminURL}/operations/diagnose`);
    await selectDiagnostic(page, "tls");
    const compare = async (name: string, check: boolean, code: string, handshake: string, listener = listen) => {
      const expected = await native(name, check, listener);
      expect(expected).toMatchObject({ code, tls: { handshake }, provenance: { provider: "not_used" } });
      expect(expected.scope.request_id).toBeUndefined();
      await page.getByLabel("TLS listener", { exact: true }).fill(listener);
      await page.getByLabel("TLS server name (SNI)").fill(name);
      const received = page.waitForResponse((res) => res.url().endsWith(diagnoseURL), { timeout: 12_000 });
      await page.getByRole("button", { name: check ? "Run local TLS check" : "Diagnose", exact: true }).press("Enter");
      const response = await received;
      expect(response.request().postDataJSON()).toEqual({
        question: "tls", listen: listener, sni: name, ...(check ? { tls_check: true } : {}),
      });
      expect(response.status()).toBe(200);
      const consoleFinding = DiagnosisSchema.parse(await response.json());
      for (const actual of [cli(name, check, listener), consoleFinding]) {
        expect(actual).toMatchObject({
          code: expected.code, conclusion: expected.conclusion, scope: expected.scope,
          tls: expected.tls, target: expected.target, next_check: expected.next_check,
        });
      }
      await expect(page.getByRole("article", { name: "Diagnosis finding" })).toContainText(handshake);
      return expected;
    };
    const initial = await compare(sni, false, "tls.material_observed", "not_observed");
    await compare(sni, true, "tls.handshake_observed", "unknown_authority");
    const wrong = await compare("wrong.fixture", true, "tls.handshake_observed", "hostname_mismatch");
    expect(wrong.tls?.leaf_sha256).toBe(initial.tls?.leaf_sha256);
    const missing = await compare(sni, false, "evidence.observation_unavailable", "not_observed", "127.0.0.1:0");
    expect(missing.conclusion).toBe("unknown");
    expect((await statusOnly.post(diagnoseURL, { data: { question: "tls", listen, sni } })).status()).toBe(200);
    expect((await statusOnly.post(diagnoseURL, { data: { question: "tls", listen, sni, tls_check: true } })).status()).toBe(403);
    const original = await readFile(cert);
    const expiredCert = authority === "managed" ? resolve(dir, "expired.pem") : cert;
    const publish = async (config: string) => {
      if (authority === "file_owned") {
        child?.kill("SIGHUP");
        return;
      }
      const candidate = resolve(dir, "candidate.toml");
      await writeFile(candidate, config, { mode: 0o600 });
      const result = await managedApply("--config", candidate);
      expect(result).toMatchObject({ terminal: true, outcome: "applied_live" });
      expect(result.apply_id).toMatch(/^rl_[0-9a-f]{12}_\d+$/);
      const receipt = await client.get(`/api/v1/config/applies/${result.apply_id}`);
      expect(receipt.status(), await receipt.text()).toBe(200);
      expect(await receipt.json()).toMatchObject({ apply_id: result.apply_id, outcome: "applied_live", terminal: true });
      return result.apply_id;
    };
    const csr = resolve(dir, "leaf.csr");
    const database = resolve(dir, "ca-index");
    await writeFile(database, "");
    const caConfig = resolve(dir, "ca.cnf");
    await writeFile(caConfig, `[ca]
default_ca=fixture
[fixture]
database=${database}
new_certs_dir=${dir}
serial=${resolve(dir, "ca-serial")}
default_md=sha256
policy=policy
copy_extensions=copy
[policy]
commonName=supplied
`);
    execFileSync("openssl", [
      "req", "-new", "-key", key, "-out", csr, "-subj", `/CN=${sni}`,
      "-addext", `subjectAltName=DNS:${sni}`,
    ], { timeout: 10_000, stdio: "pipe" });
    execFileSync("openssl", [
      "ca", "-batch", "-selfsign", "-keyfile", key, "-in", csr, "-notext",
      "-create_serial", "-startdate", "20200101000000Z", "-enddate", "20200102000000Z",
      "-config", caConfig, "-out", expiredCert,
    ], { timeout: 10_000, stdio: "pipe" });
    expect((await native(sni)).tls?.leaf_sha256).toBe(initial.tls?.leaf_sha256);
    const rotation = await publish(source.replace(`cert = ${JSON.stringify(cert)}`, `cert = ${JSON.stringify(expiredCert)}`));
    await expect.poll(async () => (await native(sni)).tls?.leaf_sha256).not.toBe(initial.tls?.leaf_sha256);
    const expired = await compare(sni, false, "tls.expired", "not_observed");
    await compare(sni, true, "tls.handshake_observed", "invalid_validity_period");
    const stale = await client.post(diagnoseURL, {
      data: { question: "tls", listen, sni, target: initial.target },
    });
    expect(DiagnosisSchema.parse(await stale.json())).toMatchObject({
      code: "target.mismatch", conclusion: "unknown", evidence: [],
    });
    if (authority === "file_owned") await writeFile(cert, original);
    const recovery = await publish(source);
    await expect.poll(async () => (await native(sni)).tls?.leaf_sha256).toBe(initial.tls?.leaf_sha256);
    const restored = await compare(sni, false, "tls.material_observed", "not_observed");
    await compare(sni, true, "tls.handshake_observed", "unknown_authority");
    expect(await readFile(configPath, "utf8")).toBe(source);
    await testInfo.attach("client-tls-diagnosis.json", {
      body: JSON.stringify({ authority, initial, wrong, expired, restored, rotation, recovery }, null, 2),
      contentType: "application/json",
    });
  } finally {
    if (child && child.exitCode === null && child.signalCode === null) {
      const exited = new Promise<void>((ok) => child?.once("exit", () => ok()));
      child.kill("SIGTERM");
      await exited;
    }
    await api?.dispose();
    await statusOnly?.dispose();
    await rm(dir, { recursive: true, force: true });
  }
}

for (const authority of ["file_owned", "managed"] as const) {
  test(`Mutual TLS Diagnose separates listener decisions from installed backend policy (${authority})`, ({ page }) =>
    mutualTLSJourney(page, authority));
}

async function mutualTLSJourney(page: Page, authority: "file_owned" | "managed") {
  test.setTimeout(150_000);
  const root = resolve(import.meta.dirname, "../../../..");
  const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-mtls-"));
  const h3 = authority === "managed";
  const packagedBinary = h3 ? process.env.JUL_MTLS_CONSOLE_BIN : process.env.JUL_S1_CONSOLE_BIN;
  const binary = resolve(packagedBinary ?? resolve(dir, "jul"));
  const cli = resolve(process.env.JUL_SELECTIVE_LEAN_BIN ?? binary);
  const token = randomUUID();
  const reader = randomUUID();
  const sni = "mtls.fixture";
  const cert = resolve(dir, "test.pem");
  const key = resolve(dir, "test.key");
  const conf = resolve(dir, "jul.toml");
  const versionKey = resolve(dir, "version.key");
  const env = {
    ...Object.fromEntries(
      Object.entries(process.env).filter(([name]) => !name.startsWith("JUL_") && !/^(https?|all|no)_proxy$/i.test(name)),
    ),
    MTLS_FIXTURE_TOKEN: token,
    MTLS_FIXTURE_READER: reader,
  };
  let child: ReturnType<typeof spawn> | undefined;
  let api: APIRequestContext | undefined;
  let restricted: APIRequestContext | undefined;
  let backend: ReturnType<typeof createTLSServer> | undefined;
  let client: APIRequestContext | undefined;
  const retained = new TLSAgent({ keepAlive: true, maxSockets: 1, maxCachedSessions: 0 });
  let traffic = 0;
  let handshakes = 0;
  let probeCalls = 0;
  const peerErrors: string[] = [];
  const address = async (socket: ReturnType<typeof createServer> | ReturnType<typeof createTLSServer>) => {
    await new Promise<void>((ok, fail) => {
      socket.once("error", fail);
      socket.listen(0, "127.0.0.1", ok);
    });
    const addr = socket.address();
    if (!addr || typeof addr === "string") throw new Error("Fixture listener did not bind");
    return `127.0.0.1:${addr.port}`;
  };
  const close = (socket: ReturnType<typeof createServer> | ReturnType<typeof createTLSServer>) =>
    new Promise<void>((ok, fail) => socket.close((err) => (err ? fail(err) : ok())));
  try {
    if (!packagedBinary) {
      execFileSync("go", ["build", "-tags", h3 ? "console http3" : "console", "-o", binary, "./cmd/jul"], { cwd: root, env, timeout: 120_000 });
    }
    const h3Client = resolve(dir, "http3-client.test");
    if (h3) execFileSync("go", ["test", "-c", "-tags", "http3", "-o", h3Client, "./internal/server"],
      { cwd: root, env, timeout: 120_000 });
    execFileSync("openssl", [
      "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes",
      "-keyout", key, "-out", cert, "-days", "1", "-subj", `/CN=${sni}`,
      "-addext", `subjectAltName=DNS:${sni},IP:127.0.0.1`,
    ], { timeout: 10_000 });
    const [pem, privateKey] = await Promise.all([readFile(cert), readFile(key)]);
    const rejectedCert = resolve(dir, "rejected.pem");
    const csr = resolve(dir, "rejected.csr");
    const extensions = resolve(dir, "server-only.cnf");
    const openssl = (...args: string[]) => execFileSync("openssl", args, { timeout: 10_000, stdio: "pipe" });
    openssl("req", "-new", "-key", key, "-out", csr, "-subj", "/CN=server-only");
    await writeFile(extensions, "extendedKeyUsage=serverAuth\n");
    openssl("x509", "-req", "-in", csr, "-CA", cert, "-CAkey", key, "-set_serial", "42",
      "-days", "1", "-extfile", extensions, "-out", rejectedCert);
    const invalidClient = spawnSync("openssl", ["verify", "-purpose", "sslclient", "-CAfile", cert, rejectedCert],
      { timeout: 10_000, encoding: "utf8" });
    expect(invalidClient.status).not.toBe(0);
    expect(invalidClient.stderr).toMatch(/unsuitable certificate purpose/i);
    const caConfig = resolve(dir, "client-ca.cnf");
    const caIndex = resolve(dir, "client-ca-index");
    const crlNumber = resolve(dir, "client-ca-crl-number");
    const crl = resolve(dir, "clients.crl");
    await writeFile(caIndex, "");
    await writeFile(crlNumber, "1000\n");
    await writeFile(caConfig, `[ca]
default_ca=fixture
[fixture]
database=${caIndex}
serial=${resolve(dir, "client-ca-serial")}
crlnumber=${crlNumber}
new_certs_dir=${dir}
certificate=${cert}
private_key=${key}
default_md=sha256
default_days=1
default_crl_days=1
policy=fixture_policy
copy_extensions=copy
[fixture_policy]
commonName=supplied
`);
    const issue = async (label: string, name: string, ...dates: string[]) => {
      const leaf = resolve(dir, `${label}.pem`);
      openssl("req", "-new", "-key", key, "-out", csr, "-subj", `/CN=${label}`,
        "-addext", `subjectAltName=DNS:${name}`, "-addext", "extendedKeyUsage=clientAuth");
      openssl("ca", "-batch", "-create_serial", "-notext", "-config", caConfig,
        "-in", csr, "-out", leaf, ...dates);
      return leaf;
    };
    const visitor = "authorized.fixture";
    const valid = await issue("valid-client", visitor);
    const expired = await issue("expired-client", visitor,
      "-startdate", "20200101000000Z", "-enddate", "20200102000000Z");
    const wrongSAN = await issue("wrong-client-san", "other.fixture");
    const revoked = await issue("revoked-client", visitor);
    const unrelated = resolve(dir, "client-other-root.pem");
    const unrelatedKey = resolve(dir, "client-other-root.key");
    openssl("req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1",
      "-nodes", "-keyout", unrelatedKey, "-out", unrelated, "-days", "1", "-subj", `/CN=${sni}`);
    const untrusted = resolve(dir, "untrusted-client.pem");
    await writeFile(extensions, `extendedKeyUsage=clientAuth\nsubjectAltName=DNS:${visitor}\n`);
    openssl("x509", "-req", "-in", csr, "-CA", unrelated, "-CAkey", unrelatedKey,
      "-set_serial", "43", "-days", "1", "-extfile", extensions, "-out", untrusted);
    openssl("ca", "-config", caConfig, "-revoke", revoked);
    openssl("ca", "-config", caConfig, "-gencrl", "-out", crl);
    backend = createTLSServer({ cert: pem, key: privateKey, ca: pem, requestCert: true, rejectUnauthorized: true }, (req, res) => {
      if (req.url === "/probe") {
        probeCalls++;
        res.end("ready");
        return;
      }
      traffic++;
      res.end("trusted backend");
    });
    backend.on("connection", () => { handshakes++; });
    backend.on("tlsClientError", (err: NodeJS.ErrnoException) => { if (err.code) peerErrors.push(err.code); });
    const origin = await address(backend);
    const reserved = [createServer(), createServer(), createServer(), createServer(), createServer()];
    const [listen, plain, admin, disconnected, required] = await Promise.all(reserved.map(address));
    await Promise.all(reserved.map(close));
    const adminURL = `http://${admin}`;
    const source = `
[global]
config_authority = "${authority}"
[observability.access_log]
enabled = false
[admin]
enabled = true
listen = "${admin}"
[admin.rbac]
enabled = true
[[admin.rbac.roles]]
name = "mtls-status"
permissions = ["status:read"]
[[admin.rbac.principals]]
name = "fixture-admin"
role = "admin"
token = "\${env:MTLS_FIXTURE_TOKEN}"
[[admin.rbac.principals]]
name = "fixture-reader"
role = "mtls-status"
token = "\${env:MTLS_FIXTURE_READER}"
[[upstreams]]
name = "mtls-origin"
servers = [{ address = "${origin}" }]
[upstreams.backend_tls]
ca_mode = "file_only"
ca_file = ${JSON.stringify(cert)}
server_name = "${sni}"
client_cert = ${JSON.stringify(cert)}
client_key = ${JSON.stringify(key)}
[upstreams.health_check]
enabled = true
type = "http"
path = "/probe"
interval = "8s"
timeout = "2s"
[[servers]]
listen = "${listen}"
server_names = ["${sni}"]
${h3 ? "[servers.http3]\nenabled = true" : ""}
[servers.tls]
enabled = true
cert = ${JSON.stringify(cert)}
key = ${JSON.stringify(key)}
[servers.tls.client_auth]
mode = "request"
ca_file = ${JSON.stringify(cert)}
crl_file = ${JSON.stringify(crl)}
verify_san = ["${visitor}"]
[[servers.locations]]
route_id = "guarded-client"
match = { type = "exact", path = "/guarded" }
require_client_cert = true
return = 204
[[servers.locations]]
match = { type = "prefix", path = "/" }
return = 204
[[servers]]
listen = "${listen}"
server_names = ["shared.${sni}"]
[servers.tls]
enabled = true
cert = ${JSON.stringify(cert)}
key = ${JSON.stringify(key)}
[servers.tls.client_auth]
mode = "request"
ca_file = ${JSON.stringify(cert)}
crl_file = ${JSON.stringify(crl)}
verify_san = ["${visitor}"]
[[servers.locations]]
match = { type = "prefix", path = "/" }
return = 202
[[servers]]
listen = "${required}"
server_names = ["${sni}"]
${h3 ? "[servers.http3]\nenabled = true" : ""}
[servers.tls]
enabled = true
cert = ${JSON.stringify(cert)}
key = ${JSON.stringify(key)}
[servers.tls.client_auth]
mode = "require"
ca_file = ${JSON.stringify(cert)}
[[servers.locations]]
match = { type = "prefix", path = "/" }
return = 204
[[servers]]
listen = "${plain}"
[[servers.locations]]
route_id = "trusted"
match = { type = "exact", path = "/trusted" }
proxy_pass = "https://mtls-origin"
[[servers.locations]]
route_id = "wrong-name"
match = { type = "exact", path = "/wrong-name" }
proxy_pass = "https://${origin}"
[servers.locations.backend_tls]
ca_mode = "file_only"
ca_file = ${JSON.stringify(cert)}
server_name = "wrong.fixture"
[[servers.locations]]
route_id = "missing-client"
match = { type = "exact", path = "/missing-client" }
proxy_pass = "https://${origin}"
[servers.locations.backend_tls]
ca_mode = "file_only"
ca_file = ${JSON.stringify(cert)}
[[servers.locations]]
route_id = "rejected-client"
match = { type = "exact", path = "/rejected-client" }
proxy_pass = "https://${origin}"
[servers.locations.backend_tls]
ca_mode = "file_only"
ca_file = ${JSON.stringify(cert)}
client_cert = ${JSON.stringify(rejectedCert)}
client_key = ${JSON.stringify(key)}
[[servers.locations]]
route_id = "untrusted"
match = { type = "exact", path = "/untrusted" }
proxy_pass = "https://${origin}"
[[servers.locations]]
route_id = "disconnected"
match = { type = "exact", path = "/disconnected" }
proxy_pass = "https://${disconnected}"
`;
    await writeFile(conf, source, { mode: 0o600 });
    execFileSync(binary, ["version-key", "init", "-file", versionKey], { env });
    child = spawn(binary, ["serve", "-config", conf, "-effective-version-key-file", versionKey], {
      cwd: dir, env, stdio: ["ignore", "ignore", "pipe"],
    });
    let logs = "";
    child.stderr?.on("data", (data: Buffer) => { logs = (logs + data.toString()).slice(-8192); });
    api = await request.newContext({ baseURL: adminURL, extraHTTPHeaders: { Authorization: `Bearer ${token}` } });
    restricted = await request.newContext({ baseURL: adminURL, extraHTTPHeaders: { Authorization: `Bearer ${reader}` } });
    const adminAPI = api;
    await expect.poll(async () => {
      if (child?.exitCode !== null) throw new Error(logs);
      try {
        return (await adminAPI.get("/readyz", { timeout: 500 })).status();
      } catch {
        return 0;
      }
    }).toBe(200);
    const managedApply = async (...args: string[]) => {
      const route = await adminAPI.post("/api/v1/routes/test", {
        data: { method: "GET", host: plain, path: "/trusted" },
      });
      expect(route.status(), await route.text()).toBe(200);
      const { base_version: baseVersion } = (await route.json()) as { base_version: string };
      expect(baseVersion).toBeTruthy();
      return spawnSync(cli, [
        "apply", "--endpoint", adminURL, "--token-file", "-", "--json", "--timeout", "5s",
        "--base-version", baseVersion, "--poll-timeout", "10s", ...args,
      ], { env, input: token, encoding: "utf8", timeout: 15_000 });
    };
    if (authority === "managed") {
      const adoption = await managedApply("--adopt-external");
      expect(adoption.status, adoption.stderr).toBe(0);
      expect(JSON.parse(adoption.stdout)).toMatchObject({
        terminal: true, outcome: expect.stringMatching(/^(?:no_change|applied_live)$/),
      });
    }
    client = await request.newContext({ ignoreHTTPSErrors: true });
    expect((await client.get(`https://${listen}/`)).status()).toBe(204);
    expect((await client.get(`https://${listen}/guarded`)).status()).toBe(403);
    expect((await client.get(`https://${listen}/`, { headers: { Host: `shared.${sni}` } })).status()).toBe(202);
    const attemptTLS = async (socket: string, leaf?: string, reused?: boolean) => {
      const identity = leaf ? { cert: await readFile(leaf), key: privateKey } : {};
      return new Promise<number>((ok, fail) => {
        const req = tlsRequest({
          hostname: "127.0.0.1", port: Number(socket.split(":")[1]), servername: sni,
          path: "/guarded", ca: pem, agent: reused === undefined ? false : retained, ...identity,
        }, (res) => {
          res.once("error", fail);
          res.once("end", () => {
            if (reused !== undefined && req.reusedSocket !== reused) {
              fail(new Error(`Expected retained TLS socket reuse=${reused}`));
              return;
            }
            ok(res.statusCode ?? 0);
          });
          res.resume();
        });
        req.once("error", fail);
        req.setTimeout(5000, () => req.destroy(new Error("client-auth fixture timed out")));
        req.end();
      });
    };
    expect(await attemptTLS(listen, valid)).toBe(204);
    const h2 = connectH2(`https://${listen}`, { servername: sni, ca: pem, cert: await readFile(valid), key: privateKey });
    try {
      const result = await new Promise<number>((ok, fail) => {
        h2.once("error", fail);
        const stream = h2.request({ ":path": "/guarded" });
        stream.once("error", fail);
        stream.setTimeout(5000, () => stream.destroy(new Error("HTTP/2 fixture timed out")));
        stream.once("response", (headers) => ok(Number(headers[":status"])));
        stream.resume();
        stream.end();
      });
      expect(h2.alpnProtocol).toBe("h2");
      expect(result).toBe(204);
    } finally {
      h2.destroy();
    }
    for (const leaf of [untrusted, expired, wrongSAN, revoked]) {
      await expect(attemptTLS(listen, leaf)).rejects.toThrow();
    }
    await expect(attemptTLS(required)).rejects.toThrow();
    if (h3) execFileSync(h3Client, ["-test.run=^TestHTTP3ClientAuthOperatorClient$", "-test.timeout=15s"], {
      env: { ...env, JUL_MTLS_OPERATOR_FIXTURE: dir, JUL_MTLS_OPERATOR_HTTP3: listen, JUL_MTLS_OPERATOR_HTTP3_REQUIRED: required },
      timeout: 20_000, stdio: "pipe",
    });
    expect(await (await client.get(`http://${plain}/trusted`)).text()).toBe("trusted backend");
    expect((await client.get(`http://${plain}/wrong-name`)).status()).toBe(502);
    expect((await client.get(`http://${plain}/missing-client`)).status()).toBe(502);
    expect((await client.get(`http://${plain}/rejected-client`)).status()).toBe(502);
    expect((await client.get(`http://${plain}/untrusted`)).status()).toBe(502);
    expect((await client.get(`http://${plain}/disconnected`)).status()).toBe(502);
    expect(peerErrors).toContain("ERR_SSL_PEER_DID_NOT_RETURN_A_CERTIFICATE");
    expect(traffic).toBe(1);
    const before = { traffic, handshakes, probeCalls };
    const history = async () => {
      const response = await adminAPI.get("/api/v1/config/history");
      expect(response.status()).toBe(200);
      return response.json();
    };
    const historyBefore = await history();
    await page.setExtraHTTPHeaders({ Authorization: `Bearer ${token}` });
    await page.goto(`${adminURL}/operations/diagnose`);
    const compare = async (data: { question: "tls"; listen: string; route_id?: string } |
      { question: "backend_tls"; route_id: string } | { question: "backend_tls"; pool: string }) => {
      const inbound = data.question === "tls";
      const response = await adminAPI.post(diagnoseURL, { data });
      expect(response.status(), await response.text()).toBe(200);
      const native = DiagnosisSchema.parse(await response.json());
      expect(native.provenance.provider).toBe("not_used");
      const output = execFileSync(cli, [
        "diagnose", "--endpoint", adminURL, "--token-file", "-", "--json", "--timeout", "5s",
        "--question", data.question, ...(inbound ? ["--listen", data.listen, ...(data.route_id ? ["--route-id", data.route_id] : [])] :
          "route_id" in data ? ["--route-id", data.route_id] : ["--pool", data.pool]),
      ], { input: token, env, encoding: "utf8", timeout: 10_000 });
      const remote = DiagnosisSchema.parse(JSON.parse(output).diagnosis);
      await selectDiagnostic(page, inbound ? "tls" : "backend_tls");
      if (inbound) {
        await page.getByLabel("TLS listener", { exact: true }).fill(data.listen);
        await page.getByLabel("TLS route ID (optional)", { exact: true }).fill(data.route_id ?? "");
      } else {
        await page.getByLabel("Backend TLS route ID").fill("route_id" in data ? data.route_id : "");
        await page.getByLabel("HTTPS probe pool").fill("pool" in data ? data.pool : "");
      }
      const received = page.waitForResponse((res) => res.url().endsWith(diagnoseURL));
      await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
      const browser = await received;
      expect(browser.status()).toBe(200);
      expect(browser.request().postDataJSON()).toEqual(inbound ? { ...data, sni: "" } : data);
      const consoleFinding = DiagnosisSchema.parse(await browser.json());
      for (const result of [remote, consoleFinding]) {
        expect(result).toMatchObject({
          scope: native.scope, code: native.code, conclusion: native.conclusion, target: native.target,
          next_check: native.next_check, ...(inbound ? { tls: native.tls } : { backend_tls: native.backend_tls }),
        });
      }
      await expect(page.getByRole("article", { name: "Diagnosis finding" })).toContainText(native.code);
      return native;
    };
    const listener = await compare({ question: "tls", listen, route_id: "guarded-client" });
    const failures = ["client_unknown_authority", "client_invalid_validity_period", "client_san_mismatch", "client_revoked"];
    expect(listener.tls).toMatchObject({
      client_auth: {
        mode: "request", has_protected_locations: true, shared_listener: true, route_requires_client_cert: true,
        state: "observed", http3: h3 ? "serving" : "not_compiled", crls: 2, san_entries: 2,
        observations: expect.arrayContaining([
          expect.objectContaining({ stage: "handshake", outcome: "anonymous" }),
          expect.objectContaining({ stage: "http_enforcement", outcome: "client_certificate_required" }),
          expect.objectContaining({ transport: "tcp", protocol: "h2", outcome: "verified_client" }),
          ...(h3 ? [expect.objectContaining({ transport: "quic", protocol: "h3", outcome: "verified_client" })] : []),
          ...["verified_client", ...failures].map((outcome) =>
            expect.objectContaining({ stage: "handshake", transport: "tcp", outcome })),
        ]),
      },
    });
    expect(listener.tls?.leaf_sha256).toBeUndefined();
    await expect(page.getByRole("region", { name: "Inbound client authentication" }))
      .toContainText("Route guarded-client requires a client certificate: true.");
    for (const outcome of ["anonymous", "client_certificate_required", "verified_client", ...failures]) {
      await expect(page.getByRole("region", { name: "Inbound client authentication" })).toContainText(outcome);
    }
    const mandatory = await compare({ question: "tls", listen: required });
    expect(mandatory.tls?.client_auth).toMatchObject({
      mode: "require", state: "observed",
      observations: expect.arrayContaining([
        expect.objectContaining({ stage: "handshake", transport: "tcp", outcome: "client_certificate_missing" }),
        ...(h3 ? [expect.objectContaining({ stage: "handshake", transport: "quic", outcome: "client_certificate_missing" })] : []),
      ]),
    });
    await expect(page.getByRole("region", { name: "Inbound client authentication" })).toContainText("client_certificate_missing");
    if (h3) {
      const data = { question: "http3", listen: required };
      const { tls, http3, code, target } = DiagnosisSchema.parse(await (await adminAPI.post(diagnoseURL, { data })).json());
      expect(code).toBe("http3.client_auth_refused");
      expect(tls?.client_auth).toEqual(mandatory.tls?.client_auth);
      expect(http3?.listener).toMatchObject({ quic_state: "accepting", alt_svc: "advertise", http3_observation: "quiet" });
      const output = execFileSync(cli, [
        "diagnose", "--endpoint", adminURL, "--token-file", "-", "--json", "--timeout", "5s",
        "--question", "http3", "--listen", required,
      ], { input: token, env, encoding: "utf8", timeout: 10_000 });
      expect(DiagnosisSchema.parse(JSON.parse(output).diagnosis)).toMatchObject({ tls, http3, code, target });
      await selectDiagnostic(page, "http3");
      await page.getByLabel("Configured listener address (optional)").fill(required);
      const received = page.waitForResponse((res) => res.url().endsWith(diagnoseURL));
      await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
      expect(DiagnosisSchema.parse(await (await received).json())).toMatchObject({ tls, http3, code, target });
      await expect(page.getByRole("article", { name: "Diagnosis finding" })).toContainText(code);
      await expect(page.getByRole("region", { name: "Inbound client authentication" })).toContainText("client_certificate_missing");
    }
    let rejectedRoute: Diagnosis | undefined;
    for (const [id, outcome, installed] of [
      ["trusted", "verified_server", true],
      ["wrong-name", "hostname_mismatch", false],
      ["missing-client", "client_certificate_required", false],
      ["rejected-client", /^(?:unattributed_peer_alert|transport_unattributed)$/, true],
      ["untrusted", "unknown_authority", false],
      ["disconnected", "connection_failed", false],
    ] as const) {
      const finding = await compare({ question: "backend_tls", route_id: id });
      if (id === "wrong-name") rejectedRoute = finding;
      expect(finding.backend_tls).toMatchObject({
        state: "observed", source: "traffic", client_installed: installed,
        observations: [expect.objectContaining({
          member: id === "disconnected" ? disconnected : origin,
          outcome: typeof outcome === "string" ? outcome : expect.stringMatching(outcome), source: "traffic",
        })],
      });
      const observed = finding.backend_tls?.observations?.[0]?.outcome;
      if (!observed) throw new Error("Missing transport outcome");
      await expect(page.getByRole("region", { name: "Backend mutual TLS" })).toContainText(observed);
    }
    expect(traffic).toBe(before.traffic);
    const firstProbe = await adminAPI.post(diagnoseURL, { data: { question: "backend_tls", pool: "mtls-origin" } });
    expect(firstProbe.status()).toBe(200);
    if (probeCalls === 0) await expect.poll(() => probeCalls, { timeout: 15_000 }).toBeGreaterThan(0);
    const pool = await compare({ question: "backend_tls", pool: "mtls-origin" });
    expect(pool.backend_tls).toMatchObject({
      source: "probe", policy_source: "pool", state: "observed",
      observations: expect.arrayContaining([expect.objectContaining({ source: "probe", outcome: "verified_server" })]),
    });
    const denied = await restricted.post(diagnoseURL, { data: { question: "backend_tls", route_id: "wrong-name" } });
    const denial = DiagnosisSchema.parse(await denied.json());
    expect(denial.backend_tls?.state).toBe("permission_denied");
    expect(denial.backend_tls?.server_name).toBeUndefined();
    expect(denial.backend_tls?.observations).toBeUndefined();
    // The configured probe may add connections, but no read may create a
    // second failed handshake or hit the application handler.
    await expect.poll(() => handshakes - probeCalls).toBeLessThanOrEqual(before.handshakes - before.probeCalls);
    expect(traffic).toBe(before.traffic);
    expect(await readFile(conf, "utf8")).toBe(source);
    expect(await history()).toEqual(historyBefore);

    const route = rejectedRoute?.target;
    if (!route?.serving_version || !route.generation) throw new Error("Missing original serving identity");
    const rotated = source.replaceAll(`verify_san = ["${visitor}"]`, 'verify_san = ["other.fixture"]').replace('server_name = "wrong.fixture"', [
      `server_name = "${sni}"`, `client_cert = ${JSON.stringify(cert)}`, `client_key = ${JSON.stringify(key)}`,
    ].join("\n"));
    expect(rotated).not.toBe(source);
    const candidate = resolve(dir, "rotated.toml");
    await writeFile(candidate, rotated, { mode: 0o600 });
    if (authority === "managed") {
      const bad = resolve(dir, "rejected.toml");
      await writeFile(bad, rotated.replaceAll(JSON.stringify(key), JSON.stringify(resolve(dir, "missing.key"))), { mode: 0o600 });
      const rejected = await managedApply("--config", bad);
      expect(rejected.error).toBeUndefined();
      expect(rejected.status).not.toBe(0);
      const unchanged = await adminAPI.post(diagnoseURL, { data: { question: "backend_tls", route_id: "wrong-name" } });
      expect(DiagnosisSchema.parse(await unchanged.json()).target).toEqual(route);
      expect(await (await client.get(`http://${plain}/trusted`)).text()).toBe("trusted backend");
      expect(await attemptTLS(listen, valid, false)).toBe(204);
      const applied = await managedApply("--config", candidate);
      expect(applied.status, applied.stderr).toBe(0);
      const receipt = JSON.parse(applied.stdout) as { apply_id: string; outcome: string; terminal: boolean };
      expect(receipt).toMatchObject({ outcome: "applied_live", terminal: true });
      const exact = await adminAPI.get(`/api/v1/config/applies/${receipt.apply_id}`);
      expect(exact.status(), await exact.text()).toBe(200);
      expect(await exact.json()).toMatchObject({
        apply_id: receipt.apply_id, outcome: "applied_live", terminal: true,
      });
    } else {
      expect(await attemptTLS(listen, valid, false)).toBe(204);
      await rename(candidate, conf);
    }
    const rotation = { question: "backend_tls", route_id: "wrong-name" } as const;
    await expect.poll(async () => {
      const response = await adminAPI.post(diagnoseURL, { data: rotation });
      expect(response.status()).toBe(200);
      return DiagnosisSchema.parse(await response.json()).target.generation;
    }).not.toBe(route.generation);
    expect(await attemptTLS(listen, valid, true)).toBe(403);
    const currentListener = await compare({ question: "tls", listen, route_id: "guarded-client" });
    expect(currentListener.tls?.client_auth?.observations).toEqual([
      expect.objectContaining({ stage: "http_enforcement", transport: "tcp", outcome: "client_san_mismatch" }),
    ]);
    await expect(page.getByRole("region", { name: "Inbound client authentication" })).toContainText("client_san_mismatch");
    expect(await attemptTLS(listen, wrongSAN)).toBe(204);
    const stale = await adminAPI.post(diagnoseURL, {
      data: { ...rotation, target: { serving_version: route.serving_version } },
    });
    expect(stale.status()).toBe(200);
    expect(await stale.json()).toMatchObject({ code: "target.mismatch" });
    const fresh = await compare(rotation);
    expect(fresh.backend_tls).toMatchObject({ client_installed: true, state: "not_observed" });
    expect(fresh.backend_tls?.observations).toBeUndefined();
    expect(await (await client.get(`http://${plain}/wrong-name`)).text()).toBe("trusted backend");
    const recovered = await compare(rotation);
    expect(recovered.backend_tls?.observations).toMatchObject([{ outcome: "verified_server", member: origin }]);
    expect(await (await client.get(`http://${plain}/trusted`)).text()).toBe("trusted backend");
  } finally {
    retained.destroy();
    if (child && child.exitCode === null && child.signalCode === null) {
      const exited = new Promise<void>((ok) => child?.once("exit", () => ok()));
      child.kill("SIGTERM");
      await exited;
    }
    await api?.dispose();
    await restricted?.dispose();
    await client?.dispose();
    if (backend) {
      backend.closeAllConnections();
      await close(backend);
    }
    await rm(dir, { recursive: true, force: true });
  }
}

// A serving target expanded from a secret reference must never reach the
// Console finding, the API body or the CLI: Diagnose shows only the
// published, unresolved form.
test("Diagnose never shows a resolved secret in Console, API or CLI", async ({
  page,
}, testInfo) => {
  test.setTimeout(180_000);
  page.setDefaultTimeout(15_000);
  const root = resolve(import.meta.dirname, "../../../..");
  const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-diagnose-e2e-"));
  const waf = process.env.JUL_DIAGNOSE_NO_WAF !== "1";
  const built = waf ? process.env.JUL_WAF_CONTEXT_CONSOLE_BIN : undefined;
  const binary = resolve(built ?? resolve(dir, "jul"));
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
  if (!originAddress || typeof originAddress === "string")
    throw new Error("origin has no TCP address");
  const plain = createServer((_req, res) => {
    if (_req.url === "/plain/upstream-429") res.statusCode = 429;
    res.end("plain");
  });
  await new Promise<void>((ok) => plain.listen(0, "127.0.0.1", ok));
  const plainAddress = plain.address();
  if (!plainAddress || typeof plainAddress === "string")
    throw new Error("plain origin has no TCP address");
  const plainBackend = `127.0.0.1:${String(plainAddress.port)}`;
  const secretBackend = `127.0.0.1:${String(originAddress.port)}`;
  const freePort = async () => {
    const listener = createServer();
    await new Promise<void>((ok) => listener.listen(0, "127.0.0.1", ok));
    const address = listener.address();
    if (!address || typeof address === "string") throw new Error("listener has no TCP address");
    await new Promise<void>((ok, fail) => listener.close((err) => (err ? fail(err) : ok())));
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
    if (!built) {
      execFileSync(
        "go",
        ["build", "-tags", waf ? "console waf" : "console", "-o", binary, "./cmd/jul"],
        { cwd: root, env, timeout: 120_000, stdio: "pipe" },
      );
    }
    execFileSync(binary, ["version-key", "init"], { cwd: root, env, stdio: "pipe" });
    const configPath = resolve(dir, "jul.toml");
    await writeFile(
      configPath,
      `
${
  waf
    ? `[global.inspection]
max_buffered_bytes = "512m"
[waf]
enabled = true
mode = "block"
inline_rules = '''
SecRule REQUEST_HEADERS:X-Fixture-Marker "@streq diagnose" "id:100001,phase:1,deny,status:403,log"
SecRule REQUEST_HEADERS:X-Fixture-Marker "@streq response" "id:100002,phase:3,deny,status:403,log"
'''
`
    : ""
}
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
${
  waf
    ? `[[servers.locations]]
match = { type = "exact", path = "/waf-override/" }
route_id = "fixture-waf-override"
proxy_pass = "http://${plainBackend}"
[servers.locations.waf]
enabled = true
mode = "block"
inline_rules = '''
SecRule REQUEST_HEADERS:X-Fixture-Marker "@streq diagnose" "id:100003,phase:1,deny,status:403,log"
SecRule REQUEST_HEADERS:X-Fixture-Marker "@streq fixture-denied" "id:100004,phase:1,deny,status:403,log"
'''
`
    : ""
}
[[servers.locations]]
match = { type = "exact", path = "/retry/" }
proxy_pass = "http://retry-pool"
[[servers.locations]]
match = { type = "exact", path = "/go/" }
redirect = "/login?next=${canary}#${canary}"
[[servers.locations]]
match = { type = "exact", path = "/rate/" }
route_id = "fixture-rate"
return = 204
[servers.locations.rate_limit]
enabled = true
rate = 1
burst = 1
key = "ip"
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
`,
    );
    server = spawn(binary, ["serve", "-config", configPath], { cwd: root, env });
    const recordOutput = (chunk: Buffer) => {
      output = (output + chunk.toString()).slice(-65_536);
    };
    server.stdout?.on("data", recordOutput);
    server.stderr?.on("data", recordOutput);
    await expect
      .poll(
        async () => {
          if (server?.exitCode !== null || server.signalCode !== null)
            throw new Error(`jul exited: ${output}`);
          try {
            return (await api.get("/healthz", { timeout: 500 })).status();
          } catch {
            return 0;
          }
        },
        { timeout: 30_000 },
      )
      .toBe(200);
    const sent = await traffic.get(`http://127.0.0.1:${servingPort}/`, {
      headers: { "X-Request-ID": "diag-e2e-1" },
    });
    expect(sent.status()).toBe(200);

    const scope = { host: `127.0.0.1:${servingPort}`, path: "/", request_id: "diag-e2e-1" };
    await expect
      .poll(
        async () => {
          const response = await api.post("/api/v1/diagnose", { data: scope });
          const body = await response.text();
          expect(response.status(), body).toBe(200);
          expect(body).not.toContain(canary);
          return (JSON.parse(body) as { evidence: { type: string }[] }).evidence.map((e) => e.type);
        },
        { timeout: 10_000 },
      )
      .toContain("observed");
    // The attempt label is a fragment of the secret-sourced target, so the
    // tail and the finding mask it rather than show the resolved address.
    const masked = await (await api.post("/api/v1/diagnose", { data: scope })).text();
    expect(masked).not.toContain(secretBackend);
    expect(
      (
        JSON.parse(masked) as { evidence: { fact?: string; attempt?: { backend: string } }[] }
      ).evidence.find((e) => e.fact === "attempt")?.attempt?.backend,
    ).toBe("***");
    const tail = await (await api.get("/api/observability/logs?limit=50")).text();
    expect(tail).not.toContain(secretBackend);
    expect(tail).not.toContain(canary);
    const cli = execFileSync(
      binary,
      [
        "diagnose",
        "--endpoint",
        adminURL,
        "--host",
        scope.host,
        "--path",
        "/",
        "--request-id",
        "diag-e2e-1",
      ],
      { cwd: root, env: { ...env, JUL_TOKEN: token }, timeout: 15_000, encoding: "utf8" },
    );
    expect(cli).toContain("${env:DIAG_E2E_TARGET}");
    expect(cli).not.toContain(canary);
    expect(cli).not.toContain(secretBackend);

    // A plain route is attributed: the attempt and the responder are the
    // backend the request reached, and CLI JSON states the same finding.
    expect(
      (
        await traffic.get(`http://127.0.0.1:${servingPort}/plain/x`, {
          headers: { "X-Request-ID": "diag-e2e-plain" },
        })
      ).status(),
    ).toBe(200);
    const plainScope = {
      host: scope.host,
      path: "/plain/x",
      request_id: "diag-e2e-plain",
      intended_target: `http://${plainBackend}`,
    };
    type Finding = {
      code: string;
      attribution: string;
      evidence: {
        fact?: string;
        responder?: string;
        attempt?: { backend: string; status?: number };
      }[];
    };
    let plainFinding: Finding | undefined;
    await expect
      .poll(
        async () => {
          plainFinding = JSON.parse(
            await (await api.post("/api/v1/diagnose", { data: plainScope })).text(),
          ) as Finding;
          return plainFinding.code;
        },
        { timeout: 10_000 },
      )
      .toBe("route.selection_observed");
    expect(plainFinding?.attribution).toBe("observed");
    expect(plainFinding?.evidence.find((e) => e.fact === "attempt")?.attempt).toMatchObject({
      backend: plainBackend,
      status: 200,
    });
    expect(plainFinding?.evidence.find((e) => e.fact === "responder")?.responder).toBe(
      plainBackend,
    );
    const plainCLI = (
      JSON.parse(
        execFileSync(
          binary,
          [
            "diagnose",
            "--endpoint",
            adminURL,
            "--host",
            scope.host,
            "--path",
            "/plain/x",
            "--request-id",
            "diag-e2e-plain",
            "--intended-target",
            `http://${plainBackend}`,
            "--json",
          ],
          { cwd: root, env: { ...env, JUL_TOKEN: token }, timeout: 15_000, encoding: "utf8" },
        ),
      ) as { diagnosis: Finding }
    ).diagnosis;
    expect([plainCLI.code, plainCLI.attribution, plainCLI.evidence.filter((e) => e.fact)]).toEqual([
      plainFinding?.code,
      plainFinding?.attribution,
      plainFinding?.evidence.filter((e) => e.fact),
    ]);

    for (const [path, target, upstream] of [
      ["/pool/", "http://backend?REDACTED", "backend"],
      ["/go/", "/login?REDACTED", undefined],
    ] as const) {
      const response = await api.post("/api/v1/diagnose", { data: { host: scope.host, path } });
      const body = await response.text();
      expect(response.status(), body).toBe(200);
      expect(body).not.toContain(canary);
      const selected = (
        JSON.parse(body) as { evidence: { selected?: { target?: string; upstream?: string } }[] }
      ).evidence[0].selected;
      expect(selected?.target).toBe(target);
      expect(selected?.upstream).toBe(upstream);
    }

    await page.goto(`${adminURL}/operations/diagnose`);
    const tokenDialog = page.getByRole("dialog", { name: "Admin token required" });
    await tokenDialog.getByLabel("Token").fill(token);
    await tokenDialog.getByRole("button", { name: "Save & retry" }).press("Enter");
    await selectDiagnostic(page, "route");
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
      headers: { "X-Request-ID": redirectID },
      maxRedirects: 0,
    });
    expect(redirectTraffic.status()).toBe(302);
    await expect
      .poll(async () => {
        const response = await api.post("/api/v1/diagnose", {
          data: { host: scope.host, path: "/go/", request_id: redirectID },
        });
        return ((await response.json()) as Finding).code;
      })
      .toBe("evidence.target_unattributed");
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

    await selectDiagnostic(page, "upstream");
    await page.getByLabel("Request ID (X-Request-ID)").clear();
    await page.getByLabel("Upstream pool", { exact: true }).fill("backend");
    const poolScope = { question: "upstream", pool: "backend", pool_scheme: "http" };
    const poolFinding = async () => {
      const result = await api.post("/api/v1/diagnose", { data: poolScope });
      expect(result.status()).toBe(200);
      return result.json();
    };
    const normalizedPool = (data: {
      code: string;
      conclusion: string;
      scope: unknown;
      target: unknown;
      next_check: unknown;
      evidence: {
        time?: string;
        member_health?: Record<string, unknown> & {
          probe_direct_passes?: number;
          probe_direct_failures?: number;
        };
      }[];
    }) => ({
      code: data.code,
      conclusion: data.conclusion,
      scope: data.scope,
      target: data.target,
      next_check: data.next_check,
      evidence: data.evidence.map(({ time: _time, member_health: member, ...event }) => {
        if (!member) return event;
        const {
          probe_direct_passes: _passes,
          probe_direct_failures: _failures,
          ...stable
        } = member;
        return { ...event, member_health: stable };
      }),
    });
    for (const [status, memberState, code, verdict] of [
      [503, "health_unhealthy", "upstream.no_eligible_members", "unhealthy"],
      [200, "available", "upstream.eligible", "healthy"],
    ] as const) {
      probeStatus = status;
      await expect
        .poll(async () => {
          const response = await api.get("/api/v1/upstreams/backend");
          const result = (await response.json()) as {
            upstream?: { backends: { state: string }[] };
          };
          return result.upstream?.backends[0]?.state;
        })
        .toBe(memberState);
      await expect
        .poll(async () => {
          const result = (await poolFinding()) as {
            code: string;
            evidence: {
              member_health?: { probe_policy_bound?: boolean; probe_http_status?: number };
            }[];
          };
          return (
            result.code === code &&
            result.evidence.some(
              (item) =>
                item.member_health?.probe_policy_bound &&
                item.member_health.probe_http_status === status,
            )
          );
        })
        .toBe(true);
      const fromAPI = await poolFinding();
      expect(fromAPI).toMatchObject({ code, conclusion: "observed", scope: poolScope });
      expect(fromAPI.evidence).toContainEqual(
        expect.objectContaining({
          member_health: expect.objectContaining({
            probe_policy_bound: true,
            probe_http_status: status,
          }),
        }),
      );
      const args = [
        "diagnose",
        "--endpoint",
        adminURL,
        "--question",
        "upstream",
        "--pool",
        "backend",
      ];
      const opts = {
        cwd: root,
        env: { ...env, JUL_TOKEN: token },
        timeout: 15_000,
        encoding: "utf8" as const,
      };
      const fromCLI = JSON.parse(execFileSync(binary, [...args, "--json"], opts)).diagnosis;
      expect(normalizedPool(fromCLI)).toEqual(normalizedPool(fromAPI));
      expect(execFileSync(binary, args, opts)).toContain(`active ${verdict}; passive available`);
      const received = page.waitForResponse((r) => r.url().endsWith("/api/v1/diagnose"));
      await page.getByRole("button", { name: "Diagnose" }).press("Enter");
      expect(normalizedPool(await (await received).json())).toEqual(normalizedPool(fromAPI));
      await expect(page.getByLabel("Serving pool health")).toContainText(
        `active ${verdict}; circuit available`,
      );
      await expect(page.getByLabel("Serving pool health")).toContainText(
        "current HTTP probe policy matched",
      );
      await expect(page.getByLabel("Next check")).toContainText("GET /api/v1/upstreams/backend");
      await expect(
        page.getByRole("button", { name: "Open Ask Jul with this finding" }),
      ).toHaveCount(0);
      await testInfo.attach(`upstream-${verdict}`, {
        body: await page.getByRole("article", { name: "Diagnosis finding" }).ariaSnapshot(),
        contentType: "text/plain",
      });
      if (process.env.JUL_DIAGNOSE_CAPTURE === "1") {
        await testInfo.attach(`upstream-${verdict}.png`, {
          body: await page.screenshot({ timeout: 4_000 }),
          contentType: "image/png",
        });
      }
    }
    const trajectoryCase = async (
      label: string,
      conclusion: string,
      data: object,
      flags: string[],
      credential = token,
    ) => {
      const response = await api.post("/api/v1/diagnose", {
        data,
        headers: { Authorization: `Bearer ${credential}` },
      });
      expect(response.status()).toBe(200);
      const fromAPI = await response.json();
      expect(fromAPI).toMatchObject({
        code: label,
        conclusion,
        provenance: { provider: "not_used" },
      });
      const args = ["diagnose", "--endpoint", adminURL, "--token-file", "-", ...flags];
      const opts = {
        cwd: root,
        env,
        input: credential,
        timeout: 15_000,
        encoding: "utf8" as const,
      };
      const fromCLI = JSON.parse(execFileSync(binary, [...args, "--json"], opts)).diagnosis;
      expect(normalizedPool(fromCLI)).toEqual(normalizedPool(fromAPI));
      const text = execFileSync(binary, args, opts);
      expect(text).toContain(label);
      if (
        fromAPI.evidence.some(
          (item: { traffic_decision?: { route_policy_bound?: boolean } }) =>
            item.traffic_decision?.route_policy_bound,
        )
      ) {
        expect(text).toContain("Current route rate policy matched the recorded local decision.");
      }
      const received = page.waitForResponse((r) => r.url().endsWith("/api/v1/diagnose"));
      await page.getByRole("button", { name: "Diagnose" }).press("Enter");
      const fromConsole = await (await received).json();
      expect(normalizedPool(fromConsole)).toEqual(normalizedPool(fromAPI));
      const finding = page.getByLabel("Diagnosis finding");
      await expect(finding).toContainText(label);
      await expect(
        page.getByRole("button", { name: "Open Ask Jul with this finding" }),
      ).toHaveCount(0);
      await expect(page.getByRole("button", { name: "Review route correction" })).toHaveCount(0);
      if (label === "evidence.permission_denied") {
        expect(fromAPI).toMatchObject({ evidence: [], provenance: { evidence_reads: 0 } });
        expect(text).not.toContain("Observed (");
      }
      await testInfo.attach(`${flags[1]}-${label}.txt`, {
        body: text + "\n" + (await finding.ariaSnapshot()),
        contentType: "text/plain",
      });
      if (process.env.JUL_DIAGNOSE_CAPTURE === "1" && label !== "evidence.permission_denied") {
        await testInfo.attach(`${flags[1]}-${label}.png`, {
          body: await page.screenshot({ timeout: 4_000 }),
          contentType: "image/png",
        });
      }
      return fromAPI;
    };
    const retryPath = "/retry/";
    for (let i = 0; i < 512; i++) {
      expect((await traffic.get(`http://${scope.host}/plain/x`)).status()).toBe(200);
    }
    for (const id of ["diag-full-retry-1", "diag-full-retry-2"]) {
      expect(
        (
          await traffic.get(`http://${scope.host}${retryPath}`, { headers: { "X-Request-ID": id } })
        ).status(),
      ).toBe(200);
    }
    const fullTail = async () => {
      const tail = await api.get("/api/observability/logs?limit=512");
      expect(tail.status()).toBe(200);
      return (await tail.json()) as {
        request_id?: string;
        attempts?: { backend: string }[];
        responder?: string;
      }[];
    };
    let retryID: string | undefined;
    await expect
      .poll(async () => {
        const rows = await fullTail();
        retryID = rows.find(
          (row) =>
            row.request_id?.startsWith("diag-full-retry-") &&
            row.attempts?.length === 2 &&
            row.responder === plainBackend,
        )?.request_id;
        return [rows.length, Boolean(retryID)];
      })
      .toEqual([512, true]);
    if (!retryID) throw new Error("full tail did not retain the completed retry");
    await page.getByLabel("Upstream pool", { exact: true }).fill("retry-pool");
    await page.getByLabel("Request ID (X-Request-ID)").fill(retryID);
    await page.getByLabel("Host (with port when not 80/443)").fill(scope.host);
    await page.getByLabel("Path (no query)").fill(retryPath);
    const retry = await trajectoryCase(
      "upstream.retry_observed",
      "observed",
      {
        question: "upstream",
        pool: "retry-pool",
        host: scope.host,
        path: retryPath,
        request_id: retryID,
      },
      [
        "--question",
        "upstream",
        "--pool",
        "retry-pool",
        "--host",
        scope.host,
        "--path",
        retryPath,
        "--request-id",
        retryID,
      ],
    );
    expect(retry).toMatchObject({ provenance: { records_read: 3 } });
    await expect(page.getByLabel("Serving pool health")).toContainText(plainBackend);
    const openLifecycle = async (path: string, id: string) => {
      await selectDiagnostic(page, "lifecycle");
      await page.getByLabel("Host (with port when not 80/443)").fill(scope.host);
      await page.getByLabel("Path (no query)").fill(path);
      await page.getByLabel("Request ID (X-Request-ID)").fill(id);
    };
    const lifecycleCase = (path: string, id: string) => trajectoryCase(
      "lifecycle.exchange_observed",
      "observed",
      { question: "lifecycle", method: "GET", host: scope.host, path, request_id: id },
      ["--question", "lifecycle", "--host", scope.host, "--path", path, "--request-id", id],
    );
    await openLifecycle(retryPath, retryID);
    expect(await lifecycleCase(retryPath, retryID)).toMatchObject({
      lifecycle: { status: 200, last_observed_stage: "upstream", attempts_total: 2, responder: plainBackend },
    });
    await expect(page.getByLabel("Observed upstream attempts").getByRole("listitem")).toHaveCount(2);

    const openTraffic = async (id: string) => {
      await selectDiagnostic(page, "traffic");
      await page.getByLabel("Host (with port when not 80/443)").fill(scope.host);
      await page.getByLabel("Path (no query)").fill("/rate/");
      await page.getByLabel("Request ID (X-Request-ID)").fill(id);
    };
    const trafficCase = (id: string, code: string, conclusion: string, credential = token) =>
      trajectoryCase(
        code,
        conclusion,
        { question: "traffic", method: "GET", host: scope.host, path: "/rate/", request_id: id },
        ["--question", "traffic", "--host", scope.host, "--path", "/rate/", "--request-id", id],
        credential,
      );
    const rateID = "diag-console-rate";
    const allowedRateID = "diag-console-rate-allowed";
    const rateURL = `http://${scope.host}/rate/`;
    expect(
      (await traffic.get(rateURL, { headers: { "X-Request-ID": allowedRateID } })).status(),
    ).toBe(204);
    expect((await traffic.get(rateURL, { headers: { "X-Request-ID": rateID } })).status()).toBe(
      429,
    );
    await openTraffic(allowedRateID);
    const allowance = await trafficCase(allowedRateID, "traffic.decision_observed", "observed");
    expect(allowance).toMatchObject({
      evidence: [
        {
          traffic_decision: {
            control: "rate_limit",
            decision: "allowed",
            route_policy_bound: true,
          },
        },
      ],
    });
    await expect(page.getByLabel("Traffic-control evidence")).toContainText(
      "current route rate policy matched",
    );
    await openTraffic(rateID);
    const refusal = await trafficCase(rateID, "traffic.decision_observed", "observed");
    expect(refusal).toMatchObject({
      evidence: [
        {
          traffic_decision: {
            control: "rate_limit",
            decision: "refused",
            route_policy_bound: true,
          },
        },
      ],
    });
    await expect(page.getByLabel("Traffic-control evidence")).toContainText(
      "current route rate policy matched",
    );
    await openTraffic("diag-console-missing");
    await trafficCase("diag-console-missing", "traffic.no_decision_evidence", "unknown");
    const upstream429ID = "diag-console-upstream-429";
    const upstream429Path = "/plain/upstream-429";
    expect(
      (
        await traffic.get(`http://${scope.host}${upstream429Path}`, {
          headers: { "X-Request-ID": upstream429ID },
        })
      ).status(),
    ).toBe(429);
    await openTraffic(upstream429ID);
    await page.getByLabel("Path (no query)").fill(upstream429Path);
    const upstream429 = await trajectoryCase(
      "traffic.no_decision_evidence",
      "unknown",
      {
        question: "traffic",
        method: "GET",
        host: scope.host,
        path: upstream429Path,
        request_id: upstream429ID,
      },
      [
        "--question",
        "traffic",
        "--host",
        scope.host,
        "--path",
        upstream429Path,
        "--request-id",
        upstream429ID,
      ],
    );
    expect(upstream429.evidence).toEqual([]);

    const openWAF = async (id: string) => {
      await selectDiagnostic(page, "waf");
      await page.getByLabel("WAF event ID", { exact: true }).fill(id);
    };
    const wafCase = (id: string, code: string, conclusion: string, credential = token) =>
      trajectoryCase(
        code,
        conclusion,
        { question: "waf", event_id: id },
        ["--question", "waf", "--event-id", id],
        credential,
      );
    const absent = "wev_00000000000000000000000000000000";
    const handoffPath = "/api/v1/diagnose/waf-evaluation-context";
    let handoffInput: {
      target: Diagnosis["target"];
      event_id: string;
      policy_digest: string;
      operator_classified_benign: boolean;
    } | undefined;
    let wafID = absent;
    if (waf) {
      for (const [marker, outcome] of [
        ["diagnose", "interrupted_request"],
        ["response", "interrupted_response"],
      ] as const) {
        const id = `life-waf-${marker}`;
        const sent = await traffic.get(`http://${scope.host}/plain/x`, {
          headers: { "X-Fixture-Marker": marker, "X-Request-ID": id },
        });
        expect(sent.status()).toBe(403);
        wafID = sent.headers()["x-jul-waf-event"];
        expect(wafID).toMatch(/^wev_[0-9a-f]{32}$/);
        await openWAF(wafID);
        const found = await wafCase(wafID, "waf.event_observed", "observed");
        expect(found).toMatchObject({
          evidence: [{ waf_event: { outcome, origin_reached: marker === "response" } }],
        });
        await expect(page.getByLabel("WAF event", { exact: true })).toContainText(outcome);
        if (marker === "diagnose") {
          await openLifecycle("/plain/x", id);
          expect(await lifecycleCase("/plain/x", id)).toMatchObject({
            lifecycle: {
              last_observed_stage: "waf", waf_state: "blocked", dispatch_state: "not_run",
              status: 403, attempts_total: 0,
            },
            evidence: [{ waf_event: { event_id: wafID, outcome, origin_reached: false } }],
          });
          await expect(page.getByLabel("Exact request lifecycle")).toContainText("WAF: blocked");
        }
      }
      for (let i = 0; i < 256; i++) {
        expect(
          (
            await traffic.get(`http://${scope.host}/plain/x`, {
              headers: { "X-Fixture-Marker": "diagnose" },
            })
          ).status(),
        ).toBe(403);
      }
      const override = await traffic.get(`http://${scope.host}/waf-override/`, {
        headers: { "X-Fixture-Marker": "diagnose" },
      });
      expect(override.status()).toBe(403);
      wafID = override.headers()["x-jul-waf-event"];
      expect(wafID).toMatch(/^wev_[0-9a-f]{32}$/);
      await expect
        .poll(async () => {
          const native = await api.get(`/api/v1/waf/events?event_id=${wafID}`);
          return await native.json();
        })
        .toMatchObject({
          stats: { retained_events: 256 },
          events: [{ event_id: wafID, route: { scope: "override" } }],
        });
      await openWAF(wafID);
      const bound = await wafCase(wafID, "waf.event_observed", "observed");
      expect(bound).toMatchObject({
        evidence: [{ waf_event: { outcome: "interrupted_request", origin_reached: false } }],
        provenance: { records_read: 257 },
      });
      await expect(page.getByLabel("WAF event", { exact: true })).toContainText(
        "interrupted_request",
      );
      const control = () => traffic.get(`http://${scope.host}/waf-override/`);
      expect(await (await control()).text()).toBe("plain");
      const observed = DiagnosisSchema.parse(bound);
      const event = observed.evidence[0].waf_event;
      expect(event?.evaluation_scope).toBe("fixture-waf-override");
      if (!event) throw new Error("Missing exact WAF event");
      const input = {
        target: observed.target,
        event_id: wafID,
        policy_digest: event.policy_digest,
        operator_classified_benign: true,
      };
      handoffInput = input;
      const configBefore = await readFile(configPath, "utf8");
      const logBefore = await readFile(resolve(dir, "access.log"), "utf8");
      const refused = await api.post(handoffPath, {
        data: input,
        headers: { Authorization: `Bearer ${statusToken}` },
      });
      expect(refused.status()).toBe(403);
      expect((await api.post(handoffPath, { data: { ...input, event_id: absent } })).status()).toBe(409);
      expect(
        (await api.post(handoffPath, { data: { ...input, operator_classified_benign: false } })).status(),
      ).toBe(400);
      const apiExport = await api.post(handoffPath, { data: input });
      expect(apiExport.ok(), await apiExport.text()).toBe(true);
      const expectedContext = await apiExport.json();
      const diagnosisFile = resolve(dir, "waf-finding.json");
      await writeFile(diagnosisFile, JSON.stringify({ command: "diagnose", ok: true, diagnosis: observed }), { mode: 0o600 });
      const cliExport = JSON.parse(execFileSync(binary, [
        "propose", "--endpoint", adminURL, "--token-file", "-", "--diagnosis-file", diagnosisFile,
        "--recipe", "waf_evaluation", "--classify-benign", "--json",
      ], { input: token, env, encoding: "utf8", timeout: 15_000 }));
      expect(cliExport.evaluation_context).toEqual(expectedContext);
      const button = page.getByRole("button", { name: "Export WAF evaluation context" });
      await expect(button).toBeDisabled();
      await page.getByRole("checkbox", { name: /suspected false positive/ }).press("Space");
      await expect(button).toBeEnabled();
      await button.press("Enter");
      const rendered = page.getByLabel("WAF evaluation context", { exact: true });
      await expect(rendered).toContainText("fixture-waf-override");
      expect(JSON.parse((await rendered.textContent())!)).toEqual(expectedContext);
      const contextFile = resolve(dir, "waf-context.json");
      const fixtures = resolve(dir, "waf-fixtures.json");
      await writeFile(contextFile, JSON.stringify(expectedContext), { mode: 0o600 });
      await writeFile(fixtures, JSON.stringify({
        schema_version: 1, pack_id: "benign-marker", fixtures: [{
          id: "benign-application-request", category: "legitimate", description: "Synthetic application marker",
          method: "GET", path: "/waf-override/", headers: { "X-Fixture-Marker": "diagnose" },
          expected_outcome: "clean", expected_status: 200, expected_origin_reached: true,
        }, {
          id: "positive-control", category: "malicious", description: "Synthetic blocked marker",
          method: "GET", path: "/waf-override/", headers: { "X-Fixture-Marker": "fixture-denied" },
          expected_outcome: "interrupted_request", expected_status: 403, expected_origin_reached: false,
        }],
      }), { mode: 0o600 });
      const evaluation = spawnSync(binary, [
        "waf", "evaluate", "-config", configPath, "-diagnosis-context", contextFile, "-fixtures", fixtures, "-json",
      ], { env, encoding: "utf8", timeout: 15_000 });
      expect(evaluation.status, evaluation.stdout + evaluation.stderr).toBe(1);
      const report = JSON.parse(evaluation.stdout);
      expect(report.summary, evaluation.stdout + evaluation.stderr).toBeDefined();
      expect(report.summary).toMatchObject({
        scope: "fixture-waf-override", policy_digest: event.policy_digest, legitimate_blocked: 1,
      });
      expect(report.cases[1]).toMatchObject({ id: "positive-control", passed_expectation: true });
      await writeFile(contextFile, JSON.stringify({ ...expectedContext, scope: "global" }), { mode: 0o600 });
      const altered = spawnSync(binary, [
        "waf", "evaluate", "-config", configPath, "-diagnosis-context", contextFile, "-fixtures", fixtures, "-json",
      ], { env, encoding: "utf8", timeout: 15_000 });
      expect(altered.status).toBe(1);
      expect(JSON.parse(altered.stdout).error).toContain("context binding does not match");
      expect(await readFile(configPath, "utf8")).toBe(configBefore);
      expect(await readFile(resolve(dir, "access.log"), "utf8")).toBe(logBefore);
      expect(await (await control()).text()).toBe("plain");
    }
    await openWAF(absent);
    await wafCase(absent, waf ? "waf.no_event" : "waf.capability_unavailable", "unknown");
    await expect(page.getByLabel("WAF evaluation handoff")).toHaveCount(0);
    await selectDiagnostic(page, "upstream");
    await page.getByLabel("Request ID (X-Request-ID)").fill("");
    await page.getByLabel("Upstream pool", { exact: true }).fill("backend");
    const original = (
      (await poolFinding()) as { target: { serving_version: string; boot_id: string } }
    ).target;
    const raw = await readFile(configPath, "utf8");
    const nextConfig = raw.replace(
      "[upstreams.health_check]\nenabled = true",
      "[upstreams.health_check]\nenabled = false",
    );
    await writeFile(
      configPath,
      waf ? nextConfig.replace('mode = "block"', 'mode = "detect"') : nextConfig,
    );
    server.kill("SIGHUP");
    await expect
      .poll(async () => {
        const { serving_version } = (await (await api.get("/api/v1/status")).json()) as {
          serving_version: string;
        };
        return serving_version;
      })
      .not.toBe(original.serving_version);

    const sharedCase = async (label: string, data: object, flags: string[], credential: string) => {
      const response = await api.post("/api/v1/diagnose", {
        data,
        headers: { Authorization: `Bearer ${credential}` },
      });
      expect(response.status()).toBe(200);
      const fromAPI = await response.json();
      expect(fromAPI).toMatchObject({
        code: label,
        conclusion: "unknown",
        target: { boot_id: original.boot_id },
      });
      const args = [
        "diagnose",
        "--endpoint",
        adminURL,
        "--token-file",
        "-",
        "--question",
        "upstream",
        "--pool",
        "backend",
        ...flags,
      ];
      const opts = {
        cwd: root,
        env,
        input: credential,
        timeout: 15_000,
        encoding: "utf8" as const,
      };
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
    expect(disabled).toMatchObject({
      evidence: [expect.anything(), { member_health: { active: "disabled" } }],
    });
    await expect(page.getByLabel("Serving pool health")).toContainText("active disabled");

    const sentVersion = page.getByLabel("Sent under serving_version (optional)");
    await sentVersion.fill(original.serving_version);
    const stale = await sharedCase(
      "evidence.stale_generation",
      { ...poolScope, sent_under: { serving_version: original.serving_version } },
      ["--sent-under-version", original.serving_version],
      token,
    );
    expect(stale).toMatchObject({ evidence: [], provenance: { evidence_reads: 0 } });
    await expect(page.getByLabel("Serving pool health")).not.toContainText("active disabled");
    await sentVersion.fill("");
    await openTraffic(rateID);
    await trafficCase(rateID, "evidence.stale_generation", "unknown");
    if (waf) {
      await openWAF(wafID);
      const staleEvent = await wafCase(wafID, "evidence.stale_generation", "unknown");
      const staleHandoff = await api.post(handoffPath, { data: handoffInput });
      expect(staleHandoff.status()).toBe(409);
      expect((await staleHandoff.json()).error.code).toBe("stale_evidence");
      expect(staleEvent).toMatchObject({ evidence: [{ waf_event: { historical: true } }] });
      const detectID = "diag-console-detect";
      const passed = await traffic.get(`http://${scope.host}/plain/x`, {
        headers: { "X-Fixture-Marker": "diagnose", "X-Request-ID": detectID },
      });
      expect(passed.status()).toBe(200);
      let detected: { event_id: string }[] = [];
      await expect
        .poll(async () => {
          const result = await api.get(`/api/v1/waf/events?request_id=${detectID}`);
          expect(result.status()).toBe(200);
          ({ events: detected } = (await result.json()) as { events: { event_id: string }[] });
          return detected.length;
        })
        .toBe(1);
      await openWAF(detected[0].event_id);
      const observation = await wafCase(detected[0].event_id, "waf.event_observed", "observed");
      expect(observation).toMatchObject({
        evidence: [
          {
            waf_event: {
              outcome: "matched_observed",
              mode: "detect",
              origin_status: 200,
              client_status: 200,
            },
          },
        ],
      });
    }

    await page.evaluate((value) => sessionStorage.setItem("jul_admin_token", value), statusToken);
    await page.reload();
    await selectDiagnostic(page, "upstream");
    await page.getByLabel("Upstream pool", { exact: true }).fill("backend");
    await page.getByLabel("Request ID (X-Request-ID)").fill("diag-e2e-plain");
    await page.getByLabel("Host (with port when not 80/443)").fill(scope.host);
    await page.getByLabel("Path (no query)").fill("/plain/x");
    const denied = await sharedCase(
      "evidence.permission_denied",
      {
        ...poolScope,
        method: "GET",
        request_id: "diag-e2e-plain",
        host: scope.host,
        path: "/plain/x",
      },
      ["--request-id", "diag-e2e-plain", "--host", scope.host, "--path", "/plain/x"],
      statusToken,
    );
    expect(denied).toMatchObject({ provenance: { evidence_reads: 1 } });
    expect(
      denied.evidence.every((entry: { source: string }) => entry.source === "upstream.pool"),
    ).toBe(true);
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
    await new Promise<void>((ok, fail) => origin.close((err) => (err ? fail(err) : ok())));
    await new Promise<void>((ok, fail) => plain.close((err) => (err ? fail(err) : ok())));
    await rm(dir, { recursive: true, force: true });
  }
});
