/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

/**
 * Component tests for the Console v2 write flows. The CodeMirror editor is
 * mocked to a plain textarea so these tests stay fast and deterministic and
 * exercise the panel logic (validate-on-edit, diff preview, and the mandatory
 * apply/rollback confirmation gates) rather than the editor internals.
 */
import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { act, render, screen, fireEvent, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import type { ReactNode } from "react";

vi.mock("@/features/config/CodeEditor.tsx", () => ({
  CodeEditor: ({
    value,
    onChange,
    readOnly,
  }: {
    value: string;
    onChange: (v: string) => void;
    readOnly?: boolean;
  }) => (
    <textarea
      aria-label="editor"
      value={value}
      readOnly={readOnly ?? false}
      onChange={(e) => {
        onChange(e.target.value);
      }}
    />
  ),
}));

import { ConfigPanel } from "@/features/config/ConfigPanel.tsx";
import { HistoryPanel } from "@/features/history/HistoryPanel.tsx";
import { WizardPanel } from "@/features/wizard/WizardPanel.tsx";
import { DiffView } from "@/features/config/DiffView.tsx";
import { ConfirmDialog } from "@/components/ConfirmDialog.tsx";
import { PermissionContext } from "@/auth/usePermission.ts";
import { invalidateConfigurationState } from "@/lib/configInvalidation.ts";
import {
  takePendingDraft,
  setPendingDraft,
  type PendingPatchDraft,
} from "@/lib/configDraftHandoff.ts";
import type { ConfigDiff, ConfigPatch, PatchLifecycle } from "@/api/client.ts";
import type { RouteCorrectionProposalInput } from "@/api/routeCorrectionProposal.ts";

const realFetch = globalThis.fetch;

function Wrapper({ children }: { readonly children: ReactNode }) {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false, refetchInterval: false } },
  });
  return (
    <QueryClientProvider client={qc}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>
  );
}

function PermissionScope({
  children,
  permissions,
}: {
  readonly children: ReactNode;
  readonly permissions: readonly string[];
}) {
  return (
    <PermissionContext.Provider
      value={{
        identity: {
          principal: "test-operator",
          role: "custom",
          token_id: "",
          permissions: [...permissions],
          legacy: false,
        },
        isLoading: false,
        ready: true,
        has: (permission) => permissions.includes(permission),
      }}
    >
      {children}
    </PermissionContext.Provider>
  );
}

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

const HOT_LIFECYCLE: PatchLifecycle = {
  changes: [],
  can_apply_hot: true,
  can_stage_restart: true,
  hot_paths: ["servers"],
  restart_required_paths: [],
  new_listener_only_paths: [],
  ignored_deprecated_paths: [],
  validation_rejected_paths: [],
  pending_subsystems: [],
};

function rawPreview(baseVersion: string, diff: ConfigDiff): Response {
  return json({
    ok: true,
    base_version: baseVersion,
    valid: true,
    validation_errors: [],
    lifecycle: HOT_LIFECYCLE,
    diff,
  });
}

const RESTART_LIFECYCLE: PatchLifecycle = {
  changes: [],
  can_apply_hot: false,
  can_stage_restart: true,
  hot_paths: [],
  restart_required_paths: ["servers"],
  new_listener_only_paths: [],
  ignored_deprecated_paths: [],
  validation_rejected_paths: [],
  pending_subsystems: ["listener"],
};

function structuredDraft({
  ops,
  baseVersion,
  previewDiff,
  lifecycle = HOT_LIFECYCLE,
}: {
  readonly ops: ConfigPatch[];
  readonly baseVersion: string;
  readonly previewDiff: ConfigDiff;
  readonly lifecycle?: PatchLifecycle;
}): PendingPatchDraft {
  return {
    kind: "patch",
    ops,
    baseVersion,
    summary: previewDiff.summary,
    operationSummaries: ops.map((op, opIndex) => ({
      op_index: opIndex,
      op: op.op,
      summary: op.op,
    })),
    valid: true,
    validationErrors: [],
    previewDiff,
    lifecycle,
    recommendedAction: lifecycle.can_apply_hot
      ? "hot"
      : lifecycle.can_stage_restart
        ? "stage_restart"
        : "none",
    pendingRestart: { state: "none", subsystems: [] },
    candidateState: "not_requested",
    requiresFreshPreview: false,
  };
}

async function confirmApplyLive(): Promise<void> {
  const buttons = await screen.findAllByRole("button", { name: "Apply live" });
  const confirm = buttons[buttons.length - 1];
  if (confirm === undefined) throw new Error("Apply live confirmation button was not rendered.");
  await waitFor(() => {
    expect(confirm).toBeEnabled();
  });
  fireEvent.click(confirm);
}

// confirmRollback opens the rollback confirmation for the single seeded snapshot
// and clicks Confirm only once its diff preview has loaded — Confirm is disabled
// until the rollback-scoped diff resolves (N-02).
async function confirmRollback(): Promise<void> {
  fireEvent.click(await screen.findByRole("button", { name: "Rollback" }));
  const confirm = await screen.findByRole("button", { name: "Roll back" });
  await waitFor(() => {
    expect(confirm).not.toBeDisabled();
  });
  fireEvent.click(confirm);
}

interface Counters {
  apply: number;
  rollback: number;
}

function installRouter(): Counters {
  const counters: Counters = { apply: 0, rollback: 0 };
  globalThis.fetch = vi.fn((input: string) => {
    const url = input;
    if (url === "/api/config") {
      return Promise.resolve(
        json({ raw: 'listen = ":8443"\n', path: "/etc/jul.toml", base_version: "v1" }),
      );
    }
    if (url === "/api/config/validate") {
      return Promise.resolve(json({ ok: true, message: "Configuration is valid." }));
    }
    if (url === "/api/config/preview") {
      return Promise.resolve(
        rawPreview("v1", { summary: "1 change", additions: [{ kind: "listener", name: ":9000" }] }),
      );
    }
    if (url === "/api/config/apply?base_version=v1") {
      counters.apply += 1;
      return Promise.resolve(
        json({ ok: true, status: [{ group: "Traffic", name: "TLS", active: true }] }),
      );
    }
    if (url === "/api/runtime/overview") {
      // The panel polls the overview after an accepted apply to observe the
      // async stream-reload outcome; a clean snapshot settles it to fully live.
      return Promise.resolve(json({ product: "jul", version: "1", status: [] }));
    }
    if (url === "/api/config/history") {
      return Promise.resolve(json([{ id: "s1", time: "2026-01-01T00:00:00Z", size: 120 }]));
    }
    if (url === "/api/config/history/s1") {
      return Promise.resolve(json({ id: "s1", raw: 'listen = ":80"\n' }));
    }
    if (url === "/api/config/history/s1/diff") {
      return Promise.resolve(json({ summary: "1 change" }));
    }
    if (url === "/api/config/rollback") {
      counters.rollback += 1;
      return Promise.resolve(json({ status: "rolled back", id: "s1" }));
    }
    if (url === "/api/wizard/generate") {
      return Promise.resolve(json({ toml: 'listen = ":80"\n' }));
    }
    if (url === "/api/wizard/generate?format=patch") {
      return Promise.resolve(
        json({
          ops: [
            { op: "server_add", listen: ":80" },
            {
              op: "location_add",
              listen: ":80",
              match_set: { type: "prefix", path: "/" },
              action: { kind: "static", target: "/srv/site" },
            },
          ],
        }),
      );
    }
    if (url === "/api/config/patch/preview") {
      return Promise.resolve(
        json({
          ok: true,
          summary: "server :80 added; route / added",
          operation_summaries: [
            { op_index: 0, op: "server_add", summary: "server :80 added" },
            { op_index: 1, op: "location_add", summary: "route / added" },
          ],
          diff: { summary: "1 change", additions: [{ kind: "server", name: ":80" }] },
          base_version: "base",
          valid: true,
          validation_errors: [],
          lifecycle: HOT_LIFECYCLE,
        }),
      );
    }
    if (url === "/api/config/pending-restart") {
      return Promise.resolve(
        new Response(JSON.stringify({ pending: false }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        }),
      );
    }
    throw new Error(`unexpected fetch: ${url}`);
  }) as unknown as typeof fetch;
  return counters;
}

beforeEach(() => {
  takePendingDraft();
  sessionStorage.clear();
  installRouter();
});

afterEach(() => {
  globalThis.fetch = realFetch;
  vi.restoreAllMocks();
});

describe("DiffView", () => {
  it("renders summary and grouped changes", () => {
    render(
      <DiffView
        diff={{
          summary: "2 changes",
          additions: [{ kind: "listener", name: ":443" }],
          removals: [{ kind: "upstream", name: "old" }],
        }}
      />,
    );
    expect(screen.getByText("2 changes")).toBeInTheDocument();
    expect(screen.getByText(/Added/)).toBeInTheDocument();
    expect(screen.getByText(/Removed/)).toBeInTheDocument();
  });

  it("shows an empty state when nothing changed", () => {
    render(<DiffView diff={{ summary: "no changes" }} />);
    expect(screen.getByText(/No structural changes/)).toBeInTheDocument();
  });

  it("reports when consequence explanations were not returned", () => {
    const { rerender } = render(<DiffView diff={{ summary: "1 change" }} />);
    const message = /No consequence explanations were returned/;
    expect(screen.getByText(message)).toBeInTheDocument();

    rerender(<DiffView diff={{ summary: "1 change", explanations: [] }} />);
    expect(screen.queryByText(message)).not.toBeInTheDocument();
  });

  it("exposes affected pacing routes beyond the compact preview", () => {
    const routes = Array.from({ length: 24 }, (_, i) => `/media/${String(i + 1)}`);
    render(
      <DiffView diff={{
        summary: "Lending changed",
        explanations: [{
          code: "pacing_routes",
          kind: "warning",
          scope: "download",
          evidence_source: "candidate_configuration",
          evidence_state: "candidate_only",
          message: "Named routes: /media/1, … and 4 more",
          route_groups: [{ label: "Named routes", routes }],
        }],
      }} />,
    );
    const summary = screen.getByText("Named routes — all 24");
    const details = summary.closest("details");
    if (!details) throw new Error("Missing expandable named routes");
    expect(details.open).toBe(false);
    details.open = true;
    expect(within(details).getAllByRole("listitem")).toHaveLength(24);
    expect(within(details).getByText("/media/24")).toBeVisible();
  });

  it("keeps all critical and truncation notices visible", () => {
    const entry = (
      code: string,
      kind: "critical" | "warning" | "tradeoff" | "information",
      message: string,
    ) => ({
      code,
      kind,
      scope: "route",
      evidence_source: "candidate_configuration",
      evidence_state: "candidate_only",
      message,
    });
    render(
      <DiffView
        diff={{
          summary: "changes",
          explanations: [
            entry("one", "warning", "First warning"),
            entry("two", "warning", "Second warning"),
            entry("three", "critical", "Critical consequence"),
            entry(
              "catalogue.scope_summarized",
              "information",
              "Additional consequences summarized",
            ),
          ],
        }}
      />,
    );
    expect(screen.getByText("Critical consequence")).toBeVisible();
    expect(screen.getByText("Additional consequences summarized")).toBeVisible();
    expect(screen.getByText("More consequences (2)")).toBeInTheDocument();
  });

  it("shows the leading consequence and progressively discloses supporting advice", () => {
    render(
      <DiffView
        diff={{
          summary: "1 route changed",
          explanations: [
            {
              code: "access.route_auth_removed",
              kind: "critical",
              scope: "example /admin",
              evidence_source: "candidate_configuration",
              evidence_state: "candidate_only",
              message: "This removes the route's authentication check.",
              next_action: "Confirm the intended audience.",
              documentation: "docs/auth.md",
            },
            {
              code: "waf.request_outcome_unobserved",
              kind: "information",
              scope: "example /admin",
              evidence_source: "request_event_producer",
              evidence_state: "not_observed",
              message: "This preview contains no request-level evidence.",
            },
            {
              code: "routing.target_retargeted",
              kind: "warning",
              scope: "example /admin",
              evidence_source: "candidate_configuration",
              evidence_state: "candidate_only",
              message: "Matching traffic uses a different target.",
            },
          ],
        }}
      />,
    );

    const consequences = screen.getByRole("region", { name: "Configuration consequences" });
    expect(within(consequences).getByText("Critical")).toBeInTheDocument();
    expect(
      within(consequences).getByText("This removes the route's authentication check."),
    ).toBeInTheDocument();
    expect(
      within(consequences).getByText("Next: Confirm the intended audience."),
    ).toBeInTheDocument();
    expect(within(consequences).getByText("docs/auth.md")).toBeInTheDocument();
    expect(within(consequences).getByText("More consequences (1)")).toBeInTheDocument();
  });
});

describe("ConfirmDialog", () => {
  it("invokes confirm and cancel callbacks", () => {
    const onConfirm = vi.fn();
    const onCancel = vi.fn();
    render(
      <ConfirmDialog title="Sure?" confirmLabel="Do it" onConfirm={onConfirm} onCancel={onCancel}>
        body
      </ConfirmDialog>,
    );
    fireEvent.click(screen.getByText("Do it"));
    expect(onConfirm).toHaveBeenCalledOnce();
    fireEvent.click(screen.getByText("Cancel"));
    expect(onCancel).toHaveBeenCalledOnce();
  });
});

describe("ConfigPanel apply flow", () => {
  it("re-previews the same raw candidate against a different baseline", async () => {
    let version = "v1";
    const candidate = 'listen = ":9000"\n';
    const previews: Array<{ base: string | null; candidate: string | undefined }> = [];
    const diff = (base: string): ConfigDiff => ({
      summary: "1 change",
      explanations: [
        {
          code: "test.baseline",
          kind: "critical",
          scope: "route",
          evidence_source: "candidate_configuration",
          evidence_state: "candidate_only",
          message: `Consequence for ${base}`,
        },
      ],
    });
    globalThis.fetch = vi.fn((input: string, init?: RequestInit) => {
      if (input === "/api/config")
        return Promise.resolve(json({ raw: `# ${version}\n`, base_version: version }));
      if (input === "/api/config/pending-restart") return Promise.resolve(json({ pending: false }));
      if (input === "/api/config/validate") return Promise.resolve(json({ ok: true }));
      if (input === "/api/config/diff") return Promise.resolve(json(diff(version)));
      if (input === "/api/config/preview") {
        const base = new Headers(init?.headers).get("X-Jul-Base-Version");
        previews.push({ base, candidate: typeof init?.body === "string" ? init.body : undefined });
        return Promise.resolve(
          json({
            ok: true,
            base_version: base,
            valid: true,
            validation_errors: [],
            lifecycle: HOT_LIFECYCLE,
            diff: diff(version),
          }),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const panel = () => (
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <ConfigPanel />
        </MemoryRouter>
      </QueryClientProvider>
    );

    const first = render(panel());
    const firstEditor = await screen.findByLabelText("editor");
    fireEvent.change(firstEditor, { target: { value: candidate } });
    expect(await screen.findByText("Consequence for v1")).toBeVisible();
    fireEvent.change(firstEditor, { target: { value: `${candidate}# another edit\n` } });
    expect(screen.queryByText("Consequence for v1")).not.toBeInTheDocument();
    fireEvent.change(firstEditor, { target: { value: candidate } });
    first.unmount();

    version = "v2";
    qc.setQueryData(["raw-config"], { raw: "# v2\n", base_version: "v2" });
    render(panel());
    fireEvent.change(await screen.findByLabelText("editor"), { target: { value: candidate } });
    expect(await screen.findByText("Consequence for v2")).toBeVisible();
    expect(screen.queryByText("Consequence for v1")).not.toBeInTheDocument();
    expect(previews).toEqual([
      { base: "v1", candidate },
      { base: "v2", candidate },
    ]);
  });

  it.each(["configured policy", "retained override"])(
    "hides stale advice and blocks apply when the %s raw preview conflicts",
    async (mode) => {
      let version = "v1";
      let failReload = mode === "configured policy";
      let resolveConflict: ((response: Response) => void) | undefined;
      const previews: Array<{ base: string | null; url: string }> = [];
      globalThis.fetch = vi.fn((input: string, init?: RequestInit) => {
        if (input === "/api/config") {
          if (version === "v2" && failReload) {
            failReload = false;
            return Promise.resolve(json({ error: "Reload unavailable" }, 503));
          }
          return Promise.resolve(json({ raw: `# ${version}\n`, base_version: version }));
        }
        if (input === "/api/config/pending-restart")
          return Promise.resolve(json({ pending: false }));
        if (input === "/api/config/validate") return Promise.resolve(json({ ok: true }));
        if (input.startsWith("/api/config/preview")) {
          const base = new Headers(init?.headers).get("X-Jul-Base-Version");
          previews.push({ base, url: input });
          if (version !== base) {
            return new Promise<Response>((resolve) => {
              resolveConflict = resolve;
            });
          }
          return Promise.resolve(
            json({
              ok: true,
              base_version: base,
              valid: true,
              validation_errors: [],
              lifecycle: HOT_LIFECYCLE,
              diff: { summary: "Old baseline advice" },
            }),
          );
        }
        throw new Error(`unexpected fetch: ${input}`);
      }) as unknown as typeof fetch;
      const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      render(
        <QueryClientProvider client={qc}>
          <MemoryRouter>
            <ConfigPanel />
          </MemoryRouter>
        </QueryClientProvider>,
      );

      const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
      fireEvent.change(editor, { target: { value: 'listen = ":9000"\n' } });
      expect(await screen.findByText("Old baseline advice")).toBeVisible();
      if (mode === "retained override") {
        fireEvent.change(screen.getByLabelText("Cache behavior for this change"), {
          target: { value: "retain" },
        });
        await waitFor(() => {
          expect(previews).toContainEqual({
            base: "v1",
            url: "/api/config/preview?cache_cutover=retain",
          });
        });
        expect(await screen.findByText("Old baseline advice")).toBeVisible();
      }

      version = "v2";
      act(() => {
        void qc.invalidateQueries({
          queryKey: [mode === "retained override" ? "config-cutover-preview" : "config-diff"],
        });
      });
      await waitFor(() => {
        expect(resolveConflict).toBeDefined();
        expect(screen.queryByText("Old baseline advice")).not.toBeInTheDocument();
      });
      act(() => {
        resolveConflict?.(json({ ok: false, conflict: true, current_version: "v2" }, 409));
      });
      expect(await screen.findByText("Preview is stale")).toBeVisible();
      if (mode === "retained override") {
        fireEvent.change(screen.getByLabelText("Cache behavior for this change"), {
          target: { value: "" },
        });
        expect(screen.getByText("Preview is stale")).toBeVisible();
      }
      expect(screen.queryByText("Old baseline advice")).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Apply live" })).toBeDisabled();
      fireEvent.click(screen.getByRole("button", { name: "Reload latest config" }));
      if (mode === "configured policy") {
        expect(await screen.findByText(/Reload unavailable/)).toBeVisible();
        expect(editor.value).toBe('listen = ":9000"\n');
        expect(screen.getByRole("button", { name: "Apply live" })).toBeDisabled();
        fireEvent.click(screen.getByRole("button", { name: "Reload latest config" }));
      }
      await waitFor(() => {
        expect(editor.value).toBe("# v2\n");
      });
    },
  );

  it("hides raw advice when configuration invalidation discovers a newer baseline", async () => {
    let version = "v1";
    globalThis.fetch = vi.fn((input: string, init?: RequestInit) => {
      if (input === "/api/config")
        return Promise.resolve(json({ raw: `# ${version}\n`, base_version: version }));
      if (input === "/api/config/pending-restart") return Promise.resolve(json({ pending: false }));
      if (input === "/api/config/validate") return Promise.resolve(json({ ok: true }));
      if (input === "/api/config/preview") {
        const base = new Headers(init?.headers).get("X-Jul-Base-Version");
        return Promise.resolve(
          base === version
            ? rawPreview(version, { summary: "Old baseline advice" })
            : json({ ok: false, conflict: true, current_version: version }, 409),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <ConfigPanel />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    fireEvent.change(await screen.findByLabelText("editor"), {
      target: { value: 'listen = ":9000"\n' },
    });
    expect(await screen.findByText("Old baseline advice")).toBeVisible();
    version = "v2";
    await act(async () => {
      await invalidateConfigurationState(qc);
    });
    expect(await screen.findByText("Preview is stale")).toBeVisible();
    expect(screen.queryByText("Old baseline advice")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Apply live" })).toBeDisabled();
  });

  it.each(["missing base", "mismatched response"])(
    "refuses raw advice when the preview has a %s",
    async (failure) => {
      const previews = vi.fn();
      globalThis.fetch = vi.fn((input: string) => {
        if (input === "/api/config") {
          return Promise.resolve(
            json({
              raw: 'listen = ":8443"\n',
              ...(failure === "missing base" ? {} : { base_version: "v1" }),
            }),
          );
        }
        if (input === "/api/config/pending-restart")
          return Promise.resolve(json({ pending: false }));
        if (input === "/api/config/validate") return Promise.resolve(json({ ok: true }));
        if (input === "/api/config/preview") {
          previews();
          return Promise.resolve(rawPreview("other-version", { summary: "Untrusted advice" }));
        }
        throw new Error(`unexpected fetch: ${input}`);
      }) as unknown as typeof fetch;
      render(
        <Wrapper>
          <ConfigPanel />
        </Wrapper>,
      );
      fireEvent.change(await screen.findByLabelText("editor"), {
        target: { value: 'listen = ":9000"\n' },
      });
      expect(
        await screen.findByText(
          failure === "missing base"
            ? /The base version is unavailable/
            : /The preview did not match the reviewed base version/,
        ),
      ).toBeVisible();
      expect(screen.queryByText("Untrusted advice")).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Apply live" })).toBeDisabled();
      expect(previews).toHaveBeenCalledTimes(failure === "missing base" ? 0 : 1);
    },
  );

  it("refreshes each raw handoff against its own candidate and pinned base", async () => {
    const previews: string[] = [];
    globalThis.fetch = vi.fn((input: string, init?: RequestInit) => {
      if (input === "/api/config")
        return Promise.resolve(json({ raw: "# baseline\n", base_version: "v1" }));
      if (input === "/api/config/pending-restart") {
        return Promise.resolve(
          json({
            pending: true,
            status: {
              state: "managed_staged",
              managed: true,
              staged: true,
              staged_version: "v1",
              serving_version: "serving",
              subsystems: ["cache"],
              discard_available: true,
              inconsistent: false,
            },
          }),
        );
      }
      if (input === "/api/config/preview") {
        const candidate = typeof init?.body === "string" ? init.body : "";
        expect(new Headers(init?.headers).get("X-Jul-Base-Version")).toBe("v1");
        previews.push(candidate);
        return Promise.resolve(rawPreview("v1", { summary: `Refreshed ${candidate}` }));
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const panel = () => (
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <ConfigPanel />
        </MemoryRouter>
      </QueryClientProvider>
    );
    const handoff = (toml: string) => ({
      kind: "toml" as const,
      toml,
      baseVersion: "v1",
      previewDiff: { summary: "Old pending-state assessment" },
      lifecycle: RESTART_LIFECYCLE,
      recommendedAction: "stage_restart" as const,
      pendingRestart: { state: "none" as const, subsystems: [] },
      candidateState: "memory_only" as const,
    });

    setPendingDraft(handoff("# first"));
    const first = render(panel());
    expect(await screen.findByText("Refreshed # first")).toBeVisible();
    first.unmount();
    setPendingDraft(handoff("# second"));
    render(panel());
    expect(await screen.findByText("Refreshed # second")).toBeVisible();
    expect(screen.queryByText("Refreshed # first")).not.toBeInTheDocument();
    expect(previews).toEqual(["# first", "# second"]);
  });

  it("hides a raw handoff's lifecycle assessment when its base has changed", async () => {
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config")
        return Promise.resolve(json({ raw: "# latest\n", base_version: "v2" }));
      if (input === "/api/config/pending-restart") return Promise.resolve(json({ pending: false }));
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    setPendingDraft({
      kind: "toml",
      toml: "# candidate\n",
      baseVersion: "v1",
      previewDiff: { summary: "Old baseline advice" },
      lifecycle: RESTART_LIFECYCLE,
      recommendedAction: "stage_restart",
      pendingRestart: { state: "none", subsystems: [] },
      candidateState: "memory_only",
    });
    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );

    expect(await screen.findByText(/The base configuration changed/)).toBeVisible();
    expect(screen.queryByText("Old baseline advice")).not.toBeInTheDocument();
    expect(
      screen.queryByRole("region", { name: "Cache lifecycle assessment" }),
    ).not.toBeInTheDocument();
  });

  it("requires explicit confirmation before applying", async () => {
    const counters = installRouter();
    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );

    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
    expect(editor.value).toContain('listen = ":8443"');
    // AC-12: a config:raw operator editing raw TOML is told, truthfully, that the
    // editor holds the PERSISTED editable configuration — not a proposed candidate,
    // and never the misleading "live" (runtime may differ from disk).
    const persistedLabel = document.querySelector('[data-source-view="persisted-editable"]');
    expect(persistedLabel).not.toBeNull();
    expect(persistedLabel?.textContent).toMatch(/persisted configuration/i);
    expect((persistedLabel?.textContent ?? "").toLowerCase()).not.toContain("live configuration");
    expect(document.querySelector('[data-source-view="candidate-readonly"]')).toBeNull();

    // Edit → becomes dirty → validates → Apply enabled.
    fireEvent.change(editor, { target: { value: 'listen = ":9000"\n' } });
    const applyBtn = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(applyBtn).toBeEnabled();
    });

    // Opening the confirm dialog must NOT apply yet.
    fireEvent.click(applyBtn);
    expect(await screen.findByText("Apply live?")).toBeInTheDocument();
    expect(counters.apply).toBe(0);

    // Confirm → apply happens, outcome banner shown.
    await confirmApplyLive();
    await waitFor(() => {
      expect(counters.apply).toBe(1);
    });
    expect(await screen.findByText("Applied — runtime reloading")).toBeInTheDocument();
  });

  it("renders a terminal no-change apply without claiming a runtime swap", async () => {
    let overviewReads = 0;
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config") {
        return Promise.resolve(
          json({ raw: 'listen = ":8443"\n', path: "/etc/jul.toml", base_version: "v1" }),
        );
      }
      if (input === "/api/config/validate") {
        return Promise.resolve(json({ ok: true, message: "Configuration is valid." }));
      }
      if (input === "/api/config/preview") {
        return Promise.resolve(rawPreview("v1", { summary: "formatting-only change" }));
      }
      if (input.startsWith("/api/config/apply")) {
        return Promise.resolve(
          json({
            ok: true,
            apply_id: "rl_noop",
            mode: "hot",
            version: "v1",
            persisted_version: "v1",
            serving_version: "v1",
            reload: {
              id: "rl_noop",
              outcome: "no_change",
              persisted: true,
              published: false,
              http: { status: "skipped" },
              stream: { status: "skipped" },
              admin: { status: "skipped" },
            },
          }),
        );
      }
      if (input === "/api/config/applies/rl_noop") {
        return Promise.resolve(
          json({
            id: "rl_noop",
            state: "terminal",
            operation: "config.apply",
            result: {
              ok: true,
              apply_id: "rl_noop",
              mode: "hot",
              reload: { id: "rl_noop", outcome: "no_change", published: false },
            },
          }),
        );
      }
      if (input === "/api/config/pending-restart") {
        return Promise.resolve(json({ pending: false }));
      }
      if (input === "/api/runtime/overview") {
        overviewReads += 1;
        return Promise.resolve(json({ product: "jul", version: "1", status: [] }));
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;

    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );
    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
    fireEvent.change(editor, { target: { value: '# comment\nlisten = ":8443"\n' } });
    const applyButton = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(applyButton).toBeEnabled();
    });
    fireEvent.click(applyButton);
    await confirmApplyLive();

    expect(await screen.findByText("Configuration already effective")).toBeInTheDocument();
    expect(
      screen.getByText(/No runtime generation or subsystem resources were replaced/),
    ).toBeInTheDocument();
    expect(screen.queryByText(/is now serving/i)).not.toBeInTheDocument();
    expect(overviewReads).toBe(0);
  });

  it("shows an apply-progress spinner while the apply request is in flight", async () => {
    let resolveApply: (r: Response) => void = () => {
      /* set below */
    };
    const applyInFlight = new Promise<Response>((res) => {
      resolveApply = res;
    });
    let applied = 0;
    globalThis.fetch = vi.fn((input: string) => {
      const url = input;
      if (url === "/api/config") {
        return Promise.resolve(
          json({ raw: 'listen = ":8443"\n', path: "/etc/jul.toml", base_version: "v1" }),
        );
      }
      if (url === "/api/config/validate") {
        return Promise.resolve(json({ ok: true, message: "Configuration is valid." }));
      }
      if (url === "/api/config/preview") {
        return Promise.resolve(
          rawPreview("v1", {
            summary: "1 change",
            additions: [{ kind: "listener", name: ":9000" }],
          }),
        );
      }
      if (url === "/api/config/apply?base_version=v1") {
        applied += 1;
        return applyInFlight;
      }
      if (url === "/api/runtime/overview") {
        // The panel polls the overview after an accepted apply to learn the
        // async stream-reload outcome; a clean snapshot settles it to fully live.
        return Promise.resolve(json({ product: "jul", version: "1", status: [] }));
      }
      if (url === "/api/config/pending-restart") {
        return Promise.resolve(
          new Response(JSON.stringify({ pending: false }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${url}`);
    }) as unknown as typeof fetch;

    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );

    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
    fireEvent.change(editor, { target: { value: 'listen = ":9000"\n' } });
    const applyBtn = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(applyBtn).toBeEnabled();
    });
    fireEvent.click(applyBtn);
    await confirmApplyLive();

    // While the request is pending the button reports progress.
    expect(await screen.findByRole("button", { name: "Applying…" })).toBeInTheDocument();

    // Resolve and let the panel settle so no state updates leak past the test.
    resolveApply(json({ ok: true, status: [] }));
    await waitFor(() => {
      expect(applied).toBe(1);
    });
    await screen.findByText("Applied — runtime reloading");
  });

  it("renders structured validation issues with their config path", async () => {
    globalThis.fetch = vi.fn((input: string) => {
      const url = input;
      if (url === "/api/config") {
        return Promise.resolve(json({ raw: 'listen = ":8443"\n', path: "/etc/jul.toml" }));
      }
      if (url === "/api/config/validate") {
        return Promise.resolve(
          json({
            ok: false,
            message: "The draft configuration is invalid.",
            errors: [
              {
                code: "unknown_upstream",
                path: "servers[0].locations[1]",
                summary: "Upstream reference points to a pool that does not exist.",
                detail: "Create the upstream in the config or choose an existing one.",
                severity: "error",
              },
            ],
          }),
        );
      }
      if (url === "/api/config/pending-restart") {
        return Promise.resolve(
          new Response(JSON.stringify({ pending: false }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${url}`);
    }) as unknown as typeof fetch;

    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );

    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
    fireEvent.change(editor, { target: { value: 'listen = ":9000"\n' } });

    // The config path is surfaced as a chip in front of the human summary.
    expect(await screen.findByText("servers[0].locations[1]")).toBeInTheDocument();
    expect(
      screen.getByText(/Upstream reference points to a pool that does not exist\./),
    ).toBeInTheDocument();

    // An invalid draft must keep Apply disabled.
    expect(screen.getByRole("button", { name: "Apply live" })).toBeDisabled();
  });

  it("reconciles the raw editor after an atomic patch apply", async () => {
    takePendingDraft(); // clear any leftover handoff state
    let patchApplies = 0;
    let rawApplyBaseVersion: string | null = null;
    let configReads = 0;
    globalThis.fetch = vi.fn((input: string) => {
      const url = input;
      if (url === "/api/config") {
        configReads += 1;
        return Promise.resolve(
          json({
            raw: configReads === 1 ? 'listen = ":8443"\n' : 'listen = ":9000"\n',
            path: "/etc/jul.toml",
            base_version: configReads === 1 ? "v1" : "v2",
          }),
        );
      }
      if (url === "/api/config/patch/candidate") {
        return Promise.resolve(
          json({ ok: true, candidate: 'listen = ":9000"\n', base_version: "v1" }),
        );
      }
      if (url === "/api/config/patch/apply") {
        patchApplies += 1;
        return Promise.resolve(
          json({
            ok: true,
            version: "v2",
            summary: ["1 change"],
            diff: { summary: "1 change", additions: [{ kind: "listener", name: ":9000" }] },
            status: [{ group: "Traffic", name: "TLS", active: true }],
          }),
        );
      }
      if (url.startsWith("/api/config/apply")) {
        rawApplyBaseVersion = new URL(url, "http://x").searchParams.get("base_version");
        return Promise.resolve(json({ ok: true, status: [], version: "v3" }));
      }
      if (url === "/api/config/validate") {
        return Promise.resolve(json({ ok: true, message: "Configuration is valid." }));
      }
      if (url === "/api/config/preview") {
        return Promise.resolve(rawPreview("v2", { summary: "1 change" }));
      }
      if (url === "/api/config/pending-restart") {
        return Promise.resolve(
          new Response(JSON.stringify({ pending: false }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${url}`);
    }) as unknown as typeof fetch;

    setPendingDraft(
      structuredDraft({
        ops: [{ op: "server_toggle_http3", listen: ":9000", enabled: true }],
        baseVersion: "v1",
        previewDiff: {
          summary: "1 change",
          additions: [{ kind: "listener", name: ":9000" }],
        },
      }),
    );

    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );

    // The panel lands in patch mode showing the read-only candidate.
    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
    await waitFor(() => {
      expect(editor.value).toContain('listen = ":9000"');
    });
    // AC-12: the source view is labeled truthfully as a proposed candidate, not
    // the live config — the operator must never mistake it for the running one.
    const candidateLabel = document.querySelector('[data-source-view="candidate-readonly"]');
    expect(candidateLabel?.textContent).toMatch(/proposed candidate/i);
    expect((candidateLabel?.textContent ?? "").toLowerCase()).not.toContain("editable");
    expect(document.querySelector('[data-source-view="persisted-editable"]')).toBeNull();
    const patchBtn = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(patchBtn).toBeEnabled();
    });

    // Apply the patch through the confirm gate.
    fireEvent.click(patchBtn);
    await confirmApplyLive();
    await waitFor(() => {
      expect(patchApplies).toBe(1);
    });

    // Patch mode is exited only after fetching the authoritative persisted raw
    // configuration, so a fresh "Apply live" button is disabled.
    const rawBtn = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(rawBtn).toBeDisabled();
      expect(editor.value).toContain('listen = ":9000"');
    });

    // A follow-up raw edit applies with the *new* base_version (v2) returned by
    // the patch apply — not the stale v1 — so there is no spurious 409.
    fireEvent.change(editor, { target: { value: 'listen = ":9001"\n' } });
    await waitFor(() => {
      expect(rawBtn).toBeEnabled();
    });
    fireEvent.click(rawBtn);
    await confirmApplyLive();
    await waitFor(() => {
      expect(rawApplyBaseVersion).toBe("v2");
    });
  });

  it("allows structured patch review when raw config is forbidden", async () => {
    takePendingDraft(); // clear any leftover handoff state
    let patchApplies = 0;
    let candidateCalls = 0;
    globalThis.fetch = vi.fn((input: string) => {
      const url = input;
      if (url === "/api/config") {
        // Operator lacks config:raw.
        return Promise.resolve(json({ error: "forbidden" }, 403));
      }
      if (url === "/api/config/patch/candidate") {
        // Defensive: if the panel ever requested the protected candidate for a
        // principal without config:raw it would be counted here. It must not.
        candidateCalls += 1;
        return Promise.resolve(json({ error: "forbidden" }, 403));
      }
      if (url === "/api/config/patch/apply") {
        patchApplies += 1;
        return Promise.resolve(
          json({
            ok: true,
            version: "v2",
            summary: ["1 change"],
            diff: { summary: "1 change", additions: [{ kind: "listener", name: ":9000" }] },
            status: [{ group: "Traffic", name: "TLS", active: true }],
          }),
        );
      }
      if (url === "/api/config/pending-restart") {
        return Promise.resolve(
          new Response(JSON.stringify({ pending: false }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${url}`);
    }) as unknown as typeof fetch;

    setPendingDraft(
      structuredDraft({
        ops: [{ op: "server_toggle_http3", listen: ":9000", enabled: true }],
        baseVersion: "v1",
        previewDiff: {
          summary: "1 change",
          additions: [{ kind: "listener", name: ":9000" }],
        },
      }),
    );

    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );

    // The raw editor is replaced by a permission notice; the diff is still shown.
    expect(await screen.findByText(/Raw configuration preview is hidden/)).toBeInTheDocument();
    expect(screen.getAllByText(/1 change/).length).toBeGreaterThan(0);
    // AC-12: without config:raw the operator reviews a diff only — the source
    // view says so and never claims to show the live or candidate config text.
    const diffOnlyLabel = document.querySelector('[data-source-view="diff-only"]');
    expect(diffOnlyLabel).not.toBeNull();
    expect(diffOnlyLabel?.textContent).toMatch(/diff only/i);
    expect(document.querySelector('[data-source-view="candidate-readonly"]')).toBeNull();

    const patchBtn = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(patchBtn).toBeEnabled();
    });

    fireEvent.click(patchBtn);
    await confirmApplyLive();
    await waitFor(() => {
      expect(patchApplies).toBe(1);
    });
    // The protected candidate endpoint must never be consulted without
    // config:raw — the diff-only review path applies via server-side atomic
    // recomputation, so no candidate TOML is ever requested or exposed.
    expect(candidateCalls).toBe(0);
  });

  it("fetches the protected candidate and shows it read-only for a config:raw operator", async () => {
    takePendingDraft(); // clear any leftover handoff state
    let candidateBody: unknown = null;
    globalThis.fetch = vi.fn((input: string, init?: RequestInit) => {
      const url = input;
      if (url === "/api/config") {
        return Promise.resolve(
          json({ raw: 'listen = ":8443"\n', path: "/etc/jul.toml", base_version: "v1" }),
        );
      }
      if (url === "/api/config/patch/candidate") {
        candidateBody = JSON.parse(typeof init?.body === "string" ? init.body : "null");
        return Promise.resolve(
          json({ ok: true, candidate: 'listen = ":9000"\n', base_version: "v1" }),
        );
      }
      if (url === "/api/config/pending-restart") {
        return Promise.resolve(
          new Response(JSON.stringify({ pending: false }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${url}`);
    }) as unknown as typeof fetch;

    setPendingDraft(
      structuredDraft({
        ops: [{ op: "server_toggle_http3", listen: ":9000", enabled: true }],
        baseVersion: "v1",
        previewDiff: {
          summary: "1 change",
          additions: [{ kind: "listener", name: ":9000" }],
        },
      }),
    );

    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );

    // The panel fetches the server candidate and flips the source view to a
    // truthful read-only "proposed candidate" (never the persisted bytes).
    await waitFor(() => {
      const el = document.querySelector('[data-source-view="candidate-readonly"]');
      expect(el).not.toBeNull();
      expect(el?.textContent).toMatch(/proposed candidate/i);
    });
    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
    await waitFor(() => {
      expect(editor.value).toContain('listen = ":9000"');
    });
    // The candidate is presented read-only — an operator reviews it but cannot
    // edit the server-computed proposed configuration in place.
    expect(editor.readOnly).toBe(true);
    // The candidate request pins the exact reviewed ops + base_version so a
    // concurrent change is rejected rather than silently clobbered.
    expect(candidateBody).toEqual({
      base_version: "v1",
      ops: [{ op: "server_toggle_http3", listen: ":9000", enabled: true }],
    });
    // Apply is enabled only once the candidate has resolved.
    const patchBtn = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(patchBtn).toBeEnabled();
    });
  });

  it("keeps the persisted baseline and blocks apply when the candidate preview is stale", async () => {
    takePendingDraft(); // clear any leftover handoff state
    globalThis.fetch = vi.fn((input: string) => {
      const url = input;
      if (url === "/api/config") {
        return Promise.resolve(
          json({ raw: 'listen = ":8443"\n', path: "/etc/jul.toml", base_version: "v2" }),
        );
      }
      if (url === "/api/config/patch/candidate") {
        return Promise.resolve(
          json({ conflict: true, message: "stale", current_version: "v2" }, 409),
        );
      }
      if (url === "/api/config/pending-restart") {
        return Promise.resolve(
          new Response(JSON.stringify({ pending: false }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${url}`);
    }) as unknown as typeof fetch;

    setPendingDraft(
      structuredDraft({
        ops: [{ op: "server_toggle_http3", listen: ":9000", enabled: true }],
        baseVersion: "v1",
        previewDiff: {
          summary: "1 change",
          additions: [{ kind: "listener", name: ":9000" }],
        },
      }),
    );

    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );

    // A stale preview is surfaced honestly: the candidate pane shows the current
    // persisted baseline (never a fabricated candidate) and apply is blocked.
    expect(await screen.findByText(/Preview is stale/)).toBeInTheDocument();
    const baselineLabel = document.querySelector('[data-source-view="persisted-baseline"]');
    expect(baselineLabel).not.toBeNull();
    expect(baselineLabel?.textContent).toMatch(/current persisted baseline/i);
    expect(document.querySelector('[data-source-view="candidate-readonly"]')).toBeNull();
    const patchBtn = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(patchBtn).toBeDisabled();
    });
  });

  it.each([403, 503])(
    "blocks a bound proposal when native candidate validation returns %s",
    async (status) => {
      takePendingDraft();
      const review: RouteCorrectionProposalInput = {
        action: "export",
        base_version: "v1",
        authority: {
          config_authority: "managed",
          config_authority_source: "explicit",
          drift: false,
        },
        selective: {
          recipe: "route_rate_limit" as const,
          review_id: "prv2_fixture",
          intent: { owner_reference: "rate-owner", rate: 1 },
        },
        finding: {
          schema: "jul.diagnosis.v1",
          code: "traffic.decision_observed",
          summary: "One local decision.",
          conclusion: "observed",
          scope: {
            method: "GET",
            host: "example.test",
            path: "/",
            question: "traffic" as const,
            request_id: "fixture",
          },
          simulation: { intent: "unknown" },
          attribution: "observed",
          evidence: [],
          target: {
            kind: "serving",
            serving_version: "ev1:fixture",
            boot_id: "fixture",
            generation: 1,
          },
          freshness: { observed_at: "2026-12-13T20:00:00Z", state: "current" },
          provenance: {
            producer: "jul",
            evidence_reads: 1,
            records_read: 1,
            bytes_read: 10,
            duration_ms: 1,
            provider: "not_used",
          },
          next_check: { confirm: "Read the exact request.", jul: [], docs: "docs/ratelimit.md" },
        },
      };
      const fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const url =
          typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
        if (url === "/api/config") {
          return Promise.resolve(
            json({ raw: 'listen = ":8443"\n', path: "/etc/jul.toml", base_version: "v1" }),
          );
        }
        if (url === "/api/config/pending-restart") return Promise.resolve(json({ pending: false }));
        if (url === "/api/config/patch/candidate") {
          expect(init?.body).toContain("prv2_fixture");
          return Promise.resolve(
            json({ error: { code: "refused", message: "Could not revalidate." } }, status),
          );
        }
        throw new Error(`unexpected fetch: ${url}`);
      });
      globalThis.fetch = fetch;
      setPendingDraft({
        ...structuredDraft({
          ops: [
            {
              op: "route_set_rate_limit",
              listen: ":8443",
              server_names: [],
              match_type: "exact",
              path: "/",
              rate_limit: { enabled: true, rate: 1, burst: 2, key: "ip" },
            },
          ],
          baseVersion: "v1",
          previewDiff: { summary: "One change" },
        }),
        proposalReview: review,
      });
      render(
        <Wrapper>
          <ConfigPanel />
        </Wrapper>,
      );
      expect(
        await screen.findByText(/The reviewed proposal could not be revalidated/),
      ).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Apply live" })).toBeDisabled();
      expect(document.querySelector('[data-source-view="candidate-readonly"]')).toBeNull();
    },
  );

  it("degrades to diff-only when the protected candidate endpoint returns 403", async () => {
    takePendingDraft(); // clear any leftover handoff state
    let candidateCalls = 0;
    let patchApplies = 0;
    globalThis.fetch = vi.fn((input: string) => {
      const url = input;
      if (url === "/api/config") {
        return Promise.resolve(
          json({ raw: 'listen = ":8443"\n', path: "/etc/jul.toml", base_version: "v1" }),
        );
      }
      if (url === "/api/config/patch/candidate") {
        // The endpoint is consulted for a patch review but the principal is
        // refused the candidate TOML (defense-in-depth 403).
        candidateCalls += 1;
        return Promise.resolve(json({ error: "forbidden" }, 403));
      }
      if (url === "/api/config/patch/apply") {
        patchApplies += 1;
        return Promise.resolve(
          json({
            ok: true,
            version: "v2",
            summary: ["1 change"],
            diff: { summary: "1 change", additions: [{ kind: "listener", name: ":9000" }] },
            status: [{ group: "Traffic", name: "TLS", active: true }],
          }),
        );
      }
      if (url === "/api/config/pending-restart") {
        return Promise.resolve(
          new Response(JSON.stringify({ pending: false }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${url}`);
    }) as unknown as typeof fetch;

    setPendingDraft(
      structuredDraft({
        ops: [{ op: "server_toggle_http3", listen: ":9000", enabled: true }],
        baseVersion: "v1",
        previewDiff: {
          summary: "1 change",
          additions: [{ kind: "listener", name: ":9000" }],
        },
      }),
    );

    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );

    // A 403 on the protected candidate collapses the source view to a truthful
    // diff-only review — the candidate text is never shown and never mislabeled.
    await waitFor(() => {
      const el = document.querySelector('[data-source-view="diff-only"]');
      expect(el).not.toBeNull();
      expect(el?.textContent).toMatch(/diff only/i);
    });
    expect(candidateCalls).toBe(1);
    expect(document.querySelector('[data-source-view="candidate-readonly"]')).toBeNull();

    // The diff-only operator can still apply — the server recomputes the ops
    // atomically, so no client-rendered candidate is trusted for apply.
    const patchBtn = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(patchBtn).toBeEnabled();
    });
    fireEvent.click(patchBtn);
    await confirmApplyLive();
    await waitFor(() => {
      expect(patchApplies).toBe(1);
    });
  });

  it("degrades a non-conflict candidate-source failure to diff-only without blocking apply", async () => {
    takePendingDraft(); // clear any leftover handoff state
    let patchApplies = 0;
    globalThis.fetch = vi.fn((input: string) => {
      const url = input;
      if (url === "/api/config") {
        return Promise.resolve(
          json({ raw: 'listen = ":8443"\n', path: "/etc/jul.toml", base_version: "v1" }),
        );
      }
      if (url === "/api/config/patch/candidate") {
        return Promise.resolve(json({ error: "temporarily unavailable" }, 503));
      }
      if (url === "/api/config/patch/apply") {
        patchApplies += 1;
        return Promise.resolve(
          json({
            ok: true,
            version: "v2",
            summary: ["1 change"],
            diff: { summary: "1 change", additions: [{ kind: "listener", name: ":9000" }] },
            status: [{ group: "Traffic", name: "TLS", active: true }],
          }),
        );
      }
      if (url === "/api/config/pending-restart") {
        return Promise.resolve(
          new Response(JSON.stringify({ pending: false }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${url}`);
    }) as unknown as typeof fetch;

    setPendingDraft(
      structuredDraft({
        ops: [{ op: "server_toggle_http3", listen: ":9000", enabled: true }],
        baseVersion: "v1",
        previewDiff: {
          summary: "1 change",
          additions: [{ kind: "listener", name: ":9000" }],
        },
      }),
    );

    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );

    expect(await screen.findByText(/Candidate source could not be loaded/)).toBeInTheDocument();
    const source = document.querySelector('[data-source-view="diff-only"]');
    expect(source).not.toBeNull();
    expect(source?.textContent).toMatch(/temporarily unavailable/i);

    const patchBtn = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(patchBtn).toBeEnabled();
    });
    fireEvent.click(patchBtn);
    await confirmApplyLive();
    await waitFor(() => {
      expect(patchApplies).toBe(1);
    });
  });

  it("keeps the persisted/runtime distinction clear during a managed staged restart", async () => {
    takePendingDraft(); // clear any leftover handoff state
    globalThis.fetch = vi.fn((input: string) => {
      const url = input;
      if (url === "/api/config") {
        return Promise.resolve(
          json({ raw: 'listen = ":8443"\n', path: "/etc/jul.toml", base_version: "v-persisted" }),
        );
      }
      if (url === "/api/config/pending-restart") {
        return Promise.resolve(
          json({
            pending: true,
            status: {
              state: "managed_staged",
              managed: true,
              staged: true,
              external: false,
              staged_version: "v-staged",
              serving_version: "v-serving",
              subsystems: ["listener"],
              discard_available: true,
              inconsistent: false,
            },
          }),
        );
      }
      if (url === "/api/config/validate") {
        return Promise.resolve(json({ ok: true, message: "Configuration is valid." }));
      }
      if (url === "/api/config/pending-restart") {
        return Promise.resolve(
          new Response(JSON.stringify({ pending: false }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${url}`);
    }) as unknown as typeof fetch;

    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );

    // The raw editor bytes are the PERSISTED configuration on disk, never called
    // "live": while a staged restart is pending the runtime differs from disk.
    const persistedLabel = await waitFor(() => {
      const el = document.querySelector('[data-source-view="persisted-editable"]');
      expect(el).not.toBeNull();
      return el;
    });
    expect(persistedLabel?.textContent).toMatch(/persisted configuration/i);
    expect((persistedLabel?.textContent ?? "").toLowerCase()).not.toContain("live configuration");

    // The staged-restart banner distinguishes the staged (on-disk) version from
    // the serving (runtime) version so the two are never conflated.
    expect(await screen.findByText(/Restart required — configuration staged/)).toBeInTheDocument();
    expect(screen.getByText("v-staged")).toBeInTheDocument();
    expect(screen.getByText("v-serving")).toBeInTheDocument();
  });

  it("blocks hot apply and shows a banner when external disk divergence is reported", async () => {
    globalThis.fetch = vi.fn((input: string) => {
      const url = input;
      if (url === "/api/config") {
        return Promise.resolve(json({ raw: 'listen = ":8443"\n', path: "/etc/jul.toml" }));
      }
      if (url === "/api/config/pending-restart") {
        return Promise.resolve(
          json({
            pending: true,
            status: {
              state: "external_divergence",
              managed: false,
              staged: false,
              external: true,
              subsystems: ["listener"],
              discard_available: false,
              inconsistent: false,
            },
          }),
        );
      }
      if (url === "/api/config/validate") {
        return Promise.resolve(json({ ok: true, message: "Configuration is valid." }));
      }
      if (url === "/api/config/pending-restart") {
        return Promise.resolve(
          new Response(JSON.stringify({ pending: false }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${url}`);
    }) as unknown as typeof fetch;

    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );

    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
    fireEvent.change(editor, { target: { value: 'listen = ":9000"\n' } });

    // The external-divergence banner is shown.
    expect(
      await screen.findByText(/Configuration on disk differs from runtime/),
    ).toBeInTheDocument();
    expect(screen.getByText(/listener/)).toBeInTheDocument();

    // Apply is disabled because hot applies are blocked by external divergence.
    const applyBtn = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(applyBtn).toBeDisabled();
    });
  });

  it("retries an admin-confirmed structured patch as the same patch operation", async () => {
    takePendingDraft();
    const urls: string[] = [];
    globalThis.fetch = vi.fn((input: string) => {
      urls.push(input);
      if (input === "/api/config")
        return Promise.resolve(json({ raw: 'listen = ":8443"\n', base_version: "v1" }));
      if (input === "/api/config/patch/candidate") {
        return Promise.resolve(json({ error: "forbidden" }, 403));
      }
      if (
        input === "/api/config/patch/apply" &&
        urls.filter((u) => u.includes("patch/apply")).length === 1
      ) {
        return Promise.resolve(
          json(
            { ok: false, admin_change: true, message: "confirm", changes: ["admin token changes"] },
            409,
          ),
        );
      }
      if (input === "/api/config/patch/apply?confirm_admin=true") {
        return Promise.resolve(
          json({
            ok: true,
            mode: "hot",
            version: "v2",
            summary: [],
            diff: { summary: "done" },
            reload: { id: "rl_1", outcome: "applied_live", published: true },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    setPendingDraft(
      structuredDraft({
        ops: [{ op: "server_toggle_http3", listen: ":8443", enabled: true }],
        baseVersion: "v1",
        previewDiff: { summary: "admin patch" },
      }),
    );
    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );
    const applyPatchButton = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(applyPatchButton).not.toBeDisabled();
    });
    fireEvent.click(applyPatchButton);
    await confirmApplyLive();
    // The issue-81 UI uses the same truthful Apply live confirmation copy
    // for the server-requested admin-access retry. Confirm the second gate too.
    await confirmApplyLive();
    await waitFor(() => {
      expect(urls).toContain("/api/config/patch/apply?confirm_admin=true");
    });
    expect(urls.filter((url) => url.includes("/api/config/apply"))).toHaveLength(0);
  });

  it("refreshes a legacy patch assessment before enabling apply", async () => {
    takePendingDraft();
    const ops: ConfigPatch[] = [{ op: "server_toggle_http3", listen: ":8443", enabled: true }];
    let previewBody: unknown = null;
    globalThis.fetch = vi.fn((input: string, init?: RequestInit) => {
      if (input === "/api/config") return Promise.resolve(json({ error: "forbidden" }, 403));
      if (input === "/api/config/patch/preview") {
        previewBody = JSON.parse(typeof init?.body === "string" ? init.body : "null") as unknown;
        return Promise.resolve(
          json({
            ok: true,
            summary: "refreshed assessment",
            operation_summaries: [
              { op_index: 0, op: "server_toggle_http3", summary: "HTTP/3 enabled" },
            ],
            diff: { summary: "1 change" },
            base_version: "v1",
            valid: true,
            validation_errors: [],
            lifecycle: HOT_LIFECYCLE,
          }),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;

    setPendingDraft({
      kind: "patch",
      ops,
      baseVersion: "v1",
      previewDiff: { summary: "legacy preview" },
    });
    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );

    const applyButton = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(applyButton).toBeEnabled();
    });
    expect(previewBody).toEqual({ base_version: "v1", ops });
    expect(screen.getByText("refreshed assessment")).toBeInTheDocument();
  });

  it("never substitutes a conflict version into a reviewed patch", async () => {
    takePendingDraft();
    const applyBodies: unknown[] = [];
    globalThis.fetch = vi.fn((input: string, init?: RequestInit) => {
      if (input === "/api/config") return Promise.resolve(json({ error: "forbidden" }, 403));
      if (input === "/api/config/patch/apply") {
        applyBodies.push(
          JSON.parse(typeof init?.body === "string" ? init.body : "null") as unknown,
        );
        return Promise.resolve(
          json(
            {
              ok: false,
              conflict: true,
              message: "configuration changed",
              current_version: "v2",
            },
            409,
          ),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;

    const ops: ConfigPatch[] = [{ op: "server_toggle_http3", listen: ":8443", enabled: true }];
    setPendingDraft(
      structuredDraft({
        ops,
        baseVersion: "v1",
        previewDiff: { summary: "reviewed at v1" },
      }),
    );
    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );

    const applyButton = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(applyButton).toBeEnabled();
    });
    fireEvent.click(applyButton);
    await confirmApplyLive();

    expect(
      await screen.findByText("Conflict — another change was applied while you were editing."),
    ).toBeInTheDocument();
    expect(applyBodies).toEqual([{ base_version: "v1", ops }]);
    expect(screen.getByRole("button", { name: "No safe apply action" })).toBeDisabled();

    fireEvent.click(screen.getByRole("button", { name: "Discard stale patch and preview again" }));
    expect(applyBodies).toHaveLength(1);
  });

  it("keeps config:write independent from final config:apply", async () => {
    takePendingDraft();
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config") return Promise.resolve(json({ error: "forbidden" }, 403));
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    setPendingDraft(
      structuredDraft({
        ops: [{ op: "server_toggle_http3", listen: ":8443", enabled: true }],
        baseVersion: "v1",
        previewDiff: { summary: "write-only preview" },
      }),
    );

    render(
      <Wrapper>
        <PermissionScope permissions={["config:write", "config:raw"]}>
          <ConfigPanel />
        </PermissionScope>
      </Wrapper>,
    );

    const applyButton = await screen.findByRole("button", { name: "Apply live" });
    expect(applyButton).toBeDisabled();
    expect(
      screen.getAllByRole("note").some((note) => note.textContent.includes("config:apply")),
    ).toBe(true);
  });

  it("allows final apply with config:apply even when config:write is absent", async () => {
    takePendingDraft();
    let applyBody: unknown = null;
    globalThis.fetch = vi.fn((input: string, init?: RequestInit) => {
      if (input === "/api/config") return Promise.resolve(json({ error: "forbidden" }, 403));
      if (input === "/api/config/patch/apply") {
        applyBody = JSON.parse(typeof init?.body === "string" ? init.body : "null") as unknown;
        return Promise.resolve(
          json({
            ok: true,
            mode: "hot",
            version: "v2",
            summary: [],
            diff: { summary: "applied" },
            reload: { id: "rl_apply_only", outcome: "applied_live", published: true },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    const ops: ConfigPatch[] = [{ op: "server_toggle_http3", listen: ":8443", enabled: true }];
    setPendingDraft(
      structuredDraft({
        ops,
        baseVersion: "v1",
        previewDiff: { summary: "already reviewed" },
      }),
    );

    render(
      <Wrapper>
        <PermissionScope permissions={["config:apply", "config:raw"]}>
          <ConfigPanel />
        </PermissionScope>
      </Wrapper>,
    );

    const applyButton = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(applyButton).toBeEnabled();
    });
    fireEvent.click(applyButton);
    await confirmApplyLive();
    await waitFor(() => {
      expect(applyBody).toEqual({ base_version: "v1", ops });
    });
  });

  it("keeps config:raw independent from config:write and config:apply", async () => {
    takePendingDraft();
    let candidateCalls = 0;
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config") {
        return Promise.resolve(
          json({ raw: 'listen = ":8443"\n', path: "/etc/jul.toml", base_version: "v1" }),
        );
      }
      if (input === "/api/config/patch/candidate") {
        candidateCalls += 1;
        return Promise.resolve(
          json({ ok: true, candidate: 'listen = ":9000"\n', base_version: "v1" }),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    setPendingDraft(
      structuredDraft({
        ops: [{ op: "server_toggle_http3", listen: ":8443", enabled: true }],
        baseVersion: "v1",
        previewDiff: { summary: "raw-only review" },
      }),
    );

    render(
      <Wrapper>
        <PermissionScope permissions={["config:raw"]}>
          <ConfigPanel />
        </PermissionScope>
      </Wrapper>,
    );

    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
    await waitFor(() => {
      expect(editor.value).toBe('listen = ":9000"\n');
    });
    expect(candidateCalls).toBe(1);
    expect(screen.getByRole("button", { name: "Apply live" })).toBeDisabled();
  });

  it("stages a restart-required patch without raw config access", async () => {
    takePendingDraft();
    const urls: string[] = [];
    globalThis.fetch = vi.fn((input: string) => {
      urls.push(input);
      if (input === "/api/config") return Promise.resolve(json({ error: "forbidden" }, 403));
      if (input === "/api/config/patch/apply?mode=stage_restart") {
        return Promise.resolve(
          json({
            ok: true,
            mode: "stage_restart",
            version: "v2",
            summary: [],
            diff: { summary: "staged" },
            staged_restart_is_update: false,
          }),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    setPendingDraft(
      structuredDraft({
        ops: [{ op: "server_toggle_http3", listen: ":8443", enabled: true }],
        baseVersion: "v1",
        previewDiff: { summary: "restart patch" },
        lifecycle: RESTART_LIFECYCLE,
      }),
    );
    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );
    fireEvent.click(await screen.findByRole("button", { name: "Save for next restart" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Save for next restart?",
    });
    const confirm = dialog.querySelector("button.bg-jul-accent");
    if (!confirm) throw new Error("stage confirmation button missing");
    fireEvent.click(confirm);
    await waitFor(() => {
      expect(urls).toContain("/api/config/patch/apply?mode=stage_restart");
    });
    expect(urls).not.toContain("/api/config/patch/apply");
    expect(urls.some((url) => url.startsWith("/api/config/apply"))).toBe(false);
  });

  it("finalizes saved-not-live by polling the exact apply-id record and refreshes restored config", async () => {
    let recordReads = 0;
    let configReads = 0;
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config") {
        configReads += 1;
        return Promise.resolve(
          json({
            raw: configReads === 1 ? 'listen = ":8443"\n' : 'listen = ":restored"\n',
            base_version: configReads === 1 ? "v1" : "v-restored",
          }),
        );
      }
      if (input === "/api/config/validate") return Promise.resolve(json({ ok: true }));
      if (input === "/api/config/preview")
        return Promise.resolve(rawPreview("v1", { summary: "change" }));
      if (input === "/api/config/apply?base_version=v1") {
        return Promise.resolve(
          json(
            {
              ok: true,
              apply_id: "rl_7",
              mode: "hot",
              version: "v2",
              persisted: true,
              reload: {
                id: "rl_7",
                outcome: "saved_not_live",
                persisted: true,
                timed_out: true,
                http: { status: "" },
                stream: { status: "" },
                admin: { status: "" },
              },
            },
            202,
          ),
        );
      }
      // AC-09: the console polls the EXACT apply id, never the runtime overview.
      // Hitting /api/runtime/overview here would be a correctness violation.
      if (input === "/api/config/applies/rl_7") {
        recordReads += 1;
        if (recordReads === 1) {
          return Promise.resolve(
            json(
              {
                id: "rl_7",
                state: "pending",
                operation: "config.apply",
                result: { ok: true, apply_id: "rl_7", mode: "hot" },
              },
              202,
            ),
          );
        }
        return Promise.resolve(
          json({
            id: "rl_7",
            state: "terminal",
            operation: "config.apply",
            result: {
              ok: false,
              apply_id: "rl_7",
              mode: "hot",
              restored: true,
              final_disk_version: "v-restored",
              final_serving_version: "live-v1",
              reload: {
                id: "rl_7",
                outcome: "not_applied",
                failed_phase: "prepare",
                error: "build failed",
              },
            },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );
    const editor = await screen.findByLabelText<HTMLTextAreaElement>(
      "editor",
      {},
      { timeout: 5000 },
    );
    fireEvent.change(editor, { target: { value: 'listen = ":9000"\n' } });
    const applyButton = await screen.findByRole(
      "button",
      { name: "Apply live" },
      { timeout: 5000 },
    );
    await waitFor(
      () => {
        expect(applyButton).toBeEnabled();
      },
      { timeout: 5000 },
    );
    fireEvent.click(applyButton);
    await confirmApplyLive();
    expect(await screen.findByText("Saved — final outcome pending")).toBeInTheDocument();
    await waitFor(
      () => {
        expect(recordReads).toBeGreaterThanOrEqual(2);
      },
      { timeout: 4000 },
    );
    expect(
      await screen.findByText("Apply rejected — previous configuration restored"),
    ).toBeInTheDocument();
    await waitFor(() => {
      expect(editor.value).toContain(":restored");
    });
  }, 15_000);

  it("tolerates a brief read-after-write 404 on the saved-not-live path then finalizes", async () => {
    // BLOCKER 3: a saved-not-live (202) apply whose ledger record is not yet
    // visible must pass through the shared hook's read-after-write 404 grace —
    // never tripping the "not a success" expiry banner on the first 404 — and
    // still resolve once the correlated terminal record appears.
    let recordReads = 0;
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config") {
        return Promise.resolve(json({ raw: 'listen = ":8443"\n', base_version: "v1" }));
      }
      if (input === "/api/config/validate") return Promise.resolve(json({ ok: true }));
      if (input === "/api/config/preview")
        return Promise.resolve(rawPreview("v1", { summary: "change" }));
      if (input === "/api/config/apply?base_version=v1") {
        return Promise.resolve(
          json(
            {
              ok: true,
              apply_id: "rl_grace",
              mode: "hot",
              version: "v2",
              persisted: true,
              reload: {
                id: "rl_grace",
                outcome: "saved_not_live",
                persisted: true,
                http: { status: "" },
                stream: { status: "" },
                admin: { status: "" },
              },
            },
            202,
          ),
        );
      }
      // The record is briefly not visible (read-after-write): 404 for the first
      // two reads, then the correlated terminal record appears.
      if (input === "/api/config/applies/rl_grace") {
        recordReads += 1;
        if (recordReads <= 2) return Promise.resolve(new Response(null, { status: 404 }));
        return Promise.resolve(
          json({
            id: "rl_grace",
            state: "terminal",
            operation: "config.apply",
            result: {
              ok: true,
              apply_id: "rl_grace",
              mode: "hot",
              reload: { id: "rl_grace", outcome: "applied_live", published: true },
            },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );
    const editor = await screen.findByLabelText<HTMLTextAreaElement>(
      "editor",
      {},
      { timeout: 5000 },
    );
    fireEvent.change(editor, { target: { value: 'listen = ":9000"\n' } });
    const applyButton = await screen.findByRole(
      "button",
      { name: "Apply live" },
      { timeout: 5000 },
    );
    await waitFor(
      () => {
        expect(applyButton).toBeEnabled();
      },
      { timeout: 5000 },
    );
    fireEvent.click(applyButton);
    await confirmApplyLive();
    expect(await screen.findByText("Saved — final outcome pending")).toBeInTheDocument();
    // The brief 404s never trip the expiry banner: the shared grace keeps
    // polling until the terminal record arrives.
    await waitFor(
      () => {
        expect(recordReads).toBeGreaterThanOrEqual(3);
      },
      { timeout: 4000 },
    );
    expect(screen.queryByText("Final result still unavailable")).not.toBeInTheDocument();
  });

  it("expires on the ledger deadline (not an attempt count) and never claims success", async () => {
    // BLOCKER 2/4: the shipped poll must stop and surface the "not a success"
    // banner when the exact-ID record's deadline has passed — driven by the
    // deadline the shared hook reads, not a fixed attempt count.
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config") {
        return Promise.resolve(json({ raw: 'listen = ":8443"\n', base_version: "v1" }));
      }
      if (input === "/api/config/validate") return Promise.resolve(json({ ok: true }));
      if (input === "/api/config/preview")
        return Promise.resolve(rawPreview("v1", { summary: "change" }));
      if (input === "/api/config/apply?base_version=v1") {
        return Promise.resolve(
          json(
            {
              ok: true,
              apply_id: "rl_8",
              mode: "hot",
              version: "v2",
              persisted: true,
              reload: {
                id: "rl_8",
                outcome: "saved_not_live",
                persisted: true,
                http: { status: "" },
                stream: { status: "" },
                admin: { status: "" },
              },
            },
            202,
          ),
        );
      }
      // The record is still pending but its absolute deadline has already
      // elapsed: the poll must stop and NEVER upgrade to a success claim (AC-09).
      if (input === "/api/config/applies/rl_8") {
        return Promise.resolve(
          json(
            {
              id: "rl_8",
              state: "pending",
              operation: "config.apply",
              deadline: "2000-01-01T00:00:00Z",
              result: { ok: true, apply_id: "rl_8", mode: "hot" },
            },
            202,
          ),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );
    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
    fireEvent.change(editor, { target: { value: 'listen = ":9000"\n' } });
    const applyButton = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(applyButton).toBeEnabled();
    });
    fireEvent.click(applyButton);
    await confirmApplyLive();
    expect(await screen.findByText("Saved — final outcome pending")).toBeInTheDocument();
    expect(await screen.findByText("Final result still unavailable")).toBeInTheDocument();
    // The expiry copy is explicit that this is NOT a success confirmation, names
    // the exact apply id, and offers a re-check without clearing the result.
    expect(
      screen.getByText(/was not available by its deadline\. This is not a success confirmation/),
    ).toBeInTheDocument();
    expect(screen.getByText("rl_8")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Retry status" })).toBeInTheDocument();
    expect(screen.queryByText("Applied and live")).not.toBeInTheDocument();
  });

  it("ignores a terminal record for an unrelated apply id", async () => {
    let recordReads = 0;
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config") {
        return Promise.resolve(json({ raw: 'listen = ":8443"\n', base_version: "v1" }));
      }
      if (input === "/api/config/validate") return Promise.resolve(json({ ok: true }));
      if (input === "/api/config/preview")
        return Promise.resolve(rawPreview("v1", { summary: "change" }));
      if (input === "/api/config/apply?base_version=v1") {
        return Promise.resolve(
          json(
            {
              ok: true,
              apply_id: "rl_9",
              mode: "hot",
              version: "v2",
              persisted: true,
              reload: {
                id: "rl_9",
                outcome: "saved_not_live",
                persisted: true,
                http: { status: "" },
                stream: { status: "" },
                admin: { status: "" },
              },
            },
            202,
          ),
        );
      }
      // The server returns a terminal record whose id does NOT match the awaited
      // apply. The console must not finalize on it (AC-09).
      if (input === "/api/config/applies/rl_9") {
        recordReads += 1;
        return Promise.resolve(
          json({
            id: "rl_OTHER",
            state: "terminal",
            operation: "config.apply",
            result: { ok: true, apply_id: "rl_OTHER", mode: "hot" },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );
    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
    fireEvent.change(editor, { target: { value: 'listen = ":9000"\n' } });
    const applyButton = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(applyButton).toBeEnabled();
    });
    fireEvent.click(applyButton);
    await confirmApplyLive();
    expect(await screen.findByText("Saved — final outcome pending")).toBeInTheDocument();
    await waitFor(() => {
      expect(recordReads).toBeGreaterThanOrEqual(1);
    });
    // The mismatched record never upgrades the panel to a live/restored claim.
    expect(screen.getByText("Saved — final outcome pending")).toBeInTheDocument();
    expect(
      screen.queryByText("Apply rejected — previous configuration restored"),
    ).not.toBeInTheDocument();
  });

  it("fetches the exact ledger record for an immediate live apply to retain finalization provenance", async () => {
    let recordReads = 0;
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config") {
        return Promise.resolve(json({ raw: 'listen = ":8443"\n', base_version: "v1" }));
      }
      if (input === "/api/config/validate") return Promise.resolve(json({ ok: true }));
      if (input === "/api/config/preview")
        return Promise.resolve(rawPreview("v1", { summary: "change" }));
      if (input === "/api/config/apply?base_version=v1") {
        // AC-14: an immediate terminal result — the reload applied live
        // synchronously (200), NOT saved_not_live — that still carries an exact
        // apply id whose finalization provenance lives only on the ledger record.
        return Promise.resolve(
          json({
            ok: true,
            apply_id: "rl_live",
            mode: "hot",
            version: "v2",
            persisted: true,
            reload: {
              id: "rl_live",
              outcome: "applied_live",
              published: true,
              http: { status: "ok" },
              stream: { status: "" },
              admin: { status: "" },
            },
          }),
        );
      }
      // Step 4: even an immediate live result is reconciled against its EXACT
      // ledger record so finalization provenance is retained. A read-after-write
      // 404 is tolerated briefly (grace) before the record becomes visible.
      if (input === "/api/config/applies/rl_live") {
        recordReads += 1;
        if (recordReads === 1) return Promise.resolve(new Response(null, { status: 404 }));
        return Promise.resolve(
          json({
            id: "rl_live",
            state: "terminal",
            operation: "config.apply",
            history_snapshot_id: "snap-42",
            finalization_error: "history sidecar append degraded",
            result: {
              ok: true,
              apply_id: "rl_live",
              mode: "hot",
              reload: { id: "rl_live", outcome: "applied_live", published: true },
            },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );
    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
    fireEvent.change(editor, { target: { value: 'listen = ":9000"\n' } });
    const applyButton = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(applyButton).toBeEnabled();
    });
    fireEvent.click(applyButton);
    await confirmApplyLive();
    // The immediate live outcome banner is shown right away — never delayed by,
    // nor downgraded to "pending" for, the supplemental ledger fetch.
    expect(await screen.findByText("Applied and live")).toBeInTheDocument();
    expect(screen.queryByText("Saved — final outcome pending")).not.toBeInTheDocument();
    // The exact ledger record is still fetched (through the read-after-write
    // grace), retaining finalization provenance on the applied state.
    await waitFor(
      () => {
        expect(recordReads).toBeGreaterThanOrEqual(2);
      },
      { timeout: 4000 },
    );
    // The banner remains the live outcome after the terminal record merges.
    expect(await screen.findByText("Applied and live")).toBeInTheDocument();
    // AC-14: the retained provenance renders as an advisory beside — never
    // replacing — the immediate live outcome, and surfaces the history snapshot.
    expect(
      await screen.findByText(
        "Configuration applied, but recovery/audit finalization degraded",
        {},
        { timeout: 5000 },
      ),
    ).toBeInTheDocument();
    expect(
      screen.getByText("Managed apply finalization degraded: history sidecar append degraded"),
    ).toBeInTheDocument();
    expect(screen.getByText("snap-42")).toBeInTheDocument();
  }, 15_000);

  it("shows the deadline hint while pending and a finalization advisory once terminal", async () => {
    let recordReads = 0;
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config") {
        return Promise.resolve(json({ raw: 'listen = ":8443"\n', base_version: "v1" }));
      }
      if (input === "/api/config/validate") return Promise.resolve(json({ ok: true }));
      if (input === "/api/config/preview")
        return Promise.resolve(rawPreview("v1", { summary: "change" }));
      if (input === "/api/config/apply?base_version=v1") {
        return Promise.resolve(
          json(
            {
              ok: true,
              apply_id: "rl_fin",
              mode: "hot",
              version: "v2",
              persisted: true,
              reload: {
                id: "rl_fin",
                outcome: "saved_not_live",
                persisted: true,
                http: { status: "" },
                stream: { status: "" },
                admin: { status: "" },
              },
            },
            202,
          ),
        );
      }
      if (input === "/api/config/applies/rl_fin") {
        recordReads += 1;
        // AC-08: the pending record carries the absolute deadline used for the
        // "Finalization expected by" hint; the terminal record then carries
        // finalization provenance (AC-14) that must render as an advisory. The
        // deadline is far in the future so the hint (not the past-deadline
        // expiry) is the observed state while pending, independent of wall clock.
        if (recordReads === 1) {
          return Promise.resolve(
            json(
              {
                id: "rl_fin",
                state: "pending",
                operation: "config.apply",
                deadline: "2099-01-01T12:00:00Z",
                result: { ok: true, apply_id: "rl_fin", mode: "hot" },
              },
              202,
            ),
          );
        }
        return Promise.resolve(
          json({
            id: "rl_fin",
            state: "terminal",
            operation: "config.apply",
            history_snapshot_id: "snap-77",
            finalization_error: "ledger append degraded",
            result: {
              ok: true,
              apply_id: "rl_fin",
              mode: "hot",
              reload: { id: "rl_fin", outcome: "applied_live", published: true },
            },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );
    const editor = await screen.findByLabelText<HTMLTextAreaElement>(
      "editor",
      {},
      { timeout: 5000 },
    );
    fireEvent.change(editor, { target: { value: 'listen = ":9000"\n' } });
    const applyButton = await screen.findByRole(
      "button",
      { name: "Apply live" },
      { timeout: 5000 },
    );
    await waitFor(
      () => {
        expect(applyButton).toBeEnabled();
      },
      { timeout: 5000 },
    );
    fireEvent.click(applyButton);
    await confirmApplyLive();
    // While pending, the deadline-aware hint is shown (not a success claim).
    expect(await screen.findByText(/Finalization expected by/)).toBeInTheDocument();
    // Once the terminal record merges, the finalization advisory renders — never
    // as an apply failure — and the history snapshot id is surfaced.
    expect(
      await screen.findByText(
        "Configuration applied, but recovery/audit finalization degraded",
        {},
        { timeout: 5000 },
      ),
    ).toBeInTheDocument();
    expect(
      screen.getByText("Managed apply finalization degraded: ledger append degraded"),
    ).toBeInTheDocument();
    expect(screen.getByText("snap-77")).toBeInTheDocument();
    // The hint disappears once the transaction is terminal.
    expect(screen.queryByText(/Finalization expected by/)).not.toBeInTheDocument();
  }, 15_000);

  it("renders the preflight timeout phase and claims nothing was persisted", async () => {
    // AC-08: a pre-persistence preflight timeout (504) names the phase, states
    // nothing was persisted, and never claims the candidate is serving. No
    // exact-id ledger record is polled because nothing was written.
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config") {
        return Promise.resolve(json({ raw: 'listen = ":8443"\n', base_version: "v1" }));
      }
      if (input === "/api/config/validate") return Promise.resolve(json({ ok: true }));
      if (input === "/api/config/preview")
        return Promise.resolve(rawPreview("v1", { summary: "change" }));
      if (input === "/api/config/apply?base_version=v1") {
        return Promise.resolve(
          json(
            {
              ok: false,
              mode: "hot",
              timed_out_phase: "preflight_handlers",
              message:
                "The configuration apply exceeded reload_timeout during the " +
                "preflight_handlers phase; nothing was changed.",
            },
            504,
          ),
        );
      }
      // A preflight timeout persisted nothing, so the console must not poll an
      // exact-id ledger record for it; reaching this branch would be a defect.
      if (input.startsWith("/api/config/applies/")) {
        throw new Error(`must not poll a ledger record for a preflight timeout: ${input}`);
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <ConfigPanel />
      </Wrapper>,
    );
    const editor = await screen.findByLabelText<HTMLTextAreaElement>("editor");
    fireEvent.change(editor, { target: { value: 'listen = ":9000"\n' } });
    const applyButton = await screen.findByRole("button", { name: "Apply live" });
    await waitFor(() => {
      expect(applyButton).toBeEnabled();
    });
    fireEvent.click(applyButton);
    await confirmApplyLive();
    expect(
      await screen.findByText("Configuration not changed — preflight timed out"),
    ).toBeInTheDocument();
    // The exact phase name is surfaced and nothing is claimed as serving.
    expect(screen.getByText(/Phase: preflight_handlers/)).toBeInTheDocument();
    expect(screen.getByText(/Nothing was persisted/)).toBeInTheDocument();
    expect(screen.queryByText("Applied and live")).not.toBeInTheDocument();
    expect(screen.queryByText("Saved — final outcome pending")).not.toBeInTheDocument();
  });
});

describe("HistoryPanel rollback flow", () => {
  it("requires explicit confirmation before rolling back", async () => {
    const counters = installRouter();
    render(
      <Wrapper>
        <HistoryPanel />
      </Wrapper>,
    );

    const rollbackBtn = await screen.findByRole("button", { name: "Rollback" });
    fireEvent.click(rollbackBtn);

    expect(await screen.findByText("Roll back to this snapshot?")).toBeInTheDocument();
    expect(counters.rollback).toBe(0);

    const confirmBtn = screen.getByRole("button", { name: "Roll back" });
    await waitFor(() => {
      expect(confirmBtn).not.toBeDisabled();
    });
    fireEvent.click(confirmBtn);
    await waitFor(() => {
      expect(counters.rollback).toBe(1);
    });
  });

  it("submits the reviewed base_version with the rollback (Net-new issue 1)", async () => {
    let rollbackBody: string | null = null;
    globalThis.fetch = vi.fn((input: string, init?: RequestInit) => {
      if (input === "/api/config/history")
        return Promise.resolve(json([{ id: "s1", time: "2026-01-01T00:00:00Z", size: 120 }]));
      if (input === "/api/config/history/s1/diff")
        return Promise.resolve(json({ summary: "1 change", base_version: "v-reviewed" }));
      if (input.startsWith("/api/config/rollback")) {
        rollbackBody = (init?.body as string | undefined) ?? null;
        return Promise.resolve(json({ ok: true, mode: "hot", status: "rolled back", id: "s1" }));
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <HistoryPanel />
      </Wrapper>,
    );
    await confirmRollback();
    await waitFor(() => {
      expect(rollbackBody).not.toBeNull();
    });
    expect(JSON.parse(typeof rollbackBody === "string" ? rollbackBody : "null")).toEqual({
      id: "s1",
      base_version: "v-reviewed",
    });
  });

  it("refetches the preview and keeps the dialog open on a version conflict", async () => {
    let diffReads = 0;
    let rollbacks = 0;
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config/history")
        return Promise.resolve(json([{ id: "s1", time: "2026-01-01T00:00:00Z", size: 120 }]));
      if (input === "/api/config/history/s1/diff") {
        diffReads += 1;
        return Promise.resolve(
          json({ summary: "1 change", base_version: diffReads === 1 ? "v1" : "v2" }),
        );
      }
      if (input.startsWith("/api/config/rollback")) {
        rollbacks += 1;
        if (rollbacks === 1)
          return Promise.resolve(
            json(
              {
                ok: false,
                conflict: true,
                message: "The configuration changed since this rollback was previewed.",
                current_version: "v2",
              },
              409,
            ),
          );
        return Promise.resolve(json({ ok: true, mode: "hot", status: "rolled back", id: "s1" }));
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <HistoryPanel />
      </Wrapper>,
    );
    await confirmRollback();
    // The stale rollback conflicts; the panel refetches the preview so the
    // operator reviews the fresh baseline before retrying.
    await waitFor(() => {
      expect(diffReads).toBeGreaterThanOrEqual(2);
    });
    // The dialog stays open (a committed rollback would close it).
    expect(screen.getByText("Roll back to this snapshot?")).toBeInTheDocument();
    expect(rollbacks).toBe(1);
  });

  it("keeps rollback open and retries the same snapshot after admin confirmation", async () => {
    let rollbacks = 0;
    const urls: string[] = [];
    globalThis.fetch = vi.fn((input: string) => {
      urls.push(input);
      if (input === "/api/config/history")
        return Promise.resolve(json([{ id: "s1", time: "2026-01-01T00:00:00Z", size: 120 }]));
      if (input === "/api/config/history/s1")
        return Promise.resolve(json({ id: "s1", raw: 'listen = ":80"\n' }));
      if (input === "/api/config/history/s1/diff")
        return Promise.resolve(json({ summary: "admin change" }));
      if (input.startsWith("/api/config/rollback")) {
        rollbacks += 1;
        if (rollbacks === 1)
          return Promise.resolve(
            json(
              {
                ok: false,
                admin_change: true,
                message: "confirm rollback",
                changes: ["admin token changes"],
              },
              409,
            ),
          );
        return Promise.resolve(json({ ok: true, mode: "hot", status: "rolled back", id: "s1" }));
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <HistoryPanel />
      </Wrapper>,
    );
    await confirmRollback();
    expect(await screen.findByText("Confirm admin access rollback?")).toBeInTheDocument();
    expect(screen.getByText("admin token changes")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Confirm and roll back" }));
    await waitFor(() => {
      expect(urls).toContain("/api/config/rollback?confirm_admin=true");
    });
  });

  it("resets a stale admin confirmation after a version conflict and re-challenges V2 (R-01)", async () => {
    let currentVersion = "v1";
    const rollbacks: { url: string; body: Record<string, unknown> }[] = [];
    globalThis.fetch = vi.fn((input: string, init?: RequestInit) => {
      if (input === "/api/config/history")
        return Promise.resolve(json([{ id: "s1", time: "2026-01-01T00:00:00Z", size: 120 }]));
      if (input === "/api/config/history/s1")
        return Promise.resolve(json({ id: "s1", raw: 'listen = ":80"\n' }));
      if (input === "/api/config/history/s1/diff")
        return Promise.resolve(json({ summary: "admin change", base_version: currentVersion }));
      if (input.startsWith("/api/config/rollback")) {
        const body = JSON.parse((init?.body as string | undefined) ?? "{}") as Record<
          string,
          unknown
        >;
        rollbacks.push({ url: input, body });
        const confirmed = input.includes("confirm_admin=true");
        const base = body.base_version as string | undefined;
        if (confirmed) {
          // The confirmed request is bound to the reviewed version; a concurrent
          // change advanced the live config, so the stale confirmation is a 409.
          if (base !== currentVersion)
            return Promise.resolve(
              json(
                { ok: false, conflict: true, message: "changed", current_version: currentVersion },
                409,
              ),
            );
          return Promise.resolve(json({ ok: true, mode: "hot", status: "rolled back", id: "s1" }));
        }
        // Unconfirmed: the backend raises the reachability challenge for the
        // version actually being rolled back against.
        const changes = base === "v1" ? ["admin token rotated"] : ["rbac role demoted"];
        return Promise.resolve(
          json({ ok: false, admin_change: true, message: "confirm", changes }, 409),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <HistoryPanel />
      </Wrapper>,
    );

    // Preview V1 → first (unconfirmed) rollback → admin challenge C1.
    await confirmRollback();
    expect(await screen.findByText("Confirm admin access rollback?")).toBeInTheDocument();
    expect(screen.getByText("admin token rotated")).toBeInTheDocument();

    // A concurrent change advances the live config to V2, then the operator
    // confirms the now-stale V1 challenge → backend 409 conflict.
    currentVersion = "v2";
    fireEvent.click(screen.getByRole("button", { name: "Confirm and roll back" }));

    // The preview refreshes to V2 and the stale confirmation is dropped: the old
    // challenge disappears and the dialog reverts to an unconfirmed rollback.
    await screen.findByText(/configuration changed after this rollback was reviewed/i);
    await waitFor(() => {
      expect(screen.queryByText("admin token rotated")).not.toBeInTheDocument();
    });
    const reConfirm = await screen.findByRole("button", { name: "Roll back" });
    await waitFor(() => {
      expect(reConfirm).not.toBeDisabled();
    });

    // The next attempt is UNCONFIRMED and bound to V2, so the backend returns a
    // fresh challenge C2 rather than applying unreviewed admin changes.
    fireEvent.click(reConfirm);
    expect(await screen.findByText("rbac role demoted")).toBeInTheDocument();

    // Exactly one confirmed request was sent, bound to V1; the post-conflict
    // retry was unconfirmed and bound to V2 — the stale confirmation never
    // authorized V2's unreviewed admin changes.
    const confirmedReqs = rollbacks.filter((r) => r.url.includes("confirm_admin=true"));
    expect(confirmedReqs).toHaveLength(1);
    const confirmed = confirmedReqs[0];
    const postConflict = rollbacks.at(-1);
    if (confirmed === undefined || postConflict === undefined)
      throw new Error("expected a confirmed and a post-conflict rollback request");
    expect(confirmed.body.base_version).toBe("v1");
    expect(postConflict.url).not.toContain("confirm_admin=true");
    expect(postConflict.body.base_version).toBe("v2");
  });

  it("settles a provisional rollback when its correlated record becomes no-change", async () => {
    let recordReads = 0;
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config/history")
        return Promise.resolve(json([{ id: "s1", time: "2026-01-01T00:00:00Z", size: 120 }]));
      if (input === "/api/config/history/s1")
        return Promise.resolve(json({ id: "s1", raw: 'listen = ":80"\n' }));
      if (input === "/api/config/history/s1/diff")
        return Promise.resolve(json({ summary: "rollback" }));
      if (input.startsWith("/api/config/rollback")) {
        return Promise.resolve(
          json(
            {
              ok: true,
              apply_id: "rl_rb",
              mode: "hot",
              reload: {
                id: "rl_rb",
                outcome: "saved_not_live",
                http: { status: "" },
                stream: { status: "" },
                admin: { status: "" },
              },
            },
            202,
          ),
        );
      }
      // AC-09: rollback finalization polls the EXACT apply id, never the runtime
      // overview's global last_managed_apply. A pending record keeps the dialog
      // open; only the correlated terminal record closes it.
      if (input === "/api/config/applies/rl_rb") {
        recordReads += 1;
        if (recordReads === 1) {
          return Promise.resolve(
            json(
              {
                id: "rl_rb",
                state: "pending",
                operation: "config.rollback",
                result: { ok: true, apply_id: "rl_rb", mode: "hot" },
              },
              202,
            ),
          );
        }
        return Promise.resolve(
          json({
            id: "rl_rb",
            state: "terminal",
            operation: "config.rollback",
            result: {
              ok: true,
              apply_id: "rl_rb",
              mode: "hot",
              reload: { id: "rl_rb", outcome: "no_change", published: false },
            },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <HistoryPanel />
      </Wrapper>,
    );
    await confirmRollback();
    expect(await screen.findByText(/live result is still pending/i)).toBeInTheDocument();
    expect(screen.getByRole("dialog", { name: "Roll back to this snapshot?" })).toBeInTheDocument();
    await waitFor(
      () => {
        expect(
          screen.queryByRole("dialog", { name: "Roll back to this snapshot?" }),
        ).not.toBeInTheDocument();
      },
      { timeout: 4000 },
    );
    expect(recordReads).toBeGreaterThanOrEqual(2);
  });

  it("re-enables Cancel and shows the advisory when the exact-record poll is forbidden", async () => {
    // N-01 regression: a rollback-only role's saved_not_live rollback whose exact
    // ledger record cannot be fetched (e.g. a 403) must not trap the operator with
    // Cancel disabled forever. A persistently erroring poll is treated like an
    // expiry: Cancel re-enables and the "still unavailable" advisory replaces the
    // "still pending" message.
    let recordReads = 0;
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config/history")
        return Promise.resolve(json([{ id: "s1", time: "2026-01-01T00:00:00Z", size: 120 }]));
      if (input === "/api/config/history/s1")
        return Promise.resolve(json({ id: "s1", raw: 'listen = ":80"\n' }));
      if (input === "/api/config/history/s1/diff")
        return Promise.resolve(json({ summary: "rollback" }));
      if (input.startsWith("/api/config/rollback")) {
        return Promise.resolve(
          json(
            {
              ok: true,
              apply_id: "rl_403",
              mode: "hot",
              reload: {
                id: "rl_403",
                outcome: "saved_not_live",
                http: { status: "" },
                stream: { status: "" },
                admin: { status: "" },
              },
            },
            202,
          ),
        );
      }
      if (input === "/api/config/applies/rl_403") {
        recordReads += 1;
        return Promise.resolve(json({ error: "forbidden", required: "history:rollback" }, 403));
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <HistoryPanel />
      </Wrapper>,
    );
    await confirmRollback();
    // The forbidden poll surfaces the "still unavailable" advisory rather than
    // leaving the dialog stuck on "still pending".
    expect(
      await screen.findByText(/final rollback result is still unavailable/i),
    ).toBeInTheDocument();
    // The dialog remains open, but Cancel must be usable so the operator is never
    // trapped by a poll that can never succeed.
    expect(screen.getByRole("dialog", { name: "Roll back to this snapshot?" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Cancel" })).not.toBeDisabled();
    expect(recordReads).toBeGreaterThanOrEqual(1);
  });

  it("renders the shared finalization advisory after a live rollback whose sidecar degraded", async () => {
    // AC-14: a fully-live rollback (terminal, result.ok=true, applied_live) whose
    // finalization sidecar degraded must surface the shared advisory — never as a
    // rollback failure and never as a readiness signal.
    let recordReads = 0;
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config/history")
        return Promise.resolve(json([{ id: "s1", time: "2026-01-01T00:00:00Z", size: 120 }]));
      if (input === "/api/config/history/s1")
        return Promise.resolve(json({ id: "s1", raw: 'listen = ":80"\n' }));
      if (input === "/api/config/history/s1/diff")
        return Promise.resolve(json({ summary: "rollback" }));
      if (input.startsWith("/api/config/rollback")) {
        return Promise.resolve(
          json(
            {
              ok: true,
              apply_id: "rl_fadv",
              mode: "hot",
              reload: {
                id: "rl_fadv",
                outcome: "saved_not_live",
                http: { status: "" },
                stream: { status: "" },
                admin: { status: "" },
              },
            },
            202,
          ),
        );
      }
      if (input === "/api/config/applies/rl_fadv") {
        recordReads += 1;
        return Promise.resolve(
          json({
            id: "rl_fadv",
            state: "terminal",
            operation: "config.rollback",
            history_snapshot_id: "snap-rb",
            history_error: "snapshot write failed",
            result: {
              ok: true,
              apply_id: "rl_fadv",
              mode: "hot",
              reload: { id: "rl_fadv", outcome: "applied_live" },
            },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <HistoryPanel />
      </Wrapper>,
    );
    await confirmRollback();
    expect(
      await screen.findByText("Configuration applied, but recovery/audit finalization degraded"),
    ).toBeInTheDocument();
    expect(
      screen.getByText("Configuration history degraded: snapshot write failed"),
    ).toBeInTheDocument();
    expect(screen.getByText("snap-rb")).toBeInTheDocument();
    expect(recordReads).toBeGreaterThanOrEqual(1);
  });

  it("fetches provenance for an immediate live rollback and shows the history advisory", async () => {
    // Item 4 / AC-14: an immediate live rollback (200, applied_live — NOT
    // saved_not_live) closes the dialog right away, yet its exact-ID ledger
    // record is still fetched so a degraded history sidecar surfaces as an
    // advisory without reopening or failing the rollback.
    let recordReads = 0;
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config/history")
        return Promise.resolve(json([{ id: "s1", time: "2026-01-01T00:00:00Z", size: 120 }]));
      if (input === "/api/config/history/s1")
        return Promise.resolve(json({ id: "s1", raw: 'listen = ":80"\n' }));
      if (input === "/api/config/history/s1/diff")
        return Promise.resolve(json({ summary: "rollback" }));
      if (input.startsWith("/api/config/rollback")) {
        return Promise.resolve(
          json({
            ok: true,
            apply_id: "rl_ilive",
            mode: "hot",
            reload: { id: "rl_ilive", outcome: "applied_live", published: true },
          }),
        );
      }
      if (input === "/api/config/applies/rl_ilive") {
        recordReads += 1;
        if (recordReads === 1) return Promise.resolve(new Response(null, { status: 404 }));
        return Promise.resolve(
          json({
            id: "rl_ilive",
            state: "terminal",
            operation: "config.rollback",
            history_snapshot_id: "snap-il",
            history_error: "history filesystem is full",
            result: {
              ok: true,
              apply_id: "rl_ilive",
              mode: "hot",
              reload: { id: "rl_ilive", outcome: "applied_live", published: true },
            },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <HistoryPanel />
      </Wrapper>,
    );
    await confirmRollback();

    // The dialog closes immediately (immediate live), not held for the lookup.
    await waitFor(() => {
      expect(
        screen.queryByRole("dialog", { name: "Roll back to this snapshot?" }),
      ).not.toBeInTheDocument();
    });
    // The supplemental exact-ID lookup still runs (through a read-after-write 404
    // grace) and surfaces the history advisory.
    expect(
      await screen.findByText(
        "Configuration history degraded: history filesystem is full",
        undefined,
        {
          timeout: 4000,
        },
      ),
    ).toBeInTheDocument();
    expect(screen.getByText("snap-il")).toBeInTheDocument();
    expect(recordReads).toBeGreaterThanOrEqual(2);
    // The success outcome is never turned into a retry action.
    expect(screen.queryByRole("button", { name: "Roll back" })).not.toBeInTheDocument();
  });

  it("shows both the degraded warning and finalization advisory for an immediate degraded rollback", async () => {
    // Item 4: an immediate degraded rollback (200, applied_degraded) shows the
    // committed-degraded warning AND, from its exact-ID record, a finalization
    // advisory — with no retry action.
    let recordReads = 0;
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config/history")
        return Promise.resolve(json([{ id: "s1", time: "2026-01-01T00:00:00Z", size: 120 }]));
      if (input === "/api/config/history/s1")
        return Promise.resolve(json({ id: "s1", raw: 'listen = ":80"\n' }));
      if (input === "/api/config/history/s1/diff")
        return Promise.resolve(json({ summary: "rollback" }));
      if (input.startsWith("/api/config/rollback")) {
        return Promise.resolve(
          json({
            ok: true,
            apply_id: "rl_ideg",
            mode: "hot",
            reload: {
              id: "rl_ideg",
              outcome: "applied_degraded",
              error: "stream reloaded degraded",
            },
          }),
        );
      }
      if (input === "/api/config/applies/rl_ideg") {
        recordReads += 1;
        return Promise.resolve(
          json({
            id: "rl_ideg",
            state: "terminal",
            operation: "config.rollback",
            finalization_error: "audit sink unavailable",
            result: {
              ok: true,
              apply_id: "rl_ideg",
              mode: "hot",
              reload: {
                id: "rl_ideg",
                outcome: "applied_degraded",
                error: "stream reloaded degraded",
              },
            },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <HistoryPanel />
      </Wrapper>,
    );
    await confirmRollback();

    // The committed-degraded warning shows immediately.
    expect(await screen.findByText("Rollback applied — degraded reload")).toBeInTheDocument();
    // The exact-ID lookup adds the finalization advisory in the same banner.
    expect(
      await screen.findByText("Managed apply finalization degraded: audit sink unavailable"),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Roll back" })).not.toBeInTheDocument();
    expect(recordReads).toBeGreaterThanOrEqual(1);
  });

  it("closes the dialog and shows a persistent degraded banner without a retry action", async () => {
    // AC-10: a committed-but-degraded rollback (terminal, result.ok=true, reload
    // outcome != applied_live) is NOT a failure. The dialog — and its repeatable
    // rollback action — must close, dependent views refresh, and a separate,
    // persistent warning banner remain, never an error and never a retry button.
    let recordReads = 0;
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config/history")
        return Promise.resolve(json([{ id: "s1", time: "2026-01-01T00:00:00Z", size: 120 }]));
      if (input === "/api/config/history/s1")
        return Promise.resolve(json({ id: "s1", raw: 'listen = ":80"\n' }));
      if (input === "/api/config/history/s1/diff")
        return Promise.resolve(json({ summary: "rollback" }));
      if (input.startsWith("/api/config/rollback")) {
        return Promise.resolve(
          json(
            {
              ok: true,
              apply_id: "rl_deg",
              mode: "hot",
              reload: {
                id: "rl_deg",
                outcome: "saved_not_live",
                http: { status: "" },
                stream: { status: "" },
                admin: { status: "" },
              },
            },
            202,
          ),
        );
      }
      // AC-09/AC-10: poll the EXACT apply id; the terminal record commits with
      // ok=true but a degraded (non-applied_live) reload outcome.
      if (input === "/api/config/applies/rl_deg") {
        recordReads += 1;
        return Promise.resolve(
          json({
            id: "rl_deg",
            state: "terminal",
            operation: "config.rollback",
            result: {
              ok: true,
              apply_id: "rl_deg",
              mode: "hot",
              reload: {
                id: "rl_deg",
                outcome: "applied_degraded",
                error: "stream subsystem reloaded degraded",
              },
            },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <HistoryPanel />
      </Wrapper>,
    );
    await confirmRollback();

    // The committed-degraded terminal record closes the dialog and surfaces a
    // persistent warning banner (not an error).
    expect(
      await screen.findByText("Rollback applied — degraded reload", {}, { timeout: 5000 }),
    ).toBeInTheDocument();
    await waitFor(
      () => {
        expect(
          screen.queryByRole("dialog", { name: "Roll back to this snapshot?" }),
        ).not.toBeInTheDocument();
      },
      { timeout: 5000 },
    );
    expect(recordReads).toBeGreaterThanOrEqual(1);
    // The banner reports the degraded reload verbatim and offers no retry.
    expect(screen.getByText(/stream subsystem reloaded degraded/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Roll back" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Confirm and roll back" })).not.toBeInTheDocument();
  }, 15_000);

  it("closes the dialog on a delayed degraded rollback that first polled pending", async () => {
    // AC-09/AC-10: a degraded (committed, ok=true, non-applied_live) outcome that
    // only becomes terminal after a pending poll must still keep the dialog open
    // while pending and then close it — never leaving it stuck or claiming a
    // premature failure.
    let recordReads = 0;
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config/history")
        return Promise.resolve(json([{ id: "s1", time: "2026-01-01T00:00:00Z", size: 120 }]));
      if (input === "/api/config/history/s1")
        return Promise.resolve(json({ id: "s1", raw: 'listen = ":80"\n' }));
      if (input === "/api/config/history/s1/diff")
        return Promise.resolve(json({ summary: "rollback" }));
      if (input.startsWith("/api/config/rollback")) {
        return Promise.resolve(
          json(
            {
              ok: true,
              apply_id: "rl_ddeg",
              mode: "hot",
              reload: {
                id: "rl_ddeg",
                outcome: "saved_not_live",
                http: { status: "" },
                stream: { status: "" },
                admin: { status: "" },
              },
            },
            202,
          ),
        );
      }
      if (input === "/api/config/applies/rl_ddeg") {
        recordReads += 1;
        if (recordReads === 1) {
          return Promise.resolve(
            json(
              {
                id: "rl_ddeg",
                state: "pending",
                operation: "config.rollback",
                result: { ok: true, apply_id: "rl_ddeg", mode: "hot" },
              },
              202,
            ),
          );
        }
        return Promise.resolve(
          json({
            id: "rl_ddeg",
            state: "terminal",
            operation: "config.rollback",
            result: {
              ok: true,
              apply_id: "rl_ddeg",
              mode: "hot",
              reload: {
                id: "rl_ddeg",
                outcome: "applied_degraded",
                error: "admin subsystem reloaded degraded",
              },
            },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <HistoryPanel />
      </Wrapper>,
    );
    await confirmRollback();
    // While the exact-id record is still pending, the dialog stays open.
    expect(await screen.findByText(/live result is still pending/i)).toBeInTheDocument();
    expect(screen.getByRole("dialog", { name: "Roll back to this snapshot?" })).toBeInTheDocument();
    // Once the delayed terminal (degraded) record arrives, the dialog closes and
    // the persistent degraded banner appears.
    expect(
      await screen.findByText("Rollback applied — degraded reload", undefined, { timeout: 4000 }),
    ).toBeInTheDocument();
    await waitFor(() => {
      expect(
        screen.queryByRole("dialog", { name: "Roll back to this snapshot?" }),
      ).not.toBeInTheDocument();
    });
    expect(screen.getByText(/admin subsystem reloaded degraded/)).toBeInTheDocument();
    expect(recordReads).toBeGreaterThanOrEqual(2);
  });

  it("keeps polling through missing (404) grace and never closes until the terminal record", async () => {
    // AC-09: a not-yet-visible exact-id record (404) must keep the dialog open —
    // a missing record is never a success — and only the correlated terminal
    // record resolves and closes it.
    let recordReads = 0;
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config/history")
        return Promise.resolve(json([{ id: "s1", time: "2026-01-01T00:00:00Z", size: 120 }]));
      if (input === "/api/config/history/s1")
        return Promise.resolve(json({ id: "s1", raw: 'listen = ":80"\n' }));
      if (input === "/api/config/history/s1/diff")
        return Promise.resolve(json({ summary: "rollback" }));
      if (input.startsWith("/api/config/rollback")) {
        return Promise.resolve(
          json(
            {
              ok: true,
              apply_id: "rl_miss",
              mode: "hot",
              reload: {
                id: "rl_miss",
                outcome: "saved_not_live",
                http: { status: "" },
                stream: { status: "" },
                admin: { status: "" },
              },
            },
            202,
          ),
        );
      }
      if (input === "/api/config/applies/rl_miss") {
        recordReads += 1;
        // The record is not yet visible for the first reads (read-after-write).
        if (recordReads <= 2) return Promise.resolve(new Response(null, { status: 404 }));
        return Promise.resolve(
          json({
            id: "rl_miss",
            state: "terminal",
            operation: "config.rollback",
            result: {
              ok: true,
              apply_id: "rl_miss",
              mode: "hot",
              reload: { id: "rl_miss", outcome: "applied_live" },
            },
          }),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <HistoryPanel />
      </Wrapper>,
    );
    await confirmRollback();
    // The 404s keep the dialog open with the pending notice — never a success.
    expect(await screen.findByText(/live result is still pending/i)).toBeInTheDocument();
    expect(screen.getByRole("dialog", { name: "Roll back to this snapshot?" })).toBeInTheDocument();
    // The exact terminal record eventually resolves and closes the dialog.
    await waitFor(
      () => {
        expect(
          screen.queryByRole("dialog", { name: "Roll back to this snapshot?" }),
        ).not.toBeInTheDocument();
      },
      { timeout: 5000 },
    );
    expect(recordReads).toBeGreaterThanOrEqual(3);
  }, 15_000);

  it("expires a pending rollback on its ledger deadline without claiming success", async () => {
    // BLOCKER 2/4: HistoryPanel and ConfigPanel share one deadline-driven poll.
    // A rollback whose exact-id record is still pending past its absolute
    // deadline must surface the "final rollback result still unavailable" notice
    // and re-enable Cancel — driven by the deadline the shared hook reads, not a
    // fixed attempt count — and never claim the rollback succeeded.
    let recordReads = 0;
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config/history")
        return Promise.resolve(json([{ id: "s1", time: "2026-01-01T00:00:00Z", size: 120 }]));
      if (input === "/api/config/history/s1")
        return Promise.resolve(json({ id: "s1", raw: 'listen = ":80"\n' }));
      if (input === "/api/config/history/s1/diff")
        return Promise.resolve(json({ summary: "rollback" }));
      if (input.startsWith("/api/config/rollback")) {
        return Promise.resolve(
          json(
            {
              ok: true,
              apply_id: "rl_rbexp",
              mode: "hot",
              reload: {
                id: "rl_rbexp",
                outcome: "saved_not_live",
                http: { status: "" },
                stream: { status: "" },
                admin: { status: "" },
              },
            },
            202,
          ),
        );
      }
      // The record stays pending but its absolute deadline has already elapsed.
      if (input === "/api/config/applies/rl_rbexp") {
        recordReads += 1;
        return Promise.resolve(
          json(
            {
              id: "rl_rbexp",
              state: "pending",
              operation: "config.rollback",
              deadline: "2000-01-01T00:00:00Z",
              result: { ok: true, apply_id: "rl_rbexp", mode: "hot" },
            },
            202,
          ),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;
    render(
      <Wrapper>
        <HistoryPanel />
      </Wrapper>,
    );
    await confirmRollback();
    // The past-deadline record surfaces the expiry notice, not a success — and
    // the dialog stays open so the operator can dismiss it deliberately.
    expect(
      await screen.findByText(/final rollback result is still unavailable/i),
    ).toBeInTheDocument();
    expect(screen.getByRole("dialog", { name: "Roll back to this snapshot?" })).toBeInTheDocument();
    expect(recordReads).toBeGreaterThanOrEqual(1);
  });
});

describe("HistoryPanel empty state", () => {
  it("shows a friendly empty state when there are no snapshots", async () => {
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config/history") {
        return Promise.resolve(json([]));
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;

    render(
      <Wrapper>
        <HistoryPanel />
      </Wrapper>,
    );

    expect(await screen.findByText("No snapshots yet")).toBeInTheDocument();
  });
});

describe("HistoryPanel provenance projection", () => {
  it("renders the redacted provenance and marks a recovery snapshot distinctly", async () => {
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config/history") {
        return Promise.resolve(
          json([
            {
              id: "rec1",
              time: "2026-01-02T00:00:00Z",
              size: 200,
              apply_id: "rl_42",
              operation: "config.rollback",
              mode: "hot",
              outcome: "reload_failed",
              actor: "alice",
              reason: "recovery",
            },
            {
              id: "pre1",
              time: "2026-01-01T00:00:00Z",
              size: 120,
              apply_id: "rl_7",
              operation: "config.apply",
              outcome: "applied_live",
              actor: "bob",
              reason: "pre_apply",
            },
            {
              id: "bad1",
              time: "2025-12-31T00:00:00Z",
              size: 90,
              metadata_error: "decode history metadata: unexpected end of JSON input",
            },
          ]),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;

    render(
      <Wrapper>
        <HistoryPanel />
      </Wrapper>,
    );

    // Redacted provenance is projected onto the row.
    expect(await screen.findByText("Recovery")).toBeInTheDocument();
    expect(screen.getByText("Pre-apply")).toBeInTheDocument();
    expect(screen.getByText("by alice")).toBeInTheDocument();
    expect(screen.getByText("rl_42")).toBeInTheDocument();
    expect(screen.getByText("reload_failed")).toBeInTheDocument();

    // A malformed sidecar degrades its single row without failing the listing.
    expect(screen.getByText("Metadata unavailable")).toBeInTheDocument();
    expect(screen.getByText("rec1")).toBeInTheDocument();
    expect(screen.getByText("pre1")).toBeInTheDocument();

    // The recovery snapshot's row is visually distinct (danger tint).
    const recoveryRow = screen.getByText("rec1").closest("tr");
    expect(recoveryRow?.className).toContain("bg-jul-danger/5");
    const preRow = screen.getByText("pre1").closest("tr");
    expect(preRow?.className).not.toContain("bg-jul-danger/5");
  });

  it("renders a legacy raw-only entry with no provenance sidecar", async () => {
    // A snapshot written by an older release carries only id/time/size and no
    // provenance fields. It must still list and render (an em dash in the Origin
    // column) rather than being dropped or degraded to a metadata warning.
    globalThis.fetch = vi.fn((input: string) => {
      if (input === "/api/config/history") {
        return Promise.resolve(
          json([
            {
              id: "legacy1",
              time: "2026-01-01T00:00:00Z",
              size: 64,
            },
          ]),
        );
      }
      throw new Error(`unexpected fetch: ${input}`);
    }) as unknown as typeof fetch;

    render(
      <Wrapper>
        <HistoryPanel />
      </Wrapper>,
    );

    // The legacy row renders and is not mistaken for a malformed sidecar.
    expect(await screen.findByText("legacy1")).toBeInTheDocument();
    expect(screen.queryByText("Metadata unavailable")).not.toBeInTheDocument();
    expect(screen.queryByText("Recovery")).not.toBeInTheDocument();
    expect(screen.queryByText("Pre-apply")).not.toBeInTheDocument();
    // Its Origin cell degrades to an em dash rather than any provenance badge.
    const legacyRow = screen.getByText("legacy1").closest("tr");
    expect(legacyRow?.textContent).toContain("—");
  });
});

describe("WizardPanel", () => {
  it("generates a config and hands it off to the editor", async () => {
    render(
      <Wrapper>
        <WizardPanel />
      </Wrapper>,
    );

    fireEvent.change(screen.getByPlaceholderText("/var/www/site"), {
      target: { value: "/srv/site" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Generate config" }));

    const open = await screen.findByRole("button", { name: /Open in editor/ });
    await waitFor(() => {
      expect(open).toBeEnabled();
    });
    fireEvent.click(open);
    await waitFor(() => {
      const draft = takePendingDraft();
      expect(draft?.kind).toBe("patch");
      expect(draft && draft.kind === "patch" ? draft.ops : []).toHaveLength(2);
    });
  });
});
