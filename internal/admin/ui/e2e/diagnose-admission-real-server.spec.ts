/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { selectDiagnostic } from "./diagnostic-picker";
import { execFileSync, spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import { once } from "node:events";
import { mkdtemp, readFile, realpath, rm, writeFile } from "node:fs/promises";
import { createServer as createOrigin } from "node:http";
import { connect as connectH2, type ClientHttp2Session } from "node:http2";
import { createConnection, createServer, type Socket } from "node:net";
import { tmpdir } from "node:os";
import { resolve } from "node:path";
import { expect, request, test } from "@playwright/test";
import { DiagnosisSchema, type Diagnosis } from "../src/api/diagnosis";

test.use({ extraHTTPHeaders: {} });

function stable(d: Diagnosis) {
  return {
    ...d,
    freshness: { ...d.freshness, observed_at: "" },
    provenance: { ...d.provenance, duration_ms: 0 },
    evidence: d.evidence.filter((ev) => ev.source !== "pacing.runtime" || ev.fact !== "pool_sample"),
    admission: d.admission && {
      ...d.admission,
      transports: d.admission.transports.map((g) => ({
        ...g, queue: g.queue && { ...g.queue, sampled_at: "" },
      })),
    },
  };
}

function h2Status(client: ClientHttp2Session, path: string) {
  return new Promise<number | undefined>((ok, fail) => {
    const stream = client.request({ ":path": path });
    let status: number | undefined;
    stream.once("response", (headers) => { status = headers[":status"]; });
    stream.once("error", fail);
    stream.resume().once("end", () => ok(status));
    stream.end();
  });
}

function connectH3(binary: string, listen: string, cert: string, env: NodeJS.ProcessEnv) {
  const child = spawn(binary, ["-test.run=^TestHTTP3AdmissionOperatorClient$", "-test.timeout=35s"], {
    env: { ...env, JUL_H3_ADMISSION_LISTEN: listen, JUL_H3_ADMISSION_CERT: cert },
    stdio: ["pipe", "pipe", "pipe"],
  });
  let output = "", served = false;
  const exit = new Promise<number | Error>((ok) => {
    child.once("error", ok);
    child.once("close", (code) => ok(code ?? new Error(`QUIC client was terminated: ${output}`)));
  });
  const ready = new Promise<number>((ok) => {
    child.stdout.on("data", (chunk: Buffer) => {
      output += chunk.toString();
      if (output.includes("fixture served HTTP/3 204")) {
        served = true;
        ok(204);
      }
    });
    child.stderr.on("data", (chunk: Buffer) => { output += chunk.toString(); });
  });
  child.stdin.on("error", (err) => { output += err.message; });
  return {
    response: Promise.race([ready, exit.then((code) => new Error(`QUIC client exited before serving (${String(code)}): ${output}`))]),
    served: () => served,
    close: () => {
      if (!child.stdin.destroyed) child.stdin.end();
      return exit;
    },
  };
}

const cases = (["file_owned", "managed"] as const).flatMap((authority) =>
  (["tcp", "quic"] as const).map((transport) => ({ authority, transport })));

test("Upload admission identifies child and parent refusals from completed request evidence", async ({ page }) => {
  test.setTimeout(90_000);
  const root = resolve(import.meta.dirname, "../../../..");
  const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-pacing-diagnose-"));
  const jul = resolve(process.env.JUL_S1_CONSOLE_BIN ?? resolve(dir, "jul"));
  const config = resolve(dir, "jul.toml"), log = resolve(dir, "access.jsonl");
  const token = randomUUID();
  const env = {
    ...Object.fromEntries(Object.entries(process.env).filter(([k]) =>
      !k.startsWith("JUL_") && !/^(https?|all|no)_proxy$/i.test(k))),
    JUL_EFFECTIVE_VERSION_KEY_FILE: resolve(dir, "version.key"),
  };
  const received: number[] = [];
  let originRequests = 0;
  const origin = createOrigin((req, res) => {
    originRequests++;
    let bytes = 0;
    req.on("data", (chunk: Buffer) => { bytes += chunk.length; });
    req.on("end", () => {
      received.push(bytes);
      res.writeHead(204).end();
    });
  });
  const ports = [createServer(), createServer(), origin];
  let api: Awaited<ReturnType<typeof request.newContext>> | undefined;
  let child: ReturnType<typeof spawn> | undefined;
  let output = "";
  try {
    const [admin, listen, upstream] = await Promise.all(ports.map(async (port) => {
      port.listen(0, "127.0.0.1");
      await once(port, "listening");
      const address = port.address();
      if (!address || typeof address === "string") throw new Error("expected loopback test listener");
      return `127.0.0.1:${String(address.port)}`;
    }));
    if (!admin || !listen || !upstream) throw new Error("missing fixture listener");
    const url = `http://${admin}`;
    if (!process.env.JUL_S1_CONSOLE_BIN) {
      execFileSync("go", ["build", "-tags", "console", "-o", jul, "./cmd/jul"], { cwd: root, env, timeout: 60_000 });
    }
    execFileSync(jul, ["version-key", "init"], { cwd: root, env, timeout: 10_000 });
    const fixture = `
[global]
config_authority = "file_owned"
[admin]
enabled = true
listen = "${admin}"
token = "${token}"
console = true
history_dir = ${JSON.stringify(resolve(dir, "history"))}
[observability.access_log]
sinks = ["file"]
file = ${JSON.stringify(log)}
format = "json"
[upload_pacing]
enabled = true
rate_bytes_per_second = 1000000
burst_bytes = 65536
admission_timeout = "20ms"
[upload_pacing.subpools.media]
rate_bytes_per_second = 1000000
burst_bytes = 65536
[upload_pacing.subpools.exports]
rate_bytes_per_second = 1000000
burst_bytes = 65536
[[upstreams]]
name = "origin"
servers = ["${upstream}"]
[[servers]]
listen = "${listen}"
${["media", "exports"].map((pool) => `
[[servers.locations]]
match = { type = "exact", path = "/${pool}" }
proxy_pass = "http://origin"
upload_pacing_methods = ["PUT"]
upload_pacing_subpool = "${pool}"`).join("\n")}
`;
    await writeFile(config, fixture, { mode: 0o600 });
    await Promise.all(ports.slice(0, 2).map((port) =>
      new Promise<void>((ok, fail) => port.close((err) => err ? fail(err) : ok()))));
    child = spawn(jul, ["serve", "-config", config], { cwd: dir, env });
    const record = (chunk: Buffer) => { output = (output + chunk.toString()).slice(-32_768); };
    child.stdout?.on("data", record);
    child.stderr?.on("data", record);
    api = await request.newContext();
    const client = api;
    await expect.poll(async () => {
      if (child?.exitCode !== null || child.signalCode !== null) throw new Error(`jul exited: ${output}`);
      try {
        return (await client.get(`${url}/healthz`, { timeout: 500 })).status();
      } catch {
        return 0;
      }
    }, { timeout: 20_000 }).toBe(200);
    const servingVersion = async () => {
      const status = await client.get(`${url}/api/v1/status`, { headers: { Authorization: `Bearer ${token}` } });
      expect(status.status()).toBe(200);
      return ((await status.json()) as { serving_version: string }).serving_version;
    };
    const warmVersion = await servingVersion();
    // New children start empty. Warm them before tuning to a rate that cannot refill during admission.
    await new Promise<void>((ok) => setTimeout(ok, 100));
    await writeFile(config, fixture.replaceAll("rate_bytes_per_second = 1000000", "rate_bytes_per_second = 1"));
    expect(child.kill("SIGHUP")).toBe(true);
    await expect.poll(servingVersion).not.toBe(warmVersion);
    const put = async (pool: string, id: string) =>
      (await client.put(`http://${listen}/${pool}`, {
        data: Buffer.alloc(65536, 0x61), headers: { "X-Request-ID": id }, timeout: 3000,
      })).status();
    // One burst exhausts Media and the parent, but leaves Exports' child credit untouched.
    expect(await put("media", "drain")).toBe(204);
    expect(await Promise.all([put("media", "refused-child"), put("exports", "refused-parent")])).toEqual([429, 429]);
    expect(originRequests).toBe(1);
    expect(received).toEqual([65536]);

    await page.goto(`${url}/operations/diagnose`);
    await page.evaluate((value) => sessionStorage.setItem("jul_admin_token", value), token);
    await page.goto(`${url}/operations/diagnose`);
    await selectDiagnostic(page, "traffic");
    await page.getByLabel("Host (with port when not 80/443)").fill(listen);
    await page.getByLabel("Method", { exact: true }).fill("PUT");
    for (const { tier, pool, id } of [
      { tier: "child", pool: "media", id: "refused-child" },
      { tier: "parent", pool: "exports", id: "refused-parent" },
      { tier: "", pool: "exports", id: "not-observed" },
    ]) {
      const path = `/${pool}`, endpoint = `${url}/api/v1/diagnose`;
      const data = { question: "traffic", method: "PUT", host: listen, path, request_id: id };
      const response = await client.post(endpoint, { data, headers: { Authorization: `Bearer ${token}` } });
      expect(response.status()).toBe(200);
      const native = DiagnosisSchema.parse(await response.json());
      if (tier) {
        const entries = (await readFile(log, "utf8")).trim().split("\n").map((line) => JSON.parse(line) as unknown);
        expect(entries).toContainEqual(expect.objectContaining({
          request_id: id, status: 429, pacing_reason: "upload_admission_timeout",
          pacing_direction: "upload", pacing_tier: tier, pacing_pool: pool,
        }));
        expect(native.code).toBe("traffic.decision_observed");
        expect(native.evidence).toEqual(expect.arrayContaining([
          expect.objectContaining({ status: 429, traffic_decision: expect.objectContaining({ control: "upload_pacing", tier, pool }) }),
          expect.objectContaining({
            source: "pacing.runtime", fact: "pool_sample", time: expect.any(String),
            pacing_pool: expect.objectContaining({ direction: "upload", pool, lend_unused_capacity: false }),
          }),
        ]));
      } else {
        expect(native.code).toBe("traffic.no_decision_evidence");
        expect(native.evidence.some((ev) => ev.traffic_decision !== undefined)).toBe(false);
      }
      const rendered = execFileSync(jul, ["diagnose", "--question", "traffic", "--method", "PUT", "--host", listen,
        "--path", path, "--request-id", id, "--endpoint", url], {
        cwd: dir, env: { ...env, JUL_TOKEN: token }, timeout: 10_000, encoding: "utf8",
      });
      await page.getByLabel("Path (no query)").fill(path);
      await page.getByLabel("Request ID (X-Request-ID)").fill(id);
      const [browser] = await Promise.all([
        page.waitForResponse((res) => res.url() === endpoint && res.request().method() === "POST"),
        page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter"),
      ]);
      expect(stable(DiagnosisSchema.parse(await browser.json()))).toEqual(stable(native));
      const finding = page.getByRole("article", { name: "Diagnosis finding" });
      await expect(finding).toContainText(native.code);
      if (tier) {
        expect(rendered).toContain(`Budget tier: ${tier}`);
        expect(rendered).toContain(`Pacing pool: ${pool}`);
        await expect(finding.getByLabel("Traffic-control evidence")).toContainText(`budget tier ${tier}; pacing pool ${pool}`);
      } else {
        expect(rendered).not.toContain("Budget tier:");
        await expect(finding.getByLabel("Traffic-control evidence")).not.toContainText("budget tier");
      }
    }
    await page.goto(`${url}/routes`);
    await page.getByRole("row").filter({ hasText: "/media" }).click();
    const route = page.getByRole("dialog", { name: "exact /media" });
    await expect(route.getByText('upload_pacing_subpool = "media"', { exact: false })).toBeVisible();
    await route.getByRole("link", { name: "Open pacing pools in Traffic Controls" }).press("Enter");
    const pools = page.getByRole("heading", { name: "Hard-capped pacing subpools" });
    await expect(pools).toBeFocused();
    await page.setViewportSize({ width: 390, height: 844 });
    await page.getByRole("button", { name: "Upload pools", exact: true }).press("Enter");
    await expect(page.getByText("Saved lending policy: off")).toBeVisible();
    await expect(page.getByText("media: maximum 1 bytes/s", { exact: false })).toBeVisible();
    await expect(page.getByText("File-owned configuration: set", { exact: false })).toContainText("upload_pacing_subpool");
    await expect(page.getByRole("button", { name: "Save pool", exact: true })).toHaveCount(0);
    const uploadCard = page.getByText("Upload pacing", { exact: true }).first().locator("..");
    await expect(uploadCard.getByRole("button", { name: "Edit", exact: true })).toBeDisabled();
  } finally {
    if (child && child.exitCode === null && child.signalCode === null) {
      const exited = once(child, "exit");
      child.kill("SIGTERM");
      await exited;
    }
    await api?.dispose();
    await Promise.all(ports.filter((port) => port.listening).map((port) =>
      new Promise<void>((ok, fail) => port.close((err) => err ? fail(err) : ok()))));
    await rm(dir, { recursive: true, force: true });
  }
});

for (const { authority, transport } of cases) {
  const h3 = transport === "quic";
  test(`Listener Admission Diagnose ${h3 ? "observes real QUIC waits and recovery" : "separates TCP waits from HTTP/2 refusals"} (${authority})`, async ({ page }) => {
    test.setTimeout(90_000);
    const root = resolve(import.meta.dirname, "../../../..");
    const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-admission-diagnose-"));
    const packaged = h3 ? process.env.JUL_H3_CONSOLE_BIN : process.env.JUL_S1_CONSOLE_BIN;
    const jul = resolve(packaged ?? resolve(dir, "jul"));
    const config = resolve(dir, "jul.toml");
    const cert = resolve(dir, "listener.crt"), key = resolve(dir, "listener.key");
    const quicClient = resolve(dir, "quic-client.test");
    const token = randomUUID();
    const env = {
      ...Object.fromEntries(Object.entries(process.env).filter(([k]) =>
        !k.startsWith("JUL_") && !/^(https?|all|no)_proxy$/i.test(k))),
      JUL_EFFECTIVE_VERSION_KEY_FILE: resolve(dir, "version.key"),
    };
    const ports = Array.from({ length: 4 }, () => createServer());
    let api: Awaited<ReturnType<typeof request.newContext>> | undefined;
    let child: ReturnType<typeof spawn> | undefined;
    let held: Socket | undefined;
    let h2: ClientHttp2Session | undefined;
    const quicClients: ReturnType<typeof connectH3>[] = [];
    let output = "";
    const endpoint = "/api/v1/diagnose";
    try {
      const [admin, listen, control, unbound] = await Promise.all(ports.map(async (port) => {
        port.listen(0, "127.0.0.1");
        await once(port, "listening");
        const address = port.address();
        if (!address || typeof address === "string") throw new Error("expected loopback test listener");
        return `127.0.0.1:${String(address.port)}`;
      }));
      if (!admin || !listen || !control || !unbound) throw new Error("missing fixture listener");
      const url = `http://${admin}`;
      if (!packaged) execFileSync("go", ["build", "-tags", h3 ? "console http3" : "console", "-o", jul, "./cmd/jul"], {
        cwd: root, env, timeout: 60_000,
      });
      if (h3) {
        execFileSync("go", ["test", "-c", "-tags", "http3", "-o", quicClient, "./internal/server"], { cwd: root, env, timeout: 60_000 });
        execFileSync("openssl", [
          "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1",
          "-nodes", "-keyout", key, "-out", cert, "-days", "1", "-subj", "/CN=127.0.0.1",
          "-addext", "subjectAltName=IP:127.0.0.1",
        ], { timeout: 10_000, stdio: "pipe" });
      }
      execFileSync(jul, ["version-key", "init"], { cwd: root, env, timeout: 10_000 });
      await writeFile(config, `
[global]
config_authority = "${authority}"
[admin]
enabled = true
listen = "${admin}"
token = "${token}"
console = true
history_dir = ${JSON.stringify(resolve(dir, "history"))}
[observability.access_log]
enabled = false
[observability.metrics]
route_label = false
[observability.tracing]
enabled = false
[rate_limit]
enabled = true
rate = 1000
burst = 1000
max_conns = 1
[[servers]]
listen = "${listen}"
${h3 ? `[servers.tls]
enabled = true
cert = ${JSON.stringify(cert)}
key = ${JSON.stringify(key)}
[servers.http3]
enabled = true` : "h2c = true"}
[[servers.locations]]
match = { type = "exact", path = "/" }
return = 204
[[servers.locations]]
match = { type = "exact", path = "/limited" }
return = 204
[servers.locations.rate_limit]
enabled = true
rate = 1
burst = 1
[[servers]]
listen = "${control}"
[[servers.locations]]
match = { type = "exact", path = "/" }
return = 202
`, { mode: 0o600 });
      await Promise.all(ports.slice(0, 3).map((port) =>
        new Promise<void>((ok, fail) => port.close((err) => err ? fail(err) : ok()))));
      child = spawn(jul, ["serve", "-config", config], { cwd: root, env });
      const record = (chunk: Buffer) => { output = (output + chunk.toString()).slice(-32_768); };
      child.stdout?.on("data", record);
      child.stderr?.on("data", record);
      api = await request.newContext({ baseURL: url, extraHTTPHeaders: { Authorization: `Bearer ${token}` } });
      const client = api;
      const read = async (address: string) => {
        const response = await client.post(endpoint, { data: { question: "admission", listen: address }, timeout: 2000 });
        const body = await response.text();
        expect(response.status(), body).toBe(200);
        return DiagnosisSchema.parse(JSON.parse(body));
      };
      await expect.poll(async () => {
        if (child?.exitCode !== null || child.signalCode !== null) throw new Error(`jul exited: ${output}`);
        try {
          return (await client.get("/healthz", { timeout: 500 })).status();
        } catch {
          return 0;
        }
      }, { timeout: 20_000 }).toBe(200);
      await expect.poll(async () => (await read(listen)).code).toBe("admission.quiet");
      await page.goto(`${url}/operations/diagnose`);
      await page.evaluate((value) => sessionStorage.setItem("jul_admin_token", value), token);
      await page.goto(`${url}/operations/diagnose`);
      await selectDiagnostic(page, "admission");
      const parity = async (address: string, code: string, selected = transport) => {
        const native = await read(address);
        expect(native).toMatchObject({ code, scope: { question: "admission", listen: address }, provenance: { provider: "not_used" } });
        expect(native.scope.route_id).toBeUndefined();
        expect(native.scope.request_id).toBeUndefined();
        const cli = JSON.parse(execFileSync(jul, ["diagnose", "--question", "admission", "--listen", address, "--endpoint", url, "--json"], {
          cwd: root, env: { ...env, JUL_TOKEN: token }, timeout: 10_000, encoding: "utf8",
        })) as { diagnosis: unknown };
        expect(stable(DiagnosisSchema.parse(cli.diagnosis))).toEqual(stable(native));
        await page.getByLabel("Configured listener address").fill(address);
        await expect(page.getByLabel("Request ID (X-Request-ID)")).toHaveCount(0);
        const [response] = await Promise.all([
          page.waitForResponse((res) => res.url().endsWith(endpoint)),
          page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter"),
        ]);
        expect(stable(DiagnosisSchema.parse(await response.json()))).toEqual(stable(native));
        const finding = page.getByRole("article", { name: "Diagnosis finding" });
        await expect(finding).toContainText(code);
        await expect(finding.getByLabel("Next check")).toContainText(native.next_check.confirm);
        if (native.admission) {
          await expect(finding.getByRole("link", { name: "Open Overview" })).toHaveAttribute("href", "/");
          for (const gate of native.admission.transports) {
            const region = finding.getByLabel(gate.transport, { exact: true });
            await expect(region).toContainText(gate.state);
            if (gate.queue) await expect(region).toContainText(`${String(gate.queue.waiting)} waiting`);
          }
        }
        return native.admission?.transports.find((gate) => gate.transport === selected)?.queue;
      };

      if (h3) {
        const http3Parity = async (code: string) => {
          const res = await client.post(endpoint, { data: { question: "http3", listen }, timeout: 2000 });
          expect(res.status()).toBe(200);
          const native = DiagnosisSchema.parse(await res.json());
          expect(native.code).toBe(code);
          expect(native.provenance.provider).toBe("not_used");
          const cli = JSON.parse(execFileSync(jul, ["diagnose", "--question", "http3", "--listen", listen, "--endpoint", url, "--json"], {
            cwd: root, env: { ...env, JUL_TOKEN: token }, timeout: 10_000, encoding: "utf8",
          })) as { diagnosis: unknown };
          expect(stable(DiagnosisSchema.parse(cli.diagnosis))).toEqual(stable(native));
          await selectDiagnostic(page, "http3");
          await page.getByLabel("Configured listener address (optional)").fill(listen);
          const [response] = await Promise.all([
            page.waitForResponse((r) => r.url().endsWith(endpoint)),
            page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter"),
          ]);
          expect(stable(DiagnosisSchema.parse(await response.json()))).toEqual(stable(native));
          const rendered = page.getByRole("article", { name: "Diagnosis finding" });
          await expect(rendered.getByLabel("HTTP/3 listener evidence")).toContainText("Alt-Svc advertise");
          await expect(rendered.getByLabel("Limitations")).toContainText("External UDP reachability");
          await expect(rendered).toContainText(code);
          await selectDiagnostic(page, "admission");
        };

        expect(await parity(listen, "admission.quiet")).toMatchObject({ limit: 1, active: 0, waiting: 0, queued: 0 });
        await http3Parity("http3.quiet");
        const first = connectH3(quicClient, listen, cert, env);
        quicClients.push(first);
        expect(await first.response).toBe(204);
        const second = connectH3(quicClient, listen, cert, env);
        quicClients.push(second);
        await expect.poll(async () => (await read(listen)).code).toBe("admission.queue_observed");
        expect(await parity(listen, "admission.queue_observed")).toMatchObject({ limit: 1, active: 1, waiting: 1, queued: 1 });
        await http3Parity("http3.admission_wait");
        expect(second.served()).toBe(false);
        expect((await read(listen)).admission?.transports).toContainEqual(expect.objectContaining({
          transport: "tcp", queue: expect.objectContaining({ active: 0, waiting: 0, queued: 0 }),
        }));
        expect((await client.get(`http://${control}`, { headers: { Connection: "close" } })).status()).toBe(202);
        await expect.poll(async () => (await read(control)).admission?.transports[0]?.queue?.active).toBe(0);
        expect(await parity(control, "admission.quiet", "tcp")).toMatchObject({ active: 0, waiting: 0, queued: 0 });
        expect((await read(control)).admission?.transports).toContainEqual(expect.objectContaining({ transport: "quic", state: "not_installed" }));

        expect(await first.close()).toBe(0);
        expect(await second.response).toBe(204);
        expect(await parity(listen, "admission.queue_observed")).toMatchObject({ active: 1, waiting: 0, queued: 1 });
        await http3Parity("http3.local_serving_observed");
        return;
      }

      const listenPort = Number(listen.split(":")[1]);
      held = createConnection(listenPort, "127.0.0.1");
      await once(held, "connect");
      await expect.poll(async () => (await read(listen)).admission?.transports[0]?.queue?.active).toBe(1);
      h2 = connectH2(`http://${listen}`);
      let served = false;
      const pending = h2Status(h2, "/").then((status) => { served = true; return status; }, (error: unknown) => error);
      await expect.poll(async () => (await read(listen)).code).toBe("admission.queue_observed");
      expect(await parity(listen, "admission.queue_observed")).toMatchObject({ limit: 1, active: 1, waiting: 1, queued: 1 });
      expect(served).toBe(false);
      expect((await client.get(`http://${control}`, { headers: { Connection: "close" } })).status()).toBe(202);
      await expect.poll(async () => (await read(control)).admission?.transports[0]?.queue?.active).toBe(0);
      expect(await parity(control, "admission.quiet")).toMatchObject({ waiting: 0, queued: 0 });

      held.destroy();
      expect(await pending).toBe(204);
      const overlap = await Promise.all([h2Status(h2, "/limited"), h2Status(h2, "/limited")]);
      expect(overlap.sort()).toEqual([204, 429]);
      expect(await parity(listen, "admission.queue_observed")).toMatchObject({ active: 1, waiting: 0, queued: 1 });
      expect(await parity(unbound, "evidence.observation_unavailable")).toBeUndefined();
    } finally {
      held?.destroy();
      h2?.destroy();
      await Promise.all(quicClients.map((probe) => probe.close()));
      if (child && child.exitCode === null && child.signalCode === null) {
        const exited = once(child, "exit");
        child.kill("SIGTERM");
        await exited;
      }
      await api?.dispose();
      await Promise.all(ports.filter((port) => port.listening).map((port) =>
        new Promise<void>((ok, fail) => port.close((err) => err ? fail(err) : ok()))));
      await rm(dir, { recursive: true, force: true });
    }
  });
}
