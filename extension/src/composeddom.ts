// Unified composed-DOM query, traversal, and observer runtime across open and closed
// Shadow DOM boundaries (Chrome, Safari, and test DOMs). Respects scan depth, node,
// and time budgets and stays realm-safe (nodeType/localName checks, never instanceof).
import { parentOf } from "./domwidget";
import { getRecordedShadowRoot } from "./shadow-hook";

export const COMPOSED_MAX_DEPTH = 4;
export const COMPOSED_MAX_NODES = 15_000;
export const COMPOSED_MAX_MS = 200;

export interface ComposedBudget {
  maxDepth?: number;
  maxNodes?: number;
  maxMs?: number;
}

/**
 * Resolve an element's open or closed ShadowRoot without exposing privileged data:
 *  1. Open `el.shadowRoot`
 *  2. Main-world hook registry (`getRecordedShadowRoot`, same-realm / Safari-equivalent DOMs)
 *  3. `chrome.dom.openOrClosedShadowRoot(el)` (Chrome isolated-world API)
 *  4. `browser.dom.openOrClosedShadowRoot(el)` (Safari/Firefox WebExtension API)
 *  5. `el.openOrClosedShadowRoot` (Firefox/WebKit fallback)
 */
export function shadowRootOf(el: Element | null | undefined): ShadowRoot | null {
  if (!el || typeof el !== "object") return null;
  try {
    const open = (el as { shadowRoot?: ShadowRoot | null }).shadowRoot;
    if (open) return open;
  } catch { /* ignore */ }
  const recorded = getRecordedShadowRoot(el);
  if (recorded) return recorded;
  try {
    if (typeof chrome !== "undefined" && typeof chrome.dom?.openOrClosedShadowRoot === "function") {
      const r = chrome.dom.openOrClosedShadowRoot(el);
      if (r) return r;
    }
  } catch { /* ignore */ }
  try {
    if (typeof browser !== "undefined" && typeof browser?.dom?.openOrClosedShadowRoot === "function") {
      const r = browser.dom.openOrClosedShadowRoot(el);
      if (r) return r;
    }
  } catch { /* ignore */ }
  try {
    const legacy = (el as { openOrClosedShadowRoot?: ShadowRoot | null }).openOrClosedShadowRoot;
    if (legacy) return legacy;
  } catch { /* ignore */ }
  return null;
}

/** Parent element in the composed tree, stepping out of open or closed shadow roots to their host. */
export function composedParent(el: Element): HTMLElement | null {
  return parentOf(el);
}

/** Nearest composed-tree ancestor (self included) matching `selector`, crossing shadow boundaries. */
export function composedClosest<T extends Element = HTMLElement>(el: Element, selector: string, maxDepth = 64): T | null {
  let cur: Element | null = el;
  for (let d = 0; cur && d <= maxDepth; d++, cur = parentOf(cur)) {
    try {
      if (typeof cur.matches === "function" && cur.matches(selector)) return cur as T;
    } catch {
      return null;
    }
  }
  return null;
}

function nowMs(): number {
  return typeof performance !== "undefined" && typeof performance.now === "function" ? performance.now() : Date.now();
}

function queryLocal<T extends Element>(root: ParentNode, selector: string): T[] {
  if (typeof (root as { querySelectorAll?: unknown }).querySelectorAll !== "function") return [];
  try {
    return Array.from(root.querySelectorAll<T>(selector));
  } catch (e) {
    if (e instanceof SyntaxError) return [];
    throw e;
  }
}

/**
 * Collect `root` and all open/closed descendant shadow roots within `maxDepth`,
 * `maxNodes`, and `maxMs` budgets. Cycle-safe.
 */
export function composedRoots(root: ParentNode | null | undefined, opts: ComposedBudget = {}): ParentNode[] {
  if (!root) return [];
  const maxDepth = opts.maxDepth ?? COMPOSED_MAX_DEPTH;
  const maxNodes = opts.maxNodes ?? COMPOSED_MAX_NODES;
  const maxMs = opts.maxMs ?? COMPOSED_MAX_MS;
  const t0 = nowMs();
  const seen = new Set<ParentNode>();
  const out: ParentNode[] = [];
  let scanned = 0;
  let capped = false;

  const visit = (node: ParentNode, depth: number): void => {
    if (capped || seen.has(node)) return;
    seen.add(node);
    out.push(node);

    const own = shadowRootOf(node as Element);
    if (own && depth < maxDepth) visit(own, depth + 1);

    if (depth >= maxDepth) return;
    if (typeof (node as { querySelectorAll?: unknown }).querySelectorAll !== "function") return;
    let all: Element[];
    try {
      all = Array.from(node.querySelectorAll("*"));
    } catch {
      return;
    }
    for (const el of all) {
      if (capped) return;
      if (++scanned > maxNodes || ((scanned & 255) === 0 && nowMs() - t0 > maxMs)) {
        capped = true;
        return;
      }
      const sr = shadowRootOf(el);
      if (sr) visit(sr, depth + 1);
    }
  };

  visit(root, 0);
  return out;
}

/**
 * All roots relevant to a widget element `el`: its own shadow root (if any), enclosing
 * ancestor shadow roots, its `ownerDocument`, and any open/closed shadow roots reachable
 * from its document (bounded by budget).
 */
export function composedRootsFor(el: Element, opts: ComposedBudget = {}): Node[] {
  const out: Node[] = [];
  const seen = new Set<Node>();
  const add = (n: Node | null | undefined): void => {
    if (!n || seen.has(n)) return;
    seen.add(n);
    out.push(n);
  };

  const doc = el.ownerDocument;
  if (doc) add(doc);

  let cur: Element | null = el;
  for (let d = 0; cur && d < 16; d++) {
    const r: Node | null = typeof cur.getRootNode === "function" ? cur.getRootNode() : null;
    if (r && r !== cur && r.nodeType === 11) {
      add(r);
      const host: Element | undefined = (r as { host?: Element }).host;
      if (host && host !== cur) { cur = host; continue; }
    }
    break;
  }

  if (doc) {
    for (const r of composedRoots(doc, opts)) add(r);
  }
  return out;
}

/** Query all elements matching `selector` across `root` and its open/closed shadow roots within budgets. */
export function composedQueryAll<T extends Element = HTMLElement>(
  root: ParentNode | null | undefined,
  selector: string,
  opts: ComposedBudget = {},
): T[] {
  if (!root) return [];
  const out: T[] = [];
  const seen = new Set<Element>();
  for (const r of composedRoots(root, opts)) {
    for (const el of queryLocal<T>(r, selector)) {
      if (!seen.has(el)) {
        seen.add(el);
        out.push(el);
      }
    }
  }
  return out;
}

/** Query the first element matching `selector` across `root` and its open/closed shadow roots. */
export function composedQueryFirst<T extends Element = HTMLElement>(
  root: ParentNode | null | undefined,
  selector: string,
  opts: ComposedBudget = {},
): T | null {
  if (!root) return null;
  for (const r of composedRoots(root, opts)) {
    if (typeof (r as { querySelector?: unknown }).querySelector === "function") {
      try {
        const hit = r.querySelector<T>(selector);
        if (hit) return hit;
      } catch { /* ignore */ }
    } else {
      const hits = queryLocal<T>(r, selector);
      if (hits[0]) return hits[0];
    }
  }
  return null;
}

/**
 * Find an element by exact `id` equality across `root` and its open/closed shadow roots
 * without constructing an untrusted CSS selector from `id`.
 */
export function composedGetById<T extends Element = HTMLElement>(
  root: ParentNode | null | undefined,
  id: string,
  opts: ComposedBudget = {},
): T | null {
  if (!root || !id) return null;
  const docLike = root as { getElementById?: (i: string) => Element | null };
  if (typeof docLike.getElementById === "function") {
    try {
      const direct = docLike.getElementById(id);
      if (direct) return direct as T;
    } catch { /* ignore */ }
  }
  for (const r of composedRoots(root, opts)) {
    const subDoc = r as { getElementById?: (i: string) => Element | null };
    if (r !== root && typeof subDoc.getElementById === "function") {
      try {
        const hit = subDoc.getElementById(id);
        if (hit) return hit as T;
      } catch { /* ignore */ }
    }
    for (const el of queryLocal<Element>(r, "[id]")) {
      if (el.getAttribute("id") === id) return el as T;
    }
  }
  return null;
}

/**
 * Observe DOM mutations across all composed roots for `target` (an Element, a Node, or a list of Nodes).
 * Returns an idempotent disconnect callback.
 */
export function observeComposedRoots(
  target: Element | Node | readonly Node[],
  onMutation: () => void,
  options: MutationObserverInit = { childList: true, attributes: true, characterData: true, subtree: true },
): () => void {
  const roots: Node[] = Array.isArray(target)
    ? [...target]
    : (target as Node).nodeType === 1
      ? composedRootsFor(target as Element)
      : [target as Node];
  const MO = (globalThis as { MutationObserver?: typeof MutationObserver }).MutationObserver;
  if (typeof MO !== "function" || roots.length === 0) return () => {};
  const observer = new MO(() => { onMutation(); });
  let attached = 0;
  for (const r of roots) {
    try {
      observer.observe(r, options);
      attached++;
    } catch { /* disconnected or non-Node mock */ }
  }
  if (attached === 0) return () => {};
  let active = true;
  return () => {
    if (!active) return;
    active = false;
    try { observer.disconnect(); } catch { /* ignore */ }
  };
}
