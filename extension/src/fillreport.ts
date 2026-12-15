// The pure half of the fill report (fillreportwire.ts is the contract): rows from what Fill and the form audit found,
// the personal-value scrub, the error summary and the report builder. Nothing here reads a value from a page: a row
// holds the field's own page text, its kind and widget, and why it was left. No DOM global is touched.
import { classify } from "./classify";
import { bankIdentifyingWords, camelWords, holdsIdentifying, residenceWording } from "./privacy";
import { personalShape, personalWording } from "./legal";
import { autocompleteKey } from "./normalize";
import { NOT_RUN_NOTE } from "./contacts";
import type { FieldRef } from "./extract";
import { KEPT_NOT, NO_COVER_CHOSEN, NO_PDF, NO_TEXT, PAGE_REFUSED_COVER, PAGE_REFUSED_FILE, TYPE_TO_SEARCH, classifyLength, classifyValueKind, type FillCalls, type FillOutcome } from "./fill";
import type { FormAuditReport } from "./formaudit";
import {
  BANDS, MAX_BANK_CHUNKS, MAX_FRAMES, MAX_LABEL, MAX_MESSAGE, MAX_COUNT, MAX_MS, MAX_REPORT_BYTES, MAX_ROUNDS, MAX_ROWS, MAX_SLOW, WIDGETS,
  cleanIdent, cleanText, validateFillReport, validateFillTraceV2,
  type AttemptAction, type Detail, type Exit, type FailureReasonCode, type FieldClass, type FieldInventoryItem, type FieldSelectorSet,
  type FillAttemptTrace, type FillReport, type FillReportRow, type FillTraceV2, type RowReason, type SubmitReport, type Trigger, type WidgetName,
} from "./fillreportwire";
import { provenanceOf } from "./match";
import type { RoundStats } from "./rounds";
import type { Bank, FieldInfo, Match, MatchVia } from "./types";

/** Values scrubbed from one label, and the longest value taken as one. */
const MAX_PERSONAL = 200;
const MAX_PERSONAL_CHARS = 200;
const MIN_PERSONAL_CHARS = 3;
/** A label is clipped to this before scrubbing, so a huge one costs a bounded scan. */
const SCRUB_INPUT = 2000;

/** The Detail a FillOutcome.detail free text stands for, or undefined. The text itself is never passed on. */
export function detailOf(text: string | undefined): Detail | undefined {
  if (typeof text !== "string" || text === "") return undefined;
  if (text === KEPT_NOT) return "kept_not";
  if (text === TYPE_TO_SEARCH) return "type_to_search";
  if (text.includes(NOT_RUN_NOTE)) return "not_run";
  if (text === NO_COVER_CHOSEN) return "none_chosen";
  if (text === NO_PDF) return "no_pdf";
  if (text === NO_TEXT) return "no_text";
  if (text === PAGE_REFUSED_FILE || text === PAGE_REFUSED_COVER) return "page_refused";
  return undefined;
}

const escapeRe = (s: string): string => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

/**
 * Each of `values` (trimmed, 3 to 200 characters, at most 200 of them, longest first) found in `text` as a whole word,
 * in any case, becomes "[you]". "Ada" is not found in "Adapt".
 */
export function scrubPersonal(text: string, values: readonly string[]): string {
  return scrubValues(text, values, "[you]", MAX_PERSONAL);
}

/** Saved answer values scrubbed from one error message, at most this many of them, longest first. */
const MAX_ANSWER_VALUES = 1000;

/** scrubPersonal with its own token and bound: each value (3 to 200 characters, trimmed, at most `max` of them) found as a whole word becomes `token`. */
function scrubValues(text: string, values: readonly string[], token: string, max: number): string {
  if (values.includes(IDENT_OVERFLOW)) return "";
  const seen = new Set<string>();
  const kept: string[] = [];
  for (const v of values.slice(0, max)) {
    if (typeof v !== "string") continue;
    const t = v.trim();
    if (t.length < MIN_PERSONAL_CHARS || t.length > MAX_PERSONAL_CHARS) continue;
    const k = t.toLowerCase();
    if (seen.has(k)) continue;
    seen.add(k);
    kept.push(t);
  }
  kept.sort((a, b) => b.length - a.length);
  let out = text;
  for (const v of kept) {
    out = out.replace(new RegExp("(?<![\\p{L}\\p{N}])" + escapeRe(v) + "(?![\\p{L}\\p{N}])", "giu"), () => token);
  }
  return out;
}

/** Every value of every saved answer, as strings, for scrubbing what a thrown error says: at most MAX_ANSWER_VALUES, no bank gives none. */
export function bankAnswerValues(bank: Bank | null): string[] {
  const out: string[] = [];
  if (!bank) return out;
  for (const a of Object.values(bank.answers)) {
    if (!Array.isArray(a?.value)) continue;
    for (const v of a.value) {
      if (typeof v === "string" && out.length < MAX_ANSWER_VALUES) out.push(v);
    }
  }
  return out;
}

/**
 * Identifying words that must never stay in a kept label or attribute: every identifying answer from the bank
 * (via bankIdentifyingWords) plus each contact text the page fetched during this fill. Preserves IDENT_OVERFLOW
 * so holdsIdentifying fails closed when the identifying-word bound is exceeded.
 */
export function personalValues(input: { bank: Bank | null; contacts: readonly string[] }): string[] {
  const contactMap: Record<string, string> = {};
  let n = 0;
  for (const c of input.contacts) {
    if (typeof c !== "string" || c.trim() === "") continue;
    if (n >= MAX_PERSONAL) break;
    contactMap[`full name ${n++}`] = c;
  }
  return bankIdentifyingWords(input.bank, n > 0 ? contactMap : undefined);
}

export interface RowExtra { label?: string; via?: MatchVia; score?: number; detail?: string; /** A Detail already named by the driver (a Workday prompt's), which the free text cannot be matched to. */ code?: Detail; /** How many options a combobox showed while it was filled (the page had none to scan). */ options?: number; round?: number; ms?: number }

const bandOf = (score: number): typeof BANDS[number] => score >= 0.9 ? "high" : score >= 0.7 ? "mid" : "low";
const clampInt = (x: unknown, min: number, max: number): number => {
  const n = typeof x === "number" && Number.isFinite(x) ? Math.round(x) : 0;
  return Math.min(max, Math.max(min, n));
};
const KIND = /^[a-z-]{0,32}$/;
const MAX_PERSONAL_CHECK_CHARS = 1000;
const MAX_IDENT_WORDS = 2000;
const IDENT_OVERFLOW = "\u0000overflow";

/** Normalize personal values into whole-word tokens for holdsIdentifying, preserving the overflow sentinel. */
function identWordsFor(personal: readonly string[]): string[] {
  if (personal.includes(IDENT_OVERFLOW)) return [IDENT_OVERFLOW];
  const seen = new Set<string>();
  const out: string[] = [];
  for (const v of personal.slice(0, MAX_IDENT_WORDS)) {
    if (typeof v !== "string") continue;
    const w = v.normalize("NFKD").replace(/\p{M}+/gu, "").toLowerCase().replace(/[^\p{L}\p{N}]+/gu, " ").trim();
    if (w.length < MIN_PERSONAL_CHARS || w.length > MAX_PERSONAL_CHARS || seen.has(w)) continue;
    seen.add(w);
    out.push(w);
  }
  return out;
}

/** Whether a text carries any personal wording, residence wording, contact shape, or identifying value. */
function personalSignal(text: string, idents: readonly string[]): boolean {
  if (text === "") return false;
  return personalWording(text) || residenceWording(text) || personalShape(text) || holdsIdentifying(text, idents);
}

/** One row for a field Fill, the audit or a later step could not finish. Never a value; label, name, automationId and autocomplete are withheld on any non-standard or personal signal. */
export function rowOf(ref: { info: FieldInfo; widget?: string } | undefined, reason: RowReason, extra: RowExtra, personal: readonly string[]): FillReportRow {
  const info = ref?.info;
  const kindRaw = typeof info?.kind === "string" ? info.kind : "";
  const labelRaw = typeof (info ? info.label : extra.label) === "string" ? (info ? info.label : extra.label) as string : "";
  const name = typeof info?.name === "string" ? info.name : "";
  const automationIdRaw = typeof info?.automationId === "string" ? info.automationId : "";
  const autocomplete = typeof info?.autocomplete === "string" ? info.autocomplete : "";
  const cls = classify({ kind: (kindRaw || "other") as NonNullable<typeof info>["kind"], label: labelRaw, name, autocomplete });
  const widget: WidgetName = ref?.widget !== undefined && (WIDGETS as readonly string[]).includes(ref.widget) ? ref.widget as WidgetName : "";
  const idents = identWordsFor(personal);
  const labelCheck = labelRaw.slice(0, MAX_PERSONAL_CHECK_CHARS);
  const acMeaning = autocomplete !== "" ? autocompleteKey(autocomplete) : "";
  const withheld = cls !== "standard"
    || personalSignal(labelCheck, idents)
    || personalSignal(name, idents)
    || personalSignal(camelWords(name), idents)
    || personalSignal(automationIdRaw, idents)
    || personalSignal(camelWords(automationIdRaw), idents)
    || personalSignal(autocomplete, idents)
    || personalSignal(camelWords(autocomplete), idents)
    || (acMeaning !== "" && personalSignal(acMeaning, idents));
  const label = withheld
    ? ""
    : cleanText(scrubPersonal(cleanText(labelRaw, SCRUB_INPUT), personal), MAX_LABEL);
  const out: FillReportRow = {
    reason,
    kind: KIND.test(kindRaw) ? kindRaw : "",
    widget,
    cls,
    label,
    name: withheld ? "" : cleanIdent(name),
    automationId: withheld ? "" : cleanIdent(automationIdRaw),
    autocomplete: withheld ? "" : cleanIdent(autocomplete),
    required: info?.required === true,
    options: clampInt(Math.max(Array.isArray(info?.options) ? info.options.length : 0, extra.options ?? 0), 0, 10_000),
  };
  if (extra.via !== undefined) out.via = extra.via;
  if (typeof extra.score === "number" && Number.isFinite(extra.score)) out.band = bandOf(extra.score);
  const d = detailOf(extra.detail) ?? extra.code;
  if (d !== undefined) out.detail = d;
  if (extra.round !== undefined) out.round = clampInt(extra.round, 1, MAX_ROUNDS);
  if (extra.ms !== undefined) out.ms = clampInt(extra.ms, 0, MAX_MS);
  return out;
}

export interface FillPair { ref: FieldRef; outcome: FillOutcome; round: number; ms: number }

const reasonOf = (o: FillOutcome): RowReason | "has_value" => o.reason ?? "no_match";

/** A row for every outcome that was not filled (except has_value), and a "check" row for every filled one the driver doubts. */
export function rowsFromFill(pairs: readonly FillPair[], personal: readonly string[]): FillReportRow[] {
  const rows: FillReportRow[] = [];
  for (const { ref, outcome, round, ms } of pairs) {
    const extra: RowExtra = { round, ms, ...(outcome.via ? { via: outcome.via } : {}), ...(outcome.score !== undefined ? { score: outcome.score } : {}), ...(outcome.detail ? { detail: outcome.detail } : {}), ...(outcome.code ? { code: outcome.code } : {}), ...(outcome.options !== undefined ? { options: outcome.options } : {}) };
    if (outcome.filled) {
      if (outcome.check === true) rows.push(rowOf(ref, "check", extra, personal));
      continue;
    }
    const reason = reasonOf(outcome);
    if (reason === "has_value") continue;
    rows.push(rowOf(ref, reason, extra, personal));
  }
  return rows;
}

/** One row per entry the form audit found missed. A field Fill wrote (held) that the page marks invalid is a rejected_value. */
export function rowsFromAudit(refs: readonly FieldRef[], audit: FormAuditReport, personal: readonly string[], opts: { held?: (ref: FieldRef) => boolean } = {}): FillReportRow[] {
  const rows: FillReportRow[] = [];
  for (const m of audit.missed) {
    const ref = refs[m.refIndex];
    const reason: RowReason = ref && m.reason === "invalid" && opts.held?.(ref) === true ? "rejected_value" : m.reason;
    rows.push(rowOf(ref, reason, { label: m.label }, personal));
  }
  return rows;
}

const FRAME_AT = /(?:chrome|safari-web)-extension:\/\/[^\s()]*\/([A-Za-z0-9_.-]{1,80}):([0-9]{1,7}):([0-9]{1,7})/;

/** An error as a report keeps it: its class name (letters), a cleaned message, and up to 5 "file.js:line:col" frames from the extension's own code. */
export function errorOf(e: unknown, values: readonly string[] = []): NonNullable<FillReport["error"]> {
  let name = "Error";
  let message = "";
  let stack = "";
  try {
    if (typeof e === "object" && e !== null) {
      const rec = e as { name?: unknown; message?: unknown; stack?: unknown; constructor?: { name?: unknown } };
      const cand = e instanceof Error && typeof rec.constructor?.name === "string" ? rec.constructor.name : typeof rec.name === "string" ? rec.name : "";
      if (/^[A-Za-z]{1,40}$/.test(cand)) name = cand;
      if (typeof rec.message === "string") message = rec.message;
      if (typeof rec.stack === "string") stack = rec.stack.slice(0, 20_000);
    } else if (e !== undefined && e !== null) {
      message = String(e);
    }
  } catch { /* a hostile getter: keep the defaults */ }
  const at: string[] = [];
  for (const line of stack.split("\n")) {
    if (at.length >= MAX_FRAMES) break;
    const m = FRAME_AT.exec(line);
    if (m) at.push(`${m[1]}:${m[2]}:${m[3]}`);
  }
  // A DOM or driver error can quote the value it was handed: every saved value is scrubbed before the message is clipped.
  return { name, message: cleanText(scrubValues(message.slice(0, 2000), values, "[value]", MAX_ANSWER_VALUES), MAX_MESSAGE), at };
}

/** The n slowest fields: widget, kind, ms and whether they were filled or why not. */
export function slowest(pairs: readonly FillPair[], n: number = MAX_SLOW): NonNullable<FillReport["slow"]> {
  const out: NonNullable<FillReport["slow"]> = [];
  const cands = pairs.flatMap(p => {
    const reason = p.outcome.filled ? "filled" as const : reasonOf(p.outcome);
    return reason === "has_value" ? [] : [{ p, reason }];
  });
  cands.sort((a, b) => b.p.ms - a.p.ms);
  for (const { p, reason } of cands.slice(0, Math.max(0, Math.min(n, MAX_SLOW)))) {
    const kind = typeof p.ref.info.kind === "string" && KIND.test(p.ref.info.kind) ? p.ref.info.kind : "";
    const widget: WidgetName = (WIDGETS as readonly string[]).includes(p.ref.widget) ? p.ref.widget : "";
    out.push({ widget, kind, ms: clampInt(p.ms, 0, MAX_MS), reason });
  }
  return out;
}

export interface BuildInput {
  trigger: Trigger;
  exit: Exit;
  portal: string;
  scan: { fields: number; capped: boolean; nodesCapped: boolean; unread: number };
  filled: number;
  rows: readonly FillReportRow[];
  meaning?: { state: NonNullable<FillReport["meaning"]>["state"]; omitted: number };
  ms?: FillReport["ms"];
  calls?: FillReport["calls"];
  slow?: FillReport["slow"];
  error?: FillReport["error"];
  submit?: SubmitReport;
}

const PORTAL = /^[a-z0-9_-]{1,32}$/;
const count = (x: unknown): number => clampInt(x, 0, MAX_COUNT);
const dur = (x: unknown): number => clampInt(x, 0, MAX_MS);

function dedupe(rows: readonly FillReportRow[]): FillReportRow[] {
  const seen = new Set<string>();
  const out: FillReportRow[] = [];
  for (const r of rows) {
    const k = JSON.stringify([r.reason, r.label, r.name, r.automationId, r.widget]);
    if (seen.has(k)) continue;
    seen.add(k);
    out.push(r);
  }
  return out;
}

/**
 * The report for one trigger, or null when it does not validate (the caller then sends nothing). Rows past MAX_ROWS,
 * or past what fits MAX_REPORT_BYTES, are counted in rowsDropped; duplicates (same reason, label, name, automation id
 * and widget) keep the first. Counts and times are rounded and clamped into the contract's bounds. Never throws.
 */
export function buildFillReport(input: BuildInput): FillReport | null {
  try {
    const unique = dedupe(input.rows);
    let keep = Math.min(unique.length, MAX_ROWS);
    const make = (n: number): FillReport => {
      const report: FillReport = {
        v: 1,
        trigger: input.trigger,
        exit: input.exit,
        portal: PORTAL.test(input.portal) ? input.portal : "other",
        scan: { fields: count(input.scan.fields), capped: input.scan.capped === true, nodesCapped: input.scan.nodesCapped === true, unread: count(input.scan.unread) },
        filled: count(input.filled),
        rowsDropped: unique.length - n,
        rows: unique.slice(0, n),
      };
      if (input.meaning) report.meaning = { state: input.meaning.state, omitted: count(input.meaning.omitted) };
      if (input.ms) {
        report.ms = {
          total: dur(input.ms.total), firstWrite: dur(input.ms.firstWrite), bank: dur(input.ms.bank), scan: dur(input.ms.scan),
          meaning: dur(input.ms.meaning), contacts: dur(input.ms.contacts), choose: dur(input.ms.choose),
          rounds: input.ms.rounds.slice(0, MAX_ROUNDS).map(r => ({ fill: dur(r.fill), settle: dur(r.settle) })),
        };
        if (input.ms.bankNative !== undefined && input.ms.bankChunks !== undefined) {
          report.ms.bankNative = dur(input.ms.bankNative);
          report.ms.bankChunks = clampInt(input.ms.bankChunks, 1, MAX_BANK_CHUNKS);
        }
      }
      if (input.calls) report.calls = { contacts: count(input.calls.contacts), choose: count(input.calls.choose), similar: count(input.calls.similar) };
      if (input.slow) report.slow = input.slow.slice(0, MAX_SLOW).map(s => ({ widget: s.widget, kind: s.kind, ms: dur(s.ms), reason: s.reason }));
      if (input.error) report.error = { name: input.error.name, message: input.error.message, at: input.error.at.slice(0, MAX_FRAMES) };
      if (input.submit) {
        const s = input.submit;
        report.submit = {
          outcome: s.outcome,
          ...(s.gate !== undefined ? { gate: s.gate } : {}),
          ...(s.controls !== undefined ? { controls: count(s.controls) } : {}),
          ...(s.confirmVia !== undefined ? { confirmVia: s.confirmVia } : {}),
          ...(s.confirmMs !== undefined ? { confirmMs: dur(s.confirmMs) } : {}),
          ...(s.postClickMissed !== undefined ? { postClickMissed: count(s.postClickMissed) } : {}),
        };
      }
      return report;
    };
    let report = make(keep);
    // Too big for the wire: drop rows from the end (counted) until it fits; the loop is bounded by the row count.
    while (keep > 0 && new TextEncoder().encode(JSON.stringify(report)).length > MAX_REPORT_BYTES) {
      keep = Math.floor(keep / 2);
      report = make(keep);
    }
    return validateFillReport(report);
  } catch {
    return null;
  }
}

export type Phase = "bank" | "scan" | "meaning";

export interface TelemetryReportInput {
  trigger: Trigger;
  exit: Exit;
  portal: string;
  scan: BuildInput["scan"];
  meaning?: BuildInput["meaning"];
  personal: readonly string[];
  /** Saved answer values (bankAnswerValues): scrubbed from the error's message, with the personal ones. */
  values?: readonly string[];
  error?: FillReport["error"];
}

/** Contact texts kept for the scrub, at most this many per fill. */
const MAX_CONTACT_TEXTS = 64;

/**
 * What one Fill learns about itself while it runs: phase times, the rounds, the first write, each field's outcome with its
 * round and time, and the contact calls. Pure over an injected clock; nothing here reads a page or keeps a value, except the
 * contact texts the page fetched, which are kept only so toReport's caller can scrub them out of labels.
 */
export function createFillTelemetry(now: () => number) {
  const t0 = now();
  const phase: Record<Phase, number> = { bank: 0, scan: 0, meaning: 0 };
  const rounds: { fill: number; settle: number }[] = [];
  const pairs: FillPair[] = [];
  const texts: string[] = [];
  const calls: FillCalls = { get: 0, getMs: 0, choose: 0, chooseMs: 0 };
  let similar = 0;
  let bankNative: { ms: number; chunks: number } | undefined;
  let round = 1;
  let firstWrite: number | null = null;
  return {
    /** The FillCalls object to pass to fillAll: it fills it in. */
    calls,
    /** Start timing a phase; the returned function stops it (times of the same phase add up). */
    span(name: Phase): () => void {
      const started = now();
      return () => { phase[name] += Math.max(0, now() - started); };
    },
    /** What the bank read spent inside the Mac app's native calls (store.ts), when the background timed it. */
    onBankNative(native: { ms: number; chunks: number } | undefined): void { bankNative = native; },
    /** One similar request was made. */
    countSimilar(): void { similar++; },
    /** The round the next onField calls belong to. */
    setRound(n: number): void { round = n; },
    onRound(s: RoundStats): void {
      if (rounds.length < MAX_ROUNDS) rounds.push({ fill: s.fillMs, settle: s.settleMs });
    },
    /** The first field of a pass was written (fillAll's onWritten): the clock is read now, not when the pass reports its fields. */
    onWritten(): void {
      if (firstWrite === null) firstWrite = Math.max(0, now() - t0);
    },
    onField(ref: FieldRef, outcome: FillOutcome, ms: number): void {
      pairs.push({ ref, outcome, round, ms });
    },
    /** A contact text contacts.get returned during this fill. */
    contactText(text: string): void {
      if (typeof text === "string" && text !== "" && texts.length < MAX_CONTACT_TEXTS) texts.push(text);
    },
    contactTexts: (): string[] => [...texts],
    pairs: (): readonly FillPair[] => pairs,
    toReport(input: TelemetryReportInput): FillReport | null {
      return buildFillReport({
        trigger: input.trigger,
        exit: input.exit,
        portal: input.portal,
        scan: input.scan,
        filled: pairs.filter(p => p.outcome.filled).length,
        rows: rowsFromFill(pairs, input.personal),
        ...(input.meaning ? { meaning: input.meaning } : {}),
        ms: {
          total: now() - t0, firstWrite: firstWrite ?? 0, bank: phase.bank, scan: phase.scan, meaning: phase.meaning,
          contacts: calls.getMs, choose: calls.chooseMs, rounds,
          ...(bankNative ? { bankNative: bankNative.ms, bankChunks: bankNative.chunks } : {}),
        },
        calls: { contacts: calls.get, choose: calls.choose, similar },
        slow: slowest(pairs),
        ...(input.error ? { error: { ...input.error, message: cleanText(scrubValues(input.error.message, [...(input.values ?? []), ...input.personal], "[value]", MAX_ANSWER_VALUES), MAX_MESSAGE) } } : {}),
      });
    },
  };
}

export type FillTelemetry = ReturnType<typeof createFillTelemetry>;

/** Normalize a FillOutcome reason/code into a FillTraceV2 FailureReasonCode. */
export function normalizeFailureCode(outcome: FillOutcome): FailureReasonCode | undefined {
  if (outcome.trace?.failureCode) return outcome.trace.failureCode;
  if (outcome.filled) return undefined;
  if (outcome.code === "prompt_slow" || outcome.code === "search_slow") return "timeout";
  switch (outcome.reason) {
    case "no_match":
    case "no_option":
      return "mapping-miss";
    case "detached":
      return "selector-miss";
    case "too_long":
    case "refused":
      return "validation-error";
    case "manual":
      return outcome.detail === "kept_not" ? "overwritten" : "unsupported-widget";
    default:
      return undefined;
  }
}

export interface BuildTraceV2Input {
  id: string;
  createdAt?: string;
  extensionVersion: string;
  build?: string;
  trigger: Trigger;
  exit: Exit;
  portal: string;
  host?: string;
  pageId?: string;
  stepInfo?: { currentStep: number; totalSteps: number; stepName?: string };
  domFingerprint?: string;
  scan: { fields: number; capped: boolean; nodesCapped: boolean; unread: number };
  refs: readonly FieldRef[];
  pairs: readonly FillPair[];
  matches?: ReadonlyMap<FieldRef, Match | null>;
  selectors?: readonly FieldSelectorSet[];
  personal: readonly string[];
  ms?: FillReport["ms"];
  calls?: FillReport["calls"];
}

/**
 * Build a versioned FillTraceV2 preserving ALL fields: filled fields, has_value fields, disabled controls,
 * and repeating-section items (keyed by field index + entry/repeatIndex so repeating rows are never collapsed).
 * Personal values are scrubbed and withheld from labels and identifiers.
 */
export function buildFillTraceV2(input: BuildTraceV2Input): FillTraceV2 | null {
  try {
    const idents = input.personal;
    const selectorByIdx = new Map<number, FieldSelectorSet>();
    for (const s of input.selectors ?? []) selectorByIdx.set(s.index, s);
    const refIndex = new Map<FieldRef, number>();
    const inventory: FieldInventoryItem[] = [];
    let disabledCount = 0;

    for (let i = 0; i < input.refs.length; i++) {
      const ref = input.refs[i]!;
      refIndex.set(ref, i);
      const info = ref.info;
      const cls: FieldClass = classify(info);
      const labelRaw = typeof info.label === "string" ? info.label : "";
      const name = typeof info.name === "string" ? info.name : "";
      const automationIdRaw = typeof info.automationId === "string" ? info.automationId : "";
      const autocomplete = typeof info.autocomplete === "string" ? info.autocomplete : "";
      const acMeaning = autocomplete ? autocompleteKey(autocomplete) : "";
      const withheld = cls !== "standard"
        || personalSignal(labelRaw, idents)
        || personalSignal(name, idents)
        || personalSignal(camelWords(name), idents)
        || personalSignal(automationIdRaw, idents)
        || personalSignal(camelWords(automationIdRaw), idents)
        || personalSignal(autocomplete, idents)
        || (acMeaning !== "" && personalSignal(acMeaning, idents));
      const scrub = (s: string | undefined): string | undefined => {
        if (!s || withheld) return undefined;
        const c = cleanText(scrubPersonal(cleanText(s, SCRUB_INPUT), idents), MAX_LABEL);
        return c || undefined;
      };
      const isDisabled = ref.disabled === true || info.disabled === true;
      if (isDisabled) disabledCount++;
      const sel = selectorByIdx.get(i);
      const match = input.matches?.get(ref);
      const safeOptions = withheld ? [] : (Array.isArray(info.options) ? info.options.slice(0, 50).map(o => cleanText(scrubPersonal(o, idents), 80)).filter(Boolean) : []);
      inventory.push({
        index: i,
        kind: KIND.test(info.kind) ? info.kind : "",
        widget: (WIDGETS as readonly string[]).includes(ref.widget) ? ref.widget : "",
        cls,
        ...(info.tagName ? { tagName: info.tagName } : {}),
        ...(info.inputType ? { inputType: info.inputType } : {}),
        ...(info.ariaRole ? { ariaRole: info.ariaRole } : {}),
        label: withheld ? "" : cleanText(scrubPersonal(cleanText(labelRaw, SCRUB_INPUT), idents), MAX_LABEL),
        ...(scrub(info.accessibleName) ? { accessibleName: scrub(info.accessibleName) } : {}),
        ...(scrub(info.visibleLabel) ? { visibleLabel: scrub(info.visibleLabel) } : {}),
        ...(scrub(info.placeholder) ? { placeholder: scrub(info.placeholder) } : {}),
        ...(scrub(info.helpText) ? { helpText: scrub(info.helpText) } : {}),
        name: withheld ? "" : cleanIdent(name),
        automationId: withheld ? "" : cleanIdent(automationIdRaw),
        autocomplete: withheld ? "" : cleanIdent(autocomplete),
        required: info.required === true,
        disabled: isDisabled,
        options: safeOptions,
        ...(info.sectionName ? { sectionName: cleanText(info.sectionName, 60) } : {}),
        ...(info.repeatIndex !== undefined ? { repeatIndex: info.repeatIndex } : {}),
        ...(ref.entry ? { entry: { section: cleanIdent(ref.entry.section), n: ref.entry.n, ...(ref.entry.repeated ? { repeated: true as const } : {}) } } : {}),
        ...(ref.framePath ? { framePath: [...ref.framePath] } : {}),
        ...(ref.shadowPath ? { shadowPath: [...ref.shadowPath] } : {}),
        ...(sel ? { selectors: { primary: sel.primary, fallbacks: sel.fallbacks } } : {}),
        ...(input.matches ? { provenance: provenanceOf(match) } : {}),
      });
    }

    const attempts: FillAttemptTrace[] = [];
    const seenAttempts = new Set<string>();
    for (const pair of input.pairs) {
      const idx = refIndex.get(pair.ref) ?? -1;
      const rKey = `${idx}|${pair.round}|${pair.ref.entry?.section ?? ""}|${pair.ref.entry?.n ?? pair.ref.info.repeatIndex ?? 0}|${pair.outcome.reason ?? (pair.outcome.filled ? "filled" : "no_match")}`;
      if (seenAttempts.has(rKey)) continue;
      seenAttempts.add(rKey);
      const o = pair.outcome;
      const action: AttemptAction = o.trace?.action
        ?? (o.trace?.retried ? "retried"
          : o.reason === "has_value" ? "conflict"
          : o.filled ? "set" : "skipped");
      const valueKind = o.trace?.valueKind ?? classifyValueKind(pair.ref.info.kind, pair.ref.info.value);
      const lengthClass = o.trace?.lengthClass ?? classifyLength(pair.ref.info.value);
      const failureCode = normalizeFailureCode(o);
      attempts.push({
        fieldIndex: idx,
        round: clampInt(pair.round, 1, MAX_ROUNDS),
        action,
        filled: o.filled === true,
        ...(o.filled ? {} : { reason: pair.ref.disabled || pair.ref.info.disabled ? "disabled" : (o.reason ?? "no_match") }),
        ...(failureCode ? { failureCode } : {}),
        valueKind,
        lengthClass,
        events: o.trace?.events ? [...o.trace.events] : (o.filled ? ["input", "change"] : []),
        readback: o.trace?.readback ?? (o.filled ? "kept" : o.detail === "kept_not" ? "lost" : "unverified"),
        ...(o.via ? { via: o.via } : {}),
        ...(typeof o.score === "number" && Number.isFinite(o.score) ? { score: Math.round(o.score * 1000) / 1000 } : {}),
        ms: clampInt(pair.ms, 0, MAX_MS),
      });
    }

    const trace: FillTraceV2 = {
      v: 2,
      schemaVersion: 2,
      extensionVersion: input.extensionVersion || "0.0.0",
      ...(input.build ? { build: input.build } : {}),
      id: input.id,
      createdAt: input.createdAt ?? new Date().toISOString(),
      trigger: input.trigger,
      exit: input.exit,
      portal: PORTAL.test(input.portal) ? input.portal : "other",
      ...(input.host ? { host: input.host.toLowerCase() } : {}),
      ...(input.pageId ? { pageId: input.pageId } : {}),
      ...(input.stepInfo ? { stepInfo: input.stepInfo } : {}),
      ...(input.domFingerprint ? { domFingerprint: input.domFingerprint } : {}),
      scan: {
        fields: count(input.scan.fields),
        disabled: disabledCount,
        capped: input.scan.capped === true,
        nodesCapped: input.scan.nodesCapped === true,
        unread: count(input.scan.unread),
      },
      filled: count(input.pairs.filter(p => p.outcome.filled).length),
      inventory,
      attempts,
      ...(input.ms ? { ms: input.ms } : {}),
      ...(input.calls ? { calls: input.calls } : {}),
    };
    return validateFillTraceV2(trace);
  } catch {
    return null;
  }
}

/** The form audit at a flush finds nothing the page would refuse the submit for: no invalid field and no empty required one. Anything else, or a malformed audit, is not learnable. */
export function learnableSubmit(audit: FormAuditReport): boolean {
  if (!audit || !Array.isArray(audit.missed)) return false;
  return audit.missed.every(m => m.reason !== "invalid" && m.reason !== "empty_required");
}

/**
 * The refs of a scan taken before a wait, when every element of them is still on the page; undefined when any is gone, so the
 * caller scans again. An empty scan is fresh.
 */
export function initialIfFresh<R extends { els: readonly { isConnected: boolean }[] }>(refs: readonly R[]): R[] | undefined {
  for (const r of refs) for (const e of r.els) if (!e.isConnected) return undefined;
  return [...refs];
}
