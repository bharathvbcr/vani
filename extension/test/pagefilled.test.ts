// A value the page filled itself (a resume parser) that the person moved on with: learned for review only, and only where no answer
// holds the question (bank.mergeCapture, FieldInfo.pageFilled; owner's decision 2026-12-08). Synthetic values only.
import { describe, expect, test } from "bun:test";
import { mergeCapture } from "../src/bank";
import { type Answer, type Bank, type FieldInfo, emptyBank } from "../src/types";

const HOST = "acme.wd5.myworkdayjobs.com";
const NOW = new Date("2026-12-08T12:00:00Z");
const field = (label: string, value: string[], over: Partial<FieldInfo> = {}): FieldInfo =>
  ({ kind: "text", label, name: "gradeAverage", autocomplete: "", automationId: "", options: [], required: false, value, pageFilled: true, ...over });
const answer = (key: string, value: string[], over: Partial<Answer> = {}): Answer =>
  ({ key, labels: [key], kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-12-01T00:00:00Z", review: false, ...over });
const bankWith = (...as: Answer[]): Bank => ({ ...emptyBank(), answers: Object.fromEntries(as.map(a => [a.key, a])) });

describe("page-filled values", () => {
  test("a question with no answer: saved for review, with no site id and no posting", () => {
    const r = mergeCapture(emptyBank(), [field("Overall Result (GPA)", ["3.5"])], HOST, NOW, "posting-1");
    const a = r.bank.answers["overall result gpa"]!;
    expect({ value: a.value, review: a.review, signatures: a.signatures, postingKey: a.postingKey }).toEqual({ value: ["3.5"], review: true, signatures: [], postingKey: undefined });
    expect(r.added).toBe(1);
  });
  test("an answer the person gave is never changed by one", () => {
    const b = bankWith(answer("overall result gpa", ["3.9"]));
    const r = mergeCapture(b, [field("Overall Result (GPA)", ["2.0"])], HOST, NOW);
    expect(r.bank.answers["overall result gpa"]).toEqual(b.answers["overall result gpa"]);
    expect(r.added + r.updated).toBe(0);
  });
  test("nor one held under its site id", () => {
    const b = bankWith(answer("gpa", ["3.9"], { signatures: ["myworkdayjobs.com|gradeAverage"] }));
    const r = mergeCapture(b, [field("Overall Result (GPA)", ["2.0"])], HOST, NOW);
    expect(Object.keys(r.bank.answers)).toEqual(["gpa"]);
    expect(r.bank.answers.gpa!.value).toEqual(["3.9"]);
  });
  test("nor an answer for review that is already there", () => {
    const b = bankWith(answer("overall result gpa", ["3.1"], { review: true }));
    const r = mergeCapture(b, [field("Overall Result (GPA)", ["2.0"])], HOST, NOW);
    expect(r.bank.answers["overall result gpa"]!.value).toEqual(["3.1"]);
  });
  test("a sensitive question is never learned from the page", () => {
    for (const label of ["Gender", "Veteran status", "Social Security Number", "Date of birth"]) {
      const r = mergeCapture({ ...emptyBank(), settings: { captureSelfId: true, disabledHosts: [] } }, [field(label, ["x"], { name: "" })], HOST, NOW);
      expect([label, Object.keys(r.bank.answers)]).toEqual([label, []]);
    }
  });
  test("it does not spread to other wordings of its intent", () => {
    const b = bankWith(answer("linkedin profile", ["https://example.invalid/me"]));
    const r = mergeCapture(b, [field("LinkedIn URL", ["https://example.invalid/parser"], { name: "" })], HOST, NOW);
    expect(r.bank.answers["linkedin profile"]!.value).toEqual(["https://example.invalid/me"]);
  });
  test("the same field the person typed is theirs: confident, with its site id", () => {
    const r = mergeCapture(emptyBank(), [field("Overall Result (GPA)", ["3.5"], { pageFilled: undefined })], HOST, NOW);
    const a = r.bank.answers["overall result gpa"]!;
    expect({ review: a.review, signatures: a.signatures }).toEqual({ review: false, signatures: ["myworkdayjobs.com|gradeAverage"] });
  });
  test("empty, whitespace and oversized values", () => {
    expect(Object.keys(mergeCapture(emptyBank(), [field("GPA", [""]), field("Major", ["   "])], HOST, NOW).bank.answers)).toEqual([]);
    const big = mergeCapture(emptyBank(), [field("Thesis title", ["x".repeat(5000)], { name: "" })], HOST, NOW).bank.answers;
    expect(Object.values(big).every(a => a.review)).toBe(true);
  });
});

// Review findings on PR #43: a page fills names and contact details too, and leaves placeholders selected.
describe("what is never learned from the page", () => {
  const learned = (f: FieldInfo): string[] => Object.keys(mergeCapture(emptyBank(), [f], HOST, NOW).bank.answers);
  test("prose, contact and number kinds", () => {
    for (const kind of ["textarea", "email", "tel", "url", "number"] as const) {
      expect([kind, learned(field("Thesis title", ["Synthetic"], { kind, name: "" }))]).toEqual([kind, []]);
    }
  });
  test("a personal subject in the label, name or autocomplete", () => {
    expect(learned(field("Legal name", ["Ada Example"], { name: "" }))).toEqual([]);
    expect(learned(field("Field 12", ["Ada"], { name: "firstName" }))).toEqual([]);
    expect(learned(field("Field 13", ["Springfield"], { name: "", autocomplete: "address-level2" }))).toEqual([]);
  });
  test("a self-identification autocomplete token", () => {
    expect(learned(field("Field 14", ["Female"], { name: "", autocomplete: "sex" }))).toEqual([]);
  });
  test("a value with a contact shape, under a neutral label", () => {
    expect(learned(field("Reference", ["ada@example.invalid"], { name: "" }))).toEqual([]);
    expect(learned(field("Reference", ["(555) 010-7777"], { name: "" }))).toEqual([]);
  });
  test("a placeholder choice left selected", () => {
    for (const v of ["Select One", "-- Choose --", "Please select", "---"]) {
      expect([v, learned(field("Degree", [v], { kind: "select", name: "" }))]).toEqual([v, []]);
    }
  });
  test("an ordinary choice and date still are", () => {
    expect(learned(field("Degree", ["Bachelor's Degree"], { kind: "select", name: "" }))).toEqual(["degree"]);
    expect(learned(field("Graduation date", ["2020-05"], { kind: "date", name: "" }))).toEqual(["graduation date"]);
  });
});
