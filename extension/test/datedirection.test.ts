// A date field's answer is a date for the same end of the period. "to" is a stopword, so "Work Experience To" tokenises like
// "work experience from": the matcher refuses a fuzzy or legacy match across directions, and a date field takes only an answer
// whose value reads as a date (README "Repeated sections & compound fields").
import { describe, expect, test } from "bun:test";
import { type Answer, type FieldInfo, emptyBank } from "../src/types";
import { matchField, whyNoMatch } from "../src/match";

const ans = (key: string, value: string[], labels: string[] = []): Answer => ({
  key, labels, kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00Z", review: false,
});
const NOW = Date.parse("2026-12-03T12:00:00Z");
const date = (label: string): FieldInfo => ({ kind: "date", label, name: "", autocomplete: "", automationId: "", options: [], required: true, value: [] });
const bankOf = (...a: Answer[]) => { const b = emptyBank(); for (const x of a) b.answers[x.key] = x; return b; };
const found = (label: string, ...a: Answer[]) => matchField(date(label), bankOf(...a), "wd.example", NOW, null);

describe("a date field is never answered from the other end of the period", () => {
  test("Work Experience To does not take the saved work experience from", () => {
    expect(found("Work Experience To", ans("work experience from", ["2019-05-01"]))).toBeNull();
  });
  test("Work Experience From does not take the saved work experience to", () => {
    expect(found("Work Experience From", ans("work experience to", ["2021-05-01"]))).toBeNull();
  });
  test("an entry's To does not take its From, through the legacy key either", () => {
    expect(found("Work Experience To (vani section 2)", ans("work experience from section 2", ["2019-05-01"]))).toBeNull();
  });
  test("a start-worded answer reached through a label is the start's", () => {
    expect(found("Work Experience To", ans("job dates", ["2019-05-01"], ["Work Experience From"]))).toBeNull();
  });
  test("the same end still matches, exactly and nearly", () => {
    expect(found("Work Experience To", ans("work experience to", ["2021-05-01"]))?.answer.value).toEqual(["2021-05-01"]);
    expect(found("Work Experience From", ans("work experience from", ["2019-05-01"]))?.answer.value).toEqual(["2019-05-01"]);
    expect(found("Work Experience Start Date", ans("work experience start", ["2019-05-01"]))?.answer.value).toEqual(["2019-05-01"]);
  });
});

describe("a date field takes only an answer that reads as a date", () => {
  test("a text answer sharing the label's words is no match", () => {
    for (const key of ["work experience", "years of work experience", "work experience from"]) {
      const bank = bankOf(ans(key, ["work experience"]));
      expect(matchField(date("Work Experience From"), bank, "wd.example", NOW, null)).toBeNull();
      expect(whyNoMatch(date("Work Experience From"), bank, "wd.example", NOW)).toBeNull();
    }
  });
  test("an ISO week is one too (a week input)", () => {
    expect(found("Week of arrival", ans("week of arrival", ["2026-W20"]))?.answer.value).toEqual(["2026-W20"]);
  });
  test("a year alone is a date", () => {
    expect(found("Education From", ans("education from", ["2016"]))?.answer.value).toEqual(["2016"]);
  });
  test("a text field still takes a text answer under the same words", () => {
    const text: FieldInfo = { ...date("Work Experience"), kind: "text" };
    expect(matchField(text, bankOf(ans("work experience", ["eight years"])), "wd.example", NOW, null)?.answer.value).toEqual(["eight years"]);
  });
});
