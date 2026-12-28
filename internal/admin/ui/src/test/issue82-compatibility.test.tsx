/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";

const mocks = vi.hoisted(() => ({
  fetchTrafficControls: vi.fn(),
  fetchRoutes: vi.fn(),
  runPatchBatch: vi.fn(),
}));

vi.mock("@/api/client.ts", async () => {
  const actual = await vi.importActual<typeof import("@/api/client.ts")>("@/api/client.ts");
  return {
    ...actual,
    fetchTrafficControls: mocks.fetchTrafficControls,
    fetchRoutes: mocks.fetchRoutes,
  };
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
      run: mocks.runPatchBatch,
      clearError: vi.fn(),
    }),
  };
});

import { TrafficControlsPanel } from "@/features/traffic-controls/TrafficControlsPanel.tsx";
import { TrafficControlEditor } from "@/features/traffic-controls/TrafficControlEditor.tsx";
import { PacingSubpoolEditor } from "@/features/traffic-controls/PacingSubpoolEditor.tsx";
import { PermissionContext } from "@/auth/usePermission.ts";
import {
  buildDownloadPacingPatch,
  buildPacingSubpoolPatch,
  seedDownloadPacing,
} from "@/lib/trafficPatchBuilders.ts";
import { fireEvent } from "@testing-library/react";

beforeEach(() => {
  mocks.fetchRoutes.mockReset().mockResolvedValue([]);
  mocks.runPatchBatch.mockReset();
});

function renderPanel() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, refetchInterval: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <TrafficControlsPanel />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("issue #82 optional traffic-control projections", () => {
  it("sparsely edits lending and reserved subpool rate fields", () => {
    const current = {
      download_pacing: {
        enabled: false,
        available: true,
        rate_bytes_per_second: 1000,
        burst_bytes: 65536,
        lend_unused_capacity: false,
      },
    };
    const initial = seedDownloadPacing(current);
    expect(buildDownloadPacingPatch(initial, { ...initial, lendUnusedCapacity: true })).toEqual({
      op: "download_pacing_set",
      download_pacing: { lend_unused_capacity: true },
    });
    expect(
      buildPacingSubpoolPatch(
        { rateBytesPerSecond: 500, burstBytes: 65536, reservedRateBytesPerSecond: 100 },
        { rateBytesPerSecond: 500, burstBytes: 65536, reservedRateBytesPerSecond: 200 },
      ),
    ).toEqual({ reserved_rate_bytes_per_second: 200 });
  });

  it("renames a pool to a valid object-prototype name in one atomic patch batch", async () => {
    mocks.fetchRoutes.mockResolvedValue([
      {
        base_version: "revision-1",
        listen: ":443",
        server_names: ["example.test"],
        locations: [
          {
            match: "/export",
            type: "prefix",
            action: "proxy",
            route_id: "export-route",
            download_pacing_post: true,
            download_pacing_subpool: "old",
          },
          {
            match: "/export",
            type: "prefix",
            action: "proxy",
            predicates: "header X-Tenant present",
            route_id: "tenant-export",
            download_pacing_post: true,
          },
        ],
      },
      ...[0, 1].map((ordinal) => ({
        listen: ":443",
        server_names: ["example.test"],
        base_version: "revision-1",
        locations: [{
          match: "/rollout", type: "exact", action: "proxy",
          match_ordinal: ordinal, selector_version: "revision-1",
        }],
      })),
    ]);
    mocks.runPatchBatch.mockResolvedValue(undefined);
    const current = {
      base_version: "revision-1",
      download_pacing: {
        enabled: false,
        available: true,
        rate_bytes_per_second: 1000,
        burst_bytes: 65536,
        lend_unused_capacity: true,
        subpools: {
          old: {
            rate_bytes_per_second: 500,
            burst_bytes: 65536,
            reserved_rate_bytes_per_second: 100,
          },
        },
      },
      upload_pacing: {
        enabled: false,
        rate_bytes_per_second: 1000,
        burst_bytes: 65536,
        admission_timeout: "250ms",
        read_stall_timeout: "1m0s",
        max_upload_duration: "1h0m0s",
        subpools: {},
      },
    };
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const editor = (baseVersion: string, canReadRoutes = true, permissionsLoading = false) => (
      <QueryClientProvider client={client}>
        <PermissionContext.Provider value={{
          identity: null,
          isLoading: permissionsLoading,
          ready: !permissionsLoading,
          has: (permission) => permission !== "status:read" || canReadRoutes,
        }}>
          <MemoryRouter>
            <PacingSubpoolEditor current={{ ...current, base_version: baseVersion }} />
          </MemoryRouter>
        </PermissionContext.Provider>
      </QueryClientProvider>
    );
    const view = render(editor("revision-1", true, true));
    expect(screen.getByText("Checking route access…")).toBeVisible();
    expect(mocks.fetchRoutes).not.toHaveBeenCalled();
    view.rerender(editor("revision-1", false));
    expect(screen.getByText("Route bindings require status:read.")).toBeVisible();
    expect(mocks.fetchRoutes).not.toHaveBeenCalled();
    view.rerender(editor("revision-2"));
    const tenantOption = await screen.findByRole<HTMLOptionElement>("option", {
      name: /header X-Tenant present.*tenant-export/,
    });
    expect(screen.getByRole("option", { name: /export-route$/ })).toBeVisible();
    fireEvent.change(screen.getByLabelText("Route"), { target: { value: tenantOption.value } });
    expect(screen.getByLabelText("Subpool")).toBeDisabled();
    expect(screen.getByRole("button", { name: "Save route binding" })).toBeDisabled();
    view.rerender(editor("revision-1"));
    expect(screen.getByLabelText("Subpool")).toBeDisabled();
    fireEvent.change(screen.getByLabelText("Route"), { target: { value: "" } });
    fireEvent.change(screen.getByLabelText("Route"), { target: { value: tenantOption.value } });
    fireEvent.change(screen.getByLabelText("Subpool"), { target: { value: "old" } });
    view.rerender(editor("revision-2"));
    expect(screen.getByRole("button", { name: "Save route binding" })).toBeDisabled();
    expect(mocks.runPatchBatch).not.toHaveBeenCalled();
    view.rerender(editor("revision-1"));
    fireEvent.click(screen.getByRole("button", { name: "Save route binding" }));
    expect(mocks.runPatchBatch).toHaveBeenCalledWith(
      [
        {
          op: "location_set_download_pacing_subpool",
          listen: ":443",
          server_names: ["example.test"],
          match_type: "prefix",
          path: "/export",
          route_id: "tenant-export",
          subpool_name: "old",
        },
      ],
      "revision-1",
    );
    const first = screen.getByRole<HTMLOptionElement>("option", { name: /\/rollout.*match 1$/ });
    const second = screen.getByRole<HTMLOptionElement>("option", { name: /\/rollout.*match 2$/ });
    expect(first.value).not.toBe(second.value);
    fireEvent.change(screen.getByLabelText("Route"), { target: { value: second.value } });
    fireEvent.change(screen.getByLabelText("Subpool"), { target: { value: "old" } });
    fireEvent.click(screen.getByRole("button", { name: "Save route binding" }));
    expect(mocks.runPatchBatch).toHaveBeenLastCalledWith(
      [expect.objectContaining({
        op: "location_set_download_pacing_subpool",
        path: "/rollout", match_ordinal: 1, selector_version: "revision-1", subpool_name: "old",
      })],
      "revision-1",
    );
    fireEvent.change(await screen.findByLabelText("Pool definition"), {
      target: { value: "old" },
    });
    expect(screen.getByLabelText("Reserved rate (bytes per second)")).toHaveValue(100);
    fireEvent.change(screen.getByLabelText("Rename pool to"), {
      target: { value: "constructor" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Rename pool and rebind routes" }));
    expect(mocks.runPatchBatch).toHaveBeenCalledWith(
      [
        {
          op: "download_pacing_subpool_rename",
          subpool_name: "old",
          new_subpool_name: "constructor",
        },
      ],
      "revision-1",
    );
    view.rerender(editor("revision-1", false));
    expect(screen.queryByRole("heading", { name: "Download route bindings" })).not.toBeInTheDocument();
    const routeFetches = mocks.fetchRoutes.mock.calls.length;
    await act(async () => client.invalidateQueries({ queryKey: ["routes"] }));
    expect(mocks.fetchRoutes).toHaveBeenCalledTimes(routeFetches);
  });

  it("hides dormant reservations from hard-cap edits and restores them when lending returns", async () => {
    mocks.fetchRoutes.mockResolvedValue([]);
    mocks.runPatchBatch.mockResolvedValue(undefined);
    const current = {
      base_version: "revision-1",
      download_pacing: {
        enabled: false,
        available: true,
        rate_bytes_per_second: 1000,
        burst_bytes: 65536,
        lend_unused_capacity: false,
        subpools: {
          saved: {
            rate_bytes_per_second: 500,
            burst_bytes: 65536,
            reserved_rate_bytes_per_second: 100,
          },
        },
      },
      upload_pacing: {
        enabled: false,
        rate_bytes_per_second: 1000,
        burst_bytes: 65536,
        lend_unused_capacity: false,
        admission_timeout: "250ms",
        read_stall_timeout: "1m0s",
        max_upload_duration: "1h0m0s",
        subpools: {},
      },
    };
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const editor = (lend: boolean) => (
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <PacingSubpoolEditor current={{
            ...current,
            download_pacing: { ...current.download_pacing, lend_unused_capacity: lend },
          }} />
        </MemoryRouter>
      </QueryClientProvider>
    );
    const { rerender } = render(editor(false));
    fireEvent.change(await screen.findByLabelText("Pool definition"), {
      target: { value: "saved" },
    });
    expect(screen.queryByLabelText("Reserved rate (bytes per second)")).not.toBeInTheDocument();
    expect(screen.getByText("Saved reservations are dormant while lending is off.")).toBeVisible();
    fireEvent.change(screen.getByLabelText("Rate (bytes per second)"), { target: { value: "300" } });
    fireEvent.click(screen.getByRole("button", { name: "Save pool" }));
    expect(mocks.runPatchBatch).toHaveBeenCalledWith(
      [
        {
          op: "download_pacing_subpool_set",
          subpool_name: "saved",
          subpool: { rate_bytes_per_second: 300 },
        },
      ],
      "revision-1",
    );
    rerender(editor(true));
    expect(screen.getByLabelText("Reserved rate (bytes per second)")).toHaveValue(100);
    rerender(editor(false));
    expect(screen.queryByLabelText("Reserved rate (bytes per second)")).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Rate (bytes per second)"), { target: { value: "80" } });
    const reservation = screen.getByLabelText("Reserved rate (bytes per second)");
    expect(reservation).toHaveValue(100);
    expect(screen.getByRole("button", { name: "Save pool" })).toBeDisabled();
    fireEvent.change(reservation, { target: { value: "0" } });
    fireEvent.click(screen.getByRole("button", { name: "Save pool" }));
    expect(mocks.runPatchBatch).toHaveBeenLastCalledWith(
      [{
        op: "download_pacing_subpool_set",
        subpool_name: "saved",
        subpool: { rate_bytes_per_second: 80, reserved_rate_bytes_per_second: 0 },
      }],
      "revision-1",
    );
  });

  it("disables no-op actions and explains omitted compatibility projections", async () => {
    mocks.fetchTrafficControls.mockResolvedValue({});
    renderPanel();

    for (const name of [
      "Global settings",
      "Compression",
      "Rate limiting",
      "Download pacing",
      "Upload pacing",
      "Early admission",
      "Application quotas",
      "Cache",
      "Limits & Timeouts",
      "Access Logging",
      "Distributed Tracing",
    ]) {
      expect(await screen.findByText(name)).toBeInTheDocument();
    }

    const edits = await screen.findAllByRole("button", { name: "Edit" });
    expect(edits).toHaveLength(11);
    for (const edit of edits) {
      expect(edit).toBeDisabled();
      expect(edit).toHaveAttribute("aria-describedby");
    }
    expect(screen.getAllByText(/Unavailable on this server/)).toHaveLength(11);
    expect(screen.queryByText(/^enabled$/i)).not.toBeInTheDocument();
    expect(screen.queryByText(/^disabled$/i)).not.toBeInTheDocument();
  });

  it("shows reserved pacing and builds a sparse change without enabling it", async () => {
    const current = {
      download_pacing: {
        enabled: false,
        available: false,
        rate_bytes_per_second: 262144,
        burst_bytes: 65536,
      },
    };
    mocks.fetchTrafficControls.mockResolvedValue(current);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, refetchInterval: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <TrafficControlsPanel />
          <TrafficControlEditor
            kind="download_pacing"
            current={current}
            onClose={() => undefined}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(
      await screen.findByText("Enablement is not available on this server."),
    ).toBeInTheDocument();
    expect(screen.getByLabelText("Enable download pacing")).toBeDisabled();
    expect(screen.getByText(/not network emission/)).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Shared rate (bytes per second)"), {
      target: { value: "524288" },
    });
    expect(screen.getByLabelText("Shared rate (bytes per second)")).toHaveValue(524288);
    const initial = seedDownloadPacing(current);
    expect(buildDownloadPacingPatch(initial, { ...initial, rateBytesPerSecond: 524288 })).toEqual({
      op: "download_pacing_set",
      download_pacing: { rate_bytes_per_second: 524288 },
    });
  });

  it("distinguishes the sampled runtime budget from staged editable pacing settings", async () => {
    mocks.fetchTrafficControls.mockResolvedValue({
      download_pacing: {
        enabled: true,
        available: true,
        rate_bytes_per_second: 524288,
        burst_bytes: 131072,
      },
      download_pacing_runtime: {
        enabled: true,
        post_routes: 4,
        rate_bytes_per_second: 262144,
        burst_bytes: 65536,
        available_bytes: 1234,
        waiters: 2,
        outstanding: 3,
        reserved_bytes: 400,
        charged_bytes: 500,
        waits: 6,
        queue_rejected: 7,
        post_admission_refusals: 8,
        subpools: [
          {
            name: "media",
            rate_bytes_per_second: 200000,
            burst_bytes: 32768,
            reserved_rate_bytes_per_second: 100000,
            waiters: 1,
            outstanding: 1,
            charged_bytes: 310,
            waits: 2,
            queue_rejected: 0,
            reserved_demand_ready_events: 9,
            last_reserved_demand_ready_at: "2026-01-01T14:10:00Z",
          },
        ],
      },
    });
    renderPanel();
    expect(
      await screen.findByText(/editable settings above may be staged for restart/),
    ).toBeInTheDocument();
    for (const value of ["524288", "262144", "1234", "400", "500"]) {
      expect(screen.getByText(value)).toBeInTheDocument();
    }
    for (const label of [
      "effective scope",
      "POST routes",
      "waiting",
      "outstanding grants",
      "waits since start",
      "queue refusals",
      "POST refusals",
    ]) {
      expect(screen.getByText(label)).toBeInTheDocument();
    }
    fireEvent.click(screen.getByText("Observed for named pools"));
    expect(screen.getByText("media")).toBeVisible();
    expect(screen.getByText("2026-01-01T14:10:00Z")).toBeVisible();
    expect(screen.getByText(/not proof of capacity reclaimed/)).toBeVisible();
  });

  it("previews a route POST opt-in against its projected revision with the shared policy", async () => {
    mocks.fetchRoutes.mockResolvedValue([
      {
        base_version: "revision-1",
        listen: ":443",
        server_names: ["example.test"],
        locations: [
          {
            index: 2,
            match: "/export",
            type: "prefix",
            match_ordinal: 1,
            selector_version: "global-v1",
            route_id: "export-route",
            action: "proxy",
            download_pacing_post: false,
          },
        ],
      },
    ]);
    const current = {
      base_version: "revision-1",
      download_pacing: {
        enabled: true,
        available: true,
        rate_bytes_per_second: 262144,
        burst_bytes: 65536,
      },
    };
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <TrafficControlEditor
            kind="download_pacing"
            current={current}
            onClose={() => undefined}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const option = await screen.findByRole("option", { name: /example.test.*\/export/ });
    fireEvent.change(screen.getByLabelText("POST response route"), {
      target: { value: option.getAttribute("value") },
    });
    fireEvent.click(screen.getByLabelText("Pace this route's POST responses"));
    fireEvent.change(screen.getByLabelText("Shared rate (bytes per second)"), {
      target: { value: "524288" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
    expect(mocks.runPatchBatch).toHaveBeenCalledWith(
      [
        { op: "download_pacing_set", download_pacing: { rate_bytes_per_second: 524288 } },
        {
          op: "location_set_download_pacing_post",
          listen: ":443",
          server_names: ["example.test"],
          match_type: "prefix",
          path: "/export",
          match_ordinal: 1,
          selector_version: "global-v1",
          route_id: "export-route",
          enabled: true,
        },
      ],
      "revision-1",
    );
  });

  it("builds sparse upload policy and route method edits against one revision", async () => {
    mocks.fetchRoutes.mockResolvedValue([
      {
        base_version: "revision-1",
        listen: ":443",
        server_names: ["example.test"],
        locations: [
          {
            index: 0,
            match: "/upload",
            type: "prefix",
            route_id: "upload-route",
            action: "proxy",
            upload_pacing_methods: ["PUT"],
            upload_read_stall_timeout: "2m0s",
          },
          { index: 1, match: "/static", type: "prefix", action: "static" },
        ],
      },
    ]);
    const current = {
      base_version: "revision-1",
      upload_pacing: {
        enabled: false,
        rate_bytes_per_second: 0,
        burst_bytes: 0,
        admission_timeout: "250ms",
        read_stall_timeout: "1m0s",
        max_upload_duration: "1h0m0s",
      },
    };
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <TrafficControlEditor kind="upload_pacing" current={current} onClose={() => undefined} />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const option = await screen.findByRole("option", { name: /example.test.*\/upload/ });
    expect(screen.queryByRole("option", { name: /\/static/ })).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Proxy route"), {
      target: { value: option.getAttribute("value") },
    });
    expect(screen.getByLabelText("Pace PUT request bodies")).toBeChecked();
    fireEvent.click(screen.getByLabelText("Pace POST request bodies"));
    expect(screen.getByLabelText("Route read stall timeout (optional)")).toHaveValue("2m0s");
    fireEvent.change(screen.getByLabelText("Route maximum upload duration (optional, max 168h)"), {
      target: { value: "6h" },
    });
    fireEvent.change(screen.getByLabelText("Route read stall timeout (optional)"), {
      target: { value: "" },
    });
    fireEvent.click(screen.getByLabelText("Enable upload pacing"));
    fireEvent.change(screen.getByLabelText("Upload rate (bytes per second)"), {
      target: { value: "1048576" },
    });
    fireEvent.change(screen.getByLabelText("Upload burst (bytes)"), {
      target: { value: "1048576" },
    });
    fireEvent.change(screen.getByLabelText("Maximum upload duration (max 168h)"), {
      target: { value: "3h" },
    });
    fireEvent.change(screen.getByLabelText("Measured downlink (bits per second, optional)"), {
      target: { value: "100000000" },
    });
    expect(screen.getByText(/Suggested initial ceiling: 10000000 bytes\/s/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
    expect(mocks.runPatchBatch).toHaveBeenCalledWith(
      [
        {
          op: "upload_pacing_set",
          upload_pacing: {
            enabled: true,
            rate_bytes_per_second: 1048576,
            burst_bytes: 1048576,
            max_upload_duration: "3h",
          },
        },
        {
          op: "location_set_upload_pacing_methods",
          listen: ":443",
          server_names: ["example.test"],
          match_type: "prefix",
          path: "/upload",
          route_id: "upload-route",
          upload_pacing_methods: ["POST", "PUT"],
        },
        {
          op: "location_set_upload_pacing_timers",
          listen: ":443",
          server_names: ["example.test"],
          match_type: "prefix",
          path: "/upload",
          route_id: "upload-route",
          upload_pacing_timers: { read_stall_timeout: "", max_duration: "6h" },
        },
      ],
      "revision-1",
    );
  });

  it("clears route upload timer overrides before opting the route out", async () => {
    mocks.fetchRoutes.mockResolvedValue([
      {
        base_version: "revision-1",
        listen: ":443",
        locations: [
          {
            match: "/upload",
            type: "prefix",
            action: "proxy",
            upload_pacing_methods: ["PUT"],
            upload_max_duration: "6h0m0s",
          },
        ],
      },
    ]);
    const current = {
      base_version: "revision-1",
      upload_pacing: {
        enabled: true,
        rate_bytes_per_second: 1048576,
        burst_bytes: 1048576,
        admission_timeout: "250ms",
        read_stall_timeout: "1m0s",
        max_upload_duration: "1h0m0s",
      },
    };
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <TrafficControlEditor kind="upload_pacing" current={current} onClose={() => undefined} />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const option = await screen.findByRole("option", { name: /\/upload/ });
    fireEvent.change(screen.getByLabelText("Proxy route"), {
      target: { value: option.getAttribute("value") },
    });
    fireEvent.click(screen.getByLabelText("Pace PUT request bodies"));
    expect(
      screen.queryByLabelText("Route maximum upload duration (optional, max 168h)"),
    ).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
    const target = { listen: ":443", server_names: [], match_type: "prefix", path: "/upload" };
    expect(mocks.runPatchBatch).toHaveBeenCalledWith(
      [
        {
          op: "location_set_upload_pacing_timers",
          ...target,
          upload_pacing_timers: { max_duration: "" },
        },
        { op: "location_set_upload_pacing_methods", ...target, upload_pacing_methods: [] },
      ],
      "revision-1",
    );
  });

  it("preserves an unsaved POST route edit until switching is confirmed", async () => {
    mocks.fetchRoutes.mockResolvedValue([
      {
        base_version: "revision-1",
        listen: ":443",
        locations: [
          { match: "/first", type: "prefix", action: "proxy", download_pacing_post: false },
          { match: "/second", type: "prefix", action: "proxy", download_pacing_post: false },
        ],
      },
    ]);
    const current = {
      base_version: "revision-1",
      download_pacing: {
        enabled: true,
        available: true,
        rate_bytes_per_second: 262144,
        burst_bytes: 65536,
      },
    };
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const onClose = vi.fn();
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <TrafficControlEditor
            kind="download_pacing"
            current={current}
            onClose={onClose}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const first = await screen.findByRole("option", { name: /\/first/ });
    const second = screen.getByRole("option", { name: /\/second/ });
    const firstValue = first.getAttribute("value");
    const secondValue = second.getAttribute("value");
    const selector = screen.getByLabelText("POST response route");
    fireEvent.change(selector, { target: { value: firstValue } });
    fireEvent.click(screen.getByLabelText("Pace this route's POST responses"));

    fireEvent.change(selector, { target: { value: secondValue } });
    const dialog = screen.getByRole("dialog", { name: "Discard unsaved route edit?" });
    expect(within(dialog).getByText(/unsaved POST pacing edit/)).toBeVisible();
    fireEvent.keyDown(window, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "Discard unsaved route edit?" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "Edit download pacing" })).toBeVisible();
    expect(onClose).not.toHaveBeenCalled();
    expect(selector).toHaveValue(firstValue);
    expect(screen.getByLabelText("Pace this route's POST responses")).toBeChecked();
    expect(screen.getByRole("button", { name: "Review changes" })).toBeEnabled();

    fireEvent.change(selector, { target: { value: secondValue } });
    fireEvent.click(
      within(screen.getByRole("dialog", { name: "Discard unsaved route edit?" })).getByRole("button", {
        name: "Discard and switch",
      }),
    );
    expect(selector).toHaveValue(secondValue);
    expect(screen.getByLabelText("Pace this route's POST responses")).not.toBeChecked();
    expect(screen.getByRole("button", { name: "Review changes" })).toBeDisabled();
  });

  it("blocks a stale POST route edit instead of pairing it with a refreshed revision", async () => {
    const route = {
      base_version: "revision-1",
      listen: ":443",
      locations: [
        { match: "/export", type: "prefix", action: "proxy", download_pacing_post: false },
      ],
    };
    mocks.fetchRoutes.mockResolvedValue([route]);
    const current = {
      base_version: "revision-1",
      download_pacing: {
        enabled: true,
        available: true,
        rate_bytes_per_second: 262144,
        burst_bytes: 65536,
      },
    };
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <TrafficControlEditor
            kind="download_pacing"
            current={current}
            onClose={() => undefined}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const option = await screen.findByRole("option", { name: /\/export/ });
    fireEvent.change(screen.getByLabelText("POST response route"), {
      target: { value: option.getAttribute("value") },
    });
    fireEvent.click(screen.getByLabelText("Pace this route's POST responses"));
    act(() => {
      client.setQueryData(["routes"], [{ ...route, base_version: "revision-2" }]);
    });
    expect(await screen.findByText(/route revision changed/i)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Review changes" })).toBeDisabled();
    expect(mocks.runPatchBatch).not.toHaveBeenCalled();
  });

  it("requires matching revisions for a combined policy and POST route edit", async () => {
    mocks.fetchRoutes.mockResolvedValue([
      {
        base_version: "revision-2",
        listen: ":443",
        locations: [
          { match: "/export", type: "prefix", action: "proxy", download_pacing_post: false },
        ],
      },
    ]);
    const current = {
      base_version: "revision-1",
      download_pacing: {
        enabled: true,
        available: true,
        rate_bytes_per_second: 262144,
        burst_bytes: 65536,
      },
    };
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <TrafficControlEditor
            kind="download_pacing"
            current={current}
            onClose={() => undefined}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const option = await screen.findByRole("option", { name: /\/export/ });
    fireEvent.change(screen.getByLabelText("POST response route"), {
      target: { value: option.getAttribute("value") },
    });
    fireEvent.click(screen.getByLabelText("Pace this route's POST responses"));
    fireEvent.change(screen.getByLabelText("Shared rate (bytes per second)"), {
      target: { value: "524288" },
    });
    expect(screen.getByText(/policy and route revisions do not match/i)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Review changes" })).toBeDisabled();
    fireEvent.change(screen.getByLabelText("Shared rate (bytes per second)"), {
      target: { value: "262144" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
    expect(mocks.runPatchBatch).toHaveBeenCalledWith(
      [expect.objectContaining({ op: "location_set_download_pacing_post" })],
      "revision-2",
    );
  });

  it.each([
    { baseVersion: undefined, canWrite: true },
    { baseVersion: "revision-1", canWrite: false },
  ])(
    "blocks POST route edits without a revision or write permission (%s)",
    async ({ baseVersion, canWrite }) => {
      mocks.fetchRoutes.mockResolvedValue([
        {
          ...(baseVersion !== undefined ? { base_version: baseVersion } : {}),
          listen: ":443",
          locations: [
            { match: "/export", type: "prefix", action: "proxy", download_pacing_post: false },
          ],
        },
      ]);
      const current = {
        download_pacing: {
          enabled: true,
          available: true,
          rate_bytes_per_second: 262144,
          burst_bytes: 65536,
        },
      };
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      render(
        <PermissionContext.Provider
          value={{
            identity: null,
            isLoading: false,
            ready: true,
            has: (permission) => permission !== "config:write" || canWrite,
          }}
        >
          <QueryClientProvider client={client}>
            <MemoryRouter>
              <TrafficControlEditor
                kind="download_pacing"
                current={current}
                onClose={() => undefined}
              />
            </MemoryRouter>
          </QueryClientProvider>
        </PermissionContext.Provider>,
      );
      const option = await screen.findByRole("option", { name: /\/export/ });
      fireEvent.change(screen.getByLabelText("POST response route"), {
        target: { value: option.getAttribute("value") },
      });
      fireEvent.click(screen.getByLabelText("Pace this route's POST responses"));
      if (baseVersion === undefined) {
        expect(screen.getByText(/route revision is unavailable/i)).toBeInTheDocument();
      }
      expect(screen.getByRole("button", { name: "Review changes" })).toBeDisabled();
      expect(mocks.runPatchBatch).not.toHaveBeenCalled();
    },
  );

  it("renders cache tranche summary and edits tranche fields in TrafficControlEditor", async () => {
    const current = {
      cache: {
        enabled: true,
        memory_max_size: "64MiB",
        disk_path: "/var/cache/jul",
        disk_max_size: "1GiB",
        max_entry_size: "32MiB",
        default_ttl: "1m0s",
        stale_while_revalidate: "30s",
        stale_if_error: "5m0s",
        lock: false,
        lock_timeout: "5s",
        range_enabled: false,
        max_ranges: 1,
      },
    };
    mocks.fetchTrafficControls.mockResolvedValue(current);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, refetchInterval: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <TrafficControlsPanel />
          <TrafficControlEditor kind="cache" current={current} onClose={() => undefined} />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    expect(await screen.findByText("32MiB")).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText("Maximum entry size"), { target: { value: "64MiB" } });
    fireEvent.click(screen.getByLabelText("Enable cold-miss fill lock"));
    fireEvent.change(screen.getByLabelText("Fill-lock timeout"), { target: { value: "8s" } });
    fireEvent.click(screen.getByLabelText("Enable range-aware caching"));
    fireEvent.change(screen.getByLabelText("Maximum ranges"), { target: { value: "4" } });

    expect(screen.getByLabelText("Maximum entry size")).toHaveValue("64MiB");
    expect(screen.getByLabelText("Enable cold-miss fill lock")).toBeChecked();
    expect(screen.getByLabelText("Fill-lock timeout")).toHaveValue("8s");
    expect(screen.getByLabelText("Enable range-aware caching")).toBeChecked();
    expect(screen.getByLabelText("Maximum ranges")).toHaveValue(4);

    // Disabling fill lock and range caching clears their dependent fields.
    fireEvent.click(screen.getByLabelText("Enable cold-miss fill lock"));
    fireEvent.click(screen.getByLabelText("Enable range-aware caching"));
    expect(screen.getByLabelText("Enable cold-miss fill lock")).not.toBeChecked();
    expect(screen.getByLabelText("Fill-lock timeout")).toHaveValue("");
    expect(screen.getByLabelText("Enable range-aware caching")).not.toBeChecked();
    expect(screen.getByLabelText("Maximum ranges")).toHaveValue(0);

    // Fractional, negative, and over-limit max_ranges values show validation error and are not truncated.
    fireEvent.click(screen.getByLabelText("Enable range-aware caching"));
    for (const invalidVal of ["1.9", "-1", "17"]) {
      fireEvent.change(screen.getByLabelText("Maximum ranges"), { target: { value: invalidVal } });
      expect(
        screen.getByText(/Maximum ranges must be an integer between 0 and 16/),
      ).toBeInTheDocument();
    }
    fireEvent.change(screen.getByLabelText("Maximum ranges"), { target: { value: "2" } });
    expect(
      screen.queryByText(/Maximum ranges must be an integer between 0 and 16/),
    ).not.toBeInTheDocument();
  });
});
