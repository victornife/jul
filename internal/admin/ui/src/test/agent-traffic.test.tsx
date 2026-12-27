/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { render, screen, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  fetchTrafficControls: vi.fn(),
  fetchStats: vi.fn(),
}));

vi.mock("@/api/client.ts", async () => ({
  ...(await vi.importActual<typeof import("@/api/client.ts")>("@/api/client.ts")),
  ...mocks,
}));

import { TrafficControlsPanel } from "@/features/traffic-controls/TrafficControlsPanel.tsx";

it("reports observed coverage separately from applied and simulated actions", async () => {
  mocks.fetchTrafficControls.mockResolvedValue({
    agent_traffic: [
      {
        name: "standalone",
        mode: "observe",
        routes: 1,
        signers: 1,
        feeds: 1,
        attachments: [{ listen: "127.0.0.1:8080", match_type: "exact", path: "/browser" }],
      },
    ],
  });
  mocks.fetchStats.mockResolvedValue({
    agentTraffic: [
      {
        class: "unknown",
        verification: "unsigned",
        network: "matched",
        action: "evaluated",
        count: 8,
      },
      {
        class: "verified_agent",
        verification: "verified",
        reason: "recognized_signer",
        network: "unmatched",
        action: "evaluated",
        count: 2,
      },
      {
        class: "unknown",
        verification: "unsigned",
        network: "matched",
        action: "would_route",
        count: 4,
      },
    ],
    agentTrafficHealth: [
      { policy: "standalone", kind: "network_feed", ordinal: 1, state: "last_known_good" },
    ],
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <TrafficControlsPanel />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  expect(await screen.findByText(/10 eligible requests reached the verifier/)).toBeInTheDocument();
  expect(
    within(screen.getByRole("table", { name: /observed browser-agent/i })).getByText(
      "verified agent",
    ),
  ).toBeInTheDocument();
  expect(screen.getByText("recognized signer")).toBeInTheDocument();
  expect(screen.getByText(/127.0.0.1:8080.*browser/)).toBeInTheDocument();
  expect(screen.getByText(/would route/)).toBeInTheDocument();
  expect(screen.getByText(/last known good/)).toBeInTheDocument();
});
