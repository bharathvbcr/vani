// Deterministic DOM and iframe gate detector for CAPTCHA widgets, MFA prompts,
// and ATS sign-in walls. Scans the main document and accessible visible
// same-origin iframes via iframes.ts, and inspects cross-origin iframe
// elements by their attributes without touching field values or personal data.
import { collectSameOriginDocuments, SUBMIT_CONTROL_SELECTOR, visibleText } from "./iframes";
import { isHiddenLive, isHiddenStatic } from "./visibility";

export type GateBlocker = "captcha" | "mfa" | "signin";

export interface GateDetection {
  /** Highest-priority active blocker (captcha > mfa > signin), or null when none is active. */
  blocker: GateBlocker | null;
  /** All detected blockers in deterministic priority order. */
  blockers: GateBlocker[];
}

const CAPTCHA_IFRAME_SRC_RE = /(?:google\.com\/recaptcha|recaptcha\.net\/recaptcha|gstatic\.com\/recaptcha|hcaptcha\.com|assets\.hcaptcha\.com|challenges\.cloudflare\.com\/(?:turnstile|cdn-cgi\/challenge-platform))/i;
const CAPTCHA_IFRAME_META_RE = /\b(?:recaptcha|hcaptcha|turnstile|human verification|captcha challenge)\b/i;
const CAPTCHA_CONTAINER_SEL = [
  ".g-recaptcha",
  "#g-recaptcha",
  ".h-captcha",
  ".cf-turnstile",
  "[data-hcaptcha-widget-id]",
  "[data-turnstile-widget-id]",
  "[data-captcha]",
  "[data-captcha-provider]",
].join(", ");
const CAPTCHA_SITEKEY_NAME_RE = /recaptcha|hcaptcha|turnstile|captcha/i;

const MFA_TEXT_RE = /\b(?:one[- ]?time[- ]?(?:code|passcode|password)|otp|2fa|mfa|verification code|authenticator code|security code|two[- ]?factor|sms code|passcode)\b/i;
const MFA_DIALOG_TEXT_RE = /\b(?:two[- ]?factor|multi[- ]?factor|verification code|one[- ]?time (?:code|passcode|password)|authenticator app|enter the (?:\d+-digit )?code|verify your identity)\b/i;
const MFA_EXCLUDED_RE = /\b(?:zip|postal|area|country|promo|coupon|referral|company|job|requisition)\s*code\b/i;

const SIGNIN_ACTION_RE = /\b(?:sign[\s-]?in|log[\s-]?in|login|authenticate)\b/i;
const SIGNIN_HEADING_RE = /\b(?:sign[\s-]?in|log[\s-]?in|candidate login|applicant login|returning applicant|existing account)\b/i;
const REGISTER_ONLY_RE = /\b(?:create account|sign[\s-]?up|register)\b/i;

const MAX_SCAN_ELEMENTS = 400;

function isElementHidden(el: Element, view: Window | null): boolean {
  let cur: Element | null | undefined = el;
  let depth = 0;
  while (cur && depth < 32) {
    if (isHiddenStatic(cur) || isHiddenLive(cur, view)) return true;
    cur = cur.parentElement;
    depth++;
  }
  return false;
}

function controlLabelText(el: Element): string {
  const parts: string[] = [];
  const aria = el.getAttribute("aria-label");
  if (aria) parts.push(aria);
  const title = el.getAttribute("title");
  if (title) parts.push(title);
  if (el.localName === "input") {
    const val = (el as HTMLInputElement).value || el.getAttribute("value");
    if (val) parts.push(val);
  }
  const txt = visibleText(el as { innerText?: unknown; textContent?: unknown });
  if (txt) parts.push(txt);
  return parts.join(" ").replace(/\s+/g, " ").trim();
}

function inputMetaText(el: Element, doc: Document): string {
  const parts: string[] = [];
  for (const attr of ["name", "id", "placeholder", "aria-label", "data-automation-id", "data-testid", "title"]) {
    const v = el.getAttribute(attr);
    if (v) parts.push(v.replace(/[_\-[\]]+/g, " "));
  }
  const id = el.getAttribute("id");
  if (id) {
    try {
      const labels = doc.querySelectorAll("label[for]");
      for (const lbl of Array.from(labels)) {
        if (lbl.getAttribute("for") === id) {
          parts.push(visibleText(lbl as { innerText?: unknown; textContent?: unknown }));
        }
      }
    } catch { /* ignore */ }
  }
  let parent: Element | null = el.parentElement;
  let depth = 0;
  while (parent && depth < 4) {
    if (parent.localName === "label") {
      parts.push(visibleText(parent as { innerText?: unknown; textContent?: unknown }));
      break;
    }
    parent = parent.parentElement;
    depth++;
  }
  return parts.join(" ").replace(/\s+/g, " ").trim();
}

function hasCaptchaInDoc(doc: Document, view: Window | null): boolean {
  // 1. Cross-origin or same-origin CAPTCHA iframes
  let frames: Element[] = [];
  try {
    frames = Array.from(doc.querySelectorAll("iframe, frame")).slice(0, MAX_SCAN_ELEMENTS);
  } catch { /* ignore */ }
  for (const frame of frames) {
    if (isElementHidden(frame, view)) continue;
    const src = (frame.getAttribute("src") ?? "").trim();
    const title = (frame.getAttribute("title") ?? "").trim();
    const name = (frame.getAttribute("name") ?? "").trim();
    const id = (frame.getAttribute("id") ?? "").trim();
    const cls = (frame.getAttribute("class") ?? "").trim();
    if (src && CAPTCHA_IFRAME_SRC_RE.test(src)) return true;
    const meta = `${title} ${name} ${id} ${cls}`;
    if (CAPTCHA_IFRAME_META_RE.test(meta)) return true;
  }

  // 2. Visible CAPTCHA widget containers
  let containers: Element[] = [];
  try {
    containers = Array.from(doc.querySelectorAll(CAPTCHA_CONTAINER_SEL)).slice(0, MAX_SCAN_ELEMENTS);
  } catch { /* ignore */ }
  for (const c of containers) {
    if (!isElementHidden(c, view)) return true;
  }

  // 3. Elements with data-sitekey whose class/id/name indicates a CAPTCHA provider
  let sitekeys: Element[] = [];
  try {
    sitekeys = Array.from(doc.querySelectorAll("[data-sitekey]")).slice(0, MAX_SCAN_ELEMENTS);
  } catch { /* ignore */ }
  for (const el of sitekeys) {
    if (isElementHidden(el, view)) continue;
    const meta = `${el.getAttribute("class") ?? ""} ${el.getAttribute("id") ?? ""} ${el.getAttribute("data-provider") ?? ""}`;
    if (CAPTCHA_SITEKEY_NAME_RE.test(meta)) return true;
  }

  return false;
}

function hasMfaInDoc(doc: Document, view: Window | null): boolean {
  let inputs: Element[] = [];
  try {
    inputs = Array.from(doc.querySelectorAll("input")).slice(0, MAX_SCAN_ELEMENTS);
  } catch { /* ignore */ }

  for (const el of inputs) {
    const inp = el as HTMLInputElement;
    const type = (inp.type || el.getAttribute("type") || "text").toLowerCase();
    if (type === "hidden" || type === "submit" || type === "button" || type === "checkbox" || type === "radio" || type === "file") {
      continue;
    }
    if (inp.disabled === true || el.getAttribute("aria-disabled") === "true") continue;
    if (isElementHidden(el, view)) continue;

    const ac = (el.getAttribute("autocomplete") ?? "").toLowerCase();
    if (/\bone-time-code\b/.test(ac)) return true;

    const meta = inputMetaText(el, doc);
    if (meta && MFA_TEXT_RE.test(meta) && !MFA_EXCLUDED_RE.test(meta)) {
      return true;
    }
  }

  // Verification dialogs containing visible inputs
  let dialogs: Element[] = [];
  try {
    dialogs = Array.from(doc.querySelectorAll("[role='dialog'], [aria-modal='true'], dialog[open]")).slice(0, 32);
  } catch { /* ignore */ }
  for (const dlg of dialogs) {
    if (isElementHidden(dlg, view)) continue;
    const text = visibleText(dlg as { innerText?: unknown; textContent?: unknown }).slice(0, 2000);
    if (!MFA_DIALOG_TEXT_RE.test(text)) continue;
    const dlgInputs = Array.from(dlg.querySelectorAll("input")).filter(el => {
      const t = ((el as HTMLInputElement).type || el.getAttribute("type") || "text").toLowerCase();
      return t !== "hidden" && t !== "submit" && t !== "button" && !isElementHidden(el, view);
    });
    if (dlgInputs.length > 0) return true;
  }

  return false;
}

function hasSignInInDoc(doc: Document, view: Window | null): boolean {
  let pwInputs: Element[] = [];
  try {
    pwInputs = Array.from(doc.querySelectorAll("input[type='password']")).slice(0, 64);
  } catch { /* ignore */ }

  const visiblePasswords = pwInputs.filter(el => {
    const inp = el as HTMLInputElement;
    if (inp.disabled === true || el.getAttribute("aria-disabled") === "true") return false;
    return !isElementHidden(el, view);
  });
  if (visiblePasswords.length === 0) return false;

  // Check if a visible login/sign-in action control is paired with the visible password field.
  let controls: Element[] = [];
  try {
    controls = Array.from(doc.querySelectorAll(`${SUBMIT_CONTROL_SELECTOR}, a[role='button']`)).slice(0, MAX_SCAN_ELEMENTS);
  } catch { /* ignore */ }

  for (const ctrl of controls) {
    if (isElementHidden(ctrl, view)) continue;
    if ((ctrl as HTMLButtonElement).disabled === true || ctrl.getAttribute("aria-disabled") === "true") continue;
    const text = controlLabelText(ctrl);
    if (SIGNIN_ACTION_RE.test(text)) return true;
  }

  // Fallback: a <form> enclosing a visible password input with a submit button and a sign-in heading/action.
  for (const pw of visiblePasswords) {
    const form = pw.closest?.("form");
    if (!form) continue;
    const hasSubmit = Array.from(form.querySelectorAll(SUBMIT_CONTROL_SELECTOR)).some(ctrl => !isElementHidden(ctrl, view));
    if (!hasSubmit) continue;
    const formMeta = `${form.getAttribute("action") ?? ""} ${form.getAttribute("id") ?? ""} ${form.getAttribute("name") ?? ""} ${form.getAttribute("class") ?? ""}`;
    const headingText = Array.from(form.querySelectorAll("h1, h2, h3, legend"))
      .map(h => visibleText(h as { innerText?: unknown; textContent?: unknown }))
      .join(" ");
    const combined = `${formMeta} ${headingText}`;
    if (SIGNIN_HEADING_RE.test(combined) && !REGISTER_ONLY_RE.test(headingText)) return true;
  }

  return false;
}

/**
 * Scan the main document and accessible visible same-origin iframes (plus cross-origin
 * iframe elements by attributes) for CAPTCHA, MFA, and sign-in wall blockers.
 */
export function detectGate(doc: Document, roots: readonly ParentNode[] = []): GateDetection {
  const docs = collectSameOriginDocuments(doc, roots);
  let captcha = false;
  let mfa = false;
  let signin = false;

  for (const d of docs) {
    const view = d.defaultView ?? doc.defaultView ?? null;
    if (!captcha && hasCaptchaInDoc(d, view)) captcha = true;
    if (!mfa && hasMfaInDoc(d, view)) mfa = true;
    if (!signin && hasSignInInDoc(d, view)) signin = true;
    if (captcha && mfa && signin) break;
  }

  const blockers: GateBlocker[] = [];
  if (captcha) blockers.push("captcha");
  if (mfa) blockers.push("mfa");
  if (signin) blockers.push("signin");

  return {
    blocker: blockers[0] ?? null,
    blockers,
  };
}
