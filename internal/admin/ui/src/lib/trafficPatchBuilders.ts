/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import type {
  ConfigPatch,
  GlobalSettingsProjection,
  ServerLimitsProjection,
  TrafficControls,
} from "@/api/client.ts";

export interface GlobalSettingsDraft {
  workerThreads: string;
  logLevel: "debug" | "info" | "warn" | "error";
  logFormat: "text" | "json";
  shutdownTimeout: string;
  reloadTimeout: string;
  redactMinSecretLength: number;
  inspection?: InspectionSettingsDraft | undefined;
}

export interface InspectionSettingsDraft {
  mode: "enforce" | "observe";
  maxBufferedBytes: string;
  maxGuestCapacityBytes: string | undefined;
  maxResponseHeaderBytes: string;
  maxConcurrentEvaluations: string;
  evaluationQueueTimeout: string;
  bodyTimeout: string;
}

export interface CompressionDraft {
  enabled: boolean;
  encoders: string[];
  level: number;
  minSize: string;
  types: string[];
  precompressed: boolean;
}

export interface CacheDraft {
  decisionSamples?: boolean;
  enabled: boolean;
  memoryMaxSize: string;
  diskPath: string;
  diskMaxSize: string;
  maxEntrySize?: string;
  defaultTTL: string;
  staleWhileRevalidate: string;
  staleIfError: string;
  lock?: boolean;
  lockTimeout?: string;
  rangeEnabled?: boolean;
  maxRanges?: number;
  tagHeaders?: string[];
  stripTagHeaders?: boolean;
}

export interface RateLimitDraft {
  enabled: boolean;
  key: string;
  rate: number;
  burst: number;
  maxConns: number;
}

export interface DownloadPacingDraft {
  enabled: boolean;
  rateBytesPerSecond: number;
  burstBytes: number;
  lendUnusedCapacity: boolean;
}

export function seedDownloadPacing(current: TrafficControls): DownloadPacingDraft {
  return {
    enabled: current.download_pacing?.enabled ?? false,
    rateBytesPerSecond: current.download_pacing?.rate_bytes_per_second ?? 0,
    burstBytes: current.download_pacing?.burst_bytes ?? 0,
    lendUnusedCapacity: current.download_pacing?.lend_unused_capacity ?? false,
  };
}

export function buildDownloadPacingPatch(
  initial: DownloadPacingDraft,
  current: DownloadPacingDraft,
): ConfigPatch | null {
  const download_pacing: Extract<ConfigPatch, { op: "download_pacing_set" }>["download_pacing"] =
    {};
  if (current.enabled !== initial.enabled) download_pacing.enabled = current.enabled;
  if (current.rateBytesPerSecond !== initial.rateBytesPerSecond)
    download_pacing.rate_bytes_per_second = current.rateBytesPerSecond;
  if (current.burstBytes !== initial.burstBytes) download_pacing.burst_bytes = current.burstBytes;
  if (current.lendUnusedCapacity !== initial.lendUnusedCapacity)
    download_pacing.lend_unused_capacity = current.lendUnusedCapacity;
  return Object.keys(download_pacing).length === 0
    ? null
    : { op: "download_pacing_set", download_pacing };
}

export interface UploadPacingDraft {
  enabled: boolean;
  rateBytesPerSecond: number;
  burstBytes: number;
  lendUnusedCapacity: boolean;
  admissionTimeout: string;
  readStallTimeout: string;
  maxUploadDuration: string;
}

export function seedUploadPacing(current: TrafficControls): UploadPacingDraft {
  return {
    enabled: current.upload_pacing?.enabled ?? false,
    rateBytesPerSecond: current.upload_pacing?.rate_bytes_per_second ?? 0,
    burstBytes: current.upload_pacing?.burst_bytes ?? 0,
    lendUnusedCapacity: current.upload_pacing?.lend_unused_capacity ?? false,
    admissionTimeout: current.upload_pacing?.admission_timeout ?? "250ms",
    readStallTimeout: current.upload_pacing?.read_stall_timeout ?? "1m0s",
    maxUploadDuration: current.upload_pacing?.max_upload_duration ?? "1h0m0s",
  };
}

export function buildUploadPacingPatch(
  initial: UploadPacingDraft,
  current: UploadPacingDraft,
): ConfigPatch | null {
  const upload_pacing: Extract<ConfigPatch, { op: "upload_pacing_set" }>["upload_pacing"] = {};
  if (current.enabled !== initial.enabled) upload_pacing.enabled = current.enabled;
  if (current.rateBytesPerSecond !== initial.rateBytesPerSecond)
    upload_pacing.rate_bytes_per_second = current.rateBytesPerSecond;
  if (current.burstBytes !== initial.burstBytes) upload_pacing.burst_bytes = current.burstBytes;
  if (current.lendUnusedCapacity !== initial.lendUnusedCapacity)
    upload_pacing.lend_unused_capacity = current.lendUnusedCapacity;
  if (current.admissionTimeout.trim() !== initial.admissionTimeout)
    upload_pacing.admission_timeout = current.admissionTimeout.trim();
  if (current.readStallTimeout.trim() !== initial.readStallTimeout)
    upload_pacing.read_stall_timeout = current.readStallTimeout.trim();
  if (current.maxUploadDuration.trim() !== initial.maxUploadDuration)
    upload_pacing.max_upload_duration = current.maxUploadDuration.trim();
  return Object.keys(upload_pacing).length === 0
    ? null
    : { op: "upload_pacing_set", upload_pacing };
}

export interface PacingSubpoolDraft {
  rateBytesPerSecond: number;
  burstBytes: number;
  reservedRateBytesPerSecond: number;
}

export function buildPacingSubpoolPatch(
  initial: PacingSubpoolDraft | null,
  current: PacingSubpoolDraft,
): Extract<ConfigPatch, { op: "download_pacing_subpool_set" }>["subpool"] {
  const subpool: Extract<ConfigPatch, { op: "download_pacing_subpool_set" }>["subpool"] = {};
  if (initial === null || current.rateBytesPerSecond !== initial.rateBytesPerSecond)
    subpool.rate_bytes_per_second = current.rateBytesPerSecond;
  if (initial === null || current.burstBytes !== initial.burstBytes)
    subpool.burst_bytes = current.burstBytes;
  if (initial === null || current.reservedRateBytesPerSecond !== initial.reservedRateBytesPerSecond)
    subpool.reserved_rate_bytes_per_second = current.reservedRateBytesPerSecond;
  return subpool;
}

export const UPLOAD_PACING_METHODS = ["POST", "PUT", "PATCH"] as const;

/** Orders a method opt-in set canonically so unchanged selections compare equal. */
export function normalizeUploadMethods(methods: readonly string[]): string[] {
  return UPLOAD_PACING_METHODS.filter((method) => methods.includes(method));
}

/** A route's upload timer overrides as Go duration strings; "" inherits. */
export interface UploadRouteTimers {
  admissionTimeout: string;
  readStallTimeout: string;
  maxDuration: string;
}

export const EMPTY_ROUTE_TIMERS: UploadRouteTimers = {
  admissionTimeout: "",
  readStallTimeout: "",
  maxDuration: "",
};

/** The changed route timer overrides, or null when none changed. */
export function buildRouteTimersPatch(
  initial: UploadRouteTimers,
  current: UploadRouteTimers,
): { admission_timeout?: string; read_stall_timeout?: string; max_duration?: string } | null {
  const patch: { admission_timeout?: string; read_stall_timeout?: string; max_duration?: string } =
    {};
  if (current.admissionTimeout.trim() !== initial.admissionTimeout)
    patch.admission_timeout = current.admissionTimeout.trim();
  if (current.readStallTimeout.trim() !== initial.readStallTimeout)
    patch.read_stall_timeout = current.readStallTimeout.trim();
  if (current.maxDuration.trim() !== initial.maxDuration)
    patch.max_duration = current.maxDuration.trim();
  return Object.keys(patch).length === 0 ? null : patch;
}

/**
 * Bytes/s ceiling for one direction from a measured link in bits/s: 80% of the
 * raw rate, leaving headroom for framing, retransmissions and unpaced traffic.
 */
export function pacingHeadroomBytesPerSecond(linkBitsPerSecond: number): number {
  return linkBitsPerSecond > 0 ? Math.floor((linkBitsPerSecond / 8) * 0.8) : 0;
}

export interface ServerLimitsDraft {
  bodyLimit: string;
  readTimeout: string;
  writeTimeout: string;
  idleTimeout: string;
}

export type ServerLimitsConfigPatch = Extract<ConfigPatch, { op: "server_set_limits" }> & {
  readonly server_names: string[];
};

function sameArray(left: readonly string[], right: readonly string[]): boolean {
  return left.length === right.length && left.every((value, index) => value === right[index]);
}

function hasOwnFields(value: object): boolean {
  return Object.keys(value).length > 0;
}

export function seedGlobalSettings(current: GlobalSettingsProjection): GlobalSettingsDraft {
  return {
    workerThreads: current.worker_threads,
    logLevel: current.log_level,
    logFormat: current.log_format,
    shutdownTimeout: current.shutdown_timeout,
    reloadTimeout: current.reload_timeout,
    redactMinSecretLength: current.redact_min_secret_length,
    inspection:
      current.inspection === undefined
        ? undefined
        : {
            mode: current.inspection.mode,
            maxBufferedBytes: current.inspection.max_buffered_bytes ?? "",
            maxGuestCapacityBytes: current.inspection.max_guest_capacity_bytes ?? undefined,
            maxResponseHeaderBytes: current.inspection.max_response_header_bytes ?? "",
            maxConcurrentEvaluations: String(current.inspection.max_concurrent_evaluations),
            evaluationQueueTimeout: current.inspection.evaluation_queue_timeout ?? "",
            bodyTimeout: current.inspection.body_timeout ?? "",
          },
  };
}

export function buildGlobalPatch(
  initial: GlobalSettingsDraft,
  current: GlobalSettingsDraft,
): ConfigPatch | null {
  const global: Extract<ConfigPatch, { op: "global_set" }>["global"] = {};
  if (current.workerThreads !== initial.workerThreads)
    global.worker_threads = current.workerThreads;
  if (current.logLevel !== initial.logLevel) global.log_level = current.logLevel;
  if (current.logFormat !== initial.logFormat) global.log_format = current.logFormat;
  if (current.shutdownTimeout !== initial.shutdownTimeout) {
    global.shutdown_timeout = current.shutdownTimeout;
  }
  if (current.reloadTimeout !== initial.reloadTimeout)
    global.reload_timeout = current.reloadTimeout;
  if (current.redactMinSecretLength !== initial.redactMinSecretLength) {
    global.redact_min_secret_length = current.redactMinSecretLength;
  }
  if (initial.inspection !== undefined && current.inspection !== undefined) {
    const before = initial.inspection;
    const after = current.inspection;
    const inspection: NonNullable<typeof global.inspection> = {};
    if (after.mode !== before.mode) inspection.mode = after.mode;
    if (after.maxBufferedBytes !== before.maxBufferedBytes)
      inspection.max_buffered_bytes = after.maxBufferedBytes;
    if (
      before.maxGuestCapacityBytes !== undefined &&
      after.maxGuestCapacityBytes !== undefined &&
      after.maxGuestCapacityBytes !== before.maxGuestCapacityBytes
    )
      inspection.max_guest_capacity_bytes = after.maxGuestCapacityBytes;
    if (after.maxResponseHeaderBytes !== before.maxResponseHeaderBytes)
      inspection.max_response_header_bytes = after.maxResponseHeaderBytes;
    if (after.maxConcurrentEvaluations !== before.maxConcurrentEvaluations) {
      const slots = Number(after.maxConcurrentEvaluations);
      if (!/^\d+$/.test(after.maxConcurrentEvaluations) || !Number.isSafeInteger(slots)) {
        throw new Error("Inspection evaluation slots must be a non-negative integer.");
      }
      inspection.max_concurrent_evaluations = slots;
    }
    if (after.evaluationQueueTimeout !== before.evaluationQueueTimeout) {
      if (after.evaluationQueueTimeout.trim() === "")
        throw new Error("Enter a duration; use 0s to disable queueing.");
      inspection.evaluation_queue_timeout = after.evaluationQueueTimeout;
    }
    if (after.bodyTimeout !== before.bodyTimeout) {
      if (after.bodyTimeout.trim() === "")
        throw new Error("Enter a duration; use 0s to disable the body deadline.");
      inspection.body_timeout = after.bodyTimeout;
    }
    if (hasOwnFields(inspection)) global.inspection = inspection;
  }
  return hasOwnFields(global) ? { op: "global_set", global } : null;
}

export function seedCompression(current: TrafficControls): CompressionDraft {
  const compression = current.compression;
  return {
    enabled: compression?.enabled ?? false,
    encoders: [...(compression?.encoders ?? [])],
    level: compression?.level ?? 0,
    minSize: compression?.min_size ?? "",
    types: [...(compression?.types ?? [])],
    precompressed: compression?.precompressed ?? false,
  };
}

export function buildCompressionPatch(
  initial: CompressionDraft,
  current: CompressionDraft,
): ConfigPatch | null {
  const compression: Extract<ConfigPatch, { op: "compression_set" }>["compression"] = {};
  if (current.enabled !== initial.enabled) compression.enabled = current.enabled;
  if (!sameArray(current.encoders, initial.encoders)) compression.encoders = [...current.encoders];
  if (current.level !== initial.level) compression.level = current.level;
  if (current.minSize !== initial.minSize) compression.min_size = current.minSize;
  if (!sameArray(current.types, initial.types)) compression.types = [...current.types];
  if (current.precompressed !== initial.precompressed) {
    compression.precompressed = current.precompressed;
  }
  return hasOwnFields(compression) ? { op: "compression_set", compression } : null;
}

export function seedRateLimit(current: TrafficControls): RateLimitDraft {
  const rateLimit = current.rate_limit;
  return {
    enabled: rateLimit?.enabled ?? false,
    key: rateLimit?.key ?? "",
    rate: rateLimit?.rate ?? 0,
    burst: rateLimit?.burst ?? 0,
    maxConns: rateLimit?.max_conns ?? 0,
  };
}

export function buildGlobalRateLimitPatch(
  initial: RateLimitDraft,
  current: RateLimitDraft,
): ConfigPatch | null {
  const rate_limit: Extract<ConfigPatch, { op: "rate_limit_global_set" }>["rate_limit"] = {};
  if (current.enabled !== initial.enabled) rate_limit.enabled = current.enabled;
  if (current.key !== initial.key) rate_limit.key = current.key;
  if (current.rate !== initial.rate) rate_limit.rate = current.rate;
  if (current.burst !== initial.burst) rate_limit.burst = current.burst;
  if (current.maxConns !== initial.maxConns) rate_limit.max_conns = current.maxConns;
  return hasOwnFields(rate_limit) ? { op: "rate_limit_global_set", rate_limit } : null;
}

export function seedCache(current: TrafficControls): CacheDraft {
  const cache = current.cache;
  const rawMaxEntry = cache?.max_entry_size ?? "";
  const rawLockTimeout = cache?.lock_timeout ?? "";
  return {
    enabled: cache?.enabled ?? false,
    ...(cache?.decision_samples !== undefined ? { decisionSamples: cache.decision_samples } : {}),
    memoryMaxSize: cache?.memory_max_size ?? cache?.memory_max ?? "",
    diskPath: cache?.disk_path ?? "",
    diskMaxSize: cache?.disk_max_size ?? "",
    maxEntrySize: rawMaxEntry === "0b" ? "" : rawMaxEntry,
    defaultTTL: cache?.default_ttl ?? "",
    staleWhileRevalidate: cache?.stale_while_revalidate ?? "",
    staleIfError: cache?.stale_if_error ?? "",
    lock: cache?.lock ?? false,
    lockTimeout: rawLockTimeout === "0s" ? "" : rawLockTimeout,
    rangeEnabled: cache?.range_enabled ?? false,
    maxRanges: cache?.max_ranges ?? 0,
    ...(cache?.tag_headers !== undefined ? { tagHeaders: [...cache.tag_headers] } : {}),
    ...(cache?.strip_tag_headers !== undefined || (cache?.tag_headers?.length ?? 0) > 0
      ? { stripTagHeaders: cache?.strip_tag_headers ?? true }
      : {}),
  };
}

export function seedServerLimits(route: ServerLimitsProjection): ServerLimitsDraft {
  return {
    bodyLimit: route.client_max_body_size,
    readTimeout: route.read_timeout,
    writeTimeout: route.write_timeout,
    idleTimeout: route.idle_timeout,
  };
}

/** Deterministic identity for vhosts that may share a listener. */
export function serverTargetKey(
  server: Pick<ServerLimitsProjection, "listen" | "server_names">,
): string {
  return JSON.stringify([server.listen, [...(server.server_names ?? [])].sort()]);
}

export function buildServerLimitsPatch(
  server: Pick<ServerLimitsProjection, "listen" | "server_names">,
  initial: ServerLimitsDraft,
  current: ServerLimitsDraft,
): ServerLimitsConfigPatch | null {
  const limits: Extract<ConfigPatch, { op: "server_set_limits" }>["limits"] = {};
  if (current.bodyLimit !== initial.bodyLimit) limits.client_max_body_size = current.bodyLimit;
  if (current.readTimeout !== initial.readTimeout) limits.read_timeout = current.readTimeout;
  if (current.writeTimeout !== initial.writeTimeout) limits.write_timeout = current.writeTimeout;
  if (current.idleTimeout !== initial.idleTimeout) limits.idle_timeout = current.idleTimeout;
  return hasOwnFields(limits)
    ? {
        op: "server_set_limits",
        listen: server.listen,
        server_names: [...(server.server_names ?? [])],
        limits,
      }
    : null;
}
