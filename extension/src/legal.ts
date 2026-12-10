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

/**
 * fieldtriage.go's personal-data patterns (personalRE, and the contact-value shapes emailShapeRE, urlShapeRE and
 * phoneShapeRE), copied as Go writes them; personal.test.ts reads that file and fails when they drift, and
 * test/vectors/personal.json holds the cases both languages must read alike. Go (fieldtriage.Personal) is the owner;
 * vani applies it again before any prompt is built, so a wording this copy misses is still withheld there.
 */
export const FIELDTRIAGE_PERSONAL = {
  personalRE: String.raw`(?i)\b(e-?mails?|phones?|mobile|cell|cellphone|tel|telephone|fax|contact|address|street|city|town|state|province|county|country|region|location|zip|zipcode|postal|postcode|linkedin|github|gitlab|twitter|website|portfolio|url|urls|link|links|names?|surname|firstname|lastname|fullname|username|nickname|initials|signature)\b`,
  emailShapeRE: String.raw`[^\s@]+@[^\s@]+\.[^\s@]+`,
  urlShapeRE: String.raw`(?i)\b(https?://|www\.)`,
  phoneShapeRE: String.raw`\+\s*\d(?:[\s().-]*\d){5,}|\d(?:[\s().-]*\d){9,}|\b\d{3}[\s.-]\d{4}\b`,
} as const;

const PERSONAL_WORDS: RegExp = goGuard(FIELDTRIAGE_PERSONAL.personalRE)[0]!;
const SHAPES: RegExp[] = [
  new RegExp(FIELDTRIAGE_PERSONAL.emailShapeRE),
  ...goGuard(FIELDTRIAGE_PERSONAL.urlShapeRE),
  new RegExp(FIELDTRIAGE_PERSONAL.phoneShapeRE),
];
/** fieldtriage.MaxLabelRunes: a label, key or wording longer than this cannot be read, so it is personal. */
const MAX_PERSONAL_RUNES = 1000;
/** vani's autofill.MaxValueChars: a value is read up to here (in windows of MAX_PERSONAL_RUNES); a longer one is unreadable. */
export const MAX_VALUE_READ_RUNES = 8000;
/** vani's autofill.MaxDescriptionChars: a posting line is read up to here, the same way. */
export const MAX_LINE_READ_RUNES = 20_000;
/** Windows of MAX_PERSONAL_RUNES that overlap by half, so a match of up to half a window lies whole in one. */
const READ_STEP = MAX_PERSONAL_RUNES / 2;
const SEPARATORS = /[_.-]/g;
const LOOKALIKE = /[\p{Script=Cyrillic}\p{Script=Greek}\p{Script=Armenian}\p{Script=Cherokee}\p{Script=Coptic}\p{Script=Georgian}]/u;

/** fieldtriage.mixedScript: a word mixing Latin letters with a lookalike script is read as written to dodge a guard. */
function mixedScript(s: string): boolean {
  let latin = false, other = false;
  for (const ch of s) {
    if (/\p{Script=Latin}/u.test(ch)) latin = true;
    else if (LOOKALIKE.test(ch)) other = true;
    else if (!/[\p{L}\p{N}]/u.test(ch)) { latin = false; other = false; continue; }
    if (latin && other) return true;
  }
  return false;
}

/** Text the check can read: a string within fieldtriage.MaxLabelRunes. Anything else is personal. */
function readable(s: unknown): s is string {
  return typeof s === "string" && [...s].length <= MAX_PERSONAL_RUNES;
}

/**
 * fieldtriage.Sensitive, as a yes or no: a wording that names a guarded subject (work authorization, self-identification,
 * consent and the broader ones), or mixes scripts to dodge them. Read as written, with "_", "-" and "." as spaces, and
 * normalized; text that cannot be read is sensitive.
 */
export function sensitiveWording(s: unknown): boolean {
  if (!readable(s)) return true;
  if (mixedScript(s)) return true;
  return [s, s.replace(SEPARATORS, " "), normalizeLabel(s)].some(t => GUARD.some(re => re.test(t)));
}

/**
 * fieldtriage.Personal: a label, key or other wording that names personal data (a name, contact detail, address, link,
 * or a subject sensitiveWording names). Read as written, with "_", "-" and "." as spaces, and normalized; text that
 * cannot be read is personal.
 */
export function personalWording(s: unknown): boolean {
  if (!readable(s) || sensitiveWording(s)) return true;
  return [s, s.replace(SEPARATORS, " "), normalizeLabel(s)].some(t => PERSONAL_WORDS.test(t));
}

/** fieldtriage.PersonalShape: text shaped like an email address, a web address or a phone number, or unreadable. */
export function personalShape(s: unknown): boolean {
  if (!readable(s)) return true;
  return SHAPES.some(re => re.test(s));
}

/** fieldtriage.ContactShape: personalShape without the web address (a posting is full of company links); unreadable text is a contact shape. */
export function contactNumberShape(s: unknown): boolean {
  if (!readable(s)) return true;
  return SHAPES.some((re, i) => i !== 1 && re.test(s));
}

/**
 * vani's windowed: shape over text of any length up to MAX_LINE_READ_RUNES, window by window (fieldtriage reads only up to
 * MAX_PERSONAL_RUNES, which is right for a label and wrong for an essay). Each pass is linear in its window, so the cost
 * is a bounded number of windows, not a scan per character. Longer text is unreadable.
 */
function windowed(s: unknown, shape: (t: string) => boolean): boolean {
  if (typeof s !== "string") return true;
  const r = [...s];
  if (r.length <= MAX_PERSONAL_RUNES) return shape(s);
  if (r.length > MAX_LINE_READ_RUNES) return true;
  for (let start = 0; ; start += READ_STEP) {
    const end = Math.min(start + MAX_PERSONAL_RUNES, r.length);
    if (shape(r.slice(start, end).join(""))) return true;
    if (end === r.length) return false;
  }
}

/** personalShape over text of any length (vani's contactShaped). */
export function contactShaped(s: unknown): boolean {
  return windowed(s, personalShape);
}

/** contactNumberShape over text of any length (vani's contactToken). */
export function contactToken(s: unknown): boolean {
  return windowed(s, contactNumberShape);
}

const CONTACT_EMAIL_GLOBAL = new RegExp(FIELDTRIAGE_PERSONAL.emailShapeRE, "g");
const CONTACT_PHONE_GLOBAL = new RegExp(FIELDTRIAGE_PERSONAL.phoneShapeRE, "g");

/** Redacts email- and phone-shaped tokens from text (matching Go's fieldtriage.ContactShape), leaving URLs and prose intact. */
export function scrubContactTokens(text: string, replacement = "[redacted]"): string {
  if (!text) return text;
  return text.replace(CONTACT_EMAIL_GLOBAL, replacement).replace(CONTACT_PHONE_GLOBAL, replacement);
}

/** fieldtriage.PersonalValue: a saved or typed value with a contact shape, or one that names a guarded subject. Reads up to MAX_PERSONAL_RUNES. */
export function personalValue(s: unknown): boolean {
  if (!readable(s) || personalShape(s) || mixedScript(s)) return true;
  return [s, s.replace(SEPARATORS, " ")].some(t => GUARD.some(re => re.test(t)));
}

/**
 * personalValue for a value of up to MAX_VALUE_READ_RUNES, long ones included (vani's personalValueText): its shape over
 * windows and the guarded subjects over the whole text. A longer value, or one that is not text, is unreadable, so personal.
 * Saved answers and field values are read with this one: a long essay is checked like any other value, not withheld for its length.
 */
export function personalValueText(s: unknown): boolean {
  if (typeof s !== "string" || [...s].length > MAX_VALUE_READ_RUNES || mixedScript(s) || contactShaped(s)) return true;
  return [s, s.replace(SEPARATORS, " ")].some(t => GUARD.some(re => re.test(t)));
}
