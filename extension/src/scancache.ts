// Shared per-document scan coordinator used by content.ts and tracker.ts.
// Caches the latest FormScan per `strict` mode, shares a single MutationObserver
// per observed Document/ShadowRoot with tracker.ts, tracks open shadow hosts
// incrementally from MutationRecord.addedNodes, and invalidates on DOM,
// relevant attribute, frame load, input/change, and explicit fill mutations.
import type { FieldInfo } from "./types";
import {
  type FieldRef,
  type FormScan,
  type ScanOptions,
  collectShadowHosts,
  filledBy,
  onFillMutation,
  readRefValue,
  sameValues,
  scanForm,
} from "./extract";

export const MAX_OBSERVED_ROOTS = 64;

/** Attributes that can alter control visibility, eligibility, widget type, or ARIA choice state. */
export const SCAN_INVALIDATE_ATTRS = [
  "disabled",
  "hidden",
  "style",
  "class",
  "aria-hidden",
  "aria-disabled",
  "aria-pressed",
  "aria-checked",
  "role",
  "contenteditable",
] as const;

const SCAN_INVALIDATE_ATTR_SET: ReadonlySet<string> = new Set(SCAN_INVALIDATE_ATTRS);

export type RootMutationHandler = (records?: MutationRecord[]) => void;
export type RootPruneHandler = (root: Document | ShadowRoot) => void;

export interface ScanCacheStats {
  hits: number;
  misses: number;
  invalidations: number;
}

export interface ScanCoordinator {
  /** Return a cached or fresh FormScan for the coordinator's document. */
  scan(opts?: ScanOptions): FormScan;
  /** Explicitly invalidate cached scans (both strict and non-strict). */
  invalidate(): void;
  /**
   * Ensure `root` has a single shared MutationObserver and invalidation listeners.
   * Optional `onMutation` receives the same MutationRecord[] batch without creating a second observer.
   * Returns an unsubscribe function that removes `onMutation` (leaving the observer alive for other consumers).
   */
  observeRoot(root: Document | ShadowRoot, onMutation?: RootMutationHandler): () => void;
  /** Subscribe to root-pruning notifications (called when a dead root's observer is disconnected). */
  onRootPruned(fn: RootPruneHandler): () => void;
  /** Disconnect and remove observers for dead (unloaded/disconnected) roots. */
  pruneObservers(): void;
  /** Number of currently observed Document / ShadowRoot instances. */
  observedRoots(): number;
  /** Increment consumer reference count. */
  acquire(): void;
  /** Decrement consumer reference count; disposes when it reaches 0. */
  release(): void;
  /** Disconnect all observers, remove listeners, and clear cached scans. */
  dispose(): void;
  /** Diagnostic counters (hits, misses, invalidations). */
  stats(): ScanCacheStats;
  /** Known incrementally tracked open shadow hosts under `root` (for diagnostics/tests). */
  knownShadowHosts(root: ParentNode): readonly Element[];
}

export function isRootAlive(r: Document | ShadowRoot): boolean {
  if (r.nodeType === 11) {
    const sr = r as ShadowRoot;
    return sr.isConnected !== false && sr.host?.isConnected !== false && sr.ownerDocument?.defaultView !== null;
  }
  return (r as Document).defaultView !== null;
}

function isFrameLoad(ev: Event): boolean {
  const t = ev.composedPath?.()[0] as Element | undefined;
  return t?.localName === "iframe" || t?.localName === "frame";
}

function sameFilledBy(a: FieldInfo["filledBy"], b: FieldInfo["filledBy"]): boolean {
  if (a === b) return true;
  if (!a || !b) return false;
  return a.key === b.key && a.review === b.review && a.meaning === b.meaning;
}

function trackAddedShadowHosts(node: Node, hosts: Set<Element>): void {
  if (node.nodeType !== 1) return;
  const el = node as Element;
  if (el.shadowRoot) hosts.add(el);
  for (const nested of collectShadowHosts(el)) hosts.add(nested);
}

const coordinators = new WeakMap<Document, ScanCoordinator>();

/** Create an isolated ScanCoordinator for `doc` (primarily for tests; production uses `getScanCoordinator`). */
export function createScanCoordinator(doc: Document, onDispose?: () => void): ScanCoordinator {
  let loose: FormScan | null = null;
  let strict: FormScan | null = null;
  let hits = 0;
  let misses = 0;
  let invalidations = 0;
  let consumers = 0;
  let disposed = false;

  const observers = new Map<Document | ShadowRoot, MutationObserver>();
  const rootCleanups = new Map<Document | ShadowRoot, Array<() => void>>();
  const mutationListeners = new Map<Document | ShadowRoot, Set<RootMutationHandler>>();
  const pruneListeners = new Set<RootPruneHandler>();
  const shadowHostsByRoot = new WeakMap<ParentNode, Set<Element>>();

  function invalidate(): void {
    if (loose !== null || strict !== null) invalidations++;
    loose = null;
    strict = null;
  }

  const offFillMutation = onFillMutation(() => {
    invalidate();
  });

  function handleRecords(root: Document | ShadowRoot, records?: MutationRecord[]): void {
    let shouldInvalidate = !records || records.length === 0;
    const knownHosts = shadowHostsByRoot.get(root);
    if (records) {
      for (const rec of records) {
        if (rec.type === "childList") {
          shouldInvalidate = true;
          if (knownHosts && rec.addedNodes) {
            for (const n of Array.from(rec.addedNodes)) trackAddedShadowHosts(n, knownHosts);
          }
          if (knownHosts && knownHosts.size > 0 && rec.removedNodes && rec.removedNodes.length > 0) {
            for (const h of [...knownHosts]) {
              if (h.isConnected === false || !h.shadowRoot) knownHosts.delete(h);
            }
          }
        } else if (rec.type === "attributes") {
          if (!rec.attributeName || SCAN_INVALIDATE_ATTR_SET.has(rec.attributeName)) {
            shouldInvalidate = true;
          }
        }
      }
    }
    if (shouldInvalidate) invalidate();

    const listeners = mutationListeners.get(root);
    if (listeners && listeners.size > 0) {
      for (const fn of [...listeners]) {
        try { fn(records); } catch { /* a consumer listener error must not break others */ }
      }
    }
  }

  function flushPendingMutations(): void {
    for (const [root, mo] of [...observers]) {
      if (typeof mo.takeRecords !== "function") continue;
      let pending: MutationRecord[];
      try { pending = mo.takeRecords(); } catch { continue; }
      if (pending.length > 0) handleRecords(root, pending);
    }
  }

  function pruneObservers(): void {
    let prunedAny = false;
    for (const [r, mo] of [...observers]) {
      if (isRootAlive(r)) continue;
      prunedAny = true;
      try { mo.disconnect(); } catch { /* already gone */ }
      observers.delete(r);
      mutationListeners.delete(r);
      shadowHostsByRoot.delete(r);
      const offs = rootCleanups.get(r);
      if (offs) {
        for (const c of offs) { try { c(); } catch { /* ignore */ } }
        rootCleanups.delete(r);
      }
      for (const fn of [...pruneListeners]) {
        try { fn(r); } catch { /* ignore */ }
      }
    }
    if (prunedAny) invalidate();
  }

  function observeRoot(root: Document | ShadowRoot, onMutation?: RootMutationHandler): () => void {
    if (disposed) return () => {};
    pruneObservers();

    if (!observers.has(root) && observers.size < MAX_OBSERVED_ROOTS) {
      const offs: Array<() => void> = [];
      const add = (type: string, fn: (ev: Event) => void) => {
        if (typeof root.addEventListener !== "function") return;
        root.addEventListener(type, fn, true);
        offs.push(() => { root.removeEventListener?.(type, fn, true); });
      };
      add("input", () => { invalidate(); });
      add("change", () => { invalidate(); });
      add("load", ev => {
        if (!isFrameLoad(ev)) return;
        pruneObservers();
        invalidate();
      });
      rootCleanups.set(root, offs);

      if (typeof MutationObserver === "function") {
        const mo = new MutationObserver((records?: MutationRecord[]) => {
          handleRecords(root, records);
        });
        mo.observe(root, {
          childList: true,
          subtree: true,
          attributes: true,
          attributeFilter: [...SCAN_INVALIDATE_ATTRS],
        });
        observers.set(root, mo);
      }
    }

    if (onMutation) {
      let set = mutationListeners.get(root);
      if (!set) {
        set = new Set();
        mutationListeners.set(root, set);
      }
      set.add(onMutation);
      return () => {
        set?.delete(onMutation);
      };
    }
    return () => {};
  }

  function validateAndRefresh(cached: FormScan): FormScan | null {
    for (const r of cached.roots) {
      if ((r.nodeType === 9 || r.nodeType === 11) && !isRootAlive(r as Document | ShadowRoot)) {
        return null;
      }
    }
    let changed = false;
    const nextRefs: FieldRef[] = [];
    for (const ref of cached.refs) {
      for (const el of ref.els) {
        if (el.isConnected === false) return null;
        if ((el as HTMLInputElement).disabled === true) return null;
        if (typeof el.getAttribute === "function" && el.getAttribute("aria-disabled") === "true") return null;
      }
      let val: string[];
      try {
        val = readRefValue(ref);
      } catch {
        return null;
      }
      const by = filledBy(ref.els[0], val);
      if (sameValues(ref.info.value, val) && sameFilledBy(ref.info.filledBy, by)) {
        nextRefs.push(ref);
      } else {
        changed = true;
        const info: FieldInfo = { ...ref.info, value: val };
        if (by) info.filledBy = by;
        else delete info.filledBy;
        nextRefs.push({ ...ref, info });
      }
    }
    return changed ? { ...cached, refs: nextRefs } : cached;
  }

  function scan(opts: ScanOptions = {}): FormScan {
    const isStrict = opts.strict === true;
    flushPendingMutations();

    if (opts.fresh !== true) {
      const cached = isStrict ? strict : loose;
      if (cached) {
        const refreshed = validateAndRefresh(cached);
        if (refreshed) {
          hits++;
          if (isStrict) strict = refreshed;
          else loose = refreshed;
          return refreshed;
        }
        if (isStrict) strict = null;
        else loose = null;
      }
    }

    misses++;
    const result = scanForm(doc, {
      ...opts,
      strict: isStrict,
      shadowHosts: (root: ParentNode) => {
        if (root.nodeType !== 9 && root.nodeType !== 11) return undefined;
        if (!observers.has(root as Document | ShadowRoot)) return undefined;
        const set = shadowHostsByRoot.get(root);
        if (!set) return undefined;
        const live: Element[] = [];
        for (const h of [...set]) {
          if (h.isConnected === false || !h.shadowRoot) set.delete(h);
          else live.push(h);
        }
        return live;
      },
      onShadowHosts: (root: ParentNode, hosts: readonly Element[]) => {
        if (root.nodeType !== 9 && root.nodeType !== 11) return;
        shadowHostsByRoot.set(root, new Set(hosts));
      },
    });

    if (!disposed) {
      observeRoot(doc);
      for (const r of result.roots) {
        if (r.nodeType === 9 || r.nodeType === 11) observeRoot(r as Document | ShadowRoot);
      }
      if (isStrict) strict = result;
      else loose = result;
    }
    return result;
  }

  function dispose(): void {
    if (disposed) return;
    disposed = true;
    offFillMutation();
    for (const mo of observers.values()) {
      try { mo.disconnect(); } catch { /* ignore */ }
    }
    observers.clear();
    for (const offs of rootCleanups.values()) {
      for (const c of offs) { try { c(); } catch { /* ignore */ } }
    }
    rootCleanups.clear();
    mutationListeners.clear();
    pruneListeners.clear();
    loose = null;
    strict = null;
    onDispose?.();
  }

  return {
    scan,
    invalidate,
    observeRoot,
    onRootPruned(fn) {
      pruneListeners.add(fn);
      return () => { pruneListeners.delete(fn); };
    },
    pruneObservers,
    observedRoots: () => observers.size,
    acquire() { consumers++; },
    release() {
      consumers = Math.max(0, consumers - 1);
      if (consumers === 0) dispose();
    },
    dispose,
    stats: () => ({ hits, misses, invalidations }),
    knownShadowHosts: (root: ParentNode) => Array.from(shadowHostsByRoot.get(root) ?? []),
  };
}

/** Return the shared per-document ScanCoordinator, creating it on first use. */
export function getScanCoordinator(doc: Document): ScanCoordinator {
  let coord = coordinators.get(doc);
  if (!coord) {
    coord = createScanCoordinator(doc, () => {
      if (coordinators.get(doc) === coord) coordinators.delete(doc);
    });
    coordinators.set(doc, coord);
  }
  return coord;
}
