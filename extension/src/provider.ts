// Lightweight AI review provider metadata shared between content.js, popup.js, and drafting.js
// without pulling autofilljob.ts into always-on content.js.

import { clean, clip } from "./guards";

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
