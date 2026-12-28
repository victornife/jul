/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { createContext, useContext } from "react";
import { AskJulFindingContextSchema, type AskJulFindingContext } from "@/api/client.ts";
import type { Diagnosis } from "@/api/diagnosis.ts";
import type { AskJulSnapshot } from "@/features/help/askJulConversation.ts";

export interface DiagnosisHandoffValue {
  readonly diagnosis: Diagnosis | undefined;
  /** Removes only the attached finding; the Ask Jul conversation is kept. */
  readonly clearDiagnosis: () => void;
  readonly setDiagnosis: (diagnosis: Diagnosis) => void;
  /** The Ask Jul conversation kept while the operator visits Diagnose or another page. */
  readonly askJulConversation: AskJulSnapshot | undefined;
  readonly saveAskJulConversation: (snapshot: AskJulSnapshot | undefined) => void;
}

export function findingContextForAskJul(diagnosis: Diagnosis): AskJulFindingContext | undefined {
  if (diagnosis.freshness.state !== "current" || diagnosis.code === "evidence.permission_denied")
    return undefined;
  const evidence = diagnosis.evidence.filter((item) =>
    !(diagnosis.scope.question === "traffic" && item.type === "observed" && item.source === "pacing.runtime" && item.fact === "pool_sample" && item.pacing_pool),
  ).slice(0, 8).map((item) => {
    let factCode: string | undefined;
    if (item.type === "unavailable") factCode = "unavailable";
    else if (item.cache_policy) factCode = "cache_policy";
    else if (item.decision) factCode = "cache_decision";
    else if (item.fact === "outcome") factCode = "response_outcome";
    else if (item.fact === "attempt") factCode = "upstream_attempt";
    else if (item.fact === "responder") factCode = "upstream_responder";
    else if (
      item.traffic_decision?.decision === "refused" &&
      (item.traffic_decision.control === "download_pacing" ||
        item.traffic_decision.control === "upload_pacing")
    ) {
      const { control, reason, tier } = item.traffic_decision;
      const direction = control === "download_pacing" ? "download" : "upload";
      if (reason === `${direction}_admission_queue_full` ||
          reason === `${direction}_admission_timeout` ||
          reason === `${direction}_admission_unavailable`) {
        if (tier === "parent") factCode = "pacing_parent_refusal";
        else if (tier === "child") factCode = "pacing_child_refusal";
      }
    } else if (item.type === "simulated" && item.selected) factCode = "route_selection";
    else if (item.type === "simulated") factCode = "route_unavailable";
    return { kind: item.type, source_id: item.source, fact_code: factCode };
  });
  if (evidence.some((item) => !item.fact_code)) return undefined;
  const parsed = AskJulFindingContextSchema.safeParse({
    schema: diagnosis.schema,
    code: diagnosis.code,
    conclusion: diagnosis.conclusion,
    freshness: diagnosis.freshness.state,
    evidence,
  });
  if (!parsed.success || new TextEncoder().encode(JSON.stringify(parsed.data)).length > 4 * 1024)
    return undefined;
  return parsed.data;
}

export const DiagnosisHandoffContext = createContext<DiagnosisHandoffValue | undefined>(undefined);

export function useDiagnosisHandoff(): DiagnosisHandoffValue {
  const value = useContext(DiagnosisHandoffContext);
  if (!value) throw new Error("useDiagnosisHandoff must be used within DiagnosisHandoffProvider");
  return value;
}
