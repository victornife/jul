/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { useCallback, useEffect, useMemo, useState, type ReactNode } from "react";
import { UNAUTHORIZED_EVENT, type Diagnosis } from "@/api/client.ts";
import { DiagnosisHandoffContext } from "@/features/operations/diagnosisHandoff.ts";
import { usePermission } from "@/auth/usePermission.ts";

interface StoredFinding {
  readonly identityKey: string;
  readonly diagnosis: Diagnosis;
}

function identityKey(identity: ReturnType<typeof usePermission>["identity"]): string {
  if (!identity) return "anonymous";
  return JSON.stringify([
    identity.principal,
    identity.token_id,
    identity.role,
    [...identity.permissions].sort(),
  ]);
}

export function DiagnosisHandoffProvider({ children }: { readonly children: ReactNode }) {
  const { identity } = usePermission();
  const currentIdentityKey = identityKey(identity);
  const [stored, setStored] = useState<StoredFinding>();
  const clearDiagnosis = useCallback(() => {
    setStored(undefined);
  }, []);
  const setDiagnosis = useCallback(
    (diagnosis: Diagnosis) => {
      setStored({ identityKey: currentIdentityKey, diagnosis });
    },
    [currentIdentityKey],
  );
  const diagnosis = stored?.identityKey === currentIdentityKey ? stored.diagnosis : undefined;

  useEffect(() => {
    setStored(undefined);
  }, [currentIdentityKey]);

  useEffect(() => {
    window.addEventListener(UNAUTHORIZED_EVENT, clearDiagnosis);
    window.addEventListener("jul:credential-changed", clearDiagnosis);
    return () => {
      window.removeEventListener(UNAUTHORIZED_EVENT, clearDiagnosis);
      window.removeEventListener("jul:credential-changed", clearDiagnosis);
    };
  }, [clearDiagnosis]);

  const value = useMemo(
    () => ({ diagnosis, clearDiagnosis, setDiagnosis }),
    [diagnosis, clearDiagnosis, setDiagnosis],
  );
  return (
    <DiagnosisHandoffContext.Provider value={value}>{children}</DiagnosisHandoffContext.Provider>
  );
}
