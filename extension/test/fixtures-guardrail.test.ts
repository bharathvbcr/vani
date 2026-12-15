// Guardrail test: scans every committed fixture in extension/test/fixtures/ (HTML forms,
// .labels.json ground truth, synthetic persona banks, and replay files) for forbidden
// <script> tags, inline event handlers, remote asset URLs, CSRF/secret tokens, and
// non-synthetic PII patterns, and verifies fixture manifest coverage across all six ATS portals.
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
  "taleo",
  "smartrecruiters",
  "icims",
  "bamboohr",
  "rippling",
  "successfactors",
] as const;

const MULTI_STEP_PORTALS = [
  "workday",
  "smartrecruiters",
  "taleo",
  "icims",
  "successfactors",
] as const;

interface LabelEntry {
  step?: number;
  category?: string;
  abstain?: boolean;
  held_out?: boolean;
}

interface LabelsDoc {
  portal: string;
  fields: LabelEntry[];
}

describe("extension/test/fixtures/ guardrail", () => {
  const htmlFiles = readdirSync(FIXTURES_DIR)
    .filter(f => f.endsWith(".html"))
    .sort();
  const evalJsonFiles = readdirSync(FIXTURES_DIR)
    .filter(f => f.endsWith(".labels.json") || f.startsWith("eval-") && f.endsWith(".json"))
    .sort();

  test("fixtures directory contains sanitized HTML fixtures, multi-step sequences, and .labels.json for all 10 target ATS portals", () => {
    expect(htmlFiles.length).toBeGreaterThanOrEqual(15);
    const manifestPath = join(FIXTURES_DIR, "manifest.json");
    expect(existsSync(manifestPath)).toBe(true);

    const manifest = JSON.parse(readFileSync(manifestPath, "utf8")) as FixtureManifest;
    const byPortal = new Map(manifest.fixtures.map(f => [f.portal, f]));
    for (const required of REQUIRED_PORTALS) {
      expect(byPortal.has(required)).toBe(true);
    }

    for (const multiPortal of MULTI_STEP_PORTALS) {
      const entry = byPortal.get(multiPortal);
      expect(entry).toBeDefined();
      expect(Array.isArray(entry?.steps)).toBe(true);
      expect(entry!.steps!.length).toBeGreaterThanOrEqual(2);
      entry!.steps!.forEach((s, idx) => {
        expect(s.step).toBe(idx + 1);
        expect(s.name.trim().length).toBeGreaterThan(0);
        expect(existsSync(join(FIXTURES_DIR, s.file))).toBe(true);
      });
    }

    let totalLegalLabels = 0;
    for (const entry of manifest.fixtures) {
      expect(existsSync(join(FIXTURES_DIR, entry.file))).toBe(true);
      const labelsFile = entry.file.replace(/\.html$/i, ".labels.json");
      const labelsPath = join(FIXTURES_DIR, labelsFile);
      expect(existsSync(labelsPath)).toBe(true);

      const labels = JSON.parse(readFileSync(labelsPath, "utf8")) as LabelsDoc;
      expect(labels.portal).toBe(entry.portal);
      expect(Array.isArray(labels.fields)).toBe(true);
      const heldOutFillable = labels.fields.filter(f => f.held_out === true && !f.abstain);
      expect(heldOutFillable.length).toBeGreaterThan(0);
      totalLegalLabels += labels.fields.filter(f => f.category === "legal").length;
    }

    expect(totalLegalLabels).toBeGreaterThan(0);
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
