// Lightweight bank constants and read-only helpers used by content scripts without pulling bank capture/import/export into content-core.js.
import type { Bank, FieldInfo } from "./types";
import { autocompleteKey, normalizeLabel } from "./normalize";

/** The capture host for answers typed in the popup: never a real site, so no per-site signature is kept. */
export const BASICS_HOST = "vani-basics";
export const MAX_ANSWERS = 2000;
export const BANK_FULL = `the answer bank is full (${MAX_ANSWERS} answers). Delete some in the popup to make room.`;
export const MAX_VALUE_CHARS = 10_000;

export function normalizeHost(h: string): string {
  return h.trim().toLowerCase().replace(/\.+$/, "");
}

export function hostDisabled(bank: Bank, host: string): boolean {
  const want = normalizeHost(host);
  return want !== "" && bank.settings.disabledHosts.some(h => normalizeHost(h) === want);
}

export function answerKey(f: Pick<FieldInfo, "label" | "autocomplete">): string {
  return autocompleteKey(f.autocomplete) || normalizeLabel(f.label);
}
