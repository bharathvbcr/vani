// Guardrail test: scans every committed fixture in extension/test/fixtures/ for
// forbidden <script> tags, inline event handlers, remote asset URLs, CSRF/secret
// tokens, embedded state, and PII patterns; verifies fixture manifest coverage
// across all 14 supported ATS portals, enforces sourceKind === "real_capture"
// and deterministic domFingerprint, and checks capture freshness.
import { describe, expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import {
  ALL_ATS_PORTALS,
  computeDomFingerprint,
  type FixtureManifest,
  scanFixtureViolations,
} from "../scripts/sanitize-fixture";

const FIXTURES_DIR = join(import.meta.dir, "fixtures");

// Verified corporate legal/system-notice emails present verbatim in real captured vendor pages.
const ALLOWED_CORPORATE_EMAILS: Record<string, string[]> = {
  "greenhouse-anthropic-2026-10.html": ["arbdemands@anthropic.com"],
  "jobvite-tylertech-2026-12.html": ["notification@jobvite.com"],
  "taleo-oracle-2026-12.html": ["recruiting-events-opt-out_ww@oracle.com"],
};

const DEFAULT_MAX_AGE_DAYS = 180;

describe("extension/test/fixtures/ guardrail", () => {
  const htmlFiles = readdirSync(FIXTURES_DIR)
    .filter(f => f.endsWith(".html"))
    .sort();

  test("fixtures directory contains zero synthetic acme fixtures and covers all 14 ATS portals as real_capture", () => {
    const acmeFiles = htmlFiles.filter(f => /acme/i.test(f));
    expect(acmeFiles).toEqual([]);
    expect(htmlFiles.length).toBeGreaterThanOrEqual(ALL_ATS_PORTALS.length);

    const manifestPath = join(FIXTURES_DIR, "manifest.json");
    expect(existsSync(manifestPath)).toBe(true);

    const manifest = JSON.parse(readFileSync(manifestPath, "utf8")) as FixtureManifest;
    const portals = new Set(manifest.fixtures.map(f => f.portal));
    for (const required of ALL_ATS_PORTALS) {
      expect(portals.has(required)).toBe(true);
    }

    const maxAgeDays = Number(process.env.FIXTURE_MAX_AGE_DAYS ?? DEFAULT_MAX_AGE_DAYS);
    const failOnStale = process.env.FIXTURE_FAIL_ON_STALE === "1";
    const nowMs = Date.now();
    const staleFixtures: string[] = [];

    for (const entry of manifest.fixtures) {
      const filePath = join(FIXTURES_DIR, entry.file);
      expect(existsSync(filePath)).toBe(true);
      expect(entry.sourceKind).toBe("real_capture");
      expect(entry.capturedAt).toMatch(/^\d{4}-\d{2}-\d{2}$/);
      expect(typeof entry.domFingerprint).toBe("string");
      expect(entry.domFingerprint!.length).toBe(16);

      const content = readFileSync(filePath, "utf8");
      expect(computeDomFingerprint(content)).toBe(entry.domFingerprint);

      const capturedMs = Date.parse(`${entry.capturedAt}T00:00:00Z`);
      expect(Number.isFinite(capturedMs)).toBe(true);
      const ageDays = Math.floor((nowMs - capturedMs) / 86_400_000);
      if (Number.isFinite(maxAgeDays) && maxAgeDays > 0 && ageDays > maxAgeDays) {
        staleFixtures.push(`${entry.portal} (${entry.file}, ${ageDays}d old > ${maxAgeDays}d)`);
      }
    }

    if (staleFixtures.length > 0) {
      const msg = `Stale ATS fixtures exceeding ${maxAgeDays}d freshness window: ${staleFixtures.join(", ")}`;
      if (failOnStale) {
        throw new Error(msg);
      } else {
        console.warn(`WARN: ${msg}`);
      }
    }
  });

  for (const file of htmlFiles) {
    test(`${file} has zero forbidden scripts, remote asset URLs, embedded state, secrets, or PII`, () => {
      const content = readFileSync(join(FIXTURES_DIR, file), "utf8");
      const violations = scanFixtureViolations(content, {
        allowedEmails: ALLOWED_CORPORATE_EMAILS[file] ?? [],
      });
      expect(violations).toEqual([]);
    });
  }
});
