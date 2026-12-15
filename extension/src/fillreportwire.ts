// The fill report: what one Fill, page step, Submit, Review, Apply, Suggest, correction or undo learned about a form
// it could not finish, sent by the page (fillreport.ts builds it) through the background (which adds FillReportMeta
// from the browser's sender, never from the page) to the Mac app's fill-reports.jsonl, which `vani autofill issues`
// reads so a later version can be fixed against real pages.
//
// Never a value: a row holds the field's own page text (label, name and ids), its kind and widget, and why it was left.
// A label of a self-ID or secret field is never sent (cls says what it was). Page text is untrusted: every string
// here is cleaned (control and bidi characters, whitespace), scrubbed (emails, runs of 7+ digits) and clipped, and a
// reader frames it as data. validateFillReport is the one check, held to extension/test/vectors/fill-report.json
// together with the Mac app's copy (macos/Sources/VaniApplyKit/FillReports.swift).
import type { MatchVia } from "./types";

export const FILL_REPORT_V = 1;
/** Rows per report; a builder that has more sends the first MAX_ROWS and counts the rest in rowsDropped. */
export const MAX_ROWS = 80;
/** The report as JSON, in UTF-8 bytes. */
export const MAX_REPORT_BYTES = 32 * 1024;
/** Any one string as sent, in UTF-16 units, before cleaning: a longer one is refused, not clipped. */
export const MAX_RAW_CHARS = 8000;
export const MAX_LABEL = 200;
export const MAX_IDENT = 80;
export const MAX_MESSAGE = 200;
export const MAX_FRAMES = 5;
export const MAX_SLOW = 5;
export const MAX_ROUNDS = 8;
export const MAX_COUNT = 100_000;
export const MAX_MS = 600_000;
/** Most chunks one bank read can report: a bank at its cap needs a few dozen, this is far above that. */
export const MAX_BANK_CHUNKS = 1000;
/** Most meaning-check calls one report times (ms.similar); calls.similar counts every call, so a capped list shows as fewer. */
export const MAX_SIMILAR_CALLS = 16;

/**
 * What answered one meaning-check call, as the background saw it (simcache.ts createSimilarTimings):
 *   oneshot   the Mac app ran `vani answers similar` as a process of its own (it loads the model each time)
 *   resident  the agent's resident `vani answers serve` answered; warm says the model was already loaded
 *   fallback  the resident process failed and the Mac app ran the one-shot within the same call
 *   cache     the background's own cache answered (simcache.ts): no native call
 *   untimed   the reply carried no timing (an older Mac app, an error, an unreachable host)
 *   pending   still unanswered when the fill report was sent
 * A via this reader does not know (a newer build's) is kept as untimed, with its wall time only.
 */
export const SIMILAR_VIAS = ["oneshot", "resident", "fallback", "cache", "untimed", "pending"] as const;
export type SimilarVia = typeof SIMILAR_VIAS[number];

/** One meaning-check call: wall is the background's whole wait for it; native the time the Mac app spent in vani. */
export interface SimilarCall {
  via: SimilarVia;
  wall: number;
  native?: number;
  warm?: boolean;
}

export const TRIGGERS = ["fill", "step", "submit", "review", "apply", "suggest", "correction", "undo", "frames", "capture"] as const;
export const EXITS = ["done", "no_bank", "busy", "threw", "no_fields", "timeout"] as const;
export const ROW_REASONS = [
  // Fill's own reasons (fill.ts FillOutcome.reason, has_value excepted: a field that already held a value is not an issue)
  "no_match", "no_option", "untouchable", "manual", "detached", "not_run", "no_resume", "resume_unavailable", "refused",
  "no_cover", "cover_unavailable", "too_long",
  // filled, but the driver doubts it (FillOutcome.check)
  "check",
  // what the form audit still found (formaudit.ts MissedReason), at a step or at Submit
  "empty_required", "invalid", "unattached_file", "manual_action",
  // a value Fill wrote and still holds that the page marks invalid
  "rejected_value",
  // Review: a field the provider flagged, or a proposal that was not used; Apply: a proposal that did not take
  "review_flag", "review_unused", "apply_failed",
  // the person changed what Fill wrote, or undid the fill
  "corrected", "undone",
  // the capture (Submit, Next, Save) newly saved or changed the person's own answer to this field: a field an earlier
  // fill left as no_match, not_run or manual has since been answered (trigger "capture"; the reader hides the older rows)
  "learned",
  // a frame that did not answer the Fill fan-out
  "frame_no_answer",
] as const;
export const DETAILS = [
  "kept_not", "type_to_search", "not_run", "none_chosen", "no_pdf", "no_text", "page_refused",
  // a Workday prompt left undone (fill.ts PROMPT_CODE): the search found no choice that reads like the answer, or only categories;
  // the page was too slow to open or take the pick, the open choices would not close, or the field left the page
  "no_option_matched", "only_categories", "prompt_slow", "prompt_stuck", "prompt_gone",
  // a combobox left as it was (fill.ts): its list never showed an option; or Fill threw while driving the field
  "list_empty", "fill_error",
  // a combobox search the Fill's combobox budget or deadline cut short (the row says it was stopped, not that nothing matched)
  "search_slow",
] as const;
export const WIDGETS = ["native", "combobox", "aria-radio", "aria-checkbox", "contenteditable", "split-date", "split-phone", ""] as const;
export const CLASSES = ["standard", "self_id", "secret"] as const;
export const BANDS = ["high", "mid", "low"] as const;
export const MEANING_STATES = ["none", "ran", "down", "timeout"] as const;
export const VIAS: readonly MatchVia[] = ["signature", "autocomplete", "label", "intent", "fuzzy"];
export const SUBMIT_OUTCOMES = ["confirmed", "blocked", "unconfirmed", "aborted", "error"] as const;
export const SUBMIT_GATES = ["off", "audit", "controls", "readback", "cover", "unconfirmed", "pending"] as const;
export const CONFIRM_VIAS = ["mutation", "poll", "url", "redirect", "none"] as const;

export type Trigger = typeof TRIGGERS[number];
export type Exit = typeof EXITS[number];
export type RowReason = typeof ROW_REASONS[number];
export type Detail = typeof DETAILS[number];
export type WidgetName = typeof WIDGETS[number];
export type FieldClass = typeof CLASSES[number];
export type SubmitOutcome = typeof SUBMIT_OUTCOMES[number];
export type SubmitGateCode = typeof SUBMIT_GATES[number];
export type ConfirmVia = typeof CONFIRM_VIAS[number];

export interface SubmitReport {
  outcome: SubmitOutcome;
  gate?: SubmitGateCode;
  controls?: number;
  confirmVia?: ConfirmVia;
  confirmMs?: number;
  postClickMissed?: number;
}

export interface FillReportRow {
  reason: RowReason;
  kind: string;
  widget: WidgetName;
  /** standard, or the class whose label is withheld: then label is "". */
  cls: FieldClass;
  label: string;
  name: string;
  automationId: string;
  autocomplete: string;
  required: boolean;
  /** How many options the field lists (choice kinds); 0 otherwise. */
  options: number;
  via?: MatchVia;
  /** The match score as a band, never the score: high >= 0.9, mid >= 0.7, else low. */
  band?: typeof BANDS[number];
  detail?: Detail;
  /** The fill round (1-based) the row comes from. */
  round?: number;
  /** How long this field took to fill, in ms. */
  ms?: number;
}

export interface FillReport {
  v: 1;
  trigger: Trigger;
  exit: Exit;
  /** portal.ts PortalId, or "other". */
  portal: string;
  scan: { fields: number; capped: boolean; nodesCapped: boolean; unread: number };
  filled: number;
  /** Rows the builder had past MAX_ROWS: a capped report never reads as complete. */
  rowsDropped: number;
  rows: FillReportRow[];
  meaning?: { state: typeof MEANING_STATES[number]; omitted: number };
  ms?: {
    total: number; firstWrite: number;
    /** The page's whole wait for the bank: queue, messaging, the native call and the transfer. */
    bank: number;
    /** Of that, the time inside the Mac app's native calls (every get and getChunk, retries included), and how many replies (chunks) came back. Both or neither: absent when the read was not timed (an older build, the browser's own store). */
    bankNative?: number; bankChunks?: number;
    scan: number; meaning: number; contacts: number; choose: number; rounds: { fill: number; settle: number }[];
    /** The meaning check's calls of this fill, timed by the background (never by the page), at most MAX_SIMILAR_CALLS. */
    similar?: SimilarCall[];
  };
  calls?: { contacts: number; choose: number; similar: number };
  slow?: { widget: WidgetName; kind: string; ms: number; reason: RowReason | "filled" }[];
  error?: { name: string; message: string; at: string[] };
  submit?: SubmitReport;
}

/** What the background adds from the browser's sender and its own manifest; the page never names it. */
export interface FillReportMeta {
  host: string;
  topHost: string;
  version: string;
  build: string;
  /** Reports this worker could not deliver since the last one that was (an old Mac app, a refusal): a count, never the report. */
  dropped: number;
}

const isRecord = (x: unknown): x is Record<string, unknown> => typeof x === "object" && x !== null && !Array.isArray(x);
const strictInt = (x: unknown, max: number): number | null => typeof x === "number" && Number.isInteger(x) && x >= 0 && x <= max ? x : null;
const oneOf = <T extends string>(set: readonly T[], x: unknown): T | null => typeof x === "string" && (set as readonly string[]).includes(x) ? x as T : null;

const stripped = (cp: number): boolean =>
  cp <= 0x1f || (cp >= 0x7f && cp <= 0x9f) || (cp >= 0x200b && cp <= 0x200f) || (cp >= 0x202a && cp <= 0x202e)
  || (cp >= 0x2060 && cp <= 0x2069) || cp === 0xfeff || (cp >= 0xd800 && cp <= 0xdfff);
const blank = (cp: number): boolean =>
  cp === 0x20 || cp === 0xa0 || cp === 0x1680 || (cp >= 0x2000 && cp <= 0x200a) || cp === 0x2028 || cp === 0x2029
  || cp === 0x202f || cp === 0x205f || cp === 0x3000;
const EMAIL = /[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}/g;
const NUMBERISH = /\+?[0-9][0-9 ().-]{5,}[0-9]/g;
const IDENT = /^[A-Za-z0-9_.:\[\]-]*$/;

/**
 * Page text made safe to keep: control, zero-width and bidi characters and every kind of space become one space
 * (runs collapse, ends trimmed), emails become "[email]", a run holding 7 or more digits becomes "[number]", and the
 * result is clipped to `max` code points. The Mac app's FillReports.clean does exactly this (the vector pins both).
 */
export function cleanText(s: string, max: number): string {
  let out = "";
  let gap = false;
  for (const ch of s) {
    const cp = ch.codePointAt(0)!;
    if (stripped(cp) || blank(cp)) { gap = true; continue; }
    if (gap && out !== "") out += " ";
    gap = false;
    out += ch;
  }
  out = out.replace(EMAIL, "[email]").replace(NUMBERISH, m => (m.match(/[0-9]/g)?.length ?? 0) >= 7 ? "[number]" : m);
  return Array.from(out).slice(0, max).join("").replace(/ +$/, "");
}

/** A field attribute (name, automation id, autocomplete) cleaned, or "" when it holds anything an attribute id does not. */
export function cleanIdent(s: string): string {
  const c = cleanText(s, MAX_IDENT);
  return IDENT.test(c) ? c : "";
}

const utf8Bytes = (s: string): number => new TextEncoder().encode(s).length;
const onlyKeys = (o: Record<string, unknown>, allowed: readonly string[]): boolean => Object.keys(o).every(k => allowed.includes(k));
const rawString = (x: unknown): string | null => typeof x === "string" && x.length <= MAX_RAW_CHARS ? x : null;

const ROW_KEYS = ["reason", "kind", "widget", "cls", "label", "name", "automationId", "autocomplete", "required", "options", "via", "band", "detail", "round", "ms"] as const;
const REPORT_KEYS = ["v", "trigger", "exit", "portal", "scan", "filled", "rowsDropped", "rows", "meaning", "ms", "calls", "slow", "error", "submit"] as const;
const KIND = /^[a-z-]{0,32}$/;
const PORTAL = /^[a-z0-9_-]{1,32}$/;
const FRAME = /^[A-Za-z0-9_.-]{1,80}:[0-9]{1,7}:[0-9]{1,7}$/;
const ERROR_NAME = /^[A-Za-z]{1,40}$/;

function row(x: unknown): FillReportRow | null {
  if (!isRecord(x) || !onlyKeys(x, ROW_KEYS)) return null;
  const reason = oneOf(ROW_REASONS, x.reason);
  const widget = oneOf(WIDGETS, x.widget);
  const cls = oneOf(CLASSES, x.cls);
  const kind = typeof x.kind === "string" && KIND.test(x.kind) ? x.kind : null;
  const label = rawString(x.label), name = rawString(x.name), automationId = rawString(x.automationId), autocomplete = rawString(x.autocomplete);
  const options = strictInt(x.options, 10_000);
  if (reason === null || widget === null || cls === null || kind === null || label === null || name === null
    || automationId === null || autocomplete === null || typeof x.required !== "boolean" || options === null) return null;
  const out: FillReportRow = {
    reason, kind, widget, cls,
    label: cleanText(label, MAX_LABEL), name: cleanIdent(name), automationId: cleanIdent(automationId), autocomplete: cleanIdent(autocomplete),
    required: x.required, options,
  };
  // A withheld row stays withheld: a self-ID or secret field's text and attributes are never kept.
  if (cls !== "standard" && (out.label !== "" || out.name !== "" || out.automationId !== "" || out.autocomplete !== "")) return null;
  if (x.via !== undefined) { const v = oneOf(VIAS, x.via); if (v === null) return null; out.via = v; }
  if (x.band !== undefined) { const v = oneOf(BANDS, x.band); if (v === null) return null; out.band = v; }
  // A detail this reader does not know (a newer build's) costs the row its detail, not the row or the report.
  if (x.detail !== undefined) { const v = oneOf(DETAILS, x.detail); if (v !== null) out.detail = v; }
  if (x.round !== undefined) { const v = strictInt(x.round, MAX_ROUNDS); if (v === null || v === 0) return null; out.round = v; }
  if (x.ms !== undefined) { const v = strictInt(x.ms, MAX_MS); if (v === null) return null; out.ms = v; }
  return out;
}

function msBlock(x: unknown): FillReport["ms"] | null {
  const keys = ["total", "firstWrite", "bank", "scan", "meaning", "contacts", "choose", "rounds"] as const;
  if (!isRecord(x) || !onlyKeys(x, [...keys, "bankNative", "bankChunks", "similar"]) || !Array.isArray(x.rounds) || x.rounds.length > MAX_ROUNDS) return null;
  const n: Record<string, number> = {};
  for (const k of keys) {
    if (k === "rounds") continue;
    const v = strictInt(x[k], MAX_MS);
    if (v === null) return null;
    n[k] = v;
  }
  const rounds: { fill: number; settle: number }[] = [];
  for (const r of x.rounds) {
    if (!isRecord(r) || !onlyKeys(r, ["fill", "settle"])) return null;
    const fill = strictInt(r.fill, MAX_MS), settle = strictInt(r.settle, MAX_MS);
    if (fill === null || settle === null) return null;
    rounds.push({ fill, settle });
  }
  const out: NonNullable<FillReport["ms"]> = { total: n.total!, firstWrite: n.firstWrite!, bank: n.bank!, scan: n.scan!, meaning: n.meaning!, contacts: n.contacts!, choose: n.choose!, rounds };
  // The two bank-read fields come together: native time without a chunk count (or the reverse) is not a timed read.
  if (x.bankNative !== undefined || x.bankChunks !== undefined) {
    const native = strictInt(x.bankNative, MAX_MS), chunks = strictInt(x.bankChunks, MAX_BANK_CHUNKS);
    if (native === null || chunks === null || chunks === 0) return null;
    out.bankNative = native;
    out.bankChunks = chunks;
  }
  if (x.similar !== undefined) {
    if (!Array.isArray(x.similar) || x.similar.length === 0 || x.similar.length > MAX_SIMILAR_CALLS) return null;
    const calls: SimilarCall[] = [];
    for (const c of x.similar) { const v = similarCall(c); if (v === null) return null; calls.push(v); }
    out.similar = calls;
  }
  return out;
}

const VIA_SHAPE = /^[a-z_]{1,24}$/;

/**
 * One ms.similar entry as kept, or null. The fields each via carries are fixed: a native time only where the Mac app timed
 * the call, warm only for the resident process. An unknown via of the right shape becomes untimed (wall only).
 */
function similarCall(x: unknown): SimilarCall | null {
  if (!isRecord(x) || !onlyKeys(x, ["via", "wall", "native", "warm"]) || typeof x.via !== "string" || !VIA_SHAPE.test(x.via)) return null;
  const wall = strictInt(x.wall, MAX_MS);
  if (wall === null) return null;
  const via = oneOf(SIMILAR_VIAS, x.via);
  if (via === null) return { via: "untimed", wall };
  const timed = via === "oneshot" || via === "resident" || via === "fallback";
  if (!timed) return x.native === undefined && x.warm === undefined ? { via, wall } : null;
  const native = strictInt(x.native, MAX_MS);
  if (native === null) return null;
  if (via !== "resident") return x.warm === undefined ? { via, wall, native } : null;
  return typeof x.warm === "boolean" ? { via, wall, native, warm: x.warm } : null;
}

function submitBlock(x: unknown): SubmitReport | null {
  if (!isRecord(x) || !onlyKeys(x, ["outcome", "gate", "controls", "confirmVia", "confirmMs", "postClickMissed"])) return null;
  const outcome = oneOf(SUBMIT_OUTCOMES, x.outcome);
  if (outcome === null) return null;
  const out: Record<string, unknown> = { outcome };
  for (const [k, s] of [["gate", SUBMIT_GATES], ["confirmVia", CONFIRM_VIAS]] as const) {
    if (x[k] !== undefined) { const v = oneOf(s, x[k]); if (v === null) return null; out[k] = v; }
  }
  for (const [k, m] of [["controls", MAX_COUNT], ["confirmMs", MAX_MS], ["postClickMissed", MAX_COUNT]] as const) {
    if (x[k] !== undefined) { const v = strictInt(x[k], m); if (v === null) return null; out[k] = v; }
  }
  return out as unknown as SubmitReport;
}

/**
 * The report as kept, or null when anything in it is not what a builder sends: an unknown key at any level, a value
 * outside its set or bounds, a string over MAX_RAW_CHARS, more than MAX_ROWS rows, a withheld label that is not
 * empty, or JSON over MAX_REPORT_BYTES. One bad row refuses the whole report, never a silent skip.
 */
export function validateFillReport(raw: unknown): FillReport | null {
  if (!isRecord(raw) || !onlyKeys(raw, REPORT_KEYS) || raw.v !== FILL_REPORT_V) return null;
  let json: string;
  try { json = JSON.stringify(raw); } catch { return null; }
  if (utf8Bytes(json) > MAX_REPORT_BYTES) return null;
  const trigger = oneOf(TRIGGERS, raw.trigger);
  const exit = oneOf(EXITS, raw.exit);
  const portal = typeof raw.portal === "string" && PORTAL.test(raw.portal) ? raw.portal : null;
  const filled = strictInt(raw.filled, MAX_COUNT);
  const rowsDropped = strictInt(raw.rowsDropped, MAX_COUNT);
  if (trigger === null || exit === null || portal === null || filled === null || rowsDropped === null) return null;
  const s = raw.scan;
  if (!isRecord(s) || !onlyKeys(s, ["fields", "capped", "nodesCapped", "unread"])) return null;
  const fields = strictInt(s.fields, MAX_COUNT), unread = strictInt(s.unread, MAX_COUNT);
  if (fields === null || unread === null || typeof s.capped !== "boolean" || typeof s.nodesCapped !== "boolean") return null;
  if (!Array.isArray(raw.rows) || raw.rows.length > MAX_ROWS) return null;
  const rows: FillReportRow[] = [];
  for (const r of raw.rows) { const v = row(r); if (v === null) return null; rows.push(v); }
  const out: FillReport = { v: 1, trigger, exit, portal, scan: { fields, capped: s.capped, nodesCapped: s.nodesCapped, unread }, filled, rowsDropped, rows };
  if (raw.meaning !== undefined) {
    const m = raw.meaning;
    if (!isRecord(m) || !onlyKeys(m, ["state", "omitted"])) return null;
    const state = oneOf(MEANING_STATES, m.state), omitted = strictInt(m.omitted, MAX_COUNT);
    if (state === null || omitted === null) return null;
    out.meaning = { state, omitted };
  }
  if (raw.ms !== undefined) { const m = msBlock(raw.ms); if (m === null) return null; out.ms = m; }
  if (raw.calls !== undefined) {
    const c = raw.calls;
    if (!isRecord(c) || !onlyKeys(c, ["contacts", "choose", "similar"])) return null;
    const contacts = strictInt(c.contacts, MAX_COUNT), choose = strictInt(c.choose, MAX_COUNT), similar = strictInt(c.similar, MAX_COUNT);
    if (contacts === null || choose === null || similar === null) return null;
    out.calls = { contacts, choose, similar };
  }
  if (raw.slow !== undefined) {
    if (!Array.isArray(raw.slow) || raw.slow.length > MAX_SLOW) return null;
    const slow: NonNullable<FillReport["slow"]> = [];
    for (const x of raw.slow) {
      if (!isRecord(x) || !onlyKeys(x, ["widget", "kind", "ms", "reason"])) return null;
      const widget = oneOf(WIDGETS, x.widget), ms = strictInt(x.ms, MAX_MS);
      const kind = typeof x.kind === "string" && KIND.test(x.kind) ? x.kind : null;
      const reason = x.reason === "filled" ? "filled" as const : oneOf(ROW_REASONS, x.reason);
      if (widget === null || ms === null || kind === null || reason === null) return null;
      slow.push({ widget, kind, ms, reason });
    }
    out.slow = slow;
  }
  if (raw.error !== undefined) {
    const e = raw.error;
    if (!isRecord(e) || !onlyKeys(e, ["name", "message", "at"]) || !Array.isArray(e.at) || e.at.length > 10) return null;
    const message = rawString(e.message);
    if (message === null || !e.at.every(a => rawString(a) !== null)) return null;
    const name = typeof e.name === "string" && ERROR_NAME.test(e.name) ? e.name : "Error";
    out.error = { name, message: cleanText(message, MAX_MESSAGE), at: (e.at as string[]).filter(a => FRAME.test(a)).slice(0, MAX_FRAMES) };
  }
  if (raw.submit !== undefined) { const s = submitBlock(raw.submit); if (s === null) return null; out.submit = s; }
  return out;
}

const HOST = /^[a-z0-9.-]{1,253}$/;
const VERSION = /^[0-9]{1,5}(\.[0-9]{1,5}){0,3}$/;
const BUILD = /^[A-Za-z0-9._-]{0,40}$/;

/** The background's stamp as kept, or null: hostnames lower-cased and of hostname characters only, a dotted version, a short build id. */
export function validateFillReportMeta(raw: unknown): FillReportMeta | null {
  if (!isRecord(raw) || !onlyKeys(raw, ["host", "topHost", "version", "build", "dropped"])) return null;
  const host = typeof raw.host === "string" ? raw.host.toLowerCase() : "";
  const topHost = typeof raw.topHost === "string" ? raw.topHost.toLowerCase() : "";
  const dropped = strictInt(raw.dropped, 1_000_000);
  if (!HOST.test(host) || !HOST.test(topHost) || typeof raw.version !== "string" || !VERSION.test(raw.version)
    || typeof raw.build !== "string" || !BUILD.test(raw.build) || dropped === null) return null;
  return { host, topHost, version: raw.version, build: raw.build, dropped };
}

// --- FillTraceV2 (v: 2) local-first diagnostic trace schema --------------------------------------

export const FILL_TRACE_V2 = 2 as const;
export const MAX_TRACE_V2_BYTES = 512 * 1024;
export const MAX_TRACE_V2_FIELDS = 500;

export const ATTEMPT_ACTIONS = ["set", "skipped", "conflict", "retried"] as const;
export type AttemptAction = typeof ATTEMPT_ACTIONS[number];

export const VALUE_KINDS = ["empty", "short-text", "long-text", "email", "phone", "date", "choice", "file", "number", "url"] as const;
export type ValueKind = typeof VALUE_KINDS[number];

export const LENGTH_CLASSES = ["0", "1-10", "11-50", "51-200", "201+"] as const;
export type LengthClass = typeof LENGTH_CLASSES[number];

export const FAILURE_REASON_CODES = [
  "selector-miss",
  "mapping-miss",
  "validation-error",
  "overwritten",
  "timeout",
  "unsupported-widget",
] as const;
export type FailureReasonCode = typeof FAILURE_REASON_CODES[number];

export interface FieldSelectorSet {
  index: number;
  primary: string;
  fallbacks: string[];
  framePath?: number[];
  shadowPath?: string[];
}

export interface RedactedDomSnapshot {
  html: string;
  domFingerprint: string;
  nodeCount: number;
  truncated: boolean;
}

export interface FieldInventoryItem {
  index: number;
  kind: string;
  widget: WidgetName;
  cls: FieldClass;
  tagName?: string;
  inputType?: string;
  ariaRole?: string;
  label: string;
  accessibleName?: string;
  visibleLabel?: string;
  placeholder?: string;
  helpText?: string;
  name: string;
  automationId: string;
  autocomplete: string;
  required: boolean;
  disabled: boolean;
  options: string[];
  sectionName?: string;
  repeatIndex?: number;
  entry?: { section: string; n: number; repeated?: true };
  framePath?: number[];
  shadowPath?: string[];
  selectors?: { primary: string; fallbacks: string[] };
  provenance?: {
    status: "mapped" | "unmapped" | "ambiguous";
    targetKey?: string;
    score?: number;
    rule?: MatchVia;
    runnerUp?: { key: string; via: MatchVia; score: number };
  };
}

export interface FillAttemptTrace {
  fieldIndex: number;
  round: number;
  action: AttemptAction;
  filled: boolean;
  reason?: RowReason | "has_value" | "disabled";
  failureCode?: FailureReasonCode;
  valueKind: ValueKind;
  lengthClass: LengthClass;
  events: string[];
  readback: "kept" | "empty" | "lost" | "drafted" | "unverified";
  via?: MatchVia;
  score?: number;
  ms: number;
}

export interface FillTraceV2 {
  v: 2;
  schemaVersion: 2;
  extensionVersion: string;
  build?: string;
  id: string;
  createdAt: string;
  trigger: Trigger;
  exit: Exit;
  portal: string;
  host?: string;
  pageId?: string;
  stepInfo?: { currentStep: number; totalSteps: number; stepName?: string };
  domFingerprint?: string;
  scan: { fields: number; disabled: number; capped: boolean; nodesCapped: boolean; unread: number };
  filled: number;
  inventory: FieldInventoryItem[];
  attempts: FillAttemptTrace[];
  ms?: FillReport["ms"];
  calls?: FillReport["calls"];
}

export interface DiagnosticBundle {
  bundleVersion: 1;
  exportedAt: string;
  extensionVersion: string;
  schemaVersion: 2;
  trace: FillTraceV2;
  snapshot?: RedactedDomSnapshot;
  privacyAttestation: {
    passed: boolean;
    checkedAt: string;
    checksRun: string[];
    violations: Array<{ kind: string; detail: string }>;
  };
}

/** Validate a FillTraceV2 payload before storing in IndexedDB or exporting. Returns null if malformed or oversized. */
export function validateFillTraceV2(raw: unknown): FillTraceV2 | null {
  if (!isRecord(raw) || raw.v !== FILL_TRACE_V2 || raw.schemaVersion !== FILL_TRACE_V2) return null;
  if (oneOf(TRIGGERS, raw.trigger) === null || oneOf(EXITS, raw.exit) === null || typeof raw.portal !== "string" || !PORTAL.test(raw.portal)) return null;
  if (typeof raw.id !== "string" || !raw.id || raw.id.length > 80 || typeof raw.createdAt !== "string" || raw.createdAt.length > 40 || typeof raw.extensionVersion !== "string" || raw.extensionVersion.length > 32) return null;
  if (!Array.isArray(raw.inventory) || raw.inventory.length > MAX_TRACE_V2_FIELDS || !Array.isArray(raw.attempts) || raw.attempts.length > MAX_TRACE_V2_FIELDS * 4) return null;
  if (!isRecord(raw.scan) || typeof raw.scan.fields !== "number" || typeof raw.filled !== "number" || raw.filled < 0 || raw.filled > MAX_COUNT) return null;
  try { if (utf8Bytes(JSON.stringify(raw)) > MAX_TRACE_V2_BYTES) return null; } catch { return null; }
  return raw as unknown as FillTraceV2;
}

