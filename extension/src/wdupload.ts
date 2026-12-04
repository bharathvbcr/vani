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

const shown = (n: Element): boolean => {
  if (n.getClientRects().length === 0) return false;
  const cs = n.ownerDocument.defaultView?.getComputedStyle(n);
  return cs ? cs.visibility !== "hidden" : true;
};

/** A hidden file input counts as seen when its Workday widget is: the widget, its drop zone or its Select files button has client rects. */
export function uploadSeen(el: Element): boolean {
  const root = uploadRoot(el);
  if (!root) return false;
  return Array.from(root.querySelectorAll(`${WIDGET}, ${PICK}`)).some(shown) || (root.matches(WIDGET) && shown(root));
}

/** The uploaded-file items the widget shows now (0 for an input that is not in a Workday widget). */
export function uploadItems(el: Element): number {
  return uploadRoot(el)?.querySelectorAll(UPLOAD_ITEM).length ?? 0;
}
