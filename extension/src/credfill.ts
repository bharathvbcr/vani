// Dedicated, origin-verified credential fill path for ATS sign-in walls.
// Standard Q&A autofill (fill.ts / classify.ts / extract.ts) keeps password and
// one-time-code fields untouchable. This module activates ONLY after explicit
// user approval in the in-page panel, enforces an exact origin match on the
// target document, never fills cross-origin iframes, never clicks Sign In, and
// never returns or logs credential values.
import { normalizeCredentialOrigin } from "./credorigin";
import { isHiddenLive, isHiddenStatic } from "./visibility";

export interface CredentialPayload {
  origin: string;
  username: string;
  password: string;
}

export interface SignInFields {
  usernameInput: HTMLInputElement | null;
  passwordInput: HTMLInputElement | null;
}

export interface CredFillResult {
  filled: boolean;
  usernameFilled: boolean;
  passwordFilled: boolean;
  reason?:
    | "not_approved"
    | "origin_mismatch"
    | "no_password_field"
    | "cross_document_refused";
}

const USERNAME_HINT_RE = /\b(?:email|e-mail|user(?:name)?|login|account|sign[\s-]?in|id)\b/i;

function isHidden(el: Element, view: Window | null): boolean {
  let cur: Element | null | undefined = el;
  let depth = 0;
  while (cur && depth < 32) {
    if (isHiddenStatic(cur) || isHiddenLive(cur, view)) return true;
    cur = cur.parentElement;
    depth++;
  }
  return false;
}

function isEditableInput(el: HTMLInputElement, view: Window | null): boolean {
  if (el.disabled === true || el.readOnly === true) return false;
  if (el.getAttribute("aria-disabled") === "true" || el.getAttribute("aria-readonly") === "true") return false;
  return !isHidden(el, view);
}

function scoreUsernameCandidate(el: HTMLInputElement): number {
  const type = (el.type || el.getAttribute("type") || "text").toLowerCase();
  if (type !== "email" && type !== "text" && type !== "tel") return -1;
  const ac = (el.getAttribute("autocomplete") ?? "").toLowerCase();
  if (/\b(?:username|email)\b/.test(ac)) return 100;
  let score = type === "email" ? 50 : 10;
  const meta = [
    el.getAttribute("name") ?? "",
    el.getAttribute("id") ?? "",
    el.getAttribute("placeholder") ?? "",
    el.getAttribute("aria-label") ?? "",
    el.getAttribute("data-automation-id") ?? "",
  ].join(" ");
  if (USERNAME_HINT_RE.test(meta)) score += 30;
  return score;
}

/**
 * Find the visible, enabled sign-in password and username/email inputs within `doc` ONLY.
 * Never traverses into iframes so cross-origin credential injection is impossible.
 */
export function findSignInFields(doc: Document): SignInFields {
  const view = doc.defaultView ?? null;
  const pwCandidates = Array.from(doc.querySelectorAll("input[type='password']")) as HTMLInputElement[];
  const passwordInput = pwCandidates.find(el => el.ownerDocument === doc && isEditableInput(el, view)) ?? null;
  if (!passwordInput) {
    return { usernameInput: null, passwordInput: null };
  }

  // Prefer inputs inside the same <form> as the password input, else fall back to the document.
  const scope: ParentNode = passwordInput.closest?.("form") ?? doc;
  const textCandidates = Array.from(scope.querySelectorAll("input")) as HTMLInputElement[];
  let best: HTMLInputElement | null = null;
  let bestScore = -1;
  for (const el of textCandidates) {
    if (el === passwordInput || el.ownerDocument !== doc) continue;
    if (!isEditableInput(el, view)) continue;
    const score = scoreUsernameCandidate(el);
    if (score > bestScore) {
      bestScore = score;
      best = el;
    }
  }
  return { usernameInput: best, passwordInput };
}

function writeInputValue(el: HTMLInputElement, value: string): boolean {
  try {
    const view = el.ownerDocument?.defaultView;
    const proto = view?.HTMLInputElement?.prototype ?? (typeof HTMLInputElement !== "undefined" ? HTMLInputElement.prototype : undefined);
    const setter = proto ? Object.getOwnPropertyDescriptor(proto, "value")?.set : undefined;
    if (setter) {
      setter.call(el, value);
    } else {
      el.value = value;
    }
    const EventCtor = view?.Event ?? (typeof Event !== "undefined" ? Event : undefined);
    if (EventCtor) {
      el.dispatchEvent(new EventCtor("input", { bubbles: true }));
      el.dispatchEvent(new EventCtor("change", { bubbles: true }));
    }
    return el.value === value;
  } catch {
    return false;
  }
}

/**
 * Explicitly fill username and password on a sign-in wall after owner review.
 * - Requires `opts.userApproved === true`.
 * - Enforces exact origin match between `doc.location.origin`, `expectedOrigin`, and `cred.origin`.
 * - Refuses any control not owned by `doc`.
 * - Never clicks Sign In or Submit.
 * - Never returns or logs username/password values.
 */
export function fillCredentialsExplicitly(
  doc: Document,
  expectedOrigin: string,
  cred: CredentialPayload,
  opts: { userApproved: boolean; documentOrigin?: string },
): CredFillResult {
  if (opts.userApproved !== true) {
    return { filled: false, usernameFilled: false, passwordFilled: false, reason: "not_approved" };
  }
  const normExpected = normalizeCredentialOrigin(expectedOrigin);
  const normCred = normalizeCredentialOrigin(cred.origin);
  const rawDocOrigin = opts.documentOrigin ?? doc.location?.origin ?? "";
  const normDoc = normalizeCredentialOrigin(rawDocOrigin);
  if (!normExpected || !normCred || !normDoc || normExpected !== normCred || normDoc !== normCred) {
    return { filled: false, usernameFilled: false, passwordFilled: false, reason: "origin_mismatch" };
  }

  const { usernameInput, passwordInput } = findSignInFields(doc);
  if (!passwordInput) {
    return { filled: false, usernameFilled: false, passwordFilled: false, reason: "no_password_field" };
  }
  if (passwordInput.ownerDocument !== doc || (usernameInput && usernameInput.ownerDocument !== doc)) {
    return { filled: false, usernameFilled: false, passwordFilled: false, reason: "cross_document_refused" };
  }

  const usernameFilled = usernameInput ? writeInputValue(usernameInput, cred.username) : false;
  const passwordFilled = writeInputValue(passwordInput, cred.password);
  return {
    filled: passwordFilled,
    usernameFilled,
    passwordFilled,
  };
}
