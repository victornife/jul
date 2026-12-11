/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import { PermissionContext, type PermissionState } from "@/auth/usePermission.ts";
import { AskJulPanel } from "@/features/help/AskJulPanel.tsx";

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
    expect(await screen.findByText("Cancelled. No provider request was sent.")).toBeInTheDocument();
  });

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
