/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { randomUUID } from "node:crypto";
import { unlink, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { once } from "node:events";
import { fileURLToPath } from "node:url";
import { expect, test } from "@playwright/test";
import { z } from "zod";
import { HistoryEntrySchema, RawConfigSchema } from "../src/api/client.ts";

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

test("Pacing pool Preview explains full reservations and the keyboard off-switch keeps them saved", async ({
  page,
  request,
}) => {
  test.setTimeout(120_000);
  const current = async () => {
    const response = await request.get("/api/traffic-controls");
    expect(response.ok()).toBe(true);
    return await response.json();
  };
  const prior = await current();
  const rawResponse = await request.get("/api/config");
  expect(rawResponse.ok()).toBe(true);
  const originalRaw = RawConfigSchema.parse(await rawResponse.json()).raw;
  if (!originalRaw) throw new Error("Unable to capture the fixture's baseline configuration");
  const payload = Buffer.alloc(64 * 1024, 7);
  const origin = createServer((_request, response) => response.end(payload));
  origin.listen(0, "127.0.0.1");
  await once(origin, "listening");
  const address = origin.address();
  if (!address || typeof address === "string") throw new Error("Missing fixture origin address");
  page.on("close", () => origin.close());
  const install = await request.post("/api/config/patch/apply", {
    data: {
      base_version: prior.base_version,
      ops: [
        {
          op: "download_pacing_set",
          download_pacing: { enabled: true, rate_bytes_per_second: 100000000, burst_bytes: 1048576, lend_unused_capacity: false },
        },
        ...Object.entries({ "media-lab": 60000000, "exports-lab": 40000000 }).map(
          ([subpool_name, reserved_rate_bytes_per_second]) => ({
            op: "download_pacing_subpool_set",
            subpool_name,
            subpool: { rate_bytes_per_second: 100000000, burst_bytes: 786432, reserved_rate_bytes_per_second },
          }),
        ),
        {
          op: "route_set_target",
          listen: "127.0.0.1:9292",
          server_names: ["localhost"],
          match_type: "prefix",
          path: "/e2e-upstream",
          target: `http://127.0.0.1:${String(address.port)}`,
        },
        {
          op: "location_set_download_pacing_subpool",
          listen: "127.0.0.1:9292",
          server_names: ["localhost"],
          match_type: "prefix",
          path: "/e2e-upstream",
          subpool_name: "media-lab",
        },
      ],
    },
  });
  expect(install.status(), await install.text()).toBe(200);
  const traffic = new AbortController();
  let interactiveProbes = 0;
  let bulkProbes = 0;
  const trafficFailure: unknown[] = [];
  const activeTraffic = (async () => {
    while (!traffic.signal.aborted) {
      const [interactive, bulk] = await Promise.all([
        fetch(new URL("e2e-mutate/", trafficURL), { signal: traffic.signal }),
        fetch(new URL("e2e-upstream", trafficURL), { signal: traffic.signal }),
      ]);
      if (!interactive.ok || !bulk.ok) {
        throw new Error(`Live pacing traffic failed: interactive=${interactive.status} bulk=${bulk.status}`);
      }
      const [, body] = await Promise.all([interactive.arrayBuffer(), bulk.arrayBuffer()]);
      if (!Buffer.from(body).equals(payload)) throw new Error("Live pacing response was corrupted");
      interactiveProbes++;
      bulkProbes++;
      await new Promise((resolve) => setTimeout(resolve, 25));
    }
  })().catch((error: unknown) => {
    if (!traffic.signal.aborted) trafficFailure.push(error);
  });
  try {
    await waitForConfigQuiescence();
    const expectPacedProgress = async () => {
      const precedingProbes = interactiveProbes;
      const poolBytes = async () => (await current()).download_pacing_runtime.subpools
        .find((pool: { name: string }) => pool.name === "media-lab").charged_bytes;
      const precedingBytes = await poolBytes();
      await expect.poll(poolBytes).toBeGreaterThan(precedingBytes);
      expect(interactiveProbes).toBeGreaterThan(precedingProbes);
      expect(trafficFailure).toEqual([]);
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
      const heading = page.getByText("Download pacing", { exact: true }).first();
      await heading.locator("..").getByRole("button", { name: "Edit" }).click();
      const dialog = page.getByRole("dialog", { name: "Edit download pacing" });
      const toggle = dialog.getByRole("checkbox", { name: "Use idle reserved capacity" });
      await toggle.focus();
      await expect(toggle).toBeFocused();
      await toggle.press("Space");
      if (enabled) await expect(toggle).toBeChecked();
      else await expect(toggle).not.toBeChecked();

      await dialog.getByRole("button", { name: "Review changes" }).click();
      await expect(page).toHaveURL(/\/config$/);
      const consequences = page.getByRole("region", { name: "Configuration consequences" });
      await expect(consequences.getByText(/One pool active:/)).toBeVisible();
      await consequences.getByText(/^More consequences/).press("Enter");
      await expect(
        consequences.getByText(/Named routes:.*\/e2e-upstream \[GET, HEAD\] -> media-lab.*Eligible direct-global routes:/),
      ).toBeVisible();
      await expect(consequences.getByText(
        enabled ? /0 bytes\/s unreserved under full reservation demand/ : /all saved reservations are dormant/,
      )).toBeVisible();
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
      expect(projection.download_pacing.lend_unused_capacity).toBe(enabled);
      expect(projection.download_pacing_runtime.lend_unused_capacity).toBe(enabled);
      expect(projection.download_pacing.subpools["media-lab"].reserved_rate_bytes_per_second).toBe(60000000);
      expect(projection.upload_pacing.lend_unused_capacity).toBe(prior.upload_pacing.lend_unused_capacity);
      expect(projection.upload_pacing_runtime.lend_unused_capacity).toBe(prior.upload_pacing_runtime.lend_unused_capacity);
      await expectPacedProgress();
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
    await expect.poll(async () => (await current()).download_pacing.lend_unused_capacity).toBe(true);
    await waitForConfigQuiescence();
    const reenabled = await current();
    expect(reenabled.download_pacing_runtime.lend_unused_capacity).toBe(true);
    expect(reenabled.download_pacing.subpools["media-lab"].reserved_rate_bytes_per_second).toBe(60000000);
    expect(reenabled.upload_pacing.lend_unused_capacity).toBe(prior.upload_pacing.lend_unused_capacity);
    await expectPacedProgress();

    await page.goto("/traffic");
    const poolEditor = page.getByRole("heading", { name: "Hard-capped pacing subpools" }).locator("../..");
    await poolEditor.getByLabel("Pool name (lowercase letters, digits, _ or -)").fill("media-lab");
    await poolEditor.getByLabel("Rate (bytes per second)", { exact: true }).fill("90000000");
    await poolEditor.getByLabel("Burst (bytes)").fill("786432");
    await expect(poolEditor.getByRole("alert")).toHaveText("This pool already exists. Select it to edit its settings.");
    await expect(poolEditor.getByRole("button", { name: "Save pool", exact: true })).toBeDisabled();
    const activity = page.getByText("Observed for named pools");
    await activity.focus();
    await activity.press("Enter");
    await expect(activity.locator("..").getByText("media-lab", { exact: true })).toBeVisible();
    await expect(page.getByText(/not proof of capacity reclaimed/)).toBeVisible();
    await expect(activity.locator("..").getByRole("link", { name: "Diagnose" })).toHaveAttribute(
      "href",
      "/operations/diagnose",
    );
  } finally {
    traffic.abort();
    await activeTraffic;
    origin.close();
    const baseline = await current();
    const restored = await request.post(`/api/config/apply?base_version=${encodeURIComponent(baseline.base_version)}`, {
      headers: { "Content-Type": "application/toml" },
      data: originalRaw,
    });
    expect(restored.status(), await restored.text()).toBe(200);
    await waitForConfigQuiescence();
  }
  expect(trafficFailure).toEqual([]);
  expect(interactiveProbes).toBeGreaterThan(3);
  expect(bulkProbes).toBe(interactiveProbes);
});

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
