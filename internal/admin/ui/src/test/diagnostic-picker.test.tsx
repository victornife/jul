/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { DiagnosticPicker } from "@/features/operations/DiagnosticPicker.tsx";
import { diagnosticTools, diagnosticTopics, searchDiagnostics } from "@/features/operations/diagnosticCatalog.ts";

const originalScrollIntoView = Object.getOwnPropertyDescriptor(Element.prototype, "scrollIntoView");
afterEach(() => {
  cleanup();
  if (originalScrollIntoView) Object.defineProperty(Element.prototype, "scrollIntoView", originalScrollIntoView);
  else Reflect.deleteProperty(Element.prototype, "scrollIntoView");
});

describe("diagnostic discovery", () => {
  it("finds all 21 tools by name and topic", () => {
    expect(diagnosticTools).toHaveLength(21);
    for (const tool of diagnosticTools) {
      expect(searchDiagnostics(tool.label)[0]?.id).toBe(tool.id);
      expect(diagnosticTopics.some((topic) => topic.id === tool.topic)).toBe(true);
    }
    expect(searchDiagnostics("")).toEqual([]);
  });

  it.each([
    ["no request ID", ["triage"]],
    ["request ID", ["lifecycle", "route"]],
    ["502", ["upstream", "backend_tls"]],
    ["upstream down", ["upstream", "backend_tls"]],
    ["403", ["auth", "waf", "traffic"]],
    ["blocked", ["auth", "waf", "traffic"]],
    ["mTLS", ["tls", "backend_tls"]],
    ["certificate", ["tls", "backend_tls"]],
    ["QUIC", ["http3", "admission"]],
    ["HTTP/3", ["http3", "admission"]],
    ["h3", ["http3", "admission"]],
    ["rollback", ["reload", "change", "waf_verify"]],
    ["apply ID", ["reload", "change"]],
    ["WAF recovery", ["waf_verify"]],
    ["gRPC deadline", ["grpc"]],
    ["stream", ["grpc_stream", "stream"]],
    ["UDP", ["stream"]],
  ])("finds relevant tools for %s", (query, expected) => {
    const ids = searchDiagnostics(query).map((tool) => tool.id);
    for (const id of expected) expect(ids).toContain(id);
  });

  it("browses every topic and selects each tool", () => {
    const onSelect = vi.fn();
    render(<DiagnosticPicker onSelect={onSelect} canCompareSource />);
    for (const topic of diagnosticTopics) {
      fireEvent.click(screen.getByRole("button", { name: new RegExp(topic.label.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")) }));
      const section = screen.getByRole("region", { name: topic.label });
      expect(within(section).getByRole("button", { name: "Back to all topics" })).toHaveFocus();
      for (const tool of diagnosticTools.filter((item) => item.topic === topic.id)) {
        fireEvent.click(within(section).getByRole("button", { name: new RegExp(`^${tool.label}`) }));
        expect(onSelect).toHaveBeenLastCalledWith(tool.id);
      }
      fireEvent.click(screen.getByRole("button", { name: "Back to all topics" }));
    }
  });

  it("supports keyboard selection, escape, expansion and empty results", () => {
    const onSelect = vi.fn();
    render(<DiagnosticPicker onSelect={onSelect} canCompareSource />);
    const search = screen.getByRole("combobox", { name: "Find a diagnostic" });
    fireEvent.change(search, { target: { value: "e" } });
    fireEvent.keyDown(search, { key: "Enter" });
    expect(onSelect).not.toHaveBeenCalled();
    expect(screen.getAllByRole("option")).toHaveLength(6);
    fireEvent.click(screen.getByRole("button", { name: "Show all matching tools" }));
    expect(screen.getAllByRole("option").length).toBeGreaterThan(6);
    const scroll = vi.fn();
    Object.defineProperty(Element.prototype, "scrollIntoView", { configurable: true, value: scroll });
    fireEvent.keyDown(search, { key: "ArrowDown" });
    expect(scroll).toHaveBeenCalledWith({ block: "nearest", inline: "nearest" });
    fireEvent.keyDown(search, { key: "ArrowUp" });
    fireEvent.keyDown(search, { key: "Enter" });
    expect(onSelect).toHaveBeenCalledTimes(1);
    fireEvent.focus(search);
    expect(search).toHaveValue("e");
    expect(search).not.toHaveAttribute("aria-activedescendant");
    expect(screen.getAllByRole("option").every((option) => option.getAttribute("aria-selected") === "false")).toBe(true);
    fireEvent.keyDown(search, { key: "Enter" });
    expect(onSelect).toHaveBeenCalledTimes(1);
    fireEvent.keyDown(search, { key: "Escape" });
    expect(search).toHaveValue("e");
    expect(search).toHaveAttribute("aria-expanded", "false");
    fireEvent.change(search, { target: { value: "no-such-diagnostic" } });
    expect(screen.getByText("No matching diagnostics.")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Browse topics" }));
    expect(search).toHaveValue("");
    expect(search).toHaveFocus();
    fireEvent.change(search, { target: { value: "nothing-matches" } });
    fireEvent.click(screen.getByRole("button", { name: "Clear search" }));
    expect(search).toHaveValue("");
    expect(search).toHaveFocus();
  });

  it("explains an unavailable source comparison and offers no-ID triage", () => {
    const onSelect = vi.fn();
    render(<DiagnosticPicker onSelect={onSelect} canCompareSource={false} />);
    fireEvent.change(screen.getByRole("combobox"), { target: { value: "configured source" } });
    const option = screen.getByRole("option");
    expect(option).toHaveAttribute("aria-disabled", "true");
    expect(option).toHaveTextContent("Requires diagnose:disk");
    fireEvent.click(option);
    expect(onSelect).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "No request ID? Find the affected scope" }));
    expect(onSelect).toHaveBeenCalledWith("triage");
  });
});
