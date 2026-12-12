// Realm-safe helpers for same-origin iframes owned by the parent content script:
// viewport coordinate translation for top-level overlays, multi-root submit
// control discovery, and confirmation text checks across frame documents.

const MAX_FRAME_DEPTH = 16;
export const SUBMIT_CONTROL_SELECTOR = "button, input[type='submit'], [role='button']";

export interface ViewportRect {
  left: number;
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
  return {
    left: rect.left + offsetLeft,
    top: rect.top + offsetTop,
    bottom: rect.bottom + offsetTop,
  };
}

/** Collect all candidate submit controls across every scanned root without duplicates. */
export function collectSubmitControls(roots: readonly ParentNode[]): Element[] {
  const out: Element[] = [];
  const seen = new Set<Element>();
  for (const root of roots) {
    root.querySelectorAll(SUBMIT_CONTROL_SELECTOR).forEach(el => {
      if (!seen.has(el)) {
        seen.add(el);
        out.push(el);
      }
    });
  }
  return out;
}

/** Find a clickable final-submit control matching `label` across all scanned roots (realm-safe). */
export function findSubmitTarget(
  roots: readonly ParentNode[],
  label: string,
  isFinal: (text: string) => boolean,
  textOf: (el: Element) => string,
): HTMLElement | null {
  for (const el of collectSubmitControls(roots)) {
    const text = textOf(el);
    if (isFinal(text) && text === label && typeof (el as HTMLElement).click === "function") {
      return el as HTMLElement;
    }
  }
  return null;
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

/** Collect the top document and any accessible same-origin child iframe documents without duplicates. */
export function collectSameOriginDocuments(
  topDoc: Document,
  roots: readonly ParentNode[] = [],
): Document[] {
  const docs: Document[] = [];
  const seen = new Set<Document>();
  const add = (doc: Document | null | undefined): void => {
    if (!doc || seen.has(doc)) return;
    seen.add(doc);
    docs.push(doc);
  };
  add(topDoc);
  for (const r of roots) {
    if (r && r.nodeType === 9) add(r as Document);
  }
  const queue: ParentNode[] = [topDoc, ...roots];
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
 * Return the clicked submit target's ownerDocument and its enclosing same-origin ancestor
 * documents up to `topDoc`, excluding unrelated sibling iframes.
 */
export function scopedSubmitDocuments(topDoc: Document, target: Element | null): Document[] {
  const docs: Document[] = [];
  const seen = new Set<Document>();
  const add = (doc: Document | null | undefined): void => {
    if (doc && !seen.has(doc)) {
      seen.add(doc);
      docs.push(doc);
    }
  };
  let cur: Document | null = target?.ownerDocument ?? null;
  let depth = 0;
  while (cur && depth < MAX_FRAME_DEPTH) {
    add(cur);
    if (cur === topDoc) break;
    depth++;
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

/** Check whether confirmation appears in any document in `scopedDocs` (or `topDoc` if omitted). */
export function confirmedInDocuments(
  topDoc: Document,
  isConfirmed: (doc: Document) => boolean,
  scopedDocs?: readonly Document[],
): boolean {
  const checked = new Set<Document>();
  const list = scopedDocs && scopedDocs.length > 0 ? scopedDocs : [topDoc];
  for (const doc of list) {
    if (!doc || checked.has(doc)) continue;
    checked.add(doc);
    if (isConfirmed(doc)) return true;
  }
  return false;
}
