/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { useCallback, useEffect, useMemo, useState, type ReactNode } from "react";
import { UNAUTHORIZED_EVENT, type Diagnosis } from "@/api/client.ts";
import { DiagnosisHandoffContext } from "@/features/operations/diagnosisHandoff.ts";
import { usePermission } from "@/auth/usePermission.ts";
import type { AskJulSnapshot } from "@/features/help/askJulConversation.ts";

interface Scoped<T> {
  readonly identityKey: string;
  readonly value: T;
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
  const [stored, setStored] = useState<Scoped<Diagnosis>>();
  const [conversation, setConversation] = useState<Scoped<AskJulSnapshot>>();
  const clearDiagnosis = useCallback(() => {
    setStored(undefined);
  }, []);
  const clearAll = useCallback(() => {
    setStored(undefined);
    setConversation(undefined);
  }, []);
  const setDiagnosis = useCallback(
    (diagnosis: Diagnosis) => {
      setStored({ identityKey: currentIdentityKey, value: diagnosis });
    },
    [currentIdentityKey],
  );
  const saveAskJulConversation = useCallback(
    (snapshot: AskJulSnapshot | undefined) => {
      setConversation(snapshot ? { identityKey: currentIdentityKey, value: snapshot } : undefined);
    },
    [currentIdentityKey],
  );
  const diagnosis = stored?.identityKey === currentIdentityKey ? stored.value : undefined;
  const askJulConversation =
    conversation?.identityKey === currentIdentityKey ? conversation.value : undefined;

  useEffect(() => {
    clearAll();
  }, [currentIdentityKey, clearAll]);

  useEffect(() => {
    window.addEventListener(UNAUTHORIZED_EVENT, clearAll);
    window.addEventListener("jul:credential-changed", clearAll);
    return () => {
      window.removeEventListener(UNAUTHORIZED_EVENT, clearAll);
      window.removeEventListener("jul:credential-changed", clearAll);
    };
  }, [clearAll]);

  const value = useMemo(
    () => ({
      diagnosis,
      clearDiagnosis,
      setDiagnosis,
      askJulConversation,
      saveAskJulConversation,
    }),
    [diagnosis, clearDiagnosis, setDiagnosis, askJulConversation, saveAskJulConversation],
  );
  return (
    <DiagnosisHandoffContext.Provider value={value}>{children}</DiagnosisHandoffContext.Provider>
  );
}
