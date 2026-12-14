// Polarity extraction for yes/no answers in two tiers:
//   1. Exact membership in YES or NO (confident: verbose = false).
//   2. Leading "yes " or "no " prefix on normalized text when the remainder
//      carries no caveat, uncertainty, or opposite polarity cue (verbose = true).
// Deterministic, linear-time, and free of backtracking regular expressions.
import { normalizeLabel, tokens } from "./normalize";
import { NEGATION_WORDS } from "./negation";

export type Polarity = "yes" | "no";

export interface PolarityMatch {
  polarity: Polarity;
  /** True when polarity was extracted from a verbose "Yes, ..." or "No, ..." phrase rather than an exact short term. */
  verbose: boolean;
}

export const YES: ReadonlySet<string> = new Set(["yes", "y", "true", "i do", "i am", "i agree", "agree", "checked"]);
export const NO: ReadonlySet<string> = new Set(["no", "n", "false", "i do not", "i am not", "unchecked"]);

/** Single-word caveat, contradiction, or uncertainty markers that disqualify verbose prefix polarity. */
const CAVEAT_WORDS: ReadonlySet<string> = new Set(
  "but however except unless although though yet instead depends depending conditional maybe perhaps possibly probably potentially unsure uncertain unknown undecided unclear if provided providing assuming may might could when once until pending decline declined declines na".split(" "),
);

/** Multi-word caveat, uncertainty, or refusal phrases (matched on space-padded normalized text). */
const CAVEAT_PHRASES: readonly string[] =
  " not sure | n a | not applicable | prefer not | rather not | choose not | do not know | dont know | not decided | do not wish | dont wish | not wish | only if ".split("|");

/** Opposite-polarity words that contradict a leading "yes " or "no " prefix. */
const OPPOSITE_FOR_YES: ReadonlySet<string> = new Set([
  "no", "false", "disagree", "unchecked", "refuse", "reject",
  // A negated tail contradicts a leading "yes" ("Yes, I do not agree"). A leading "no" may be negated ("No, I will not ...").
  // Deliberately not the full negation list: "Yes, without sponsorship" is still a yes (an ambiguity the mapper refuses), not a no.
  "not", "never", "dont", "cannot", "cant", "wont", "doesnt", "didnt", "isnt", "arent",
]);
const OPPOSITE_FOR_NO: ReadonlySet<string> = new Set(["yes", "true", "agree", "checked"]);

/**
 * Core question verbs (normalized to canonical stems) that contradict a leading "no " when repeated
 * affirmatively in a tail clause without local negation (e.g. "No, I do require sponsorship").
 */
const CORE_QUESTION_VERBS: ReadonlyMap<string, string> = (() => {
  const m = new Map<string, string>();
  const groups = "require:requires,required,requiring,need,needs,needed,needing authorized:authorised,authorize,authorise relocate:relocates,relocated,relocating interview:interviews,interviewed,interviewing agree:agreed consent:consented acknowledge:acknowledged certify:certified eligible permitted entitled willing open able comfortable commit applied attest confirm accept understand convicted terminated dismissed fired";
  for (const g of groups.split(" ")) {
    const [stem, alts] = g.split(":");
    m.set(stem!, stem!);
    if (alts) for (const a of alts.split(",")) m.set(a, stem!);
  }
  return m;
})();

/**
 * Generic/background stems excluded from question-stem contradiction checks so benign explanations
 * ("No, I am a US citizen", "No, I am authorized to work in the US") are not falsely rejected when
 * they share contextual words like "work" or "usa" with the question.
 */
const CONTEXT_STEMS: ReadonlySet<string> = new Set(
  "i am was were been had did now future currently present today time year work usa united state country citizen resident legal legally employer company job role position".split(" "),
);

/** Clause delimiter punctuation split on raw input before normalization (linear-time, no backtracking). */
const CLAUSE_SPLIT = /[,;.:/]+/;

/** normalizeLabel caps output at 200 chars; reject verbose strings that hit the cap so a trailing caveat cannot be truncated off. */
const NORMALIZED_CAP = 200;

/** Canonical dropdown/bank label for a yes/no polarity. */
export function canonicalYesNo(polarity: Polarity): "Yes" | "No" {
  return polarity === "yes" ? "Yes" : "No";
}

/** True when any non-negated tail clause affirmatively contradicts `question`. */
function contradictsQuestion(tailClauses: readonly string[], question: string): boolean {
  const qNorm = normalizeLabel(question);
  if (!qNorm) return false;
  const qVerbs = new Set<string>();
  for (const qw of qNorm.split(" ")) { const s = CORE_QUESTION_VERBS.get(qw); if (s) qVerbs.add(s); }
  const qStems = new Set([...tokens(question)].filter(s => !CONTEXT_STEMS.has(s)));
  const need = Math.min(2, qStems.size);
  for (const clause of tailClauses) {
    const words = clause.split(" ");
    if (words.some(w => NEGATION_WORDS.has(w))) continue;
    if (qVerbs.size > 0 && words.some(w => qVerbs.has(CORE_QUESTION_VERBS.get(w) ?? ""))) return true;
    if (need > 0 && [...tokens(clause)].filter(s => qStems.has(s)).length >= need) return true;
  }
  return false;
}

/** Shared linear-time polarity analysis given full normalized text and optional raw text for clause splitting. */
function analyzePolarity(v: string, raw: string | undefined, question?: string): PolarityMatch | null {
  if (!v) return null;
  if (YES.has(v)) return { polarity: "yes", verbose: false };
  if (NO.has(v)) return { polarity: "no", verbose: false };
  if (v.length >= NORMALIZED_CAP) return null;

  const polarity: Polarity | null = v.startsWith("yes ") ? "yes" : v.startsWith("no ") ? "no" : null;
  if (!polarity) return null;

  const rest = v.slice(polarity.length + 1);
  if (!rest || (polarity === "yes" ? NO : YES).has(rest)) return null;

  const oppositeWords = polarity === "yes" ? OPPOSITE_FOR_YES : OPPOSITE_FOR_NO;
  for (const w of rest.split(" ")) {
    if (CAVEAT_WORDS.has(w) || oppositeWords.has(w)) return null;
  }

  const padded = ` ${rest} `;
  if (CAVEAT_PHRASES.some(p => padded.includes(p))) return null;

  if (polarity === "no" && question) {
    let clauses: string[];
    if (raw !== undefined) {
      clauses = raw.split(CLAUSE_SPLIT).map(normalizeLabel).filter(Boolean);
      const first = clauses[0];
      if (first === "no") clauses.shift();
      else if (first?.startsWith("no ")) clauses[0] = first.slice(3);
    } else {
      clauses = [rest];
    }
    if (contradictsQuestion(clauses, question)) return null;
  }

  return { polarity, verbose: true };
}

/**
 * Extract unambiguous yes/no polarity from already-normalized text (`normalizeLabel(raw)`).
 * When `question` is provided, a leading "no " phrase whose tail repeats a core question verb or
 * question content stems without negation is rejected as contradictory.
 * Returns null when the text has no leading polarity or contains a caveat, uncertainty marker, or opposite cue.
 */
export function polarityOfNormalized(v: string, question?: string): PolarityMatch | null {
  return analyzePolarity(v, undefined, question);
}

/**
 * Extract unambiguous yes/no polarity from raw text, splitting on clause punctuation before
 * normalization so local negation in one clause cannot mask an affirmative contradiction in another.
 */
export function polarityOf(raw: string, question?: string): PolarityMatch | null {
  return analyzePolarity(normalizeLabel(raw), raw, question);
}
