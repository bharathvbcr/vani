// Deterministic fail-closed gate detector for CAPTCHA, MFA, and ATS sign-in walls.
// Scans the main document and accessible same-origin iframes via iframes.ts.
// Pure ASCII; never reads or emits field values, usernames, passwords, or personal data.
import { collectSameOriginDocuments, collectSubmitControls, visibleText } from "./iframes";
import { isHiddenLive, isHiddenStatic } from "./visibility";

export type GateBlocker = "captcha" | "mfa" | "signin";

export interface GateDetection {
  blocker: GateBlocker;
  /** Static redacted explanation safe for UI; never includes page text or user values. */
  detail: string;
}

const CAPTCHA_IFRAME_SRC_RE = /(?:^https?:\/\/[^/]*(?:google\.com|recaptcha\.net|gstatic\.com)\/recaptcha\b|^https?:\/\/[^/]*hcaptcha\.com\b|^https?:\/\/challenges\.cloudflare\.com\/(?:turnstile|cdn-cgi\/challenge-platform)\b)/i;
const CAPTCHA_IFRAME_TITLE_RE = /\b(recaptcha|hcaptcha|cloudflare\s+turnstile|captcha\s+challenge|widget\s+containing\s+checkbox\s+for\s+hcaptcha)\b/i;
const CAPTCHA_WIDGET_SEL = [
  ".g-recaptcha",
  ".h-captcha",
  ".cf-turnstile",
  "textarea[name='g-recaptcha-response']",
  "textarea[name='h-captcha-response']",
  "input[name='cf-turnstile-response']",
  "[data-sitekey][class*='captcha' i]",
  "[data-sitekey][class*='turnstile' i]",
].join(", ");

const MFA_TEXT_RE = /\b(one[\s-]?time[\s-]?(?:code|passcode|password)|verification\s+code|security\s+code|authenticator\s+code|2fa|two[\s-]?factor|multi[\s-]?factor|mfa\s+code|otp\s+code|enter\s+(?:the\s+)?(?:\d[\s-]?digit\s+)?(?:verification|security|one[\s-]?time)\s+code)\b/i;
const MFA_NON_CODE_RE = /\b(postal|zip|area|country|referral|promo|coupon|discount|job|requisition|source|access)\s+code\b/i;
const SIGNIN_ACTION_RE = /\b(sign\s*in|log\s*in|login|signin)\b/i;
const SIGNIN_HEADING_RE = /\b(sign\s*in|log\s*in|member\s+login|candidate\s+login|account\s+login|returning\s+(?:applicant|user|candidate))\b/i;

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
  const inp = el as HTMLInputElement;
  const parts: string[] = [];
  const aria = el.getAttribute("aria-label");
  if (aria) parts.push(aria);
  const title = el.getAttribute("title");
  if (title) parts.push(title);
  if (el.tagName === "INPUT") {
    if (inp.value) parts.push(inp.value);
  } else {
    const txt = visibleText(el as HTMLElement);
    if (txt) parts.push(txt);
  }
  return parts.join(" ").replace(/\s+/g, " ").trim();
}

function inputContextText(doc: Document, input: Element): string {
  const parts: string[] = [];
  for (const attr of ["aria-label", "placeholder", "name", "id", "data-automation-id", "data-testid", "title"]) {
    const v = input.getAttribute(attr);
    if (v) parts.push(v.replace(/[_\-]+/g, " "));
  }
  const id = input.getAttribute("id");
  if (id && typeof doc.querySelector === "function") {
    try {
      const escaped = id.replace(/["\\]/g, "\\$&");
      const lbl = doc.querySelector(`label[for="${escaped}"]`);
      if (lbl) parts.push(visibleText(lbl as HTMLElement));
    } catch { /* ignore invalid selector */ }
  }
  if (typeof input.closest === "function") {
    const wrapLabel = input.closest("label");
    if (wrapLabel) parts.push(visibleText(wrapLabel as HTMLElement));
  }
  return parts.join(" ").replace(/\s+/g, " ").trim();
}

function hasCaptchaInDoc(doc: Document): boolean {
  const view = doc.defaultView ?? null;
  if (typeof doc.querySelectorAll !== "function") return false;

  const iframes = doc.querySelectorAll("iframe");
  for (let i = 0; i < iframes.length; i++) {
    const frame = iframes[i]!;
    if (isElementHidden(frame, view)) continue;
    const src = frame.getAttribute("src") ?? "";
    const title = frame.getAttribute("title") ?? "";
    if (CAPTCHA_IFRAME_SRC_RE.test(src) || CAPTCHA_IFRAME_TITLE_RE.test(title)) {
      return true;
    }
  }

  const widgets = doc.querySelectorAll(CAPTCHA_WIDGET_SEL);
  for (let i = 0; i < widgets.length; i++) {
    const w = widgets[i]!;
    const tag = w.tagName.toUpperCase();
    // Standard CAPTCHA response fields (g-recaptcha-response / h-captcha-response / cf-turnstile-response)
    // are intentionally hidden by the widget itself when active on the page.
    if (tag === "TEXTAREA" || tag === "INPUT") {
      return true;
    }
    if (!isElementHidden(w, view)) {
      return true;
    }
  }
  return false;
}

function hasMfaInDoc(doc: Document): boolean {
  const view = doc.defaultView ?? null;
  if (typeof doc.querySelectorAll !== "function") return false;

  const inputs = doc.querySelectorAll("input");
  for (let i = 0; i < inputs.length; i++) {
    const el = inputs[i] as HTMLInputElement;
    if (el.disabled || isElementHidden(el, view)) continue;
    const type = (el.getAttribute("type") ?? el.type ?? "text").toLowerCase();
    if (type === "hidden" || type === "submit" || type === "button" || type === "checkbox" || type === "radio" || type === "file") {
      continue;
    }
    const ac = (el.getAttribute("autocomplete") ?? "").toLowerCase();
    if (/\bone-time-code\b/.test(ac)) return true;

    const ctx = inputContextText(doc, el);
    if (ctx && MFA_TEXT_RE.test(ctx) && !MFA_NON_CODE_RE.test(ctx)) {
      return true;
    }
  }

  // Verification / 2FA dialog with visible text inputs
  const dialogs = doc.querySelectorAll("dialog[open], [role='dialog'], [aria-modal='true']");
  for (let i = 0; i < dialogs.length; i++) {
    const dlg = dialogs[i]!;
    if (isElementHidden(dlg, view)) continue;
    const text = visibleText(dlg as HTMLElement);
    if (!MFA_TEXT_RE.test(text)) continue;
    const dlgInputs = dlg.querySelectorAll("input");
    for (let j = 0; j < dlgInputs.length; j++) {
      const inp = dlgInputs[j] as HTMLInputElement;
      const type = (inp.getAttribute("type") ?? inp.type ?? "text").toLowerCase();
      if (type !== "hidden" && !inp.disabled && !isElementHidden(inp, view)) return true;
    }
  }
  return false;
}

function visiblePasswordInputs(doc: Document): HTMLInputElement[] {
  const view = doc.defaultView ?? null;
  if (typeof doc.querySelectorAll !== "function") return [];
  const out: HTMLInputElement[] = [];
  const list = doc.querySelectorAll("input[type='password']");
  for (let i = 0; i < list.length; i++) {
    const el = list[i] as HTMLInputElement;
    if (!el.disabled && !el.readOnly && !isElementHidden(el, view)) {
      out.push(el);
    }
  }
  return out;
}

function hasSignInInDoc(doc: Document): boolean {
  const view = doc.defaultView ?? null;
  const passwords = visiblePasswordInputs(doc);
  if (passwords.length === 0) return false;

  const controls = collectSubmitControls([doc]);
  for (const ctl of controls) {
    if (isElementHidden(ctl, view)) continue;
    const label = controlLabelText(ctl);
    if (SIGNIN_ACTION_RE.test(label)) return true;
  }

  for (const pw of passwords) {
    const form = typeof pw.closest === "function" ? pw.closest("form") : null;
    if (!form) continue;
    const action = form.getAttribute("action") ?? "";
    if (/\/(login|signin|sign-in|log-in|auth|session)\b/i.test(action)) return true;
    const heading = form.querySelector?.("h1, h2, h3, legend");
    if (heading && SIGNIN_HEADING_RE.test(visibleText(heading as HTMLElement))) return true;
  }
  return false;
}

/**
 * Scan `doc` (plus accessible same-origin iframes via `iframes.ts`) for a blocking gate.
 * Priority: CAPTCHA > MFA > Sign-in wall.
 */
export function detectGate(doc: Document, roots: readonly ParentNode[] = []): GateDetection | null {
  const docs = collectSameOriginDocuments(doc, roots);
  for (const d of docs) {
    if (hasCaptchaInDoc(d)) {
      return {
        blocker: "captcha",
        detail: "CAPTCHA challenge detected. Complete it manually before continuing.",
      };
    }
  }
  for (const d of docs) {
    if (hasMfaInDoc(d)) {
      return {
        blocker: "mfa",
        detail: "Multi-factor verification detected. Complete it manually before continuing.",
      };
    }
  }
  for (const d of docs) {
    if (hasSignInInDoc(d)) {
      return {
        blocker: "signin",
        detail: "Sign-in wall detected. Sign in manually or use Mac Keychain.",
      };
    }
  }
  return null;
}

export interface SignInInputs {
  username: HTMLInputElement | null;
  password: HTMLInputElement;
  origin: string;
}

function docOrigin(doc: Document): string | null {
  try {
    const o = doc.location?.origin ?? doc.defaultView?.location?.origin ?? "";
    if (!o || o === "null") return null;
    const u = new URL(o);
    return u.protocol === "http:" || u.protocol === "https:" ? u.origin : null;
  } catch {
    return null;
  }
}

/**
 * Locate verified top-level or same-origin sign-in inputs whose document origin matches `expectedOrigin`
 * byte-for-byte. Returns null if no matching same-origin sign-in password input is visible.
 */
export function findSignInInputs(doc: Document, expectedOrigin: string, roots: readonly ParentNode[] = []): SignInInputs | null {
  if (!expectedOrigin || expectedOrigin === "null") return null;
  const docs = collectSameOriginDocuments(doc, roots);
  for (const d of docs) {
    const origin = docOrigin(d);
    if (origin !== expectedOrigin) continue;
    const passwords = visiblePasswordInputs(d);
    if (passwords.length === 0) continue;
    const password = passwords[0]!;
    const view = d.defaultView ?? null;
    const scope: ParentNode = (typeof password.closest === "function" ? password.closest("form") : null) ?? d;
    let username: HTMLInputElement | null = null;
    if (typeof scope.querySelectorAll === "function") {
      const candidates = scope.querySelectorAll("input[type='email'], input[type='text'], input:not([type])");
      for (let i = 0; i < candidates.length; i++) {
        const inp = candidates[i] as HTMLInputElement;
        if (inp === password || inp.disabled || inp.readOnly || isElementHidden(inp, view)) continue;
        const ac = (inp.getAttribute("autocomplete") ?? "").toLowerCase();
        const type = (inp.getAttribute("type") ?? inp.type ?? "text").toLowerCase();
        const ctx = inputContextText(d, inp).toLowerCase();
        if (
          type === "email"
          || /\b(username|email)\b/.test(ac)
          || /\b(email|e-mail|username|user\s*name|user\s*id|login|account)\b/.test(ctx)
        ) {
          username = inp;
          break;
        }
      }
    }
    return { username, password, origin };
  }
  return null;
}
