/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */
import type { DiagnoseQuestion } from "@/api/client.ts";

export const diagnosticTopics = [
  { id: "requests", label: "Requests & routes", description: "Trace a request or find the affected scope." },
  { id: "access", label: "Access & protection", description: "Investigate authentication, controls and WAF." },
  { id: "upstreams", label: "Upstreams & cache", description: "Check backend availability, discovery and caching." },
  { id: "listeners", label: "Listeners, TLS & capacity", description: "Investigate connections, certificates and headroom." },
  { id: "protocols", label: "gRPC & L4", description: "Investigate RPCs, live streams and TCP or UDP." },
  { id: "changes", label: "Changes & recovery", description: "Review applies, recovery and serving configuration." },
] as const;

type Topic = (typeof diagnosticTopics)[number]["id"];
interface DiagnosticTool {
  id: DiagnoseQuestion;
  topic: Topic;
  label: string;
  description: string;
  aliases: string[];
}

export const diagnosticTools: DiagnosticTool[] = [
  { id: "route", topic: "requests", label: "Route and upstream", description: "See which route and upstream match a request, with an optional request ID.", aliases: ["Which route and upstream handled it?", "routing"] },
  { id: "triage", topic: "requests", label: "Find the affected scope", description: "Find affected routes, pools or listeners without a request ID.", aliases: ["Which scope is affected without a request ID?", "no request ID", "traffic failing", "incident"] },
  { id: "lifecycle", topic: "requests", label: "Exact request timeline", description: "Trace one exact request using its request ID.", aliases: ["What happened in this exact request?", "request ID", "timeline"] },
  { id: "auth", topic: "access", label: "Route authentication", description: "Investigate authentication failures for a route.", aliases: ["Why is this route rejecting authentication?", "403", "blocked", "unauthorized"] },
  { id: "traffic", topic: "access", label: "Traffic-control decision", description: "Find the traffic control that decided one request.", aliases: ["Which traffic control decided this request?", "403", "blocked", "rate limit"] },
  { id: "pacing_pool", topic: "access", label: "Pacing pool activity", description: "Check live lending and recent changes in shared scheduler rate without a request ID.", aliases: ["What did this pacing pool observe?", "lending", "reclaim"] },
  { id: "waf", topic: "access", label: "WAF event", description: "Inspect what WAF recorded for one transaction.", aliases: ["What did WAF record for this transaction?", "403", "blocked", "firewall"] },
  { id: "waf_verify", topic: "access", label: "WAF change and recovery verification", description: "Verify a reviewed WAF policy change or recovery, not an individual event.", aliases: ["Is the reviewed WAF policy change or recovery verified?", "WAF recovery", "rollback"] },
  { id: "upstream", topic: "upstreams", label: "Upstream eligibility", description: "Check whether a backend pool can serve traffic.", aliases: ["Is this upstream pool eligible to serve?", "502", "upstream down", "backend unavailable"] },
  { id: "discovery", topic: "upstreams", label: "Discovery refresh", description: "Find why an upstream pool is not refreshing.", aliases: ["Why is this upstream pool not refreshing?", "service discovery", "DNS"] },
  { id: "cache", topic: "upstreams", label: "Cache decision", description: "Explain why a response was bypassed, stored or reused.", aliases: ["Why did the cache bypass, store or reuse it?", "cache miss", "stale"] },
  { id: "admission", topic: "listeners", label: "Listener admission", description: "Check connections queued or rejected before HTTP.", aliases: ["Did the listener queue a connection before HTTP?", "QUIC", "HTTP/3", "connection"] },
  { id: "http3", topic: "listeners", label: "HTTP/3 serving", description: "Check whether a listener is serving HTTP/3 over QUIC.", aliases: ["Is this listener serving HTTP/3?", "QUIC", "h3"] },
  { id: "tls", topic: "listeners", label: "Listener certificate", description: "Inspect inbound TLS certificate selection for a listener and SNI.", aliases: ["Which certificate is installed for this listener and SNI?", "certificate", "mTLS", "inbound TLS"] },
  { id: "backend_tls", topic: "listeners", label: "Backend TLS", description: "Inspect outbound TLS policy and outcomes between Jul and a backend.", aliases: ["What TLS policy and outcomes are observed at the backend?", "certificate", "mTLS", "502", "upstream down"] },
  { id: "pressure", topic: "listeners", label: "Process headroom", description: "Check whether the Jul process is running out of capacity.", aliases: ["Is this Jul process running out of headroom?", "memory", "pressure"] },
  { id: "grpc", topic: "protocols", label: "Exact gRPC request", description: "Investigate one gRPC request using its request ID.", aliases: ["What happened to this gRPC request?", "gRPC deadline", "RPC"] },
  { id: "grpc_stream", topic: "protocols", label: "Live gRPC streams", description: "Inspect currently active native gRPC streams, not one completed request.", aliases: ["What is happening to native gRPC streams?", "stream", "streaming"] },
  { id: "stream", topic: "protocols", label: "TCP and UDP traffic", description: "Inspect native L4 traffic and connections.", aliases: ["What is happening to TCP or UDP traffic?", "stream", "UDP", "TCP"] },
  { id: "reload", topic: "changes", label: "Managed apply or reload", description: "Inspect one exact managed apply or preflight reference.", aliases: ["What happened to this exact managed apply?", "apply ID", "reload", "rollback"] },
  { id: "change", topic: "changes", label: "Change and recovery verification", description: "Compare a route change and verify its recovery.", aliases: ["What changed, and is recovery verified?", "rollback", "apply ID", "recovery"] },
  { id: "disk", topic: "changes", label: "Configured source versus serving", description: "Compare configured source routing with the serving configuration.", aliases: ["Does the configured source route differently than serving?", "configuration drift", "disk"] },
];

function normalize(value: string) {
  return value.toLowerCase().replace(/http[\s/-]*3|\bh3\b/g, "http3").replace(/[^a-z0-9]+/g, " ").trim().replace(/\s+/g, " ");
}

export function searchDiagnostics(query: string): DiagnosticTool[] {
  const term = normalize(query);
  if (!term) return [];
  const words = term.split(" ");
  return diagnosticTools.map((tool, index) => {
    const label = normalize(tool.label);
    const aliases = tool.aliases.map(normalize);
    const text = normalize([tool.label, tool.description, ...tool.aliases, diagnosticTopics.find((topic) => topic.id === tool.topic)?.label ?? ""].join(" "));
    const matches = words.every((word) => text.includes(word));
    const score = label === term ? 4 : aliases.includes(term) ? 3 : label.includes(term) ? 2 : 1;
    return { tool, index, score: matches ? score : 0 };
  }).filter((entry) => entry.score > 0)
    .sort((a, b) => b.score - a.score || a.index - b.index)
    .map((entry) => entry.tool);
}
