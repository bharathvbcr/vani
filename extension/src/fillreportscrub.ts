// Pure personal-value scrubbing helpers for fill reports, kept separate from fillreport.ts
// so the background worker can re-scrub validated reports without pulling fill.ts or autofilljob.ts
// into background.js.
import { MAX_LABEL, MAX_MESSAGE, cleanText, type FillReport } from "./fillreportwire";
import { bankIdentifyingWords, camelWords, holdsIdentifying } from "./privacy";
import { type Bank, ownAnswer } from "./types";

/** Values scrubbed from one label, and the longest value taken as one. */
export const MAX_PERSONAL = 200;
export const MAX_PERSONAL_CHARS = 200;
export const MIN_PERSONAL_CHARS = 3;
/** Saved answer values scrubbed from one error message, at most this many of them, longest first. */
export const MAX_ANSWER_VALUES = 1000;

const escapeRe = (s: string): string => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

/** scrubPersonal with its own token and bound: each value (3 to 200 characters, trimmed, at most `max` of them) found as a whole word becomes `token`. */
export function scrubValues(text: string, values: readonly string[], token: string, max: number): string {
  const seen = new Set<string>();
  const kept: string[] = [];
  for (const v of values.slice(0, max)) {
    if (typeof v !== "string") continue;
    const t = v.trim();
    if (t.length < MIN_PERSONAL_CHARS || t.length > MAX_PERSONAL_CHARS) continue;
    const k = t.toLowerCase();
    if (seen.has(k)) continue;
    seen.add(k);
    kept.push(t);
  }
  kept.sort((a, b) => b.length - a.length);
  let out = text;
  for (const v of kept) {
    out = out.replace(new RegExp("(?<![\\p{L}\\p{N}])" + escapeRe(v) + "(?![\\p{L}\\p{N}])", "giu"), () => token);
  }
  return out;
}

/**
 * Each of `values` (trimmed, 3 to 200 characters, at most 200 of them, longest first) found in `text` as a whole word,
 * in any case, becomes "[you]". "Ada" is not found in "Adapt".
 */
export function scrubPersonal(text: string, values: readonly string[]): string {
  return scrubValues(text, values, "[you]", MAX_PERSONAL);
}

/** Bank answer keys for the contact group in basics.ts, kept inline so background.js does not bundle basics.ts. */
export const CONTACT_BASIC_KEYS = [
  "first name",
  "last name",
  "email",
  "phone",
  "city",
  "country",
  "linkedin",
  "github",
  "website",
] as const;

const NAME_KEYS = new Set<string>(["first name", "last name"]);

/**
 * Values that must never stay in a kept label: the bank's contact answers (name, email, phone, city, links), each
 * contact text the page fetched during this fill, and the words of the names among them. At most 200.
 */
export function personalValues(input: { bank: Bank | null; contacts: readonly string[] }): string[] {
  const out: string[] = [];
  const seen = new Set<string>();
  const add = (v: unknown): void => {
    if (typeof v !== "string" || out.length >= MAX_PERSONAL) return;
    const t = v.trim();
    if (t.length < MIN_PERSONAL_CHARS || t.length > MAX_PERSONAL_CHARS || seen.has(t.toLowerCase())) return;
    seen.add(t.toLowerCase());
    out.push(t);
  };
  const parts = (v: string): void => {
    if (v.length > 60) return;
    for (const p of v.split(/\s+/)) if (/^\p{L}{3,}$/u.test(p)) add(p);
  };
  if (input.bank) {
    for (const key of CONTACT_BASIC_KEYS) {
      const v = ownAnswer(input.bank.answers, key)?.value.join(", ") ?? "";
      if (v === "") continue;
      add(v);
      if (NAME_KEYS.has(key)) parts(v);
    }
  }
  for (const c of input.contacts.slice(0, MAX_PERSONAL)) {
    if (typeof c !== "string") continue;
    add(c);
    parts(c);
  }
  return out;
}

/** Every value of every saved answer, as strings, for scrubbing what a thrown error says: at most MAX_ANSWER_VALUES, no bank gives none. */
export function bankAnswerValues(bank: Bank | null): string[] {
  const out: string[] = [];
  if (!bank) return out;
  for (const a of Object.values(bank.answers)) {
    if (!Array.isArray(a?.value)) continue;
    for (const v of a.value) {
      if (typeof v === "string" && out.length < MAX_ANSWER_VALUES) out.push(v);
    }
  }
  return out;
}

/**
 * Trust-boundary scrubber for a validated FillReport before it is logged by the background worker.
 * Redacts bank contact basics and all Jarvis contact values (including city and country) from row
 * labels, attributes (name, automationId, autocomplete), and error summaries, plus all saved bank
 * answer values from error messages, even when the page fetched no contacts during Fill.
 */
export function scrubFillReport(
  report: FillReport,
  bank: Bank | null,
  contacts: Readonly<Record<string, string>>,
): FillReport {
  const personal = personalValues({ bank, contacts: Object.values(contacts) });
  const idents = bankIdentifyingWords(bank, contacts, { includeCity: true, includeCountry: true });
  const answers = report.error ? bankAnswerValues(bank) : [];
  if (personal.length === 0 && idents.length === 0 && answers.length === 0) return report;

  const rows = (personal.length === 0 && idents.length === 0) ? report.rows : report.rows.map(row => {
    const scrubbedLabel = row.label === ""
      ? ""
      : cleanText(scrubPersonal(row.label, personal), MAX_LABEL);
    const label = scrubbedLabel !== "" && holdsIdentifying(scrubbedLabel, idents) ? "" : scrubbedLabel;
    const name = row.name !== "" && (holdsIdentifying(row.name, idents) || holdsIdentifying(camelWords(row.name), idents))
      ? ""
      : row.name;
    const automationId = row.automationId !== "" && (holdsIdentifying(row.automationId, idents) || holdsIdentifying(camelWords(row.automationId), idents))
      ? ""
      : row.automationId;
    const autocomplete = row.autocomplete !== "" && (holdsIdentifying(row.autocomplete, idents) || holdsIdentifying(camelWords(row.autocomplete), idents))
      ? ""
      : row.autocomplete;
    if (label === row.label && name === row.name && automationId === row.automationId && autocomplete === row.autocomplete) return row;
    return { ...row, label, name, automationId, autocomplete };
  });

  let error = report.error;
  if (error) {
    const name = (holdsIdentifying(error.name, idents) || holdsIdentifying(camelWords(error.name), idents))
      ? "Error"
      : error.name;
    const scrubbedPersonal = scrubPersonal(error.message, personal);
    const scrubbedAnswers = answers.length > 0
      ? scrubValues(scrubbedPersonal, answers, "[value]", MAX_ANSWER_VALUES)
      : scrubbedPersonal;
    const scrubbedMsg = cleanText(scrubbedAnswers, MAX_MESSAGE);
    const message = scrubbedMsg !== "" && holdsIdentifying(scrubbedMsg, idents) ? "[you]" : scrubbedMsg;
    if (name !== error.name || message !== error.message) error = { ...error, name, message };
  }

  return {
    ...report,
    rows,
    ...(error ? { error } : {}),
  };
}
