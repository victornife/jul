/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { Suspense, lazy, useEffect, useMemo, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Drawer } from "@/components/Drawer.tsx";
import { ForbiddenAction } from "@/components/ForbiddenAction.tsx";
import { ConfirmDialog } from "@/components/ConfirmDialog.tsx";
import { usePermission } from "@/auth/usePermission.ts";
import {
  captureAdminIdentity,
  fetchOverview,
  fetchPendingRestart,
  fetchRawConfig,
  fetchRoutes,
  fetchStats,
  previewRawConfig,
  type ConfigPatch,
  type RouteProjection,
  type ServerLimitsProjection,
  type TrafficControls,
} from "@/api/client.ts";
import {
  recommendPatchAction,
  setPendingDraft,
  snapshotPendingRestart,
} from "@/lib/configDraftHandoff.ts";
import {
  buildCompressionPatch,
  buildDownloadPacingPatch,
  buildGlobalRateLimitPatch,
  buildRouteTimersPatch,
  buildServerLimitsPatch,
  buildUploadPacingPatch,
  EMPTY_ROUTE_TIMERS,
  normalizeUploadMethods,
  pacingHeadroomBytesPerSecond,
  seedCache,
  seedCompression,
  seedDownloadPacing,
  seedRateLimit,
  seedServerLimits,
  seedUploadPacing,
  serverTargetKey,
  UPLOAD_PACING_METHODS,
  type UploadRouteTimers,
  type CacheDraft,
  type CompressionDraft,
  type DownloadPacingDraft,
  type RateLimitDraft,
  type ServerLimitsDraft,
  type UploadPacingDraft,
} from "@/lib/trafficPatchBuilders.ts";
import {
  cacheWarnings,
  compressionWarnings,
  generateCacheToml,
  generateLimitsToml,
  isValidCacheMaxRanges,
  isValidCacheTagHeaders,
  limitsWarnings,
  rateLimitWarnings,
  upsertTopLevelTable,
  type LimitsDraft,
} from "@/lib/trafficToml.ts";
import { describePatchBatchError, useRunPatchBatch } from "@/lib/useRunPatchBatch.ts";
import { routeTargetFromProjection } from "@/lib/routePatch.ts";
import {
  AffectedRoutes,
  CheckboxGroup,
  NumberField,
  TextField,
  Toggle,
} from "./TrafficFormFields.tsx";

export const CacheInspectorPanel = lazy(() =>
  import("./CacheInspectorPanel.tsx").then((m) => ({ default: m.CacheInspectorPanel })),
);

const CacheInvalidationPanel = lazy(() =>
  import("./CacheInvalidationPanel.tsx").then((m) => ({
    default: m.CacheInvalidationPanel,
  })),
);

export type TrafficEditorKind =
  | "compression"
  | "cache"
  | "rate_limit"
  | "download_pacing"
  | "upload_pacing"
  | "limits";

const TITLES: Record<TrafficEditorKind, { title: string; subtitle: string }> = {
  compression: {
    title: "Compression",
    subtitle:
      "Compression reduces response size. This editor sends one sparse compression_set operation and preserves dormant values while disabled.",
  },
  cache: {
    title: "Cache",
    subtitle:
      "Cache remains a complete-table, raw path. A scalar-only change (memory/disk size, TTL, stale windows) applies live; enabling/disabling the cache or changing the disk path stages for the next restart. The candidate is pinned to the exact configuration version used to generate it and never enters browser storage.",
  },
  rate_limit: {
    title: "Rate limiting",
    subtitle:
      "The global request policy uses rate_limit_global_set. max_conns hot-applies to the stable listener admission limiter; lowering the cap never terminates connections already admitted.",
  },
  download_pacing: {
    title: "Download pacing",
    subtitle:
      "One process-wide budget for eligible download responses, separate from request rate limits.",
  },
  upload_pacing: {
    title: "Upload pacing",
    subtitle:
      "One process-wide budget for opted-in POST, PUT and PATCH request bodies on HTTP proxy routes, independent of download pacing.",
  },
  limits: {
    title: "Limits & timeouts",
    subtitle:
      "The selected server is seeded from its persisted projection. Only changed server-level values are sent; upstream timeout/retry reference TOML remains informational.",
  },
};

const DEFAULT_COMPRESSION_TYPES = [
  "text/*",
  "application/json",
  "application/javascript",
  "application/xml",
  "image/svg+xml",
];
const ENCODERS = ["gzip", "br", "zstd"];

function unique(values: readonly string[]): string[] {
  return Array.from(new Set(values));
}

function routeLabel(route: ServerLimitsProjection): string {
  const names = route.server_names ?? [];
  return names.length > 0
    ? `${route.listen} — ${names.join(", ")}`
    : `${route.listen} — (any host)`;
}

function affectedPaths(
  routes: readonly RouteProjection[],
  predicate: (route: RouteProjection, location: RouteProjection["locations"][number]) => boolean,
): string[] {
  const paths: string[] = [];
  for (const route of routes) {
    for (const location of route.locations) {
      if (predicate(route, location)) paths.push(`${route.listen}${location.match}`);
    }
  }
  return unique(paths);
}

function equalCache(left: CacheDraft, right: CacheDraft): boolean {
  const leftTags = (left.tagHeaders ?? []).join(",");
  const rightTags = (right.tagHeaders ?? []).join(",");
  return (
    left.enabled === right.enabled &&
    Boolean(left.decisionSamples) === Boolean(right.decisionSamples) &&
    left.memoryMaxSize === right.memoryMaxSize &&
    left.diskPath === right.diskPath &&
    left.diskMaxSize === right.diskMaxSize &&
    (left.maxEntrySize ?? "") === (right.maxEntrySize ?? "") &&
    left.defaultTTL === right.defaultTTL &&
    left.staleWhileRevalidate === right.staleWhileRevalidate &&
    left.staleIfError === right.staleIfError &&
    Boolean(left.lock) === Boolean(right.lock) &&
    (left.lockTimeout ?? "") === (right.lockTimeout ?? "") &&
    Boolean(left.rangeEnabled) === Boolean(right.rangeEnabled) &&
    (left.maxRanges ?? 0) === (right.maxRanges ?? 0) &&
    leftTags === rightTags &&
    (left.stripTagHeaders ?? leftTags !== "") === (right.stripTagHeaders ?? rightTags !== "")
  );
}

export interface TrafficControlEditorProps {
  readonly kind: TrafficEditorKind;
  readonly current: TrafficControls;
  readonly onClose: () => void;
}

interface DiscardConfirmation {
  readonly title: string;
  readonly message: string;
  readonly onConfirm: () => void;
}

export function TrafficControlEditor({ kind, current, onClose }: TrafficControlEditorProps) {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { has } = usePermission();
  const canWrite = has("config:write");
  const canRaw = has("config:raw");
  const batch = useRunPatchBatch();
  const [localError, setLocalError] = useState<string | null>(null);
  const [cacheReviewing, setCacheReviewing] = useState(false);
  const [discardConfirmation, setDiscardConfirmation] = useState<DiscardConfirmation | null>(null);

  const routes = useQuery({ queryKey: ["routes"], queryFn: fetchRoutes });
  const overview = useQuery({
    queryKey: ["overview"],
    queryFn: fetchOverview,
    enabled: kind === "cache",
  });
  const stats = useQuery({
    queryKey: ["stats"],
    queryFn: fetchStats,
    enabled: kind === "cache" || kind === "rate_limit",
    refetchInterval: 5_000,
  });
  const cacheBase = useQuery({
    queryKey: ["raw-config", "cache-editor-base"],
    queryFn: fetchRawConfig,
    enabled: kind === "cache" && canRaw,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
    retry: false,
  });

  const compressionInitial = useRef<CompressionDraft>(seedCompression(current));
  const rateLimitInitial = useRef<RateLimitDraft>(seedRateLimit(current));
  const downloadPacingInitial = useRef<DownloadPacingDraft>(seedDownloadPacing(current));
  const downloadPacingBaseVersion = useRef(current.base_version);
  const uploadPacingInitial = useRef<UploadPacingDraft>(seedUploadPacing(current));
  const uploadPacingBaseVersion = useRef(current.base_version);
  const [uploadPacing, setUploadPacing] = useState(uploadPacingInitial.current);
  const [uploadRouteKey, setUploadRouteKey] = useState("");
  const [uploadRouteMethods, setUploadRouteMethods] = useState<string[]>([]);
  const [uploadRouteTimers, setUploadRouteTimers] = useState<UploadRouteTimers>(EMPTY_ROUTE_TIMERS);
  const [uploadRouteBaseline, setUploadRouteBaseline] = useState<{
    methods: string[];
    timers: UploadRouteTimers;
    version: string | undefined;
  } | null>(null);
  const [linkBitsPerSecond, setLinkBitsPerSecond] = useState(0);
  const cacheInitial = useRef<CacheDraft>(seedCache(current));
  const [compression, setCompression] = useState(compressionInitial.current);
  const [rateLimit, setRateLimit] = useState(rateLimitInitial.current);
  const [downloadPacing, setDownloadPacing] = useState(downloadPacingInitial.current);
  const [postRouteKey, setPostRouteKey] = useState("");
  const [postRouteEnabled, setPostRouteEnabled] = useState(false);
  const [postRouteBaseline, setPostRouteBaseline] = useState<{
    enabled: boolean;
    version: string | undefined;
  } | null>(null);
  const [cache, setCache] = useState(cacheInitial.current);

  const [targetServerKey, setTargetServerKey] = useState("");
  const [limitBaseline, setLimitBaseline] = useState<ServerLimitsDraft | null>(null);
  const [serverLimits, setServerLimits] = useState<ServerLimitsDraft>({
    bodyLimit: "",
    readTimeout: "",
    writeTimeout: "",
    idleTimeout: "",
  });
  const [referenceLimits, setReferenceLimits] = useState<LimitsDraft>({
    bodyLimit: "",
    readTimeout: "",
    writeTimeout: "",
    idleTimeout: "",
    proxyConnectTimeout: "5s",
    proxyReadTimeout: "30s",
    proxySendTimeout: "30s",
    maxFails: 3,
    failTimeout: "10s",
  });

  const routeOptions = current.servers ?? [];
  const selectedRoute =
    routeOptions.find((route) => serverTargetKey(route) === targetServerKey) ??
    routeOptions[0] ??
    null;

  useEffect(() => {
    if (kind !== "limits" || selectedRoute === null || limitBaseline !== null) return;
    const seeded = seedServerLimits(selectedRoute);
    setTargetServerKey(serverTargetKey(selectedRoute));
    setLimitBaseline(seeded);
    setServerLimits(seeded);
    setReferenceLimits((previous) => ({ ...previous, ...seeded }));
  }, [kind, selectedRoute, limitBaseline]);

  const compressionOperation = buildCompressionPatch(compressionInitial.current, compression);
  const rateLimitOperation = buildGlobalRateLimitPatch(rateLimitInitial.current, rateLimit);
  const downloadPacingOperation = buildDownloadPacingPatch(
    downloadPacingInitial.current,
    downloadPacing,
  );
  const postRoutes = (routes.data ?? []).flatMap((route) =>
    route.locations
      .filter(
        (loc) =>
          loc.download_pacing_post !== undefined &&
          (loc.action === "proxy" || loc.action === "static"),
      )
      .map((loc) => ({
        key: JSON.stringify(routeTargetFromProjection(route, loc)),
        route,
        loc,
      })),
  );
  const selectedPostRoute = postRoutes.find((item) => item.key === postRouteKey);
  const postRouteDirty =
    postRouteKey !== "" &&
    postRouteBaseline !== null &&
    postRouteBaseline.enabled !== postRouteEnabled;
  const postRouteStale =
    postRouteBaseline !== null &&
    (selectedPostRoute === undefined ||
      selectedPostRoute.route.base_version !== postRouteBaseline.version);
  const pacingBasesMismatch =
    postRouteDirty &&
    downloadPacingOperation !== null &&
    (!downloadPacingBaseVersion.current ||
      downloadPacingBaseVersion.current !== postRouteBaseline.version);
  const postRouteOperation: ConfigPatch | null =
    selectedPostRoute !== undefined && postRouteDirty
      ? {
          op: "location_set_download_pacing_post",
          ...routeTargetFromProjection(selectedPostRoute.route, selectedPostRoute.loc),
          ...(selectedPostRoute.loc.route_id !== undefined
            ? { route_id: selectedPostRoute.loc.route_id }
            : {}),
          enabled: postRouteEnabled,
        }
      : null;
  const uploadPacingOperation = buildUploadPacingPatch(uploadPacingInitial.current, uploadPacing);
  const uploadRoutes = (routes.data ?? []).flatMap((route) =>
    route.locations
      .filter((loc) => loc.action === "proxy")
      .map((loc) => ({
        key: JSON.stringify(routeTargetFromProjection(route, loc)),
        route,
        loc,
      })),
  );
  const selectedUploadRoute = uploadRoutes.find((item) => item.key === uploadRouteKey);
  const uploadRouteMethodsDirty =
    uploadRouteKey !== "" &&
    uploadRouteBaseline !== null &&
    uploadRouteBaseline.methods.join(",") !== normalizeUploadMethods(uploadRouteMethods).join(",");
  // Overrides require an opted-in method, so clearing every method also
  // clears them.
  const effectiveRouteTimers =
    uploadRouteMethods.length === 0 ? EMPTY_ROUTE_TIMERS : uploadRouteTimers;
  const uploadTimersPatch =
    uploadRouteKey !== "" && uploadRouteBaseline !== null
      ? buildRouteTimersPatch(uploadRouteBaseline.timers, effectiveRouteTimers)
      : null;
  const uploadRouteDirty = uploadRouteMethodsDirty || uploadTimersPatch !== null;
  const uploadRouteStale =
    uploadRouteBaseline !== null &&
    (selectedUploadRoute === undefined ||
      selectedUploadRoute.route.base_version !== uploadRouteBaseline.version);
  const uploadBasesMismatch =
    uploadRouteDirty &&
    uploadPacingOperation !== null &&
    (!uploadPacingBaseVersion.current ||
      uploadPacingBaseVersion.current !== uploadRouteBaseline?.version);
  const uploadRouteTarget =
    selectedUploadRoute !== undefined
      ? {
          ...routeTargetFromProjection(selectedUploadRoute.route, selectedUploadRoute.loc),
          ...(selectedUploadRoute.loc.route_id !== undefined
            ? { route_id: selectedUploadRoute.loc.route_id }
            : {}),
        }
      : null;
  const uploadMethodsOperation: ConfigPatch | null =
    uploadRouteTarget !== null && uploadRouteMethodsDirty
      ? {
          op: "location_set_upload_pacing_methods",
          ...uploadRouteTarget,
          upload_pacing_methods: normalizeUploadMethods(uploadRouteMethods),
        }
      : null;
  const uploadTimersOperation: ConfigPatch | null =
    uploadRouteTarget !== null && uploadTimersPatch !== null
      ? {
          op: "location_set_upload_pacing_timers",
          ...uploadRouteTarget,
          upload_pacing_timers: uploadTimersPatch,
        }
      : null;
  // Each operation is validated on its own: opt in before setting overrides,
  // and clear overrides before opting out.
  const uploadRouteOperations = (
    (uploadRouteMethods.length === 0
      ? [uploadTimersOperation, uploadMethodsOperation]
      : [uploadMethodsOperation, uploadTimersOperation]) as (ConfigPatch | null)[]
  ).filter((op): op is ConfigPatch => op !== null);
  const limitsOperation =
    selectedRoute !== null && limitBaseline !== null
      ? buildServerLimitsPatch(selectedRoute, limitBaseline, serverLimits)
      : null;
  const cacheDirty = !equalCache(cacheInitial.current, cache);
  const cacheMaxRangesValid = isValidCacheMaxRanges(cache);
  const cacheTagHeadersValid = isValidCacheTagHeaders(cache);

  const warnings = useMemo(() => {
    switch (kind) {
      case "compression":
        return compressionWarnings(compression);
      case "cache":
        return cacheWarnings(cache);
      case "rate_limit":
        return rateLimitWarnings(rateLimit);
      case "download_pacing":
      case "upload_pacing":
        return [];
      case "limits":
        return limitsWarnings(referenceLimits);
    }
  }, [kind, compression, cache, rateLimit, referenceLimits]);

  const allRoutes = routes.data ?? [];
  const affected =
    kind === "cache"
      ? affectedPaths(allRoutes, (_route, location) => location.cache)
      : kind === "rate_limit"
        ? affectedPaths(allRoutes, (_route, location) => location.rate_limit)
        : kind === "compression"
          ? affectedPaths(allRoutes, () => true)
          : [];

  const clearErrors = (): void => {
    setLocalError(null);
    batch.clearError();
  };

  const runTyped = (operations: ConfigPatch[], baseVersion?: string): void => {
    clearErrors();
    if (operations.length === 0) return;
    void batch.run(operations, baseVersion);
  };

  const reviewCache = async (): Promise<void> => {
    const assertIdentity = captureAdminIdentity();
    clearErrors();
    if (!canRaw) {
      setLocalError(
        "Cache editing requires config:raw because it preserves and stages a complete [cache] table.",
      );
      return;
    }
    const raw = cacheBase.data;
    if (
      raw?.raw === undefined ||
      raw.base_version === undefined ||
      raw.base_version.trim() === ""
    ) {
      setLocalError(
        "The exact raw configuration and base version are not available. Reload the cache editor before reviewing.",
      );
      return;
    }
    setCacheReviewing(true);
    try {
      const candidate = upsertTopLevelTable(raw.raw, "cache", generateCacheToml(cache));
      const pendingResponse = await queryClient.fetchQuery({
        queryKey: ["pending-restart"],
        queryFn: () => fetchPendingRestart(),
        staleTime: 0,
      });
      const pendingSnapshot = snapshotPendingRestart(pendingResponse);
      const preview = await previewRawConfig(candidate, raw.base_version);
      if (preview.base_version !== raw.base_version) {
        throw new Error("The cache preview did not match the source base version.");
      }
      if (!preview.valid || preview.validation_errors.length > 0) {
        const details = preview.validation_errors
          .map((issue) => `${issue.path ? `${issue.path}: ` : ""}${issue.summary}`)
          .join("; ");
        throw new Error(details || "The cache candidate is invalid.");
      }
      const action = recommendPatchAction(preview.lifecycle, pendingSnapshot);
      if (action !== "hot" && action !== "stage_restart" && action !== "update_staged") {
        throw new Error("The server did not offer a safe apply action for this cache candidate.");
      }
      assertIdentity();
      setPendingDraft({
        kind: "toml",
        toml: candidate,
        baseVersion: raw.base_version,
        previewDiff: preview.diff,
        lifecycle: preview.lifecycle,
        recommendedAction: action,
        pendingRestart: pendingSnapshot,
        candidateState: "memory_only",
      });
      void navigate("/config");
    } catch (error) {
      setLocalError(
        error instanceof Error ? error.message : "The cache candidate could not be previewed.",
      );
    } finally {
      setCacheReviewing(false);
    }
  };

  const applyServer = (next: ServerLimitsProjection): void => {
    const seeded = seedServerLimits(next);
    setTargetServerKey(serverTargetKey(next));
    setLimitBaseline(seeded);
    setServerLimits(seeded);
    setReferenceLimits((previous) => ({ ...previous, ...seeded }));
    clearErrors();
  };

  const selectServer = (next: ServerLimitsProjection): void => {
    const dirty =
      limitBaseline !== null &&
      buildServerLimitsPatch(selectedRoute ?? next, limitBaseline, serverLimits) !== null;
    if (dirty) {
      setDiscardConfirmation({
        title: "Discard unsaved edits?",
        message: "Changing server will discard the unsaved Limits & Timeouts edits.",
        onConfirm: () => {
          applyServer(next);
        },
      });
      return;
    }
    applyServer(next);
  };

  const applyPostRoute = (key: string): void => {
    const choice = postRoutes.find((item) => item.key === key);
    setPostRouteKey(key);
    setPostRouteEnabled(choice?.loc.download_pacing_post ?? false);
    setPostRouteBaseline(
      choice === undefined
        ? null
        : {
            enabled: choice.loc.download_pacing_post ?? false,
            version: choice.route.base_version,
          },
    );
    clearErrors();
  };

  const selectPostRoute = (key: string): void => {
    if (postRouteDirty) {
      setDiscardConfirmation({
        title: "Discard unsaved route edit?",
        message: "Changing route will discard the unsaved POST pacing edit.",
        onConfirm: () => {
          applyPostRoute(key);
        },
      });
      return;
    }
    applyPostRoute(key);
  };

  const applyUploadRoute = (key: string): void => {
    const choice = uploadRoutes.find((item) => item.key === key);
    const methods = normalizeUploadMethods(choice?.loc.upload_pacing_methods ?? []);
    const timers: UploadRouteTimers = {
      admissionTimeout: choice?.loc.upload_admission_timeout ?? "",
      readStallTimeout: choice?.loc.upload_read_stall_timeout ?? "",
      maxDuration: choice?.loc.upload_max_duration ?? "",
    };
    setUploadRouteKey(key);
    setUploadRouteMethods(methods);
    setUploadRouteTimers(timers);
    setUploadRouteBaseline(
      choice === undefined ? null : { methods, timers, version: choice.route.base_version },
    );
    clearErrors();
  };

  const selectUploadRoute = (key: string): void => {
    if (uploadRouteDirty) {
      setDiscardConfirmation({
        title: "Discard unsaved route edit?",
        message: "Changing route will discard the unsaved upload pacing edit.",
        onConfirm: () => {
          applyUploadRoute(key);
        },
      });
      return;
    }
    applyUploadRoute(key);
  };

  const meta = TITLES[kind];
  const typedOperation =
    kind === "compression"
      ? compressionOperation
      : kind === "rate_limit"
        ? rateLimitOperation
        : kind === "download_pacing"
          ? downloadPacingOperation
          : kind === "upload_pacing"
            ? uploadPacingOperation
            : kind === "limits"
              ? limitsOperation
              : null;
  const typedOperations = [
    ...(typedOperation !== null ? [typedOperation] : []),
    ...(kind === "download_pacing" && postRouteOperation !== null ? [postRouteOperation] : []),
    ...(kind === "upload_pacing" ? uploadRouteOperations : []),
  ];
  const busy = batch.busy || cacheReviewing;
  const reviewDisabled =
    busy ||
    !canWrite ||
    (kind === "cache"
      ? !cacheDirty ||
        !cacheMaxRangesValid ||
        !cacheTagHeadersValid ||
        !canRaw ||
        cacheBase.isLoading ||
        cacheBase.isFetching ||
        cacheBase.isError
      : typedOperations.length === 0 ||
        (kind === "download_pacing" &&
          ((postRouteDirty && (!postRouteBaseline.version || postRouteStale)) ||
            pacingBasesMismatch)) ||
        (kind === "upload_pacing" &&
          ((uploadRouteDirty && (!uploadRouteBaseline?.version || uploadRouteStale)) ||
            uploadBasesMismatch)));

  const toggleListValue = (values: readonly string[], value: string, on: boolean): string[] =>
    on ? [...values, value] : values.filter((item) => item !== value);

  return (
    <>
    <Drawer
      title={`Edit ${meta.title.toLowerCase()}`}
      subtitle="Review the server-authoritative preview before applying."
      onClose={onClose}
    >
      <div className="space-y-5 p-4">
        <p className="text-sm text-jul-muted">{meta.subtitle}</p>

        {kind === "compression" && (
          <div className="space-y-4">
            <Toggle
              label="Enable compression"
              checked={compression.enabled}
              onChange={(enabled) => {
                setCompression((previous) => ({ ...previous, enabled }));
                clearErrors();
              }}
            />
            <CheckboxGroup
              label="Encoders (ordered as selected)"
              options={unique([...ENCODERS, ...compressionInitial.current.encoders])}
              selected={compression.encoders}
              onToggle={(value, on) => {
                setCompression((previous) => ({
                  ...previous,
                  encoders: toggleListValue(previous.encoders, value, on),
                }));
                clearErrors();
              }}
            />
            <label className="block space-y-1">
              <span className="text-sm font-medium text-jul-text">Compression level</span>
              <input
                type="number"
                value={compression.level}
                onChange={(event) => {
                  setCompression((previous) => ({
                    ...previous,
                    level: Number(event.target.value),
                  }));
                  clearErrors();
                }}
                className="w-full rounded-md border border-jul-border bg-jul-surface px-3 py-1.5 text-sm text-jul-text"
              />
            </label>
            <TextField
              label="Minimum response size"
              value={compression.minSize}
              placeholder="1k"
              onChange={(minSize) => {
                setCompression((previous) => ({ ...previous, minSize }));
                clearErrors();
              }}
            />
            <CheckboxGroup
              label="MIME types"
              options={unique([...DEFAULT_COMPRESSION_TYPES, ...compressionInitial.current.types])}
              selected={compression.types}
              onToggle={(value, on) => {
                setCompression((previous) => ({
                  ...previous,
                  types: toggleListValue(previous.types, value, on),
                }));
                clearErrors();
              }}
            />
            <Toggle
              label="Serve precompressed sidecars"
              checked={compression.precompressed}
              onChange={(precompressed) => {
                setCompression((previous) => ({ ...previous, precompressed }));
                clearErrors();
              }}
            />
            <AffectedRoutes
              title="Affected routes"
              paths={affected}
              emptyHint="No routes are currently projected."
            />
          </div>
        )}

        {kind === "rate_limit" && (
          <div className="space-y-4">
            <Toggle
              label="Enable global rate limiting"
              checked={rateLimit.enabled}
              onChange={(enabled) => {
                setRateLimit((previous) => ({ ...previous, enabled }));
                clearErrors();
              }}
            />
            <TextField
              label="Key"
              hint="Examples: ip, header:X-Client-ID, jwt:sub"
              value={rateLimit.key}
              onChange={(key) => {
                setRateLimit((previous) => ({ ...previous, key }));
                clearErrors();
              }}
            />
            <NumberField
              label="Requests per second"
              value={rateLimit.rate}
              onChange={(rate) => {
                setRateLimit((previous) => ({ ...previous, rate }));
                clearErrors();
              }}
            />
            <NumberField
              label="Burst"
              value={rateLimit.burst}
              onChange={(burst) => {
                setRateLimit((previous) => ({ ...previous, burst }));
                clearErrors();
              }}
            />
            <NumberField
              label="Maximum concurrent connections"
              value={rateLimit.maxConns}
              onChange={(maxConns) => {
                setRateLimit((previous) => ({ ...previous, maxConns }));
                clearErrors();
              }}
            />
            <p className="text-xs text-jul-muted">
              max_conns hot-applies to the stable listener admission limiter. New admissions observe
              the published cap; connections already admitted are never terminated.
            </p>
            <AffectedRoutes
              title="Routes with rate limiting"
              paths={affected}
              emptyHint="No locations currently opt into rate limiting."
            />
            {stats.data?.rateLimited && (
              <p className="text-xs text-jul-muted">
                Recent limited requests:{" "}
                {Object.values(stats.data.rateLimited).reduce((sum, value) => sum + value, 0)}
              </p>
            )}
          </div>
        )}

        {kind === "download_pacing" && (
          <div className="space-y-4">
            {!current.download_pacing?.available && (
              <p role="status" className="text-sm text-jul-warning">
                Download pacing cannot yet be enabled on this server. You can save disabled
                settings.
              </p>
            )}
            <Toggle
              label="Enable download pacing"
              checked={downloadPacing.enabled}
              disabled={!current.download_pacing?.available}
              onChange={(enabled) => {
                setDownloadPacing((previous) => ({ ...previous, enabled }));
                clearErrors();
              }}
            />
            <NumberField
              label="Shared rate (bytes per second)"
              value={downloadPacing.rateBytesPerSecond}
              onChange={(rateBytesPerSecond) => {
                setDownloadPacing((previous) => ({ ...previous, rateBytesPerSecond }));
                clearErrors();
              }}
            />
            <NumberField
              label="Shared burst (bytes)"
              value={downloadPacing.burstBytes}
              onChange={(burstBytes) => {
                setDownloadPacing((previous) => ({ ...previous, burstBytes }));
                clearErrors();
              }}
            />
            <Toggle
              label="Use idle reserved capacity"
              checked={downloadPacing.lendUnusedCapacity}
              onChange={(lendUnusedCapacity) => {
                setDownloadPacing((previous) => ({ ...previous, lendUnusedCapacity }));
                clearErrors();
              }}
            />
            <p className="text-xs text-jul-muted">
              Hard caps still apply. When enabled, eligible pools and direct-global downloads
              can use idle reserved capacity. Unbound downloads have no guaranteed share.
            </p>
            <p className="text-xs text-jul-muted">
              Applies to eligible GET responses and explicitly opted-in POST responses, not
              WebSocket tunnel frames. Counts content-encoded body bytes accepted by the response
              writer, not network emission; leave headroom for transport queues, framing,
              retransmissions and other traffic. Pacing waits can prolong downloads and hold
              upstream admission slots. Static handlers still return 405 for POST; route method
              matching and cache rules do not change.
            </p>
            <label className="block space-y-1">
              <span className="text-sm font-medium text-jul-text">POST response route</span>
              <select
                value={postRouteKey}
                onChange={(event) => {
                  selectPostRoute(event.target.value);
                }}
                className="w-full rounded-md border border-jul-border bg-jul-surface px-3 py-1.5 text-sm text-jul-text"
              >
                <option value="">Select a route</option>
                {postRoutes.map(({ key, route, loc }) => (
                  <option key={key} value={key}>
                    {route.listen} — {(route.server_names ?? []).join(", ") || "(any host)"} —{" "}
                    {loc.type} {loc.match}
                    {loc.predicates ? ` — ${loc.predicates}` : ""}
                  </option>
                ))}
              </select>
            </label>
            {routes.isError && (
              <p role="alert" className="text-xs text-jul-warning">
                Routes could not be loaded; POST route editing is unavailable.
              </p>
            )}
            {!routes.isLoading && postRoutes.length === 0 && !routes.isError && (
              <p className="text-xs text-jul-muted">
                No eligible routes with a POST pacing projection are available.
              </p>
            )}
            {selectedPostRoute !== undefined && (
              <>
                <Toggle
                  label="Pace this route's POST responses"
                  checked={postRouteEnabled}
                  onChange={(enabled) => {
                    setPostRouteEnabled(enabled);
                    clearErrors();
                  }}
                />
                {!postRouteBaseline?.version && (
                  <p role="alert" className="text-xs text-jul-warning">
                    The route revision is unavailable. Reload before editing this route.
                  </p>
                )}
              </>
            )}
            {postRouteStale && (
              <p role="alert" className="text-xs text-jul-warning">
                The route revision changed. Reopen the editor or reselect the route before review.
              </p>
            )}
            {pacingBasesMismatch && (
              <p role="alert" className="text-xs text-jul-warning">
                The policy and route revisions do not match or are unavailable. Reopen the editor,
                or review the policy and route separately.
              </p>
            )}
            <p className="text-xs text-jul-muted">
              As an initial ceiling, try 80–85% of measured ISP or NIC capacity: divide bits/s by
              eight for bytes/s. Size each direction separately and sum the budgets of replicas
              sharing a bottleneck. Validate latency under load. A 1 GiB response takes
              approximately{" "}
              {downloadPacing.rateBytesPerSecond > 0
                ? `${(1073741824 / downloadPacing.rateBytesPerSecond).toFixed(1)} seconds`
                : "a configured positive rate"}{" "}
              at the sustained rate before sharing and burst effects. Changes to scope or enablement
              can temporarily refuse requests during publication. A POST admission shortage can
              return 429 before dispatch; after dispatch an interrupted response does not prove that
              the backend mutation failed.
            </p>
          </div>
        )}

        {kind === "upload_pacing" && (
          <div className="space-y-4">
            <Toggle
              label="Enable upload pacing"
              checked={uploadPacing.enabled}
              onChange={(enabled) => {
                setUploadPacing((previous) => ({ ...previous, enabled }));
                clearErrors();
              }}
            />
            <NumberField
              label="Upload rate (bytes per second)"
              value={uploadPacing.rateBytesPerSecond}
              onChange={(rateBytesPerSecond) => {
                setUploadPacing((previous) => ({ ...previous, rateBytesPerSecond }));
                clearErrors();
              }}
            />
            <NumberField
              label="Upload burst (bytes)"
              value={uploadPacing.burstBytes}
              onChange={(burstBytes) => {
                setUploadPacing((previous) => ({ ...previous, burstBytes }));
                clearErrors();
              }}
            />
            <Toggle
              label="Use idle reserved capacity"
              checked={uploadPacing.lendUnusedCapacity}
              onChange={(lendUnusedCapacity) => {
                setUploadPacing((previous) => ({ ...previous, lendUnusedCapacity }));
                clearErrors();
              }}
            />
            <p className="text-xs text-jul-muted">
              Hard caps still apply. When enabled, eligible pools and direct-global uploads
              can use idle reserved capacity. Unbound uploads have no guaranteed share.
            </p>
            <TextField
              label="Admission timeout (max 5s)"
              value={uploadPacing.admissionTimeout}
              onChange={(admissionTimeout) => {
                setUploadPacing((previous) => ({ ...previous, admissionTimeout }));
                clearErrors();
              }}
            />
            <TextField
              label="Read stall timeout"
              value={uploadPacing.readStallTimeout}
              onChange={(readStallTimeout) => {
                setUploadPacing((previous) => ({ ...previous, readStallTimeout }));
                clearErrors();
              }}
            />
            <TextField
              label="Maximum upload duration (max 168h)"
              value={uploadPacing.maxUploadDuration}
              onChange={(maxUploadDuration) => {
                setUploadPacing((previous) => ({ ...previous, maxUploadDuration }));
                clearErrors();
              }}
            />
            <p className="text-xs text-jul-muted">
              Counts request-body bytes read from the client once, whether WAF inspection or
              forwarding reads them first. Admission waits up to the admission timeout before any
              body byte or 100 Continue and then returns 429 with Retry-After. A stalled client or
              an upload exceeding the maximum duration ends with 408. gRPC, WebSocket and upgrade
              requests are refused on opted-in routes. In-flight uploads keep the policy they
              started with.
            </p>
            <label className="block space-y-1">
              <span className="text-sm font-medium text-jul-text">Proxy route</span>
              <select
                value={uploadRouteKey}
                onChange={(event) => {
                  selectUploadRoute(event.target.value);
                }}
                className="w-full rounded-md border border-jul-border bg-jul-surface px-3 py-1.5 text-sm text-jul-text"
              >
                <option value="">Select a route</option>
                {uploadRoutes.map(({ key, route, loc }) => (
                  <option key={key} value={key}>
                    {route.listen} — {(route.server_names ?? []).join(", ") || "(any host)"} —{" "}
                    {loc.type} {loc.match}
                    {loc.predicates ? ` — ${loc.predicates}` : ""}
                  </option>
                ))}
              </select>
            </label>
            {routes.isError && (
              <p role="alert" className="text-xs text-jul-warning">
                Routes could not be loaded; upload route editing is unavailable.
              </p>
            )}
            {!routes.isLoading && uploadRoutes.length === 0 && !routes.isError && (
              <p className="text-xs text-jul-muted">No proxy routes are available.</p>
            )}
            {selectedUploadRoute !== undefined && (
              <fieldset className="space-y-2">
                <legend className="text-sm font-medium text-jul-text">Paced request methods</legend>
                {UPLOAD_PACING_METHODS.map((method) => (
                  <Toggle
                    key={method}
                    label={`Pace ${method} request bodies`}
                    checked={uploadRouteMethods.includes(method)}
                    onChange={(on) => {
                      setUploadRouteMethods((previous) => toggleListValue(previous, method, on));
                      clearErrors();
                    }}
                  />
                ))}
                {uploadRouteMethods.length > 0 && (
                  <>
                    <p className="text-xs text-jul-muted">
                      Route timer overrides replace the policy values for this route only. Leave a
                      field empty to inherit. Edits apply to requests selected after publication;
                      requests already in progress keep their timers.
                    </p>
                    <TextField
                      label="Route admission timeout (optional, max 5s)"
                      value={uploadRouteTimers.admissionTimeout}
                      onChange={(admissionTimeout) => {
                        setUploadRouteTimers((previous) => ({ ...previous, admissionTimeout }));
                        clearErrors();
                      }}
                    />
                    <TextField
                      label="Route read stall timeout (optional)"
                      value={uploadRouteTimers.readStallTimeout}
                      onChange={(readStallTimeout) => {
                        setUploadRouteTimers((previous) => ({ ...previous, readStallTimeout }));
                        clearErrors();
                      }}
                    />
                    <TextField
                      label="Route maximum upload duration (optional, max 168h)"
                      value={uploadRouteTimers.maxDuration}
                      onChange={(maxDuration) => {
                        setUploadRouteTimers((previous) => ({ ...previous, maxDuration }));
                        clearErrors();
                      }}
                    />
                  </>
                )}
                {!uploadRouteBaseline?.version && (
                  <p role="alert" className="text-xs text-jul-warning">
                    The route revision is unavailable. Reload before editing this route.
                  </p>
                )}
              </fieldset>
            )}
            {uploadRouteStale && (
              <p role="alert" className="text-xs text-jul-warning">
                The route revision changed. Reopen the editor or reselect the route before review.
              </p>
            )}
            {uploadBasesMismatch && (
              <p role="alert" className="text-xs text-jul-warning">
                The policy and route revisions do not match or are unavailable. Reopen the editor,
                or review the policy and route separately.
              </p>
            )}
            <NumberField
              label="Measured downlink (bits per second, optional)"
              value={linkBitsPerSecond}
              onChange={(value) => {
                setLinkBitsPerSecond(value);
              }}
            />
            <p className="text-xs text-jul-muted">
              {linkBitsPerSecond > 0
                ? `Suggested initial ceiling: ${String(pacingHeadroomBytesPerSecond(linkBitsPerSecond))} bytes/s (80% of the link, bits ÷ 8). `
                : "As an initial ceiling, try 80–85% of the measured link: divide bits/s by eight for bytes/s. "}
              Size uploads separately from downloads. A 1 GiB upload takes approximately{" "}
              {uploadPacing.rateBytesPerSecond > 0
                ? `${(1073741824 / uploadPacing.rateBytesPerSecond).toFixed(1)} seconds`
                : "a configured positive rate"}{" "}
              at the full rate; concurrent uploads share it, so keep the maximum upload duration
              above the largest expected transfer. Enabling pacing or changing route opt-ins can
              briefly return 503 to new uploads on opted-in routes during publication.
            </p>
          </div>
        )}

        {kind === "cache" && (
          <div className="space-y-4">
            {!canRaw && (
              <div
                role="alert"
                className="rounded-md border border-jul-warning/40 bg-jul-warning/10 p-3 text-sm text-jul-warning"
              >
                Cache editing requires <span className="font-mono">config:raw</span> because the
                complete [cache] table is preserved as a raw, stage-only candidate. Typed
                compression and rate-limit editing remain available without this permission.
              </div>
            )}
            {canRaw && cacheBase.isError && (
              <div
                role="alert"
                className="rounded-md border border-jul-danger/40 bg-jul-danger/10 p-3 text-sm text-jul-danger"
              >
                The exact raw configuration could not be loaded. Cache review is blocked so a
                candidate can never be paired with the wrong base version.
              </div>
            )}
            <Toggle
              label="Enable cache"
              checked={cache.enabled}
              onChange={(enabled) => {
                setCache((previous) => ({ ...previous, enabled }));
                clearErrors();
              }}
            />
            <TextField
              label="Memory maximum size"
              value={cache.memoryMaxSize}
              onChange={(memoryMaxSize) => {
                setCache((previous) => ({ ...previous, memoryMaxSize }));
                clearErrors();
              }}
            />
            <TextField
              label="Disk path"
              value={cache.diskPath}
              onChange={(diskPath) => {
                setCache((previous) => ({ ...previous, diskPath }));
                clearErrors();
              }}
            />
            <TextField
              label="Disk maximum size"
              value={cache.diskMaxSize}
              onChange={(diskMaxSize) => {
                setCache((previous) => ({ ...previous, diskMaxSize }));
                clearErrors();
              }}
            />
            <TextField
              label="Maximum entry size"
              value={cache.maxEntrySize ?? ""}
              onChange={(maxEntrySize) => {
                setCache((previous) => ({ ...previous, maxEntrySize }));
                clearErrors();
              }}
            />
            <TextField
              label="Default TTL"
              value={cache.defaultTTL}
              onChange={(defaultTTL) => {
                setCache((previous) => ({ ...previous, defaultTTL }));
                clearErrors();
              }}
            />
            <TextField
              label="Stale while revalidate"
              value={cache.staleWhileRevalidate}
              onChange={(staleWhileRevalidate) => {
                setCache((previous) => ({ ...previous, staleWhileRevalidate }));
                clearErrors();
              }}
            />
            <TextField
              label="Stale if error"
              value={cache.staleIfError}
              onChange={(staleIfError) => {
                setCache((previous) => ({ ...previous, staleIfError }));
                clearErrors();
              }}
            />
            <Toggle
              label="Enable cold-miss fill lock"
              checked={Boolean(cache.lock)}
              onChange={(lock) => {
                setCache((previous) => ({
                  ...previous,
                  lock,
                  lockTimeout: lock ? (previous.lockTimeout ?? "") : "",
                }));
                clearErrors();
              }}
            />
            <TextField
              label="Fill-lock timeout"
              value={cache.lockTimeout ?? ""}
              onChange={(lockTimeout) => {
                setCache((previous) => ({ ...previous, lockTimeout }));
                clearErrors();
              }}
            />
            <Toggle
              label="Enable range-aware caching"
              checked={Boolean(cache.rangeEnabled)}
              onChange={(rangeEnabled) => {
                setCache((previous) => ({
                  ...previous,
                  rangeEnabled,
                  maxRanges: rangeEnabled ? (previous.maxRanges ?? 0) : 0,
                }));
                clearErrors();
              }}
            />
            <NumberField
              label="Maximum ranges"
              value={cache.maxRanges ?? 0}
              onChange={(maxRanges) => {
                setCache((previous) => ({ ...previous, maxRanges }));
                clearErrors();
              }}
            />
            {!cacheMaxRangesValid && (
              <p className="text-xs text-jul-danger">
                Maximum ranges must be an integer between 0 and 16 (and 0 when range-aware caching
                is disabled).
              </p>
            )}
            <TextField
              label="Trusted origin tag headers"
              hint="Comma-separated origin response headers for tag invalidation (e.g. Cache-Tag, Surrogate-Key). Max 8."
              placeholder="Cache-Tag, Surrogate-Key"
              value={(cache.tagHeaders ?? []).join(", ")}
              onChange={(raw) => {
                const tagHeaders = raw
                  .split(",")
                  .map((h) => h.trim())
                  .filter((h) => h !== "");
                setCache((previous) => ({
                  ...previous,
                  tagHeaders,
                  stripTagHeaders:
                    tagHeaders.length > 0 ? (previous.stripTagHeaders ?? true) : false,
                }));
                clearErrors();
              }}
            />
            {!cacheTagHeadersValid && (
              <p className="text-xs text-jul-danger">
                Tag headers must be 1 to 8 unique, non-reserved HTTP header token names (not ETag or
                Cache-Control).
              </p>
            )}
            {(cache.tagHeaders?.length ?? 0) > 0 && (
              <Toggle
                label="Strip configured tag headers from client responses"
                checked={cache.stripTagHeaders ?? true}
                onChange={(stripTagHeaders) => {
                  setCache((previous) => ({ ...previous, stripTagHeaders }));
                  clearErrors();
                }}
              />
            )}
            <Toggle
              label="Record decisions (256 records / 60s, memory only)"
              checked={cache.decisionSamples ?? false}
              onChange={(decisionSamples) => {
                setCache((previous) => ({ ...previous, decisionSamples }));
                clearErrors();
              }}
            />
            <AffectedRoutes
              title="Cached routes"
              paths={affected}
              emptyHint="No locations currently opt into caching."
            />
            {stats.data && (
              <p className="text-xs text-jul-muted">
                Current cache hit ratio: {(stats.data.cacheHitRatio * 100).toFixed(1)}%
              </p>
            )}
            <Suspense fallback={null}>
              <CacheInspectorPanel
                serverNames={unique((current.servers ?? []).flatMap((s) => s.server_names ?? []))}
              />
              <CacheInvalidationPanel
                cacheEnabled={current.cache?.enabled ?? cache.enabled}
                tagHeaders={current.cache?.tag_headers ?? cache.tagHeaders ?? []}
                serverNames={unique((current.servers ?? []).flatMap((s) => s.server_names ?? []))}
                routes={allRoutes}
                authorityMode={overview.data?.authority?.config_authority}
              />
            </Suspense>
          </div>
        )}

        {kind === "limits" && (
          <div className="space-y-4">
            {routeOptions.length === 0 ? (
              <p className="text-sm text-jul-muted">No server block is available.</p>
            ) : (
              <label className="block space-y-1">
                <span className="text-sm font-medium text-jul-text">Server</span>
                <select
                  value={selectedRoute === null ? "" : serverTargetKey(selectedRoute)}
                  className="w-full rounded-md border border-jul-border bg-jul-surface px-3 py-1.5 text-sm text-jul-text"
                  onChange={(event) => {
                    const next = routeOptions.find(
                      (route) => serverTargetKey(route) === event.target.value,
                    );
                    if (next !== undefined) selectServer(next);
                  }}
                >
                  {routeOptions.map((route) => (
                    <option key={serverTargetKey(route)} value={serverTargetKey(route)}>
                      {routeLabel(route)}
                    </option>
                  ))}
                </select>
              </label>
            )}
            <TextField
              label="Client maximum body size"
              value={serverLimits.bodyLimit}
              onChange={(bodyLimit) => {
                setServerLimits((previous) => ({ ...previous, bodyLimit }));
                setReferenceLimits((previous) => ({ ...previous, bodyLimit }));
                clearErrors();
              }}
            />
            <TextField
              label="Read timeout"
              value={serverLimits.readTimeout}
              onChange={(readTimeout) => {
                setServerLimits((previous) => ({ ...previous, readTimeout }));
                setReferenceLimits((previous) => ({ ...previous, readTimeout }));
                clearErrors();
              }}
            />
            <TextField
              label="Write timeout"
              value={serverLimits.writeTimeout}
              onChange={(writeTimeout) => {
                setServerLimits((previous) => ({ ...previous, writeTimeout }));
                setReferenceLimits((previous) => ({ ...previous, writeTimeout }));
                clearErrors();
              }}
            />
            <TextField
              label="Idle timeout"
              value={serverLimits.idleTimeout}
              onChange={(idleTimeout) => {
                setServerLimits((previous) => ({ ...previous, idleTimeout }));
                setReferenceLimits((previous) => ({ ...previous, idleTimeout }));
                clearErrors();
              }}
            />
            <div className="space-y-3 rounded-md border border-jul-border p-3">
              <p className="text-xs font-semibold uppercase tracking-wider text-jul-muted">
                Reference TOML only — not part of this structured operation
              </p>
              <TextField
                label="Proxy connect timeout"
                value={referenceLimits.proxyConnectTimeout}
                onChange={(proxyConnectTimeout) => {
                  setReferenceLimits((previous) => ({ ...previous, proxyConnectTimeout }));
                }}
              />
              <TextField
                label="Proxy read timeout"
                value={referenceLimits.proxyReadTimeout}
                onChange={(proxyReadTimeout) => {
                  setReferenceLimits((previous) => ({ ...previous, proxyReadTimeout }));
                }}
              />
              <TextField
                label="Proxy send timeout"
                value={referenceLimits.proxySendTimeout}
                onChange={(proxySendTimeout) => {
                  setReferenceLimits((previous) => ({ ...previous, proxySendTimeout }));
                }}
              />
              <NumberField
                label="Maximum failures"
                value={referenceLimits.maxFails}
                onChange={(maxFails) => {
                  setReferenceLimits((previous) => ({ ...previous, maxFails }));
                }}
              />
              <TextField
                label="Failure timeout"
                value={referenceLimits.failTimeout}
                onChange={(failTimeout) => {
                  setReferenceLimits((previous) => ({ ...previous, failTimeout }));
                }}
              />
              <pre className="overflow-auto whitespace-pre-wrap rounded bg-jul-bg p-2 text-xs text-jul-muted">
                {generateLimitsToml(referenceLimits)}
              </pre>
            </div>
          </div>
        )}

        {warnings.length > 0 && (
          <div className="rounded-md border border-jul-warning/40 bg-jul-warning/10 p-3 text-xs text-jul-warning">
            {warnings.map((warning) => (
              <p key={warning}>{warning}</p>
            ))}
          </div>
        )}
        {(localError ?? describePatchBatchError(batch.error)) && (
          <div
            role="alert"
            className="rounded-md border border-jul-danger/40 bg-jul-danger/10 p-3 text-xs text-jul-danger"
          >
            {localError ?? describePatchBatchError(batch.error)}
          </div>
        )}

        <div className="flex flex-wrap items-center justify-end gap-3 border-t border-jul-border pt-4">
          <ForbiddenAction permission="config:write" />
          <button
            type="button"
            onClick={onClose}
            className="rounded-md border border-jul-border px-3 py-1.5 text-sm text-jul-text"
          >
            Cancel
          </button>
          <button
            type="button"
            disabled={reviewDisabled}
            onClick={() => {
              if (kind === "cache") void reviewCache();
              else
                runTyped(
                  typedOperations,
                  kind === "download_pacing"
                    ? postRouteDirty
                      ? postRouteBaseline.version
                      : downloadPacingBaseVersion.current
                    : kind === "upload_pacing"
                      ? uploadRouteDirty
                        ? uploadRouteBaseline?.version
                        : uploadPacingBaseVersion.current
                      : undefined,
                );
            }}
            className="rounded-md bg-jul-accent px-3 py-1.5 text-sm font-medium text-jul-bg disabled:opacity-40"
          >
            {busy ? "Reviewing…" : kind === "cache" ? "Review staged change" : "Review changes"}
          </button>
        </div>
      </div>
    </Drawer>
    {discardConfirmation ? (
      <ConfirmDialog
        title={discardConfirmation.title}
        confirmLabel="Discard and switch"
        danger
        onCancel={() => {
          setDiscardConfirmation(null);
        }}
        onConfirm={() => {
          const pending = discardConfirmation;
          setDiscardConfirmation(null);
          pending.onConfirm();
        }}
      >
        {discardConfirmation.message}
      </ConfirmDialog>
    ) : null}
    </>
  );
}
