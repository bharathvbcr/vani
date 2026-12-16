// Guardrail test: scans every committed fixture in extension/test/fixtures/ (HTML forms,
// .labels.json ground truth, synthetic persona banks, and replay files) for forbidden
// <script> tags, inline event handlers, remote asset URLs, CSRF/secret tokens, and
// non-synthetic PII patterns, and verifies fixture manifest coverage across all ten ATS portals.
import { describe, expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { type FixtureManifest, scanFixtureViolations } from "../scripts/sanitize-fixture";

const FIXTURES_DIR = join(import.meta.dir, "fixtures");

// Pre-existing corporate legal-notice email in the arbitration clause text of greenhouse-anthropic-2026-10.html.
const PREEXISTING_LEGAL_EMAILS: Record<string, string[]> = {
  "greenhouse-anthropic-2026-10.html": ["arbdemands@anthropic.com"],
};

// RFC 2606 synthetic persona emails permitted in evaluation JSON corpus files.
const SYNTHETIC_EVAL_EMAILS = ["alex.sample@example.invalid"];

const REQUIRED_PORTALS = [
  "greenhouse",
  "workday",
  "lever",
  "ashby",
  "icims",
  "successfactors",
  "smartrecruiters",
  "taleo",
  "bamboohr",
  "rippling",
  "linkedin",
  "indeed",
] as const;

// Portals whose fixture is an ordered multi-step flow (manifest "steps"); the eval runner carries the bank across steps and
// namespaces wire IDs per step (s1_*, s2_*).
const MULTI_STEP_PORTALS = REQUIRED_PORTALS;

interface LabelEntry {
  step?: number;
  category?: string;
  abstain?: boolean;
  held_out?: boolean;
  expected_stage?: string;
  widget_slice?: string;
  parser_dropzone?: boolean;
}

describe("extension/test/fixtures/ guardrail", () => {
  const htmlFiles = readdirSync(FIXTURES_DIR)
    .filter(f => f.endsWith(".html"))
    .sort();
  const evalJsonFiles = readdirSync(FIXTURES_DIR)
    .filter(f => f.endsWith(".labels.json") || f.startsWith("eval-") && f.endsWith(".json"))
    .sort();

  test("fixtures directory contains sanitized HTML fixtures and .labels.json for all twelve target ATS portals", () => {
    expect(htmlFiles.length).toBeGreaterThanOrEqual(12);
    const manifestPath = join(FIXTURES_DIR, "manifest.json");
    expect(existsSync(manifestPath)).toBe(true);

    const manifest = JSON.parse(readFileSync(manifestPath, "utf8")) as FixtureManifest;
    const portals = new Set(manifest.fixtures.map(f => f.portal));
    for (const required of REQUIRED_PORTALS) {
      expect(portals.has(required)).toBe(true);
    }
    const byPortal = new Map(manifest.fixtures.map(f => [f.portal, f]));
    for (const portal of MULTI_STEP_PORTALS) {
      const steps = byPortal.get(portal)?.steps ?? [];
      expect(steps.length).toBeGreaterThanOrEqual(2);
    }
    let totalFileUploads = 0;
    let totalParserDropzones = 0;
    const complexSlicesSeen = new Set<string>();
    for (const entry of manifest.fixtures) {
      expect(existsSync(join(FIXTURES_DIR, entry.file))).toBe(true);
      const labelsFile = entry.file.replace(/\.html$/i, ".labels.json");
      expect(existsSync(join(FIXTURES_DIR, labelsFile))).toBe(true);
      const labels = JSON.parse(readFileSync(join(FIXTURES_DIR, labelsFile), "utf8")) as { portal: string; fields: LabelEntry[] };
      expect(labels.portal).toBe(entry.portal);

      // Every portal must cover every evaluation slice uniformly so aggregate metrics cannot mask portal-level blind spots.
      const fillable = labels.fields.filter(f => !f.abstain);
      for (const f of labels.fields) {
        if (!f.abstain && f.widget_slice === "file_upload") totalFileUploads++;
        if (f.abstain && f.parser_dropzone) totalParserDropzones++;
        if (!f.abstain && f.widget_slice && f.widget_slice !== "file_upload") complexSlicesSeen.add(f.widget_slice);
      }
      const deterministicCount = fillable.filter(f => f.expected_stage === "deterministic").length;
      const embeddingCount = fillable.filter(f => f.expected_stage === "embedding").length;
      const reworkCount = fillable.filter(f => f.expected_stage === "rework").length;
      const heldOutCount = fillable.filter(f => f.held_out === true).length;
      const legalCount = labels.fields.filter(f => f.category === "legal").length;
      expect(deterministicCount, `${entry.portal}: missing deterministic label`).toBeGreaterThan(0);
      expect(embeddingCount, `${entry.portal}: missing embedding label`).toBeGreaterThan(0);
      expect(reworkCount, `${entry.portal}: missing rework label`).toBeGreaterThan(0);
      expect(heldOutCount, `${entry.portal}: missing held_out label`).toBeGreaterThan(0);
      expect(legalCount, `${entry.portal}: missing legal label`).toBeGreaterThan(0);

      const steps = entry.steps ?? [];
      if (steps.length <= 1) {
        // A single-page fixture: a step-tagged label could never match an observed field (the runner tags none).
        expect(labels.fields.filter(f => f.step !== undefined)).toEqual([]);
        continue;
      }
      // Steps are numbered 1..n in order, step 1 is the entry's own file, and each step's HTML exists.
      steps.forEach((s, i) => {
        expect(s.step).toBe(i + 1);
        expect(s.name.trim().length).toBeGreaterThan(0);
        expect(existsSync(join(FIXTURES_DIR, s.file))).toBe(true);
      });
      expect(steps[0]!.file).toBe(entry.file);
      // Every label of a multi-step fixture names its step, so a name repeated across steps cannot match the wrong page.
      for (const f of labels.fields) {
        expect(Number.isInteger(f.step) && f.step! >= 1 && f.step! <= steps.length).toBe(true);
      }
    }
    expect(totalFileUploads, "corpus must include fillable file uploads").toBeGreaterThanOrEqual(10);
    expect(totalParserDropzones, "corpus must include abstain parser-dropzone guards").toBeGreaterThanOrEqual(1);
    for (const requiredSlice of ["checkbox", "split_date", "multiselect", "combobox", "repeater"]) {
      expect(complexSlicesSeen.has(requiredSlice), `corpus missing complex widget slice: ${requiredSlice}`).toBe(true);
    }
    expect(existsSync(join(FIXTURES_DIR, "eval-persona-bank.json"))).toBe(true);
    expect(existsSync(join(FIXTURES_DIR, "eval-similar-replay.json"))).toBe(true);
    expect(existsSync(join(FIXTURES_DIR, "eval-rework-replay.json"))).toBe(true);
  });

  for (const file of htmlFiles) {
    test(`${file} has zero forbidden scripts, remote asset URLs, secrets, or PII`, () => {
      const content = readFileSync(join(FIXTURES_DIR, file), "utf8");
      const violations = scanFixtureViolations(content, {
        allowedEmails: PREEXISTING_LEGAL_EMAILS[file] ?? [],
      });
      expect(violations).toEqual([]);
    });
  }

  for (const file of evalJsonFiles) {
    test(`${file} has zero secrets or non-synthetic PII`, () => {
      const content = readFileSync(join(FIXTURES_DIR, file), "utf8");
      // Verify valid JSON.
      expect(() => JSON.parse(content)).not.toThrow();
      const violations = scanFixtureViolations(content, {
        allowedEmails: SYNTHETIC_EVAL_EMAILS,
      }).filter(v => v.kind === "secret" || v.kind === "pii" || v.kind === "csrf_token");
      expect(violations).toEqual([]);
    });
  }
});
