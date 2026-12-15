import {
  type FieldRef,
  checkRemovedWrites,
  getLostWrites,
  matchesTrackedWrite,
  readRefValue,
  rebindLostWrite,
  sameValues,
  writeStatus,
} from "./extract";
import { hasUploadedPreview } from "./formaudit";
import { isCoverField } from "./cover";
import { MAX_OBSERVED_ROOTS, observeRoots } from "./rounds";
import { uploadItems, uploadRoot } from "./wdupload";

/** Attribute storing the serialized readRefValue(ref) a draft is expected to hold: Suggest's fillChoice, and a text draft the page normalized (pinDraftValue). */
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
  return draftTextNow(ref) === (el.getAttribute("data-vani-draft-text") ?? "");
}

/** What a drafted text field reads for draftHeld's text rule (data-vani-draft-text). */
function draftTextNow(ref: FieldRef): string {
  const el = ref.els[0]!;
  return ref.widget === "contenteditable" ? (el.textContent ?? "") : ((el as HTMLInputElement).value ?? "");
}

/**
 * Call right after insertDraft's write of `text` was accepted. A page may keep the draft in its own form (trimmed, reformatted), and
 * the write still counts as kept; the field then no longer reads `text`, so draftHeld would call the accepted draft reverted. The
 * value the field holds now becomes the draft's expected value (DRAFT_VALUE_ATTR), so draftHeld keeps ownership while the field reads
 * it and drops it on any later change. A field that reads `text` exactly keeps the text rule, and a value too large to store
 * (parseDraftValue's bounds) keeps it too.
 */
export function pinDraftValue(ref: FieldRef, text: string): void {
  const el = ref.els[0];
  if (!el) return;
  el.removeAttribute(DRAFT_VALUE_ATTR);
  if (draftTextNow(ref) === text) return;
  const raw = JSON.stringify(readRefValue(ref));
  if (parseDraftValue(raw) !== null) el.setAttribute(DRAFT_VALUE_ATTR, raw);
}

let writeObserverActive = false;
let stopWriteObservers: (() => void)[] = [];
const observedWriteRoots = new Set<Node>();
let unloadCleanup: (() => void) | null = null;

function handleWriteMutations(records?: MutationRecord[]): void {
  const removed: Node[] = [];
  if (records) {
    for (const r of records) {
      if (r?.removedNodes && r.removedNodes.length > 0) {
        for (const n of Array.from(r.removedNodes)) removed.push(n);
      }
    }
  }
  checkRemovedWrites(removed);
}

/**
 * Start observing the document and any provided shadow roots for removed filled/drafted controls.
 * Reuses `observeRoots` capped at `MAX_OBSERVED_ROOTS` and auto-disconnects on page unload.
 */
export function startWriteObserver(roots?: readonly Node[]): void {
  stopWriteObserver();
  writeObserverActive = true;
  const initial: Node[] = roots && roots.length > 0
    ? [...roots]
    : (typeof document !== "undefined" ? [document] : []);
  observeWriteRoots(initial);
  const win = typeof window !== "undefined" ? window : null;
  if (win && typeof win.addEventListener === "function") {
    const onUnload = (): void => { stopWriteObserver(); };
    win.addEventListener("pagehide", onUnload);
    win.addEventListener("unload", onUnload);
    unloadCleanup = () => {
      win.removeEventListener("pagehide", onUnload);
      win.removeEventListener("unload", onUnload);
    };
  }
}

/** Add newly discovered document/shadow roots to the active write observer, capped at `MAX_OBSERVED_ROOTS`. */
export function observeWriteRoots(roots: readonly Node[]): void {
  if (!writeObserverActive) return;
  const remaining = MAX_OBSERVED_ROOTS - observedWriteRoots.size;
  if (remaining <= 0) return;
  const fresh: Node[] = [];
  for (const root of roots) {
    if (!root || observedWriteRoots.has(root)) continue;
    observedWriteRoots.add(root);
    fresh.push(root);
    if (fresh.length >= remaining) break;
  }
  if (fresh.length === 0) return;
  try {
    const stop = observeRoots(fresh, handleWriteMutations, { childList: true, subtree: true });
    stopWriteObservers.push(stop);
  } catch {
    for (const r of fresh) observedWriteRoots.delete(r);
  }
}

/** Disconnect all active write-mutation observers and remove unload listeners. */
export function stopWriteObserver(): void {
  writeObserverActive = false;
  for (const stop of stopWriteObservers.splice(0)) {
    try { stop(); } catch { /* ignore disconnect failure */ }
  }
  observedWriteRoots.clear();
  if (unloadCleanup) {
    const cleanup = unloadCleanup;
    unloadCleanup = null;
    try { cleanup(); } catch { /* ignore */ }
  }
}

/** Number of roots currently watched by the write-mutation observer (for tests). */
export function writeObserverRootCount(): number {
  return observedWriteRoots.size;
}

/** Pure pre-submit write readback check across scanned form refs, including unmounted/remounted filled controls. */
export function evaluateWrites(
  refs: readonly FieldRef[],
  userEdited: ElementSetLike = userEditedDrafts,
): WriteCheck[] {
  checkRemovedWrites();
  const out: WriteCheck[] = [];
  const checkedEls = new Set<Element>();
  for (const ref of refs) {
    const el = ref.els[0];
    if (!el) continue;
    const drafted = draftHeld(ref, userEdited);
    if (drafted !== undefined) {
      checkedEls.add(el);
      out.push({ label: ref.info.label, held: drafted });
      continue;
    }
    const mark = el.getAttribute("data-vani-file");
    if (mark !== null && ref.info.kind === "file") {
      checkedEls.add(el);
      const expected = parseFileMark(mark);
      out.push({ label: ref.info.label, held: expected !== null && fileAttached(el, expected) });
      continue;
    }
    const status = writeStatus(el, readRefValue(ref));
    if (status === "none") continue;
    checkedEls.add(el);
    out.push({ label: ref.info.label, held: status === "held" });
  }
  for (const lost of getLostWrites()) {
    const replacement = refs.find(r => {
      const el = r.els[0];
      return el !== undefined && !checkedEls.has(el) && matchesTrackedWrite(lost, r);
    });
    if (replacement) {
      checkedEls.add(replacement.els[0]!);
      let held = false;
      try { held = sameValues(readRefValue(replacement), lost.value); } catch { held = false; }
      rebindLostWrite(lost, replacement);
      out.push({ label: replacement.info.label, held });
    } else {
      out.push({ label: lost.label, held: false });
    }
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
