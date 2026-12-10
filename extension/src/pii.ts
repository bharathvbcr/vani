// Shared PII scrubbing helpers for extension LLM request builders (autofill, draft, suggest, resume).
// Matches vani's internal/autofill/personal.go and internal/piiscrub rules so applicant identifiers
// and contact tokens never leave the device in untrusted page text or form metadata.
import { clean, clip } from "./guards";
import { contactShaped, contactToken, personalShape, personalValueText, personalWording } from "./legal";
import { autocompleteKey } from "./normalize";
import type { Answer, Bank } from "./types";

/** Kinds whose value is a contact detail whatever the wording says (vani: autofill.contactKinds). */
export const CONTACT_KINDS: ReadonlySet<string> = new Set(["email", "tel", "url"]);

/**
 * A wording (as words) that asks where the applicant lives or is based without an address word personalWording reads
 * ("Where do you live?", "Where will you be working from?", "Your current location", "Hometown"): its answer is the
 * applicant's city or address all the same. vani's residenceRE (autofill/personal.go) is the same pattern;
 * residence_wordings in test/vectors/personal-containment.json is the check.
 */
const RESIDENCE = /(?:^| )(?:where (?:do|did) you (?:currently )?(?:live|reside)|where (?:are|were) you (?:currently )?(?:located|based|living|residing)|where you (?:currently )?(?:live|reside)|where (?:you ll|youll|you will|will you) (?:be )?(?:work|working|based)(?: from)?|address from which you|(?:your|current) (?:current )?(?:location|residence)|(?:city|state|country|place|county|province|region) of residence|home ?town|current city)(?: |$)/;

/** The values looked for inside other text: at most this many, each this many characters at most and at least. */
const MAX_IDENT = 2000;
/**
 * Stands alone in identifyingWords' list when the bank held more identifying words than MAX_IDENT: nothing can then be
 * checked against all of them, so every non-empty text holds one (holdsIdentifying fails closed). vani's identOverflow.
 */
const IDENT_OVERFLOW = "\u0000overflow";
const MAX_IDENT_CHARS = 200;
const MIN_IDENT_CHARS = 3;

/** Lowercase words of s, accents dropped, one space apart: what a whole-word comparison reads ("Ada" is not in "Adapt"). */
function words(s: string): string {
  // NFKD folds lookalikes (fullwidth, math letters) and splits accents off, which are dropped: "Zqéda" and "Zqe\u0301da" read
  // alike (vani's compatFold and foldAccents; test/vectors/accent-fold.json).
  return s.normalize("NFKD").replace(/\p{M}+/gu, "").toLowerCase().replace(/[^\p{L}\p{N}]+/gu, " ").trim();
}

/** A machine name's camelCase read as words ("streetAddress" is "street Address", "cityOfResidence" "city Of Residence"); vani's camelWords. */
export function camelWords(w: string): string {
  return w.replace(/([\p{Ll}\p{Nd}])(\p{Lu})/gu, "$1 $2");
}

/** Whether a wording asks where the applicant lives (RESIDENCE); vani's residenceWording. */
export function residenceWording(w: string): boolean {
  return RESIDENCE.test(words(camelWords(w)));
}

/** Whether a wording names personal data, read as written and, for an autocomplete token, as the meaning it names. */
export function personalToken(s: string): boolean {
  if (personalWording(s) || residenceWording(s)) return true;
  const meaning = autocompleteKey(s);
  return meaning !== "" && personalWording(meaning);
}

/**
 * Whether a saved answer is personal data (name, contact, work authorization, and the subjects fieldtriage guards), so
 * its value is never sent: self-identification by its stored sensitivity, a contact kind, a key, wording or field
 * signature that names personal data (fieldtriage's words, legal.ts; a key that is an autocomplete token is read as its
 * meaning too), or a value with a contact shape or a guarded subject. It does not trust the stored sensitivity alone, so
 * an answer saved under an older rule, or with none, is read again. It fails closed: an answer with no readable key or
 * wording is personal. vani's autofill.PersonalAnswer is the owner of this reading.
 */
export function personalAnswer(a: Pick<Answer, "key" | "labels" | "kind" | "value" | "sensitivity"> & { signatures?: readonly string[] }): boolean {
  if (a.sensitivity === "self_id" || CONTACT_KINDS.has(a.kind)) return true;
  if (typeof a.key !== "string" || personalToken(a.key)) return true;
  let named = a.key.trim() !== "";
  for (const l of Array.isArray(a.labels) ? a.labels : []) {
    if (typeof l !== "string" || personalToken(l)) return true;
    named ||= l.trim() !== "";
  }
  for (const s of Array.isArray(a.signatures) ? a.signatures : []) {
    if (typeof s !== "string" || personalToken(s.slice(s.indexOf("|") + 1))) return true;
  }
  if (!Array.isArray(a.value) || a.value.some(v => personalValueText(v))) return true;
  return !named;
}

/**
 * The allow-lists (vani's autofill/personal.go: ownNameQualifiers, ownNameWords, nameWords, otherParty, contactDetailRE; these
 * must match its lists word for word, and test/vectors/personal-containment.json, own_names and scenarios, is the check).
 * Which saved answers are looked for inside other text is decided by allow-list, never by the words personalWording reads
 * as personal (that reading withholds a value as an answer; "Phone Device Type" = "Mobile" is withheld but must not hide
 * a "Mobile development experience?" field). A wording with a name word names the APPLICANT'S OWN NAME when it is just
 * "name", or carries an own-name qualifier, and names no other person or party. A wording with no name word names a
 * contact detail of the applicant when it is, whole, one of CONTACT_DETAIL (an autocomplete token such as "address-line1"
 * reads as its words). A value with a contact shape is searched for whatever it is filed under (identifyingAnswer). The
 * value of any personal answer is withheld whatever this says.
 */
const OWN_NAME_QUALIFIERS: readonly string[] = ["first", "last", "given", "family", "middle", "full", "legal", "preferred", "additional", "your"];
const OWN_NAME_WORDS: readonly string[] = ["surname", "forename", "nickname", "firstname", "lastname", "fullname"];
const NAME_WORDS: readonly string[] = ["name", "names", "username"];
const OTHER_PARTY: readonly string[] = [
  "contact", "emergency", "reference", "referee", "referrer", "referring", "referral", "employee", "employer",
  "manager", "supervisor", "recruiter", "spouse", "partner", "parent", "guardian", "mother", "father", "relative",
  "friend", "company", "school", "university", "college", "institution", "organisation", "organization",
  "position", "role", "job", "title", "file", "document", "user", "username", "login",
];

const wordsOf = (w: string): string[] => words(w).split(" ").filter(p => p !== "");

/** Whether a wording names the applicant's own name (vani's ownNameWording). */
export function ownNameWording(w: string): boolean {
  const ps = wordsOf(w);
  if (ps.some(p => OTHER_PARTY.includes(p))) return false;
  if (ps.length === 1 && ps[0] === "name") return true;
  if (ps.some(p => OWN_NAME_WORDS.includes(p))) return true;
  return ps.some(p => p === "name" || p === "names") && ps.some(p => OWN_NAME_QUALIFIERS.includes(p));
}

/**
 * A whole wording (as words) that names a contact detail of the applicant: optional lead words ("what is your", "home",
 * "preferred"), the detail, optional trailing words ("number", "address", "profile", "line 2", "optional"), brackets left
 * out. Whole, so "Phone Device Type", "Address type", "Preferred contact method" and "Work site" are not. The same pattern
 * as vani's contactDetailRE.
 */
const CONTACT_DETAIL = /^(?:(?:your|my|primary|secondary|personal|home|current|mailing|permanent|residential|billing|work|business|preferred|legal|contact|alternate|main|what|is|the|please|enter|provide|a|an|optional|required) )*(?:e ?mail|emails|contact number|(?:phone|telephone|tel|mobile|cell|cellphone|fax)|(?:street )?address|street|(?:zip|postal)(?: (?:or )?(?:zip|postal))?(?: ?code)?|(?:post|pin) ?code|linked ?in|git ?hub|git ?lab|twitter|instagram|facebook|mastodon|bluesky|skype|telegram|whatsapp|discord|handle|contact (?:info|information|details?)|web ?site|personal site|homepage|home page|portfolio|url|link|links)(?: (?:optional|required|number|no|phone|handle|address|url|link|profile|page|account|national|line ?[0-9]|[0-9]))*$/;

/** The bracketed parts of a wording ("Street address (optional)"); vani's asides. */
const ASIDES = /\([^)]*\)|\[[^\]]*\]/g;

/** Whether one wording of an answer makes its value searchable inside other text (vani's identifyingWording). */
export function identifyingWording(w: string): boolean {
  if (wordsOf(w).some(p => NAME_WORDS.includes(p) || OWN_NAME_WORDS.includes(p))) return ownNameWording(w);
  return CONTACT_DETAIL.test(words(w.replace(ASIDES, " ")));
}

/**
 * Whether a personal answer's values identify the person wherever they appear on a page: a contact kind or a value with
 * a contact shape, or a wording that names the applicant's own name or a contact detail of the applicant
 * (identifyingWording). Not one that is personal only for its subject (a work-authorization "Yes" is everyday text
 * elsewhere), not a place (a saved city or country is an option in many lists), and not a contact word in another
 * wording ("Phone Device Type" = "Mobile").
 */
function identifyingAnswer(a: Pick<Answer, "key" | "labels" | "kind" | "value">): boolean {
  if (CONTACT_KINDS.has(a.kind) || a.value.some(v => contactShaped(v))) return true;
  const ws = [a.key, ...(Array.isArray(a.labels) ? a.labels : [])].filter((w): w is string => typeof w === "string");
  return ws.some(identifyingWording);
}

/**
 * The identifying values (identifyingAnswer) as words, longest first: each value, and each word of three letters or more
 * of a name, so "Ada" is found in "Thanks, Ada" when "Ada Lovelace" is saved.
 */
export function identifyingWords(answers: readonly Answer[]): string[] {
  const out = new Set<string>();
  let overflow = false;
  const add = (s: string): void => {
    let w = words(s);
    // A value longer than the bound is looked for by its leading whole words up to the bound (a page that repeats it holds
    // them); one with no word break inside the bound cannot be, so nothing is checked against a partial list: holdsIdentifying
    // fails closed. vani's identWords.
    if (w.length > MAX_IDENT_CHARS) {
      const cut = w.lastIndexOf(" ", MAX_IDENT_CHARS);
      if (cut < MIN_IDENT_CHARS) { overflow = true; return; }
      w = w.slice(0, cut);
    }
    if (w.length < MIN_IDENT_CHARS || out.has(w)) return;
    if (out.size >= MAX_IDENT) { overflow = true; return; }
    out.add(w);
  };
  for (const a of answers) {
    if (!Array.isArray(a.value) || !identifyingAnswer(a)) continue;
    const named = [a.key, ...a.labels].some(w => typeof w === "string" && ownNameWording(w));
    for (const v of a.value) {
      if (typeof v !== "string") continue;
      add(v);
      // Its words as words reads them, so "Ada," in "Ada, Lovelace" is "ada".
      if (named && v.length <= 60) for (const p of wordsOf(v)) if (/^\p{L}{3,}$/u.test(p)) add(p);
    }
  }
  if (overflow) return [IDENT_OVERFLOW];
  return [...out].sort((x, y) => y.length - x.length);
}

/**
 * Identifying words extracted from a loaded answer bank; returns [] when the bank is absent so
 * callers still fall back to contact-token scrubbing via legal.ts contactToken.
 */
export function identifyingWordsFromBank(bank: Bank | null | undefined): string[] {
  if (!bank || typeof bank !== "object") return [];
  const all = Object.values(bank.answers ?? {}).filter((a): a is Answer => typeof a === "object" && a !== null);
  return identifyingWords(all.filter(a => personalAnswer(a)));
}

/** Whether text holds one of the identifying words as a whole word, in any case. */
export function holdsIdentifying(text: string, idents: readonly string[]): boolean {
  if (idents.length === 0) return false;
  if (idents.length === 1 && idents[0] === IDENT_OVERFLOW) return text.trim() !== "";
  const t = ` ${words(text)} `;
  return idents.some(w => t.includes(` ${w} `));
}

/** Whether a key, label, or wording leaks: it has the shape of a contact value or holds an identifying word (vani's PersonalShape and holds). */
export function leaksNamed(s: string, idents: readonly string[]): boolean {
  return personalShape(s) || holdsIdentifying(s, idents);
}

/** Whether any string leaks: a saved identifying word as whole words, or an email- or phone-shaped token (vani's withholding.leaks). */
export function leaks(s: string, idents: readonly string[], maxRunes?: number): boolean {
  return holdsIdentifying(s, idents) || contactToken(s, maxRunes);
}

/**
 * The one place every string of a request passes before it is sent: any string that still leaks is blanked, whichever
 * input it came from.
 */
export function scrub<T>(x: T, idents: readonly string[]): T {
  if (typeof x === "string") return (leaks(x, idents) ? "" : x) as T;
  if (Array.isArray(x)) return x.map(v => scrub(v, idents)) as T;
  if (typeof x === "object" && x !== null) return Object.fromEntries(Object.entries(x).map(([k, v]) => [k, scrub(v, idents)])) as T;
  return x;
}

/**
 * Drops lines of a job description that leak applicant identifiers or contact tokens (email/phone),
 * while preserving company URLs (contactToken does not flag web addresses).
 */
export function scrubPostingDescription(description: string, idents: readonly string[], maxLineRunes?: number): string {
  return description.split("\n").filter(line => !leaks(line, idents, maxLineRunes)).join("\n");
}

/**
 * Scrubs a posting's company, title, and description: company/title are blanked if they leak, and
 * description lines that leak are dropped (company URLs preserved).
 */
export function scrubPosting(
  job: { company: string; title: string; description: string },
  idents: readonly string[],
  limits: { company: number; title: number; description: number },
): { company: string; title: string; description: string } {
  const company = scrub(clip(clean(job.company), limits.company), idents);
  const title = scrub(clip(clean(job.title), limits.title), idents);
  const description = scrubPostingDescription(clip(job.description.trim(), limits.description), idents, limits.description);
  return { company, title, description };
}
