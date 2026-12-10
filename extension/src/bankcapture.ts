import { type Answer, type Bank, type FieldInfo, type FieldKind, type Sensitivity, CHOICE_KINDS, emptyBank, ownAnswer } from "./types";
import { AUTOCOMPLETE_MEANINGS, autocompleteKey, contactOf, dialCodeOnly, normalizeLabel, signature, tokens } from "./normalize";
import { classify, untouchable } from "./classify";
import { intentOf } from "./intents";
import { personalValueText, personalWording } from "./legal";
import { sectionLabel, sectionOf, stripEntryMark } from "./sections";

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

import { BANK_FULL, BASICS_HOST, MAX_ANSWERS, MAX_VALUE_CHARS, answerKey, hostDisabled, normalizeHost } from "./bankcore";
export { BANK_FULL, BASICS_HOST, MAX_ANSWERS, MAX_VALUE_CHARS, answerKey, hostDisabled, normalizeHost };

export const MAX_LABELS = 20;
export const MAX_SIGNATURES = 50;
export const MAX_OPTIONS = 200;
/** Free text longer than this is usually job-specific ("why us?"): kept, filled as a draft. */
export const REVIEW_CHARS = 280;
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

/** The key an answer is stored under: the autocomplete meaning if any, else the label. */
// answerKey moved to bankcore.ts and re-exported above.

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
  find(f: Pick<FieldInfo, "kind" | "label" | "autocomplete">, sens: Sensitivity): Answer | undefined;
  /** Record an answer stored or changed since the index was built. */
  add(a: Answer): void;
  /** Forget what was built: answers were deleted. */
  invalidate(): void;
  /** conceptKey calls made so far: one per stored wording at build, then one per find. */
  readonly computed: number;
}

/**
 * Finds the existing answer to a question. The concept map is built once, on the
 * first miss on the exact key, from the key and every wording of each answer (O(N));
 * a lookup is then one map read, however many answers the bank holds. A concept
 * key only counts when non-empty, the kinds are compatible and the sensitivity is
 * equal. Among several matches the most used wins, then the newest, then the key.
 */
export function ownerIndex(answers: Record<string, Answer>): OwnerIndex {
  let byConcept: Map<string, Set<string>> | null = null;
  let computed = 0;
  const addAnswer = (m: Map<string, Set<string>>, a: Answer) => {
    for (const l of [a.key, ...a.labels]) {
      computed++;
      const c = conceptKey(l, "");
      if (!c) continue;
      const set = m.get(c);
      if (set) set.add(a.key); else m.set(c, new Set([a.key]));
    }
  };
  /** The answer saved as entry `n` under a wording of the question entry 1's owner holds, or undefined. */
  const entryOwner = (f: Pick<FieldInfo, "kind" | "label" | "autocomplete">, sens: Sensitivity, n: number): Answer | undefined => {
    const first = index.find({ ...f, label: stripEntryMark(f.label) }, sens);
    if (!first) return undefined;
    let best: Answer | undefined;
    for (const w of [first.key, ...first.labels]) {
      if (sectionOf(normalizeLabel(w)) !== 1) continue; // a marked wording is itself an entry, not a question
      const a = ownAnswer(answers, normalizeLabel(sectionLabel(w, n)));
      if (a && a !== first && a.sensitivity === sens && kindsCompatible(a.kind, f.kind) && (!best || preferred(a, best))) best = a;
    }
    return best;
  };
  const index: OwnerIndex = {
    find(f, sens) {
      const direct = ownAnswer(answers, answerKey(f));
      if (direct) return direct;
      // Entry n of a repeated section is the entry-1 question's other wordings at n: "Degree (vani section 2)" is held by
      // "degree type vani section 2" when entry 1's "Degree" is held by "degree type". Never entry 1's own answer.
      const n = sectionOf(normalizeLabel(f.label));
      if (n >= 2) {
        const at = entryOwner(f, sens, n);
        if (at) return at;
      }
      computed++;
      const want = conceptKey(f.label, f.autocomplete);
      if (!want) return undefined;
      if (!byConcept) {
        byConcept = new Map();
        for (const a of Object.values(answers)) addAnswer(byConcept, a);
      }
      let best: Answer | undefined;
      for (const k of byConcept.get(want) ?? []) {
        const a = ownAnswer(answers, k);
        if (!a || a.sensitivity !== sens || !kindsCompatible(a.kind, f.kind)) continue;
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
export function findOwner(bank: Bank, f: Pick<FieldInfo, "kind" | "label" | "autocomplete">, sens: Sensitivity): Answer | undefined {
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
    const label = normalizeLabel(f.label);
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
    const want = ai || page ? "" : intentOf(f.label);
    if (want) {
      for (const [k, a] of Object.entries(out.answers)) {
        if (k !== target && [a.key, ...a.labels].some(l => intentOf(l) === want)) {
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
