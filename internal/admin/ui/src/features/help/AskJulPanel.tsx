/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import { useEffect, useMemo, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import {
  ApiError,
  AskJulProviderQuestionSchema,
  confirmAskJul,
  fetchAskJulOverview,
  prepareAskJul,
  type AskJulContextChoice,
  type AskJulPreview,
  type AskJulResult,
  type AskJulTurn,
} from "@/api/client.ts";
import { usePermission } from "@/auth/usePermission.ts";
import { MarkdownAnswer } from "@/components/MarkdownAnswer.tsx";
import {
  findingContextForAskJul,
  useDiagnosisHandoff,
} from "@/features/operations/diagnosisHandoff.ts";
import { Button, Loading, PageHeader } from "@/components/ui.tsx";
import {
  buildTopicID,
  citationProvenance,
  fitConversation,
  interruptionNotice,
  nextTurnKeyOf,
  sourceRef,
  withTopic,
  toRequestContext,
  type ContextDecision,
  type ConversationState,
  type LastTurn,
} from "@/features/help/askJulConversation.ts";

const routeTopicID = "route-selection";
const cacheTopicID = "cache-observed-decisions";

/** The documentation topic and starter question for a Diagnose finding. */
function findingTopic(question: string | undefined) {
  return question === "cache"
    ? {
        id: cacheTopicID,
        label: "Ask about cache decisions",
        question: "How do I read Jul's recent cache decisions?",
      }
    : {
        id: routeTopicID,
        label: "Ask about route selection",
        question: "How does Jul select a route?",
      };
}

/** Resolves undefined once signal aborts, so a wait can be cancelled. */
function abortedBy(signal: AbortSignal): Promise<undefined> {
  return new Promise((resolve) => {
    if (signal.aborted) resolve(undefined);
    else
      signal.addEventListener(
        "abort",
        () => {
          resolve(undefined);
        },
        { once: true },
      );
  });
}

/** What a context switch puts back if its repeat does not complete. */
interface Restore {
  readonly last: LastTurn;
  readonly context: ConversationState;
  readonly result: AskJulResult | undefined;
}

function decisionOf(value: {
  context_use?: AskJulResult["context_use"];
  context_use_source?: AskJulResult["context_use_source"];
}): ContextDecision | undefined {
  if (!value.context_use) return undefined;
  return { use: value.context_use, source: value.context_use_source ?? "automatic" };
}

function contextState(decision: ContextDecision): string {
  const by = decision.source === "operator" ? "chosen by you" : "chosen by Jul";
  if (decision.use === "included") return `included (${by})`;
  if (decision.use === "omitted") return `not included (${by})`;
  return "none in this conversation";
}
function initialTopicFromState(state: unknown): string | undefined {
  if (typeof state !== "object" || state === null || !("askJulTopic" in state)) return undefined;
  return state.askJulTopic === routeTopicID ? routeTopicID : undefined;
}

function errorMessage(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.status === 401) return "Your Console session expired. Sign in again to continue.";
    if (error.status === 403) return "Ask Jul requires an explicit ask:use permission.";
    if (error.status === 409)
      return "The serving target changed or cannot be verified. Run Diagnose again.";
    if (error.status === 404)
      return "Ask Jul is not included in this build. Use the local Help links below.";
    if (error.status === 503)
      return "Ask Jul is unavailable in this build or its help runtime could not start.";
    return `Ask Jul request failed (${String(error.status)}). Your normal Console workflows are unaffected.`;
  }
  if (error instanceof Error && error.name === "AbortError") return "The request was cancelled.";
  return "Ask Jul is temporarily unavailable. Use the local Help links below.";
}

function safeProviderQuestion(preview: AskJulPreview) {
  if (
    preview.payload.model !== preview.model ||
    preview.payload.messages.length !== 2 ||
    preview.payload.messages[0]?.role !== "system" ||
    preview.payload.messages[1]?.role !== "user"
  ) {
    return undefined;
  }
  const message = preview.payload.messages.find((item) => item.role === "user");
  if (!message) return undefined;
  try {
    const parsed = AskJulProviderQuestionSchema.safeParse(JSON.parse(message.content) as unknown);
    if (!parsed.success) return undefined;
    const request = parsed.data;
    const sameBuild =
      request.build.product === preview.build.product &&
      request.build.version === preview.build.version &&
      request.build.commit === preview.build.commit &&
      request.build.dirty === preview.build.dirty &&
      request.build.os === preview.build.os &&
      request.build.arch === preview.build.arch &&
      request.build.manifest_digest === preview.build.manifest_digest &&
      Object.keys(request.build.capabilities).length ===
        Object.keys(preview.build.capabilities).length &&
      Object.entries(request.build.capabilities).every(
        ([name, included]) => preview.build.capabilities[name] === included,
      );
    if (
      request.question !== preview.question ||
      request.build.manifest_digest !== preview.manifest_digest ||
      !sameBuild ||
      request.sources.length === 0 ||
      request.sources.some(
        (source) =>
          source.topic_id === "" ||
          source.source === "" ||
          (source.anchor === "" && source.topic_id !== buildTopicID) ||
          source.content === "",
      )
    ) {
      return undefined;
    }
    return request;
  } catch {
    return undefined;
  }
}

function sourceLink(source: string, anchor: string, commit: string): string | undefined {
  const sections = source.split("/");
  if (
    !/^docs\/[A-Za-z0-9._/-]+$/.test(source) ||
    sections.some((section) => section === "" || section === "." || section === "..") ||
    !/^[0-9a-f]{7,64}$/.test(commit) ||
    !/^[a-z0-9_-]+$/.test(anchor)
  ) {
    return undefined;
  }
  return `https://github.com/victornife/jul/blob/${commit}/${source}#${anchor}`;
}

function expiryTime(expiresAt: string): string {
  const parsed = new Date(expiresAt);
  return Number.isNaN(parsed.getTime()) ? "its preview deadline" : parsed.toLocaleTimeString();
}

export function AskJulPanel() {
  const location = useLocation();
  const navigate = useNavigate();
  const handoff = useDiagnosisHandoff();
  const routesTopicID = initialTopicFromState(location.state);
  const topic = findingTopic(handoff.diagnosis?.scope.question);
  const initialTopicID = handoff.diagnosis ? topic.id : routesTopicID;
  // Read once: the conversation kept while the operator visited another page.
  const [saved] = useState(() => handoff.askJulConversation);
  const { identity, has } = usePermission();
  const principal = identity?.principal ?? "";
  const canAsk = has("ask:use");
  const overviewQuery = useQuery({
    queryKey: ["ask-jul-overview", principal],
    queryFn: ({ signal }) => fetchAskJulOverview(signal),
    enabled: canAsk,
    retry: false,
    refetchOnWindowFocus: false,
  });
  const [question, setQuestion] = useState(saved?.question ?? "");
  const [questionID, setQuestionID] = useState<string | undefined>(saved?.questionID);
  const [context, setContextState] = useState<ConversationState>(
    () =>
      saved?.context ?? {
        turns: [],
        topic_ids: initialTopicID ? [initialTopicID] : [],
      },
  );
  const [preview, setPreview] = useState<AskJulPreview>();
  const [result, setResult] = useState<AskJulResult | undefined>(saved?.result);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState(() => interruptionNotice(saved?.interrupted));
  const [busy, setBusy] = useState(false);
  // A topic to attach to a kept conversation once the published limits are
  // known, so attaching never pushes valid context past them.
  const [pendingTopic, setPendingTopic] = useState(() =>
    saved && initialTopicID && !saved.context.topic_ids.includes(initialTopicID)
      ? initialTopicID
      : undefined,
  );
  const controller = useRef<AbortController | undefined>(undefined);
  const nextTurnKey = useRef(saved ? nextTurnKeyOf(saved.context) : 0);
  // Increments on every context change so a preparation started against an
  // earlier context can never become the reviewed request.
  const contextGeneration = useRef(0);
  const previewRef = useRef<AskJulPreview | undefined>(undefined);
  previewRef.current = preview;
  const mounted = useRef(true);
  const noticeSeq = useRef(0);
  const lastTurn = useRef<LastTurn | undefined>(saved?.lastTurn);
  // Reviews whose withdrawal is still in flight; page exit repeats it with
  // keepalive so leaving mid-withdrawal cannot strand a sendable token.
  const retiring = useRef(new Set<AskJulPreview>());
  // The turn a context switch corrects, kept until the repeat carries a new
  // turn forward; any other ending puts it back.
  const switchRestore = useRef<Restore | undefined>(undefined);
  const contextLine = useRef<HTMLDivElement>(null);
  const focusContextLine = useRef(false);
  const preparedQuestion = useMemo(
    () => (preview ? safeProviderQuestion(preview) : undefined),
    [preview],
  );

  // The latest state, saved when Ask Jul unmounts so a visit to Diagnose or
  // another page keeps the conversation.
  const latest = useRef({ context, question, questionID, result, busy });
  latest.current = { context, question, questionID, result, busy };
  const saveConversation = useRef(handoff.saveAskJulConversation);
  saveConversation.current = handoff.saveAskJulConversation;
  const startedPrincipal = useRef(principal);
  const startedTopic = useRef(initialTopicID);
  const startedFinding = useRef(handoff.diagnosis);

  useEffect(() => {
    if (startedFinding.current === handoff.diagnosis) return;
    startedFinding.current = handoff.diagnosis;
    abandonCurrentRequest();
    const current = previewRef.current;
    previewRef.current = undefined;
    lastTurn.current = undefined;
    switchRestore.current = undefined;
    setPreview(undefined);
    if (current) reportRetirement(current, "The Diagnose finding changed.");
    // The active finding is the identity of this review, even within one topic.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [handoff.diagnosis]);

  useEffect(() => {
    if (startedTopic.current === initialTopicID) return;
    startedTopic.current = initialTopicID;
    // A newly attached topic joins the conversation; detaching a finding
    // removes only the finding, never the conversation or its topics.
    if (initialTopicID) setPendingTopic(initialTopicID);
  }, [initialTopicID]);

  const limits = overviewQuery.data?.limits;
  useEffect(() => {
    if (!pendingTopic || !limits) return;
    setPendingTopic(undefined);
    attachTopic(pendingTopic, limits);
    // eslint-disable-next-line react-hooks/exhaustive-deps -- attach once per pending topic, against the current context
  }, [pendingTopic, limits]);

  useEffect(() => {
    if (startedPrincipal.current === principal) return;
    startedPrincipal.current = principal;
    controller.current?.abort();
    contextGeneration.current += 1;
    // A different principal starts over; never leave the old reviewed
    // request sendable on Jul.
    void retirePreview(previewRef.current);
    previewRef.current = undefined;
    lastTurn.current = undefined;
    switchRestore.current = undefined;
    const topic = startedTopic.current;
    setContextState({ turns: [], topic_ids: topic ? [topic] : [] });
    setPreview(undefined);
    setResult(undefined);
    setQuestion("");
    setQuestionID(undefined);
    setError("");
    announce("");
  }, [principal]);

  useEffect(() => {
    mounted.current = true;
    // Leaving or returning withdraws only what could still be sent: an
    // in-flight request and a sendable review. A completed answer, its
    // context decision and a corrected turn being put back are kept, so
    // BFCache can never restore a dead consent token as a sendable review.
    const dismissSendable = (): boolean => {
      abandonCurrentRequest();
      const current = previewRef.current;
      previewRef.current = undefined;
      if (current) {
        setPreview(undefined);
        setResult(undefined);
        void retirePreview(current, true);
      }
      putBackCorrectedTurn();
      return current !== undefined;
    };
    const onPageHide = () => {
      for (const pending of retiring.current) void retirePreview(pending, true);
      if (dismissSendable())
        announce(
          "The earlier review was dismissed when you left this page. Prepare again to review the current request.",
        );
    };
    const onPageShow = (event: PageTransitionEvent) => {
      if (!event.persisted) return;
      // A hidden page may resume before its pagehide render was committed.
      setPreview(undefined);
      dismissSendable();
      announce(
        "You returned to Ask Jul. Any earlier review was cleared; prepare again to review the current request.",
      );
    };
    window.addEventListener("pagehide", onPageHide);
    window.addEventListener("pageshow", onPageShow);
    return () => {
      mounted.current = false;
      window.removeEventListener("pagehide", onPageHide);
      window.removeEventListener("pageshow", onPageShow);
      const current = previewRef.current;
      const state = latest.current;
      const restore = switchRestore.current;
      let interrupted: "prepare" | "review" | "send" | undefined;
      if (current) interrupted = state.busy ? "send" : "review";
      else if (state.busy) interrupted = "prepare";
      saveConversation.current({
        context: restore?.context ?? state.context,
        question: state.question,
        questionID: state.questionID,
        result: restore ? restore.result : current ? undefined : state.result,
        lastTurn: restore ? restore.last : interrupted ? undefined : lastTurn.current,
        interrupted,
      });
      controller.current?.abort();
      previewRef.current = undefined;
      void retirePreview(current, true);
    };
  }, []);

  function beginRequest(): AbortController {
    controller.current?.abort();
    const active = new AbortController();
    controller.current = active;
    setBusy(true);
    setError("");
    announce("");
    return active;
  }

  /** Sets the status notice; a pending withdrawal report never overwrites a newer one. */
  function announce(text: string): number {
    noticeSeq.current += 1;
    setNotice(text);
    return noticeSeq.current;
  }

  function finishRequest(active: AbortController) {
    if (controller.current !== active) return;
    controller.current = undefined;
    setBusy(false);
  }

  function abandonCurrentRequest() {
    contextGeneration.current += 1;
    const active = controller.current;
    controller.current = undefined;
    active?.abort();
    setBusy(false);
  }

  /**
   * Withdraws a reviewed request on Jul so its token can never be confirmed
   * later. The caller has already removed the local Send control; this only
   * reports whether Jul acknowledged the withdrawal. One failed attempt is
   * retried, because Jul treats a repeated withdrawal as a no-op.
   */
  async function retirePreview(
    target: AskJulPreview | undefined,
    keepalive = false,
  ): Promise<{ withdrawn: boolean; error: string }> {
    if (!target) return { withdrawn: true, error: "" };
    if (!keepalive) retiring.current.add(target);
    let error = "";
    try {
      for (let attempt = 0; attempt < 2; attempt++) {
        try {
          const outcome = await confirmAskJul(target.token, false, undefined, keepalive);
          if (outcome.provider_egress === "not_sent") return { withdrawn: true, error: "" };
          error = `unexpected withdrawal outcome ${outcome.status}`;
        } catch (caught) {
          error = errorMessage(caught);
        }
      }
      return { withdrawn: false, error };
    } finally {
      if (!keepalive) retiring.current.delete(target);
    }
  }

  function reportRetirement(target: AskJulPreview, prefix: string) {
    const seq = announce(
      `${prefix} The earlier review was dismissed here and cannot be sent from this page; asking Jul to withdraw it…`,
    );
    void retirePreview(target).then(({ withdrawn, error: reason }) => {
      if (!mounted.current || seq !== noticeSeq.current) return;
      announce(
        withdrawn
          ? `${prefix} Jul withdrew the earlier review, so it cannot be sent. Prepare again to review the current request.`
          : `${prefix} The earlier review was dismissed here, but Jul did not confirm the withdrawal (${reason}). It cannot be sent from this page and expires on Jul at ${expiryTime(target.expires_at)}. Prepare again to review the current request.`,
      );
    });
  }

  /** Puts back the turn a context switch corrected, with its decision and result. */
  function putBackCorrectedTurn(): boolean {
    const pending = switchRestore.current;
    switchRestore.current = undefined;
    if (!pending) return false;
    setContextState(pending.context);
    lastTurn.current = pending.last;
    setResult(pending.result);
    return true;
  }

  /**
   * Settles a pending switch once its repeat has a final result. A repeat
   * that carries nothing forward puts the kept turn back whole, so the
   * decision line and its action describe the turn that stays.
   */
  function settleSwitch(next: AskJulResult) {
    if (next.carry_forward) switchRestore.current = undefined;
    else if (putBackCorrectedTurn())
      announce(
        `Asking again ended with ${next.status.replaceAll("_", " ")} and added no turn, so the earlier turn and its answer are kept.`,
      );
  }

  function changeContext(update: (current: ConversationState) => ConversationState) {
    contextGeneration.current += 1;
    lastTurn.current = undefined;
    switchRestore.current = undefined;
    const current = previewRef.current;
    if (current) {
      previewRef.current = undefined;
      setPreview(undefined);
      setResult(undefined);
      reportRetirement(current, "Follow-up context changed.");
    }
    setContextState(update);
  }

  /**
   * Adds a source topic only when it fits the published topic limit; the
   * conversation and its turns are never trimmed to make room.
   */
  function attachTopic(id: string, published: { carried_topics: number }): boolean {
    if (context.topic_ids.includes(id)) return true;
    if (!withTopic(context, id, published)) {
      announce(
        `The ${id} topic was not added: this conversation already carries the maximum of ${String(published.carried_topics)} source topics. Your conversation is unchanged; remove a topic to make room, or start a new conversation.`,
      );
      return false;
    }
    changeContext((current) => withTopic(current, id, published) ?? current);
    return true;
  }

  function addCarryForward(next: AskJulResult) {
    const carried = next.carry_forward;
    if (!carried) return;
    const limits = overviewQuery.data?.limits;
    setContextState((current) => {
      const appended: ConversationState = {
        ...current,
        turns: [...current.turns, { key: nextTurnKey.current++, turn: carried }],
      };
      if (!limits) return appended;
      const fitted = fitConversation(appended, limits);
      if (fitted.dropped > 0)
        announce(
          `Dropped the ${String(fitted.dropped)} oldest carried turn(s) to keep follow-up context within its limits.`,
        );
      return fitted.state;
    });
  }

  function prepareQuestion() {
    if (!overviewQuery.data) return;
    const value = question.trim();
    if (!value && !questionID) {
      setError("Enter a question or choose a suggested question.");
      return;
    }
    if (new TextEncoder().encode(value).length > overviewQuery.data.limits.question_bytes) {
      setError(
        `Keep the question under ${String(overviewQuery.data.limits.question_bytes)} bytes.`,
      );
      return;
    }
    const finding = handoff.diagnosis ? findingContextForAskJul(handoff.diagnosis) : undefined;
    if (handoff.diagnosis && !finding) {
      setError(
        "This finding is stale or cannot be safely projected. Run Diagnose again or remove the local finding before preparing a request.",
      );
      return;
    }
    switchRestore.current = undefined;
    void runPreparation(
      {
        ...(questionID ? { question_id: questionID } : { question: value }),
        ...(finding ? { finding_context: finding } : {}),
        ...(finding && handoff.diagnosis
          ? {
              finding_binding: {
                question: handoff.diagnosis.scope.question || "route",
                target: handoff.diagnosis.target,
                ...(handoff.diagnosis.freshness.generation_activated_at
                  ? { activated_at: handoff.diagnosis.freshness.generation_activated_at }
                  : {}),
              },
            }
          : {}),
      },
      context,
    );
  }

  /**
   * Asks the last turn again with the other context choice. The switched turn
   * replaces the one it corrects, and an open review is withdrawn first: its
   * approval covered only that exact request. The new review is shown only
   * after Jul confirms that withdrawal, and the corrected turn comes back if
   * the repeat does not complete.
   */
  function switchContext(choice: AskJulContextChoice) {
    const last = lastTurn.current;
    if (!last || busy) return;
    contextGeneration.current += 1;
    const open = previewRef.current;
    // A switch of a switch still corrects the original turn. A finished turn
    // that added nothing (a clarification) has nothing to keep, so the
    // repeat's own result stands; an open review is still the turn to keep.
    if (open || result?.carry_forward) switchRestore.current ??= { last, context, result };
    previewRef.current = undefined;
    setPreview(undefined);
    setContextState(last.context);
    focusContextLine.current = true;
    void runPreparation(last.request, last.context, choice, open);
  }

  useEffect(() => {
    // Return focus to the decision line after a switch, since the control
    // that started it can unmount. A fast response can commit without a busy render.
    if (busy || !focusContextLine.current) return;
    focusContextLine.current = false;
    contextLine.current?.focus();
  }, [busy, preview, result]);

  async function runPreparation(
    request: LastTurn["request"],
    turnContext: ConversationState,
    choice?: AskJulContextChoice,
    replacing?: AskJulPreview,
  ) {
    const active = beginRequest();
    const generation = contextGeneration.current;
    let withdrawalReported = false;
    const restoreTurn = () => {
      if (generation === contextGeneration.current) putBackCorrectedTurn();
    };
    lastTurn.current = { request, context: turnContext };
    setPreview(undefined);
    setResult(undefined);
    const withdrawal = replacing ? retirePreview(replacing) : undefined;
    try {
      const response = await prepareAskJul(
        {
          ...request,
          context: toRequestContext(turnContext),
          ...(choice ? { context_use: choice } : {}),
        },
        active.signal,
      );
      if (generation !== contextGeneration.current) {
        const prefix =
          "Follow-up context changed while Jul was preparing, so that preparation was discarded.";
        if (response.preview) reportRetirement(response.preview, prefix);
        else announce(`${prefix} Prepare again to review the current request.`);
        return;
      }
      if (response.preview && withdrawal) {
        // Matches the CLI: a new review is never shown while the one it
        // replaces might still be sendable. It is held like a withdrawal so
        // leaving the page meanwhile retires it too.
        retiring.current.add(response.preview);
        let settled: Awaited<typeof withdrawal> | undefined;
        try {
          settled = await Promise.race([withdrawal, abortedBy(active.signal)]);
        } finally {
          retiring.current.delete(response.preview);
        }
        withdrawalReported = settled !== undefined;
        if (generation !== contextGeneration.current) {
          reportRetirement(
            response.preview,
            "Follow-up context changed while Jul was preparing, so that preparation was discarded.",
          );
          return;
        }
        if (!settled) {
          restoreTurn();
          reportRetirement(
            response.preview,
            "Preparation cancelled; no provider request was sent.",
          );
          return;
        }
        if (!settled.withdrawn && replacing) {
          restoreTurn();
          reportRetirement(
            response.preview,
            `Jul did not confirm that the earlier review was withdrawn (${settled.error}), so the new request was not shown. The earlier review cannot be sent from this page and expires on Jul at ${expiryTime(replacing.expires_at)}. Try the switch again.`,
          );
          return;
        }
      }
      const decision = decisionOf(response.preview ?? response.result);
      lastTurn.current = { request, context: turnContext, ...(decision ? { decision } : {}) };
      setResult(response.result);
      if (response.preview) {
        setPreview(response.preview);
      } else {
        addCarryForward(response.result);
        settleSwitch(response.result);
      }
      // The result section is a live region; the review section is not.
      if (choice && decision && response.preview)
        announce(
          `Prepared again with the earlier conversation ${contextState(decision)}. Review the new request before sending.`,
        );
    } catch (caught) {
      if (generation !== contextGeneration.current) return;
      restoreTurn();
      if (active.signal.aborted) announce("Preparation cancelled; no provider request was sent.");
      else setError(errorMessage(caught));
    } finally {
      finishRequest(active);
    }
    if (!withdrawal || !replacing || withdrawalReported) return;
    const seq = noticeSeq.current;
    const { withdrawn, error: reason } = await withdrawal;
    if (!withdrawn && mounted.current && seq === noticeSeq.current)
      announce(
        `The earlier review was dismissed here, but Jul did not confirm the withdrawal (${reason}). It cannot be sent from this page and expires on Jul at ${expiryTime(replacing.expires_at)}.`,
      );
  }

  async function confirmSend(confirmed: boolean) {
    if (!preview) return;
    if (!confirmed) {
      // Declining needs no provider; Send disappears at once and the notice
      // reports whether Jul acknowledged the withdrawal.
      const declined = preview;
      previewRef.current = undefined;
      setPreview(undefined);
      setResult(undefined);
      setError("");
      reportRetirement(
        declined,
        putBackCorrectedTurn()
          ? "Cancelled. No provider request was sent, and the earlier turn is kept."
          : "Cancelled. No provider request was sent.",
      );
      return;
    }
    const active = beginRequest();
    const generation = contextGeneration.current;
    try {
      const next = await confirmAskJul(preview.token, confirmed, active.signal);
      if (generation !== contextGeneration.current || controller.current !== active) return;
      setPreview(undefined);
      setResult(next);
      addCarryForward(next);
      settleSwitch(next);
    } catch (caught) {
      if (generation !== contextGeneration.current || controller.current !== active) return;
      if (active.signal.aborted)
        announce(
          "Request cancelled. Provider egress: unknown — the provider may already have received it. Your conversation is kept; ask again when ready.",
        );
      else setError(errorMessage(caught));
      setPreview(undefined);
      setResult(undefined);
      putBackCorrectedTurn();
    } finally {
      finishRequest(active);
    }
  }

  function cancelActiveRequest() {
    controller.current?.abort();
  }

  function newConversation() {
    controller.current?.abort();
    contextGeneration.current += 1;
    lastTurn.current = undefined;
    switchRestore.current = undefined;
    const open = previewRef.current;
    previewRef.current = undefined;
    setContextState({ turns: [], topic_ids: initialTopicID ? [initialTopicID] : [] });
    setQuestion("");
    setQuestionID(undefined);
    setPreview(undefined);
    setResult(undefined);
    setError("");
    if (handoff.diagnosis) handoff.clearDiagnosis();
    if (open) reportRetirement(open, "Started a new conversation.");
    else announce("");
  }

  function removeDiagnosis() {
    changeContext((current) => ({ ...current }));
    handoff.clearDiagnosis();
    setError("");
  }

  function updateTurn(key: number, patch: Partial<AskJulTurn>) {
    changeContext((current) => ({
      ...current,
      turns: current.turns.map((item) =>
        item.key === key ? { key, turn: { ...item.turn, ...patch } } : item,
      ),
    }));
  }

  function selectStarter(id: string, text: string) {
    setQuestion(text);
    setQuestionID(id);
    setError("");
  }

  const providerQuestionValid = preview !== undefined && preparedQuestion !== undefined;
  const decision = lastTurn.current?.decision;

  function earlierConversation(clarification?: string) {
    if (!decision) return null;
    const standalone =
      clarification === "ambiguous_reference" || clarification === "ambiguous_context";
    // A first turn has nothing to include; say so only beside the standalone action.
    if (decision.use === "none" && !standalone) return null;
    let action: { choice: AskJulContextChoice; label: string } | undefined;
    if (standalone) action = { choice: "omit", label: "Look this up as a standalone question" };
    else if (decision.use === "included")
      action = { choice: "omit", label: "Leave out earlier conversation" };
    else if (decision.use === "omitted")
      action = { choice: "include", label: "Include earlier conversation" };
    return (
      <div
        ref={contextLine}
        tabIndex={-1}
        className="flex flex-wrap items-center gap-2 text-sm focus:outline-none focus-visible:ring-2 focus-visible:ring-jul-accent"
      >
        <p>
          <span className="text-jul-muted">Earlier conversation:</span> {contextState(decision)}
        </p>
        {action && (
          <Button
            disabled={busy}
            onClick={() => {
              switchContext(action.choice);
            }}
          >
            {action.label}
          </Button>
        )}
      </div>
    );
  }
  const busyLabel = preview ? "Sending request…" : "Preparing sources…";

  return (
    <div className="space-y-6">
      <PageHeader
        title="Ask Jul"
        description="Ask about this binary's release-matched documentation. Jul can offer local help without a provider; provider requests require review and confirmation every time."
        actions={
          <Button variant="secondary" onClick={newConversation}>
            New conversation
          </Button>
        }
      />

      <p className="rounded-md border border-jul-border bg-jul-surface p-3 text-sm text-jul-muted">
        Ask Jul does not inspect deployment configuration, logs, route values or support bundles.
        Never paste private data. Answers are guidance only; Jul does not execute model output. A
        current attached finding can be included only as bounded categories shown in the exact
        provider review.
      </p>

      {handoff.diagnosis ? (
        <section
          aria-label="Related diagnosis"
          className="space-y-2 rounded-md border border-jul-border bg-jul-surface p-4"
        >
          <h2 className="font-medium">Related Diagnose finding (local to this Console)</h2>
          <p>
            <code>{handoff.diagnosis.code}</code> · {handoff.diagnosis.conclusion}
          </p>
          <p className="text-sm">{handoff.diagnosis.summary}</p>
          <p className="text-xs text-jul-muted">
            Target {handoff.diagnosis.target.serving_version ?? "-"} · freshness at capture:{" "}
            {handoff.diagnosis.freshness.state} · captured {handoff.diagnosis.freshness.observed_at}
          </p>
          <p
            role="note"
            className="rounded-md border border-jul-warning/40 bg-jul-warning/10 p-2 text-sm"
          >
            Jul checks the serving target when preparing and confirming a review. New traffic can
            still make the evidence stale; run <strong>Diagnose</strong> again before acting.
          </p>
          <p className="text-sm">Next check: {handoff.diagnosis.next_check.confirm}</p>
          <p className="text-xs text-jul-muted">
            Only its allowlisted code, conclusion, freshness and evidence categories can be sent.
            The target identifiers go only to Jul to check freshness, never to the provider. The
            summary, request, host, path, request ID and raw evidence stay in this browser. Each
            provider request still requires exact review and confirmation.
          </p>
          {handoff.diagnosis.freshness.state !== "current" && (
            <p role="alert" className="text-sm text-jul-danger">
              This finding cannot be attached while stale or unknown. Run Diagnose again, or remove
              the finding to ask a standalone documentation question.
            </p>
          )}
          <div className="flex flex-wrap gap-2">
            <Button
              variant="secondary"
              onClick={() => {
                void navigate("/operations/diagnose");
              }}
            >
              Return to Diagnose
            </Button>
            <Button
              variant="ghost"
              onClick={() => {
                if (limits) attachTopic(topic.id, limits);
                setQuestion(topic.question);
                setQuestionID(undefined);
              }}
              disabled={!canAsk || busy}
            >
              {topic.label}
            </Button>
            <Button variant="ghost" onClick={removeDiagnosis}>
              Remove local finding
            </Button>
          </div>
        </section>
      ) : null}

      {!canAsk ? (
        <div
          role="status"
          className="rounded-md border border-jul-warning/40 bg-jul-warning/10 p-4"
        >
          Ask Jul requires an explicit <code>ask:use</code> permission. Ordinary Console Help and
          direct workflows remain available.
        </div>
      ) : overviewQuery.isPending ? (
        <Loading label="Loading Ask Jul build and provider information…" />
      ) : overviewQuery.isError ? (
        <div role="alert" className="space-y-2 rounded-md border border-jul-danger/40 p-4">
          <p>{errorMessage(overviewQuery.error)}</p>
          <p className="text-sm text-jul-muted">
            Continue with the local command help or{" "}
            <a
              className="underline"
              href="https://github.com/victornife/jul/blob/main/docs/cli.md"
              target="_blank"
              rel="noopener noreferrer"
            >
              the CLI reference
            </a>
            .
          </p>
        </div>
      ) : (
        <>
          <section
            aria-labelledby="ask-jul-build"
            className="rounded-md border border-jul-border bg-jul-surface p-4"
          >
            <h2 id="ask-jul-build" className="font-medium">
              Build and provider
            </h2>
            <p className="mt-1 text-sm text-jul-muted">
              {overviewQuery.data.build.product} {overviewQuery.data.build.version} · commit{" "}
              <code>{overviewQuery.data.build.commit}</code> · {overviewQuery.data.build.os}/
              {overviewQuery.data.build.arch}
            </p>
            <p className="mt-1 text-sm text-jul-muted">
              Provider: {overviewQuery.data.provider.state}
              {overviewQuery.data.provider.destination
                ? ` · ${overviewQuery.data.provider.destination} · ${overviewQuery.data.provider.model ?? ""}`
                : ""}
              {" · "}credential owner: {overviewQuery.data.provider.credential_owner}
            </p>
            <p className="mt-1 text-xs text-jul-muted">
              {String(overviewQuery.data.topics)} embedded documentation topics · source manifest{" "}
              <code>{overviewQuery.data.manifest_digest}</code> · package verification is reported
              separately from source pinning.
            </p>
            <details className="mt-2 text-sm">
              <summary className="cursor-pointer">Compiled capabilities</summary>
              <ul className="mt-2 grid gap-1 pl-5 text-xs text-jul-muted sm:grid-cols-2">
                {Object.entries(overviewQuery.data.build.capabilities)
                  .sort(([left], [right]) => left.localeCompare(right))
                  .map(([name, enabled]) => (
                    <li key={name}>
                      {name}: {enabled ? "included" : "not included"}
                    </li>
                  ))}
              </ul>
            </details>
          </section>

          {routesTopicID && !handoff.diagnosis && (
            <p className="text-sm text-jul-accent">
              Context from Routes: Location selection only. No configured route values were sent.
            </p>
          )}

          <section aria-labelledby="ask-jul-context" className="space-y-3">
            <div className="flex items-center justify-between gap-2">
              <h2 id="ask-jul-context" className="font-medium">
                Follow-up context (editable, in memory)
              </h2>
              <Button
                variant="ghost"
                disabled={busy || (context.turns.length === 0 && context.topic_ids.length === 0)}
                onClick={() => {
                  changeContext(() => ({ turns: [], topic_ids: [] }));
                }}
              >
                Clear context
              </Button>
            </div>
            {context.topic_ids.map((id) => (
              <div
                key={id}
                className="flex items-center gap-2 rounded-md border border-jul-border p-2 text-sm"
              >
                <span>
                  Source topic: <code>{id}</code>
                </span>
                <Button
                  ariaLabel={`Remove topic ${id} from context`}
                  disabled={busy}
                  onClick={() => {
                    changeContext((current) => ({
                      ...current,
                      topic_ids: current.topic_ids.filter((topicID) => topicID !== id),
                    }));
                  }}
                >
                  Remove
                </Button>
              </div>
            ))}
            {context.turns.map(({ key, turn }, index) => (
              <fieldset key={key} className="space-y-2 rounded-md border border-jul-border p-3">
                <legend className="px-1 text-xs text-jul-muted">
                  Carried turn {String(index + 1)}
                </legend>
                <label className="block space-y-1">
                  <span className="text-sm">Prior question</span>
                  <textarea
                    aria-label={`Prior question ${String(index + 1)}`}
                    value={turn.question}
                    disabled={busy}
                    onChange={(event) => {
                      updateTurn(key, { question: event.target.value });
                    }}
                    className="min-h-16 w-full rounded-md border border-jul-border bg-jul-bg p-2 text-sm"
                  />
                </label>
                <label className="block space-y-1">
                  <span className="text-sm">Carried answer excerpt</span>
                  <textarea
                    aria-label={`Carried answer ${String(index + 1)}`}
                    value={turn.answer ?? ""}
                    disabled={busy}
                    onChange={(event) => {
                      updateTurn(key, { answer: event.target.value });
                    }}
                    className="min-h-16 w-full rounded-md border border-jul-border bg-jul-bg p-2 text-sm"
                  />
                </label>
                <div className="flex flex-wrap items-center gap-2 text-xs text-jul-muted">
                  {(turn.topic_ids ?? []).map((id) => (
                    <code key={id}>{id}</code>
                  ))}
                  <Button
                    ariaLabel={`Remove carried turn ${String(index + 1)}`}
                    disabled={busy}
                    onClick={() => {
                      changeContext((current) => ({
                        ...current,
                        turns: current.turns.filter((item) => item.key !== key),
                      }));
                    }}
                  >
                    Remove turn
                  </Button>
                </div>
              </fieldset>
            ))}
          </section>

          {!preview && (
            <>
              {overviewQuery.data.starters.length > 0 && (
                <section aria-labelledby="ask-jul-starters" className="space-y-2">
                  <h2 id="ask-jul-starters" className="font-medium">
                    Suggested questions
                  </h2>
                  <div className="flex flex-wrap gap-2">
                    {overviewQuery.data.starters.map((starter) => (
                      <Button
                        key={starter.id}
                        disabled={busy}
                        onClick={() => {
                          selectStarter(starter.id, starter.text);
                        }}
                      >
                        {starter.text}
                      </Button>
                    ))}
                  </div>
                </section>
              )}
              <form
                className="space-y-2"
                onSubmit={(event) => {
                  event.preventDefault();
                  prepareQuestion();
                }}
              >
                <label htmlFor="ask-jul-question" className="block font-medium">
                  Your question
                </label>
                <textarea
                  id="ask-jul-question"
                  value={question}
                  disabled={busy}
                  maxLength={overviewQuery.data.limits.question_bytes}
                  onChange={(event) => {
                    setQuestion(event.target.value);
                    setQuestionID(undefined);
                  }}
                  className="min-h-24 w-full rounded-md border border-jul-border bg-jul-surface p-3 text-sm focus:outline-none focus:ring-2 focus:ring-jul-accent"
                  placeholder="For example: How do I start and validate a first reverse proxy?"
                />
                <p className="text-xs text-jul-muted">
                  {String(new TextEncoder().encode(question).length)} /{" "}
                  {String(overviewQuery.data.limits.question_bytes)} bytes. Recognizable
                  credentials, config, logs and support-bundle text are refused locally by Jul.
                </p>
                <div className="flex flex-wrap items-center gap-2">
                  <Button type="submit" variant="primary" disabled={busy}>
                    {busy ? "Working…" : "Prepare answer"}
                  </Button>
                  {busy && <Button onClick={cancelActiveRequest}>Cancel request</Button>}
                </div>
              </form>
            </>
          )}

          {preview && (
            <section
              aria-labelledby="ask-jul-review"
              className="space-y-4 rounded-md border border-jul-warning/50 bg-jul-warning/5 p-4"
            >
              <h2 id="ask-jul-review" className="text-lg font-semibold">
                Review before sending
              </h2>
              <p className="text-sm text-jul-muted">
                Nothing has been sent yet. Confirming sends only this question, the carried context
                and optional bounded finding categories below, public build facts and the listed
                documentation excerpts.
              </p>
              {earlierConversation()}
              <dl className="grid gap-2 text-sm sm:grid-cols-2">
                <div>
                  <dt className="text-jul-muted">Provider destination</dt>
                  <dd className="break-all">{preview.destination}</dd>
                </div>
                <div>
                  <dt className="text-jul-muted">Model</dt>
                  <dd>{preview.model}</dd>
                </div>
                <div>
                  <dt className="text-jul-muted">Credential owner</dt>
                  <dd>{preview.credential_owner}</dd>
                </div>
                <div>
                  <dt className="text-jul-muted">Jul build</dt>
                  <dd>
                    {preview.build.product} {preview.build.version} · {preview.build.commit}
                  </dd>
                </div>
              </dl>
              {!providerQuestionValid ? (
                <p role="alert" className="text-sm text-jul-danger">
                  Jul could not validate the exact outgoing request. It will not be sent.
                </p>
              ) : (
                <>
                  <div className="rounded-md border border-jul-border bg-jul-bg p-3">
                    <h3 className="font-medium">Exact question</h3>
                    <p className="mt-1 whitespace-pre-wrap text-sm">{preparedQuestion.question}</p>
                  </div>
                  {(preparedQuestion.conversation ?? []).map((turn, index) => (
                    <div
                      key={String(index)}
                      className="rounded-md border border-jul-border bg-jul-bg p-3"
                    >
                      <h3 className="font-medium">Carried turn {String(index + 1)}</h3>
                      <p className="mt-1 whitespace-pre-wrap text-sm">{turn.question}</p>
                      {turn.answer && (
                        <p className="mt-2 whitespace-pre-wrap text-sm text-jul-muted">
                          {turn.answer}
                        </p>
                      )}
                    </div>
                  ))}
                  {preparedQuestion.finding_context && (
                    <div className="rounded-md border border-jul-border bg-jul-bg p-3">
                      <h3 className="font-medium">Bounded Diagnose finding</h3>
                      <p className="mt-1 text-sm">
                        {preparedQuestion.finding_context.schema} ·{" "}
                        {preparedQuestion.finding_context.code} ·{" "}
                        {preparedQuestion.finding_context.conclusion} · freshness{" "}
                        {preparedQuestion.finding_context.freshness}
                      </p>
                      <ul className="mt-2 space-y-1 text-xs text-jul-muted">
                        {preparedQuestion.finding_context.evidence.map((item, index) => (
                          <li key={String(index)}>
                            {item.kind} · {item.source_id} · {item.fact_code}
                          </li>
                        ))}
                      </ul>
                    </div>
                  )}
                  <div className="space-y-2">
                    <h3 className="font-medium">
                      Documentation excerpts ({String(preview.request_bytes)} request bytes)
                    </h3>
                    {preparedQuestion.sources.map((source) => (
                      <details
                        key={source.topic_id}
                        className="rounded-md border border-jul-border bg-jul-bg p-3"
                      >
                        <summary className="cursor-pointer font-medium">
                          {source.topic_id} · {sourceRef(source.source, source.anchor)} ·{" "}
                          {String(new TextEncoder().encode(source.content).length)} bytes
                        </summary>
                        <div className="mt-3">
                          <MarkdownAnswer answer={source.content} />
                        </div>
                        <details className="mt-3 text-xs">
                          <summary className="cursor-pointer">Show exact source text sent</summary>
                          <pre className="mt-2 overflow-x-auto whitespace-pre-wrap break-words">
                            {source.content}
                          </pre>
                        </details>
                      </details>
                    ))}
                  </div>
                  <details className="rounded-md border border-jul-border bg-jul-bg p-3">
                    <summary className="cursor-pointer font-medium">
                      Build facts sent with request
                    </summary>
                    <p className="mt-2 text-sm text-jul-muted">
                      {preparedQuestion.build.product} {preparedQuestion.build.version} ·{" "}
                      {preparedQuestion.build.os}/{preparedQuestion.build.arch} · commit{" "}
                      <code>{preparedQuestion.build.commit}</code>
                    </p>
                    <p className="mt-1 text-xs text-jul-muted">
                      Documentation manifest <code>{preparedQuestion.build.manifest_digest}</code>
                    </p>
                    <ul className="mt-2 grid gap-1 pl-5 text-xs text-jul-muted sm:grid-cols-2">
                      {Object.entries(preparedQuestion.build.capabilities)
                        .sort(([left], [right]) => left.localeCompare(right))
                        .map(([name, included]) => (
                          <li key={name}>
                            {name}: {included ? "included" : "not included"}
                          </li>
                        ))}
                    </ul>
                  </details>
                </>
              )}
              <div className="flex flex-wrap gap-2">
                <Button
                  variant="primary"
                  disabled={busy || !providerQuestionValid}
                  onClick={() => void confirmSend(true)}
                >
                  {busy ? busyLabel : "Send to provider"}
                </Button>
                {busy ? (
                  <Button onClick={cancelActiveRequest}>Cancel request</Button>
                ) : (
                  <Button onClick={() => void confirmSend(false)}>Cancel</Button>
                )}
              </div>
            </section>
          )}

          {result && !preview && (
            <section
              aria-labelledby="ask-jul-result"
              aria-live="polite"
              className="space-y-3 rounded-md border border-jul-border bg-jul-surface p-4"
            >
              <h2 id="ask-jul-result" className="font-semibold">
                {result.status === "available" ? "Answer" : result.status.replaceAll("_", " ")}
              </h2>
              <p className="text-sm text-jul-muted">
                Provider egress: <code>{result.provider_egress.replaceAll("_", " ")}</code>
              </p>
              {earlierConversation(
                result.status === "clarification_needed" ? result.reason : undefined,
              )}
              {result.answer && <MarkdownAnswer answer={result.answer} />}
              {result.reason && <p className="text-sm text-jul-muted">Reason: {result.reason}</p>}
              {result.missing_capabilities && result.missing_capabilities.length > 0 && (
                <p className="text-sm">
                  This build does not include: {result.missing_capabilities.join(", ")}.
                </p>
              )}
              {result.guidance?.map((item) => (
                <details
                  key={item.topic_id}
                  className="rounded-md border border-jul-border p-3"
                  open
                >
                  <summary className="cursor-pointer font-medium">
                    {item.heading} · {sourceRef(item.source, item.anchor)}
                  </summary>
                  <div className="mt-2">
                    <MarkdownAnswer answer={item.excerpt} />
                  </div>
                </details>
              ))}
              {result.citations?.map((citation) => {
                // A dirty build's excerpt may differ from the commit, so only pinned sources link.
                const href = citation.source_pinned
                  ? sourceLink(citation.source, citation.anchor, citation.source_commit)
                  : undefined;
                const label = sourceRef(citation.source, citation.anchor);
                return (
                  <p key={citation.topic_id} className="text-xs text-jul-muted">
                    Source:{" "}
                    {href ? (
                      <a
                        className="underline"
                        href={href}
                        target="_blank"
                        rel="noopener noreferrer"
                      >
                        {label}
                      </a>
                    ) : (
                      label
                    )}{" "}
                    · {citationProvenance(citation)}
                  </p>
                );
              })}
              {result.suggestions && result.suggestions.length > 0 && (
                <div className="space-y-1">
                  <h3 className="text-sm font-medium">Try a suggested question</h3>
                  {result.suggestions.map((starter) => (
                    <Button
                      key={starter.id}
                      onClick={() => {
                        selectStarter(starter.id, starter.text);
                      }}
                    >
                      {starter.text}
                    </Button>
                  ))}
                </div>
              )}
            </section>
          )}
        </>
      )}

      {error && (
        <p role="alert" className="rounded-md border border-jul-danger/40 p-3 text-sm">
          {error}
        </p>
      )}
      {notice && (
        <p role="status" aria-live="polite" className="text-sm text-jul-muted">
          {notice}
        </p>
      )}
      <p className="text-xs text-jul-muted">
        Need a direct workflow? Use <code>jul help</code>, <code>jul check</code>, or the{" "}
        <a
          className="underline"
          href="https://github.com/victornife/jul/blob/main/docs/cli.md"
          target="_blank"
          rel="noopener noreferrer"
        >
          CLI reference
        </a>
        . Ask Jul never replaces validation, route simulation, status, plan, apply or recovery
        tools.
      </p>
    </div>
  );
}
