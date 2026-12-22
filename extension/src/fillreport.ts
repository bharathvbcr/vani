// The pure half of the fill report (fillreportwire.ts is the contract): rows from what Fill and the form audit found,
// the personal-value scrub, the error summary and the report builder. Nothing here reads a value from a page: a row
// holds the field's own page text, its kind and widget, and why it was left. No DOM global is touched.
import { classify } from "./classify";
import { bankIdentifyingWords, camelWords, holdsIdentifying, residenceWording } from "./privacy";
import { personalShape, personalWording } from "./legal";
import { autocompleteKey } from "./normalize";
import { NOT_RUN_NOTE } from "./contacts";
import type { FieldRef, FillMatch } from "./extract";
import { KEPT_NOT, NO_COVER_CHOSEN, NO_PDF, NO_TEXT, PAGE_REFUSED_COVER, PAGE_REFUSED_FILE, TYPE_TO_SEARCH, type FillCalls, type FillOutcome } from "./fill";
import type { FormAuditReport } from "./formaudit";
import {
  BANDS, FILL_REPORT_V, MAX_BANK_CHUNKS, MAX_FRAMES, MAX_IDENT, MAX_LABEL, MAX_MESSAGE, MAX_COUNT, MAX_MS, MAX_REPORT_BYTES, MAX_ROUNDS, MAX_ROWS, MAX_SLOW, WIDGETS,
  cleanIdent, cleanText, validateFillReport,
  type Detail, type Exit, type FillReport, type FillReportRow, type FrameTopology, type RoundDetail, type RowReason, type SubmitReport, type Trigger, type WidgetName,
} from "./fillreportwire";
import type { RoundStats } from "./rounds";
import type { Bank, FieldInfo, MatchVia } from "./types";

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

export interface RowExtra { label?: string; via?: MatchVia; score?: number; detail?: string; /** A Detail already named by the driver (a Workday prompt's), which the free text cannot be matched to. */ code?: Detail; /** How many options a combobox showed while it was filled (the page had none to scan). */ options?: number; round?: number; ms?: number; section?: string; entryIndex?: number; fieldIndex?: number }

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

/** One row for a field Fill, the audit or a later step touched. Never a value; label, name, automationId, autocomplete and section are withheld on any non-standard or personal signal. */
export function rowOf(ref: { info: FieldInfo; widget?: string; entry?: { section: string; n: number } } | undefined, reason: RowReason, extra: RowExtra, personal: readonly string[]): FillReportRow {
  const info = ref?.info;
  const kindRaw = typeof info?.kind === "string" ? info.kind : "";
  const labelRaw = typeof (info ? info.label : extra.label) === "string" ? (info ? info.label : extra.label) as string : "";
  const name = typeof info?.name === "string" ? info.name : "";
  const automationIdRaw = typeof info?.automationId === "string" ? info.automationId : "";
  const autocomplete = typeof info?.autocomplete === "string" ? info.autocomplete : "";
  const sectionRaw = typeof extra.section === "string" ? extra.section
    : typeof ref?.entry?.section === "string" ? ref.entry.section
      : typeof info?.sectionPrefix === "string" ? info.sectionPrefix : "";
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
    || personalSignal(sectionRaw, idents)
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
  if (!withheld && sectionRaw !== "") {
    const sec = cleanText(scrubPersonal(cleanText(sectionRaw, SCRUB_INPUT), personal), MAX_IDENT);
    if (sec !== "") out.section = sec;
  }
  const entryIdx = extra.entryIndex ?? ref?.entry?.n;
  if (entryIdx !== undefined) out.entryIndex = clampInt(entryIdx, 0, MAX_COUNT);
  if (extra.fieldIndex !== undefined) out.fieldIndex = clampInt(extra.fieldIndex, 0, MAX_COUNT);
  return out;
}

export interface FillPair { ref: FieldRef; outcome: FillOutcome; round: number; ms: number; fieldIndex?: number }

const reasonOf = (o: FillOutcome): RowReason => o.reason ?? "no_match";

/** Complete redacted field inventory from Fill: filled, check, has_value, and every failure reason. */
export function rowsFromFill(pairs: readonly FillPair[], personal: readonly string[]): FillReportRow[] {
  const rows: FillReportRow[] = [];
  for (let i = 0; i < pairs.length; i++) {
    const { ref, outcome, round, ms, fieldIndex } = pairs[i]!;
    const extra: RowExtra = {
      round, ms, ...(fieldIndex !== undefined ? { fieldIndex } : {}),
      ...(outcome.via ? { via: outcome.via } : {}),
      ...(outcome.score !== undefined ? { score: outcome.score } : {}),
      ...(outcome.detail ? { detail: outcome.detail } : {}),
      ...(outcome.code ? { code: outcome.code } : {}),
      ...(outcome.options !== undefined ? { options: outcome.options } : {}),
    };
    const reason: RowReason = outcome.filled ? (outcome.check === true ? "check" : "filled") : reasonOf(outcome);
    rows.push(rowOf(ref, reason, extra, personal));
  }
  return rows;
}

/** One row per entry the form audit found missed. A field Fill wrote (held) that the page marks invalid is a rejected_value. */
export function rowsFromAudit(refs: readonly FieldRef[], audit: FormAuditReport, personal: readonly string[], opts: { held?: (ref: FieldRef) => boolean; match?: (ref: FieldRef) => FillMatch | undefined } = {}): FillReportRow[] {
  const rows: FillReportRow[] = [];
  for (const m of audit.missed) {
    const ref = refs[m.refIndex];
    const rejected = ref !== undefined && m.reason === "invalid" && opts.held?.(ref) === true;
    const reason: RowReason = rejected ? "rejected_value" : m.reason;
    const meta = rejected ? opts.match?.(ref) : undefined;
    rows.push(rowOf(ref, reason, { label: m.label, ...(meta ?? {}) }, personal));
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
  attemptId?: string;
  roundsDetail?: readonly RoundDetail[];
  frameTopology?: FrameTopology;
}

const PORTAL = /^[a-z0-9_-]{1,32}$/;
const count = (x: unknown): number => clampInt(x, 0, MAX_COUNT);
const dur = (x: unknown): number => clampInt(x, 0, MAX_MS);
const isInventoryRow = (r: FillReportRow): boolean => r.reason === "filled" || r.reason === "has_value";

function dedupe(rows: readonly FillReportRow[]): FillReportRow[] {
  const seen = new Set<string>();
  const out: FillReportRow[] = [];
  for (const r of rows) {
    const k = JSON.stringify([r.reason, r.label, r.name, r.automationId, r.widget, r.round ?? 0, r.section ?? "", r.entryIndex ?? -1, r.fieldIndex ?? -1]);
    if (seen.has(k)) continue;
    seen.add(k);
    out.push(r);
  }
  return out;
}

/** Priority truncation: keep failure and check rows before filled/has_value inventory rows, preserving relative order. */
function pickRows(all: readonly FillReportRow[], limit: number): FillReportRow[] {
  if (all.length <= limit) return [...all];
  let invBudget = Math.max(0, limit - all.filter(r => !isInventoryRow(r)).length);
  const kept: FillReportRow[] = [];
  for (const r of all) {
    if (kept.length >= limit) break;
    if (!isInventoryRow(r)) kept.push(r);
    else if (invBudget > 0) { invBudget--; kept.push(r); }
  }
  return kept;
}

/**
 * The report for one trigger, or null when it does not validate (the caller then sends nothing). Rows past MAX_ROWS,
 * or past what fits MAX_REPORT_BYTES, are truncated by priority (failures & check before filled/has_value) and counted
 * in rowsDropped. Counts and times are rounded and clamped into the contract's bounds. Never throws.
 */
export function buildFillReport(input: BuildInput): FillReport | null {
  try {
    const unique = dedupe(input.rows);
    let keep = Math.min(unique.length, MAX_ROWS);
    const make = (n: number): FillReport => {
      const report: FillReport = {
        v: FILL_REPORT_V,
        trigger: input.trigger,
        exit: input.exit,
        portal: PORTAL.test(input.portal) ? input.portal : "other",
        scan: { fields: count(input.scan.fields), capped: input.scan.capped === true, nodesCapped: input.scan.nodesCapped === true, unread: count(input.scan.unread) },
        filled: count(input.filled),
        rowsDropped: unique.length - n,
        rows: pickRows(unique, n),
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
      if (input.attemptId) report.attemptId = input.attemptId;
      if (input.roundsDetail && input.roundsDetail.length > 0) {
        report.roundsDetail = input.roundsDetail.slice(0, MAX_ROUNDS).map(r => ({
          scanned: count(r.scanned), untried: count(r.untried), filled: count(r.filled),
          mutated: r.mutated === true, ...(r.stop ? { stop: r.stop } : {}),
          fillMs: dur(r.fillMs), settleMs: dur(r.settleMs),
        }));
      }
      if (input.frameTopology) {
        report.frameTopology = {
          frames: count(input.frameTopology.frames),
          crossOrigin: count(input.frameTopology.crossOrigin),
          shadowRoots: count(input.frameTopology.shadowRoots),
        };
      }
      return report;
    };
    let report = make(keep);
    // Too big for the wire: shed lowest-priority rows (counted) until it fits; the loop is bounded by the row count.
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
  frameTopology?: FrameTopology;
  attemptId?: string;
}

/** Contact texts kept for the scrub, at most this many per fill/wizard session. */
export const MAX_CONTACT_TEXTS = 64;

/** Merge and deduplicate contact strings across wizard steps (newest first so recent contacts survive caps). */
export function mergeContactTexts(prev: readonly string[], next: readonly string[]): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const list of [next, prev]) {
    for (const s of list) {
      if (typeof s !== "string") continue;
      const t = s.trim();
      if (t === "") continue;
      const k = t.toLowerCase();
      if (seen.has(k)) continue;
      seen.add(k);
      out.push(t);
      if (out.length >= MAX_CONTACT_TEXTS) return out;
    }
  }
  return out;
}

/**
 * What one Fill learns about itself while it runs: phase times, the rounds, the first write, each field's outcome with its
 * round and time, and the contact calls. Pure over an injected clock; nothing here reads a page or keeps a value, except the
 * contact texts the page fetched, which are kept only so toReport's caller can scrub them out of labels.
 */
export function createFillTelemetry(now: () => number) {
  const t0 = now();
  const phase: Record<Phase, number> = { bank: 0, scan: 0, meaning: 0 };
  const rounds: { fill: number; settle: number }[] = [];
  const roundsDetail: RoundDetail[] = [];
  const pairs: FillPair[] = [];
  const texts: string[] = [];
  const calls: FillCalls = { get: 0, getMs: 0, choose: 0, chooseMs: 0 };
  let similar = 0;
  let bankNative: { ms: number; chunks: number } | undefined;
  let round = 1;
  let fieldIdx = 0;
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
    setRound(n: number): void { round = n; fieldIdx = 0; },
    onRound(s: RoundStats): void {
      if (rounds.length < MAX_ROUNDS) {
        rounds.push({ fill: s.fillMs, settle: s.settleMs });
        roundsDetail.push({
          scanned: s.scanned ?? 0, untried: s.untried ?? 0, filled: s.filled,
          mutated: s.mutated === true, ...(s.stop ? { stop: s.stop } : {}),
          fillMs: s.fillMs, settleMs: s.settleMs,
        });
      }
    },
    /** The first field of a pass was written (fillAll's onWritten): the clock is read now, not when the pass reports its fields. */
    onWritten(): void {
      if (firstWrite === null) firstWrite = Math.max(0, now() - t0);
    },
    onField(ref: FieldRef, outcome: FillOutcome, ms: number): void {
      pairs.push({ ref, outcome, round, ms, fieldIndex: fieldIdx++ });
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
        ...(roundsDetail.length > 0 ? { roundsDetail } : {}),
        ...(input.frameTopology ? { frameTopology: input.frameTopology } : {}),
        ...(input.attemptId ? { attemptId: input.attemptId } : {}),
        ...(input.error ? { error: { ...input.error, message: cleanText(scrubValues(input.error.message, [...(input.values ?? []), ...input.personal], "[value]", MAX_ANSWER_VALUES), MAX_MESSAGE) } } : {}),
      });
    },
  };
}

export type FillTelemetry = ReturnType<typeof createFillTelemetry>;

/** The form audit at a flush finds nothing the page would refuse the submit for: no invalid field, no empty required one, and no visible error banners. Anything else, or a malformed audit, is not learnable. */
export function learnableSubmit(audit: FormAuditReport): boolean {
  if (!audit || !Array.isArray(audit.missed)) return false;
  if (Array.isArray(audit.errorBanners) && audit.errorBanners.length > 0) return false;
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
