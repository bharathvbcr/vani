// Polarity extraction for yes/no answers in two tiers:
//   1. Exact membership in YES or NO (confident: verbose = false).
//   2. Leading "yes " or "no " prefix on normalized text when the remainder
//      carries no caveat, uncertainty, or opposite polarity cue (verbose = true).
// Deterministic, linear-time, and free of backtracking regular expressions.
import { normalizeLabel } from "./normalize";

export type Polarity = "yes" | "no";

export interface PolarityMatch {
  polarity: Polarity;
  /** True when polarity was extracted from a verbose "Yes, ..." or "No, ..." phrase rather than an exact short term. */
  verbose: boolean;
}

export const YES: ReadonlySet<string> = new Set(["yes", "y", "true", "i do", "i am", "i agree", "agree", "checked"]);
export const NO: ReadonlySet<string> = new Set(["no", "n", "false", "i do not", "i am not", "unchecked"]);

/** Single-word caveat, contradiction, or uncertainty markers that disqualify verbose prefix polarity. */
const CAVEAT_WORDS: ReadonlySet<string> = new Set([
  "but", "however", "except", "unless", "although", "though", "yet", "instead",
  "depends", "depending", "conditional",
  "maybe", "perhaps", "possibly", "probably", "potentially",
  "unsure", "uncertain", "unknown", "undecided", "unclear",
  // Conditional or modal wording: "Yes, if relocation is provided", "Yes, I may require sponsorship".
  "if", "provided", "providing", "assuming", "may", "might", "could", "when", "once", "until", "pending",
  "decline", "declined", "declines", "na",
]);

/** Multi-word caveat, uncertainty, or refusal phrases (matched on space-padded normalized text). */
const CAVEAT_PHRASES: readonly string[] = [
  " not sure ",
  " n a ",
  " not applicable ",
  " prefer not ",
  " rather not ",
  " choose not ",
  " do not know ",
  " dont know ",
  " not decided ",
  " do not wish ",
  " dont wish ",
  " not wish ",
  " only if ",
];

/** Opposite-polarity words that contradict a leading "yes " or "no " prefix. */
const OPPOSITE_FOR_YES: ReadonlySet<string> = new Set([
  "no", "false", "disagree", "unchecked", "refuse", "reject",
  // A negated tail contradicts a leading "yes" ("Yes, I do not agree"). A leading "no" may be negated ("No, I will not ...").
  "not", "never", "dont", "cannot", "cant", "wont", "doesnt", "didnt", "isnt", "arent",
]);
const OPPOSITE_FOR_NO: ReadonlySet<string> = new Set(["yes", "true", "agree", "checked"]);

/** Negation markers in a verbose "No, ..." tail that keep the tail aligned with the leading "no". */
const TAIL_NEGATION: ReadonlySet<string> = new Set([
  "not", "no", "non", "never", "none", "neither", "nor",
  "dont", "doesnt", "didnt", "isnt", "arent", "wasnt", "wont",
  "cannot", "cant", "without",
]);

/**
 * Core question verbs (normalized to canonical stems) that contradict a leading "no " when repeated
 * affirmatively in the tail without negation (e.g. "No, I do require sponsorship" on "Do you require visa sponsorship?").
 */
const CORE_QUESTION_VERBS: ReadonlyMap<string, string> = new Map([
  ["require", "require"], ["requires", "require"], ["required", "require"], ["requiring", "require"],
  ["need", "require"], ["needs", "require"], ["needed", "require"], ["needing", "require"],
  ["authorized", "authorized"], ["authorised", "authorized"], ["authorize", "authorized"], ["authorise", "authorized"],
  ["eligible", "eligible"], ["permitted", "permitted"], ["entitled", "entitled"],
  ["relocate", "relocate"], ["relocates", "relocate"], ["relocated", "relocate"], ["relocating", "relocate"],
  ["willing", "willing"], ["open", "open"], ["able", "able"], ["comfortable", "comfortable"], ["commit", "commit"],
  ["interview", "interview"], ["interviews", "interview"], ["interviewed", "interview"], ["interviewing", "interview"],
  ["applied", "applied"],
  ["agree", "agree"], ["agreed", "agree"],
  ["consent", "consent"], ["consented", "consent"],
  ["acknowledge", "acknowledge"], ["acknowledged", "acknowledge"],
  ["certify", "certify"], ["certified", "certify"],
  ["attest", "attest"], ["confirm", "confirm"], ["accept", "accept"], ["understand", "understand"],
  ["convicted", "convicted"], ["terminated", "terminated"], ["dismissed", "dismissed"], ["fired", "fired"],
]);

/** normalizeLabel caps output at 200 chars; reject verbose strings that hit the cap so a trailing caveat cannot be truncated off. */
const NORMALIZED_CAP = 200;

/** Canonical dropdown/bank label for a yes/no polarity. */
export function canonicalYesNo(polarity: Polarity): "Yes" | "No" {
  return polarity === "yes" ? "Yes" : "No";
}

/**
 * Extract unambiguous yes/no polarity from already-normalized text (`normalizeLabel(raw)`).
 * When `question` is provided, a leading "no " phrase whose tail repeats a core question verb without
 * negation (e.g. "No, I do require sponsorship") is rejected as contradictory.
 * Returns null when the text has no leading polarity or contains a caveat, uncertainty marker, or opposite cue.
 */
export function polarityOfNormalized(v: string, question?: string): PolarityMatch | null {
  if (!v) return null;
  if (YES.has(v)) return { polarity: "yes", verbose: false };
  if (NO.has(v)) return { polarity: "no", verbose: false };
  if (v.length >= NORMALIZED_CAP) return null;

  let polarity: Polarity | null = null;
  if (v.startsWith("yes ")) polarity = "yes";
  else if (v.startsWith("no ")) polarity = "no";
  if (!polarity) return null;

  const rest = v.slice(polarity.length + 1);
  if (!rest) return null;

  const oppositeSet = polarity === "yes" ? NO : YES;
  if (oppositeSet.has(rest)) return null;

  const oppositeWords = polarity === "yes" ? OPPOSITE_FOR_YES : OPPOSITE_FOR_NO;
  const words = rest.split(" ");
  let tailNegated = false;
  for (const w of words) {
    if (CAVEAT_WORDS.has(w) || oppositeWords.has(w)) return null;
    if (TAIL_NEGATION.has(w)) tailNegated = true;
  }

  const padded = ` ${rest} `;
  for (const phrase of CAVEAT_PHRASES) {
    if (padded.includes(phrase)) return null;
  }

  if (polarity === "no" && !tailNegated && question) {
    const qNorm = normalizeLabel(question);
    if (qNorm) {
      const qVerbs = new Set<string>();
      for (const qw of qNorm.split(" ")) {
        const stem = CORE_QUESTION_VERBS.get(qw);
        if (stem) qVerbs.add(stem);
      }
      if (qVerbs.size > 0) {
        for (const w of words) {
          const stem = CORE_QUESTION_VERBS.get(w);
          if (stem && qVerbs.has(stem)) return null;
        }
      }
    }
  }

  return { polarity, verbose: true };
}

/** Extract unambiguous yes/no polarity from raw text. */
export function polarityOf(raw: string, question?: string): PolarityMatch | null {
  return polarityOfNormalized(normalizeLabel(raw), question);
}
