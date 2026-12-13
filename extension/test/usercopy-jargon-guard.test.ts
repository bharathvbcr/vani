import { describe, expect, test } from "bun:test";
import { CONTACT_FROM_BANK } from "../src/fill";
import { contactFallback, readChoice, readGet, readImport } from "../src/contacts";
import { DRAFT_HELP, draftHelp } from "../src/draft";
import {
  CONTACT_STORAGE_UNAVAILABLE_NOTE,
  allUserCopyStrings,
  contactFallbackNote,
  contactSavedNote,
  contactStorageErrorNote,
  contactsUnavailableForAction,
  translateHostError,
} from "../src/usercopy";
import type { FieldInfo } from "../src/types";

const BANNED_PATTERNS: ReadonlyArray<readonly [string, RegExp]> = [
  ["Jarvis", /\bJarvis\b/i],
  ["rkb", /\brkb\b/i],
  ["Lappi", /\bLappi\b/i],
  ["DevPrism", /\bDevPrism\b/i],
  ["decide.daily_usd", /decide\.daily_usd/i],
  ["anthropic-account", /anthropic-account/i],
  ["bank executable is missing", /bank executable is missing/i],
  ["vani run-once", /vani run-once/i],
  ["VANI_STATE_DIR", /VANI_STATE_DIR/],
];

function assertNoBannedJargon(text: string, label: string): void {
  for (const [name, pattern] of BANNED_PATTERNS) {
    if (pattern.test(text)) {
      throw new Error(`Banned jargon "${name}" found in ${label}: ${text}`);
    }
  }
}

describe("usercopy jargon guard", () => {
  test("all centralized user-visible strings contain no banned internal jargon", () => {
    const strings = allUserCopyStrings();
    expect(strings.length).toBeGreaterThan(0);
    for (let i = 0; i < strings.length; i++) {
      assertNoBannedJargon(strings[i]!, `allUserCopyStrings[${i}]`);
    }
    assertNoBannedJargon(CONTACT_FROM_BANK, "CONTACT_FROM_BANK");
  });

  test("all DRAFT_HELP and draftHelp outputs contain no banned internal jargon", () => {
    for (const [code, message] of Object.entries(DRAFT_HELP)) {
      assertNoBannedJargon(message, `DRAFT_HELP.${code}`);
    }
    for (const code of Object.keys(DRAFT_HELP) as Array<keyof typeof DRAFT_HELP>) {
      const msg = draftHelp({ ok: false, code, error: "raw" });
      assertNoBannedJargon(msg, `draftHelp(${code})`);
    }
  });

  test("translateHostError removes all banned internal identifiers", () => {
    const raw =
      "Jarvis failed: bank executable is missing; rkb; Lappi; DevPrism; decide.daily_usd.llm; anthropic-account doctor; vani run-once; VANI_STATE_DIR";
    const translated = translateHostError(raw);
    assertNoBannedJargon(translated, "translateHostError");
    expect(translated).toContain("contact storage");
    expect(translated).toContain("local contact storage is unavailable");
    expect(translated).toContain("resume builder");
    expect(translated).toContain("secondary classifier");
    expect(translated).toContain("skills analysis");
    expect(translated).toContain("daily spending cap");
    expect(translated).toContain("Anthropic account settings");
    expect(translated).toContain("manual job fetch");
    expect(translated).toContain("state folder");
  });

  test("contact error translation and fallback messages contain no banned internal jargon", () => {
    const rawMissing = "inputs read failed: bank executable is missing";
    expect(contactStorageErrorNote(rawMissing)).toBe(CONTACT_STORAGE_UNAVAILABLE_NOTE);
    assertNoBannedJargon(contactStorageErrorNote(rawMissing), "contactStorageErrorNote(missing)");

    const getRes = readGet({ error: rawMissing, code: "E_JARVIS" });
    expect(getRes.status).toBe("not_run");
    assertNoBannedJargon(getRes.note ?? "", "readGet(missing)");

    const choiceRes = readChoice({ error: rawMissing });
    expect(choiceRes.status).toBe("not_run");
    assertNoBannedJargon(choiceRes.note ?? "", "readChoice(missing)");

    const importRes = readImport({
      stored: ["email"],
      failed: [{ key: "phone", code: "E_JARVIS", error: rawMissing }],
    });
    expect(importRes.ok).toBe(false);
    assertNoBannedJargon(importRes.note, "readImport(missing)");

    const field: FieldInfo = {
      label: "Email",
      name: "email",
      id: "email",
      kind: "email",
      autocomplete: "email",
      required: false,
      value: ["a@example.test"],
      options: [],
      signature: "email",
    };
    const fallback = contactFallback([field], new Set(["email"]));
    expect(fallback.note).toBe(contactFallbackNote(1));
    assertNoBannedJargon(fallback.note ?? "", "contactFallback");

    for (const action of ["Draft", "Suggest", "Review"] as const) {
      const msg = contactsUnavailableForAction(action, rawMissing);
      assertNoBannedJargon(msg, `contactsUnavailableForAction(${action})`);
    }
    assertNoBannedJargon(contactSavedNote(1), "contactSavedNote(1)");
    assertNoBannedJargon(contactSavedNote(3), "contactSavedNote(3)");
  });
});
