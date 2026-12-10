// Workday's repeatable sections, the pure parts: entry numbering by panel (sections.assignSections), year-only dates
// (composeDate / parseDate), and the signature of a field whose name is a Workday id with a counter in it. The DOM parts are
// in test/workdayentries.html?owner (a real browser) and test/workdayentries.test.ts (a fake DOM). Synthetic values only.
import { describe, expect, test } from "bun:test";
import type { FieldInfo } from "../src/types";
import { assignSections, composeDate, parseDate } from "../src/sections";
import { signature } from "../src/normalize";
import { isoFor } from "../src/fill";
import { mergeCapture, ownerIndex } from "../src/bank";
import { type Answer, emptyBank } from "../src/types";

const field = (p: Partial<FieldInfo>): FieldInfo => ({ kind: "text", label: "", name: "", autocomplete: "", automationId: "", options: [], required: false, value: [], ...p });

describe("year-only dates", () => {
  test("a date whose only control is a year composes to YYYY, and only when asked for", () => {
    expect(composeDate({ y: "2019" }, true)).toBe("2019");
    expect(composeDate({ y: " 2019 ", m: "May" }, true)).toBe("2019"); // a month that is not a control of this date is not read
    expect(composeDate({ y: "19" }, true)).toBe("");
    expect(composeDate({ y: "" }, true)).toBe("");
    // every existing result is unchanged: a month and a year are still both needed
    expect(composeDate({ y: "2019" })).toBe("");
    expect(composeDate({ y: "2019", m: "" })).toBe("");
    expect(composeDate({ y: "2019", m: "5" })).toBe("2019-05");
  });

  test("a year alone parses to a year with no month and no day; every other shape is as it was", () => {
    expect(parseDate("2019")).toEqual({ y: "2019", m: "", d: "" });
    expect(parseDate(" 2019 ")).toEqual({ y: "2019", m: "", d: "" });
    expect(parseDate("2019-05")).toEqual({ y: "2019", m: "05", d: "" });
    expect(parseDate("2019-05-07")).toEqual({ y: "2019", m: "05", d: "07" });
    expect(parseDate("05/2019")).toEqual({ y: "2019", m: "05", d: "" });
    expect(parseDate("05/07/2019")).toEqual({ y: "2019", m: "05", d: "07" });
    expect(parseDate("201")).toBeNull();
    expect(parseDate("20190")).toBeNull();
  });
});

describe("a year-only saved date written into a native date control", () => {
  test("never as \"YYYY-\" into a month input, and a date input still needs its day", () => {
    expect(isoFor("month", "2019")).toBeNull();
    expect(isoFor("month", "2019-05")).toBe("2019-05");
    expect(isoFor("month", "05/2019")).toBe("2019-05");
    expect(isoFor("date", "2019")).toBeNull();
    expect(isoFor("date", "2019-05")).toBeNull();
    expect(isoFor("date", "2019-05-07")).toBe("2019-05-07");
  });
});

describe("assignSections with panels", () => {
  const job = (n: number | undefined, label = "Job Title"): [FieldInfo, { n: number } | undefined] => [field({ label, name: "jobTitle", automationId: "jobTitle" }), n === undefined ? undefined : { n }];
  const run = (rows: Array<[FieldInfo, { n: number } | undefined]>): string[] => {
    assignSections(rows.map(r => r[0]), rows.map(r => r[1]));
    return rows.map(r => r[0].label);
  };

  test("a field with a panel is entry n of it, whatever came before it on the page", () => {
    // Entry 2's panel has no "Job Title" before it on the page: it is still entry 2. Entry 3 is the third.
    expect(run([job(2), job(3)])).toEqual(["Job Title (vani section 2)", "Job Title (vani section 3)"]);
  });

  test("entry 1 stays as it was, and an entry's name and automation id get its number (a signature of its own)", () => {
    const rows = [job(1), job(2)];
    run(rows);
    expect(rows[0]![0]).toMatchObject({ label: "Job Title", name: "jobTitle", automationId: "jobTitle" });
    expect(rows[1]![0]).toMatchObject({ name: "jobTitle@2", automationId: "jobTitle@2", autocomplete: "" });
  });

  test("two of one question in one entry are not counted as two entries (the caller labels the repeat)", () => {
    expect(run([job(1), job(1, "Job Title 2"), job(2), job(2, "Job Title 2")])).toEqual(["Job Title", "Job Title 2", "Job Title (vani section 2)", "Job Title 2 (vani section 2)"]);
  });

  test("a field without a panel is counted over the page, apart from the panel fields", () => {
    expect(run([job(undefined), job(1), job(2), job(undefined)])).toEqual(["Job Title", "Job Title", "Job Title (vani section 2)", "Job Title (vani section 2)"]);
  });

  test("a page that renumbers after Delete: what was entry 2 is entry 1 and reads as the first entry", () => {
    expect(run([job(1), job(2), job(3)])).toEqual(["Job Title", "Job Title (vani section 2)", "Job Title (vani section 3)"]);
    expect(run([job(1), job(2)])).toEqual(["Job Title", "Job Title (vani section 2)"]); // entry 1 deleted: the scan is of two entries
  });

  test("a label that forges the reserved marker is stripped before the entry's own is written", () => {
    expect(run([job(2, "Job Title (vani section 9)")])).toEqual(["Job Title (vani section 2)"]);
  });

  test("without panels it is the page-wide numbering of every earlier test (the second of a kind and label is entry 2)", () => {
    const fs = [field({ label: "Employer" }), field({ label: "Employer" })];
    assignSections(fs);
    expect(fs.map(f => f.label)).toEqual(["Employer", "Employer (vani section 2)"]);
  });
});

describe("a name read from a Workday id", () => {
  test("the page's counter is not part of the signature: the same field is the same on every visit", () => {
    expect(signature("wd5.myworkdayjobs.com", { name: "education--fieldOfStudy", automationId: "" })).toBe("myworkdayjobs.com|education--fieldOfStudy");
    expect(signature("wd5.myworkdayjobs.com", { name: "education--fieldOfStudy@2", automationId: "" })).toBe("myworkdayjobs.com|education--fieldOfStudy@2");
  });
});

describe("entry n of a question entry 1 holds under another wording", () => {
  const ans = (key: string, labels: string[], value: string, uses = 1): Answer => ({ key, labels, kind: "text", value: [value], sensitivity: "standard", signatures: [], uses, fills: 0, updatedAt: "2026-10-01T00:00:00.000Z", review: false });
  const bankOf = (...as: Answer[]) => { const b = emptyBank(); for (const a of as) b.answers[a.key] = a; return b; };
  const degree = (label: string, value: string[] = []): FieldInfo => field({ label, value });
  const NOW = new Date("2026-12-04T12:00:00Z");

  test("entry 1 'Degree' is held by 'degree type' through its wording, and so is entry 2 by 'degree type vani section 2'", () => {
    const b = bankOf(ans("degree type", ["degree type", "degree"], "Bachelors"), ans("degree type vani section 2", ["degree type vani section 2"], "Masters"));
    const owners = ownerIndex(b.answers);
    expect(owners.find(degree("Degree"), "standard")?.key).toBe("degree type");
    expect(owners.find(degree("Degree (vani section 2)"), "standard")?.key).toBe("degree type vani section 2");
  });

  test("saving entry 2 updates 'degree type vani section 2' and makes no 'degree vani section 2' key", () => {
    const b = bankOf(ans("degree type", ["degree type", "degree"], "Bachelors"), ans("degree type vani section 2", ["degree type vani section 2"], "Masters"));
    const out = mergeCapture(b, [degree("Degree (vani section 2)", ["Doctorate"])], "x.myworkdayjobs.com", NOW).bank;
    expect(out.answers["degree type vani section 2"]!.value).toEqual(["Doctorate"]);
    expect(out.answers["degree vani section 2"]).toBeUndefined();
    expect(out.answers["degree type"]!.value).toEqual(["Bachelors"]);
  });

  test("never entry 1's answer: with no entry 2 held under any wording, entry 2 has no owner", () => {
    const b = bankOf(ans("degree type", ["degree type", "degree"], "Bachelors"));
    expect(ownerIndex(b.answers).find(degree("Degree (vani section 2)"), "standard")).toBeUndefined();
    const out = mergeCapture(b, [degree("Degree (vani section 2)", ["Masters"])], "x.myworkdayjobs.com", NOW).bank;
    expect(out.answers["degree type"]!.value).toEqual(["Bachelors"]); // entry 1 is not overwritten by entry 2's capture
    expect(out.answers["#2|degree"]!.value).toEqual(["Masters"]);
    expect(out.answers["#2|degree"]!.entryIndex).toBe(2);
  });

  test("another entry's wording is not borrowed (entry 3 of the question is not entry 2's key)", () => {
    const b = bankOf(ans("degree type", ["degree type", "degree"], "Bachelors"), ans("degree type vani section 2", ["degree type vani section 2"], "Masters"));
    expect(ownerIndex(b.answers).find(degree("Degree (vani section 3)"), "standard")).toBeUndefined();
  });

  test("a different sensitivity or kind is no owner at n either", () => {
    const sel = { ...ans("degree type vani section 2", [], "Masters"), kind: "select" as const };
    const b = bankOf(ans("degree type", ["degree type", "degree"], "Bachelors"), sel);
    expect(ownerIndex(b.answers).find(degree("Degree (vani section 2)"), "standard")).toBeUndefined(); // text field, choice answer
  });

  test("the most used wins among several wordings held at n", () => {
    const b = bankOf(
      ans("degree type", ["degree type", "degree", "highest degree"], "Bachelors"),
      ans("degree type vani section 2", [], "Masters", 1),
      ans("highest degree vani section 2", [], "Doctorate", 5),
    );
    expect(ownerIndex(b.answers).find(degree("Degree (vani section 2)"), "standard")?.key).toBe("highest degree vani section 2");
  });
});
