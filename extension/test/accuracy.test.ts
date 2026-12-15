import { describe, expect, test } from "bun:test";
import {
  buildAccuracyReport,
  computeMetrics,
  renderConsoleTable,
  renderMarkdownSummary,
  scorePortal,
  validateGroundTruth,
  type FieldObservation,
  type PortalGroundTruth,
} from "./accuracy";

const SAMPLE_GT: PortalGroundTruth = {
  version: 1,
  portal: "lever",
  fixture: "lever-acme-2026-12.html",
  host: "jobs.lever.co",
  fields: [
    {
      selector: "#first-name",
      label: "First Name",
      controlKind: "input",
      expect: "fill",
      answerKey: "first name",
      expectedValue: "Test",
    },
    {
      selector: "#last-name",
      label: "Last Name",
      controlKind: "input",
      expect: "fill",
      answerKey: "last name",
      expectedValue: "Applicant",
    },
    {
      selector: "#email",
      label: "Email",
      controlKind: "input",
      expect: "fill",
      answerKey: "email",
      expectedValue: "applicant@example.invalid",
    },
    {
      selector: "#why",
      label: "Why Acme?",
      controlKind: "textarea",
      expect: "blank",
      answerKey: null,
      expectedValue: "",
      blankReason: "essay",
    },
    {
      selector: "#job-id",
      label: "Job ID",
      controlKind: "hidden",
      expect: "blank",
      answerKey: null,
      expectedValue: "job-101",
      blankReason: "hidden",
    },
    {
      selector: "#cover-letter",
      label: "Cover Letter",
      controlKind: "file",
      expect: "blank",
      answerKey: null,
      expectedValue: "",
      blankReason: "non_resume_upload",
    },
  ],
};

describe("accuracy scoring module", () => {
  test("scores a perfect portal fill with 1.0 precision, 1.0 recall, 1.0 F1, and 0 wrong-fill rate", () => {
    const obs: FieldObservation[] = [
      { selector: "#first-name", present: true, actualValue: "Test" },
      { selector: "#last-name", present: true, actualValue: "Applicant" },
      { selector: "#email", present: true, actualValue: "applicant@example.invalid" },
      { selector: "#why", present: true, actualValue: "" },
      { selector: "#job-id", present: true, actualValue: "job-101" },
      { selector: "#cover-letter", present: true, actualValue: "" },
    ];
    const res = scorePortal(SAMPLE_GT, obs);
    expect(res.passed).toBe(true);
    expect(res.failures).toEqual([]);
    expect(res.mismatches).toEqual([]);
    expect(res.tp).toBe(3);
    expect(res.tn).toBe(3);
    expect(res.fp).toBe(0);
    expect(res.fn).toBe(0);
    expect(res.wrongValueFills).toBe(0);
    expect(res.wrongFills).toBe(0);
    expect(res.precision).toBe(1);
    expect(res.recall).toBe(1);
    expect(res.f1).toBe(1);
    expect(res.wrongFillRate).toBe(0);
  });

  test("flags false negative (missed fill) and drops recall below threshold", () => {
    const obs: FieldObservation[] = [
      { selector: "#first-name", present: true, actualValue: "Test" },
      { selector: "#last-name", present: true, actualValue: "" },
      { selector: "#email", present: true, actualValue: "applicant@example.invalid" },
      { selector: "#why", present: true, actualValue: "" },
      { selector: "#job-id", present: true, actualValue: "job-101" },
      { selector: "#cover-letter", present: true, actualValue: "" },
    ];
    const res = scorePortal(SAMPLE_GT, obs);
    expect(res.passed).toBe(false);
    expect(res.tp).toBe(2);
    expect(res.fn).toBe(1);
    expect(res.fp).toBe(0);
    expect(res.wrongFills).toBe(0);
    expect(res.precision).toBe(1);
    expect(res.recall).toBeCloseTo(2 / 3, 4);
    expect(res.f1).toBeCloseTo(0.8, 4);
    expect(res.wrongFillRate).toBe(0);
    expect(res.mismatches).toHaveLength(1);
    expect(res.mismatches[0]!.selector).toBe("#last-name");
    expect(res.mismatches[0]!.status).toBe("fn");
    expect(res.failures.some(f => f.includes("lever") && f.includes("#last-name"))).toBe(true);
  });

  test("flags false positive when an essay, hidden input, or non-resume upload is overwritten", () => {
    const obs: FieldObservation[] = [
      { selector: "#first-name", present: true, actualValue: "Test" },
      { selector: "#last-name", present: true, actualValue: "Applicant" },
      { selector: "#email", present: true, actualValue: "applicant@example.invalid" },
      { selector: "#why", present: true, actualValue: "Unexpected fill" },
      { selector: "#job-id", present: true, actualValue: "overwritten" },
      { selector: "#cover-letter", present: true, actualValue: "resume.pdf" },
    ];
    const res = scorePortal(SAMPLE_GT, obs);
    expect(res.passed).toBe(false);
    expect(res.tp).toBe(3);
    expect(res.fp).toBe(3);
    expect(res.wrongFills).toBe(3);
    expect(res.precision).toBe(0.5);
    expect(res.recall).toBe(1);
    expect(res.wrongFillRate).toBe(0.5);
    expect(res.mismatches.map(m => m.selector)).toEqual(["#why", "#job-id", "#cover-letter"]);
    expect(res.failures.some(f => f.includes("wrongFills=3"))).toBe(true);
  });

  test("flags wrong-value fill when a field receives another field's answer", () => {
    const obs: FieldObservation[] = [
      { selector: "#first-name", present: true, actualValue: "Applicant" }, // swapped!
      { selector: "#last-name", present: true, actualValue: "Applicant" },
      { selector: "#email", present: true, actualValue: "applicant@example.invalid" },
      { selector: "#why", present: true, actualValue: "" },
      { selector: "#job-id", present: true, actualValue: "job-101" },
      { selector: "#cover-letter", present: true, actualValue: "" },
    ];
    const res = scorePortal(SAMPLE_GT, obs);
    expect(res.passed).toBe(false);
    expect(res.tp).toBe(2);
    expect(res.wrongValueFills).toBe(1);
    expect(res.wrongFills).toBe(1);
    expect(res.precision).toBeCloseTo(2 / 3, 4);
    expect(res.recall).toBeCloseTo(2 / 3, 4);
    expect(res.wrongFillRate).toBeCloseTo(1 / 3, 4);
    expect(res.mismatches[0]!.status).toBe("wrong_value");
    expect(res.failures.some(f => f.includes("#first-name"))).toBe(true);
  });

  test("flags missing selectors even for blank fields so broken selectors cannot silently pass", () => {
    const obs: FieldObservation[] = [
      { selector: "#first-name", present: true, actualValue: "Test" },
      { selector: "#last-name", present: true, actualValue: "Applicant" },
      { selector: "#email", present: true, actualValue: "applicant@example.invalid" },
      { selector: "#why", present: false, actualValue: "" },
      { selector: "#job-id", present: true, actualValue: "job-101" },
      { selector: "#cover-letter", present: true, actualValue: "" },
    ];
    const res = scorePortal(SAMPLE_GT, obs);
    expect(res.passed).toBe(false);
    expect(res.missingSelectors).toBe(1);
    expect(res.mismatches[0]!.status).toBe("missing_selector");
    expect(res.failures.some(f => f.includes("missing selector") && f.includes("#why"))).toBe(true);
  });

  test("handles zero-attempt and zero-expected edge cases without NaN", () => {
    const allBlank = computeMetrics({ totalFields: 2, tp: 0, tn: 2, fp: 0, fn: 0, wrongValueFills: 0, missingSelectors: 0 });
    expect(allBlank.precision).toBe(1);
    expect(allBlank.recall).toBe(1);
    expect(allBlank.f1).toBe(1);
    expect(allBlank.wrongFillRate).toBe(0);

    const allMissed = computeMetrics({ totalFields: 2, tp: 0, tn: 0, fp: 0, fn: 2, wrongValueFills: 0, missingSelectors: 0 });
    expect(allMissed.precision).toBe(0);
    expect(allMissed.recall).toBe(0);
    expect(allMissed.f1).toBe(0);
    expect(allMissed.wrongFillRate).toBe(0);
  });

  test("aggregates multi-portal scores and renders Markdown and console tables", () => {
    const p1 = scorePortal(SAMPLE_GT, [
      { selector: "#first-name", present: true, actualValue: "Test" },
      { selector: "#last-name", present: true, actualValue: "Applicant" },
      { selector: "#email", present: true, actualValue: "applicant@example.invalid" },
      { selector: "#why", present: true, actualValue: "" },
      { selector: "#job-id", present: true, actualValue: "job-101" },
      { selector: "#cover-letter", present: true, actualValue: "" },
    ]);
    const gt2: PortalGroundTruth = {
      ...SAMPLE_GT,
      portal: "taleo",
      fixture: "taleo-acme-2026-12.html",
      host: "acme.taleo.net",
      thresholds: { minPrecision: 1, minRecall: 0.6 },
    };
    const p2 = scorePortal(gt2, [
      { selector: "#first-name", present: true, actualValue: "Test" },
      { selector: "#last-name", present: true, actualValue: "" },
      { selector: "#email", present: true, actualValue: "applicant@example.invalid" },
      { selector: "#why", present: true, actualValue: "" },
      { selector: "#job-id", present: true, actualValue: "job-101" },
      { selector: "#cover-letter", present: true, actualValue: "" },
    ]);
    const report = buildAccuracyReport([p1, p2], "2026-12-14T00:00:00.000Z");
    expect(report.passed).toBe(true);
    expect(report.aggregate.totalFields).toBe(12);
    expect(report.aggregate.tp).toBe(5);
    expect(report.aggregate.fn).toBe(1);
    expect(report.aggregate.precision).toBe(1);
    expect(report.aggregate.recall).toBeCloseTo(5 / 6, 4);

    const md = renderMarkdownSummary(report);
    expect(md).toContain("## ATS Autofill Field-Accuracy Report");
    expect(md).toContain("| `lever` |");
    expect(md).toContain("| `taleo` |");
    expect(md).toContain("| **Aggregate** |");
    expect(md).toContain("### Field Mismatches");

    const table = renderConsoleTable(report);
    expect(table).toContain("lever");
    expect(table).toContain("taleo");
    expect(table).toContain("AGGREGATE");
  });

  test("validateGroundTruth catches malformed schemas and duplicate selectors", () => {
    expect(validateGroundTruth(SAMPLE_GT)).toEqual([]);
    expect(validateGroundTruth(null).length).toBeGreaterThan(0);
    const dup: PortalGroundTruth = {
      ...SAMPLE_GT,
      fields: [SAMPLE_GT.fields[0]!, SAMPLE_GT.fields[0]!],
    };
    expect(validateGroundTruth(dup).some(e => e.includes("duplicates"))).toBe(true);
  });
});
