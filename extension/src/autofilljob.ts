// Review: an AI pass over a form Fill has filled. The page's questions, what each holds now, how Fill
// handled it, and the saved answers go to `vani autofill` (a job in the Vani Apply agent, kind "autofill")
// with the provider the person chose: Claude Code or Antigravity on their own login, or Manvi with Vani's
// configured model. The reply proposes per field to set a value from the saved answers, or to flag the field
// for the person. Nothing is written until the person applies a proposal in the panel.
//
// Unlike Suggest, this request carries field values and saved answers. Secret fields and answers never go;
// self-identification only when the bank's setting is on; file, password and hidden fields never; and
// motivation essays ("Why us?") are left to Draft. Personal data (name, contact, work authorization: personalAnswer,
// personalField) never reaches the provider: such an answer goes as its key, wordings and kind with value_withheld, such
// a field goes without its value, and a reply that names a withheld answer is filled here from the bank
// (checkProposal). vani applies the same rule again before it builds the prompt. Pure: no DOM, no chrome APIs.
import { classify } from "./classify";
import { ANSWER_KEY_BY_JARVIS } from "./contacts";
import { clean, clip, isRecord } from "./guards";
import { genericFollowUp, motivationEssay } from "./intents";
import { contactShaped, contactToken, personalShape, personalValueText, personalWording } from "./legal";
import { mapChoiceFor, reviewHeld } from "./match";
import { autocompleteKey, normalizeLabel } from "./normalize";
import { type JobFailure, jobError } from "./suggestjob";
import type { JobInfo } from "./draft";
import { type Answer, type Bank, CHOICE_KINDS, type FieldInfo, type FieldKind, type Match } from "./types";

// --- the provider -------------------------------------------------------------------------------------

/** "" is Vani's configured default (autofill.provider in Vani's config). */
export type Provider = "" | "claude-code" | "antigravity" | "manvi";
export const PROVIDERS: readonly Provider[] = ["", "claude-code", "antigravity", "manvi"];
/** The extension-local preference (chrome.storage.local), not the bank's Settings, which the Mac app validates. */
export const PROVIDER_KEY = "vaniAutofillProvider";

/** The popup's option text for each choice. */
export const PROVIDER_OPTIONS: Readonly<Record<Provider, string>> = {
  "": "Vani's default",
  "claude-code": "Claude Code (your Claude login)",
  antigravity: "Antigravity (your Google login)",
  manvi: "Manvi (Vani's configured model, metered)",
};

const NAMES: Readonly<Record<string, string>> = { "claude-code": "Claude Code", antigravity: "Antigravity", manvi: "Manvi" };

/** A stored preference as a provider; anything else (absent, unknown, not a string) is Vani's default. */
export function parseProvider(x: unknown): Provider {
  return typeof x === "string" && (PROVIDERS as readonly string[]).includes(x) ? (x as Provider) : "";
}

/** A provider's name in a sentence. One Vani does not know (from a reply) is shown as given, clipped. */
export function providerName(p: string): string {
  if (p === "") return "Vani's default provider";
  return Object.hasOwn(NAMES, p) ? NAMES[p]! : clip(clean(p), 40) || "Vani's default provider";
}

/** The panel button's title. */
export function reviewTitle(p: Provider): string {
  return `Ask ${providerName(p)} to check this form against your saved answers and fix what Fill got wrong`;
}

// --- bounds (internal/autofill: MaxFields and the rest) ------------------------------------------------

export const MAX_FIELDS = 150;
export const MAX_BANK = 500;
export const MAX_LABEL_CHARS = 1000;
export const MAX_VALUE_CHARS = 8000;
export const MAX_VALUES = 50;
export const MAX_OPTIONS = 200;
export const MAX_OPTION_CHARS = 300;
export const MAX_LABELS_PER_ANSWER = 12;
export const MAX_KEY_BYTES = 512;
export const MAX_ID_CHARS = 64;
export const MAX_REASON_CHARS = 300;
export const MAX_DESCRIPTION_CHARS = 20_000;
/** vani's MaxAutocompleteChars and MaxNameChars: a longer hint fails the whole request there, so it is clipped here. */
export const MAX_AUTOCOMPLETE_CHARS = 100;
export const MAX_NAME_CHARS = 200;
/** The agent's and vani's cap on one autofill request. */
export const MAX_REQUEST_BYTES = 768 * 1024;
/**
 * What this extension lets a request grow to: the agent re-encodes the request before it measures it
 * (escaping can make it longer), so the extension stays 32 KiB under the cap.
 */
export const REQUEST_BYTE_BUDGET = MAX_REQUEST_BYTES - 32 * 1024;
/** The agent gives an autofill job 200 s; leave room for start-up and the last poll. */
export const AUTOFILL_TIMEOUT_MS = 215_000;

/** Kinds that are never sent and never set. */
const NEVER_SENT: ReadonlySet<string> = new Set(["file", "password", "hidden"]);

// --- the request --------------------------------------------------------------------------------------

export type FillState = "confident" | "review" | "none" | "typed";
export interface WireFill { state: FillState; via?: string; score?: number; key?: string; note?: string; reason?: string }
export interface WireField {
  id: string; label: string; kind: FieldKind; options?: string[]; multi?: boolean; required?: boolean;
  max_chars?: number; value?: string[]; fill: WireFill;
  /** The page's machine hints (autocomplete token, name or id attribute): page text, clipped to vani's limits. */
  autocomplete?: string; name?: string;
  /** A choice kind whose widget lists its options only when opened, so none were read: it takes a saved answer's text. */
  options_unknown?: boolean;
  /** The field holds a personal value (personalField) that is not sent; `value` is then absent. */
  value_withheld?: true;
}
/** A saved answer as sent. A personal one (personalAnswer) has no `value` and carries value_withheld. */
export interface WireAnswer { key: string; labels?: string[]; value?: string[]; value_withheld?: true; kind?: string; updated_at?: string; review?: boolean }
export interface AutofillRequest {
  v: 1;
  provider?: Exclude<Provider, "">;
  job: { company: string; title: string; description: string; url: string };
  fields: WireField[];
  bank: WireAnswer[];
}

/** One field as the content script read it just now. */
export interface ReviewSource {
  info: FieldInfo;
  /** What the field holds now (extract.readRefValue). */
  value: readonly string[];
  /** Set when the value is still exactly what Fill wrote (extract.filledBy). */
  filledBy?: { key: string; review: boolean };
  /** The bank's match for this field, when there is one (match.matchField). */
  match?: Match | null;
  /** The reason the last Fill left this field, when it did (fill.ts FillOutcome.reason). */
  reason?: string;
}

/** A field holds nothing: no non-blank value, or a single checkbox that reads "no" (unchecked). */
export function isEmptyValue(info: Pick<FieldInfo, "kind" | "options">, value: readonly string[]): boolean {
  if (value.every(v => v.trim() === "")) return true;
  return info.kind === "checkbox" && info.options.length <= 1 && value.length === 1 && value[0] === "no";
}

function matchFacts(m: Match | null | undefined): Pick<WireFill, "via" | "score" | "key" | "note"> {
  if (!m) return {};
  return {
    via: m.via,
    ...(Number.isFinite(m.score) && m.score > 0 ? { score: Math.round(m.score * 1000) / 1000 } : {}),
    ...(m.answer.key ? { key: clip(m.answer.key, MAX_KEY_BYTES) } : {}),
    ...(m.note ? { note: clip(clean(m.note), MAX_REASON_CHARS) } : {}),
  };
}

/**
 * How Fill handled a field. Still exactly what Fill wrote: "confident" or "review" (its yellow flag). Empty:
 * "none", with the last Fill's reason and the bank's match when there is one. Anything else: "typed", the
 * person's own value, which the reply may never set.
 */
export function fillState(src: ReviewSource): WireFill {
  if (src.filledBy) {
    const facts = src.match && src.match.answer.key === src.filledBy.key ? matchFacts(src.match) : {};
    return { state: src.filledBy.review ? "review" : "confident", ...facts, key: clip(src.filledBy.key, MAX_KEY_BYTES) };
  }
  if (isEmptyValue(src.info, src.value)) {
    const reason = typeof src.reason === "string" && /^[a-z_]{1,40}$/.test(src.reason) ? src.reason : "";
    return { state: "none", ...matchFacts(src.match), ...(reason ? { reason } : {}) };
  }
  return { state: "typed" };
}

/** Whether a field stays on the page: secret always, self-ID unless that setting is on, untouchable kinds, essays. */
export function fieldExcluded(info: Pick<FieldInfo, "kind" | "label" | "name" | "autocomplete">, captureSelfId: boolean): boolean {
  if (NEVER_SENT.has(info.kind)) return true;
  // A question shaped like a contact value (an email address, web address or phone number) is not sent at all.
  if (personalShape(info.label.slice(0, MAX_LABEL_CHARS)) || (info.name !== "" && personalShape(info.name.slice(0, MAX_LABEL_CHARS)))) return true;
  const s = classify(info);
  if (s === "secret" || (s === "self_id" && !captureSelfId)) return true;
  return motivationEssay(info.label) || genericFollowUp(info.label); // a follow-up means what the question above it asked: only its own site field answers it
}

/**
 * Whether a saved answer stays out of the request. Its stored sensitivity is checked, and every wording it has
 * (and its key) is classified again, so an answer saved under an older rule cannot slip a secret through.
 */
export function answerExcluded(a: Pick<Answer, "key" | "labels" | "kind" | "sensitivity">, captureSelfId: boolean): boolean {
  if (a.sensitivity === "secret" || (a.sensitivity === "self_id" && !captureSelfId)) return true;
  if (NEVER_SENT.has(a.kind)) return true;
  for (const l of [a.key, ...a.labels]) {
    if (typeof l !== "string") return true;
    const s = classify({ kind: a.kind, label: l, name: "", autocomplete: l.toLowerCase() });
    if (s === "secret" || (s === "self_id" && !captureSelfId)) return true;
    if (motivationEssay(l) || genericFollowUp(l)) return true;
  }
  return false;
}

/** Kinds whose value is a contact detail whatever the wording says (vani: autofill.contactKinds). */
const CONTACT_KINDS: ReadonlySet<string> = new Set(["email", "tel", "url"]);
/** The shortest personal value a field's own value is compared with (vani: minHeldRunes): "Yes", "No" and "USA" are everyday options. */
const MIN_HELD_CHARS = 4;

/**
 * A wording (as words) that asks where the applicant lives or is based without an address word personalWording reads
 * ("Where do you live?", "Where will you be working from?", "Your current location", "Hometown"): its answer is the
 * applicant's city or address all the same. vani's residenceRE (autofill/personal.go) is the same pattern;
 * residence_wordings in test/vectors/personal-containment.json is the check.
 */
const RESIDENCE = /(?:^| )(?:where (?:do|did) you (?:currently )?(?:live|reside)|where (?:are|were) you (?:currently )?(?:located|based|living|residing)|where you (?:currently )?(?:live|reside)|where (?:you ll|youll|you will|will you) (?:be )?(?:work|working|based)(?: from)?|address from which you|(?:your|current) (?:current )?(?:location|residence)|(?:city|state|country|place|county|province|region) of residence|home ?town|current city)(?: |$)/;

/** Whether a wording asks where the applicant lives (RESIDENCE); vani's residenceWording. */
export function residenceWording(w: string): boolean {
  return RESIDENCE.test(words(camelWords(w)));
}

/** A machine name's camelCase read as words ("streetAddress" is "street Address", "cityOfResidence" "city Of Residence"); vani's camelWords. */
export function camelWords(w: string): string {
  return w.replace(/([\p{Ll}\p{Nd}])(\p{Lu})/gu, "$1 $2");
}

/** Whether a wording names personal data, read as written and, for an autocomplete token, as the meaning it names. */
function personalToken(s: string): boolean {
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
 * Whether a field's current value is personal data, so it is never sent: a contact kind; a question, name attribute or
 * autocomplete token (or the meaning it names) that names personal data; Fill wrote it from a personal answer (`fillKey`
 * in `personalKeys`, or a key that names personal data); or a value with a contact shape, a guarded subject, or one of
 * the personal answers' values (`heldValues`, norm). A value the person typed is read the same way. vani's
 * withholding.personalField is the owner of this reading.
 */
export function personalField(
  info: Pick<FieldInfo, "kind" | "label" | "name" | "autocomplete">, value: readonly string[], fillKey: string | undefined,
  personalKeys: ReadonlySet<string>, heldValues: ReadonlySet<string>,
): boolean {
  if (CONTACT_KINDS.has(info.kind)) return true;
  if (personalWording(info.label) || residenceWording(info.label) || personalWording(info.name) || personalWording(camelWords(info.name)) || residenceWording(info.name) || (info.autocomplete !== "" && personalToken(info.autocomplete))) return true;
  if (fillKey !== undefined && fillKey !== "" && (personalKeys.has(fillKey) || personalToken(fillKey))) return true;
  return value.some(v => personalValueText(v) || heldValues.has(norm(v)));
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

/** Lowercase words of s, accents dropped, one space apart: what a whole-word comparison reads ("Ada" is not in "Adapt"). */
function words(s: string): string {
  // NFKD folds lookalikes (fullwidth, math letters) and splits accents off, which are dropped: "Zqéda" and "Zqe\u0301da" read
  // alike (vani's compatFold and foldAccents; test/vectors/accent-fold.json).
  return s.normalize("NFKD").replace(/\p{M}+/gu, "").toLowerCase().replace(/[^\p{L}\p{N}]+/gu, " ").trim();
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

const utf8 = new TextEncoder();
function bytesOf(x: unknown): number {
  return utf8.encode(JSON.stringify(x)).length;
}

/** The posting's URL without its query or fragment, which can carry tokens; "" when it is not a URL. */
export function pageUrl(href: string): string {
  try {
    const u = new URL(href);
    if (u.protocol !== "https:" && u.protocol !== "http:") return "";
    return clip(u.origin + u.pathname, 2048);
  } catch { return ""; }
}

/** Letters and digits only, lowercased: how vani compares a value with a saved answer. */
export function norm(s: string): string {
  return s.toLowerCase().replace(/[^\p{L}\p{N}]/gu, "");
}

/**
 * A choice field's options as sent: blank, over-long and repeated ones left out. Past MAX_OPTIONS, the options
 * that match what the field holds or a saved answer are kept first (a country list runs past 200, and the
 * person's country may be near its end), then the rest in page order; the result keeps the page's order.
 */
export function sendOptions(options: readonly string[], value: readonly string[], wanted: ReadonlySet<string>): string[] {
  const all = pageOptions(options);
  if (all.length <= MAX_OPTIONS) return all;
  const held = new Set(value.map(norm));
  const keep = new Set<number>();
  all.forEach((o, i) => { if (keep.size < MAX_OPTIONS && (held.has(norm(o)) || wanted.has(norm(o)))) keep.add(i); });
  for (let i = 0; i < all.length && keep.size < MAX_OPTIONS; i++) keep.add(i);
  return all.filter((_, i) => keep.has(i));
}

/** A choice field's options as the page lists them, cleaned: blank, over-long and repeated ones left out, none dropped for count. */
function pageOptions(options: readonly string[]): string[] {
  const all: string[] = [];
  const seen = new Set<string>();
  for (const o of options) {
    if (typeof o !== "string") continue;
    const t = clean(o);
    if (t === "" || t.length > MAX_OPTION_CHARS || seen.has(t)) continue;
    seen.add(t);
    all.push(t);
  }
  return all;
}

function wireValues(vs: readonly string[]): string[] {
  return vs.filter(v => typeof v === "string" && v.trim() !== "").slice(0, MAX_VALUES).map(v => clip(v, MAX_VALUE_CHARS));
}

/** Whether a key or wording leaks: it has the shape of a contact value or holds an identifying word (vani's PersonalShape and holds). */
function leaksNamed(s: string, idents: readonly string[]): boolean {
  return personalShape(s) || holdsIdentifying(s, idents);
}

/** Whether any string leaks: a saved identifying word as whole words, or an email- or phone-shaped token (vani's withholding.leaks). */
function leaks(s: string, idents: readonly string[]): boolean {
  return holdsIdentifying(s, idents) || contactToken(s);
}

/**
 * The one place every string of the request passes before it is sent: any string that still leaks is blanked, whichever
 * input it came from. The reads in buildAutofillRequest decide what is left out whole (a field, an answer, a wording, a
 * posting line); this holds when an input is added and none of them knows it (vani's withholding.scrub).
 */
function scrub<T>(x: T, idents: readonly string[]): T {
  if (typeof x === "string") return (leaks(x, idents) ? "" : x) as T;
  if (Array.isArray(x)) return x.map(v => scrub(v, idents)) as T;
  if (typeof x === "object" && x !== null) return Object.fromEntries(Object.entries(x).map(([k, v]) => [k, scrub(v, idents)])) as T;
  return x;
}

function wireAnswer(a: Answer, withheld: boolean, idents: readonly string[]): WireAnswer | null {
  if (typeof a.key !== "string" || a.key === "" || utf8.encode(a.key).length > MAX_KEY_BYTES) return null;
  if (!Array.isArray(a.value)) return null;
  const value = a.value.filter(v => typeof v === "string" && v.trim() !== "");
  // A saved answer is sent whole or not at all: a cut value would be a different answer, and "basis: bank" means a copy.
  if (value.length === 0 || value.length > MAX_VALUES || value.some(v => v.length > MAX_VALUE_CHARS)) return null;
  // A wording with the shape of a contact value, or holding a saved identifying value, is dropped; the answer still goes with its key.
  const labels = (Array.isArray(a.labels) ? a.labels : []).filter(l => typeof l === "string" && l !== "" && l.length <= MAX_LABEL_CHARS && !leaksNamed(l, idents)).slice(-MAX_LABELS_PER_ANSWER);
  return {
    key: a.key,
    ...(withheld ? { value_withheld: true as const } : { value }),
    ...(labels.length ? { labels } : {}),
    ...(a.kind ? { kind: a.kind } : {}),
    ...(a.updatedAt ? { updated_at: a.updatedAt } : {}),
    ...(a.review ? { review: true } : {}),
  };
}

/** What was left out of a request, so the person can be told. */
export interface Trimmed {
  /** Fields never sent: secret, self-ID (setting off), file/password/hidden, essays, or no question to read. */
  excludedFields: number;
  /**
   * Saved answers never sent: secret, self-ID (setting off), file/password/hidden kinds, essays, too large to send whole,
   * or a review answer saved for another posting (Fill withholds it on this one).
   */
  excludedAnswers: number;
  /** Fields past MAX_FIELDS or the byte budget (the last ones on the page). */
  fields: number;
  /** Saved answers past MAX_BANK or the byte budget (the oldest). */
  answers: number;
  /** Personal values not sent (personalAnswer, personalField): each such answer sent without its value or left out for its key, and each such field. */
  withheld: number;
}

export interface BuiltRequest {
  request: AutofillRequest;
  /** Each sent id's index in the sources. */
  index: ReadonlyMap<string, number>;
  /** Each sent field as sent: the reply is checked against these, not the live page. */
  fields: ReadonlyMap<string, WireField>;
  /** Each sent saved answer, by key. */
  bank: ReadonlyMap<string, WireAnswer>;
  /** Each sent saved answer's values as the bank holds them, by key: what a withheld answer the reply names is filled with. */
  local: ReadonlyMap<string, readonly string[]>;
  /** Each sent choice field's options as the page lists them (all of them, past MAX_OPTIONS too), by id. */
  localOptions: ReadonlyMap<string, readonly string[]>;
  trimmed: Trimmed;
  bytes: number;
}

export interface BuildOptions {
  provider: Provider;
  job: JobInfo;
  href: string;
  bank: Bank;
  /** The page's posting key, as Fill is given it (FillOptions.pageKey): a review answer saved for another posting is not sent. */
  pageKey?: string | null;
  /** Jarvis-stored contact values keyed by Jarvis catalog key, used only for local scrubbing and withholding. */
  contacts?: Readonly<Record<string, string>>;
}

function contactKind(jarvisKey: string): FieldKind {
  if (jarvisKey === "email") return "email";
  if (jarvisKey === "phone") return "tel";
  if (jarvisKey === "linkedin" || jarvisKey === "github" || jarvisKey === "website") return "url";
  return "text";
}

/** Convert fetched Jarvis contacts into local-only personal Answers for idents and heldValues; never sent in request.bank. */
function contactAnswers(contacts: Readonly<Record<string, string>> | undefined): Answer[] {
  if (!contacts) return [];
  const out: Answer[] = [];
  for (const [jarvisKey, raw] of Object.entries(contacts)) {
    if (!Object.hasOwn(ANSWER_KEY_BY_JARVIS, jarvisKey)) continue;
    if (typeof raw !== "string") continue;
    const text = raw.trim();
    if (text === "") continue;
    const key = ANSWER_KEY_BY_JARVIS[jarvisKey]!;
    out.push({
      key,
      labels: [key],
      kind: contactKind(jarvisKey),
      value: [text],
      sensitivity: "standard",
      signatures: [],
      uses: 0,
      fills: 0,
      updatedAt: "",
      review: false,
    });
  }
  return out;
}

/** The largest n in [0, max] for which fits(n) holds, given fits is monotone (true then false). */
function largest(max: number, fits: (n: number) => boolean): number {
  let lo = 0, hi = max;
  while (lo < hi) {
    const mid = Math.ceil((lo + hi) / 2);
    if (fits(mid)) lo = mid; else hi = mid - 1;
  }
  return lo;
}

/**
 * The `vani autofill` request for the page, or why there is none. Every bound vani checks is kept here, so a page
 * never fails whole on one long label: what does not fit is left out and counted in `trimmed`.
 */
export function buildAutofillRequest(sources: readonly ReviewSource[], o: BuildOptions): { ok: true; built: BuiltRequest } | { ok: false; error: string } {
  const selfId = o.bank.settings?.captureSelfId === true;
  const trimmed: Trimmed = { excludedFields: 0, excludedAnswers: 0, fields: 0, answers: 0, withheld: 0 };

  const answers: WireAnswer[] = [];
  const local = new Map<string, readonly string[]>();
  // Every personal answer in the bank, sent or not, so a field Fill wrote from one is known for what it holds.
  const personalKeys = new Set<string>();
  const heldValues = new Set<string>();
  const leftOut = new Set<string>();
  const all = Object.values(o.bank.answers ?? {}).filter((a): a is Answer => typeof a === "object" && a !== null);
  trimmed.excludedAnswers += Object.values(o.bank.answers ?? {}).length - all.length;
  const extraContacts = contactAnswers(o.contacts);
  // A name or contact detail is looked for inside every other value, question and option, wherever it is saved.
  const idents = identifyingWords([...all, ...extraContacts].filter(a => personalAnswer(a)));
  for (const a of extraContacts) {
    if (personalAnswer(a) || a.value.some(v => holdsIdentifying(v, idents))) {
      personalKeys.add(a.key);
      for (const v of a.value) {
        const n = norm(v);
        if (n.length >= MIN_HELD_CHARS) heldValues.add(n);
      }
    }
  }
  for (const a of all) {
    const personal = personalAnswer(a) || (Array.isArray(a.value) && a.value.some(v => typeof v === "string" && holdsIdentifying(v, idents)));
    if (personal) {
      if (typeof a.key === "string") personalKeys.add(a.key);
      for (const v of Array.isArray(a.value) ? a.value : []) {
        const n = typeof v === "string" ? norm(v) : "";
        if (n.length >= MIN_HELD_CHARS) heldValues.add(n);
      }
    }
    if (answerExcluded(a, selfId)) { trimmed.excludedAnswers++; continue; }
    // Fill withholds it on this posting (match.reviewHeld), so the provider must not copy it in either.
    if (reviewHeld(a, o.pageKey ?? null)) { trimmed.excludedAnswers++; continue; }
    // A key that names a person or a contact detail would carry it into the request: the answer is left out whole (the provider
    // cannot name it; Fill still fills it by its own match).
    if (typeof a.key === "string" && leaksNamed(a.key, idents)) { leftOut.add(a.key); continue; }
    const w = wireAnswer(a, personal, idents);
    if (!w) { trimmed.excludedAnswers++; continue; }
    answers.push(scrub(w, idents));
    local.set(a.key, a.value.filter(v => typeof v === "string" && v.trim() !== ""));
  }
  // Newest first, so trimming drops the oldest answers.
  answers.sort((a, b) => (b.updated_at ?? "").localeCompare(a.updated_at ?? ""));
  if (answers.length > MAX_BANK) { trimmed.answers += answers.length - MAX_BANK; answers.length = MAX_BANK; }
  // Options past MAX_OPTIONS are chosen by the values sent, never by a personal one: which options survive would tell it.
  const wanted = new Set<string>();
  for (const a of answers) for (const v of a.value ?? []) wanted.add(norm(v));

  const fields: WireField[] = [];
  const at: number[] = [];
  const localOptions = new Map<string, readonly string[]>();
  let omitted = 0;
  sources.forEach((src, i) => {
    const info = src.info;
    if (fieldExcluded(info, selfId)) { trimmed.excludedFields++; return; }
    // A question, name attribute or option that holds the person's name or contact detail is not sent at all.
    if ([info.label, info.name, info.autocomplete, ...(Array.isArray(info.options) ? info.options : [])].some(t => typeof t === "string" && holdsIdentifying(t, idents))) {
      trimmed.excludedFields++;
      omitted++;
      return;
    }
    const label = clip(clean(info.label) || clean(info.name), MAX_LABEL_CHARS);
    if (label === "") { trimmed.excludedFields++; return; }
    if (fields.length >= MAX_FIELDS) { trimmed.fields++; return; }
    const choice = CHOICE_KINDS.has(info.kind) || (Array.isArray(info.options) && info.options.length > 0);
    // A lone checkbox reads "yes" or "no" (extract.readRefValue) and Fill checks it for "yes" (fill.setGroup), whatever
    // its label says: those are its options, so an index the provider picks is a value Fill can set.
    const single = info.kind === "checkbox" && (info.options?.length ?? 0) <= 1;
    // A value is read as it is sent: clipped to MAX_VALUE_CHARS, however long, never withheld for its length alone.
    const held = src.value.map(v => (typeof v === "string" ? clip(v, MAX_VALUE_CHARS) : v));
    const fillKey = src.filledBy?.key ?? src.match?.answer.key;
    const withheld = personalField(info, held, fillKey, personalKeys, heldValues) || (fillKey !== undefined && leftOut.has(fillKey))
      || held.some(v => typeof v === "string" && holdsIdentifying(v, idents));
    const options = single ? ["yes", "no"] : choice ? sendOptions(info.options ?? [], withheld ? [] : held, wanted) : [];
    const value = withheld ? [] : wireValues(held);
    const max = info.maxChars;
    const autocomplete = clip(clean(info.autocomplete), MAX_AUTOCOMPLETE_CHARS);
    const name = clip(clean(info.name), MAX_NAME_CHARS);
    const fill = fillState(src);
    if (fill.key !== undefined && leftOut.has(fill.key)) delete fill.key; // the provider was never shown that answer
    fields.push(scrub({
      id: `a${fields.length}`, label, kind: info.kind,
      ...(options.length ? { options } : {}),
      // vani's IsChoice is the kind (or options): a choice kind with none read lists them only when opened.
      ...(CHOICE_KINDS.has(info.kind) && options.length === 0 ? { options_unknown: true } : {}),
      ...(info.multi === true || (info.kind === "checkbox" && !single && options.length > 1) ? { multi: true } : {}),
      ...(info.required ? { required: true } : {}),
      ...(typeof max === "number" && Number.isSafeInteger(max) && max >= 1 ? { max_chars: max } : {}),
      ...(value.length ? { value } : {}),
      ...(withheld && wireValues(held).length > 0 ? { value_withheld: true as const } : {}),
      fill,
      ...(autocomplete ? { autocomplete } : {}),
      ...(name ? { name } : {}),
    }, idents));
    // Every option the page lists, not only those sent: a withheld answer the reply names is matched against these.
    if (choice && !single) localOptions.set(`a${fields.length - 1}`, pageOptions(info.options ?? []));
    at.push(i);
  });
  if (fields.length === 0) return { ok: false, error: "there are no fields on this page that Review may send" };

  // The posting is page text: a company or title that leaks is sent empty, and each description line that leaks is dropped (a web
  // address alone does not: postings are full of company links). vani applies the same reading (withholding.posting).
  const job = scrub({
    company: clip(clean(o.job.company), 200),
    title: clip(clean(o.job.title), 300),
    description: clip(o.job.description.trim(), MAX_DESCRIPTION_CHARS).split("\n").filter(line => !leaks(line, idents)).join("\n"),
    url: pageUrl(o.href),
  }, idents);
  const make = (nf: number, nb: number): AutofillRequest => ({
    v: 1,
    ...(o.provider ? { provider: o.provider } : {}),
    job, fields: fields.slice(0, nf), bank: answers.slice(0, nb),
  });
  // Saved answers go first when the page and the bank do not fit together (the oldest of them), then fields from the end.
  let nb = answers.length;
  let nf = fields.length;
  if (bytesOf(make(nf, nb)) > REQUEST_BYTE_BUDGET) {
    nb = largest(answers.length, n => bytesOf(make(nf, n)) <= REQUEST_BYTE_BUDGET);
    if (nb === 0 && bytesOf(make(nf, 0)) > REQUEST_BYTE_BUDGET) {
      nf = largest(fields.length, n => bytesOf(make(n, 0)) <= REQUEST_BYTE_BUDGET);
      if (nf === 0) return { ok: false, error: "this page's questions are too large to send for review" };
    }
  }
  trimmed.answers += answers.length - nb;
  trimmed.fields += fields.length - nf;
  const request = make(nf, nb);
  trimmed.withheld = request.bank.filter(a => a.value_withheld).length + request.fields.filter(f => f.value_withheld).length + omitted + leftOut.size;
  const index = new Map<string, number>();
  const byId = new Map<string, WireField>();
  request.fields.forEach((f, k) => { index.set(f.id, at[k]!); byId.set(f.id, f); });
  const sentLocal = new Map(request.bank.map(a => [a.key, local.get(a.key) ?? []]));
  const sentOptions = new Map(request.fields.flatMap(f => { const os = localOptions.get(f.id); return os ? [[f.id, os] as const] : []; }));
  return { ok: true, built: { request, index, fields: byId, bank: new Map(request.bank.map(a => [a.key, a])), local: sentLocal, localOptions: sentOptions, trimmed, bytes: bytesOf(request) } };
}

/** What the person is told about a trimmed request; "" when nothing they would miss was left out. */
export function trimmedNote(t: Trimmed): string {
  const parts: string[] = [];
  if (t.fields) parts.push(`${t.fields} field${t.fields === 1 ? "" : "s"} past the limit not sent`);
  if (t.answers) parts.push(`${t.answers} older saved answer${t.answers === 1 ? "" : "s"} not sent (too many to send at once)`);
  return parts.join("; ");
}

/** The last Fill's reason per field label. A label two fields share, with different reasons, is no one's. */
export function reasonsByLabel(outcomes: readonly { label: string; filled: boolean; reason?: string }[]): Map<string, string> {
  const out = new Map<string, string>();
  const clash = new Set<string>();
  for (const o of outcomes) {
    if (o.filled || !o.reason || clash.has(o.label)) continue;
    const had = out.get(o.label);
    if (had !== undefined && had !== o.reason) { out.delete(o.label); clash.add(o.label); continue; }
    out.set(o.label, o.reason);
  }
  return out;
}

// --- the reply ----------------------------------------------------------------------------------------

export interface Proposal {
  id: string;
  action: "set" | "flag";
  /** set, choice field: the options chosen, as sent. */
  values?: string[];
  /** set, text field: the new value. */
  text?: string;
  /** The saved answers the value came from (keys that were sent). */
  from: string[];
  basis: "bank" | "derived";
  confidence: "high" | "low";
  reason: string;
  /** Checked here: the value is one of the named saved answers as it is. Only such a value is saved as an answer. */
  copy: boolean;
}

export interface ReviewReply {
  ok: true;
  provider: string;
  model: string;
  ms: number;
  kept: number;
  proposals: Proposal[];
  /** What vani rejected, with its reason. */
  rejected: { id: string; why: string }[];
  /** What vani passed and this extension did not take, with the reason. */
  dropped: { id: string; why: string }[];
  /** How many personal values vani kept out of the prompt (counts only). */
  withheld: number;
}

/** Codes `vani autofill` adds, in words; p is the provider's name. */
const AUTOFILL_HELP: Readonly<Record<string, (p: string) => string>> = {
  not_installed: p => `${p} is not installed on this Mac.`,
  not_logged_in: p => `${p} is not logged in: run it once in Terminal and log in.`,
  timeout: p => `${p} took too long to review this form, so nothing was changed. Try again.`,
  bad_output: p => `${p} did not answer in the expected format, so nothing was changed. Try again.`,
  config: p => `Vani is not set up to review with ${p}: check autofill (and, for Manvi, llm.provider and llm.model) in Vani's config.`,
};

/** A failure in this feature's words. Agent and app failures keep Suggest's sentences (suggestjob.JOB_HELP). */
export function autofillFailure(code: string, error: string, provider: string): JobFailure {
  const p = providerName(provider);
  if (Object.hasOwn(AUTOFILL_HELP, code)) return { ok: false, code, error: AUTOFILL_HELP[code]!(p) };
  if (code === "bad_request") return { ok: false, code, error: `Vani refused the review request${error ? `: ${clip(error, 300)}` : "."}` };
  if (code === "provider") return { ok: false, code, error: `${p} failed${error ? `: ${clip(error, 300)}` : "."}` };
  return jobError({ error, code }) ?? { ok: false, code, error: clip(error || "Review failed.", 300) };
}

/** A failure runJob returned, retold in this feature's words where it has its own. */
export function retell(f: JobFailure, provider: string): JobFailure {
  return Object.hasOwn(AUTOFILL_HELP, f.code) || f.code === "bad_request" || f.code === "provider" ? autofillFailure(f.code, f.error, provider) : f;
}

function str(x: unknown, n: number): string {
  return typeof x === "string" ? clip(x, n) : "";
}
function count(x: unknown): number {
  return typeof x === "number" && Number.isSafeInteger(x) && x >= 0 ? x : 0;
}

/** Whether every chosen option, or the text, is one of the named saved answers' values as it is (vani's fromBank, for text). */
function isCopy(field: WireField, values: readonly string[] | undefined, text: string | undefined, from: readonly WireAnswer[]): boolean {
  const vals = from.flatMap(a => a.value ?? []);
  if (text !== undefined) {
    const want = norm(text);
    return want !== "" && (vals.some(v => norm(v) === want) || from.some(a => (a.value?.length ?? 0) > 1 && norm((a.value ?? []).join(", ")) === want));
  }
  if (!values || values.length === 0) return false;
  // A choice is a copy when Fill itself would pick that option from a named answer's value (match.mapChoiceFor over the
  // field's options and question) without inferring it: an option that only reads alike is the provider's judgement.
  const opts = field.options ?? [];
  return values.every(opt => vals.some(v => { const m = mapChoiceFor(v, opts, field.label); return m !== null && !m.inferred && m.option === opt; }));
}

/**
 * A set from one saved answer the provider was not shown (vani's value_withheld), filled here with the value the bank
 * holds: a text field takes it as it is (several values joined as vani joins them), a choice takes the options Fill itself
 * would pick for it (match.mapChoiceFor, never an inferred one), and a choice whose options were not read takes it only
 * when it is one value. The proposal must carry no value of its own.
 */
function withheldPick(p: Record<string, unknown>, field: WireField, from: string[], values: readonly string[], pageOpts: readonly string[] | undefined, reason: string): Proposal | string {
  const noIndexes = p.option_indexes === undefined || (Array.isArray(p.option_indexes) && p.option_indexes.length === 0);
  const noText = p.text === undefined || (typeof p.text === "string" && p.text.trim() === "");
  if (!noIndexes || !noText || p.values !== undefined) return "a value for a saved answer the provider was not shown";
  if (from.length !== 1) return "a saved answer the provider was not shown can only be named alone";
  if (p.basis !== "bank") return "a value built from a saved answer the provider was not shown";
  if (values.length === 0) return "the saved answer it names holds no value";
  const confidence: Proposal["confidence"] = p.confidence === "high" ? "high" : "low";
  const base = { id: field.id, action: "set" as const, from, basis: "bank" as const, confidence, reason, copy: true };
  const choice = CHOICE_KINDS.has(field.kind) || field.options !== undefined;
  if (field.options_unknown === true || !choice) {
    if (field.options_unknown === true && values.length !== 1) return "the field's options are unknown and the saved answer holds several values";
    const text = values.length === 1 ? values[0]!.trim() : values.join(", ");
    if (text === "" || text.length > MAX_VALUE_CHARS) return "the saved answer cannot be written as it is";
    if (field.max_chars !== undefined && text.length > field.max_chars) return `the saved answer is ${text.length} characters and the field takes ${field.max_chars}`;
    return { ...base, text };
  }
  // Every option the page lists, so a saved country past the 200 sent is still found; Fill maps it onto the page again.
  const opts = [...(pageOpts ?? field.options ?? [])];
  const picked: string[] = [];
  for (const v of values) {
    const m = mapChoiceFor(v, opts, field.label);
    if (m === null || m.inferred) return "the saved answer is none of the field's options";
    if (!picked.includes(m.option)) picked.push(m.option);
  }
  if (picked.length > 1 && !field.multi) return "the saved answer is several options for a single choice";
  return { ...base, values: picked };
}

/** One proposal checked against the field as sent; the reason when it is not taken. */
function checkProposal(p: Record<string, unknown>, field: WireField, bank: ReadonlyMap<string, WireAnswer>, local: ReadonlyMap<string, readonly string[]>, localOptions: ReadonlyMap<string, readonly string[]>): Proposal | string {
  const reason = str(p.reason, MAX_REASON_CHARS * 2).trim().slice(0, MAX_REASON_CHARS);
  if (p.action === "flag") {
    if (reason === "") return "a flag with no reason";
    return { id: field.id, action: "flag", from: [], basis: "derived", confidence: "low", reason, copy: false };
  }
  if (p.action !== "set") return "an action that is neither set nor flag";
  if (NEVER_SENT.has(field.kind)) return `a ${field.kind} field is never set`;
  if (field.fill.state === "typed") return "the person typed this value";
  if (!Array.isArray(p.from) || p.from.length === 0 || !p.from.every(k => typeof k === "string" && bank.has(k))) return "it does not name saved answers that were sent";
  const from = [...new Set(p.from as string[])];
  const withheld = from.some(k => bank.get(k)!.value_withheld === true);
  // vani withholds by its own reading too, so a pick it marks is filled from the bank whether or not this extension withheld it.
  if (p.value_withheld === true || withheld) {
    if (from.length !== 1) return "a saved answer the provider was not shown can only be named alone";
    if (p.value_withheld !== true) return "a value for a saved answer the provider was not shown";
    return withheldPick(p, field, from, local.get(from[0]!) ?? [], localOptions.get(field.id), reason);
  }
  if (p.basis !== "bank" && p.basis !== "derived") return "no basis";
  const basis = p.basis;
  const confidence: Proposal["confidence"] = p.confidence === "high" && basis === "bank" ? "high" : "low";
  const answers = from.map(k => bank.get(k)!);
  if (field.options_unknown === true) {
    // No options were read (vani's options_unknown): only a saved answer's text as it is, which Fill maps onto an option
    // when it opens the list (fill.driveCombo). Never built text, and never an index into options that were not sent.
    const noIndexes = p.option_indexes === undefined || (Array.isArray(p.option_indexes) && p.option_indexes.length === 0);
    if (basis !== "bank" || !noIndexes || typeof p.text !== "string") return "the field's options are unknown: only a saved answer's text as it is can be set";
    const text = p.text.trim();
    if (text === "" || text.length > MAX_VALUE_CHARS || !isCopy(field, undefined, text, answers)) return "basis is bank but the value is not one of the named saved answers";
    return { id: field.id, action: "set", text, from, basis, confidence, reason, copy: true };
  }
  const choice = CHOICE_KINDS.has(field.kind) || field.options !== undefined;
  if (choice) {
    const opts = field.options ?? [];
    const idx = p.option_indexes;
    if (!Array.isArray(idx) || idx.length === 0) return "a choice with no options";
    // A checkbox group is sent multi; a lone checkbox is not, and "yes" and "no" together is no answer.
    if (idx.length > 1 && !field.multi) return "several options for a single choice";
    const seen = new Set<number>();
    for (const i of idx) {
      if (typeof i !== "number" || !Number.isSafeInteger(i) || i < 0 || i >= opts.length || seen.has(i)) return "an option index out of range or repeated";
      seen.add(i);
    }
    const values = (idx as number[]).map(i => opts[i]!);
    // vani fills values in from the indexes; a list that disagrees with them is not one this extension trusts.
    if (p.values !== undefined && (!Array.isArray(p.values) || p.values.length !== values.length || p.values.some((v, k) => v !== values[k]))) {
      return "its option texts do not match its option indexes";
    }
    const copy = basis === "bank" && isCopy(field, values, undefined, answers);
    return { id: field.id, action: "set", values, from, basis, confidence, reason, copy };
  }
  if (typeof p.text !== "string") return "a text field with no text";
  const text = p.text.trim();
  if (text === "") return "an empty value";
  if (text.length > MAX_VALUE_CHARS) return `a value over ${MAX_VALUE_CHARS} characters`;
  // The field counts UTF-16 code units (guards.overLimit), not runes as vani does.
  if (field.max_chars !== undefined && text.length > field.max_chars) return `the value is ${text.length} characters and the field takes ${field.max_chars}`;
  const copy = isCopy(field, undefined, text, answers);
  if (basis === "bank" && !copy) return "basis is bank but the value is not one of the named saved answers";
  return { id: field.id, action: "set", text, from, basis, confidence, reason, copy };
}

/**
 * Strictly read the job's done reply. An error reply is a failure in this feature's words. A reply that is not
 * one (no fields list) is a failure, never "nothing to change". Each proposal is checked again against the
 * request as sent: unknown or repeated ids, options out of range, text over the field's limit, a flag with no
 * reason, a set on a typed field, and a "bank" value that is not the named answer are dropped and counted.
 */
export function parseAutofillReply(x: unknown, sent: Pick<BuiltRequest, "fields" | "bank" | "local" | "localOptions">, provider: string): ReviewReply | JobFailure {
  if (isRecord(x) && (typeof x.error === "string" || (x.ok === false && typeof x.code === "string"))) {
    const named = typeof x.provider === "string" && x.provider !== "" ? x.provider : provider;
    return autofillFailure(typeof x.code === "string" ? x.code : "provider", typeof x.error === "string" ? x.error : "", named);
  }
  if (!isRecord(x) || !Array.isArray(x.fields)) return { ok: false, code: "bad_reply", error: "Vani sent a reply that is not a review." };
  const proposals: Proposal[] = [];
  const dropped: { id: string; why: string }[] = [];
  const done = new Set<string>();
  for (const p of x.fields.slice(0, MAX_FIELDS * 2)) {
    const id = isRecord(p) && typeof p.id === "string" ? clip(p.id, MAX_ID_CHARS) : "";
    if (!isRecord(p)) { dropped.push({ id, why: "not a proposal" }); continue; }
    const field = sent.fields.get(id);
    if (!field) { dropped.push({ id, why: "no such field" }); continue; }
    if (done.has(id)) { dropped.push({ id, why: "a second proposal for the same field" }); continue; }
    done.add(id);
    if (p.action === "keep") continue;
    const r = checkProposal(p, field, sent.bank, sent.local, sent.localOptions);
    if (typeof r === "string") dropped.push({ id, why: r }); else proposals.push(r);
  }
  const rejected = Array.isArray(x.rejected)
    ? x.rejected.slice(0, MAX_FIELDS).filter(isRecord).map(r => ({ id: str(r.id, MAX_ID_CHARS), why: str(r.why, MAX_REASON_CHARS) }))
    : [];
  return {
    ok: true, provider: str(x.provider, 100) || provider, model: str(x.model, 100), ms: count(x.ms), kept: count(x.kept),
    proposals, rejected, dropped, withheld: count(x.withheld),
  };
}

/** Required fields that are still empty and that no proposal sets or flags, named in the header up to this many. */
const MAX_NAMED_EMPTY = 3;

/**
 * The preview's header: "<Provider> reviewed N fields: S changes, F flagged, K kept, M not mentioned" (and what was not
 * used). Kept is what vani counted as the provider's "keep" (clamped to the fields left), and the rest were not mentioned
 * at all: silence is not a check. Required fields still empty that nothing set or flagged are named, so they are not
 * taken for fine.
 */
export function summaryLine(r: ReviewReply, sent: readonly WireField[]): string {
  const set = r.proposals.filter(p => p.action === "set").length;
  const flagged = r.proposals.length - set;
  const unused = r.rejected.length + r.dropped.length;
  const ids = new Set(sent.map(f => f.id));
  const proposed = new Set(r.proposals.map(p => p.id));
  // Rejected and dropped entries can name ids never sent, or repeat one: only distinct sent fields with no proposal count.
  const unusedFields = new Set([...r.rejected, ...r.dropped].map(u => u.id).filter(id => ids.has(id) && !proposed.has(id))).size;
  const left = Math.max(0, sent.length - set - flagged - unusedFields);
  const kept = Math.min(r.kept, left);
  const silent = left - kept;
  const empty = sent.filter(f => f.required === true && f.fill.state === "none" && !proposed.has(f.id)).map(f => `"${clip(f.label, 60)}"`);
  return `${providerName(r.provider)} reviewed ${sent.length} field${sent.length === 1 ? "" : "s"}: ${set} change${set === 1 ? "" : "s"}, ${flagged} flagged, ${kept} kept` +
    (silent ? `, ${silent} not mentioned` : "") +
    (unused ? `, ${unused} proposal${unused === 1 ? "" : "s"} not used` : "") +
    (empty.length ? `. Required and still empty: ${empty.slice(0, MAX_NAMED_EMPTY).join(", ")}${empty.length > MAX_NAMED_EMPTY ? ` and ${empty.length - MAX_NAMED_EMPTY} more` : ""}` : "");
}

/**
 * A set row's "before → after". Before is the field as it is now (`live`, read when the preview is drawn), because the
 * person may have changed it while the provider worked; the value sent stands in when the field could not be read (null).
 */
export function changeText(p: Proposal, sent: Pick<WireField, "value">, live: readonly string[] | null): string {
  const before = (live ?? sent.value ?? []).filter(v => v.trim() !== "");
  return `${before.join(", ") || "(empty)"} → ${proposedValue(p).join(", ")}`;
}

// --- applying -----------------------------------------------------------------------------------------

/**
 * Whether a proposal may be written into the field now. Only an empty field, or one that still holds exactly
 * what Fill wrote (extract.writeStatus "held", which may be overwritten), never a value the person typed since.
 */
export function canApply(info: Pick<FieldInfo, "kind" | "options">, value: readonly string[], status: "none" | "held" | "changed"): { ok: true; overwrite: boolean } | { ok: false; why: string } {
  if (isEmptyValue(info, value)) return { ok: true, overwrite: false };
  if (status === "held") return { ok: true, overwrite: true };
  return { ok: false, why: "You changed this field since Review read it, so it was left as you have it." };
}

/**
 * How an applied value is saved when the form is saved. "answer": a saved answer copied as it is, and the
 * provider is sure; it is saved under this field's wording like an answer the person gave, and fills green next
 * time. "review": anything else (built from answers, or not sure); saved for review only.
 */
export function saveAs(p: Pick<Proposal, "basis" | "confidence" | "copy">): "answer" | "review" {
  return p.basis === "bank" && p.confidence === "high" && p.copy ? "answer" : "review";
}

/**
 * Whether "Apply all" writes this proposal. A choice is one of the page's own options and a copy is a saved answer
 * as it is; free text the provider built is applied only by its own Apply, after the person has read it, because a
 * provider that can read files (Antigravity's plan mode can) could be steered by page text into writing anything.
 */
export function inApplyAll(p: Pick<Proposal, "action" | "values" | "copy">): boolean {
  return p.action === "set" && (p.values !== undefined || p.copy);
}

/**
 * How an applied value is saved, given what the field shows after the write (`after`; null when it could not be read)
 * and whether Fill itself doubted it (FillOutcome.check). Only a field that shows the proposal (spacing and case aside,
 * in any order) keeps saveAs's decision; anything else is saved for review only, and the person is told to check it.
 */
export function settleApply(p: Proposal, after: readonly string[] | null, doubted: boolean): { save: "answer" | "review"; shows: boolean } {
  const key = (vs: readonly string[]): string => vs.map(v => v.trim().toLowerCase()).filter(v => v !== "").sort().join("\u0000");
  const want = key(proposedValue(p));
  const shows = !doubted && after !== null && want !== "" && key(after) === want;
  return { save: shows ? saveAs(p) : "review", shows };
}

/** The value a proposal writes. */
export function proposedValue(p: Proposal): string[] {
  return p.values ?? (p.text !== undefined ? [p.text] : []);
}

/** The note an applied field carries. */
export function reviewNote(provider: string, reason: string): string {
  return `AI review (${providerName(provider)}): ${reason || "no reason given"}`;
}

/**
 * The match Fill writes for an applied proposal: a synthetic answer in no bank (its key is prefixed so it is
 * never taken for a saved one), outlined yellow, carrying the review note. Fill maps a choice onto the field's
 * own options (match.mapChoiceFor), as it does for Suggest's choices.
 */
export function reviewMatch(label: string, kind: FieldKind, value: string[], provider: string, reason: string, now: Date = new Date()): Match {
  const question = normalizeLabel(label);
  const answer: Answer = {
    key: `review:${question}`, labels: question ? [question] : [], kind, value, sensitivity: "standard", signatures: [],
    uses: 0, fills: 0, updatedAt: now.toISOString(), review: true,
  };
  return { answer, via: "fuzzy", score: 0, value, review: true, note: reviewNote(provider, reason) };
}
