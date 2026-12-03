// Review's Apply teaches Fill: a saved answer copied as it is takes the page's wording (FieldInfo.answerOf),
// so the same question is answered next time without a model.
import { describe, expect, test } from "bun:test";
import { mergeCapture, mergeCaptureDelta } from "../src/bank";
import { AI_ATTR, ANSWER_OF_ATTR, reviewTags } from "../src/extract";
import { normalizeLabel } from "../src/normalize";
import { matchField } from "../src/match";
import { type Answer, type Bank, type FieldInfo, emptyBank } from "../src/types";

const HOST = "jobs.example.com";
const NOW = new Date("2026-12-02T12:00:00Z");

function answer(key: string, labels: string[], value: string[], over: Partial<Answer> = {}): Answer {
  return { key, labels, kind: "text", value, sensitivity: "standard", signatures: [], uses: 2, fills: 0, updatedAt: "2026-11-01T00:00:00.000Z", review: false, ...over };
}
function field(label: string, value: string[], over: Partial<FieldInfo> = {}): FieldInfo {
  return { kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value, ...over };
}
function bankOf(...answers: Answer[]): Bank {
  return { ...emptyBank(), answers: Object.fromEntries(answers.map(a => [a.key, a])) };
}

const NEW_WORDING = "Which channel led you to this posting?";

describe("answerOf", () => {
  test("the wording joins the saved answer, no new answer is made, and the next Fill matches it", () => {
    const bank = bankOf(answer("heard", ["Where did you hear about us?"], ["LinkedIn"]));
    expect(matchField(field(NEW_WORDING, []), bank, HOST, NOW.getTime())?.answer.key).not.toBe("heard");
    const r = mergeCapture(bank, [field(NEW_WORDING, ["LinkedIn"], { answerOf: "heard" })], HOST, NOW);
    expect(Object.keys(r.bank.answers)).toEqual(["heard"]);
    expect(r.updated).toBe(1);
    expect(r.added).toBe(0);
    const heard = r.bank.answers.heard!;
    expect(heard.labels.length).toBe(2);
    expect(heard.value).toEqual(["LinkedIn"]);
    expect(heard.review).toBe(false);
    expect(heard.uses).toBe(3);
    const m = matchField(field(NEW_WORDING, []), r.bank, HOST, NOW.getTime());
    expect(m?.answer.key).toBe("heard");
    expect(m?.value).toEqual(["LinkedIn"]);
  });

  test("without the hint the same capture makes a second answer under its own key", () => {
    const bank = bankOf(answer("heard", ["Where did you hear about us?"], ["LinkedIn"]));
    const r = mergeCapture(bank, [field(NEW_WORDING, ["LinkedIn"])], HOST, NOW);
    expect(Object.keys(r.bank.answers).length).toBe(2);
    expect(r.bank.answers.heard!.labels).toEqual(["Where did you hear about us?"]);
  });

  test("a hint is ignored when the value differs, the answer is gone, the sensitivity or kind does not fit, or it is malformed", () => {
    const base = answer("heard", ["Where did you hear about us?"], ["LinkedIn"]);
    const cases: Array<[string, Bank, FieldInfo]> = [
      ["edited value", bankOf(base), field(NEW_WORDING, ["Indeed"], { answerOf: "heard" })],
      ["unknown key", bankOf(base), field(NEW_WORDING, ["LinkedIn"], { answerOf: "nope" })],
      ["prototype key", bankOf(base), field(NEW_WORDING, ["LinkedIn"], { answerOf: "__proto__" })],
      ["empty key", bankOf(base), field(NEW_WORDING, ["LinkedIn"], { answerOf: "" })],
      ["oversized key", bankOf(base), field(NEW_WORDING, ["LinkedIn"], { answerOf: "x".repeat(100_000) })],
      ["self-id answer", bankOf({ ...base, sensitivity: "self_id" }), field(NEW_WORDING, ["LinkedIn"], { answerOf: "heard" })],
      ["choice answer, text field", bankOf({ ...base, kind: "select" }), field(NEW_WORDING, ["LinkedIn"], { answerOf: "heard" })],
    ];
    for (const [name, bank, f] of cases) {
      const r = mergeCapture(bank, [f], HOST, NOW);
      expect(r.bank.answers.heard?.labels ?? [], name).not.toContain(NEW_WORDING.toLowerCase().replace(/[?]/g, "").trim());
      expect(r.bank.answers.heard?.labels.length ?? 1, name).toBe(1);
    }
  });

  test("a wording that would make the answer sensitive is not joined", () => {
    const bank = bankOf(answer("heard", ["Where did you hear about us?"], ["LinkedIn"]));
    const r = mergeCapture(bank, [field("Social security number", ["LinkedIn"], { answerOf: "heard" })], HOST, NOW);
    expect(r.bank.answers.heard!.labels.length).toBe(1);
  });

  test("a choice copied as it is joins the same way", () => {
    const bank = bankOf(answer("sponsor", ["Do you require sponsorship to work in the US?"], ["No"], { kind: "radio" }));
    const f = field("Will you need a visa sponsored by us?", ["No"], { kind: "radio", options: ["Yes", "No"], answerOf: "sponsor" });
    const r = mergeCapture(bank, [f], HOST, NOW);
    expect(Object.keys(r.bank.answers)).toEqual(["sponsor"]);
    expect(r.bank.answers.sponsor!.labels.length).toBe(2);
  });
});

describe("an AI value Review applied (FieldInfo.aiApplied)", () => {
  const POST = "https://jobs.example.com/acme/jobs/1";
  const salary = (over: Partial<Answer> = {}) => answer("desired salary", ["Desired salary"], ["150000"], { uses: 5, ...over });
  const basics = () => answer("salary expectations", ["salary expectations"], ["150000"], { uses: 1 });

  test("never overwrites a confident answer to the same question or its intent siblings, and is not saved beside them", () => {
    const bank = bankOf(salary({ signatures: ["jobs.example.com|salary"] }), basics());
    const f = field("Expected salary", ["165000"], { aiApplied: true, drafted: true, name: "salary" });
    const r = mergeCapture(bank, [f], HOST, NOW, POST);
    expect(r.bank.answers["desired salary"]).toEqual(bank.answers["desired salary"]!);
    expect(r.bank.answers["salary expectations"]).toEqual(bank.answers["salary expectations"]!);
    // Fill takes the newest answer to an intent (match.walk): a review row here would replace the person's answer on
    // every form that asks about salary. The confident answer already fills this wording, so nothing is saved.
    expect(Object.keys(r.bank.answers).sort()).toEqual(["desired salary", "salary expectations"]);
    expect(r.added + r.updated).toBe(0);
    for (const l of ["Desired salary", "Expected salary", "Salary expectations"]) {
      const m = matchField(field(l, []), r.bank, HOST, NOW.getTime(), "https://jobs.example.com/acme/jobs/2");
      expect(m?.value, l).toEqual(["150000"]);
      expect(m?.review, l).toBe(false);
    }
  });

  test("a contact basic or an exact wording a confident answer holds is the same: not saved", () => {
    const linkedin = answer("linkedin", ["LinkedIn"], ["https://linkedin.com/in/ada"]);
    const r1 = mergeCapture(bankOf(linkedin), [field("LinkedIn Profile URL", ["https://linkedin.com/in/x"], { aiApplied: true })], HOST, NOW, POST);
    expect(r1.bank.answers).toEqual(bankOf(linkedin).answers);
    const worded = answer("lang", ["favourite programming language"], ["Go"]);
    const r2 = mergeCapture(bankOf(worded), [field("Favourite programming language", ["Rust"], { aiApplied: true })], HOST, NOW, POST);
    expect(r2.bank.answers).toEqual(bankOf(worded).answers);
  });

  test("beside a confident answer to the same words (no intent): not saved, so the person's answer keeps filling every wording", () => {
    const lang = answer("favourite programming language", ["favourite programming language"], ["Go"], { signatures: ["jobs.example.com|lang"] });
    const bank = bankOf(lang);
    const r = mergeCapture(bank, [field("Programming language (favourite)", ["Rust"], { aiApplied: true, aiValue: ["Rust"], name: "lang" })], HOST, NOW, POST);
    expect(r.bank.answers).toEqual(bank.answers);
    expect(r.added).toBe(0);
    for (const wording of ["Favourite programming language", "Your favourite programming language"]) {
      const m = matchField(field(wording, []), r.bank, HOST, NOW.getTime(), "https://jobs.example.com/acme/jobs/2");
      expect([m?.answer.key, m?.review], wording).toEqual(["favourite programming language", false]);
    }
  });

  test("with no answer owning the question: saved under its own key, for review, on any posting, with no site id", () => {
    const bank = bankOf(answer("city", ["City"], ["Austin"]));
    const r = mergeCapture(bank, [field("Programming language (favourite)", ["Rust"], { aiApplied: true, aiValue: ["Rust"], name: "lang" })], HOST, NOW, POST);
    const own = r.bank.answers["programming language favourite"]!;
    expect(own.value).toEqual(["Rust"]);
    expect(own.review).toBe(true);
    expect(own.postingKey).toBeUndefined();
    expect(own.signatures).toEqual([]);
    expect(r.added).toBe(1);
    const y = matchField(field("Programming language (favourite)", []), r.bank, HOST, NOW.getTime(), "https://jobs.example.com/acme/jobs/2");
    expect([y?.value, y?.review]).toEqual([["Rust"], true]);
  });

  test("a confident answer under the field's own key is left alone", () => {
    const bank = bankOf(answer("expected salary", ["expected salary"], ["150000"]));
    const r = mergeCapture(bank, [field("Expected salary", ["165000"], { aiApplied: true })], HOST, NOW, POST);
    expect(r.bank.answers["expected salary"]).toEqual(bank.answers["expected salary"]!);
    expect(r.added + r.updated).toBe(0);
  });

  test("a confident answer under the autocomplete key the field is saved under is left alone too", () => {
    const zip = answer("postal code", ["postal code"], ["94110"]);
    const r = mergeCapture(bankOf(zip), [field("Expected salary", ["165000"], { aiApplied: true, autocomplete: "postal-code" })], HOST, NOW, POST);
    expect(r.bank.answers).toEqual(bankOf(zip).answers);
  });

  test("a review answer under the field's own key takes the value, stays for review, and loses its posting binding", () => {
    const bank = bankOf(answer("expected salary", ["expected salary"], ["150000"], { review: true, postingKey: "https://jobs.example.com/acme/jobs/0" }));
    const r = mergeCapture(bank, [field("Expected salary", ["165000"], { aiApplied: true })], HOST, NOW, POST);
    const a = r.bank.answers["expected salary"]!;
    expect(a.value).toEqual(["165000"]);
    expect(a.review).toBe(true);
    expect(a.postingKey).toBeUndefined();
    expect(r.updated).toBe(1);
  });

  test("without the flag the same capture still stores into the concept owner (the person's own answer)", () => {
    const bank = bankOf(salary());
    const r = mergeCapture(bank, [field("Expected salary", ["165000"])], HOST, NOW, POST);
    expect(r.bank.answers["desired salary"]!.value).toEqual(["165000"]);
    expect(r.bank.answers["expected salary"]).toBeUndefined();
  });
});

describe("answerOf against other holders of the wording", () => {
  const own = normalizeLabel(NEW_WORDING);

  test("a direct answer under the field's own key that is not the hinted one wins: the hint is ignored", () => {
    const bank = bankOf(answer("heard", ["Where did you hear about us?"], ["LinkedIn"]), answer(own, [own], ["Indeed"]));
    const r = mergeCapture(bank, [field(NEW_WORDING, ["LinkedIn"], { answerOf: "heard" })], HOST, NOW);
    expect(r.bank.answers.heard!.labels).toEqual(["Where did you hear about us?"]);
    expect(r.bank.answers[own]!.value).toEqual(["LinkedIn"]);
  });

  test("when the hinted answer takes the wording, no other answer keeps it", () => {
    const bank = bankOf(answer("heard", ["Where did you hear about us?"], ["LinkedIn"]), answer("channel", ["channel", own], ["Indeed"]));
    const r = mergeCapture(bank, [field(NEW_WORDING, ["LinkedIn"], { answerOf: "heard" })], HOST, NOW);
    expect(r.bank.answers.heard!.labels).toContain(own);
    expect(r.bank.answers.channel!.labels).toEqual(["channel"]);
    // The input bank is not edited in place (mergeCaptureDelta diffs by identity).
    expect(bank.answers.channel!.labels).toEqual(["channel", own]);
    const d = mergeCaptureDelta(bank, [field(NEW_WORDING, ["LinkedIn"], { answerOf: "heard" })], HOST, NOW);
    expect(d.upsert.map(a => a.key).sort()).toEqual(["channel", "heard"]);
  });
});

describe("Review's tags on the page (extract.reviewTags)", () => {
  const el = (attrs: Record<string, string>) => ({ getAttribute: (n: string) => attrs[n] ?? null });
  test("the copied answer and the AI flag are read from the element", () => {
    expect(reviewTags(el({ [ANSWER_OF_ATTR]: "heard" }))).toEqual({ answerOf: "heard" });
    expect(reviewTags(el({ [AI_ATTR]: "1" }))).toEqual({ aiApplied: true });
    expect(reviewTags(el({ [AI_ATTR]: JSON.stringify(["Rust"]) }))).toEqual({ aiApplied: true, aiValue: ["Rust"] });
    expect(reviewTags(el({ [AI_ATTR]: "{not json" }))).toEqual({});
    expect(reviewTags(el({ [AI_ATTR]: JSON.stringify([1, 2]) }))).toEqual({});
    expect(reviewTags(el({}))).toEqual({});
    expect(reviewTags(undefined)).toEqual({});
    expect(reviewTags(el({ [ANSWER_OF_ATTR]: "", [AI_ATTR]: "0" }))).toEqual({});
    expect(reviewTags(el({ [ANSWER_OF_ATTR]: "x".repeat(100_000) }))).toEqual({});
  });
});

describe("an AI value beside the person's own answers", () => {
  test("a confident answer that owns the question by concept keeps it: the AI value is not saved", () => {
    const bank = bankOf(answer("favourite programming language", ["Favourite programming language"], ["Go"]));
    const ai = field("Programming language (favourite)", ["Rust"], { aiApplied: true, aiValue: ["Rust"] });
    const r = mergeCapture(bank, [ai], HOST, NOW);
    expect(Object.keys(r.bank.answers)).toEqual(["favourite programming language"]);
    expect(matchField(field("Your favourite programming language", []), r.bank, HOST, NOW.getTime())?.value).toEqual(["Go"]);
  });

  test("a value the person changed after the Apply is saved as their own confident answer", () => {
    const bank = bankOf();
    const edited = field("Favourite colour", ["green"], { aiApplied: true, aiValue: ["Blue"] });
    const r = mergeCapture(bank, [edited], HOST, NOW);
    const saved = Object.values(r.bank.answers);
    expect(saved.length).toBe(1);
    expect(saved[0]!.value).toEqual(["green"]);
    expect(saved[0]!.review).toBe(false);
  });

  test("the provider's value, unchanged, is saved for review", () => {
    const r = mergeCapture(bankOf(), [field("Favourite colour", ["Blue"], { aiApplied: true, aiValue: [" blue "] })], HOST, NOW);
    const saved = Object.values(r.bank.answers);
    expect(saved.length).toBe(1);
    expect(saved[0]!.review).toBe(true);
  });
});
