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

/** How long Fill waits for the widget to show a file it was given: an async upload is a request to the server before it is an item. */
export const UPLOAD_CONFIRM_MS = 8_000;

/** Short settle window for synchronous native file inputs before confirming without waiting for UPLOAD_CONFIRM_MS. */
export const UPLOAD_SETTLE_MS = 50;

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
const PENDING_ATTR_CUE = /(spinner|uploading|progressbar|in-?progress|loading)/i;
const PENDING_TEXT = /\b(uploading|processing|parsing|scanning)\b/i;
const PLACEHOLDER_FILENAME = /^(no\s+file(\s+(chosen|selected|attached))?|none|choose\s+a?\s*file|select\s+a?\s*file)$/i;

/** Cross-portal selectors for explicit uploaded-file items, previews, pills, and file-name displays. */
const ATTACHMENT_ITEM_SELECTOR = [
  UPLOAD_ITEM,
  ".attached-document",
  ".file-name",
  "[class*='file-name']",
  "[class*='filename']",
  "[class*='file-preview']",
  "[class*='file-pill']",
  "[class*='attachment-item']",
  "[class*='uploaded-file']",
  "[class*='uploaded']",
  "[data-testid*='file-item']",
  "[data-testid*='uploaded-file']",
  "[data-testid*='file-preview']",
  "[data-qa*='file-item']",
  "[data-qa*='uploaded']",
].join(", ");

const SNAPSHOT_SELECTOR = `[data-automation-id], button, [role='button'], a, [role='progressbar'], progress, [aria-busy='true'], ${ATTACHMENT_ITEM_SELECTOR}`;

function isPendingNode(n: Element): boolean {
  if (n.getAttribute("aria-busy") === "true" || n.getAttribute("role") === "progressbar" || n.localName === "progress") return true;
  const bag = `${n.getAttribute("class") ?? ""} ${n.id ?? ""} ${n.getAttribute("data-testid") ?? ""} ${n.getAttribute("data-automation-id") ?? ""} ${n.getAttribute("aria-label") ?? ""}`;
  return PENDING_ATTR_CUE.test(bag);
}

function isDeleteControl(n: Element, input: Element): boolean {
  if (n === input || n.contains(input) || isHiddenNode(n)) return false;
  const tag = n.localName;
  if (tag !== "button" && tag !== "a" && n.getAttribute("role") !== "button") return false;
  if (tag === "button" && submitsForm(n)) return false;
  const bag = `${n.getAttribute("aria-label") ?? ""} ${n.getAttribute("title") ?? ""} ${n.getAttribute("data-automation-id") ?? ""} ${n.getAttribute("data-testid") ?? ""} ${(n.textContent ?? "").slice(0, 120)}`;
  return DELETE_WORDS.test(bag);
}

function isFilenameElement(n: Element): boolean {
  const cls = n.getAttribute("class") ?? "";
  return /(^|\s)(file-?name|filename)(\s|$)/i.test(cls) || /file-?name|filename/i.test(cls);
}

function isAttachmentItemNode(n: Element, input: Element): boolean {
  if (n === input || n.contains(input) || isHiddenNode(n) || isPendingNode(n)) return false;
  // Never treat Workday's empty list container ("file-upload-items") as an uploaded item.
  if (n.getAttribute("data-automation-id") === "file-upload-items") return false;
  if (n.matches(UPLOAD_ITEM)) return true;
  if (isDeleteControl(n, input)) return true;
  if (n.matches(ATTACHMENT_ITEM_SELECTOR)) {
    if (isFilenameElement(n)) {
      const text = (n.textContent ?? "").replace(/\s+/g, " ").trim();
      if (!text || PLACEHOLDER_FILENAME.test(text)) return false;
    }
    return true;
  }
  return false;
}

/** Whether the upload container currently shows active async upload activity (spinner, progress bar, aria-busy, or newly added uploading status). */
export function isUploadPending(root: Element, before?: ReadonlySet<Element>): boolean {
  if (root.getAttribute("aria-busy") === "true") return true;
  const nodes = Array.from(root.querySelectorAll("[aria-busy='true'], [role='progressbar'], progress, [class*='spinner'], [class*='loading'], [class*='uploading'], [class*='progress'], [data-testid], [data-automation-id], [role='status'], span, div, p"));
  for (const n of nodes) {
    if (isHiddenNode(n)) continue;
    if (n.getAttribute("aria-busy") === "true" || n.getAttribute("role") === "progressbar" || n.localName === "progress") return true;
    if (before && before.has(n)) continue;
    if (isPendingNode(n)) return true;
    const text = (n.textContent ?? "").replace(/\s+/g, " ").trim();
    if (text.length > 0 && text.length <= 160 && PENDING_TEXT.test(text)) return true;
  }
  return false;
}

/** Every element of the widget that could later show a file, as it is before a file is sent. */
export function uploadSnapshot(root: Element): Set<Element> {
  const out = new Set<Element>();
  for (const n of Array.from(root.querySelectorAll(SNAPSHOT_SELECTOR))) {
    if (isHiddenNode(n)) continue;
    if (isFilenameElement(n)) {
      const text = (n.textContent ?? "").replace(/\s+/g, " ").trim();
      if (!text || PLACEHOLDER_FILENAME.test(text)) continue;
    }
    out.add(n);
  }
  return out;
}

/**
 * Whether the widget now shows the file it was sent: a Workday file-upload-item, a cross-portal attachment indicator
 * (file preview, uploaded pill, populated file name), a delete/remove control, or a new non-pending automation element
 * that was not there before. The file's name is never looked for.
 */
export function uploadChanged(root: Element, before: ReadonlySet<Element>, input: Element): boolean {
  if (root.querySelector(UPLOAD_ITEM)) return true;
  for (const n of Array.from(root.querySelectorAll(SNAPSHOT_SELECTOR))) {
    if (before.has(n) || n === input || n.contains(input) || isHiddenNode(n) || isPendingNode(n)) continue;
    if (isAttachmentItemNode(n, input)) return true;
    if (n.hasAttribute("data-automation-id") && n.getAttribute("data-automation-id") !== "file-upload-items") return true;
  }
  return false;
}

// What Vani has sent or verified on an upload widget on this page. A send to an async widget that the page did not visibly
// confirm must never be repeated by a later Fill or the offer's overwrite: that would upload the file twice. Keyed by the
// page (origin and path) and the widget/input slot; a record from another page is dropped.
interface UploadRecord {
  page: string;
  async: boolean;
  saw: boolean;
  name?: string;
  size?: number;
}

export interface UploadMeta {
  name: string;
  size: number;
}

const sent = new Map<string, UploadRecord>();
let knownContainers = new WeakMap<Element, Element>();
const anonSlots = new WeakMap<Element, number>();
let nextAnonSlot = 1;

function anonSlotId(el: Element): string {
  let id = anonSlots.get(el);
  if (id === undefined) {
    id = nextAnonSlot++;
    anonSlots.set(el, id);
  }
  return `#${id}`;
}

function pageOf(el: Element): string {
  const loc = el.ownerDocument?.location ?? (typeof location !== "undefined" ? location : undefined);
  return `${loc?.origin ?? ""}${loc?.pathname ?? ""}`;
}

function sentKey(el: Element): { page: string; key: string } | null {
  const input = el as HTMLInputElement;
  if (el.localName !== "input" || input.type !== "file") return null;
  const wd = uploadRoot(el);
  const root = wd ?? uploadContainer(el);
  const page = pageOf(el);
  const inputId = input.name || el.id || el.getAttribute("data-automation-id") || el.getAttribute("data-qa") || el.getAttribute("data-testid") || el.getAttribute("aria-label") || "";
  if (wd) {
    const wdSlot = wd.getAttribute("aria-labelledby") ?? wd.getAttribute("data-automation-id") ?? (inputId || anonSlotId(wd));
    return { page, key: `${page}|${wdSlot}` };
  }
  if (!root) {
    const slot = inputId || anonSlotId(el);
    return { page, key: `${page}|${slot}` };
  }
  const rootId = root.getAttribute("aria-labelledby") || root.getAttribute("data-automation-id") || root.id || root.getAttribute("data-testid") || root.getAttribute("data-qa") || "";
  const slot = inputId || rootId || anonSlotId(root);
  return { page, key: `${page}|${slot}` };
}

function pruneOtherPages(page: string): void {
  for (const [key, v] of sent) if (v.page !== page) sent.delete(key);
}

/** Remember that Vani sent a file to an async upload widget on this page so later fills do not upload twice. */
export function noteUploadSent(el: Element, meta?: UploadMeta): void {
  const k = sentKey(el);
  if (!k) return;
  pruneOtherPages(k.page);
  const prev = sent.get(k.key);
  sent.set(k.key, {
    page: k.page,
    async: true,
    saw: prev?.saw ?? false,
    ...(meta ? { name: meta.name, size: meta.size } : prev?.name !== undefined ? { name: prev.name, size: prev.size } : {}),
  });
}

/** Record verified upload metadata on this page (async=true for async widgets, async=false for synchronous native inputs). */
export function noteUploadVerified(el: Element, meta: UploadMeta, opts?: { async?: boolean; saw?: boolean }): void {
  const k = sentKey(el);
  if (!k) return;
  pruneOtherPages(k.page);
  const prev = sent.get(k.key);
  sent.set(k.key, {
    page: k.page,
    async: opts?.async ?? prev?.async ?? false,
    saw: opts?.saw ?? prev?.saw ?? false,
    name: meta.name,
    size: meta.size,
  });
}

/** Forget every record (on SPA route change or a test starting a new page). */
export function resetUploadsSent(): void {
  sent.clear();
  knownContainers = new WeakMap<Element, Element>();
}

export function forgetUploadSent(el: Element): void {
  const k = sentKey(el);
  if (k) sent.delete(k.key);
  knownContainers.delete(el);
}

/** Whether a file Vani sent to this async widget on this page is still taken to be there: one the widget showed and then lost (the person deleted it) is not. */
export function uploadWasSent(el: Element): boolean {
  const k = sentKey(el);
  const rec = k ? sent.get(k.key) : undefined;
  if (!k || !rec || !rec.async) return false;
  if (uploadItems(el) > 0) { rec.saw = true; return true; }
  if (rec.saw) { sent.delete(k.key); return false; }
  return true;
}

/**
 * Shared upload readback verifier across all portals:
 *  1. Checks `el.files[0]` first (if `el.files` is non-empty, requires exact name and byte size match).
 *  2. When the widget cleared `el.files`, falls back to verified page-scoped upload metadata plus visible widget item state.
 */
export function verifyUploadReadback(el: Element, expected: UploadMeta): boolean {
  const input = el as HTMLInputElement;
  if (el.localName !== "input" || input.type !== "file") return false;
  if (input.files && input.files.length > 0) {
    const f = input.files[0];
    return !!f && f.name === expected.name && f.size === expected.size;
  }
  const k = sentKey(el);
  const rec = k ? sent.get(k.key) : undefined;
  if (!k || !rec || rec.page !== k.page) return false;
  if (rec.name !== expected.name || rec.size !== expected.size) return false;
  if (uploadItems(el) > 0) {
    rec.saw = true;
    return true;
  }
  if (rec.saw) sent.delete(k.key);
  return false;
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

function singleFileAncestorContaining(el: Element, other: Element): Element | null {
  let cur = parentEl(el);
  for (let depth = 1; cur && depth <= MAX_WIDGET_DEPTH; depth++, cur = parentEl(cur)) {
    if (STOP_TAGS.has(cur.localName)) break;
    if (cur.querySelectorAll("input[type='file']").length > 1) break;
    if (cur.contains(other)) return cur;
  }
  return null;
}

function countAttachmentItems(root: Element, input: Element): number {
  const wdItems = root.querySelectorAll(UPLOAD_ITEM);
  if (wdItems.length > 0) return wdItems.length;
  let count = 0;
  for (const n of Array.from(root.querySelectorAll(`${ATTACHMENT_ITEM_SELECTOR}, button, [role='button'], a`))) {
    if (isAttachmentItemNode(n, input)) count++;
  }
  return count;
}

/**
 * Resolve the single-file upload container around `el` for confirmation, item counting, and readback across all portals.
 * Uses `uploadRoot(el)` on Workday, else `uploadWidget(el)` (expanding sibling `<label for=...>` widgets to their shared
 * single-file container so sibling file previews and remove buttons are observed), and falls back to a previously resolved
 * container or single-file upload ancestor if the widget hid its upload trigger after attaching a file.
 */
export function uploadContainer(el: Element): Element | null {
  const input = el as HTMLInputElement;
  if (el.localName !== "input" || input.type !== "file") return null;
  const wd = uploadRoot(el);
  if (wd) {
    knownContainers.set(el, wd);
    return wd;
  }
  const widget = uploadWidget(el);
  if (widget) {
    const parent = parentEl(el);
    const resolved = widget.contains(el)
      ? widget
      : (singleFileAncestorContaining(el, widget) ?? (parent && !STOP_TAGS.has(parent.localName) && parent.querySelectorAll("input[type='file']").length <= 1 ? parent : widget));
    knownContainers.set(el, resolved);
    return resolved;
  }
  const cached = knownContainers.get(el);
  if (cached && cached.isConnected && cached.contains(el) && cached.querySelectorAll("input[type='file']").length <= 1) {
    return cached;
  }
  let cur = parentEl(el);
  for (let depth = 1; cur && depth <= MAX_WIDGET_DEPTH; depth++, cur = parentEl(cur)) {
    if (STOP_TAGS.has(cur.localName)) break;
    if (cur.querySelectorAll("input[type='file']").length > 1) break;
    if (hasUploadCue(cur) || cur.localName === "fieldset" || cur.getAttribute("role") === "group") {
      return cur;
    }
    if (countAttachmentItems(cur, el) > 0) return cur;
  }
  return null;
}

/** A hidden file input counts as seen when its resolved upload widget (Workday or platform-agnostic) is visible and active. */
export function uploadSeen(el: Element): boolean {
  return uploadWidget(el) !== null;
}

/** The uploaded-file items the widget shows now across Workday and non-Workday portals. */
export function uploadItems(el: Element): number {
  const root = uploadContainer(el);
  if (!root) return 0;
  return countAttachmentItems(root, el);
}

/** Whether a file input currently holds a file in `el.files` or as a visible uploaded item in its resolved widget. */
export function hasUploadedFile(el: Element): boolean {
  const input = el as HTMLInputElement;
  if (el.localName !== "input" || input.type !== "file") return false;
  if ((input.files?.length ?? 0) > 0) return true;
  return uploadItems(el) > 0;
}
