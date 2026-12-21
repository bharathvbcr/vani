// Post-fill reconciliation guard. Activates after performFill for a bounded window (4 s by default)
// to recover non-user portal wipes (at most once per filled field) and fill late attribute-toggled
// or newly enabled conditional fields (at most one bounded follow-up round). Never submits forms,
// never overwrites user edits, and disconnects cleanly on navigation, submit, undo, clearMarks,
// a new fill pass, or window timeout.
import { type FieldRef, WD_DATE_WRAPPER, fillActing, readRefValue, sameValues } from "./extract";
import type { Match } from "./types";
import { DEFAULT_OBSERVE_INIT, type RoundOutcome, observeRoots, recordAttempts, untriedRefs } from "./rounds";

export const DEFAULT_GUARD_WINDOW_MS = 4000;
export const DEFAULT_DEBOUNCE_MS = 120;
export const DEFAULT_POLL_MS = 200;
export const RECONCILE_SETTLE_MS = 80;

const USER_EVENTS = ["keydown", "input", "paste", "drop", "change", "pointerdown"] as const;
const NAV_EVENTS = ["pagehide", "beforeunload", "popstate", "hashchange"] as const;
const WIDGET_WRAPPER = "[role=combobox], [contenteditable=true], [contenteditable='']";

export interface PostFillGuardEntry {
  ref: FieldRef;
  key: string;
  expected: readonly string[];
  review: boolean;
  meaning?: true;
  match?: Match;
}

export interface PostFillGuardDeps {
  entries: readonly PostFillGuardEntry[];
  roots: readonly Node[];
  attempted: WeakSet<Element>;
  readValue?: (ref: FieldRef) => string[];
  reapply: (entry: PostFillGuardEntry) => Promise<boolean>;
  onLost: (entry: PostFillGuardEntry) => void;
  scan: () => { refs: FieldRef[]; roots: readonly Node[] };
  fillFollowUp: (refs: FieldRef[]) => Promise<{ outcomes: RoundOutcome[]; added?: PostFillGuardEntry[] }>;
  isFillActing?: () => boolean;
  observe?: (roots: readonly Node[], onChange: () => void) => () => void;
  windowMs?: number;
  debounceMs?: number;
  pollMs?: number;
  settleMs?: number;
  win?: Pick<Window, "addEventListener" | "removeEventListener"> | null;
  onStop?: () => void;
}

export interface PostFillGuard {
  stop(): void;
  active(): boolean;
  cancelElement(el: Element): void;
  checkNow(): Promise<void>;
}

interface TrackedEntry {
  entry: PostFillGuardEntry;
  reconciled: boolean;
  cancelled: boolean;
  lost: boolean;
}

function hasNonBlank(vals: readonly string[]): boolean {
  return vals.some(v => v.trim() !== "");
}

/** True when a field's live value is blank (or an unchecked single checkbox when expected was checked). */
function isBlankFor(entry: PostFillGuardEntry, val: readonly string[]): boolean {
  if (!hasNonBlank(val)) return true;
  const { kind, options, multi } = entry.ref.info;
  if (
    kind === "checkbox" &&
    multi !== true &&
    (options?.length ?? 0) <= 1 &&
    entry.ref.els.length === 1 &&
    val.length === 1 &&
    val[0] === "no" &&
    entry.expected[0] !== "no"
  ) {
    return true;
  }
  return false;
}

function closestSafe(el: Element, sel: string): Element | null {
  return typeof el.closest === "function" ? el.closest(sel) : null;
}

function matchesElement(a: Element, b: Element): boolean {
  if (a === b) return true;
  if (typeof a.contains === "function" && a.contains(b)) return true;
  if (typeof b.contains === "function" && b.contains(a)) return true;
  const wa = closestSafe(a, WD_DATE_WRAPPER) ?? closestSafe(a, WIDGET_WRAPPER);
  const wb = closestSafe(b, WD_DATE_WRAPPER) ?? closestSafe(b, WIDGET_WRAPPER);
  return wa !== null && wa === wb;
}

function docOf(node: Node): Document | null {
  return node.nodeType === 9 ? (node as Document) : (node.ownerDocument ?? null);
}

/**
 * Start a bounded post-fill reconciliation guard over `deps.entries` and `deps.roots`.
 * Returns a handle whose `stop()` disconnects all observers, listeners, and timers synchronously.
 */
export function createPostFillGuard(deps: PostFillGuardDeps): PostFillGuard {
  const readValue = deps.readValue ?? readRefValue;
  const isFillActing = deps.isFillActing ?? fillActing;
  const observe = deps.observe ?? ((roots, onChange) => observeRoots(roots, onChange, DEFAULT_OBSERVE_INIT));
  const windowMs = Math.max(0, deps.windowMs ?? DEFAULT_GUARD_WINDOW_MS);
  const debounceMs = Math.max(0, deps.debounceMs ?? DEFAULT_DEBOUNCE_MS);
  const pollMs = Math.max(0, deps.pollMs ?? DEFAULT_POLL_MS);
  const settleMs = Math.max(0, deps.settleMs ?? RECONCILE_SETTLE_MS);

  const tracked: TrackedEntry[] = [];
  const trackedEls = new WeakSet<Element>();
  const addTracked = (e: PostFillGuardEntry): void => {
    const first = e.ref.els[0];
    if (!first || trackedEls.has(first) || !hasNonBlank(e.expected)) return;
    trackedEls.add(first);
    tracked.push({ entry: e, reconciled: false, cancelled: false, lost: false });
  };
  for (const e of deps.entries) addTracked(e);

  const userEdited = new WeakSet<Element>();
  const reconciledEls = new WeakSet<Element>();

  let stopped = false;
  let running = false;
  let domDirty = false;
  let followUpDone = false;
  let checkQueued = false;

  let windowTimer: ReturnType<typeof setTimeout> | undefined;
  let debounceTimer: ReturnType<typeof setTimeout> | undefined;
  let pollTimer: ReturnType<typeof setTimeout> | undefined;
  let settleTimer: ReturnType<typeof setTimeout> | undefined;
  let settleResolve: (() => void) | undefined;
  let stopObserving: (() => void) | undefined;

  const docs = new Set<Document>();
  for (const r of deps.roots) {
    const d = docOf(r);
    if (d && typeof d.addEventListener === "function") docs.add(d);
  }
  for (const t of tracked) {
    for (const el of t.entry.ref.els) {
      const d = docOf(el);
      if (d && typeof d.addEventListener === "function") docs.add(d);
    }
  }

  const wins = new Set<Pick<Window, "addEventListener" | "removeEventListener">>();
  if (deps.win && typeof deps.win.addEventListener === "function") wins.add(deps.win);
  for (const d of docs) {
    const w = d.defaultView;
    if (w && typeof w.addEventListener === "function") wins.add(w);
  }

  const cancelElement = (el: Element): void => {
    userEdited.add(el);
    deps.attempted.add(el);
    const wd = closestSafe(el, WD_DATE_WRAPPER);
    if (wd) { userEdited.add(wd); deps.attempted.add(wd); }
    const ww = closestSafe(el, WIDGET_WRAPPER);
    if (ww) { userEdited.add(ww); deps.attempted.add(ww); }
    for (const t of tracked) {
      if (t.cancelled) continue;
      if (t.entry.ref.els.some(e => matchesElement(e, el))) {
        t.cancelled = true;
        for (const e of t.entry.ref.els) {
          userEdited.add(e);
          deps.attempted.add(e);
        }
      }
    }
  };

  const onUserEvent = (ev: Event): void => {
    if (stopped || !ev.isTrusted || isFillActing()) return;
    const raw = (typeof ev.composedPath === "function" ? ev.composedPath()[0] : ev.target) as Node | null | undefined;
    if (!raw) return;
    const el = raw.nodeType === 1 ? (raw as Element) : raw.parentElement;
    if (!el) return;
    cancelElement(el);
  };

  const onSubmit = (): void => { stop(); };
  const onNav = (): void => { stop(); };

  const waitSettle = (ms: number): Promise<void> => {
    if (ms <= 0 || stopped) return Promise.resolve();
    return new Promise<void>(resolve => {
      settleResolve = resolve;
      settleTimer = setTimeout(() => {
        settleTimer = undefined;
        settleResolve = undefined;
        resolve();
      }, ms);
    });
  };

  const stop = (): void => {
    if (stopped) return;
    stopped = true;
    clearTimeout(windowTimer);
    clearTimeout(debounceTimer);
    clearTimeout(pollTimer);
    clearTimeout(settleTimer);
    windowTimer = undefined;
    debounceTimer = undefined;
    pollTimer = undefined;
    settleTimer = undefined;
    if (settleResolve) {
      const r = settleResolve;
      settleResolve = undefined;
      r();
    }
    try { stopObserving?.(); } catch { /* ignore observer disconnect errors */ }
    stopObserving = undefined;
    for (const d of docs) {
      for (const type of USER_EVENTS) {
        try { d.removeEventListener(type, onUserEvent, true); } catch { /* ignore */ }
      }
      try { d.removeEventListener("submit", onSubmit, true); } catch { /* ignore */ }
    }
    for (const w of wins) {
      for (const type of NAV_EVENTS) {
        try { w.removeEventListener(type, onNav); } catch { /* ignore */ }
      }
    }
    try { deps.onStop?.(); } catch { /* ignore */ }
  };

  const checkWipes = async (): Promise<void> => {
    for (const t of tracked) {
      if (stopped) return;
      if (t.cancelled || t.lost) continue;
      if (t.entry.ref.els.some(e => !e.isConnected)) continue;
      let now: string[];
      try { now = readValue(t.entry.ref); } catch { continue; }
      if (sameValues(now, t.entry.expected)) continue;
      if (!isBlankFor(t.entry, now)) continue;

      if (t.reconciled) {
        t.lost = true;
        try { deps.onLost(t.entry); } catch { /* ignore */ }
        continue;
      }

      // First non-user wipe: reconcile at most once.
      t.reconciled = true;
      for (const el of t.entry.ref.els) {
        reconciledEls.add(el);
        deps.attempted.add(el);
      }

      let ok = false;
      try { ok = await deps.reapply(t.entry); } catch { ok = false; }
      if (stopped || t.cancelled) return;

      if (!ok) {
        t.lost = true;
        try { deps.onLost(t.entry); } catch { /* ignore */ }
        continue;
      }

      await waitSettle(settleMs);
      if (stopped || t.cancelled) return;

      let after: string[];
      try { after = readValue(t.entry.ref); } catch { continue; }
      if (isBlankFor(t.entry, after)) {
        t.lost = true;
        try { deps.onLost(t.entry); } catch { /* ignore */ }
      }
    }
  };

  const checkReveals = async (): Promise<void> => {
    if (stopped || followUpDone || !domDirty) return;
    domDirty = false;
    let scanned: { refs: FieldRef[]; roots: readonly Node[] };
    try { scanned = deps.scan(); } catch { return; }
    if (stopped) return;
    const fresh = untriedRefs(deps.attempted, scanned.refs).filter(
      r => !r.els.some(e => userEdited.has(e) || reconciledEls.has(e)),
    );
    if (fresh.length === 0) return;

    followUpDone = true;
    try {
      const res = await deps.fillFollowUp(fresh);
      recordAttempts(deps.attempted, fresh, res.outcomes);
      if (!stopped && res.added) {
        for (const e of res.added) {
          if (!e.ref.els.some(el => userEdited.has(el))) addTracked(e);
        }
      }
    } catch {
      // A failed follow-up round must not leave the guard stuck or throw unhandled rejections.
    }
  };

  const runCheck = async (): Promise<void> => {
    if (stopped) return;
    if (running) { checkQueued = true; return; }
    running = true;
    try {
      do {
        checkQueued = false;
        await checkWipes();
        await checkReveals();
      } while (checkQueued && !stopped);
    } finally {
      running = false;
    }
  };

  const scheduleDebounced = (): void => {
    if (stopped) return;
    if (debounceTimer !== undefined) return;
    debounceTimer = setTimeout(() => {
      debounceTimer = undefined;
      void runCheck();
    }, debounceMs);
  };

  const onMutation = (): void => {
    if (stopped) return;
    domDirty = true;
    scheduleDebounced();
  };

  const armPoll = (): void => {
    if (stopped || pollMs <= 0) return;
    pollTimer = setTimeout(() => {
      pollTimer = undefined;
      if (stopped) return;
      void runCheck().finally(() => { if (!stopped) armPoll(); });
    }, pollMs);
  };

  // Attach capture-phase user & submit listeners and window navigation listeners.
  for (const d of docs) {
    for (const type of USER_EVENTS) d.addEventListener(type, onUserEvent, true);
    d.addEventListener("submit", onSubmit, true);
  }
  for (const w of wins) {
    for (const type of NAV_EVENTS) w.addEventListener(type, onNav);
  }

  // Start lightweight MutationObserver over form roots (childList + filtered visibility/enablement attributes).
  if (deps.roots.length > 0) {
    try { stopObserving = observe(deps.roots, onMutation); } catch { /* poll still covers value wipes */ }
  }

  // Bounded lifetime window.
  if (windowMs === 0) {
    stop();
  } else {
    windowTimer = setTimeout(stop, windowMs);
    // Run an immediate check (microtask) to catch any in-pass wipe that occurred before the guard activated.
    queueMicrotask(() => { if (!stopped) void runCheck(); });
    armPoll();
  }

  return {
    stop,
    active: () => !stopped,
    cancelElement,
    checkNow: runCheck,
  };
}
