// Shared personal-data containment and scrubbing helpers for Autofill, Draft,
// and Suggest. Bank-backed identifying words and contact-shape checks stay in
// one place so every extension request builder enforces the same privacy
// boundary before any text leaves the browser.
import { ANSWER_KEY_BY_JARVIS } from "./contacts";
import { clean, clip } from "./guards";
import { MAX_LINE_READ_RUNES, contactShaped, contactToken, personalShape, personalWording, sensitiveWording } from "./legal";
import { autocompleteKey } from "./normalize";
import type { JobInfo } from "./draft";
import type { Answer, Bank, FieldKind } from "./types";

/** Kinds whose value is a contact detail whatever the wording says (vani: autofill.contactKinds). */
export const CONTACT_KINDS: ReadonlySet<string> = new Set(["email", "tel", "url"]);

/**
 * A wording (as words) that asks where the applicant lives or is based without an address word personalWording reads
 * ("Where do you live?", "Where will you be working from?", "Your current location", "Hometown"): its answer is the
 * applicant's city or address all the same. vani's residenceRE (autofill/personal.go) is the same pattern;
 * residence_wordings in test/vectors/personal-containment.json is the check.
 */
const RESIDENCE = /(?:^| )(?:where (?:do|did) you (?:currently )?(?:live|reside)|where (?:are|were) you (?:currently )?(?:located|based|living|residing)|where you (?:currently )?(?:live|reside)|where (?:you ll|youll|you will|will you) (?:be )?(?:work|working|based)(?: from)?|address from which you|(?:your|current) (?:current )?(?:location|residence)|(?:city|state|country|place|county|province|region) of residence|home ?town|current city)(?: |$)/;

/** A machine name's camelCase read as words ("streetAddress" is "street Address", "cityOfResidence" "city Of Residence"); vani's camelWords. */
export function camelWords(w: string): string {
  return w.replace(/([\p{Ll}\p{Nd}])(\p{Lu})/gu, "$1 $2");
}

/** Lowercase words of s, accents dropped, one space apart: what a whole-word comparison reads ("Ada" is not in "Adapt"). */
function words(s: string): string {
  // NFKD folds lookalikes (fullwidth, math letters) and splits accents off, which are dropped: "Zqéda" and "Zqe\u0301da" read
  // alike (vani's compatFold and foldAccents; test/vectors/accent-fold.json).
  return s.normalize("NFKD").replace(/\p{M}+/gu, "").toLowerCase().replace(/[^\p{L}\p{N}]+/gu, " ").trim();
}

const wordsOf = (w: string): string[] => words(w).split(" ").filter(p => p !== "");

/** Whether a wording asks where the applicant lives (RESIDENCE); vani's residenceWording. */
export function residenceWording(w: string): boolean {
  return RESIDENCE.test(words(camelWords(w)));
}

/** The values looked for inside other text: at most this many, each this many characters at most and at least. */
const MAX_IDENT = 2000;
/**
 * Stands alone in identifyingWords' list when the bank held more identifying words than MAX_IDENT: nothing can then be
 * checked against all of them, so every non-empty text holds one (holdsIdentifying fails closed). vani's identOverflow.
 */
const IDENT_OVERFLOW = "\u0000overflow";
const MAX_IDENT_CHARS = 200;
const MIN_IDENT_CHARS = 3;

/**
 * The allow-lists (vani's autofill/personal.go: ownNameQualifiers, ownNameWords, nameWords, otherParty, contactDetailRE; these
 * must match its lists word for word, and test/vectors/personal-containment.json, own_names and scenarios, is the check).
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

/**
 * Login-identifier field labels ("Username", "User name", "Login", "Login email", "User ID", "Portal login", etc.).
 * Screened separately from ownNameWording so own_names parity with vani's Go vectors stays intact while removing
 * "user", "username", and "login" blind spots for identifying values and personal question checks.
 */
const LOGIN_WORDING = /^(?:(?:your|my|account|portal|site|workday|company|candidate|applicant|primary|sign ?in|log ?in|user|login) )*(?:user ?name|user ?id|login(?: ?(?:name|first name|last name|id|e ?mail|user ?name|account|handle))?|sign ?in(?: ?(?:name|id|e ?mail|user ?name|account))?|user (?:first|last|full) name)(?: (?:optional|required))?$/;

/** Whether a wording names a portal login or username identifier. */
export function loginWording(w: string): boolean {
  return LOGIN_WORDING.test(words(camelWords(w.replace(ASIDES, " "))));
}

/** Whether one wording of an answer makes its value searchable inside other text (vani's identifyingWording). */
export function identifyingWording(w: string): boolean {
  if (loginWording(w)) return true;
  if (wordsOf(w).some(p => NAME_WORDS.includes(p) || OWN_NAME_WORDS.includes(p))) return ownNameWording(w);
  return CONTACT_DETAIL.test(words(w.replace(ASIDES, " ")));
}

/**
 * Whether a personal answer's values identify the person wherever they appear on a page: a contact kind or a value with
 * a contact shape, or a wording that names the applicant's own name or a contact detail of the applicant
 * (identifyingWording).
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

/** Whether text holds one of the identifying words as a whole word, in any case. */
export function holdsIdentifying(text: string, idents: readonly string[]): boolean {
  if (idents.length === 0) return false;
  if (idents.length === 1 && idents[0] === IDENT_OVERFLOW) return text.trim() !== "";
  const t = ` ${words(text)} `;
  return idents.some(w => t.includes(` ${w} `));
}

const JARVIS_CONTACT_KINDS: Readonly<Record<string, FieldKind>> = {
  email: "email",
  phone: "tel",
  linkedin: "url",
  github: "url",
  website: "url",
};

/** Local-only personal answers synthesized from Jarvis contacts for idents and heldValues; never added to request.bank. */
export function jarvisContactAnswers(contacts?: Readonly<Record<string, string>>): Answer[] {
  if (!contacts) return [];
  const out: Answer[] = [];
  for (const [jarvisKey, raw] of Object.entries(contacts)) {
    if (typeof raw !== "string" || raw.trim() === "") continue;
    const key = ANSWER_KEY_BY_JARVIS[jarvisKey] ?? jarvisKey;
    const kind: FieldKind = JARVIS_CONTACT_KINDS[jarvisKey] ?? "text";
    out.push({ key, labels: [key], kind, value: [raw], sensitivity: "standard", signatures: [], uses: 0, fills: 0, updatedAt: "", review: false });
  }
  return out;
}

/** Whether text holds any non-empty unlocked credential password as an exact substring. */
export function holdsSecret(text: string, secrets: readonly string[]): boolean {
  if (secrets.length === 0 || text.length === 0) return false;
  for (const s of secrets) {
    if (s.length > 0 && text.includes(s)) return true;
  }
  return false;
}

/** Local-only identifying words synthesized from unlocked credential usernames/login emails; never sent to a model. */
export function credentialIdentifyingWords(usernames?: readonly string[]): string[] {
  if (!usernames || usernames.length === 0) return [];
  const answers: Answer[] = [];
  for (const raw of usernames) {
    if (typeof raw !== "string" || raw.trim() === "") continue;
    answers.push({ key: "username", labels: ["username"], kind: "text", value: [raw], sensitivity: "standard", signatures: [], uses: 0, fills: 0, updatedAt: "", review: false });
  }
  return answers.length === 0 ? [] : identifyingWords(answers);
}

/** Identifying words extracted from a bank, optional Jarvis contacts, and optional unlocked credential usernames. */
export function bankIdentifyingWords(
  bank?: Pick<Bank, "answers"> | null,
  contacts?: Readonly<Record<string, string>>,
  credentialUsernames?: readonly string[],
): string[] {
  const bankAnswers = bank && typeof bank.answers === "object" && bank.answers !== null
    ? Object.values(bank.answers)
    : [];
  const jarvisAnswers = jarvisContactAnswers(contacts);
  const credAnswers: Answer[] = (credentialUsernames ?? [])
    .filter((u): u is string => typeof u === "string" && u.trim() !== "")
    .map(u => ({ key: "username", labels: ["username"], kind: "text", value: [u], sensitivity: "standard", signatures: [], uses: 0, fills: 0, updatedAt: "", review: false }));
  if (bankAnswers.length === 0 && jarvisAnswers.length === 0 && credAnswers.length === 0) return [];
  return identifyingWords([...bankAnswers, ...jarvisAnswers, ...credAnswers]);
}

/** Whether a key or wording leaks: it has the shape of a contact value or holds an identifying word (vani's PersonalShape and holds). */
export function leaksNamed(s: string, idents: readonly string[], secrets: readonly string[] = []): boolean {
  return personalShape(s) || holdsIdentifying(s, idents) || holdsSecret(s, secrets);
}

/** Whether any string leaks: a saved identifying word as whole words, an email/phone contact token, or an unlocked credential password (exact substring). */
export function leaks(s: string, idents: readonly string[], secrets: readonly string[] = []): boolean {
  return holdsSecret(s, secrets) || holdsIdentifying(s, idents) || contactToken(s);
}

/**
 * The one place every string of a request passes before it is sent: any string that still leaks is blanked, whichever
 * input it came from (vani's withholding.scrub).
 */
export function scrub<T>(x: T, idents: readonly string[], secrets: readonly string[] = []): T {
  if (typeof x === "string") return (leaks(x, idents, secrets) ? "" : x) as T;
  if (Array.isArray(x)) return x.map(v => scrub(v, idents, secrets)) as T;
  if (typeof x === "object" && x !== null) return Object.fromEntries(Object.entries(x).map(([k, v]) => [k, scrub(v, idents, secrets)])) as T;
  return x;
}

/** Whether a question label (or autocomplete token) names personal/residence/login data, has a contact shape, or holds a saved identifying word or secret. */
export function isPersonalQuestion(label: string, idents: readonly string[] = [], autocomplete = "", secrets: readonly string[] = []): boolean {
  if (personalWording(label) || residenceWording(label) || loginWording(label) || personalShape(label) || holdsIdentifying(label, idents) || holdsSecret(label, secrets)) return true;
  if (autocomplete !== "") {
    const meaning = autocompleteKey(autocomplete);
    if (meaning !== "" && (personalWording(meaning) || residenceWording(meaning) || loginWording(meaning))) return true;
  }
  return false;
}

/** Whether a choice option is sensitive, has a contact shape, or holds a saved identifying word or secret. */
export function isPersonalOption(option: string, idents: readonly string[] = [], secrets: readonly string[] = []): boolean {
  return sensitiveWording(option) || personalShape(option) || holdsIdentifying(option, idents) || holdsSecret(option, secrets);
}

/** Whether a posting line (up to maxChars) leaks an identifying word, unlocked password, or email/phone contact token. */
function leaksPostingLine(line: string, idents: readonly string[], maxChars: number, secrets: readonly string[] = []): boolean {
  if (holdsSecret(line, secrets) || holdsIdentifying(line, idents)) return true;
  const r = [...line];
  if (r.length <= MAX_LINE_READ_RUNES) return contactToken(line);
  if (r.length > maxChars) return true;
  const step = Math.floor(MAX_LINE_READ_RUNES / 2);
  for (let start = 0; ; start += step) {
    const end = Math.min(start + MAX_LINE_READ_RUNES, r.length);
    if (contactToken(r.slice(start, end).join(""))) return true;
    if (end === r.length) return false;
  }
}

/**
 * Scrub posting description line by line: drops lines holding saved identifying words, unlocked credential passwords,
 * or email/phone shapes (contactToken), while keeping ordinary company URLs inside job descriptions.
 */
export function scrubPostingLines(description: string, idents: readonly string[], maxChars: number, secrets: readonly string[] = []): string {
  return clip(description.trim(), maxChars)
    .replace(/\r\n?/g, "\n")
    .split("\n")
    .filter(line => !leaksPostingLine(line, idents, maxChars, secrets))
    .join("\n");
}

/** Scrub a JobInfo's company, title, and description lines against saved identifying words, unlocked passwords, and contact tokens. */
export function scrubJobInfo(job: JobInfo, idents: readonly string[], maxCompany: number, maxTitle: number, maxDescription: number, secrets: readonly string[] = []): JobInfo {
  const company = clip(clean(job.company), maxCompany);
  const title = clip(clean(job.title), maxTitle);
  return {
    company: leaks(company, idents, secrets) ? "" : company,
    title: leaks(title, idents, secrets) ? "" : title,
    description: scrubPostingLines(job.description, idents, maxDescription, secrets),
  };
}
