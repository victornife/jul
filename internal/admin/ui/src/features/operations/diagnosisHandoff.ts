/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { createContext, useContext } from "react";
import type { Diagnosis } from "@/api/client.ts";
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

export const DiagnosisHandoffContext = createContext<DiagnosisHandoffValue | undefined>(undefined);

export function useDiagnosisHandoff(): DiagnosisHandoffValue {
  const value = useContext(DiagnosisHandoffContext);
  if (!value) throw new Error("useDiagnosisHandoff must be used within DiagnosisHandoffProvider");
  return value;
}
