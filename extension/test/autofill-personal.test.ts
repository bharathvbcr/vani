import { describe, expect, test } from "bun:test";
import { CONTACT_BY_ID } from "../src/contacts";
import { FIELDTRIAGE_PERSONAL, personalShape, personalValue, personalWording } from "../src/legal";
import { MAX_BANK, buildAutofillRequest, holdsIdentifying, identifyingWords, parseAutofillReply, personalAnswer, type ReviewSource } from "../src/autofilljob";
import type { Answer, Bank, FieldInfo } from "../src/types";

// Synthetic sentinels only: each stands for a personal value (name, contact, work authorization) that must never be sent
// for review. None is a real person's data.
const NOW = "2026-11-01T00:00:00.000Z";
function info(label: string, over: Partial<FieldInfo> = {}): FieldInfo {
  return { kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [], ...over };
}
function answer(key: string, value: string[], over: Partial<Answer> = {}): Answer {
  return { key, labels: [key], kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: NOW, review: false, ...over };
}
function bankOf(answers: Answer[], captureSelfId = false): Bank {
  return { version: 1, answers: Object.fromEntries(answers.map(a => [a.key, a])), settings: { captureSelfId, disabledHosts: [] } };
}
function src(i: FieldInfo, over: Partial<ReviewSource> = {}): ReviewSource {
  return { info: i, value: i.value, ...over };
}
const JOB = { company: "Acme", title: "Engineer", description: "Build things." };
const HREF = "https://boards.example.invalid/acme/1";
function build(sources: ReviewSource[], bank: Bank) {
  const r = buildAutofillRequest(sources, { provider: "claude-code", job: JOB, href: HREF, bank });
  if (!r.ok) throw new Error(r.error);
  return r.built;
}
function absent(json: string, sentinels: readonly string[]): void {
  for (const s of sentinels) expect([s, json.includes(s)]).toEqual([s, false]);
}

/** One saved answer per category and per route by which it is read as personal; each value is its own sentinel. */
const PERSONAL_ANSWERS: readonly Answer[] = [
  // name: given, family, full, preferred, former
  answer("first name", ["Zqgiven"]),
  answer("last name", ["Zqfamily"]),
  answer("full name", ["Zqfull Zqname"]),
  answer("preferred name", ["Zqpreferred"]),
  answer("former names", ["Zqformer"]),
  // contact: email, phone, postal address and its parts, personal URLs
  answer("email", ["zq7mail@example.invalid"], { kind: "email" }),
  answer("phone", ["+1 555 010 7777"], { kind: "tel" }),
  answer("street address", ["77 Zqsentinel Way"]),
  answer("address line 2", ["Zqunit 9"]),
  answer("city", ["Zqcity"]),
  answer("state", ["Zqstate"]),
  answer("postal code", ["Zq-0000"]),
  answer("country", ["Zqcountry"]),
  answer("linkedin", ["https://www.linkedin.com/in/zq7link"]),
  answer("github", ["github.com/zq7gh"]),
  answer("website", ["zq7site.example.invalid"], { kind: "url" }),
  // work authorization: authorised to work, sponsorship, visa and citizenship status
  answer("are you authorized to work in the us", ["Zqauthorized"]),
  answer("will you require sponsorship", ["Zqsponsorship"]),
  answer("visa status", ["Zqvisa"]),
  answer("citizenship", ["Zqcitizenship"]),
  // routes other than the key: one wording among several, the kind alone, the value's shape alone, an autocomplete token
  answer("q1", ["Zqwording"], { labels: ["Team", "  YOUR LEGAL SURNAME  ", "Q1"] }),
  answer("q2", ["0123"], { labels: ["Q2"], kind: "tel" }),
  answer("q3", ["reach me at zq7shape@example.invalid"], { labels: ["Q3"] }),
  answer("address-level1", ["Zqautotoken"], { labels: [] }),
  answer("q4", ["Zqsignature"], { labels: ["Q4"], signatures: ["boards.example.invalid|applicant_first_name"] }),
];
const ANSWER_SENTINELS = ["Zqgiven", "Zqfamily", "Zqfull", "Zqpreferred", "Zqformer", "zq7mail", "555 010 7777", "Zqsentinel", "Zqunit", "Zqcity",
  "Zqstate", "Zq-0000", "Zqcountry", "zq7link", "zq7gh", "zq7site", "Zqauthorized", "Zqsponsorship", "Zqvisa", "Zqcitizenship", "Zqwording",
  "0123", "zq7shape", "Zqautotoken", "Zqsignature"];

describe("what is sent for review holds no personal value", () => {
  test("a personal saved answer goes as its key, wordings and kind with value_withheld, and no value", () => {
    const b = build([src(info("Years of Go"))], bankOf([...PERSONAL_ANSWERS, answer("years of go", ["Zqnonpersonal"])]));
    const json = JSON.stringify(b.request);
    absent(json, ANSWER_SENTINELS);
    expect(json).toContain("Zqnonpersonal");
    for (const a of b.request.bank) {
      if (a.key === "years of go") { expect(a.value).toEqual(["Zqnonpersonal"]); continue; }
      expect([a.key, a.value, a.value_withheld]).toEqual([a.key, undefined, true]);
    }
    expect(b.request.bank.length).toBe(PERSONAL_ANSWERS.length + 1);
    expect(b.trimmed.withheld).toBe(PERSONAL_ANSWERS.length);
    // The values stay here, for the reply.
    expect(b.local.get("first name")).toEqual(["Zqgiven"]);
  });
  test("an answer saved under an older rule, with no sensitivity at all, is read again", () => {
    const old: Bank = { version: 1, answers: JSON.parse('{"email":{"key":"email","labels":["Email"],"kind":"text","value":["zq7old@example.invalid"],"signatures":[],"uses":1,"fills":0,"updatedAt":"2026-01-01T00:00:00.000Z","review":false}}'), settings: { captureSelfId: false, disabledHosts: [] } };
    const b = build([src(info("Years of Go"))], old);
    absent(JSON.stringify(b.request), ["zq7old"]);
    expect(b.request.bank[0]).toMatchObject({ key: "email", value_withheld: true });
  });
  test("a field's current value is not sent when the field or its value is personal, by every route", () => {
    const bank = bankOf([answer("first name", ["Zqgivenanswer"]), answer("years of go", ["7"])]);
    const b = build([
      src(info("  LEGAL FIRST NAME *  ", { value: ["Zqlabel"] })),                                        // a0 the question
      src(info("Q", { name: "applicant[last_name]", value: ["Zqnameattr"] })),                           // a1 the name attribute
      src(info("Q17", { autocomplete: "section-a given-name", value: ["Zqautocomplete"] })),             // a2 the autocomplete token only
      src(info("Contact", { kind: "email", value: ["zq7kind@example.invalid"] })),                     // a3 the kind
      src(info("How did you hear about us?", { value: ["Zqfillkey"] }), { filledBy: { key: "first name", review: true } }), // a4 Fill wrote it from a personal answer
      src(info("Anything else?", { kind: "textarea", value: ["call +1 555 010 8888"] })),               // a5 a typed value's shape
      src(info("Team", { value: ["zqgivenanswer"] })),                                                  // a6 a personal answer's value under a neutral question
      src(info("Do you require sponsorship?", { kind: "select", options: ["Yes", "No"], value: ["No"] })), // a7 work authorization
      src(info("Notes", { kind: "textarea", value: ["v ".repeat(900) + "zq7deep@example.invalid"] })),   // a8 a long value, a contact detail deep in it
      src(info("Years of Go", { value: ["Zqnonpersonalfield"] }), { filledBy: { key: "years of go", review: false } }), // a9 sent
    ], bank);
    const json = JSON.stringify(b.request);
    absent(json, ["Zqlabel", "Zqnameattr", "Zqautocomplete", "zq7kind", "Zqfillkey", "555 010 8888", "zqgivenanswer", "Zqgivenanswer", "zq7deep"]);
    expect(b.request.fields.map(f => [f.id, f.value_withheld === true, f.value === undefined])).toEqual([
      ["a0", true, true], ["a1", true, true], ["a2", true, true], ["a3", true, true], ["a4", true, true],
      ["a5", true, true], ["a6", true, true], ["a7", true, true], ["a8", true, true], ["a9", false, false],
    ]);
    expect(json).toContain("Zqnonpersonalfield");
    // The question, its kind and its options still go: the provider needs them to choose.
    expect(b.request.fields[7]).toMatchObject({ label: "Do you require sponsorship?", kind: "select", options: ["Yes", "No"] });
    expect(b.trimmed.withheld).toBe(9 + 1);
  });
  test("an empty personal field carries no marker; a question shaped like a contact value is not sent at all", () => {
    const b = build([src(info("Email", { kind: "email" })), src(info("Send updates to zq7q@example.invalid?")), src(info("Years of Go"))], bankOf([]));
    expect(b.request.fields.map(f => f.label)).toEqual(["Email", "Years of Go"]);
    expect(b.request.fields[0]!.value_withheld).toBeUndefined();
    expect(b.trimmed.excludedFields).toBe(1);
    absent(JSON.stringify(b.request), ["zq7q"]);
  });
  test("past 200 options, which ones survive is never chosen by a personal value", () => {
    const opts = Array.from({ length: 250 }, (_, i) => `Place ${i}`);
    const b = build([src(info("Country", { kind: "select", options: opts, value: ["Place 240"] }))], bankOf([answer("country", ["Place 249"])]));
    const sent = b.request.fields[0]!.options!;
    expect(sent.length).toBe(200);
    expect(sent).not.toContain("Place 240");
    expect(sent).not.toContain("Place 249");
  });
  test("an empty bank, and a bank of 1000 answers half of them personal", () => {
    const empty = build([src(info("Years of Go", { value: ["7"] }))], bankOf([]));
    expect(empty.request.bank).toEqual([]);
    expect(empty.trimmed.withheld).toBe(0);
    const many = Array.from({ length: 1000 }, (_, i) => i % 2 === 0
      ? answer(`email ${i}`, [`zq${i}@example.invalid`], { updatedAt: new Date(Date.UTC(2026, 0, 1, 0, 0, i)).toISOString() })
      : answer(`skill ${i}`, [`Skill${i}`], { updatedAt: new Date(Date.UTC(2026, 0, 1, 0, 0, i)).toISOString() }));
    const b = build([src(info("Years of Go"))], bankOf(many));
    expect(b.request.bank.length).toBe(MAX_BANK);
    expect(JSON.stringify(b.request)).not.toMatch(/zq\d+@example\.invalid/);
    expect(b.trimmed.withheld).toBe(b.request.bank.filter(a => a.key.startsWith("email")).length);
  });
  test("no setting turns a personal value back on; self-ID with its setting on goes without its value; secrets stay out", () => {
    const answers = [answer("first name", ["Zqgiven"]), answer("gender", ["Zqgender"], { sensitivity: "self_id" }), answer("ssn", ["Zqsecret"], { sensitivity: "secret" })];
    for (const selfId of [false, true]) {
      const b = build([src(info("Years of Go"))], bankOf(answers, selfId));
      absent(JSON.stringify(b.request), ["Zqgiven", "Zqgender", "Zqsecret"]);
      expect(b.request.bank.map(a => a.key).sort()).toEqual(selfId ? ["first name", "gender"] : ["first name"]);
    }
  });
});

describe("personalAnswer reads every route", () => {
  test("each personal answer above is personal, and a plain one is not", () => {
    for (const a of PERSONAL_ANSWERS) expect([a.key, personalAnswer(a)]).toEqual([a.key, true]);
    expect(personalAnswer(answer("years of go", ["7"]))).toBe(false);
    expect(personalAnswer(answer("  ", ["x"], { labels: [] }))).toBe(true); // nothing to read: fails closed
  });
});

describe("the reply: a withheld answer is filled here, never by the provider", () => {
  const bank = bankOf([
    answer("first name", ["Zqgiven"]),
    answer("work authorization", ["Yes"], { labels: ["Are you legally authorized to work in the United States?"] }),
    answer("country", ["Zqland"]),
    answer("languages spoken", ["English", "Zqspeak"], { labels: ["Languages"] }),
    answer("years of go", ["7"]),
  ]);
  const sent = build([
    src(info("Preferred first name")),                                                                                     // a0 text
    src(info("Are you legally authorized to work in the United States?", { kind: "radio", options: ["Yes", "No"] })),    // a1 choice
    src(info("Country", { kind: "select" })),                                                                              // a2 options unknown
    src(info("Short", { maxChars: 3 })),                                                                                   // a3 limit
    src(info("Nickname", { value: ["Zqtyped"] })),                                                                         // a4 typed
    src(info("Spoken", { kind: "select", options: ["English", "Zqspeak"] })),                                              // a5 single choice
  ], bank);
  const pick = (id: string, over: Record<string, unknown> = {}) => ({ id, action: "set", value_withheld: true, from: ["first name"], basis: "bank", confidence: "high", reason: "saved", ...over });
  const parse = (fields: unknown[]) => {
    const r = parseAutofillReply({ provider: "claude-code", fields, withheld: 4 }, sent, "claude-code");
    if (!r.ok) throw new Error(r.error);
    return r;
  };
  test("a pick by key is filled with the saved value: text, a choice, and a choice whose options were not read", () => {
    const r = parse([pick("a0"), pick("a1", { from: ["work authorization"] }), pick("a2", { from: ["country"] })]);
    expect(r.dropped).toEqual([]);
    expect(r.withheld).toBe(4);
    expect(r.proposals).toEqual([
      { id: "a0", action: "set", text: "Zqgiven", from: ["first name"], basis: "bank", confidence: "high", reason: "saved", copy: true },
      { id: "a1", action: "set", values: ["Yes"], from: ["work authorization"], basis: "bank", confidence: "high", reason: "saved", copy: true },
      { id: "a2", action: "set", text: "Zqland", from: ["country"], basis: "bank", confidence: "high", reason: "saved", copy: true },
    ]);
  });
  test("a reply that gives a value for a withheld key, builds from it, or names it beside another is dropped", () => {
    const why = (p: Record<string, unknown>) => { const r = parse([p]); expect(r.proposals).toEqual([]); return r.dropped.map(d => d.why); };
    expect(why(pick("a0", { text: "Zqguess" }))).toEqual(["a value for a saved answer the provider was not shown"]);
    expect(why(pick("a1", { from: ["work authorization"], option_indexes: [1] }))).toEqual(["a value for a saved answer the provider was not shown"]);
    expect(why(pick("a1", { from: ["work authorization"], values: ["No"] }))).toEqual(["a value for a saved answer the provider was not shown"]);
    expect(why({ id: "a0", action: "set", text: "Zqguess", from: ["first name"], basis: "bank", reason: "r" })).toEqual(["a value for a saved answer the provider was not shown"]);
    expect(why(pick("a0", { basis: "derived" }))).toEqual(["a value built from a saved answer the provider was not shown"]);
    expect(why(pick("a0", { from: ["first name", "years of go"] }))).toEqual(["a saved answer the provider was not shown can only be named alone"]);
    expect(why(pick("a0", { from: ["middle name"] }))).toEqual(["it does not name saved answers that were sent"]);
    expect(why(pick("a3"))).toEqual(["the saved answer is 7 characters and the field takes 3"]);
    expect(why(pick("a4"))).toEqual(["the person typed this value"]);
    expect(why(pick("a5", { from: ["languages spoken"] }))).toEqual(["the saved answer is several options for a single choice"]);
    expect(why(pick("a2", { from: ["languages spoken"] }))).toEqual(["the field's options are unknown and the saved answer holds several values"]);
  });
  test("a pick vani withheld by its own reading is filled from the value sent", () => {
    const own = build([src(info("Years of Go"))], bankOf([answer("years of go", ["7"])]));
    const r = parseAutofillReply({ fields: [{ id: "a0", action: "set", value_withheld: true, from: ["years of go"], basis: "bank", confidence: "high", reason: "r" }] }, own, "manvi");
    if (!r.ok) throw new Error(r.error);
    expect(r.proposals).toEqual([{ id: "a0", action: "set", text: "7", from: ["years of go"], basis: "bank", confidence: "high", reason: "r", copy: true }]);
  });
});

describe("the contract vector (vani reads the same file)", () => {
  test("the request is what this extension builds; vani's reply is filled into the applied values", async () => {
    const v = await Bun.file(new URL("./vectors/autofill-withheld.json", import.meta.url)).json();
    const b = buildAutofillRequest([
      src(info("Legal first name", { value: ["Zqgiven"] }), { filledBy: { key: "first name", review: false } }),
      src(info("Are you legally authorized to work in the United States?", { kind: "radio", options: ["Yes", "No"] })),
      src(info("Email", { kind: "email" })),
      src(info("Years of Go", { value: ["7"] }), { filledBy: { key: "years of go", review: false } }),
      src(info("Preferred work arrangement (search)", { kind: "select" })),
    ], {
      provider: "claude-code", job: JOB, href: HREF,
      bank: bankOf([
        answer("first name", ["Zqgiven"], { labels: ["First name"] }),
        answer("email", ["zq7@example.invalid"], { labels: ["Email"], kind: "email" }),
        answer("work authorization", ["Yes"], { labels: ["Are you legally authorized to work in the United States?"], kind: "radio" }),
        answer("years of go", ["7"], { labels: ["Years of Go"] }),
        answer("arrangement", ["Fully remote"], { labels: ["Preferred work arrangement"] }),
      ]),
    });
    if (!b.ok) throw new Error(b.error);
    expect(b.built.request).toEqual(v.request);
    const r = parseAutofillReply({ provider: "claude-code", ...v.vani_reply }, b.built, "claude-code");
    if (!r.ok) throw new Error(r.error);
    expect(r.dropped).toEqual([]);
    expect(r.withheld).toBe(v.vani_reply.withheld);
    expect(r.proposals.map(p => ({ id: p.id, ...(p.values ? { values: p.values } : { text: p.text }) }))).toEqual(v.applied);
  });
});

describe("the classifier is fieldtriage's", () => {
  test("FIELDTRIAGE_PERSONAL is fieldtriage.go's patterns, character for character", async () => {
    const go = await Bun.file(new URL("../../internal/decide/fieldtriage/fieldtriage.go", import.meta.url)).text();
    const lits: Record<string, string> = {};
    for (const m of go.matchAll(/(\w+RE)\s*=\s*regexp\.MustCompile\(`([^`]*)`\)/g)) lits[m[1]!] = m[2]!;
    expect(Object.keys(FIELDTRIAGE_PERSONAL).sort()).toEqual(["emailShapeRE", "personalRE", "phoneShapeRE", "urlShapeRE"]);
    for (const [k, v] of Object.entries(FIELDTRIAGE_PERSONAL)) expect([k, lits[k]]).toEqual([k, v]);
  });
  test("the shared vectors read alike here and in Go (internal/autofill TestPersonalVectors)", async () => {
    const v = await Bun.file(new URL("./vectors/personal.json", import.meta.url)).json();
    expect(v.wordings.length).toBeGreaterThan(20);
    for (const c of v.wordings) expect([c.text.slice(0, 60), personalWording(c.text)]).toEqual([c.text.slice(0, 60), c.personal]);
    for (const c of v.values) expect([c.text.slice(0, 60), personalValue(c.text)]).toEqual([c.text.slice(0, 60), c.personal]);
  });
  test("what cannot be read is personal", () => {
    for (const x of [undefined, null, 7, {}, "q".repeat(1001)]) {
      expect(personalWording(x)).toBe(true);
      expect(personalValue(x)).toBe(true);
      expect(personalShape(x)).toBe(true);
    }
    expect(personalWording("")).toBe(false);
  });
});

describe("a saved name or contact value inside other text is not sent there either", () => {
  const bank = bankOf([
    answer("q_1", ["Zqadaname Zqlovesurname"], { labels: ["Full name"] }),
    answer("q_2", ["Zqtownplace"], { labels: ["City"] }),
    answer("q_3", ["Yes"], { labels: ["Are you legally authorized to work here?"] }),
    answer("q_4", ["zq7neutral"], { labels: ["Contact handle"] }),
    answer("years of go", ["7"]),
  ]);
  test("a question, option or typed value holding one is left out or withheld; a place, a short word or a yes is not", () => {
    const b = build([
      src(info("Thanks Zqadaname, what is your notice period?")),
      src(info("Who referred you?", { kind: "select", options: ["Zqadaname Zqlovesurname", "Nobody"] })),
      src(info("Tell us about yourself", { kind: "textarea", value: ["I am zqadaname and I build tools."] })),
      src(info("Preferred office", { kind: "select", options: ["Zqtownplace", "Remote"], value: ["Remote"] })),
      src(info("Anything else?", { kind: "textarea", value: ["Yes, happy to relocate to Zqtownplace."] })),
      src(info("Reply to", { value: ["see ZQ7NEUTRAL at example dot invalid"] })),
      src(info("Notes", { value: ["Ada"] })),
    ], bank);
    const json = JSON.stringify(b.request);
    absent(json, ["Zqadaname", "zqadaname", "Zqlovesurname", "ZQ7NEUTRAL", "notice period", "Who referred"]);
    for (const s of ["Preferred office", "Remote", "relocate to Zqtownplace", "\"Ada\""]) expect([s, json.includes(s)]).toEqual([s, true]);
    const byLabel = new Map(b.request.fields.map(f => [f.label, f]));
    expect(byLabel.get("Tell us about yourself")?.value_withheld).toBe(true);
    expect(byLabel.get("Tell us about yourself")?.value).toBeUndefined();
    expect(byLabel.get("Reply to")?.value_withheld).toBe(true);
    expect(byLabel.get("Anything else?")?.value_withheld).toBeUndefined();
    expect(b.trimmed.excludedFields).toBe(2);
  });
  test("a saved answer whose value holds a saved name, under a neutral key and wording, is withheld too", () => {
    const b = build([src(info("Years of Go"))], bankOf([
      answer("full name", ["Zqadaname Zqlovesurname"]),
      answer("q_9", ["Referred by Zqadaname"], { labels: ["Referral note"] }),
    ]));
    absent(JSON.stringify(b.request), ["Zqadaname", "Zqlovesurname"]);
    expect(b.request.bank.find(a => a.key === "q_9")?.value_withheld).toBe(true);
  });
  test("a field Fill wrote from Jarvis, under any catalog key, sends no value", () => {
    for (const key of Object.values(CONTACT_BY_ID)) {
      expect([key, personalWording(key)]).toEqual([key, true]);
      const b = build([src(info("Q17", { value: ["Zqjarvisvalue"] }), { filledBy: { key, review: false } })], bankOf([]));
      absent(JSON.stringify(b.request), ["Zqjarvisvalue"]);
      expect(b.request.fields[0]?.value_withheld).toBe(true);
    }
  });
  test("a withheld pick is filled from an option past the 200 sent", () => {
    const options = [...Array.from({ length: 260 }, (_, i) => `Zqoption ${i}`), "Zqlastland"];
    const sent = build([src(info("Country", { kind: "select", options }))], bankOf([answer("country", ["Zqlastland"])]));
    expect(sent.request.fields[0]?.options?.length).toBe(200);
    expect(sent.request.fields[0]?.options?.includes("Zqlastland")).toBe(false);
    const r = parseAutofillReply({ provider: "claude-code", withheld: 1, fields: [
      { id: "a0", action: "set", value_withheld: true, from: ["country"], basis: "bank", confidence: "high", reason: "saved" },
    ] }, sent, "claude-code");
    if (!r.ok) throw new Error(r.error);
    expect(r.dropped).toEqual([]);
    expect(r.proposals.map(p => [p.id, p.values])).toEqual([["a0", ["Zqlastland"]]]);
  });
});

describe("the containment vector (vani reads the same file)", () => {
  interface ContainmentVector {
    bank: { key: string; labels: string[]; kind: string; value: string[] }[];
    withheld_answers: string[];
    texts: { text: string; holds: boolean }[];
  }
  const load = async (): Promise<{ v: ContainmentVector; bank: Answer[] }> => {
    const v: ContainmentVector = await Bun.file(new URL("./vectors/personal-containment.json", import.meta.url)).json();
    return { v, bank: v.bank.map(a => answer(a.key, a.value, { labels: a.labels, kind: a.kind })) };
  };
  test("each text holds a saved name or contact value, or does not, as vani reads it", async () => {
    const { v, bank } = await load();
    expect(v.texts.length).toBeGreaterThan(0);
    const idents = identifyingWords(bank.filter(a => personalAnswer(a)));
    for (const c of v.texts) expect([c.text, holdsIdentifying(c.text, idents)]).toEqual([c.text, c.holds]);
  });
  test("the same saved answers are withheld", async () => {
    const { v, bank } = await load();
    const b = build([src(info("Years of Go"))], bankOf(bank));
    const held = b.request.bank.filter(a => a.value_withheld === true).map(a => a.key).sort();
    expect(held).toEqual([...v.withheld_answers].sort());
    absent(JSON.stringify(b.request), ["Zqadaname", "Zqbeaname", "Zqcalname", "zq7mail"]);
  });
});
