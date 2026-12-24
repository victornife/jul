/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { execFileSync, spawn } from "node:child_process";
import { generateKeyPairSync, randomUUID, sign } from "node:crypto";
import { mkdtemp, readFile, realpath, rename, rm, writeFile } from "node:fs/promises";
import { createServer, request as sendHTTP } from "node:http";
import { createServer as createHTTPS } from "node:https";
import { tmpdir } from "node:os";
import { resolve } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { expect, request, test, type APIRequestContext } from "@playwright/test";
import { DiagnosisSchema, type Diagnosis } from "../src/api/diagnosis";

test.use({ extraHTTPHeaders: {} });

const endpoint = "/api/v1/diagnose";
const question = "Why is this route rejecting authentication?";
const fixtureMarker = "fixture-sensitive-marker";
type HTTPServer = ReturnType<typeof createServer> | ReturnType<typeof createHTTPS>;

async function bind(server: HTTPServer, addr = "127.0.0.1") {
  await new Promise<void>((ok, fail) => {
    server.once("error", fail);
    server.listen(0, addr, ok);
  });
  const address = server.address();
  if (!address || typeof address === "string") throw new Error("expected loopback address");
  return `${addr}:${String(address.port)}`;
}

async function close(server: HTTPServer) {
  if (!server.listening) return;
  const stopped = new Promise<void>((ok, fail) => server.close((err) => (err ? fail(err) : ok())));
  server.closeAllConnections();
  await stopped;
}

function stable(d: Diagnosis) {
  return {
    ...d,
    freshness: { ...d.freshness, observed_at: "" },
    provenance: { ...d.provenance, duration_ms: 0 },
    auth: d.auth ? { ...d.auth, window_end: "" } : undefined,
  };
}

for (const authority of ["file_owned", "managed"] as const) {
  test(`Route Auth Diagnose uses installed mechanisms and egress decisions (${authority})`, async ({ page }) => {
    test.setTimeout(150_000);
    page.setDefaultTimeout(12_000);
    const root = resolve(import.meta.dirname, "../../../..");
    const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-auth-diagnose-"));
    const packaged = process.env.JUL_S1_CONSOLE_BIN;
    const jul = resolve(packaged ?? resolve(dir, "jul"));
    const cert = resolve(dir, "issuer.crt");
    const key = resolve(dir, "issuer.key");
    const effectiveKey = resolve(dir, "version.key");
    const config = resolve(dir, "jul.toml");
    const candidate = resolve(dir, "candidate.toml");
    const adminToken = randomUUID();
    const readToken = randomUUID();
    const deniedToken = randomUUID();
    const env = {
      ...Object.fromEntries(Object.entries(process.env).filter(([k]) =>
        !k.startsWith("JUL_") && !/^(https?|all|no)_proxy$/i.test(k))),
      SSL_CERT_FILE: cert,
      AUTH_DIAG_FIXTURE_ADMIN: adminToken,
      AUTH_DIAG_FIXTURE_READ: readToken,
      AUTH_DIAG_FIXTURE_DENIED: deniedToken,
    };
    let child: ReturnType<typeof spawn> | undefined;
    let log = "";
    const clients: APIRequestContext[] = [];
    const sockets: HTTPServer[] = [];
    let forwardHits = 0, blockedHits = 0, jwksHits = 0, firstFailureHits = 0, guardedJWKSRequests = 0;
    let jwksDown = false;
    let held = false;
    let release: (() => void) | undefined;
    const keys = generateKeyPairSync("ec", { namedCurve: "P-256" });
    const kid = `${fixtureMarker}-kid`;
    const enc = (obj: object) => Buffer.from(JSON.stringify(obj)).toString("base64url");
    const jwt = (keyID = kid, valid = true) => {
      const data = `${enc({ alg: "ES256", kid: keyID })}.${enc({
        sub: `${fixtureMarker}-claim`, exp: Math.floor(Date.now() / 1000) + 300,
      })}`;
      const signature = sign("sha256", Buffer.from(data), {
        key: keys.privateKey, dsaEncoding: "ieee-p1363",
      });
      if (!valid) signature[0] = (signature[0] ?? 0) ^ 1;
      return `Bearer ${data}.${signature.toString("base64url")}`;
    };
    try {
      const fixtureHTPasswd = resolve(dir, "users.htpasswd");
      const existing = (await readFile(resolve(root, "testdata/htpasswd"), "utf8")).trim();
      await writeFile(fixtureHTPasswd, `${fixtureMarker}:${existing.split(":")[1]?.trim()}\n`, { mode: 0o600 });
      const basic = (password: string) => `Basic ${Buffer.from(`${fixtureMarker}:${password}`).toString("base64")}`;
      if (!packaged) execFileSync("go", ["build", "-tags", "console", "-o", jul, "./cmd/jul"], {
        cwd: root, env, timeout: 60_000,
      });
      execFileSync("openssl", [
        "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1",
        "-nodes", "-keyout", key, "-out", cert, "-days", "1", "-subj", "/CN=127.0.0.1",
        "-addext", "subjectAltName=IP:127.0.0.1",
      ], { timeout: 10_000, stdio: "pipe" });
      const forward = createServer((req, res) => {
        forwardHits++;
        const path = req.headers["x-forwarded-uri"];
        if (path === "/timeout") {
          const timer = setTimeout(() => res.writeHead(204).end(), 3000);
          res.on("close", () => clearTimeout(timer));
        } else if (path === "/admission" && !held) {
          held = true;
          release = () => {
            if (!res.writableEnded && !res.destroyed) res.writeHead(204).end();
          };
        } else if (path === "/response-error") {
          res.writeHead(500, { "X-Responder": "auth-service" }).end("auth error");
        } else if (path === "/throttled") {
          res.writeHead(429, { "X-Responder": "auth-service", "Retry-After": "17" }).end(fixtureMarker);
        } else if (req.headers.authorization !== `Bearer ${fixtureMarker}-allow`) {
          res.writeHead(403, { "X-Responder": "auth-service" }).end("auth refused");
        } else {
          res.writeHead(204).end();
        }
      });
      const blocked = createServer((_req, res) => {
        blockedHits++;
        res.writeHead(204).end();
      });
      const issuer = createHTTPS({ key: await readFile(key), cert: await readFile(cert) }, (req, res) => {
        if (req.url?.startsWith(`/fail-${fixtureMarker}`)) {
          firstFailureHits++;
          res.writeHead(503).end();
          return;
        }
        jwksHits++;
        if (jwksDown) {
          res.writeHead(503).end();
          return;
        }
        res.writeHead(200, { "content-type": "application/json" }).end(JSON.stringify({
          keys: [{ ...keys.publicKey.export({ format: "jwk" }), kid, alg: "ES256", use: "sig" }],
        }));
      });
      const guardedIssuer = createHTTPS({ key: await readFile(key), cert: await readFile(cert) }, (_req, res) => {
        guardedJWKSRequests++;
        res.writeHead(503).end();
      });
      const publicPort = createServer(), adminPort = createServer(), unusedPort = createServer();
      sockets.push(forward, blocked, issuer, publicPort, adminPort, unusedPort, guardedIssuer);
      const [authAddr, blockedAddr, issuerAddr, listen, admin, offline, guardedIssuerAddr] = await Promise.all([
        bind(forward), bind(blocked, "127.0.0.2"), bind(issuer), bind(publicPort), bind(adminPort), bind(unusedPort),
        bind(guardedIssuer, "127.0.0.2"),
      ]);
      await Promise.all([close(publicPort), close(adminPort), close(unusedPort)]);
      const url = `http://${admin}`;
      const allowed = `Bearer ${fixtureMarker}-allow`;
      const cidr = `[servers.locations.auth]\nallow = ["127.0.0.1/32"]`;
      const basicConf = `[servers.locations.auth.basic]\nfile = ${JSON.stringify(fixtureHTPasswd)}`;
      const forwardConf = (addr: string, timeout = "4s") =>
        `[servers.locations.auth.forward_auth]\nurl = "http://${addr}/${fixtureMarker}"\ntimeout = "${timeout}"`;
      const jwtConf = (prefix: string, addr = issuerAddr) =>
        `[servers.locations.auth.jwt]\njwks_url = "https://${addr}/${prefix}${fixtureMarker}"\nalgorithms = ["ES256"]`;
      const routes = [
        ["control", ""],
        ["cidr", cidr],
        ["basic", basicConf],
        ["multi", `${cidr}\n${basicConf}`],
        ["short-circuit", `${cidr}\n${basicConf}`],
        ["forward", forwardConf(authAddr)],
        ["neighbor", forwardConf(authAddr)],
        ["response-error", forwardConf(authAddr)],
        ["throttled", forwardConf(authAddr)],
        ["offline", forwardConf(offline)],
        ["timeout", forwardConf(authAddr, "250ms")],
        ["admission", forwardConf("auth-admission-fixture")],
        ["blocked", forwardConf(blockedAddr)],
        ["jwt", jwtConf("")],
        ["unavailable", jwtConf("fail-")],
        ["guarded-jwks", jwtConf("", guardedIssuerAddr)],
      ];
      const configFor = (reloaded: boolean) => `
[global]
config_authority = "${authority}"
[admin]
enabled = true
listen = "${admin}"
history_dir = ${JSON.stringify(resolve(dir, "history"))}
[admin.rbac]
enabled = true
[[admin.rbac.roles]]
name = "auth_reader"
permissions = ["status:read", "observability:read"]
[[admin.rbac.roles]]
name = "status_only"
permissions = ["status:read"]
[[admin.rbac.principals]]
name = "fixture-admin"
role = "admin"
token = "\${env:AUTH_DIAG_FIXTURE_ADMIN}"
[[admin.rbac.principals]]
name = "fixture-read"
role = "auth_reader"
token = "\${env:AUTH_DIAG_FIXTURE_READ}"
[[admin.rbac.principals]]
name = "fixture-denied"
role = "status_only"
token = "\${env:AUTH_DIAG_FIXTURE_DENIED}"
[observability.access_log]
enabled = false
[observability.tracing]
enabled = false
[observability.metrics]
route_label = false
[egress]
enabled = true
allow = ["127.0.0.1"${reloaded ? ', "127.0.0.2"' : ""}]
[[upstreams]]
name = "auth-admission-fixture"
servers = ["${authAddr}"]
[upstreams.resilience]
max_active_requests = 1
max_pending_requests = 0
[[servers]]
listen = "${listen}"
server_names = ["127.0.0.1"]
${(reloaded ? [...routes].reverse() : routes).map(([id, auth]) => `
[[servers.locations]]
route_id = "${id}"
match = { type = "exact", path = "/${id}" }
return = 200
response_headers = [{ op = "set", name = "X-Fixture-Route", value = "${id}" }]
${auth}`).join("\n")}
`;
      await writeFile(config, configFor(false), { mode: 0o600 });
      await writeFile(candidate, configFor(true), { mode: 0o600 });
      execFileSync(jul, ["version-key", "init", "-file", effectiveKey], { env });
      execFileSync(jul, ["check", "-config", config], { cwd: dir, env, timeout: 10_000 });
      const process = spawn(jul, ["serve", "-config", config, "-effective-version-key-file", effectiveKey], {
        cwd: dir, env, stdio: ["ignore", "ignore", "pipe"],
      });
      child = process;
      process.stderr.on("data", (data: Buffer) => { log = (log + data.toString()).slice(-12_000); });
      const connect = async (token: string) => {
        const api = await request.newContext({ baseURL: url, extraHTTPHeaders: { Authorization: `Bearer ${token}` } });
        clients.push(api);
        return api;
      };
      const api = await connect(readToken);
      const denied = await connect(deniedToken);
      const adminAPI = await connect(adminToken);
      await expect.poll(async () => {
        if (process.exitCode !== null || process.signalCode !== null) throw new Error(log);
        try {
          return (await api.get("/readyz", { timeout: 500 })).status();
        } catch {
          return 0;
        }
      }, { timeout: 10_000 }).toBe(200);
      const cli = (token: string, verb: string, ...args: string[]) => JSON.parse(execFileSync(jul, [
        verb, "--endpoint", url, "--token-file", "-", "--json", "--timeout", "5s", ...args,
      ], { env, input: token, encoding: "utf8", timeout: 15_000 }));
      const diskVersion = async () => {
        const res = await adminAPI.get("/api/v1/config");
        expect(res.status()).toBe(200);
        const { persisted_version: version } = await res.json() as { persisted_version?: string };
        if (!version) throw new Error("missing persisted configuration version");
        return version;
      };
      if (authority === "managed") {
        const source = await adminAPI.post(endpoint, { data: {
          question: "change", route_id: "blocked", host: listen, path: "/blocked",
        } });
        const version = DiagnosisSchema.parse(await source.json()).change?.disk?.source_version;
        if (!version) throw new Error("missing reviewed source version");
        expect(cli(adminToken, "apply", "--adopt-external", "--base-version", version,
          "--poll-timeout", "10s")).toMatchObject({ terminal: true });
      }
      const read = async (id: string, client = api, version?: string) => {
        const res = await client.post(endpoint, { data: {
          question: "auth", route_id: id, ...(version ? { target: { serving_version: version } } : {}),
        } });
        expect(res.status()).toBe(200);
        const body = await res.text();
        expect(body).not.toContain(fixtureMarker);
        expect(body).not.toContain(authAddr);
        expect(body).not.toContain(blockedAddr);
        expect(body).not.toContain(issuerAddr);
        expect(body).not.toContain(guardedIssuerAddr);
        return DiagnosisSchema.parse(JSON.parse(body));
      };
      let browserToken = readToken;
      await page.goto(`${url}/operations/diagnose`);
      const useCredential = async (token: string) => {
        browserToken = token;
        await page.evaluate((value) => sessionStorage.setItem("jul_admin_token", value), token);
        await page.goto(`${url}/operations/diagnose`);
      };
      await useCredential(readToken);
      const parity = async (id: string, code = "auth.decisions_observed", version?: string) => {
        const native = await read(id, browserToken === readToken ? api : denied, version);
        expect(native).toMatchObject({ code, scope: { question: "auth", route_id: id }, provenance: { provider: "not_used" } });
        const command = cli(browserToken, "diagnose", "--question", "auth", "--route-id", id,
          ...(version ? ["--target-version", version] : []));
        expect(stable(DiagnosisSchema.parse(command.diagnosis))).toEqual(stable(native));
        const radio = page.getByRole("radio", { name: question });
        if (!(await radio.isChecked())) await radio.press("Space");
        await page.getByLabel("Stable authentication route ID").fill(id);
        await page.getByLabel("Expected serving_version (optional)").fill(version ?? "");
        await expect(page.getByLabel("Request ID (X-Request-ID)")).toHaveCount(0);
        const [response] = await Promise.all([
          page.waitForResponse((res) => res.url().endsWith(endpoint)),
          page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter"),
        ]);
        expect(stable(DiagnosisSchema.parse(await response.json()))).toEqual(stable(native));
        const finding = page.getByRole("article", { name: "Diagnosis finding" });
        await expect(finding).toContainText(code);
        await expect(finding).not.toContainText(fixtureMarker);
        await expect(finding.getByLabel("Next check")).toContainText(native.next_check.confirm);
        const region = finding.getByLabel("Route authentication evidence");
        if (native.auth) {
          await expect(region).toContainText(`Route ${id}`);
          for (const check of native.auth.checks) {
            if (check.state === "not_observed") await expect(region.getByLabel(check.stage)).toContainText("not observed");
            for (const { reason, count } of check.outcomes) {
              await expect(region.getByLabel(check.stage)).toContainText(`${reason}: ${String(count)}`);
            }
          }
          await expect(finding.getByRole("link", { name: "Open Security" })).toHaveAttribute("href", "/security");
        } else {
          await expect(region).toHaveCount(0);
        }
        return native;
      };
      const send = (id: string, authorization?: string, localAddress = "127.0.0.1") =>
        new Promise<{ code: number | undefined; responder?: string | string[]; route?: string | string[]; retryAfter?: string }>((ok, fail) => {
          const req = sendHTTP(`http://${listen}/${id}`, {
            localAddress, headers: authorization ? { Authorization: authorization } : {},
          }, (res) => {
            res.once("error", fail);
            res.resume().once("end", () => ok({
              code: res.statusCode, responder: res.headers["x-responder"], route: res.headers["x-fixture-route"],
              retryAfter: res.headers["retry-after"],
            }));
          });
          req.once("error", fail).setTimeout(6000, () => req.destroy(new Error("route fixture timed out")));
          req.end();
        });
      const codes = (d: Diagnosis, stage: string) =>
        Object.fromEntries(d.auth?.checks.find((check) => check.stage === stage)?.outcomes.map(({ reason, count }) => [reason, count]) ?? []);
      const earlier = await parity("blocked", "auth.quiet_window");
      await parity("control", "auth.not_installed");
      expect(await send("control")).toMatchObject({ code: 200, route: "control" });
      expect(await send("cidr")).toMatchObject({ code: 200, route: "cidr" });
      expect(await send("cidr", undefined, "127.0.0.2")).toMatchObject({ code: 403, route: "cidr" });
      expect(await send("basic", basic("soakpass"))).toMatchObject({ code: 200, route: "basic" });
      expect(await send("basic")).toMatchObject({ code: 401, route: "basic" });
      expect(await send("basic", basic(`${fixtureMarker}-wrong`))).toMatchObject({ code: 401, route: "basic" });
      expect(await send("multi")).toMatchObject({ code: 401, route: "multi" });
      expect(await send("short-circuit", basic("soakpass"), "127.0.0.2")).toMatchObject({ code: 403, route: "short-circuit" });
      expect(await send("multi", basic("soakpass"), "127.0.0.2")).toMatchObject({ code: 403, route: "multi" });
      expect(await send("forward", allowed)).toMatchObject({ code: 200, route: "forward" });
      expect(await send("forward")).toMatchObject({ code: 403, responder: "auth-service" });
      expect(await send("response-error")).toMatchObject({ code: 500, responder: "auth-service" });
      expect(await send("throttled")).toMatchObject({ code: 429, responder: "auth-service", retryAfter: "17" });
      expect(await send("offline")).toMatchObject({ code: 503, route: "offline" });
      expect(await send("timeout", allowed)).toMatchObject({ code: 503, route: "timeout" });
      const occupying = send("admission", allowed);
      try {
        await expect.poll(() => held).toBe(true);
        expect(await send("admission", allowed)).toMatchObject({ code: 503, route: "admission" });
      } finally {
        release?.();
        expect(await occupying).toMatchObject({ code: 200, route: "admission" });
      }
      expect(await send("blocked", allowed)).toMatchObject({ code: 503, route: "blocked" });
      expect(blockedHits).toBe(0);
      expect(await send("jwt", jwt())).toMatchObject({ code: 200, route: "jwt" });
      const jwtFetchedAt = performance.now();
      expect(await send("jwt", jwt(kid, false))).toMatchObject({ code: 401, route: "jwt" });
      expect(await send("jwt")).toMatchObject({ code: 401, route: "jwt" });
      expect(await send("unavailable", jwt())).toMatchObject({ code: 401, route: "unavailable" });
      expect(await send("guarded-jwks", jwt())).toMatchObject({ code: 401, route: "guarded-jwks" });
      expect(guardedJWKSRequests).toBe(0);
      expect(jwksHits).toBe(1);
      expect(firstFailureHits).toBe(1);
      const hitCounts = () => [forwardHits, blockedHits, jwksHits, firstFailureHits, guardedJWKSRequests];
      const beforeReads = hitCounts();

      expect(codes(await parity("cidr"), "cidr")).toEqual({ allowed: 1, cidr_denied: 1 });
      expect(codes(await parity("basic"), "basic")).toEqual({ allowed: 1, credential_missing: 1, credential_invalid: 1 });
      const multi = await parity("multi");
      expect(codes(multi, "cidr")).toEqual({ allowed: 1, cidr_denied: 1 });
      expect(codes(multi, "basic")).toEqual({ credential_missing: 1 });
      expect((await parity("short-circuit")).auth?.checks[1]?.state).toBe("not_observed");
      expect(codes(await parity("forward"), "forward_auth")).toEqual({ allowed: 1, dependency_refused: 1 });
      expect(codes(await parity("response-error"), "forward_auth")).toEqual({ dependency_response_error: 1 });
      expect(codes(await parity("throttled"), "forward_auth")).toEqual({ dependency_throttled: 1 });
      expect(codes(await parity("offline"), "forward_auth")).toEqual({ dependency_transport_failure: 1 });
      expect(codes(await read("timeout"), "forward_auth")).toEqual({ dependency_timeout: 1 });
      expect(codes(await read("admission"), "forward_auth")).toEqual({ allowed: 1, dependency_admission_refused: 1 });
      await parity("neighbor", "auth.quiet_window");
      const blockedFinding = await parity("blocked");
      expect(codes(blockedFinding, "forward_auth")).toEqual({ egress_policy_denied: 1 });
      expect(blockedFinding.auth?.egress_policy).toBe("enforced");
      expect(blockedFinding.auth?.egress_generation).toBeGreaterThan(0);
      expect(codes(await parity("jwt"), "jwt")).toEqual({ allowed: 1, credential_invalid: 1, credential_missing: 1 });
      const unavailable = await parity("unavailable");
      expect(codes(unavailable, "jwt")).toEqual({ jwks_key_unavailable: 1 });
      expect(codes(unavailable, "jwks_refresh")).toEqual({ dependency_response_error: 1 });
      const guarded = await parity("guarded-jwks");
      expect(codes(guarded, "jwt")).toEqual({ jwks_key_unavailable: 1 });
      expect(codes(guarded, "jwks_refresh")).toEqual({ egress_policy_denied: 1 });
      expect((await read("blocked-lookalike")).code).toBe("evidence.observation_unavailable");
      expect(hitCounts()).toEqual(beforeReads);
      const text = execFileSync(jul, ["diagnose", "--endpoint", url, "--token-file", "-", "--question", "auth",
        "--route-id", "blocked"], { env, input: readToken, encoding: "utf8", timeout: 10_000 });
      expect(text).toContain("egress_policy_denied: 1");
      expect(text).not.toContain(fixtureMarker);
      expect(text).not.toContain(blockedAddr);
      await page.getByRole("link", { name: "Open Security" }).press("Enter");
      await expect(page.getByText("Outbound egress", { exact: true })).toBeVisible();

      await useCredential(deniedToken);
      const deniedKnown = await parity("blocked", "evidence.permission_denied");
      const deniedUnknown = await parity("blocked-lookalike", "evidence.permission_denied");
      expect(deniedKnown.summary).toEqual(deniedUnknown.summary);
      expect(deniedKnown.next_check).toEqual(deniedUnknown.next_check);
      expect(deniedKnown.provenance.evidence_reads).toBe(0);
      expect(hitCounts()).toEqual(beforeReads);

      if (authority === "file_owned") {
        // An unknown key warrants a refresh once the owner's 30-second throttle has elapsed.
        await sleep(Math.max(0, 30_100 - (performance.now() - jwtFetchedAt)));
        jwksDown = true;
        expect(await send("jwt", jwt(`${fixtureMarker}-unknown`))).toMatchObject({ code: 401, route: "jwt" });
        expect(await send("jwt", jwt())).toMatchObject({ code: 200, route: "jwt" });
        expect(jwksHits).toBe(2);
        const cached = await read("jwt");
        expect(codes(cached, "jwt")).toMatchObject({ allowed_cached_key: 1, jwks_key_unavailable: 1 });
        expect(codes(cached, "jwks_refresh")).toEqual({ dependency_response_error: 1, refresh_accepted: 1 });
      }
      const targetVersion = earlier.target.serving_version;
      if (!targetVersion) throw new Error("missing original serving version");
      if (authority === "managed") {
        expect(cli(adminToken, "apply", "--config", candidate, "--base-version", await diskVersion(),
          "--poll-timeout", "10s")).toMatchObject({ terminal: true, outcome: "applied_live" });
      } else {
        await rename(candidate, config);
        expect(process.kill("SIGHUP")).toBe(true);
      }
      await expect.poll(async () => (await read("blocked")).target.serving_version).not.toBe(targetVersion);
      const stale = await read("blocked", api, targetVersion);
      expect(stale).toMatchObject({ code: "target.mismatch", evidence: [], provenance: { evidence_reads: 0 } });
      expect(stale.auth).toBeUndefined();
      const current = await read("blocked");
      expect(current).toMatchObject({ code: "auth.quiet_window", auth: { egress_policy: "enforced", state: "quiet" } });
      expect(current.auth?.activation_id).toBeGreaterThan(earlier.auth!.activation_id);
      expect(current.auth?.egress_generation).toBeGreaterThan(blockedFinding.auth!.egress_generation!);
      expect(await send("blocked", allowed)).toMatchObject({ code: 200, route: "blocked" });
      expect(blockedHits).toBe(1);
      expect(codes(await read("blocked"), "forward_auth")).toEqual({ allowed: 1 });
      expect(await send("control")).toMatchObject({ code: 200, route: "control" });
      expect(log).not.toContain(`${fixtureMarker}-unknown`);
      expect(log).not.toContain(`${fixtureMarker}-claim`);
    } finally {
      release?.();
      await Promise.all(clients.map((client) => client.dispose()));
      if (child && child.exitCode === null && child.signalCode === null) {
        const exited = new Promise<void>((ok) => child?.once("exit", () => ok()));
        child.kill("SIGTERM");
        const timer = setTimeout(() => child?.kill("SIGKILL"), 5000);
        await exited;
        clearTimeout(timer);
      }
      await Promise.all(sockets.map(close));
      await rm(dir, { recursive: true, force: true });
    }
  });
}
