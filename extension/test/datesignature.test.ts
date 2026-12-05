// A Workday date's identity (the automation id that becomes its answer-bank signature) is its form field ("formField-startDate"),
// never the wrapper every date shares ("dateInputWrapper"); and a site id never hands a date the other end of the period.
// Synthetic values only.
import { describe, expect, test } from "bun:test";
import { workdayDateId } from "../src/extract";
import { type Answer, type FieldInfo, emptyBank } from "../src/types";
import { matchField } from "../src/match";
import { signature } from "../src/normalize";

/** The slice of an Element workdayDateId reads: its automation id and its parent. */
type Node = { id: string | null; parentElement: Node | null; getAttribute(n: string): string | null };
const node = (id: string | null, parent: Node | null = null): Node => ({ id, parentElement: parent, getAttribute: k => (k === "data-automation-id" ? id : null) });
/** One date as Workday marks it up (test/dom.html #sd): form field > fieldset > div > wrapper > month/year part. */
function dateParts(field: string | null, wrapper = "dateInputWrapper"): Node {
  const f = node(field, node("section"));
  return node("dateSectionMonth-input", node(wrapper, node(null, node(null, f))));
}

describe("a Workday date's identity is its form field", () => {
  test("From, To and another section's dates differ, and none is the shared wrapper", () => {
    const ids = ["formField-startDate", "formField-endDate", "formField-firstYearAttended"].map(f => workdayDateId(dateParts(f) as unknown as Element));
    expect(ids).toEqual(["formField-startDate", "formField-endDate", "formField-firstYearAttended"]);
    expect(ids).not.toContain("dateInputWrapper");
  });
  test("with no formField- ancestor, the nearest id that is neither a part nor a wrapper; none at all is empty", () => {
    expect(workdayDateId(dateParts("lastDate") as unknown as Element)).toBe("lastDate");
    expect(workdayDateId(dateParts(null) as unknown as Element)).toBe("section");
    expect(workdayDateId(node("dateSectionYear-input", node("dateInputWrapper")) as unknown as Element)).toBe("");
  });
  test("a formField- id wins over a nearer structural id", () => {
    const f = node("formField-endDate");
    expect(workdayDateId(node("dateSectionYear-input", node("somethingElse", node("dateInputWrapper", f))) as unknown as Element)).toBe("formField-endDate");
  });
});

describe("a site id never hands a date the other end of the period", () => {
  const HOST = "acme.wd5.myworkdayjobs.com";
  const NOW = Date.parse("2026-12-03T00:00:00Z");
  const date = (label: string, automationId: string): FieldInfo => ({ kind: "date", label, name: "", autocomplete: "", automationId, options: [], required: true, value: [] });
  const ans = (key: string, v: string, at: string, signatures: string[]): Answer => ({ key, labels: [key], kind: "text", value: [v], sensitivity: "standard", signatures, uses: 1, fills: 0, updatedAt: at, review: false });

  test("Work Experience From never takes the To answer through a shared signature", () => {
    const sig = signature(HOST, { name: "", automationId: "dateInputWrapper" });
    const bank = emptyBank();
    bank.answers["work experience from"] = ans("work experience from", "2019-05", "2026-01-01T00:00:00Z", []);
    bank.answers["work experience to"] = ans("work experience to", "2021-06", "2026-02-01T00:00:00Z", [sig]);
    const m = matchField(date("Work Experience From", "dateInputWrapper"), bank, HOST, NOW, null);
    expect(m?.answer.key).not.toBe("work experience to");
    expect(m?.value).not.toEqual(["2021-06"]);
  });
  test("with only the To answer holding the signature, From is not filled from it", () => {
    const sig = signature(HOST, { name: "", automationId: "dateInputWrapper" });
    const bank = emptyBank();
    bank.answers["work experience to"] = ans("work experience to", "2021-06", "2026-02-01T00:00:00Z", [sig]);
    expect(matchField(date("Education From", "dateInputWrapper"), bank, HOST, NOW, null)).toBeNull();
    expect(matchField(date("Work Experience To", "dateInputWrapper"), bank, HOST, NOW, null)?.answer.key).toBe("work experience to");
  });
});
