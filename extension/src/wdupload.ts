// Workday's upload widget (the Resume/CV box of My Experience). Read live from Safari 2026-12-04, no file chosen: the section is
// [role=group][aria-labelledby="Resume/CV-section"] holding elements with data-automation-id attachments-FileUpload,
// file-upload-drop-zone and select-files (the visible "Select files" button), and ONE input[type=file]
// (data-automation-id=file-upload-input-ref) that has no client rects.
// INFERRED, not read: an uploaded file is shown as an element with data-automation-id "file-upload-item" (the marker
// formaudit.ts and entries.ts already read, there as a substring), and the page may clear the input once it has the file. A page whose items look
// otherwise never confirms an upload here: Fill then says the page did not take the file, and leaves the box as it was.
// One owner of those markers for the scan (extract.ts), Fill (fill.ts) and the form audit's write check (content.ts).

const WIDGET = "[data-automation-id='attachments-FileUpload'], [data-automation-id='file-upload-drop-zone']";
const PICK = "[data-automation-id='select-files']";
/** The marker of an uploaded file's item: formaudit.ts and entries.ts read it as a substring, here it is exact so a list around the items is not one. */
export const UPLOAD_ITEM = "[data-automation-id='file-upload-item']";

/** How long Fill waits for the widget to show a file it was given: a Workday upload is a request to the server before it is an item. */
export const UPLOAD_CONFIRM_MS = 8_000;

/**
 * The Workday upload widget a file input belongs to: the nearest group (the section) that holds one of its markers, else the
 * marker element around the input. Null for any other file input, whatever hides it.
 */
export function uploadRoot(el: Element): Element | null {
  const input = el as HTMLInputElement;
  if (el.localName !== "input" || input.type !== "file") return null;
  const group = el.closest("[role=group]");
  if (group && group.querySelector(`${WIDGET}, ${PICK}`)) return group;
  return el.closest(WIDGET);
}

/**
 * Whether a section's label asks for an application document Fill attaches: the resume (Resume/CV, Curriculum Vitae) or a cover letter.
 * Another hidden Workday upload (a transcript, other attachments) is left as it always was: unseen, with no row.
 */
export function readsAsApplicationDoc(label: string): boolean {
  const w = label.slice(0, 300).normalize("NFD").replace(/[̀-ͯ]/g, "").toLowerCase().split(/[^a-z]+/).filter(Boolean);
  return w.some(x => x === "resume" || x === "resumes" || x === "cv" || x === "cvs") || w.some((x, i) => x === "curriculum" && w[i + 1] === "vitae") || w.some((x, i) => x === "cover" && w[i + 1] === "letter");
}

/** The wait for an upload to show: its own bound, never past the fill's deadline (epoch ms, absent: no deadline). */
export function uploadWaitMs(bound: number, until: number | undefined, now: number): number {
  return until === undefined ? bound : Math.max(0, Math.min(bound, until - now));
}

const DELETE_WORDS = /\b(delete|remove)\b/i;

/** Every element of the widget that could later show a file, as it is before a file is sent. */
export function uploadSnapshot(root: Element): Set<Element> {
  return new Set(Array.from(root.querySelectorAll("[data-automation-id], button")));
}

/**
 * Whether the widget now shows the file it was sent: the exact item, or a looser structural sign (an element with an automation id,
 * or a button that reads as delete or remove, that was not there before). The file's name is never looked for.
 */
export function uploadChanged(root: Element, before: ReadonlySet<Element>, input: Element): boolean {
  if (root.querySelector(UPLOAD_ITEM)) return true;
  for (const n of Array.from(root.querySelectorAll("[data-automation-id], button"))) {
    if (before.has(n) || n === input || n.contains(input)) continue;
    if (n.hasAttribute("data-automation-id")) return true;
    if (n.localName === "button" && DELETE_WORDS.test(`${n.getAttribute("aria-label") ?? ""} ${n.getAttribute("data-automation-id") ?? ""}`)) return true;
  }
  return false;
}

// What Vani has sent to a widget on this page. A send the page did not visibly confirm (the item's markup is not read, only
// inferred) must never be repeated by a later Fill or the offer's overwrite: that would upload the file twice. Keyed by the
// page (origin and path) and the section, as entries.ts keys what Fill made; a record from another page is dropped.
const sent = new Map<string, { page: string; saw: boolean }>();

function sentKey(el: Element): { page: string; key: string } | null {
  const root = uploadRoot(el);
  if (!root) return null;
  const loc = el.ownerDocument.location;
  const page = `${loc?.origin ?? ""}${loc?.pathname ?? ""}`;
  return { page, key: `${page}|${root.getAttribute("aria-labelledby") ?? root.getAttribute("data-automation-id") ?? ""}` };
}

export function noteUploadSent(el: Element): void {
  const k = sentKey(el);
  if (!k) return;
  for (const [key, v] of sent) if (v.page !== k.page) sent.delete(key);
  sent.set(k.key, { page: k.page, saw: false });
}

const resetListeners: Array<() => void> = [];
let resetting = false;

/** Register a callback invoked whenever resetUploadsSent() runs. */
export function onUploadsReset(fn: () => void): void {
  if (!resetListeners.includes(fn)) resetListeners.push(fn);
}

/** Forget every record (a test starting a new page or an SPA route change). */
export function resetUploadsSent(): void {
  sent.clear();
  if (resetting) return;
  resetting = true;
  try {
    for (const fn of resetListeners) fn();
  } finally {
    resetting = false;
  }
}

export function forgetUploadSent(el: Element): void {
  const k = sentKey(el);
  if (k) sent.delete(k.key);
}

/** Whether a file Vani sent to this widget on this page is still taken to be there: one the widget showed and then lost (the person deleted it) is not. */
export function uploadWasSent(el: Element): boolean {
  const k = sentKey(el);
  const rec = k ? sent.get(k.key) : undefined;
  if (!k || !rec) return false;
  if (uploadItems(el) > 0) { rec.saw = true; return true; }
  if (rec.saw) { sent.delete(k.key); return false; }
  return true;
}

/** Maximum ancestor depth walked when looking for a visible upload trigger or dropzone around a hidden file input. */
export const MAX_WIDGET_DEPTH = 5;

const STOP_TAGS = new Set(["form", "body", "html", "main"]);
const UPLOAD_CUE = /(upload|drop-?zone|attach|file-?pick|file-?select|file-?btn|select-?files|file-?input)/i;
const UPLOAD_TRIGGER_WORDS = /\b(attach|upload|browse|choose|select|add|drop|import|pick|replace|change|resume|cv|cover\s+letter|file|files|document|pdf)\b/i;
const DROPZONE_TEXT = /drag\s*(and|&)\s*drop|drop\s+(your\s+)?(file|files|resume|cv|document|here)|click\s+to\s+(upload|browse|attach)/i;

function parentEl(n: Element): Element | null {
  if (n.parentElement) return n.parentElement;
  const root = n.getRootNode?.();
  if (root && (root as ShadowRoot).nodeType === 11 && (root as ShadowRoot).host) return (root as ShadowRoot).host;
  return null;
}

function isDisabledFieldset(fs: Element, el: Element): boolean {
  if (fs.localName !== "fieldset") return false;
  const disabled = (fs as HTMLFieldSetElement).disabled === true || fs.hasAttribute("disabled");
  if (!disabled) return false;
  const firstLegend = Array.from(fs.children).find(c => c.localName === "legend");
  return !(firstLegend && firstLegend.contains(el));
}

function isHiddenNode(n: Element): boolean {
  if (n.hasAttribute("hidden") || n.hasAttribute("inert") || (n as HTMLElement).inert === true) return true;
  if (n.getAttribute("aria-hidden") === "true" || n.getAttribute("aria-disabled") === "true") return true;
  const cs = n.ownerDocument?.defaultView?.getComputedStyle?.(n);
  if (cs) return cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse" || cs.opacity === "0";
  const st = (n as HTMLElement).style;
  return !!st && (st.display === "none" || st.visibility === "hidden" || st.visibility === "collapse" || st.opacity === "0");
}

/** True when any ancestor of `el` is hidden (display:none, visibility:hidden, opacity:0, hidden, aria-hidden), inert, or disabled. */
export function hasHiddenOrDisabledAncestor(el: Element): boolean {
  for (let p = parentEl(el); p; p = parentEl(p)) {
    if (isHiddenNode(p) || isDisabledFieldset(p, el)) return true;
  }
  return false;
}

function isTriggerVisible(n: Element): boolean {
  if (!n.isConnected) return false;
  if ((n as HTMLButtonElement).disabled === true || n.hasAttribute("disabled")) return false;
  if (isHiddenNode(n)) return false;
  if (n.getClientRects().length === 0) return false;
  const cs = n.ownerDocument?.defaultView?.getComputedStyle?.(n);
  if (cs) {
    if (cs.clip === "rect(0px, 0px, 0px, 0px)" || cs.clip === "rect(0, 0, 0, 0)") return false;
    if (cs.clipPath && /inset\(\s*(50%|100%)/.test(cs.clipPath)) return false;
    if (typeof n.getBoundingClientRect === "function") {
      const r = n.getBoundingClientRect();
      if (r.width === 0 || r.height === 0) return false;
      if (r.width <= 1 && r.height <= 1 && cs.overflow === "hidden") return false;
    }
  }
  return !hasHiddenOrDisabledAncestor(n);
}

function hasUploadCue(n: Element): boolean {
  const bag = `${n.getAttribute("class") ?? ""} ${n.id ?? ""} ${n.getAttribute("data-testid") ?? ""} ${n.getAttribute("data-automation-id") ?? ""} ${n.getAttribute("aria-label") ?? ""}`;
  return UPLOAD_CUE.test(bag);
}

/**
 * A native button that submits or resets its form when clicked. A missing or invalid `type` is the submit state, so a
 * plain <button>Upload application</button> inside a form is a submit control, never an upload trigger. A button with no
 * form owner cannot submit anything.
 */
function submitsForm(n: Element): boolean {
  const raw = (n.getAttribute("type") ?? "").trim().toLowerCase();
  if (raw === "button") return false;
  if (raw === "reset") return true;
  const owner = (n as HTMLButtonElement).form ?? n.closest?.("form") ?? null;
  return owner !== null;
}

function isUploadTrigger(n: Element, containerHasCue: boolean): boolean {
  if (!isTriggerVisible(n)) return false;
  const tag = n.localName;
  if (tag === "button" && submitsForm(n)) return false;
  const text = `${n.textContent ?? ""} ${n.getAttribute("aria-label") ?? ""} ${n.getAttribute("title") ?? ""}`.slice(0, 300).trim();
  if (tag === "a") {
    const href = (n.getAttribute("href") ?? "").trim();
    if (href && href !== "#" && !href.startsWith("javascript:") && !UPLOAD_TRIGGER_WORDS.test(text) && !hasUploadCue(n)) return false;
  }
  if (UPLOAD_TRIGGER_WORDS.test(text) || hasUploadCue(n)) return true;
  if (containerHasCue && (tag === "button" || n.getAttribute("role") === "button") && text === "") return true;
  return false;
}

function isDropzoneContainer(cur: Element): boolean {
  if (!isTriggerVisible(cur)) return false;
  const tag = cur.localName;
  if (tag === "label") return true;
  if (tag === "button") return !submitsForm(cur);
  if (tag === "a" || cur.getAttribute("role") === "button") return isUploadTrigger(cur, true);
  const text = (cur.textContent ?? "").slice(0, 300);
  if (DROPZONE_TEXT.test(text)) return true;
  if (hasUploadCue(cur) && cur.hasAttribute("tabindex")) return true;
  return false;
}

function preferSemanticGroup(el: Element, fallback: HTMLElement): HTMLElement {
  let cur = parentEl(el);
  for (let depth = 1; cur && depth <= MAX_WIDGET_DEPTH; depth++, cur = parentEl(cur)) {
    if (STOP_TAGS.has(cur.localName)) break;
    if (cur.querySelectorAll("input[type='file']").length > 1) break;
    if ((cur.localName === "fieldset" || cur.getAttribute("role") === "group") && isTriggerVisible(cur)) return cur as HTMLElement;
  }
  return fallback;
}

/**
 * Resolve the visible, active upload widget container backing an `input[type="file"]` across ATS platforms:
 *  1. Workday automation containers (`uploadRoot`),
 *  2. Visible associated `<label>` elements,
 *  3. Bounded ancestor containers (at most `MAX_WIDGET_DEPTH` levels, stopping at form boundaries or multi-file containers)
 *     holding a visible upload button, link, or dropzone trigger.
 * Returns null if the input is disabled, inside an inert/hidden/disabled ancestor, or has no visible upload trigger.
 */
export function uploadWidget(el: Element): HTMLElement | null {
  const input = el as HTMLInputElement;
  if (el.localName !== "input" || input.type !== "file") return null;
  if (!el.isConnected) return null;
  if (input.disabled === true || el.hasAttribute("disabled") || el.getAttribute("aria-disabled") === "true" || el.hasAttribute("inert") || (el as HTMLElement).inert === true) return null;
  if (hasHiddenOrDisabledAncestor(el)) return null;

  const wd = uploadRoot(el);
  if (wd) {
    const active = Array.from(wd.querySelectorAll(`${WIDGET}, ${PICK}`)).some(isTriggerVisible) || (wd.matches(WIDGET) && isTriggerVisible(wd));
    return active ? (wd as HTMLElement) : null;
  }

  const labels: Element[] = input.labels ? Array.from(input.labels) : [];
  if (labels.length === 0) {
    const wrapping = el.closest?.("label");
    if (wrapping) labels.push(wrapping);
    if (el.id && el.ownerDocument?.querySelectorAll) {
      try {
        const esc = typeof CSS !== "undefined" && typeof CSS.escape === "function" ? CSS.escape(el.id) : el.id.replace(/["\\]/g, "\\$&");
        for (const l of Array.from(el.ownerDocument.querySelectorAll(`label[for="${esc}"]`))) if (!labels.includes(l)) labels.push(l);
      } catch {}
    }
  }
  const visibleLabel = labels.find(isTriggerVisible);
  if (visibleLabel) return preferSemanticGroup(el, visibleLabel as HTMLElement);

  let cur = parentEl(el);
  for (let depth = 1; cur && depth <= MAX_WIDGET_DEPTH; depth++, cur = parentEl(cur)) {
    if (STOP_TAGS.has(cur.localName)) break;
    if (cur.querySelectorAll("input[type='file']").length > 1) break;
    if (isDropzoneContainer(cur)) return preferSemanticGroup(el, cur as HTMLElement);
    const cue = hasUploadCue(cur);
    const triggers = cur.querySelectorAll("button, a, [role='button'], [tabindex]:not([tabindex='-1'])");
    for (const trig of Array.from(triggers)) {
      if (trig === el) continue;
      if (isUploadTrigger(trig, cue)) return preferSemanticGroup(el, cur as HTMLElement);
    }
  }
  return null;
}

/** A hidden file input counts as seen when its resolved upload widget (Workday or platform-agnostic) is visible and active. */
export function uploadSeen(el: Element): boolean {
  return uploadWidget(el) !== null;
}

/** The uploaded-file items the widget shows now (0 for an input that is not in a Workday widget). */
export function uploadItems(el: Element): number {
  return uploadRoot(el)?.querySelectorAll(UPLOAD_ITEM).length ?? 0;
}
