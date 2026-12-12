import { describe, expect, test } from "bun:test";
import { type Bank, type FieldInfo, emptyBank } from "../src/types";
import { autocompleteKey, jaccard, normalizeLabel, signature, siteKey, tokens } from "../src/normalize";
import { classify } from "../src/classify";
import { MAX_ANSWERS, MAX_BANK_BYTES, exportBank, mergeBanks, mergeCapture, mergeCaptureDelta, parseBank } from "../src/bank";
import { mapChoice, matchField } from "../src/match";
import { pendingDiff } from "../src/capture";

const now = new Date("2026-10-18T12:00:00Z");

function field(p: Partial<FieldInfo>): FieldInfo {
  return { kind: "text", label: "", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [], ...p };
}

describe("normalize", () => {
  test("required markers, punctuation and case fold away", () => {
    expect(normalizeLabel("First Name *")).toBe("first name");
    expect(normalizeLabel("LinkedIn Profile (optional):")).toBe("linkedin profile");
    expect(normalizeLabel("  What’s your   e-mail?  ")).toBe("whats your e mail");
  });
  test("stems let wordings meet", () => {
    const a = tokens("Will you now or in the future require sponsorship?");
    const b = tokens("Do you require visa sponsorship now or in the future");
    expect(jaccard(a, b)).toBeGreaterThanOrEqual(0.6);
  });
  test("common rewordings meet", () => {
    expect(jaccard(tokens("LinkedIn Profile"), tokens("LinkedIn URL"))).toBe(1);
    expect(jaccard(tokens("Are you legally authorized to work in the United States?"), tokens("Are you authorized to work in the US?"))).toBeGreaterThanOrEqual(0.6);
    expect(jaccard(tokens("Mobile phone number"), tokens("Phone"))).toBe(1);
    // Different questions stay apart.
    expect(jaccard(tokens("Why do you want to work here?"), tokens("Why do you want to join us?"))).toBeLessThan(0.6);
    expect(jaccard(tokens("GitHub URL"), tokens("LinkedIn URL"))).toBe(0);
  });
  test("autocomplete keys use the last token", () => {
    expect(autocompleteKey("section-a given-name")).toBe("first name");
    expect(autocompleteKey("on")).toBe("");
  });
  test("signatures skip per-job generated names", () => {
    expect(signature("boards.greenhouse.io", { name: "first_name", automationId: "" })).toBe("greenhouse.io|first_name");
    expect(signature("boards.greenhouse.io", { name: "question_8123456", automationId: "" })).toBe("");
    expect(signature("x.io", { name: "job_application[answers_attributes][3][text_value]", automationId: "" })).toBe("");
    expect(signature("x.io", { name: "", automationId: "" })).toBe("");
    expect(siteKey("acme.wd5.myworkdayjobs.com")).toBe("myworkdayjobs.com");
  });
  test("site keys keep the company under a two-part country suffix", () => {
    // Two companies under .co.uk used to share the key "co.uk", so one's
    // learned field signatures filled the other's forms.
    expect(siteKey("jobs.acme.co.uk")).toBe("acme.co.uk");
    expect(siteKey("careers.other.co.uk")).toBe("other.co.uk");
    expect(signature("jobs.acme.co.uk", { name: "first_name", automationId: "" })).not.toBe(
      signature("careers.other.co.uk", { name: "first_name", automationId: "" }),
    );
    expect(siteKey("apply.example.com.au")).toBe("example.com.au");
    expect(siteKey("Jobs.Example.CO.JP.")).toBe("example.co.jp");
    expect(siteKey("x.ac.uk")).toBe("x.ac.uk");
    expect(siteKey("acme.co.uk")).toBe("acme.co.uk");
    // The suffix alone, and ordinary hosts, are unchanged.
    expect(siteKey("co.uk")).toBe("co.uk");
    expect(siteKey("boards.greenhouse.io")).toBe("greenhouse.io");
    expect(siteKey("jobs.lever.co")).toBe("lever.co");
    expect(siteKey("www.acme.de")).toBe("acme.de");
    // Only a two-letter country code takes three labels.
    expect(siteKey("jobs.acme.co.com")).toBe("co.com");
  });
});

describe("classify", () => {
  test("secrets are recognised by kind, autocomplete and label", () => {
    expect(classify(field({ kind: "password", label: "Create password" }))).toBe("secret");
    expect(classify(field({ label: "Card", autocomplete: "cc-number" }))).toBe("secret");
    expect(classify(field({ label: "Social Security Number" }))).toBe("secret");
    expect(classify(field({ label: "Date of Birth" }))).toBe("secret");
    expect(classify(field({ label: "Birthday" }))).toBe("secret");
    expect(classify(field({ label: "Birth day" }))).toBe("secret");
    expect(classify(field({ label: "x", name: "birthday" }))).toBe("secret");
    expect(classify(field({ label: "x", name: "ssn" }))).toBe("secret");
  });
  test("self-id is separate from secrets", () => {
    expect(classify(field({ kind: "select", label: "Gender" }))).toBe("self_id");
    expect(classify(field({ kind: "radio", label: "Are you a protected veteran?" }))).toBe("self_id");
    expect(classify(field({ label: "Email" }))).toBe("standard");
    expect(classify(field({ label: "Pinterest profile" }))).toBe("standard"); // "pin" is a whole word only
  });
});

describe("capture", () => {
  const fields = [
    field({ label: "First Name *", name: "first_name", autocomplete: "given-name", value: ["Sam"] }),
    field({ label: "Email", kind: "email", name: "email", value: ["sam@example.invalid"] }),
    field({ label: "Password", kind: "password", value: ["hunter2"] }),
    field({ label: "SSN", value: ["000-00-0000"] }),
    field({ label: "Gender", kind: "select", options: ["Male", "Female", "Decline"], value: ["Decline"] }),
    field({ label: "Resume", kind: "file", value: ["cv.pdf"] }),
    field({ label: "Website", value: [] }),
    field({ label: "Why us?", kind: "textarea", value: ["x".repeat(400)] }),
  ];

  test("stores standard answers and refuses secrets and unopted self-id", () => {
    const r = mergeCapture(emptyBank(), fields, "boards.greenhouse.io", now);
    expect(Object.keys(r.bank.answers).sort()).toEqual(["email", "first name", "why us"]);
    expect(r.added).toBe(3);
    expect(r.skippedSecret).toBe(2);
    expect(r.skippedSelfId).toBe(1);
    expect(r.skippedEmpty).toBe(1);
    expect(JSON.stringify(r.bank)).not.toContain("hunter2");
    expect(JSON.stringify(r.bank)).not.toContain("000-00-0000");
    expect(r.bank.answers["first name"]!.signatures).toEqual(["greenhouse.io|first_name"]);
    expect(r.bank.answers["why us"]!.review).toBe(true);
  });

  test("self-id is stored once enabled", () => {
    const b = emptyBank();
    b.settings.captureSelfId = true;
    const r = mergeCapture(b, fields, "boards.greenhouse.io", now);
    expect(r.bank.answers["gender"]!.sensitivity).toBe("self_id");
  });

  test("a second capture updates, keeps wordings, and the latest value wins", () => {
    const first = mergeCapture(emptyBank(), [field({ label: "Phone number", value: ["111"] })], "a.com", now).bank;
    const second = mergeCapture(first, [field({ label: "Phone Number:", value: ["222"] })], "b.com", now);
    expect(second.updated).toBe(1);
    expect(second.bank.answers["phone number"]!.value).toEqual(["222"]);
    expect(second.bank.answers["phone number"]!.uses).toBe(2);
    expect(first.answers["phone number"]!.value).toEqual(["111"]); // the input bank is not mutated
  });

  test("a bare dialling code never replaces a saved country", () => {
    // job-boards.greenhouse.io's Country shows only "+1" once United States is chosen.
    const saved = mergeCapture(emptyBank(), [field({ label: "Country", autocomplete: "country-name", value: ["United States"] })], "vani-basics", now).bank;
    const shown = field({ label: "Country", name: "country", kind: "select", value: ["+1"] });
    const r = mergeCapture(saved, [shown], "job-boards.greenhouse.io", now);
    expect(r.added + r.updated).toBe(0);
    expect(r.bank.answers["country"]!.value).toEqual(["United States"]);
    // ...and the page does not offer it as a change on every flush.
    expect(pendingDiff(saved, [shown], "job-boards.greenhouse.io").send).toEqual([]);
    // A fuller value still replaces it, and a code is kept where it is the only answer there is.
    expect(mergeCapture(saved, [{ ...shown, value: ["Canada +1"] }], "x", now).bank.answers["country"]!.value).toEqual(["Canada +1"]);
    // With nothing saved yet, a bare code is still not an answer to "Country": nothing is stored or sent.
    const fresh = mergeCapture(emptyBank(), [shown], "job-boards.greenhouse.io", now);
    expect([fresh.added, Object.keys(fresh.bank.answers)]).toEqual([0, []]);
    expect(pendingDiff(emptyBank(), [shown], "job-boards.greenhouse.io").send).toEqual([]);
    const code = mergeCapture(emptyBank(), [field({ label: "Country code", kind: "select", options: ["+1", "+44"], value: ["+1"] })], "x", now);
    expect(mergeCapture(emptyBank(), [field({ label: "Phone country", kind: "select", value: ["+44"] })], "x", now).bank.answers["phone country"]?.value).toEqual(["+44"]);
    expect(code.bank.answers["country code"]!.value).toEqual(["+1"]);
    expect(mergeCapture(code.bank, [field({ label: "Country code", kind: "select", value: ["+44"] })], "x", now).bank.answers["country code"]!.value).toEqual(["+44"]);
  });

  test("the bank is capped", () => {
    let b: Bank = emptyBank();
    const many = Array.from({ length: MAX_ANSWERS + 5 }, (_, i) => field({ label: `question ${i} text`, value: ["v"] }));
    b = mergeCapture(b, many, "a.com", now).bank;
    expect(Object.keys(b.answers).length).toBe(MAX_ANSWERS);
  });

  test("mergeCaptureDelta computes granular upsert and deleteKeys", () => {
    let b = emptyBank();
    const delta1 = mergeCaptureDelta(b, [
      field({ label: "Full Name", value: ["John Doe"] }),
      field({ label: "Phone", value: ["1234567890"] }),
    ], "greenhouse.io", now);
    expect(delta1.upsert.length).toBe(2);
    expect(delta1.deleteKeys.length).toBe(0);
    expect(delta1.counts.added).toBe(2);

    b = { ...b, answers: Object.fromEntries(delta1.upsert.map(a => [a.key, a])) };
    const delta2 = mergeCaptureDelta(b, [
      field({ label: "Full Name", value: ["Johnathan Doe"] }),
    ], "greenhouse.io", now);
    expect(delta2.upsert.length).toBe(1);
    expect(delta2.upsert[0]?.value).toEqual(["Johnathan Doe"]);
    expect(delta2.deleteKeys.length).toBe(0);
    expect(delta2.counts.updated).toBe(1);
  });
});

describe("match", () => {
  const bank = (() => {
    const b = emptyBank();
    return mergeCapture(b, [
      field({ label: "First Name", name: "first_name", autocomplete: "given-name", value: ["Sam"] }),
      field({ label: "LinkedIn Profile", value: ["https://linkedin.example/sam"] }),
      field({ label: "Will you now or in the future require sponsorship?", kind: "radio", options: ["Yes", "No"], value: ["No"] }),
      field({ label: "Are you legally authorized to work in the United States?", kind: "select", options: ["Yes", "No"], value: ["Yes"] }),
      field({ label: "Why do you want to work here?", kind: "textarea", value: ["y".repeat(400)] }),
      field({ label: "I agree to the privacy notice", kind: "checkbox", options: [], value: ["yes"] }),
    ], "boards.greenhouse.io", now).bank;
  })();

  test("same site, same field name: signature match", () => {
    const m = matchField(field({ label: "Legal given name", name: "first_name" }), bank, "job-boards.greenhouse.io");
    expect(m?.via).toBe("signature");
    expect(m?.value).toEqual(["Sam"]);
    expect(m?.review).toBe(false);
  });

  test("another site: autocomplete meaning", () => {
    const m = matchField(field({ label: "Prénom", autocomplete: "given-name" }), bank, "jobs.lever.co");
    expect(m?.via).toBe("autocomplete");
  });

  test("reworded question: fuzzy match, filled for review", () => {
    const m = matchField(field({ label: "I have read and agree to the privacy notice", kind: "checkbox", options: [] }), bank, "jobs.ashbyhq.com");
    expect(m?.via).toBe("fuzzy");
    expect(m?.value).toEqual(["yes"]);
    expect(m?.review).toBe(true);
  });

  test("reworded question with a known intent: filled confidently from the other wording", () => {
    const m = matchField(field({ label: "Do you require visa sponsorship now or in the future?", kind: "select", options: ["Select...", "Yes", "No"] }), bank, "jobs.ashbyhq.com");
    expect(m?.via).toBe("intent");
    expect(m?.value).toEqual(["No"]);
    expect(m?.review).toBe(false);
  });

  test("choices map across option wordings", () => {
    expect(mapChoice("No", ["Yes, I will", "No, I will not"])).toBe("No, I will not");
    expect(mapChoice("Yes", ["I am authorized", "I am not authorized"])).toBe(null); // no yes/no meaning: left alone
    expect(mapChoice("United States", ["Canada", "United States of America"])).toBe("United States of America");
  });

  test("a phone-country picker's dialling code does not hide the country", () => {
    // job-boards.greenhouse.io's Country list reads "United States +1".
    const gh = ["United States +1", "United States Minor Outlying Islands +1", "United Kingdom +44", "Antigua & Barbuda (+1 268)"];
    expect(mapChoice("United States", gh)).toBe("United States +1");
    expect(mapChoice("USA", gh)).toBe("United States +1");
    expect(mapChoice("Antigua & Barbuda", gh)).toBe("Antigua & Barbuda (+1 268)");
    // The reverse: an answer captured from that picker fills a plain list.
    expect(mapChoice("United States +1", ["Canada", "United States"])).toBe("United States");
    // Only a trailing "+code" is a dialling code: plain numbers still tell options apart.
    expect(mapChoice("Level 1", ["Level 1", "Level 2"])).toBe("Level 1");
    expect(mapChoice("Level 2", ["Level 1", "Level 2"])).toBe("Level 2");
    expect(mapChoice("Canada", ["United States +1", "United Kingdom +44"])).toBe(null);
  });

  test("long free text is always a draft", () => {
    const b = mergeCapture(bank, [field({ label: "Describe a project you are proud of", kind: "textarea", value: ["p".repeat(400)] })], "boards.greenhouse.io", now).bank;
    const m = matchField(field({ label: "Describe a project you are proud of", kind: "textarea" }), b, "jobs.lever.co");
    expect(m?.via).toBe("label");
    expect(m?.review).toBe(true);
  });

  test("a company-motivation essay is never filled from a saved answer, even word for word", () => {
    expect(matchField(field({ label: "Why do you want to work here?", kind: "textarea" }), bank, "jobs.lever.co")).toBe(null);
  });

  test("single checkbox follows the yes/no meaning", () => {
    const m = matchField(field({ label: "I agree to the privacy notice", kind: "checkbox" }), bank, "x.com");
    expect(m?.value).toEqual(["yes"]);
  });

  test("never matches secrets, files, or unrelated questions", () => {
    expect(matchField(field({ label: "Password", kind: "password" }), bank, "x.com")).toBeNull();
    expect(matchField(field({ label: "Social Security Number" }), bank, "x.com")).toBeNull();
    expect(matchField(field({ label: "Resume", kind: "file" }), bank, "x.com")).toBeNull();
    expect(matchField(field({ label: "Favourite colour" }), bank, "x.com")).toBeNull();
  });

  test("self-id is not filled unless enabled", () => {
    const b = emptyBank();
    b.settings.captureSelfId = true;
    const withSelf = mergeCapture(b, [field({ label: "Gender", kind: "select", options: ["Male", "Female", "Decline"], value: ["Decline"] })], "a.com", now).bank;
    const g = field({ label: "Gender", kind: "select", options: ["Male", "Female", "Decline"] });
    expect(matchField(g, withSelf, "b.com")?.value).toEqual(["Decline"]);
    withSelf.settings.captureSelfId = false;
    expect(matchField(g, withSelf, "b.com")).toBeNull();
  });
});

describe("import/export", () => {
  test("round trip", () => {
    const b = mergeCapture(emptyBank(), [field({ label: "Email", value: ["e@example.invalid"] })], "a.com", now).bank;
    const { bank, droppedSecret } = parseBank(exportBank(b));
    expect(droppedSecret).toBe(0);
    expect(bank.answers["email"]!.value).toEqual(["e@example.invalid"]);
  });

  test("malformed files are refused whole", () => {
    expect(() => parseBank("{")).toThrow();
    expect(() => parseBank(JSON.stringify({ version: 2, answers: {} }))).toThrow(/version/);
    expect(() => parseBank(JSON.stringify({ version: 1, answers: [] }))).toThrow();
    expect(() => parseBank(JSON.stringify({ version: 1, answers: { ab: { key: "different" } } }))).toThrow(/malformed/);
    expect(() => parseBank(JSON.stringify({ version: 1, answers: { ab: { key: "ab", kind: "weird", value: [], labels: [], signatures: [] } } }))).toThrow(/kind/);
    expect(() => parseBank("x".repeat(MAX_BANK_BYTES + 1))).toThrow(/larger than/);
  });

  test("round trip preserves propagated: true and defaults legacy answers without propagated to undefined", () => {
    const legacy = {
      version: 1,
      answers: {
        "visa sponsorship": {
          key: "visa sponsorship",
          labels: ["visa sponsorship"],
          kind: "select",
          value: ["No"],
          sensitivity: "standard",
          signatures: [],
          uses: 2,
          fills: 1,
          updatedAt: now.toISOString(),
          review: false,
        },
        "do you require visa sponsorship": {
          key: "do you require visa sponsorship",
          labels: ["do you require visa sponsorship"],
          kind: "select",
          value: ["No"],
          sensitivity: "standard",
          signatures: [],
          uses: 1,
          fills: 0,
          updatedAt: now.toISOString(),
          review: false,
          propagated: true,
        },
        "other question": {
          key: "other question",
          labels: ["other question"],
          kind: "text",
          value: ["hello"],
          sensitivity: "standard",
          signatures: [],
          uses: 1,
          fills: 0,
          updatedAt: now.toISOString(),
          review: false,
          propagated: false,
        },
      },
      settings: { captureSelfId: false, disabledHosts: [] },
    };
    const parsed = parseBank(JSON.stringify(legacy)).bank;
    expect(parsed.answers["visa sponsorship"]?.propagated).toBeUndefined();
    expect(parsed.answers["do you require visa sponsorship"]?.propagated).toBe(true);
    expect(parsed.answers["other question"]?.propagated).toBeUndefined();

    const roundTripped = parseBank(exportBank(parsed)).bank;
    expect(roundTripped.answers["visa sponsorship"]?.propagated).toBeUndefined();
    expect(roundTripped.answers["do you require visa sponsorship"]?.propagated).toBe(true);

    const merged = mergeBanks(emptyBank(), roundTripped);
    expect(merged.answers["visa sponsorship"]?.propagated).toBeUndefined();
    expect(merged.answers["do you require visa sponsorship"]?.propagated).toBe(true);
  });

  test("a hand-edited secret is dropped on import", () => {
    const evil = { version: 1, answers: { "social security number": { key: "social security number", kind: "text", value: ["000"], labels: [], signatures: [] } } };
    const { bank, droppedSecret } = parseBank(JSON.stringify(evil));
    expect(droppedSecret).toBe(1);
    expect(Object.keys(bank.answers)).toEqual([]);
  });
});
