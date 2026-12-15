/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { createContext, useContext } from "react";
import type { Diagnosis } from "@/api/client.ts";

export interface DiagnosisHandoffValue {
  readonly diagnosis: Diagnosis | undefined;
  readonly clearDiagnosis: () => void;
  readonly setDiagnosis: (diagnosis: Diagnosis) => void;
}

export const DiagnosisHandoffContext = createContext<DiagnosisHandoffValue | undefined>(undefined);

export function useDiagnosisHandoff(): DiagnosisHandoffValue {
  const value = useContext(DiagnosisHandoffContext);
  if (!value) throw new Error("useDiagnosisHandoff must be used within DiagnosisHandoffProvider");
  return value;
}
