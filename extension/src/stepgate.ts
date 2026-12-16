// Deterministic step-gate for multi-step ATS wizards (content script only; never imported by background or popup).
// Finds visible, enabled non-submit advance controls using PRIMARY_SELECTOR and WORDED_SELECTOR,
// strictly excludes controls matching isFinalSubmit, and detects visible validation errors, MFA, and CAPTCHA gates.
import { isFinalSubmit } from "./applied";
import type { FieldRef } from "./extract";
import type { FormAuditReport } from "./formaudit";
import { visibleText } from "./iframes";
import { computeStepSignature, type FrameStepEvaluation } from "./multistep";
import { PRIMARY_SELECTOR, WORDED_SELECTOR } from "./pageui";
import type { PortalInfo } from "./portal";
import { isHiddenLive, isHiddenStatic } from "./visibility";

export interface AdvanceControl {
  el: HTMLElement;
  label: string;
}

export interface StepGateScan {
  advanceControls: AdvanceControl[];
  hasFinalSubmit: boolean;
}

const MAX_SCAN_NODES = 400;
const MAX_ANCESTOR_DEPTH = 64;

/**
 * Match deterministic non-submit advance button labels: Next, Continue, Save and Continue, Save & Continue,
 * Save / Continue, Save and Next, Next Step, Proceed. Strictly excludes isFinalSubmit and non-advancing controls.
 */
export function isAdvanceLabel(raw: string): boolean {
  const t = raw.replace(/\s+/g, " ").trim();
  if (!t || t.length > 48) return false;
  if (isFinalSubmit(t)) return false;
  if (/\b(submit|back|previous|prev|cancel|close|skip|sign\s*in|log\s*in|withdraw|delete|remove)\b/i.test(t)) {
    return false;
  }
  return /^(?:next(?:\s+step|\s+page)?|continue(?:\s+to\s+next(?:\s+step)?)?|save\s*(?:and|&|\/)\s*(?:continue|next)|proceed(?:\s+to\s+next(?:\s+step)?)?)$/i.test(t);
}

function controlLabel(el: Element): string {
  const aria = el.getAttribute("aria-label");
  if (aria && aria.trim()) return aria.replace(/\s+/g, " ").trim().slice(0, 80);
  const val = (el as HTMLInputElement).value;
  if (el.tagName === "INPUT" && typeof val === "string" && val.trim()) return val.replace(/\s+/g, " ").trim().slice(0, 80);
  const txt = visibleText(el as { innerText?: unknown; textContent?: unknown });
  return txt.replace(/\s+/g, " ").trim().slice(0, 80);
}

function nextAncestor(el: Element): Element | null {
  if (el.parentElement) return el.parentElement;
  const p = el.parentNode as { nodeType?: number; host?: Element } | null | undefined;
  return p && p.nodeType === 11 && p.host ? p.host : null;
}

function isInVaniUi(el: Element): boolean {
  if (typeof el.closest === "function" && el.closest("[data-vani-ui]")) return true;
  let cur: Element | null = el;
  let depth = 0;
  while (cur && depth < MAX_ANCESTOR_DEPTH) {
    if (cur.hasAttribute?.("data-vani-ui")) return true;
    cur = nextAncestor(cur);
    depth++;
  }
  return false;
}

function isVisibleElement(el: Element): boolean {
  const view = el.ownerDocument?.defaultView ?? null;
  let cur: Element | null = el;
  let depth = 0;
  while (cur && depth < MAX_ANCESTOR_DEPTH) {
    if (view ? isHiddenLive(cur, view) : isHiddenStatic(cur)) return false;
    cur = nextAncestor(cur);
    depth++;
  }
  if (typeof el.getBoundingClientRect === "function") {
    const r = el.getBoundingClientRect();
    // In real browsers (where layout has non-zero rects elsewhere or width/height are set), reject 0x0 controls
    // only when CSS explicitly collapsed them or a view has layout dimensions.
    if (view && typeof view.innerWidth === "number" && view.innerWidth > 0 && r.width === 0 && r.height === 0) {
      const style = typeof view.getComputedStyle === "function" ? view.getComputedStyle(el) : null;
      if (style && (style.display === "none" || style.visibility === "hidden" || style.opacity === "0")) return false;
    }
  }
  return true;
}

function isEnabledControl(el: Element): boolean {
  if ((el as HTMLButtonElement).disabled === true) return false;
  if (typeof el.hasAttribute === "function" && el.hasAttribute("disabled")) return false;
  if (typeof el.getAttribute === "function") {
    if (el.getAttribute("disabled") !== null) return false;
    if (el.getAttribute("aria-disabled") === "true") return false;
  }
  return true;
}

/**
 * Scan the document for visible, enabled advance controls using PRIMARY_SELECTOR and WORDED_SELECTOR.
 * Also reports whether any visible, enabled final Submit control exists on the page.
 */
export function scanAdvanceControls(doc: Document): StepGateScan {
  const seen = new Set<Element>();
  const candidates: Element[] = [];
  const collect = (sel: string): void => {
    let list: ArrayLike<Element>;
    try { list = doc.querySelectorAll(sel); } catch { return; }
    for (let i = 0; i < list.length && candidates.length < MAX_SCAN_NODES; i++) {
      const el = list[i]!;
      if (!seen.has(el)) {
        seen.add(el);
        candidates.push(el);
      }
    }
  };
  collect(PRIMARY_SELECTOR);
  collect(WORDED_SELECTOR);

  const advanceControls: AdvanceControl[] = [];
  let hasFinalSubmit = false;

  for (const el of candidates) {
    if (isInVaniUi(el)) continue;
    if (!isVisibleElement(el) || !isEnabledControl(el)) continue;
    const label = controlLabel(el);
    if (!label) continue;
    if (isFinalSubmit(label)) {
      hasFinalSubmit = true;
      continue;
    }
    if (isAdvanceLabel(label)) {
      advanceControls.push({ el: el as HTMLElement, label });
    }
  }

  return { advanceControls, hasFinalSubmit };
}

/** True when the page exposes exactly one deterministic non-submit advance control and no final Submit button. */
export function hasDeterministicAdvanceControl(doc: Document): boolean {
  const scan = scanAdvanceControls(doc);
  return !scan.hasFinalSubmit && scan.advanceControls.length === 1;
}

const VALIDATION_ERROR_SEL = [
  '[role="alert"]',
  '[aria-live="assertive"]',
  '[data-automation-id*="error" i]',
  '[data-automation-id*="validation" i]',
  ".error-message",
  ".field-error",
  ".validation-error",
  ".form-error",
  '[class*="errorMessage" i]',
  '[class*="error-banner" i]',
].join(", ");

const ERROR_TEXT_RE = /\b(error|required|invalid|must\s+be|please\s+(?:enter|select|provide|complete|fix|correct)|cannot\s+be\s+blank|missing|failed|incomplete)\b/i;

/** Detect visible validation error messages or alert banners on the current page. */
export function detectVisibleValidationError(doc: Document): string | null {
  let nodes: ArrayLike<Element>;
  try { nodes = doc.querySelectorAll(VALIDATION_ERROR_SEL); } catch { return null; }
  const limit = Math.min(nodes.length, 64);
  for (let i = 0; i < limit; i++) {
    const el = nodes[i]!;
    if (isInVaniUi(el)) continue;
    if (!isVisibleElement(el)) continue;
    const text = visibleText(el as { innerText?: unknown; textContent?: unknown }).replace(/\s+/g, " ").trim();
    if (!text) continue;
    const role = el.getAttribute("role");
    const autoId = el.getAttribute("data-automation-id") ?? "";
    if (role === "alert" || /error|validation/i.test(autoId) || ERROR_TEXT_RE.test(text)) {
      return text.slice(0, 140);
    }
  }
  return null;
}

const CAPTCHA_SEL = [
  'iframe[src*="recaptcha" i]',
  'iframe[src*="hcaptcha" i]',
  'iframe[src*="turnstile" i]',
  'iframe[title*="captcha" i]',
  ".g-recaptcha",
  ".h-captcha",
  ".cf-turnstile",
  "[data-sitekey]",
  '[id*="captcha" i]',
  '[class*="captcha" i]',
].join(", ");

const MFA_INPUT_SEL = [
  'input[autocomplete="one-time-code"]',
  'input[name*="otp" i]',
  'input[name*="mfa" i]',
  'input[name*="2fa" i]',
  'input[name*="totp" i]',
  'input[name*="verification" i][name*="code" i]',
  'input[id*="otp" i]',
  'input[id*="mfa" i]',
  'input[id*="2fa" i]',
].join(", ");

const MFA_TEXT_RE = /\b(two[- ]factor|2fa|multi[- ]factor|mfa|one[- ]time\s+(?:passcode|password|code)|verification\s+code|authenticator\s+app|enter\s+the\s+(?:\d+[- ]digit\s+)?code|security\s+code)\b/i;

/** Detect visible CAPTCHA challenges or MFA / verification code prompts. */
export function detectAuthOrChallengeGate(doc: Document): "mfa" | "captcha" | null {
  try {
    const captchas = doc.querySelectorAll(CAPTCHA_SEL);
    for (let i = 0; i < Math.min(captchas.length, 32); i++) {
      const el = captchas[i]!;
      if (isInVaniUi(el)) continue;
      if (isVisibleElement(el)) return "captcha";
    }
  } catch { /* ignore selector error */ }

  try {
    const mfaInputs = doc.querySelectorAll(MFA_INPUT_SEL);
    for (let i = 0; i < Math.min(mfaInputs.length, 16); i++) {
      const el = mfaInputs[i]!;
      if (isInVaniUi(el)) continue;
      if (isVisibleElement(el)) return "mfa";
    }
  } catch { /* ignore selector error */ }

  try {
    const headings = doc.querySelectorAll("h1, h2, h3, legend, [role='heading'], label");
    for (let i = 0; i < Math.min(headings.length, 48); i++) {
      const el = headings[i]!;
      if (isInVaniUi(el)) continue;
      if (!isVisibleElement(el)) continue;
      const text = visibleText(el as { innerText?: unknown; textContent?: unknown }).replace(/\s+/g, " ").trim();
      if (text && text.length <= 160 && MFA_TEXT_RE.test(text)) return "mfa";
    }
  } catch { /* ignore selector error */ }

  return null;
}

/** Deterministic compact fingerprint of scanned form fields for SPA step-change detection. */
export function buildFieldDigest(refs: readonly FieldRef[]): string {
  const parts: string[] = [String(refs.length)];
  const limit = Math.min(refs.length, 40);
  for (let i = 0; i < limit; i++) {
    const info = refs[i]!.info;
    const key = (info.automationId || info.name || info.label).replace(/\s+/g, " ").trim().slice(0, 32);
    parts.push(`${info.kind}:${key}`);
  }
  return parts.join(";").slice(0, 512);
}

/** Evaluate readiness and step signature for the current document. */
export function evaluatePageStep(
  doc: Document,
  refs: readonly FieldRef[],
  audit: FormAuditReport,
  href: string,
  stepInfo?: PortalInfo["stepInfo"],
): Omit<FrameStepEvaluation, "frameId"> {
  const controls = scanAdvanceControls(doc);
  const validationError = detectVisibleValidationError(doc);
  const authGate = detectAuthOrChallengeGate(doc);
  const fieldDigest = buildFieldDigest(refs);
  const stepSignature = computeStepSignature({
    url: href,
    currentStep: stepInfo?.currentStep,
    totalSteps: stepInfo?.totalSteps,
    stepName: stepInfo?.stepName,
    fieldDigest,
  });
  return {
    missedCount: audit.missedCount,
    fileMissing: audit.fileMissing,
    validationError,
    authGate,
    hasFinalSubmit: controls.hasFinalSubmit,
    advanceCount: controls.advanceControls.length,
    ...(controls.advanceControls.length === 1 ? { advanceLabel: controls.advanceControls[0]!.label } : {}),
    stepSignature,
    hasFields: refs.length > 0,
  };
}
