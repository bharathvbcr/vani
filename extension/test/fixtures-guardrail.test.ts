// Guardrail test: scans every committed fixture in extension/test/fixtures/ (HTML forms,
// .labels.json ground truth, synthetic persona banks, and replay files) for forbidden
// <script> tags, inline event handlers, remote asset URLs, CSRF/secret tokens, and
// non-synthetic PII patterns, and verifies fixture manifest coverage across all ten ATS portals.
import { describe, expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { type FixtureManifest, scanFixtureViolations } from "../scripts/sanitize-fixture";
import { ageOf } from "../src/match";
import type { Answer, FieldInfo } from "../src/types";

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
}

describe("extension/test/fixtures/ guardrail", () => {
  const htmlFiles = readdirSync(FIXTURES_DIR)
    .filter(f => f.endsWith(".html"))
    .sort();
  const evalJsonFiles = readdirSync(FIXTURES_DIR)
    .filter(f => f.endsWith(".labels.json") || f.startsWith("eval-") && f.endsWith(".json"))
    .sort();

  test("fixtures directory contains sanitized HTML fixtures and .labels.json for all twelve target ATS portals", () => {
    expect(htmlFiles.length).toBeGreaterThanOrEqual(24);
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
    for (const entry of manifest.fixtures) {
      expect(existsSync(join(FIXTURES_DIR, entry.file))).toBe(true);
      const labelsFile = entry.file.replace(/\.html$/i, ".labels.json");
      expect(existsSync(join(FIXTURES_DIR, labelsFile))).toBe(true);
      const labels = JSON.parse(readFileSync(join(FIXTURES_DIR, labelsFile), "utf8")) as { portal: string; fields: LabelEntry[] };
      expect(labels.portal).toBe(entry.portal);

      // Every portal must cover every evaluation slice uniformly so aggregate metrics cannot mask portal-level blind spots.
      const fillable = labels.fields.filter(f => !f.abstain);
      const deterministicCount = fillable.filter(f => f.expected_stage === "deterministic").length;
      const embeddingCount = fillable.filter(f => f.expected_stage === "embedding").length;
      const reworkCount = fillable.filter(f => f.expected_stage === "rework").length;
      const heldOutCount = fillable.filter(f => f.held_out === true).length;
      const legalCount = labels.fields.filter(f => f.category === "legal").length;
      const fileUploadCount = labels.fields.filter(f => f.category === "file_upload").length;
      expect(deterministicCount, `${entry.portal}: missing deterministic label`).toBeGreaterThan(0);
      expect(embeddingCount, `${entry.portal}: missing embedding label`).toBeGreaterThan(0);
      expect(reworkCount, `${entry.portal}: missing rework label`).toBeGreaterThan(0);
      expect(heldOutCount, `${entry.portal}: missing held_out label`).toBeGreaterThan(0);
      expect(legalCount, `${entry.portal}: missing legal label`).toBeGreaterThan(0);
      expect(fileUploadCount, `${entry.portal}: missing file_upload label`).toBeGreaterThan(0);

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
    expect(existsSync(join(FIXTURES_DIR, "eval-persona-bank.json"))).toBe(true);
    expect(existsSync(join(FIXTURES_DIR, "eval-similar-replay.json"))).toBe(true);
    expect(existsSync(join(FIXTURES_DIR, "eval-rework-replay.json"))).toBe(true);
  });

  // The replay answers /autofill with 404 for a portal it does not know, and the scorer then stops at that portal.
  test("every manifest portal has a rework reply that names each of its steps", () => {
    const manifest = JSON.parse(readFileSync(join(FIXTURES_DIR, "manifest.json"), "utf8")) as FixtureManifest;
    const replay = JSON.parse(readFileSync(join(FIXTURES_DIR, "eval-rework-replay.json"), "utf8")) as {
      portals: Record<string, { fields: { id: string }[] }>;
    };
    expect(manifest.fixtures.map(f => f.portal).filter(p => !replay.portals[p])).toEqual([]);
    for (const entry of manifest.fixtures) {
      const ids = replay.portals[entry.portal]!.fields.map(f => f.id);
      expect(new Set(ids).size, `${entry.portal} answers a field twice`).toBe(ids.length);
      if ((entry.steps ?? []).length < 2) continue;
      for (const { step } of entry.steps!) {
        expect(ids.some(id => id.startsWith(`s${step}_`)), `${entry.portal} step ${step} has no reply`).toBe(true);
      }
    }
  });

  test("manifest registers sanitized sign-in, MFA, and CAPTCHA gate fixtures", () => {
    const manifest = JSON.parse(readFileSync(join(FIXTURES_DIR, "manifest.json"), "utf8")) as FixtureManifest;
    const gates = manifest.gates ?? [];
    const byKind = new Map(gates.map(g => [g.kind, g]));
    for (const kind of ["signin", "mfa", "captcha"] as const) {
      const gate = byKind.get(kind);
      expect(gate, `manifest.gates missing ${kind} fixture`).toBeDefined();
      const filePath = join(FIXTURES_DIR, gate!.file);
      expect(existsSync(filePath), `missing gate fixture file ${gate!.file}`).toBe(true);
      const html = readFileSync(filePath, "utf8");
      expect(scanFixtureViolations(html)).toEqual([]);
    }

    const signinHtml = readFileSync(join(FIXTURES_DIR, byKind.get("signin")!.file), "utf8");
    expect(signinHtml).toMatch(/autocomplete="username"/i);
    expect(signinHtml).toMatch(/type="password"/i);
    expect(signinHtml).toMatch(/autocomplete="current-password"/i);
    expect(signinHtml).toMatch(/<button\b[^>]*>Sign In<\/button>/i);

    const mfaHtml = readFileSync(join(FIXTURES_DIR, byKind.get("mfa")!.file), "utf8");
    expect(mfaHtml).toMatch(/autocomplete="one-time-code"/i);

    const captchaHtml = readFileSync(join(FIXTURES_DIR, byKind.get("captcha")!.file), "utf8");
    expect(captchaHtml).toMatch(/class="[^"]*\b(?:g-recaptcha|cf-turnstile)\b[^"]*"/i);
    expect(captchaHtml).not.toMatch(/<script\b/i);
    expect(captchaHtml).not.toMatch(/<iframe\b/i);
    expect(captchaHtml).not.toMatch(/g-recaptcha-response|cf-turnstile-response/i);
  });

  test("multi-step transition portals preserve non-submit Step 1 progression labels and data-eval-next-step", () => {
    const manifest = JSON.parse(readFileSync(join(FIXTURES_DIR, "manifest.json"), "utf8")) as FixtureManifest;
    const byPortal = new Map(manifest.fixtures.map(f => [f.portal, f]));
    for (const portal of ["workday", "indeed", "linkedin", "taleo"] as const) {
      const entry = byPortal.get(portal);
      expect(entry, `missing ${portal} in manifest`).toBeDefined();
      const step1Html = readFileSync(join(FIXTURES_DIR, entry!.file), "utf8");
      const btnMatch = /<button\b([^>]*\bdata-eval-next-step="2"[^>]*)>([^<]+)<\/button>/i.exec(step1Html);
      expect(btnMatch, `${portal} Step 1 missing data-eval-next-step="2" button`).not.toBeNull();
      const label = btnMatch![2]!.trim();
      expect(label.length).toBeGreaterThan(0);
      expect(label.toLowerCase()).not.toBe("submit");
    }

    const workdayStep2 = readFileSync(join(FIXTURES_DIR, "workday-acme-2026-12-step2.html"), "utf8");
    expect(workdayStep2).toMatch(/<button\b[^>]*data-automation-id="bottom-navigation-next-button"[^>]*>Submit<\/button>/i);
    expect(workdayStep2).not.toMatch(/data-eval-next-step=/i);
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

// Fill refuses a saved date that has gone by for a question that wants today's or a later date (match.ts ageOf). A
// fixture date close to the real calendar is a time bomb: once the day passes, every portal's eval loses the field and
// the gate fails. Every dated eval answer must stay current for at least a year from the day the tests run.
describe("eval persona dates do not expire with the calendar", () => {
  test("no dated answer reads as past within a year", () => {
    const bank = JSON.parse(readFileSync(join(FIXTURES_DIR, "eval-persona-bank.json"), "utf8")) as {
      extra_answers: Array<{ key: string; labels: string[]; kind: FieldInfo["kind"]; value: string[] }>;
    };
    const yearAhead = Date.now() + 366 * 86_400_000;
    const dated = bank.extra_answers.filter(a => a.kind === "date");
    expect(dated.length).toBeGreaterThan(0);
    for (const a of dated) {
      const answer: Answer = {
        key: a.key, labels: a.labels, kind: a.kind, value: a.value, sensitivity: "standard", signatures: [],
        uses: 1, fills: 0, updatedAt: "2026-12-12T12:00:00.000Z", review: false,
      };
      for (const label of a.labels) {
        const field: FieldInfo = { kind: "date", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value: [] };
        expect({ label, age: ageOf(field, "", undefined, answer, a.value, yearAhead) }).not.toEqual({ label, age: "past" });
      }
    }
  });
});
