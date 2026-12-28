/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import type { ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import { CertAlertBanner } from "@/app/Layout.tsx";
import { TLSPanel } from "@/features/tls/TLSPanel.tsx";

function Wrapper({ children }: { readonly children: ReactNode }) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return (
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>
  );
}

afterEach(() => vi.restoreAllMocks());

describe("certificate health identity", () => {
  it("identifies a missing live certificate on the TLS page", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((url: string) =>
        Promise.resolve({
          ok: true,
          json: () =>
            Promise.resolve(
              url.includes("/mtls")
                ? { servers: [] }
                : [
                    {
                      listen: "0.0.0.0:8446",
                      server_names: ["example.com"],
                      source: "acme",
                      state: "pending",
                    },
                  ],
            ),
        }),
      ),
    );

    render(<TLSPanel />, { wrapper: Wrapper });

    const alert = await screen.findByRole("alert", {
      name: "Certificates with no live data",
    });
    expect(alert).toHaveTextContent("example.com (0.0.0.0:8446)");
    expect(screen.getAllByText("No live data").length).toBeGreaterThan(0);
  });

  it("identifies the affected certificate in the global alert", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue({
        ok: true,
        json: () =>
          Promise.resolve([
            {
              listen: "0.0.0.0:8446",
              server_names: ["example.com"],
              source: "acme",
            },
          ]),
      }),
    );

    render(
      <CertAlertBanner
        certRisk={{
          count: 1,
          expired: 0,
          expiring_soon: 0,
          errors: 1,
        }}
      />,
      { wrapper: Wrapper },
    );

    await waitFor(() => {
      expect(screen.getByRole("alert")).toHaveTextContent(
        "1 certificate with no live data: example.com (0.0.0.0:8446)",
      );
    });
  });

  it("refreshes certificate names when the risk summary changes", async () => {
    const fetch = vi.fn().mockImplementation(() => {
      const response =
        fetch.mock.calls.length === 1
          ? [
              {
                listen: ":443",
                server_names: ["old.test"],
                source: "acme",
                not_after: "2026-01-01",
                days_left: -1,
              },
            ]
          : [
              {
                listen: ":443",
                server_names: ["new.test"],
                source: "acme",
                not_after: "2026-01-01",
                days_left: -1,
              },
              {
                listen: ":8443",
                server_names: ["second.test"],
                source: "file",
                not_after: "2026-01-01",
                days_left: -1,
              },
            ];
      return Promise.resolve({ ok: true, json: () => Promise.resolve(response) });
    });
    vi.stubGlobal("fetch", fetch);
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <CertAlertBanner certRisk={{ count: 1, expired: 1, expiring_soon: 0, errors: 0 }} />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    await waitFor(() => {
      expect(screen.getByRole("alert")).toHaveTextContent("old.test (:443)");
    });

    view.rerender(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <CertAlertBanner certRisk={{ count: 2, expired: 2, expiring_soon: 0, errors: 0 }} />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    await waitFor(() => {
      expect(screen.getByRole("alert")).toHaveTextContent("new.test (:443), second.test (:8443)");
    });
  });
});
