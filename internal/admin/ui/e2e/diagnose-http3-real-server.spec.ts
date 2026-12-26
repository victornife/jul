/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { selectDiagnostic } from "./diagnostic-picker";
import { execFileSync, spawn, type ChildProcess } from "node:child_process";
import { randomUUID } from "node:crypto";
import { createSocket } from "node:dgram";
import { once } from "node:events";
import { mkdtemp, readFile, realpath, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { connect } from "node:http2";
import { createServer as createReservation, type Server } from "node:net";
import { tmpdir } from "node:os";
import { resolve } from "node:path";
import { expect, request, test } from "@playwright/test";
import { IdentitySchema } from "../src/api/client";
import { DiagnosisSchema, type Diagnosis } from "../src/api/diagnosis";

test.use({ extraHTTPHeaders: {}, actionTimeout: 10_000, navigationTimeout: 10_000 });

async function bind(server: Server) {
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  const addr = server.address();
  if (!addr || typeof addr === "string") throw new Error("expected a loopback address");
  return { address: `127.0.0.1:${String(addr.port)}`, port: addr.port };
}

function close(server: Server) {
  return new Promise<void>((ok, fail) => server.close((err) => { if (err) fail(err); else ok(); }));
}

function comparable(d: Diagnosis) {
  return {
    ...d,
    freshness: { ...d.freshness, observed_at: "" },
    provenance: { ...d.provenance, duration_ms: 0 },
    admission: d.admission && {
      ...d.admission,
      transports: d.admission.transports.map((g) => ({
        ...g, queue: g.queue && { ...g.queue, sampled_at: "", active: 0 },
      })),
    },
  };
}

for (const fault of ["bind", "accept"] as const) {
  test(`HTTP/3 Diagnose ${fault} failure and independent recovery`, async ({ page }) => {
    test.setTimeout(120_000);
    const root = resolve(import.meta.dirname, "../../../..");
    const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-h3-diagnose-"));
    const jul = resolve(process.env.JUL_H3_CONSOLE_BIN ?? resolve(dir, "jul"));
    const lean = resolve(process.env.JUL_S1_CONSOLE_BIN ?? resolve(dir, "jul-lean"));
    const harness = resolve(dir, "h3-fixture.test");
    const config = resolve(dir, "jul.toml"), cert = resolve(dir, "cert.pem"), key = resolve(dir, "key.pem");
    const admin = createReservation(), primary = createReservation(), sibling = createReservation();
    const udp = createSocket("udp4");
    let udpHeld = false, child: ChildProcess | undefined;
    let api: Awaited<ReturnType<typeof request.newContext>> | undefined;
    let requests = 0, siblingRequests = 0, output = "";
    const origin = createServer((_req, res) => {
      requests++;
      res.setHeader("Alt-Svc", 'h3=":12345"; ma=3600');
      res.writeHead(204).end();
    });
    const control = createServer((_req, res) => { siblingRequests++; res.writeHead(202).end(); });
    const token = randomUUID(), statusToken = randomUUID();
    const env = {
      ...Object.fromEntries(Object.entries(process.env).filter(([k]) =>
        !k.startsWith("JUL_") && !/^(https?|all|no)_proxy$/i.test(k))),
      JUL_EFFECTIVE_VERSION_KEY_FILE: resolve(dir, "version.key"),
    };
    async function stop() {
      if (!child || child.exitCode !== null || child.signalCode !== null) return;
      const done = once(child, "close");
      if (child.stdin) child.stdin.end();
      else child.kill("SIGTERM");
      await done;
    }
    try {
      const [a, p, s, o, c] = await Promise.all([admin, primary, sibling, origin, control].map(bind));
      const url = `http://${a.address}`, path = "/api/v1/diagnose";
      if (fault === "bind") {
        udp.bind(p.port, "127.0.0.1");
        await once(udp, "listening");
        udpHeld = true;
      }
      if (!process.env.JUL_H3_CONSOLE_BIN) {
        execFileSync("go", ["build", "-tags", "http3 console", "-o", jul, "./cmd/jul"], { cwd: root, env, timeout: 60_000 });
      }
      if (fault === "bind" && !process.env.JUL_S1_CONSOLE_BIN) {
        execFileSync("go", ["build", "-tags", "console", "-o", lean, "./cmd/jul"], { cwd: root, env, timeout: 60_000 });
      }
      execFileSync("go", ["test", "-c", "-tags", "http3 console", "-o", harness, "./internal/server"], { cwd: root, env, timeout: 60_000 });
      execFileSync("openssl", [
        "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes",
        "-keyout", key, "-out", cert, "-days", "1", "-subj", "/CN=primary.test",
        "-addext", "subjectAltName=DNS:primary.test,IP:127.0.0.1",
      ], { timeout: 10_000, stdio: "pipe" });
      execFileSync(jul, ["version-key", "init"], { cwd: root, env, timeout: 10_000 });
      const makeConfig = (http3: boolean) => `
[global]
config_authority = "file_owned"
shutdown_timeout = "2s"
[admin]
enabled = true
listen = "${a.address}"
console = true
history_dir = ${JSON.stringify(resolve(dir, "history"))}
[admin.rbac]
enabled = true
[[admin.rbac.roles]]
name = "fixture_status"
permissions = ["status:read"]
[[admin.rbac.principals]]
name = "fixture-admin"
role = "admin"
token = "${token}"
[[admin.rbac.principals]]
name = "fixture-status"
role = "fixture_status"
token = "${statusToken}"
[observability.access_log]
enabled = false
[observability.tracing]
enabled = false
[[servers]]
listen = "${p.address}"
server_names = ["primary.test"]
[servers.tls]
enabled = true
cert = ${JSON.stringify(cert)}
key = ${JSON.stringify(key)}
[servers.http3]
enabled = ${String(http3)}
alt_svc_max_age = 120
[[servers.locations]]
match = { type = "prefix", path = "/" }
proxy_pass = "http://${o.address}"
[[servers]]
listen = "${s.address}"
server_names = ["sibling.test"]
[[servers.locations]]
match = { type = "prefix", path = "/" }
proxy_pass = "http://${c.address}"
`;
      await writeFile(config, makeConfig(true), { mode: 0o600 });
      await Promise.all([admin, primary, sibling].map(close));
      api = await request.newContext({ baseURL: url, extraHTTPHeaders: { Authorization: `Bearer ${token}` } });
      const client = api;
      async function start(binary: string, runtimeFixture = false) {
        output = "";
        child = runtimeFixture
          ? spawn(harness, ["-test.run=^TestHTTP3OperatorRuntimeFixture$", "-test.timeout=90s"], {
            cwd: root, env: { ...env, JUL_H3_RUNTIME_FIXTURE_CONFIG: config }, stdio: ["pipe", "pipe", "pipe"],
          })
          : spawn(binary, ["serve", "-config", config], { cwd: root, env, stdio: ["ignore", "pipe", "pipe"] });
        const record = (chunk: Buffer) => { output = (output + chunk.toString()).slice(-32_768); };
        child.stdout?.on("data", record);
        child.stderr?.on("data", record);
        await expect.poll(async () => {
          if (child?.exitCode !== null || child.signalCode !== null) throw new Error(`server exited: ${output}`);
          try { return (await client.get("/healthz", { timeout: 500 })).status(); }
          catch { return 0; }
        }, { timeout: 20_000 }).toBe(200);
      }
      const read = async (input = {}, credential = token) => {
        const res = await client.post(path, { data: { question: "http3", ...input }, headers: { Authorization: `Bearer ${credential}` }, timeout: 2000 });
        expect(res.status(), await res.text()).toBe(200);
        return DiagnosisSchema.parse(await res.json());
      };
      const cli = (args: string[], credential = token, json = true) => execFileSync(jul, [
        "diagnose", "--question", "http3", "--endpoint", url, ...(json ? ["--json"] : []), ...args,
      ], { cwd: root, env: { ...env, JUL_TOKEN: credential }, encoding: "utf8", timeout: 10_000 });
      async function browser(credential = token) {
        const me = await client.get("/api/admin/me", { headers: { Authorization: `Bearer ${credential}` }, timeout: 2000 });
        expect(me.status(), output).toBe(200);
        expect(IdentitySchema.parse(await me.json()).principal).toBe(credential === token ? "fixture-admin" : "fixture-status");
        await page.goto(`${url}/operations/diagnose`);
        await page.evaluate((value) => sessionStorage.setItem("jul_admin_token", value), credential);
        await page.goto(`${url}/operations/diagnose`);
        await selectDiagnostic(page, "http3");
      }
      const runForm = async () => {
        const [res] = await Promise.all([
          page.waitForResponse((r) => r.url().endsWith(path)),
          page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter"),
        ]);
        return DiagnosisSchema.parse(await res.json());
      };
      const finding = page.getByRole("article", { name: "Diagnosis finding" });
      const parity = async (code: string, state: string, credential = token) => {
        const query = { host: "primary.test", listen: p.address };
        const native = await read(query, credential);
        expect(native).toMatchObject({ code, provenance: { provider: "not_used" } });
        const args = ["--host", query.host, "--listen", query.listen];
        expect(comparable(DiagnosisSchema.parse(JSON.parse(cli(args, credential)).diagnosis))).toEqual(comparable(native));
        expect(cli(args, credential, false)).toContain(native.next_check.confirm);
        await page.getByLabel("Serving host (optional)").fill(query.host);
        await page.getByLabel("Configured listener address (optional)").fill(query.listen);
        expect(comparable(await runForm())).toEqual(comparable(native));
        await expect(finding).toContainText(code);
        if (state) {
          await expect(finding.getByLabel("HTTP/3 listener evidence")).toContainText(state);
          await expect(finding.getByLabel("Limitations")).toContainText("External UDP reachability");
        }
        return native;
      };
      const trust = await readFile(cert);
      const h2 = async (advertisement: string | undefined) => {
        const before = requests;
        const session = connect(`https://${p.address}`, { ca: trust });
        const timer = setTimeout(() => { session.destroy(new Error("HTTP/2 fixture exchange timed out")); }, 5000);
        try {
          await once(session, "connect");
          const stream = session.request({ ":path": "/" });
          const head = once(stream, "response"), end = once(stream, "end");
          stream.resume();
          stream.end();
          const [headers] = await head;
          await end;
          expect(session.alpnProtocol).toBe("h2");
          expect(headers[":status"]).toBe(204);
          expect(headers["alt-svc"]).toBe(advertisement);
          expect(requests).toBe(before + 1);
        } finally { clearTimeout(timer); session.destroy(); }
      };
      const h3 = async () => {
        const before = requests;
        const probe = spawn(harness, ["-test.run=^TestHTTP3AdmissionOperatorClient$", "-test.timeout=15s"], {
          cwd: root, env: { ...env, JUL_H3_ADMISSION_LISTEN: p.address, JUL_H3_ADMISSION_CERT: cert },
          stdio: ["ignore", "pipe", "pipe"],
        });
        let log = "";
        probe.stdout.on("data", (chunk: Buffer) => { log += chunk.toString(); });
        probe.stderr.on("data", (chunk: Buffer) => { log += chunk.toString(); });
        expect((await once(probe, "close"))[0], log).toBe(0);
        expect(log).toContain("fixture served HTTP/3 204");
        expect(requests).toBe(before + 1);
      };
      await start(jul, fault === "accept");
      await browser();
      const inventory = await runForm();
      expect(inventory).toMatchObject({ code: "http3.listeners", http3: { compiled: true, listeners: expect.arrayContaining([p.address, s.address]) } });
      expect(comparable(DiagnosisSchema.parse(JSON.parse(cli([])).diagnosis))).toEqual(comparable(inventory));
      await finding.getByRole("button", { name: `Select ${p.address}` }).press("Enter");
      await expect(page.getByLabel("Configured listener address (optional)")).toHaveValue(p.address);
      expect((await read({ host: "primary.test" })).scope.listen).toBe(p.address);
      await h2(fault === "bind" ? "clear" : `h3=":${String(p.port)}"; ma=120`);
      if (fault === "accept") {
        expect((await parity("http3.quiet", "Alt-Svc advertise")).http3?.listener).toMatchObject({
          tcp_observation: "observed", http3_observation: "quiet",
        });
        await h3();
        await parity("http3.local_serving_observed", "h3, activation");
        child?.stdin?.write("close-quic\n");
        await expect.poll(async () => (await read({ listen: p.address })).code).toBe("http3.degraded");
        await h2("clear");
      }
      const failed = await parity(fault === "bind" ? "http3.bind_failed" : "http3.degraded", "Alt-Svc clear");
      expect(failed.http3?.listener).toMatchObject({
        failure: fault === "bind" ? "udp_address_in_use" : "accept_loop_failed",
        tcp_observation: "observed", http3_observation: "unavailable",
      });
      expect((await client.get(`http://${s.address}/`)).status()).toBe(202);
      expect(siblingRequests).toBe(1);
      expect((await read({ listen: s.address })).code).toBe("http3.disabled");
      await stop();
      if (udpHeld) {
        await new Promise<void>((ok) => udp.close(ok));
        udpHeld = false;
      }
      await start(jul);
      await browser();
      await h2(`h3=":${String(p.port)}"; ma=120`);
      await h3();
      const restored = await parity("http3.local_serving_observed", "Alt-Svc advertise");
      expect(restored.target.boot_id).not.toBe(failed.target.boot_id);
      for (const protocol of ["h2", "h3"]) {
        expect(restored.http3?.listener?.observations).toContainEqual(expect.objectContaining({
          protocol, activation_id: restored.http3?.activation_id, state: "current",
          ...(protocol === "h3" ? { connection_activation_id: restored.http3?.activation_id } : {}),
        }));
      }
      if (fault === "bind") {
        await writeFile(config, makeConfig(true).replace("alt_svc_max_age = 120", "alt_svc_max_age = 300"), { mode: 0o600 });
        expect(child?.kill("SIGHUP")).toBe(true);
        await expect.poll(async () => (await read({ listen: p.address })).http3?.activation_id).toBeGreaterThan(restored.http3!.activation_id);
        const republished = await parity("http3.quiet", "superseded");
        expect(republished.target.boot_id).toBe(restored.target.boot_id);
        expect(republished.http3?.listener?.observations).toContainEqual(expect.objectContaining({
          protocol: "h3", activation_id: restored.http3?.activation_id, state: "superseded",
        }));
        await h2(`h3=":${String(p.port)}"; ma=300`);
        await h3();
        const fresh = await parity("http3.local_serving_observed", "h3, activation");
        expect(fresh.http3?.listener?.observations).toContainEqual(expect.objectContaining({
          protocol: "h3", activation_id: republished.http3?.activation_id, state: "current",
          connection_activation_id: republished.http3?.activation_id,
        }));
        await browser(statusToken);
        const denied = await parity("evidence.permission_denied", "", statusToken);
        expect(denied.http3).toBeUndefined();
        await stop();
        await writeFile(config, makeConfig(false), { mode: 0o600 });
        await start(lean);
        await browser();
        await h2('h3=":12345"; ma=3600');
        await parity("http3.capability_unavailable", "Alt-Svc none");
      }
    } finally {
      await stop();
      if (udpHeld) udp.close();
      await api?.dispose();
      await Promise.all([admin, primary, sibling, origin, control].filter((x) => x.listening).map(close));
      await rm(dir, { recursive: true, force: true });
    }
  });
}
