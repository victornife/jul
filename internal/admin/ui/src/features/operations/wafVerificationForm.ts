/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import {
  WAFAssetProofSchema,
  WAFVerificationReviewSchema,
  type WAFVerificationInput,
} from "@/api/diagnosis.ts";

export const emptyWAFVerification = {
  review: "", assets: "", recovery: false, apply_id: "", promotion_apply_id: "",
  activation: "", benign_observation: "", protection_observation: "", sibling_observation: "",
  sibling_route_id: "", expected_benign_status: "", expected_sibling_status: "",
};

export type WAFVerificationForm = typeof emptyWAFVerification;
export const referenceFields = [
  ["benign_observation", "Benign observation ID"],
  ["protection_observation", "Protection observation ID"],
  ["sibling_observation", "Sibling observation ID"],
  ["sibling_route_id", "Sibling stable route ID"],
] as const;

export function wafVerificationInput(form: WAFVerificationForm): WAFVerificationInput {
  const out: WAFVerificationInput = { recovery: form.recovery };
  if (form.review.trim()) out.review = WAFVerificationReviewSchema.parse(JSON.parse(form.review));
  if (form.recovery && form.assets.trim()) out.assets = WAFAssetProofSchema.parse(JSON.parse(form.assets));
  for (const key of ["apply_id", ...(form.recovery ? ["promotion_apply_id" as const] : []), ...referenceFields.map(([k]) => k)] as const) {
    const val = form[key].trim();
    if (val) out[key] = val;
  }
  for (const key of ["activation", "expected_benign_status", "expected_sibling_status"] as const) {
    const val = form[key].trim();
    if (!val || (form.recovery && key === "expected_benign_status")) continue;
    if (!/^[1-9][0-9]*$/.test(val) || !Number.isSafeInteger(Number(val))) throw new Error("Enter whole numbers.");
    out[key] = Number(val);
  }
  return out;
}
