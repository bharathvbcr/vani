// Realm-safe helpers for same-origin iframes owned by the parent content script:
// viewport coordinate translation for top-level overlays, multi-root submit
// control discovery, and confirmation text checks across frame documents.

const MAX_FRAME_DEPTH = 16;
export const SUBMIT_CONTROL_SELECTOR = "button, input[type='submit'], [role='button']";

export interface ViewportRect {
  left: number;
  right?: number;
  top: number;
  bottom: number;
}

/**
 * Translate `target`'s bounding rect into `hostWindow`'s viewport coordinates
 * by walking `ownerDocument.defaultView.frameElement` up to `hostWindow` and
 * summing each enclosing frame's `getBoundingClientRect()` left/top offsets.
 */
export function frameRectInWindow(target: Element, hostWindow: Window): ViewportRect {
  const rect = target.getBoundingClientRect();
  let offsetLeft = 0;
  let offsetTop = 0;
  let win: Window | null = target.ownerDocument?.defaultView ?? null;
  let depth = 0;
  while (win && win !== hostWindow && depth < MAX_FRAME_DEPTH) {
    depth++;
    let frameEl: Element | null = null;
    try {
      frameEl = win.frameElement;
    } catch {
      break;
    }
    if (!frameEl || typeof frameEl.getBoundingClientRect !== "function") break;
    const fr = frameEl.getBoundingClientRect();
    offsetLeft += fr.left;
    offsetTop += fr.top;
    win = frameEl.ownerDocument?.defaultView ?? null;
  }
  const out: ViewportRect = {
    left: rect.left + offsetLeft,
    top: rect.top + offsetTop,
    bottom: rect.bottom + offsetTop,
  };
  if (Number.isFinite(rect.right)) out.right = rect.right + offsetLeft;
  return out;
}

const MAX_ANCESTOR_DEPTH = 64;

/**
 * Realm-safe check that a control is enabled and visible (not disabled, not
 * aria-disabled="true", and neither the control nor any ancestor or enclosing
 * frame is hidden via isHiddenLive using the element's own defaultView).
 */
export function isControlInteractive(
  el: Element | null | undefined,
  styleCache?: WeakMap<Element, CSSStyleDeclaration | null>,
): boolean {
  if (!el) return false;
  if ((el as { disabled?: unknown }).disabled === true) return false;
  if (typeof el.getAttribute === "function") {
    if (el.getAttribute("disabled") !== null) return false;
    if ((el.getAttribute("aria-disabled") ?? "").trim().toLowerCase() === "true") return false;
  }
  const view = (el as { ownerDocument?: Document | null }).ownerDocument?.defaultView ?? null;
  let cur: Element | null | undefined = el;
  let depth = 0;
  while (cur && depth < MAX_ANCESTOR_DEPTH) {
    if (isHiddenLive(cur, view, styleCache)) return false;
    cur = cur.parentElement ?? ((cur.parentNode as { host?: Element } | null)?.host ?? null);
    depth++;
  }
  if (view) {
    let frameEl: Element | null = null;
    try {
      frameEl = view.frameElement;
    } catch {
      frameEl = null;
    }
    if (frameEl && frameEl.nodeType === 1 && isFrameHidden(frameEl)) return false;
  }
  return true;
}

/** Collect all visible, enabled candidate submit controls across every scanned root without duplicates. */
export function collectSubmitControls(roots: readonly ParentNode[]): Element[] {
  const out: Element[] = [];
  const seen = new Set<Element>();
  const styleCache = new WeakMap<Element, CSSStyleDeclaration | null>();
  for (const root of roots) {
    root.querySelectorAll(SUBMIT_CONTROL_SELECTOR).forEach(el => {
      if (!seen.has(el)) {
        seen.add(el);
        if (isControlInteractive(el, styleCache)) out.push(el);
      }
    });
  }
  return out;
}

/** Find a clickable, visible, enabled final-submit control matching `label` across all scanned roots (realm-safe). */
export function findSubmitTarget(
  roots: readonly ParentNode[],
  label: string,
  isFinal: (text: string, el: Element) => boolean,
  textOf: (el: Element) => string,
): HTMLElement | null {
  for (const el of collectSubmitControls(roots)) {
    const text = textOf(el);
    if (isFinal(text, el) && text === label && typeof (el as HTMLElement).click === "function") {
      return el as HTMLElement;
    }
  }
  return null;
}

/**
 * Return only the clicked submit control's document and its enclosing ancestor documents up to `topDoc`.
 * Unrelated sibling iframes are excluded so their DOMs are never scanned or observed for confirmation.
 */
export function scopedSubmitDocuments(topDoc: Document, target: Element | null): Document[] {
  const docs: Document[] = [];
  const seen = new Set<Document>();
  const add = (doc: Document | null | undefined): void => {
    if (!doc || seen.has(doc)) return;
    seen.add(doc);
    docs.push(doc);
  };

  let cur: Document | null = target?.ownerDocument ?? null;
  let depth = 0;
  while (cur && depth < MAX_FRAME_DEPTH) {
    depth++;
    add(cur);
    if (cur === topDoc) break;
    let frameEl: Element | null = null;
    try {
      frameEl = cur.defaultView?.frameElement ?? null;
    } catch {
      break;
    }
    if (!frameEl) break;
    cur = frameEl.ownerDocument ?? null;
  }
  add(topDoc);
  return docs;
}

/**
 * Read visible text from a DOM node without falling back to `textContent` when `innerText` is
 * supported (even if `innerText` is `""`, e.g. when all markup is hidden).
 * Minimal fake DOMs in unit tests that omit `innerText` fall back to `textContent`.
 */
export function visibleText(node: { innerText?: unknown; textContent?: unknown } | null | undefined): string {
  if (!node) return "";
  if ("innerText" in node && typeof node.innerText === "string") return node.innerText;
  return typeof node.textContent === "string" ? node.textContent : "";
}

import { isHiddenLive } from "./visibility";

function isFrameHidden(frame: Element, fallbackView?: Window | null): boolean {
  const view = (frame as { ownerDocument?: Document | null }).ownerDocument?.defaultView ?? fallbackView ?? null;
  let cur: Element | null | undefined = frame;
  let depth = 0;
  while (cur && depth < 32) {
    if (isHiddenLive(cur, view)) return true;
    cur = cur.parentElement;
    depth++;
  }
  return false;
}

/** Collect the top document and any accessible visible same-origin child iframe documents without duplicates. */
export function collectSameOriginDocuments(
  topDoc: Document,
  roots: readonly ParentNode[] = [],
  view?: Window | null,
): Document[] {
  const fallbackView = view ?? topDoc.defaultView ?? null;
  const docs: Document[] = [];
  const seen = new Set<Document>();
  const add = (doc: Document | null | undefined): void => {
    if (!doc || seen.has(doc)) return;
    seen.add(doc);
    docs.push(doc);
  };
  add(topDoc);
  const queue: ParentNode[] = [topDoc];
  for (const r of roots) {
    if (!r) continue;
    if (r.nodeType === 9 && r !== topDoc) {
      let fe: Element | null = null;
      try { fe = (r as Document).defaultView?.frameElement ?? null; } catch { /* ignore */ }
      if (fe && fe.nodeType === 1 && isFrameHidden(fe, fallbackView)) continue;
      add(r as Document);
    }
    queue.push(r);
  }
  const visitedRoots = new Set<ParentNode>();
  let steps = 0;
  while (queue.length > 0 && steps < 64) {
    const r = queue.shift()!;
    if (!r || visitedRoots.has(r)) continue;
    visitedRoots.add(r);
    steps++;
    let frames: Element[];
    try {
      frames = Array.from(r.querySelectorAll?.("iframe, frame") ?? []);
    } catch {
      continue;
    }
    for (const frame of frames) {
      if (isFrameHidden(frame, fallbackView)) continue;
      let childDoc: Document | null = null;
      try {
        childDoc = (frame as HTMLIFrameElement).contentDocument;
      } catch {
        continue;
      }
      if (childDoc && !seen.has(childDoc)) {
        add(childDoc);
        queue.push(childDoc);
      }
    }
  }
  return docs;
}

/**
 * @deprecated Unscoped raw-text scan across all same-origin iframes. Use `scopedSubmitDocuments`
 * with post-click mutation observation instead.
 */
export function confirmedInDocuments(
  topDoc: Document,
  roots: readonly ParentNode[],
  isConfirmed: (text: string) => boolean,
): boolean {
  for (const doc of collectSameOriginDocuments(topDoc, roots)) {
    if (isConfirmed(visibleText(doc.body))) return true;
  }
  return false;
}
