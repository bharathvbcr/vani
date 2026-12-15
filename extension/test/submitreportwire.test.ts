import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import {
  MAX_AUDIT_ROWS,
  buildSubmitReport,
  hashAttemptId,
  validateSubmitReport,
  validateSubmitReportMeta,
} from "../src/submitreportwire";

interface Vec { name: string; in: unknown; out: unknown }
const v = JSON.parse(readFileSync(new URL("./vectors/submit-report.json", import.meta.url), "utf8")) as {
  cases: Vec[];
  meta: Vec[];
};

describe("submit report vectors (shared with the Mac app)", () => {
  test("the vector file is whole", () => {
    expect(v.cases.length).toBeGreaterThanOrEqual(20);
    expect(v.meta.length).toBeGreaterThanOrEqual(4);
    expect(v.cases.some(c => c.out === null)).toBe(true);
    expect(v.cases.some(c => c.out !== null)).toBe(true);
  });
  for (const c of v.cases) test(c.name, () => expect(validateSubmitReport(c.in)).toEqual(c.out as never));
  for (const c of v.meta) test(`meta: ${c.name}`, () => expect(validateSubmitReportMeta(c.in)).toEqual(c.out as never));
});

describe("submit report validation and helpers", () => {
  test("a kept report validates to itself (idempotent)", () => {
    for (const c of v.cases) if (c.out !== null) expect(validateSubmitReport(c.out)).toEqual(c.out as never);
  });

  test("no output string carries an email, a long digit run (except hex attemptHash), a control or a bidi character", () => {
    const badText = /[@\u0000-\u001f\u007f-\u009f\u200b-\u200f\u202a-\u202e\u2060-\u2069\ufeff]|[0-9][0-9 ().-]{5,}[0-9]/;
    const badHash = /[@\u0000-\u001f\u007f-\u009f\u200b-\u200f\u202a-\u202e\u2060-\u2069\ufeff]/;
    const walk = (x: unknown, key?: string): void => {
      if (typeof x === "string") expect((key === "attemptHash" ? badHash : badText).test(x)).toBe(false);
      else if (Array.isArray(x)) x.forEach(item => walk(item));
      else if (x && typeof x === "object") Object.entries(x).forEach(([k, val]) => walk(val, k));
    };
    for (const c of v.cases) walk(c.out);
  });

  test("exactly MAX_AUDIT_ROWS auditRows pass and 21 are refused", () => {
    const row = {
      reason: "empty_required", kind: "text", widget: "native", cls: "standard",
      label: "Question", name: "", automationId: "", autocomplete: "", required: true, options: 0,
    };
    const base = { v: 1, stage: "gate", outcome: "blocked", portal: "workday", attemptHash: "", gate: "audit" };
    expect(validateSubmitReport({ ...base, auditRows: Array.from({ length: MAX_AUDIT_ROWS }, () => row) })?.auditRows?.length).toBe(MAX_AUDIT_ROWS);
    expect(validateSubmitReport({ ...base, auditRows: Array.from({ length: MAX_AUDIT_ROWS + 1 }, () => row) })).toBeNull();
  });

  test("oversized report payload is refused", () => {
    const bigRow = {
      reason: "empty_required", kind: "text", widget: "native", cls: "standard",
      label: "a".repeat(4000), name: "", automationId: "", autocomplete: "", required: true, options: 0,
    };
    const base = { v: 1, stage: "gate", outcome: "blocked", portal: "workday", attemptHash: "", gate: "audit" };
    expect(validateSubmitReport({ ...base, auditRows: Array.from({ length: 5 }, () => bigRow) })).toBeNull();
  });

  test("buildSubmitReport caps auditRows, counts dropped, and validates", () => {
    const rows = Array.from({ length: 25 }, (_, i) => ({
      reason: "empty_required" as const, kind: "text", widget: "native" as const, cls: "standard" as const,
      label: `Field ${i}`, name: `f${i}`, automationId: "", autocomplete: "", required: true, options: 0,
    }));
    const built = buildSubmitReport({
      stage: "gate",
      outcome: "blocked",
      portal: "bad portal!",
      gate: "audit",
      controls: ["Submit application"],
      auditRows: rows,
    });
    expect(built).not.toBeNull();
    expect(built!.portal).toBe("other");
    expect(built!.auditRows?.length).toBe(MAX_AUDIT_ROWS);
    expect(built!.auditRowsDropped).toBe(5);
  });

  test("hashAttemptId produces deterministic lowercase hex without leaking input", async () => {
    expect(await hashAttemptId(undefined)).toBe("");
    expect(await hashAttemptId("")).toBe("");
    const h1 = await hashAttemptId("attempt-12345");
    const h2 = await hashAttemptId("attempt-12345");
    const h3 = await hashAttemptId("attempt-67890");
    expect(h1).toBe(h2);
    expect(h1).not.toBe(h3);
    expect(/^[0-9a-f]{32}$/.test(h1)).toBe(true);
    expect(h1).not.toContain("attempt");
  });
});
