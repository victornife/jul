/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { execFile, spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import { mkdir, open, readFile, rename, rm, writeFile } from "node:fs/promises";
import { createServer, request as sendHTTP, type Server } from "node:http";
import { resolve } from "node:path";
import { promisify } from "node:util";
import { expect, request, test } from "@playwright/test";
import { DiagnosisSchema } from "../src/api/diagnosis";
import type { WAFVerificationInput } from "../src/api/diagnosis";

const exec = promisify(execFile);
const root = resolve(import.meta.dirname, "../../../..");
const noWAF = process.env.JUL_WAF_VERIFY_NO_WAF === "1";
const observationHeader = "X-Jul-WAF-Observation";
const markerHeader = "X-Jul-Synthetic-Fixture";
const fixtureHost = "fixture.local";
const wireHeaders = { Connection: "close" };
const verifyPrompt = "Is the reviewed WAF policy change or recovery verified?";
const affectedRoute = "waf-affected";
const siblingRoute = "waf-sibling";
const benignMarker = "fixture-benign";
const differentBenignMarker = "fixture-different-benign";
const protectionMarker = "fixture-protection";
const unrelatedMarker = "fixture-origin-403";

async function bind(server: Server): Promise<string> {
  await new Promise<void>((ok) => server.listen(0, "127.0.0.1", ok));
  const address = server.address();
  if (!address || typeof address === "string") throw new Error("missing listener");
  return `127.0.0.1:${address.port}`;
}

const close = (server: Server) => new Promise<void>((ok) => server.close(() => ok()));
const rule = (marker: string, id: number) =>
  `SecRule REQUEST_HEADERS:${markerHeader} "@streq ${marker}" "id:${id},phase:1,deny,status:403,log"\n`;

for (const scenario of noWAF ? ["file_owned"] : ["managed", "file_owned", "managed-inline"]) {
  test(`retained WAF review, live verification and exact recovery (${scenario})`, async ({ page }, testInfo) => {
    test.setTimeout(150_000);
    page.setDefaultTimeout(12_000);
    const dir = testInfo.outputPath("instance");
    await mkdir(dir, { recursive: true, mode: 0o700 });
    const binary = resolve(process.env.JUL_WAF_VERIFY_CONSOLE_BIN ?? resolve(dir, "jul"));
    const config = resolve(dir, "jul.toml"), original = resolve(dir, "original.toml");
    const candidate = resolve(dir, "candidate.toml"), fixtures = resolve(dir, "fixtures.json");
    const contextPath = resolve(dir, "context.json"), reviewPath = resolve(dir, "review.json");
    const manifest = resolve(dir, "manifest.json"), proofPath = resolve(dir, "assets.json");
    const refsPath = resolve(dir, "verification.json"), asset = resolve(dir, "synthetic-policy.conf");
    const tokenPath = resolve(dir, "token");
    const env = {
      ...process.env,
      TMPDIR: process.env.TMPDIR ?? dir,
      GOTMPDIR: process.env.GOTMPDIR ?? dir,
      JUL_EFFECTIVE_VERSION_KEY_FILE: resolve(dir, "version.key"),
      JUL_WAF_REVIEW_TOKEN: `waf-review-${randomUUID()}`,
      JUL_WAF_REVIEW_STATUS: `waf-status-${randomUUID()}`,
    };
    const affected: string[] = [], sibling: string[] = [];
    const inline = scenario === "managed-inline";
    const benignBody = inline ? '{"fruit":"apple"}' : "";
    const benignStatus = inline ? 201 : 200;
    const postHeaders = { "Content-Type": "application/json" };
    let holdOrigin: ((finish: () => void) => void) | undefined;
    const origin = createServer((req, res) => {
      const marker = String(req.headers[markerHeader.toLowerCase()] ?? "");
      affected.push(marker);
      if (marker === unrelatedMarker) res.statusCode = 403;
      else if (req.method === "POST") res.statusCode = 201;
      res.setHeader(observationHeader, "origin-supplied-this-header");
      const finish = () => { res.end("affected-origin"); };
      if (holdOrigin) holdOrigin(finish);
      else finish();
    });
    const siblingOrigin = createServer((req, res) => {
      expect(req.headers[observationHeader.toLowerCase()]).toBeUndefined();
      sibling.push(String(req.headers[markerHeader.toLowerCase()] ?? ""));
      res.setHeader(observationHeader, "origin-supplied-this-header");
      res.end("separate-sibling-origin");
    });
    const front = createServer(), control = createServer();
    const [backend, siblingBackend, listen, admin] = await Promise.all([origin, siblingOrigin, front, control].map(bind));
    await Promise.all([close(front), close(control)]);
    const adminURL = `http://${admin}`;
    const api = await request.newContext({ baseURL: adminURL, extraHTTPHeaders: { Authorization: `Bearer ${env.JUL_WAF_REVIEW_TOKEN}` } });
    const denied = await request.newContext({ baseURL: adminURL, extraHTTPHeaders: { Authorization: `Bearer ${env.JUL_WAF_REVIEW_STATUS}` } });
    let child: ReturnType<typeof spawn> | undefined;
    let logs = "";
    const runAt = async (cwd: string, ...args: string[]) => {
      try {
        return (await exec(binary, args, { cwd, env, timeout: 30_000 })).stdout;
      } catch (e) {
        const failure = e as { stdout?: string; stderr?: string };
        throw new Error(`jul ${args.slice(0, 2).join(" ")} failed: ${failure.stdout ?? ""} ${failure.stderr ?? ""}`);
      }
    };
    const run = (...args: string[]) => runAt(dir, ...args);
    const cli = async (cmd: string, ...args: string[]) => JSON.parse(await run(cmd, "--endpoint", adminURL, "--token-file", tokenPath, "--json", ...args));
    const status = async () => {
      const response = await api.get("/api/v1/status");
      expect(response.status()).toBe(200);
      return response.json();
    };
    const verify = async (input: WAFVerificationInput, client = api) => {
      const response = await client.post("/api/v1/diagnose", { data: { question: "waf_verify", waf_verification: input } });
      expect(response.status(), await response.text()).toBe(200);
      const raw = await response.text();
      for (const secret of [benignMarker, differentBenignMarker, protectionMarker, backend, siblingBackend, asset, env.JUL_WAF_REVIEW_TOKEN]) {
        expect(raw).not.toContain(secret);
      }
      return DiagnosisSchema.parse(JSON.parse(raw));
    };
    const parity = async (input: WAFVerificationInput) => {
      const diagnosis = await verify(input);
      await writeFile(refsPath, JSON.stringify(input), { mode: 0o600 });
      const flags = ["--question", "waf_verify", "--waf-verification-file", refsPath];
      const terminal = await cli("diagnose", ...flags);
      expect(terminal.diagnosis.code).toBe(diagnosis.code);
      expect(terminal.diagnosis.waf_verification).toEqual(diagnosis.waf_verification);
      expect(terminal.diagnosis.next_check).toEqual(diagnosis.next_check);
      if (diagnosis.waf_verification) {
        const rendered = await run("diagnose", "--endpoint", adminURL, "--token-file", tokenPath, ...flags);
        expect(rendered).toContain(`WAF verification: ${diagnosis.waf_verification.state}`);
        expect(rendered).toContain(`publication: ${diagnosis.waf_verification.publication}`);
        expect(rendered).toContain(`protection control: ${diagnosis.waf_verification.protection_control}`);
      }
      return diagnosis;
    };
    const send = async (path: string, marker: string, statusCode: number, body?: string, extraHeaders?: Record<string, string>,
      requestBody = marker === benignMarker ? benignBody : "") => {
      const response = await new Promise<{ status?: number; id?: string; event?: string; content: string }>((ok, reject) => {
        const req = sendHTTP(`http://${listen}${path}`, {
          method: requestBody ? "POST" : "GET",
          headers: { Host: fixtureHost, ...wireHeaders, [observationHeader]: "1", [markerHeader]: marker,
            ...(requestBody ? { ...postHeaders, "Content-Length": String(Buffer.byteLength(requestBody)) } : {}), ...extraHeaders },
          signal: AbortSignal.timeout(5_000),
        }, (res) => {
          let content = "";
          res.setEncoding("utf8");
          res.on("data", (chunk) => { content += String(chunk); });
          res.on("error", reject);
          res.on("end", () => { ok({ status: res.statusCode, id: res.headers[observationHeader.toLowerCase()] as string, event: res.headers["x-jul-waf-event"] as string, content }); });
        });
        req.on("error", reject);
        req.end(requestBody || undefined);
      });
      expect(response.status).toBe(statusCode);
      if (body) expect(response.content).toBe(body);
      expect(response.id).toMatch(/^wob_[0-9a-f]{32}$/);
      return { id: response.id!, event: response.event };
    };
    try {
      if (!process.env.JUL_WAF_VERIFY_CONSOLE_BIN) {
        await exec("go", ["build", "-tags", noWAF ? "console" : "waf console", "-o", binary, "./cmd/jul"], { cwd: root, env, timeout: 120_000 });
      }
      await run("version-key", "init");
      const authority = scenario === "file_owned" ? "file_owned" : "managed";
      const protectionRules = rule(protectionMarker, 100002);
      const externalRules = protectionRules + (scenario === "managed" ? `# ${"fixture padding ".repeat(74_000)}\n` : "");
      const policyRules = (originalPolicy: boolean) =>
        (originalPolicy ? rule(benignMarker, 100001) + rule(differentBenignMarker, 100003) : "") + (inline ? protectionRules : "");
      const policy = (section: string, originalPolicy: boolean) => `[${section}]
enabled = true
mode = "block"
crs_enabled = false
${inline ? "" : 'directives_files = ["synthetic-policy.conf"]'}
${policyRules(originalPolicy) ? `inline_rules = '''\n${policyRules(originalPolicy)}'''` : ""}
`;
      const over = authority === "file_owned";
      const source = (before: boolean) => `
[global]
config_authority = "${authority}"
[global.inspection]
max_buffered_bytes = "512m"
[observability.access_log]
enabled = false
[admin]
enabled = true
listen = "${admin}"
history_dir = ${JSON.stringify(resolve(dir, "history"))}
[admin.rbac]
enabled = true
[[admin.rbac.principals]]
name = "waf-review"
role = "admin"
token = "\${env:JUL_WAF_REVIEW_TOKEN}"
[[admin.rbac.roles]]
name = "waf_status"
permissions = ["status:read"]
[[admin.rbac.principals]]
name = "waf-status"
role = "waf_status"
token = "\${env:JUL_WAF_REVIEW_STATUS}"
${over && !noWAF ? `[[upstreams]]
name = "affected-pool"
servers = ["${backend}"]
[[upstreams]]
name = "sibling-pool"
servers = ["${siblingBackend}"]
` : ""}
${noWAF || over ? "" : policy("waf", before)}
[[servers]]
listen = "${listen}"
[[servers.locations]]
route_id = "${affectedRoute}"
match = { type = "exact", path = "/affected" }
proxy_pass = "http://${over && !noWAF ? "affected-pool" : backend}"
${!noWAF && over ? policy("servers.locations.waf", before) : ""}
[[servers.locations]]
route_id = "${siblingRoute}"
match = { type = "exact", path = "/sibling" }
proxy_pass = "http://${over && !noWAF ? "sibling-pool" : siblingBackend}"
`;
      await Promise.all([
        writeFile(tokenPath, env.JUL_WAF_REVIEW_TOKEN, { mode: 0o600 }),
        writeFile(asset, externalRules, { mode: 0o600 }),
        writeFile(config, source(true), { mode: 0o600 }),
        writeFile(original, source(true), { mode: 0o600 }),
        writeFile(candidate, source(false), { mode: 0o600 }),
      ]);
      child = spawn(binary, ["serve", "-config", config], { cwd: dir, env, stdio: ["ignore", "pipe", "pipe"] });
      child.stderr?.on("data", (chunk) => { logs = (logs + String(chunk)).slice(-8192); });
      await expect.poll(async () => (await api.get("/api/v1/status").catch(() => null))?.status(), { message: "tagged Jul must start" }).toBe(200);
      await page.setExtraHTTPHeaders({ Authorization: `Bearer ${env.JUL_WAF_REVIEW_TOKEN}` });
      await page.goto(`${adminURL}/operations/diagnose`);
      if (noWAF) {
        expect((await parity({})).code).toBe("waf.capability_unavailable");
        await page.getByRole("radio", { name: verifyPrompt }).press("Space");
        await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
        await expect(page.getByText("This build does not include WAF inspection.")).toBeVisible();
        return;
      }
      if (!over) {
        const initialized = await status();
        if (initialized.config_state !== "managed_clean") {
          const disk = (await cli("diagnose", "--question", "disk", "--host", listen, "--path", "/affected")).diagnosis.disk;
          expect(await cli("apply", "--adopt-external", "--base-version", disk.source_version)).toMatchObject({ terminal: true });
        }
      }
      const initial = await status();
      const before = await send("/affected", benignMarker, 403);
      const beforeProtection = await send("/affected", protectionMarker, 403);
      await send("/sibling", "fixture-sibling-before", 200, "separate-sibling-origin");
      expect(affected).toEqual([]);
      expect(sibling).toEqual(["fixture-sibling-before"]);
      const finding = (await cli("diagnose", "--question", "waf", "--event-id", before.event!)).diagnosis;
      expect(JSON.stringify(finding)).not.toContain("rule_binding");
      expect(finding).toMatchObject({ code: "waf.event_observed", evidence: [{ waf_event: {
        outcome: "interrupted_request", origin_reached: false, would_interrupt: true,
        route_id: affectedRoute, listen, decision: "policy_interruption", enforcement: "enforced",
        ...(!inline ? { external_digest: expect.stringMatching(/^ev1:/) } : {}),
      } }] });
      const textFinding = await run("diagnose", "--endpoint", adminURL, "--token-file", tokenPath,
        "--question", "waf", "--event-id", before.event!);
      expect(textFinding).toContain("Transaction enforcement: enforced; decision: policy_interruption");
      await writeFile(refsPath, JSON.stringify(finding), { mode: 0o600 });
      const proposed = await cli("propose", "--diagnosis-file", refsPath, "--recipe", "waf_evaluation", "--classify-benign");
      const exported = proposed.evaluation_context;
      expect(exported).toMatchObject({ scope: over ? affectedRoute : "global", before: { authority, route_id: affectedRoute } });
      expect(exported.before.rule_binding).toMatch(/^ev1:/);
      expect(exported.before.route_binding).toMatch(/^ev1:/);
      expect(JSON.stringify(exported)).not.toContain(benignMarker);
      expect(JSON.stringify(exported)).not.toContain(asset);
      await page.getByRole("radio", { name: "What did WAF record for this transaction?" }).press("Space");
      await page.getByLabel("WAF event ID", { exact: true }).fill(before.event!);
      await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
      await page.getByLabel(/I classify this benign/).press("Space");
      await page.getByRole("button", { name: "Export WAF evaluation context" }).press("Enter");
      await expect.poll(async () => JSON.parse(await page.getByLabel("WAF evaluation context", { exact: true }).innerText())).toEqual(exported);
      await page.getByRole("button", { name: "Continue to WAF verification" }).press("Enter");
      await writeFile(contextPath, JSON.stringify(exported), { mode: 0o600 });
      await run("waf", "manifest", "-config", original, "-scope", exported.scope, "-out", manifest);
      const fixturePack = { schema_version: 1, pack_id: "harmless-review-fixtures", fixtures: [
        { id: "review-benign", category: "legitimate", method: inline ? "POST" : "GET", host: fixtureHost, path: "/affected",
          headers: { ...wireHeaders, ...(inline ? postHeaders : {}), [markerHeader]: benignMarker }, body: benignBody,
          origin_status: benignStatus, expected_outcome: "clean", expected_status: benignStatus, expected_origin_reached: true },
        { id: "review-protection", category: "malicious", method: "GET", host: fixtureHost, path: "/affected", headers: { ...wireHeaders, [markerHeader]: protectionMarker },
          expected_outcome: "interrupted_request", expected_status: 403, expected_origin_reached: false },
      ] };
      const evaluate = () => run("waf", "evaluate", "-config", candidate, "-baseline", original, "-diagnosis-context", contextPath, "-fixtures", fixtures, "-verification-review-out", reviewPath, "-json");
      if (!over) {
        const control = { ...fixturePack.fixtures[1], headers: { [markerHeader]: "fixture-harmless-unmatched" },
          expected_outcome: "clean", expected_status: 200, expected_origin_reached: true };
        await writeFile(fixtures, JSON.stringify({ ...fixturePack, fixtures: [fixturePack.fixtures[0], control] }), { mode: 0o600 });
        await expect(evaluate()).rejects.toThrow("still-interrupted protection controls");
        const partial = JSON.parse(await readFile(reviewPath, "utf8"));
        expect((await parity({ review: partial })).waf_verification).toMatchObject({ evaluation: "fixture_coverage_missing", publication: "not_checked", state: "unverified" });
        const alternateBenign = { ...fixturePack.fixtures[0], headers: { ...fixturePack.fixtures[0].headers, [markerHeader]: differentBenignMarker } };
        await writeFile(fixtures, JSON.stringify({ ...fixturePack, fixtures: [alternateBenign, fixturePack.fixtures[1]] }), { mode: 0o600 });
        await expect(evaluate()).rejects.toThrow("denied by a different rule than the original incident");
        const wrongIncident = JSON.parse(await readFile(reviewPath, "utf8"));
        expect((await parity({ review: wrongIncident })).waf_verification)
          .toMatchObject({ evaluation: "incident_rule_mismatch", publication: "not_checked", state: "unverified" });
        await page.getByLabel("Signed WAF review JSON").fill(JSON.stringify(wrongIncident));
        await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
        await expect(page.getByText("incident rule mismatch", { exact: true })).toBeVisible();
      }
      await writeFile(fixtures, JSON.stringify(fixturePack), { mode: 0o600 });
      await evaluate();
      const review = JSON.parse(await readFile(reviewPath, "utf8"));
      expect((await parity({ review })).waf_verification).toMatchObject({ evaluation: "verified", installed_policy: "identity_changed", state: "unverified" });
      expect((await verify({ review }, denied)).code).toBe("evidence.permission_denied");
      expect((await status()).serving_version).toBe(initial.serving_version);
      expect(affected).toEqual([]);
      const publishFile = async (text: string, expected: string) => {
        await writeFile(`${config}.new`, text, { mode: 0o600 });
        await rename(`${config}.new`, config);
        await expect.poll(async () => (await status()).serving_version).toBe(expected);
      };
      let promotion = "";
      let snapshot = "";
      if (over) {
        await publishFile(source(false), review.candidate_version);
      } else {
        const applied = await cli("apply", "--config", candidate, "--base-version", initial.persisted_version);
        expect(applied).toMatchObject({ terminal: true, outcome: "applied_live" });
        promotion = applied.apply_id;
        const change = await cli("diagnose", "--question", "change", "--host", listen, "--path", "/affected", "--route-id", affectedRoute, "--apply-id", promotion);
        snapshot = change.diagnosis.change.history.snapshot_id;
      }
      const base = { review, ...(over ? { activation: exported.before.activation + 1 } : { apply_id: promotion }) };
      expect((await parity(base)).waf_verification).toMatchObject({ evaluation: "verified", publication: "confirmed", installed_policy: "matched", benign_exchange: "missing", state: "unverified" });
      const benign = await send("/affected", benignMarker, benignStatus, "affected-origin");
      const protection = await send("/affected", protectionMarker, 403);
      const differentProtection = await send("/affected", protectionMarker, 403, undefined, { "X-Request-ID": "different-caller-request-id" });
      const other403 = await send("/affected", unrelatedMarker, 403, "affected-origin");
      const controlResponse = await send("/sibling", "fixture-sibling-after", 200, "separate-sibling-origin");
      expect(affected).toEqual([benignMarker, unrelatedMarker]);
      expect(sibling).toEqual(["fixture-sibling-before", "fixture-sibling-after"]);
      const live = { ...base, benign_observation: benign.id, protection_observation: protection.id, sibling_observation: controlResponse.id,
        sibling_route_id: siblingRoute, expected_benign_status: benignStatus, expected_sibling_status: 200 };
      if (inline) {
        const differentBody = await send("/affected", benignMarker, benignStatus, "affected-origin", undefined, '{"fruit":"mango"}');
        expect((await parity({ ...live, benign_observation: differentBody.id })).waf_verification?.benign_exchange).toBe("reviewed_control_mismatch");
      }
      expect((await parity({ ...live, protection_observation: other403.id })).waf_verification?.protection_control).toBe("expected_waf_interruption_missing");
      expect((await parity({ ...live, protection_observation: differentProtection.id })).waf_verification?.protection_control).toBe("reviewed_control_mismatch");
      expect((await parity({ ...live, protection_observation: beforeProtection.id })).waf_verification?.protection_control).toBe("stale_activation");
      expect((await parity({ ...live, sibling_observation: other403.id })).waf_verification?.sibling_control).toBe("scope_mismatch");
      expect((await parity(live)).code).toBe("waf.live_verified");
      await page.getByLabel("Signed WAF review JSON").fill(JSON.stringify(review));
      await page.getByLabel(over ? "File-owner activation" : "Managed publication receipt ID").fill(over ? String(base.activation) : promotion);
      await page.getByLabel("Benign observation ID").fill(benign.id);
      await page.getByLabel("Protection observation ID").fill(other403.id);
      await page.getByLabel("Sibling observation ID").fill(controlResponse.id);
      await page.getByLabel("Sibling stable route ID").fill(siblingRoute);
      await page.getByLabel("Expected benign HTTP status").fill(String(benignStatus));
      await page.getByLabel("Expected sibling HTTP status").fill("200");
      await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
      await expect(page.getByText("expected waf interruption missing", { exact: true })).toBeVisible();
      await page.getByLabel("Protection observation ID").fill(protection.id);
      await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
      await expect(page.getByRole("heading", { name: "WAF verification: live verified" })).toBeVisible();

      let rollback = "";
      let drainedObservation: string | undefined;
      let spanningAssets: WAFVerificationInput["assets"];
      const assetCommand = (manifestPath = manifest) => run("waf", "verify-assets", "-config", original, "-manifest", manifestPath,
        "-verification-review", reviewPath, "-verification-proof-out", proofPath, "-json");
      if (over) {
        const held = new Promise<() => void>((arrived) => { holdOrigin = arrived; });
        const drain = send("/affected", benignMarker, 200, "affected-origin");
        const finish = await Promise.race([held, drain.then(() => {
          throw new Error("old exchange completed before the origin was released");
        })]);
        holdOrigin = undefined;
        const fifo = resolve(dir, "coordinated-manifest");
        await exec("mkfifo", ["-m", "600", fifo], { cwd: dir, env });
        const pendingProof = assetCommand(fifo);
        const writer = await Promise.race([open(fifo, "w"), pendingProof.then(() => {
          throw new Error("verification completed before the manifest was released");
        })]);
        try {
          await publishFile(source(true), initial.serving_version);
        } finally {
          finish();
          try {
            await writer.writeFile(await readFile(manifest));
          } finally {
            await writer.close();
          }
        }
        await pendingProof;
        spanningAssets = JSON.parse(await readFile(proofPath, "utf8"));
        drainedObservation = (await drain).id;
      } else {
        const recovered = await cli("rollback", "--history-id", snapshot, "--base-version", (await status()).persisted_version);
        expect(recovered).toMatchObject({ terminal: true, outcome: "applied_live" });
        rollback = recovered.apply_id;
      }
      expect((await parity(live)).waf_verification?.publication).toBe(over ? "stale_activation" : "stale_receipt");
      const restoredBenign = await send("/affected", benignMarker, 403);
      const restoredProtection = await send("/affected", protectionMarker, 403);
      const restoredSibling = await send("/sibling", "fixture-sibling-restored", 200, "separate-sibling-origin");
      const recovery = { ...live, recovery: true, benign_observation: restoredBenign.id, protection_observation: restoredProtection.id,
        sibling_observation: restoredSibling.id, ...(over ? { activation: exported.before.activation + 2 } : { apply_id: rollback, promotion_apply_id: promotion }) };
      if (drainedObservation) {
        expect((await parity({ ...recovery, benign_observation: drainedObservation })).waf_verification?.benign_exchange).toBe("stale_activation");
      }
      if (spanningAssets) {
        expect((await parity({ ...recovery, assets: spanningAssets })).waf_verification)
          .toMatchObject({ publication: "confirmed", installed_policy: "matched", benign_exchange: "confirmed",
            previous_policy: "matched", assets: "stale_proof", state: "unverified" });
      }
      if (!inline) {
        await writeFile(asset, externalRules + "# same-path synthetic asset change\n", { mode: 0o600 });
        await expect(assetCommand()).rejects.toThrow();
        const changedAssets = JSON.parse(await readFile(proofPath, "utf8"));
        expect((await parity({ ...recovery, assets: changedAssets })).waf_verification).toMatchObject({ assets: "asset_changed", state: "unverified" });
      }
      if (over) {
        const alternate = resolve(dir, "other-working-directory");
        await mkdir(alternate);
        await writeFile(resolve(alternate, "synthetic-policy.conf"), externalRules, { mode: 0o600 });
        const verifyCopy = runAt(alternate, "waf", "verify-assets", "-config", original, "-manifest", manifest,
          "-verification-review", reviewPath, "-verification-proof-out", proofPath, "-json");
        await expect(verifyCopy).rejects.toThrow("deployment_asset_set_unverified");
        const copyProof = JSON.parse(await readFile(proofPath, "utf8"));
        expect((await parity({ ...recovery, assets: copyProof })).waf_verification).toMatchObject({ assets: "deployment_asset_set_unverified", state: "unverified" });
      }
      let assets: WAFVerificationInput["assets"];
      if (!inline) {
        await writeFile(asset, externalRules, { mode: 0o600 });
        await assetCommand();
        assets = JSON.parse(await readFile(proofPath, "utf8"));
      }
      expect(await parity({ ...recovery, assets })).toMatchObject({
        code: "waf.recovery_verified",
        waf_verification: { previous_policy: "matched", assets: inline ? "no_external_assets" : "verified" },
      });
      if (!inline) {
        // Leave the restored activation and its valid signed proof in place.
        const driftedRules = externalRules.replace("id:100002,", "id:100004,");
        expect(driftedRules).not.toBe(externalRules);
        await writeFile(asset, driftedRules, { mode: 0o600 });
        const drift = await parity({ ...recovery, assets });
        expect(drift).toMatchObject({
          code: "waf.verification_incomplete",
          waf_verification: {
            state: "unverified", publication: "confirmed", installed_policy: "matched", previous_policy: "matched",
            assets: "asset_changed", benign_exchange: "confirmed", protection_control: "confirmed", sibling_control: "confirmed",
          },
        });
        await writeFile(asset, externalRules, { mode: 0o600 });
      }
      await page.getByLabel("Verify exact recovery").press("Space");
      if (over) await page.getByLabel("File-owner activation").fill(String(recovery.activation));
      else {
        await page.getByLabel("Managed rollback receipt ID").fill(rollback);
        await page.getByLabel("Previous managed publication receipt ID").fill(promotion);
      }
      await page.getByLabel("Benign observation ID").fill(restoredBenign.id);
      await page.getByLabel("Protection observation ID").fill(restoredProtection.id);
      await page.getByLabel("Sibling observation ID").fill(restoredSibling.id);
      if (spanningAssets) {
        await page.getByLabel("Signed native asset proof JSON").fill(JSON.stringify(spanningAssets));
        await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
        await expect(page.getByText("stale proof", { exact: true })).toBeVisible();
      }
      if (assets) await page.getByLabel("Signed native asset proof JSON").fill(JSON.stringify(assets));
      await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
      await expect(page.getByRole("heading", { name: "WAF verification: recovery verified" })).toBeVisible();
      expect(affected).toEqual(over || inline ? [benignMarker, unrelatedMarker, benignMarker] : [benignMarker, unrelatedMarker]);
      expect(sibling).toEqual(["fixture-sibling-before", "fixture-sibling-after", "fixture-sibling-restored"]);
      if (over) {
        const newFinding = (await cli("diagnose", "--question", "waf", "--event-id", restoredBenign.event!)).diagnosis;
        await writeFile(refsPath, JSON.stringify(newFinding), { mode: 0o600 });
        const newExport = (await cli("propose", "--diagnosis-file", refsPath, "--recipe", "waf_evaluation", "--classify-benign")).evaluation_context;
        await writeFile(contextPath, JSON.stringify(newExport), { mode: 0o600 });
        await evaluate();
        const newReview = JSON.parse(await readFile(reviewPath, "utf8"));
        await writeFile(asset, externalRules + "# harmless comment added after candidate review\n", { mode: 0o600 });
        await publishFile(source(false), newReview.candidate_version);
        expect((await parity({ review: newReview, activation: newExport.before.activation + 1 })).waf_verification)
          .toMatchObject({ publication: "confirmed", installed_policy: "identity_changed", state: "unverified" });
        await writeFile(asset, externalRules, { mode: 0o600 });
        await publishFile(source(true), initial.serving_version);
        const controlBenign = await send("/affected", benignMarker, 403);
        const controlProtection = await send("/affected", protectionMarker, 403);
        const controlSibling = await send("/sibling", "fixture-sibling-candidate-mismatch", 200, "separate-sibling-origin");
        await assetCommand();
        const newAssets = JSON.parse(await readFile(proofPath, "utf8"));
        expect((await parity({
          ...recovery, review: newReview, activation: newExport.before.activation + 2, assets: newAssets,
          benign_observation: controlBenign.id, protection_observation: controlProtection.id, sibling_observation: controlSibling.id,
        })).waf_verification)
          .toMatchObject({ publication: "confirmed", installed_policy: "matched", previous_policy: "identity_changed", state: "unverified" });
        expect(affected).toEqual([benignMarker, unrelatedMarker, benignMarker]);
        expect(sibling).toEqual(["fixture-sibling-before", "fixture-sibling-after", "fixture-sibling-restored", "fixture-sibling-candidate-mismatch"]);
      }
      if (inline) {
        const current = (await cli("diagnose", "--question", "waf", "--event-id", restoredBenign.event!)).diagnosis;
        await writeFile(refsPath, JSON.stringify(current), { mode: 0o600 });
        const { evaluation_context: context } = await cli("propose", "--diagnosis-file", refsPath, "--recipe", "waf_evaluation", "--classify-benign");
        await writeFile(contextPath, JSON.stringify(context), { mode: 0o600 });
        await writeFile(candidate, source(false).replace('path = "/affected"', 'path = "/reassigned"'), { mode: 0o600 });
        await evaluate();
        const reassignedReview = JSON.parse(await readFile(reviewPath, "utf8"));
        const applied = await cli("apply", "--config", candidate, "--base-version", (await status()).persisted_version);
        expect(applied).toMatchObject({ terminal: true, outcome: "applied_live" });
        const change = await cli("diagnose", "--question", "change", "--host", listen, "--path", "/reassigned", "--route-id", affectedRoute, "--apply-id", applied.apply_id);
        const recovered = await cli("rollback", "--history-id", change.diagnosis.change.history.snapshot_id,
          "--base-version", (await status()).persisted_version);
        const controls = [
          await send("/affected", benignMarker, 403),
          await send("/affected", protectionMarker, 403),
          await send("/sibling", "fixture-sibling-route-reassigned", 200, "separate-sibling-origin"),
        ];
        expect((await parity({
          ...recovery, review: reassignedReview, apply_id: recovered.apply_id, promotion_apply_id: applied.apply_id,
          benign_observation: controls[0].id, protection_observation: controls[1].id, sibling_observation: controls[2].id,
        })).waf_verification).toMatchObject({
          evaluation: "verified", publication: "confirmed", installed_policy: "matched", previous_policy: "scope_changed", state: "unverified",
        });
        expect(affected).toEqual(inline ? [benignMarker, unrelatedMarker, benignMarker] : [benignMarker, unrelatedMarker]);
        expect(sibling.at(-1)).toBe("fixture-sibling-route-reassigned");
      }
      if (!over) {
        const limitedToken = resolve(dir, "limited-token");
        await writeFile(limitedToken, env.JUL_WAF_REVIEW_STATUS, { mode: 0o600 });
        const deniedCLI = JSON.parse(await run("diagnose", "--endpoint", adminURL, "--token-file", limitedToken, "--json",
          "--question", "waf_verify", "--waf-verification-file", refsPath));
        expect(deniedCLI.diagnosis.code).toBe("evidence.permission_denied");
        expect(deniedCLI.diagnosis.waf_verification).toBeUndefined();
        await page.setExtraHTTPHeaders({ Authorization: `Bearer ${env.JUL_WAF_REVIEW_STATUS}` });
        await page.reload();
        await page.getByRole("radio", { name: verifyPrompt }).press("Space");
        await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
        await expect(page.getByText("This evidence requires current status:read and observability:read permissions.")).toBeVisible();
        await expect(page.getByLabel("WAF verification postconditions")).toHaveCount(0);
      }
    } catch (error) {
      await testInfo.attach("Jul log", { body: logs, contentType: "text/plain" });
      throw error;
    } finally {
      if (child && child.exitCode === null && child.signalCode === null) {
        const stopped = new Promise<void>((ok) => child!.once("exit", () => ok()));
        child.kill("SIGTERM");
        await stopped;
      }
      await Promise.all([api.dispose(), denied.dispose(), close(origin), close(siblingOrigin)]);
      await rm(dir, { recursive: true, force: true });
    }
  });
}
