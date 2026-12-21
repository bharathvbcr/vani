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

export const FILL_REPORT_V = 2;
export const MAX_ROWS_V1 = 80;
/** Rows per v2 report; a builder that has more keeps priority rows up to MAX_ROWS and counts the rest in rowsDropped. */
export const MAX_ROWS = 250;
export const MAX_REPORT_BYTES_V1 = 32 * 1024;
/** The v2 report as JSON, in UTF-8 bytes. */
export const MAX_REPORT_BYTES = 64 * 1024;
export const maxReportBytesFor = (v: number): number => (v === 1 ? MAX_REPORT_BYTES_V1 : MAX_REPORT_BYTES);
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
export const ROW_REASONS_V1 = [
  // Fill's own reasons (fill.ts FillOutcome.reason, has_value excepted in v1)
  "no_match", "no_option", "untouchable", "manual", "detached", "not_run", "no_resume", "resume_unavailable", "refused",
  "no_cover", "cover_unavailable", "too_long",
  // filled, but the driver doubts it (FillOutcome.check)
  "check",
  // what the form audit still found (formaudit.ts MissedReason), at a step or at Submit
  "empty_required", "invalid", "unattached_file", "manual_action", "challenge_gate",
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
export const ROW_REASONS = [...ROW_REASONS_V1, "filled", "has_value"] as const;
export const ROUND_STOPS = ["max_rounds", "budget", "quiet", "nothing_new"] as const;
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
export const SUBMIT_GATES = ["off", "audit", "controls", "readback", "cover", "unconfirmed", "pending", "challenge"] as const;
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
export type RoundStopReason = typeof ROUND_STOPS[number];

export interface RoundDetail {
  scanned: number;
  untried: number;
  filled: number;
  mutated: boolean;
  stop?: RoundStopReason;
  fillMs: number;
  settleMs: number;
}

export interface FrameTopology {
  frames: number;
  crossOrigin: number;
  shadowRoots: number;
}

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
  /** v2: repeating section label/id (withheld for non-standard classes). */
  section?: string;
  /** v2: 1-based entry index within a repeating section. */
  entryIndex?: number;
  /** v2: 0-based field position within the round scan. */
  fieldIndex?: number;
}

export interface FillReport {
  v: 1 | 2;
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
  /** v2: opaque correlation id issued by background on fillRun. */
  attemptId?: string;
  /** v2: bounded per-round scan and mutation transitions. */
  roundsDetail?: RoundDetail[];
  /** v2: frame and shadow root topology for the fill. */
  frameTopology?: FrameTopology;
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

const ROW_KEYS_V1 = ["reason", "kind", "widget", "cls", "label", "name", "automationId", "autocomplete", "required", "options", "via", "band", "detail", "round", "ms"] as const;
const ROW_KEYS_V2 = [...ROW_KEYS_V1, "section", "entryIndex", "fieldIndex"] as const;
const REPORT_KEYS_V1 = ["v", "trigger", "exit", "portal", "scan", "filled", "rowsDropped", "rows", "meaning", "ms", "calls", "slow", "error", "submit"] as const;
const REPORT_KEYS_V2 = [...REPORT_KEYS_V1, "attemptId", "roundsDetail", "frameTopology"] as const;
const KIND = /^[a-z-]{0,32}$/;
const PORTAL = /^[a-z0-9_-]{1,32}$/;
const FRAME = /^[A-Za-z0-9_.-]{1,80}:[0-9]{1,7}:[0-9]{1,7}$/;
const ERROR_NAME = /^[A-Za-z]{1,40}$/;
const ATTEMPT_ID = /^[A-Za-z0-9_-]{1,64}$/;

function row(x: unknown, v: 1 | 2): FillReportRow | null {
  if (!isRecord(x) || !onlyKeys(x, v === 2 ? ROW_KEYS_V2 : ROW_KEYS_V1)) return null;
  const reason = oneOf(v === 2 ? ROW_REASONS : ROW_REASONS_V1, x.reason);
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
  if (x.via !== undefined) { const val = oneOf(VIAS, x.via); if (val === null) return null; out.via = val; }
  if (x.band !== undefined) { const val = oneOf(BANDS, x.band); if (val === null) return null; out.band = val; }
  // A detail this reader does not know (a newer build's) costs the row its detail, not the row or the report.
  if (x.detail !== undefined) { const val = oneOf(DETAILS, x.detail); if (val !== null) out.detail = val; }
  if (x.round !== undefined) { const val = strictInt(x.round, MAX_ROUNDS); if (val === null || val === 0) return null; out.round = val; }
  if (x.ms !== undefined) { const val = strictInt(x.ms, MAX_MS); if (val === null) return null; out.ms = val; }
  if (v === 2) {
    if (x.section !== undefined) {
      const sec = rawString(x.section);
      if (sec === null) return null;
      const cleaned = cleanText(sec, MAX_IDENT);
      if (cls !== "standard" && cleaned !== "") return null;
      out.section = cleaned;
    }
    if (x.entryIndex !== undefined) { const val = strictInt(x.entryIndex, MAX_COUNT); if (val === null) return null; out.entryIndex = val; }
    if (x.fieldIndex !== undefined) { const val = strictInt(x.fieldIndex, MAX_COUNT); if (val === null) return null; out.fieldIndex = val; }
  }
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

function roundDetailBlock(x: unknown): RoundDetail[] | null {
  if (!Array.isArray(x) || x.length > MAX_ROUNDS) return null;
  const out: RoundDetail[] = [];
  for (const item of x) {
    if (!isRecord(item) || !onlyKeys(item, ["scanned", "untried", "filled", "mutated", "stop", "fillMs", "settleMs"])) return null;
    const scanned = strictInt(item.scanned, MAX_COUNT), untried = strictInt(item.untried, MAX_COUNT);
    const filled = strictInt(item.filled, MAX_COUNT), fillMs = strictInt(item.fillMs, MAX_MS), settleMs = strictInt(item.settleMs, MAX_MS);
    if (scanned === null || untried === null || filled === null || typeof item.mutated !== "boolean" || fillMs === null || settleMs === null) return null;
    const rd: RoundDetail = { scanned, untried, filled, mutated: item.mutated, fillMs, settleMs };
    if (item.stop !== undefined) { const st = oneOf(ROUND_STOPS, item.stop); if (st === null) return null; rd.stop = st; }
    out.push(rd);
  }
  return out;
}

function frameTopologyBlock(x: unknown): FrameTopology | null {
  if (!isRecord(x) || !onlyKeys(x, ["frames", "crossOrigin", "shadowRoots"])) return null;
  const frames = strictInt(x.frames, MAX_COUNT), crossOrigin = strictInt(x.crossOrigin, MAX_COUNT), shadowRoots = strictInt(x.shadowRoots, MAX_COUNT);
  return frames !== null && crossOrigin !== null && shadowRoots !== null ? { frames, crossOrigin, shadowRoots } : null;
}

/**
 * The report as kept, or null when anything in it is not what a builder sends: an unknown key at any level, a value
 * outside its set or bounds, a string over MAX_RAW_CHARS, more than the version's max rows, a withheld label that is not
 * empty, or JSON over the version's byte cap. One bad row refuses the whole report, never a silent skip.
 */
export function validateFillReport(raw: unknown): FillReport | null {
  if (!isRecord(raw) || (raw.v !== 1 && raw.v !== 2)) return null;
  const v: 1 | 2 = raw.v;
  if (!onlyKeys(raw, v === 2 ? REPORT_KEYS_V2 : REPORT_KEYS_V1)) return null;
  let json: string;
  try { json = JSON.stringify(raw); } catch { return null; }
  if (utf8Bytes(json) > maxReportBytesFor(v)) return null;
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
  if (!Array.isArray(raw.rows) || raw.rows.length > (v === 2 ? MAX_ROWS : MAX_ROWS_V1)) return null;
  const rows: FillReportRow[] = [];
  for (const r of raw.rows) { const checked = row(r, v); if (checked === null) return null; rows.push(checked); }
  const out: FillReport = { v, trigger, exit, portal, scan: { fields, capped: s.capped, nodesCapped: s.nodesCapped, unread }, filled, rowsDropped, rows };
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
      const reason = x.reason === "filled" ? "filled" as const : oneOf(v === 2 ? ROW_REASONS : ROW_REASONS_V1, x.reason);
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
  if (raw.submit !== undefined) { const sub = submitBlock(raw.submit); if (sub === null) return null; out.submit = sub; }
  if (v === 2) {
    if (raw.attemptId !== undefined) {
      if (typeof raw.attemptId !== "string" || !ATTEMPT_ID.test(raw.attemptId)) return null;
      out.attemptId = raw.attemptId;
    }
    if (raw.roundsDetail !== undefined) { const rd = roundDetailBlock(raw.roundsDetail); if (rd === null) return null; out.roundsDetail = rd; }
    if (raw.frameTopology !== undefined) { const ft = frameTopologyBlock(raw.frameTopology); if (ft === null) return null; out.frameTopology = ft; }
  }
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
