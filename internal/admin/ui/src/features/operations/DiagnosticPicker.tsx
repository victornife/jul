/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */
import { useEffect, useId, useRef, useState } from "react";
import type { DiagnoseQuestion } from "@/api/client.ts";
import { diagnosticTools, diagnosticTopics, searchDiagnostics } from "./diagnosticCatalog.ts";

export function DiagnosticPicker({ onSelect, canCompareSource, focusSearch }: {
  readonly onSelect: (question: DiagnoseQuestion) => void;
  readonly canCompareSource: boolean;
  readonly focusSearch?: boolean;
}) {
  const id = useId();
  const [query, setQuery] = useState("");
  const [topic, setTopic] = useState<string>();
  const [expanded, setExpanded] = useState(false);
  const [open, setOpen] = useState(false);
  const [highlight, setHighlight] = useState(-1);
  const searchInput = useRef<HTMLInputElement>(null);
  const activeOption = useRef<HTMLButtonElement>(null);
  const topicBack = useRef<HTMLButtonElement>(null);
  const returnTopic = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (focusSearch) searchInput.current?.focus({ preventScroll: true });
  }, [focusSearch]);
  useEffect(() => {
    if (open && highlight >= 0) activeOption.current?.scrollIntoView({ block: "nearest", inline: "nearest" });
  }, [open, highlight, expanded]);
  useEffect(() => {
    if (topic) topicBack.current?.focus();
  }, [topic]);
  const results = searchDiagnostics(query);
  const shown = expanded ? results : results.slice(0, 6);
  const activeTopic = diagnosticTopics.find((item) => item.id === topic);
  const unavailable = (question: DiagnoseQuestion) => question === "disk" && !canCompareSource;
  const select = (question: DiagnoseQuestion) => {
    if (!unavailable(question)) {
      if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
      setOpen(false);
      onSelect(question);
    }
  };
  const toolRow = (tool: typeof diagnosticTools[number], index?: number) => (
    <button
      type="button"
      key={tool.id}
      ref={index !== undefined && index === highlight ? activeOption : undefined}
      id={index === undefined ? undefined : `${id}-option-${String(index)}`}
      role={index === undefined ? undefined : "option"}
      tabIndex={index === undefined ? undefined : -1}
      aria-selected={index === undefined ? undefined : highlight === index}
      aria-disabled={unavailable(tool.id) || undefined}
      onMouseDown={(event) => { if (index !== undefined) event.preventDefault(); }}
      onClick={() => { select(tool.id); }}
      className={`block w-full rounded border px-3 py-2 text-left text-sm ${index === highlight ? "border-jul-accent" : "border-jul-border"}`}
    >
      <span className="font-medium">{tool.label}</span>
      {index !== undefined ? <span className="ml-2 text-xs text-jul-muted">{diagnosticTopics.find((item) => item.id === tool.topic)?.label}</span> : null}
      <span className="block text-xs text-jul-muted">{tool.description}</span>
      {unavailable(tool.id) ? <span className="block text-xs text-jul-muted">Requires diagnose:disk and status:read.</span> : null}
    </button>
  );
  return (
    <div className="max-w-3xl space-y-4">
      <div className="space-y-1">
        <label htmlFor={`${id}-search`} className="block text-sm font-medium">Find a diagnostic</label>
        <input
          id={`${id}-search`}
          ref={searchInput}
          role="combobox"
          aria-autocomplete="list"
          aria-expanded={open && Boolean(query.trim())}
          aria-controls={open && query.trim() ? `${id}-results` : undefined}
          aria-activedescendant={open && highlight >= 0 ? `${id}-option-${String(highlight)}` : undefined}
          autoComplete="off"
          placeholder="Search symptoms, protocols or tools"
          value={query}
          onFocus={() => { setOpen(true); }}
          onChange={(event) => { setQuery(event.target.value); setOpen(true); setExpanded(false); setHighlight(-1); }}
          onKeyDown={(event) => {
            if (event.nativeEvent.isComposing) return;
            if (event.key === "Escape") { setOpen(false); setHighlight(-1); }
            if (event.key === "ArrowDown" && shown.length) {
              event.preventDefault(); setOpen(true); setHighlight((current) => Math.min(current + 1, shown.length - 1));
            }
            if (event.key === "ArrowUp" && shown.length) {
              event.preventDefault(); setOpen(true); setHighlight((current) => Math.max(current - 1, 0));
            }
            if (event.key === "Enter" && open && highlight >= 0 && shown[highlight]) {
              event.preventDefault(); select(shown[highlight].id);
            }
          }}
          className="w-full rounded border border-jul-border bg-transparent px-3 py-2 text-sm"
        />
        <p className="text-xs text-jul-muted">Try 502, certificate, or no request ID.</p>
        {open && query.trim() ? (
          <div className="space-y-2">
            <div id={`${id}-results`} role="listbox" aria-label="Matching diagnostics" className="space-y-1">
              {shown.map((tool, index) => toolRow(tool, index))}
            </div>
            {results.length > 6 && !expanded ? (
              <button type="button" className="text-sm text-jul-accent" onClick={() => { setExpanded(true); searchInput.current?.focus(); }}>Show all matching tools</button>
            ) : null}
            {results.length === 0 ? (
              <div className="space-x-3 text-sm">
                <span>No matching diagnostics.</span>
                <button type="button" className="text-jul-accent" onClick={() => { setQuery(""); setHighlight(-1); searchInput.current?.focus(); }}>Clear search</button>
                <button type="button" className="text-jul-accent" onClick={() => { setQuery(""); setTopic(undefined); setHighlight(-1); searchInput.current?.focus(); }}>Browse topics</button>
              </div>
            ) : null}
          </div>
        ) : null}
      </div>
      <button type="button" onClick={() => { select("triage"); }} className="text-left text-sm text-jul-accent">
        No request ID? Find the affected scope
      </button>
      {activeTopic ? (
        <section className="space-y-2" aria-label={activeTopic.label}>
          <button type="button" ref={topicBack} className="text-sm text-jul-accent" onClick={() => {
            returnTopic.current = activeTopic.id;
            setTopic(undefined);
          }}>Back to all topics</button>
          <h3 className="font-semibold">{activeTopic.label}</h3>
          {diagnosticTools.filter((tool) => tool.topic === activeTopic.id).map((tool) => toolRow(tool))}
        </section>
      ) : (
        <div className="grid gap-2 sm:grid-cols-2" aria-label="Diagnostic topics">
          {diagnosticTopics.map((item) => (
            <button type="button" key={item.id} ref={(node) => {
              if (node && returnTopic.current === item.id) {
                returnTopic.current = undefined;
                node.focus();
              }
            }}
              onClick={() => { setTopic(item.id); }} className="rounded border border-jul-border px-3 py-2 text-left text-sm">
              <span className="block font-medium">{item.label}</span>
              <span className="block text-xs text-jul-muted">{item.description}</span>
            </button>
          ))}
        </div>
      )}
    </div>
  );
}
