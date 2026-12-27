/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { createHash, randomUUID } from "node:crypto";
import { execFile, spawn } from "node:child_process";
import { mkdtemp, rm, unlink, writeFile } from "node:fs/promises";
import { Agent, createServer, request as httpRequest } from "node:http";
import { once } from "node:events";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { expect, test, type APIRequestContext, type Page } from "@playwright/test";
import { z } from "zod";
import { HistoryEntrySchema, RawConfigSchema, TrafficControlsSchema } from "../src/api/client.ts";

const trafficURL = "http://127.0.0.1:9292/";

async function expectStaticOK(request: any, expected: string): Promise<void> {
  const response = await request.get(trafficURL, { headers: { Authorization: "" } });
  expect(response.status()).toBe(200);
  expect(await response.text()).toContain(expected);
}

/**
 * Gives the server's post-apply canonicalizing rewrite (#270-style self-echo)
 * time to land before the next edit pins its preview to a base_version. A
 * fixed pause — rather than polling /api/config — avoids adding its own
 * pressure on the admin API's read rate limit (rate_limit_read_per_min in the
 * e2e fixture), which a polling version of this wait tripped for later tests.
 */
async function waitForConfigQuiescence(): Promise<void> {
  await new Promise((resolve) => setTimeout(resolve, 500));
}

test("Download pacing can be enabled, disabled and rolled back through the Console", async ({
  page,
  request,
}) => {
  test.setTimeout(120_000);

  async function editPacing(enable: boolean, rate = 262144, tuning = false): Promise<void> {
    await page.goto("/traffic");
    const heading = page.getByText("Download pacing", { exact: true }).first();
    await heading.locator("..").getByRole("button", { name: "Edit" }).click();
    const dialog = page.getByRole("dialog", { name: "Edit download pacing" });
    const toggle = dialog.getByRole("checkbox", { name: "Enable download pacing" });
    await expect(toggle).toBeEnabled();
    if (enable) {
      await toggle.check();
      await dialog.getByLabel("Shared rate (bytes per second)").fill(String(rate));
      await dialog.getByLabel("Shared burst (bytes)").fill("65536");
    } else {
      await toggle.uncheck();
    }
    await waitForConfigQuiescence();
    await dialog.getByRole("button", { name: "Review changes" }).click();
    await expect(page).toHaveURL(/\/config$/);
    if (enable) {
      const consequences = page.getByRole("region", { name: "Configuration consequences" });
      await expect(consequences).toBeVisible();
      const estimate = consequences.getByText(
        `1 GiB of eligible response body uses about ${((1 << 30) / rate).toFixed(1)} seconds`,
        { exact: false },
      );
      const more = consequences.getByText(/^More consequences/);
      if (await more.isVisible()) {
        await more.click();
      }
      await expect(estimate).toBeVisible();
      if (tuning) {
        await expect(
          consequences.getByText("An enabled rate or burst-only edit keeps request admission open", {
            exact: false,
          }),
        ).toBeVisible();
        await expect(
          page.getByText("Publishing this serving or download pacing change may temporarily return 503", {
            exact: false,
          }),
        ).toHaveCount(0);
      }
    }
    await page.getByRole("button", { name: "Apply live", exact: true }).click();
    const confirm = page.getByRole("dialog", { name: "Apply live?" });
    await expect(confirm).toBeVisible();
    const acknowledgement = confirm.getByRole("checkbox");
    if ((await acknowledgement.count()) > 0) await acknowledgement.check();
    const applied = page.waitForResponse(
      (response) =>
        response.url().includes("/api/config/patch/apply") &&
        response.request().method() === "POST",
    );
    await confirm.getByRole("button", { name: "Apply live", exact: true }).click();
    expect((await applied).status()).toBe(200);
    await expect(confirm).not.toBeVisible({ timeout: 20_000 });
    await waitForConfigQuiescence();
  }

  await editPacing(true);
  const enabled = await request.get("/api/traffic-controls");
  expect(enabled.status()).toBe(200);
  expect((await enabled.json()).download_pacing).toMatchObject({
    available: true,
    enabled: true,
    rate_bytes_per_second: 262144,
    burst_bytes: 65536,
  });
  const fileName = `pacing-${randomUUID()}.bin`;
  const filePath = fileURLToPath(new URL(`../../../../testdata/www/${fileName}`, import.meta.url));
  const expectedBody = Buffer.alloc(4 * 1024 * 1024, 120);
  await writeFile(filePath, expectedBody, { flag: "wx" });
  try {
    await page.goto("/");
    const row = page.getByText("Download pacing", { exact: true }).locator("..");
    await expect(row).toContainText("waiting: 0");
    const download = request.get(`${trafficURL}${fileName}`, {
      headers: { Authorization: "" },
      timeout: 60_000,
    });
    try {
      await expect(row).toContainText(/waiting: [1-9][0-9]*/, { timeout: 10_000 });
      await editPacing(true, 196608, true);
      const updated = await request.get("/api/traffic-controls");
      expect(updated.status()).toBe(200);
      expect((await updated.json()).download_pacing).toMatchObject({
        enabled: true,
        rate_bytes_per_second: 196608,
      });
      await page.goto("/");
      await expect(row).toContainText("196608 bytes/s");
      await expect(row).toContainText(/waiting: [1-9][0-9]*/, { timeout: 10_000 });
      await editPacing(false);
      const duringDisable = await request.get("/api/traffic-controls");
      expect(duringDisable.status()).toBe(200);
      expect((await duringDisable.json()).download_pacing.enabled).toBe(false);
      await page.goto("/");
      await expect(row).toContainText(/waiting: [1-9][0-9]*/, { timeout: 10_000 });
    } finally {
      const response = await download;
      expect(response.status()).toBe(200);
      expect(Buffer.compare(await response.body(), expectedBody)).toBe(0);
    }
  } finally {
    await unlink(filePath);
  }
  await editPacing(true);
  const historyBefore = await request.get("/api/config/history");
  expect(historyBefore.status()).toBe(200);
  const oldIDs = new Set(
    z
      .array(HistoryEntrySchema)
      .parse(await historyBefore.json())
      .map((entry) => entry.id),
  );
  await expectStaticOK(request, "Jul static OK");
  await editPacing(false);
  const disabled = await request.get("/api/traffic-controls");
  expect(disabled.status()).toBe(200);
  expect((await disabled.json()).download_pacing.enabled).toBe(false);
  let enabledSnapshot = "";
  await expect
    .poll(
      async () => {
        const response = await request.get("/api/config/history");
        if (response.status() !== 200) return "";
        enabledSnapshot =
          z
            .array(HistoryEntrySchema)
            .parse(await response.json())
            .find((entry) => !oldIDs.has(entry.id))?.id ?? "";
        return enabledSnapshot;
      },
      { timeout: 20_000 },
    )
    .not.toBe("");
  await page.goto("/history");
  await page
    .getByText(enabledSnapshot, { exact: true })
    .locator("xpath=ancestor::tr")
    .getByRole("button", { name: "Rollback" })
    .click();
  const rollbackDialog = page.getByRole("dialog", { name: "Roll back to this snapshot?" });
  const rollback = rollbackDialog.getByRole("button", { name: "Roll back", exact: true });
  await expect(rollback).toBeEnabled({ timeout: 20_000 });
  const rolledBack = page.waitForResponse(
    (response) =>
      response.url().includes("/api/config/rollback") && response.request().method() === "POST",
  );
  await rollback.click();
  expect([200, 204]).toContain((await rolledBack).status());
  await expect
    .poll(
      async () => {
        const response = await request.get("/api/traffic-controls");
        return response.ok() && (await response.json()).download_pacing.enabled;
      },
      { timeout: 20_000 },
    )
    .toBe(true);
  await waitForConfigQuiescence();
  await editPacing(false);
});

test("POST response pacing route preview, apply and rollback use the live revision", async ({
  page,
  request,
}) => {
  test.setTimeout(120_000);

  async function editRoute(enabled: boolean, policy?: boolean): Promise<void> {
    await page.goto("/traffic");
    const heading = page.getByText("Download pacing", { exact: true }).first();
    await heading.locator("..").getByRole("button", { name: "Edit" }).click({ timeout: 15_000 });
    const dialog = page.getByRole("dialog", { name: "Edit download pacing" });
    if (policy !== undefined) {
      const toggle = dialog.getByRole("checkbox", { name: "Enable download pacing" });
      if (policy) await toggle.check();
      else await toggle.uncheck();
      if (policy) {
        await dialog.getByLabel("Shared rate (bytes per second)").fill("262144");
        await dialog.getByLabel("Shared burst (bytes)").fill("65536");
      }
    }
    const selector = dialog.getByLabel("POST response route");
    const option = dialog.getByRole("option", { name: /localhost.*prefix \/$/ });
    const value = await option.getAttribute("value");
    if (value === null) throw new Error("static route selector has no value");
    await selector.selectOption(value);
    const routeToggle = dialog.getByRole("checkbox", { name: "Pace this route's POST responses" });
    await routeToggle.focus();
    await expect(routeToggle).toBeFocused();
    if ((await routeToggle.isChecked()) !== enabled) await routeToggle.press("Space");
    await waitForConfigQuiescence();
    const review = dialog.getByRole("button", { name: "Review changes" });
    await expect(review).toBeEnabled();
    await review.click();
    await expect(page).toHaveURL(/\/config$/);
    await expect(page.getByText(/POST response pacing on route/i).first()).toBeVisible();
    await page.getByRole("button", { name: "Apply live", exact: true }).click();
    const confirm = page.getByRole("dialog", { name: "Apply live?" });
    const acknowledgement = confirm.getByRole("checkbox");
    if ((await acknowledgement.count()) > 0) await acknowledgement.check();
    const applied = page.waitForResponse(
      (response) =>
        response.url().includes("/api/config/patch/apply") &&
        response.request().method() === "POST",
    );
    await confirm.getByRole("button", { name: "Apply live", exact: true }).click();
    expect((await applied).status()).toBe(200);
    await expect(confirm).not.toBeVisible({ timeout: 20_000 });
    await waitForConfigQuiescence();
  }

  await editRoute(true, true);
  const active = await request.get("/api/traffic-controls");
  expect(active.status()).toBe(200);
  expect((await active.json()).download_pacing_runtime).toMatchObject({
    enabled: true, rate_bytes_per_second: 262144, burst_bytes: 65536, post_routes: 1,
  });
  const staticPost = await request.post(trafficURL, {
    headers: { Authorization: "" }, data: "export",
  });
  expect(staticPost.status()).toBe(405);
  await page.goto("/traffic");
  const pacingCard = page.getByText("Download pacing", { exact: true }).first().locator("../..");
  await expect(pacingCard).toContainText("Runtime budget");
  await expect(pacingCard).toContainText("POST routes");

  const historyBefore = await request.get("/api/config/history");
  expect(historyBefore.status()).toBe(200);
  const oldIDs = new Set(
    z.array(HistoryEntrySchema).parse(await historyBefore.json()).map((entry) => entry.id),
  );
  await editRoute(false);
  let enabledSnapshot = "";
  await expect.poll(async () => {
    const response = await request.get("/api/config/history");
    if (!response.ok()) return "";
    enabledSnapshot =
      z.array(HistoryEntrySchema).parse(await response.json()).find((entry) => !oldIDs.has(entry.id))?.id ?? "";
    return enabledSnapshot;
  }, { timeout: 20_000 }).not.toBe("");

  await page.goto("/history");
  await page.getByText(enabledSnapshot, { exact: true }).locator("xpath=ancestor::tr")
    .getByRole("button", { name: "Rollback" }).click();
  const rollbackDialog = page.getByRole("dialog", { name: "Roll back to this snapshot?" });
  const rolledBack = page.waitForResponse(
    (response) =>
      response.url().includes("/api/config/rollback") && response.request().method() === "POST",
  );
  await rollbackDialog.getByRole("button", { name: "Roll back", exact: true }).click();
  expect([200, 204]).toContain((await rolledBack).status());
  await expect.poll(async () => {
    const response = await request.get("/api/traffic-controls");
    return response.ok() && (await response.json()).download_pacing_runtime?.post_routes;
  }, { timeout: 20_000 }).toBe(1);
  await waitForConfigQuiescence();
  await editRoute(false, false);
});

for (const protocol of [1, 2, 3] as const) {
  for (const direction of ["download", "upload"] as const) {
    test(`HTTP/${protocol} ${direction} pacing keyboard off-switch and rollback preserve active traffic`, async ({
      page,
      request,
    }) => checkPacingOffSwitch(protocol, direction, page, request));
  }
}

for (const direction of ["download", "upload"] as const) {
  test(`Reference-rate ${direction} pacing warns about zero headroom and changes Global progress`, async ({
    page,
    request,
  }) => {
    test.skip(process.env.JUL_TEST_PACING_REFERENCE_RATE !== "1", "Requires a host with headroom for a 100 MB/s parent");
    await checkPacingOffSwitch(1, direction, page, request, true);
  });
}

async function startPacingTLSFixture(protocol: 2 | 3) {
  const root = fileURLToPath(new URL("../../../../", import.meta.url));
  const directory = await mkdtemp(join(tmpdir(), "jul-console-pacing-"));
  const run = promisify(execFile);
  try {
    const cert = join(directory, "localhost.crt");
    const key = join(directory, "localhost.key");
    await run("openssl", [
      "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes",
      "-days", "1", "-subj", "/CN=localhost", "-addext", "subjectAltName=DNS:localhost,IP:127.0.0.1",
      "-out", cert, "-keyout", key,
    ]);
    const probe = createServer().listen(0, "127.0.0.1");
    await once(probe, "listening");
    const address = probe.address();
    await new Promise<void>((resolve, reject) => probe.close((err) => err ? reject(err) : resolve()));
    if (!address || typeof address === "string") throw new Error("Unable to allocate a test listener");
    const listen = `127.0.0.1:${String(address.port)}`;
    const executable = join(directory, "bridge");
    await run("go", ["test", "-c", "-o", executable, "./internal/admin/ui/e2e"], { cwd: root });
    const worker = spawn(executable, ["-test.run", "^TestPacingTransportBridge$", "-test.timeout", "120s"], {
      env: {
        ...process.env,
        JUL_TEST_PACING_TARGET: `https://${listen}`,
        JUL_TEST_PACING_PROTOCOL: String(protocol),
        JUL_TEST_PACING_CERT: cert,
      },
      stdio: ["pipe", "pipe", "inherit"],
    });
    const done = once(worker, "close");
    const lines = createInterface({ input: worker.stdout });
    try {
      const url = await Promise.race([
        once(lines, "line").then(([line]) => String(line)),
        done.then(([code]) => { throw new Error(`Pacing transport bridge exited before startup (${String(code)})`); }),
      ]);
      if (new URL(url).hostname !== "127.0.0.1") throw new Error("Pacing transport bridge did not bind loopback");
      return {
        url: `${url}/`,
        listen,
        config: `
[[servers]]
listen = ${JSON.stringify(listen)}
server_names = ["localhost"]
[servers.tls]
enabled = true
cert = ${JSON.stringify(cert)}
key = ${JSON.stringify(key)}
min_version = "1.3"
${protocol === 3 ? "[servers.http3]\nenabled = true\n" : ""}
`,
        close: async () => {
          worker.stdin.end();
          const [code] = await done;
          await rm(directory, { recursive: true, force: true });
          expect(code, "pacing transport bridge exit").toBe(0);
        },
      };
    } catch (error) {
      worker.kill();
      await done.catch(() => {});
      throw error;
    }
  } catch (error) {
    await rm(directory, { recursive: true, force: true });
    throw error;
  }
}

async function checkPacingOffSwitch(
  protocol: 1 | 2 | 3, direction: "download" | "upload", page: Page, request: APIRequestContext,
  fullyReserved = false,
) {
  test.setTimeout(120_000);
  const rawResponse = await request.get("/api/config");
  expect(rawResponse.ok()).toBe(true);
  const config = RawConfigSchema.parse(await rawResponse.json());
  if (!config.raw) throw new Error("Unable to capture the fixture's baseline configuration");
  const fixture = protocol === 1 ? undefined : await startPacingTLSFixture(protocol);
  const applyRaw = async (raw: string) => {
    const controls = await request.get("/api/traffic-controls");
    expect(controls.ok()).toBe(true);
    const { base_version } = await controls.json();
    const applied = await request.post(`/api/config/apply?base_version=${encodeURIComponent(base_version)}`, {
      headers: { "Content-Type": "application/toml" },
      data: raw,
    });
    expect(applied.status(), await applied.text()).toBe(200);
    await waitForConfigQuiescence();
  };
  try {
    if (fixture) await applyRaw(`${config.raw}\n${fixture.config}`);
    await runPacingOffSwitch(
      direction, page, request, fixture?.url ?? trafficURL, fixture?.listen ?? "127.0.0.1:9292", fullyReserved,
    );
  } finally {
    try {
      await applyRaw(config.raw);
    } finally {
      await fixture?.close();
    }
  }
}

async function runPacingOffSwitch(
  direction: "download" | "upload", page: Page, request: APIRequestContext, dataURL: string, listen: string,
  fullyReserved: boolean,
) {
  const upload = direction === "upload";
  const title = upload ? "Upload pacing" : "Download pacing";
  const policyKey = `${direction}_pacing` as const;
  const runtimeKey = `${direction}_pacing_runtime` as const;
  const otherPolicy = upload ? "download_pacing" : "upload_pacing";
  const otherRuntime = upload ? "download_pacing_runtime" : "upload_pacing_runtime";
  const parentRate = fullyReserved ? 100_000_000 : 8_000_000;
  const burst = fullyReserved ? 1024 * 1024 : 65536;
  const mediaReserve = fullyReserved ? 60_000_000 : 4_320_000;
  const exportsReserve = fullyReserved ? 40_000_000 : 2_880_000;
  const poolPolicies = [
    { name: "media-lab", path: "pacing-lab-media", reserve: mediaReserve, rate: Math.floor(parentRate * 0.7), burst: fullyReserved ? burst / 2 : burst },
    { name: "exports-lab", path: "pacing-lab-exports", reserve: exportsReserve, rate: Math.floor(parentRate * 0.55), burst: fullyReserved ? burst / 2 : burst },
    { name: "borrower-lab", path: "pacing-lab-borrower", reserve: 0, rate: parentRate, burst },
  ] as const;
  const current = async () => {
    const response = await request.get("/api/traffic-controls");
    expect(response.ok()).toBe(true);
    return await response.json();
  };
  const prior = await current();
  const payload = Buffer.alloc((fullyReserved ? 16 : 2) * 1024 * 1024, 7);
  const stalledPayload = Buffer.alloc(16 * 1024 * 1024, 13);
  const digest = (body: Buffer) => createHash("sha256").update(body).digest("hex");
  const routeTarget = { listen, server_names: ["localhost"] };
  let directBytes = 0;
  const receivedBytes = new Map<string, number>();
  const recordReceived = (path: string, bytes: number) => {
    receivedBytes.set(path, (receivedBytes.get(path) ?? 0) + bytes);
    if (path === "pacing-lab-direct") directBytes += bytes;
  };
  const origin = createServer((request, response) => {
    if (upload) {
      const hash = createHash("sha256");
      request.on("data", (chunk: Buffer) => {
        hash.update(chunk);
        if (request.url?.startsWith("/pacing-lab-")) recordReceived(request.url.slice(1), chunk.length);
      });
      request.on("end", () => response.writeHead(204, { "X-Body-SHA256": hash.digest("hex") }).end());
      return;
    }
    const body = request.url === "/pacing-lab-borrower" ? stalledPayload : payload;
    response.writeHead(200, { "Content-Length": body.length });
    response.end(body);
  });
  origin.listen(0, "127.0.0.1");
  await once(origin, "listening");
  const address = origin.address();
  if (!address || typeof address === "string") throw new Error("Missing fixture origin address");
  page.on("close", () => origin.close());
  const install = await request.post("/api/config/patch/apply", {
    data: {
      base_version: prior.base_version,
      ops: [
        ...(upload ? [{ op: "server_set_limits", ...routeTarget, limits: { client_max_body_size: "20m" } }] : []),
        {
          op: `${policyKey}_set`,
          [policyKey]: {
            enabled: true, rate_bytes_per_second: parentRate, burst_bytes: burst, lend_unused_capacity: false,
            ...(upload ? { admission_timeout: "5s", read_stall_timeout: "60s" } : {}),
          },
        },
        ...poolPolicies.map(
          ({ name, reserve, rate, burst }) => ({
            op: `${policyKey}_subpool_set`,
            subpool_name: name,
            subpool: { rate_bytes_per_second: rate, burst_bytes: burst, reserved_rate_bytes_per_second: reserve },
          }),
        ),
        ...["media", "exports", "direct", "interactive", "borrower"].map((name) => ({
          op: "location_add",
          ...routeTarget,
          match_set: { type: "exact", path: `/pacing-lab-${name}` },
          action: name === "interactive"
            ? { kind: "return", status: 204 }
            : { kind: "proxy", target: `http://127.0.0.1:${String(address.port)}` },
        })),
        ...(upload ? ["media", "exports", "direct", "borrower"].map((name) => ({
          op: "location_set_upload_pacing_methods",
          ...routeTarget,
          match_type: "exact",
          path: `/pacing-lab-${name}`,
          upload_pacing_methods: ["PUT"],
        })) : []),
        ...["media", "exports", "borrower"].map((name) => ({
          op: `location_set_${policyKey}_subpool`,
          ...routeTarget,
          match_type: "exact",
          path: `/pacing-lab-${name}`,
          subpool_name: `${name}-lab`,
        })),
      ],
    },
  });
  expect(install.status(), await install.text()).toBe(200);
  await waitForConfigQuiescence();
  const captureAccounting = async () => {
    const started = performance.now() / 1000;
    const delivered = new Map(receivedBytes);
    const runtime = TrafficControlsSchema.parse(await current())[runtimeKey];
    if (runtime === undefined) throw new Error("Pacing accounting sample is unavailable");
    const finished = performance.now() / 1000;
    const counters = new Map([["parent", {
      settled: runtime.charged_bytes,
      inflight: runtime.reserved_bytes,
      delivered: [...delivered.values()].reduce((sum, bytes) => sum + bytes, 0),
      rate: parentRate,
      burst,
    }]]);
    expect(runtime.rate_bytes_per_second).toBe(parentRate);
    expect(runtime.burst_bytes).toBe(burst);
    for (const { name, path, rate, burst } of poolPolicies) {
      const pool = runtime.subpools?.find((candidate) => candidate.name === name);
      if (pool === undefined) throw new Error(`Accounting sample is missing ${name}`);
      expect(pool.rate_bytes_per_second, name).toBe(rate);
      expect(pool.burst_bytes, name).toBe(burst);
      counters.set(name, {
        settled: pool.charged_bytes,
        inflight: pool.outstanding * 65536,
        delivered: delivered.get(path) ?? 0,
        rate,
        burst,
      });
    }
    return { started, finished, counters };
  };
  const baseline = await captureAccounting();
  const caps = new Map([...baseline.counters].map(([name, sample]) => [name, {
    ceiling: sample.settled + sample.inflight + sample.burst - sample.rate * baseline.started,
    initial: sample.settled,
    last: sample.settled,
  }]));
  const observeAccounting = async () => {
    const frame = await captureAccounting();
    for (const [name, counter] of frame.counters) {
      const cap = caps.get(name);
      if (cap === undefined) throw new Error(`Accounting sample has unknown tier ${name}`);
      expect(counter.settled, `${name} settled counter reset across publication`).toBeGreaterThanOrEqual(cap.last);
      // Use the tightest earlier baseline, allowing the configured burst,
      // previously outstanding grants and the full measurement round trip.
      expect(counter.settled, `${name} exceeded its cap across publication`).toBeLessThanOrEqual(
        Math.ceil(cap.ceiling + counter.rate * frame.finished),
      );
      expect(counter.delivered, `${name} payload escaped accounting`).toBeLessThanOrEqual(
        counter.settled - cap.initial + counter.inflight,
      );
      cap.ceiling = Math.min(cap.ceiling, counter.settled + counter.inflight + counter.burst - counter.rate * frame.started);
      cap.last = counter.settled;
    }
  };
  const traffic = new AbortController();
  const probeAgent = new Agent({ keepAlive: true, maxSockets: 1 });
  const borrowerTraffic = new AbortController();
  const borrower = httpRequest(new URL("pacing-lab-borrower", dataURL), {
    signal: borrowerTraffic.signal,
    ...(upload ? { method: "PUT", headers: { "Content-Length": stalledPayload.length } } : {}),
  });
  const borrowerResponse = once(borrower, "response");
  borrowerResponse.catch(() => { /* checked inside the cleanup scope */ });
  // Stop reading the download or stop writing the upload until rollback.
  // Both controls must demonstrably pin an unsettled grant.
  const uploadPrefix = 65536;
  if (upload) borrower.write(stalledPayload.subarray(0, uploadPrefix));
  else borrower.end();
  let interactiveProbes = 0;
  const trafficFailure: unknown[] = [];
  const bulkPaths = ["pacing-lab-media", "pacing-lab-exports", "pacing-lab-direct"];
  const payloadDigest = digest(payload);
  const completed = new Map<string, number>();
  let mediaPaused = false;
  let mediaInFlight = 0;
  const trackFailure = (error: unknown) => {
    if (!traffic.signal.aborted) trafficFailure.push(error);
  };
  const activeTraffic = Promise.all([
    ...bulkPaths.flatMap((path) => Array<string>(fullyReserved ? 4 : 1).fill(path))
      .map(async (path) => {
        const media = path === "pacing-lab-media";
        while (!traffic.signal.aborted) {
          if (media && mediaPaused) {
            await new Promise((resolve) => setTimeout(resolve, 25));
            continue;
          }
          if (media) mediaInFlight++;
          try {
            const options: RequestInit & { duplex?: "half" } = { signal: traffic.signal };
            if (upload) {
              let offset = 0;
              options.method = "PUT";
              options.headers = { "Content-Length": String(payload.length) };
              options.duplex = "half";
              options.body = new ReadableStream<Uint8Array>({
                pull(controller) {
                  if (offset === payload.length) {
                    controller.close();
                    return;
                  }
                  const chunk = payload.subarray(offset, offset + 65536);
                  offset += chunk.length;
                  controller.enqueue(chunk);
                },
              });
            }
            const response = await fetch(new URL(path, dataURL), options);
            let valid = upload && response.status === 204 && response.headers.get("x-body-sha256") === payloadDigest;
            if (!upload && response.status === 200 && response.body) {
              const hash = createHash("sha256");
              for await (const chunk of response.body) {
                hash.update(chunk);
                recordReceived(path, chunk.length);
              }
              valid = hash.digest("hex") === payloadDigest;
            }
            if (!valid) {
              throw new Error(`${path}: corrupt or rejected pacing response (${response.status})`);
            }
            completed.set(path, (completed.get(path) ?? 0) + 1);
          } finally {
            if (media) mediaInFlight--;
          }
        }
      }).map((work) => work.catch(trackFailure)),
    (async () => {
      while (!traffic.signal.aborted) {
        const start = performance.now();
        const probe = httpRequest(new URL("pacing-lab-interactive", dataURL), {
          method: "POST", signal: traffic.signal, agent: probeAgent,
        });
        const received = once(probe, "response");
        probe.end();
        const [response] = await received;
        response.resume();
        const elapsed = performance.now() - start;
        if (response.statusCode !== 204 || elapsed > 250) {
          throw new Error(`Interactive probe failed: ${response.statusCode} in ${elapsed} ms`);
        }
        interactiveProbes++;
        await new Promise((resolve) => setTimeout(resolve, 25));
      }
    })().catch(trackFailure),
  ]);
  const accountingFailures: unknown[] = [];
  const stopAccounting = new AbortController();
  const accounting = (async () => {
    while (!stopAccounting.signal.aborted) {
      await observeAccounting();
      await new Promise((resolve) => setTimeout(resolve, 100));
    }
  })().catch((error: unknown) => { accountingFailures.push(error); });
  try {
    if (!upload) expect((await borrowerResponse)[0].statusCode).toBe(200);
    const borrowerPool = async () => (await current())[runtimeKey].subpools
      .find((pool: { name: string }) => pool.name === "borrower-lab");
    await expect.poll(async () => {
      const before = await borrowerPool();
      await new Promise((resolve) => setTimeout(resolve, 250));
      const after = await borrowerPool();
      return before.outstanding === 1 && after.outstanding === 1 && before.charged_bytes === after.charged_bytes;
    }).toBe(true);
    const stalledBytes = (await borrowerPool()).charged_bytes;
    expect(stalledBytes).toBeGreaterThan(0);
    await waitForConfigQuiescence();
    const expectPacedProgress = async (enabled: boolean) => {
      const precedingProbes = interactiveProbes;
      const precedingTransfers = new Map(completed);
      const poolBytes = async () => (await current())[runtimeKey].subpools
        .find((pool: { name: string }) => pool.name === "media-lab").charged_bytes;
      const precedingBytes = await poolBytes();
      await expect.poll(poolBytes).toBeGreaterThan(precedingBytes);
      await expect.poll(() => [
        ...trafficFailure.map(String),
        ...(interactiveProbes > precedingProbes ? [] : ["interactive"]),
        ...bulkPaths.filter((path) => !(fullyReserved && enabled && path.endsWith("-direct")) &&
          (completed.get(path) ?? 0) <= (precedingTransfers.get(path) ?? 0)),
      ]).toEqual([]);
      if (fullyReserved) {
        // Count Global at its receiving endpoint independently of completed
        // requests and the parent/child runtime snapshot boundaries.
        await expect.poll(async () => {
          const start = performance.now();
          const a = (await current())[runtimeKey];
          const probes = interactiveProbes;
          const sent = directBytes;
          await new Promise((resolve) => setTimeout(resolve, 500));
          const b = (await current())[runtimeKey];
          const elapsed = (performance.now() - start) / 1000;
          const delta = (name: string) => {
            const get = (sample: typeof a) => sample.subpools.find(
              (pool: { name: string }) => pool.name === name,
            ).charged_bytes as number;
            return get(b) - get(a);
          };
          const media = delta("media-lab");
          const exports = delta("exports-lab");
          const global = directBytes - sent;
          const failed: string[] = [];
          if (interactiveProbes === probes) failed.push("unpaced probes stopped");
          if (enabled) {
            if (media < 0.8 * mediaReserve * elapsed) failed.push(`Media ${media / elapsed} bytes/s`);
            if (exports < 0.8 * exportsReserve * elapsed) failed.push(`Exports ${exports / elapsed} bytes/s`);
            if (global > b.burst_bytes + 0.05 * parentRate * elapsed) failed.push(`Global ${global / elapsed} bytes/s`);
          } else if (global < 0.1 * parentRate * elapsed) {
            failed.push(`Global only ${global / elapsed} bytes/s with lending off`);
          }
          return failed;
        }).toEqual([]);
      }
      expect(accountingFailures).toEqual([]);
      expect(trafficFailure).toEqual([]);
    };
    const expectEffectiveLending = async (enabled: boolean) => {
      await page.goto("/traffic");
      const card = page.getByText(title, { exact: true }).first().locator("../..");
      const sample = card.getByText("effective lending", { exact: true }).locator("..");
      await expect(sample.getByText(enabled ? "on" : "off", { exact: true })).toBeVisible();
      const editor = page.getByRole("heading", { name: "Hard-capped pacing subpools" }).locator("../..");
      await editor.getByRole("button", { name: upload ? "Upload pools" : "Download pools" }).press("Enter");
      await editor.getByLabel("Pool definition").selectOption("media-lab");
      const reservation = editor.getByLabel("Reserved rate (bytes per second)", { exact: true });
      if (enabled) await expect(reservation).toHaveValue(String(mediaReserve));
      else await expect(reservation).toHaveCount(0);
      if (enabled) {
        // A new generation cannot claim a preceding share reduction.
        // Let Media return once after publication while Global, Exports,
        // the blocked borrower and the interactive client remain active.
        mediaPaused = true;
        await expect.poll(() => mediaInFlight).toBe(0);
        const before = directBytes;
        await expect.poll(() => directBytes - before).toBeGreaterThan(parentRate / 20);
        mediaPaused = false;
        await expect.poll(async () => {
          const probe = await request.post("/api/v1/diagnose", {
            data: { question: "pacing_pool", pool: "media-lab", pacing_direction: direction },
          });
          const finding = await probe.json();
          return finding.evidence?.[0]?.pacing_pool?.share_reduction_freshness;
        }).toBe("current");
      }
      await card.getByText("Observed for named pools", { exact: true }).press("Enter");
      await card.getByRole("link", { name: `Diagnose ${direction} pool media-lab` }).press("Enter");
      await expect(page.getByLabel("Pacing pool", { exact: true })).toHaveValue("media-lab");
      await expect(page.getByRole("combobox", { name: "Pacing direction", exact: true })).toHaveValue(direction);
      await page.getByRole("button", { name: "Diagnose", exact: true }).press("Enter");
      const poolEvidence = page.getByRole("region", { name: "Observed pool activity" });
      await expect(poolEvidence.getByText(enabled ? /shared scheduler rate fell by/ : /rate reduction evidence: unavailable/)).toBeVisible();
    };
    const historyIDs = async () => {
      const response = await request.get("/api/config/history");
      expect(response.ok()).toBe(true);
      return z.array(HistoryEntrySchema).parse(await response.json()).map((entry) => entry.id);
    };
    let beforeOff = new Set<string>();
    for (const enabled of [true, false]) {
      if (!enabled) beforeOff = new Set(await historyIDs());
      await page.goto("/traffic");
      const heading = page.getByText(title, { exact: true }).first();
      await heading.locator("..").getByRole("button", { name: "Edit" }).click();
      const dialog = page.getByRole("dialog", { name: `Edit ${direction} pacing` });
      const toggle = dialog.getByRole("checkbox", { name: "Use idle reserved capacity" });
      await toggle.focus();
      await expect(toggle).toBeFocused();
      await toggle.press("Space");
      if (enabled) await expect(toggle).toBeChecked();
      else await expect(toggle).not.toBeChecked();

      await dialog.getByRole("button", { name: "Review changes" }).click();
      await expect(page).toHaveURL(/\/config$/);
      const consequences = page.getByRole("region", { name: "Configuration consequences" });
      await consequences.getByText(/^More consequences/).press("Enter");
      await expect(consequences.getByText(/One pool active:/)).toBeVisible();
      await expect(
        consequences.getByText(upload
          ? /Named routes:.*\/pacing-lab-media \(r-[a-z0-9]+\) \[PUT\] -> media-lab.*Eligible direct-global routes:/
          : /Named routes:.*\/pacing-lab-media \(r-[a-z0-9]+\) \[GET\] -> media-lab.*Eligible direct-global routes:/),
      ).toBeVisible();
      await expect(consequences.getByText(
        enabled
          ? new RegExp(`; ${fullyReserved ? 0 : 800000} bytes/s unreserved under full reservation demand`)
          : /all saved reservations are dormant/,
      )).toBeVisible();
      if (enabled && fullyReserved) {
        await expect(page.getByText(
          `Eligible direct-global ${direction} traffic has no unreserved capacity while all saved reservations are in demand.`,
        ).first()).toBeVisible();
      }
      await page.getByRole("button", { name: "Apply live", exact: true }).click();
      const confirm = page.getByRole("dialog", { name: "Apply live?" });
      const acknowledgement = confirm.getByRole("checkbox");
      if ((await acknowledgement.count()) > 0) await acknowledgement.check();
      const applied = page.waitForResponse((response) =>
        response.url().endsWith("/api/config/patch/apply") && response.request().method() === "POST",
      );
      await confirm.getByRole("button", { name: "Apply live", exact: true }).click();
      expect((await applied).status()).toBe(200);
      await expect(confirm).not.toBeVisible();
      await waitForConfigQuiescence();

      const projection = await current();
      expect(projection[policyKey].lend_unused_capacity).toBe(enabled);
      expect(projection[runtimeKey].lend_unused_capacity).toBe(enabled);
      expect(projection[policyKey].subpools["media-lab"].reserved_rate_bytes_per_second).toBe(mediaReserve);
      expect(projection[otherPolicy].lend_unused_capacity).toBe(prior[otherPolicy].lend_unused_capacity);
      expect(projection[otherRuntime].lend_unused_capacity).toBe(prior[otherRuntime].lend_unused_capacity);
      await expectEffectiveLending(enabled);
      await expectPacedProgress(enabled);
      expect(await borrowerPool()).toMatchObject({ outstanding: 1, charged_bytes: stalledBytes });
    }

    let enabledSnapshot = "";
    await expect.poll(async () => {
      enabledSnapshot = (await historyIDs()).find((id) => !beforeOff.has(id)) ?? "";
      return enabledSnapshot;
    }, { timeout: 20_000 }).not.toBe("");
    await page.goto("/history");
    await page.getByText(enabledSnapshot, { exact: true }).locator("xpath=ancestor::tr")
      .getByRole("button", { name: "Rollback", exact: true }).press("Enter");
    const rollback = page.getByRole("dialog", { name: "Roll back to this snapshot?" });
    const submitRollback = rollback.getByRole("button", { name: "Roll back", exact: true });
    await expect(submitRollback).toBeEnabled();
    const [rolledBack] = await Promise.all([
      page.waitForResponse((response) =>
        response.url().includes("/api/config/rollback") && response.request().method() === "POST",
      ),
      submitRollback.press("Enter"),
    ]);
    expect([200, 204]).toContain(rolledBack.status());
    await expect.poll(async () => (await current())[policyKey].lend_unused_capacity).toBe(true);
    await waitForConfigQuiescence();
    const reenabled = await current();
    expect(reenabled[runtimeKey].lend_unused_capacity).toBe(true);
    expect(reenabled[policyKey].subpools["media-lab"].reserved_rate_bytes_per_second).toBe(mediaReserve);
    expect(reenabled[otherPolicy].lend_unused_capacity).toBe(prior[otherPolicy].lend_unused_capacity);
    await expectEffectiveLending(true);
    await expectPacedProgress(true);
    expect(await borrowerPool()).toMatchObject({ outstanding: 1, charged_bytes: stalledBytes });
    traffic.abort();
    await activeTraffic;
    if (upload) borrower.end(stalledPayload.subarray(uploadPrefix));
    const [stalled] = await borrowerResponse;
    const hash = createHash("sha256");
    for await (const chunk of stalled) {
      hash.update(chunk);
      if (!upload) recordReceived("pacing-lab-borrower", chunk.length);
    }
    expect(upload ? stalled.headers["x-body-sha256"] : hash.digest("hex")).toBe(digest(stalledPayload));
    const borrowerInitial = caps.get("borrower-lab")?.initial;
    if (borrowerInitial === undefined) throw new Error("Borrower accounting baseline is unavailable");
    await expect.poll(async () => {
      const runtime = (await current())[runtimeKey];
      const borrower = runtime.subpools.find((pool: { name: string }) => pool.name === "borrower-lab");
      return {
        borrower: { charged: borrower.charged_bytes, outstanding: borrower.outstanding, waiters: borrower.waiters },
        parent: { outstanding: runtime.outstanding, reserved: runtime.reserved_bytes },
      };
    }).toEqual({
      borrower: { charged: borrowerInitial + stalledPayload.length, outstanding: 0, waiters: 0 },
      parent: { outstanding: 0, reserved: 0 },
    });
    stopAccounting.abort();
    await accounting;
    expect(accountingFailures).toEqual([]);
    await observeAccounting();

    await page.goto("/traffic");
    const poolEditor = page.getByRole("heading", { name: "Hard-capped pacing subpools" }).locator("../..");
    await poolEditor.getByRole("button", { name: upload ? "Upload pools" : "Download pools" }).click();
    await poolEditor.getByLabel("Pool name (lowercase letters, digits, _ or -)").fill("media-lab");
    await poolEditor.getByLabel("Rate (bytes per second)", { exact: true }).fill("90000000");
    await poolEditor.getByLabel("Burst (bytes)").fill("786432");
    await expect(poolEditor.getByRole("alert")).toHaveText("This pool already exists. Select it to edit its settings.");
    await expect(poolEditor.getByRole("button", { name: "Save pool", exact: true })).toBeDisabled();
    const card = page.getByText(title, { exact: true }).first().locator("../..");
    const activity = card.getByText("Observed for named pools");
    await activity.focus();
    await activity.press("Enter");
    await expect(activity.locator("..").getByText("media-lab", { exact: true })).toBeVisible();
    await expect(card.getByText(/not proof of capacity reclaimed/)).toBeVisible();
    await expect(activity.locator("..").getByRole("link", { name: "Diagnose", exact: true })).toHaveAttribute(
      "href",
      "/operations/diagnose",
    );
  } finally {
    traffic.abort();
    stopAccounting.abort();
    probeAgent.destroy();
    borrowerTraffic.abort();
    await activeTraffic;
    await accounting;
    origin.close();
  }
  expect(trafficFailure).toEqual([]);
  expect(interactiveProbes).toBeGreaterThan(3);
  for (const path of bulkPaths) expect(completed.get(path), path).toBeGreaterThan(0);
}

test(
  "Phase 5 typed Console closure: create, prove data plane, stage/update/discard, delete, rollback",
  async ({ page, request }) => {
    test.setTimeout(180_000);

    const appName = "issue82-phase5-e2e";
    const newListener = "127.0.0.1:9294";
    const newTrafficURL = "http://127.0.0.1:9294/";

    const rawBeforeResp = await request.get("/api/config");
    expect(rawBeforeResp.status()).toBe(200);
    const rawBefore = RawConfigSchema.parse(await rawBeforeResp.json());
    const initialRaw = rawBefore.raw ?? "";

    const historyBeforeResp = await request.get("/api/config/history");
    expect(historyBeforeResp.status()).toBe(200);
    const historyBefore = z.array(HistoryEntrySchema).parse(await historyBeforeResp.json());
    const previousHistoryIDs = new Set(historyBefore.map((entry) => entry.id));

    async function applyConfigAction(label: string): Promise<void> {
      const action = page.getByRole("button", { name: label, exact: true });
      await expect(action).toBeVisible();
      await expect(action).toBeEnabled();
      await action.click();
      const dialog = page.getByRole("dialog", { name: `${label}?` });
      await expect(dialog).toBeVisible();
      const ackCheckbox = dialog.getByRole("checkbox");
      if ((await ackCheckbox.count()) > 0) {
        await ackCheckbox.check();
      }
      const responsePromise = page.waitForResponse(
        (response) =>
          response.url().includes("/api/config/patch/apply") &&
          response.request().method() === "POST",
      );
      await dialog.getByRole("button", { name: label, exact: true }).click();
      const response = await responsePromise;
      expect(response.status()).toBe(200);
      await expect(dialog).not.toBeVisible({ timeout: 20_000 });
    }

    async function openTrafficEditor(cardTitle: string, dialogTitle: string) {
      await page.goto("/traffic");
      await expect(page.getByRole("heading", { name: "Global & Traffic Controls" })).toBeVisible();
      const heading = page.getByText(cardTitle, { exact: true }).first();
      const header = heading.locator("..");
      await header.getByRole("button", { name: "Edit" }).click();
      const dialog = page.getByRole("dialog", { name: dialogTitle });
      await expect(dialog).toBeVisible();
      return dialog;
    }

    async function expectNewListenerServing(): Promise<void> {
      await expect
        .poll(
          async () => {
            try {
              const response = await request.get(newTrafficURL, {
                headers: { Authorization: "", Host: "localhost" },
              });
              return response.status();
            } catch {
              return 0;
            }
          },
          { timeout: 20_000 },
        )
        .toBe(200);
      const response = await request.get(newTrafficURL, {
        headers: { Authorization: "", Host: "localhost" },
      });
      expect(await response.text()).toContain("Jul static OK");
    }

    await page.goto("/apps");
    await page.getByRole("button", { name: "New app", exact: true }).first().click();
    const appEditor = page.getByRole("dialog", { name: "New app / upstream" });
    await appEditor.getByLabel("App / upstream name").fill(appName);
    await appEditor.getByLabel("Address 1").fill("127.0.0.1:9292");
    await appEditor.getByRole("radio", { name: /New exact server/ }).check();
    await appEditor.getByLabel("Listener").fill(newListener);
    await appEditor.getByLabel("Server names").fill("localhost");
    await appEditor.getByLabel("Route path").fill("/");
    await waitForConfigQuiescence();
    await appEditor.getByRole("button", { name: /Review batch in editor/ }).click();
    await expect(page).toHaveURL(/\/config$/);
    await applyConfigAction("Apply live");
    await expectNewListenerServing();

    let baselineSnapshotID = "";
    await expect
      .poll(
        async () => {
          const response = await request.get("/api/config/history");
          if (response.status() !== 200) return "";
          const entries = z.array(HistoryEntrySchema).parse(await response.json());
          baselineSnapshotID = entries.find((entry) => !previousHistoryIDs.has(entry.id))?.id ?? "";
          return baselineSnapshotID;
        },
        { timeout: 20_000 },
      )
      .not.toBe("");

    const compression = await openTrafficEditor("Compression", "Edit compression");
    const compressionEnabled = compression.getByRole("checkbox", { name: "Enable compression" });
    if (!(await compressionEnabled.isChecked())) await compressionEnabled.check();
    // A zero Size is the configuration sentinel for the 1 KiB default after
    // authoritative serialize/reparse. Use an explicit 1-byte threshold so
    // this small fixture actually exercises the gzip data-plane path.
    await compression.getByLabel("Minimum response size").fill("1");
    await waitForConfigQuiescence();
    await compression.getByRole("button", { name: "Review changes" }).click();
    await expect(page).toHaveURL(/\/config$/);
    await applyConfigAction("Apply live");
    const compressed = await request.get(trafficURL, {
      headers: { Authorization: "", Host: "localhost", "Accept-Encoding": "gzip" },
    });
    expect(compressed.status()).toBe(200);
    expect(compressed.headers()["content-encoding"]).toBe("gzip");

    const limiter = await openTrafficEditor("Rate limiting", "Edit rate limiting");
    const limiterEnabled = limiter.getByRole("checkbox", { name: "Enable global rate limiting" });
    if (!(await limiterEnabled.isChecked())) await limiterEnabled.check();
    await limiter.getByLabel("Key").fill("ip");
    await limiter.getByLabel("Requests per second").fill("1");
    await limiter.getByLabel("Burst").fill("1");
    await waitForConfigQuiescence();
    await limiter.getByRole("button", { name: "Review changes" }).click();
    await expect(page).toHaveURL(/\/config$/);
    await applyConfigAction("Apply live");

    const statuses: number[] = [];
    for (let index = 0; index < 4; index += 1) {
      const limited = await request.get(trafficURL, {
        headers: { Authorization: "", Host: "localhost" },
      });
      statuses.push(limited.status());
    }
    expect(statuses).toContain(429);

    const limiterOff = await openTrafficEditor("Rate limiting", "Edit rate limiting");
    const limiterOffToggle = limiterOff.getByRole("checkbox", { name: "Enable global rate limiting" });
    if (await limiterOffToggle.isChecked()) await limiterOffToggle.uncheck();
    await waitForConfigQuiescence();
    await limiterOff.getByRole("button", { name: "Review changes" }).click();
    await expect(page).toHaveURL(/\/config$/);
    await applyConfigAction("Apply live");

    // log_format is hot-reloadable (#91): the slog handler encoding is a
    // swappable delegate, so this change applies live rather than staging.
    const globalEditor = await openTrafficEditor("Global settings", "Edit global settings");
    const logFormat = globalEditor.getByLabel("Log format");
    const currentFormat = await logFormat.inputValue();
    await logFormat.selectOption(currentFormat === "json" ? "text" : "json");
    await waitForConfigQuiescence();
    await globalEditor.getByRole("button", { name: "Review changes" }).click();
    await expect(page).toHaveURL(/\/config$/);
    await applyConfigAction("Apply live");

    // Snapshot after the (permanent) log_format apply and before the staged
    // restart below, so discarding the staged restart is checked against the
    // config it actually needs to restore.
    const preStageResp = await request.get("/api/config");
    expect(preStageResp.status()).toBe(200);
    const preStage = RawConfigSchema.parse(await preStageResp.json());
    const preStageRaw = preStage.raw ?? "";

    // #106 made max_conns genuinely hot on retained listeners. Keep this Phase 5
    // planned-restart exercise truthful by changing a socket-owned timeout instead:
    // read_timeout remains new_listener_only, so changing it on an already-bound
    // listener stages the whole candidate for restart.
    const limitsForStage = await openTrafficEditor("Limits & Timeouts", "Edit limits & timeouts");
    const readTimeout = limitsForStage.getByRole("textbox", { name: "Read timeout", exact: true });
    const currentReadTimeout = await readTimeout.inputValue();
    await readTimeout.fill(currentReadTimeout === "31s" ? "32s" : "31s");
    await waitForConfigQuiescence();
    await limitsForStage.getByRole("button", { name: "Review changes" }).click();
    await expect(page).toHaveURL(/\/config$/);
    await applyConfigAction("Save for next restart");
    await expect(page.getByText("Restart required — configuration staged")).toBeVisible();
    await expectStaticOK(request, "Jul static OK");

    const stagedLimits = await openTrafficEditor("Limits & Timeouts", "Edit limits & timeouts");
    const readTimeout2 = stagedLimits.getByRole("textbox", { name: "Read timeout", exact: true });
    const stagedReadTimeout = await readTimeout2.inputValue();
    await readTimeout2.fill(stagedReadTimeout === "33s" ? "34s" : "33s");
    await waitForConfigQuiescence();
    await stagedLimits.getByRole("button", { name: "Review changes" }).click();
    await expect(page).toHaveURL(/\/config$/);
    await applyConfigAction("Update staged configuration");
    await expect(page.getByText("Restart required — configuration staged")).toBeVisible();

    await page.getByRole("button", { name: "Discard staged configuration" }).click();
    await expect(page.getByText("Restart required — configuration staged")).not.toBeVisible({ timeout: 20_000 });
    await expect
      .poll(
        async () => {
          const response = await request.get("/api/config");
          if (response.status() !== 200) return "";
          return RawConfigSchema.parse(await response.json()).raw ?? "";
        },
        { timeout: 20_000 },
      )
      .toBe(preStageRaw);
    await expectStaticOK(request, "Jul static OK");

    // App creation intentionally stores a one-shot reopen selection so the
    // operator lands back on the exact created App after apply. Reuse that
    // authoritative restored drawer instead of trying to click through it.
    await page.goto("/apps");
    const appDetail = page.getByRole("dialog", { name: appName });
    await expect(appDetail).toBeVisible();
    await expect(appDetail).toContainText("Delete is blocked because 1 projected route still references this App");
    await expect(appDetail.getByRole("button", { name: "Delete App / upstream…" })).toBeDisabled();

    await page.goto("/routes");
    const listenerLabel = page.getByText(newListener, { exact: true }).first();
    const routeCard = listenerLabel.locator("xpath=ancestor::div[contains(@class,'rounded-lg')][1]");
    await routeCard.locator("tbody tr").first().click();
    const routeDetail = page.getByRole("dialog", { name: "prefix /" });
    await routeDetail.getByRole("button", { name: /Delete route prefix \/ from/ }).click();
    const routeDelete = page.getByRole("dialog", { name: "Remove this exact route?" });
    await waitForConfigQuiescence();
    await routeDelete.getByRole("button", { name: "Hand off deletion for apply review" }).click();
    await expect(page).toHaveURL(/\/config$/);
    await applyConfigAction("Apply live");

    await page.goto("/apps");
    await page.getByRole("button", { name: `Open App ${appName}` }).click();
    const deletableApp = page.getByRole("dialog", { name: appName });
    await deletableApp.getByRole("button", { name: "Delete App / upstream…" }).click();
    const appDelete = page.getByRole("dialog", { name: `Remove App/upstream ${appName}?` });
    await waitForConfigQuiescence();
    await appDelete.getByRole("button", { name: "Hand off deletion for apply review" }).click();
    await expect(page).toHaveURL(/\/config$/);
    await applyConfigAction("Apply live");

    await page.goto("/history");
    const historyRow = page.getByText(baselineSnapshotID, { exact: true }).locator("xpath=ancestor::tr");
    await historyRow.getByRole("button", { name: "Rollback" }).click();
    const rollbackDialog = page.getByRole("dialog", { name: "Roll back to this snapshot?" });
    await expect(rollbackDialog).toBeVisible();
    const rollbackButton = rollbackDialog.getByRole("button", { name: "Roll back", exact: true });
    // Rollback confirmation is intentionally gated on the async server-side
    // diff preview. Wait for that reviewed baseline, and prove the action
    // remains physically reachable even when the diff is taller than the viewport.
    await expect(rollbackButton).toBeEnabled({ timeout: 20_000 });
    await expect(rollbackButton).toBeInViewport();
    const rollbackResponse = page.waitForResponse(
      (response) =>
        response.url().includes("/api/config/rollback") && response.request().method() === "POST",
    );
    await rollbackButton.click();
    const rollback = await rollbackResponse;
    expect([200, 204]).toContain(rollback.status());

    await expect
      .poll(
        async () => {
          const response = await request.get("/api/config");
          if (response.status() !== 200) return "";
          return RawConfigSchema.parse(await response.json()).raw ?? "";
        },
        { timeout: 30_000 },
      )
      .toBe(initialRaw);
    await expectStaticOK(request, "Jul static OK");
  },
);
