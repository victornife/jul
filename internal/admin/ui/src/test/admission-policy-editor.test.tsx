/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { fireEvent, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  fetchRoutes: vi.fn(),
  fetchStats: vi.fn(),
  run: vi.fn(),
  clearError: vi.fn(),
}));

vi.mock("@/api/client.ts", async () => {
  const actual = await vi.importActual<typeof import("@/api/client.ts")>("@/api/client.ts");
  return { ...actual, fetchRoutes: mocks.fetchRoutes, fetchStats: mocks.fetchStats };
});

vi.mock("@/lib/useRunPatchBatch.ts", async () => {
  const actual = await vi.importActual<typeof import("@/lib/useRunPatchBatch.ts")>(
    "@/lib/useRunPatchBatch.ts",
  );
  return {
    ...actual,
    useRunPatchBatch: () => ({
      busy: false,
      error: null,
      clearError: mocks.clearError,
      run: mocks.run,
      preview: vi.fn(),
      handoff: vi.fn(),
    }),
  };
});

import { AdmissionPolicyEditor } from "@/features/traffic-controls/AdmissionPolicyEditor.tsx";
import type { TrafficControls } from "@/api/client.ts";

const policy: NonNullable<TrafficControls["admission_policies"]>[number] = {
  name: "edge",
  max_callers: 64,
  classes: [
    {
      name: "public",
      attempts: { rate: 100, burst: 200 },
      max_active: 8,
    },
  ],
};

function renderEditor(current: TrafficControls) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, refetchInterval: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <AdmissionPolicyEditor current={current} onClose={() => undefined} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("early admission policy editor", () => {
  beforeEach(() => {
    mocks.fetchRoutes.mockReset();
    mocks.fetchStats.mockReset();
    mocks.run.mockReset().mockResolvedValue(undefined);
    mocks.clearError.mockReset();
    mocks.fetchStats.mockResolvedValue({
      available: true,
      admissionDecisions: { edge: { admitted: 8, attempt_limited: 3, overloaded: 2 } },
      admissionCapacity: { edge: { public: { active: 3, limit: 8 } } },
      admissionPolicyCapacity: { edge: { active: 4, limit: 8, drainingClasses: { ingress: 1 } } },
    });
  });

  it("keeps the class name focused while typing", () => {
    mocks.fetchRoutes.mockResolvedValue([]);
    renderEditor({ base_version: "base-1", admission_policies: [policy] });

    fireEvent.click(screen.getByRole("button", { name: "Add class" }));
    const name = screen.getAllByLabelText("Class name")[1];
    if (!name) throw new Error("new class name field was not rendered");
    name.focus();
    fireEvent.change(name, { target: { value: "i" } });

    expect(name).toHaveFocus();
    fireEvent.change(name, { target: { value: "ingress" } });
    expect(name).toHaveValue("ingress");
    expect(name).toHaveFocus();
  });

  it("shows outcomes and live slots, then previews a policy edit and route binding", async () => {
    mocks.fetchRoutes.mockResolvedValue([
      {
        base_version: "base-1",
        listen: ":8080",
        server_names: ["api.example"],
        http3: false,
        h2c: false,
        locations: [
          {
            index: 0,
            match: "/api",
            type: "prefix",
            action: "proxy",
            auth: true,
            cache: false,
            compression: false,
            rate_limit: false,
            secure: false,
            require_client_cert: false,
            match_ordinal: 0,
            selector_version: "route-selector-v1",
          },
        ],
      },
    ]);

    renderEditor({ base_version: "base-1", admission_policies: [policy] });

    expect(await screen.findByText("Live active slots: 3 / 8")).toBeInTheDocument();
    expect(screen.getByText("Policy active slots: 4 / 8")).toBeInTheDocument();
    expect(screen.getByText("Draining removed class ingress: 1 active")).toBeInTheDocument();
    expect(screen.getByText("Early attempt limit · 429: 3")).toBeInTheDocument();
    expect(screen.getByText("Capacity saturation · 503: 2")).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Shared attempts / second"), {
      target: { value: "90" },
    });
    fireEvent.change(await screen.findByLabelText("Route"), {
      target: { value: JSON.stringify([":8080", ["api.example"], "prefix", "/api", 0]) },
    });
    fireEvent.change(screen.getByLabelText("Early admission policy"), {
      target: { value: "edge" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Review and apply" }));

    expect(mocks.run).toHaveBeenCalledTimes(1);
    const [operations, baseVersion] = mocks.run.mock.calls[0] as [
      Array<Record<string, unknown>>,
      string,
    ];
    expect(baseVersion).toBe("base-1");
    expect(operations).toHaveLength(2);
    expect(operations[0]).toMatchObject({
      op: "admission_policy_set",
      admission_policy: {
        name: "edge",
        classes: { public: { attempts: { rate: 90, burst: 200 }, max_active: 8 } },
      },
    });
    expect(operations[1]).toMatchObject({
      op: "route_set_admission_policy",
      listen: ":8080",
      path: "/api",
      route_admission: { policy: "edge" },
    });
  });
});
