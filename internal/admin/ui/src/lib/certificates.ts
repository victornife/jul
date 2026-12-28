/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import type { CertProjection } from "@/api/client.ts";

export function certificateIdentity(cert: CertProjection): string {
  const names = cert.server_names.join(", ") || "unnamed certificate";
  return cert.listen ? `${names} (${cert.listen})` : names;
}

export function certificateHasNoLiveData(cert: CertProjection): boolean {
  return !cert.not_after;
}

export function certificateReviewPriority(cert: CertProjection): number {
  if (certificateHasNoLiveData(cert)) return 0;
  if (cert.error) return 1;
  if (cert.days_left !== undefined && cert.days_left < 0) return 2;
  if (cert.days_left !== undefined && cert.days_left <= 7) return 3;
  return 4;
}
