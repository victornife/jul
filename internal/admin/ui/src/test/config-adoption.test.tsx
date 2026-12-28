/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { focusManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";

vi.mock("@/features/config/CodeEditor.tsx", () => ({
  CodeEditor: ({ value }: { readonly value: string }) => (
    <textarea aria-label="editor" value={value} readOnly />
  ),
}));

import { PermissionContext } from "@/auth/usePermission.ts";
import { ConfigPanel } from "@/features/config/ConfigPanel.tsx";

const realFetch = globalThis.fetch;

function json(body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  });
}

function mockAdoption(preview: unknown, apply: (init?: RequestInit) => Response) {
  return vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
    const path = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
    switch (path) {
      case "/api/config":
        return Promise.resolve(json({ raw: "[global]\n", path: "jul.toml", base_version: "v1" }));
      case "/api/config/pending-restart":
        return Promise.resolve(json({ pending: false }));
      case "/api/config/adopt-external/preview":
        return Promise.resolve(json(preview));
      case "/api/config/adopt-external":
        return Promise.resolve(apply(init));
      default:
        return Promise.resolve(json({ valid: true, errors: [] }));
    }
  });
}

function wrapper({ children }: { readonly children: ReactNode }) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, refetchInterval: false } },
  });
  return (
    <QueryClientProvider client={queryClient}>
      <PermissionContext.Provider
        value={{
          identity: {
            principal: "test-operator",
            role: "superadmin",
            token_id: "",
            permissions: ["config:raw", "config:adopt", "config:write", "config:apply"],
            legacy: false,
          },
          isLoading: false,
          ready: true,
          has: (permission) =>
            ["config:raw", "config:adopt", "config:write", "config:apply"].includes(permission),
        }}
      >
        <MemoryRouter initialEntries={["/config?adopt=1"]}>{children}</MemoryRouter>
      </PermissionContext.Provider>
    </QueryClientProvider>
  );
}

afterEach(() => {
  globalThis.fetch = realFetch;
  vi.restoreAllMocks();
});

describe("managed configuration adoption", () => {
  it("blocks adoption on validation errors and blocking lint and lists the reasons", async () => {
    const apply = vi.fn(() => json({ ok: true }));
    mockAdoption(
      {
        ok: true,
        origin: "inconsistent",
        inconsistent_reason: "baseline_missing",
        observed_digest: "sha256-invalid",
        restart_required: false,
        diff_unavailable_reason: "A baseline diff is unavailable",
        validation_errors: ["The listener is invalid"],
        lint: [
          { severity: "warning", summary: "Review the default timeout" },
          {
            severity: "error",
            path: "global",
            summary: "Required setting is missing",
            code: "missing",
          },
        ],
      },
      apply,
    );

    render(<ConfigPanel />, { wrapper });

    expect(await screen.findByText("The listener is invalid")).toBeInTheDocument();
    expect(screen.getByText("baseline_missing")).toBeInTheDocument();
    expect(screen.getByText("A baseline diff is unavailable")).toBeInTheDocument();
    expect(screen.getByText("Review the default timeout")).toBeInTheDocument();
    expect(screen.getByText(/Required setting is missing/)).toBeInTheDocument();
    const button = screen.getByRole("button", { name: "Adopt current file" });
    expect(button).toBeDisabled();
    fireEvent.click(button);
    expect(apply).not.toHaveBeenCalled();
  });

  it("lets the operator cancel and then explicitly stage a restart-required adoption", async () => {
    const apply = vi.fn(() =>
      json({
        ok: true,
        mode: "stage_restart",
        reload: { persisted: true },
      }),
    );
    mockAdoption(
      {
        ok: true,
        origin: "no_baseline",
        observed_digest: "sha256-stage",
        restart_required: true,
        diff_unavailable_reason: "No previous baseline",
        lint: [{ summary: "First managed configuration" }],
      },
      apply,
    );

    render(<ConfigPanel />, { wrapper });
    fireEvent.click(await screen.findByRole("button", { name: "Adopt current file" }));
    const dialog = screen.getByRole("dialog", { name: "Adopt this configuration?" });
    expect(dialog).toHaveTextContent("No previous baseline");
    expect(dialog).toHaveTextContent("Base version: none");
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(dialog).not.toBeInTheDocument();
    expect(apply).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "Adopt current file" }));
    fireEvent.click(screen.getByRole("button", { name: "Adopt and stage" }));
    expect(await screen.findByText("Saved for next restart")).toBeInTheDocument();
    expect(apply).toHaveBeenCalledWith(
      expect.objectContaining({
        body: JSON.stringify({
          observed_digest: "sha256-stage",
          mode: "stage_restart",
          confirm: true,
        }),
      }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Return to configuration" }));
    expect(screen.queryByText("Adopt the current configuration")).not.toBeInTheDocument();
  });

  it("keeps the review open when the file changes and the server rejects the digest", async () => {
    const apply = vi.fn(
      () =>
        new Response(JSON.stringify({ message: "Observed digest changed" }), {
          status: 409,
          headers: { "Content-Type": "application/json" },
        }),
    );
    mockAdoption(
      {
        ok: true,
        origin: "drift",
        observed_digest: "sha256-stale",
        base_version: "v1",
        restart_required: false,
        diff: { summary: "Review the external edit" },
      },
      apply,
    );

    render(<ConfigPanel />, { wrapper });
    fireEvent.click(await screen.findByRole("button", { name: "Adopt current file" }));
    fireEvent.click(screen.getByRole("button", { name: "Adopt and apply" }));

    expect(await screen.findByText(/Adoption failed/)).toBeInTheDocument();
    expect(screen.getByRole("dialog", { name: "Adopt this configuration?" })).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Return to configuration" }),
    ).not.toBeInTheDocument();
    expect(apply).toHaveBeenCalledTimes(1);
  });

  it("reports a failed restoration from the correlated reload result", async () => {
    mockAdoption(
      {
        ok: true,
        origin: "drift",
        observed_digest: "sha256-restore",
        base_version: "v1",
        restart_required: false,
        diff: { summary: "Review the failed reload candidate", warnings: ["Review the listener"] },
      },
      () =>
        json({
          ok: false,
          mode: "hot",
          persisted_version: "v2",
          serving_version: "v1",
          restored: false,
          restore_error: "The previous file could not be restored",
          reload: {
            outcome: "not_applied",
            published: false,
            persisted: true,
            error: "Reload rejected",
          },
        }),
    );

    render(<ConfigPanel />, { wrapper });
    fireEvent.click(await screen.findByRole("button", { name: "Adopt current file" }));
    expect(screen.getByRole("dialog")).toHaveTextContent("Review the listener");
    fireEvent.click(screen.getByRole("button", { name: "Adopt and apply" }));

    expect(await screen.findByText(/Apply rejected.*restoration failed/)).toBeInTheDocument();
    expect(screen.getByText(/The previous file could not be restored/)).toBeInTheDocument();
  });

  it("distinguishes a saved adoption awaiting a live reload from a serving adoption", async () => {
    mockAdoption(
      {
        ok: true,
        origin: "drift",
        observed_digest: "sha256-pending",
        base_version: "v1",
        restart_required: false,
        diff: { summary: "Review the saved configuration" },
      },
      () =>
        json({
          ok: true,
          mode: "hot",
          reload: { outcome: "saved_not_live", persisted: true, published: false, timed_out: true },
        }),
    );

    render(<ConfigPanel />, { wrapper });
    fireEvent.click(await screen.findByRole("button", { name: "Adopt current file" }));
    fireEvent.click(screen.getByRole("button", { name: "Adopt and apply" }));

    expect(await screen.findByText(/Saved.*final outcome pending/)).toBeInTheDocument();
    expect(screen.getByText(/live reload did not confirm/)).toBeInTheDocument();
  });

  it("previews and confirms the reviewed file digest", async () => {
    let adoptionBody: Record<string, unknown> | undefined;
    globalThis.fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const path =
        typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      if (path === "/api/config") {
        return Promise.resolve(
          json({
            raw: '[global]\nconfig_authority = "managed"\n',
            path: "jul.toml",
            base_version: "v1",
          }),
        );
      }
      if (path === "/api/config/pending-restart") {
        return Promise.resolve(json({ pending: false }));
      }
      if (path === "/api/config/adopt-external/preview") {
        return Promise.resolve(
          json({
            ok: true,
            origin: "no_baseline",
            observed_digest: "sha256-reviewed",
            base_version: "v1",
            restart_required: false,
            validation_errors: [],
            lint: [],
            diff: {
              summary: "One managed change",
              warnings: ["Review this warning"],
              additions: [
                {
                  kind: "download_pacing",
                  name: "enabled",
                  after: "true",
                },
              ],
            },
          }),
        );
      }
      if (path === "/api/config/adopt-external") {
        if (typeof init?.body !== "string") throw new Error("adoption body was not JSON");
        adoptionBody = JSON.parse(init.body) as Record<string, unknown>;
        return Promise.resolve(json({ ok: true, mode: "hot", persisted: true, version: "v1" }));
      }
      return Promise.resolve(json({ valid: true, errors: [] }));
    });

    render(<ConfigPanel />, { wrapper });

    expect(await screen.findByText("Adopt the current configuration")).toBeInTheDocument();
    expect(screen.getByText(/Review this warning/)).toBeInTheDocument();
    expect(screen.getByText("Reviewed configuration diff")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Adopt current file" }));
    expect(screen.getByRole("dialog", { name: "Adopt this configuration?" })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Adopt and apply" }));

    await waitFor(() => {
      expect(adoptionBody).toEqual({
        observed_digest: "sha256-reviewed",
        base_version: "v1",
        mode: "hot",
        confirm: true,
      });
    });
  });

  it("keeps the reviewed digest and mode pinned while the dialog is open", async () => {
    let previewCalls = 0;
    let adoptionBody: Record<string, unknown> | undefined;
    globalThis.fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const path =
        typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      if (path === "/api/config") {
        return Promise.resolve(
          json({ raw: "[global]\n", path: "jul.toml", base_version: "base-a" }),
        );
      }
      if (path === "/api/config/pending-restart") {
        return Promise.resolve(json({ pending: false }));
      }
      if (path === "/api/config/adopt-external/preview") {
        previewCalls++;
        const second = previewCalls > 1;
        return Promise.resolve(
          json({
            ok: true,
            origin: "no_baseline",
            observed_digest: second ? "sha256-b" : "sha256-a",
            base_version: second ? "base-b" : "base-a",
            restart_required: second,
            validation_errors: [],
            lint: [],
            diff: { summary: second ? "Review B" : "Review A", warnings: [] },
          }),
        );
      }
      if (path === "/api/config/adopt-external") {
        if (typeof init?.body !== "string") throw new Error("adoption body was not JSON");
        adoptionBody = JSON.parse(init.body) as Record<string, unknown>;
        return Promise.resolve(json({ ok: true, mode: "hot", persisted: true, version: "base-a" }));
      }
      return Promise.resolve(json({ valid: true, errors: [] }));
    });

    render(<ConfigPanel />, { wrapper });
    expect((await screen.findAllByText("Review A")).length).toBeGreaterThan(0);
    fireEvent.click(screen.getByRole("button", { name: "Adopt current file" }));
    const dialog = screen.getByRole("dialog", { name: "Adopt this configuration?" });
    expect(dialog).toHaveTextContent("sha256-a");
    expect(dialog).toHaveTextContent("base-a");

    focusManager.setFocused(false);
    focusManager.setFocused(true);
    await waitFor(() => {
      expect(previewCalls).toBe(2);
    });
    expect(dialog).toHaveTextContent("sha256-a");
    expect(dialog).not.toHaveTextContent("sha256-b");
    fireEvent.click(screen.getByRole("button", { name: "Adopt and apply" }));

    await waitFor(() => {
      expect(adoptionBody).toEqual({
        observed_digest: "sha256-a",
        base_version: "base-a",
        mode: "hot",
        confirm: true,
      });
    });
  });

  it("shows an acknowledged adoption that still needs a restart", async () => {
    globalThis.fetch = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const path =
        typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      if (path === "/api/config") {
        return Promise.resolve(json({ raw: "[global]\n", path: "jul.toml", base_version: "v1" }));
      }
      if (path === "/api/config/pending-restart") {
        return Promise.resolve(json({ pending: false }));
      }
      if (path === "/api/config/adopt-external/preview") {
        return Promise.resolve(
          json({
            ok: true,
            origin: "no_baseline",
            observed_digest: "sha256-owned",
            base_version: "v1",
            restart_required: false,
            validation_errors: [],
            lint: [],
            diff: { summary: "Review adoption", warnings: [] },
          }),
        );
      }
      if (path === "/api/config/adopt-external") {
        expect(init?.method).toBe("POST");
        return Promise.resolve(
          json({
            ok: true,
            mode: "hot",
            persisted: true,
            outcome: "owned_not_serving",
            message: "Adoption committed, but a restart is required to converge.",
            degraded: [
              {
                kind: "staging_incomplete",
                message: "adoption committed but the live reload did not take",
              },
            ],
          }),
        );
      }
      return Promise.resolve(json({ valid: true, errors: [] }));
    });

    render(<ConfigPanel />, { wrapper });
    fireEvent.click(await screen.findByRole("button", { name: "Adopt current file" }));
    fireEvent.click(screen.getByRole("button", { name: "Adopt and apply" }));

    expect(await screen.findByText(/Restart required/)).toBeInTheDocument();
    expect(screen.getByText(/live reload did not take/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Return to configuration" })).toBeInTheDocument();
  });
});
