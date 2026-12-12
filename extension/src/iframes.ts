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
 * @deprecated Unscoped raw-text scan across all same-origin iframes. Use `scopedSubmitDocuments`
 * with post-click mutation observation instead.
 */
export function confirmedInDocuments(
  topDoc: Document,
  roots: readonly ParentNode[],
  isConfirmed: (text: string) => boolean,
): boolean {
  const checked = new Set<Document>();
  const checkDoc = (doc: Document | null | undefined): boolean => {
    if (!doc || checked.has(doc)) return false;
    checked.add(doc);
    const body = doc.body;
    const text = body?.innerText || body?.textContent || "";
    return isConfirmed(text);
  };
  if (checkDoc(topDoc)) return true;
  for (const r of roots) {
    if (r.nodeType === 9 && checkDoc(r as Document)) return true;
  }
  for (const r of [topDoc, ...roots]) {
    let frames: Element[];
    try {
      frames = Array.from(r.querySelectorAll("iframe, frame"));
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
      if (checkDoc(childDoc)) return true;
    }
  }
  return false;
}
