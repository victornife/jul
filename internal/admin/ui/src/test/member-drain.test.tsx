/**
 * Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, describe, it, expect, vi } from "vitest";
import { PermissionContext } from "@/auth/usePermission.ts";
import { MemberDrainControls } from "@/features/apps/MemberDrainControls.tsx";

const realFetch = globalThis.fetch;
afterEach(() => {
  globalThis.fetch = realFetch;
  vi.restoreAllMocks();
});
const base = {
  generation: "gen",
  state: "graceful",
  in_flight: 1,
  natural_completions: 0,
  forced_completions: 0,
  safe_to_stop: false,
  force_supported: true,
};
function fixture(force: boolean, open = false, initial: Record<string, unknown> = {}) {
  const writes: unknown[] = [];
  let state: Record<string, unknown> = { ...base, ...initial };
  globalThis.fetch = vi.fn((_url: string, init?: RequestInit) => {
    if (init?.method === "POST") {
      if (typeof init.body !== "string") throw new Error("expected JSON request body");
      const body = JSON.parse(init.body) as Record<string, unknown>;
      writes.push(body);
      state = {
        ...state,
        operation: "op",
        mode: body.mode,
        state: body.mode === "cancel" ? "cancelled" : "waiting",
        remaining_ms: 500,
      };
    }
    return Promise.resolve(
      new Response(JSON.stringify(state), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );
  }) as unknown as typeof fetch;
  const permissions = ["status:read", "config:apply", ...(force ? ["upstream:force-drain"] : [])];
  render(
    <PermissionContext.Provider
      value={{
        ready: true,
        isLoading: false,
        identity: {
          principal: open ? "anonymous" : "operator",
          role: open ? "admin" : "custom",
          token_id: "",
          legacy: open,
          permissions,
        },
        has: (permission) => permissions.includes(permission),
      }}
    >
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <MemberDrainControls pool="api" address="127.0.0.1:8080" />
      </QueryClientProvider>
    </PermissionContext.Provider>,
  );
  return writes;
}
describe("bounded member drain", () => {
  it("does not advertise force for the synthetic open-mode wildcard identity", async () => {
    fixture(true, true);
    expect(await screen.findByRole("button", { name: "Observe only" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Force after wait/ })).not.toBeInTheDocument();
  });

  it("escalates an incomplete observation with the exact previous token", async () => {
    const writes = fixture(true, false, {
      mode: "observe",
      state: "incomplete",
      operation: "prior",
    });
    fireEvent.click(await screen.findByRole("button", { name: /Escalate to forced drain/ }));
    expect(writes).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Authorize forced drain" }));
    await waitFor(() => {
      expect(writes).toEqual([
        {
          address: "127.0.0.1:8080",
          generation: "gen",
          mode: "force",
          drain_timeout: "30s",
          confirm_force: true,
          operation: "prior",
        },
      ]);
    });
  });

  it("offers observation without force permission and cancels using the operation token", async () => {
    const writes = fixture(false);
    expect(await screen.findByText(/Not safe to stop: 1/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Force after wait/ })).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Observe only" }));
    await waitFor(() => {
      expect(writes).toEqual([
        {
          address: "127.0.0.1:8080",
          generation: "gen",
          mode: "observe",
          drain_timeout: "30s",
          confirm_force: false,
        },
      ]);
    });
    fireEvent.click(await screen.findByRole("button", { name: "Cancel drain deadline" }));
    await waitFor(() => {
      expect(writes[1]).toEqual({
        address: "127.0.0.1:8080",
        generation: "gen",
        mode: "cancel",
        operation: "op",
      });
    });
  });
  it("requires a separate confirmation and sends exactly the displayed generation", async () => {
    const writes = fixture(true);
    fireEvent.click(await screen.findByRole("button", { name: /Force after wait/ }));
    expect(writes).toEqual([]);
    expect(
      screen.getByRole("dialog", { name: "Confirm disruptive member drain" }),
    ).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Authorize forced drain" }));
    await waitFor(() => {
      expect(writes).toEqual([
        {
          address: "127.0.0.1:8080",
          generation: "gen",
          mode: "force",
          drain_timeout: "30s",
          confirm_force: true,
        },
      ]);
    });
  });
});
