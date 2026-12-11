/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import { PermissionContext, type PermissionState } from "@/auth/usePermission.ts";
import { AskJulPanel } from "@/features/help/AskJulPanel.tsx";
import { citationProvenance, fitConversation } from "@/features/help/askJulConversation.ts";

const build = {
  product: "Jul.IA",
  version: "v2.5.0",
  commit: "a".repeat(40),
  dirty: false,
  os: "linux",
  arch: "amd64",
  manifest_digest: "b".repeat(64),
  capabilities: { ask_jul: true, importer: false },
};

const overview = {
  build,
  manifest_digest: build.manifest_digest,
  topics: 270,
  provider: {
    state: "enabled",
    destination: "https://api.example.test/v1/chat/completions",
    model: "test-model",
    credential_owner: "deployment-admin",
  },
  starters: [{ id: "first-proxy", text: "How do I start a first reverse proxy?" }],
  limits: {
    question_bytes: 2048,
    context_turns: 3,
    carried_answer_bytes: 600,
    context_bytes: 4096,
    carried_topics: 6,
    preview_seconds: 120,
    deadline_seconds: 15,
  },
};

function providerQuestion() {
  return {
    question: "Why does my request match this route?",
    conversation: [],
    build,
    sources: [
      {
        topic_id: "route-selection",
        source: "docs/core-http.md",
        anchor: "location-selection",
        digest: "c".repeat(64),
        content: "Route selection is evaluated in a fixed order.",
      },
    ],
  };
}

const preview = {
  token: "preview-token",
  expires_at: "2026-12-11T12:02:00Z",
  question_id: "",
  destination: overview.provider.destination,
  model: overview.provider.model,
  credential_owner: "deployment-admin",
  question: "Why does my request match this route?",
  conversation: [],
  carried_topic_ids: ["route-selection"],
  payload: {
    model: overview.provider.model,
    messages: [
      { role: "system", content: "fixed" },
      { role: "user", content: JSON.stringify(providerQuestion()) },
    ],
    stream: false,
    max_tokens: 1024,
  },
  request_bytes: 512,
  sources: [
    {
      topic_id: "route-selection",
      heading: "Location selection",
      source: "docs/core-http.md",
      anchor: "location-selection",
      source_digest: "c".repeat(64),
      source_commit: build.commit,
      source_pinned: true,
      release: build.version,
      verified_release: false,
    },
  ],
  build,
  manifest_digest: build.manifest_digest,
};

const answer = {
  status: "available",
  question: "Why does my request match this route?",
  build,
  manifest_digest: build.manifest_digest,
  answer: "Exact matches are checked before prefix matches.",
  citations: preview.sources,
  native_help: [{ command: "jul help", source: "docs/cli.md" }],
  provider_egress: "sent",
};

function response(data: unknown, status = 200): Response {
  return new Response(JSON.stringify(data), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function pathFromInput(input: RequestInfo | URL): string {
  const value = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
  return new URL(value, "http://console.test").pathname;
}

function requestBody(body: BodyInit | null | undefined): string {
  if (typeof body !== "string") throw new Error("expected a JSON request body");
  return body;
}

function renderPanel(state?: unknown, permission?: PermissionState) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const defaultPermission: PermissionState = {
    identity: null,
    isLoading: false,
    ready: false,
    has: () => true,
  };
  return render(
    <QueryClientProvider client={queryClient}>
      <PermissionContext.Provider value={permission ?? defaultPermission}>
        <MemoryRouter initialEntries={[{ pathname: "/help", state }]}>
          <AskJulPanel />
        </MemoryRouter>
      </PermissionContext.Provider>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("Ask Jul Help", () => {
  it("keeps the ordinary Help path and performs no request without ask:use", () => {
    const fetch = vi.fn();
    vi.stubGlobal("fetch", fetch);
    renderPanel(undefined, {
      identity: {
        principal: "operator",
        role: "viewer",
        token_id: "",
        permissions: [],
        legacy: false,
      },
      isLoading: false,
      ready: true,
      has: () => false,
    });

    expect(screen.getByText(/requires an explicit/)).toBeInTheDocument();
    expect(screen.getByText(/direct workflows remain available/)).toBeInTheDocument();
    expect(fetch).not.toHaveBeenCalled();
  });

  it("reports expired, denied and unavailable Ask Jul endpoints", async () => {
    const cases = [
      [401, "Your Console session expired. Sign in again to continue."],
      [403, "Ask Jul requires an explicit ask:use permission."],
      [503, "Ask Jul is unavailable in this build or its help runtime could not start."],
    ] as const;
    for (const [status, message] of cases) {
      vi.stubGlobal(
        "fetch",
        vi.fn(() => Promise.resolve(response({ error: "request_failed" }, status))),
      );
      const { unmount } = renderPanel();
      expect(await screen.findByText(message)).toBeInTheDocument();
      unmount();
      vi.unstubAllGlobals();
    }
  });

  it("reviews the exact approved question, topic context, build and excerpts before sending", async () => {
    const calls: { path: string; init?: RequestInit }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        calls.push(init === undefined ? { path } : { path, init });
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          return Promise.resolve(response({ preview, result: answer }));
        }
        if (path === "/api/ask-jul/confirm") return Promise.resolve(response(answer));
        return Promise.resolve(response({ error: "not_found" }, 404));
      }),
    );

    renderPanel({ askJulTopic: "route-selection", routePath: "/private/path" });
    const question = await screen.findByLabelText("Your question");
    fireEvent.change(question, { target: { value: "Why does my request match this route?" } });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));

    expect(
      await screen.findByRole("heading", { name: "Review before sending" }),
    ).toBeInTheDocument();
    expect(screen.getByText("https://api.example.test/v1/chat/completions")).toBeInTheDocument();
    expect(screen.getByText(/Location selection/)).toBeInTheDocument();
    expect(screen.getByText(/Exact question/)).toBeInTheDocument();
    fireEvent.click(screen.getByText("Build facts sent with request"));
    expect(screen.getByText("Build facts sent with request").closest("details")).toHaveTextContent(
      build.manifest_digest,
    );
    expect(screen.getByText("Build facts sent with request").closest("details")).toHaveTextContent(
      "importer: not included",
    );
    fireEvent.click(screen.getByText("Compiled capabilities"));
    expect(screen.getAllByText("ask_jul: included")).toHaveLength(2);
    expect(screen.getAllByText("importer: not included")).toHaveLength(2);
    expect(calls.some((call) => call.path === "/api/ask-jul/confirm")).toBe(false);

    const prepareCall = calls.find((call) => call.path === "/api/ask-jul/prepare");
    expect(prepareCall?.init?.body).toBeDefined();
    const body = JSON.parse(requestBody(prepareCall?.init?.body)) as {
      question: string;
      context: { topic_ids: string[] };
    };
    expect(body.question).toBe("Why does my request match this route?");
    expect(body.context.topic_ids).toEqual(["route-selection"]);
    expect(JSON.stringify(body)).not.toContain("/private/path");

    fireEvent.click(screen.getByRole("button", { name: "Send to provider" }));
    expect(
      await screen.findByText("Exact matches are checked before prefix matches."),
    ).toBeInTheDocument();
    expect(screen.getByText("sent", { selector: "code" }).parentElement).toHaveTextContent(
      "Provider egress: sent",
    );
    expect(
      screen.getByRole("link", { name: "docs/core-http.md#location-selection" }),
    ).toHaveAttribute(
      "href",
      `https://github.com/victornife/jul/blob/${build.commit}/docs/core-http.md#location-selection`,
    );
    expect(calls.some((call) => call.path === "/api/ask-jul/confirm")).toBe(true);
    expect(calls.every((call) => call.path.startsWith("/api/ask-jul"))).toBe(true);
  });

  it("cancels the prepared request without sending and keeps the ordinary Help fallback", async () => {
    const confirm = vi.fn((_input: RequestInfo | URL, _init?: RequestInit) =>
      Promise.resolve(response({ ...answer, status: "cancelled", provider_egress: "not_sent" })),
    );
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          return Promise.resolve(response({ preview, result: answer }));
        }
        if (path === "/api/ask-jul/confirm") return confirm(input, init);
        return Promise.resolve(response({ error: "not_found" }, 404));
      }),
    );

    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "Why does my request match this route?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await screen.findByRole("heading", { name: "Review before sending" });
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));

    await waitFor(() => {
      expect(confirm).toHaveBeenCalled();
    });
    expect(confirm).toHaveBeenCalledWith(
      expect.anything(),
      expect.objectContaining({
        body: JSON.stringify({ token: "preview-token", confirmed: false }),
      }),
    );
    expect(await screen.findByRole("status")).toHaveTextContent(
      "Cancelled. No provider request was sent. Jul withdrew the earlier review",
    );
  });

  it("reports when Jul does not confirm a withdrawal and keeps Send removed", async () => {
    const confirms: { token: string; confirmed: boolean }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          return Promise.resolve(response({ preview, result: answer }));
        }
        if (path === "/api/ask-jul/confirm") {
          confirms.push(JSON.parse(requestBody(init?.body)) as (typeof confirms)[number]);
          return Promise.resolve(response({ error: "unavailable" }, 503));
        }
        return Promise.resolve(response({ error: "not_found" }, 404));
      }),
    );

    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "Why does my request match this route?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await screen.findByRole("heading", { name: "Review before sending" });
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));

    // Send is gone at once, before Jul answers.
    expect(screen.queryByRole("button", { name: "Send to provider" })).toBeNull();
    expect(screen.getByRole("status")).toHaveTextContent("asking Jul to withdraw it");
    await waitFor(() => {
      expect(screen.getByRole("status")).toHaveTextContent("Jul did not confirm the withdrawal");
    });
    expect(screen.getByRole("status")).not.toHaveTextContent("Jul withdrew");
    expect(confirms).toEqual([
      { token: "preview-token", confirmed: false },
      { token: "preview-token", confirmed: false },
    ]);
    expect(screen.queryByRole("button", { name: "Send to provider" })).toBeNull();
  });

  it("withdraws an open review when the operator navigates away", async () => {
    const confirms: { body: { token: string; confirmed: boolean }; keepalive?: boolean }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          return Promise.resolve(response({ preview, result: answer }));
        }
        if (path === "/api/ask-jul/confirm") {
          confirms.push({
            body: JSON.parse(requestBody(init?.body)) as { token: string; confirmed: boolean },
            ...(init?.keepalive !== undefined ? { keepalive: init.keepalive } : {}),
          });
          return Promise.resolve(response({ ...answer, provider_egress: "not_sent" }));
        }
        return Promise.resolve(response({ error: "not_found" }, 404));
      }),
    );

    const view = renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "Why does my request match this route?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await screen.findByRole("heading", { name: "Review before sending" });
    view.unmount();

    await waitFor(() => {
      expect(confirms).toEqual([
        { body: { token: "preview-token", confirmed: false }, keepalive: true },
      ]);
    });
  });

  for (const withdrawal of ["acknowledged", "unconfirmed"] as const) {
    it(`clears a ${withdrawal} review when restored from browser history`, async () => {
      const confirmations: { body: { token: string; confirmed: boolean }; keepalive?: boolean }[] =
        [];
      let preparations = 0;
      vi.stubGlobal(
        "fetch",
        vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
          const path = pathFromInput(input);
          if (path === "/api/ask-jul") return Promise.resolve(response(overview));
          if (path === "/api/ask-jul/prepare") {
            preparations += 1;
            return Promise.resolve(response({ preview, result: answer }));
          }
          if (path === "/api/ask-jul/confirm") {
            confirmations.push({
              body: JSON.parse(requestBody(init?.body)) as { token: string; confirmed: boolean },
              ...(init?.keepalive !== undefined ? { keepalive: init.keepalive } : {}),
            });
            return Promise.resolve(
              withdrawal === "acknowledged"
                ? response({ ...answer, provider_egress: "not_sent" })
                : response({ error: "unavailable" }, 503),
            );
          }
          return Promise.resolve(response({ error: "not_found" }, 404));
        }),
      );

      renderPanel();
      fireEvent.change(await screen.findByLabelText("Your question"), {
        target: { value: "Why does my request match this route?" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
      await screen.findByRole("heading", { name: "Review before sending" });

      fireEvent(window, new Event("pagehide"));
      expect(screen.queryByRole("button", { name: "Send to provider" })).toBeNull();
      await waitFor(() => {
        expect(confirmations).toEqual(
          Array.from({ length: withdrawal === "acknowledged" ? 1 : 2 }, () => ({
            body: { token: "preview-token", confirmed: false },
            keepalive: true,
          })),
        );
      });
      const pageshow = new Event("pageshow");
      Object.defineProperty(pageshow, "persisted", { value: true });
      fireEvent(window, pageshow);

      expect(screen.queryByRole("heading", { name: "Review before sending" })).toBeNull();
      expect(screen.getByRole("status")).toHaveTextContent("Any earlier review was cleared");
      fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
      await screen.findByRole("heading", { name: "Review before sending" });
      expect(preparations).toBe(2);
    });
  }

  it("explains disabled provider state and still shows local guidance", async () => {
    const disabled = {
      ...overview,
      provider: { state: "not_configured", credential_owner: "deployment-admin" },
    };
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(disabled));
        return Promise.resolve(
          response({
            result: {
              ...answer,
              status: "disabled",
              reason: "feature_disabled",
              provider_egress: "not_sent",
              guidance: [
                {
                  topic_id: "first-proxy",
                  heading: "Proxy to a backend",
                  source: "docs/getting-started.md",
                  anchor: "proxy-to-a-backend",
                  excerpt: "Run Jul with --proxy.",
                },
              ],
              citations: [],
            },
          }),
        );
      }),
    );

    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "How do I start a first proxy?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    expect(await screen.findByText("disabled")).toBeInTheDocument();
    expect(screen.getByText("Run Jul with --proxy.")).toBeInTheDocument();
    expect(screen.getByText("not sent", { selector: "code" }).parentElement).toHaveTextContent(
      "Provider egress: not sent",
    );
  });

  it("fails closed when the prepared provider payload is malformed", async () => {
    const invalidPreview = {
      ...preview,
      payload: {
        ...preview.payload,
        messages: [{ role: "user", content: "not JSON" }],
      },
    };
    const confirmPaths: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          return Promise.resolve(response({ preview: invalidPreview, result: answer }));
        }
        confirmPaths.push(path);
        return Promise.resolve(response(answer));
      }),
    );

    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "Why does my request match this route?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await screen.findByRole("heading", { name: "Review before sending" });

    expect(screen.getByRole("alert")).toHaveTextContent(
      "Jul could not validate the exact outgoing request. It will not be sent.",
    );
    expect(screen.getByRole("button", { name: "Send to provider" })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Send to provider" }));
    expect(confirmPaths).toEqual([]);
  });

  it("fails closed when review metadata does not match the provider payload", async () => {
    const mismatchedPreview = {
      ...preview,
      payload: {
        ...preview.payload,
        messages: [
          preview.payload.messages[0],
          {
            role: "user",
            content: JSON.stringify({ ...providerQuestion(), question: "Different question" }),
          },
        ],
      },
    };
    const calls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        calls.push(path);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          return Promise.resolve(response({ preview: mismatchedPreview, result: answer }));
        }
        return Promise.resolve(response(answer));
      }),
    );

    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "Why does my request match this route?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await screen.findByRole("heading", { name: "Review before sending" });

    expect(screen.getByRole("alert")).toHaveTextContent(
      "Jul could not validate the exact outgoing request. It will not be sent.",
    );
    expect(screen.getByRole("button", { name: "Send to provider" })).toBeDisabled();
    expect(calls).toEqual(["/api/ask-jul", "/api/ask-jul/prepare"]);
  });

  it("validates empty and oversized questions before preparing", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        throw new Error(`unexpected API call: ${path}`);
      }),
    );
    renderPanel();

    fireEvent.click(await screen.findByRole("button", { name: "Prepare answer" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Enter a question or choose a suggested question.",
    );
    fireEvent.change(screen.getByLabelText("Your question"), {
      target: { value: "x".repeat(overview.limits.question_bytes + 1) },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      `Keep the question under ${String(overview.limits.question_bytes)} bytes.`,
    );
  });

  it("cancels a pending source preparation without attempting provider confirmation", async () => {
    let aborted = false;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path !== "/api/ask-jul/prepare") throw new Error(`unexpected API call: ${path}`);
        return new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener(
            "abort",
            () => {
              aborted = true;
              reject(new DOMException("Aborted", "AbortError"));
            },
            { once: true },
          );
        });
      }),
    );
    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "How do I validate a configuration?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    fireEvent.click(await screen.findByRole("button", { name: "Cancel request" }));

    expect(
      await screen.findByText("Preparation cancelled; no provider request was sent."),
    ).toBeInTheDocument();
    expect(aborted).toBe(true);
  });

  it("discards and withdraws a preparation that completes after browser Back", async () => {
    let resolvePreparation: ((value: Response) => void) | undefined;
    let preparationSignal: AbortSignal | undefined;
    const confirmations: { token: string; confirmed: boolean }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          preparationSignal = init?.signal ?? undefined;
          return new Promise<Response>((resolve) => {
            resolvePreparation = resolve;
          });
        }
        if (path === "/api/ask-jul/confirm") {
          confirmations.push(
            JSON.parse(requestBody(init?.body)) as { token: string; confirmed: boolean },
          );
          return Promise.resolve(response({ ...answer, provider_egress: "not_sent" }));
        }
        return Promise.resolve(response({ error: "not_found" }, 404));
      }),
    );

    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "How do I validate a configuration?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await screen.findByRole("button", { name: "Cancel request" });

    fireEvent(window, new Event("pagehide"));
    expect(preparationSignal?.aborted).toBe(true);
    const pageshow = new Event("pageshow");
    Object.defineProperty(pageshow, "persisted", { value: true });
    fireEvent(window, pageshow);

    resolvePreparation?.(response({ preview, result: answer }));
    await waitFor(() => {
      expect(confirmations).toEqual([{ token: "preview-token", confirmed: false }]);
    });
    expect(screen.queryByRole("heading", { name: "Review before sending" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Send to provider" })).toBeNull();
  });

  for (const outcome of ["success", "failure"] as const) {
    it(`keeps a newer review when an earlier confirmation returns ${outcome}`, async () => {
      const nextQuestion = "How do I validate a configuration?";
      const nextProviderQuestion = { ...providerQuestion(), question: nextQuestion };
      const nextPreview = {
        ...preview,
        token: "next-preview-token",
        question: nextQuestion,
        payload: {
          ...preview.payload,
          messages: [
            preview.payload.messages[0],
            { ...preview.payload.messages[1], content: JSON.stringify(nextProviderQuestion) },
          ],
        },
      };
      const nextAnswer = {
        ...answer,
        question: nextQuestion,
        answer: "Configuration validation uses jul check.",
      };
      let preparations = 0;
      let completeOldConfirmation: (() => void) | undefined;
      vi.stubGlobal(
        "fetch",
        vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
          const path = pathFromInput(input);
          if (path === "/api/ask-jul") return Promise.resolve(response(overview));
          if (path === "/api/ask-jul/prepare") {
            preparations += 1;
            return Promise.resolve(
              preparations === 1
                ? response({ preview: { ...preview, token: "old-preview-token" }, result: answer })
                : response({ preview: nextPreview, result: nextAnswer }),
            );
          }
          if (path === "/api/ask-jul/confirm") {
            const body = JSON.parse(requestBody(init?.body)) as {
              token: string;
              confirmed: boolean;
            };
            if (!body.confirmed) {
              return Promise.resolve(response({ ...answer, provider_egress: "not_sent" }));
            }
            return new Promise<Response>((resolve, reject) => {
              completeOldConfirmation = () => {
                if (outcome === "success") resolve(response(answer));
                else reject(new Error("stale confirmation failed"));
              };
            });
          }
          return Promise.resolve(response({ error: "not_found" }, 404));
        }),
      );

      renderPanel();
      fireEvent.change(await screen.findByLabelText("Your question"), {
        target: { value: "Why does my request match this route?" },
      });
      fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
      await screen.findByRole("heading", { name: "Review before sending" });
      fireEvent.click(screen.getByRole("button", { name: "Send to provider" }));
      await waitFor(() => {
        expect(completeOldConfirmation).toBeDefined();
      });

      fireEvent(window, new Event("pagehide"));
      const pageshow = new Event("pageshow");
      Object.defineProperty(pageshow, "persisted", { value: true });
      fireEvent(window, pageshow);
      fireEvent.change(screen.getByLabelText("Your question"), {
        target: { value: nextQuestion },
      });
      fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));

      await screen.findByRole("heading", { name: "Review before sending" });
      expect(preparations).toBe(2);
      expect(screen.getByLabelText("Your question")).toHaveValue(nextQuestion);
      expect(screen.getByRole("button", { name: "Send to provider" })).toBeEnabled();
      await act(async () => {
        completeOldConfirmation?.();
        await new Promise((resolve) => setTimeout(resolve, 0));
      });

      expect(screen.getByRole("heading", { name: "Review before sending" })).toBeInTheDocument();
      expect(screen.getByLabelText("Your question")).toHaveValue(nextQuestion);
      expect(screen.getByRole("button", { name: "Send to provider" })).toBeEnabled();
      expect(screen.queryByText(answer.answer)).toBeNull();
      expect(screen.queryByRole("alert")).toBeNull();
    });
  }

  it("shows a clear fallback when the binary has no Ask Jul endpoint", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(() => Promise.resolve(response({ error: "not_found" }, 404))),
    );
    renderPanel();

    expect(
      await screen.findByText(
        "Ask Jul is not included in this build. Use the local Help links below.",
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "the CLI reference" })).toHaveAttribute(
      "href",
      "https://github.com/victornife/jul/blob/main/docs/cli.md",
    );
  });

  it("explains an unsupported build capability without contacting a provider", async () => {
    const calls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        calls.push(path);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        return Promise.resolve(
          response({
            result: {
              ...answer,
              status: "unsupported",
              reason: "required_capability_not_compiled",
              missing_capabilities: ["importer"],
              suggestions: [{ id: "first-proxy", text: "Try the first proxy guide" }],
              provider_egress: "not_sent",
            },
          }),
        );
      }),
    );
    renderPanel();
    fireEvent.click(
      await screen.findByRole("button", { name: "How do I start a first reverse proxy?" }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));

    expect(await screen.findByText("unsupported")).toBeInTheDocument();
    expect(screen.getByText("This build does not include: importer.")).toBeInTheDocument();
    expect(calls).toEqual(["/api/ask-jul", "/api/ask-jul/prepare"]);
    fireEvent.click(screen.getByRole("button", { name: "Try the first proxy guide" }));
    expect(screen.getByLabelText("Your question")).toHaveValue("Try the first proxy guide");
  });

  it("clears preview and answer state when provider confirmation fails", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          return Promise.resolve(response({ preview, result: answer }));
        }
        return Promise.resolve(response({ error: "provider unavailable" }, 500));
      }),
    );
    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "Why does my request match this route?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await screen.findByRole("heading", { name: "Review before sending" });
    fireEvent.click(screen.getByRole("button", { name: "Send to provider" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Ask Jul request failed (500). Your normal Console workflows are unaffected.",
    );
    expect(screen.queryByRole("heading", { name: "Review before sending" })).toBeNull();
    expect(screen.queryByText("Exact matches are checked before prefix matches.")).toBeNull();
  });

  it("renders invalid citation paths as text rather than an unsafe source link", async () => {
    const unsafeAnswer = {
      ...answer,
      citations: [
        {
          ...preview.sources[0],
          source: "docs/../../private.md",
        },
      ],
    };
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          return Promise.resolve(response({ preview, result: answer }));
        }
        return Promise.resolve(response(unsafeAnswer));
      }),
    );
    renderPanel();
    fireEvent.change(await screen.findByLabelText("Your question"), {
      target: { value: "Why does my request match this route?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await screen.findByRole("heading", { name: "Review before sending" });
    fireEvent.click(screen.getByRole("button", { name: "Send to provider" }));

    expect(
      await screen.findByText("Exact matches are checked before prefix matches."),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole("link", { name: "docs/../../private.md#location-selection" }),
    ).toBeNull();
    expect(screen.getByText(/docs\/\.\.\/\.\.\/private\.md/)).toBeInTheDocument();
  });

  it("keeps follow-up context editable and sends only the edited bounded turn", async () => {
    const prepareBodies: Record<string, unknown>[] = [];
    let prepareCount = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          prepareBodies.push(JSON.parse(requestBody(init?.body)) as Record<string, unknown>);
          prepareCount += 1;
          return Promise.resolve(
            response({
              result: {
                ...answer,
                status: "clarification",
                answer: "Which first-proxy detail should we clarify?",
                carry_forward: {
                  question: "How do I start a first proxy?",
                  answer: "Use jul run --proxy.",
                  topic_ids: ["first-proxy"],
                },
              },
            }),
          );
        }
        return Promise.resolve(response(answer));
      }),
    );

    renderPanel();
    const question = await screen.findByLabelText("Your question");
    fireEvent.change(question, { target: { value: "How do I start a first proxy?" } });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    fireEvent.change(await screen.findByLabelText("Prior question 1"), {
      target: { value: "Edited previous question" },
    });
    fireEvent.change(screen.getByLabelText("Carried answer 1"), {
      target: { value: "Edited safe excerpt" },
    });
    fireEvent.change(screen.getByLabelText("Your question"), {
      target: { value: "What about the backend target?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));

    await waitFor(() => {
      expect(prepareCount).toBe(2);
    });
    expect(prepareBodies[1]).toMatchObject({
      question: "What about the backend target?",
      context: {
        turns: [
          {
            question: "Edited previous question",
            answer: "Edited safe excerpt",
            topic_ids: ["first-proxy"],
          },
        ],
      },
    });
    fireEvent.click(screen.getByRole("button", { name: "New conversation" }));
    expect(screen.queryByLabelText("Prior question 1")).toBeNull();
  });
});

const firstProxyCarry = {
  question: "How do I start and validate a first reverse proxy?",
  answer: "Local guidance: Proxy to a backend; `jul check`",
  topic_ids: ["first-proxy", "cli-check"],
};

function localAnswer(extra: Record<string, unknown> = {}) {
  return {
    ...answer,
    status: "disabled",
    reason: "feature_disabled",
    provider_egress: "not_sent",
    answer: undefined,
    guidance: [
      {
        topic_id: "first-proxy",
        heading: "Proxy to a backend",
        source: "docs/getting-started.md",
        anchor: "proxy-to-a-backend",
        excerpt: "Run Jul with --proxy, then validate with jul check.",
      },
    ],
    citations: [],
    carry_forward: firstProxyCarry,
    ...extra,
  };
}

function previewFor(token: string, questionText: string, conversation: object[] = []) {
  const payload = { ...providerQuestion(), question: questionText, conversation };
  return {
    ...preview,
    token,
    question: questionText,
    conversation,
    payload: {
      ...preview.payload,
      messages: [preview.payload.messages[0], { role: "user", content: JSON.stringify(payload) }],
    },
  };
}

async function askFirstQuestion(text: string) {
  fireEvent.change(await screen.findByLabelText("Your question"), { target: { value: text } });
  fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
}

describe("Ask Jul conversations", () => {
  it("asks a follow-up with the generated carry-forward and no manual editing", async () => {
    const bodies: { question?: string; context?: { turns?: unknown[] } }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        bodies.push(JSON.parse(requestBody(init?.body)) as (typeof bodies)[number]);
        return Promise.resolve(
          response({
            result: localAnswer({
              carry_forward: {
                ...firstProxyCarry,
                question: bodies.at(-1)?.question ?? "",
              },
            }),
          }),
        );
      }),
    );
    renderPanel();
    await askFirstQuestion(firstProxyCarry.question);
    expect(await screen.findByLabelText("Prior question 1")).toHaveValue(firstProxyCarry.question);
    fireEvent.change(screen.getByLabelText("Your question"), {
      target: { value: "How do I validate that?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await waitFor(() => {
      expect(bodies).toHaveLength(2);
    });
    expect(bodies[1]).toEqual({
      question: "How do I validate that?",
      context: { turns: [firstProxyCarry], topic_ids: [] },
    });
    expect(await screen.findByLabelText("Prior question 2")).toHaveValue("How do I validate that?");
  });

  it("keeps focus while typing in a carried question and previews the edited text", async () => {
    const bodies: { context?: { turns?: { question: string }[] } }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        const body = JSON.parse(requestBody(init?.body)) as (typeof bodies)[number];
        bodies.push(body);
        if (bodies.length === 1) return Promise.resolve(response({ result: localAnswer() }));
        const carried = (body.context?.turns ?? []).map((turn) => ({ question: turn.question }));
        return Promise.resolve(
          response({
            preview: previewFor("p2", "How do I validate that?", carried),
            result: answer,
          }),
        );
      }),
    );
    renderPanel();
    await askFirstQuestion(firstProxyCarry.question);
    const editor = await screen.findByLabelText("Prior question 1");
    editor.focus();
    let typed = "";
    for (const character of "First proxy") {
      typed += character;
      fireEvent.change(document.activeElement as HTMLTextAreaElement, {
        target: { value: typed },
      });
      expect(document.activeElement).toBe(editor);
      expect(editor.isConnected).toBe(true);
    }
    expect(editor).toHaveValue("First proxy");
    fireEvent.change(screen.getByLabelText("Your question"), {
      target: { value: "How do I validate that?" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await screen.findByRole("heading", { name: "Review before sending" });
    expect(bodies[1]?.context?.turns?.[0]?.question).toBe("First proxy");
    expect(screen.getByRole("heading", { name: "Carried turn 1" }).parentElement).toHaveTextContent(
      "First proxy",
    );
  });

  it("withdraws a reviewed request when context changes and never resurrects it", async () => {
    const confirms: { token: string; confirmed: boolean }[] = [];
    let prepares = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/confirm") {
          confirms.push(JSON.parse(requestBody(init?.body)) as (typeof confirms)[number]);
          return Promise.resolve(
            response({ ...answer, status: "cancelled", provider_egress: "not_sent" }),
          );
        }
        prepares += 1;
        if (prepares === 1) return Promise.resolve(response({ result: localAnswer() }));
        return Promise.resolve(
          response({
            preview: previewFor(`token-${String(prepares)}`, "Follow-up"),
            result: answer,
          }),
        );
      }),
    );
    renderPanel({ askJulTopic: "route-selection" });
    await askFirstQuestion(firstProxyCarry.question);
    await screen.findByLabelText("Prior question 1");

    for (const [index, change] of [
      () => {
        fireEvent.change(screen.getByLabelText("Carried answer 1"), {
          target: { value: "Edited after review" },
        });
      },
      () => {
        fireEvent.click(
          screen.getByRole("button", { name: "Remove topic route-selection from context" }),
        );
      },
      () => {
        fireEvent.click(screen.getByRole("button", { name: "Clear context" }));
      },
    ].entries()) {
      fireEvent.change(screen.getByLabelText("Your question"), { target: { value: "Follow-up" } });
      fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
      await screen.findByRole("heading", { name: "Review before sending" });
      change();
      expect(screen.queryByRole("heading", { name: "Review before sending" })).toBeNull();
      expect(screen.queryByRole("button", { name: "Send to provider" })).toBeNull();
      expect(screen.getByRole("status")).toHaveTextContent("dismissed here and cannot be sent");
      await waitFor(() => {
        expect(confirms).toHaveLength(index + 1);
      });
      await waitFor(() => {
        expect(screen.getByRole("status")).toHaveTextContent("Jul withdrew the earlier review");
      });
      expect(confirms[index]).toEqual({ token: `token-${String(index + 2)}`, confirmed: false });
    }
    expect(confirms.every((call) => !call.confirmed)).toBe(true);
  });

  it("discards a preparation that finishes after the context was edited", async () => {
    let releasePrepare: (() => void) | undefined;
    const confirms: { token: string; confirmed: boolean }[] = [];
    let prepares = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/confirm") {
          confirms.push(JSON.parse(requestBody(init?.body)) as (typeof confirms)[number]);
          return Promise.resolve(response({ ...answer, provider_egress: "not_sent" }));
        }
        prepares += 1;
        if (prepares === 1) return Promise.resolve(response({ result: localAnswer() }));
        return new Promise<Response>((resolve) => {
          releasePrepare = () => {
            resolve(response({ preview: previewFor("stale", "Follow-up"), result: answer }));
          };
        });
      }),
    );
    renderPanel({ askJulTopic: "route-selection" });
    await askFirstQuestion(firstProxyCarry.question);
    await screen.findByLabelText("Prior question 1");
    fireEvent.change(screen.getByLabelText("Your question"), { target: { value: "Follow-up" } });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    await waitFor(() => {
      expect(releasePrepare).toBeDefined();
    });
    // Starting over abandons the preparation; a late response must not become reviewable.
    fireEvent.click(screen.getByRole("button", { name: "New conversation" }));
    releasePrepare?.();
    expect(await screen.findByText(/that preparation was discarded/)).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Review before sending" })).toBeNull();
    await waitFor(() => {
      expect(confirms).toEqual([{ token: "stale", confirmed: false }]);
    });
  });

  it("cancels an in-flight provider send, reports unknown egress and keeps the conversation", async () => {
    let prepares = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        if (path === "/api/ask-jul/prepare") {
          prepares += 1;
          if (prepares === 1) return Promise.resolve(response({ result: localAnswer() }));
          return Promise.resolve(
            response({ preview: previewFor("send", "Follow-up"), result: answer }),
          );
        }
        return new Promise<Response>((_resolve, reject) => {
          init?.signal?.addEventListener(
            "abort",
            () => {
              reject(new DOMException("Aborted", "AbortError"));
            },
            { once: true },
          );
        });
      }),
    );
    renderPanel();
    await askFirstQuestion(firstProxyCarry.question);
    await screen.findByLabelText("Prior question 1");
    fireEvent.change(screen.getByLabelText("Your question"), { target: { value: "Follow-up" } });
    fireEvent.click(screen.getByRole("button", { name: "Prepare answer" }));
    fireEvent.click(await screen.findByRole("button", { name: "Send to provider" }));
    fireEvent.click(await screen.findByRole("button", { name: "Cancel request" }));
    expect(await screen.findByText(/Provider egress: unknown/)).toHaveTextContent(
      "Your conversation is kept",
    );
    expect(screen.getByLabelText("Prior question 1")).toHaveValue(firstProxyCarry.question);
    expect(screen.getByLabelText("Your question")).toBeEnabled();
  });

  it("accepts the anchor-free generated build source in the preview", async () => {
    const buildQuestion = {
      ...providerQuestion(),
      question: "Does this build include the NGINX importer?",
      sources: [
        {
          topic_id: "build-capabilities",
          source: "jul capabilities --json",
          anchor: "",
          digest: "d".repeat(64),
          content: "importer (importer): not compiled",
        },
      ],
    };
    const buildPreview = {
      ...preview,
      question: buildQuestion.question,
      payload: {
        ...preview.payload,
        messages: [
          preview.payload.messages[0],
          { role: "user", content: JSON.stringify(buildQuestion) },
        ],
      },
    };
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        return Promise.resolve(response({ preview: buildPreview, result: answer }));
      }),
    );
    renderPanel();
    await askFirstQuestion(buildQuestion.question);
    await screen.findByRole("heading", { name: "Review before sending" });
    expect(screen.queryByText(/could not validate/)).toBeNull();
    expect(screen.getByText(/build-capabilities · jul capabilities --json ·/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Send to provider" })).toBeEnabled();
  });

  it("refuses an anchor-free source that is not the generated build topic", async () => {
    const forged = {
      ...providerQuestion(),
      sources: [{ ...providerQuestion().sources[0], anchor: "" }],
    };
    const forgedPreview = {
      ...preview,
      payload: {
        ...preview.payload,
        messages: [preview.payload.messages[0], { role: "user", content: JSON.stringify(forged) }],
      },
    };
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        return Promise.resolve(response({ preview: forgedPreview, result: answer }));
      }),
    );
    renderPanel();
    await askFirstQuestion("Why does my request match this route?");
    await screen.findByRole("heading", { name: "Review before sending" });
    expect(screen.getByRole("alert")).toHaveTextContent(
      "could not validate the exact outgoing request",
    );
    expect(screen.getByRole("button", { name: "Send to provider" })).toBeDisabled();
  });

  it("labels clean, dirty and generated citations without overstating provenance", async () => {
    const citations = [
      { ...preview.sources[0], topic_id: "clean", source_pinned: true, verified_release: false },
      { ...preview.sources[0], topic_id: "dirty", source_pinned: false, verified_release: false },
      {
        ...preview.sources[0],
        topic_id: "build-capabilities",
        source: "jul capabilities --json",
        anchor: "",
        source_pinned: false,
      },
    ];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: RequestInfo | URL) => {
        const path = pathFromInput(input);
        if (path === "/api/ask-jul") return Promise.resolve(response(overview));
        return Promise.resolve(
          response({ result: { ...localAnswer(), citations, carry_forward: undefined } }),
        );
      }),
    );
    renderPanel();
    await askFirstQuestion("How does route selection work?");
    expect(
      await screen.findAllByRole("link", { name: "docs/core-http.md#location-selection" }),
    ).toHaveLength(1);
    expect(screen.getByText(/source pinned to commit/)).toBeInTheDocument();
    expect(
      screen.getByText(/local source reference; this build is not pinned/),
    ).toBeInTheDocument();
    expect(screen.getByText(/generated from this binary/)).toHaveTextContent(
      "jul capabilities --json",
    );
    expect(screen.queryByText(/jul capabilities --json#/)).toBeNull();
  });

  it("labels provenance and fits generated context to its limits", () => {
    const base = {
      topic_id: "x",
      release: "v1",
      source_commit: "abc1234",
      source_pinned: false,
      verified_release: false,
    };
    expect(citationProvenance({ ...base, verified_release: true })).toBe(
      "Jul v1 · package verified",
    );
    expect(citationProvenance({ ...base, source_pinned: true })).toContain(
      "source pinned to commit abc1234",
    );
    expect(citationProvenance(base)).toContain("not pinned to a clean commit");
    const turn = (key: number, topics: string[]) => ({
      key,
      turn: { question: "q".repeat(900), answer: "a".repeat(600), topic_ids: topics },
    });
    const fitted = fitConversation(
      {
        turns: [turn(1, ["a", "b", "c"]), turn(2, ["d", "e"]), turn(3, ["f", "g"])],
        topic_ids: [],
      },
      overview.limits,
    );
    expect(fitted.dropped).toBe(1);
    expect(fitted.state.turns.map((item) => item.key)).toEqual([2, 3]);
  });
});
