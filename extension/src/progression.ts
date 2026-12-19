// Bounded, tab-scoped multi-step progression DOM helpers:
//   - Non-PII structural step-signature computation & SPA transition detection
//   - Mandatory checkpoint detectors (auth/MFA/CAPTCHA walls, validation errors)
import { isFinalSubmit } from "./applied";
import { scanForm } from "./extract";
import { detectPortal } from "./portal";
import { isSafeAdvanceControl } from "./submit";
import { isHiddenLive, isHiddenStatic } from "./visibility";

export {
  DEFAULT_STEP_BUDGET,
  MAX_PROGRESSION_TABS,
  MAX_STEP_BUDGET,
  PROGRESSION_TTL_MS,
  STEP_SETTLE_POLL_MS,
  STEP_SETTLE_TIMEOUT_MS,
} from "./progression-state";

export interface StepSnapshot {
  /** Compact non-PII hex digest representing the current step's structure. */
  signature: string;
  /** Structural field identities (tag/kind/name/automationId/normalized label; never values). */
  fieldKeys: string[];
  /** Portal step key when stepInfo is present (e.g. "workday:1/4:My Information"). */
  stepKey: string;
  /** Normalized primary visible heading (non-PII structural text). */
  heading: string;
  /** Route key (origin + pathname + search + hash). */
  route: string;
}

function fnv1aHex(input: string): string {
  let h1 = 0x811c9dc5;
  let h2 = 0x811c9dc5;
  for (let i = 0; i < input.length; i++) {
    const c = input.charCodeAt(i);
    h1 ^= c;
    h1 = Math.imul(h1, 0x01000193);
    h2 ^= (c + i) & 0xffff;
    h2 = Math.imul(h2, 0x01000193);
  }
  return `step_${(h1 >>> 0).toString(16).padStart(8, "0")}${(h2 >>> 0).toString(16).padStart(8, "0")}`;
}

function isVisibleEl(el: Element): boolean {
  const view = el.ownerDocument?.defaultView ?? null;
  try {
    return view ? !isHiddenLive(el, view) : !isHiddenStatic(el);
  } catch {
    return true;
  }
}

function normText(s: string | null | undefined, max = 80): string {
  return (s ?? "").replace(/\s+/g, " ").trim().toLowerCase().slice(0, max);
}

function controlLabelOf(el: Element): string {
  const raw = el.getAttribute("aria-label")
    || (el as HTMLInputElement).value
    || el.textContent
    || "";
  return raw.replace(/\s+/g, " ").trim();
}

/**
 * Compute a deterministic, non-PII structural signature of the current wizard step.
 * Never reads or hashes user-entered field values, so filling fields on Step 1 preserves
 * the signature while transitioning to Step 2 changes it.
 */
export function computeStepSignature(doc: Document, href?: string): StepSnapshot {
  const currentHref = href ?? doc.location?.href ?? (typeof location !== "undefined" ? location.href : "");
  let route = currentHref;
  try {
    const u = new URL(currentHref, "https://example.com");
    route = `${u.origin}${u.pathname}${u.search}${u.hash}`;
  } catch {
    // keep raw string
  }

  const portal = detectPortal(doc, currentHref);
  const stepKey = portal.stepInfo
    ? `${portal.id}:${portal.stepInfo.currentStep}/${portal.stepInfo.totalSteps}:${normText(portal.stepInfo.stepName, 60)}`
    : "";

  let heading = "";
  if (typeof doc.querySelectorAll === "function") {
    for (const h of Array.from(doc.querySelectorAll("h1, h2, h3, [role='heading']")).slice(0, 12)) {
      if (!isVisibleEl(h)) continue;
      const t = normText(h.textContent, 80);
      if (t) { heading = t; break; }
    }
  }

  const scan = scanForm(doc);
  const fieldKeys = scan.refs
    .map(r => `${r.info.kind}|${normText(r.info.name, 40)}|${normText(r.info.automationId, 40)}|${normText(r.info.label, 60)}`)
    .sort();

  const controls: string[] = [];
  for (const root of scan.roots) {
    if (typeof root.querySelectorAll !== "function") continue;
    for (const btn of Array.from(root.querySelectorAll("button, input[type='submit'], input[type='button'], [role='button']")).slice(0, 48)) {
      if (!isVisibleEl(btn)) continue;
      const lbl = controlLabelOf(btn);
      if (!lbl) continue;
      if (isFinalSubmit(lbl) || isSafeAdvanceControl(lbl)) {
        controls.push(normText(lbl, 40));
      }
    }
  }
  controls.sort();

  const payload = [
    route,
    stepKey,
    heading,
    fieldKeys.join("\n"),
    controls.join("|"),
  ].join("\u001f");

  return {
    signature: fnv1aHex(payload),
    fieldKeys,
    stepKey,
    heading,
    route,
  };
}

/**
 * Determine whether two step snapshots represent a real SPA wizard step transition rather than
 * a minor in-step conditional field reveal.
 */
export function isStepTransition(prev: StepSnapshot | null, next: StepSnapshot): boolean {
  if (!prev) return false;
  if (prev.signature === next.signature) return false;
  if (prev.route !== next.route) return true;
  if (prev.stepKey && next.stepKey && prev.stepKey !== next.stepKey) return true;
  if (prev.fieldKeys.length === 0 || next.fieldKeys.length === 0) {
    // Only treat empty <-> non-empty as a step change if stepKey or heading changed too.
    return Boolean(prev.heading && next.heading && prev.heading !== next.heading);
  }
  const prevSet = new Set(prev.fieldKeys);
  let overlap = 0;
  for (const k of next.fieldKeys) {
    if (prevSet.has(k)) overlap++;
  }
  const maxLen = Math.max(prev.fieldKeys.length, next.fieldKeys.length);
  const overlapRatio = maxLen > 0 ? overlap / maxLen : 1;
  // If more than half the fields were replaced, it's a new step.
  if (overlapRatio < 0.5) return true;
  // If heading changed and at least 30% of fields changed, it's a new step.
  if (prev.heading && next.heading && prev.heading !== next.heading && overlapRatio < 0.7) return true;
  return false;
}

const AUTH_URL_RE = /(?:^|\/)(?:login|log-in|signin|sign-in|sso|oauth|auth|mfa|two-factor|2fa|verify|captcha)(?:\/|$|\?)/i;
const AUTH_HEADING_RE = /\b(sign in|log in|verify your identity|two-factor|multi-factor|one-time passcode|security check|captcha|are you a robot|human verification)\b/i;

/**
 * Detect whether the current document shows an authentication, MFA, or CAPTCHA wall.
 * Never bypasses auth or verification; triggers an immediate halt checkpoint.
 */
export function detectAuthOrCaptcha(doc: Document, href?: string): boolean {
  const currentHref = href ?? doc.location?.href ?? "";
  try {
    const u = new URL(currentHref, "https://example.com");
    if (AUTH_URL_RE.test(u.pathname)) return true;
  } catch {
    // ignore malformed URL
  }
  if (typeof doc.querySelectorAll !== "function") return false;

  // Visible CAPTCHA widgets or iframes
  const captchaSel = [
    "iframe[src*='recaptcha']",
    "iframe[src*='hcaptcha']",
    "iframe[src*='challenges.cloudflare.com']",
    ".g-recaptcha",
    ".h-captcha",
    "#cf-turnstile",
    "[data-sitekey]",
  ].join(", ");
  for (const el of Array.from(doc.querySelectorAll(captchaSel)).slice(0, 12)) {
    if (isVisibleEl(el)) return true;
  }

  // Visible password or OTP inputs
  const authInputs = Array.from(doc.querySelectorAll("input[type='password'], input[autocomplete='one-time-code'], input[autocomplete='current-password']")).slice(0, 12);
  for (const el of authInputs) {
    if (isVisibleEl(el)) return true;
  }

  // Sign-in / MFA heading when there are few or no non-auth form fields
  const headings = Array.from(doc.querySelectorAll("h1, h2, h3, [role='heading']")).slice(0, 12);
  for (const h of headings) {
    if (!isVisibleEl(h)) continue;
    if (AUTH_HEADING_RE.test(h.textContent ?? "")) return true;
  }
  return false;
}

const VALIDATION_TEXT_RE = /\b(required|invalid|error|please enter|please select|must be|cannot be blank|fix the following|missing)\b/i;

/**
 * Detect visible form validation errors across the document and its shadow/same-origin roots.
 */
export function detectValidationErrors(roots: readonly ParentNode[]): boolean {
  const errorSel = [
    "[role='alert']",
    "[aria-invalid='true']",
    "[data-automation-id='errorBanner']",
    "[data-automation-id*='errorMessage']",
    ".field-error",
    ".error-message",
    ".form-error",
    ".validation-error",
  ].join(", ");

  for (const root of roots) {
    if (typeof root.querySelectorAll !== "function") continue;
    for (const el of Array.from(root.querySelectorAll(errorSel)).slice(0, 40)) {
      if (!isVisibleEl(el)) continue;
      if (el.getAttribute("aria-invalid") === "true") return true;
      const txt = (el.textContent ?? "").replace(/\s+/g, " ").trim();
      if (txt.length > 0 && VALIDATION_TEXT_RE.test(txt)) return true;
    }
  }
  return false;
}

/** Collect visible advance control labels (filtered by isSafeAdvanceControl) across roots. */
export function collectAdvanceLabels(roots: readonly ParentNode[]): string[] {
  const out: string[] = [];
  const seen = new Set<Element>();
  for (const root of roots) {
    if (typeof root.querySelectorAll !== "function") continue;
    for (const el of Array.from(root.querySelectorAll("button, input[type='submit'], input[type='button'], [role='button'], a[role='button']")).slice(0, 80)) {
      if (seen.has(el)) continue;
      seen.add(el);
      if ((el as HTMLButtonElement).disabled || el.getAttribute("aria-disabled") === "true") continue;
      if (!isVisibleEl(el)) continue;
      const lbl = controlLabelOf(el);
      if (lbl && isSafeAdvanceControl(lbl)) out.push(lbl);
    }
  }
  return out;
}

/** Find the exact visible advance control element matching `label` (re-verifying isSafeAdvanceControl). */
export function findAdvanceTarget(roots: readonly ParentNode[], label: string): HTMLElement | null {
  const want = label.replace(/\s+/g, " ").trim();
  if (!isSafeAdvanceControl(want)) return null;
  for (const root of roots) {
    if (typeof root.querySelectorAll !== "function") continue;
    for (const el of Array.from(root.querySelectorAll("button, input[type='submit'], input[type='button'], [role='button'], a[role='button']")).slice(0, 80)) {
      if ((el as HTMLButtonElement).disabled || el.getAttribute("aria-disabled") === "true") continue;
      if (!isVisibleEl(el)) continue;
      const lbl = controlLabelOf(el);
      if (lbl === want && isSafeAdvanceControl(lbl)) return el as HTMLElement;
    }
  }
  return null;
}

