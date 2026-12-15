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
  "icims",
  "successfactors",
  "smartrecruiters",
  "taleo",
  "bamboohr",
  "rippling",
] as const;

describe("extension/test/fixtures/ guardrail", () => {
  const htmlFiles = readdirSync(FIXTURES_DIR)
    .filter(f => f.endsWith(".html"))
    .sort();
  const evalJsonFiles = readdirSync(FIXTURES_DIR)
    .filter(f => f.endsWith(".labels.json") || f.startsWith("eval-") && f.endsWith(".json"))
    .sort();

  test("fixtures directory contains sanitized HTML fixtures and .labels.json for all ten target ATS portals", () => {
    expect(htmlFiles.length).toBeGreaterThanOrEqual(10);
    const manifestPath = join(FIXTURES_DIR, "manifest.json");
    expect(existsSync(manifestPath)).toBe(true);

    const manifest = JSON.parse(readFileSync(manifestPath, "utf8")) as FixtureManifest;
    const portals = new Set(manifest.fixtures.map(f => f.portal));
    for (const required of REQUIRED_PORTALS) {
      expect(portals.has(required)).toBe(true);
    }
    for (const entry of manifest.fixtures) {
      expect(existsSync(join(FIXTURES_DIR, entry.file))).toBe(true);
      const labelsFile = entry.file.replace(/\.html$/i, ".labels.json");
      expect(existsSync(join(FIXTURES_DIR, labelsFile))).toBe(true);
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
