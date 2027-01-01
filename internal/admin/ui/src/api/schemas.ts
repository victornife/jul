/**
 * Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { z } from "zod";

export const UpstreamFallbackSchema = z.object({
  upstream: z.string(),
  state: z.enum([
    "primary",
    "fallback",
    "stabilizing",
    "primary_probe",
    "emergency_primary",
    "none",
  ]),
  observed_at: z.string(),
  activated_at: z.string().optional(),
  primary_ready_since: z.string().optional(),
  discovery_state: z.enum([
    "authoritative_empty",
    "unobserved",
    "retained",
    "configured_seed",
    "preflight",
    "worker",
  ]),
  discovery_outcome: z.string().optional(),
});
