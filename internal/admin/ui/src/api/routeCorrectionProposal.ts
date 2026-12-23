/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { z } from "zod";
import { PatchLifecycleSchema, PatchResultSchema, SharingPlanReportSchema } from "./client.ts";
import { DiagnosisEvidenceSchema, DiagnosisTargetSchema, type Diagnosis } from "./diagnosis.ts";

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

const ProposalBaseSchema = z.object({
  finding_code: z.string(),
  request_id: z.string(),
  target: DiagnosisTargetSchema,
  authority: ProposalAuthoritySchema,
  base_version: z.string(),
  assessment: PatchResultSchema.extend({
    lifecycle: PatchLifecycleSchema,
    sharing: SharingPlanReportSchema.optional(),
  }),
  handoff: z.string(),
});

export const ProposalRecipeSchema = z.enum([
  "route_target",
  "http_health_path",
  "route_rate_limit",
  "backend_tls_server_name",
  "grpc_unary_mapping",
  "plugin_revision",
]);
const ProposalIntentSchema = z.object({
  owner_reference: z.string(),
  pool: z.string().optional(),
  member: z.string().optional(),
  readiness_path: z.string().optional(),
  server_name: z.string().optional(),
  rpc: z.string().optional(),
  rate: z.number().int().optional(),
  plugin_revision: z.object({
    history_id: z.string(),
    filename: z.string(),
    digest: z.string(),
  }).optional(),
});
export type ProposalRecipe = z.infer<typeof ProposalRecipeSchema>;
export type ProposalIntent = z.infer<typeof ProposalIntentSchema>;

const SelectiveProposalSchema = ProposalBaseSchema.extend({
  schema: z.literal("jul.selective-proposal.v1"),
  action: z.enum(["review", "export", "native_review"]),
  state: z.enum(["reviewed", "exported", "native_reviewed"]),
  selective: z.object({
    recipe: ProposalRecipeSchema,
    intent: ProposalIntentSchema,
    review_id: z.string(),
    edit: z.object({
      resource: z.string(),
      field: z.string(),
      before: z.string(),
      after: z.string(),
    }),
    evidence: z.array(DiagnosisEvidenceSchema),
    evidence_expires_at: z.string(),
    verification: z.string(),
    recovery: z.string(),
    route_consumers: z
      .array(
        z.object({
          route_id: z.string().optional(),
          listen: z.string(),
          server_names: z.array(z.string()),
          match: z.string(),
          path: z.string(),
        }),
      )
      .optional(),
  }),
  patch_operation: z
    .discriminatedUnion("op", [
      z.object({
        op: z.literal("plugin_set_revision"),
        plugin_revision: z.object({
          name: z.string(),
          path: z.string(),
          sha256: z.string().regex(/^[0-9a-f]{64}$/),
        }),
      }),
      z.object({
        op: z.literal("upstream_set_health_check"),
        upstream: z.string(),
        health_check: z.object({
          enabled: z.literal(true),
          type: z.literal("http"),
          path: z.string(),
          host: z.string().optional(),
          interval: z.string(),
          timeout: z.string(),
          healthy_threshold: z.number(),
          unhealthy_threshold: z.number(),
          expect_status: z.array(z.number()).optional(),
        }),
      }),
      z.object({
        op: z.literal("route_set_backend_tls_server_name"),
        listen: z.string(),
        server_names: z.array(z.string()),
        match_type: z.string(),
        path: z.string(),
        server_name: z.string(),
      }),
      z.object({
        op: z.literal("route_set_grpc_unary_mapping"),
        listen: z.string(),
        server_names: z.array(z.string()),
        match_type: z.string(),
        path: z.string(),
        unary_mapping: z.object({
          descriptor_sha256: z.string().regex(/^[0-9a-f]{64}$/),
          method: z.string(),
          path: z.string(),
          from_rpc: z.string(),
          to_rpc: z.string(),
        }),
      }),
      z.object({
        op: z.literal("route_set_rate_limit"),
        listen: z.string(),
        server_names: z.array(z.string()),
        match_type: z.string(),
        path: z.string(),
        rate_limit: z.object({
          enabled: z.literal(true),
          rate: z.number(),
          burst: z.number(),
          key: z.string(),
        }),
      }),
    ])
    .transform((op) => {
      if (op.op !== "upstream_set_health_check") return op;
      const { host, expect_status: statuses, ...policy } = op.health_check;
      return {
        ...op,
        health_check: {
          ...policy,
          ...(host !== undefined ? { host } : {}),
          ...(statuses !== undefined ? { expect_status: statuses } : {}),
        },
      };
    })
    .optional(),
  native_intent: z
    .object({
      schema: z.literal("jul.native-sharing-review-intent.v1"),
      route_id: z.string(),
      pool: z.string(),
      base_version: z.string(),
      authority: ProposalAuthoritySchema,
      target: DiagnosisTargetSchema,
      evidence_expires_at: z.string(),
      review_id: z.string(),
      warning: z.string(),
      retirement_bound: z.string(),
    })
    .optional(),
}).refine((p) => {
  if (p.state === "reviewed")
    return p.action === "review" && !p.native_intent && !p.patch_operation;
  if (p.selective.recipe === "route_target") {
    return (
      p.native_intent &&
      !p.patch_operation &&
      p.action === (p.state === "native_reviewed" ? "native_review" : "export")
    );
  }
  if (p.selective.recipe === "backend_tls_server_name") {
    return (
      p.state === "exported" &&
      p.action === "export" &&
      !p.native_intent &&
      p.patch_operation?.op === "route_set_backend_tls_server_name" &&
      p.patch_operation.server_name === p.selective.intent.server_name
    );
  }
  if (p.selective.recipe === "grpc_unary_mapping") {
    const op = p.patch_operation;
    const evidence = p.selective.evidence[0]?.grpc_outcome;
    return (
      p.state === "exported" &&
      p.action === "export" &&
      !p.native_intent &&
      op?.op === "route_set_grpc_unary_mapping" &&
      evidence?.mode === "transcoded" &&
      op.unary_mapping.descriptor_sha256 === evidence.descriptor_sha256 &&
      op.unary_mapping.from_rpc === evidence.rpc &&
      op.unary_mapping.to_rpc === p.selective.intent.rpc
    );
  }
  if (p.selective.recipe === "plugin_revision") {
    const op = p.patch_operation;
    const intent = p.selective.intent.plugin_revision;
    const pin = intent?.digest.trim().toLowerCase().replace(/^sha256:/, "");
    return p.state === "exported" && p.action === "export" && !p.native_intent &&
      op?.op === "plugin_set_revision" &&
      intent !== undefined && op.plugin_revision.sha256 === pin &&
      op.plugin_revision.path.split(/[/\\]/).at(-1) === intent.filename &&
      op.plugin_revision.name === p.selective.evidence[0]?.plugin_outcome?.plugin &&
      `sha256:${op.plugin_revision.sha256}` === p.selective.edit.after;
  }
  return (
    p.state === "exported" &&
    p.action === "export" &&
    !p.native_intent &&
    p.patch_operation?.op ===
      (p.selective.recipe === "http_health_path"
        ? "upstream_set_health_check"
        : "route_set_rate_limit")
  );
});

export const RouteCorrectionProposalSchema = z.discriminatedUnion("schema", [
  ProposalBaseSchema.extend({
    schema: z.literal("jul.route-correction-proposal.v1"),
    action: z.enum(["review", "export"]),
    state: z.enum(["reviewed", "invalid", "blocked", "exported"]),
    operation: RouteCorrectionOperationSchema.optional(),
  }),
  SelectiveProposalSchema,
]);
export type RouteCorrectionProposal = z.infer<typeof RouteCorrectionProposalSchema>;

export interface RouteCorrectionProposalInput {
  action: "review" | "export" | "native_review";
  finding: Diagnosis;
  base_version?: string;
  authority?: z.infer<typeof ProposalAuthoritySchema>;
  selective?: { recipe: ProposalRecipe; intent: ProposalIntent; review_id?: string };
}
