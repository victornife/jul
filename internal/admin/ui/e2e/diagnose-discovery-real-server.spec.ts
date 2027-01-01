/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { selectDiagnostic } from "./diagnostic-picker";
import { execFileSync, spawn, type ChildProcess } from "node:child_process";
import { randomUUID } from "node:crypto";
import { once } from "node:events";
import { mkdtemp, readFile, realpath, rename, rm, writeFile } from "node:fs/promises";
import { createServer, type Server } from "node:http";
import { tmpdir } from "node:os";
import { resolve } from "node:path";
import { expect, request, test, type APIRequestContext } from "@playwright/test";
import { DiagnosisSchema, type Diagnosis } from "../src/api/diagnosis";

const endpoint = "/api/v1/diagnose";
const name = "fixture-discovery.test";
const addresses = ["127.0.0.2", "127.0.0.3"] as const;
const marker = "fixture-private-provider-token";
type Mode = "failed" | "empty" | "pagination-error" | "permission-denied" | "a" | "b";

async function bind(server: Server, host = "127.0.0.1", port = 0) {
  const listening = once(server, "listening");
  server.listen(port, host);
  await listening;
  const address = server.address();
  if (!address || typeof address === "string") throw new Error("expected loopback TCP socket");
  return address.port;
}

async function close(server: Server) {
  if (!server.listening) return;
  const stopped = new Promise<void>((ok, fail) => server.close((err) => err ? fail(err) : ok()));
  server.closeAllConnections();
  await stopped;
}

async function stop(child?: ChildProcess) {
  if (!child || child.exitCode !== null || child.signalCode !== null) return;
  const exited = once(child, "exit");
  child.kill("SIGTERM");
  await exited;
}

function stable(d: Diagnosis) {
  return {
    ...d,
    freshness: { ...d.freshness, observed_at: "" },
    provenance: { ...d.provenance, duration_ms: 0 },
    discovery: d.discovery && { ...d.discovery, sampled_at: "", accepted_age_ms: undefined },
  };
}

for (const lane of ["dns", "dns_srv", "consul", "kubernetes", "kubernetes-authoritative-empty", "lean"] as const) {
  const provider = lane === "kubernetes-authoritative-empty" ? "kubernetes" : lane;
  const authoritativeEmpty = lane === "kubernetes-authoritative-empty";
  test(`Discovery Diagnose follows real ${lane} refreshes and serving membership`, async ({ page }) => {
    test.setTimeout(150_000);
    const root = resolve(import.meta.dirname, "../../../..");
    const cli = process.env.JUL_DISCOVERY_LEAN_BIN;
    const dns = provider === "dns" || provider === "dns_srv";
    const jul = provider === "lean" ? cli : dns ? process.env.JUL_DISCOVERY_DNS_CONSOLE_BIN : process.env.JUL_DISCOVERY_CONSOLE_BIN;
    const dnsBinary = process.env.JUL_DISCOVERY_DNS_BIN;
    test.skip(!jul || !cli || !dnsBinary, "Use scripts/diagnose-discovery-fixture.sh to build and run the disposable fixture");
    if (!jul || !cli || !dnsBinary) throw new Error("Missing discovery fixture binaries");
    const dir = await mkdtemp(resolve(await realpath(tmpdir()), "jul-discovery-e2e-"));
    const env = { ...process.env, JUL_EFFECTIVE_VERSION_KEY_FILE: resolve(dir, "version.key"), JUL_DISCOVERY_RESOLVER_ADDR: "" };
    const token = randomUUID();
    const restrictedToken = randomUUID();
    const providerState = resolve(dir, "provider.state");
    const providerLog = resolve(dir, "provider.queries");
    // The same disposable fixtures exercise both authorities without relying on
    // the managed server's implicit admin token for the denied lookup.
    const authority = provider === "dns" || provider === "consul" || authoritativeEmpty ? "file_owned" : "managed";
    let mode: Mode = "failed";
    let providerCalls = 0;
    let healthA = true;
    let failOriginA = false;
    let originACalls = 0;
    let heldProbe: Promise<void> | undefined;
    let julChild: ChildProcess | undefined;
    let dnsChild: ChildProcess | undefined;
    let api: APIRequestContext | undefined;
    let restricted: APIRequestContext | undefined;
    let output = "";
    const originA = createServer(async (req, res) => {
      if (req.url === "/healthz") res.writeHead(healthA ? 200 : 503).end();
      else {
        originACalls++;
        if (failOriginA) res.writeHead(503).end("fixture circuit failure");
        else {
          await heldProbe;
          res.end("origin-a");
        }
      }
    });
    const originB = createServer((req, res) => res.end(req.url === "/healthz" ? "" : "origin-b"));
    const providerServer = createServer((req, res) => {
      providerCalls++;
      const path = provider === "consul" ? "/v1/health/service/catalog" : "/apis/discovery.k8s.io/v1/namespaces/default/endpointslices";
      const credential = provider === "consul" ? req.headers["x-consul-token"] : req.headers.authorization;
      if (!req.url?.startsWith(path) || credential !== (provider === "consul" ? marker : `Bearer ${marker}`)) {
        res.writeHead(400).end();
        return;
      }
      if (mode === "failed") {
        res.writeHead(503).end(marker);
        return;
      }
      if (mode === "permission-denied") {
        res.writeHead(403).end();
        return;
      }
      const continuation = new URL(req.url, "http://127.0.0.1").searchParams.get("continue");
      if (continuation && mode === "pagination-error") {
        res.writeHead(410).end();
        return;
      }
      const address = addresses[mode === "b" ? 1 : 0];
      const id = `${marker}-${mode}`;
      const port = originAPort;
      const empty = mode === "empty";
      const slice = { addressType: "IPv4", ports: [{ name: "http", port }],
        endpoints: [{ addresses: [address], conditions: { ready: !empty }, targetRef: { uid: id } }] };
      const body = provider === "consul"
        ? (empty ? [] : [{ Service: { ID: id, Address: address, Port: port, Weights: { Passing: 1 } } }])
        : {
          kind: "EndpointSliceList", apiVersion: "discovery.k8s.io/v1",
          metadata: {
            resourceVersion: "1",
            ...(!continuation && authoritativeEmpty && (empty || mode === "pagination-error") ? { continue: "page-two" } : {}),
          },
          items: continuation ? [{ addressType: "IPv4", endpoints: null }] :
            (mode === "pagination-error" || (empty && !authoritativeEmpty)) ? [] : [slice],
        };
      res.writeHead(200, { "Content-Type": "application/json" }).end(JSON.stringify(body));
    });
    const adminPortHolder = createServer();
    const servingPortHolder = createServer();
    let originAPort = 0;
    const setMode = async (m: Mode) => {
      mode = m;
      const state = m === "failed" ? "servfail" : m === "empty" ? "empty" : `ok ${addresses[m === "a" ? 0 : 1]}`;
      await writeFile(`${providerState}.next`, state);
      await rename(`${providerState}.next`, providerState);
    };
    try {
      execFileSync(jul, ["version-key", "init"], { cwd: root, env, stdio: "pipe" });
      originAPort = await bind(originA, addresses[0]);
      await bind(originB, addresses[1], originAPort);
      const providerPort = dns || provider === "lean" ? 0 : await bind(providerServer);
      const [adminPort, servingPort] = await Promise.all([bind(adminPortHolder), bind(servingPortHolder)]);
      const adminURL = `http://127.0.0.1:${String(adminPort)}`;
      const servingURL = `http://127.0.0.1:${String(servingPort)}`;
      const configPath = resolve(dir, "jul.toml");
      const source = provider === "dns" ? `target = "${name}.:${String(originAPort)}"` :
        provider === "dns_srv" ? `target = "_jul._tcp.${name}."` :
        provider === "consul" ? `
  [upstreams.discovery.consul]
  address = "http://127.0.0.1:${String(providerPort)}"
  service = "catalog"
  token = "${marker}"` : `
  [upstreams.discovery.kubernetes]
  api_server = "http://127.0.0.1:${String(providerPort)}"
  namespace = "default"
  service = "catalog"
  port = "http"
  token = "${marker}"
  ${authoritativeEmpty ? "authoritative_empty = true" : ""}`;
      const config = (refresh = "4s", providerAllowed = true) => `
[global]
config_authority = "${authority}"
[admin]
enabled = true
listen = "127.0.0.1:${String(adminPort)}"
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
name = "fixture-restricted"
role = "fixture_status"
token = "${restrictedToken}"
[observability.access_log]
enabled = false
[observability.metrics]
route_label = false
[observability.tracing]
enabled = false
[egress]
enabled = true
allow = ["${providerAllowed ? "127.0.0.1" : "127.0.0.2"}"]
[[servers]]
listen = "127.0.0.1:${String(servingPort)}"
[[servers.locations]]
match = { type = "exact", path = "/" }
proxy_pass = "http://catalog"
[[servers.locations]]
match = { type = "exact", path = "/static" }
proxy_pass = "http://control"
[[upstreams]]
name = "catalog"
${provider === "lean" || authoritativeEmpty ? `servers = ["${addresses[0]}:${String(originAPort)}"]` : ""}
${provider === "dns" ? `[upstreams.resilience]
max_fails = 1
fail_timeout = "5s"
circuit_half_open_probes = 1
circuit_on = ["http_503"]` : ""}
[upstreams.health_check]
enabled = true
type = "http"
path = "/healthz"
interval = "200ms"
timeout = "150ms"
healthy_threshold = 1
unhealthy_threshold = 1
${provider === "lean" ? "" : `[upstreams.discovery]
type = "${provider}"
refresh = "${refresh}"
${source}`}
[[upstreams]]
name = "control"
servers = ["${addresses[1]}:${String(originAPort)}"]
`;
      await writeFile(configPath, config(), { mode: 0o600 });
      await setMode(authoritativeEmpty ? "empty" : "failed");
      const record = (chunk: Buffer) => { output = (output + chunk.toString()).slice(-32_768); };
      if (dns) {
        await writeFile(providerLog, "");
        dnsChild = spawn(dnsBinary, ["-listen", "127.0.0.1:0", "-name", name, "-srv-port", String(originAPort), "-state", providerState, "-log", providerLog], { cwd: root });
        dnsChild.stderr?.on("data", record);
        const address = await Promise.race([
          once(dnsChild.stdout!, "data").then(([data]: [Buffer]) => data.toString().trim()),
          once(dnsChild, "exit").then(() => { throw new Error(`DNS fixture exited: ${output}`); }),
        ]);
        expect(address).toMatch(/^127\.0\.0\.1:[0-9]+$/);
        env.JUL_DISCOVERY_RESOLVER_ADDR = address;
      }
      await Promise.all([close(adminPortHolder), close(servingPortHolder)]);
      const start = () => {
        const child = spawn(jul, ["serve", "-config", configPath], { cwd: root, env });
        child.stdout?.on("data", record);
        child.stderr?.on("data", record);
        return child;
      };
      julChild = start();
      api = await request.newContext({ baseURL: adminURL, extraHTTPHeaders: { Authorization: `Bearer ${token}` } });
      restricted = await request.newContext({ baseURL: adminURL, extraHTTPHeaders: { Authorization: `Bearer ${restrictedToken}` } });
      const client = api;
      const waitForAdmin = () => expect.poll(async () => {
        if (julChild?.exitCode !== null || julChild.signalCode !== null) {
          throw new Error(`jul exited: ${output.replaceAll(marker, "[redacted]").replaceAll(token, "[redacted]").replaceAll(restrictedToken, "[redacted]")}`);
        }
        try {
          return (await client.get("/healthz", { timeout: 500 })).status();
        } catch {
          return 0;
        }
      }, { timeout: 25_000 }).toBe(200);
      await waitForAdmin();
      const read = async (pool: string, ctx = client) => {
        const response = await ctx.post(endpoint, { data: { question: "discovery", pool }, timeout: 2000 });
        const raw = await response.text();
        expect(response.status()).toBe(200);
        for (const secret of [marker, name, ...addresses]) expect(raw).not.toContain(secret);
        return DiagnosisSchema.parse(JSON.parse(raw));
      };
      const countProviderCalls = async () => dns
        ? (await readFile(providerLog, "utf8")).split("\n").filter((l) => l && !l.endsWith(" node")).length
        : providerCalls;
      const traffic = async (backend?: string) => {
        const response = await client.get(servingURL, { timeout: 3000 });
        if (backend) {
          expect(response.status()).toBe(200);
          expect(await response.text()).toBe(backend);
        } else {
          expect([502, 503]).toContain(response.status());
        }
      };
      await page.addInitScript((value) => sessionStorage.setItem("jul_admin_token", value), token);
      await page.goto(`${adminURL}/operations/diagnose`);
      await selectDiagnostic(page, "discovery");
      await expect(page.getByLabel("Request ID (X-Request-ID)")).toHaveCount(0);
      const parity = async (pool: string, code: string, check?: (d: Diagnosis) => void | Promise<void>) => {
        await page.getByRole("textbox", { name: "Upstream pool", exact: true }).fill(pool);
        await expect(async () => {
          const before = await countProviderCalls();
          const native = await read(pool);
          expect(native).toMatchObject({ code, scope: { question: "discovery", pool, pool_scheme: "http" }, provenance: { provider: "not_used" } });
          expect(native.scope.request_id).toBeUndefined();
          await check?.(native);
          const args = ["diagnose", "--question", "discovery", "--pool", pool, "--endpoint", adminURL];
          const stdout = execFileSync(cli, [...args, "--json"], {
            cwd: root, env: { ...env, JUL_TOKEN: token }, timeout: 5000, encoding: "utf8",
          });
          expect(stdout).not.toContain(marker);
          const terminal = DiagnosisSchema.parse((JSON.parse(stdout) as { diagnosis: unknown }).diagnosis);
          expect(stable(terminal)).toEqual(stable(native));
          const [response] = await Promise.all([
            page.waitForResponse((r) => r.url().endsWith(endpoint)),
            page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter"),
          ]);
          expect(stable(DiagnosisSchema.parse(await response.json()))).toEqual(stable(native));
          const finding = page.getByRole("article", { name: "Diagnosis finding" });
          await expect(finding).toContainText(code);
          await expect(finding).not.toContainText(marker);
          if (native.discovery?.provider) {
            const evidence = finding.getByLabel("Pool discovery evidence");
            await expect(evidence).toContainText(native.discovery.provider);
            await expect(evidence).toContainText(`${String(native.discovery.membership?.total)} (`);
            const membership = native.discovery.membership;
            if (membership?.empty_installed_at) {
              await expect(evidence).toContainText("Authoritative empty membership installed at");
            }
            if (membership?.ordinary_eligible !== undefined) {
              await expect(evidence).toContainText(`${String(membership.ordinary_eligible)} ordinary eligible; ${String(membership.probe_eligible)} recovery probe eligible`);
            }
            if (membership?.probe_eligible) {
              await expect(evidence).toContainText("eligible for a recovery probe");
              const text = execFileSync(cli, args, {
                cwd: root, env: { ...env, JUL_TOKEN: token }, timeout: 5000, encoding: "utf8",
              });
              expect(text).toContain("Eligible: 0 ordinary, 1 recovery probe");
            }
            await expect(finding.getByRole("link", { name: "Open Overview" })).toHaveAttribute("href", "/");
            await expect(finding.getByLabel("Next check")).toContainText(`GET /api/upstreams/${pool}/resilience?scheme=http`);
          }
          expect(await countProviderCalls()).toBe(before);
        }).toPass({ timeout: 13_000 });
      };
      if (provider === "lean") {
        await parity("control", "discovery.static", (d) => {
          expect(d.discovery).toMatchObject({ provider: "static", consul_compiled: false, kubernetes_compiled: false });
          expect(d.discovery?.worker).toBeUndefined();
        });
        await parity("not-installed", "evidence.observation_unavailable", (d) => {
          expect(d.discovery).toMatchObject({ consul_compiled: false, kubernetes_compiled: false });
          expect(d.discovery?.membership).toBeUndefined();
        });
        return;
      }
      const state = (retained: boolean, total: number) => (d: Diagnosis) => {
        expect(d.discovery).toMatchObject({ provider, consul_compiled: true, kubernetes_compiled: true, membership: { retained, total } });
        if (total > 0 || !authoritativeEmpty) expect(d.discovery?.membership?.empty_installed_at).toBeUndefined();
      };
      const liveMembers = async (d: Diagnosis, address: string, ordinary = 1, probes = 0, backendState = "available") => {
        const handoff = d.next_check.jul?.find((c) => c.api.startsWith("GET /api/upstreams/"));
        if (!handoff) throw new Error("missing live membership check");
        expect(handoff).toMatchObject({ api: "GET /api/upstreams/catalog/resilience?scheme=http", permission: "status:read" });
        const result = await client.get(handoff.api.slice("GET ".length), { timeout: 2000 });
        expect(result.status()).toBe(200);
        const host = provider === "dns_srv" ? `${address.replaceAll(".", "-")}.${name}` : address;
        expect(await result.json()).toEqual([expect.objectContaining({
          name: "catalog", scheme: "http", eligible: ordinary, probe_eligible: probes,
          verdict: probes > 0 ? "recovering" : ordinary > 0 ? "healthy" : "down",
          backends: [expect.objectContaining({ address: `${host}:${String(originAPort)}`, state: backendState })],
        })]);
      };
      const installedEmpty = (retained: boolean) => (d: Diagnosis) => {
        state(retained, 0)(d);
        expect(d.discovery?.membership).toMatchObject({
          empty_installed_at: expect.any(String), ordinary_eligible: 0, probe_eligible: 0, samples: [],
        });
      };
      if (authoritativeEmpty) {
        await parity("catalog", "discovery.accepted_empty", installedEmpty(false));
        expect((await client.get(servingURL)).status()).toBe(503);
        await setMode("failed");
      }
      await parity("catalog", "discovery.refresh_failed", (d) => {
        if (authoritativeEmpty) installedEmpty(true)(d);
        else {
          state(false, 0)(d);
          expect(d.discovery?.accepted_at).toBeUndefined();
        }
      });
      await traffic();
      await setMode("a");
      await parity("catalog", "discovery.recovered", (d) => {
        state(false, 1)(d);
        expect(d.discovery?.recovered_at).toBeTruthy();
      });
      await traffic("origin-a");
      if (provider === "dns") {
        failOriginA = true;
        const tripped = await client.get(servingURL, { timeout: 3000 });
        expect(tripped.status()).toBe(503);
        expect(await tripped.text()).toBe("fixture circuit failure");
        failOriginA = false;
        const beforeProbe = originACalls;
        const eligibility = (ordinary: number, probes: number, circuit: string) => async (d: Diagnosis) => {
          expect(d.discovery?.membership).toMatchObject({
            ordinary_eligible: ordinary, probe_eligible: probes, eligible: ordinary + probes,
            samples: [{ circuit, eligible: ordinary + probes > 0 }],
          });
          await liveMembers(d, addresses[0], ordinary, probes, circuit);
        };
        await parity("catalog", "discovery.recovered", eligibility(0, 1, "circuit_half_open"));
        expect(originACalls).toBe(beforeProbe);
        const { promise, resolve: releaseProbe } = Promise.withResolvers<void>();
        heldProbe = promise;
        const probe = client.get(servingURL, { timeout: 9000 }).then(
          (response) => ({ response }), (error: unknown) => ({ error }),
        );
        try {
          await expect.poll(() => originACalls).toBe(beforeProbe + 1);
          await parity("catalog", "discovery.recovered", eligibility(0, 0, "circuit_half_open"));
          expect((await client.get(servingURL, { timeout: 2500 })).status()).toBe(503);
          expect(originACalls).toBe(beforeProbe + 1);
        } finally {
          heldProbe = undefined;
          releaseProbe();
        }
        const admitted = await probe;
        if ("error" in admitted) throw admitted.error;
        expect(admitted.response.status()).toBe(200);
        expect(await admitted.response.text()).toBe("origin-a");
        await parity("catalog", "discovery.recovered", eligibility(1, 0, "available"));
        await traffic("origin-a");
      }
      await parity("catalog", "discovery.recovered", async (d) => {
        expect(d.discovery?.accepted_membership_changed).toBe(false);
        expect(d.discovery?.membership?.eligible).toBe(1);
        await liveMembers(d, addresses[0]);
      });
      const wrongScheme = await client.get("/api/upstreams/catalog/resilience?scheme=https");
      expect(wrongScheme.status()).toBe(404);
      expect((await restricted.get("/api/upstreams/catalog/resilience?scheme=http")).status()).toBe(200);
      if (authoritativeEmpty) {
        const beforeWithdrawal = await read("catalog");
        const sameWorker = (d: Diagnosis) => {
          expect(d.discovery?.worker).toBe(beforeWithdrawal.discovery?.worker);
          expect(d.discovery?.activation_id).toBe(beforeWithdrawal.discovery?.activation_id);
        };
        await setMode("pagination-error");
        await parity("catalog", "discovery.refresh_failed", async (d) => {
          state(true, 1)(d);
          await liveMembers(d, addresses[0]);
        });
        const { promise, resolve: release } = Promise.withResolvers<void>();
        heldProbe = promise;
        const before = originACalls;
        const inFlight = client.get(servingURL, { timeout: 25_000 }).then(
          (response) => ({ response }), (error: unknown) => ({ error }),
        );
        try {
          await expect.poll(() => originACalls).toBe(before + 1);
          await setMode("empty");
          await parity("catalog", "discovery.accepted_empty", (d) => {
            installedEmpty(false)(d);
            sameWorker(d);
            expect(d.discovery?.membership?.empty_installed_at).toBe(d.discovery?.accepted_at);
          });
          for (let i = 0; i < 3; i++) expect((await client.get(servingURL)).status()).toBe(503);
          expect(originACalls).toBe(before + 1);
        } finally {
          heldProbe = undefined;
          release();
        }
        const admitted = await inFlight;
        if ("error" in admitted) throw admitted.error;
        expect(admitted.response.status()).toBe(200);
        expect(await admitted.response.text()).toBe("origin-a");
        const direct = await client.get(`http://${addresses[0]}:${String(originAPort)}`);
        expect(direct.status()).toBe(200);
        expect(await direct.text()).toBe("origin-a");
        const text = execFileSync(cli, ["diagnose", "--question", "discovery", "--pool", "catalog", "--endpoint", adminURL], {
          cwd: root, env: { ...env, JUL_TOKEN: token }, timeout: 5000, encoding: "utf8",
        });
        expect(text).toContain("Members: 0");
        expect(text).toContain("Authoritative empty membership installed at");
        const metrics = await client.get("/metrics");
        expect(metrics.status()).toBe(200);
        expect(await metrics.text()).toMatch(/^jul_discovery_installed_empty\{pool="catalog"\} 1$/m);
        expect(await metrics.text()).toMatch(/^jul_upstream_backends\{pool="catalog"\} 0$/m);
        expect(await metrics.text()).toMatch(/^jul_upstream_backends_healthy\{pool="catalog"\} 0$/m);
        const live = await client.get("/api/upstreams/catalog/resilience?scheme=http");
        expect(live.status()).toBe(200);
        expect(await live.json()).toEqual([expect.objectContaining({ name: "catalog", eligible: 0, backends: null })]);
        const withdrawal = await read("catalog");
        expect(withdrawal.discovery?.recovered_at).toBeTruthy();
        await setMode("a");
        await parity("catalog", "discovery.recovered", async (d) => {
          state(false, 1)(d);
          sameWorker(d);
          expect(d.discovery?.recovered_at).toBe(withdrawal.discovery?.recovered_at);
          await liveMembers(d, addresses[0]);
        });
        await traffic("origin-a");
        expect(await (await client.get("/metrics")).text()).toMatch(/^jul_discovery_installed_empty\{pool="catalog"\} 0$/m);
        await setMode("empty");
        await parity("catalog", "discovery.accepted_empty", installedEmpty(false));
        await setMode("permission-denied");
        await parity("catalog", "discovery.permission_denied", (d) => {
          installedEmpty(true)(d);
          expect(d.discovery?.membership?.empty_installed_at).toBe(d.discovery?.accepted_at);
        });
        expect((await client.get(servingURL)).status()).toBe(503);
      } else {
        await setMode("empty");
        await parity("catalog", "discovery.refresh_empty", state(true, 1));
        await traffic("origin-a");
      }
      await setMode("failed");
      await parity("catalog", "discovery.refresh_failed", async (d) => {
        if (authoritativeEmpty) installedEmpty(true)(d);
        else {
          state(true, 1)(d);
          await liveMembers(d, addresses[0]);
        }
      });
      if (!authoritativeEmpty) {
        await traffic("origin-a");
        healthA = false;
        await parity("catalog", "discovery.refresh_failed", (d) => {
          state(true, 1)(d);
          expect(d.discovery?.membership).toMatchObject({ eligible: 0, samples: [{ active: "unhealthy", eligible: false }] });
        });
      }
      await traffic();
      await setMode("b");
      await parity("catalog", "discovery.recovered", async (d) => {
        state(false, 1)(d);
        expect(d.discovery?.accepted_membership_changed).toBe(true);
        await liveMembers(d, addresses[1]);
      });
      await traffic("origin-b");
      const text = execFileSync(cli, ["diagnose", "--question", "discovery", "--pool", "catalog", "--endpoint", adminURL], {
        cwd: root, env: { ...env, JUL_TOKEN: token }, timeout: 5000, encoding: "utf8",
      });
      expect(text).toContain("Serving pool: catalog (http)");
      expect(text).toContain("Recovered at");
      expect(text).toContain("GET /api/upstreams/catalog/resilience?scheme=http");
      expect(text).not.toContain(marker);
      await parity("control", "discovery.static");
      await parity("not-installed", "evidence.observation_unavailable");
      for (const pool of ["catalog", "not-installed"]) {
        const denied = await read(pool, restricted);
        expect(denied.code).toBe("evidence.permission_denied");
        expect(denied.discovery).toBeUndefined();
        expect(denied.provenance.evidence_reads).toBe(0);
        expect(denied.next_check.jul ?? []).not.toContainEqual(expect.objectContaining({
          api: expect.stringContaining("/resilience"),
        }));
      }
      const previous = await read("catalog");
      if (authority === "file_owned") {
        await writeFile(`${configPath}.next`, config("5s"), { mode: 0o600 });
        await rename(`${configPath}.next`, configPath);
        expect(julChild.kill("SIGHUP")).toBe(true);
      } else {
        await stop(julChild);
        julChild = start();
        await waitForAdmin();
      }
      await parity("catalog", "discovery.accepted", (d) => {
        state(false, 1)(d);
        expect(d.discovery?.accepted_at).not.toBe(previous.discovery?.accepted_at);
        expect(d.discovery?.recovered_at).toBeUndefined();
        if (authority === "file_owned") {
          expect(d.target.boot_id).toBe(previous.target.boot_id);
          expect(d.discovery?.activation_id).not.toBe(previous.discovery?.activation_id);
        } else {
          expect(d.target.boot_id).not.toBe(previous.target.boot_id);
        }
      });
      await traffic("origin-b");
      if (provider === "consul") {
        const accepted = await read("catalog");
        await writeFile(`${configPath}.next`, config("5s", false), { mode: 0o600 });
        await rename(`${configPath}.next`, configPath);
        expect(julChild.kill("SIGHUP")).toBe(true);
        await parity("catalog", "discovery.egress_denied", (d) => {
          state(true, 1)(d);
          expect(d.discovery?.worker).not.toBe(accepted.discovery?.worker);
          expect(d.discovery?.egress_generation).toBeGreaterThan(accepted.discovery?.egress_generation ?? 0);
          expect(d.discovery?.membership?.source).toBe("previous_worker");
          expect(d.discovery?.accepted_at).toBeUndefined();
        });
        const blocked = await read("catalog");
        const calls = await countProviderCalls();
        await parity("catalog", "discovery.egress_denied", (d) => {
          expect(d.discovery?.worker).toBe(blocked.discovery?.worker);
          expect(d.discovery?.latest_finished_at).not.toBe(blocked.discovery?.latest_finished_at);
        });
        expect(await countProviderCalls()).toBe(calls);
        await traffic("origin-b");
      }
    } finally {
      await Promise.all([api?.dispose(), restricted?.dispose()]);
      await stop(julChild);
      await stop(dnsChild);
      await Promise.all([close(originA), close(originB), close(providerServer), close(adminPortHolder), close(servingPortHolder)]);
      await rm(dir, { recursive: true, force: true });
    }
  });
}
