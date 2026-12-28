/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import {
  fetchTLS,
  fetchMTLS,
  type CertProjection,
  type MTLSServerProjection,
} from "@/api/client.ts";
import { PageHeader, Button, Loading } from "@/components/ui.tsx";
import { PanelError } from "@/components/PanelError.tsx";
import { TLSEditor } from "@/features/tls/TLSEditor.tsx";
import { MTLSEditor } from "@/features/tls/MTLSEditor.tsx";
import { mtlsServerSummary } from "@/lib/mtls.ts";
import { useRunPatch } from "@/lib/useRunPatch.ts";
import { usePersistentState } from "@/lib/usePersistentState.ts";
import {
  certificateHasNoLiveData,
  certificateIdentity,
  certificateReviewPriority,
} from "@/lib/certificates.ts";

function daysLeftColor(days: number | undefined): string {
  if (days === undefined) return "text-jul-muted";
  if (days <= 7) return "text-jul-danger";
  if (days <= 30) return "text-jul-warning";
  return "text-jul-success";
}

function CertCard({ cert }: { readonly cert: CertProjection }) {
  const daysLeft = cert.days_left;
  const hasError = cert.error && cert.error.length > 0;
  const hasNoLiveData = certificateHasNoLiveData(cert);
  const cardBorder = hasError
    ? "border-jul-danger/60"
    : hasNoLiveData
      ? "border-jul-warning/60"
      : "border-jul-border";

  return (
    <div className={`rounded-lg border ${cardBorder} bg-jul-surface p-4 space-y-3`}>
      {/* server names */}
      <div className="flex flex-wrap items-center gap-2">
        {cert.server_names.length > 0 ? (
          cert.server_names.map((sn) => (
            <span key={sn} className="font-mono text-sm font-semibold text-jul-text">
              {sn}
            </span>
          ))
        ) : (
          <span className="font-mono text-sm font-semibold text-jul-text">Unnamed certificate</span>
        )}
        {hasNoLiveData && (
          <span className="rounded-full bg-jul-warning/15 px-2 py-0.5 text-xs font-medium text-jul-warning">
            No live data
          </span>
        )}
        <span
          className={`ml-auto rounded-full px-2 py-0.5 text-xs font-medium ${
            cert.source === "acme"
              ? "bg-jul-accent/15 text-jul-accent"
              : "bg-jul-border text-jul-muted"
          }`}
        >
          {cert.source}
        </span>
      </div>

      {/* metadata */}
      <dl className="grid grid-cols-2 gap-x-4 gap-y-1 text-xs sm:grid-cols-3">
        {cert.listen && (
          <>
            <dt className="text-jul-muted">Listener</dt>
            <dd className="col-span-1 sm:col-span-2 font-mono text-jul-text">{cert.listen}</dd>
          </>
        )}
        {cert.source === "acme" && (
          <>
            <dt className="text-jul-muted">Status</dt>
            <dd className="col-span-1 sm:col-span-2 text-jul-text">
              {cert.state ?? (cert.not_after ? "available" : "unknown")}
            </dd>
          </>
        )}
        {hasNoLiveData && (
          <>
            <dt className="text-jul-warning">Live data</dt>
            <dd className="col-span-1 text-jul-warning sm:col-span-2">
              No installed-certificate metadata is available yet.
            </dd>
          </>
        )}
        {cert.variants && cert.variants.length > 0 && (
          <>
            <dt className="text-jul-muted">Certificate variants</dt>
            <dd className="col-span-1 sm:col-span-2 text-jul-text">
              <ul className="space-y-1">
                {cert.variants.map((variant) => {
                  const label =
                    variant.algorithm === "ecdsa-p256"
                      ? "ECDSA P-256"
                      : variant.algorithm === "rsa-2048"
                        ? "RSA-2048"
                        : variant.algorithm;
                  return (
                    <li key={variant.algorithm}>
                      {label}: {variant.state}
                      {variant.not_after && `; expires ${variant.not_after}`}
                      {variant.error && <span className="text-jul-danger">; {variant.error}</span>}
                      {variant.cleanup_warning && (
                        <span className="text-jul-warning">; {variant.cleanup_warning}</span>
                      )}
                    </li>
                  );
                })}
              </ul>
            </dd>
          </>
        )}
        {cert.issuer && (
          <>
            <dt className="text-jul-muted">Issuer</dt>
            <dd className="col-span-1 sm:col-span-2 font-mono text-jul-text">{cert.issuer}</dd>
          </>
        )}
        {cert.not_after && (
          <>
            <dt className="text-jul-muted">Expires</dt>
            <dd className="col-span-1 sm:col-span-2 font-mono text-jul-text">{cert.not_after}</dd>
          </>
        )}
        {daysLeft !== undefined && (
          <>
            <dt className="text-jul-muted">Days left</dt>
            <dd className={`col-span-1 sm:col-span-2 font-semibold ${daysLeftColor(daysLeft)}`}>
              {daysLeft}
            </dd>
          </>
        )}
        {hasError && (
          <>
            <dt className="text-jul-danger">Error</dt>
            <dd className="col-span-1 sm:col-span-2 text-jul-danger">{cert.error}</dd>
          </>
        )}
      </dl>
    </div>
  );
}

function MTLSCard({
  server,
  onEdit,
}: {
  readonly server: MTLSServerProjection;
  readonly onEdit: () => void;
}) {
  const { run } = useRunPatch();
  const active = server.mode !== "none";

  function toggleRequire(match: string, type: string, current: boolean): void {
    run({
      op: "location_toggle_require_client_cert",
      listen: server.listen,
      server_names: server.server_names ?? [],
      match_type: type,
      path: match,
      enabled: !current,
    });
  }

  return (
    <div className="space-y-3 rounded-lg border border-jul-border bg-jul-surface p-4">
      <div className="flex items-start justify-between gap-3">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-mono text-sm font-semibold text-jul-text">{server.listen}</span>
            {(server.server_names ?? []).map((sn) => (
              <span key={sn} className="font-mono text-xs text-jul-muted">
                {sn}
              </span>
            ))}
            <span
              className={`rounded-full px-2 py-0.5 text-xs font-medium ${
                active ? "bg-jul-accent/15 text-jul-accent" : "bg-jul-border text-jul-muted"
              }`}
            >
              {active ? server.mode : "off"}
            </span>
          </div>
          <p className="mt-1 truncate text-xs text-jul-muted">{mtlsServerSummary(server)}</p>
        </div>
        <button
          type="button"
          onClick={onEdit}
          className="shrink-0 rounded-md border border-jul-border px-2 py-1 text-xs text-jul-text hover:border-jul-accent"
        >
          Edit mTLS
        </button>
      </div>

      {server.locations.length > 0 && (
        <div className="space-y-1.5 border-t border-jul-border pt-3">
          <p className="text-xs text-jul-muted">
            Per-route client-certificate requirement (takes effect immediately):
          </p>
          {server.locations.map((loc) => (
            <div
              key={`${loc.type}:${loc.match}`}
              className="flex items-center justify-between gap-3"
            >
              <span className="truncate font-mono text-xs text-jul-text">
                {loc.match}
                <span className="ml-1 text-jul-muted">({loc.type})</span>
              </span>
              <button
                type="button"
                disabled={!active && !loc.require_client_cert}
                onClick={() => {
                  toggleRequire(loc.match, loc.type, loc.require_client_cert);
                }}
                className={`shrink-0 rounded-full px-2 py-0.5 text-xs font-medium disabled:opacity-40 ${
                  loc.require_client_cert
                    ? "bg-jul-success/15 text-jul-success"
                    : "border border-jul-border text-jul-muted hover:border-jul-accent"
                }`}
              >
                {loc.require_client_cert ? "Required ✓" : "Require cert"}
              </button>
            </div>
          ))}
          {!active && (
            <p className="text-xs text-jul-muted">
              Enable mutual TLS (mode request or require) above to require a certificate per route.
            </p>
          )}
        </div>
      )}
    </div>
  );
}

function MTLSSection() {
  const { data, isLoading, isError, error, refetch } = useQuery({
    queryKey: ["mtls"],
    queryFn: fetchMTLS,
  });
  const [editing, setEditing] = useState<MTLSServerProjection | null>(null);

  if (isLoading) return <Loading label="Loading mutual TLS…" />;
  if (isError || !data)
    return <PanelError error={error} resource="mutual TLS" onRetry={() => void refetch()} />;

  return (
    <section className="space-y-4">
      <div>
        <h2 className="text-lg font-semibold text-jul-text">Mutual TLS</h2>
        <p className="text-sm text-jul-muted">
          Verify client certificates on a TLS listener. Server-level settings (mode, CA bundle, CRL,
          SAN allow-list) apply to new TLS handshakes on reload; the per-route “require client
          certificate” toggle applies to the next request.
        </p>
      </div>

      {data.servers.length === 0 ? (
        <p className="text-sm text-jul-muted">
          No TLS-enabled server blocks. Add a TLS server above before configuring mutual TLS.
        </p>
      ) : (
        <div className="grid gap-4 sm:grid-cols-2">
          {data.servers.map((server, i) => (
            <MTLSCard
              key={`${server.listen}-${String(i)}`}
              server={server}
              onEdit={() => {
                setEditing(server);
              }}
            />
          ))}
        </div>
      )}

      {editing && (
        <MTLSEditor
          server={editing}
          onClose={() => {
            setEditing(null);
          }}
        />
      )}
    </section>
  );
}

function CertTable({ certs }: { readonly certs: CertProjection[] }) {
  const [sortBy, setSortBy] = useState<"days_left" | "source">("days_left");
  const [sortDir, setSortDir] = useState<"asc" | "desc">("asc");

  const sorted = [...certs].sort((a, b) => {
    if (sortBy === "days_left") {
      const av = a.days_left ?? Number.POSITIVE_INFINITY;
      const bv = b.days_left ?? Number.POSITIVE_INFINITY;
      return sortDir === "asc" ? av - bv : bv - av;
    }
    return sortDir === "asc" ? a.source.localeCompare(b.source) : b.source.localeCompare(a.source);
  });

  function toggle(col: "days_left" | "source") {
    if (sortBy === col) {
      setSortDir((d) => (d === "asc" ? "desc" : "asc"));
    } else {
      setSortBy(col);
      setSortDir("asc");
    }
  }

  return (
    <div className="overflow-x-auto rounded-lg border border-jul-border">
      <table className="w-full text-xs">
        <thead className="bg-jul-surface text-jul-muted">
          <tr>
            <th className="px-4 py-2 text-left font-semibold">Server Names</th>
            <th
              className="px-4 py-2 text-left font-semibold"
              aria-sort={
                sortBy === "source" ? (sortDir === "asc" ? "ascending" : "descending") : "none"
              }
            >
              <button
                type="button"
                className="select-none"
                aria-label="Sort by certificate source"
                onClick={() => {
                  toggle("source");
                }}
              >
                Source {sortBy === "source" ? (sortDir === "asc" ? "↑" : "↓") : ""}
              </button>
            </th>
            <th className="px-4 py-2 text-left font-semibold">Issuer</th>
            <th className="px-4 py-2 text-left font-semibold">Expires</th>
            <th
              className="px-4 py-2 text-left font-semibold"
              aria-sort={
                sortBy === "days_left" ? (sortDir === "asc" ? "ascending" : "descending") : "none"
              }
            >
              <button
                type="button"
                className="select-none"
                aria-label="Sort by days left"
                onClick={() => {
                  toggle("days_left");
                }}
              >
                Days left {sortBy === "days_left" ? (sortDir === "asc" ? "↑" : "↓") : ""}
              </button>
            </th>
            <th className="px-4 py-2 text-left font-semibold">Status</th>
          </tr>
        </thead>
        <tbody>
          {sorted.map((cert) => {
            const dl = cert.days_left;
            const expired = dl !== undefined && dl < 0;
            const warn = dl !== undefined && dl <= 7;
            const hasError = cert.error && cert.error.length > 0;
            const unknown = !cert.not_after && !hasError;
            const statusClass =
              expired || hasError
                ? "text-jul-danger"
                : warn
                  ? "text-jul-warning"
                  : unknown
                    ? "text-jul-muted"
                    : "text-jul-success";
            const statusText = hasError
              ? cert.error
              : expired
                ? "expired"
                : unknown
                  ? (cert.state ?? "unknown")
                  : warn
                    ? "renew soon"
                    : "ok";
            return (
              <tr
                key={`${cert.listen ?? ""}-${cert.server_names.join(",")}`}
                className="border-t border-jul-border hover:bg-jul-surface/50"
              >
                <td className="px-4 py-2 font-mono text-jul-text">
                  {cert.server_names.join(", ")}
                  {cert.listen ? ` (${cert.listen})` : ""}
                </td>
                <td className="px-4 py-2">
                  <span
                    className={`rounded-full px-2 py-0.5 text-xs font-medium ${
                      cert.source === "acme"
                        ? "bg-jul-accent/15 text-jul-accent"
                        : "bg-jul-border text-jul-muted"
                    }`}
                  >
                    {cert.source}
                  </span>
                </td>
                <td className="px-4 py-2 font-mono text-jul-text">{cert.issuer || "—"}</td>
                <td className="px-4 py-2 font-mono text-jul-text">{cert.not_after || "—"}</td>
                <td className={`px-4 py-2 font-semibold ${daysLeftColor(dl)}`}>{dl ?? "—"}</td>
                <td className={`px-4 py-2 font-semibold ${statusClass}`}>
                  <span>{statusText}</span>
                  {unknown && (
                    <span className="ml-2 rounded-full bg-jul-warning/15 px-2 py-0.5 text-jul-warning">
                      No live data
                    </span>
                  )}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

export function TLSPanel() {
  const [creating, setCreating] = useState(false);
  const [viewMode, setViewMode] = usePersistentState<"cards" | "table">("tls_view", "cards");
  const { data, isLoading, isError, error, refetch } = useQuery({
    queryKey: ["tls"],
    queryFn: fetchTLS,
  });

  if (isLoading) return <Loading label="Loading TLS certificates…" />;
  if (isError || !data)
    return <PanelError error={error} resource="TLS info" onRetry={() => void refetch()} />;
  const expiringSoon = data.filter((c) => c.days_left !== undefined && c.days_left <= 30);
  const missingLiveData = data.filter(certificateHasNoLiveData);
  const reviewedCards = [...data].sort(
    (a, b) => certificateReviewPriority(a) - certificateReviewPriority(b),
  );

  return (
    <div className="space-y-6">
      <PageHeader
        title="TLS & Certificates"
        description="Secure a listener with a certificate — automatically via ACME / Let's Encrypt, or with your own cert and key. The guided editor builds a TLS server block and routes it through the validated apply pipeline."
        actions={
          <div className="flex items-center gap-2">
            <div className="flex rounded-md border border-jul-border overflow-hidden">
              <button
                type="button"
                onClick={() => {
                  setViewMode("cards");
                }}
                className={`px-3 py-1 text-xs ${viewMode === "cards" ? "bg-jul-accent text-white" : "bg-jul-surface text-jul-text hover:bg-jul-border"}`}
              >
                Cards
              </button>
              <button
                type="button"
                onClick={() => {
                  setViewMode("table");
                }}
                className={`px-3 py-1 text-xs ${viewMode === "table" ? "bg-jul-accent text-white" : "bg-jul-surface text-jul-text hover:bg-jul-border"}`}
              >
                Table
              </button>
            </div>
            <Button
              variant="primary"
              onClick={() => {
                setCreating(true);
              }}
            >
              New TLS server
            </Button>
          </div>
        }
      />

      {expiringSoon.length > 0 && (
        <div className="rounded-lg border border-jul-warning/40 bg-jul-warning/10 px-4 py-3 text-sm text-jul-warning">
          {expiringSoon.length} certificate{expiringSoon.length > 1 ? "s" : ""} expiring within 30
          days.
        </div>
      )}

      {missingLiveData.length > 0 && (
        <div
          className="rounded-lg border border-jul-warning/40 bg-jul-warning/10 px-4 py-3 text-sm text-jul-warning"
          role="alert"
          aria-label="Certificates with no live data"
        >
          <strong>
            {missingLiveData.length} certificate{missingLiveData.length > 1 ? "s" : ""} with no live
            data:
          </strong>{" "}
          {missingLiveData.map(certificateIdentity).join(", ")}. Jul has not reported installed
          certificate metadata for{" "}
          {missingLiveData.length > 1 ? "these listeners" : "this listener"}. Check the listener and
          certificate issuance or file state below.
        </div>
      )}

      {data.length === 0 ? (
        <p className="text-jul-muted text-sm">
          No TLS-enabled server blocks. Use “New TLS server” to add one.
        </p>
      ) : viewMode === "cards" ? (
        <div className="grid gap-4 sm:grid-cols-2">
          {reviewedCards.map((cert, i) => (
            <CertCard key={`${cert.server_names.join(",")}-${String(i)}`} cert={cert} />
          ))}
        </div>
      ) : (
        <CertTable certs={data} />
      )}

      <MTLSSection />

      {creating && (
        <TLSEditor
          onClose={() => {
            setCreating(false);
          }}
        />
      )}
    </div>
  );
}
