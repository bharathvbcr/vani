// Pure, zero-dependency keyed DOM reconciliation helpers for the in-page panel.
// Preserves DOM node identity, keyboard focus, hover state, and scroll position across live rescans.
// ASCII-only; reaches the DOM only through elements passed in.

const KEY_ATTR = "data-vani-key";

let nextElementId = 1;
const elementIds = new WeakMap<Element, number>();
const buttonHandlers = new WeakMap<HTMLButtonElement, () => void>();

/** Stable monotonic key for a live page Element across rescans, falling back when no element is present. */
export function stableElementKey(el: Element | null | undefined, fallback: string): string {
  if (!el) return "f:" + fallback;
  let id = elementIds.get(el);
  if (id === undefined) {
    id = nextElementId++;
    elementIds.set(el, id);
  }
  return "e:" + id;
}

/** Update textContent only when changed to avoid unnecessary DOM mutations. */
export function patchText(el: Element, text: string): void {
  if (el.textContent !== text) el.textContent = text;
}

/** Update or remove an attribute only when changed. */
export function patchAttr(el: Element, name: string, value: string | null): void {
  if (value === null) {
    if (el.hasAttribute(name)) el.removeAttribute(name);
    return;
  }
  if (el.getAttribute(name) !== value) el.setAttribute(name, value);
}

/** Attach one permanent click listener per button and swap its callback in place on rescan. */
export function setButtonHandler(btn: HTMLButtonElement, onClick: () => void): void {
  const bound = buttonHandlers.has(btn);
  buttonHandlers.set(btn, onClick);
  if (bound) return;
  btn.addEventListener("click", () => {
    buttonHandlers.get(btn)?.();
  });
}

/** True when activeElement in the element's shadow root or document is inside el. */
export function hasFocusWithin(el: Element | null | undefined): boolean {
  if (!el) return false;
  const active = activeIn(el);
  return !!active && el.contains(active);
}

/**
 * Focuses el and reports whether focus landed on it. A node that cannot take focus (a custom element's host with no
 * tabindex, say) takes the focus() call and does nothing, so a caller that assumed success would skip its fallback.
 */
export function focusLanded(el: HTMLElement, opts?: FocusOptions): boolean {
  el.focus(opts);
  return activeIn(el) === el;
}

/** Active element inside the element's shadow root or document. */
export function activeIn(el: Element): Element | null {
  const root = typeof el.getRootNode === "function" ? el.getRootNode() : null;
  return (root as { activeElement?: Element | null } | null)?.activeElement ?? null;
}

export interface FocusHandoffOptions extends FocusOptions {
  /** Pre-captured result of hasFocusWithin(outgoing) for transitions that must reveal fallbacks before focusing. */
  hadFocus?: boolean;
}

function isFocusableFallback(
  el: HTMLElement | null | undefined,
  outgoing: Element | null | undefined,
): el is HTMLElement {
  if (!el) return false;
  if (outgoing && outgoing.contains(el)) return false;
  if (el.isConnected === false) return false;
  if ((el as HTMLButtonElement).disabled) return false;
  if (typeof el.closest === "function" && el.closest("[hidden]")) return false;
  if (typeof el.hasAttribute === "function" && el.hasAttribute("hidden")) return false;
  if (el.style?.display === "none") return false;
  if (typeof el.focus !== "function") return false;
  return true;
}

/**
 * Move focus from an outgoing container to the first valid, focusable fallback element.
 * Moves focus only when outgoing currently holds focus (or when opts.hadFocus is explicitly true).
 */
export function handoffFocus(
  outgoing: Element | null | undefined,
  fallbacks: readonly (HTMLElement | null | undefined)[],
  opts?: FocusHandoffOptions,
): HTMLElement | null {
  const hadFocus = opts?.hadFocus !== undefined ? opts.hadFocus : hasFocusWithin(outgoing);
  if (!hadFocus) return null;
  const focusOpts: FocusOptions | undefined =
    opts?.preventScroll !== undefined ? { preventScroll: opts.preventScroll } : undefined;
  for (const el of fallbacks) {
    if (!isFocusableFallback(el, outgoing)) continue;
    if (focusLanded(el, focusOpts)) return el;
  }
  return null;
}

export interface OverflowTabindexController {
  /** Re-measure scrollHeight vs clientHeight and sync tabindex, role, and aria-label. */
  sync(): boolean;
  /** Disconnect any attached ResizeObserver. */
  disconnect(): void;
}

/**
 * Toggle tabindex="0", role="region" (not on a ul/ol, nor over an author's role), and aria-label on a read-only
 * scrollable container when its content overflows vertically (scrollHeight > clientHeight), and remove them when it fits.
 */
export function syncOverflowTabindex(el: HTMLElement, label: string): boolean {
  const overflowing = el.scrollHeight > el.clientHeight;
  patchAttr(el, "tabindex", overflowing ? "0" : null);
  // role="region" would replace a list's own role (screen readers lose "list, N items"), and an author's role is not
  // ours to drop: only a container with no role gets region, and only the region this sets is taken away.
  const tag = String(el.tagName ?? "").toLowerCase();
  const role = el.getAttribute("role");
  if (tag !== "ul" && tag !== "ol" && (role === null || role === "region")) {
    patchAttr(el, "role", overflowing ? "region" : null);
  }
  patchAttr(el, "aria-label", overflowing ? label : null);
  return overflowing;
}

/**
 * Keep a read-only scrollable container's tabindex="0", role="region", and aria-label synced
 * with its vertical overflow state via ResizeObserver (when available) and manual sync() calls.
 */
export function observeOverflowTabindex(el: HTMLElement, label: string): OverflowTabindexController {
  const sync = (): boolean => syncOverflowTabindex(el, label);
  sync();
  let ro: ResizeObserver | null = null;
  if (typeof ResizeObserver === "function") {
    ro = new ResizeObserver(() => { sync(); });
    ro.observe(el);
  }
  return {
    sync,
    disconnect(): void {
      ro?.disconnect();
      ro = null;
    },
  };
}

export interface ReconcileOptions<T, E extends HTMLElement = HTMLElement> {
  keyOf: (item: T, index: number) => string;
  create: (item: T, key: string) => E;
  update: (el: E, item: T, key: string) => void;
}

export interface ReconcileResult {
  /** True when a child that contained activeElement was removed, disabled, or blurred during reconciliation. */
  lostFocus: boolean;
}

/**
 * Reconcile parent's element children against items by data-vani-key.
 * Existing nodes with matching keys are updated in place and never detached or moved when already in order,
 * keeping focused controls mounted without synthetic re-focusing.
 */
export function reconcileKeyedChildren<T, E extends HTMLElement = HTMLElement>(
  parent: HTMLElement,
  items: readonly T[],
  opts: ReconcileOptions<T, E>,
): ReconcileResult {
  const active = activeIn(parent);
  const hadFocus = !!active && parent.contains(active);
  const existing = new Map<string, E>();
  for (const child of parent.children) {
    const k = child.getAttribute(KEY_ATTR);
    if (k && !existing.has(k)) existing.set(k, child as E);
  }

  const seen = new Map<string, number>();
  const desired: E[] = [];
  const keep = new Set<Element>();

  for (let i = 0; i < items.length; i++) {
    const item = items[i]!;
    const base = opts.keyOf(item, i);
    const n = (seen.get(base) ?? 0) + 1;
    seen.set(base, n);
    const key = JSON.stringify([base, n]);

    let node = existing.get(key);
    if (node) {
      opts.update(node, item, key);
    } else {
      node = opts.create(item, key);
      node.setAttribute(KEY_ATTR, key);
    }
    desired.push(node);
    keep.add(node);
  }

  let lostFocus = false;
  for (const child of [...parent.children]) {
    if (!keep.has(child)) {
      if (active && child.contains(active)) lostFocus = true;
      child.remove();
    }
  }

  for (let i = 0; i < desired.length; i++) {
    const node = desired[i]!;
    const current = parent.children[i] ?? null;
    if (current !== node) {
      const movingFocus = !!active && node.contains(active);
      parent.insertBefore(node, current);
      if (movingFocus && activeIn(parent) !== active) {
        if (typeof (active as HTMLElement).focus === "function" && (active as HTMLElement).isConnected !== false) {
          (active as HTMLElement).focus({ preventScroll: true });
        }
        if (activeIn(parent) !== active) lostFocus = true;
      }
    }
  }

  if (hadFocus && !lostFocus) {
    if ((active as HTMLButtonElement).disabled || !parent.contains(active) || activeIn(parent) !== active) {
      lostFocus = true;
    }
  }

  return { lostFocus };
}
