// Pure field-accuracy scoring and reporting module for the 10-portal ATS autofill benchmark.
// Zero external dependencies (Bun / Node stdlib only).

import type { AtsPortal } from "../scripts/sanitize-fixture";

export type ControlKind =
  | "input"
  | "select"
  | "textarea"
  | "radio"
  | "aria-radiogroup"
  | "combobox"
  | "file"
  | "hidden"
  | "checkbox";

export type FieldExpectation = "fill" | "blank";

export interface GroundTruthField {
  /** Unique CSS selector identifying the control (or radio group). */
  selector: string;
  /** Human-readable field label for reporting. */
  label: string;
  /** How the live browser harness reads this control's value. */
  controlKind: ControlKind;
  /** Whether autofill should fill this control or leave it blank/unchanged. */
  expect: FieldExpectation;
  /** Expected Vani answer key (e.g. "first name"), or null when expect === "blank". */
  answerKey: string | null;
  /** Expected value after autofill ("" for blank controls, or initial value for hidden inputs). */
  expectedValue: string;
  /** Optional reason a field is expected to remain blank/unchanged. */
  blankReason?: string;
}

export interface ThresholdConfig {
  minPrecision: number;
  minRecall: number;
  maxWrongFills: number;
}

export const DEFAULT_THRESHOLDS: ThresholdConfig = {
  minPrecision: 1.0,
  minRecall: 1.0,
  maxWrongFills: 0,
};

export interface PortalGroundTruth {
  version: 1;
  portal: AtsPortal;
  fixture: string;
  host: string;
  thresholds?: Partial<ThresholdConfig>;
  fields: GroundTruthField[];
}

export interface FieldObservation {
  selector: string;
  /** True if the selector matched at least one element in the DOM. */
  present: boolean;
  /** Observed control value after autofill. */
  actualValue: string;
}

export type FieldStatus = "tp" | "tn" | "fp" | "fn" | "wrong_value" | "missing_selector";

export interface FieldEvaluation {
  portal: AtsPortal;
  selector: string;
  label: string;
  controlKind: ControlKind;
  expect: FieldExpectation;
  answerKey: string | null;
  expectedValue: string;
  actualValue: string;
  present: boolean;
  status: FieldStatus;
}

export interface AccuracyMetrics {
  totalFields: number;
  expectedFills: number;
  attemptedFills: number;
  tp: number;
  tn: number;
  fp: number;
  fn: number;
  wrongValueFills: number;
  missingSelectors: number;
  /** Total wrong-field or wrong-value fills (fp + wrongValueFills). */
  wrongFills: number;
  precision: number;
  recall: number;
  f1: number;
  wrongFillRate: number;
}

export interface PortalAccuracyScore extends AccuracyMetrics {
  portal: AtsPortal;
  fixture: string;
  host: string;
  thresholds: ThresholdConfig;
  passed: boolean;
  failures: string[];
  mismatches: FieldEvaluation[];
  evaluations: FieldEvaluation[];
}

export interface AccuracyReport {
  version: 1;
  generatedAt: string;
  passed: boolean;
  aggregate: AccuracyMetrics;
  portals: PortalAccuracyScore[];
  failures: string[];
}

const VALID_CONTROL_KINDS = new Set<ControlKind>([
  "input",
  "select",
  "textarea",
  "radio",
  "aria-radiogroup",
  "combobox",
  "file",
  "hidden",
  "checkbox",
]);

function normValue(v: string): string {
  return v.trim();
}

function round4(n: number): number {
  return Math.round(n * 10_000) / 10_000;
}

/** Validate a parsed ground-truth JSON object; returns a list of schema errors (empty if valid). */
export function validateGroundTruth(raw: unknown): string[] {
  const errors: string[] = [];
  if (!raw || typeof raw !== "object") return ["ground truth must be a JSON object"];
  const obj = raw as Record<string, unknown>;
  if (obj.version !== 1) errors.push(`expected version=1, got ${JSON.stringify(obj.version)}`);
  if (typeof obj.portal !== "string" || !obj.portal.trim()) errors.push("portal must be a non-empty string");
  if (typeof obj.fixture !== "string" || !obj.fixture.trim()) errors.push("fixture must be a non-empty string");
  if (typeof obj.host !== "string" || !obj.host.trim()) errors.push("host must be a non-empty string");
  if (!Array.isArray(obj.fields) || obj.fields.length === 0) {
    errors.push("fields must be a non-empty array");
    return errors;
  }

  const seenSelectors = new Set<string>();
  for (let i = 0; i < obj.fields.length; i++) {
    const f = obj.fields[i] as Record<string, unknown> | null;
    const prefix = `fields[${i}]`;
    if (!f || typeof f !== "object") {
      errors.push(`${prefix} must be an object`);
      continue;
    }
    if (typeof f.selector !== "string" || !f.selector.trim()) {
      errors.push(`${prefix}.selector must be a non-empty string`);
    } else if (seenSelectors.has(f.selector)) {
      errors.push(`${prefix}.selector duplicates ${JSON.stringify(f.selector)}`);
    } else {
      seenSelectors.add(f.selector);
    }
    if (typeof f.label !== "string" || !f.label.trim()) {
      errors.push(`${prefix}.label must be a non-empty string`);
    }
    if (typeof f.controlKind !== "string" || !VALID_CONTROL_KINDS.has(f.controlKind as ControlKind)) {
      errors.push(`${prefix}.controlKind invalid: ${JSON.stringify(f.controlKind)}`);
    }
    if (f.expect !== "fill" && f.expect !== "blank") {
      errors.push(`${prefix}.expect must be "fill" or "blank"`);
    }
    if (f.expect === "fill") {
      if (typeof f.answerKey !== "string" || !f.answerKey.trim()) {
        errors.push(`${prefix}.answerKey must be a non-empty string when expect="fill"`);
      }
      if (typeof f.expectedValue !== "string" || !f.expectedValue.trim()) {
        errors.push(`${prefix}.expectedValue must be a non-empty string when expect="fill"`);
      }
    } else if (f.expect === "blank") {
      if (f.answerKey !== null) {
        errors.push(`${prefix}.answerKey must be null when expect="blank"`);
      }
      if (typeof f.expectedValue !== "string") {
        errors.push(`${prefix}.expectedValue must be a string when expect="blank"`);
      }
    }
  }

  if (obj.thresholds !== undefined) {
    if (!obj.thresholds || typeof obj.thresholds !== "object") {
      errors.push("thresholds must be an object when provided");
    } else {
      const t = obj.thresholds as Record<string, unknown>;
      for (const k of ["minPrecision", "minRecall"] as const) {
        if (t[k] !== undefined && (typeof t[k] !== "number" || t[k] < 0 || t[k] > 1)) {
          errors.push(`thresholds.${k} must be a number in [0, 1]`);
        }
      }
      if (t.maxWrongFills !== undefined && (typeof t.maxWrongFills !== "number" || t.maxWrongFills < 0)) {
        errors.push("thresholds.maxWrongFills must be a non-negative number");
      }
    }
  }

  return errors;
}

/** Compute precision, recall, F1, and wrong-fill rate from raw confusion counts. */
export function computeMetrics(counts: {
  totalFields: number;
  tp: number;
  tn: number;
  fp: number;
  fn: number;
  wrongValueFills: number;
  missingSelectors: number;
}): AccuracyMetrics {
  const { totalFields, tp, tn, fp, fn, wrongValueFills, missingSelectors } = counts;
  const expectedFills = tp + fn + wrongValueFills;
  const attemptedFills = tp + fp + wrongValueFills;
  const wrongFills = fp + wrongValueFills;

  const precision = attemptedFills === 0 ? (expectedFills === 0 ? 1 : 0) : tp / attemptedFills;
  const recall = expectedFills === 0 ? 1 : tp / expectedFills;
  const f1 = precision + recall === 0 ? 0 : (2 * precision * recall) / (precision + recall);
  const wrongFillRate = attemptedFills === 0 ? 0 : wrongFills / attemptedFills;

  return {
    totalFields,
    expectedFills,
    attemptedFills,
    tp,
    tn,
    fp,
    fn,
    wrongValueFills,
    missingSelectors,
    wrongFills,
    precision: round4(precision),
    recall: round4(recall),
    f1: round4(f1),
    wrongFillRate: round4(wrongFillRate),
  };
}

/** Score a single portal's observed DOM values against its ground-truth label file. */
export function scorePortal(
  groundTruth: PortalGroundTruth,
  observations: readonly FieldObservation[],
  defaultThresholds: ThresholdConfig = DEFAULT_THRESHOLDS,
): PortalAccuracyScore {
  const obsBySelector = new Map<string, FieldObservation>();
  for (const obs of observations) obsBySelector.set(obs.selector, obs);

  let tp = 0;
  let tn = 0;
  let fp = 0;
  let fn = 0;
  let wrongValueFills = 0;
  let missingSelectors = 0;

  const evaluations: FieldEvaluation[] = [];
  const mismatches: FieldEvaluation[] = [];

  for (const field of groundTruth.fields) {
    const obs = obsBySelector.get(field.selector);
    const present = obs?.present ?? false;
    const actual = normValue(obs?.actualValue ?? "");
    const expected = normValue(field.expectedValue);

    let status: FieldStatus;
    if (!present) {
      status = "missing_selector";
      missingSelectors++;
      if (field.expect === "fill") fn++;
    } else if (field.expect === "fill") {
      if (actual === "") {
        status = "fn";
        fn++;
      } else if (actual === expected) {
        status = "tp";
        tp++;
      } else {
        status = "wrong_value";
        wrongValueFills++;
      }
    } else {
      if (actual === expected) {
        status = "tn";
        tn++;
      } else {
        status = "fp";
        fp++;
      }
    }

    const evaluation: FieldEvaluation = {
      portal: groundTruth.portal,
      selector: field.selector,
      label: field.label,
      controlKind: field.controlKind,
      expect: field.expect,
      answerKey: field.answerKey,
      expectedValue: field.expectedValue,
      actualValue: obs?.actualValue ?? "",
      present,
      status,
    };
    evaluations.push(evaluation);
    if (status !== "tp" && status !== "tn") {
      mismatches.push(evaluation);
    }
  }

  const metrics = computeMetrics({
    totalFields: groundTruth.fields.length,
    tp,
    tn,
    fp,
    fn,
    wrongValueFills,
    missingSelectors,
  });

  const thresholds: ThresholdConfig = {
    minPrecision: groundTruth.thresholds?.minPrecision ?? defaultThresholds.minPrecision,
    minRecall: groundTruth.thresholds?.minRecall ?? defaultThresholds.minRecall,
    maxWrongFills: groundTruth.thresholds?.maxWrongFills ?? defaultThresholds.maxWrongFills,
  };

  const failures: string[] = [];
  if (metrics.missingSelectors > 0) {
    const missing = mismatches.filter(m => m.status === "missing_selector").map(m => m.selector).join(", ");
    failures.push(`${groundTruth.portal}: ${metrics.missingSelectors} missing selector(s) [${missing}]`);
  }
  if (metrics.wrongFills > thresholds.maxWrongFills) {
    const bad = mismatches
      .filter(m => m.status === "fp" || m.status === "wrong_value")
      .map(m => `${m.selector} (expected ${JSON.stringify(m.expectedValue)}, got ${JSON.stringify(m.actualValue)})`)
      .join("; ");
    failures.push(
      `${groundTruth.portal}: wrongFills=${metrics.wrongFills} exceeds max ${thresholds.maxWrongFills} [${bad}]`,
    );
  }
  if (metrics.precision < thresholds.minPrecision) {
    failures.push(
      `${groundTruth.portal}: precision=${metrics.precision.toFixed(4)} below threshold ${thresholds.minPrecision.toFixed(4)}`,
    );
  }
  if (metrics.recall < thresholds.minRecall) {
    const missed = mismatches
      .filter(m => m.status === "fn" || m.status === "missing_selector")
      .map(m => `${m.selector} (${m.label})`)
      .join("; ");
    failures.push(
      `${groundTruth.portal}: recall=${metrics.recall.toFixed(4)} below threshold ${thresholds.minRecall.toFixed(4)} [${missed}]`,
    );
  }

  return {
    portal: groundTruth.portal,
    fixture: groundTruth.fixture,
    host: groundTruth.host,
    thresholds,
    passed: failures.length === 0,
    failures,
    mismatches,
    evaluations,
    ...metrics,
  };
}

/** Combine per-portal scores into an aggregate report. */
export function buildAccuracyReport(
  portals: readonly PortalAccuracyScore[],
  generatedAt: string = new Date().toISOString(),
): AccuracyReport {
  let totalFields = 0;
  let tp = 0;
  let tn = 0;
  let fp = 0;
  let fn = 0;
  let wrongValueFills = 0;
  let missingSelectors = 0;
  const failures: string[] = [];

  for (const p of portals) {
    totalFields += p.totalFields;
    tp += p.tp;
    tn += p.tn;
    fp += p.fp;
    fn += p.fn;
    wrongValueFills += p.wrongValueFills;
    missingSelectors += p.missingSelectors;
    failures.push(...p.failures);
  }

  const aggregate = computeMetrics({
    totalFields,
    tp,
    tn,
    fp,
    fn,
    wrongValueFills,
    missingSelectors,
  });

  return {
    version: 1,
    generatedAt,
    passed: failures.length === 0,
    aggregate,
    portals: [...portals],
    failures,
  };
}

function pct(n: number): string {
  return `${(n * 100).toFixed(1)}%`;
}

/** Render a Markdown summary table suitable for $GITHUB_STEP_SUMMARY. */
export function renderMarkdownSummary(report: AccuracyReport): string {
  const lines: string[] = [
    "## ATS Autofill Field-Accuracy Report",
    "",
    `Overall status: **${report.passed ? "PASS" : "FAIL"}** across **${report.portals.length}** ATS portals.`,
    "",
    "| Portal | Controls | TP | TN | FP | FN | Wrong Value | Precision | Recall | F1 | Wrong-Fill Rate | Status |",
    "| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | :---: |",
  ];

  for (const p of report.portals) {
    lines.push(
      `| \`${p.portal}\` | ${p.totalFields} | ${p.tp} | ${p.tn} | ${p.fp} | ${p.fn} | ${p.wrongValueFills} | ${pct(p.precision)} | ${pct(p.recall)} | ${pct(p.f1)} | ${pct(p.wrongFillRate)} | ${p.passed ? "PASS" : "FAIL"} |`,
    );
  }

  const a = report.aggregate;
  lines.push(
    `| **Aggregate** | **${a.totalFields}** | **${a.tp}** | **${a.tn}** | **${a.fp}** | **${a.fn}** | **${a.wrongValueFills}** | **${pct(a.precision)}** | **${pct(a.recall)}** | **${pct(a.f1)}** | **${pct(a.wrongFillRate)}** | **${report.passed ? "PASS" : "FAIL"}** |`,
  );

  const allMismatches = report.portals.flatMap(p => p.mismatches);
  if (allMismatches.length > 0) {
    lines.push("", "### Field Mismatches", "");
    lines.push("| Portal | Selector | Label | Status | Expected | Actual |");
    lines.push("| --- | --- | --- | --- | --- | --- |");
    for (const m of allMismatches) {
      lines.push(
        `| \`${m.portal}\` | \`${m.selector}\` | ${m.label} | \`${m.status}\` | ${JSON.stringify(m.expectedValue)} | ${JSON.stringify(m.actualValue)} |`,
      );
    }
  }

  if (report.failures.length > 0) {
    lines.push("", "### Threshold Failures", "");
    for (const f of report.failures) {
      lines.push(`- ${f}`);
    }
  }

  lines.push("");
  return lines.join("\n");
}

/** Render a concise fixed-width accuracy table for terminal output. */
export function renderConsoleTable(report: AccuracyReport): string {
  const header =
    "Portal           | Fields | TP | TN | FP | FN | Wrong |  Prec  | Recall |   F1   | Wrong% | Status";
  const sep = "-".repeat(header.length);
  const row = (
    name: string,
    m: AccuracyMetrics,
    status: string,
  ): string =>
    [
      name.padEnd(16),
      String(m.totalFields).padStart(6),
      String(m.tp).padStart(2),
      String(m.tn).padStart(2),
      String(m.fp).padStart(2),
      String(m.fn).padStart(2),
      String(m.wrongValueFills).padStart(5),
      pct(m.precision).padStart(6),
      pct(m.recall).padStart(6),
      pct(m.f1).padStart(6),
      pct(m.wrongFillRate).padStart(6),
      status.padStart(6),
    ].join(" | ");

  const lines = [
    "",
    header,
    sep,
    ...report.portals.map(p => row(p.portal, p, p.passed ? "PASS" : "FAIL")),
    sep,
    row("AGGREGATE", report.aggregate, report.passed ? "PASS" : "FAIL"),
    "",
  ];
  return lines.join("\n");
}
