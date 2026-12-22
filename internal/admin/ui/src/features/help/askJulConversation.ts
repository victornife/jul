/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import type {
  AskJulContext,
  AskJulFindingContext,
  AskJulResult,
  AskJulTurn,
} from "@/api/client.ts";
import type { DiagnosisTarget } from "@/api/diagnosis.ts";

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

export type ContextUse = NonNullable<AskJulResult["context_use"]>;

export interface ContextDecision {
  readonly use: ContextUse;
  readonly source: NonNullable<AskJulResult["context_use_source"]>;
}

/** The last asked turn, kept so the operator can ask it again with the other context choice. */
export interface LastTurn {
  readonly request: {
    readonly question_id?: string;
    readonly question?: string;
    readonly finding_context?: AskJulFindingContext;
    readonly finding_binding?: {
      readonly question: string;
      readonly target: DiagnosisTarget;
      readonly activated_at?: string;
    };
  };
  /** The conversation as it was before this turn. */
  readonly context: ConversationState;
  readonly decision?: ContextDecision;
}

/**
 * What Ask Jul keeps in Console memory while the operator visits another page.
 * It never holds a reviewed request: leaving the page withdraws that.
 */
export interface AskJulSnapshot {
  readonly context: ConversationState;
  readonly question: string;
  readonly questionID: string | undefined;
  readonly result: AskJulResult | undefined;
  readonly lastTurn: LastTurn | undefined;
  /** What leaving Ask Jul interrupted, so returning can say what happened to it. */
  readonly interrupted: "prepare" | "review" | "send" | undefined;
}

export function nextTurnKeyOf(state: ConversationState): number {
  return state.turns.reduce((next, item) => Math.max(next, item.key + 1), 0);
}

export function interruptionNotice(interrupted: AskJulSnapshot["interrupted"]): string {
  if (interrupted === "review")
    return "The review you had open was withdrawn when you left Ask Jul, so it cannot be sent. Your conversation is kept; prepare again to review the current request.";
  if (interrupted === "send")
    return "You left Ask Jul while a request was being sent. Provider egress: unknown — the provider may already have received it. Your conversation is kept; ask again when ready.";
  if (interrupted === "prepare")
    return "Preparation was cancelled when you left Ask Jul; no provider request was sent. Your conversation is kept.";
  return "";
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

function carriedTopics(state: ConversationState): Set<string> {
  const topics = new Set(state.topic_ids);
  for (const { turn } of state.turns) for (const id of turn.topic_ids ?? []) topics.add(id);
  return topics;
}

function contextFits(state: ConversationState, limits: ContextLimits): boolean {
  if (state.turns.length > limits.context_turns) return false;
  let total = 0;
  for (const { turn } of state.turns) {
    if (byteLength(turn.answer ?? "") > limits.carried_answer_bytes) return false;
    total += byteLength(turn.question) + byteLength(turn.answer ?? "");
  }
  return total <= limits.context_bytes && carriedTopics(state).size <= limits.carried_topics;
}

/**
 * Adds a source topic without touching carried turns. Returns undefined when
 * the topic would take the carried context past the published topic limit,
 * which Jul would refuse as context_too_large.
 */
export function withTopic(
  state: ConversationState,
  id: string,
  limits: Pick<ContextLimits, "carried_topics">,
): ConversationState | undefined {
  if (state.topic_ids.includes(id)) return state;
  const next = { ...state, topic_ids: [...state.topic_ids, id] };
  return carriedTopics(next).size <= limits.carried_topics ? next : undefined;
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
