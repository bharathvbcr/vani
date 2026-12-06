import { describe, expect, test } from "bun:test";
import { buildAutofillRequest, holdsIdentifying, identifyingWording, ownNameWording, identifyingWords, personalAnswer, type ReviewSource } from "../src/autofilljob";
import type { Answer, Bank, FieldInfo, Match } from "../src/types";

// The one bug's shape on the wire: a string that reaches the request without passing the personal-data check.
// Synthetic data only; vani's internal/autofill review_leak_test.go reads the same vectors and plants the same sentinel.
const NOW = "2026-11-01T00:00:00.000Z";
const HREF = "https://boards.example.invalid/acme/1";
function info(label: string, over: Partial<FieldInfo> = {}): FieldInfo {
  return { kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [], ...over };
}
function answer(key: string, value: string[], over: Partial<Answer> = {}): Answer {
  return { key, labels: [key], kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: NOW, review: false, ...over };
}
function bankOf(answers: Answer[]): Bank {
  return { version: 1, answers: Object.fromEntries(answers.map(a => [a.key, a])), settings: { captureSelfId: false, disabledHosts: [] } };
}
function src(i: FieldInfo, over: Partial<ReviewSource> = {}): ReviewSource {
  return { info: i, value: i.value, ...over };
}
const JOB = { company: "Acme", title: "Engineer", description: "Build things." };
function build(sources: ReviewSource[], bank: Bank, job = JOB) {
  const r = buildAutofillRequest(sources, { provider: "claude-code", job, href: HREF, bank });
  if (!r.ok) throw new Error(r.error);
  return r.built;
}

interface Leaf { parent: Record<string, unknown> | unknown[]; key: string | number }
/** Every string in a plain object tree, by where it sits, so a field added later is planted too. */
function leaves(root: unknown, out: Leaf[] = []): Leaf[] {
  if (Array.isArray(root)) root.forEach((v, i) => { if (typeof v === "string") out.push({ parent: root, key: i }); else leaves(v, out); });
  else if (typeof root === "object" && root !== null) {
    for (const [k, v] of Object.entries(root)) { if (typeof v === "string") out.push({ parent: root as Record<string, unknown>, key: k }); else leaves(v, out); }
  }
  return out;
}

const SENTINEL = "Zqsentinel";
function plantable(nameKey = "first name", nameLabel = "First name") {
  const match: Match = { answer: answer("years of go", ["7"]), via: "label", score: 0.9, value: ["7"], note: "a note" };
  return {
    sources: [
      src(info("Years of Go", { name: "yog", autocomplete: "off", value: ["7"] }), { filledBy: { key: "years of go", review: false }, match, reason: "no_match" }),
      src(info("Work arrangement", { kind: "select", options: ["Hybrid", "Remote"], value: ["Remote"] }), { filledBy: { key: "arrangement", review: true } }),
    ],
    bank: bankOf([
      answer(nameKey, [SENTINEL], { labels: [nameLabel], signatures: ["boards.example.invalid|applicant_first_name"] }),
      answer("years of go", ["7"], { labels: ["Years of Go", "Experience with Go"] }),
      answer("arrangement", ["Remote"], { labels: ["Preferred work arrangement"] }),
    ]),
    job: { company: "Acme", title: "Engineer", description: "Build things.\nSecond line." },
    href: HREF,
  };
}

describe("every string that reaches the request has passed the check", () => {
  // The value is saved under each kind of own-name wording and under contact-detail wordings, so the walk covers the rule for each.
  for (const [key, label] of [["first name", "First name"], ["name", "Name"], ["full name as shown on your license", "Full name as shown on your license"],
    ["email address", "Email address"], ["street address", "Street address"], ["postal code", "Postal code"], ["linkedin", "LinkedIn"], ["github", "GitHub profile"], ["website", "Personal website"], ["tel-national", "tel-national"]] as const) {
    test(`a saved value (saved as "${label}") planted in any input string never reaches the wire request`, () => {
      const n = leaves(plantable(key, label)).length;
      expect(n).toBeGreaterThan(30);
      const leaked: number[] = [];
      for (let i = 0; i < n; i++) {
        const o = plantable(key, label);
        const l = leaves(o)[i]!;
        (l.parent as Record<string | number, unknown>)[l.key] = "ping " + SENTINEL + " pong";
        const r = buildAutofillRequest(o.sources, { provider: "claude-code", job: o.job, href: o.href, bank: o.bank });
        if (r.ok && JSON.stringify(r.built.request).toLowerCase().includes(SENTINEL.toLowerCase())) leaked.push(i);
      }
      expect(leaked).toEqual([]);
    });
  }
});

interface Scenario {
  bank: { key: string; labels: string[]; kind: string; value: string[] }[];
  questions: { text: string; kind?: string; options?: string[]; value?: string[]; sent: boolean; value_sent?: boolean }[];
  description_lines: { text: string; kept: boolean }[];
}
interface Vector {
  contact_wordings: { text: string; searched: boolean }[];
  own_names: { text: string; own: boolean }[];
  scenarios: Scenario[];
  bank: { key: string; labels: string[]; kind: string; value: string[] }[];
  answers: { key: string; labels: string[]; value: string[]; key_sent: boolean; labels_sent: string[] }[];
  postings: { job: { company: string; title: string; description: string }; sent: { company: string; title: string; description: string } }[];
}
const loadVector = async (): Promise<Vector> => Bun.file(new URL("./vectors/personal-containment.json", import.meta.url)).json();
const vectorBank = (v: Vector): Answer[] => v.bank.map(a => answer(a.key, a.value, { labels: a.labels, kind: a.kind }));

describe("the containment vector's answers and postings (vani reads the same file)", () => {
  test("an answer's key and wordings are read; a key that names a person leaves the answer out", async () => {
    const v = await loadVector();
    expect(v.answers.length).toBeGreaterThan(5);
    for (const c of v.answers) {
      const b = build([src(info("Years of Go"))], bankOf([...vectorBank(v), answer(c.key, c.value, { labels: c.labels })]));
      const got = b.request.bank.find(a => a.key === c.key);
      expect([c.key, got !== undefined]).toEqual([c.key, c.key_sent]);
      if (got) expect([c.key, got.labels ?? []]).toEqual([c.key, c.labels_sent]);
      const json = JSON.stringify(b.request).toLowerCase();
      for (const s of ["zqadaname", "zqbeaname", "zq7mail", "zq7other"]) expect([c.key, s, json.includes(s)]).toEqual([c.key, s, false]);
    }
  });
  test("the posting: company and title with a saved value or a contact token are empty; description lines are dropped one by one", async () => {
    const v = await loadVector();
    expect(v.postings.length).toBeGreaterThan(3);
    for (const c of v.postings) {
      const b = build([src(info("Years of Go"))], bankOf(vectorBank(v)), c.job);
      const j = b.request.job;
      expect({ company: j.company, title: j.title, description: j.description }).toEqual(c.sent);
    }
  });
});

describe("which saved answers are searched for inside other text: the own-name rule, in both directions (vani reads the same file)", () => {
  test("a name that is not the applicant's hides nothing; the applicant's own name, however worded, is found", async () => {
    const v = await loadVector();
    expect(v.scenarios.length).toBeGreaterThan(6);
    for (const c of v.scenarios) {
      const who = c.bank[0]!.labels[0]!;
      const job = { company: "Acme", title: "Engineer", description: c.description_lines.map(l => l.text).join("\n") };
      const b = build(c.questions.map(q => src(info(q.text, { kind: (q.kind ?? "text") as FieldInfo["kind"], options: q.options ?? [], value: q.value ?? [] }))), bankOf(c.bank.map(a => answer(a.key, a.value, { labels: a.labels, kind: a.kind }))), job);
      const sent = b.request.fields.map(f => f.label);
      // Whether or not a value is searched for in other text, the saved answer itself is withheld.
      for (const a of b.request.bank) expect([who, a.key, a.value_withheld, a.value ?? []]).toEqual([who, a.key, true, []]);
      for (const q of c.questions) {
        expect([who, q.text, sent.includes(q.text)]).toEqual([who, q.text, q.sent]);
        const f = b.request.fields.find(x => x.label === q.text);
        if (q.value_sent !== undefined) expect([who, q.text, (f?.value?.length ?? 0) > 0 && f?.value_withheld !== true]).toEqual([who, q.text, q.value_sent]);
      }
      const got = b.request.job.description.split("\n");
      for (const l of c.description_lines) expect([who, l.text, got.includes(l.text)]).toEqual([who, l.text, l.kept]);
    }
  });
});

describe("a wording with no name word is searched for only when it names a contact detail (vani reads the same file)", () => {
  test("each wording names a contact detail of the applicant, or not, as vani reads it", async () => {
    const v = await loadVector();
    expect(v.contact_wordings.length).toBeGreaterThan(49);
    for (const c of v.contact_wordings) expect([c.text, identifyingWording(c.text)]).toEqual([c.text, c.searched]);
  });
});

describe("the own-name rule's word lists match vani's", () => {
  test("each wording is the applicant's own name, or not, as vani reads it", async () => {
    const v = await loadVector();
    expect(v.own_names.length).toBeGreaterThan(99);
    for (const c of v.own_names) expect([c.text, ownNameWording(c.text)]).toEqual([c.text, c.own]);
  });
});

describe("a person's name is identifying; a school, company or employer name is not", () => {
  const bank = bankOf([
    answer("school name", ["Zqstate University"], { labels: ["School name"] }),
    answer("company name", ["Zqcompanyco"], { labels: ["Current company name"] }),
    answer("employer name", ["Zqemployerco"], { labels: ["Employer name"] }),
    answer("reference name", ["Zqrefperson"], { labels: ["Reference name"] }),
    answer("program name", ["Zqprogram"], { labels: ["Program name"] }),
    answer("first name", ["Zqadaname"], { labels: ["First name"] }),
  ]);
  test("such fields stay, and a typed sentence with the word university is not withheld", () => {
    const b = build([
      src(info("Which university did you attend?")),
      src(info("Highest degree", { kind: "select", options: ["High school", "University degree", "Other"] })),
      src(info("Have you worked at Zqcompanyco before?", { kind: "radio", options: ["Yes", "No"] })),
      src(info("Describe a project", { kind: "textarea", value: ["Built a tool at university"] })),
      src(info("Thanks Zqadaname, what is your notice period?")),
    ], bank);
    expect(b.request.fields.map(f => f.label)).toEqual(["Which university did you attend?", "Highest degree", "Have you worked at Zqcompanyco before?", "Describe a project"]);
    const project = b.request.fields[3]!;
    expect([project.value_withheld, project.value]).toEqual([undefined, ["Built a tool at university"]]);
    const idents = identifyingWords(Object.values(bank.answers).filter(a => personalAnswer(a)));
    expect(idents).toEqual(["zqadaname"]);
    expect(holdsIdentifying("Which university did you attend?", idents)).toBe(false);
  });
  test("known limit, decided: a first name that is also a common word leaves its field out; withholding wins", () => {
    const b = build([src(info("Will you relocate?", { kind: "radio", options: ["Yes", "No"] })), src(info("Years of Go"))], bankOf([answer("first name", ["Will"], { labels: ["First name"] })]));
    expect(b.request.fields.map(f => f.label)).toEqual(["Years of Go"]);
  });
});

describe("a long value is read like any other, up to the 8000-character bound", () => {
  const essay = "I enjoy building reliable tools. ".repeat(250).slice(0, 7000);
  test("a long essay in a field and in a saved answer is sent whole", () => {
    const b = build([src(info("Summary", { kind: "textarea", value: [essay] }), { })], bankOf([answer("experience summary", [essay], { labels: ["Summary"] })]));
    expect(b.request.fields[0]!.value).toEqual([essay]);
    expect(b.request.fields[0]!.value_withheld).toBeUndefined();
    expect(b.request.bank[0]!.value).toEqual([essay]);
  });
  test("a contact detail anywhere in it, across a window edge too, is still withheld", () => {
    for (const at of [10, 960, 3500, 6900]) {
      const long = essay.slice(0, at) + " write to zq7long@example.invalid " + essay.slice(at);
      const b = build([src(info("Summary", { kind: "textarea", value: [long] }))], bankOf([]));
      expect([at, b.request.fields[0]!.value_withheld, JSON.stringify(b.request).includes("zq7long")]).toEqual([at, true, false]);
    }
  });
  test("a long digit run is read as a number; reading is a few passes of a bounded window, not one pass per character", () => {
    const b = build([src(info("Notes", { kind: "textarea", value: ["1 ".repeat(4000)] }))], bankOf([]));
    expect(b.request.fields[0]!.value_withheld).toBe(true);
  });
});
