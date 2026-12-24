/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { execFileSync, spawn, type ChildProcess } from "node:child_process";
import { randomUUID } from "node:crypto";
import { mkdtemp, readFile, realpath, rm, writeFile } from "node:fs/promises";
import { connect } from "node:http2";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { resolve } from "node:path";
import { expect, request, test } from "@playwright/test";
import { DiagnosisSchema } from "../src/api/diagnosis";
import { RouteCorrectionProposalSchema } from "../src/api/routeCorrectionProposal";

async function stop(child: ChildProcess | undefined) {
  if (!child || child.exitCode !== null || child.signalCode !== null) return;
  const done = new Promise<void>((ok) => child.once("exit", () => ok()));
  child.kill("SIGTERM");
  const timer = setTimeout(() => child.kill("SIGKILL"), 5000);
  await done;
  clearTimeout(timer);
}

async function address() {
  const listener = createServer();
  await new Promise<void>((ok, fail) => {
    listener.once("error", fail);
    listener.listen(0, "127.0.0.1", ok);
  });
  const addr = listener.address();
  await new Promise<void>((ok, fail) => listener.close((err) => (err ? fail(err) : ok())));
  if (!addr || typeof addr === "string") throw new Error("No numeric fixture listener");
  return `127.0.0.1:${addr.port}`;
}

const nativePath = "/echo.EchoService/Echo";

async function sendNativeGRPC(listen: string, id: string, text = "unavailable") {
  const session = connect(`http://${listen}`);
  try {
    const message = Buffer.from(text);
    const frame = Buffer.concat([Buffer.from([0, 0, 0, 0, message.length + 2, 10, message.length]), message]);
    return await new Promise<string>((ok, fail) => {
      session.once("error", fail);
      const stream = session.request({
        ":method": "POST", ":path": nativePath,
        "content-type": "application/grpc", te: "trailers", "x-request-id": id,
      });
      let status: string | undefined;
      stream.once("response", (headers) => { status = headers["grpc-status"]?.toString(); });
      stream.once("trailers", (headers) => { status = headers["grpc-status"]?.toString(); });
      stream.setTimeout(5000, () => stream.destroy(new Error("Native gRPC fixture timed out")));
      stream.once("error", fail);
      stream.once("end", () => status === undefined ? fail(new Error("Missing gRPC status")) : ok(status));
      stream.resume();
      stream.end(frame);
    });
  } finally {
    session.destroy();
  }
}

test("gRPC Diagnose and Propose pin one RPC across both native authorities", async ({ page }) => {
  test.setTimeout(180_000);
  const root = resolve(import.meta.dirname, "../../../..");
  const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-grpc-diagnose-"));
  const binary = resolve(process.env.JUL_GRPC_CONSOLE_BIN ?? resolve(dir, "jul"));
  const fixture = resolve(dir, "backend.test");
  const token = randomUUID();
  const serverCert = resolve(dir, "grpc-server.pem");
  const clientCert = resolve(dir, "grpc-client.pem");
  const clientKey = resolve(dir, "grpc-client.key");
  const env = {
    ...Object.fromEntries(
      Object.entries(process.env).filter(
        ([name]) => !name.startsWith("JUL_") && !/^(https?|all|no)_proxy$/i.test(name),
      ),
    ),
    JUL_GRPC_OPERATOR_FIXTURE: dir,
    GRPC_FIXTURE_TOKEN: token,
  };
  const build = (args: string[]) => execFileSync("go", args, { cwd: root, env, timeout: 120_000 });
  let backend: ChildProcess | undefined;
  let jul: ChildProcess | undefined;
  try {
    for (const [cert, key, usage, subject] of [
      [serverCert, resolve(dir, "grpc-server.key"), "serverAuth", "/CN=grpc-fixture-server"],
      [clientCert, clientKey, "clientAuth", "/CN=grpc-fixture-client"],
    ] as const) {
      execFileSync("openssl", [
        "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1",
        "-nodes", "-keyout", key, "-out", cert, "-days", "1", "-subj", subject,
        "-addext", `extendedKeyUsage=${usage}`, "-addext", "subjectAltName=IP:127.0.0.1",
      ], { timeout: 10_000, stdio: "pipe" });
    }
    if (!process.env.JUL_GRPC_CONSOLE_BIN) {
      build(["build", "-tags", "grpc console", "-o", binary, "./cmd/jul"]);
    }
    build(["test", "-c", "-tags", "grpc", "-o", fixture, "./internal/transcode"]);
    backend = spawn(fixture, ["-test.run=^TestGRPCOperatorBackendFixture$", "-test.timeout=170s"], {
      env: { ...env, JUL_GRPC_OPERATOR_CLIENT_CA: clientCert },
      stdio: ["pipe", "inherit", "inherit"],
    });
    const ready = resolve(dir, "backend-addr");
    await expect
      .poll(async () => {
        if (backend?.exitCode !== null) throw new Error("gRPC fixture exited before ready");
        try {
          return await readFile(ready, "utf8");
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
          return "";
        }
      })
      .toMatch(/^127\.0\.0\.1:\d+$/);
    const backendAddr = await readFile(ready, "utf8");
    const backendTLSAddr = await readFile(resolve(dir, "backend-tls-addr"), "utf8");
    const descriptor = resolve(dir, "api.pb");
    const controlDescriptor = resolve(dir, "control.pb");
    const descriptorBytes = await readFile(descriptor);
    const changedDescriptor = Buffer.concat([descriptorBytes, Buffer.from([0x10, 0x01])]);
    await writeFile(controlDescriptor, descriptorBytes, { mode: 0o600 });
    const key = resolve(dir, "version.key");
    execFileSync(binary, ["version-key", "init", "-file", key], { env });

    for (const authority of ["managed", "file_owned"] as const) {
      const listen = await address();
      const secureListen = await address();
      const admin = await address();
      const adminURL = `http://${admin}`;
      const source = resolve(dir, `${authority}.toml`);
      const original = `
[global]
config_authority = "${authority}"
[observability.access_log]
format = "json"
sinks = ["file"]
file = ${JSON.stringify(resolve(dir, `${authority}-access.jsonl`))}
[admin]
enabled = true
listen = "${admin}"
history_dir = ${JSON.stringify(resolve(dir, `${authority}-history`))}
[admin.rbac]
enabled = true
[[admin.rbac.principals]]
name = "fixture-admin"
role = "admin"
token = "\${env:GRPC_FIXTURE_TOKEN}"
[[servers]]
listen = "${listen}"
h2c = true
[[servers.locations]]
route_id = "grpc-fixture"
match = { type = "prefix", path = "/v1/" }
[servers.locations.grpc_transcode]
target = "${backendAddr}"
descriptor_set = ${JSON.stringify(descriptor)}
[[servers.locations]]
route_id = "grpc-independent-control"
match = { type = "exact", path = "/v1/echo/control" }
[servers.locations.grpc_transcode]
target = "${backendAddr}"
descriptor_set = ${JSON.stringify(controlDescriptor)}
[[servers.locations]]
route_id = "grpc-native-control"
match = { type = "exact", path = "${nativePath}" }
proxy_pass = "http://${backendAddr}"
grpc = true
`;
      const backendTLS = `
[[servers]]
listen = "${secureListen}"
h2c = true
[[servers.locations]]
route_id = "grpc-mtls-native"
match = { type = "exact", path = "${nativePath}" }
proxy_pass = "https://${backendTLSAddr}"
grpc = true
[servers.locations.backend_tls]
ca_mode = "file_only"
ca_file = ${JSON.stringify(serverCert)}
client_cert = ${JSON.stringify(clientCert)}
client_key = ${JSON.stringify(clientKey)}
[[servers.locations]]
route_id = "grpc-mtls-transcode"
match = { type = "exact", path = "/v1/echo" }
[servers.locations.backend_tls]
ca_mode = "file_only"
ca_file = ${JSON.stringify(serverCert)}
client_cert = ${JSON.stringify(clientCert)}
client_key = ${JSON.stringify(clientKey)}
[servers.locations.grpc_transcode]
target = "${backendTLSAddr}"
tls = true
use_reflection = true
`;
      const api = await request.newContext({
        baseURL: adminURL,
        extraHTTPHeaders: { Authorization: `Bearer ${token}` },
      });
      let activeBinary = binary;
      const cli = (verb: string, ...args: string[]) =>
        JSON.parse(
          execFileSync(
            activeBinary,
            [verb, "--endpoint", adminURL, "--token-file", "-", "--json", ...args],
            {
              env,
              input: token,
              encoding: "utf8",
              timeout: 15_000,
            },
          ),
        );
      const deploy = async (raw: string, reviewed?: string, program = binary) => {
        if (reviewed !== undefined) expect(await readFile(source, "utf8")).toBe(reviewed);
        await stop(jul);
        await writeFile(source, raw, { mode: 0o600 });
        execFileSync(program, ["check", "-config", source], { env });
        activeBinary = program;
        jul = spawn(program, ["serve", "-config", source, "-effective-version-key-file", key], {
          cwd: dir,
          env,
          stdio: ["ignore", "ignore", "pipe"],
        });
        let logs = "";
        jul.stderr?.on("data", (data: Buffer) => {
          logs = (logs + data).slice(-8192);
        });
        await expect
          .poll(
            async () => {
              if (jul?.exitCode !== null) throw new Error(logs);
              try {
                return (await api.get("/readyz", { timeout: 500 })).status();
              } catch (error) {
                if (error instanceof Error && /ECONNREFUSED|Timeout/.test(error.message)) return 0;
                throw error;
              }
            },
            { timeout: 15_000 },
          )
          .toBe(200);
      };
      const send = (id: string, body: string, emptyResponse = false) =>
        fetch(`http://${listen}/v1/echo`, {
          method: "POST",
          headers: { "X-Request-ID": id, "Content-Type": "application/json", "Grpc-Metadata-Fixture-Empty-Unary": String(emptyResponse) },
          body,
          signal: AbortSignal.timeout(5000),
        });
      const control = async () => {
        for (const path of ["control", "same-mapping"]) {
          const reply = await fetch(`http://${listen}/v1/echo/${path}?message=keep`, {
            signal: AbortSignal.timeout(5000),
          });
          expect(await reply.json()).toEqual({ message: `id=${path} msg=keep` });
        }
      };
      const scope = (id: string, path = "/v1/echo") => ({
        question: "grpc",
        method: "POST",
        host: listen,
        path,
        request_id: id,
      });
      const stable = (d: ReturnType<typeof DiagnosisSchema.parse>) => ({
        ...d,
        provenance: { ...d.provenance, duration_ms: 0 },
        freshness: { ...d.freshness, observed_at: "" },
        next_check: { ...d.next_check, request: "" },
      });
      const diagnose = async (id: string, code: string, rpc?: string, path = "/v1/echo") => {
        const res = await api.post("/api/v1/diagnose", { data: scope(id, path) });
        expect(res.ok(), await res.text()).toBe(true);
        const finding = DiagnosisSchema.parse(await res.json());
        expect(finding).toMatchObject({ code, provenance: { provider: "not_used" } });
        const evidence = finding.evidence.find((e) => e.grpc_outcome);
        if (rpc)
          expect(evidence).toMatchObject({
            route_id: path === nativePath ? "grpc-native-control" : "grpc-fixture",
            grpc_outcome: { rpc, mode: path === nativePath ? "native" : "transcoded" },
          });
        const output = cli(
          "diagnose",
          "--question",
          "grpc",
          "--method",
          "POST",
          "--host",
          listen,
          "--path",
          path,
          "--request-id",
          id,
        );
        expect(stable(DiagnosisSchema.parse(output.diagnosis))).toEqual(stable(finding));
        return finding;
      };
      const status = async () => (await (await api.get("/api/v1/status")).json()).serving_version;
      try {
        await deploy(original + backendTLS);
        expect(await sendNativeGRPC(secureListen, "grpc-mtls-native-sample", "verified")).toBe("0");
        const reflected = await fetch(`http://${secureListen}/v1/echo`, {
          method: "POST", headers: { "Content-Type": "application/json" },
          body: '{"message":"mTLS"}', signal: AbortSignal.timeout(5000),
        });
        expect(await reflected.json()).toEqual({ message: "mTLS" });
        await page.setExtraHTTPHeaders({ Authorization: `Bearer ${token}` });
        await page.goto(`${adminURL}/operations/diagnose`);
        await page.locator('input[type="radio"][value="backend_tls"]').press("Space");
        for (const [route, transport] of [["grpc-mtls-native", "grpc"], ["grpc-mtls-transcode", "grpc_transcode"]] as const) {
          const raw = await api.post("/api/v1/diagnose", { data: { question: "backend_tls", route_id: route } });
          expect(raw.ok(), await raw.text()).toBe(true);
          const finding = DiagnosisSchema.parse(await raw.json());
          expect(finding).toMatchObject({ backend_tls: {
            transport, policy_source: "route", client_installed: true, state: "observed",
            observations: expect.arrayContaining([{ time: expect.any(String), member: expect.any(String), source: "traffic", outcome: "verified_server" }]),
          } });
          if (transport === "grpc_transcode")
            expect(finding.backend_tls?.observations).toContainEqual(expect.objectContaining({ source: "reflection", outcome: "verified_server" }));
          const output = cli("diagnose", "--question", "backend_tls", "--route-id", route);
          expect(stable(DiagnosisSchema.parse(output.diagnosis))).toEqual(stable(finding));
          await page.getByLabel("Backend TLS route ID").fill(route);
          const fromConsole = page.waitForResponse((r) => r.url().endsWith("/api/v1/diagnose") && r.request().method() === "POST");
          await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
          expect(stable(DiagnosisSchema.parse(await (await fromConsole).json()))).toEqual(stable(finding));
          await expect(page.getByLabel("Diagnosis finding")).toContainText("verified_server");
        }
        await deploy(original);
        if (authority === "managed") {
          const route = await api.post("/api/v1/routes/test", {
            data: { method: "POST", host: listen, path: "/v1/echo" },
          });
          expect(route.ok(), await route.text()).toBe(true);
          const { base_version: baseVersion } = await route.json();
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
        }
        const rejected = await send("grpc-rejected", "{");
        expect(rejected.status).toBe(400);
        await rejected.body?.cancel();
        await diagnose("grpc-rejected", "grpc.mapping_rejected");
        const app = await send("grpc-application-status", '{"message":"fail"}');
        expect(app.status).toBe(404);
        await app.body?.cancel();
        await diagnose(
          "grpc-application-status",
          "grpc.application_status",
          "echo.EchoService.Echo",
        );
        const initial = await send("grpc-before", '{"message":"hello"}');
        expect(await initial.json()).toEqual({ message: "hello" });
        await control();
        const serving = await status();

        await page.setExtraHTTPHeaders({ Authorization: `Bearer ${token}` });
        await page.goto(`${adminURL}/operations/diagnose`);
        await page
          .getByRole("radio", { name: "What happened to this gRPC request?" })
          .press("Space");
        await page.getByLabel("Method", { exact: true }).fill("POST");
        await page.getByLabel("Host (with port when not 80/443)").fill(listen);
        const followLifecycle = async (id: string, outcome: string, status: number) => {
          const result = await api.post("/api/v1/diagnose", {
            data: { question: "lifecycle", method: "POST", host: listen, path: "/v1/echo", request_id: id },
          });
          expect(result.status(), await result.text()).toBe(200);
          const observed = DiagnosisSchema.parse(await result.json());
          expect(observed).toMatchObject({
            lifecycle: {
              status, last_observed_stage: "grpc",
              dispatch_state: outcome === "mapping_rejected" ? "not_run" : "observed",
            },
            evidence: expect.arrayContaining([
              expect.objectContaining({ grpc_outcome: expect.objectContaining({ outcome, mode: "transcoded" }) }),
            ]),
          });
          if (outcome === "transport_failure") {
            expect(observed.evidence.find((e) => e.grpc_outcome)?.grpc_outcome?.grpc_status).toBeUndefined();
          }
          expect(stable(DiagnosisSchema.parse(cli(
            "diagnose", "--question", "lifecycle", "--method", "POST", "--host",
            listen, "--path", "/v1/echo", "--request-id", id,
          ).diagnosis))).toEqual(stable(observed));
          await page.getByRole("radio", { name: "What happened in this exact request?" }).press("Space");
          await page.getByLabel("Path (no query)").fill("/v1/echo");
          await page.getByLabel("Request ID (X-Request-ID)").fill(id);
          const response = page.waitForResponse((res) => res.url().endsWith("/api/v1/diagnose"));
          await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
          expect(stable(DiagnosisSchema.parse(await (await response).json()))).toEqual(stable(observed));
          await expect(page.getByLabel("Exact request lifecycle")).toContainText("Last observed stage: grpc");
          await expect(page.getByLabel("Exact request lifecycle")).toContainText(String(status));
        };
        await followLifecycle("grpc-rejected", "mapping_rejected", 400);
        await followLifecycle("grpc-application-status", "application_status", 404);
        await page.getByRole("radio", { name: "What happened to this gRPC request?" }).press("Space");
        const nativeStatus = await sendNativeGRPC(listen, "grpc-native");
        expect(nativeStatus).toBe("14");
        const nativeFinding = await diagnose(
          "grpc-native", "grpc.application_status", "echo.EchoService.Echo", nativePath,
        );
        expect(nativeFinding.evidence.find((e) => e.grpc_outcome)?.grpc_outcome).toMatchObject({
          grpc_status: "Unavailable", backend: backendAddr,
        });
        await page.getByLabel("Path (no query)").fill(nativePath);
        await page.getByLabel("Request ID (X-Request-ID)").fill("grpc-native");
        const nativeObserved = page.waitForResponse((res) => res.url().endsWith("/api/v1/diagnose"));
        await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
        expect(stable(DiagnosisSchema.parse(await (await nativeObserved).json()))).toEqual(stable(nativeFinding));
        await expect(page.getByRole("button", { name: "Review correction" })).toHaveCount(0);
        const empty = await send("grpc-empty-ok", '{"message":"hello"}', true);
        expect(empty.status).toBe(500);
        await empty.body?.cancel();
        const unattributed = await diagnose("grpc-empty-ok", "grpc.unattributed", "echo.EchoService.Echo");
        expect(unattributed.evidence.find((e) => e.grpc_outcome)?.grpc_outcome?.grpc_status).toBeUndefined();
        await page.getByLabel("Path (no query)").fill("/v1/echo");
        await page.getByLabel("Request ID (X-Request-ID)").fill("grpc-empty-ok");
        const emptyObserved = page.waitForResponse((res) => res.url().endsWith("/api/v1/diagnose"));
        await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
        expect(stable(DiagnosisSchema.parse(await (await emptyObserved).json()))).toEqual(stable(unattributed));
        await expect(page.getByRole("button", { name: "Review correction" })).toHaveCount(0);
        const finding = await diagnose(
          "grpc-application-status",
          "grpc.application_status",
          "echo.EchoService.Echo",
        );
        const access = await readFile(resolve(dir, `${authority}-access.jsonl`), "utf8");
        await page.getByLabel("Path (no query)").fill("/v1/echo");
        await page.getByLabel("Request ID (X-Request-ID)").fill("grpc-application-status");
        const observed = page.waitForResponse((res) => res.url().endsWith("/api/v1/diagnose"));
        await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
        expect(stable(DiagnosisSchema.parse(await (await observed).json()))).toEqual(
          stable(finding),
        );
        await expect(page.getByLabel("Diagnosis finding")).toContainText("echo.EchoService.Echo");
        await page
          .getByLabel("Operator-confirmed owner or approval reference")
          .fill("fixture-owner");
        await page
          .getByLabel("Owner-confirmed replacement RPC")
          .fill("echo.EchoService.Replacement");
        const reviewResponse = page.waitForResponse((res) =>
          res.url().endsWith("/api/v1/diagnose/proposal"),
        );
        await page.getByRole("button", { name: "Review correction" }).press("Enter");
        const reviewed = await reviewResponse;
        expect(reviewed.ok(), await reviewed.text()).toBe(true);
        const refusedReview = await api.post("/api/v1/diagnose/proposal", {
          data: { ...reviewed.request().postDataJSON(), finding: unattributed },
        });
        expect(refusedReview.ok()).toBe(false);
        expect((await refusedReview.json()).error).toBeDefined();
        const review = RouteCorrectionProposalSchema.parse(await reviewed.json());
        if (review.schema !== "jul.selective-proposal.v1")
          throw new Error("Missing selective review");
        const findingFile = resolve(dir, `${authority}-finding.json`);
        const reviewFile = resolve(dir, `${authority}-review.json`);
        await writeFile(
          findingFile,
          JSON.stringify({ command: "diagnose", ok: true, diagnosis: finding }),
          { mode: 0o600 },
        );
        const saved = cli(
          "propose",
          "--diagnosis-file",
          findingFile,
          "--recipe",
          "grpc_unary_mapping",
          "--owner-reference",
          "fixture-owner",
          "--rpc",
          "echo.EchoService.Replacement",
        );
        const cliReview = RouteCorrectionProposalSchema.parse(saved.proposal);
        if (cliReview.schema !== "jul.selective-proposal.v1")
          throw new Error("CLI did not return a selective review");
        expect(cliReview.selective.edit).toEqual(review.selective.edit);
        expect(cliReview.assessment).toEqual(review.assessment);
        await writeFile(reviewFile, JSON.stringify(saved), { mode: 0o600 });
        const exported = cli(
          "propose",
          "--diagnosis-file",
          findingFile,
          "--review-file",
          reviewFile,
          "--export",
        );
        await page.getByRole("button", { name: "Revalidate and export patch" }).press("Enter");
        const wire = page.getByLabel("Typed patch export");
        await expect(wire).toContainText("route_set_grpc_unary_mapping");
        const handoff = JSON.parse((await wire.textContent())!);
        expect(handoff.ops).toEqual([exported.proposal.patch_operation]);
        await writeFile(descriptor, changedDescriptor);
        try {
          const stale = await api.post("/api/config/patch/candidate", { data: handoff });
          expect(stale.status(), await stale.text()).toBe(409);
          expect((await stale.json()).error.code).toBe("stale_evidence");
        } finally {
          await writeFile(descriptor, descriptorBytes);
        }
        const plan = await api.post("/api/config/patch/candidate", { data: handoff });
        expect(plan.ok(), await plan.text()).toBe(true);
        const candidate = await plan.json();
        expect(candidate.diff.modifications).toEqual([
          expect.objectContaining({
            before: "echo.EchoService.Echo",
            after: "echo.EchoService.Replacement",
          }),
          ...["descriptor_sha256", "from_rpc", "method", "path", "to_rpc"].map((field) =>
            expect.objectContaining({
              name: `servers.*.locations.*.grpc_transcode.unary_mapping.${field}`,
            }),
          ),
        ]);
        expect(candidate.proposal_sharing_acknowledgement).toMatch(/^psa1_/);
        expect(await readFile(source, "utf8")).toBe(original);
        expect(await readFile(resolve(dir, `${authority}-access.jsonl`), "utf8")).toBe(access);
        expect(await status()).toBe(serving);
        if (authority === "managed") {
          const submit = () => api.post("/api/v1/config/patch/apply", {
            data: {
              ...handoff,
              proposal_sharing_acknowledgement: candidate.proposal_sharing_acknowledgement,
            },
            headers: { "Idempotency-Key": randomUUID() },
          });
          await writeFile(controlDescriptor, changedDescriptor);
          try {
            const refused = await submit();
            expect(refused.status(), await refused.text()).toBe(409);
            expect((await refused.json()).error).toMatchObject({
              code: "drift_detected",
              message: expect.stringContaining("reload failed during publish"),
            });
            expect(await status()).toBe(serving);
            await expect.poll(() => readFile(source, "utf8")).toBe(original);
            await control();
          } finally {
            await writeFile(controlDescriptor, descriptorBytes);
          }
          const res = await submit();
          expect(res.ok(), await res.text()).toBe(true);
          const { apply_id: id } = await res.json();
          await expect
            .poll(
              async () =>
                (await (await api.get(`/api/config/applies/${id}`)).json()).result?.reload?.outcome,
            )
            .toBe("applied_live");
        } else {
          const refused = await api.post("/api/v1/config/patch/apply", {
            data: handoff,
            headers: { "Idempotency-Key": randomUUID() },
          });
          expect(refused.status()).toBe(409);
          expect((await refused.json()).error.code).toBe("config_authority_read_only");
          await deploy(candidate.candidate, original);
        }
        expect(await status()).not.toBe(serving);
        const replacement = await send("grpc-corrected", '{"message":"hello"}');
        expect(await replacement.json()).toEqual({ message: "replacement:hello" });
        await diagnose("grpc-corrected", "grpc.application_status", "echo.EchoService.Replacement");
        await control();

        if (authority === "managed") {
          const history = await (await api.get("/api/v1/config/history")).json();
          expect(history.entries[0].previous_version).toBe(handoff.base_version);
          const id = history.entries[0].id;
          const diff = cli("diff", "--history-id", id);
          expect(diff.modifications).toContainEqual(
            expect.objectContaining({
              before: "echo.EchoService.Replacement",
              after: "echo.EchoService.Echo",
            }),
          );
          expect(
            cli(
              "rollback",
              "--history-id",
              id,
              "--base-version",
              diff.base_version,
              "--poll-timeout",
              "10s",
            ),
          ).toMatchObject({
            terminal: true,
            outcome: "applied_live",
          });
        } else {
          await deploy(original, candidate.candidate);
        }
        const restored = await send("grpc-recovered", '{"message":"hello"}');
        expect(await restored.json()).toEqual({ message: "hello" });
        await diagnose("grpc-recovered", "grpc.application_status", "echo.EchoService.Echo");
        await control();
        if (authority === "file_owned") {
          await stop(backend);
          const offline = await send("grpc-offline", '{"message":"hello"}');
          expect(offline.status).toBe(503);
          await offline.body?.cancel();
          await diagnose("grpc-offline", "grpc.transport_failure");
          await followLifecycle("grpc-offline", "transport_failure", 503);
          const lean = resolve(process.env.JUL_SELECTIVE_LEAN_BIN ?? resolve(dir, "jul-lean"));
          if (!process.env.JUL_SELECTIVE_LEAN_BIN) {
            build(["build", "-o", lean, "./cmd/jul"]);
          }
          const plain =
            original.slice(0, original.indexOf("[servers.locations.grpc_transcode]")) +
            "return = 204\n";
          await deploy(plain, original, lean);
          await diagnose("grpc-lean", "grpc.capability_unavailable");
        }
      } finally {
        await api.dispose();
        await stop(jul);
      }
    }
  } finally {
    await stop(jul);
    await stop(backend);
    await rm(dir, { recursive: true, force: true });
  }
});
