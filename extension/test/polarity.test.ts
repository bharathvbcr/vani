import { describe, expect, test } from "bun:test";
import { type Answer, type Bank, type FieldInfo, emptyBank } from "../src/types";
import { BASICS_HOST, applyAnswerEdit, exportBank, inferPolarity, mergeCapture, parseBank } from "../src/bank";
import { mapChoiceFor, matchField, valueChoice } from "../src/match";
import { basicsFields, basicsValues } from "../src/basics";
import { targetProfileFromBank } from "../src/relevance";

const now = new Date("2026-10-19T12:00:00Z");
const later = new Date("2026-10-20T12:00:00Z");

function field(p: Partial<FieldInfo>): FieldInfo {
  return { kind: "text", label: "", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [], ...p };
}

function answer(p: Partial<Answer> & { key: string }): Answer {
  return {
    labels: [p.key],
    kind: "select",
    value: ["No"],
    sensitivity: "standard",
    signatures: [],
    uses: 1,
    fills: 0,
    updatedAt: now.toISOString(),
    review: false,
    ...p,
  };
}

describe("inferPolarity", () => {
  test("recognizes canonical and unambiguous verbose yes/no answers", () => {
    expect(inferPolarity(["Yes"])).toBe("yes");
    expect(inferPolarity(["No"])).toBe("no");
    expect(inferPolarity(["true"])).toBe("yes");
    expect(inferPolarity(["false"])).toBe("no");
    expect(inferPolarity(["I agree"])).toBe("yes");
    expect(inferPolarity(["I do not"])).toBe("no");
    expect(inferPolarity(["No, I will not require sponsorship"])).toBe("no");
    expect(inferPolarity(["No, I will not require sponsorship now or in the future"])).toBe("no");
    expect(inferPolarity(["No, sponsorship is not needed"])).toBe("no");
    expect(inferPolarity(["Yes, I will require sponsorship"])).toBe("yes");
    expect(inferPolarity(["Yes, I am legally authorized to work in the United States without sponsorship"])).toBe("yes");
  });

  test("rejects ambiguous, caveated, contradictory, empty, or multi-valued answers", () => {
    for (const v of [
      [],
      [""],
      ["Yes", "No"],
      ["Maybe"],
      ["Prefer not to say"],
      ["No, but I will require it after OPT"],
      ["Yes, if relocated"],
      ["Yes, only for remote roles"],
      ["Yes, depending on location"],
      ["No, not sure yet"],
      ["Yes, maybe"],
      ["Yes / No"],
      ["Yes or No"],
      ["Yes, I do not require sponsorship"],
      ["No, I will require sponsorship in the future"],
      ["I do not require sponsorship"], // no leading yes/no
      ["No, " + "a".repeat(220)],
    ]) {
      expect([v, inferPolarity(v)]).toEqual([v, undefined]);
    }
  });
});

describe("parseBank polarity validation and backfill", () => {
  test("round-trips banks with explicit polarity and accepts legacy banks without polarity", () => {
    const bank: Bank = {
      version: 1,
      answers: {
        "visa sponsorship": answer({
          key: "visa sponsorship",
          value: ["No, I will not require sponsorship"],
          polarity: "no",
        }),
        "first name": answer({
          key: "first name",
          kind: "text",
          value: ["Ada"],
        }),
      },
      settings: { captureSelfId: false, disabledHosts: [] },
    };
    const parsed = parseBank(exportBank(bank)).bank;
    expect(parsed.answers["visa sponsorship"]?.polarity).toBe("no");
    expect(parsed.answers["visa sponsorship"]?.value).toEqual(["No, I will not require sponsorship"]);
    expect(parsed.answers["first name"]?.polarity).toBeUndefined();
  });

  test("backfills polarity on load for existing yesno intent entries with unambiguous leading polarity", () => {
    const legacy = {
      version: 1,
      answers: {
        "do you require visa sponsorship": {
          key: "do you require visa sponsorship",
          labels: ["do you require visa sponsorship"],
          kind: "select",
          value: ["No, I will not require sponsorship"],
          sensitivity: "standard",
          signatures: [],
          uses: 2,
          fills: 1,
          updatedAt: now.toISOString(),
          review: false,
        },
        "are you authorized to work in the us": {
          key: "are you authorized to work in the us",
          labels: ["are you authorized to work in the us"],
          kind: "select",
          value: ["Yes, I am authorized without sponsorship"],
          sensitivity: "standard",
          signatures: [],
          uses: 1,
          fills: 0,
          updatedAt: now.toISOString(),
          review: false,
        },
        "open to relocation": {
          key: "open to relocation",
          labels: ["open to relocation"],
          kind: "select",
          value: ["No, but maybe next year"],
          sensitivity: "standard",
          signatures: [],
          uses: 1,
          fills: 0,
          updatedAt: now.toISOString(),
          review: false,
        },
        "city": {
          key: "city",
          labels: ["city"],
          kind: "text",
          value: ["Yes"],
          sensitivity: "standard",
          signatures: [],
          uses: 1,
          fills: 0,
          updatedAt: now.toISOString(),
          review: false,
        },
      },
      settings: { captureSelfId: false, disabledHosts: [] },
    };
    const parsed = parseBank(JSON.stringify(legacy)).bank;
    expect(parsed.answers["do you require visa sponsorship"]?.polarity).toBe("no");
    expect(parsed.answers["do you require visa sponsorship"]?.value).toEqual(["No, I will not require sponsorship"]);
    expect(parsed.answers["are you authorized to work in the us"]?.polarity).toBe("yes");
    // Ambiguous / caveated yesno row is NOT backfilled.
    expect(parsed.answers["open to relocation"]?.polarity).toBeUndefined();
    // Non-yesno row is NOT backfilled.
    expect(parsed.answers["city"]?.polarity).toBeUndefined();
  });

  test("rejects invalid polarity values", () => {
    for (const bad of ["maybe", "", "YES", "NO", null, true, 1, {}]) {
      const raw = {
        version: 1,
        answers: {
          "visa sponsorship": {
            key: "visa sponsorship",
            labels: ["visa sponsorship"],
            kind: "select",
            value: ["No"],
            polarity: bad,
            sensitivity: "standard",
            signatures: [],
            uses: 1,
            fills: 0,
            updatedAt: now.toISOString(),
            review: false,
          },
        },
        settings: { captureSelfId: false, disabledHosts: [] },
      };
      expect(() => parseBank(JSON.stringify(raw))).toThrow(/invalid polarity/);
    }
  });
});

describe("mergeCapture polarity capture and sibling propagation", () => {
  test("preserves raw portal wording, records polarity, and propagates canonical values to siblings", () => {
    // Seed a clean basic row with "Yes"
    const seeded = mergeCapture(emptyBank(), basicsFields({ "visa-sponsorship": "Yes" }), BASICS_HOST, now).bank;
    expect(seeded.answers["visa sponsorship"]?.value).toEqual(["Yes"]);
    expect(seeded.answers["visa sponsorship"]?.polarity).toBe("yes");

    // Capture a verbose "No, I will not require sponsorship" on Portal A
    const captured = mergeCapture(seeded, [
      field({
        kind: "select",
        label: "Will you now or in the future require sponsorship for employment visa status?",
        options: ["Yes, I will require sponsorship", "No, I will not require sponsorship"],
        value: ["No, I will not require sponsorship"],
      }),
    ], "boards.greenhouse.io", later).bank;

    // Portal A row keeps raw wording and records polarity: "no" (matched owner or new row)
    const portalKey = Object.keys(captured.answers).find(k => captured.answers[k]!.value[0] === "No, I will not require sponsorship");
    expect(portalKey).toBeDefined();
    expect(captured.answers[portalKey!]?.polarity).toBe("no");
  });

  test("propagates polarity and canonical Yes/No to clean basic and disagreeing sibling rows", () => {
    // Start with a clean basic row ("Yes") and a separate sibling row ("Yes, I need sponsorship")
    const bank: Bank = {
      version: 1,
      answers: {
        "visa sponsorship": answer({
          key: "visa sponsorship",
          labels: ["visa sponsorship"],
          value: ["Yes"],
          polarity: "yes",
        }),
        "do you need visa sponsorship": answer({
          key: "do you need visa sponsorship",
          labels: ["do you need visa sponsorship"],
          value: ["Yes, I need sponsorship"],
          polarity: "yes",
          signatures: ["portal-b.example|q_sponsor"],
        }),
      },
      settings: { captureSelfId: false, disabledHosts: [] },
    };

    const next = mergeCapture(bank, [
      field({
        kind: "select",
        label: "Will you require visa sponsorship?",
        name: "sponsorship_q",
        value: ["No, I will not require sponsorship"],
      }),
    ], "portal-a.example", later).bank;

    // The target row (most-used/newest owner or new key) has raw wording and polarity: "no"
    const all = Object.values(next.answers);
    expect(all.every(a => a.polarity === "no")).toBe(true);
    // Clean basic row keeps canonical "No" if it was a sibling (not the target)
    const basic = next.answers["visa sponsorship"]!;
    expect(basic.polarity).toBe("no");
    const sibling = next.answers["do you need visa sponsorship"]!;
    expect(sibling.polarity).toBe("no");
    // No row still holds contradictory "Yes"
    expect(all.every(a => !a.value[0]!.toLowerCase().startsWith("yes"))).toBe(true);
  });

  test("does not overwrite sibling answers when captured polarity is ambiguous", () => {
    const bank: Bank = {
      version: 1,
      answers: {
        "visa sponsorship": answer({
          key: "visa sponsorship",
          labels: ["visa sponsorship"],
          value: ["No"],
          polarity: "no",
          uses: 1,
        }),
        "sponsorship question": answer({
          key: "sponsorship question",
          labels: ["sponsorship question"],
          value: ["No, sponsorship is not needed"],
          polarity: "no",
          uses: 5,
        }),
      },
      settings: { captureSelfId: false, disabledHosts: [] },
    };

    const next = mergeCapture(bank, [
      field({
        kind: "select",
        label: "Sponsorship question",
        value: ["No, but I will require it after OPT"],
      }),
    ], "portal-a.example", later).bank;

    // Captured target row stores the raw text with polarity omitted (not stale "no")
    expect(next.answers["sponsorship question"]?.value).toEqual(["No, but I will require it after OPT"]);
    expect(next.answers["sponsorship question"]?.polarity).toBeUndefined();
    // Sibling basic row is NOT overwritten
    expect(next.answers["visa sponsorship"]?.value).toEqual(["No"]);
    expect(next.answers["visa sponsorship"]?.polarity).toBe("no");
  });
});

describe("cross-portal choice matching and single checkboxes via polarity", () => {
  test("verbose sponsorship capture fills plain Yes/No select, radio, single checkbox, and differently worded verbose options", () => {
    const bank = mergeCapture(emptyBank(), [
      field({
        kind: "select",
        label: "Will you now or in the future require sponsorship for employment visa status?",
        options: ["Yes, I will require sponsorship", "No, I will not require sponsorship"],
        value: ["No, I will not require sponsorship"],
      }),
    ], "portal-a.example", now).bank;

    // Portal B: plain ["Yes", "No"] select
    const selectMatch = matchField(
      field({ kind: "select", label: "Do you require visa sponsorship?", options: ["Yes", "No"] }),
      bank,
      "portal-b.example",
    );
    expect(selectMatch?.value).toEqual(["No"]);
    expect(selectMatch?.review).toBe(false);

    // Portal B: plain ["Yes", "No"] radio
    const radioMatch = matchField(
      field({ kind: "radio", label: "Do you require visa sponsorship?", options: ["Yes", "No"] }),
      bank,
      "portal-b.example",
    );
    expect(radioMatch?.value).toEqual(["No"]);
    expect(radioMatch?.review).toBe(false);

    // Single checkbox
    const checkboxMatch = matchField(
      field({ kind: "checkbox", label: "Do you require visa sponsorship?", options: ["I require sponsorship"] }),
      bank,
      "portal-b.example",
    );
    expect(checkboxMatch?.value).toEqual(["no"]);
    expect(checkboxMatch?.review).toBe(false);

    // Portal C: distinct verbose options
    const verboseMatch = matchField(
      field({
        kind: "select",
        label: "Will you require visa sponsorship to work in the United States?",
        options: ["Yes, I will need sponsorship", "No, sponsorship is not needed"],
      }),
      bank,
      "portal-c.example",
    );
    expect(verboseMatch?.value).toEqual(["No, sponsorship is not needed"]);
    expect(verboseMatch?.review).toBe(false);
  });

  test("preserves walk candidate refusal and authorizationWording guards", () => {
    // An answer with NO polarity and unmappable options on a legal question must still be refused
    const bank: Bank = {
      version: 1,
      answers: {
        "older": answer({
          key: "visa sponsorship",
          labels: ["visa sponsorship"],
          value: ["No"],
          polarity: "no",
          updatedAt: now.toISOString(),
        }),
        "newer": answer({
          key: "do you require visa sponsorship",
          labels: ["do you require visa sponsorship"],
          value: ["No, but I will require it after OPT"],
          // polarity intentionally absent (ambiguous)
          updatedAt: later.toISOString(),
        }),
      },
      settings: { captureSelfId: false, disabledHosts: [] },
    };

    // Newer confident candidate cannot map onto ["Yes", "No"] -> walk must stop and return null (not fall back to older)
    const m = matchField(
      field({ kind: "select", label: "Do you require visa sponsorship?", options: ["Yes", "No"] }),
      bank,
      "portal-b.example",
    );
    expect(m).toBeNull();

    // authorizationWording guard: partial token overlap without matching polarity is still rejected
    expect(
      mapChoiceFor(
        "Authorized to work in the US",
        ["Authorized to work in Canada", "Not authorized"],
        "Are you authorized to work in the United States?",
      ),
    ).toBeNull();
  });

  test("valueChoice uses polarity for single checkbox when value is verbose", () => {
    const a = answer({
      key: "visa sponsorship",
      value: ["No, I will not require sponsorship"],
      polarity: "no",
    });
    expect(valueChoice(field({ kind: "checkbox", label: "Require sponsorship?", options: ["Yes"] }), a)).toEqual({
      value: ["no"],
      inferred: false,
    });
  });
});

describe("basicsValues and targetProfileFromBank prefer polarity", () => {
  test("basicsValues returns canonical Yes/No when polarity is present", () => {
    const bank = mergeCapture(emptyBank(), [
      field({
        kind: "select",
        label: "Will you now or in the future require visa sponsorship?",
        value: ["No, I will not require sponsorship"],
      }),
    ], "portal-a.example", now).bank;

    expect(basicsValues(bank)["visa-sponsorship"]).toBe("No");
  });

  test("targetProfileFromBank prefers polarity over free-text parsing", () => {
    const bank: Bank = {
      version: 1,
      answers: {
        "visa sponsorship": answer({
          key: "visa sponsorship",
          labels: ["visa sponsorship"],
          value: ["Portal-specific option text"],
          polarity: "yes",
        }),
        "open to working in person": answer({
          key: "open to working in person",
          labels: ["open to working in person"],
          value: ["Portal-specific remote preference"],
          polarity: "no",
        }),
      },
      settings: { captureSelfId: false, disabledHosts: [] },
    };

    const profile = targetProfileFromBank(bank);
    expect(profile.requiresSponsorship).toBe(true);
    expect(profile.openToRemote).toBe(true);
  });
});

describe("manual edit recomputes or clears polarity", () => {
  test("applyAnswerEdit updates polarity when edited to opposite value and clears when ambiguous", () => {
    const bank = mergeCapture(emptyBank(), [
      field({
        kind: "select",
        label: "Do you require visa sponsorship?",
        value: ["No, I will not require sponsorship"],
      }),
    ], "portal-a.example", now).bank;
    const key = "do you require visa sponsorship";
    expect(bank.answers[key]?.polarity).toBe("no");

    // Edit to "Yes" -> polarity flips to "yes"
    const flipped = applyAnswerEdit(bank, key, ["Yes"], false, later);
    expect(flipped.answers[key]?.value).toEqual(["Yes"]);
    expect(flipped.answers[key]?.polarity).toBe("yes");

    // Edit to ambiguous string -> polarity is cleared
    const cleared = applyAnswerEdit(flipped, key, ["Maybe after OPT"], false, later);
    expect(cleared.answers[key]?.value).toEqual(["Maybe after OPT"]);
    expect(cleared.answers[key]?.polarity).toBeUndefined();
  });
});
