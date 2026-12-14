// Shared negation and refusal lexicons used by choice matching (match.ts) and polarity analysis (polarity.ts).
// Operates on normalized text (`normalizeLabel` output): lowercase tokens separated by single ASCII spaces.

/** Negation tokens in normalized text. */
export const NEGATION_WORDS: ReadonlySet<string> = new Set(
  "not no non never none neither nor dont doesnt didnt isnt arent wasnt werent wont wouldnt cannot cant couldnt shouldnt hasnt havent hadnt without".split(" "),
);

/** All tokens that negate or refuse an affirmative option (shared by ACK refusal guard and OPPOSITE_FOR_YES). */
export const NEGATION_OR_REFUSAL_WORDS: ReadonlySet<string> = new Set([
  ...NEGATION_WORDS,
  ..."disagree decline declined declines refuse reject unauthorized unauthorised".split(" "),
]);

/** True when normalized text contains a negation token. */
export const isNegated = (normalized: string): boolean =>
  normalized !== "" && normalized.split(" ").some(w => NEGATION_WORDS.has(w));

/** True when normalized text contains a negation or refusal token. */
export const isRefusal = (normalized: string): boolean =>
  normalized !== "" && normalized.split(" ").some(w => NEGATION_OR_REFUSAL_WORDS.has(w));
