// Fill in rounds. Some fields exist only once another is filled: a state list after the country, an
// "Other: please specify" box after a radio. One pass over the page cannot see them, so after a round
// that filled something the page is given a moment to settle, scanned again, and only the fields not
// yet tried are filled. Pure logic over injected scan / fill / clock, so the limits are testable
// without a browser; content.ts wires it to the real page.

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
  info: { value: string[]; kind?: string; options?: string[]; multi?: boolean };
}

/** The slice of a fill outcome the rounds look at. */
export interface RoundOutcome {
  filled: boolean;
  reason?: string;
  retryable?: boolean;
  /** True when the field was not claimed as filled, yet a write or takeover during the pass may have changed the page. */
  mutated?: boolean;
  /** True when Fill wrote a non-empty value and the page cleared it without a trusted user edit. */
  wiped?: boolean;
}

/**
 * Tracks in-place cleared fields across rounds so each element gets at most one bounded retry
 * when cleared by the page without a trusted user edit.
 */
export interface RoundRetryState {
  /** Elements filled in an earlier round (eligible for 1 retry if cleared in place and not user-edited). */
  filled: WeakSet<Element>;
  /** Elements proven wiped by the page during a fill pass (eligible for 1 retry unless user-edited). */
  wiped: WeakSet<Element>;
  /** Elements that have already spent their one bounded retry (or were cleared by a trusted user edit). */
  retried: WeakSet<Element>;
}

export function createRetryState(): RoundRetryState {
  return { filled: new WeakSet<Element>(), wiped: new WeakSet<Element>(), retried: new WeakSet<Element>() };
}

/**
 * Remember which fields a round tried, so a later round never touches them again: a value the user
 * typed or cleared in between is theirs. A field that failed with "no_option" or `retryable: true`
 * is the exception, since its list may simply not have loaded yet; it stays eligible (while it is still empty).
 * When `retry` is supplied, previously filled or portal-wiped elements remain eligible for at most one
 * bounded retry if cleared in place without a trusted user edit.
 */
export function recordAttempts<R extends RoundRef>(
  attempted: WeakSet<Element>,
  refs: R[],
  outcomes: RoundOutcome[],
  retry?: RoundRetryState,
): void {
  for (let i = 0; i < refs.length; i++) {
    const o = outcomes[i];
    if (o?.reason === "no_option" || o?.retryable === true) continue;
    const els = refs[i]!.els;
    const alreadyRetried = retry ? els.some(el => retry.retried.has(el)) : false;
    for (const el of els) {
      attempted.add(el);
      if (!retry) continue;
      if (o?.wiped === true && !alreadyRetried) {
        retry.wiped.add(el);
        retry.filled.delete(el);
      } else if (o?.filled === true && !alreadyRetried) {
        retry.filled.add(el);
        retry.wiped.delete(el);
      } else {
        retry.filled.delete(el);
        retry.wiped.delete(el);
      }
    }
  }
}

/** True when a scanned field holds nothing: blank value, or an unchecked single checkbox/switch/toggle ("no"). */
function isEmptyRef(r: RoundRef): boolean {
  const { value, kind, options, multi } = r.info;
  if (value.every(v => v.trim() === "")) return true;
  return (
    kind === "checkbox" &&
    multi !== true &&
    (options?.length ?? 0) <= 1 &&
    r.els.length === 1 &&
    value.length === 1 &&
    value[0] === "no"
  );
}

export interface UntriedOptions<R extends RoundRef> {
  retry?: RoundRetryState;
  /** True when a trusted user edit reached `ref`: cleared fields edited by the user are never retried. */
  userEdited?: (ref: R) => boolean;
}

/**
 * From a fresh scan: the fields never attempted that are attached to the page and currently empty,
 * plus at most one bounded retry for previously filled or portal-wiped fields cleared in place
 * without a trusted user edit.
 */
export function untriedRefs<R extends RoundRef>(
  attempted: WeakSet<Element>,
  refs: R[],
  opts?: UntriedOptions<R>,
): R[] {
  const retry = opts?.retry;
  const userEdited = opts?.userEdited;
  const out: R[] = [];
  for (const r of refs) {
    if (r.els.length === 0 || !r.els.every(e => e.isConnected) || !isEmptyRef(r)) continue;
    if (!r.els.some(e => attempted.has(e))) {
      out.push(r);
      continue;
    }
    if (!retry || r.els.some(e => retry.retried.has(e))) continue;
    const wasWiped = r.els.every(e => retry.wiped.has(e));
    const wasFilled = !wasWiped && userEdited !== undefined && r.els.every(e => retry.filled.has(e));
    if (!wasWiped && !wasFilled) continue;
    if (userEdited?.(r)) {
      for (const e of r.els) {
        retry.filled.delete(e);
        retry.wiped.delete(e);
        retry.retried.add(e);
      }
      continue;
    }
    for (const e of r.els) {
      retry.filled.delete(e);
      retry.wiped.delete(e);
      retry.retried.add(e);
    }
    out.push(r);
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
  /** True when a trusted user edit reached `ref` during the fill: fields cleared by the user are never retried. */
  userEdited?(ref: R): boolean;
  /** The refs of a scan the caller already made; round 1 uses them instead of calling scan() again. */
  initial?: R[];
  /** Called once per round, after its fill and the wait and rescan that follow it, with how the round went. */
  onRound?(stats: RoundStats): void;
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
  const retry = createRetryState();
  const all: O[] = [];
  let todo = deps.initial ?? deps.scan();
  for (let round = 1; ; round++) {
    const fillStart = deps.now();
    const outcomes = await deps.fill(todo, round);
    const fillMs = Math.max(0, deps.now() - fillStart);
    recordAttempts(attempted, todo, outcomes, retry);
    all.push(...outcomes);
    const filled = outcomes.filter(o => o.filled).length;
    const mutated = outcomes.some(o => o.mutated === true || o.wiped === true);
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
    todo = untriedRefs(attempted, deps.scan(), { retry, ...(deps.userEdited ? { userEdited: deps.userEdited } : {}) });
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

/** Narrow attribute filter for visibility and enablement changes that reveal conditional ATS fields. */
export const SETTLE_ATTRIBUTES = ["hidden", "disabled", "aria-hidden", "inert", "class", "style"] as const;

/** Default MutationObserver options for settle timing: structural changes plus visibility/enablement attributes. */
export const SETTLE_OBSERVER_INIT: MutationObserverInit = {
  childList: true,
  subtree: true,
  attributes: true,
  attributeFilter: [...SETTLE_ATTRIBUTES],
  attributeOldValue: true,
};

function stripOutlineStyle(css: string | null | undefined): string {
  if (!css) return "";
  return css
    .split(";")
    .map(part => part.trim())
    .filter(part => part !== "" && !/^outline(?:-(?:offset|color|width|style))?\s*:/i.test(part))
    .join(";");
}

function isVaniUiElement(node: Node | null | undefined): boolean {
  if (!node || node.nodeType !== 1) return false;
  const el = node as Element;
  return Boolean(el.hasAttribute?.("data-vani-ui") || el.closest?.("[data-vani-ui]"));
}

function isRelevantMutation(rec: MutationRecord, hasOldValue: boolean): boolean {
  const targetNode = rec.target as Node | null | undefined;
  const targetEl = targetNode && targetNode.nodeType === 1
    ? (targetNode as Element)
    : targetNode?.parentElement ?? null;
  if (targetEl && isVaniUiElement(targetEl)) return false;

  if (rec.type === "childList") {
    const added = rec.addedNodes ? Array.from(rec.addedNodes) : [];
    const removed = rec.removedNodes ? Array.from(rec.removedNodes) : [];
    const nodes = [...added, ...removed];
    if (nodes.length > 0 && nodes.every(isVaniUiElement)) return false;
    return true;
  }

  if (rec.type === "attributes") {
    const attr = rec.attributeName ?? "";
    if (attr.startsWith("data-vani-")) return false;
    if (attr === "style" && hasOldValue && targetEl && typeof targetEl.getAttribute === "function") {
      if (stripOutlineStyle(rec.oldValue) === stripOutlineStyle(targetEl.getAttribute("style"))) return false;
    }
    return true;
  }

  return true;
}

/**
 * One MutationObserver per root (the document and every open shadow root the scan walked): a node
 * added inside a shadow root is not reported to an observer on the document. Ignores mutations
 * caused by Vani's own marks (data-vani-*, outline-only style changes) and Vani's UI host.
 * Returns the function that disconnects them all. If starting one throws, those already started
 * are disconnected before the error propagates, so nothing is left watching.
 */
export function observeRoots(
  roots: readonly Node[],
  onChange: () => void,
  init: MutationObserverInit = SETTLE_OBSERVER_INIT,
): () => void {
  const started: MutationObserver[] = [];
  const stop = (): void => { for (const o of started.splice(0)) o.disconnect(); };
  const hasOldValue = init.attributeOldValue === true;
  try {
    for (const root of roots.slice(0, MAX_OBSERVED_ROOTS)) {
      const doc = root.nodeType === 9 ? (root as Document) : root.ownerDocument;
      const Observer = (doc?.defaultView as (Window & typeof globalThis) | null | undefined)?.MutationObserver
        ?? (typeof MutationObserver === "undefined" ? undefined : MutationObserver);
      if (!Observer) continue;
      const o = new Observer((records?: MutationRecord[]) => {
        if (!Array.isArray(records) || records.length === 0 || records.some(r => isRelevantMutation(r, hasOldValue))) {
          onChange();
        }
      });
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
