// Fill's on-device embedding phase (Tessl EmbeddingGemma through the Mac app's `similar` op and
// `vani answers similar`). Three uses, all of them only annotations of a match the walk in match.ts
// itself produces, and every one of them yellow unless it settles a doubt the site's own id answers:
//
// 1. A field whose site id names one saved answer and whose exact wording names another
//    (match.ts `alternative`): when the two wordings read alike at the calibrated "likely" tier,
//    the id's answer fills, as before. Anything else keeps today's yellow match: a cosine says
//    nothing reliable about "different" (2 of 52 true rewordings in the calibration fixture
//    score under PossibleCos).
// 2. A field with no saved answer: when exactly one saved answer has a wording that reads alike
//    ("likely"), that answer fills, yellow, with a note naming the wording.
// 3. A saved choice that is none of a field's options: the option that reads most alike fills,
//    yellow, when it is close enough and clearly ahead of the next (OPTION_MIN_COS, OPTION_MARGIN).
//    The value is sent as a private request: embedded and then forgotten, never cached on disk.
//
// Work authorization, immigration, agreements, self-identification, secrets, contact basics and
// essays never reach an embedding (similarAllowed), on either side. Labels and saved wordings are
// sent without values; a check that could not run says so and changes nothing.
import { clean, clip, isRecord } from "./guards";
import { heldReview, matchField, refusalOf } from "./match";
import { MAX_SIMILAR_TEXT, MAX_SIMILAR_TEXTS } from "./messages";
import { contactOf, normalizeLabel } from "./normalize";
import { classify } from "./classify";
import { motivationEssay } from "./intents";
import { jarvisKeyOf } from "./contacts";
import type { Answer, Bank, FieldInfo, Match } from "./types";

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
export function legalWording(s: string): boolean {
  const n = normalizeLabel(s);
  if (LEGAL.test(n) || LEGAL_CASED.test(s)) return true;
  return GUARD.some(re => re.test(s) || re.test(n));
}

/** `semantic.LikelyCos`: the label pairs asked for are at least this close; the host's tier (with its lexical veto) decides. */
export const LIKELY_COS = 0.95;
/**
 * Option picks (use 3), read off extension/test/vectors/option-picks.json (synthetic: 37 values and option lists) on
 * embeddinggemma-2: the best option needs this cosine and this lead over the second. On that fixture the rule picks
 * 0 wrong options; the cutoffs were chosen on the same fixture, so nothing is held out (TestRealOptionPicks).
 */
export const OPTION_MIN_COS = 0.85;
export const OPTION_MARGIN = 0.05;
/** Page labels per request, and option requests per Fill (before Fill and while it opens lists, together). */
export const MAX_PAGE_LABELS = 80;
export const MAX_OPTION_ASKS = 8;
/** The phase before Fill writes anything; a request past it is not waited for, and its late reply is dropped. */
export const SIMILAR_PHASE_MS = 10_000;
/** One option request made while a list is open (the list stays open meanwhile). */
export const OPTION_ASK_MS = 8_000;
/** The most pairs a reply may carry (the host's own bound). */
export const MAX_SIMILAR_PAIRS = 5000;

export interface SimilarRequest { texts: string[]; split: number; private: boolean; minCos: number }
export type AskSimilar = (req: SimilarRequest) => Promise<unknown>;
export interface SimPair { a: number; b: number; cos: number; tier: "likely" | "possible" }
export type SimReading = { state: "available"; pairs: SimPair[] } | { state: "down"; reason: string };

const down = (reason: string): SimReading => ({ state: "down", reason: clip(clean(reason), 200) || "the check did not run" });
const exactInt = (x: unknown): x is number => typeof x === "number" && Number.isInteger(x);

/**
 * The host's reply to `req` as a reading. Only a reply that says it ran, for this split, private when asked to be, with every
 * pair across the split and inside the texts sent, is "available"; every other shape is "down", never a throw and never
 * "no pairs".
 */
export function parseSimilar(x: unknown, req: SimilarRequest): SimReading {
  if (!isRecord(x)) return down("no reply");
  if (typeof x.error === "string") return down(x.error);
  if (x.available !== true) return down(typeof x.reason === "string" ? x.reason : "the check did not run");
  if (x.split !== req.split) return down("the reply was not for this request");
  if (req.private && x.private !== true) return down("the reply did not say it kept the request private");
  if (!Array.isArray(x.pairs) || x.pairs.length > MAX_SIMILAR_PAIRS) return down("the reply had no usable pairs");
  const pairs: SimPair[] = [];
  for (const p of x.pairs) {
    if (!isRecord(p) || !exactInt(p.a) || !exactInt(p.b) || p.a < 0 || p.a >= req.split || p.b < req.split || p.b >= req.texts.length) {
      return down("the reply named a pair that was not asked for");
    }
    if (typeof p.cos !== "number" || !Number.isFinite(p.cos) || p.cos < -1 || p.cos > 1 || (p.tier !== "likely" && p.tier !== "possible")) {
      return down("the reply named a pair that was not asked for");
    }
    pairs.push({ a: p.a, b: p.b, cos: p.cos, tier: p.tier });
  }
  return { state: "available", pairs };
}

/** A text as it is sent: one line, at most MAX_SIMILAR_TEXT characters; "" when nothing is left. */
export function simText(s: string): string {
  return clip(clean(s), MAX_SIMILAR_TEXT);
}

/**
 * Whether a field may be matched or settled by an embedding at all: a standard question that is not legal, not a contact
 * basic (Jarvis owns those), not an essay, not a file or a password.
 */
export function similarAllowed(info: FieldInfo): boolean {
  if (info.kind === "file" || info.kind === "password" || info.kind === "hidden") return false;
  if (classify(info) !== "standard") return false;
  if (normalizeLabel(info.label) === "" || legalWording(info.label) || motivationEssay(info.label)) return false;
  return jarvisKeyOf(info) === "" && contactOf(info.label) === "";
}

/** Whether a saved answer may be offered to an unmatched field by its wording: a standard, confident answer to no legal question. */
function offerable(a: Answer): boolean {
  if (a.sensitivity !== "standard" || a.review === true || a.value.length === 0) return false;
  return [a.key, ...a.labels].every(w => !legalWording(w) && contactOf(w) === "" && !motivationEssay(w));
}

/** The id's answer, as match.ts sets it on a Match: `wording` is the saved question wording it was captured under. */
export interface Alternative { answer: Answer; value: string[]; wording: string }

/** The alternative a match carries, or null when it has none or it is malformed. */
export function alternativeOf(m: Match | null | undefined): Alternative | null {
  const alt: unknown = m?.alternative; // typed by match.ts; read as unknown because a match may cross a frame or a cache
  if (!isRecord(alt) || !isRecord(alt.answer) || typeof alt.answer.key !== "string") return null;
  if (!Array.isArray(alt.value) || alt.value.length === 0 || !alt.value.every(v => typeof v === "string")) return null;
  if (typeof alt.wording !== "string") return null;
  return { answer: alt.answer as unknown as Answer, value: alt.value as string[], wording: alt.wording };
}

/** Matches for `refs`: the ones in `carried` as they are, the rest computed. Files and passwords are never matched. */
export function matchAll<R extends { info: FieldInfo }>(
  refs: readonly R[], bank: Bank, host: string, carried?: Map<R, Match | null>, pageKey: string | null = null,
): Map<R, Match | null> {
  const out = new Map<R, Match | null>();
  for (const r of refs) {
    if (carried?.has(r)) { out.set(r, carried.get(r) ?? null); continue; }
    if (r.info.kind === "file" || r.info.kind === "password") continue;
    out.set(r, matchField(r.info, bank, host, Date.now(), pageKey));
  }
  return out;
}

/**
 * The match for `field` on a copy of the bank where answer `key` is patched, when match.ts's own walk lands on that answer;
 * null otherwise. The walk decides, so every reason to check the answer that has nothing to do with the embedding still
 * stands (an age, an acknowledgement, an inferred option). The match carries the bank's own answer, not the patched copy.
 */
function rematch(field: FieldInfo, bank: Bank, host: string, key: string, patch: (a: Answer) => Answer, pageKey: string | null): Match | null {
  const orig = Object.prototype.hasOwnProperty.call(bank.answers, key) ? bank.answers[key] : undefined;
  if (!orig) return null;
  const m = matchField(field, { ...bank, answers: { ...bank.answers, [key]: patch(orig) } }, host, Date.now(), pageKey);
  return m && m.answer.key === key ? { ...m, answer: orig } : null;
}

/** The match Fill writes once the id's wording and the field's read alike: the id's answer, as before. */
function idsAnswer(field: FieldInfo, alt: Alternative, own: Match, o: PhaseOptions): Match {
  const walked = o.bank && o.host ? rematchAway(field, o.bank, o.host, own.answer.key, alt.answer) : null;
  return walked ?? { answer: alt.answer, via: "signature", score: own.score, value: alt.value, review: alt.answer.review === true };
}

function rematchAway(field: FieldInfo, bank: Bank, host: string, drop: string, want: Answer): Match | null {
  const answers = { ...bank.answers };
  delete answers[drop];
  const m = matchField(field, { ...bank, answers }, host);
  return m && m.answer.key === want.key && m.alternative === undefined ? m : null;
}

/** The option among `options` (texts 1..n of a value-first request) that the rule picks, or null. */
export function pickOption(pairs: readonly SimPair[], optionCount: number): number | null {
  if (optionCount < 2) return null;
  const cos = new Array<number>(optionCount).fill(-1);
  for (const p of pairs) if (p.a === 0 && p.b >= 1 && p.b <= optionCount) cos[p.b - 1] = Math.max(cos[p.b - 1]!, p.cos);
  let best = -1, second = -1, at = -1;
  cos.forEach((c, i) => {
    if (c > best) { second = best; best = c; at = i; } else if (c > second) second = c;
  });
  return at >= 0 && best >= OPTION_MIN_COS && best - second >= OPTION_MARGIN ? at : null;
}

/** Ask for the option that reads most like `value`: a private request, the value first. Null when nothing is picked. */
/**
 * A fill an embedding chose: yellow, saying why, and keeping the walk's own note (an aged answer says so too). Marked
 * `meaning` (its answer is not demoted when the fill comes back unchanged) only when the embedding is its one reason
 * for yellow: a match the walk already made yellow stays an ordinary review fill.
 */
function byMeaning(m: Match, why: string): Match {
  return { ...m, review: true, ...(m.review ? {} : { meaning: true as const }), note: m.note ? `${why}. ${m.note}` : why };
}

async function askOption(ask: AskSimilar, value: string, options: readonly string[]): Promise<{ option: string | null; down?: string }> {
  const v = simText(value);
  // A select's blank placeholder is not a choice: it is left out, and a pick maps back to the option it was.
  const at: number[] = [];
  const opts: string[] = [];
  options.forEach((o, i) => { const t = simText(o); if (t !== "") { at.push(i); opts.push(t); } });
  if (v === "" || opts.length < 2 || opts.length + 1 > MAX_SIMILAR_TEXTS) return { option: null };
  const req: SimilarRequest = { texts: [v, ...opts], split: 1, private: true, minCos: 0 };
  let reading: SimReading;
  try { reading = parseSimilar(await ask(req), req); } catch { reading = down("the check did not run"); }
  if (reading.state === "down") return { option: null, down: reading.reason };
  const i = pickOption(reading.pairs, opts.length);
  return { option: i === null ? null : options[at[i]!]! };
}

export interface SimilarReport {
  /** Fields whose id and wording named two answers, and how many of them read alike (filled with the id's answer). */
  ambiguous: number;
  same: number;
  /** Fields with no saved answer that were compared, how many found exactly one, and how many found several. */
  newQuestions: number;
  matched: number;
  tied: number;
  /** Saved choices that were none of the options: compared, and picked. Includes picks made while Fill opens lists. */
  options: number;
  picked: number;
  /** Labels or saved wordings left out of the request by its bounds (MAX_PAGE_LABELS, MAX_SIMILAR_TEXTS). */
  omitted: number;
  /** "none": nothing to compare; "ran"; "down": the check did not run (reason); "timeout": the phase ended first. */
  state: "none" | "ran" | "down" | "timeout";
  reason?: string;
}

export interface PhaseOptions {
  /** Fill will replace what the person typed, so a field with text is still a candidate. */
  overwrite?: boolean;
  bank?: Bank;
  host?: string;
  pageKey?: string | null;
  phaseMs?: number;
}

/**
 * Whether the phase below may replace this field's match: the field is open to it (not manual, and empty unless Fill overwrites),
 * a label may go to an embedding at all, and the match is none or carries an alternative (an id and a wording naming two answers).
 * settleBySimilarity picks its fields with this, and Fill writes the fields it is false for before the phase ends, so the two
 * cannot drift: a field this says no to keeps its match as it is whatever the phase answers.
 */
export function awaitsMeaning<R extends { info: FieldInfo; manual: string }>(ref: R, matches: ReadonlyMap<R, Match | null>, overwrite: boolean): boolean {
  if (!matches.has(ref) || ref.manual || !(overwrite || !ref.info.value.some(v => v.trim() !== "")) || !similarAllowed(ref.info)) return false;
  const own = matches.get(ref) ?? null;
  return own === null || alternativeOf(own) !== null;
}

export function emptyReport(): SimilarReport {
  return { ambiguous: 0, same: 0, newQuestions: 0, matched: 0, tied: 0, options: 0, picked: 0, omitted: 0, state: "none" };
}

function noteDown(report: SimilarReport, reason: string): void {
  if (report.state !== "timeout") { report.state = "down"; report.reason = reason; }
}

/**
 * The phase before Fill writes: settle the ambiguous matches, match the unmatched fields, and pick options for saved choices
 * a listed field lacks, replacing entries of `matches` in place. One label request, then at most MAX_OPTION_ASKS private
 * option requests, all inside `phaseMs`: a reply after that is dropped and its fields keep what they had. Never throws.
 */
export async function settleBySimilarity<R extends { info: FieldInfo; manual: string }>(
  refs: readonly R[], matches: Map<R, Match | null>, ask: AskSimilar, opts: PhaseOptions = {}, report: SimilarReport = emptyReport(),
): Promise<SimilarReport> {
  const bank = opts.bank, host = opts.host ?? "", pageKey = opts.pageKey ?? null;
  const ambiguous: Array<{ ref: R; own: Match; alt: Alternative; label: string; wording: string }> = [];
  const unmatched: Array<{ ref: R; label: string }> = [];
  const choices: Array<{ ref: R; answer: Answer }> = [];
  for (const ref of refs) {
    if (!awaitsMeaning(ref, matches, opts.overwrite === true)) continue;
    const own = matches.get(ref) ?? null;
    if (own) {
      const alt = alternativeOf(own);
      if (!alt || legalWording(alt.wording)) continue;
      const label = simText(ref.info.label), wording = simText(alt.wording);
      if (label && wording) ambiguous.push({ ref, own, alt, label, wording });
      continue;
    }
    if (!bank) continue;
    const refused = refusalOf(ref.info, bank, host);
    if (refused?.kind === "options") {
      if (refused.answer.value.length === 1 && offerable(refused.answer) && ref.info.multi !== true && ref.info.kind !== "checkbox") choices.push({ ref, answer: refused.answer });
      continue;
    }
    if (refused) continue; // a saved date that has passed is a new date to enter, not a new question
    if (heldReview(ref.info, bank, host, pageKey)) continue; // a review answer for another posting: the panel offers it
    const label = simText(ref.info.label);
    if (label) unmatched.push({ ref, label });
  }
  report.ambiguous += ambiguous.length;
  if (ambiguous.length === 0 && unmatched.length === 0 && choices.length === 0) return report;

  let closed = false;
  let timer: ReturnType<typeof setTimeout> | undefined;
  const deadline = new Promise<"deadline">(resolve => { timer = setTimeout(() => resolve("deadline"), opts.phaseMs ?? SIMILAR_PHASE_MS); });
  const run = async (): Promise<void> => {
    if (ambiguous.length > 0 || unmatched.length > 0) await labelPass();
    for (const c of choices) {
      if (closed || report.state === "down" || report.options >= MAX_OPTION_ASKS) break;
      report.options++;
      const r = await askOption(ask, c.answer.value[0]!, c.ref.info.options);
      if (closed) return;
      if (r.down) { noteDown(report, r.down); break; }
      if (r.option === null || !bank) continue;
      const option = r.option;
      const m = rematch(c.ref.info, bank, host, c.answer.key, a => ({ ...a, value: [option] }), pageKey);
      if (!m) continue;
      matches.set(c.ref, byMeaning(m, `Your saved "${clip(c.answer.value[0]!, 60)}" read as "${clip(option, 60)}" by meaning, on this Mac: check it`));
      report.picked++;
    }
  };
  const labelPass = async (): Promise<void> => {
    // First side: the page's labels (one per distinct text). Second: the saved wordings, each owned by its answers.
    const first: string[] = [];
    const firstAt = new Map<string, number>();
    const pageLeft = new Set<string>();
    const add = (t: string) => {
      if (firstAt.has(t)) return true;
      if (first.length >= MAX_PAGE_LABELS) { if (!pageLeft.has(t)) { pageLeft.add(t); report.omitted++; } return false; }
      firstAt.set(t, first.length); first.push(t); return true;
    };
    const askAmbiguous = ambiguous.filter(a => add(a.label));
    const askUnmatched = unmatched.filter(u => add(u.label));
    const second: string[] = [];
    const secondAt = new Map<string, number>();
    const owners: string[][] = [];
    const room = MAX_SIMILAR_TEXTS - first.length;
    const left = new Set<string>(); // each wording past the bound counts once, however many answers share it
    const own = (t: string, key: string | null) => {
      let i = secondAt.get(t);
      if (i === undefined) {
        if (second.length >= room) { if (!left.has(t)) { left.add(t); report.omitted++; } return; }
        i = second.length; secondAt.set(t, i); second.push(t); owners.push([]);
      }
      if (key !== null && !owners[i]!.includes(key)) owners[i]!.push(key);
    };
    for (const a of ambiguous) own(a.wording, null);
    if (bank && unmatched.length > 0) {
      for (const [key, a] of Object.entries(bank.answers)) {
        if (!offerable(a)) continue;
        for (const w of [a.key, ...a.labels]) { const t = simText(w); if (t) own(t, key); }
      }
    }
    if (first.length === 0 || second.length === 0) return;
    report.newQuestions += askUnmatched.length;
    const req: SimilarRequest = { texts: [...first, ...second], split: first.length, private: false, minCos: LIKELY_COS };
    let reading: SimReading;
    try { reading = parseSimilar(await ask(req), req); } catch { reading = down("the check did not run"); }
    if (closed) return;
    if (reading.state === "down") { noteDown(report, reading.reason); return; }
    report.state = "ran";
    const likely = new Map<number, Set<number>>(); // first index -> second indexes at "likely"
    for (const p of reading.pairs) {
      if (p.tier !== "likely") continue;
      const s = likely.get(p.a) ?? new Set<number>();
      s.add(p.b - first.length);
      likely.set(p.a, s);
    }
    for (const a of askAmbiguous) {
      const near = likely.get(firstAt.get(a.label)!);
      const at = secondAt.get(a.wording);
      if (near && at !== undefined && near.has(at)) { matches.set(a.ref, idsAnswer(a.ref.info, a.alt, a.own, opts)); report.same++; }
    }
    for (const a of askUnmatched) {
      const near = likely.get(firstAt.get(a.label)!);
      if (!near) continue;
      const keys = new Set<string>();
      let wording = "";
      for (const i of near) for (const k of owners[i]!) { keys.add(k); wording ||= second[i]!; }
      if (keys.size > 1) { report.tied++; continue; }
      const key = [...keys][0];
      if (key === undefined || !bank) continue;
      const label = normalizeLabel(a.ref.info.label);
      const m = rematch(a.ref.info, bank, host, key, x => ({ ...x, labels: [...x.labels, label] }), pageKey);
      if (!m) continue;
      matches.set(a.ref, byMeaning(m, `Matched by meaning to your saved question "${clip(wording, 80)}", on this Mac: check it`));
      report.matched++;
    }
  };
  try {
    if ((await Promise.race([run().then(() => "done" as const), deadline])) === "deadline") { report.state = "timeout"; delete report.reason; }
  } catch {
    noteDown(report, "the check did not run");
  } finally {
    closed = true;
    clearTimeout(timer);
  }
  if (report.state === "none") report.state = "ran";
  return report;
}

/**
 * The option picker Fill uses while a list is open (fill.ts FillOptions.pickOption): the same rule and gate as the phase,
 * counted against the same MAX_OPTION_ASKS, each request bounded by OPTION_ASK_MS. A host that is down, or that the phase
 * before Fill ran out of time waiting for, is asked no more.
 */
export function optionPicker(ask: AskSimilar, report: SimilarReport, ms = OPTION_ASK_MS): (value: string, options: readonly string[], field: FieldInfo) => Promise<string | null> {
  return async (value, options, field) => {
    if (report.state === "down" || report.state === "timeout" || report.options >= MAX_OPTION_ASKS || !similarAllowed(field)) return null;
    report.options++;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const late = new Promise<{ option: null; down: string }>(resolve => { timer = setTimeout(() => resolve({ option: null, down: "the check ran out of time" }), ms); });
    try {
      const r = await Promise.race([askOption(ask, value, options), late]);
      if (r.down) { noteDown(report, r.down); return null; }
      if (r.option !== null) report.picked++;
      return r.option;
    } finally {
      clearTimeout(timer);
    }
  };
}

/** The Fill toast's words for the phase, or "" when there is nothing worth saying. A check that did not run says so. */
export function similarLine(r: SimilarReport): string {
  const asked = r.ambiguous + r.newQuestions + r.options;
  if (asked === 0) return "";
  const did = r.same + r.matched + r.picked;
  if (r.state === "down" && did === 0) return `. Meaning check did not run (${r.reason ?? "no reason"}): fields it would have read stay as they are`;
  const yellow: string[] = [];
  if (r.matched) yellow.push(`${r.matched} new question${r.matched === 1 ? "" : "s"} matched`);
  if (r.picked) yellow.push(`${r.picked} option${r.picked === 1 ? "" : "s"} picked`);
  const parts = [
    ...(r.same ? [`${r.same} reworded question${r.same === 1 ? "" : "s"} settled`] : []),
    ...(yellow.length ? [`${yellow.join(", ")} (yellow, check them)`] : []),
  ];
  const timeout = r.state === "timeout" ? "; it ran out of time, the rest left as they are"
    : r.state === "down" ? `; then it stopped (${r.reason ?? "no reason"}), the rest left as they are` : "";
  const omitted = r.omitted ? `; ${r.omitted} wording${r.omitted === 1 ? "" : "s"} past its bound not compared` : "";
  if (parts.length === 0) return timeout || omitted ? `. Meaning check: nothing matched${timeout}${omitted}` : "";
  return `. By meaning, on this Mac: ${parts.join("; ")}${timeout}${omitted}`;
}
