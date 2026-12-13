/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import type { AskJulContext, AskJulTurn } from "@/api/client.ts";

// The generated build topic comes from this binary, not from a documentation
// file, so it is the only source without an anchor.
export const buildTopicID = "build-capabilities";

export interface KeyedTurn {
  readonly key: number;
  readonly turn: AskJulTurn;
}

export interface ConversationState {
  readonly turns: readonly KeyedTurn[];
  readonly topic_ids: readonly string[];
}

export interface ContextLimits {
  readonly context_turns: number;
  readonly context_bytes: number;
  readonly carried_answer_bytes: number;
  readonly carried_topics: number;
}

const encoder = new TextEncoder();

function byteLength(value: string): number {
  return encoder.encode(value).length;
}

export function toRequestContext(state: ConversationState): AskJulContext {
  return { turns: state.turns.map((item) => item.turn), topic_ids: [...state.topic_ids] };
}

function contextFits(state: ConversationState, limits: ContextLimits): boolean {
  if (state.turns.length > limits.context_turns) return false;
  let total = 0;
  const topics = new Set(state.topic_ids);
  for (const { turn } of state.turns) {
    if (byteLength(turn.answer ?? "") > limits.carried_answer_bytes) return false;
    total += byteLength(turn.question) + byteLength(turn.answer ?? "");
    for (const id of turn.topic_ids ?? []) topics.add(id);
  }
  return total <= limits.context_bytes && topics.size <= limits.carried_topics;
}

/** Drops the oldest carried turns until generated context is within the published limits. */
export function fitConversation(
  state: ConversationState,
  limits: ContextLimits,
): { state: ConversationState; dropped: number } {
  let turns = state.turns;
  let dropped = 0;
  while (turns.length > 0 && !contextFits({ ...state, turns }, limits)) {
    turns = turns.slice(1);
    dropped += 1;
  }
  return { state: { ...state, turns }, dropped };
}

export function sourceRef(source: string, anchor: string | undefined): string {
  return anchor ? `${source}#${anchor}` : source;
}

/** States only what this build can establish about where an excerpt came from. */
export function citationProvenance(citation: {
  topic_id: string;
  release: string;
  source_commit: string;
  source_pinned: boolean;
  verified_release: boolean;
}): string {
  if (citation.topic_id === buildTopicID)
    return `generated from this binary · Jul ${citation.release}`;
  if (citation.verified_release) return `Jul ${citation.release} · package verified`;
  if (citation.source_pinned)
    return `Jul ${citation.release} · source pinned to commit ${citation.source_commit} · package not verified`;
  return `Jul ${citation.release} · local source reference; this build is not pinned to a clean commit`;
}
