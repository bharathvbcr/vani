import { normalizeLabel } from "./normalize";

/**
 * fieldtriage.go's guard words (internal/decide/fieldtriage: workAuthRE, selfIDRE, consentRE, broaderRE), copied as Go
 * writes them; similar.test.ts reads that file and fails when the two drift. Go reads them case-insensitively, except the
 * cased tail `(?-i:OPT|CPT)`, which becomes its own case-sensitive pattern here.
 */
export const FIELDTRIAGE_GUARD = {
  workAuthRE: String.raw`(?i)\b(visa|sponsor(ship)?|work(ing)? ?authori[sz]ation|authori[sz]ed to work|right to work|work rights|citizens?|citizenship|nationality|nationals|national of|immigration|work permit|green card|permanent residen(t|ts|ce|cy)|(eligible|eligibility|legally entitled) to work|legally (entitled|permitted|allowed|authori[sz]ed|eligible|able)|u\.? ?s\.? ?persons?|employment (authori[sz]ation|eligibility)|h-?1b|h-?4|l-?1|tn status|f[- ]?1 (visa|student|status))\b|\b(?-i:OPT|CPT)\b`,
  selfIDRE: String.raw`(?i)\b(gender|sex|sexual|sexuality|(fe)?male|race|racial|ethnic(ity|al)?|hispanic|latin[oax]|veterans?|vets?|military|armed forces|uniformed services|disability|disabilit(y|ies)|disabled|handicap(ped)?|medical (condition|history)|health (condition|status)|sexual orientation|lgbt\w*|queer|gay|lesbian|bisexual|non-?binary|cisgender|transgender|african[- ]american|caucasian|native american|alaska(n)? native|american indian|pacific islander|native hawaiian|indigenous|asian|age|religio(n|us)|pronouns?|criminal|convict(ed|ion|ions)?|marital|marital status)\b|\b(over|under|above|below|older than|younger than|at least|age) (16|18|21|40|55|62|65)\b|\b(16|18|21|40|55|62|65) ?(\+|or (older|over|above|younger|under|more)|years old|years of age)|(^|[,/(]|\bor) ?(black|white)\b ?($|[,/)]|\bor\b)`,
  consentRE: String.raw`(?i)\b(agree|agreement|arbitrat\w*|consent|acknowledg\w*|certify|terms (and|&) conditions|privacy (notice|policy)|ai policy)\b`,
  broaderRE: String.raw`(?i)\b(date of birth|birth ?date|dob|national origin|pregnan\w*|felony|arrest(ed|s)?|social security|ssn|passport)\b`,
} as const;

/** A Go `(?i)…` pattern, with an optional `|\b(?-i:A|B)\b` tail, as JS patterns. Throws at load on any other shape. */
function goGuard(src: string): RegExp[] {
  const m = /^\(\?i\)([\s\S]*?)(?:\|\\b\(\?-i:([^)]*)\)\\b)?$/.exec(src);
  if (!m) throw new Error("fieldtriage guard pattern has a shape similar.ts cannot read");
  return m[2] ? [new RegExp(m[1]!, "i"), new RegExp(`\\b(${m[2]})\\b`)] : [new RegExp(m[1]!, "i")];
}
const GUARD: RegExp[] = Object.values(FIELDTRIAGE_GUARD).flatMap(goGuard);
/** The guard without its self-identification words (selfIDRE): authorization, consent and the broader legal facts. */
const GUARD_LEGAL: RegExp[] = Object.entries(FIELDTRIAGE_GUARD).filter(([k]) => k !== "selfIDRE").flatMap(([, v]) => goGuard(v));

/**
 * What an embedding alone must never settle, beyond fieldtriage's guard words (normalized text): agreements, attestations,
 * screening history, clearances, export rules, age, and visa codes as a normalized saved wording spells them ("h 1b", "opt").
 */
export const LEGAL = /\b(sponsor\w*|authori[sz]\w*|visa|citizen\w*|immigra\w*|work permit|right to work|eligib\w*|legally|agree\w*|consent\w*|arbitrat\w*|certif(y|ies|ication)|attest\w*|acknowledg\w*|polic(y|ies)|background check|criminal|convict\w*|clearance|itar|export control|export administration|h ?1 ?b|h ?4|opt|cpt|ead|ts sci|top secret|polygraph|terminat\w*|dismiss\w*|fired|discharged|of legal age|minimum age|\d{2} years (or|and) (older|over|above))\b/;
/** Cased abbreviations, read on the wording as written: the EAR export rules. */
const LEGAL_CASED = /\b(EAR|ITAR|OFAC)\b/;

/**
 * Whether a label or saved wording is one an embedding must not read: fieldtriage's guard words (on the wording as written
 * and normalized, as Go reads its folds), or LEGAL.
 */
/**
 * legalWording without the self-identification words: work authorization, citizenship, sponsorship, agreements and the other
 * legal facts. A question like this is never settled by word overlap (match.ts mapChoiceFor); a veteran or gender list still
 * may be, since its categories are worded alike across forms.
 */
export function authorizationWording(s: string): boolean {
  // A career section's name ("Certification", "Policy") says nothing legal: LEGAL's certify/policy words are for attestations.
  const n = normalizeLabel(s).replace(/\b(certifications?|policy|policies)\b/g, " ");
  if (LEGAL.test(n) || LEGAL_CASED.test(s)) return true;
  return GUARD_LEGAL.some(re => re.test(s) || re.test(n));
}

export function legalWording(s: string): boolean {
  const n = normalizeLabel(s);
  if (LEGAL.test(n) || LEGAL_CASED.test(s)) return true;
  return GUARD.some(re => re.test(s) || re.test(n));
}
