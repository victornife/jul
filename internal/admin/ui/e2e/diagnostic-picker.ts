/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */
import { expect, type Page } from "@playwright/test";
import { diagnosticTools } from "../src/features/operations/diagnosticCatalog";
import type { DiagnoseQuestion } from "../src/api/client";

export async function selectDiagnostic(page: Page, id: DiagnoseQuestion) {
  const tool = diagnosticTools.find((entry) => entry.id === id);
  if (!tool) throw new Error(`Unknown diagnostic: ${id}`);
  const heading = page.getByRole("heading", { name: tool.label, level: 3, exact: true }).and(page.locator("[tabindex='-1']"));
  const search = page.getByRole("combobox", { name: "Find a diagnostic" });
  const change = page.getByRole("button", { name: "Change diagnostic", exact: true });
  await expect(search.or(change)).toBeVisible();
  if (await heading.isVisible()) return;
  if (await change.isVisible()) await change.press("Enter");
  await search.fill(tool.label);
  await search.press("ArrowDown");
  await search.press("Enter");
  await expect(heading).toBeVisible();
}
