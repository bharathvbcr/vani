// Fail-closed privacy verifier for local diagnostic bundles.
// Checks the entire serialized bundle JSON against bankIdentifyingWords(), personal-wording rules,
// and regex patterns for emails, phone numbers, SSNs, credit cards, and auth/API tokens.
import { holdsIdentifying } from "./privacy";

export interface PrivacyViolation {
  kind: "identifying_word" | "email" | "phone" | "ssn" | "credit_card" | "auth_token";
  detail: string;
}

export interface PrivacyAttestation {
  passed: boolean;
  checkedAt: string;
  checksRun: string[];
  violations: PrivacyViolation[];
}

const CHECKS: ReadonlyArray<readonly [PrivacyViolation["kind"], string, RegExp]> = [
  ["email", "email", /\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b/],
  ["phone", "phone", /(?<!\d)(?:\+?1[-.\s]?)?(?:\(\d{3}\)|\d{3})[-.\s]\d{3}[-.\s]\d{4}(?!\d)/],
  ["ssn", "ssn", /\b\d{3}-\d{2}-\d{4}\b/],
  ["credit_card", "credit_card", /\b(?:4\d{3}|5[1-5]\d{2}|3[47]\d{2}|6011)[ -]?\d{4}[ -]?\d{4}[ -]?\d{3,4}\b/],
  ["auth_token", "jwt", /\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b/],
  ["auth_token", "bearer", /\bBearer\s+[A-Za-z0-9._~+/=-]{20,}\b/i],
  ["auth_token", "api_key", /\b(?:AKIA[0-9A-Z]{16}|gh[pousr]_[A-Za-z0-9]{20,}|sk-[A-Za-z0-9_-]{20,}|(?:sk|pk|rk)_(?:live|test)_[A-Za-z0-9]{16,}|xox[baprs]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{35})\b/],
  ["auth_token", "session_cookie", /\b(?:JSESSIONID|PHPSESSID|ASP\.NET_SessionId|connect\.sid|li_at|_session_id|XSRF-TOKEN)\s*=\s*[A-Za-z0-9._~+/=%-]{8,}/i],
];

/**
 * Verify a serialized diagnostic bundle JSON string. Fail-closed: any match against identifyingWords
 * (including IDENT_OVERFLOW) or PII/secret regexes produces a violation and sets passed = false.
 */
export function verifyBundlePrivacy(
  bundleJson: string,
  identifyingWords: readonly string[] = [],
  now: () => string = () => new Date().toISOString(),
): PrivacyAttestation {
  const violations: PrivacyViolation[] = [];
  const checksRun = ["bank_identifying_words", ...CHECKS.map(c => c[1])];
  if (typeof bundleJson !== "string" || !bundleJson) {
    return { passed: false, checkedAt: now(), checksRun, violations: [{ kind: "identifying_word", detail: "empty" }] };
  }
  if (holdsIdentifying(bundleJson, identifyingWords.map(w => w[0] === "\0" ? w : w.toLowerCase()))) {
    violations.push({ kind: "identifying_word", detail: "identifying word" });
  }
  for (const [kind, name, re] of CHECKS) {
    if (re.test(bundleJson)) violations.push({ kind, detail: name });
  }
  return { passed: violations.length === 0, checkedAt: now(), checksRun, violations };
}
