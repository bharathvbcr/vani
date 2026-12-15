// Fill in rounds. Some fields exist only once another is filled: a state list after the country, an
// "Other: please specify" box after a radio. One pass over the page cannot see them, so after a round
// that filled something the page is given a moment to settle, scanned again, and only the fields not
// yet tried are filled. Pure logic over injected scan / fill / clock, so the limits are testable
// without a browser; content.ts wires it to the real page.

import { type FieldRef, readRefValue, writeStatus } from "./extract";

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
  info: { value: string[] };
}

/** The slice of a fill outcome the rounds look at. */
export interface RoundOutcome {
  filled: boolean;
  reason?: string;
  retryable?: boolean;
  /** True when the field was not claimed as filled, yet a write or takeover during the pass may have changed the page. */
  mutated?: boolean;
}

/**
 * Remember which fields a round tried, so a later round never touches them again: a value the user
 * typed or cleared in between is theirs. A field that failed with "no_option" or `retryable: true`
 * is the exception, since its list may simply not have loaded yet; it stays eligible (while it is still empty).
 */
export function recordAttempts<R extends RoundRef>(attempted: WeakSet<Element>, refs: R[], outcomes: RoundOutcome[]): void {
  for (let i = 0; i < refs.length; i++) {
    if (outcomes[i]?.reason === "no_option" || outcomes[i]?.retryable === true) continue;
    for (const el of refs[i]!.els) attempted.add(el);
  }
}

export interface UntriedOptions<R extends RoundRef = RoundRef> {
  /** Elements that already consumed their one-retry cap after a post-fill revert. */
  retried?: WeakSet<Element>;
  /** Lookup for whether a prior write still holds. Defaults to `extract.writeStatus`. */
  statusOf?: (el: Element | undefined, value: readonly string[]) => "none" | "held" | "changed";
  /** True when a trusted user edit occurred on `ref`; user-cleared controls are never retried. */
  userEdited?: (ref: R) => boolean;
}

/**
 * From a fresh scan: fields attached to the page and currently empty that were either never attempted,
 * or were filled and subsequently reverted (`writeStatus === "changed"`) with no trusted user edit,
 * subject to a one-retry cap (`opts.retried`).
 */
export function untriedRefs<R extends RoundRef>(attempted: WeakSet<Element>, refs: R[], opts: UntriedOptions<R> = {}): R[] {
  const statusOf = opts.statusOf ?? writeStatus;
  return refs.filter(r => {
    if (r.els.length === 0 || !r.els.every(e => e.isConnected)) return false;
    if (!r.info.value.every(v => v.trim() === "")) return false;
    if (!r.els.some(e => attempted.has(e))) return true;
    if (opts.retried && r.els.some(e => opts.retried!.has(e))) return false;
    if (opts.userEdited?.(r)) return false;
    let current = r.info.value;
    if (!opts.statusOf && "widget" in r) {
      try {
        current = readRefValue(r as unknown as FieldRef);
      } catch { /* fall back to scanned info.value */ }
    }
    if (!current.every(v => v.trim() === "")) return false;
    return statusOf(r.els[0], current) === "changed";
  });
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
  /** Optional write-status lookup for changed-control recovery (defaults to `extract.writeStatus`). */
  statusOf?: (el: Element | undefined, value: readonly string[]) => "none" | "held" | "changed";
  /** Optional check for whether a trusted user edit touched `ref` (user-cleared controls are never retried). */
  userEdited?: (ref: R) => boolean;
}

/**
 * Why the rounds ended: max_rounds (the round limit), budget (no time left to settle and scan again),
 * quiet (the round neither filled nor mutated anything, so the page cannot have changed), nothing_new (the rescan found no field not yet tried).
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
  const attempted = new WeakSet<Element>();
  const retried = new WeakSet<Element>();
  const all: O[] = [];
  let todo = deps.initial ?? deps.scan();
  for (let round = 1; ; round++) {
    const fillStart = deps.now();
    const outcomes = await deps.fill(todo, round);
    const fillMs = Math.max(0, deps.now() - fillStart);
    recordAttempts(attempted, todo, outcomes);
    all.push(...outcomes);
    const filled = outcomes.filter(o => o.filled).length;
    const mutated = outcomes.some(o => o.mutated === true);
    let settleMs = 0;
    const end = (stop: RoundStop): O[] => { deps.onRound?.({ round, fillMs, settleMs, filled, stop }); return all; };
    // A round that neither filled anything nor mutated the page changed nothing, so nothing new can have appeared.
    if (round >= maxRounds) return end("max_rounds");
    if (filled === 0 && !mutated) return end("quiet");
    const left = budgetMs - (deps.now() - started);
    if (left <= 0 || deps.pastDeadline?.()) return end("budget");
    const settleStart = deps.now();
    await deps.settle(Math.min(quietCapMs, left));
    settleMs = Math.max(0, deps.now() - settleStart);
    if (deps.now() - started >= budgetMs || deps.pastDeadline?.()) return end("budget");
    todo = untriedRefs(attempted, deps.scan(), {
      retried,
      ...(deps.statusOf ? { statusOf: deps.statusOf } : {}),
      ...(deps.userEdited ? { userEdited: deps.userEdited } : {}),
    });
    for (const r of todo) {
      if (r.els.some(e => attempted.has(e))) {
        for (const e of r.els) retried.add(e);
      }
    }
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
  onChange: (records: MutationRecord[]) => void,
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

/** A select option that only asks for a choice ("Select One", "-- Choose --"): not a real option. */
const PLACEHOLDER_OPTION = /^(select|choose|please select|pick|none selected|search|type to search)\b/i;
const isPlaceholderOption = (v: string): boolean => {
  const t = v.trim().replace(/^[-\s]+/, "");
  return t === "" || PLACEHOLDER_OPTION.test(t);
};

/**
 * A scan makes new field objects, so matches computed for the previous scan are keyed by objects that no
 * longer exist. Carry one over to a fresh field only when it is provably the same: the very same elements,
 * all still attached, with the same label, kind, name and options. Anything else is left out, and the
 * caller matches it again. Native `<select>` fields with empty or placeholder-only options never carry a
 * `null` match, so they are re-matched once dependent options load. The caller must also know the bank is
 * the same one the matches came from.
 */
export function carryMatches<R extends Matchable, M>(fresh: R[], previous: { refs: R[]; matches: Map<R, M> }): Map<R, M> {
  const byFirst = new Map<Element, R>();
  for (const r of previous.refs) if (r.els[0]) byFirst.set(r.els[0], r);
  const out = new Map<R, M>();
  for (const r of fresh) {
    const old = r.els[0] ? byFirst.get(r.els[0]) : undefined;
    if (!old || !previous.matches.has(old)) continue;
    if (!r.els.every(e => e.isConnected) || !sameField(old, r)) continue;
    const m = previous.matches.get(old) as M;
    if (m === null && r.widget === "native" && (r.info.kind === "select" || r.els[0]?.localName === "select") && r.info.options.every(isPlaceholderOption)) continue;
    out.set(r, m);
  }
  return out;
}
