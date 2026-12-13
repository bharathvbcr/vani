// Shared personal-data field and answer predicates used by both autofilljob.ts
// (content-side request builder) and outboundGate.ts (background trust boundary).
// Kept separate from autofilljob.ts so background.js does not bundle match.ts or
// suggestjob.ts. Pure: no DOM, no chrome APIs.
import { classify } from "./classify";
import { clip } from "./guards";
import { genericFollowUp, motivationEssay } from "./intents";
import { personalShape, personalValueText, personalWording } from "./legal";
import { autocompleteKey } from "./normalize";
import { CONTACT_KINDS, camelWords, residenceWording } from "./privacy";
import type { Answer, FieldInfo } from "./types";

export const AUTOFILL_MAX_LABEL_CHARS = 1000;
export const AUTOFILL_MAX_DESCRIPTION_CHARS = 20_000;

/** Kinds that are never sent and never set. */
export const NEVER_SENT: ReadonlySet<string> = new Set(["file", "password", "hidden"]);

/** The shortest personal value a field's own value is compared with (vani: minHeldRunes): "Yes", "No" and "USA" are everyday options. */
export const MIN_HELD_CHARS = 4;

/** Letters and digits only, lowercased: how vani compares a value with a saved answer. */
export function norm(s: string): string {
  return s.toLowerCase().replace(/[^\p{L}\p{N}]/gu, "");
}

/** The posting's URL without its query or fragment, which can carry tokens; "" when it is not a URL. */
export function pageUrl(href: string): string {
  try {
    const u = new URL(href);
    if (u.protocol !== "https:" && u.protocol !== "http:") return "";
    return clip(u.origin + u.pathname, 2048);
  } catch { return ""; }
}

/** Whether a field stays on the page: secret always, self-ID unless that setting is on, untouchable kinds, essays. */
export function fieldExcluded(info: Pick<FieldInfo, "kind" | "label" | "name" | "autocomplete">, captureSelfId: boolean): boolean {
  if (NEVER_SENT.has(info.kind)) return true;
  // A question shaped like a contact value (an email address, web address or phone number) is not sent at all.
  if (personalShape(info.label.slice(0, AUTOFILL_MAX_LABEL_CHARS)) || (info.name !== "" && personalShape(info.name.slice(0, AUTOFILL_MAX_LABEL_CHARS)))) return true;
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
