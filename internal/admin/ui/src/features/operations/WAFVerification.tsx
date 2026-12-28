/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import type { Diagnosis } from "@/api/diagnosis.ts";
import { referenceFields, type WAFVerificationForm } from "./wafVerificationForm.ts";

export function WAFVerificationFields({
  form, setForm,
}: {
  readonly form: WAFVerificationForm;
  readonly setForm: (v: WAFVerificationForm) => void;
}) {
  const field = (key: Exclude<keyof WAFVerificationForm, "recovery">, name: string, rows = 0) => (
    <label key={key} className={rows ? "sm:col-span-2" : ""}>
      {name}
      {rows
        ? <textarea rows={rows} maxLength={8192} value={form[key]} onChange={(e) => { setForm({ ...form, [key]: e.target.value }); }} />
        : <input maxLength={128} value={form[key]} onChange={(e) => { setForm({ ...form, [key]: e.target.value }); }} />}
    </label>
  );
  return (
    <>
      <p className="text-xs text-jul-muted sm:col-span-2">
        Use the signed review from jul waf evaluate. Publish separately using the managed or file-owner workflow;
        this check does not replay traffic or change configuration.
      </p>
      {field("review", "Signed WAF review JSON", 4)}
      <label className="sm:col-span-2">
        <input type="checkbox" checked={form.recovery} onChange={(e) => { setForm({ ...form, recovery: e.target.checked }); }} />{" "}
        Verify exact recovery
      </label>
      {field("apply_id", form.recovery ? "Managed rollback receipt ID" : "Managed publication receipt ID")}
      {field("activation", "File-owner activation")}
      {form.recovery ? field("promotion_apply_id", "Previous managed publication receipt ID") : null}
      {form.recovery ? field("assets", "Signed native asset proof JSON", 3) : null}
      <p className="text-xs text-jul-muted sm:col-span-2">
        Independently send benign, protection and sibling requests with X-Jul-WAF-Observation: 1.
        The benign and protection requests must match the reviewed fixture inputs, including any inspected request body.
        Supply the returned observation IDs and check the intended origins separately.
      </p>
      {referenceFields.map(([key, name]) => field(key, name))}
      {form.recovery ? null : field("expected_benign_status", "Expected benign HTTP status")}
      {field("expected_sibling_status", "Expected sibling HTTP status")}
    </>
  );
}

export function WAFVerificationFinding({ result: v }: { readonly result: NonNullable<Diagnosis["waf_verification"]> }) {
  const postconditions = [
    ["Evaluation", v.evaluation], ["Publication", v.publication], ["Installed policy", v.installed_policy],
    ...(v.previous_policy ? [["Previous candidate", v.previous_policy] as const] : []),
    ["Assets", v.assets], ["Benign exchange", v.benign_exchange], ["Protection control", v.protection_control],
    ["Sibling control", v.sibling_control],
  ] as const;
  return (
    <section aria-label="WAF verification postconditions">
      <h3>WAF verification: {v.state.replaceAll("_", " ")}</h3>
      <p>{v.authority} authority · activation {v.activation ?? "unknown"}</p>
      <dl>
        {postconditions.map(([label, value]) => (
          <div key={label}><dt>{label}</dt><dd>{value.replaceAll("_", " ")}</dd></div>
        ))}
      </dl>
    </section>
  );
}
