// Fill in rounds. Some fields exist only once another is filled: a state list after the country, an
// "Other: please specify" box after a radio. One pass over the page cannot see them, so after a round
// that filled something the page is given a moment to settle, scanned again, and only the fields not
// yet tried are filled. Pure logic over injected scan / fill / clock, so the limits are testable
// without a browser; content.ts wires it to the real page.

import { autocompleteKey, contactOf, normalizeLabel } from "./normalize";

export const MAX_ROUNDS = 3;
/** The whole fill, rounds and waits together; a round already running is not cut short, a new one is not started past this. */
export const ROUNDS_BUDGET_MS = 6000;
/** The page counts as settled after this long with no element added or removed... */
export const QUIET_MS = 250;
/** ...but a page that never settles is waited on no longer than this per round. */
export const QUIET_CAP_MS = 1500;

/** The slice of a scanned field the rounds look at. */
export interface RoundRef {
  els: Element[];
  info: {
    value: string[];
    kind?: string;
    label?: string;
    autocomplete?: string;
    options?: readonly string[];
  };
  widget?: string;
  entry?: { section: string; n: number };
}

/** The slice of a fill outcome the rounds look at. */
export interface RoundOutcome {
  filled: boolean;
  reason?: string;
  code?: string;
  detail?: string;
}

/** Per-element state captured after a round attempts a field, used to gate retries in later rounds. */
export interface AttemptRecord {
  filled: boolean;
  reason?: string;
  code?: string;
  choice: boolean;
  optionsSig: string;
  disabled: boolean;
}

/** What a later entry ("(vani section 2)") and a Workday prompt ("State Select One Required") add to a label: not part of its wording. */
const PLACE_NOISE = /(?: vani section \d{1,2})?(?: select one)?(?: required)?$/;
const COUNTY = /^(?:location |home |current )?county(?: of residence)?$/;
/** contactOf's state, plus the wider "State / Province / Region" (careers-amd.icims.com) it does not take as the contact basic. */
const STATE = /^(?:location )?(?:state|province)(?: (?:or )?(?:province|region|territory))*(?: of residence)?$/;

/**
 * Where a field sits in an address, as the order Fill writes it: 1 a country, 2 a county, 3 a state or province, 0 anything
 * else. Choosing a country or a county can reset or re-list the state, so a state is written after them (fillAll).
 */
export function placeLevel(info: { label?: string; autocomplete?: string }): 0 | 1 | 2 | 3 {
  const label = normalizeLabel(info.label ?? "").replace(PLACE_NOISE, "");
  const meaning = autocompleteKey(info.autocomplete ?? "") || contactOf(label);
  if (meaning === "country") return 1;
  if (COUNTY.test(label)) return 2;
  if (meaning === "state" || STATE.test(label)) return 3;
  return 0;
}

export type SectionKey = Element | string;

/** True when the field is a choice control (select, combobox, radio, checkbox). */
export function isChoiceRef(ref: RoundRef): boolean {
  return ref.widget === "combobox" || ref.widget === "aria-radio" || ref.widget === "aria-checkbox"
    || ref.info.kind === "select" || ref.info.kind === "radio" || ref.info.kind === "checkbox";
}

/** Stable fingerprint of a field's scanned option list. */
export function optionsSignature(ref: RoundRef): string {
  return JSON.stringify(ref.info.options ?? []);
}

function isElDisabled(el: Element): boolean {
  if ((el as { disabled?: boolean }).disabled === true) return true;
  if (typeof el.getAttribute === "function") {
    if (el.getAttribute("disabled") !== null) return true;
    if (el.getAttribute("aria-disabled") === "true") return true;
  }
  return false;
}

/** True when any element of the field is currently disabled. */
export function isRefDisabled(ref: RoundRef): boolean {
  return ref.els.some(isElDisabled);
}

const MAX_SECTION_DEPTH = 12;

/**
 * Explicit form section owning this field, or null when none is declared. Deliberately excludes
 * `<form>` and `<body>` so unrelated sections on the same page do not trigger false retries.
 */
export function sectionOf(ref: RoundRef): SectionKey | null {
  if (ref.entry) return `entry:${ref.entry.section}:${ref.entry.n}`;
  const el = ref.els[0];
  if (!el) return null;
  if (typeof el.getAttribute === "function") {
    const own = el.getAttribute("data-section");
    if (own) return `attr:${own}`;
  }
  let cur: Element | null = el.parentElement ?? null;
  for (let depth = 0; cur && depth < MAX_SECTION_DEPTH; depth++) {
    const tag = cur.localName;
    if (tag === "fieldset" || tag === "section") return cur;
    if (typeof cur.getAttribute === "function") {
      const role = cur.getAttribute("role");
      if (role === "group" || role === "region") return cur;
      if (cur.getAttribute("data-section") !== null) return cur;
    }
    cur = cur.parentElement ?? null;
  }
  return null;
}

/** Summary of parent fields that filled in a round, used to gate dependent retries and search-memo strikes. */
export interface RoundParentSummary {
  filledPlaceLevels: Set<number>;
  filledChoiceEls: Set<Element>;
  filledChoiceSections: Map<SectionKey, number>;
}

/** Collect higher-precedence parent fills from a completed round. */
export function summarizeFilledParents(refs: readonly RoundRef[], outcomes: readonly RoundOutcome[]): RoundParentSummary {
  const filledPlaceLevels = new Set<number>();
  const filledChoiceEls = new Set<Element>();
  const filledChoiceSections = new Map<SectionKey, number>();
  for (let i = 0; i < refs.length; i++) {
    if (!outcomes[i]?.filled) continue;
    const ref = refs[i]!;
    const lvl = placeLevel(ref.info);
    if (lvl === 1 || lvl === 2) filledPlaceLevels.add(lvl);
    if (isChoiceRef(ref)) {
      for (const el of ref.els) filledChoiceEls.add(el);
      const sec = sectionOf(ref);
      if (sec !== null && !filledChoiceSections.has(sec)) filledChoiceSections.set(sec, i);
    }
  }
  return { filledPlaceLevels, filledChoiceEls, filledChoiceSections };
}

/** True when a higher-precedence parent field filled in the same pass as `refs[index]`. */
export function hasParentFillInPass(ref: RoundRef, index: number, summary: RoundParentSummary): boolean {
  const lvl = placeLevel(ref.info);
  if (lvl >= 2 && (summary.filledPlaceLevels.has(1) || (lvl === 3 && summary.filledPlaceLevels.has(2)))) return true;
  const sec = sectionOf(ref);
  if (sec !== null) {
    const earliest = summary.filledChoiceSections.get(sec);
    if (earliest !== undefined && earliest < index) return true;
  }
  return false;
}

const TERMINAL_REASONS = new Set([
  "has_value", "untouchable", "too_long", "detached", "not_run",
  "no_resume", "resume_unavailable", "refused", "no_cover", "cover_unavailable",
]);

function retryMode(rec: AttemptRecord): "none" | "fingerprint" | "fingerprint_or_parent" {
  if (rec.filled) return "none";
  if (rec.reason && TERMINAL_REASONS.has(rec.reason)) return "none";
  if (rec.code === "fill_error") return "none";
  if (rec.reason === "no_option") return "fingerprint_or_parent";
  if (rec.reason === "manual" && (rec.code === "list_empty" || rec.code === "no_option_matched")) return "fingerprint_or_parent";
  if (rec.reason === "no_match" && rec.choice) return "fingerprint";
  return "none";
}

/**
 * Remember each field a round tried, along with its option signature, disabled state and outcome, so a
 * later round never touches a filled or terminally failed field again, and only re-admits a failed
 * choice field when its state changed or a higher-precedence parent field filled.
 */
export function recordAttempts<R extends RoundRef>(attempted: WeakMap<Element, AttemptRecord>, refs: R[], outcomes: RoundOutcome[]): void {
  for (let i = 0; i < refs.length; i++) {
    const ref = refs[i]!;
    const o = outcomes[i];
    const rec: AttemptRecord = {
      filled: o?.filled === true,
      ...(o?.reason !== undefined ? { reason: o.reason } : {}),
      ...(o?.code !== undefined ? { code: o.code } : {}),
      choice: isChoiceRef(ref),
      optionsSig: optionsSignature(ref),
      disabled: isRefDisabled(ref),
    };
    for (const el of ref.els) attempted.set(el, rec);
  }
}

/**
 * From a fresh scan: fields that are attached and currently empty, and either never attempted or
 * previously failed with a retryable outcome and gated by a fingerprint change or a higher-precedence
 * parent fill in the preceding round.
 */
export function untriedRefs<R extends RoundRef>(attempted: WeakMap<Element, AttemptRecord>, refs: R[], lastRound?: RoundParentSummary): R[] {
  const seenFilledChoiceSections = new Set<SectionKey>();
  const out: R[] = [];
  for (const r of refs) {
    const filledChoiceHere = lastRound !== undefined && r.els.some(e => lastRound.filledChoiceEls.has(e));
    const sec = sectionOf(r);
    if (r.els.length > 0 && r.els.every(e => e.isConnected) && r.info.value.every(v => v.trim() === "")) {
      let rec: AttemptRecord | undefined;
      for (const e of r.els) { rec = attempted.get(e); if (rec !== undefined) break; }
      if (rec === undefined) {
        out.push(r);
      } else {
        const mode = retryMode(rec);
        if (mode !== "none") {
          const nowSig = optionsSignature(r);
          const nowDisabled = isRefDisabled(r);
          const fingerprintChanged = nowSig !== rec.optionsSig || (rec.disabled && !nowDisabled);
          let parentFilled = false;
          if (mode === "fingerprint_or_parent" && lastRound) {
            const lvl = placeLevel(r.info);
            if (lvl >= 2 && (lastRound.filledPlaceLevels.has(1) || (lvl === 3 && lastRound.filledPlaceLevels.has(2)))) {
              parentFilled = true;
            } else if (sec !== null && seenFilledChoiceSections.has(sec)) {
              parentFilled = true;
            }
          }
          if (fingerprintChanged || parentFilled) out.push(r);
        }
      }
    }
    if (filledChoiceHere && sec !== null) seenFilledChoiceSections.add(sec);
  }
  return out;
}

export interface RoundsDeps<R extends RoundRef, O extends RoundOutcome> {
  /** The fields on the page now. */
  scan(): R[];
  /** Fill these (round 1 gets every field; later rounds only the untried ones). Outcomes in the order of `refs`. */
  fill(refs: R[], round: number): Promise<O[]>;
  /** Resolve once the page has been quiet, or after `maxMs`. */
  settle(maxMs: number): Promise<void>;
  now(): number;
  /** True once the caller's own wall-clock deadline has passed (the rounds clock leaves prompt and meaning waits out, so it cannot see it): no new round starts. */
  pastDeadline?(): boolean;
  /** The refs of a scan the caller already made; round 1 uses them instead of calling scan() again. */
  initial?: R[];
  /** Called once per round, after its fill and the wait and rescan that follow it, with how the round went. */
  onRound?(stats: RoundStats): void;
}

/**
 * Why the rounds ended: max_rounds (the round limit), budget (no time left to settle and scan again),
 * quiet (the round filled nothing, so the page cannot have changed), nothing_new (the rescan found no field not yet tried).
 */
export type RoundStop = "max_rounds" | "budget" | "quiet" | "nothing_new";

export interface RoundStats {
  round: number;
  /** Time spent in fill() for this round. */
  fillMs: number;
  /** Time spent waiting for the page to settle after this round (0 when the rounds ended before waiting). */
  settleMs: number;
  /** How many of this round's fields were filled. */
  filled: number;
  /** Set on the last round only. */
  stop?: RoundStop;
}

export interface RoundsLimits {
  maxRounds?: number;
  budgetMs?: number;
  quietCapMs?: number;
}

/**
 * A clock that does not run while the caller waits on something that is not the rounds' own work (Fill's meaning phase): hand its
 * `now` to runRounds, and wrap each such wait in `excluding`, so the wait does not spend the budget that rounds 2 and 3 live on.
 */
export function createPausableClock(now: () => number): { now(): number; excluding<T>(wait: Promise<T>): Promise<T> } {
  let excluded = 0;
  return {
    now: () => now() - excluded,
    async excluding<T>(wait: Promise<T>): Promise<T> {
      const t0 = now();
      try { return await wait; } finally { excluded += Math.max(0, now() - t0); }
    },
  };
}

/** Run up to `maxRounds` rounds within `budgetMs`; the outcomes of every round, in order. */
export async function runRounds<R extends RoundRef, O extends RoundOutcome>(deps: RoundsDeps<R, O>, limits: RoundsLimits = {}): Promise<O[]> {
  const maxRounds = limits.maxRounds ?? MAX_ROUNDS;
  const budgetMs = limits.budgetMs ?? ROUNDS_BUDGET_MS;
  const quietCapMs = limits.quietCapMs ?? QUIET_CAP_MS;
  const started = deps.now();
  const attempted = new WeakMap<Element, AttemptRecord>();
  const all: O[] = [];
  let todo = deps.initial ?? deps.scan();
  for (let round = 1; ; round++) {
    const fillStart = deps.now();
    const outcomes = await deps.fill(todo, round);
    const fillMs = Math.max(0, deps.now() - fillStart);
    recordAttempts(attempted, todo, outcomes);
    const lastRound = summarizeFilledParents(todo, outcomes);
    all.push(...outcomes);
    const filled = outcomes.filter(o => o.filled).length;
    let settleMs = 0;
    const end = (stop: RoundStop): O[] => { deps.onRound?.({ round, fillMs, settleMs, filled, stop }); return all; };
    // A round that filled nothing changed nothing on the page, so nothing new can have appeared.
    if (round >= maxRounds) return end("max_rounds");
    if (filled === 0) return end("quiet");
    const left = budgetMs - (deps.now() - started);
    if (left <= 0 || deps.pastDeadline?.()) return end("budget");
    const settleStart = deps.now();
    await deps.settle(Math.min(quietCapMs, left));
    settleMs = Math.max(0, deps.now() - settleStart);
    if (deps.now() - started >= budgetMs || deps.pastDeadline?.()) return end("budget");
    todo = untriedRefs(attempted, deps.scan(), lastRound);
    if (todo.length === 0) return end("nothing_new");
    deps.onRound?.({ round, fillMs, settleMs, filled });
  }
}

/**
 * At most this many roots are observed at once. A page with more shadow roots than this is watched
 * through the first ones only (the scan lists the document first); the rest rely on the caller's own
 * timer (waitFor's 100 ms tick) or on the quiet period running out.
 */
export const MAX_OBSERVED_ROOTS = 64;

/**
 * One MutationObserver per root (the document and every open shadow root the scan walked): a node
 * added inside a shadow root is not reported to an observer on the document. Returns the function
 * that disconnects them all. If starting one throws, those already started are disconnected before
 * the error propagates, so nothing is left watching.
 */
export function observeRoots(
  roots: readonly Node[],
  onChange: () => void,
  init: MutationObserverInit = { childList: true, subtree: true },
): () => void {
  const started: MutationObserver[] = [];
  const stop = (): void => { for (const o of started.splice(0)) o.disconnect(); };
  try {
    for (const root of roots.slice(0, MAX_OBSERVED_ROOTS)) {
      const doc = root.nodeType === 9 ? (root as Document) : root.ownerDocument;
      const Observer = (doc?.defaultView as (Window & typeof globalThis) | null | undefined)?.MutationObserver
        ?? (typeof MutationObserver === "undefined" ? undefined : MutationObserver);
      if (!Observer) continue;
      const o = new Observer(onChange);
      started.push(o);
      o.observe(root, init);
    }
  } catch (e) {
    stop();
    throw e;
  }
  return stop;
}

/**
 * Resolve when `observe`'s change callback has not fired for `quietMs`, or after `capMs` regardless.
 * `observe(onChange)` starts watching the page and returns the function that stops it (always called,
 * after the quiet period, after the cap, and whatever else ends the wait). Build it with `observeRoots`
 * over the scan's roots so a field added inside a shadow root counts as activity.
 */
export function waitForQuiet(
  observe: (onChange: () => void) => () => void,
  quietMs = QUIET_MS,
  capMs = QUIET_CAP_MS,
): Promise<void> {
  return new Promise(resolve => {
    let quiet: ReturnType<typeof setTimeout> | undefined;
    let stop: (() => void) | undefined;
    const done = (): void => {
      clearTimeout(quiet); clearTimeout(cap);
      try { stop?.(); } catch { /* a stop that throws must not leave the fill waiting forever */ }
      resolve();
    };
    const cap = setTimeout(done, Math.max(0, capMs));
    const arm = (): void => { clearTimeout(quiet); quiet = setTimeout(done, Math.max(0, quietMs)); };
    try { stop = observe(arm); } catch { /* cannot watch: fall back to waiting out the quiet period once */ }
    arm();
  });
}

/** The parts of a scanned field that decide how it is matched. */
interface Matchable extends RoundRef {
  info: RoundRef["info"] & { kind: string; label: string; name: string; options: string[] };
  widget: string;
  manual: string;
}

const sameField = (a: Matchable, b: Matchable): boolean =>
  a.widget === b.widget && a.manual === b.manual &&
  a.info.kind === b.info.kind && a.info.label === b.info.label && a.info.name === b.info.name &&
  a.info.options.length === b.info.options.length && a.info.options.every((o, i) => o === b.info.options[i]) &&
  a.els.length === b.els.length && a.els.every((e, i) => e === b.els[i]);

/**
 * A scan makes new field objects, so matches computed for the previous scan are keyed by objects that no
 * longer exist. Carry one over to a fresh field only when it is provably the same: the very same elements,
 * all still attached, with the same label, kind, name and options. Anything else is left out, and the
 * caller matches it again. The caller must also know the bank is the same one the matches came from.
 */
export function carryMatches<R extends Matchable, M>(fresh: R[], previous: { refs: R[]; matches: Map<R, M> }): Map<R, M> {
  const byFirst = new Map<Element, R>();
  for (const r of previous.refs) if (r.els[0]) byFirst.set(r.els[0], r);
  const out = new Map<R, M>();
  for (const r of fresh) {
    const old = r.els[0] ? byFirst.get(r.els[0]) : undefined;
    if (!old || !previous.matches.has(old)) continue;
    if (!r.els.every(e => e.isConnected) || !sameField(old, r)) continue;
    out.set(r, previous.matches.get(old) as M);
  }
  return out;
}
