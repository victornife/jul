/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { z } from "zod";
import { UpstreamFallbackSchema } from "./schemas.ts";

export const DiagnosisTargetSchema = z.object({
  kind: z.string().optional(),
  serving_version: z.string().optional(),
  boot_id: z.string().optional(),
  generation: z.number().optional(),
});
export type DiagnosisTarget = z.infer<typeof DiagnosisTargetSchema>;

export const WAFEvaluationContextSchema = z.object({
  schema: z.literal("jul.waf-evaluation-context.v1"),
  target: DiagnosisTargetSchema,
  event_id: z.string(),
  policy_digest: z.string(),
  scope: z.string(),
  expires_at: z.string(),
  binding: z.string().min(1),
  before_binding: z.string().optional(),
  before: z
    .object({
      activation: z.number(),
      authority: z.string(),
      route_id: z.string(),
      listen: z.string(),
      route_binding: z.string(),
      rule_binding: z.string(),
      raw_version: z.string(),
      external_digest: z.string(),
      asset_state: z.string(),
      asset_set: z.string(),
      outcome: z.string(),
      status: z.number(),
    })
    .optional(),
});
export type WAFEvaluationContext = z.infer<typeof WAFEvaluationContextSchema>;

export const WAFVerificationReviewSchema = z.object({
  context: WAFEvaluationContextSchema,
  candidate_version: z.string(),
  candidate_raw_version: z.string(),
  candidate_policy: z.string(),
  candidate_external: z.string(),
  candidate_asset_state: z.string(),
  candidate_asset_set: z.string(),
  benign_control: z.string(),
  restored_benign_control: z.string().optional(),
  protection_control: z.string(),
  evaluation: z.string(),
  evaluated_at: z.string(),
  expires_at: z.string(),
  binding: z.string(),
});

export const WAFAssetProofSchema = z.object({
  review_binding: z.string(),
  started_at: z.string(),
  checked_at: z.string(),
  state: z.string(),
  asset_state: z.string(),
  asset_set: z.string(),
  binding: z.string(),
});

export interface WAFVerificationInput {
  review?: z.infer<typeof WAFVerificationReviewSchema>;
  assets?: z.infer<typeof WAFAssetProofSchema>;
  recovery?: boolean;
  apply_id?: string;
  promotion_apply_id?: string;
  activation?: number;
  benign_observation?: string;
  protection_observation?: string;
  sibling_observation?: string;
  sibling_route_id?: string;
  expected_benign_status?: number;
  expected_sibling_status?: number;
}

export const DiagnosisEvidenceSchema = z.object({
  type: z.enum(["simulated", "observed", "unavailable"]),
  source: z.string(),
  fact: z
    .enum([
      "outcome",
      "attempt",
      "responder",
      "decision",
      "apply_receipt",
      "serving_status",
      "pending_restart",
      "certificate_selection",
      "handshake_check",
      "renewal_observation",
      "grpc_outcome",
      "plugin_outcome",
      "candidate_plugin_rejected",
      "pool_sample",
    ])
    .optional(),
  against: z.string().optional(),
  selected: z
    .object({
      listen: z.string(),
      match_type: z.string(),
      match: z.string(),
      action: z.string(),
      target: z.string().optional(),
      upstream: z.string().optional(),
    })
    .optional(),
  candidates: z.number().optional(),
  request_id: z.string().optional(),
  route_id: z.string().optional(),
  method: z.string().optional(),
  host: z.string().optional(),
  path: z.string().optional(),
  status: z.number().optional(),
  upstream_reason: z.string().optional(),
  time: z.string().optional(),
  detail: z.string().optional(),
  generation: z.number().optional(),
  attempts_total: z.number().optional(),
  attempts_truncated: z.boolean().optional(),
  upstream_not_attempted: z.enum(["admission_rejected", "no_eligible_backend"]).optional(),
  attempt: z
    .object({
      n: z.number(),
      backend: z.string(),
      outcome: z.string(),
      status: z.number().optional(),
      tls_failure: z.string().optional(),
    })
    .optional(),
  responder: z.string().optional(),
  pool_health: z
    .object({
      members: z.number(),
      dynamic: z.boolean(),
      probe_interval_ms: z.number(),
      fallback: UpstreamFallbackSchema.optional(),
    })
    .optional(),
  member_health: z
    .object({
      backend: z.string(),
      active: z.string(),
      circuit: z.string(),
      at_capacity: z.boolean(),
      maintenance: z.boolean().optional(),
      backup: z.boolean().optional(),
      eligible: z.boolean(),
      probe_passed: z.boolean().optional(),
      probe_http_status: z.number().optional(),
      probe_policy_bound: z.boolean().optional(),
      probe_direct_passes: z.number().int().nonnegative().optional(),
      probe_direct_failures: z.number().int().nonnegative().optional(),
      probe_direct_pass_since: z.string().optional(),
      probe_direct_fail_since: z.string().optional(),
    })
    .optional(),
  traffic_decision: z
    .object({
      control: z.string(),
      phase: z.string(),
      decision: z.string(),
      category: z.string(),
      route_policy_bound: z.boolean().optional(),
      direction: z.enum(["download", "upload"]).optional(),
      tier: z.enum(["parent", "child"]).optional(),
      reason: z
        .enum([
          "download_admission_queue_full",
          "download_admission_timeout",
          "download_admission_unavailable",
          "upload_admission_queue_full",
          "upload_admission_timeout",
          "upload_admission_unavailable",
          "admission_rejected",
          "download_transition",
          "download_unavailable",
          "download_unsupported_request",
          "download_unsupported_method",
          "upload_transition",
          "upload_unavailable",
          "upload_unsupported_request",
          "upload_unsupported_deadline",
          "upload_unsupported_method",
        ])
        .optional(),
      pool: z
        .string()
        .regex(/^[a-z][a-z0-9_-]{0,31}$/)
        .optional(),
      freshness: z.literal("current").optional(),
    })
    .optional(),
  pacing_pool: z
    .object({
      direction: z.enum(["download", "upload"]),
      pool: z.string(),
      lend_unused_capacity: z.boolean(),
      reserved_rate_bytes_per_second: z.number().nonnegative(),
      reserved_demand_ready_events: z.number().int().nonnegative(),
      last_reserved_demand_ready_at: z.string().optional(),
      share_reduction_freshness: z.enum(["current", "stale", "unavailable"]).optional(),
      share_reduction_window_seconds: z.number().int().positive().optional(),
      last_share_reduction_at: z.string().optional(),
      shared_rate_reduction_bytes_per_second: z.number().positive().optional(),
    })
    .optional(),
  waf_event: z
    .object({
      event_id: z.string(),
      evaluation_scope: z.string().optional(),
      outcome: z.string(),
      mode: z.string(),
      enforcement: z.string().optional(),
      decision: z.string().optional(),
      policy_digest: z.string(),
      external_digest: z.string().optional(),
      route_id: z.string().optional(),
      listen: z.string().optional(),
      phases_evaluated: z.array(z.string()),
      would_interrupt: z.boolean(),
      origin_reached: z.boolean(),
      origin_status: z.number().optional(),
      client_status: z.number().optional(),
      partial_response_delivered: z.boolean(),
      historical: z.boolean().optional(),
    })
    .optional(),
  grpc_outcome: z
    .object({
      mode: z.enum(["native", "transcoded"]),
      outcome: z.string(),
      rpc: z.string().optional(),
      descriptor_sha256: z.string().optional(),
      grpc_status: z.string().optional(),
      backend: z.string().optional(),
    })
    .optional(),
  cache_policy: z
    .object({
      enabled: z.boolean(),
      route: z.boolean(),
      action_cacheable: z.boolean(),
      method_cacheable: z.boolean(),
      cookie_bypass: z.boolean(),
      decision_samples: z.boolean(),
    })
    .optional(),
  plugin_outcome: z
    .object({
      plugin: z.string(),
      digest: z.string(),
      abi: z.string(),
      phase: z.enum(["request", "response"]),
      outcome: z.enum(["guest_exit", "unattributed_call_failure"]),
    })
    .optional(),
  decision: z
    .object({
      reason: z.string(),
      stage: z.string(),
      has_query: z.boolean().optional(),
      for_request: z.boolean().optional(),
      background: z.boolean().optional(),
    })
    .optional(),
});
export type DiagnosisEvidence = z.infer<typeof DiagnosisEvidenceSchema>;

const DiagnosisReloadPhaseSchema = z.object({
  status: z.enum(["ok", "failed", "timed_out", "skipped", "not_run"]),
  duration_ms: z.number().optional(),
});

const DiagnosisPendingStageSchema = z.object({
  state: z.string(),
  staged_at: z.string().optional(),
  staged_version: z.string().optional(),
  version_comparison: z.string().optional(),
  subsystems: z.array(z.string()).optional(),
});

export const DiagnosisReloadSchema = z.object({
  apply_id: z.string(),
  receipt_available: z.boolean(),
  state: z.string(),
  operation: z.string().optional(),
  mode: z.string().optional(),
  outcome: z
    .enum([
      "applied_live",
      "applied_degraded",
      "no_change",
      "not_applied",
      "saved_not_live",
      "staged",
      "owned_not_serving",
    ])
    .optional(),
  terminal: z.boolean(),
  started_at: z.string().optional(),
  completed_at: z.string().optional(),
  deadline: z.string().optional(),
  persisted: z.boolean(),
  published: z.boolean(),
  publication_activation: z.number().optional(),
  persisted_version: z.string().optional(),
  desired_version: z.string().optional(),
  serving_version: z.string().optional(),
  timed_out: z.boolean().optional(),
  timed_out_phase: z.string().optional(),
  failed_phase: z.string().optional(),
  plugin_failure: z
    .object({
      plugin: z.string(),
      abi: z.string().optional(),
      digest: z.string().optional(),
      outcome: z.string(),
    })
    .optional(),
  current_authority: z.string().optional(),
  authority_source: z.string().optional(),
  authority_state: z.string().optional(),
  http: DiagnosisReloadPhaseSchema.optional(),
  stream: DiagnosisReloadPhaseSchema.optional(),
  admin: DiagnosisReloadPhaseSchema.optional(),
  serving_relation: z.string(),
  pending_restart: DiagnosisPendingStageSchema.optional(),
});
export type DiagnosisReload = z.infer<typeof DiagnosisReloadSchema>;

const DiagnosisSelectionSchema = z.object({
  listen: z.string(),
  server_names: z.array(z.string()).optional(),
  server_index: z.number().optional(),
  location_index: z.number().optional(),
  route_id: z.string().optional(),
  match_type: z.string(),
  match: z.string(),
  action: z.string(),
  target: z.string().optional(),
  upstream: z.string().optional(),
});

export const DiagnosisDiskSchema = z.object({
  relation: z.enum(["route_equivalent", "route_divergent", "unknown"]),
  source: z.enum(["saved_configuration", "configuration_source"]),
  config_authority: z.enum(["managed", "file_owned"]),
  source_version: z.string().optional(),
  serving_base_version: z.string().optional(),
  source_selection: DiagnosisSelectionSchema.optional(),
  serving_selection: DiagnosisSelectionSchema.optional(),
  source_state: z.enum(["selected", "no_match", "indeterminate", "unavailable"]),
  serving_state: z.enum(["selected", "no_match", "indeterminate", "unavailable"]),
});
export type DiagnosisDisk = z.infer<typeof DiagnosisDiskSchema>;

const TriageScopeSchema = z.object({
  kind: z.enum(["node", "listener", "pool", "route", "bucket"]),
  name: z.string().optional(),
  scheme: z.enum(["http", "https"]).optional(),
  listener: z.string().optional(),
});
const TriageImpactSchema = z.object({
  requests: z.number(),
  http_5xx: z.number(),
  affected: z.number(),
  failures: z.array(z.object({ class: z.string(), requests: z.number() })),
  last_classified_failure: z.string().optional(),
  last_failure_at: z.string().optional(),
});
const TriageRankSchema = z.object({ scope: TriageScopeSchema, impact: TriageImpactSchema });
const DiagnosisTriageSchema = z.object({
  scope: TriageScopeSchema,
  state: z.string(),
  fallback: z.string().optional(),
  owner: z.string(),
  population: z.string(),
  activation_id: z.number(),
  window: z
    .object({
      start: z.string(),
      end: z.string(),
      impact: TriageImpactSchema,
      ranked: z.array(TriageRankSchema).optional(),
      buckets: z.array(TriageRankSchema).optional(),
      ranking_state: z.string().optional(),
    })
    .optional(),
  pool: z
    .object({
      name: z.string(),
      scheme: z.string(),
      owner: z.string(),
      state: z.string(),
      captured_at: z.string(),
      members: z.number(),
      eligible: z.number().optional(),
      active: z.number(),
      max_active: z.number(),
      pending: z.number(),
      max_pending: z.number(),
    })
    .optional(),
});
export type DiagnosisTriage = z.infer<typeof DiagnosisTriageSchema>;

const DiagnosisChangeCheckSchema = z.object({
  time: z.string(),
  completed_at: z.string().optional(),
  response_source: z.literal("upstream").optional(),
  route_id: z.string(),
  request_id: z.string(),
  status: z.number(),
  generation: z.number(),
});
const DiagnosisChangeSchema = z.object({
  state: z.string(),
  config_authority: z.enum(["file_owned", "managed"]),
  activation_id: z.number(),
  original: DiagnosisReloadSchema.optional(),
  recovery: DiagnosisReloadSchema.optional(),
  disk: DiagnosisDiskSchema.optional(),
  history: z.object({ snapshot_id: z.string(), apply_id: z.string() }).optional(),
  route: DiagnosisTriageSchema.optional(),
  control: DiagnosisTriageSchema.optional(),
  route_check: DiagnosisChangeCheckSchema.optional(),
  prior_check: DiagnosisChangeCheckSchema.optional(),
  control_check: DiagnosisChangeCheckSchema.optional(),
});

const DiagnosisAuthSchema = z.object({
  owner: z.literal("auth.route"),
  state: z.enum(["observed", "quiet", "expired"]),
  activation_id: z.number(),
  listener: z.string().optional(),
  egress_policy: z.enum(["enforced", "disabled", "unavailable"]).optional(),
  egress_generation: z.number().optional(),
  window_start: z.string(),
  window_end: z.string(),
  retention_seconds: z.number(),
  checks: z.array(
    z.object({
      stage: z.enum(["cidr", "basic", "jwt", "jwks_refresh", "forward_auth"]),
      state: z.enum(["observed", "not_observed"]),
      outcomes: z.array(z.object({ reason: z.string(), count: z.number().int().positive() })),
    }),
  ),
});

const DiagnosisPressureSchema = z.object({
  process: z
    .object({
      source: z.string(),
      sampled_at: z.string(),
      rss_bytes: z.number().optional(),
      descriptor_kind: z.string(),
      open_descriptors: z.number().optional(),
      descriptor_limit: z.number().optional(),
      descriptor_headroom: z.number().optional(),
      descriptor_state: z.string(),
      descriptor_limit_source: z.string(),
    })
    .optional(),
  inspection: z
    .object({
      source: z.string(),
      sampled_at: z.string(),
      limits_version: z.number(),
      mode: z.string(),
      max_accounted_bytes: z.number(),
      used_accounted_bytes: z.number(),
      max_evaluations: z.number(),
      active_evaluations: z.number(),
      queued_evaluations: z.number(),
      decisions_since_boot: z.array(
        z.object({ reason: z.string(), refused: z.number(), would_refuse: z.number() }),
      ),
    })
    .optional(),
});

const DiagnosisAdmissionSchema = z.object({
  activation_id: z.number(),
  transports: z.array(
    z.object({
      transport: z.enum(["tcp", "quic"]),
      source: z.string(),
      state: z.string(),
      queue: z
        .object({
          limit: z.number(),
          active: z.number(),
          waiting: z.number(),
          queued: z.number(),
          window_start: z.string(),
          sampled_at: z.string(),
        })
        .optional(),
    }),
  ),
});

const DiagnosisDiscoverySchema = z.object({
  source: z.string(),
  provider: z.string().optional(),
  worker: z.number().optional(),
  egress_generation: z.number().optional(),
  activation_id: z.number(),
  sampled_at: z.string(),
  consul_compiled: z.boolean(),
  kubernetes_compiled: z.boolean(),
  refreshing: z.boolean(),
  latest_outcome: z.string().optional(),
  latest_finished_at: z.string().optional(),
  accepted_at: z.string().optional(),
  accepted_age_ms: z.number().optional(),
  accepted_membership_changed: z.boolean().optional(),
  recovered_at: z.string().optional(),
  fallback: UpstreamFallbackSchema.optional(),
  membership: z
    .object({
      source: z.string(),
      retained: z.boolean(),
      empty_installed_at: z.string().optional(),
      total: z.number(),
      truncated: z.boolean(),
      eligible: z.number().optional(),
      ordinary_eligible: z.number().optional(),
      probe_eligible: z.number().optional(),
      samples: z.array(
        z.object({
          active: z.string(),
          circuit: z.string(),
          at_capacity: z.boolean(),
          eligible: z.boolean(),
        }),
      ),
    })
    .optional(),
});

const DiagnosisHTTP3Schema = z.object({
  activation_id: z.number(),
  compiled: z.boolean(),
  listeners: z.array(z.string()),
  more_listeners: z.boolean().optional(),
  listener: z
    .object({
      source: z.string(),
      listen: z.string(),
      tls: z.boolean(),
      configured: z.boolean(),
      quic_state: z.string(),
      alt_svc: z.enum(["none", "advertise", "clear"]),
      failure: z.string().optional(),
      failed_at: z.string().optional(),
      window_seconds: z.number(),
      tcp_observation: z.string(),
      http3_observation: z.string(),
      certificate_verdict: z.string().optional(),
      observations: z.array(
        z.object({
          protocol: z.enum(["http/1.1", "h2", "h3"]),
          activation_id: z.number(),
          connection_activation_id: z.number().optional(),
          state: z.string(),
          time: z.string(),
        }),
      ),
    })
    .optional(),
});

const StreamScopeSchema = z.object({
  transport: z.enum(["grpc", "tcp", "udp"]),
  listen: z.string(),
  route_id: z.string().optional(),
  pool: z.string().optional(),
  pool_scheme: z.enum(["http", "https"]).optional(),
  match: z.string().optional(),
  withdrawn: z.boolean().optional(),
  occupancy: z
    .object({ active: z.number(), pending: z.number(), cap: z.number().optional() })
    .optional(),
  pool_state: z
    .object({
      members: z.number(),
      active: z.number(),
      pending: z.number(),
      cap: z.number().optional(),
    })
    .optional(),
});
export type NativeStreamScope = z.infer<typeof StreamScopeSchema>;

const StreamPopulationSchema = z.object({
  scope: StreamScopeSchema,
  transport: z.enum(["grpc", "tcp", "udp"]),
  activation: z.number().optional(),
  generation: z.number().optional(),
  freshness: z.enum(["current", "superseded", "unknown"]),
  phase: z.enum(["active", "terminal"]),
  stage: z.string(),
  outcome: z.string().optional(),
  reason: z.string().optional(),
  selection: z.string().optional(),
  grpc_status: z.string().optional(),
  dispatched: z.boolean(),
  count: z.number(),
  up: z.number(),
  down: z.number(),
  reused: z.number(),
  dial_attempts: z.number().optional(),
  dial_failures: z.number().optional(),
  last_dial_failure: z.string().optional(),
  decision_provenance: z.string().optional(),
});
export type NativeStreamPopulation = z.infer<typeof StreamPopulationSchema>;

const LongLivedSchema = z.object({
  owner: z.string(),
  state: z.string(),
  activation: z.number().optional(),
  window_seconds: z.number(),
  active_capacity: z.number(),
  recent_capacity: z.number(),
  active_omitted: z.number(),
  recent_ring_wrapped: z.boolean(),
  scope_limit_reached: z.boolean(),
  installed: z.array(StreamScopeSchema),
  population: z.array(StreamPopulationSchema),
  exact: StreamPopulationSchema.extend({
    reference: z.string(),
    backend: z.string().optional(),
    started_at: z.string(),
    ended_at: z.string().optional(),
    input_eof: z.boolean(),
    upstream_headers: z.boolean(),
    timeout_advertised: z.boolean(),
  }).optional(),
});
export type LongLivedDiagnosis = z.infer<typeof LongLivedSchema>;

export const DiagnosisSchema = z.object({
  schema: z.literal("jul.diagnosis.v1"),
  code: z.string(),
  conclusion: z.enum(["observed", "likely", "unknown"]),
  summary: z.string(),
  scope: z.object({
    method: z.string(),
    scheme: z.enum(["http", "https"]).optional(),
    host: z.string(),
    path: z.string(),
    listen: z.string().optional(),
    request_id: z.string().optional(),
    intended_target: z.string().optional(),
    question: z
      .enum([
        "route",
        "cache",
        "upstream",
        "traffic",
        "pacing_pool",
        "waf",
        "waf_verify",
        "reload",
        "disk",
        "tls",
        "backend_tls",
        "grpc",
        "grpc_stream",
        "stream",
        "triage",
        "lifecycle",
        "change",
        "auth",
        "pressure",
        "admission",
        "discovery",
        "http3",
      ])
      .optional(),
    sni: z.string().optional(),
    tls_check: z.boolean().optional(),
    apply_id: z.string().optional(),
    pool: z.string().optional(),
    pool_scheme: z.enum(["http", "https"]).optional(),
    pacing_direction: z.enum(["download", "upload"]).optional(),
    route_id: z.string().optional(),
    event_id: z.string().optional(),
    trace_id: z.string().optional(),
    window_seconds: z.number().optional(),
    transport: z.enum(["tcp", "udp"]).optional(),
    stream_ref: z.string().optional(),
  }),
  simulation: z.object({ intent: z.string() }),
  attribution: z.string(),
  target: DiagnosisTargetSchema,
  evidence: z.array(DiagnosisEvidenceSchema),
  reload: DiagnosisReloadSchema.optional(),
  disk: DiagnosisDiskSchema.optional(),
  triage: DiagnosisTriageSchema.optional(),
  change: DiagnosisChangeSchema.optional(),
  waf_verification: z
    .object({
      state: z.string(),
      authority: z.string().optional(),
      activation: z.number().optional(),
      evaluation: z.string(),
      publication: z.string(),
      installed_policy: z.string(),
      previous_policy: z.string().optional(),
      assets: z.string(),
      benign_exchange: z.string(),
      protection_control: z.string(),
      sibling_control: z.string(),
      observation_capacity: z.number().optional(),
      observation_ttl_seconds: z.number().optional(),
    })
    .optional(),
  auth: DiagnosisAuthSchema.optional(),
  pressure: DiagnosisPressureSchema.optional(),
  admission: DiagnosisAdmissionSchema.optional(),
  discovery: DiagnosisDiscoverySchema.optional(),
  http3: DiagnosisHTTP3Schema.optional(),
  long_lived: LongLivedSchema.optional(),
  lifecycle: z
    .object({
      route_id: z.string().optional(),
      last_observed_stage: z.string(),
      status: z.number().optional(),
      terminal_state: z.string(),
      dispatch_state: z.string(),
      cache_state: z.string(),
      waf_state: z.string(),
      attempts_total: z.number(),
      attempts: z
        .array(
          z.object({
            n: z.number(),
            backend: z.string(),
            outcome: z.string(),
            status: z.number().optional(),
            tls_failure: z.string().optional(),
          }),
        )
        .optional(),
      responder: z.string().optional(),
    })
    .optional(),
  cache_tool_context: z
    .object({
      host: z.string().min(1),
      route_id: z.string().min(1),
      tag_ingestion_enabled: z.boolean().optional(),
    })
    .optional(),
  cache_purge_review: z
    .object({
      token: z.string().min(1),
      selector: z.object({
        kind: z.literal("exact_url"),
        url: z.string(),
        route_id: z.string(),
      }),
    })
    .optional(),
  tls: z
    .object({
      intent: z.string(),
      handshake: z.string(),
      leaf_sha256: z.string().optional(),
      not_before: z.string().optional(),
      not_after: z.string().optional(),
      name_matches: z.boolean().optional(),
      client_auth: z
        .object({
          mode: z.string(),
          ca_entries: z.number(),
          crls: z.number(),
          san_entries: z.number(),
          shared_listener: z.boolean(),
          has_protected_locations: z.boolean(),
          route_requires_client_cert: z.boolean().optional(),
          http3: z.string(),
          state: z.string(),
          truncated: z.boolean().optional(),
          observations: z
            .array(
              z.object({
                time: z.string(),
                stage: z.string(),
                transport: z.string(),
                protocol: z.string().optional(),
                outcome: z.string(),
              }),
            )
            .optional(),
        })
        .optional(),
    })
    .optional(),
  backend_tls: z
    .object({
      source: z.string(),
      transport: z.string(),
      policy_source: z.string(),
      ca_mode: z.string(),
      server_name: z.string().optional(),
      peer_identity_count: z.number(),
      min_version: z.string(),
      verification_disabled: z.boolean(),
      client_installed: z.boolean(),
      client_not_before: z.string().optional(),
      client_not_after: z.string().optional(),
      state: z.string(),
      truncated: z.boolean().optional(),
      observations: z
        .array(
          z.object({
            time: z.string(),
            member: z.string(),
            outcome: z.string(),
            source: z.string(),
          }),
        )
        .optional(),
    })
    .optional(),
  limitations: z.array(z.string()).nullish(),
  freshness: z.object({
    observed_at: z.string(),
    generation_activated_at: z.string().optional(),
    state: z.string(),
  }),
  provenance: z.object({
    producer: z.string(),
    build: z.string().optional(),
    evidence_reads: z.number(),
    records_read: z.number(),
    bytes_read: z.number(),
    duration_ms: z.number(),
    provider: z.string(),
  }),
  next_check: z.object({
    confirm: z.string(),
    request: z.string().optional(),
    jul: z
      .array(
        z.object({
          cli: z.string().optional(),
          api: z.string(),
          permission: z.string(),
          purpose: z.string(),
        }),
      )
      .nullish(),
    docs: z.string().optional(),
  }),
});
export type Diagnosis = z.infer<typeof DiagnosisSchema>;
