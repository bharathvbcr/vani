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
