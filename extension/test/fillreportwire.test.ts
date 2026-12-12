import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { cleanText, MAX_ROWS, validateFillReport, validateFillReportMeta } from "../src/fillreportwire";

interface Vec { name: string; in: unknown; out: unknown }
const v = JSON.parse(readFileSync(new URL("./vectors/fill-report.json", import.meta.url), "utf8")) as { cases: Vec[]; meta: Vec[] };

describe("fill report vectors (shared with the Mac app)", () => {
  test("the vector file is whole", () => {
    expect(v.cases.length).toBeGreaterThanOrEqual(20);
    expect(v.meta.length).toBeGreaterThanOrEqual(6);
    expect(v.cases.some(c => c.out === null)).toBe(true);
    expect(v.cases.some(c => c.out !== null)).toBe(true);
  });
  for (const c of v.cases) test(c.name, () => expect(validateFillReport(c.in)).toEqual(c.out as never));
  for (const c of v.meta) test(`meta: ${c.name}`, () => expect(validateFillReportMeta(c.in)).toEqual(c.out as never));
});

describe("fill report validation", () => {
  test("a kept report validates to itself (idempotent)", () => {
    for (const c of v.cases) if (c.out !== null) expect(validateFillReport(c.out)).toEqual(c.out as never);
  });
  test("no output string carries an email, a long digit run, a control or a bidi character", () => {
    const bad = /[@\u0000-\u001f\u007f-\u009f\u200b-\u200f\u202a-\u202e\u2060-\u2069\ufeff]|[0-9][0-9 ().-]{5,}[0-9]/;
    const walk = (x: unknown): void => {
      if (typeof x === "string") expect(bad.test(x)).toBe(false);
      else if (Array.isArray(x)) x.forEach(walk);
      else if (x && typeof x === "object") Object.values(x).forEach(walk);
    };
    for (const c of v.cases) walk(c.out);
  });
  test("exactly MAX_ROWS rows pass", () => {
    const row = { reason: "manual", kind: "text", widget: "native", cls: "standard", label: "q", name: "", automationId: "", autocomplete: "", required: false, options: 0 };
    const r = { v: 1, trigger: "submit", exit: "done", portal: "other", scan: { fields: 1, capped: false, nodesCapped: false, unread: 0 }, filled: 0, rowsDropped: 5, rows: Array.from({ length: MAX_ROWS }, () => row) };
    expect(validateFillReport(r)?.rows.length).toBe(MAX_ROWS);
  });
  test("a getter or a prototype trick is not a report", () => {
    expect(validateFillReport(null)).toBeNull();
    expect(validateFillReport("{}")).toBeNull();
    expect(validateFillReport(Object.create({ v: 1 }))).toBeNull();
  });
  test("cleanText: empty, all-blank, and a digit run split by letters", () => {
    expect(cleanText("", 10)).toBe("");
    expect(cleanText(" \u200b\u00a0\t", 10)).toBe("");
    expect(cleanText("abc 123 456 x", 50)).toBe("abc 123 456 x");
    expect(cleanText("abc 123 4567", 50)).toBe("abc [number]");
    expect(cleanText("ab  cd", 3)).toBe("ab");
  });
  test("button-group widget is accepted in rows and slow entries", () => {
    const r = {
      v: 1, trigger: "fill", exit: "done", portal: "ashby",
      scan: { fields: 1, capped: false, nodesCapped: false, unread: 0 },
      filled: 0, rowsDropped: 0,
      rows: [{ reason: "no_option", kind: "radio", widget: "button-group", cls: "standard", label: "Work authorization?", name: "", automationId: "", autocomplete: "", required: true, options: 2 }],
      slow: [{ widget: "button-group", kind: "radio", ms: 42, reason: "filled" }],
    };
    const out = validateFillReport(r);
    expect(out?.rows[0]?.widget).toBe("button-group");
    expect(out?.slow?.[0]?.widget).toBe("button-group");
  });
});
