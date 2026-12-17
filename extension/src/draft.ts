// Drafting a long free-text answer ("Why this company?") through the Vani Apply
// Mac app, which runs `vani draft` with the owner's Claude budget. The request
// carries only the question label and the posting as shown on the page: no
// field values and nothing from the answer bank. A draft is never filled as a
// confident answer; the page shows it yellow, for review.
import { clean, clip } from "./guards";
import { bankIdentifyingWords, isPersonalQuestion, scrubJobInfo } from "./privacy";
import { NATIVE_HOST, type Transport, runAbortableTransport } from "./nativehost";
import type { Bank } from "./types";

export const MAX_QUESTION_CHARS = 1000;
export const MAX_DESCRIPTION_CHARS = 60_000; // vani draft and suggest take a posting up to 60,000 runes (draft.MaxPostingRunes)
export const MAX_COMPANY_CHARS = 200;
export const MAX_TITLE_CHARS = 300;
export const MIN_WORDS = 40;
export const MAX_WORDS = 400;
export const DEFAULT_WORDS = 180;
/** What one drafted word costs in characters, its space included (English prose runs near 5.5; this leaves room). */
export const CHARS_PER_WORD = 6.5;
/** A field allowing fewer characters than this cannot hold the shortest draft (MIN_WORDS words): it is a short-answer field. */
export const MIN_DRAFT_CHARS = Math.ceil(MIN_WORDS * CHARS_PER_WORD);

/**
 * The most words a draft may have to fit a field that allows `maxChars` characters, or undefined for
 * a field with no limit (the request then keeps its default length). A roomy field does not make the
 * draft longer than the default: the limit only ever shortens it. Never below MIN_WORDS, never above MAX_WORDS.
 */
export function maxWordsFor(maxChars: number | undefined): number | undefined {
  if (maxChars === undefined || !Number.isFinite(maxChars)) return undefined;
  return Math.min(MAX_WORDS, Math.max(MIN_WORDS, Math.min(DEFAULT_WORDS, Math.floor(maxChars / CHARS_PER_WORD))));
}
/** How many distinct wordings one question can ask for. 0 is the first draft. */
export const MAX_ATTEMPT = 8;
/** The host allows a draft up to 150 s; leave room for process start and the reply. */
export const DRAFT_TIMEOUT_MS = 160_000;
/** A reply longer than this is not a draft we asked for. */
const MAX_DRAFT_CHARS = 8000;

export interface JobInfo {
  company: string;
  title: string;
  description: string;
  /**
   * Where the posting says the job is, for local scoring. scrubJobInfo and every model request builder leave it out, so it
   * never reaches a model prompt; the popup's Track in Vani sends it to the local daemon's ingest, as the scraper's Track does.
   */
  location?: string;
}

export type DraftCode =
  | "bad_request" | "budget_exhausted" | "timeout" | "provider" | "empty_reply" | "ungrounded"
  | "config" | "kb" | "account" | "unsupported" | "unreachable" | "bad_reply" | "busy"
  | "truncated" | "refused" | "not_drafted" | "unavailable";

/** What an `ungrounded` refusal found unbacked (draft.Kind* in vani's internal/draft). */
export type UngroundedKind = "figure" | "years" | "credential" | "acronym";

export type DraftReply =
  | { ok: true; draft: string; model: string; evidenceItems: number }
  | { ok: false; code: DraftCode; error: string; kind?: UngroundedKind };

const UNGROUNDED_WHAT: Record<UngroundedKind, string> = {
  figure: "a figure (a number or a count)",
  years: "a number of years of experience",
  credential: "a credential (a degree, a certification or a licence)",
  acronym: "an acronym",
};
/** Years and credentials are checked against what you wrote; the rest also against the posting. */
const UNGROUNDED_WHERE: Record<UngroundedKind, string> = {
  figure: "your knowledge base or the posting",
  years: "your own records (knowledge base, target summary or notes)",
  credential: "your own records (knowledge base, target summary or notes)",
  acronym: "your knowledge base or the posting",
};

export function ungroundedKind(x: unknown): UngroundedKind | undefined {
  return typeof x === "string" && Object.hasOwn(UNGROUNDED_WHAT, x) ? (x as UngroundedKind) : undefined;
}

/** What to tell the user about a draft refused for something unbacked; the generic wording when vani did not say what. */
export function ungroundedHelp(kind?: UngroundedKind): string {
  const tail = "so Vani threw it away. Try again, or write this answer yourself.";
  if (!kind) return `The draft said something your records don't back (a figure, years of experience, a credential or an acronym), ${tail}`;
  return `The draft named ${UNGROUNDED_WHAT[kind]} that isn't in ${UNGROUNDED_WHERE[kind]}, ${tail}`;
}

const HOST_CODES: ReadonlySet<string> = new Set([
  "bad_request", "budget_exhausted", "timeout", "provider", "empty_reply", "ungrounded", "config", "kb", "account", "unsupported",
  "truncated", "refused", "not_drafted", "unavailable",
]);

/** What to tell the user for each failure. */
export const DRAFT_HELP: Record<DraftCode, string> = {
  bad_request: "The draft request was refused as malformed.",
  budget_exhausted: "Today's drafting budget is spent. Try again tomorrow or write this one yourself.",
  timeout: "The draft took too long. Try again.",
  provider: "The model provider returned an error. Try again later.",
  empty_reply: "The model returned an empty draft. Try again.",
  ungrounded: ungroundedHelp(),
  config: "Drafting isn't set up: Vani has no model or no model API key configured.",
  kb: "Vani couldn't read your knowledge base for evidence.",
  account: "anthropic-account couldn't start Vani with an Anthropic key. Pick an account in the Vani Apply app's Settings, or run anthropic-account doctor.",
  unsupported: "Drafting isn't available in Safari yet. Use Draft in the Vani Apply app.",
  unreachable: "The Vani Apply Mac app isn't reachable, so drafting is unavailable.",
  bad_reply: "The Mac app sent a reply that isn't a draft.",
  busy: "Another draft is still being written. Wait for it to finish.",
  truncated: "The model ran out of room before the draft was finished, so it was not used. Try again.",
  refused: "The model declined to write this answer. Write it yourself.",
  not_drafted: "Vani does not draft this question (work authorization or self-identification). Answer it yourself.",
  unavailable: "Vani could not read your Jarvis contacts, so this request was cancelled.",
};

/** What to tell the user for a failed reply: DRAFT_HELP, naming what was unbacked for an `ungrounded` one. */
export function draftHelp(r: Extract<DraftReply, { ok: false }>): string {
  return r.code === "ungrounded" ? ungroundedHelp(r.kind) : DRAFT_HELP[r.code];
}

/** The frame that was asked does not hold this question. */
export const DRAFT_FIELD_ABSENT = "That question is not on this page.";
/** A draft editor or a Suggest run is already open. */
export const DRAFT_FIELD_BUSY = "Finish or close the open draft first.";
/** No frame answered the request to start a draft. */
export const DRAFT_FIELD_NONE = "Vani is not running on this page.";
/** The label matches more than one field, and no ordinal said which. */
export const DRAFT_FIELD_AMBIGUOUS = "Two fields share that question. Use the row on the page for the one you want.";

/**
 * One error for a fan-out of `draftField` replies, or null when any frame started.
 * "Not on this page" loses to a real refusal (no posting, not a text field, already drafting).
 */
export function draftStartError(replies: readonly { ok?: boolean; error?: string }[]): string | null {
  if (replies.some(r => r.ok === true)) return null;
  for (const r of replies) {
    if (typeof r.error === "string" && r.error !== "" && r.error !== DRAFT_FIELD_ABSENT) return r.error;
  }
  if (replies.length === 0) return DRAFT_FIELD_NONE;
  return DRAFT_FIELD_ABSENT;
}

/**
 * The draft transport. A draft takes up to 150 s, longer than Chrome keeps an
 * idle service worker, and Chrome documents an open native port (not
 * sendNativeMessage) as keeping the worker alive. So Chrome gets a port per
 * draft, closed after the one reply. Safari's promise API answers at once
 * (drafting is unsupported there).
 */
export const draftTransport: Transport = (msg, timeoutMs) =>
  runAbortableTransport(timeoutMs, ctl => {
    if (globalThis.browser?.runtime?.sendNativeMessage) {
      globalThis.browser.runtime.sendNativeMessage(NATIVE_HOST, msg).then(
        v => ctl.resolve(v),
        e => ctl.reject(e instanceof Error ? e : new Error(String(e))),
      );
      return;
    }
    const port = chrome.runtime.connectNative(NATIVE_HOST);
    ctl.onCleanup(() => port.disconnect());
    port.onMessage.addListener(reply => {
      ctl.resolve(reply);
    });
    port.onDisconnect.addListener(() => {
      ctl.reject(new Error(chrome.runtime.lastError?.message ?? "native host disconnected"));
    });
    try {
      port.postMessage(msg);
    } catch (e) {
      ctl.reject(e instanceof Error ? e : new Error(String(e)));
    }
  });

/**
 * At most one draft in flight: each one spends real money and holds a model
 * call for up to 150 s, so a second click while one is running is refused,
 * not queued.
 */
export function createDrafter(transport: Transport = draftTransport, timeoutMs = DRAFT_TIMEOUT_MS) {
  let inFlight = false;
  return async (
    question: string,
    job: JobInfo,
    maxWords?: number,
    attempt?: number,
    bank?: Pick<Bank, "answers"> | null,
    contacts?: Readonly<Record<string, string>>,
  ): Promise<DraftReply> => {
    if (inFlight) return { ok: false, code: "busy", error: DRAFT_HELP.busy };
    inFlight = true;
    try {
      return await requestDraft(question, job, { maxWords, attempt, transport, timeoutMs, bank, contacts });
    } finally {
      inFlight = false;
    }
  };
}

/** The native request, or an error when there is nothing to draft for. */
export function buildDraftRequest(
  question: string,
  job: JobInfo,
  maxWords = DEFAULT_WORDS,
  attempt = 0,
  bank?: Pick<Bank, "answers"> | null,
  contacts?: Readonly<Record<string, string>>,
): { op: "draft"; request: object } {
  const idents = bankIdentifyingWords(bank, contacts);
  const q = clip(clean(question), MAX_QUESTION_CHARS);
  if (q.length < 3) throw new Error("this field has no readable question to draft an answer for");
  if (isPersonalQuestion(q, idents)) throw new Error("Vani does not draft personal or contact questions.");
  const scrubbed = scrubJobInfo(job, idents, MAX_COMPANY_CHARS, MAX_TITLE_CHARS, MAX_DESCRIPTION_CHARS);
  if (scrubbed.description.trim().length < 40) throw new Error("no job description was found on this page to draft from");
  const words = Number.isFinite(maxWords) ? Math.min(MAX_WORDS, Math.max(MIN_WORDS, Math.round(maxWords))) : DEFAULT_WORDS;
  if (!Number.isInteger(attempt) || attempt < 0 || attempt > MAX_ATTEMPT) throw new Error("attempt is out of range");
  const request: { question: string; job: { company: string; title: string; description: string }; max_words: number; attempt?: number } = {
    question: q,
    job: scrubbed,
    max_words: words,
  };
  // A first draft stays the request it always was. A later attempt is what makes temperature 0 write different prose.
  if (attempt > 0) request.attempt = attempt;
  return { op: "draft", request };
}

/** Strictly read the host's reply. Anything unexpected is a failure, never a draft. */
export function parseDraftReply(x: unknown): DraftReply {
  if (typeof x !== "object" || x === null || Array.isArray(x)) return { ok: false, code: "bad_reply", error: DRAFT_HELP.bad_reply };
  const r = x as Record<string, unknown>;
  if (typeof r.error === "string") {
    const code = typeof r.code === "string" && HOST_CODES.has(r.code) ? (r.code as DraftCode) : "provider";
    const kind = code === "ungrounded" ? ungroundedKind(r.kind) : undefined;
    return kind ? { ok: false, code, error: clip(r.error, 500), kind } : { ok: false, code, error: clip(r.error, 500) };
  }
  if (typeof r.draft !== "string" || r.draft.trim() === "" || r.draft.length > MAX_DRAFT_CHARS) {
    return { ok: false, code: "bad_reply", error: DRAFT_HELP.bad_reply };
  }
  const evidence = typeof r.evidence_items === "number" && Number.isSafeInteger(r.evidence_items) && r.evidence_items >= 0 ? r.evidence_items : 0;
  return { ok: true, draft: r.draft.trim(), model: typeof r.model === "string" ? clip(r.model, 100) : "", evidenceItems: evidence };
}

/** Ask the Mac app for a draft. Never throws: every failure comes back as a coded reply. */
export async function requestDraft(
  question: string,
  job: JobInfo,
  opts: {
    maxWords?: number;
    attempt?: number;
    transport?: Transport;
    timeoutMs?: number;
    bank?: Pick<Bank, "answers"> | null;
    contacts?: Readonly<Record<string, string>>;
  } = {},
): Promise<DraftReply> {
  let msg: { op: "draft"; request: object };
  try {
    msg = buildDraftRequest(question, job, opts.maxWords, opts.attempt ?? 0, opts.bank, opts.contacts);
  } catch (e) {
    return { ok: false, code: "bad_request", error: e instanceof Error ? e.message : String(e) };
  }
  const transport = opts.transport ?? draftTransport;
  const timeoutMs = opts.timeoutMs ?? DRAFT_TIMEOUT_MS;
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    const call = transport(msg, timeoutMs);
    const reply = transport === draftTransport
      ? await call
      : await Promise.race([
        call,
        new Promise<never>((_, reject) => { timer = setTimeout(() => reject(new Error("timed out")), timeoutMs); }),
      ]);
    return parseDraftReply(reply);
  } catch (e) {
    const timedOut = e instanceof Error && e.message === "timed out";
    return { ok: false, code: timedOut ? "timeout" : "unreachable", error: timedOut ? DRAFT_HELP.timeout : DRAFT_HELP.unreachable };
  } finally {
    if (timer !== undefined) clearTimeout(timer);
  }
}
