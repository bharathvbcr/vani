// Audit form fields for missed fillings, unattached required files, and invalid inputs.
// Allows applicants to immediately spot what is missing before submitting and jump to it.
import type { FieldRef } from "./extract";
import type { FieldInfo } from "./types";
import { LIGHT_TOKENS } from "./tokens";
import { closestComposed, parentOf } from "./domwidget";
import { overLimit } from "./guards";
import { visibleText } from "./iframes";
import { isHiddenLive, isHiddenStatic } from "./visibility";
import { clearUploadState, pruneDisconnectedUploads, resetUploadsSent } from "./wdupload";
import { looksConfirmed } from "./submit";
import { composedClosest, composedParent, composedQueryAll } from "./composeddom";
import { detectChallengeGate, type ChallengeGate } from "./gates";

export type MissedReason = "empty_required" | "invalid" | "unattached_file" | "manual_action" | "too_long" | "challenge_gate";

export interface MissedFilling {
  id: string;
  label: string;
  kind: string;
  reason: MissedReason;
  description: string;
  refIndex: number;
  frameId?: number;
}

export interface FormAuditReport {
  totalFields: number;
  missedCount: number;
  missed: MissedFilling[];
  fileMissing: boolean;
  /** Visible portal-level validation error banners detected on scanned documents. */
  errorBanners?: string[];
  /** Number of frames that failed to reply during tab-wide aggregation. */
  failedFrames?: number;
  isReadyToSubmit: boolean;
  challengeGate?: ChallengeGate;
}

// Uploads the page took and then cleared. A widget that sends the file itself (Ashby's submit rows) empties the input
// once the file is away, so `input.files` says nothing was attached although the page holds the file. A change the
// owner made (event.isTrusted: a script cannot forge it) on a file input that held a file, and Vani's own successful
// attach, are remembered per page: by the element, and by the field's name and automation id for a widget that
// re-renders its input. A change with no file forgets the field, as the owner removing it does.
const MAX_UPLOAD_FIELDS = 128;
let uploadedEls = new WeakSet<Element>();
const uploadedFields = new Map<string, Element>();
const watchedDocs = new WeakSet<Document>();
let activeUploadStep = "";

const UPLOAD_CONTAINER_SEL = ".file-upload, [data-automation-id*='file'], [class*='upload'], [class*='dropzone'], fieldset, [role='group']";
const UPLOAD_PREVIEW_SEL = ".attached-document, .file-name, [data-automation-id*='file-upload-item'], [class*='uploaded'], [class*='file-preview']";
const EMPTY_PREVIEW_RE = /^(?:no\s+(?:files?|documents?|attachments?|resumes?|cover\s+letters?)(?:\s+(?:chosen|selected|attached|uploaded|yet))?|none(?:\s+(?:chosen|selected|attached|uploaded))?|empty|n\/a|[-\u2013\u2014.\s]+)$/i;
const MAX_PREVIEW_ANCESTOR_DEPTH = 128;
/** Preview candidates read per container: each costs an ancestor walk of computed styles. */
const MAX_PREVIEW_NODES = 64;

const ERROR_BANNER_SEL = [
  '[role="alert"]',
  '[data-automation-id="errorMessage"]',
  '[data-automation-id="errorWidget"]',
  '[data-automation-id*="errorBanner"]',
  '[data-automation-id="validationError"]',
  ".alert-danger",
  ".alert-error",
  ".error-banner",
  ".validation-summary-errors",
  ".form-errors",
  ".artdeco-inline-feedback--error",
  ".ashby-application-form-error",
  '[data-testid="error-banner"]',
  '[data-qa="error-banner"]',
].join(", ");
const MAX_ERROR_BANNER_NODES = 64;
const MAX_ERROR_BANNERS = 10;
const MAX_BANNER_CHARS = 200;
const NON_RENDERED_TAGS = new Set(["TEMPLATE", "SCRIPT", "STYLE", "NOSCRIPT"]);

/** Current page origin and pathname for scoping remembered file uploads. */
function currentPage(el?: Element): string {
  const loc = el?.ownerDocument?.location
    ?? (typeof location !== "undefined" ? location : undefined);
  return `${loc?.origin ?? ""}${loc?.pathname ?? ""}`;
}

/** The field's identity as FieldInfo has it (extract.ts: name or id, and the automation id); null when it has neither. */
function fieldIdentity(name: string, automationId: string): string | null {
  return name || automationId ? `${name}\t${automationId}` : null;
}

function pageFieldKey(el: Element | undefined, id: string): string {
  return activeUploadStep ? `${currentPage(el)}\t${activeUploadStep}\t${id}` : `${currentPage(el)}\t${id}`;
}

function inputIdentity(el: Element): string | null {
  return fieldIdentity((el as HTMLInputElement).name || el.id || "", el.getAttribute("data-automation-id") ?? el.getAttribute("data-qa") ?? el.getAttribute("data-testid") ?? "");
}

function fileInput(t: unknown): HTMLInputElement | null {
  const el = t as HTMLInputElement | null;
  return el && typeof el === "object" && el.tagName === "INPUT" && el.type === "file" && typeof el.getAttribute === "function" ? el : null;
}

function remember(el: Element): void {
  uploadedEls.add(el);
  const id = inputIdentity(el);
  if (id === null) return;
  const key = pageFieldKey(el, id);
  uploadedFields.delete(key);
  uploadedFields.set(key, el);
  if (uploadedFields.size > MAX_UPLOAD_FIELDS) uploadedFields.delete(uploadedFields.keys().next().value as string);
}

/** Update the active step identifier used to scope remembered file uploads on same-URL SPAs. */
export function setUploadStep(stepId: string): void {
  activeUploadStep = stepId.slice(0, 128);
}

/** Clear remembered file uploads (e.g. on SPA route change or between tests). */
export function resetUploadedFields(): void {
  uploadedFields.clear();
  uploadedEls = new WeakSet<Element>();
  activeUploadStep = "";
  resetUploadsSent();
}

/** Prune only disconnected DOM references on hash-only navigation while retaining connected upload state. */
export function pruneUploadedFields(): void {
  for (const [key, el] of uploadedFields) {
    if (!el.isConnected) {
      uploadedFields.delete(key);
      uploadedEls.delete(el);
    }
  }
  pruneDisconnectedUploads();
}

/** Prune disconnected uploads and scope subsequent uploads to the new step on a confirmed same-URL step transition. */
export function onStepUploadTransition(stepId?: string): void {
  pruneUploadedFields();
  if (stepId !== undefined) setUploadStep(stepId);
}

/** Whether `el` (or its field identity on the current page) has a tracked upload that has not been cleared or reset. */
export function isTrackedUpload(el: Element, info?: Pick<FieldInfo, "name" | "automationId">): boolean {
  if (uploadedEls.has(el)) return true;
  const id = info ? fieldIdentity(info.name, info.automationId) : inputIdentity(el);
  return id !== null && uploadedFields.has(pageFieldKey(el, id));
}

export function uploadContainer(el: Element): Element | null {
  const container = composedClosest(el, UPLOAD_CONTAINER_SEL)
    ?? (typeof el.closest === "function" ? el.closest(UPLOAD_CONTAINER_SEL) : null)
    ?? composedParent(el);
  if (!container) return null;
  const otherInputs = composedQueryAll(container, "input[type='file']");
  if (otherInputs.length > 1) return null;
  return container;
}

function nextAncestor(el: Element): Element | null {
  if (el.parentElement) return el.parentElement;
  const parent = el.parentNode as { nodeType?: number; host?: Element } | null | undefined;
  if (parent && parent.nodeType === 11 && parent.host) return parent.host;
  return null;
}

function isPreviewVisible(node: Element): boolean {
  const view = node.ownerDocument?.defaultView ?? null;
  let cur: Element | null = node;
  let depth = 0;
  while (cur && depth < MAX_PREVIEW_ANCESTOR_DEPTH) {
    if (view ? isHiddenLive(cur, view) : isHiddenStatic(cur)) return false;
    cur = nextAncestor(cur);
    depth++;
  }
  return true;
}

function normalizePreviewText(raw: string): string {
  return raw.replace(/\s+/g, " ").trim();
}

function previewText(node: Element): string {
  const raw =
    normalizePreviewText(visibleText(node as { innerText?: unknown; textContent?: unknown })) ||
    normalizePreviewText(typeof node.getAttribute === "function" ? (node.getAttribute("aria-label") ?? "") : "") ||
    normalizePreviewText(typeof node.getAttribute === "function" ? (node.getAttribute("title") ?? "") : "");
  if (!raw || EMPTY_PREVIEW_RE.test(raw)) return "";
  return raw;
}

/** Snapshot visible, non-empty upload preview nodes and their normalized text in `el`'s single-input upload container. */
export function snapshotUploadPreviews(el: Element): Map<Element, string> {
  const out = new Map<Element, string>();
  const container = uploadContainer(el);
  if (!container) return out;
  const nodes = composedQueryAll(container, UPLOAD_PREVIEW_SEL).slice(0, MAX_PREVIEW_NODES);
  for (const node of nodes) {
    if (!isPreviewVisible(node)) continue;
    const text = previewText(node);
    if (!text) continue;
    out.set(node, text);
  }
  return out;
}

/**
 * Whether a visible preview shows text it did not show in `before`: an existing node whose text changed, or a new node whose text
 * no earlier preview showed. A page that refuses the file and re-renders the old preview as a new node is not proof of an upload.
 */
export function hasNewUploadedPreview(el: Element, before: ReadonlyMap<Element, string>): boolean {
  const after = snapshotUploadPreviews(el);
  const beforeTexts = new Set(before.values());
  for (const [node, text] of after) {
    const old = before.get(node);
    if (old !== undefined ? old !== text : !beforeTexts.has(text)) return true;
  }
  return false;
}

/** Whether the file input's immediate upload container renders a visible, non-empty uploaded-file indicator or preview. */
export function hasUploadedPreview(el: Element): boolean {
  return snapshotUploadPreviews(el).size > 0;
}

/** A 'change' on a file input: counts only when the owner made it (isTrusted) and the input holds a file at that moment. */
export function noteFileChange(e: Event): void {
  const el = fileInput(e?.target);
  if (!el || e.isTrusted !== true) return;
  if ((el.files?.length ?? 0) > 0) { remember(el); return; }
  uploadedEls.delete(el);
  const id = inputIdentity(el);
  if (id !== null) uploadedFields.delete(pageFieldKey(el, id));
  clearUploadState(el);
}

/** Vani put a file in this input and read it back (fill.ts attachResume / attachCover). */
export function noteVaniAttach(el: Element): void {
  remember(el);
}

/** Listen for the owner's uploads on this document, once. Capture phase: the page's own handlers cannot stop it. */
export function watchUploads(doc: Document): void {
  if (watchedDocs.has(doc)) return;
  watchedDocs.add(doc);
  doc.addEventListener("change", noteFileChange, true);
}

/** Check if an HTML element currently has a non-empty, valid value. */
export function hasValue(ref: FieldRef): boolean {
  const el = ref.els[0];
  if (!el) return false;

  // An unticked lone checkbox reads ["no"] (extract.ts): only its live state says whether it is ticked.
  const readsUnticked = ref.info.kind === "checkbox" && ref.info.value?.length === 1 && ref.info.value[0] === "no";

  // If already extracted non-empty values into info (e.g. combobox, split-date, split-phone)
  if (!readsUnticked && ref.info.value && ref.info.value.length > 0 && ref.info.value.some(v => v.trim() !== "")) {
    return true;
  }

  if (ref.info.kind === "checkbox") {
    // If it's a checkbox group or single checkbox, check if at least one is checked
    return ref.els.some(
      e =>
        (e as HTMLInputElement).checked === true ||
        e.getAttribute("aria-checked") === "true" ||
        e.getAttribute("aria-pressed") === "true" ||
        e.getAttribute("data-checked") === "true" ||
        e.classList?.contains("checked") ||
        e.classList?.contains("is-checked")
    );
  }

  if (ref.info.kind === "radio") {
    return ref.els.some(
      e =>
        (e as HTMLInputElement).checked === true ||
        e.getAttribute("aria-checked") === "true" ||
        e.getAttribute("aria-pressed") === "true" ||
        e.getAttribute("data-checked") === "true"
    );
  }

  if (ref.info.kind === "file") {
    const input = el as HTMLInputElement;
    if (input.files && input.files.length > 0) return true;
    if (el.getAttribute("data-file-attached")) return true;
    if (isTrackedUpload(el, ref.info)) return true;
    // Check if immediate container shows an uploaded file pill / preview
    if (hasUploadedPreview(el)) return true;
    return false;
  }

  if (ref.info.kind === "select") {
    const sel = el as HTMLSelectElement;
    if (!sel.options || sel.selectedIndex < 0) return false;
    const opt = sel.options[sel.selectedIndex];
    const val = opt?.value?.trim() ?? "";
    const txt = opt?.text?.trim() ?? "";
    return val !== "" && !/^(select|choose|pick|--+)/i.test(txt);
  }

  // Text, textarea, or contenteditable
  if (ref.widget === "contenteditable") {
    return (el.textContent ?? "").trim().length > 0;
  }

  const val = (el as HTMLInputElement).value ?? el.textContent ?? "";
  return val.trim().length > 0;
}

/** Check if any control of the field is flagged invalid by HTML5 or ARIA formatting. */
export function isInvalid(ref: FieldRef): boolean {
  if (!ref.els || ref.els.length === 0) return false;
  let filled: boolean | undefined;
  for (const el of ref.els) {
    if (!el) continue;
    if (el.getAttribute("aria-invalid") === "true") return true;
    if (el.classList?.contains("invalid") || el.classList?.contains("is-invalid") || el.classList?.contains("error")) {
      return true;
    }
    if ("validity" in el && typeof (el as HTMLInputElement).validity === "object" && (el as HTMLInputElement).validity !== null) {
      const v = (el as HTMLInputElement).validity;
      if (v.badInput || v.patternMismatch || v.typeMismatch || v.rangeOverflow || v.rangeUnderflow || v.stepMismatch || v.tooLong || v.tooShort || v.customError) {
        return true;
      }
    } else if ("checkValidity" in el && typeof (el as HTMLInputElement).checkValidity === "function") {
      try {
        if (filled === undefined) filled = hasValue(ref);
        if (filled && !(el as HTMLInputElement).checkValidity()) return true;
      } catch {}
    }
  }
  return false;
}

export type AuditRoot = Pick<Document, "querySelectorAll">;

function isZeroSizeElement(node: Element): boolean {
  const html = node as HTMLElement;
  if ("offsetWidth" in html && "offsetHeight" in html && typeof html.offsetWidth === "number" && typeof html.offsetHeight === "number") {
    return html.offsetWidth === 0 && html.offsetHeight === 0;
  }
  if (typeof node.getBoundingClientRect === "function") {
    try {
      const r = node.getBoundingClientRect();
      if (r && r.width === 0 && r.height === 0) return true;
    } catch { /* ignore */ }
  }
  return false;
}

function isBannerVisible(node: Element, styleCache: WeakMap<Element, CSSStyleDeclaration | null>): boolean {
  const view = node.ownerDocument?.defaultView ?? null;
  let cur: Element | null = node;
  let depth = 0;
  while (cur && depth < MAX_PREVIEW_ANCESTOR_DEPTH) {
    const tag = typeof cur.tagName === "string" ? cur.tagName.toUpperCase() : "";
    if (NON_RENDERED_TAGS.has(tag)) return false;
    if (view ? isHiddenLive(cur, view, styleCache) : isHiddenStatic(cur)) return false;
    cur = nextAncestor(cur);
    depth++;
  }
  if (isZeroSizeElement(node)) return false;
  return true;
}

function bannerText(node: Element): string {
  const raw = visibleText(node as { innerText?: unknown; textContent?: unknown });
  return raw.replace(/\s+/g, " ").trim();
}

/**
 * Scan document and shadow roots for visible portal-level validation error banners.
 * Ignores hidden templates, invisible/zero-size containers, empty alerts, and confirmation phrases.
 */
export function scanErrorBanners(roots?: readonly AuditRoot[]): string[] {
  if (!roots || roots.length === 0) return [];
  const out: string[] = [];
  const seen = new Set<string>();
  const styleCache = new WeakMap<Element, CSSStyleDeclaration | null>();
  for (const root of roots) {
    if (!root || typeof root.querySelectorAll !== "function") continue;
    let nodes: Element[];
    try {
      nodes = Array.from(root.querySelectorAll(ERROR_BANNER_SEL)).slice(0, MAX_ERROR_BANNER_NODES);
    } catch {
      continue;
    }
    for (const node of nodes) {
      if (out.length >= MAX_ERROR_BANNERS) return out;
      if (!isBannerVisible(node, styleCache)) continue;
      const text = bannerText(node);
      if (!text) continue;
      if (looksConfirmed(text)) continue;
      const clipped = text.length > MAX_BANNER_CHARS ? `${text.slice(0, MAX_BANNER_CHARS - 1).trimEnd()}…` : text;
      const key = clipped.toLowerCase();
      if (seen.has(key)) continue;
      seen.add(key);
      out.push(clipped);
    }
  }
  return out;
}

/**
 * The first control of the field whose current value is longer than its character limit (`maxlength`,
 * counted in UTF-16 code units as the browser counts it), with the limit and the length; null when none is.
 * Reads only. A contenteditable has no such limit.
 */
function overValue(ref: FieldRef): { limit: number; length: number } | null {
  if (ref.widget === "contenteditable") return null;
  for (const el of ref.els) {
    const over = overLimit(el, (el as HTMLInputElement).value ?? "");
    if (over) return over;
  }
  return null;
}

/** Audit all fields from a form scan (with optional scanned document/shadow roots and/or challenge gate) and compile a missed fillings report. */
export function auditForm(
  refs: FieldRef[],
  rootsOrGate?: readonly AuditRoot[] | ChallengeGate | null,
  gateArg?: ChallengeGate | null,
): FormAuditReport {
  const roots = Array.isArray(rootsOrGate) ? (rootsOrGate as readonly AuditRoot[]) : undefined;
  const gate = Array.isArray(rootsOrGate) ? gateArg : (rootsOrGate as ChallengeGate | null | undefined);
  const missed: MissedFilling[] = [];
  let fileMissing = false;

  const activeGate = gate !== undefined
    ? gate
    : detectChallengeGate(typeof document !== "undefined" ? document : null);
  if (activeGate) {
    missed.push({
      id: `challenge-${activeGate.kind}`,
      label: activeGate.label,
      kind: "challenge",
      reason: "challenge_gate",
      description: activeGate.description,
      refIndex: -1,
    });
  }

  refs.forEach((ref, idx) => {
    const label = ref.info.label.trim() || ref.info.name || `Field #${idx + 1}`;
    const required = ref.info.required;
    const filled = hasValue(ref);
    const invalid = isInvalid(ref);

    if (ref.info.kind === "file" && required && !filled) {
      fileMissing = true;
      missed.push({
        id: `missed-${idx}`,
        label,
        kind: ref.info.kind,
        reason: "unattached_file",
        description: `Required file "${label}" is not attached.`,
        refIndex: idx,
      });
      return;
    }

    if (ref.manual && required && !filled) {
      missed.push({
        id: `missed-${idx}`,
        label,
        kind: ref.info.kind,
        reason: "manual_action",
        description: `Widget "${label}" requires manual input (${ref.manual}).`,
        refIndex: idx,
      });
      return;
    }

    if (required && !filled) {
      missed.push({
        id: `missed-${idx}`,
        label,
        kind: ref.info.kind,
        reason: "empty_required",
        description: `Required field "${label}" is empty.`,
        refIndex: idx,
      });
      return;
    }

    // Before `invalid`: the browser's own tooLong is set only for typing, so a value written by a script is not
    // flagged there, and a field that is both is better told its length.
    const over = overValue(ref);
    if (over) {
      missed.push({
        id: `missed-${idx}`,
        label,
        kind: ref.info.kind,
        reason: "too_long",
        description: `Field "${label}" holds ${over.length} characters but allows ${over.limit}. Shorten it by hand.`,
        refIndex: idx,
      });
      return;
    }

    if (invalid) {
      missed.push({
        id: `missed-${idx}`,
        label,
        kind: ref.info.kind,
        reason: "invalid",
        description: `Field "${label}" has an invalid value.`,
        refIndex: idx,
      });
      return;
    }
  });

  const errorBanners = scanErrorBanners(roots);

  return {
    totalFields: refs.length,
    missedCount: missed.length,
    missed,
    fileMissing,
    ...(errorBanners.length > 0 ? { errorBanners } : {}),
    isReadyToSubmit: missed.length === 0 && errorBanners.length === 0 && !activeGate,
    ...(activeGate ? { challengeGate: activeGate } : {}),
  };
}

/** Aggregate per-frame form audits while preserving challenge_gate blockers across all frames. */
export function aggregateFormAudits(
  entries: ReadonlyArray<{ frameId: number; audit?: FormAuditReport }>,
): FormAuditReport {
  let totalFields = 0;
  let missedCount = 0;
  let fileMissing = false;
  let isReadyToSubmit = true;
  let challengeGate: ChallengeGate | undefined;
  const missed: Array<MissedFilling & { frameId?: number }> = [];

  for (const a of entries) {
    if (!a.audit) continue;
    totalFields += a.audit.totalFields;
    missedCount += a.audit.missedCount;
    fileMissing = fileMissing || a.audit.fileMissing;
    isReadyToSubmit = isReadyToSubmit && a.audit.isReadyToSubmit;
    if (!challengeGate && a.audit.challengeGate) {
      challengeGate = a.audit.challengeGate;
    }
    for (const m of a.audit.missed) {
      missed.push({ ...m, frameId: a.frameId });
    }
  }

  const hasChallengeBlocker = !!challengeGate || missed.some(m => m.reason === "challenge_gate");
  return {
    totalFields,
    missedCount,
    missed,
    fileMissing,
    ...(challengeGate ? { challengeGate } : {}),
    isReadyToSubmit: isReadyToSubmit && missedCount === 0 && !hasChallengeBlocker,
  };
}

const activePulses = new WeakMap<HTMLElement, {
  timer: ReturnType<typeof setTimeout>;
  origOutline: string;
  origBoxShadow: string;
  origTransition: string;
}>();

function prefersReducedMotion(el: HTMLElement): boolean {
  const win = el.ownerDocument?.defaultView ?? (typeof window !== "undefined" ? window : null);
  if (!win || typeof win.matchMedia !== "function") return false;
  try {
    return win.matchMedia("(prefers-reduced-motion: reduce)").matches === true;
  } catch {
    return false;
  }
}

const JUMP_FOCUS_FALLBACK_MS = 450;
let cancelPendingJumpFocus: (() => void) | null = null;

/** Smoothly scroll to a field and apply a temporary visual pulse to locate it. */
export function jumpToField(ref: FieldRef): void {
  const el = ref.els[0];
  if (!el) return;

  cancelPendingJumpFocus?.();
  cancelPendingJumpFocus = null;

  // If input element is invisible or 0x0 (e.g. styled file upload or hidden select), target its visible wrapper
  const isZeroSize = ("offsetWidth" in el && el.offsetWidth === 0 && el.offsetHeight === 0);
  const target: HTMLElement = (isZeroSize && el.parentElement)
    ? ((typeof el.closest === "function" ? el.closest("label, [class*='upload'], [class*='field'], [class*='container'], [data-automation-id]") as HTMLElement | null : null) ?? el.parentElement)
    : el;

  const reducedMotion = prefersReducedMotion(target);
  const focusTarget = (): void => {
    if ("focus" in target && typeof target.focus === "function") {
      target.focus({ preventScroll: true });
    } else if ("focus" in el && typeof el.focus === "function") {
      el.focus({ preventScroll: true });
    }
  };
  const scheduleFocusAfterScroll = (): void => {
    const doc = target.ownerDocument ?? (typeof document !== "undefined" ? document : null);
    const win = doc?.defaultView ?? (typeof window !== "undefined" ? window : null);
    let done = false;
    let timer: ReturnType<typeof setTimeout> | undefined;

    const cleanup = (): void => {
      if (done) return;
      done = true;
      if (timer !== undefined) {
        clearTimeout(timer);
        timer = undefined;
      }
      doc?.removeEventListener?.("scrollend", onScrollEnd, true);
      win?.removeEventListener?.("scrollend", onScrollEnd);
      if (cancelPendingJumpFocus === cleanup) cancelPendingJumpFocus = null;
    };

    const onScrollEnd = (): void => {
      if (done) return;
      cleanup();
      try { focusTarget(); } catch { /* ignore */ }
    };

    cancelPendingJumpFocus = cleanup;
    doc?.addEventListener?.("scrollend", onScrollEnd, { capture: true, once: true });
    win?.addEventListener?.("scrollend", onScrollEnd, { once: true });
    timer = setTimeout(onScrollEnd, JUMP_FOCUS_FALLBACK_MS);
  };

  try {
    target.scrollIntoView({ behavior: reducedMotion ? "auto" : "smooth", block: "center" });
    if (reducedMotion) {
      focusTarget();
    } else {
      scheduleFocusAfterScroll();
    }
  } catch {
    target.scrollIntoView();
    focusTarget();
  }

  // Visual pulse highlight with state tracking to avoid stuck outline on rapid clicks
  const existing = activePulses.get(target);
  let origOutline = target.style.outline;
  let origBoxShadow = target.style.boxShadow;
  let origTransition = target.style.transition;

  if (existing) {
    clearTimeout(existing.timer);
    origOutline = existing.origOutline;
    origBoxShadow = existing.origBoxShadow;
    origTransition = existing.origTransition;
  }

  target.style.transition = reducedMotion ? "none" : "all 0.2s ease";
  target.style.outline = `3px solid ${LIGHT_TOKENS["--rev-dark"]}`;
  target.style.boxShadow = `0 0 0 2px ${LIGHT_TOKENS["--on-accent"]}, 0 0 16px ${LIGHT_TOKENS["--rev-glow"]}`;

  const timer = setTimeout(() => {
    target.style.outline = origOutline;
    target.style.boxShadow = origBoxShadow;
    target.style.transition = origTransition;
    activePulses.delete(target);
  }, 2200);

  activePulses.set(target, { timer, origOutline, origBoxShadow, origTransition });
}
