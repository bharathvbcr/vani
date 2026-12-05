// Work-history dates (Workday's "From" / "To" legends, "Start date" / "End date") are history: a saved past value fills them. Only a
// question about today or the moment of signing, or a date the person plans to start, refuses a date that has passed (match.ts ageOf).
// The entries phase reads entries through the same matcher (the direct one, not the meaning check): README "Workday repeatable sections".
import { describe, expect, test } from "bun:test";
import { type Answer, type FieldInfo, emptyBank } from "../src/types";
import { matchField, whyNoMatch } from "../src/match";

const ans = (key: string, value: string[]): Answer => ({
  key, labels: [], kind: "text", value, sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00Z", review: false,
});
const NOW = Date.parse("2026-12-03T12:00:00Z");
// The fields as scanForm reads Workday's split date (test/dom.html): the legend is the label, the section path is the name.
const info = (label: string, name: string, automationId: string): FieldInfo => ({ kind: "text", label, name, autocomplete: "", automationId, options: [], required: true, value: [] });

describe("a saved past work-history date fills", () => {
  const cases: Array<[string, string, string, string]> = [
    ["From", "from", "workExperience-1--startDate", "formField-startDate"],
    ["To", "to", "workExperience-1--endDate", "formField-endDate"],
    ["Start date", "start date", "workExperience-1--startDate", "formField-startDate"],
    ["End date", "end date", "workExperience-1--endDate", "formField-endDate"],
    ["From (vani section 2)", "from vani section 2", "workExperience-2--startDate@2", "formField-startDate@2"],
    ["Start Date (vani section 3)", "start date vani section 3", "education-3--startDate@3", "formField-startDate@3"],
    // as scanForm names a split date inside a Workday entry: its section and legend, numbered by entry
    ["Work Experience From", "work experience from", "", "formField-startDate"],
    ["Work Experience To (vani section 2)", "work experience to vani section 2", "", "formField-endDate@2"],
    ["Education From (vani section 2)", "education from vani section 2", "", "formField-firstYearAttended@2"],
  ];
  for (const [label, key, name, automationId] of cases) {
    test(JSON.stringify(label) + " (" + name + ")", () => {
      const bank = emptyBank();
      bank.answers[key] = ans(key, ["2019-05-01"]);
      const field = info(label, name, automationId);
      expect(matchField(field, bank, "wd.example", NOW, null)).not.toBeNull();
      expect(whyNoMatch(field, bank, "wd.example", NOW)).toBeNull();
    });
  }
});

describe("a saved school year fills Education's year-only dates", () => {
  for (const [label, key] of [["Education From", "education from"], ["Education To (Actual or Expected)", "education to actual or expected"], ["Education To (Actual or Expected) (vani section 2)", "education to actual or expected vani section 2"]] as const) {
    test(JSON.stringify(label) + ": a past year, and a year still to come (expected graduation), are both filled", () => {
      for (const year of ["2019", "2031"]) {
        const bank = emptyBank();
        bank.answers[key] = ans(key, [year]);
        const field = info(label, "", "formField-lastYearAttended");
        expect(matchField(field, bank, "wd.example", NOW, null)).not.toBeNull();
        expect(whyNoMatch(field, bank, "wd.example", NOW)).toBeNull();
      }
    });
  }
});
