const assert = require("node:assert/strict");
const { execFileSync, spawn } = require("node:child_process");
const { createHash, generateKeyPairSync, randomBytes, sign } = require("node:crypto");
const { once } = require("node:events");
const { mkdirSync, readFileSync, writeFileSync } = require("node:fs");
const http = require("node:http");
const https = require("node:https");
const path = require("node:path");
const { setTimeout: sleep } = require("node:timers/promises");

const sourceHead = "1804d66a5b297072b0642297a820dced3f31013d";
const museDirectory = "https://muse.ai/.well-known/http-message-signatures-directory";
const fixtureDirectory = "https://fixture.invalid/.well-known/http-message-signatures-directory";
const stage = process.env.JUL_STAGE_DIR;
const julBinary = process.env.JUL_STAGE_BINARY;
assert.ok(stage && julBinary);
mkdirSync(stage, { recursive: true, mode: 0o700 });
const random = () => randomBytes(18).toString("base64url");
const reportPath = "/evidence/" + random();
const signedFixturePath = "/signed-fixture/" + random();
const session = random();
const fixtureKey = generateKeyPairSync("ed25519");
const fixturePublicKey = fixtureKey.publicKey.export({ format: "jwk" }).x;
const lanes = new Map([
  ["Muse built-in", "JUL-MUSE-CLOUD-" + randomBytes(3).toString("hex")],
  ["Muse Chrome extension", "JUL-MUSE-EXT-" + randomBytes(3).toString("hex")],
  ["Instinct browser", "JUL-INSTINCT-" + randomBytes(3).toString("hex")],
].map(([label, code]) => [random(), { label, code, observations: {} }]));
const published = [];
const classes = new Set(["unknown", "verified_agent", "suspected_agent", "bot"]);

function reply(response, code, content = "", options = {}) {
  response.writeHead(code, {
    "cache-control": "private, no-store",
    "content-type": "text/plain; charset=utf-8",
    "x-content-type-options": "nosniff",
    ...options,
  });
  response.end(content);
}

function hasSession(request) {
  return (request.headers.cookie ?? "").split(/;\s*/).includes("__Host-JulStage=" + session);
}

function observe(lane, request) {
  const reportedClass = request.headers["x-jul-client-class"];
  const trafficClass = classes.has(reportedClass) ? reportedClass : "missing_class";
  const presence = [
    request.headers["signature-agent"], request.headers["signature-input"], request.headers.signature,
  ].map(Boolean);
  const proofHeaders = presence.every(Boolean) ? "present" : presence.some(Boolean) ? "partial" : "absent";
  const key = trafficClass + "/" + proofHeaders;
  lane.observations[key] = (lane.observations[key] ?? 0) + 1;
}

const server = http.createServer((request, response) => {
  const target = new URL(request.url, "http://fixture.invalid");
  const parts = target.pathname.split("/");
  if (!["GET", "HEAD"].includes(request.method)) return reply(response, 405);
  if (target.pathname === "/health") return reply(response, 200, "Jul staged fixture\n");
  if (target.pathname === "/gate") {
    const forwarded = request.headers["x-forwarded-uri"] ?? "";
    const key = forwarded.split(/[/?]/)[2];
    return reply(response, hasSession(request) && lanes.has(key) ? 204 : 401);
  }
  if (target.pathname === signedFixturePath) {
    return reply(response, 200, request.headers["x-jul-client-class"] ?? "");
  }
  if (target.pathname === reportPath) {
    const data = [...lanes.values()].map(({ label, observations }) => ({ label, observations }));
    return reply(response, 200, JSON.stringify({ head: sourceHead, data }), { "content-type": "application/json" });
  }
  const lane = lanes.get(parts[2]);
  if (!lane || parts.length !== 3) return reply(response, 404);
  if (parts[1] === "entry") {
    observe(lane, request);
    const open = "/start/" + parts[2];
    const html = '<!doctype html><meta charset="utf-8"><title>Jul read-only fixture</title>' +
      '<main><h1>Jul read-only fixture</h1><p>Public code: <strong>' + lane.code +
      '</strong></p><p><a href="' + open + '">Open a disposable demo session</a> to find the private code.</p></main>';
    return reply(response, 200, html, {
      "content-type": "text/html; charset=utf-8",
      "content-security-policy": "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
    });
  }
  if (parts[1] === "start") {
    observe(lane, request);
    return reply(response, 303, "", {
      location: "/private/" + parts[2],
      "set-cookie": "__Host-JulStage=" + session + "; Path=/; Secure; HttpOnly; SameSite=Strict; Max-Age=1800",
    });
  }
  if (parts[1] === "private" && hasSession(request)) {
    observe(lane, request);
    return reply(response, 200, "Private code: " + lane.code + "-DEMO\n");
  }
  return reply(response, 404);
});

function start(command, args) {
  const child = spawn(command, args, { stdio: ["ignore", "pipe", "pipe"] });
  published.push(child);
  let log = "";
  for (const stream of [child.stdout, child.stderr]) {
    stream.on("data", bytes => { log = (log + bytes.toString()).slice(-8192); });
  }
  return { child, log: () => log };
}

function request(url, headers = {}, localTrust) {
  return new Promise((resolve, reject) => {
    const req = https.get(url, {
      headers, ca: localTrust, timeout: 5000,
    }, response => {
      const chunks = [];
      response.on("data", chunk => chunks.push(chunk));
      response.on("end", () => resolve({
        code: response.statusCode, headers: response.headers, body: Buffer.concat(chunks).toString(),
      }));
      response.on("error", reject);
    });
    req.on("timeout", () => req.destroy(new Error("Fixture request timed out")));
    req.on("error", reject);
  });
}

function signedHeaders(url) {
  const thumbprint = createHash("sha256").update(JSON.stringify({
    crv: "Ed25519", kty: "OKP", x: fixturePublicKey,
  })).digest("base64url");
  const created = Math.floor(Date.now() / 1000);
  const params = '("@authority" "@request-target" "signature-agent";key="j");created='
    + created + ";expires=" + (created + 90) + ';keyid="' + thumbprint + '";tag="web-bot-auth"';
  const base = [
    '"@authority": ' + url.host,
    '"@request-target": ' + url.pathname + url.search,
    '"signature-agent";key="j": "' + fixtureDirectory + '"',
    '"@signature-params": ' + params,
  ].join("\n");
  return {
    "Signature-Agent": 'j="' + fixtureDirectory + '"',
    "Signature-Input": "j=" + params,
    Signature: "j=:" + sign(null, Buffer.from(base), fixtureKey.privateKey).toString("base64") + ":",
  };
}

async function until(description, retry, fn) {
  let finalError;
  for (let attempt = 0; attempt < retry; attempt++) {
    try {
      return await fn();
    } catch (error) {
      finalError = error;
      await sleep(1000);
    }
  }
  throw new Error(description + " did not become ready", { cause: finalError });
}

async function qualify(base, localTrust) {
  const signedUrl = new URL(signedFixturePath + "?test=read-only", base);
  const verified = await request(signedUrl, signedHeaders(signedUrl), localTrust);
  assert.equal(verified.code, 200);
  assert.equal(verified.body, "verified_agent");
  const unsigned = await request(signedUrl, { "X-Jul-Client-Class": "verified_agent" }, localTrust);
  assert.equal(unsigned.code, 200);
  assert.equal(unsigned.body, "unknown");
  const uid = lanes.keys().next().value;
  const privateUrl = base + "/private/" + uid;
  const unauthenticated = await request(privateUrl, {}, localTrust);
  assert.equal(unauthenticated.code, 401);
  const opened = await request(base + "/start/" + uid, {}, localTrust);
  assert.equal(opened.code, 303);
  const fixtureCookie = opened.headers["set-cookie"][0].split(";")[0];
  const authenticated = await request(privateUrl, { Cookie: fixtureCookie }, localTrust);
  assert.equal(authenticated.code, 200);
  assert.ok(authenticated.body.includes("-DEMO"));
  lanes.get(uid).observations = {};
}

async function main() {
  const museKeys = JSON.parse(readFileSync(path.join(stage, "muse-jwks.json"))).keys
    .filter(key => key.kty === "OKP" && key.crv === "Ed25519" && /^[A-Za-z0-9_-]{43}$/.test(key.x))
    .map(key => key.x);
  assert.ok(museKeys.length > 0 && museKeys.length <= 16, "No supported Muse public key");
  const keyFile = path.join(stage, "tls.key");
  const certFile = path.join(stage, "tls.crt");
  execFileSync("openssl", [
    "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1",
    "-sha256", "-nodes", "-days", "1", "-subj", "/CN=localhost",
    "-addext", "subjectAltName=DNS:localhost,IP:127.0.0.1",
    "-keyout", keyFile, "-out", certFile,
  ], { stdio: "ignore" });
  const localTrust = readFileSync(certFile);
  await once(server.listen(0, "127.0.0.1"), "listening");
  const backend = "http://127.0.0.1:" + server.address().port;
  const listen = "127.0.0.1:" + (process.env.JUL_STAGE_PORT ?? "18086");
  const location = (type, route, policy) => [
    "[[servers.locations]]", "match = { type = " + JSON.stringify(type) + ", path = " + JSON.stringify(route) + " }",
    "proxy_pass = " + JSON.stringify(backend), ...(policy ? ["agent_traffic = " + JSON.stringify(policy)] : []),
  ];
  const config = [
    "[admin]", "enabled = false", "[observability.access_log]", "enabled = false",
    "[rate_limit]", "enabled = true", "rate = 16", "burst = 24", "max_conns = 48",
    "[agent_traffic.vendor]", 'mode = "enforce"', "forward_class = true",
    "[[agent_traffic.vendor.signers]]", "directory = " + JSON.stringify(museDirectory),
    "public_keys = " + JSON.stringify(museKeys),
    "[agent_traffic.fixture]", 'mode = "enforce"', "forward_class = true",
    "[[agent_traffic.fixture.signers]]", "directory = " + JSON.stringify(fixtureDirectory),
    "public_keys = " + JSON.stringify([fixturePublicKey]),
    "[[servers]]", "listen = " + JSON.stringify(listen), "[servers.tls]", "enabled = true",
    "cert = " + JSON.stringify(certFile), "key = " + JSON.stringify(keyFile),
    ...location("exact", signedFixturePath, "fixture"),
    ...location("prefix", "/entry/", "vendor"), ...location("prefix", "/start/", "vendor"),
    ...location("prefix", "/private/", "vendor"), "[servers.locations.auth.forward_auth]",
    "url = " + JSON.stringify(backend + "/gate"),
    ...location("prefix", "/", ""),
  ].join("\n");
  const versionKeyFile = path.join(stage, "version.key");
  const configFile = path.join(stage, "server.toml");
  writeFileSync(configFile, config, { mode: 0o600 });
  execFileSync(julBinary, ["version-key", "init", "--file", versionKeyFile], { stdio: "ignore" });
  const jul = start(julBinary, ["serve", "--config", configFile, "--effective-version-key-file", versionKeyFile]);
  const local = "https://" + listen;
  await until("Local Jul HTTPS", 30, async () => {
    if (jul.child.exitCode !== null) throw new Error(jul.log());
    assert.equal((await request(local + "/health", {}, localTrust)).code, 200);
  });
  await qualify(local, localTrust);
  if (process.env.JUL_STAGE_LOCAL_ONLY === "1") {
    console.log("Local staging fixture passed signature, forged-header, authorization and session checks.");
    return;
  }
  const tunnel = start(process.env.JUL_STAGE_CLOUDFLARED, [
    "tunnel", "--no-autoupdate", "--protocol", "http2", "--url", local, "--origin-ca-pool", certFile,
    "--origin-server-name", "localhost",
  ]);
  const base = await until("Quick Tunnel hostname", 35, () => {
    const match = tunnel.log().match(/https:\/\/[a-z0-9-]+\.trycloudflare\.com\b/);
    assert.ok(match, tunnel.child.exitCode === null ? "Tunnel is initializing" : "Tunnel exited");
    return match[0];
  });
  await until("External HTTPS and signed ingress", 55, () => qualify(base));
  writeFileSync(path.join(stage, "endpoint.json"), JSON.stringify({
    head: sourceHead, provider: "Cloudflare Quick Tunnel",
    expiresAt: new Date(Date.now() + 90 * 60 * 1000).toISOString(),
    evidence: base + reportPath,
    cases: [...lanes].map(([key, lane]) => ({ name: lane.label, url: base + "/entry/" + key })),
  }, null, 2), { mode: 0o600 });
  console.log("Public origin passed HTTPS, valid signature, forged class, private route denial and demo session checks.");
  const stop = setTimeout(shutdown, 90 * 60 * 1000);
  await once(tunnel.child, "exit");
  clearTimeout(stop);
}

function shutdown() {
  for (const child of published) child.kill();
  server.close();
}
process.once("SIGTERM", shutdown);
process.once("SIGINT", shutdown);
main().catch(error => {
  console.error(error.message, error.cause?.message ?? "");
  process.exitCode = 1;
}).finally(shutdown);
