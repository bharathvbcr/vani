import { type Answer, type Bank, type FieldInfo, type FieldProvenance, type Match, CHOICE_KINDS, ownAnswer } from "./types";
import { autocompleteKey, contactOf, exactLabel, jaccard, normalizeLabel, signature, tokens, withoutDialCode } from "./normalize";
import { classify, untouchable } from "./classify";
import { entryReadings, legacyEntryKey, parseDate as parseSavedDate, sectionLabel, sectionOf } from "./sections";
import { type BankIndex, bankIndexFor, fuzzyCandidates } from "./bankindex";
import { genericFollowUp, intentByKey, intentOf, motivationEssay } from "./intents";
import { authorizationWording } from "./legal";
import { canonPlacePart } from "./places";
import { familyOption } from "./optionfamilies";
import { canonicalKeyPath } from "./applied";
import { canonicalYesNo, polarityOf } from "./polarity";
import { isNegated, isRefusal } from "./negation";

/** Below this a fuzzy label match is not trusted at all. */
export const MIN_FUZZY = 0.6;
/** Matches scoring below this are filled but marked for review. */
export const CONFIDENT = 0.85;
/** An entry of a repeated section read through another wording of its question: just under CONFIDENT, so it is looked at. */
const BORROWED_ENTRY = 0.84;

/** An acknowledgement option (on normalized text); refusals are checked via negation.ts isRefusal. */
const ACK = /\b(agree|accept|acknowledge|understand|consent|confirm|will read|have read)\b/;
/** Declining to answer, in the wordings self-identification lists use (on normalized text). */
const DECLINE = /\b(decline[ds]?|prefer not|rather not|choose not|do not wish|dont wish|not wish|(do not|dont) want to (answer|say|disclose|identify|self identify)|not to (answer|say|disclose|identify|self identify))\b/;

/** Options that differ only in case and spacing are one option shown twice. */
const sameText = (a: string, b: string): boolean => exactLabel(a) === exactLabel(b);

/** The one option among `hits`, or null when they are different options ("C", "C++" and "C#" all normalize to "c"). */
function onlyOne(options: string[], hits: number[]): string | null {
  if (hits.length === 0) return null;
  const first = options[hits[0]!]!;
  return hits.every(i => sameText(options[i]!, first)) ? first : null;
}

/** A choice that carries a negation is never the same answer as one that does not. */
const negated = isNegated;

/**
 * Self-identification questions a saved answer can settle with yes or no even when it is worded as a category
 * ("Asian (Not Hispanic or Latino)" answers "Are you Hispanic/Latino?"). The concept must be in both the question
 * and the saved value. Kept to these few: a yes/no inferred for anything broader (work authorization, sponsorship)
 * could invert a consequential answer.
 */
const SELF_ID_CONCEPTS: readonly RegExp[] = [
  /\b(hispanic|latino|latina|latinx|latine)\b/,
  /\bveteran\b/,
  /\b(disability|disabled)\b/,
];

/** "NotProtectedVeteran" (an ATS's stored id) reads as "Not Protected Veteran"; text with spaces is left as it is. */
function unglue(value: string): string {
  const v = value.trim();
  return /^[A-Za-z]+$/.test(v) && /[a-z][A-Z]/.test(v) ? v.replace(/([a-z])([A-Z])/g, "$1 $2") : value;
}

/** A saved choice mapped onto one option. `inferred`: the option says the same thing in other words, so a fill is checked by hand. */
export interface ChoiceMap {
  option: string;
  inferred: boolean;
}

/**
 * Map a remembered choice onto this field's options: the option with exactly this text first, then the same label
 * once normalized (then once dialling codes are set aside), then declining (a saved "decline" takes the form's own
 * decline option, and nothing else), then yes/no meaning, then a yes/no self-identification question the saved
 * category settles (`question` is the field's label; inferred), then the closest option by tokens among the options
 * that agree with the value on negation (inferred when either side is negated). Normalizing drops punctuation, so
 * where it makes two different options read alike (C++, C#) nothing is guessed. A value with no acceptable option
 * maps to nothing, so the field is left alone.
 */
export function mapChoiceFor(value: string, options: string[], question = ""): ChoiceMap | null {
  const sure = (option: string | null): ChoiceMap | null => (option === null ? null : { option, inferred: false });
  const literal = options.findIndex(o => o.trim() === value.trim());
  if (literal >= 0) return sure(options[literal]!);
  const exact = exactLabel(value);
  if (exact !== "") {
    const exactHit = options.findIndex(o => exactLabel(o) === exact);
    if (exactHit >= 0) return sure(options[exactHit]!);
  }
  value = unglue(value);
  const v = normalizeLabel(value);
  const norm = options.map(o => normalizeLabel(o));
  const exacts = norm.flatMap((o, i) => (o === v ? [i] : []));
  if (exacts.length > 0) return sure(onlyOne(options, exacts));
  const bare = normalizeLabel(withoutDialCode(value));
  const bareOptions = options.map(o => normalizeLabel(withoutDialCode(o)));
  if (bare) {
    const hits = bareOptions.flatMap((o, i) => (o === bare ? [i] : []));
    if (hits.length === 1) return sure(options[hits[0]!]!);
  }
  if (DECLINE.test(v)) {
    const declines = norm.flatMap((o, i) => (DECLINE.test(o) ? [i] : []));
    return declines.length === 1 ? sure(options[declines[0]!]!) : null;
  }
  // Work authorization, citizenship, sponsorship and the other questions an embedding must not settle (legal.ts):
  // evaluated before yes/no matching so every non-literal yes/no mapping on a legal question is marked inferred (review: true)
  // and ambiguous same-polarity options fail closed.
  const legal = authorizationWording(question);
  const yesNoHits = (polarity: "yes" | "no"): number[] =>
    options.flatMap((o, i) => (polarityOf(o, question)?.polarity === polarity ? [i] : []));
  const pol = polarityOf(value, question);
  if (pol) {
    const hits = yesNoHits(pol.polarity);
    const hit = onlyOne(options, hits);
    if (hit !== null) return { option: hit, inferred: pol.verbose || legal };
    if (hits.length > 0) return null;
    if (!pol.verbose && pol.polarity === "yes") {
      // Agreeing takes the one acknowledgement the form offers ("I will read the agreement below"), never a refusal.
      const acks = norm.flatMap((o, i) => (ACK.test(o) && !isRefusal(o) ? [i] : []));
      if (acks.length === 1) return { option: options[acks[0]!]!, inferred: legal };
    }
  }
  const q = normalizeLabel(question);
  if (q && !pol) {
    const concept = SELF_ID_CONCEPTS.find(re => re.test(q) && re.test(v));
    const yes = onlyOne(options, yesNoHits("yes")), no = onlyOne(options, yesNoHits("no"));
    if (concept && yes !== null && no !== null) return { option: negated(v) ? no : yes, inferred: true };
  }
  // A degree level or field of study in another wording (Workday's "Bachelors" for Greenhouse's "Bachelor's Degree", "ECE" for
  // "Electrical Engineering"): the one option of that family, checked (optionfamilies.ts). Only on a list about that kind of
  // choice, so a yes/no question about a degree is never answered from one. A tie ("Bachelor of Arts", "Bachelor of Science")
  // is no answer: the rules below may still tell them apart.
  const fam = familyOption(value, options, question);
  if (fam !== null) return { option: fam, inferred: true };
  // A place saved as "City, State" takes the one option that begins with those parts ("City, State, Country"),
  // checked; a bare "City" begins many such options and so takes none of them. A state's postal code is its name.
  const parts = (s: string) => s.split(",").map(p => normalizeLabel(p)).filter(p => p !== "").map((p, i) => (i === 0 ? p : canonPlacePart(p)));
  const vp = parts(value);
  if (vp.length >= 2 && !legal) {
    // An option with as many parts as the value ("City, TX" for "City, Texas") wins when it is the only one; otherwise the one
    // option that goes on past the value's parts ("City, State, Country").
    const heads = options.flatMap((o, i) => {
      const op = parts(o);
      return op.length >= vp.length && vp.every((p, j) => op[j] === p) ? [{ i, equal: op.length === vp.length }] : [];
    });
    const equal = heads.filter(h => h.equal), longer = heads.filter(h => !h.equal);
    const head = equal.length === 1 ? equal[0]! : longer.length === 1 ? longer[0]! : null;
    if (head) return { option: options[head.i]!, inferred: true };
  }
  const vNeg = negated(v);
  const vt = tokens(withoutDialCode(value));
  const scores = options.map((o, i) => (negated(norm[i]!) === vNeg ? jaccard(vt, tokens(withoutDialCode(o))) : 0));
  const bestScore = Math.max(0, ...scores);
  if (bestScore < 0.6) return null;
  // The same words once folded (score 1: "United States" for "United States of America") are the answer even to a legal question.
  if (bestScore < 1 && legal) return null;
  const option = onlyOne(options, scores.flatMap((s, i) => (s === bestScore ? [i] : [])));
  // An option that only shares most of its words with the saved value is a resemblance, not the answer: checked.
  // The same words once folded ("United States" and "United States of America") are the answer.
  return option === null ? null : { option, inferred: bestScore < 1 || vNeg || negated(normalizeLabel(option)) };
}

/** mapChoiceFor's option alone. */
export function mapChoice(value: string, options: string[], question = ""): string | null {
  return mapChoiceFor(value, options, question)?.option ?? null;
}

export function valueFor(field: FieldInfo, a: Answer): string[] | null {
  return valueChoice(field, a)?.value ?? null;
}

/** valueFor, and whether a choice was only inferred from the saved wording (mapChoiceFor), so the fill is checked. */
export function valueChoice(field: FieldInfo, a: Answer): { value: string[]; inferred: boolean } | null {
  // A multi-select (select multiple, chip picker) takes every saved value, whatever its option count.
  const many = field.kind === "checkbox" || field.multi === true;
  if (field.kind === "checkbox" && field.options.length <= 1 && field.multi !== true) {
    // A single checkbox: the answer's meaning decides checked or not.
    const pol = polarityOf(a.value[0] ?? "", field.label);
    return pol ? { value: [pol.polarity], inferred: pol.verbose } : null;
  }
  if (CHOICE_KINDS.has(field.kind) && field.options.length === 0) {
    // A widget whose options are not on the page until it is opened (combobox,
    // typeahead): the saved choice goes through as is and is mapped onto the
    // real options when it is filled.
    return a.value.length > 0 ? { value: many ? a.value : [a.value[0]!], inferred: false } : null;
  }
  if (CHOICE_KINDS.has(field.kind)) {
    const mapped = a.value.map(v => mapChoiceFor(v, field.options, field.label)).filter((v): v is ChoiceMap => v !== null);
    if (mapped.length === 0) return null;
    const used = many ? mapped : [mapped[0]!];
    return { value: used.map(m => m.option), inferred: used.some(m => m.inferred) };
  }
  // A text field takes a text answer; a choice answer can fill a text box too
  // ("Country: United States").
  return a.value.length > 0 ? { value: [a.value.join(", ")], inferred: false } : null;
}

/**
 * The best remembered answer for a field, or null. Order of trust: the same
 * field on the same site, the autocomplete meaning, the same question, then a
 * fuzzy question match. Secret fields never match; self-id only when enabled.
 */
export function matchField(field: FieldInfo, bank: Bank, host: string, now: number = Date.now(), pageKey: string | null = null): Match | null {
  return walk(field, bank, host, now, undefined, pageKey);
}

/**
 * Why a field got no answer when one was refused, for the person to read next to the question; null when nothing
 * was refused (no saved answer, a secret field, an answer that is only a weak resemblance) or when the field is
 * filled. Non-null exactly when matchField returns null because its best candidate was refused: a saved date that
 * has passed, or a saved choice this form does not offer. It runs the same walk as matchField, so the two cannot
 * disagree about what was refused.
 */
export function whyNoMatch(field: FieldInfo, bank: Bank, host: string, now: number = Date.now()): string | null {
  const sink: Refusals = {};
  if (walk(field, bank, host, now, sink, null)) return null;
  const r = sink.refusal;
  if (!r) return null;
  return r.kind === "past"
    ? `Your saved ${r.noun} (${clipSaved(r.saved)}) has passed: enter a new one.`
    : `Your saved answer "${clipSaved(r.saved)}" is not one of this form's options.`;
}

/** Why the walk refused its best candidate: a saved date that has passed, or a saved choice (`answer`'s) this form does not offer. */
export type Refusal = { kind: "past"; saved: string; noun: string } | { kind: "options"; saved: string; answer: Answer };

/**
 * The refusal behind matchField's null, or null when nothing was refused (or the field is filled). The same walk as
 * whyNoMatch, structured: similar.ts reads the answer whose choice is none of the options and asks which option it means.
 */
export function refusalOf(field: FieldInfo, bank: Bank, host: string, now: number = Date.now()): Refusal | null {
  const sink: Refusals = {};
  if (walk(field, bank, host, now, sink, null)) return null;
  return sink.refusal ?? null;
}

/** A candidate the walk refused for a reason worth telling the person (whyNoMatch); only filled when asked for. */
interface Refusals {
  refusal?: Refusal;
  /** A review answer that matches, withheld because it was saved for a different posting. */
  held?: Match;
}

/**
 * A review answer fills again only on the posting it was saved for. No page key keeps today's fill.
 * A legacy Workday key saved before ID segments and job-naming queries were kept (applied.ts legacyPostingKey)
 * is treated as the same posting only when its canonicalized path equals the current posting key (i.e. only
 * percent-encoding differs, such as Engineer%2DII_JR1001 vs Engineer-II_JR1001, with no stripped requisition
 * segments or query parameters). Any ambiguous legacy key is held so Fill does not auto-fill across same-title
 * requisitions, AI autofill excludes it, and the panel offers it as a one-click Use button.
 */
export function reviewHeld(a: Answer, pageKey: string | null): boolean {
  if (a.review !== true || pageKey === null || pageKey === "" || typeof a.postingKey !== "string" || a.postingKey === "" || a.postingKey === pageKey) return false;
  return canonicalKeyPath(a.postingKey) !== pageKey;
}

/**
 * The review answer that would have filled this field on another posting, so the panel can offer it
 * as a Use button. Null when the field would be filled, or when the page has no posting key.
 */
export function heldReview(field: FieldInfo, bank: Bank, host: string, pageKey: string | null, now: number = Date.now()): Match | null {
  if (!pageKey) return null;
  const sink: Refusals = {};
  if (walk(field, bank, host, now, sink, pageKey)) return null;
  return sink.held ?? null;
}

/** What a dated question is called in the message: its intent's own noun, else just "date" (today's date, a signature date). */
const DATED_NOUN: Readonly<Record<string, string>> = { "earliest start date": "start date", "deadlines or timeline considerations": "deadline" };

type Direction = "start" | "end";
const START_WORDS = new Set(["from", "start", "starts", "starting", "begin", "begins", "beginning", "since"]);
const END_WORDS = new Set(["to", "end", "ends", "ending", "until", "through", "expected", "completion"]);

/** Which end of a period a normalized label asks for, read from its words before the stopword cut ("to" is one); null when it names neither or both. */
function directionOf(normalized: string): Direction | null {
  let start = false, end = false;
  for (const w of normalized.split(" ")) {
    if (START_WORDS.has(w)) start = true;
    else if (END_WORDS.has(w)) end = true;
  }
  return start === end ? null : start ? "start" : "end";
}

/** A saved value a date control can take: a date (sections.parseDate, a bare year included) or an ISO week ("2026-W20"). */
function readsAsDate(v: string): boolean {
  return parseSavedDate(v) !== null || /^\d{4}-W\d{2}$/i.test(v.trim());
}

/** True when the answer is worded only for the other end of the period than `want` (a "from" answer for a "to" field). */
function opposesDirection(a: Answer, want: Direction): boolean {
  const dirs = new Set<Direction>();
  for (const w of [a.key, ...a.labels]) {
    const d = directionOf(normalizeLabel(w));
    if (d) dirs.add(d);
  }
  return dirs.size > 0 && !dirs.has(want);
}

/** A saved value as the person typed it, at most 40 characters (counted in code points, so no character is cut in two). */
function clipSaved(s: string): string {
  const chars = [...s.trim()];
  return chars.length <= 40 ? chars.join("") : chars.slice(0, 39).join("") + "…";
}

/** A choice field that lists options of its own: a saved value with none of them there is a refusal worth naming. */
function listsOptions(field: FieldInfo): boolean {
  return CHOICE_KINDS.has(field.kind) && field.options.length > 0 && !(field.kind === "checkbox" && field.options.length <= 1 && field.multi !== true);
}

/** The one walk behind matchField and whyNoMatch. `sink`, when given, is told what was refused; matching never reads it. */
function walk(field: FieldInfo, bank: Bank, host: string, now: number, sink?: Refusals, pageKey: string | null = null): Match | null {
  if (untouchable(field.kind)) return null;
  const sens = classify(field);
  if (sens === "secret") return null;
  if (sens === "self_id" && !bank.settings.captureSelfId) return null;
  if (motivationEssay(field.label)) return null; // written per posting: Draft and Suggest, never a saved answer

  // Candidates come from a per-bank index (bankindex.ts) instead of a scan of every answer; each
  // list is in bank order, so the candidate order (and so every tie) is the full scan's.
  const idx = bankIndexFor(bank);
  const answers = idx.answers;
  // A date field takes only an answer that reads as a date: a text answer that merely shares words with its label is not one.
  const dateField = field.kind === "date";
  const usable = (a: Answer) => a.sensitivity !== "secret" && (a.sensitivity !== "self_id" || bank.settings.captureSelfId) && (!dateField || a.value.some(readsAsDate));
  const candidates: Array<{ a: Answer; via: Match["via"]; score: number }> = [];

  const label = normalizeLabel(field.label);
  // An answer saved before the entry marker was namespaced sits under "<question> section n".
  const legacy = legacyEntryKey(label);
  const [page] = entryReadings(label, false);
  // A date's end of the period: "to" is a stopword, so "Work Experience To" and "work experience from" tokenise alike. Fuzzy and legacy matches never cross it.
  const direction = dateField ? directionOf(label) : null;

  const stamp = (a: Answer) => Date.parse(a.updatedAt) || 0;
  // Set when this site's id for the field and the field's exact wording name two different answers: the site
  // either reworded one question or gave its id to another, and nothing here can tell which. `held` is the
  // newest answer the id named and the wording overruled: the Match carries it as its alternative.
  let ambiguous = false;
  let held = -1;
  const sig = signature(host, field);
  // A generic follow-up ("Please specify") is the site's own field or nothing: no other route below may offer it an answer.
  const followUp = genericFollowUp(field.label);
  if (sig) {
    const ft = page ? tokens(page.base) : new Set<string>();
    const worded = label ? (idx.byKeyOrLabel.get(label) ?? []).filter(i => usable(answers[i]!)) : [];
    const readsAsThis = (i: number) => worded.includes(i) || ft.size === 0 || idx.readings[i]!.some(r => jaccard(ft, r.tokens) >= MIN_FUZZY);
    for (const i of idx.bySignature.get(sig) ?? []) {
      if (!usable(answers[i]!)) continue;
      // An id shared by several dates must not hand a From field a To answer.
      if (direction && opposesDirection(answers[i]!, direction)) continue;
      // The id vouches on its own when no other answer has this exact wording (a reworded question keeps its id).
      if (worded.length > 0 && !readsAsThis(i)) {
        ambiguous = true;
        if (held < 0 || stamp(answers[i]!) > stamp(answers[held]!)) held = i;
        continue;
      }
      candidates.push({ a: answers[i]!, via: "signature", score: 1 });
    }
  }
  const ak = autocompleteKey(field.autocomplete);
  const akAnswer = ak ? ownAnswer(bank.answers, ak) : undefined;
  if (akAnswer && usable(akAnswer)) candidates.push({ a: akAnswer, via: "autocomplete", score: 0.95 });
  if (label && page) {
    const ft = tokens(page.base);
    const exact = new Set(idx.byKeyOrLabel.get(label) ?? []);
    const old = new Set(legacy ? idx.byKeyOrLabel.get(legacy) ?? [] : []);
    // Exact and legacy hits are looked up; the rest are fuzzy, but only answers sharing a token with
    // the field can reach MIN_FUZZY (see fuzzyCandidates). Merged back into bank order.
    const near = fuzzyCandidates(idx, ft);
    const hit = [...new Set([...exact, ...old, ...near])].sort((x, y) => x - y);
    for (const i of hit) {
      const a = answers[i]!;
      if (!usable(a)) continue;
      if (exact.has(i)) {
        candidates.push({ a, via: "label", score: 0.9 });
        continue;
      }
      if (direction && opposesDirection(a, direction)) continue;
      // Just under an exact hit, so an entry re-saved under the new key outranks its old twin.
      if (old.has(i)) {
        candidates.push({ a, via: "label", score: 0.89 });
        continue;
      }
      let best = 0;
      // Entry 2 of a repeated section never borrows entry 1's answer (or the reverse).
      for (const r of idx.readings[i]!) if (r.n === page.n) best = Math.max(best, jaccard(ft, r.tokens));
      if (best >= MIN_FUZZY) candidates.push({ a, via: "fuzzy", score: 0.5 + 0.35 * best });
    }
    // Entry n>=2 reads through the other wordings of its question: when the page's wording is a key or label of an
    // answer (or is its intent), that answer's own entry n is this field's, whatever wording it was saved under.
    // A borrowed reading, so below CONFIDENT: it fills yellow, and one that cannot map the field's options does not end the search.
    const borrowed = new Set<number>(otherWordingEntries(idx, page.base, page.n));
    // Section-prefixed fields (e.g. "Work Experience Location") check their exact prefixed key first above, and fall
    // back to an unprefixed legacy bank key ("location", "location vani section 2") only at yellow review confidence.
    const prefixNorm = field.sectionPrefix ? normalizeLabel(field.sectionPrefix) : "";
    if (prefixNorm && page.base.startsWith(prefixNorm + " ")) {
      const unprefixedBase = page.base.slice(prefixNorm.length + 1).trim();
      if (unprefixedBase.length >= 2) {
        const unprefixedLabel = page.n >= 2 ? normalizeLabel(sectionLabel(unprefixedBase, page.n)) : unprefixedBase;
        const unprefixedOld = page.n >= 2 ? legacyEntryKey(unprefixedLabel) : "";
        for (const i of idx.byKeyOrLabel.get(unprefixedLabel) ?? []) borrowed.add(i);
        if (unprefixedOld) for (const i of idx.byKeyOrLabel.get(unprefixedOld) ?? []) borrowed.add(i);
        for (const i of otherWordingEntries(idx, unprefixedBase, page.n)) borrowed.add(i);
      }
    }
    for (const i of [...borrowed].sort((x, y) => x - y)) {
      const a = answers[i]!;
      if (!usable(a) || exact.has(i) || old.has(i)) continue;
      if (direction && opposesDirection(a, direction)) continue;
      candidates.push({ a, via: "label", score: BORROWED_ENTRY });
    }
  }

  // The same question in other words (intents.ts): any answer saved under a wording of it. Below an
  // exact wording, so a question answered specifically keeps its own answer; among wordings the latest wins.
  const want = intentOf(field.label);
  const intent = want ? intentByKey(want) : undefined;
  if (intent) {
    for (const i of idx.byIntent.get(want) ?? []) {
      if (usable(answers[i]!)) candidates.push({ a: answers[i]!, via: "intent", score: 0.88 });
    }
  }

  // A contact basic (name, email, phone, city...) is one question however it was saved: under its autocomplete
  // key by the popup, or under the form's own label. Answers to it compete as one concept, like an intent's.
  const contact = want ? "" : ak || contactOf(field.label);
  if (contact) {
    for (const i of idx.byContact.get(contact) ?? []) {
      if (usable(answers[i]!)) candidates.push({ a: answers[i]!, via: "autocomplete", score: 0.9 });
    }
  }
  const member = (a: Answer) => want ? idx.intentsOf.get(a)?.has(want) === true : contact !== "" && idx.contactsOf.get(a)?.has(contact) === true;
  if (followUp) {
    for (let i = candidates.length - 1; i >= 0; i--) if (candidates[i]!.via !== "signature") candidates.splice(i, 1);
  }
  // A direct claim on this question (this field's id, its exact wording, its declared meaning) or an answer to
  // its concept. The user's latest word among them wins, then the more used: how often an old answer was
  // confirmed must not outweigh a correction. Everything below is a looser resemblance, best score first.
  const direct = (c: { a: Answer; score: number }) => c.score >= 0.9 || member(c.a);
  candidates.sort((x, y) => {
    const dx = direct(x), dy = direct(y);
    if (dx !== dy) return dx ? -1 : 1;
    if (!dx && x.score !== y.score) return y.score - x.score;
    return stamp(y.a) - stamp(x.a) || y.score - x.score || y.a.uses - x.a.uses || (x.a.key < y.a.key ? -1 : x.a.key > y.a.key ? 1 : 0);
  });
  for (const c of candidates) {
    let chosen = valueChoice(field, c.a);
    // Cross-wording yes/no intent capture: derive canonical Yes/No polarity at read time from verbose captures
    // when no exact signature/label capture mapped literally. Contradictory or caveated values remain unmapped.
    if (intent?.answer === "yesno" && c.via === "intent" && c.a.value.length === 1) {
      const srcPol = polarityOf(c.a.value[0]!, c.a.labels.at(-1) ?? c.a.key);
      const dstPol = srcPol ? polarityOf(c.a.value[0]!, field.label) : null;
      if (srcPol && dstPol && srcPol.verbose) {
        const derived = valueChoice(field, { ...c.a, value: [canonicalYesNo(srcPol.polarity)] });
        chosen = derived ? { value: derived.value, inferred: true } : null;
      }
    }
    const value = chosen?.value ?? null;
    if (!value) {
      // The best claim on this question has no option here. An older answer to the same question would be a
      // superseded one, so a confident candidate that cannot map ends the search.
      if (c.score >= CONFIDENT) {
        const saved = c.a.value.map(v => v.trim()).filter(Boolean).join(", ");
        if (sink && saved && listsOptions(field)) sink.refusal = { kind: "options", saved, answer: c.a };
        return null;
      }
      continue;
    }
    const age = ageOf(field, want, idx.intentsOf.get(c.a), c.a, value, now);
    if (age === "past") { // a date that has gone by is not an answer
      if (sink) {
        const keys = want ? [want] : [...(idx.intentsOf.get(c.a) ?? [])];
        sink.refusal = { kind: "past", saved: value.join(" "), noun: keys.map(k => DATED_NOUN[k]).find(n => n !== undefined) ?? "date" };
      }
      return null;
    }
    // A multi-select that lost some saved values to options this page lacks is a partial fill: check it.
    const partial = (field.multi === true || (field.kind === "checkbox" && field.options.length > 1)) && value.length < c.a.value.length;
    // An acknowledgement (intents.ts review) is always checked by hand, however it matched.
    const m: Match = { answer: c.a, via: c.via, score: c.score, value, review: c.score < CONFIDENT || c.a.review || partial || chosen!.inferred || intent?.review === true || age !== null || ambiguous };
    const runner = candidates.find(other => other.a.key !== c.a.key);
    if (runner) m.runnerUp = { key: runner.a.key, via: runner.via, score: runner.score };
    if (age) m.note = age.note;
    else if (ambiguous) m.note = "This site used this field for a differently worded question too: check it is the right answer.";
    if (held >= 0) {
      // The id's answer, as this field would take it, for a caller that can tell whether the two wordings are one
      // question. Not offered when it would be stale (a past date, an aged answer): that is a yellow fill at best.
      const x = answers[held]!;
      const xv = x === c.a ? null : valueFor(field, x);
      if (xv && ageOf(field, want, idx.intentsOf.get(x), x, xv, now) === null) m.alternative = { answer: x, value: xv, wording: x.labels.at(-1) ?? x.key };
    }
    // A review answer saved for a different posting is not written. The field stays empty; the panel may offer it.
    if (reviewHeld(c.a, pageKey)) {
      if (sink) sink.held = m;
      return null;
    }
    return m;
  }
  return null;
}

/**
 * Positions of the answers saved as entry `n` (n>=2) of a repeated section under another wording of the same question.
 * The page's wording `base` (no marker) names the answers entry 1 would match, by key, label or intent; each of their
 * wordings plus "vani section n" is a key or label that entry n was saved under. Never another n, never entry 1's own
 * value, and nothing for a wording no saved answer has: the entry itself has to exist.
 */
function otherWordingEntries(idx: BankIndex, base: string, n: number): number[] {
  if (n < 2 || base === "" || sectionOf(base) !== 1) return [];
  const asked = intentOf(base);
  const firsts = new Set([...(idx.byKeyOrLabel.get(base) ?? []), ...(asked ? idx.byIntent.get(asked) ?? [] : [])]);
  const out = new Set<number>();
  for (const f of firsts) {
    const a = idx.answers[f]!;
    for (const w of [a.key, ...(a.labels ?? [])]) {
      if (sectionOf(w) !== 1) continue; // a marked wording is itself an entry, not a question
      for (const i of idx.byKeyOrLabel.get(normalizeLabel(sectionLabel(w, n))) ?? []) out.add(i);
    }
  }
  return [...out].sort((x, y) => x - y);
}

const DAY_MS = 86_400_000;
const MONTHS = ["jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"];
/** Questions about today or the moment of signing: a date saved for one form is wrong on the next. */
const DATED_NOW = /\b(todays date|current date|signature date|date signed|date of signature|signed on|application date|date of application|date applied)\b/;

/** The calendar date `s` is as UTC milliseconds, or null when it is not exactly one (ISO, M/D/YYYY, "Oct 5, 2026"). */
function parseDate(s: string): number | null {
  const v = s.trim();
  let y: number, m: number, d: number;
  let hit: RegExpMatchArray | null;
  if ((hit = /^(\d{4})-(\d{2})-(\d{2})(?:[T ].*)?$/.exec(v))) [y, m, d] = [+hit[1]!, +hit[2]!, +hit[3]!];
  else if ((hit = /^(\d{1,2})\/(\d{1,2})\/(\d{4})$/.exec(v))) [y, m, d] = [+hit[3]!, +hit[1]!, +hit[2]!];
  else if ((hit = /^([A-Za-z]{3,9})\.? (\d{1,2}),? (\d{4})$/.exec(v))) [y, m, d] = [+hit[3]!, MONTHS.indexOf(hit[1]!.slice(0, 3).toLowerCase()) + 1, +hit[2]!];
  else return null;
  const t = Date.UTC(y, m - 1, d);
  const back = new Date(t);
  return m >= 1 && back.getUTCFullYear() === y && back.getUTCMonth() === m - 1 && back.getUTCDate() === d ? t : null;
}

/**
 * Whether the answer has gone stale for this field. "past": a date that has gone by, for a question that wants
 * a future one (a start date, a deadline, today's date). A note: it changes with the calendar (an intent's
 * staleAfterDays) and was saved longer ago than that, so it is filled for review with its age. null: current.
 * The intents are the field's own, or the answer's wordings' when the field reads as none.
 */
export function ageOf(field: FieldInfo, want: string, answerIntents: ReadonlySet<string> | undefined, a: Answer, value: string[], now: number): "past" | { note: string } | null {
  const keys = want ? [want] : [...(answerIntents ?? [])];
  const intents = keys.flatMap(k => intentByKey(k) ?? []);
  const dated = intents.some(i => i.dated) || DATED_NOW.test(normalizeLabel(`${field.label} ${field.name}`)) || normalizeLabel(field.label) === "date";
  if (dated) {
    const when = parseDate(value.join(" "));
    // Today as the person's own calendar has it, in the UTC-midnight form parseDate gives: an evening in the US is
    // already tomorrow in UTC, and a start date of today is not past.
    const local = new Date(now);
    if (when !== null && when < Date.UTC(local.getFullYear(), local.getMonth(), local.getDate())) return "past";
  }
  const limits = intents.flatMap(i => i.staleAfterDays ?? []);
  if (limits.length === 0) return null;
  const saved = Date.parse(a.updatedAt);
  if (!Number.isFinite(saved)) return { note: "Saved at an unknown time: check it is still right." };
  const days = Math.floor((now - saved) / DAY_MS);
  if (days <= Math.min(...limits)) return null;
  return { note: `Saved ${days} ${days === 1 ? "day" : "days"} ago: check it is still right.` };
}

/** Convert a match result (or null) into a structured FieldProvenance record for diagnostic traces. */
export function provenanceOf(m: Match | null | undefined): FieldProvenance {
  if (!m) return { status: "unmapped" };
  const ambiguous = m.alternative !== undefined || (m.runnerUp !== undefined && Math.abs(m.score - m.runnerUp.score) < 0.05);
  return {
    status: ambiguous ? "ambiguous" : "mapped",
    targetKey: m.answer.key,
    score: Math.round(m.score * 1000) / 1000,
    rule: m.via,
    ...(m.runnerUp ? { runnerUp: { key: m.runnerUp.key, via: m.runnerUp.via, score: Math.round(m.runnerUp.score * 1000) / 1000 } } : {}),
  };
}
