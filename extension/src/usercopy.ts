// Centralized plain-language product copy and host error translation for the browser extension.
// Keep this file pure ASCII so Safari bundles decode identically under windows-1252.

export const NOT_RUN_NOTE = "the check did not run";
export const CONTACT_STORAGE_UNAVAILABLE_DETAIL = "local contact storage is unavailable";
export const CONTACT_STORAGE_UNAVAILABLE_NOTE = `${NOT_RUN_NOTE}: ${CONTACT_STORAGE_UNAVAILABLE_DETAIL}`;

/** Why a contact basic filled from the answer bank is yellow: contact storage could not be asked. */
export const CONTACT_FROM_BANK =
  "Contact storage was unreachable, so this is your saved answer, which may be older: check it";

const HOST_REWRITES: ReadonlyArray<readonly [RegExp, string]> = [
  [/bank executable is missing/gi, CONTACT_STORAGE_UNAVAILABLE_DETAIL],
  [/anthropic-account doctor/gi, "Anthropic account settings"],
  [/anthropic-account/gi, "Anthropic account"],
  [/decide\.daily_usd(\.llm)?/gi, "daily spending cap"],
  [/vani run-once/gi, "manual job fetch"],
  [/VANI_STATE_DIR/g, "state folder"],
  [/\bJarvis\b/gi, "contact storage"],
  [/\bDevPrism\b/gi, "skills analysis"],
  [/\bLappi\b/gi, "secondary classifier"],
  [/\brkb\b/gi, "resume builder"],
];

/** Translate raw host or backend error text into plain user-facing language. */
export function translateHostError(raw: string): string {
  let out = raw.trim();
  if (!out) return "";
  for (const [re, rep] of HOST_REWRITES) out = out.replace(re, rep);
  return out;
}

/** Translate a raw contact-storage error into a plain-language not_run note. */
export function contactStorageErrorNote(rawError?: string): string {
  if (typeof rawError !== "string") return NOT_RUN_NOTE;
  if (/bank executable is missing/i.test(rawError)) return CONTACT_STORAGE_UNAVAILABLE_NOTE;
  return rawError.includes(NOT_RUN_NOTE) ? translateHostError(rawError) : NOT_RUN_NOTE;
}

/** Summary appended to the popup basics status after saving values to contact storage. */
export function contactSavedNote(count: number): string {
  return `Saved ${count} contact ${count === 1 ? "value" : "values"} in contact storage.`;
}

/** Fallback note when contact storage could not be reached and values were saved in answers. */
export function contactFallbackNote(count: number): string {
  return `Contact storage could not be reached, so ${count === 1 ? "1 contact value was" : `${count} contact values were`} saved with your answers.`;
}

/** Plain-language fail-closed error when saved contacts cannot be read before Draft, Suggest, or Review. */
export function contactsUnavailableForAction(action: "Draft" | "Suggest" | "Review", note?: string): string {
  const detail = note ? translateHostError(note) : NOT_RUN_NOTE;
  return `${action} cancelled: could not read your saved contacts (${detail}).`;
}

/** Plain-language drafting help messages for account and contact-storage failures. */
export const DRAFT_COPY = {
  account: "Vani could not start with your Anthropic account. Check your Anthropic account in the Vani Apply app's Settings.",
  unavailable: "Vani could not read your saved contacts, so this request was cancelled.",
} as const;

/** All centralized user-visible strings, verified by automated jargon-guard tests. */
export function allUserCopyStrings(): string[] {
  return [
    NOT_RUN_NOTE,
    CONTACT_STORAGE_UNAVAILABLE_DETAIL,
    CONTACT_STORAGE_UNAVAILABLE_NOTE,
    CONTACT_FROM_BANK,
    contactSavedNote(1),
    contactSavedNote(2),
    contactFallbackNote(1),
    contactFallbackNote(2),
    contactsUnavailableForAction("Draft", CONTACT_STORAGE_UNAVAILABLE_NOTE),
    contactsUnavailableForAction("Suggest", NOT_RUN_NOTE),
    contactsUnavailableForAction("Review", NOT_RUN_NOTE),
    DRAFT_COPY.account,
    DRAFT_COPY.unavailable,
  ];
}
