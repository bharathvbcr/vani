// Workday's upload widget (the Resume/CV box of My Experience). Read live from Safari 2026-12-04, no file chosen: the section is
// [role=group][aria-labelledby="Resume/CV-section"] holding elements with data-automation-id attachments-FileUpload,
// file-upload-drop-zone and select-files (the visible "Select files" button), and ONE input[type=file]
// (data-automation-id=file-upload-input-ref) that has no client rects.
// INFERRED, not read: an uploaded file is shown as an element with data-automation-id "file-upload-item" (the marker
// formaudit.ts and entries.ts already read, there as a substring), and the page may clear the input once it has the file. A page whose items look
// otherwise never confirms an upload here: Fill then says the page did not take the file, and leaves the box as it was.
// One owner of those markers for the scan (extract.ts), Fill (fill.ts) and the form audit's write check (content.ts).
import { composedContains, parentOf } from "./domwidget";
import { composedClosest, composedQueryAll, composedQueryFirst } from "./composeddom";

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
  const group = composedClosest(el, "[role=group]") ?? (typeof el.closest === "function" ? el.closest("[role=group]") : null);
  if (group && composedQueryFirst(group, `${WIDGET}, ${PICK}`)) return group;
  return composedClosest(el, WIDGET) ?? (typeof el.closest === "function" ? el.closest(WIDGET) : null);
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
  return new Set(composedQueryAll(root, "[data-automation-id], button"));
}

/**
 * Whether the widget now shows the file it was sent: the exact item, or a looser structural sign (an element with an automation id,
 * or a button that reads as delete or remove, that was not there before). The file's name is never looked for.
 */
export function uploadChanged(root: Element, before: ReadonlySet<Element>, input: Element): boolean {
  if (composedQueryFirst(root, UPLOAD_ITEM)) return true;
  for (const n of composedQueryAll(root, "[data-automation-id], button")) {
    if (before.has(n) || n === input || composedContains(n, input)) continue;
    if (n.hasAttribute("data-automation-id")) return true;
    if (n.localName === "button" && DELETE_WORDS.test(`${n.getAttribute("aria-label") ?? ""} ${n.getAttribute("data-automation-id") ?? ""}`)) return true;
  }
  return false;
}

export type UploadState = "pending" | "confirmed" | "unconfirmed" | "refused";

interface UploadRecord {
  page: string;
  state: UploadState;
  saw: boolean;
  el: Element;
}

// Unified upload lifecycle tracker for both Workday widgets and non-Workday file inputs.
// Keyed by origin + pathname plus widget or input identity (matching formaudit.ts), with a
// WeakMap fallback for anonymous inputs that lack name/id/automation attributes.
const MAX_UPLOAD_RECORDS = 128;
const uploads = new Map<string, UploadRecord>();
let anonUploads = new WeakMap<Element, UploadRecord>();

function uploadPage(el: Element): string {
  const loc = el.ownerDocument?.location;
  return `${loc?.origin ?? ""}${loc?.pathname ?? ""}`;
}

function uploadInputId(el: Element): string | null {
  const name = (el as HTMLInputElement).name || el.id || "";
  const auto = el.getAttribute("data-automation-id") ?? el.getAttribute("data-qa") ?? el.getAttribute("data-testid") ?? "";
  return name || auto ? `${name}\t${auto}` : null;
}

/**
 * Stable composed-tree structural path for an upload widget or input (up to 8 ancestor hops),
 * disambiguating repeated containers that share identical `data-automation-id` attributes while
 * remaining identical across in-place re-renders of the same slot. Never reads file names or values.
 */
function structuralPath(el: Element): string {
  const segs: string[] = [];
  let cur: Element | null = el;
  for (let d = 0; cur && d < 8; d++) {
    const tag = cur.localName || "el";
    const id = cur.id ? `#${cur.id}` : "";
    let idx = "";
    const parentEl: Element | null = cur.parentElement;
    if (parentEl && parentEl.children) {
      let same = 0;
      for (const sib of Array.from(parentEl.children) as Element[]) {
        if (sib === cur) { idx = `:${same}`; break; }
        if (sib.localName === tag) same++;
      }
      segs.push(`${tag}${id}${idx}`);
      cur = parentEl;
      continue;
    }
    const root: { nodeType?: number; host?: Element; children?: HTMLCollection } | null =
      typeof cur.getRootNode === "function"
        ? (cur.getRootNode() as { nodeType?: number; host?: Element; children?: HTMLCollection })
        : null;
    if (root && root.host && (root.nodeType === undefined || root.nodeType === 11)) {
      if (root.children) {
        let same = 0;
        for (const sib of Array.from(root.children) as Element[]) {
          if (sib === cur) { idx = `:${same}`; break; }
          if (sib.localName === tag) same++;
        }
      }
      segs.push(`sr/${tag}${id}${idx}`);
      cur = root.host;
      continue;
    }
    if (d > 0) segs.push(`${tag}${id}`);
    break;
  }
  return segs.join(">");
}

/**
 * Collision-free fingerprint for an upload widget or file input, keyed by origin + pathname,
 * non-PII widget/input attributes, and composed-DOM structural position.
 */
export function uploadWidgetFingerprint(el: Element): { page: string; key: string | null } {
  const page = uploadPage(el);
  const root = uploadRoot(el);
  if (root) {
    const attrs = [
      root.id || "",
      root.getAttribute("aria-labelledby") ?? "",
      root.getAttribute("aria-label") ?? "",
      root.getAttribute("data-automation-id") ?? "",
      uploadInputId(el) ?? "",
    ].join("\t");
    const path = structuralPath(root);
    return { page, key: `${page}|wd|${attrs}|${path}` };
  }
  const id = uploadInputId(el);
  if (id === null) return { page, key: null };
  const path = structuralPath(el);
  return { page, key: path ? `${page}|in|${id}|${path}` : `${page}|in|${id}` };
}

function readUploadRecord(el: Element): { key: string | null; rec: UploadRecord } | null {
  const { page, key } = uploadWidgetFingerprint(el);
  const rec = key !== null ? uploads.get(key) : anonUploads.get(el);
  if (!rec || rec.page !== page) return null;
  return { key, rec };
}

function writeUploadRecord(el: Element, state: UploadState, saw: boolean): void {
  const { page, key } = uploadWidgetFingerprint(el);
  const rec: UploadRecord = { page, state, saw, el };
  if (key !== null) {
    for (const [k, v] of uploads) if (v.page !== page) uploads.delete(k);
    uploads.delete(key);
    uploads.set(key, rec);
    if (uploads.size > MAX_UPLOAD_RECORDS) uploads.delete(uploads.keys().next().value as string);
  } else {
    anonUploads.set(el, rec);
  }
}

export function noteUploadPending(el: Element): void {
  writeUploadRecord(el, "pending", false);
}

export function setUploadState(el: Element, state: UploadState): void {
  const existing = readUploadRecord(el);
  const isWd = uploadRoot(el) !== null;
  const saw = state === "confirmed"
    ? (isWd ? uploadItems(el) > 0 : true)
    : state === "refused" ? false : (existing?.rec.saw ?? false);
  writeUploadRecord(el, state, saw);
}

export function getUploadState(el: Element): UploadState | null {
  return readUploadRecord(el)?.rec.state ?? null;
}

export function clearUploadState(el: Element): void {
  const { key } = uploadWidgetFingerprint(el);
  if (key !== null) uploads.delete(key);
  anonUploads.delete(el);
}

export function pruneDisconnectedUploads(): void {
  for (const [k, v] of uploads) {
    if (!v.el.isConnected) uploads.delete(k);
  }
}

export function noteUploadSent(el: Element): void {
  noteUploadPending(el);
}

/** Forget every record (a route change or a test starting a new page). */
export function resetUploadsSent(): void {
  uploads.clear();
  anonUploads = new WeakMap<Element, UploadRecord>();
}

export function forgetUploadSent(el: Element): void {
  clearUploadState(el);
}

/**
 * Whether an upload Vani started or confirmed on this widget/input is still active and should block a duplicate upload.
 * Pending uploads always block; refused uploads never block; confirmed/unconfirmed uploads clear if a previously shown file/preview disappears.
 */
export function uploadWasSent(el: Element, stillShown?: () => boolean): boolean {
  const found = readUploadRecord(el);
  if (!found) return false;
  const { key, rec } = found;
  if (rec.state === "refused") return false;
  if (rec.state === "pending") return true;
  if (uploadRoot(el) !== null) {
    if (uploadItems(el) > 0) { rec.saw = true; rec.state = "confirmed"; return true; }
    if (rec.saw) {
      if (key !== null) uploads.delete(key);
      else anonUploads.delete(el);
      return false;
    }
    return true;
  }
  if (stillShown) {
    if (stillShown()) { rec.saw = true; return true; }
    if (rec.saw) {
      if (key !== null) uploads.delete(key);
      else anonUploads.delete(el);
      return false;
    }
  }
  return true;
}

/** Maximum ancestor depth walked when looking for a visible upload trigger or dropzone around a hidden file input. */
export const MAX_WIDGET_DEPTH = 5;

const STOP_TAGS = new Set(["form", "body", "html", "main"]);
const UPLOAD_CUE = /(upload|drop-?zone|attach|file-?pick|file-?select|file-?btn|select-?files|file-?input)/i;
const UPLOAD_TRIGGER_WORDS = /\b(attach|upload|browse|choose|select|add|drop|import|pick|replace|change|resume|cv|cover\s+letter|file|files|document|pdf)\b/i;
const DROPZONE_TEXT = /drag\s*(and|&)\s*drop|drop\s+(your\s+)?(file|files|resume|cv|document|here)|click\s+to\s+(upload|browse|attach)/i;

function isDisabledFieldset(fs: Element, el: Element): boolean {
  if (fs.localName !== "fieldset") return false;
  const disabled = (fs as HTMLFieldSetElement).disabled === true || fs.hasAttribute("disabled");
  if (!disabled) return false;
  const firstLegend = Array.from(fs.children).find(c => c.localName === "legend");
  return !(firstLegend && composedContains(firstLegend, el));
}

function isHardInactiveNode(n: Element, target?: Element): boolean {
  if (n.hasAttribute("inert") || (n as HTMLElement).inert === true) return true;
  if (n.getAttribute("aria-disabled") === "true") return true;
  return target !== undefined && isDisabledFieldset(n, target);
}

function isVisuallyHiddenNode(n: Element): boolean {
  if (n.hasAttribute("hidden") || n.getAttribute("aria-hidden") === "true") return true;
  const cs = n.ownerDocument?.defaultView?.getComputedStyle?.(n);
  if (cs) return cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse" || cs.opacity === "0";
  const st = (n as HTMLElement).style;
  return !!st && (st.display === "none" || st.visibility === "hidden" || st.visibility === "collapse" || st.opacity === "0");
}

function isHiddenNode(n: Element): boolean {
  return isHardInactiveNode(n) || isVisuallyHiddenNode(n);
}

/** True when any composed-tree ancestor of `el` is inert, aria-disabled="true", or a disabled `<fieldset>`. */
export function hasHardInactiveAncestor(el: Element): boolean {
  for (let p = parentOf(el); p; p = parentOf(p)) {
    if (isHardInactiveNode(p, el)) return true;
  }
  return false;
}

/** True when any ancestor of `el` is hidden (display:none, visibility:hidden, opacity:0, hidden, aria-hidden), inert, or disabled. */
export function hasHiddenOrDisabledAncestor(el: Element): boolean {
  for (let p = parentOf(el); p; p = parentOf(p)) {
    if (isHardInactiveNode(p, el) || isVisuallyHiddenNode(p)) return true;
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
export function submitsForm(n: Element): boolean {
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
  let cur = parentOf(el);
  for (let depth = 1; cur && depth <= MAX_WIDGET_DEPTH; depth++, cur = parentOf(cur)) {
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
  if (hasHardInactiveAncestor(el)) return null;

  const wd = uploadRoot(el);
  if (wd) {
    const active = composedQueryAll(wd, `${WIDGET}, ${PICK}`).some(isTriggerVisible) || (wd.matches(WIDGET) && isTriggerVisible(wd));
    return active ? (wd as HTMLElement) : null;
  }

  const labels: Element[] = input.labels ? Array.from(input.labels) : [];
  if (labels.length === 0) {
    const wrapping = composedClosest(el, "label") ?? (typeof el.closest === "function" ? el.closest("label") : null);
    if (wrapping) labels.push(wrapping);
    if (el.id) {
      const ownRoot = typeof el.getRootNode === "function" ? (el.getRootNode() as ParentNode) : null;
      const searchRoots: ParentNode[] = [];
      if (ownRoot && ownRoot !== el.ownerDocument) searchRoots.push(ownRoot);
      if (el.ownerDocument) searchRoots.push(el.ownerDocument);
      for (const r of searchRoots) {
        for (const l of composedQueryAll(r, "label[for]")) {
          if (l.getAttribute("for") === el.id && !labels.includes(l)) labels.push(l);
        }
      }
    }
  }
  const visibleLabel = labels.find(isTriggerVisible);
  if (visibleLabel) return preferSemanticGroup(el, visibleLabel as HTMLElement);

  let cur = parentOf(el);
  for (let depth = 1; cur && depth <= MAX_WIDGET_DEPTH; depth++, cur = parentOf(cur)) {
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
  const root = uploadRoot(el);
  return root ? composedQueryAll(root, UPLOAD_ITEM).length : 0;
}
