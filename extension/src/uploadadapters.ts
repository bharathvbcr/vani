// Explicit per-ATS upload adapter registry.
// Each supported ATS hides its native input[type=file] behind a custom trigger button or dropzone
// and may upload asynchronously, clearing input.files once the file is accepted. One registry owns
// widget root lookup, trigger visibility/enabled checks, uploaded-item detection, and post-attach
// confirmation for extract.ts, fill.ts, content.ts, and formaudit.ts.

/**
 * Contract for an ATS-specific file upload widget.
 * All methods must be read-only: they never mutate DOM nodes or dispatch synthetic events.
 */
export interface UploadAdapter {
  /** Stable ATS identifier (workday, greenhouse, ashby, lever, icims, successfactors). */
  readonly id: string;
  /** Locate the enclosing ATS upload widget root for a file input, or null if it does not match. */
  root(el: Element): Element | null;
  /** Whether the widget's interactive trigger is visible and enabled for the user. */
  triggerVisible(el: Element, root: Element): boolean;
  /** Number of uploaded-file items currently shown by the widget. */
  items(el: Element, root: Element): number;
  /** Snapshot of elements inside `root` before attaching a file, used to detect post-attach changes. */
  snapshot(root: Element): Set<Element>;
  /** Whether `root` now shows an uploaded file (explicit item marker or structural change since `before`). */
  changed(root: Element, before: ReadonlySet<Element>, input: Element): boolean;
  /** Optional stable widget identifier fragment within the current page (prevents duplicate sends). */
  widgetKey?(el: Element, root: Element): string;
}

export interface MatchedUploadAdapter {
  readonly adapter: UploadAdapter;
  readonly root: Element;
}

/** How long Fill waits for an ATS upload widget to show a file it was given before treating it as unconfirmed. */
export const UPLOAD_CONFIRM_MS = 8_000;

/** Workday's uploaded-file item marker (re-exported by wdupload.ts for backward compatibility). */
export const UPLOAD_ITEM = "[data-automation-id='file-upload-item']";

const DELETE_WORDS = /\b(delete|remove|clear|replace)\b/i;
const WD_DELETE_WORDS = /\b(delete|remove)\b/i;

/** Realm-safe and mock-DOM-safe check that `el` is an `input[type="file"]` with DOM query methods. */
function isFileInput(el: Element): el is HTMLInputElement {
  const tag = el.localName ?? el.tagName?.toLowerCase();
  return tag === "input" && (el as HTMLInputElement).type === "file" && typeof el.closest === "function";
}

function isEnabled(n: Element): boolean {
  if ((n as HTMLButtonElement).disabled === true) return false;
  if (typeof n.hasAttribute === "function" && n.hasAttribute("disabled")) return false;
  if (typeof n.getAttribute === "function" && n.getAttribute("aria-disabled") === "true") return false;
  return true;
}

function isTriggerAvailable(n: Element): boolean {
  if (!isEnabled(n)) return false;
  if (typeof n.getClientRects !== "function" || n.getClientRects().length === 0) return false;
  const cs = n.ownerDocument?.defaultView?.getComputedStyle(n);
  if (cs && (cs.visibility === "hidden" || cs.display === "none")) return false;
  return true;
}

/** Whether an uploaded-item element is actually visible (not pre-rendered with hidden / display:none). */
function isShownItem(n: Element): boolean {
  if (typeof n.hasAttribute === "function" && n.hasAttribute("hidden")) return false;
  const style = (n as HTMLElement).style;
  if (style && (style.display === "none" || style.visibility === "hidden")) return false;
  const cs = n.ownerDocument?.defaultView?.getComputedStyle(n);
  if (cs && (cs.display === "none" || cs.visibility === "hidden")) return false;
  return true;
}

function hasText(n: Element): boolean {
  return (n.textContent ?? "").trim().length > 0;
}

/** Count matched item elements without double-counting a child (e.g. .filename inside .resume-upload-success). */
function countDistinctItems(nodes: Element[]): number {
  if (nodes.length <= 1) return nodes.length;
  const set = new Set(nodes);
  let count = 0;
  for (const n of nodes) {
    let p = n.parentElement;
    let nested = false;
    while (p) {
      if (set.has(p)) { nested = true; break; }
      p = p.parentElement;
    }
    if (!nested) count++;
  }
  return count;
}

function hasDeleteAction(n: Element): boolean {
  const tag = n.localName ?? n.tagName?.toLowerCase();
  if (tag !== "button" && n.getAttribute("role") !== "button") return false;
  const desc = `${n.getAttribute("aria-label") ?? ""} ${n.getAttribute("data-automation-id") ?? ""} ${n.getAttribute("data-testid") ?? ""} ${n.getAttribute("title") ?? ""} ${(n.textContent ?? "").slice(0, 60)}`;
  return DELETE_WORDS.test(desc);
}

/** Shared structural change detector for non-Workday adapters. */
function standardSnapshot(root: Element, itemSelector: string): Set<Element> {
  return new Set(Array.from(root.querySelectorAll(`${itemSelector}, button, [role='button'], [data-testid], [data-qa]`)));
}

function standardChanged(
  root: Element,
  before: ReadonlySet<Element>,
  input: Element,
  countItems: (el: Element, r: Element) => number,
  extraItemSelector: string,
): boolean {
  if (countItems(input, root) > 0) return true;
  for (const n of Array.from(root.querySelectorAll(`${extraItemSelector}, button, [role='button'], [data-testid], [data-qa]`))) {
    if (before.has(n) || n === input || n.contains(input)) continue;
    if (!isShownItem(n)) continue;
    if (hasDeleteAction(n)) return true;
    if (n.matches(extraItemSelector) && hasText(n)) return true;
  }
  return false;
}

// --- 1. Workday -----------------------------------------------------------------------
// Existing Workday upload widget logic preserved as the first registered adapter.
const WD_WIDGET = "[data-automation-id='attachments-FileUpload'], [data-automation-id='file-upload-drop-zone']";
const WD_PICK = "[data-automation-id='select-files']";

export const workdayAdapter: UploadAdapter = {
  id: "workday",
  root(el: Element): Element | null {
    const group = el.closest("[role=group]");
    if (group && group.querySelector(`${WD_WIDGET}, ${WD_PICK}`)) return group;
    return el.closest(WD_WIDGET);
  },
  triggerVisible(el: Element, root: Element): boolean {
    if (!isEnabled(el)) return false;
    return Array.from(root.querySelectorAll(`${WD_WIDGET}, ${WD_PICK}`)).some(isTriggerAvailable)
      || (root.matches(WD_WIDGET) && isTriggerAvailable(root));
  },
  items(_el: Element, root: Element): number {
    return root.querySelectorAll(UPLOAD_ITEM).length;
  },
  snapshot(root: Element): Set<Element> {
    return new Set(Array.from(root.querySelectorAll("[data-automation-id], button")));
  },
  changed(root: Element, before: ReadonlySet<Element>, input: Element): boolean {
    if (root.querySelector(UPLOAD_ITEM)) return true;
    for (const n of Array.from(root.querySelectorAll("[data-automation-id], button"))) {
      if (before.has(n) || n === input || n.contains(input)) continue;
      if (n.hasAttribute("data-automation-id")) return true;
      if ((n.localName ?? n.tagName?.toLowerCase()) === "button" && WD_DELETE_WORDS.test(`${n.getAttribute("aria-label") ?? ""} ${n.getAttribute("data-automation-id") ?? ""}`)) return true;
    }
    return false;
  },
  widgetKey(_el: Element, root: Element): string {
    return root.getAttribute("aria-labelledby") ?? root.getAttribute("data-automation-id") ?? "";
  },
};

// --- 2. Greenhouse --------------------------------------------------------------------
// Modern Greenhouse (job-boards.greenhouse.io): .file-upload > .file-upload__wrapper
// Classic Greenhouse (boards.greenhouse.io): .attach-or-paste
const GH_WRAPPER = ".file-upload__wrapper, .attach-or-paste";
const GH_TRIGGER = "button, [role='button'], a[data-source='attach']";
const GH_ITEM = ".file-upload__filename, .file-upload__file, [data-testid='file-upload-filename'], .attached-document, .chosen";

function greenhouseItems(_el: Element, root: Element): number {
  return countDistinctItems(Array.from(root.querySelectorAll(GH_ITEM)).filter(n => isShownItem(n) && (n.matches(".chosen") ? hasText(n) : true)));
}

export const greenhouseAdapter: UploadAdapter = {
  id: "greenhouse",
  root(el: Element): Element | null {
    const wrapper = el.closest(GH_WRAPPER);
    if (!wrapper) return null;
    return wrapper.closest(".file-upload") ?? wrapper;
  },
  triggerVisible(el: Element, root: Element): boolean {
    if (!isEnabled(el)) return false;
    // Prefer the Attach button directly paired with the input so a disabled Attach button
    // is not masked by sibling Dropbox / Google Drive / Enter manually buttons.
    const localTriggers = el.parentElement ? Array.from(el.parentElement.querySelectorAll(GH_TRIGGER)) : [];
    if (localTriggers.length > 0) return localTriggers.some(isTriggerAvailable);
    return Array.from(root.querySelectorAll(GH_TRIGGER)).some(isTriggerAvailable);
  },
  items: greenhouseItems,
  snapshot(root: Element): Set<Element> {
    return standardSnapshot(root, GH_ITEM);
  },
  changed(root: Element, before: ReadonlySet<Element>, input: Element): boolean {
    return standardChanged(root, before, input, greenhouseItems, GH_ITEM);
  },
};

// --- 3. Ashby -------------------------------------------------------------------------
const ASHBY_FIELD = ".ashby-application-form-field-entry";
const ASHBY_ROOT = ".ashby-file-upload, [class*='ashby-file-upload'], [data-ashby-upload], [data-testid*='ashby-file-upload']";
const ASHBY_APP = "[class*='ashby-application'], [data-ashby-embed]";
const ASHBY_DROPZONE = "[class*='dropzone' i], [class*='fileInput' i], [class*='file-upload' i]";
const ASHBY_TRIGGER = "button, [role='button'], [class*='dropzone' i]";
const ASHBY_ITEM = ".ashby-file-upload-item, [data-testid*='uploaded-file'], [data-testid*='file-item'], [class*='file-preview' i], [class*='filePreview' i], [class*='uploadedFile' i], [class*='fileName' i], [class*='file-name' i]";

function ashbyItems(_el: Element, root: Element): number {
  return countDistinctItems(Array.from(root.querySelectorAll(ASHBY_ITEM)).filter(isShownItem));
}

export const ashbyAdapter: UploadAdapter = {
  id: "ashby",
  root(el: Element): Element | null {
    const field = el.closest(ASHBY_FIELD);
    if (field) return field;
    const direct = el.closest(ASHBY_ROOT);
    if (direct) return direct;
    const dropzone = el.closest(ASHBY_DROPZONE);
    if (dropzone && dropzone.closest(ASHBY_APP)) return dropzone;
    return null;
  },
  triggerVisible(el: Element, root: Element): boolean {
    if (!isEnabled(el)) return false;
    const buttons = Array.from(root.querySelectorAll("button, [role='button']"));
    if (buttons.length > 0) return buttons.some(isTriggerAvailable);
    return Array.from(root.querySelectorAll(ASHBY_TRIGGER)).some(isTriggerAvailable)
      || (root.matches(ASHBY_DROPZONE) && isTriggerAvailable(root));
  },
  items: ashbyItems,
  snapshot(root: Element): Set<Element> {
    return standardSnapshot(root, ASHBY_ITEM);
  },
  changed(root: Element, before: ReadonlySet<Element>, input: Element): boolean {
    return standardChanged(root, before, input, ashbyItems, ASHBY_ITEM);
  },
};

// --- 4. Lever -------------------------------------------------------------------------
const LEVER_ROOT = ".application-upload, .resume-upload, .lever-file-upload, [data-qa='lever-file-upload']";
const LEVER_FIELD_MARKER = ".application-file-input, .visible-resume-upload, .default-label, .resume-upload-label";
const LEVER_PRIMARY_TRIGGER = ".visible-resume-upload, .default-label, .resume-upload-label, .postings-btn, button, [role='button']";
const LEVER_ITEM = ".resume-upload-success, .lever-file-upload-item, [data-qa='resume-upload-success'], [class*='upload-success'], .filename, .file-name";

function leverItems(_el: Element, root: Element): number {
  return countDistinctItems(Array.from(root.querySelectorAll(LEVER_ITEM)).filter(n => isShownItem(n) && (n.matches(".filename, .file-name") ? hasText(n) : true)));
}

export const leverAdapter: UploadAdapter = {
  id: "lever",
  root(el: Element): Element | null {
    const direct = el.closest(LEVER_ROOT);
    if (direct) return direct.closest(".application-field") ?? direct;
    const field = el.closest(".application-field");
    if (field && (el.matches(".application-file-input") || field.querySelector(LEVER_FIELD_MARKER))) return field;
    return null;
  },
  triggerVisible(el: Element, root: Element): boolean {
    if (!isEnabled(el)) return false;
    const primary = Array.from(root.querySelectorAll(LEVER_PRIMARY_TRIGGER)).filter(n => n !== el);
    if (primary.length > 0) return primary.some(isTriggerAvailable);
    return Array.from(root.querySelectorAll("label")).some(n => n !== el && isTriggerAvailable(n));
  },
  items: leverItems,
  snapshot(root: Element): Set<Element> {
    return standardSnapshot(root, LEVER_ITEM);
  },
  changed(root: Element, before: ReadonlySet<Element>, input: Element): boolean {
    return standardChanged(root, before, input, leverItems, LEVER_ITEM);
  },
};

// --- 5. iCIMS -------------------------------------------------------------------------
const ICIMS_ROOT = ".iCIMS_FileUpload, .icims-file-upload, [class*='iCIMS_Upload'], [class*='icims-upload'], [id*='iCIMS_FileUpload'], [data-icims-upload]";
const ICIMS_PRIMARY_TRIGGER = "button, [role='button'], .iCIMS_Button, .iCIMS_Anchor";
const ICIMS_ITEM = ".iCIMS_UploadedFile, .iCIMS_FileName, .icims-file-item, .icims-uploaded-file, [class*='iCIMS_Uploaded'], [class*='icims-file-name'], [data-icims-uploaded-file]";

function icimsItems(_el: Element, root: Element): number {
  return countDistinctItems(Array.from(root.querySelectorAll(ICIMS_ITEM)).filter(isShownItem));
}

export const icimsAdapter: UploadAdapter = {
  id: "icims",
  root(el: Element): Element | null {
    return el.closest(ICIMS_ROOT);
  },
  triggerVisible(el: Element, root: Element): boolean {
    if (!isEnabled(el)) return false;
    const primary = Array.from(root.querySelectorAll(ICIMS_PRIMARY_TRIGGER)).filter(n => n !== el);
    if (primary.length > 0) return primary.some(isTriggerAvailable);
    return Array.from(root.querySelectorAll("label")).some(n => n !== el && isTriggerAvailable(n));
  },
  items: icimsItems,
  snapshot(root: Element): Set<Element> {
    return standardSnapshot(root, ICIMS_ITEM);
  },
  changed(root: Element, before: ReadonlySet<Element>, input: Element): boolean {
    return standardChanged(root, before, input, icimsItems, ICIMS_ITEM);
  },
};

// --- 6. SuccessFactors ----------------------------------------------------------------
const SF_OUTER = ".sapMUC, .sapMUploadCollection, .sapMUploadSet, .sf-file-upload, .rcmFileUpload, [data-sf-upload]";
const SF_INNER = ".sapUiFup";
const SF_TRIGGER = "button, [role='button'], .sapMBtn, .sapUiFupInputMask";
const SF_ITEM = ".sapMUCItem, .sapMUploadSetItem, .sf-uploaded-file, .sf-file-item, .rcmUploadedFile, [data-sf-uploaded-file], .sapMUCFileName";

function sfItems(_el: Element, root: Element): number {
  return countDistinctItems(Array.from(root.querySelectorAll(SF_ITEM)).filter(isShownItem));
}

export const successfactorsAdapter: UploadAdapter = {
  id: "successfactors",
  root(el: Element): Element | null {
    const outer = el.closest(SF_OUTER);
    if (outer) return outer;
    return el.closest(SF_INNER);
  },
  triggerVisible(el: Element, root: Element): boolean {
    if (!isEnabled(el)) return false;
    return Array.from(root.querySelectorAll(SF_TRIGGER)).some(n => n !== el && isTriggerAvailable(n));
  },
  items: sfItems,
  snapshot(root: Element): Set<Element> {
    return standardSnapshot(root, SF_ITEM);
  },
  changed(root: Element, before: ReadonlySet<Element>, input: Element): boolean {
    return standardChanged(root, before, input, sfItems, SF_ITEM);
  },
};

// --- Registry -------------------------------------------------------------------------

/** Ordered list of registered ATS upload adapters. Workday is always first. */
export const UPLOAD_ADAPTERS: readonly UploadAdapter[] = [
  workdayAdapter,
  greenhouseAdapter,
  ashbyAdapter,
  leverAdapter,
  icimsAdapter,
  successfactorsAdapter,
];

/** Resolve the first registered adapter matching `el`, along with its widget root. */
export function matchUploadAdapter(el: Element): MatchedUploadAdapter | null {
  if (!isFileInput(el)) return null;
  for (const adapter of UPLOAD_ADAPTERS) {
    const root = adapter.root(el);
    if (root) return { adapter, root };
  }
  return null;
}

/** The ATS upload widget root a file input belongs to, or null if no registered adapter matches. */
export function uploadRoot(el: Element): Element | null {
  return matchUploadAdapter(el)?.root ?? null;
}

/**
 * Whether a section's label asks for an application document Fill attaches: the resume (Resume/CV, Curriculum Vitae) or a cover letter.
 * Another hidden ATS upload (a transcript, other attachments) stays unseen, with no row.
 */
export function readsAsApplicationDoc(label: string): boolean {
  const w = label.slice(0, 300).normalize("NFD").replace(/[\u0300-\u036f]/g, "").toLowerCase().split(/[^a-z]+/).filter(Boolean);
  return w.some(x => x === "resume" || x === "resumes" || x === "cv" || x === "cvs")
    || w.some((x, i) => x === "curriculum" && w[i + 1] === "vitae")
    || w.some((x, i) => x === "cover" && w[i + 1] === "letter");
}

/** The wait for an upload to show: its own bound, never past the fill's deadline (epoch ms, absent: no deadline). */
export function uploadWaitMs(bound: number, until: number | undefined, now: number): number {
  return until === undefined ? bound : Math.max(0, Math.min(bound, until - now));
}

/** Every element of the widget that could later show a file, as it is before a file is sent. */
export function uploadSnapshot(root: Element, adapter: UploadAdapter = workdayAdapter): Set<Element> {
  return adapter.snapshot(root);
}

/** Whether the widget now shows the file it was sent. */
export function uploadChanged(root: Element, before: ReadonlySet<Element>, input: Element, adapter: UploadAdapter = workdayAdapter): boolean {
  return adapter.changed(root, before, input);
}

// What Vani has sent to an ATS upload widget on this page. A send the page did not visibly confirm
// must never be repeated by a later Fill or the offer's overwrite: that would upload the file twice.
// Keyed by the page (origin and path), adapter id, and widget identity; records from another page are dropped.
const sent = new Map<string, { page: string; saw: boolean }>();

function sentKey(el: Element): { page: string; key: string } | null {
  const matched = matchUploadAdapter(el);
  if (!matched) return null;
  const { adapter, root } = matched;
  const loc = el.ownerDocument?.location;
  const page = `${loc?.origin ?? ""}${loc?.pathname ?? ""}`;
  const widgetId = adapter.widgetKey?.(el, root)
    || root.getAttribute("aria-labelledby")
    || root.getAttribute("data-automation-id")
    || root.id
    || (el as HTMLInputElement).name
    || el.id
    || "";
  return { page, key: `${page}|${adapter.id}|${widgetId}` };
}

export function noteUploadSent(el: Element): void {
  const k = sentKey(el);
  if (!k) return;
  for (const [key, v] of sent) if (v.page !== k.page) sent.delete(key);
  sent.set(k.key, { page: k.page, saw: false });
}

/** Forget every record (a test starting a new page). */
export function resetUploadsSent(): void {
  sent.clear();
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

/** A hidden file input counts as seen when its matched ATS adapter reports its trigger widget is visible and enabled. */
export function uploadSeen(el: Element): boolean {
  const matched = matchUploadAdapter(el);
  if (!matched) return false;
  return matched.adapter.triggerVisible(el, matched.root);
}

/** The uploaded-file items the matched ATS widget shows now (0 when no adapter matches or the root holds multiple file inputs). */
export function uploadItems(el: Element): number {
  const matched = matchUploadAdapter(el);
  if (!matched) return 0;
  if (matched.root.querySelectorAll("input[type='file']").length > 1) return 0;
  return matched.adapter.items(el, matched.root);
}
