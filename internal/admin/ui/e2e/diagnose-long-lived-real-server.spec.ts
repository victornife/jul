/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { execFile, execFileSync, spawn, type ChildProcess } from "node:child_process";
import { randomUUID } from "node:crypto";
import { createSocket } from "node:dgram";
import { mkdtemp, mkdir, readFile, rm, writeFile } from "node:fs/promises";
import { connect, createServer as createH2Server } from "node:http2";
import { createConnection, createServer, type AddressInfo, type Socket } from "node:net";
import { resolve } from "node:path";
import { connect as connectTLS, createServer as createTLSServer } from "node:tls";
import { expect, request, test } from "@playwright/test";
import { DiagnosisSchema } from "../src/api/diagnosis";
import type { DiagnoseInput } from "../src/api/client";

function stop(child: ChildProcess | undefined) {
  if (!child || child.exitCode !== null || child.signalCode !== null) return Promise.resolve();
  return new Promise<void>((done) => {
    const timer = setTimeout(() => child.kill("SIGKILL"), 5000);
    child.once("exit", () => { clearTimeout(timer); done(); });
    child.kill("SIGTERM");
  });
}

async function tcpPort() {
  const server = createServer();
  await new Promise<void>((done, fail) => { server.once("error", fail).listen(0, "127.0.0.1", done); });
  const addr = `127.0.0.1:${(server.address() as AddressInfo).port}`;
  await new Promise<void>((done) => server.close(() => done()));
  return addr;
}

async function udpPort() {
  const socket = createSocket("udp4");
  await new Promise<void>((done, fail) => { socket.once("error", fail).bind(0, "127.0.0.1", done); });
  const addr = `127.0.0.1:${socket.address().port}`;
  socket.close();
  return addr;
}

const port = (addr: string) => Number(addr.slice(addr.lastIndexOf(":") + 1));
const frame = (s: string) => Buffer.concat([Buffer.from([0, 0, 0, 0, s.length]), Buffer.from(s)]);

async function grpcOrigin(marker: string) {
  const server = createH2Server();
  const messages: string[] = [];
  let finishServerStream: (() => void) | undefined;
  const sessions = new Set<ReturnType<typeof connect> | import("node:http2").ServerHttp2Session>();
  server.on("session", (session) => {
    sessions.add(session);
    session.once("close", () => sessions.delete(session));
  });
  server.on("stream", (stream) => {
    stream.on("error", () => {});
    stream.respond({ "content-type": "application/grpc" }, { waitForTrailers: true });
    let firstInput = "";
    let lastInput = "";
    stream.on("wantTrailers", () => stream.sendTrailers({ "grpc-status": lastInput === "application-error" ? "9" : "0" }));
    let received = Buffer.alloc(0);
    stream.on("data", (chunk: Buffer) => {
      received = Buffer.concat([received, chunk]);
      while (received.length >= 5 && received.length >= 5 + received.readUInt32BE(1)) {
        const length = received.readUInt32BE(1);
        lastInput = received.subarray(5, 5 + length).toString();
        firstInput ||= lastInput;
        messages.push(lastInput);
        received = received.subarray(5 + length);
        if (firstInput !== "client-stream") stream.write(frame(marker));
      }
    });
    stream.on("end", () => {
      if (lastInput === "upstream-loss") stream.session?.destroy();
      else if (firstInput === "server-stream") {
        finishServerStream = () => stream.end(frame(marker));
      } else if (firstInput === "client-stream") {
        stream.end(frame(marker));
      } else stream.end();
    });
  });
  await new Promise<void>((done, fail) => { server.once("error", fail).listen(0, "127.0.0.1", done); });
  return {
    addr: `127.0.0.1:${(server.address() as AddressInfo).port}`,
    messages,
    get finishServerStream() { return finishServerStream; },
    close() { for (const s of sessions) s.destroy(); server.close(); },
  };
}

function openGRPC(listen: string, path: string, input: string) {
  const h2 = connect(`http://${listen}`);
  h2.on("error", () => {});
  const stream = h2.request({ ":method": "POST", ":path": path, "content-type": "application/grpc", te: "trailers" });
  const header = new Promise<string>((done, fail) => {
    stream.once("response", (h) => {
      const ref = h["jul-stream-reference"];
      if (typeof ref === "string") done(ref);
      else fail(new Error("Jul did not return a native reference"));
    });
    stream.once("error", fail);
  });
  let status = "";
  const message = new Promise<string>((done, fail) => {
    let data = Buffer.alloc(0);
    stream.on("data", (chunk: Buffer) => {
      data = Buffer.concat([data, chunk]);
      if (data.length >= 5 && data.length >= 5 + data.readUInt32BE(1)) {
        done(data.subarray(5, 5 + data.readUInt32BE(1)).toString());
      }
    });
    stream.once("error", fail);
  });
  const terminal = new Promise<string>((done) => {
    stream.once("trailers", (h) => { status = String(h["grpc-status"] ?? ""); });
    stream.once("end", () => { h2.close(); done(status); });
    stream.once("error", (err) => { h2.destroy(); done(`transport:${err.code ?? err.message}`); });
  });
  stream.setTimeout(30_000, () => stream.destroy(new Error("gRPC test timed out")));
  stream.write(frame(input));
  return { header, message, terminal, end: () => stream.end(), close: () => h2.destroy() };
}

function echoTCP(addr: string) {
  let count = 0;
  const connections = new Set<Socket>();
  const listener = createServer((s) => {
    count++;
    connections.add(s);
    s.on("error", () => {});
    s.on("close", () => connections.delete(s));
    s.pipe(s);
  });
  return new Promise<{ count: () => number; close: () => void }>((done, fail) => {
    listener.once("error", fail).listen(port(addr), "127.0.0.1", () => done({
      count: () => count,
      close: () => { for (const c of connections) c.destroy(); listener.close(); },
    }));
  });
}

function tcpExchange(addr: string, input: string) {
  const s = createConnection(port(addr), "127.0.0.1");
  const message = new Promise<string>((done) => {
    s.once("connect", () => s.write(input));
    s.once("data", (data) => { s.setTimeout(0); done(data.toString()); });
    s.once("error", () => done(""));
    s.once("end", () => done(""));
    s.once("close", () => done(""));
  });
  s.setTimeout(3000, () => s.destroy());
  return { message, close: () => s.destroy(), halfClose: () => s.end() };
}

function udpExchange(client: ReturnType<typeof createSocket>, addr: string, text: string) {
  return new Promise<string>((done, fail) => {
    const onReply = (b: Buffer) => { clearTimeout(timer); done(b.toString()); };
    const timer = setTimeout(() => { client.off("message", onReply); fail(new Error(`No UDP reply for ${text}`)); }, 3000);
    client.once("message", onReply);
    client.send(text, port(addr), "127.0.0.1");
  });
}

for (const authority of ["file_owned", "managed"] as const) test(`native logs-off gRPC and L4 discovery, lifecycle, denial and recovery (${authority})`, async ({ page }) => {
  test.setTimeout(150_000);
  page.setDefaultTimeout(12_000);
  const root = resolve(import.meta.dirname, "../../../..");
  const work = resolve(root, ".work", "soak-artifacts");
  await mkdir(work, { recursive: true });
  const dir = await mkdtemp(resolve(work, "long-lived-"));
  const binary = resolve(process.env.JUL_LONG_LIVED_BIN ?? resolve(dir, "jul"));
  const token = randomUUID();
  const denied = randomUUID();
  const env = {
    ...Object.fromEntries(Object.entries(process.env).filter(([k]) => !k.startsWith("JUL_") && !/^(https?|all|no)_proxy$/i.test(k))),
    FIXTURE_TOKEN: token,
    FIXTURE_DENIED: denied,
  };
  let jul: ChildProcess | undefined;
  const close: (() => void)[] = [];
  try {
    if (!process.env.JUL_LONG_LIVED_BIN) {
      execFileSync("go", ["build", "-tags", "grpc stream console", "-o", binary, "./cmd/jul"], { cwd: root, env });
    }
    const grpcClientBin = resolve(dir, "grpc-client");
    execFileSync("go", ["test", "-c", "-tags", "grpc", "-o", grpcClientBin, "./internal/handler"], { cwd: root, env });
    const admin = await tcpPort();
    const listen = await tcpPort();
    const tcp = await tcpPort();
    const tcpFail = await tcpPort();
    const tcpSNI = await tcpPort();
    const sniBackend = await tcpPort();
    const tcpBackend = await tcpPort();
    const failBackend = await tcpPort();
    const udp = await udpPort();
    const udpControl = await udpPort();
    const udpReclaim = await udpPort();
    const udpCleanup = await udpPort();
    const udpFail = await udpPort();
    const udpFailBackend = await udpPort();
    const first = await grpcOrigin("old");
    const second = await grpcOrigin("new");
    const control = await grpcOrigin("control");
    close.push(first.close, second.close, control.close);
    const tcpOrigin = await echoTCP(tcpBackend);
    close.push(tcpOrigin.close);
    const tlsKey = resolve(dir, "tls.key");
    const tlsCert = resolve(dir, "tls.crt");
    execFileSync("openssl", ["req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256", "-noenc",
      "-keyout", tlsKey, "-out", tlsCert, "-days", "1", "-subj", "/CN=fixture.local", "-addext", "subjectAltName=DNS:fixture.local",
    ], { stdio: "pipe" });
    const cert = await readFile(tlsCert);
    const tlsSeen: string[] = [];
    const tlsOrigin = createTLSServer({ key: await readFile(tlsKey), cert }, (s) => {
      s.on("error", () => {});
      s.on("data", (b) => { tlsSeen.push(b.toString()); s.write(b); });
    });
    close.push(() => tlsOrigin.close());
    await new Promise<void>((done, fail) => tlsOrigin.once("error", fail).listen(port(sniBackend), "127.0.0.1", done));
    const udpOrigin = createSocket("udp4");
    close.push(() => udpOrigin.close());
    const udpSeen: string[] = [];
    udpOrigin.on("message", (b, peer) => { udpSeen.push(b.toString()); udpOrigin.send(b, peer.port, peer.address); });
    await new Promise<void>((done, fail) => { udpOrigin.once("error", fail).bind(0, "127.0.0.1", done); });
    const lifecycleOrigin = createSocket("udp4");
    close.push(() => lifecycleOrigin.close());
    const lifecycleSeen: string[] = [];
    lifecycleOrigin.on("message", (b, peer) => { lifecycleSeen.push(b.toString()); lifecycleOrigin.send(b, peer.port, peer.address); });
    await new Promise<void>((done, fail) => lifecycleOrigin.once("error", fail).bind(0, "127.0.0.1", done));
    const udpClient = createSocket("udp4");
    close.push(() => udpClient.close());
    const udpNew = createSocket("udp4");
    close.push(() => udpNew.close());
    const source = resolve(dir, "server.toml");
    const key = resolve(dir, "version.key");
    execFileSync(binary, ["version-key", "init", "-file", key], { cwd: dir, env });
    const lifecycleTarget = `127.0.0.1:${lifecycleOrigin.address().port}`;
    const config = (origin: string, idle = "30s", afterReload = false) => `
[global]
config_authority = "${authority}"
[observability.access_log]
enabled = false
[admin]
enabled = true
listen = "${admin}"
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
token = "\${env:FIXTURE_TOKEN}"
[[admin.rbac.principals]]
name = "fixture-denied"
role = "fixture_status"
token = "\${env:FIXTURE_DENIED}"
[[servers]]
listen = "${listen}"
h2c = true
[[servers.locations]]
route_id = "grpc-fixture"
match = { type = "exact", path = "/diag.Echo/Call" }
proxy_pass = "http://native-rpc"
grpc = true
client_max_body_size = "1k"
[[servers.locations]]
route_id = "grpc-control"
match = { type = "exact", path = "/diag.Echo/Control" }
proxy_pass = "http://${control.addr}"
grpc = true
[[upstreams]]
name = "native-rpc"
servers = [{ address = "${origin}" }]
[upstreams.resilience]
max_active_requests = 1
[[upstreams]]
name = "edge:read"
servers = [{ address = "${tcpBackend}" }]
[upstreams.resilience]
max_active_requests = 1
[[upstreams]]
name = "dial-fixture"
servers = [{ address = "${failBackend}" }]
max_fails = 1
fail_timeout = "60ms"
[[stream]]
listen = "${tcp}"
protocol = "tcp"
proxy_pass = "edge:read"
idle_timeout = "${idle}"
[[stream]]
listen = "${tcpFail}"
protocol = "tcp"
proxy_pass = "dial-fixture"
[[stream]]
listen = "${tcpSNI}"
protocol = "tcp"
proxy_pass = "${tcpBackend}"
idle_timeout = "1s"
[stream.sni_routes]
"fixture.local" = "${sniBackend}"
[[stream]]
listen = "${udp}"
protocol = "udp"
proxy_pass = "127.0.0.1:${udpOrigin.address().port}"
max_udp_sessions = 1
idle_timeout = "6s"
[[stream]]
listen = "${udpControl}"
protocol = "udp"
proxy_pass = "127.0.0.1:${udpOrigin.address().port}"
max_udp_sessions = 1
idle_timeout = "6s"
[[stream]]
listen = "${udpReclaim}"
protocol = "udp"
proxy_pass = "${lifecycleTarget}"
max_udp_sessions = 1
idle_timeout = "${afterReload ? "350ms" : "45s"}"
[[stream]]
listen = "${udpFail}"
protocol = "udp"
proxy_pass = "${udpFailBackend}"
idle_timeout = "3s"
${afterReload ? "" : `[[stream]]
listen = "${udpCleanup}"
protocol = "udp"
proxy_pass = "${lifecycleTarget}"
`}
`;
    await writeFile(source, config(first.addr), { mode: 0o600 });
    execFileSync(binary, ["check", "-config", source], { cwd: dir, env });
    jul = spawn(binary, ["serve", "-config", source, "-effective-version-key-file", key], {
      cwd: dir, env, stdio: ["ignore", "ignore", "pipe"],
    });

    let logs = "";
    jul.stderr?.on("data", (b: Buffer) => { logs = (logs + b).slice(-8192); });
    const baseURL = `http://${admin}`;
    const api = await request.newContext({ baseURL, extraHTTPHeaders: { Authorization: `Bearer ${token}` } });
    const deniedAPI = await request.newContext({ baseURL, extraHTTPHeaders: { Authorization: `Bearer ${denied}` } });
    await expect.poll(async () => {
      if (jul?.exitCode !== null) throw new Error(logs);
      try { return (await api.get("/readyz", { timeout: 500 })).status(); } catch { return 0; }
    }).toBe(200);
    const managedBase = async () => {
      const route = await api.post("/api/v1/routes/test", {
        data: { method: "POST", host: listen, path: "/diag.Echo/Call" },
      });
      expect(route.ok(), await route.text()).toBe(true);
      const { base_version: version } = await route.json() as { base_version: string };
      return version;
    };
    if (authority === "managed") {
      const adoption = JSON.parse(execFileSync(binary, [
        "apply", "--endpoint", baseURL, "--token-file", "-", "--adopt-external",
        "--base-version", await managedBase(), "--poll-timeout", "15s", "--json",
      ], { cwd: dir, env, input: token, encoding: "utf8" })) as { terminal: boolean; outcome: string };
      expect(adoption.terminal).toBe(true);
      expect(["no_change", "applied_live"]).toContain(adoption.outcome);
    }
    const cli = (flags: string[], auth = token) => {
      const res = execFileSync(binary, ["diagnose", "--endpoint", baseURL, "--token-file", "-", "--json", ...flags], {
        cwd: dir, env, input: auth, encoding: "utf8",
      });
      return DiagnosisSchema.parse(JSON.parse(res).diagnosis);
    };
    const read = async (input: DiagnoseInput, reader = api) =>
      DiagnosisSchema.parse(await (await reader.post("/api/v1/diagnose", { data: input })).json());
    const submit = async () => {
      const response = page.waitForResponse((r) => r.url().endsWith("/api/v1/diagnose") && r.request().method() === "POST");
      await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
      return DiagnosisSchema.parse(await (await response).json());
    };
    const parity = async (input: DiagnoseInput, args: string[]) => {
      const finding = await read(input);
      const terminal = cli(args);
      const embedded = await submit();
      expect(terminal.long_lived).toEqual(finding.long_lived);
      expect(embedded.long_lived).toEqual(finding.long_lived);
      expect(embedded.next_check).toEqual(finding.next_check);
      expect(terminal.next_check).toEqual(finding.next_check);
      expect(embedded.code).toBe(terminal.code);
      return finding;
    };
    await page.setExtraHTTPHeaders({ Authorization: `Bearer ${token}` });
    await page.goto(`${baseURL}/operations/diagnose`);
    await page.getByLabel("What is happening to native gRPC streams?").press("Space");
    const discovery = await parity({ question: "grpc_stream" }, ["--question", "grpc_stream"]);
    expect(discovery.long_lived?.installed.map((r) => r.route_id)).toContain("grpc-fixture");
    await page.getByRole("button", { name: "Select native-rpc", exact: true }).press("Enter");
    await expect(page.getByLabel("Native route ID")).toHaveValue("grpc-fixture");
    const active = openGRPC(listen, "/diag.Echo/Call", "before");
    close.push(active.close);
    const ref = await active.header;
    expect(await active.message).toBe("old");
    expect(first.messages).toEqual(["before"]);
    const routeScope = { question: "grpc_stream", route_id: "grpc-fixture", listen, pool: "native-rpc", pool_scheme: "http" } as const;
    const routeFlags = ["--question", "grpc_stream", "--route-id", "grpc-fixture", "--listen", listen, "--pool", "native-rpc", "--pool-scheme", "http"];
    expect((await parity(routeScope, routeFlags)).long_lived?.population).toContainEqual(expect.objectContaining({ phase: "active", up: 1, down: 1 }));
    await page.getByLabel("Jul-Stream-Reference").fill(ref);
    const exactScope = { ...routeScope, stream_ref: ref };
    const exactFlags = [...routeFlags, "--stream-ref", ref];
    expect((await parity(exactScope, exactFlags)).long_lived?.exact).toMatchObject({ phase: "active", upstream_headers: true, dispatched: true });
    await expect(page.getByRole("region", { name: "Native stream evidence" })).toContainText("messages up=1 down=1");

    const refused = openGRPC(listen, "/diag.Echo/Call", "never-dispatched");
    close.push(refused.close);
    refused.end();
    const refusedRef = await refused.header;
    await refused.terminal;
    expect(first.messages).toEqual(["before"]);
    await page.getByLabel("Jul-Stream-Reference").fill(refusedRef);
    expect((await parity({ ...routeScope, stream_ref: refusedRef }, [...routeFlags, "--stream-ref", refusedRef])).long_lived?.exact)
      .toMatchObject({ stage: "route_admission", outcome: "admission_refused", dispatched: false });
    await page.getByLabel("Jul-Stream-Reference").fill(ref);

    const oldTCP = tcpExchange(tcp, "old-activation");
    close.push(oldTCP.close);
    expect(await oldTCP.message).toBe("old-activation");
    const oldTCPState = async () => (await read({ question: "stream", transport: "tcp", listen: tcp }))
      .long_lived?.population.find((r) => r.phase === "active");
    const oldTCPActivation = (await oldTCPState())?.activation;
    expect(await udpExchange(udpClient, udpReclaim, "idle-before-reload")).toBe("idle-before-reload");
    expect(await udpExchange(udpClient, udpCleanup, "cleanup-before-reload")).toBe("cleanup-before-reload");
    let applyFailure = "";
    let applying = Promise.resolve<unknown>(undefined);
    if (authority === "file_owned") {
      await writeFile(source, config(second.addr, "35s", true), { mode: 0o600 });
      jul.kill("SIGHUP");
    } else {
      const candidate = resolve(dir, "candidate.toml");
      await writeFile(candidate, config(second.addr, "35s", true), { mode: 0o600 });
      const baseVersion = await managedBase();
      const args = ["--endpoint", baseURL, "--token-file", "-", "--config", candidate, "--json"];
      execFileSync(binary, ["plan", ...args], { cwd: dir, env, input: token, encoding: "utf8" });
      applying = new Promise((done) => {
        const apply = execFile(binary, [
          "apply", ...args, "--base-version", baseVersion, "--idempotency-key", randomUUID(), "--poll-timeout", "20s",
        ], { cwd: dir, env, timeout: 25_000 }, (err, stdout, stderr) => {
          if (err) applyFailure = stderr || stdout || err.message;
          done(err ? { error: stderr || err.message } : JSON.parse(stdout));
        });
        apply.stdin?.end(token);
        close.push(() => { if (apply.exitCode === null && apply.signalCode === null) apply.kill("SIGTERM"); });
      });
    }
    await expect.poll(async () => {
      if (applyFailure) throw new Error(applyFailure);
      return (await read(exactScope)).long_lived?.exact?.freshness;
    }).toBe("superseded");
    expect((await parity(exactScope, exactFlags)).code).toBe("evidence.stale_generation");
    await expect.poll(async () => await oldTCPState()).toMatchObject({ freshness: "superseded", activation: oldTCPActivation });
    const reclaimScope = { question: "stream", transport: "udp", listen: udpReclaim } as const;
    // The pre-existing downstream worker retains its longer timeout, while a
    // new source evaluates the installed listener's shorter reclaim threshold.
    await expect.poll(async () => (await read(reclaimScope)).long_lived?.installed[0]?.occupancy?.active).toBe(1);
    await new Promise((done) => setTimeout(done, 400));
    expect(await udpExchange(udpNew, udpReclaim, "idle-reclaimed")).toBe("idle-reclaimed");
    expect(lifecycleSeen).toEqual(["idle-before-reload", "cleanup-before-reload", "idle-reclaimed"]);
    oldTCP.halfClose();
    active.end();
    await active.terminal;
    await expect.poll(async () => (await read(exactScope)).long_lived?.exact?.phase).toBe("terminal");
    if (authority === "managed") expect(await applying).toMatchObject({ terminal: true, outcome: "applied_live" });
    const newCall = openGRPC(listen, "/diag.Echo/Call", "new-request");
    const controlCall = openGRPC(listen, "/diag.Echo/Control", "separate-control");
    close.push(newCall.close, controlCall.close);
    expect(await newCall.message).toBe("new");
    expect(await controlCall.message).toBe("control");
    newCall.end();
    controlCall.end();
    expect(await newCall.terminal).toBe("0");
    expect(await controlCall.terminal).toBe("0");
    expect(second.messages).toEqual(["new-request"]);
    expect(control.messages).toEqual(["separate-control"]);
    const newRef = await newCall.header;
    await page.getByLabel("Jul-Stream-Reference").fill(newRef);
    expect((await parity({ ...routeScope, stream_ref: newRef }, [...routeFlags, "--stream-ref", newRef])).long_lived?.exact)
      .toMatchObject({ phase: "terminal", freshness: "current", grpc_status: "OK", input_eof: true });
    const rendered = execFileSync(binary, ["diagnose", "--endpoint", baseURL, "--token-file", "-", ...routeFlags, "--stream-ref", newRef], {
      cwd: dir, env, input: token, encoding: "utf8",
    });
    expect(rendered).toContain("upstream_status; OK; dispatch=true; messages up=1 down=1");
    const limited = connect(`http://${listen}`);
    close.push(() => limited.destroy());
    const oversized = Buffer.alloc(2048, "x");
    oversized[0] = 0;
    oversized.writeUInt32BE(oversized.length - 5, 1);
    const limitedCall = limited.request({
      ":method": "POST", ":path": "/diag.Echo/Call", "content-type": "application/grpc",
      "content-length": oversized.length,
    });
    const hardLimit = await new Promise<{ code: number; reference: string }>((done, fail) => {
      limited.once("error", fail);
      limitedCall.once("error", fail);
      limitedCall.once("response", (h) => {
        const ref = h["jul-stream-reference"];
        if (typeof ref !== "string" || typeof h[":status"] !== "number") fail(new Error("local body rejection did not return an exact reference and status"));
        else done({ code: h[":status"], reference: ref });
        limitedCall.resume();
      });
      limitedCall.end(oversized);
    });
    limited.close();
    expect(hardLimit.code).toBe(413);
    expect(second.messages).toEqual(["new-request"]);
    await page.getByLabel("Jul-Stream-Reference").fill(hardLimit.reference);
    expect((await parity({ ...routeScope, stream_ref: hardLimit.reference }, [...routeFlags, "--stream-ref", hardLimit.reference])).long_lived?.exact)
      .toMatchObject({ phase: "terminal", outcome: "local_request_body_limit", reason: "client_max_body_size", dispatched: false });
    for (const mode of ["server-stream", "client-stream", "bidi", "cancel", "deadline"] as const) {
      const client = spawn(grpcClientBin, ["-test.run=^TestNativeGRPCOperatorClient$", "-test.timeout=20s"], {
        cwd: dir, env: { ...env, JUL_NATIVE_GRPC_FRONT: listen, JUL_NATIVE_GRPC_CLIENT_MODE: mode },
      });
      close.push(() => { if (client.exitCode === null && client.signalCode === null) client.kill("SIGTERM"); });
      let output = "";
      client.stdout.on("data", (b: Buffer) => { output += b.toString(); });
      client.stderr.on("data", (b: Buffer) => { output += b.toString(); });
      await expect.poll(() => output).toMatch(/READY gs_[0-9a-f_]+/);
      const clientRef = /READY (gs_[0-9a-f_]+)/.exec(output)?.[1];
      if (!clientRef) throw new Error("missing native grpc-go client reference");
      const lifecycle = { ...routeScope, stream_ref: clientRef };
      const args = [...routeFlags, "--stream-ref", clientRef];
      if (mode !== "deadline") {
        const up = mode === "client-stream" ? 2 : 1;
        const down = mode === "client-stream" ? 0 : 1;
        await expect.poll(async () => (await read(lifecycle)).long_lived?.exact?.up).toBe(up);
        await page.getByLabel("Jul-Stream-Reference").fill(clientRef);
        expect((await parity(lifecycle, args)).long_lived?.exact).toMatchObject({ phase: "active", up, down, dispatched: true });
        client.stdin.write("finish\n");
        if (mode === "server-stream") {
          await expect.poll(() => second.finishServerStream !== undefined).toBe(true);
          second.finishServerStream?.();
        }
      }
      await expect.poll(() => output).toContain(mode === "cancel" ? "DONE Canceled" : mode === "deadline" ? "DONE DeadlineExceeded" : "DONE OK");
      await expect.poll(async () => (await read(lifecycle)).long_lived?.exact?.phase).toBe("terminal");
      await page.getByLabel("Jul-Stream-Reference").fill(clientRef);
      const result = await parity(lifecycle, args);
      if (mode === "cancel" || mode === "deadline") {
        expect(result.long_lived?.exact?.outcome).toMatch(
          mode === "cancel" ? /^local_context_canceled$/ : /^(local_context_canceled|local_context_deadline|upstream_transport_failure)$/,
        );
        expect(result.long_lived?.exact).toMatchObject({ timeout_advertised: mode === "deadline", up: 1, down: 1 });
        expect(result.long_lived?.exact?.grpc_status).toBeUndefined();
        if (result.long_lived?.exact?.outcome === "upstream_transport_failure") {
          expect(result.long_lived.exact.reason).toBe("http2_stream_reset");
        }
      } else {
        expect(result.long_lived?.exact).toMatchObject({
          outcome: "upstream_status", grpc_status: "OK", input_eof: true,
          up: mode === "client-stream" ? 2 : 1, down: mode === "server-stream" ? 2 : 1,
        });
      }
    }
    for (const [payload, terminal, outcome] of [
      ["application-error", "9", "upstream_status"],
      ["upstream-loss", "transport:", "upstream_transport_failure"],
    ] as const) {
      const broke = openGRPC(listen, "/diag.Echo/Call", payload);
      close.push(broke.close);
      expect(await broke.message).toBe("new");
      const ref = await broke.header;
      broke.end();
      expect(await broke.terminal).toContain(terminal);
      await page.getByLabel("Jul-Stream-Reference").fill(ref);
      const caseScope = { ...routeScope, stream_ref: ref };
      await expect.poll(async () => (await read(caseScope)).long_lived?.exact?.phase).toBe("terminal");
      const result = await parity(caseScope, [...routeFlags, "--stream-ref", ref]);
      expect(result.long_lived?.exact).toMatchObject({ outcome, up: 1, down: 1 });
      if (payload === "application-error") expect(result.long_lived?.exact?.grpc_status).toBe("FailedPrecondition");
      else expect(result.long_lived?.exact?.grpc_status).toBeUndefined();
    }
    expect(second.messages).toEqual([
      "new-request", "server-stream", "client-stream", "client-stream-more", "bidi",
      "cancel", "deadline", "application-error", "upstream-loss",
    ]);
    const afterLoss = openGRPC(listen, "/diag.Echo/Call", "verified-recovery");
    close.push(afterLoss.close);
    expect(await afterLoss.message).toBe("new");
    afterLoss.end();
    expect(await afterLoss.terminal).toBe("0");
    expect(second.messages.at(-1)).toBe("verified-recovery");
    const recoveryRef = await afterLoss.header;
    await page.getByLabel("Jul-Stream-Reference").fill(recoveryRef);
    expect((await parity({ ...routeScope, stream_ref: recoveryRef }, [...routeFlags, "--stream-ref", recoveryRef])).long_lived?.exact)
      .toMatchObject({ phase: "terminal", freshness: "current", grpc_status: "OK", up: 1, down: 1 });
    const missing = `${ref.split("_").slice(0, 2).join("_")}_${"a".repeat(16)}`;
    await page.getByLabel("Jul-Stream-Reference").fill(missing);
    expect((await parity({ ...routeScope, stream_ref: missing }, [...routeFlags, "--stream-ref", missing])).long_lived?.state)
      .toBe("unavailable");
    await page.getByLabel("What is happening to TCP or UDP traffic?").press("Space");
    for (const label of ["Native listener", "Native route ID", "Native upstream pool"]) await page.getByLabel(label).fill("");
    const installed = await parity({ question: "stream" }, ["--question", "stream"]);
    expect(installed.long_lived?.installed.map((s) => s.listen)).toContain(udp);
    await page.getByLabel("L4 transport").selectOption("udp");
    await page.getByLabel("Native listener").fill(udpCleanup);
    const cleanup = await parity({ ...reclaimScope, listen: udpCleanup }, ["--question", "stream", "--transport", "udp", "--listen", udpCleanup]);
    expect(cleanup.long_lived?.installed).toEqual([]);
    expect(cleanup.long_lived?.population).toContainEqual(expect.objectContaining({
      outcome: "listener_stopped", phase: "terminal", freshness: "superseded", up: 1, down: 1,
    }));
    expect(cleanup.long_lived?.population.every((r) => r.phase === "terminal")).toBe(true);
    const rebound = createSocket("udp4");
    close.push(() => rebound.close());
    await new Promise<void>((done, fail) => rebound.once("error", fail).bind(port(udpCleanup), "127.0.0.1", done));
    await page.getByLabel("Native listener").fill(udpReclaim);
    await expect.poll(async () => (await read(reclaimScope)).long_lived?.installed[0]?.occupancy?.active).toBe(0);
    const reclaimed = await parity(reclaimScope, ["--question", "stream", "--transport", "udp", "--listen", udpReclaim]);
    expect(reclaimed.long_lived?.population).toContainEqual(expect.objectContaining({
      outcome: "idle_session_reclaimed", freshness: "superseded", up: 1, down: 1,
    }));
    expect(reclaimed.long_lived?.population).toContainEqual(expect.objectContaining({
      outcome: "idle_session_expired", freshness: "current", up: 1, down: 1,
    }));
    if (process.platform === "linux") {
      await page.getByLabel("Native listener").fill(udpFail);
      const failedUDP = { ...reclaimScope, listen: udpFail };
      const failedFlags = ["--question", "stream", "--transport", "udp", "--listen", udpFail];
      udpClient.send("closed-origin", port(udpFail), "127.0.0.1");
      await expect.poll(async () => (await read(failedUDP)).long_lived?.population.map((r) => r.outcome)).toContain("backend_datagram_read_failed");
      expect((await parity(failedUDP, failedFlags)).long_lived?.population).toContainEqual(expect.objectContaining({
        stage: "session", outcome: "backend_datagram_read_failed", dispatched: true, down: 0,
      }));
      const reopened = createSocket("udp4");
      close.push(() => reopened.close());
      const relaySeen: string[] = [];
      reopened.on("message", (b, peer) => { relaySeen.push(b.toString()); reopened.send(b, peer.port, peer.address); });
      await new Promise<void>((done, fail) => reopened.once("error", fail).bind(port(udpFailBackend), "127.0.0.1", done));
      expect(await udpExchange(udpNew, udpFail, "reopened-origin")).toBe("reopened-origin");
      expect(relaySeen).toEqual(["reopened-origin"]);
      expect((await parity(failedUDP, failedFlags)).long_lived?.population).toContainEqual(expect.objectContaining({
        freshness: "current", up: 1, down: 1,
      }));
    }
    await page.getByLabel("L4 transport").selectOption("tcp");
    await page.getByLabel("Native listener").fill(tcpSNI);
    const beforeSelection = tcpOrigin.count();
    const sniClient = connectTLS(port(tcpSNI), "127.0.0.1", { servername: "fixture.local", ca: cert });
    close.push(() => sniClient.destroy());
    const closed = new Promise<void>((done) => sniClient.once("close", () => done()));
    expect(await new Promise<string>((done, fail) => {
      sniClient.once("secureConnect", () => sniClient.write("selected-tls"));
      sniClient.once("data", (b) => done(b.toString()));
      sniClient.on("error", fail);
    })).toBe("selected-tls");
    await closed; // the client never closes its write side; Jul's configured idle limit does
    expect(tlsSeen).toEqual(["selected-tls"]);
    expect(tcpOrigin.count()).toBe(beforeSelection);
    const selectionScope = { question: "stream", transport: "tcp", listen: tcpSNI } as const;
    const selectorFlags = ["--question", "stream", "--transport", "tcp", "--listen", tcpSNI];
    await expect.poll(async () => (await read(selectionScope)).long_lived?.population[0]?.outcome).toBe("local_read_idle_timeout");
    const selectors = await parity(selectionScope, selectorFlags);
    const exactSNI = selectors.long_lived?.installed.find((r) => r.match === 'sni="fixture.local"')?.route_id;
    const exactDefault = selectors.long_lived?.installed.find((r) => r.match === "default")?.route_id;
    if (!exactSNI || !exactDefault || exactSNI === exactDefault) throw new Error("shared-listener selectors were not discovered independently");
    const fallback = tcpExchange(tcpSNI, "default-origin");
    close.push(fallback.close);
    expect(await fallback.message).toBe("default-origin");
    fallback.close();
    expect(tlsSeen).toEqual(["selected-tls"]);
    expect(tcpOrigin.count()).toBe(beforeSelection + 1);
    await expect.poll(async () => (await read({ ...selectionScope, route_id: exactDefault })).long_lived?.population[0]?.phase).toBe("terminal");
    await page.getByRole("button", { name: `Select ${exactSNI}`, exact: true }).press("Enter");
    expect((await parity({ ...selectionScope, route_id: exactSNI }, [...selectorFlags, "--route-id", exactSNI])).long_lived?.population)
      .toEqual([expect.objectContaining({ outcome: "local_read_idle_timeout", selection: "clienthello_sni", dispatched: true, count: 1 })]);
    await page.getByLabel("Native route ID").fill(exactDefault);
    expect((await parity({ ...selectionScope, route_id: exactDefault }, [...selectorFlags, "--route-id", exactDefault])).long_lived?.population)
      .toEqual([expect.objectContaining({ selection: "default", dispatched: true, count: 1 })]);
    await page.getByLabel("Native listener").fill("");
    await page.getByLabel("Native route ID").fill("");
    const previousOriginConnections = tcpOrigin.count();
    const poolScope = { question: "stream", transport: "tcp", pool: "edge:read" } as const;
    const poolFlags = ["--question", "stream", "--transport", "tcp", "--pool", poolScope.pool];
    await expect.poll(async () => (await read(poolScope)).long_lived?.installed[0]?.pool_state?.active).toBe(0);
    const held = tcpExchange(tcp, "held");
    close.push(held.close);
    expect(await held.message).toBe("held");
    const reject = tcpExchange(tcp, "rejected");
    close.push(reject.close);
    expect(await reject.message).toBe("");
    expect(tcpOrigin.count()).toBe(previousOriginConnections + 1);
    await page.getByLabel("L4 transport").selectOption("tcp");
    const installedPool = (await parity({ question: "stream", transport: "tcp" }, poolFlags.slice(0, 4)))
      .long_lived?.installed.find((scope) => scope.pool === poolScope.pool);
    if (!installedPool?.route_id) throw new Error("named TCP pool not discovered");
    await page.getByRole("button", { name: "Select edge:read", exact: true }).press("Enter");
    await expect(page.getByLabel("Native upstream pool")).toHaveValue(poolScope.pool);
    const tcpFinding = await parity({ ...poolScope, listen: tcp, route_id: installedPool.route_id },
      [...poolFlags, "--listen", tcp, "--route-id", installedPool.route_id]);
    expect(tcpFinding.long_lived?.population).toContainEqual(expect.objectContaining({ outcome: "admission_refused", dispatched: false }));
    await expect(page.getByRole("region", { name: "Native stream evidence" })).toContainText("admission_refused");
    held.halfClose();
    await expect.poll(async () => (await read(poolScope)).long_lived?.installed[0]?.pool_state?.active).toBe(0);
    expect((await parity({ ...poolScope, listen: tcp, route_id: installedPool.route_id },
      [...poolFlags, "--listen", tcp, "--route-id", installedPool.route_id])).long_lived?.population).toContainEqual(expect.objectContaining({
      outcome: "peer_read_eof", reason: "client_to_backend", selection: "default", up: 4, down: 4,
    }));
    const recovered = tcpExchange(tcp, "after-cap");
    close.push(recovered.close);
    expect(await recovered.message).toBe("after-cap");
    expect(tcpOrigin.count()).toBe(previousOriginConnections + 2);
    recovered.close();

    const failed = tcpExchange(tcpFail, "failed-dial");
    close.push(failed.close);
    expect(await failed.message).toBe("");
    await page.getByLabel("Native listener").fill("");
    await page.getByLabel("Native route ID").fill("");
    await page.getByLabel("Native upstream pool").fill("dial-fixture");
    const failScope = { question: "stream", transport: "tcp", pool: "dial-fixture" } as const;
    const failFinding = await parity(failScope, ["--question", "stream", "--transport", "tcp", "--pool", "dial-fixture"]);
    expect(failFinding.long_lived?.population).toContainEqual(expect.objectContaining({ outcome: "backend_dial_failed", dispatched: true, dial_attempts: 1 }));
    expect(failFinding.long_lived?.population.map((r) => r.outcome)).not.toContain("admission_refused");
    const restored = await echoTCP(failBackend);
    close.push(restored.close);
    await expect.poll(async () => {
      const c = tcpExchange(tcpFail, "after-dial");
      try { return await c.message; } finally { c.close(); }
    }).toBe("after-dial");
    expect(restored.count()).toBe(1);

    const datagram = new Promise<string>((done) => udpClient.once("message", (b) => done(b.toString())));
    udpClient.send("udp-origin", port(udp), "127.0.0.1");
    expect(await datagram).toBe("udp-origin");
    expect(udpSeen).toEqual(["udp-origin"]);
    await page.getByLabel("Native upstream pool").fill("");
    await page.getByLabel("Native listener").fill(udp);
    await page.getByLabel("L4 transport").selectOption("udp");
    const udpScope = { question: "stream", transport: "udp", listen: udp } as const;
    const udpFlags = ["--question", "stream", "--transport", "udp", "--listen", udp];
    expect((await parity(udpScope, udpFlags)).long_lived?.population).toContainEqual(expect.objectContaining({ stage: "session_installed", up: 1, down: 1 }));
    const reuse = new Promise<string>((done) => udpClient.once("message", (b) => done(b.toString())));
    udpClient.send("reuse", port(udp), "127.0.0.1");
    expect(await reuse).toBe("reuse");
    const udpOther = createSocket("udp4");
    close.push(() => udpOther.close());
    udpOther.send("drop-at-cap", port(udp), "127.0.0.1");
    await expect.poll(async () => (await read(udpScope)).long_lived?.population.map((r) => r.outcome)).toContain("datagram_dropped_at_active_cap");
    expect(udpSeen).toEqual(["udp-origin", "reuse"]);
    expect((await parity(udpScope, udpFlags)).long_lived?.population).toContainEqual(expect.objectContaining({
      outcome: "datagram_dropped_at_active_cap", dispatched: false,
    }));
    const healthyDatagram = new Promise<string>((done) => udpOther.once("message", (b) => done(b.toString())));
    udpOther.send("udp-control", port(udpControl), "127.0.0.1");
    expect(await healthyDatagram).toBe("udp-control");
    await page.getByLabel("Native listener").fill(udpControl);
    const udpControlFinding = await parity({ ...udpScope, listen: udpControl }, [
      "--question", "stream", "--transport", "udp", "--listen", udpControl,
    ]);
    expect(udpControlFinding.long_lived?.population).toContainEqual(expect.objectContaining({ up: 1, down: 1 }));
    expect(udpControlFinding.long_lived?.population.map((r) => r.outcome)).not.toContain("datagram_dropped_at_active_cap");
    await page.getByLabel("Native listener").fill(udp);
    await expect.poll(async () => (await read(udpScope)).long_lived?.population.map((r) => r.outcome), { timeout: 12_000 }).toContain("idle_session_expired");
    const udpRecovery = new Promise<string>((done) => udpOther.once("message", (b) => done(b.toString())));
    udpOther.send("udp-recovered", port(udp), "127.0.0.1");
    expect(await udpRecovery).toBe("udp-recovered");
    expect(udpSeen).toEqual(["udp-origin", "reuse", "udp-control", "udp-recovered"]);

    if (authority === "file_owned") {
      const blocker = createServer();
      close.push(() => blocker.close());
      await new Promise<void>((done, fail) => blocker.once("error", fail).listen(0, "127.0.0.1", done));
      const occupied = (blocker.address() as AddressInfo).port;
      const good = config(second.addr, "35s", true);
      await writeFile(source, `${good}
[[stream]]
listen = "127.0.0.1:${String(occupied)}"
protocol = "tcp"
proxy_pass = "${tcpBackend}"
`, { mode: 0o600 });
      jul.kill("SIGHUP");
      await expect.poll(async () => (await read(udpScope)).long_lived?.state).toBe("degraded");
      const old = await parity(udpScope, udpFlags);
      expect(old.long_lived?.installed).toEqual([]);
      expect(old.long_lived?.population.length).toBeGreaterThan(0);
      expect(old.long_lived?.population.every((r) => r.freshness === "superseded")).toBe(true);
      expect(await udpExchange(udpOther, udp, "still-on-old-listener")).toBe("still-on-old-listener");
      expect(udpSeen.at(-1)).toBe("still-on-old-listener");
      await writeFile(source, good, { mode: 0o600 });
      jul.kill("SIGHUP");
      await expect.poll(async () => (await read(udpScope)).long_lived?.installed.map((s) => s.listen)).toContain(udp);
    }
    expect((await read(udpScope, deniedAPI)).code).toBe("evidence.permission_denied");
    expect(cli(udpFlags, denied).code).toBe("evidence.permission_denied");
    await page.setExtraHTTPHeaders({ Authorization: `Bearer ${denied}` });
    await page.reload();
    await page.getByLabel("What is happening to TCP or UDP traffic?").press("Space");
    expect((await submit()).code).toBe("evidence.permission_denied");
    await expect(page.getByRole("region", { name: "Native stream evidence" })).toHaveCount(0);
    await api.dispose();
    await deniedAPI.dispose();
  } finally {
    for (const dispose of close.reverse()) dispose();
    await stop(jul);
    await rm(dir, { recursive: true, force: true });
  }
});

test("a Console-only build reports unsupported native gRPC and L4 diagnosis", async ({ page }) => {
  test.setTimeout(90_000);
  const root = resolve(import.meta.dirname, "../../../..");
  const work = resolve(root, ".work", "soak-artifacts");
  await mkdir(work, { recursive: true });
  const dir = await mkdtemp(resolve(work, "native-disabled-"));
  const env = {
    ...Object.fromEntries(Object.entries(process.env).filter(([k]) => !k.startsWith("JUL_") && !/^(https?|all|no)_proxy$/i.test(k))),
    FIXTURE_TOKEN: randomUUID(),
  };
  let jul: ChildProcess | undefined;
  try {
    const binary = resolve(process.env.JUL_S1_CONSOLE_BIN ?? resolve(dir, "jul"));
    const key = resolve(dir, "effective-version.key");
    const config = resolve(dir, "server.toml");
    const endpoint = `http://${await tcpPort()}`;
    if (!process.env.JUL_S1_CONSOLE_BIN) {
      execFileSync("go", ["build", "-tags", "console", "-o", binary, "./cmd/jul"], { cwd: root, env });
    }
    execFileSync(binary, ["version-key", "init", "-file", key], { cwd: dir, env });
    await writeFile(config, `
[global]
config_authority = "file_owned"
[admin]
enabled = true
listen = "${new URL(endpoint).host}"
console = true
history_dir = ${JSON.stringify(resolve(dir, "history"))}
[admin.rbac]
enabled = true
[[admin.rbac.principals]]
name = "fixture"
role = "admin"
token = "\${env:FIXTURE_TOKEN}"
[[servers]]
listen = "${await tcpPort()}"
[[servers.locations]]
match = { type = "exact", path = "/" }
return = 204
`, { mode: 0o600 });
    jul = spawn(binary, ["serve", "-config", config, "-effective-version-key-file", key], { cwd: dir, env });
    let logs = "";
    jul.stderr?.on("data", (b: Buffer) => { logs = (logs + b).slice(-8192); });
    const auth = { Authorization: `Bearer ${env.FIXTURE_TOKEN}` };
    const api = await request.newContext({ baseURL: endpoint, extraHTTPHeaders: auth });
    try {
      await expect.poll(async () => {
        if (jul?.exitCode !== null) throw new Error(logs);
        try { return (await api.get("/readyz", { timeout: 500 })).status(); } catch { return 0; }
      }).toBe(200);
      await page.setExtraHTTPHeaders(auth);
      await page.goto(`${endpoint}/operations/diagnose`);
      for (const [question, label, owner] of [
        ["grpc_stream", "What is happening to native gRPC streams?", "native_grpc_proxy"],
        ["stream", "What is happening to TCP or UDP traffic?", "l4_stream_server"],
      ] as const) {
        const native = DiagnosisSchema.parse(await (await api.post("/api/v1/diagnose", { data: { question } })).json());
        const cli = DiagnosisSchema.parse(JSON.parse(execFileSync(binary, [
          "diagnose", "--endpoint", endpoint, "--token-file", "-", "--question", question, "--json",
        ], { cwd: dir, env, input: env.FIXTURE_TOKEN, encoding: "utf8" })).diagnosis);
        await page.getByLabel(label).press("Space");
        const response = page.waitForResponse((r) => r.url().endsWith("/api/v1/diagnose") && r.request().method() === "POST");
        await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
        const embedded = DiagnosisSchema.parse(await (await response).json());
        expect(native.long_lived).toMatchObject({ owner, state: "unsupported", installed: [], population: [] });
        expect(cli.long_lived).toEqual(native.long_lived);
        expect(embedded.long_lived).toEqual(native.long_lived);
        expect(embedded.next_check).toEqual(native.next_check);
        await expect(page.getByRole("region", { name: "Native stream evidence" })).toContainText("unsupported");
      }
    } finally {
      await api.dispose();
    }
  } finally {
    await stop(jul);
    await rm(dir, { recursive: true, force: true });
  }
});
