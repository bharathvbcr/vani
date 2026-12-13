// Shared upload verification across Workday and non-Workday ATS upload widgets.
import { isHiddenLive } from "./visibility";
import { DROPZONE_TEXT, PICK, STOP_TAGS, UPLOAD_ITEM, WIDGET, parentEl, uploadRoot, uploadWidget } from "./wdupload";

/** Wait ceiling (ms) for non-Workday upload widgets (shorter than Workday's UPLOAD_CONFIRM_MS). */
export const NON_WORKDAY_UPLOAD_CONFIRM_MS = 1_500;

const CONTAINER_SEL = ".file-upload,[data-automation-id*='file'],[class*='upload'],[class*='dropzone'],fieldset,[role='group']";
const PREVIEW_SEL = ".attached-document,.file-name,[data-automation-id='file-upload-item'],[class*='uploaded'],[class*='file-preview']";
const DELETE_WORDS = /\b(delete|remove)\b/i;
const HAS_ALNUM = /[a-z0-9]/i;
const PLACEHOLDER = /^(?:no files? (?:chosen|selected|uploaded|attached)|none|n\/a|empty|(?:choose|select|upload|attach) (?:a )?(?:files?|resume|cv|cover letter|documents?))$/i;
const MAX_SENT = 128;

export interface UploadSnapshot {
  readonly workday: boolean;
  readonly nodes: ReadonlySet<Element>;
  readonly previews: ReadonlyMap<Element, string>;
}

const isFile = (el: Element): el is HTMLInputElement =>
  (el.localName || el.tagName || "").toLowerCase() === "input" && (el as HTMLInputElement).type === "file";

const oneFileBox = (c: Element | null | undefined): Element | null =>
  c && !(c.localName && STOP_TAGS.has(c.localName)) && c.querySelectorAll && c.querySelectorAll("input[type='file']").length <= 1 ? c : null;

/** Resolve the upload container for any Workday or non-Workday `input[type="file"]`. */
export function resolveUploadContainer(el: Element): Element | null {
  if (!isFile(el)) return null;
  const wd = uploadRoot(el);
  if (wd) return wd;
  const w = uploadWidget(el);
  const closest = el.closest?.(CONTAINER_SEL) ?? null;
  const vc = oneFileBox(closest);
  const vw = w && (!w.contains || w.contains(el)) ? oneFileBox(w) : null;
  if (vw && vc) return vw.contains?.(vc) ? vw : vc;
  return vc ?? vw ?? (closest === null ? oneFileBox(el.parentElement) : null);
}

function visibleLive(el: Element): boolean {
  if (el.isConnected === false) return false;
  const v = el.ownerDocument?.defaultView ?? null;
  for (let c: Element | null = el; c; c = parentEl(c)) if (isHiddenLive(c, v)) return false;
  return true;
}

function visibleText(el: Element, v: Window | null): string {
  if (!el.childNodes?.length) return (el.textContent ?? "").replace(/\s+/g, " ").trim();
  let s = "";
  for (const c of Array.from(el.childNodes)) {
    if (c.nodeType === 3) s += " " + (c.textContent ?? "");
    else if (c.nodeType === 1 && !isHiddenLive(c as Element, v)) s += " " + visibleText(c as Element, v);
  }
  return s.replace(/\s+/g, " ").trim();
}

function previewText(el: Element): string | null {
  const t = visibleText(el, el.ownerDocument?.defaultView ?? null);
  return t && HAS_ALNUM.test(t) && !PLACEHOLDER.test(t) && !DROPZONE_TEXT.test(t) ? t : null;
}

function collectPreviews(root: Element, wd: boolean, input?: Element): Map<Element, string> {
  const out = new Map<Element, string>();
  for (const n of Array.from(root.querySelectorAll?.(wd ? UPLOAD_ITEM : PREVIEW_SEL) ?? [])) {
    if (input && (n === input || n.contains?.(input))) continue;
    if (!visibleLive(n)) continue;
    const t = previewText(n);
    if (t !== null) out.set(n, t);
  }
  return out;
}

/** Visible, non-empty, non-placeholder uploaded-file preview items for `el` (Workday or non-Workday). */
export function visibleUploadItems(el: Element): Element[] {
  const c = resolveUploadContainer(el);
  return c ? Array.from(collectPreviews(c, uploadRoot(el) !== null, el).keys()) : [];
}

export const uploadItems = (el: Element): number => visibleUploadItems(el).length;

export function hasVisibleUploadItem(el: Element): boolean {
  if (!visibleUploadItems(el).length) return false;
  const k = sentKey(el);
  const r = k && sent.get(k[1]);
  if (r) r.s = 1;
  return true;
}

export function uploadSnapshot(root: Element, workday?: boolean): UploadSnapshot {
  const s = `${WIDGET},${PICK}`;
  const wd = workday ?? Boolean(root.matches?.(s) || root.querySelector?.(s));
  return { workday: wd, nodes: new Set(wd ? Array.from(root.querySelectorAll?.("[data-automation-id],button") ?? []) : []), previews: collectPreviews(root, wd) };
}

export function uploadChanged(root: Element, before: UploadSnapshot, input: Element): boolean {
  for (const [n, t] of collectPreviews(root, before.workday, input)) if (before.previews.get(n) !== t) return true;
  if (!before.workday) return false;
  for (const n of Array.from(root.querySelectorAll?.("[data-automation-id],button") ?? [])) {
    if (before.nodes.has(n) || n === input || n.contains?.(input) || !visibleLive(n)) continue;
    if (n.hasAttribute("data-automation-id") && previewText(n) !== null) return true;
    if (n.localName === "button" && DELETE_WORDS.test(`${n.getAttribute("aria-label") ?? ""} ${n.getAttribute("data-automation-id") ?? ""}`)) return true;
  }
  return false;
}

// s: 0 = sent (unseen), 1 = visible item seen, -1 = previously visible item disappeared.
const sent = new Map<string, { p: string; s: number; w: boolean }>();
const anonIds = new WeakMap<Element, number>();
let nextAnon = 0;

function sentKey(el: Element): [string, string, boolean] | null {
  if (!isFile(el)) return null;
  const loc = el.ownerDocument?.location ?? (typeof location !== "undefined" ? location : undefined);
  const p = `${loc?.origin ?? ""}${loc?.pathname ?? ""}`;
  const wd = uploadRoot(el);
  if (wd) return [p, `${p}|w|${wd.getAttribute?.("aria-labelledby") ?? wd.getAttribute?.("data-automation-id") ?? ""}`, true];
  const c = resolveUploadContainer(el);
  const id = `${el.name || el.id || ""}\t${el.getAttribute("data-automation-id") ?? el.getAttribute("data-qa") ?? el.getAttribute("data-testid") ?? ""}\t${c?.id || c?.getAttribute?.("aria-labelledby") || c?.getAttribute?.("data-automation-id") || ""}`;
  if (id !== "\t\t") return [p, `${p}|n|${id}`, false];
  let a = anonIds.get(el);
  if (a === undefined) anonIds.set(el, (a = ++nextAnon));
  return [p, `${p}|e|${a}`, false];
}

export function noteUploadSent(el: Element): void {
  const k = sentKey(el);
  if (!k) return;
  for (const [key, v] of sent) if (v.p !== k[0]) sent.delete(key);
  sent.delete(k[1]);
  sent.set(k[1], { p: k[0], s: visibleUploadItems(el).length ? 1 : 0, w: k[2] });
  if (sent.size > MAX_SENT) sent.delete(sent.keys().next().value as string);
}

export function resetUploadsSent(): void { sent.clear(); }

export function forgetUploadSent(el: Element): void {
  const k = sentKey(el);
  if (k) sent.delete(k[1]);
}

export function uploadWasSent(el: Element): boolean {
  const k = sentKey(el);
  const r = k && sent.get(k[1]);
  if (!k || !r || r.s < 0) return false;
  if (hasVisibleUploadItem(el)) return true;
  if (r.s === 1) { r.s = -1; return false; }
  if (!r.w && !((el as HTMLInputElement).files?.length)) { sent.delete(k[1]); return false; }
  return true;
}

export function uploadItemDisappeared(el: Element): boolean {
  const k = sentKey(el);
  if (!k || hasVisibleUploadItem(el)) return false;
  const r = sent.get(k[1]);
  if (r && r.s !== 0) { sent.delete(k[1]); return true; }
  return false;
}
