/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { z } from "zod";
import {
  DiagnosisTargetSchema,
  PatchLifecycleSchema,
  PatchResultSchema,
  SharingPlanReportSchema,
  type Diagnosis,
} from "./client.ts";

const RouteCorrectionOperationSchema = z.object({
  op: z.literal("location_remove"),
  listen: z.string(),
  server_names: z.array(z.string()),
  match_type: z.literal("exact"),
  path: z.literal("/api/"),
});

const ProposalAuthoritySchema = z.object({
  config_authority: z.enum(["managed", "file_owned"]),
  config_authority_source: z.string(),
  config_state: z.string().optional(),
  drift: z.boolean(),
});

export const RouteCorrectionProposalSchema = z.object({
  schema: z.literal("jul.route-correction-proposal.v1"),
  action: z.enum(["review", "export"]),
  state: z.enum(["reviewed", "invalid", "blocked", "exported"]),
  finding_code: z.string(),
  request_id: z.string(),
  target: DiagnosisTargetSchema,
  authority: ProposalAuthoritySchema,
  base_version: z.string(),
  operation: RouteCorrectionOperationSchema.optional(),
  assessment: PatchResultSchema.extend({
    lifecycle: PatchLifecycleSchema,
    sharing: SharingPlanReportSchema.optional(),
  }),
  handoff: z.string(),
});
export type RouteCorrectionProposal = z.infer<typeof RouteCorrectionProposalSchema>;

export interface RouteCorrectionProposalInput {
  action: "review" | "export";
  finding: Diagnosis;
  base_version?: string;
  authority?: z.infer<typeof ProposalAuthoritySchema>;
}
