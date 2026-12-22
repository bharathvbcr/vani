// Dedicated login-form detector and sign-in field writer.
// Isolated from general form scanning (extract.ts), matching (match.ts), and Bank storage (bank.ts).
// Identifies visible 1-field or 2-field sign-in forms while excluding new-password, registration,
// OTP/MFA, CAPTCHA, and search forms. Never clicks any submit/sign-in button.
import { setText, setTextAsTyped } from "./fill";

export interface LoginFormMatch {
  emailInput: HTMLInputElement | null;
  passwordInput: HTMLInputElement | null;
  fieldCount: 1 | 2;
}

const EXCLUDE_PASSWORD_AC = /\bnew-password\b/i;
const EXCLUDE_OTP_RE = /\b(one[\s-]?time|otp|passcode|verification[\s_-]?code|security[\s_-]?code|2fa|mfa|totp|authenticator|auth[\s_-]?code)\b/i;
const EXCLUDE_CAPTCHA_RE = /\b(captcha|recaptcha|hcaptcha|turnstile)\b/i;
const EXCLUDE_REGISTER_RE = /\b(create[\s_-]?account|sign[\s_-]?up|register|registration|confirm[\s_-]?password|re[\s-]?enter[\s_-]?password|repeat[\s_-]?password|verify[\s_-]?password|new[\s_-]?password|reset[\s_-]?password|change[\s_-]?password|forgot[\s_-]?password)\b/i;
const EMAIL_OR_USER_RE = /\b(e[\s-]?mail|user[\s_-]?name|user[\s_-]?id|login|sign[\s_-]?in|account)\b/i;
const SIGNIN_CONTEXT_RE = /\b(sign[\s_-]?in|log[\s_-]?in|login|signin)\b/i;
const SEARCH_RE = /\b(search|keyword|query|filter|find[\s_-]?jobs?)\b/i;
const SKIP_INPUT_TYPES = new Set(["hidden", "submit", "button", "reset", "checkbox", "radio", "file", "image", "range", "color", "date", "time", "datetime-local", "month", "week", "search"]);

function isVisibleInput(el: HTMLInputElement): boolean {
  if (el.disabled || el.readOnly) return false;
  if (el.hidden || el.getAttribute("aria-hidden") === "true") return false;
  if (el.closest("[hidden], [aria-hidden='true'], [data-vani-ui]")) return false;
  const win = el.ownerDocument.defaultView;
  if (win && typeof win.getComputedStyle === "function") {
    const cs = win.getComputedStyle(el);
    if (cs.display === "none" || cs.visibility === "hidden" || cs.opacity === "0") return false;
  }
  const style = el.getAttribute("style") ?? "";
  if (/display\s*:\s*none|visibility\s*:\s*hidden/i.test(style)) return false;
  return true;
}

function labelTextOf(el: HTMLInputElement): string {
  const parts: string[] = [];
  const aria = el.getAttribute("aria-label");
  if (aria) parts.push(aria);
  const labelledBy = el.getAttribute("aria-labelledby");
  if (labelledBy) {
    for (const id of labelledBy.trim().split(/\s+/)) {
      const ref = el.ownerDocument.getElementById(id);
      if (ref?.textContent) parts.push(ref.textContent);
    }
  }
  if (el.id) {
    const lbl = el.ownerDocument.querySelector(`label[for="${typeof CSS !== "undefined" && CSS.escape ? CSS.escape(el.id) : el.id.replace(/"/g, '\\"')}"]`);
    if (lbl?.textContent) parts.push(lbl.textContent);
  }
  const parentLabel = el.closest("label");
  if (parentLabel?.textContent) parts.push(parentLabel.textContent);
  const ph = el.getAttribute("placeholder");
  if (ph) parts.push(ph);
  const name = el.getAttribute("name");
  if (name) parts.push(name);
  const id = el.getAttribute("id");
  if (id) parts.push(id);
  const auto = el.getAttribute("data-automation-id");
  if (auto) parts.push(auto);
  return parts.join(" ").replace(/\s+/g, " ").trim();
}

function containerContextText(scope: ParentNode): string {
  const parts: string[] = [];
  const nodes = scope.querySelectorAll("h1, h2, h3, legend, button, input[type='submit'], [role='heading']");
  for (let i = 0; i < Math.min(nodes.length, 20); i++) {
    const n = nodes[i] as HTMLElement;
    if (n.closest("[data-vani-ui]")) continue;
    const t = n.tagName === "INPUT" ? (n as HTMLInputElement).value : (n.textContent ?? "");
    if (t.trim()) parts.push(t.trim());
  }
  return parts.join(" ").replace(/\s+/g, " ").trim();
}

function hasCaptchaWidget(scope: ParentNode): boolean {
  return scope.querySelector(
    ".g-recaptcha, .h-captcha, .cf-turnstile, iframe[src*='recaptcha'], iframe[src*='hcaptcha'], iframe[src*='turnstile'], [data-sitekey]",
  ) !== null;
}

function isExcludedInput(el: HTMLInputElement, text: string): boolean {
  const ac = (el.getAttribute("autocomplete") ?? "").toLowerCase();
  if (EXCLUDE_PASSWORD_AC.test(ac) || ac.includes("one-time-code")) return true;
  if (EXCLUDE_OTP_RE.test(text) || EXCLUDE_CAPTCHA_RE.test(text)) return true;
  if (EXCLUDE_REGISTER_RE.test(text)) return true;
  return false;
}

function isEmailOrUserCandidate(el: HTMLInputElement, text: string): boolean {
  const type = (el.getAttribute("type") ?? "text").toLowerCase();
  if (type === "password" || SKIP_INPUT_TYPES.has(type)) return false;
  if (type !== "email" && type !== "text" && type !== "tel" && type !== "") return false;
  const ac = (el.getAttribute("autocomplete") ?? "").toLowerCase();
  if (ac.includes("username") || ac.includes("email")) return true;
  if (type === "email") return true;
  if (SEARCH_RE.test(text)) return false;
  return EMAIL_OR_USER_RE.test(text);
}

function analyzeScope(scope: ParentNode, hrefPath: string): LoginFormMatch | null {
  if (hasCaptchaWidget(scope)) return null;
  const allInputs = Array.from(scope.querySelectorAll("input")) as HTMLInputElement[];
  const visible = allInputs.filter(isVisibleInput);
  if (visible.length === 0) return null;

  const passwords: HTMLInputElement[] = [];
  const textInputs: HTMLInputElement[] = [];

  for (const input of visible) {
    const type = (input.getAttribute("type") ?? "text").toLowerCase();
    if (SKIP_INPUT_TYPES.has(type)) continue;
    const text = labelTextOf(input);
    if (isExcludedInput(input, text)) return null;
    if (type === "password") {
      passwords.push(input);
    } else if (type === "email" || type === "text" || type === "tel" || type === "") {
      textInputs.push(input);
    }
  }

  // Two or more password inputs in one form indicates registration or password-change (confirm password).
  if (passwords.length > 1) return null;
  // A multi-field application or registration form has 3+ text/password fields.
  if (passwords.length + textInputs.length > 2) return null;

  const ctxText = containerContextText(scope);
  if (EXCLUDE_OTP_RE.test(ctxText) || EXCLUDE_CAPTCHA_RE.test(ctxText) || EXCLUDE_REGISTER_RE.test(ctxText)) {
    return null;
  }

  const passwordInput = passwords[0] ?? null;

  // Case 1: 2-field login (identifier + password)
  if (passwordInput && textInputs.length === 1) {
    const candidate = textInputs[0]!;
    const text = labelTextOf(candidate);
    if (SEARCH_RE.test(text) && (candidate.getAttribute("type") ?? "").toLowerCase() !== "email") return null;
    return { emailInput: candidate, passwordInput, fieldCount: 2 };
  }

  // Case 2: 1-field password-only login step
  if (passwordInput && textInputs.length === 0) {
    return { emailInput: null, passwordInput, fieldCount: 1 };
  }

  // Case 3: 1-field email/username-only login step (requires explicit sign-in context)
  if (!passwordInput && textInputs.length === 1) {
    const candidate = textInputs[0]!;
    const text = labelTextOf(candidate);
    if (!isEmailOrUserCandidate(candidate, text)) return null;
    const hasSignInContext = SIGNIN_CONTEXT_RE.test(ctxText) || /\/(login|signin|sign-in|log-in)(\/|$)/i.test(hrefPath);
    if (!hasSignInContext) return null;
    return { emailInput: candidate, passwordInput: null, fieldCount: 1 };
  }

  return null;
}

/**
 * Detect a visible 1-field or 2-field sign-in form on the document.
 * Checks `<form>` elements first, then falls back to the document root for form-less SPA login views (e.g. Workday/React).
 */
export function detectLoginForm(doc: Document, href?: string): LoginFormMatch | null {
  const path = (() => {
    try { return new URL(href ?? doc.location?.href ?? "https://example.com").pathname; } catch { return ""; }
  })();
  const forms = Array.from(doc.querySelectorAll("form"));
  for (const form of forms) {
    if (form.closest("[data-vani-ui]")) continue;
    const match = analyzeScope(form, path);
    if (match) return match;
  }
  // Form-less SPA sign-in views (e.g. React/Workday div-based sign-in dialogs)
  if (forms.length === 0) {
    return analyzeScope(doc, path);
  }
  return null;
}

function writeLoginField(el: HTMLInputElement, value: string): boolean {
  if (!el.isConnected || el.disabled || el.readOnly) return false;
  setText(el, value);
  if (el.value !== value) {
    setTextAsTyped(el, value);
  }
  return el.value === value;
}

export interface LoginFillResult {
  filledEmail: boolean;
  filledPassword: boolean;
  filledCount: number;
}

/**
 * Fill matched login email and password fields using fill.ts's React/Vue-compatible writers.
 * Never clicks submit or sign-in buttons, and never logs or returns credential values.
 */
export function fillLoginForm(
  match: LoginFormMatch,
  creds: { username: string; password: string },
): LoginFillResult {
  const filledEmail = match.emailInput ? writeLoginField(match.emailInput, creds.username) : false;
  const filledPassword = match.passwordInput ? writeLoginField(match.passwordInput, creds.password) : false;
  const filledCount = (filledEmail ? 1 : 0) + (filledPassword ? 1 : 0);
  return { filledEmail, filledPassword, filledCount };
}
