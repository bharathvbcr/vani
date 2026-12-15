// Guardrail test: scans every committed fixture in extension/test/fixtures/ for
// forbidden <script> tags, inline event handlers, remote asset URLs, CSRF/secret
// tokens, and PII patterns, and verifies fixture manifest & ground-truth coverage
// across all 9 non-Workday ATS portals.
import { describe, expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import {
  type FixtureManifest,
  NON_WORKDAY_ATS_PORTALS,
  scanFixtureViolations,
} from "../scripts/sanitize-fixture";
import { type PortalGroundTruth, validateGroundTruth } from "./accuracy";

const FIXTURES_DIR = join(import.meta.dir, "fixtures");

// Pre-existing corporate legal-notice email in the arbitration clause text of greenhouse-anthropic-2026-10.html.
const PREEXISTING_LEGAL_EMAILS: Record<string, string[]> = {
  "greenhouse-anthropic-2026-10.html": ["arbdemands@anthropic.com"],
};

// RFC 2606 synthetic test email used in ground-truth expected values (never real PII).
const SYNTHETIC_GROUND_TRUTH_EMAILS = ["applicant@example.invalid"];

describe("extension/test/fixtures/ guardrail", () => {
  const htmlFiles = readdirSync(FIXTURES_DIR)
    .filter(f => f.endsWith(".html"))
    .sort();
  const groundTruthFiles = readdirSync(FIXTURES_DIR)
    .filter(f => f.endsWith(".ground-truth.json"))
    .sort();

  test("fixtures directory contains sanitized HTML fixtures and ground-truth labels for all 9 non-Workday ATS portals", () => {
    expect(htmlFiles.length).toBeGreaterThanOrEqual(NON_WORKDAY_ATS_PORTALS.length);
    const manifestPath = join(FIXTURES_DIR, "manifest.json");
    expect(existsSync(manifestPath)).toBe(true);

    const manifest = JSON.parse(readFileSync(manifestPath, "utf8")) as FixtureManifest;
    const portals = new Set(manifest.fixtures.map(f => f.portal));
    for (const required of NON_WORKDAY_ATS_PORTALS) {
      expect(portals.has(required)).toBe(true);
    }
    for (const entry of manifest.fixtures) {
      expect(existsSync(join(FIXTURES_DIR, entry.file))).toBe(true);
      expect(typeof entry.groundTruth).toBe("string");
      expect(entry.groundTruth!.length).toBeGreaterThan(0);
      const gtPath = join(FIXTURES_DIR, entry.groundTruth!);
      expect(existsSync(gtPath)).toBe(true);

      const gt = JSON.parse(readFileSync(gtPath, "utf8")) as PortalGroundTruth;
      expect(validateGroundTruth(gt)).toEqual([]);
      expect(gt.portal).toBe(entry.portal);
      expect(gt.fixture).toBe(entry.file);
      expect(gt.host).toBe(entry.host);
    }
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

  for (const file of groundTruthFiles) {
    test(`${file} conforms to ground-truth schema and contains zero secrets or real PII`, () => {
      const raw = readFileSync(join(FIXTURES_DIR, file), "utf8");
      const parsed = JSON.parse(raw) as PortalGroundTruth;
      expect(validateGroundTruth(parsed)).toEqual([]);
      const violations = scanFixtureViolations(raw, {
        allowedEmails: SYNTHETIC_GROUND_TRUTH_EMAILS,
      });
      expect(violations).toEqual([]);
    });
  }
});
