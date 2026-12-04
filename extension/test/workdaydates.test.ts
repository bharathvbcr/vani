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
