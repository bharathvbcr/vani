import { type FieldRef, readRefValue, sameValues, writeStatus } from "./extract";
import { hasUploadedPreview } from "./formaudit";
import { isCoverField } from "./cover";
import { uploadItems, uploadRoot } from "./wdupload";

/** Attribute storing the serialized readRefValue(ref) written by Suggest's fillChoice. */
export const DRAFT_VALUE_ATTR = "data-vani-draft-value";

export interface ExpectedFile {
  name: string;
  size: number;
}

export interface WriteCheck {
  label: string;
  held: boolean;
}

export interface ElementSetLike {
  has(el: Element): boolean;
}

const userEditedDrafts = new WeakSet<Element>();

/** Mark an element (and its enclosing drafted element, if any) as edited by a trusted user input/change event. */
export function noteDraftUserEdit(target: EventTarget | null | undefined): void {
  if (!target || typeof target !== "object" || !("nodeType" in target)) return;
  const node = target as Node;
  const el = node.nodeType === 1 ? (node as Element) : node.parentElement;
  if (!el) return;
  userEditedDrafts.add(el);
  const draftHost = typeof el.closest === "function" ? el.closest("[data-vani-draft='1']") : null;
  if (draftHost) userEditedDrafts.add(draftHost);
}

/** Clear user-edited tracking for a field's elements when Vani writes or restores it. */
export function clearDraftUserEdit(refOrEl: FieldRef | Element | null | undefined): void {
  if (!refOrEl) return;
  if ("els" in refOrEl) {
    for (const el of refOrEl.els) userEditedDrafts.delete(el);
    return;
  }
  userEditedDrafts.delete(refOrEl);
}

/** Whether any element of a field was marked user-edited since Vani last wrote or restored it. */
export function isDraftUserEdited(ref: FieldRef, edited: ElementSetLike = userEditedDrafts): boolean {
  return ref.els.some(el => edited.has(el));
}

/** Parse a data-vani-file attribute ("<name>\t<byteLength>") into an ExpectedFile. */
export function parseFileMark(mark: string): ExpectedFile | null {
  const tab = mark.lastIndexOf("\t");
  if (tab < 0) return null;
  const name = mark.slice(0, tab);
  const sizeStr = mark.slice(tab + 1);
  if (!/^\d+$/.test(sizeStr)) return null;
  return { name, size: Number(sizeStr) };
}

/** Parse a serialized string[] stored in DRAFT_VALUE_ATTR. */
export function parseDraftValue(raw: string): string[] | null {
  if (raw.length > 64_000) return null;
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed) || parsed.length > 50) return null;
    if (!parsed.every(x => typeof x === "string" && x.length <= 8000)) return null;
    return parsed as string[];
  } catch {
    return null;
  }
}

/**
 * Shared file-attachment check used by both write readback and the required cover-letter gate.
 * Accepts when:
 *  - input.files[0] is present and matches expected name and byte size, OR
 *  - input.files is empty, data-vani-file matches expected name and byte size, and either:
 *    - it is a Workday upload widget (uploadRoot) with uploadItems(el) > 0, or
 *    - it is a non-Workday upload widget showing an uploaded preview (hasUploadedPreview).
 */
export function fileAttached(el: Element, expected: ExpectedFile): boolean {
  const files = (el as HTMLInputElement).files;
  const f = files?.[0];
  if (f) return f.name === expected.name && f.size === expected.size;
  const expectedMark = `${expected.name}\t${expected.size}`;
  if (el.getAttribute("data-vani-file") !== expectedMark) return false;
  if (uploadRoot(el)) return uploadItems(el) > 0;
  return hasUploadedPreview(el);
}

/**
 * Whether a drafted field (data-vani-draft) still holds its draft: the person edited it, so it is theirs to keep, or it reads the
 * draft's expected value (DRAFT_VALUE_ATTR, else data-vani-draft-text). undefined: the field carries no draft. The one rule for
 * "the draft owns this field", used by readback here and by Fill (fill.ts draftOwns) to tell a live draft from one the page reverted.
 */
export function draftHeld(ref: FieldRef, userEdited: ElementSetLike = userEditedDrafts): boolean | undefined {
  const el = ref.els[0];
  if (!el || el.getAttribute("data-vani-draft") !== "1") return undefined;
  if (isDraftUserEdited(ref, userEdited)) return true;
  const draftValueRaw = el.getAttribute(DRAFT_VALUE_ATTR);
  if (draftValueRaw !== null) {
    const want = parseDraftValue(draftValueRaw);
    return want !== null && sameValues(readRefValue(ref), want);
  }
  const want = el.getAttribute("data-vani-draft-text") ?? "";
  const now = ref.widget === "contenteditable" ? (el.textContent ?? "") : ((el as HTMLInputElement).value ?? "");
  return now === want;
}

/** Pure pre-submit write readback check across scanned form refs. */
export function evaluateWrites(
  refs: readonly FieldRef[],
  userEdited: ElementSetLike = userEditedDrafts,
): WriteCheck[] {
  const out: WriteCheck[] = [];
  for (const ref of refs) {
    const el = ref.els[0];
    if (!el) continue;
    const drafted = draftHeld(ref, userEdited);
    if (drafted !== undefined) {
      out.push({ label: ref.info.label, held: drafted });
      continue;
    }
    const mark = el.getAttribute("data-vani-file");
    if (mark !== null && ref.info.kind === "file") {
      const expected = parseFileMark(mark);
      out.push({ label: ref.info.label, held: expected !== null && fileAttached(el, expected) });
      continue;
    }
    const status = writeStatus(el, readRefValue(ref));
    if (status === "none") continue;
    out.push({ label: ref.info.label, held: status === "held" });
  }
  return out;
}

/** Required cover-letter file refs on the form. */
export function requiredCoverRefs(refs: readonly FieldRef[]): FieldRef[] {
  return refs.filter(r => r.info.required && isCoverField(r.info));
}

/** Pure pre-submit required cover-letter attachment status check. */
export function evaluateCoverGate(
  refs: readonly FieldRef[],
  expected: ExpectedFile | null,
): "absent" | "attached" | "missing" {
  const required = requiredCoverRefs(refs);
  if (required.length === 0) return "absent";
  if (!expected) return "missing";
  const ok = required.every(r => {
    const el = r.els[0];
    return !!el && fileAttached(el, expected);
  });
  return ok ? "attached" : "missing";
}
