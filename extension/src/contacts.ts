// Contact basics live in Jarvis, not in the answer bank. Fill resolves a known
// autocomplete token or contact label here, in code. A field that still has no
// match may ask the host to name one stored catalog key. Values are never logged.
import type { Answer, Bank, FieldInfo } from "./types";
import { BASICS, basicsValues } from "./basics";
import { classify } from "./classify";
import { genericFollowUp, intentOf } from "./intents";
import { autocompleteKey, contactOf, normalizeLabel } from "./normalize";
import { bankIndexFor } from "./bankindex";
import { personalShape, sensitiveWording } from "./legal";
import { holdsIdentifying } from "./privacy";

/** How many unmatched fields on one page may ask the model. */
export const MAX_CONTACT_ASKS = 8;

export const NOT_RUN_NOTE = "the check did not run";

/** Jarvis catalog key for each contact basic the popup shows. */
export const CONTACT_BY_ID: Readonly<Record<string, string>> = {
  first: "given_name",
  last: "family_name",
  email: "email",
  phone: "phone",
  city: "city",
  country: "country",
  linkedin: "linkedin",
  github: "github",
  website: "website",
};

/** Answer-bank key each catalog value used to be stored under. */
export const ANSWER_KEY_BY_JARVIS: Readonly<Record<string, string>> = {
  given_name: "first name",
  family_name: "last name",
  email: "email",
  phone: "phone",
  city: "city",
  country: "country",
  linkedin: "linkedin",
  github: "github",
  website: "website",
};

const MEANING_TO_JARVIS: Readonly<Record<string, string>> = {
  "first name": "given_name",
  "last name": "family_name",
  email: "email",
  phone: "phone",
  city: "city",
  country: "country",
  linkedin: "linkedin",
  github: "github",
  website: "website",
};

const CONSENT = /\b(agree|agreement|arbitrat\w*|consent|acknowledg\w*|certify|terms (and|&) conditions|privacy (notice|policy))\b/;
const SECRET_EXTRA = /\b(national id|national identification|taxpayer identification|social insurance|national insurance)\b/;

/** The catalog key an autocomplete token or contact label names, or "". */
export function jarvisKeyOf(field: Pick<FieldInfo, "label" | "autocomplete">): string {
  const meaning = autocompleteKey(field.autocomplete) || contactOf(field.label);
  return MEANING_TO_JARVIS[meaning] ?? "";
}

/** Labels (normalized) of a search box that asks for where the person lives, and nothing narrower or about somewhere else. */
const CITY_PICKER_LABELS = new Set(["location", "current location", "your location", "where are you located", "city", "location city", "current city"]);

/**
 * A field whose saved city may be typed into a search-as-you-type box: its label is exactly one of the plain location
 * wordings above, or it is a city contact field. "Preferred location", "work location", "office location" and
 * relocation questions are not: they ask about somewhere else. Used only by that decision; contact lookups still go
 * through jarvisKeyOf.
 */
export function isCityPicker(field: Pick<FieldInfo, "label" | "autocomplete">): boolean {
  return jarvisKeyOf(field) === "city" || CITY_PICKER_LABELS.has(normalizeLabel(field.label));
}

/**
 * A saved city widened to the "City, State" places a city search may list it under, from the owner's own saved state and
 * from a saved location answer ("City, State, Country") whose first part is that city. Nothing for a city that already names
 * more than one part, and nothing when the bank has no state: a bare city begins many places, so it is not guessed among
 * them. The result is for picking among options the page shows (match.ts mapChoiceFor reads a state's postal code as its
 * name); what is typed into the search stays the bare city.
 */
export function cityPlaces(bank: Bank, city: string): string[] {
  const c = city.trim();
  if (c === "" || c.includes(",") || c.length > 80) return [];
  const idx = bankIndexFor(bank);
  const usable = (i: number): boolean => idx.answers[i]!.sensitivity === "standard";
  const out = new Set<string>();
  for (const i of idx.byContact.get("state") ?? []) {
    if (!usable(i)) continue;
    for (const v of idx.answers[i]!.value) {
      const s = v.trim();
      if (s !== "" && s.length <= 40 && !s.includes(",")) out.add(`${c}, ${s}`);
    }
  }
  for (const label of CITY_PICKER_LABELS) {
    for (const i of idx.byKeyOrLabel.get(label) ?? []) {
      if (!usable(i)) continue;
      for (const v of idx.answers[i]!.value) {
        const parts = v.split(",").map(p => p.trim()).filter(p => p !== "");
        if (parts.length >= 2 && normalizeLabel(parts[0]!) === normalizeLabel(c) && parts[1]!.length <= 40) out.add(`${c}, ${parts[1]!}`);
      }
    }
  }
  return [...out];
}

/**
 * The owner's saved country from the answer bank, for disambiguating shared phone calling codes
 * ("United States (+1)" vs "Canada (+1)"). Empty when none is saved.
 */
export function savedCountry(bank: Bank): string {
  const idx = bankIndexFor(bank);
  let best: Answer | null = null;
  for (const i of idx.byContact.get("country") ?? []) {
    const a = idx.answers[i]!;
    if (a.sensitivity !== "standard") continue;
    const v = a.value.find(x => x.trim() !== "")?.trim() ?? "";
    if (!v || v.length > 80) continue;
    if (!best || (a.updatedAt ?? "") > (best.updatedAt ?? "")) best = a;
  }
  return best?.value.find(x => x.trim() !== "")?.trim() ?? "";
}

/**
 * A text field Fill may ask the model about. Known contact labels are resolved
 * in code. Work authorization, consent, self-identification, secrets,
 * contact-shaped labels, and labels holding owner identifying words are not.
 */
export function mayAskContactKey(
  field: Pick<FieldInfo, "kind" | "label" | "name" | "autocomplete">,
  idents: readonly string[] = [],
): boolean {
  if (field.label.trim() === "") return false;
  if (jarvisKeyOf(field)) return false;
  if (field.kind !== "text" && field.kind !== "email" && field.kind !== "tel" && field.kind !== "url") return false;
  if (classify(field) !== "standard") return false;
  if (sensitiveWording(field.label)) return false;
  if (SECRET_EXTRA.test(normalizeLabel(field.label))) return false;
  if (intentOf(field.label) || genericFollowUp(field.label)) return false;
  if (CONSENT.test(normalizeLabel(field.label))) return false;
  if (personalShape(field.label) || holdsIdentifying(field.label, idents)) return false;
  return true;
}

export interface ContactGet {
  status: "value" | "missing" | "not_run";
  text?: string;
  note?: string;
  /**
   * On not_run: whether Jarvis holds the contacts here (set up, or given them by an import), so the answer bank's
   * copy may be the older one. Undefined when the host did not say (an older host, a failed message): not known.
   */
  owned?: boolean;
  /**
   * On not_run: no Jarvis is set up behind this host at all (it answered "unsupported" with jarvis_owns_contacts false, as
   * Safari's does), so nothing was skipped: a field the bank cannot answer is a new question, not a check that did not run.
   */
  absent?: boolean;
}

export type FailureScope = "model" | "store" | "host";

export interface ContactChoice {
  status: "filled" | "none" | "refused" | "not_run" | "empty" | "skipped" | "missing";
  key?: string;
  text?: string;
  review?: boolean;
  detail?: string;
  note?: string;
  /** On not_run: which layer failed ("model", "store", or "host"). Defaults to "store" when omitted or unrecognized. */
  failure_scope?: FailureScope;
  /** On not_run: no Jarvis is set up behind this host (see ContactGet.absent). */
  absent?: boolean;
}

function record(reply: unknown): Record<string, unknown> | null {
  return typeof reply === "object" && reply !== null && !Array.isArray(reply) ? reply as Record<string, unknown> : null;
}

function notRun(note = NOT_RUN_NOTE): { status: "not_run"; note: string } {
  return { status: "not_run", note };
}

/** A contacts reply from a host with no Jarvis behind it: "unsupported", and Jarvis says it holds no contacts. Nothing else is. */
function noJarvisBehindHost(reply: unknown): boolean {
  const r = record(reply);
  return r !== null && r.code === "unsupported" && r.jarvis_owns_contacts === false;
}

/** A host reply for get. Anything that is not a string value is missing or did not run, never a fill. */
export function readGet(reply: unknown): ContactGet {
  const got = readGetReply(reply);
  return got.status === "not_run" && noJarvisBehindHost(reply) ? { ...got, absent: true } : got;
}

/**
 * The bank's answers with the contacts Jarvis holds merged in, for an export that was asked to include them.
 * `replies` is one readGet result per bank key. A value is merged; "missing" (that contact was never stored) is
 * not a failure; every other status, "not_run" in any form, counts in `unreachable`, so the caller says the
 * export is incomplete instead of presenting it as whole.
 */
export function mergeContactsForExport(
  answers: Record<string, Answer>,
  replies: ReadonlyArray<readonly [string, ContactGet]>,
  nowISO: string,
): { answers: Record<string, Answer>; unreachable: number } {
  const merged: Record<string, Answer> = { ...answers };
  let unreachable = 0;
  for (const [bankKey, got] of replies) {
    if (got.status === "value" && got.text) {
      merged[bankKey] = {
        key: bankKey,
        labels: [bankKey],
        kind: "text",
        value: [got.text],
        sensitivity: "standard",
        signatures: [],
        uses: 1,
        fills: 0,
        updatedAt: nowISO,
        review: false,
      };
    } else if (got.status !== "missing") {
      unreachable++;
    }
  }
  return { answers: merged, unreachable };
}

function readGetReply(reply: unknown): ContactGet {
  const r = record(reply);
  if (!r) return notRun();
  const owned = typeof r.jarvis_owns_contacts === "boolean" ? { owned: r.jarvis_owns_contacts } : {};
  if (typeof r.error === "string" || typeof r.code === "string") {
    const msg = typeof r.error === "string" ? r.error : "";
    if (msg.includes("not stored")) return { status: "missing" };
    if (msg.includes("bank executable is missing")) return { ...notRun(`${NOT_RUN_NOTE}: bank executable is missing`), ...owned };
    return { ...notRun(msg.includes(NOT_RUN_NOTE) ? msg : NOT_RUN_NOTE), ...owned };
  }
  if (typeof r.text === "string" && r.text !== "") return { status: "value", text: r.text };
  if (r.status === "not_run") return { ...notRun(typeof r.note === "string" ? r.note : NOT_RUN_NOTE), ...owned };
  if (r.status === "missing") return { status: "missing" };
  return notRun();
}

const CHOICES = new Set(["filled", "none", "refused", "not_run", "empty", "skipped", "missing"]);

/** A host reply for choose. A missing or unknown status did not run. */
export function readChoice(reply: unknown): ContactChoice {
  const choice = readChoiceReply(reply);
  return choice.status === "not_run" && noJarvisBehindHost(reply) ? { ...choice, absent: true } : choice;
}

function readFailureScope(value: unknown): FailureScope {
  return value === "model" || value === "store" || value === "host" ? value : "store";
}

/** Host details that name a model-only failure, for a not_run from a host that sends detail but no failure_scope. */
const MODEL_ONLY_DETAILS = new Set(["decision", "claude"]);

function scopeOfDetail(detail: unknown): FailureScope {
  return typeof detail === "string" && MODEL_ONLY_DETAILS.has(detail) ? "model" : "store";
}

function readChoiceReply(reply: unknown): ContactChoice {
  const r = record(reply);
  if (!r) return { ...notRun(), failure_scope: "store" };
  const scope = readFailureScope(r.failure_scope);
  if (typeof r.error === "string" && r.status === undefined) {
    const msg = r.error;
    if (msg.includes("bank executable is missing")) return { ...notRun(`${NOT_RUN_NOTE}: bank executable is missing`), failure_scope: scope };
    return { ...notRun(msg.includes(NOT_RUN_NOTE) ? msg : NOT_RUN_NOTE), failure_scope: scope };
  }
  const status = r.status;
  if (typeof status !== "string" || !CHOICES.has(status)) return { ...notRun(), failure_scope: "store" };
  if (status === "filled") {
    if (typeof r.key !== "string" || typeof r.text !== "string" || r.text === "" || r.review !== true) return { ...notRun(), failure_scope: "store" };
    return { status: "filled", key: r.key, text: r.text, review: true };
  }
  if (status === "not_run") {
    const note = typeof r.note === "string" && r.note.includes(NOT_RUN_NOTE) ? r.note : NOT_RUN_NOTE;
    const detail = typeof r.detail === "string" && r.detail !== "" ? { detail: r.detail } : {};
    return { ...notRun(note), ...detail, failure_scope: r.failure_scope === undefined ? scopeOfDetail(r.detail) : scope };
  }
  return { status: status as ContactChoice["status"], note: typeof r.note === "string" ? r.note : undefined };
}

/** Whether the host stored a contact put: only an explicit `stored: true` did; an error, a timeout or no reply did not. */
export function putStored(reply: unknown): boolean {
  return record(reply)?.stored === true;
}

/** Whether a contacts reply says no Jarvis is set up here (jarvis_owns_contacts: false); undefined says nothing. */
export function noJarvisHere(reply: unknown): boolean {
  return record(reply)?.jarvis_owns_contacts === false;
}

/**
 * The popup's basics a failed Jarvis put leaves to the answer bank: the contact fields among `fields` whose basic id
 * Jarvis did not store, and the line that says so (null when every contact was stored). Saved as answers, they are
 * what Fill reads when Jarvis cannot be asked, so a contact typed in the popup is never lost.
 */
export function contactFallback(fields: readonly FieldInfo[], unstored: ReadonlySet<string>, noJarvis = false): { fields: FieldInfo[]; note: string | null } {
  const out = fields.filter(f => {
    const b = BASICS.find(x => x.label === f.label);
    return b?.group === "contact" && unstored.has(b.id);
  });
  if (out.length === 0) return { fields: [], note: null };
  // With no Jarvis set up the answers are where contacts belong: nothing went wrong, so nothing to say.
  if (noJarvis) return { fields: out, note: null };
  return { fields: out, note: `Jarvis could not be reached, so ${out.length === 1 ? "1 contact value was" : `${out.length} contact values were`} saved with your answers.` };
}

export interface ContactEdit {
  key: string;
  text: string;
}

/** Contact basics to copy out of the bank, and later edits the popup sends as puts. */
export function contactItems(bank: Bank | null): ContactEdit[] {
  const values = basicsValues(bank);
  const out: ContactEdit[] = [];
  for (const b of BASICS) {
    if (b.group !== "contact") continue;
    const key = CONTACT_BY_ID[b.id];
    const text = (values[b.id] ?? "").trim();
    if (key && text) out.push({ key, text });
  }
  return out;
}

export function contactEdits(values: Readonly<Record<string, string>>, saved: Readonly<Record<string, string>>): { puts: ContactEdit[]; cleared: string[] } {
  const puts: ContactEdit[] = [];
  const cleared: string[] = [];
  for (const b of BASICS) {
    if (b.group !== "contact") continue;
    const key = CONTACT_BY_ID[b.id];
    if (!key) continue;
    const next = (values[b.id] ?? "").trim();
    const prev = (saved[b.id] ?? "").trim();
    if (next && next !== prev) puts.push({ key, text: next });
    else if (!next && prev) cleared.push(key);
  }
  return { puts, cleared };
}

/** The bank without catalog contact answers. Other saved answers stay. */
export function omitContactAnswers(bank: Bank): Bank {
  const drop = new Set(Object.values(ANSWER_KEY_BY_JARVIS));
  const answers: Bank["answers"] = {};
  for (const [key, answer] of Object.entries(bank.answers)) {
    if (!drop.has(key)) answers[key] = answer;
  }
  return { ...bank, answers };
}

export function readImport(reply: unknown): { ok: boolean; stored: string[]; note: string } {
  const r = record(reply);
  if (!r) return { ok: false, stored: [], note: NOT_RUN_NOTE };
  if (typeof r.error === "string") {
    const note = r.error.includes("bank executable is missing") ? `${NOT_RUN_NOTE}: bank executable is missing` : NOT_RUN_NOTE;
    return { ok: false, stored: [], note };
  }
  const stored = Array.isArray(r.stored) ? r.stored.filter((k): k is string => typeof k === "string") : [];
  const failed = Array.isArray(r.failed) ? r.failed : [];
  if (failed.length > 0 || !Array.isArray(r.stored)) {
    let note = NOT_RUN_NOTE;
    for (const item of failed) {
      const msg = record(item);
      if (msg && typeof msg.error === "string" && msg.error.includes("bank executable is missing")) {
        note = `${NOT_RUN_NOTE}: bank executable is missing`;
      }
    }
    return { ok: false, stored, note };
  }
  return { ok: true, stored, note: "" };
}

export interface FillContactsClient {
  get: (key: string) => Promise<ContactGet>;
  choose: (label: string, kind: FieldInfo["kind"]) => Promise<ContactChoice>;
  prefetch: (keys: readonly string[]) => Promise<void>;
  stats: () => { sends: number; sendMs: number };
  known: () => Readonly<Record<string, string>>;
}

function downChoice(d: ContactGet): ContactChoice {
  return {
    status: "not_run",
    ...(d.note !== undefined ? { note: d.note } : {}),
    ...(d.absent !== undefined ? { absent: d.absent } : {}),
    failure_scope: "store",
  };
}

function downFromChoice(c: ContactChoice): ContactGet {
  return {
    status: "not_run",
    ...(c.note !== undefined ? { note: c.note } : {}),
    ...(c.absent !== undefined ? { absent: c.absent } : {}),
    ...(c.absent === true ? { owned: false } : {}),
  };
}

/** A model-scoped choose not_run stops only later chooses; one from a host with no Jarvis behind it is never model-scoped. */
function isModelOnlyNotRun(choice: ContactChoice): boolean {
  return choice.absent !== true && choice.failure_scope === "model";
}

/**
 * Per-Fill Jarvis contacts client: each key is asked once per Fill, answers are kept for every round,
 * `prefetch` probes the first key before fetching the rest in parallel, a model-scoped `choose` `not_run`
 * (`failure_scope` "model", or, from a host that names no scope, `detail` "decision" or "claude") latches only
 * `chooseDown`, and any store/host `not_run` latches `storeDown` for all remaining `get` and `choose` calls.
 */
export function createFillContacts(
  sendGet: (key: string) => Promise<unknown>,
  sendChoose: (label: string, kind: FieldInfo["kind"]) => Promise<unknown>,
  opts: { onValue?: (text: string) => void; now?: () => number } = {},
): FillContactsClient {
  const now = opts.now ?? (() => performance.now());
  const asked = new Map<string, Promise<ContactGet>>();
  const knownValues: Record<string, string> = {};
  let storeDown: ContactGet | undefined;
  let chooseDown: ContactChoice | undefined;
  let probeKey: string | undefined;
  let probe: Promise<void> | undefined;
  let sends = 0;
  let sendMs = 0;

  const get = (key: string): Promise<ContactGet> => {
    if (storeDown) return Promise.resolve(storeDown);
    let p = asked.get(key);
    if (!p) {
      p = (async () => {
        if (probe && key !== probeKey) await probe;
        if (storeDown) return storeDown;
        const t0 = now();
        sends++;
        try {
          const got = readGet(await sendGet(key));
          if (got.status === "not_run") storeDown ??= got;
          if (got.status === "value" && got.text) {
            knownValues[key] = got.text;
            opts.onValue?.(got.text);
          }
          return got;
        } finally { sendMs += Math.max(0, now() - t0); }
      })();
      asked.set(key, p);
    }
    return p;
  };

  const choose = async (label: string, kind: FieldInfo["kind"]): Promise<ContactChoice> => {
    if (probe) await probe;
    if (storeDown) return downChoice(storeDown);
    if (chooseDown) return chooseDown;
    const choice = readChoice(await sendChoose(label, kind));
    if (choice.status === "not_run") {
      chooseDown ??= choice;
      if (!isModelOnlyNotRun(choice)) storeDown ??= downFromChoice(choice);
    } else if (choice.status === "filled" && choice.text) {
      if (choice.key) knownValues[choice.key] = choice.text;
      opts.onValue?.(choice.text);
    }
    return choice;
  };

  const prefetch = async (keys: readonly string[]): Promise<void> => {
    if (keys.length === 0) return;
    probeKey = keys[0];
    const first = get(keys[0]!);
    probe = first.then(() => undefined, () => undefined);
    const firstGot = await first.catch(() => undefined);
    if (firstGot?.status === "not_run" || storeDown) return;
    await Promise.all(keys.slice(1).map(k => get(k).catch(() => undefined)));
  };

  return {
    get,
    choose,
    prefetch,
    stats: () => ({ sends, sendMs }),
    known: () => ({ ...knownValues }),
  };
}

/**
 * Load all Jarvis catalog contact values for local AI Review PII containment.
 * Uses only `contacts.get` per key (never `contacts.list`, which is popup-only).
 * Probes the first key before fetching the rest in parallel so an absent Jarvis host
 * (`not_run` with `absent: true`) exits after a single live lookup.
 * Fails closed if any lookup returns `not_run` without `absent: true` (or rejects).
 * When Jarvis is absent (`not_run` with `absent: true`), succeeds with an empty map.
 */
export async function loadReviewContacts(
  get: (key: string) => Promise<ContactGet>,
  keys: readonly string[] = Object.values(CONTACT_BY_ID),
): Promise<{ ok: true; contacts: Record<string, string> } | { ok: false; note: string }> {
  if (keys.length === 0) return { ok: true, contacts: {} };
  const fetchOne = async (key: string): Promise<{ key: string; got: ContactGet }> => {
    try {
      return { key, got: await get(key) };
    } catch {
      return { key, got: { status: "not_run" as const, note: NOT_RUN_NOTE } };
    }
  };
  const first = await fetchOne(keys[0]!);
  if (first.got.status === "not_run") {
    if (first.got.absent) return { ok: true, contacts: {} };
    return { ok: false, note: first.got.note || NOT_RUN_NOTE };
  }
  const rest = await Promise.all(keys.slice(1).map(fetchOne));
  const contacts: Record<string, string> = {};
  for (const { key, got } of [first, ...rest]) {
    if (got.status === "not_run") {
      if (!got.absent) return { ok: false, note: got.note || NOT_RUN_NOTE };
      continue;
    }
    if (got.status === "value" && typeof got.text === "string" && got.text.trim() !== "") {
      contacts[key] = got.text;
    }
  }
  return { ok: true, contacts };
}
