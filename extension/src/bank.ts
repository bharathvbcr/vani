import { type Answer, type Bank, type FieldInfo, type FieldKind, type Sensitivity, CHOICE_KINDS, emptyBank, ownAnswer } from "./types";
import { AUTOCOMPLETE_MEANINGS, autocompleteKey, contactOf, dialCodeOnly, normalizeLabel, signature, tokens } from "./normalize";
import { classify, untouchable } from "./classify";
import { intentOf } from "./intents";
import { personalValueText, personalWording } from "./legal";
import {
  canonicalSection, effectiveEntryIndex, effectiveSection, parseStructuredKey, parseV1EntryMarker, sectionLabel, sectionOf, stripEntryMark, structuredKey,
} from "./sections";

/** Kinds a page-filled value is learned from (FieldInfo.pageFilled): a contact kind or free prose never is. */
const PAGE_LEARNED_KINDS: ReadonlySet<FieldKind> = new Set(["text", "date", "select"]);
/** A choice that only asks for one ("Select One", "-- Choose --"): what a page leaves selected, never an answer. */
const PLACEHOLDER_CHOICE = /^(select|choose|please select|pick|none selected|search|type to search)\b/i;
const placeholderChoice = (v: string): boolean => { const t = v.trim().replace(/^[-\s]+/, ""); return t === "" || PLACEHOLDER_CHOICE.test(t); };

/**
 * Whether the value is the one Review's provider wrote (FieldInfo.aiApplied) and the person has not changed since: a value they
 * changed after the Apply is theirs. mergeCapture stores by it; pendingDiff reads it the same way.
 */
export function providerWrote(f: Pick<FieldInfo, "aiApplied" | "aiValue">, value: readonly string[]): boolean {
  return f.aiApplied === true && (f.aiValue === undefined || sameValueLoose(f.aiValue, value));
}

/**
 * Whether a capture of this value is saved for review rather than as the person's answer: a value Review's provider wrote
 * (ai), one the page filled (page), a model draft, or long free text (job-specific). mergeCapture stores by it; pendingDiff
 * reads it to tell when the person's own value confirms a review answer.
 */
export function savedForReview(f: Pick<FieldInfo, "kind" | "drafted">, value: readonly string[], ai: boolean, page: boolean): boolean {
  return ai || page || f.drafted === true || (!CHOICE_KINDS.has(f.kind) && value.join(" ").length > REVIEW_CHARS);
}

/** Whether an answer already holds this field by its site id (Answer.signatures): a page-filled value never sits beside it. */
function heldBySignature(answers: Record<string, Answer>, sig: string): boolean {
  return sig !== "" && Object.values(answers).some(a => a.signatures.includes(sig));
}

/**
 * Whether a value the page filled itself may be learned (for review): a text, date or select field, whose label, name and
 * autocomplete name no personal subject or self-identification, whose value has no contact shape or guarded subject
 * (legal.ts, the same reading the form review withholds by), and is no placeholder choice. A page's resume parser or saved
 * profile fills names and contact details too; those stay the person's to save.
 */
export function pageLearnable(f: Pick<FieldInfo, "kind" | "label" | "name" | "autocomplete">, value: readonly string[]): boolean {
  if (!PAGE_LEARNED_KINDS.has(f.kind)) return false;
  if (personalWording(f.label) || (f.name !== "" && personalWording(f.name))) return false;
  if (f.autocomplete !== "") {
    const meaning = autocompleteKey(f.autocomplete);
    if (personalWording(f.autocomplete) || (meaning !== "" && personalWording(meaning))) return false;
    if (classify({ kind: f.kind, label: f.autocomplete, name: meaning, autocomplete: f.autocomplete }) !== "standard") return false;
  }
  return value.every(v => !personalValueText(v) && !placeholderChoice(v));
}

/**
 * A host as the disabled list compares it: trimmed, lower case, no trailing dot ("Jobs.Example." is "jobs.example").
 * The browser reports hostnames lower case already; the list is owner-typed or imported, so it is the side that varies.
 */
export function normalizeHost(h: string): string {
  return h.trim().toLowerCase().replace(/\.+$/, "");
}

/** Whether capture is turned off for `host`. An empty host matches nothing. */
export function hostDisabled(bank: Bank, host: string): boolean {
  const want = normalizeHost(host);
  return want !== "" && bank.settings.disabledHosts.some(h => normalizeHost(h) === want);
}

/**
 * The disabled list after the owner ticks (`on`) or unticks `host`, compared as hostDisabled does. Unticking removes
 * every entry that matches under normalisation ("Example.com" and "example.com." both go); ticking adds the
 * normalised host only when no entry already matches.
 */
export function withHostDisabled(hosts: readonly string[], host: string, on: boolean): string[] {
  const want = normalizeHost(host);
  const rest = hosts.filter(h => normalizeHost(h) !== want);
  if (!on) return rest;
  return want === "" || rest.length !== hosts.length ? [...hosts] : [...hosts, want];
}

/** The capture host for answers typed in the popup: never a real site, so no per-site signature is kept. */
export const BASICS_HOST = "vani-basics";

// Bounds: the bank lives in chrome.storage.local (10 MB quota) or the Mac app,
// and is exported as JSON, so every list and string is capped.
export const MAX_ANSWERS = 2000;
/** Why a new answer was not saved at MAX_ANSWERS, worded for the owner (the toast and the popup status carry it). */
export const BANK_FULL = `the answer bank is full (${MAX_ANSWERS} answers). Delete some in the popup to make room.`;
export const MAX_VALUE_CHARS = 10_000;
export const MAX_LABELS = 20;
export const MAX_SIGNATURES = 50;
export const MAX_OPTIONS = 200;
/** Free text longer than this is usually job-specific ("why us?"): kept, filled as a draft. */
export const REVIEW_CHARS = 280;
/**
 * Serialized bank cap (safety bound against memory exhaustion).
 * Chunked native-messaging streaming removes the 1 MB message limit.
 */
export const MAX_BANK_BYTES = 50_000_000;

/**
 * Whether `s` is at most `max` UTF-8 bytes. A string's length is in UTF-16 units, and a unit is 1 to 3 bytes (a
 * surrogate pair is 2 units for 4 bytes), so units <= bytes <= 3 * units: the two ends are decided without encoding.
 */
export function utf8Within(s: string, max: number): boolean {
  if (s.length > max) return false;
  if (s.length * 3 <= max) return true;
  return new TextEncoder().encode(s).length <= max;
}

/** UTF-8 size of the bank as it travels (compact JSON). */
export function bankBytes(bank: Bank): number {
  return new TextEncoder().encode(JSON.stringify(bank)).length;
}

/**
 * Combine two banks without losing either side's answers. Per key the later
 * `updatedAt` wins (ISO strings compare lexically; a tie keeps `base`). Keys
 * on one side only are kept, base first, up to MAX_ANSWERS. Settings: base's
 * captureSelfId, and the union of disabled hosts capped at 500.
 */
export function mergeBanks(base: Bank, incoming: Bank): Bank {
  const answers: Record<string, Answer> = {};
  for (const [k, a] of Object.entries(base.answers)) {
    if (Object.keys(answers).length >= MAX_ANSWERS) break;
    answers[k] = a;
  }
  for (const [k, a] of Object.entries(incoming.answers)) {
    const have = ownAnswer(answers, k);
    if (have) {
      if (a.updatedAt > have.updatedAt) answers[k] = a;
    } else if (Object.keys(answers).length < MAX_ANSWERS) {
      answers[k] = a;
    }
  }
  return {
    version: 2,
    answers,
    settings: {
      captureSelfId: base.settings.captureSelfId,
      disabledHosts: [...new Set([...base.settings.disabledHosts, ...incoming.settings.disabledHosts])].slice(0, 500),
    },
  };
}

export interface CaptureResult {
  bank: Bank;
  added: number;
  updated: number;
  skippedSecret: number;
  skippedSelfId: number;
  skippedEmpty: number;
  /** Rows refused because the bank already holds MAX_ANSWERS answers (see mergeCapture). Absent from a host that predates it. */
  skippedFull?: number;
  /**
   * The rows saved as the person's own answer (added or updated from what they typed), by index into the captured
   * fields. Not a Fill value coming back, a basics removal, a model draft, a provider's value, or a row the bank skipped
   * or refused. The page's
   * fill report claims these as "learned"; a reply without it claims none.
   */
  stored?: number[];
}

/** The key an answer is stored under: structured `(section, entryIndex, baseLabel)` tuple (plain `baseLabel` for unscoped entry 1). */
export function answerKey(f: Pick<FieldInfo, "label" | "autocomplete" | "section" | "entryIndex">): string {
  const sec = effectiveSection(f);
  const n = effectiveEntryIndex(f);
  const ac = n >= 2 ? "" : autocompleteKey(f.autocomplete);
  const base = ac || normalizeLabel(stripEntryMark(f.label));
  if (!base) return "";
  return structuredKey(sec, n, base);
}

/**
 * The meaning of a question, independent of its wording: the intent id when the
 * label reads as exactly one intent, else the autocomplete meaning, else its
 * sorted unique content tokens ("LinkedIn" and "LinkedIn Profile URL" both give
 * "linkedin"). "" when nothing is left to identify it. Kept here, not in
 * normalize.ts: intents.ts imports normalize.ts, so the reverse import is a cycle.
 * Swift's Classifier.conceptKey is held to the same extension/test/vectors/concept.json.
 */
export function conceptKey(label: string, autocomplete: string): string {
  const intent = intentOf(label);
  if (intent) return intent;
  const ac = autocompleteKey(autocomplete);
  if (ac) return ac;
  return [...tokens(label)].sort().join(" ");
}

/** Choice answers and text answers never stand in for each other. */
function kindsCompatible(a: FieldKind, b: FieldKind): boolean {
  return CHOICE_KINDS.has(a) === CHOICE_KINDS.has(b);
}

export interface OwnerIndex {
  /** The answer that already holds this question, under its own key or a sibling wording's. */
  find(f: Pick<FieldInfo, "kind" | "label" | "autocomplete" | "section" | "entryIndex">, sens: Sensitivity): Answer | undefined;
  /** Record an answer stored or changed since the index was built. */
  add(a: Answer): void;
  /** Forget what was built: answers were deleted. */
  invalidate(): void;
  /** conceptKey calls made so far: one per stored wording at build, then one per find. */
  readonly computed: number;
}

/** Extract clean base wording from a stored key or label (handles v2 structured keys and legacy v1 markers). */
function baseWordingOf(w: string): string {
  const parsed = parseStructuredKey(w);
  if (parsed) return parsed.baseLabel;
  return normalizeLabel(stripEntryMark(w));
}

/**
 * Finds the existing answer to a question. The concept map is built once, on the
 * first miss on the exact key, from the key and every wording of each answer (O(N));
 * a lookup is then one map read, however many answers the bank holds. A concept
 * key only counts when non-empty, the kinds are compatible, the sensitivity is
 * equal, and the `(section, entryIndex)` tuple matches. Among several matches the
 * most used wins, then the newest, then the key.
 */
export function ownerIndex(answers: Record<string, Answer>): OwnerIndex {
  let byConcept: Map<string, Set<string>> | null = null;
  let computed = 0;
  const addAnswer = (m: Map<string, Set<string>>, a: Answer) => {
    const aEntry = effectiveEntryIndex(a);
    for (const l of [a.key, ...a.labels]) {
      computed++;
      // Keep concept keys scoped: for entry 1 use the base wording; for entry n>=2 also require matching entryIndex at lookup.
      const base = aEntry >= 2 ? baseWordingOf(l) : (parseStructuredKey(l)?.baseLabel ?? l);
      const c = conceptKey(base, "");
      if (!c) continue;
      const set = m.get(c);
      if (set) set.add(a.key); else m.set(c, new Set([a.key]));
    }
  };
  /** The answer saved as entry `n` under a wording of the question entry 1's owner holds, or undefined. */
  const entryOwner = (f: Pick<FieldInfo, "kind" | "label" | "autocomplete" | "section" | "entryIndex">, sens: Sensitivity, sec: string, n: number): Answer | undefined => {
    const first = index.find({ ...f, label: stripEntryMark(f.label), entryIndex: 1 }, sens);
    if (!first) return undefined;
    let best: Answer | undefined;
    for (const w of [first.key, ...first.labels]) {
      if (sectionOf(normalizeLabel(w)) !== 1 && !parseStructuredKey(w)) continue; // a marked wording is itself an entry, not a question
      const baseW = baseWordingOf(w);
      if (!baseW) continue;
      // Check structured v2 key first, plus legacy v1 key for unmigrated in-memory banks.
      const keysToTry = [structuredKey(sec, n, baseW)];
      if (!sec) keysToTry.push(normalizeLabel(sectionLabel(baseW, n)));
      for (const candidateKey of keysToTry) {
        const a = ownAnswer(answers, candidateKey);
        if (a && a !== first && effectiveSection(a) === sec && effectiveEntryIndex(a) === n
          && a.sensitivity === sens && kindsCompatible(a.kind, f.kind) && (!best || preferred(a, best))) {
          best = a;
        }
      }
    }
    return best;
  };
  const index: OwnerIndex = {
    find(f, sens) {
      const fSec = effectiveSection(f);
      const fEntry = effectiveEntryIndex(f);
      const k = answerKey(f);
      const direct = ownAnswer(answers, k);
      if (direct && effectiveSection(direct) === fSec && effectiveEntryIndex(direct) === fEntry) return direct;
      // Dual-read fallback for unmigrated in-memory v1 banks: check legacy "(vani section N)" key when unscoped.
      if (!fSec && fEntry >= 2) {
        const legacyDirect = ownAnswer(answers, normalizeLabel(sectionLabel(stripEntryMark(f.label), fEntry)));
        if (legacyDirect && effectiveSection(legacyDirect) === "" && effectiveEntryIndex(legacyDirect) === fEntry) return legacyDirect;
      }
      // Entry n of a repeated section is the entry-1 question's other wordings at n: "Degree" at entry 2 is held by
      // "degree type" at entry 2 when entry 1's "Degree" is held by "degree type". Never entry 1's own answer.
      if (fEntry >= 2) {
        const at = entryOwner(f, sens, fSec, fEntry);
        if (at) return at;
      }
      computed++;
      const want = conceptKey(stripEntryMark(f.label), fEntry >= 2 ? "" : f.autocomplete);
      if (!want) return undefined;
      if (!byConcept) {
        byConcept = new Map();
        for (const a of Object.values(answers)) addAnswer(byConcept, a);
      }
      let best: Answer | undefined;
      for (const ck of byConcept.get(want) ?? []) {
        const a = ownAnswer(answers, ck);
        if (!a || a.sensitivity !== sens || !kindsCompatible(a.kind, f.kind)) continue;
        if (effectiveSection(a) !== fSec || effectiveEntryIndex(a) !== fEntry) continue;
        // The stored row is re-classified from its key and every wording joined (parseBank): a
        // wording that would change that reading (to secret, which drops the row, or to self_id)
        // makes no owner.
        const joined = (extra: string[]): Sensitivity => classify({ kind: a.kind, label: [a.key, ...a.labels, ...extra].join(" "), name: "", autocomplete: "" });
        if (joined([f.label]) !== joined([])) continue;
        if (!best || preferred(a, best)) best = a;
      }
      return best;
    },
    add(a) {
      if (byConcept) addAnswer(byConcept, a);
    },
    invalidate() {
      byConcept = null;
    },
    get computed() {
      return computed;
    },
  };
  return index;
}

/** Among answers for one question the most used wins, then the newest, then the key. */
const preferred = (a: Answer, than: Answer): boolean =>
  a.uses > than.uses || (a.uses === than.uses && (a.updatedAt > than.updatedAt || (a.updatedAt === than.updatedAt && a.key < than.key)));

/** One-shot owner lookup; callers that look up many fields keep an ownerIndex instead. */
export function findOwner(bank: Bank, f: Pick<FieldInfo, "kind" | "label" | "autocomplete" | "section" | "entryIndex">, sens: Sensitivity): Answer | undefined {
  return ownerIndex(bank.answers).find(f, sens);
}

function clip(xs: string[], n: number): string[] {
  return xs.slice(0, n);
}

/**
 * A new value that is only dialling codes does not replace a saved answer that
 * says more. job-boards.greenhouse.io's Country shows just "+1" once United
 * States is chosen; saving that over "United States" would leave the next form
 * nothing to choose from. Where "+1" is all there is, it is kept as the answer.
 */
/** A question whose answer may be a bare dialling code: a code, prefix or phone-country picker. */
const CODE_QUESTION = /\b(code|dial|dialing|dialling|calling|prefix|phone|telephone|mobile|tel)\b/;

/**
 * A value that is only dialling codes, captured from a question that does not
 * ask for a code: job-boards.greenhouse.io's Country shows "+1" once a country is
 * chosen, which says nothing about which one. Never stored or sent.
 */
export function bareCodeOutOfPlace(label: string, value: readonly string[]): boolean {
  return value.length > 0 && value.every(dialCodeOnly) && !CODE_QUESTION.test(normalizeLabel(label));
}

export function keepsSaved(saved: readonly string[], value: readonly string[]): boolean {
  return value.length > 0 && value.every(dialCodeOnly) && !saved.every(dialCodeOnly);
}

/**
 * The answer Review's Apply copied into this field (FieldInfo.answerOf), when it still holds exactly this value and
 * would own this wording under ownerIndex's rules (same sensitivity, compatible kinds, and the wording does not change
 * how the answer is classified). A hint that fails any of these is ignored, and the field is saved as any other.
 */
function hintedOwner(answers: Record<string, Answer>, f: FieldInfo, sens: Sensitivity, value: readonly string[]): Answer | undefined {
  if (typeof f.answerOf !== "string" || f.answerOf === "" || f.answerOf.length > MAX_VALUE_CHARS) return undefined;
  // An answer already stored under this wording's own key holds the question: it is updated as any capture would,
  // or this wording would end up on two answers and Fill would pick between them.
  const direct = ownAnswer(answers, answerKey(f));
  if (direct && direct.key !== f.answerOf) return undefined;
  const a = ownAnswer(answers, f.answerOf);
  if (!a || a.sensitivity !== sens || !kindsCompatible(a.kind, f.kind)) return undefined;
  const norm = (v: readonly string[]): string => v.map(s => s.trim().toLowerCase()).join("\u0000");
  if (norm(a.value) !== norm(value)) return undefined;
  const joined = (extra: string[]): Sensitivity => classify({ kind: a.kind, label: [a.key, ...a.labels, ...extra].join(" "), name: "", autocomplete: "" });
  return joined([f.label]) === joined([]) ? a : undefined;
}

/**
 * Whether a confident answer already claims this field's question the way Fill weighs a claim (match.walk's "direct"
 * candidates): its exact wording, its intent, or its contact basic. Among those Fill takes the newest, so a review row
 * saved beside it for an AI value would replace the person's answer on every form that asks this question.
 */
function confidentClaim(answers: Record<string, Answer>, f: Pick<FieldInfo, "label" | "autocomplete">): boolean {
  const label = normalizeLabel(f.label);
  const want = intentOf(f.label);
  const contact = want ? "" : autocompleteKey(f.autocomplete) || contactOf(f.label);
  const contactOfWord = (w: string): string => contactOf(w) || (AUTOCOMPLETE_MEANINGS.has(w) ? w : "");
  return Object.values(answers).some(a => !a.review && [a.key, ...a.labels].some(w =>
    (label !== "" && w === label) || (want !== "" && intentOf(w) === want) || (contact !== "" && contactOfWord(w) === contact)));
}

/** Equal values, ignoring case and outer spaces. */
function sameValueLoose(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((v, i) => v.trim().toLowerCase() === (b[i] ?? "").trim().toLowerCase());
}

function addUnique(list: string[], item: string, cap: number): string[] {
  if (!item || list.includes(item)) return list;
  const out = [...list, item];
  return out.length > cap ? out.slice(out.length - cap) : out; // keep the newest
}

/**
 * Merge the fields of a submitted (or saved) form into the bank. A new value
 * replaces the old one: the latest answer is the one the user means now.
 * Secret fields are never stored; self-id fields only when enabled.
 */
/**
 * Make `answer` the only holder of the host|id signature `sig`: one host|id names one question.
 */
function takeSignature(answers: Record<string, Answer>, answer: string, sig: string): void {
  for (const [k, a] of Object.entries(answers)) {
    if (k !== answer && a.signatures.includes(sig)) answers[k] = { ...a, signatures: a.signatures.filter(s => s !== sig) };
  }
}

/**
 * What a submitted form teaches about a field whose value is still exactly what Fill wrote: the person looked at the
 * application, sent it, and left that answer, so this site's id for the field now names it (the next Fill matches it
 * by signature, a confident match) and its wording joins the answer when no other answer holds it. Returns the answer
 * as changed, or undefined when nothing was learned: a review answer (long-text draft), a sensitivity other than
 * standard, a value Review's provider or a draft wrote, an answer that cannot take this field's kind (an embedding's
 * reading across choice and text), or a field with no stable id. Learning is not typing: no use is counted and the
 * timestamp stays, so submitting twice changes nothing the second time.
 */
function learnFromSubmit(answers: Record<string, Answer>, f: FieldInfo, host: string, sens: Sensitivity): Answer | undefined {
  const by = f.filledBy;
  if (!by || sens !== "standard" || f.aiApplied === true || f.drafted === true) return undefined;
  const a = ownAnswer(answers, by.key);
  if (!a || a.review || a.sensitivity !== "standard") return undefined;
  if (by.meaning === true && !kindsCompatible(a.kind, f.kind)) return undefined;
  const sig = signature(host, f);
  if (!sig) return undefined;
  const label = normalizeLabel(f.label);
  // A wording another answer holds stays with it, and a wording that would change how this answer is classified is not added.
  const wordingFree = label !== "" && label.length <= MAX_VALUE_CHARS && !a.labels.includes(label) && a.key !== label
    && !Object.values(answers).some(o => o.key === label || o.labels.includes(label))
    && classify({ kind: a.kind, label: [a.key, ...a.labels, label].join(" "), name: "", autocomplete: "" }) === "standard";
  const hasSig = a.signatures.includes(sig);
  if (hasSig && !wordingFree) return undefined;
  const next: Answer = {
    ...a,
    signatures: hasSig ? a.signatures : addUnique(a.signatures, sig, MAX_SIGNATURES),
    labels: wordingFree ? addUnique(a.labels, label, MAX_LABELS) : a.labels,
  };
  answers[a.key] = next;
  takeSignature(answers, a.key, sig);
  return next;
}

export function mergeCapture(bank: Bank, fields: FieldInfo[], host: string, now: Date, postingKey: string | null = null, submitted = false): CaptureResult {
  const out: Bank = { ...bank, answers: { ...bank.answers } };
  const res: CaptureResult = { bank: out, added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, stored: [] };
  const owners = ownerIndex(out.answers);
  for (const [i, f] of fields.entries()) {
    if (f.kind === "password") { res.skippedSecret++; continue; }
    if (untouchable(f.kind)) continue;
    const sens = classify(f);
    if (sens === "secret") { res.skippedSecret++; continue; }
    if (sens === "self_id" && !bank.settings.captureSelfId) { res.skippedSelfId++; continue; }
    const value = clip(f.value.map(v => v.trim()).filter(Boolean), MAX_OPTIONS).map(v => v.slice(0, MAX_VALUE_CHARS));
    // An unchecked single checkbox reads "no": that is an answer, but an
    // empty text box is not. When saving basics, an empty value means the
    // user explicitly cleared that basic: remove it and related wordings.
    if (value.length === 0) {
      if (host === BASICS_HOST) {
        const key = answerKey(f);
        const want = intentOf(f.label);
        let removed = false;
        if (ownAnswer(out.answers, key)) {
          delete out.answers[key];
          removed = true;
        }
        if (want) {
          for (const [k, a] of Object.entries(out.answers)) {
            if ([a.key, ...a.labels].some(l => intentOf(l) === want)) {
              delete out.answers[k];
              removed = true;
            }
          }
        }
        if (removed) { res.updated++; owners.invalidate(); }
      } else {
        res.skippedEmpty++;
      }
      continue;
    }
    const key = answerKey(f);
    if (key.length < 2) { res.skippedEmpty++; continue; }
    if (bareCodeOutOfPlace(f.label, value)) { res.skippedEmpty++; continue; }
    // A value Review's provider wrote (FieldInfo.aiApplied) is saved only under this wording's own key, for review: never
    // into a confident answer, and never into a sibling wording's answer, which may be the person's answer elsewhere.
    // A value the person changed after the Apply is theirs: it is saved as any typed answer.
    const ai = providerWrote(f, value);
    // A Save sent only to confirm a review answer (FieldInfo.confirms) lands only while that answer is still the one it saw: one
    // the person edited or deleted meanwhile (in the Mac app) is left as it is, and nothing else is created in its place.
    // It changes exactly that row (review off, one more use, the field's site id): no other answer, wording or intent.
    if (f.confirms !== undefined) {
      const c = f.confirms;
      const cur = typeof c.key === "string" ? ownAnswer(out.answers, c.key) : undefined;
      if (!cur || !cur.review || !Array.isArray(c.value)) continue;
      const eq = (x: readonly string[], y: readonly string[]) => x.length === y.length && x.every((v, j) => v === y[j]);
      // The field still holds what was confirmed, and is the person's own value (pendingDiff's confirms, checked again here).
      if (!eq(cur.value, c.value) || !eq(value, c.value) || ai || f.pageFilled === true || f.filledBy !== undefined || savedForReview(f, value, false, false)) continue;
      const sig = signature(host, f);
      // The site id joins this row only when no other answer holds it: a confirmation never moves it off another answer.
      const sigFree = sig !== "" && !Object.values(out.answers).some(o => o.key !== cur.key && o.signatures.includes(sig));
      const next: Answer = { ...cur, review: false, uses: cur.uses + 1, updatedAt: now.toISOString(), signatures: sigFree ? addUnique(cur.signatures, sig, MAX_SIGNATURES) : cur.signatures };
      out.answers[cur.key] = next;
      owners.add(next);
      res.updated++;
      res.stored!.push(i);
      continue;
    }
    // A value the page put there itself (FieldInfo.pageFilled): learned for review only, and only where nothing answers the question
    // yet (no answer under this key, a sibling wording's, its concept or a hint). It never changes an answer the person gave.
    const page = f.pageFilled === true && !ai && f.filledBy === undefined;
    if (page && (!pageLearnable(f, value) || sens !== "standard" || heldBySignature(out.answers, signature(host, f)) || ownAnswer(out.answers, key) || owners.find(f, sens) || hintedOwner(out.answers, f, sens, value))) continue;
    if (ai && confidentClaim(out.answers, f)) continue;
    // Nor beside a confident answer that owns the question by concept (a reworded "favourite language"): Fill takes the
    // newest of those, so a review row here would push the person's answer aside on other forms.
    if (ai) { const o = owners.find(f, sens); if (o && !o.review) continue; }
    const own = ai ? ownAnswer(out.answers, key) : undefined;
    // The own key can be the autocomplete meaning, which the wording checks above do not see: a confident answer there stays.
    if (own && !own.review) continue;
    // The answer that already holds this question, under this key or a sibling
    // wording's ("LinkedIn" / "LinkedIn Profile URL"): stored into, never renamed.
    const hinted = ai ? undefined : hintedOwner(out.answers, f, sens, value);
    const prev = ai ? own : hinted ?? owners.find(f, sens);
    const target = prev?.key ?? key;
    // The value is still what Fill wrote: Vani's own fill coming back, not the user answering. It entrenches
    // nothing (no use, wording, signature, timestamp or propagation), lands only on the answer that filled
    // it, and a fill that was for review leaves that answer marked for review, unless it was yellow only for an
    // embedding's reading of the field (filledBy.meaning): that says nothing about the answer itself.
    if (f.filledBy) {
      // A submitted form with the field left as Fill wrote it: learned instead of marked for review (the person saw it
      // and sent it). Only the final submit says so; any other capture entrenches nothing.
      const learned = submitted ? learnFromSubmit(out.answers, f, host, sens) : undefined;
      if (learned) { owners.add(learned); res.updated++; continue; }
      if (prev && prev.key === f.filledBy.key && f.filledBy.review && f.filledBy.meaning !== true && !prev.review) {
        out.answers[prev.key] = { ...prev, review: true };
        res.updated++;
      }
      continue;
    }
    if (prev && keepsSaved(prev.value, value)) continue;
    // The bank-full rule: at MAX_ANSWERS a new question is refused and counted in skippedFull, never evicting an
    // older answer to make room (which answer is "least wanted" is the owner's call: they delete rows in the popup).
    if (!prev && Object.keys(out.answers).length >= MAX_ANSWERS) { res.skippedFull = (res.skippedFull ?? 0) + 1; continue; }
    const label = normalizeLabel(stripEntryMark(f.label));
    const fSec = effectiveSection(f);
    const fEntry = effectiveEntryIndex(f);
    const aSec = fSec || prev?.section;
    const aEntry = fSec || fEntry >= 2 ? fEntry : prev?.entryIndex;
    // An AI value takes no site id: the answer holding it is the person's (one host|id names one question, below).
    // Nor a page-filled value: a site id names its question for good, and that is the person's to settle.
    const sig = ai || page ? "" : signature(host, f);
    // Long free text is job-specific, and a model draft is never a confident
    // answer however short: both are filled next time only as drafts to review.
    // An AI value is for review on any posting: it is the provider's reading of the saved answers, not this job's essay.
    // A page-filled value is for review on any posting: the page's reading of the person (a resume parser), not this job's essay.
    const long = savedForReview(f, value, ai, page);
    const bound = long && !ai && !page ? (postingKey || prev?.postingKey) : undefined;
    const next: Answer = {
      key: target,
      labels: addUnique(prev?.labels ?? [], label, MAX_LABELS),
      kind: f.kind,
      value,
      sensitivity: sens,
      signatures: addUnique(prev?.signatures ?? [], sig, MAX_SIGNATURES),
      uses: (prev?.uses ?? 0) + 1,
      fills: prev?.fills ?? 0,
      updatedAt: now.toISOString(),
      review: long,
      ...(bound ? { postingKey: bound } : {}),
      ...(aSec ? { section: aSec } : {}),
      ...(aEntry !== undefined ? { entryIndex: aEntry } : {}),
    };
    out.answers[target] = next;
    owners.add(next);
    if (prev) res.updated++; else res.added++;
    // A model draft, a provider's value or one the page filled is saved for review, not as the person's answer: no "learned"
    // row says the question was answered (vani autofill issues keeps showing it until the person confirms it).
    if (!ai && !page && f.drafted !== true) res.stored!.push(i);

    // Review's copy took this wording for the hinted answer: no other answer keeps it, or Fill would find two holders.
    if (hinted && label) {
      let moved = false;
      for (const [k, a] of Object.entries(out.answers)) {
        if (k !== target && a.labels.includes(label)) { out.answers[k] = { ...a, labels: a.labels.filter(l => l !== label) }; moved = true; }
      }
      if (moved) owners.invalidate();
    }

    // One host|id names one question: the answer that just took the signature is its only holder.
    if (sig) takeSignature(out.answers, target, sig);

    // Every other answer that shares this intent (a basic or a captured wording) takes the new value. Not an AI value.
    // Never propagate across different canonical sections or entry indices.
    const want = ai || page ? "" : intentOf(stripEntryMark(f.label));
    if (want) {
      for (const [k, a] of Object.entries(out.answers)) {
        if (k !== target && effectiveSection(a) === fSec && effectiveEntryIndex(a) === fEntry
          && [baseWordingOf(a.key), ...a.labels].some(l => intentOf(l) === want)) {
          out.answers[k] = {
            ...a,
            value,
            updatedAt: now.toISOString(),
            review: host === BASICS_HOST ? false : long,
          };
        }
      }
    }
  }
  return res;
}

export interface CaptureDelta {
  upsert: Answer[];
  deleteKeys: string[];
  counts: Omit<CaptureResult, "bank">;
}

/**
 * Computes the minimal delta (upsert and deleteKeys) for granular row-level patching.
 */
export function mergeCaptureDelta(bank: Bank, fields: FieldInfo[], host: string, now: Date, postingKey: string | null = null, submitted = false): CaptureDelta {
  const result = mergeCapture(bank, fields, host, now, postingKey, submitted);
  const upsert: Answer[] = [];
  const deleteKeys: string[] = [];
  for (const [k, a] of Object.entries(result.bank.answers)) {
    if (ownAnswer(bank.answers, k) !== a) {
      upsert.push(a);
    }
  }
  for (const k of Object.keys(bank.answers)) {
    if (!ownAnswer(result.bank.answers, k)) {
      deleteKeys.push(k);
    }
  }
  const { bank: _, ...counts } = result;
  return { upsert, deleteKeys, counts };
}

const KINDS: ReadonlySet<string> = new Set<FieldKind>([
  "text", "email", "tel", "url", "number", "date", "textarea", "select", "radio", "checkbox", "file", "password", "hidden", "other",
]);

function isStrArray(x: unknown, cap: number): x is string[] {
  return Array.isArray(x) && x.length <= cap && x.every(s => typeof s === "string" && s.length <= MAX_VALUE_CHARS);
}

/** Merge two migrated answers that collapsed onto the same Bank v2 key (e.g. legacy "section 2" and "vani section 2"). */
function mergeMigratedAnswer(existing: Answer, incoming: Answer): Answer {
  const incomingWins = incoming.updatedAt > existing.updatedAt
    || (incoming.updatedAt === existing.updatedAt && incoming.uses > existing.uses);
  const win = incomingWins ? incoming : existing;
  const lose = incomingWins ? existing : incoming;
  let labels = [...win.labels];
  for (const l of lose.labels) labels = addUnique(labels, l, MAX_LABELS);
  let signatures = [...win.signatures];
  for (const s of lose.signatures) signatures = addUnique(signatures, s, MAX_SIGNATURES);
  return {
    ...win,
    labels,
    signatures,
    uses: Math.max(win.uses, lose.uses),
    fills: Math.max(win.fills, lose.fills),
  };
}

/**
 * Deterministically migrate a single Bank v1 answer (possibly carrying `vani section N` or legacy `section N` markers)
 * into a Bank v2 structured Answer.
 */
export function migrateV1Answer(ans: Answer): Answer {
  const marker = parseV1EntryMarker(ans.key);
  if (marker && marker.base.length >= 2) {
    const newKey = structuredKey("", marker.n, marker.base);
    let cleanLabels: string[] = [];
    for (const l of ans.labels) {
      const lm = parseV1EntryMarker(normalizeLabel(l));
      const clean = lm && lm.base.length >= 2 ? lm.base : normalizeLabel(stripEntryMark(l));
      if (clean) cleanLabels = addUnique(cleanLabels, clean, MAX_LABELS);
    }
    if (cleanLabels.length === 0) cleanLabels = [marker.base];
    return {
      ...ans,
      key: newKey,
      labels: cleanLabels,
      entryIndex: marker.n,
    };
  }
  return ans;
}

/**
 * Reversible downgrade from Bank v2 to a Bank v1 JSON-serializable object, so older extension or macOS host builds
 * can still read exported data without corruption during rollout.
 */
export function downgradeBankToV1(bank: Bank): { version: 1; answers: Record<string, Omit<Answer, "section" | "entryIndex">>; settings: Bank["settings"] } {
  const answers: Record<string, Omit<Answer, "section" | "entryIndex">> = {};
  for (const key of Object.keys(bank.answers).sort()) {
    const a = bank.answers[key]!;
    const parsed = parseStructuredKey(a.key);
    const sec = effectiveSection(a);
    const n = effectiveEntryIndex(a);
    let v1Key = a.key;
    let v1Labels = [...a.labels];
    if (parsed) {
      const baseWithSec = sec ? normalizeLabel(`${sec.replace(/_/g, " ")} ${parsed.baseLabel}`) : parsed.baseLabel;
      v1Key = normalizeLabel(sectionLabel(baseWithSec, n));
      v1Labels = a.labels.map(l => normalizeLabel(sectionLabel(sec ? `${sec.replace(/_/g, " ")} ${l}` : l, n)));
      if (v1Labels.length === 0) v1Labels = [v1Key];
    }
    const { section: _s, entryIndex: _e, ...rest } = a;
    answers[v1Key] = { ...rest, key: v1Key, labels: v1Labels };
  }
  return { version: 1, answers, settings: { ...bank.settings, disabledHosts: [...bank.settings.disabledHosts] } };
}

/**
 * Parse an exported bank strictly. Dual-reads Bank v1 (deterministically migrating to v2) and Bank v2.
 * Anything malformed is refused whole, never half-imported; a secret-looking answer in the file is dropped
 * (and counted), because a hand-edited export must not smuggle in what capture refuses.
 */
export function parseBank(json: string): { bank: Bank; droppedSecret: number } {
  if (!utf8Within(json, MAX_BANK_BYTES)) throw new Error(`bank file is larger than ${MAX_BANK_BYTES} bytes`);
  const raw: unknown = JSON.parse(json);
  if (!raw || typeof raw !== "object") throw new Error("bank is not an object");
  const r = raw as Record<string, unknown>;
  if (r.version !== 1 && r.version !== 2) throw new Error(`bank version ${String(r.version)}, want 1 or 2`);
  const isV1 = r.version === 1;
  const answers = r.answers;
  if (!answers || typeof answers !== "object" || Array.isArray(answers)) throw new Error("bank.answers is not an object");
  const entries = Object.entries(answers as Record<string, unknown>);
  if (entries.length > MAX_ANSWERS) throw new Error(`bank has ${entries.length} answers, max ${MAX_ANSWERS}`);
  const bank = emptyBank();
  const s = r.settings as Record<string, unknown> | undefined;
  if (s && typeof s === "object") {
    bank.settings.captureSelfId = s.captureSelfId === true;
    if (isStrArray(s.disabledHosts, 500)) bank.settings.disabledHosts = s.disabledHosts;
  }
  let droppedSecret = 0;
  // Sort keys so v1 -> v2 migration and error messages are completely deterministic.
  for (const [key, v] of entries.sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))) {
    const a = v as Record<string, unknown>;
    if (!a || typeof a !== "object" || a.key !== key || typeof key !== "string" || key.length < 2 || key.length > 200) {
      throw new Error(`answer ${JSON.stringify(key).slice(0, 60)} is malformed`);
    }
    // Answers live in a plain object. Assigning "__proto__" would swap its prototype, so that one key is refused
    // (normalizeLabel never produces it). "constructor" and "prototype" are ordinary own keys; readers reach them
    // through ownAnswer, which never answers an absent key with an Object.prototype member.
    if (key === "__proto__") throw new Error(`answer key ${JSON.stringify(key)} is not allowed`);
    if (typeof a.kind !== "string" || !KINDS.has(a.kind)) throw new Error(`answer ${key}: unknown kind`);
    if (!isStrArray(a.value, MAX_OPTIONS) || !isStrArray(a.labels, MAX_LABELS) || !isStrArray(a.signatures, MAX_SIGNATURES)) {
      throw new Error(`answer ${key}: value, labels or signatures malformed`);
    }
    const sens = classify({ kind: a.kind as FieldKind, label: [key, ...(a.labels as string[])].join(" "), name: "", autocomplete: "" });
    if (sens === "secret") { droppedSecret++; continue; }
    let section: string | undefined;
    let entryIndex: number | undefined;
    if (!isV1) {
      if (a.section !== undefined) {
        if (typeof a.section !== "string" || a.section.length > 64) throw new Error(`answer ${key}: section malformed`);
        const normSec = canonicalSection(a.section);
        if (normSec) section = normSec;
      }
      if (a.entryIndex !== undefined) {
        if (typeof a.entryIndex !== "number" || !Number.isSafeInteger(a.entryIndex) || a.entryIndex < 1 || a.entryIndex > 99) {
          throw new Error(`answer ${key}: entryIndex malformed`);
        }
        entryIndex = a.entryIndex;
      }
      const parsed = parseStructuredKey(key);
      if (parsed) {
        if (!section && parsed.section) section = canonicalSection(parsed.section);
        if (entryIndex === undefined) entryIndex = parsed.entryIndex;
      }
    }
    let ans: Answer = {
      key,
      labels: a.labels as string[],
      kind: a.kind as FieldKind,
      value: a.value as string[],
      sensitivity: sens,
      signatures: a.signatures as string[],
      uses: Number.isSafeInteger(a.uses) && (a.uses as number) >= 0 ? (a.uses as number) : 0,
      fills: Number.isSafeInteger(a.fills) && (a.fills as number) >= 0 ? (a.fills as number) : 0,
      updatedAt: typeof a.updatedAt === "string" ? a.updatedAt.slice(0, 40) : new Date(0).toISOString(),
      review: a.review === true,
      ...(typeof a.postingKey === "string" && a.postingKey.length > 0 && a.postingKey.length <= 2048 && !/[\u0000-\u001f]/.test(a.postingKey) ? { postingKey: a.postingKey } : {}),
      ...(section ? { section } : {}),
      ...(entryIndex !== undefined ? { entryIndex } : {}),
    };
    if (isV1) ans = migrateV1Answer(ans);
    const existing = ownAnswer(bank.answers, ans.key);
    bank.answers[ans.key] = existing ? mergeMigratedAnswer(existing, ans) : ans;
  }
  const bytes = bankBytes(bank);
  if (bytes > MAX_BANK_BYTES) throw new Error(`bank is ${bytes} bytes, max ${MAX_BANK_BYTES}`);
  return { bank, droppedSecret };
}

export function exportBank(bank: Bank): string {
  return JSON.stringify(bank, null, 2);
}
