const assert = require("node:assert/strict");
const { execFileSync, spawn } = require("node:child_process");
const { createHash, generateKeyPairSync, randomBytes, sign } = require("node:crypto");
const { once } = require("node:events");
const { mkdtemp, mkdir, readFile, rename, writeFile } = require("node:fs/promises");
const http = require("node:http");
const https = require("node:https");
const http2 = require("node:http2");
const path = require("node:path");
const { setTimeout: sleep } = require("node:timers/promises");

const binary = process.env.JUL_QUAL_BINARY;
const runtimeDir = process.env.JUL_QUAL_RUNTIME;
assert.ok(binary && runtimeDir);
const gatewayCPU = process.env.JUL_QUAL_GATEWAY_CPUS;
const clientCPU = process.env.JUL_QUAL_CLIENT_CPU;
const originCPU = process.env.JUL_QUAL_ORIGIN_CPU;
const signer = "https://prod-test.example/.well-known/http-message-signatures-directory";
const fixtureKey = generateKeyPairSync("ed25519");
const x = fixtureKey.publicKey.export({ format: "jwk" }).x;
const kid = createHash("sha256").update(JSON.stringify({ crv: "Ed25519", kty: "OKP", x })).digest("base64url");
const auth = "Basic " + Buffer.from("fixture-reader:disposable-loopback-password").toString("base64");
const adminToken = randomBytes(32).toString("hex");
const adminHeaders = { Authorization: "Bearer " + adminToken };
const ticks = Number(execFileSync("getconf", ["CLK_TCK"], { encoding: "utf8" }).trim());
const budgets = { legitimateSuccess: 0.999, p95ms: 25, p99ms: 75, cpuCores: 1.6, rssMiB: 160, rollbackMs: 5000 };
const warmup = 600;
const profile = [
  { label: "nominal", seconds: 30, rate: 600 },
  { label: "peak", seconds: 90, rate: 900 },
  { label: "recovery", seconds: 20, rate: 600 },
];
const modes = {
  disabled: { config: "", signed: true },
  observe: { config: "observe", signed: true },
};
const observedRoutes = new Set(["/read", "/account"]);
const policyName = "read_only_signatures";

function signedHeaders(url, method = "GET") {
  const created = Math.floor(Date.now() / 1000);
  const proof = '("@authority" "@method" "@request-target" "signature-agent";key="j");created='
    + created + ";expires=" + (created + 600) + ';keyid="' + kid + '";tag="web-bot-auth"';
  const base = [
    '"@authority": ' + url.host, '"@method": ' + method, '"@request-target": ' + url.pathname + url.search,
    '"signature-agent";key="j": "' + signer + '"', '"@signature-params": ' + proof,
  ].join("\n");
  return {
    "Signature-Agent": 'j="' + signer + '"', "Signature-Input": "j=" + proof,
    Signature: "j=:" + sign(null, Buffer.from(base), fixtureKey.privateKey).toString("base64") + ":",
  };
}

async function portFor(server) {
  await once(server.listen(0, "127.0.0.1"), "listening");
  return server.address().port;
}
async function ephemeralPort() {
  const s = http.createServer();
  const port = await portFor(s);
  await new Promise(resolve => s.close(resolve));
  return port;
}

function request(address, headers = {}, options = {}) {
  const transport = address.startsWith("https:") ? https : http;
  return new Promise((resolve, reject) => {
    const req = transport.request(address, {
      method: options.method ?? "GET", headers, ca: options.ca, agent: options.agent, timeout: 3500,
    }, res => {
      const body = [];
      res.on("data", chunk => body.push(chunk));
      res.on("end", () => resolve({
        code: res.statusCode, headers: res.headers, body: Buffer.concat(body).toString(), protocol: "h1",
      }));
      res.on("error", reject);
    });
    req.on("timeout", () => req.destroy(new Error("Fixture request timed out")));
    req.on("error", reject);
    req.end();
  });
}

function h2Request(session, pathname, headers) {
  return new Promise((resolve, reject) => {
    const stream = session.request({ ":method": "GET", ":path": pathname, ...headers });
    const body = [];
    let metadata = {};
    stream.on("response", headers => { metadata = headers; });
    stream.on("data", chunk => body.push(chunk));
    stream.on("end", () => resolve({
      code: metadata[":status"], headers: metadata, body: Buffer.concat(body).toString(), protocol: "h2",
    }));
    stream.on("error", reject);
    stream.setTimeout(3500, () => stream.destroy(new Error("Fixture stream timed out")));
    stream.end();
  });
}

async function eventually(fn, timeoutMs = 8000) {
  const deadline = performance.now() + timeoutMs;
  let error;
  do {
    try { return await fn(); } catch (reason) { error = reason; }
    await sleep(60);
  } while (performance.now() < deadline);
  throw error;
}

async function environment() {
  const directory = await mkdtemp(path.join(runtimeDir, "run."));
  const cert = path.join(directory, "tls.crt");
  const key = path.join(directory, "tls.key");
  execFileSync("openssl", [
    "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-sha256", "-nodes",
    "-days", "1", "-subj", "/CN=localhost", "-addext", "subjectAltName=IP:127.0.0.1,DNS:localhost",
    "-keyout", key, "-out", cert,
  ], { stdio: "ignore" });
  const publicDir = path.join(directory, "public");
  await mkdir(publicDir);
  await writeFile(path.join(publicDir, "static.txt"), "STATIC\n");
  return { directory, cert, key, publicDir, ca: await readFile(cert) };
}

async function setup(mode, env) {
  const target = spawn("taskset", ["-c", originCPU, process.execPath, path.join(__dirname, "origin.cjs")],
    { stdio: ["ignore", "ignore", "inherit", "ipc"] });
  const targetStopped = once(target, "exit");
  const [online] = await Promise.race([
    once(target, "message"), targetStopped.then(() => { throw new Error("Origin worker exited before ready"); }),
  ]);
  const targetPort = online.port;
  async function upstreamCount(resource) {
    const reply = once(target, "message");
    target.send({ type: "count", resource });
    return (await reply)[0].count;
  }
  const ingressPort = await ephemeralPort();
  const adminPort = await ephemeralPort();
  const base = "https://127.0.0.1:" + ingressPort;
  const admin = "http://127.0.0.1:" + adminPort;
  const unitDir = await mkdtemp(path.join(env.directory, "unit."));
  const cfgFile = path.join(unitDir, "server.toml");
  const versionKeyFile = path.join(unitDir, "version.key");
  const opt = { ca: env.ca, agent: new https.Agent({ ca: env.ca, keepAlive: true, maxSockets: 96 }) };
  let h2;
  let h2Error;
  let child;
  let stopEvent;
  let stderr = "";
  const quoted = JSON.stringify;
  const file = path.join(runtimeDir, "fixture-htpasswd");
  function config(active) {
    const pol = active ? ['agent_traffic = "' + policyName + '"'] : [];
    const location = name => [
      "[[servers.locations]]", 'match = { type = "exact", path = ' + quoted(name) + " }",
      "proxy_pass = " + quoted("http://127.0.0.1:" + targetPort),
    ];
    return [
      '[global]', 'config_authority = "file_owned"',
      '[admin]', 'enabled = true', 'console = true',
      'listen = "127.0.0.1:' + adminPort + '"', 'token = "${env:JUL_LAB_ADMIN_TOKEN}"',
      '[observability.access_log]', "enabled = false", '[cache]', 'enabled = true',
      'memory_max_size = "64mb"', 'default_ttl = "60s"',
      '[waf]', 'enabled = true', 'mode = "block"',
      "inline_rules = '''SecRule REQUEST_HEADERS:X-Qualification-Block \"@streq 1\" \"id:391001,phase:1,deny,status:403\"'''",
      ...(active ? [
        '[agent_traffic.' + policyName + ']', 'mode = "observe"',
        'forward_class = false', 'probe = false', 'decoy = false',
        '[[agent_traffic.' + policyName + '.signers]]',
        'directory = ' + quoted(signer), 'public_keys = ' + quoted([x]), 'refresh = false',
      ] : []),
      '[admission_policies.regular]', 'max_callers = 128',
      '[admission_policies.regular.classes.public]',
      'attempts = { rate = 3000, burst = 3600 }', 'per_caller_attempts = { rate = 2400, burst = 3000 }',
      'max_active = 256', 'max_active_per_caller = 192',
      '[admission_policies.shell_guard]', 'max_callers = 128',
      '[admission_policies.shell_guard.classes.public]',
      'attempts = { rate = 1, burst = 1 }', 'per_caller_attempts = { rate = 1, burst = 1 }',
      'max_active = 2', 'max_active_per_caller = 2',
      '[quota_policies.api]', 'mode = "enforce"', 'rate = 3000', 'burst = 4500', 'max_callers = 1024',
      '[quota_policies.api.classes.public]', 'shared = { rate = 1800, burst = 2500 }',
      'per_caller = { rate = 1500, burst = 2000 }',
      '[quota_policies.api.classes.account]', 'shared = { rate = 1000, burst = 1400 }',
      'per_caller = { rate = 700, burst = 1200 }',
      'principals = [{ method = "basic", domain = "lab-accounts", subject = "fixture-reader" }]',
      '[quota_policies.api.operations.pressure]', 'shared = { rate = 1, burst = 1 }',
      'per_caller = { rate = 1, burst = 1 }', 'max_in_flight = 2', 'max_in_flight_per_caller = 2',
      '[[servers]]', 'listen = "127.0.0.1:' + ingressPort + '"',
      '[servers.tls]', 'enabled = true', 'cert = ' + quoted(env.cert), 'key = ' + quoted(env.key),
      ...location("/catalog"), 'cache = true', 'admission_policy = "regular"', 'quota_policy = "api"',
      '[servers.locations.cors]', 'enabled = true', 'allowed_origins = ["https://client.example"]',
      'allowed_methods = ["GET"]', 'allowed_headers = ["Content-Type"]',
      ...location("/read"), ...pol, 'admission_policy = "regular"', 'quota_policy = "api"',
      ...location("/account"), ...pol, 'admission_policy = "regular"', 'quota_policy = "api"',
      '[servers.locations.auth]', 'quota_principal = { domain = "lab-accounts" }',
      '[servers.locations.auth.basic]', 'file = ' + quoted(file),
      ...location("/other"), 'admission_policy = "regular"', 'quota_policy = "api"',
      ...location("/guard"), 'admission_policy = "shell_guard"',
      ...location("/limit"), 'quota_policy = "api"', 'quota_operation = "pressure"',
      '[[servers.locations]]', 'match = { type = "exact", path = "/static.txt" }',
      'root = ' + quoted(env.publicDir),
    ].join("\n");
  }
  async function stop() {
    h2?.destroy();
    opt.agent.destroy();
    if (child?.exitCode === null) child.kill();
    if (stopEvent) await stopEvent;
    if (target.exitCode === null) target.kill();
    await targetStopped;
  }
  const exact = (pathname, headers, method) => request(base + pathname, headers, { ...opt, method });
  async function adminJSON(endpoint) {
    const r = await request(admin + endpoint, adminHeaders);
    assert.equal(r.code, 200);
    return JSON.parse(r.body);
  }

  try {
    await writeFile(cfgFile, config(mode), { mode: 0o600 });
    execFileSync(binary, ["version-key", "init", "--file", versionKeyFile], { stdio: "ignore" });
    child = spawn("taskset", ["-c", gatewayCPU, binary, "serve", "--config", cfgFile, "--effective-version-key-file", versionKeyFile], {
      env: { ...process.env, GOMAXPROCS: "2", JUL_LAB_ADMIN_TOKEN: adminToken },
      cwd: unitDir,
      stdio: ["ignore", "ignore", "pipe"],
    });
    stopEvent = once(child, "exit");
    child.stderr.on("data", chunk => { if (stderr.length < 8192) stderr += chunk; });
    await eventually(async () => assert.equal((await exact("/other")).code, 200)).catch(error => {
      error.message += "\n" + stderr;
      throw error;
    });
    h2 = http2.connect(base, { ca: env.ca });
    h2.on("error", e => { h2Error = e; });
    await once(h2, "connect");
    assert.equal(h2.alpnProtocol, "h2");
    return {
      upstreamCount, exact, base, stop, adminJSON, child,
      diagnostics: () => ({ stderr, exitCode: child.exitCode, ingressPort, adminPort }),
      metrics: () => request(admin + "/metrics", adminHeaders),
      h2: (pathname, headers) => {
        if (h2Error) throw h2Error;
        return h2Request(h2, pathname, headers);
      },
      async reconfigure(next) {
        const temp = cfgFile + ".new";
        await writeFile(temp, config(next), { mode: 0o600 });
        await rename(temp, cfgFile);
        child.kill("SIGHUP");
      },
    };
  } catch (error) {
    await stop();
    console.error("Reference listener setup failed", { mode, ingressPort, adminPort, stderr });
    throw error;
  }
}

async function smoke(lab, mode) {
  const { exact, base, upstreamCount } = lab;
  const signed = pathname => signedHeaders(new URL(pathname, base));
  const classExpected = "";
  const signedResponse = await exact("/read", signed("/read"));
  assert.equal(signedResponse.code, 200);
  assert.equal(signedResponse.body, "/read|" + classExpected + "\n");
  const head = await exact("/read", signedHeaders(new URL("/read", base), "HEAD"), "HEAD");
  assert.equal(head.code, 200);
  assert.equal(head.body, "");
  if (mode) {
    assert.equal((await exact("/read", { "X-Jul-Client-Class": "verified_agent" })).body,
      "/read|\n");
    assert.equal((await exact("/other", { "X-Jul-Client-Class": "verified_agent" })).body, "/other|\n");
  }
  const accountBefore = await upstreamCount("/account");
  assert.equal((await exact("/account", signed("/account"))).code, 401);
  assert.equal(await upstreamCount("/account"), accountBefore);
  assert.equal((await exact("/account", { ...signed("/account"), Authorization: auth })).body,
    "/account|" + classExpected + "\n");
  assert.equal((await exact("/static.txt", signed("/static.txt"))).body, "STATIC\n");
  const wafBefore = await upstreamCount("/read");
  assert.equal((await exact("/read", { ...signed("/read"), "X-Qualification-Block": "1" })).code, 403);
  assert.equal(await upstreamCount("/read"), wafBefore);
  for (const route of ["/guard", "/limit"]) {
    assert.equal((await exact(route)).code, 200);
    assert.equal((await exact(route, signed(route))).code, 429);
    assert.equal(await upstreamCount(route), 1);
  }
  const preflight = await exact("/catalog", {
    origin: "https://client.example", "access-control-request-method": "GET",
  }, "OPTIONS");
  assert.ok([200, 204].includes(preflight.code));
  assert.equal(preflight.headers["access-control-allow-origin"], "https://client.example");
  assert.equal((await exact("/catalog?probe=1")).headers["x-cache"], "MISS");
  assert.equal((await exact("/catalog?probe=1", signed("/catalog?probe=1"))).headers["x-cache"], "HIT");

  const snapshot = await lab.adminJSON("/api/stats");
  const count = evaluatedVerifications(snapshot);
  if (mode) {
    const controls = await lab.adminJSON("/api/traffic-controls");
    const policy = controls.agent_traffic.find(item => item.name === policyName);
    assert.equal(policy.mode, "observe");
    assert.equal(policy.routes, observedRoutes.size);
    assert.ok(count.verified > 0 && count.unsigned > 0);
    const before = (await lab.adminJSON("/api/stats")).agentTraffic;
    for (const route of ["/catalog", "/other", "/static.txt"]) {
      assert.equal((await exact(route, signed(route))).code, 200);
    }
    assert.deepEqual(evaluatedVerifications({ agentTraffic: before }), evaluatedVerifications(await lab.adminJSON("/api/stats")));
  } else {
    assert.equal(count.total, 0);
  }
  return count;
}

async function proc(pid) {
  const stat = await readFile("/proc/" + pid + "/stat", "utf8");
  const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" ");
  const status = await readFile("/proc/" + pid + "/status", "utf8");
  return { cpuTicks: Number(fields[11]) + Number(fields[12]),
    rssMiB: Number(/^VmHWM:\s+(\d+)/m.exec(status)[1]) / 1024 };
}
function goAllocatedBytes(response) {
  assert.equal(response.code, 200);
  const stat = /^go_memstats_alloc_bytes_total ([\d.eE+\-]+)$/m.exec(response.body);
  return stat ? Number(stat[1]) : null;
}
function percentile(samples, ratio) {
  const sorted = [...samples].sort((a, b) => a - b);
  return sorted.length ? +sorted[Math.ceil(ratio * sorted.length) - 1].toFixed(2) : null;
}

function loadDriver(lab, variant) {
  const cases = Array.from({ length: 320 }, (_, index) => {
    const weight = index % 20;
    const route = weight < 11 ? "/catalog" : weight < 16 ? "/read" : weight < 19 ? "/account" : "/other";
    const pathname = route === "/catalog" ? route + "?page=" + (index % 32) : route;
    const signed = variant.signed && (index + Math.floor(index / 10)) % 10 === 0;
    const headers = signed ? signedHeaders(new URL(pathname, lab.base)) : {};
    if (route === "/account") headers.Authorization = auth;
    const expectedBody = route === "/catalog" ? "catalog\n" : route + "|\n";
    return { pathname, headers, route, expectedBody, signed, protocol: index % 2 ? "h1" : "h2" };
  });
  async function verify(index) {
    const item = cases[index % cases.length];
    const response = item.protocol === "h1"
      ? await lab.exact(item.pathname, item.headers)
      : await lab.h2(item.pathname, item.headers);
    if (response.code !== 200 || response.body !== item.expectedBody)
      throw new Error(item.route + " " + item.protocol + " expected successful unchanged response and class; status="
        + response.code + " body=" + JSON.stringify(response.body.slice(0, 100)));
    return {
      protocol: item.protocol, hit: response.headers["x-cache"] === "HIT",
      signed: item.signed, attached: observedRoutes.has(item.route),
    };
  }
  return verify;
}

async function measure(lab, variant, name, phasesToRun = profile, rollbackAtPeak = null) {
  const verified = loadDriver(lab, variant);
  for (let i = 0; i < warmup; i += 24) {
    await Promise.all(Array.from({ length: Math.min(24, warmup - i) }, (_, j) => verified(i + j)));
  }
  const alloc0 = goAllocatedBytes(await lab.metrics());
  const before = await lab.adminJSON("/api/stats");
  const p0 = await proc(lab.child.pid);
  const started = performance.now();
  const slots = new Set();
  const phases = {};
  let offset = 0;
  let ordinal = 0;
  let error;
  let restoration;
  for (const phase of phasesToRun) {
    const latency = [];
    const result = phases[phase.label] = { offered: 0, completed: 0, missed: 0, failed: 0, hits: 0, signed: 0, attached: 0, attachedSigned: 0, h1: 0, h2: 0, latency, scheduleLag: [], dispatchedLatency: [] };
    const burst = phase.rate / 100;
    const windows = Array.from({ length: Math.ceil(phase.seconds / 10) }, () => ({ offered: 0, completed: 0, latency: [] }));
    for (let tick = 0; tick < phase.seconds * 100; tick++) {
      const window = windows[Math.floor(tick / 1000)];
      if (rollbackAtPeak && tick === 400) {
        restoration = rollbackAtPeak().then(result => ({ result }), failure => ({ failure }));
      }
      const scheduled = started + offset + tick * 10;
      const delay = scheduled - performance.now();
      if (delay > 0) await sleep(delay);
      for (let k = 0; k < burst; k++) {
        const index = ordinal++;
        result.offered++;
        window.offered++;
        if (slots.size >= 128 || performance.now() - scheduled > 25) {
          result.missed++;
          continue;
        }
        let pending;
        const dispatched = performance.now();
        pending = verified(index).then(verdict => {
          result.completed++;
          result.hits += Number(verdict.hit);
          result[verdict.protocol]++;
          result.signed += Number(verdict.signed);
          result.attached += Number(verdict.attached);
          result.attachedSigned += Number(verdict.attached && verdict.signed);
          const completedAt = performance.now();
          latency.push(completedAt - scheduled);
          window.completed++;
          window.latency.push(completedAt - scheduled);
          result.scheduleLag.push(Math.max(0, dispatched - scheduled));
          result.dispatchedLatency.push(completedAt - dispatched);
        }).catch(e => {
          result.failed++;
          error ??= e.message;
        }).finally(() => slots.delete(pending));
        slots.add(pending);
      }
    }
    result.windows = windows;
    offset += phase.seconds * 1000;
  }
  await Promise.all(slots);
  const restored = restoration ? await restoration : null;
  if (restored?.failure) throw restored.failure;
  const elapsedSec = (performance.now() - started) / 1000;
  const p1 = await proc(lab.child.pid);
  const cpu = +((p1.cpuTicks - p0.cpuTicks) / ticks / elapsedSec).toFixed(3);
  const alloc1 = goAllocatedBytes(await lab.metrics());
  const after = await lab.adminJSON("/api/stats");
  const priorCounts = evaluatedVerifications(before);
  const finalCounts = evaluatedVerifications(after);
  const completed = Object.values(phases).reduce((sum, p) => sum + p.completed, 0);
  const attached = Object.values(phases).reduce((sum, p) => sum + p.attached, 0);
  const attachedSigned = Object.values(phases).reduce((sum, p) => sum + p.attachedSigned, 0);
  const counts = { verified: finalCounts.verified - priorCounts.verified, unsigned: finalCounts.unsigned - priorCounts.unsigned,
    total: finalCounts.total - priorCounts.total };
  const rollbackCountsValid = counts.verified > 0 && counts.unsigned > 0 &&
    counts.total === counts.verified + counts.unsigned && counts.total < attached;
  const metricsReconcile = variant.config
    ? counts.verified === attachedSigned && counts.unsigned === attached - attachedSigned && counts.total === attached
    : counts.total === 0;
  for (const phase of Object.values(phases)) {
    phase.windows = phase.windows.map(window => ({ offered: window.offered, completed: window.completed,
      p95ms: percentile(window.latency, .95), p99ms: percentile(window.latency, .99) }));
    phase.p95ms = percentile(phase.latency, .95);
    phase.p99ms = percentile(phase.latency, .99);
    phase.scheduleP99ms = percentile(phase.scheduleLag, .99);
    phase.dispatchedP99ms = percentile(phase.dispatchedLatency, .99);
    delete phase.latency;
    delete phase.scheduleLag;
    delete phase.dispatchedLatency;
  }
  const sampleWithin = p => p.completed / p.offered >= budgets.legitimateSuccess &&
    p.p95ms !== null && p.p95ms <= budgets.p95ms && p.p99ms <= budgets.p99ms;
  const within = Object.values(phases).every(p => sampleWithin(p) && p.windows.every(sampleWithin) &&
    p.failed === 0 && p.h1 > 0 && p.h2 > 0 && p.hits > 0) && cpu <= budgets.cpuCores && p1.rssMiB <= budgets.rssMiB &&
    (rollbackAtPeak ? rollbackCountsValid && restored?.result.milliseconds <= budgets.rollbackMs : metricsReconcile);
  return {
    kind: rollbackAtPeak ? "peak-rollback" : "load", mode: name, phases,
    ...(restored ? { restored: restored.result } : {}),
    cpuCores: cpu, rssMiB: +p1.rssMiB.toFixed(1), elapsedSec: +elapsedSec.toFixed(2),
    allocatedBytesPerCompleted: alloc0 === null || alloc1 === null ? null : Math.round((alloc1 - alloc0) / completed),
    counts, ...(rollbackAtPeak ? { rollbackCountsValid } : { metricsReconcile }),
    ...(error ? { admissionDelta: reasonDelta(before.admissionDecisions, after.admissionDecisions),
      quotaDelta: reasonDelta(before.quotaDecisions, after.quotaDecisions) } : {}),
    within, ...(error ? { error } : {}),
  };
}

function evaluatedVerifications(snapshot) {
  const output = { verified: 0, unsigned: 0, total: 0 };
  for (const row of snapshot.agentTraffic ?? []) {
    if (row.action !== "evaluated") continue;
    output.total += row.count;
    if (row.verification === "verified" || row.verification === "unsigned") {
      output[row.verification] += row.count;
    }
  }
  return output;
}

function reasonDelta(before, after) {
  const output = {};
  for (const [policy, counts] of Object.entries(after ?? {})) {
    for (const [reason, value] of Object.entries(counts)) {
      const change = value - (before?.[policy]?.[reason] ?? 0);
      if (change) output[policy + "/" + reason] = change;
    }
  }
  return output;
}

async function rollback(env) {
  const lab = await setup("", env);
  try {
    const configVersion = () => lab.adminJSON("/api/v1/config").then(v => v.serving_version);
    const before = await configVersion();
    await lab.reconfigure("observe");
    const applied = await eventually(async () => {
      const version = await configVersion();
      assert.notEqual(version, before);
      return version;
    }, budgets.rollbackMs);
    await smoke(lab, "observe");

    const result = await measure(lab, modes.observe, "restore-disabled", [{ label: "peak", seconds: 10, rate: 900 }], async () => {
      const started = performance.now();
      await lab.reconfigure("");
      await eventually(async () => assert.equal(await configVersion(), before), budgets.rollbackMs);
      return { changedVersion: applied !== before, priorVersionRestored: true, milliseconds: +(performance.now() - started).toFixed(1) };
    });
    const read = new URL("/read", lab.base);
    const signed = signedHeaders(read);
    const counters = evaluatedVerifications(await lab.adminJSON("/api/stats"));
    assert.ok(counters.verified > 0);
    assert.equal((await lab.h2("/read", signed)).body, "/read|\n");
    assert.equal((await lab.exact("/read", signed)).body, "/read|\n");
    assert.deepEqual(evaluatedVerifications(await lab.adminJSON("/api/stats")), counters);
    result.restored.verifierStoppedCounting = true;
    return result;
  } finally { await lab.stop(); }
}

async function main() {
  const env = await environment();
  console.log(JSON.stringify({ kind: "scope", head: "1804d66", cpuLimit: "GOMAXPROCS=2",
    cpuAffinity: { gateway: gatewayCPU, client: clientCPU, origin: originCPU }, node: process.version,
    policyName, routes: [...observedRoutes], profile, budgets, maximumScheduleLagMs: 25, windowSeconds: 10 }));
  const preflight = process.argv.includes("--preflight");
  let passed = true;
  for (const [name, variant] of Object.entries(modes)) {
    const lab = await setup(variant.config, env);
    try {
      const verdicts = await smoke(lab, variant.config);
      if (preflight) {
        console.log(JSON.stringify({ kind: "preflight", mode: name, verdicts }));
      } else {
        const result = await measure(lab, variant, name);
        console.log(JSON.stringify(result));
        passed &&= result.within;
      }
    } finally { await lab.stop(); }
  }
  const restored = await rollback(env);
  console.log(JSON.stringify(restored));
  if (!preflight) passed &&= restored.within;
  if (!passed) process.exitCode = 1;
}
main().catch(error => { console.error(error); process.exitCode = 1; });
