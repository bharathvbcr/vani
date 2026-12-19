import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  DIAG_BUNDLE_KIND,
  DIAG_BUNDLE_V,
  type DiagnosticBundle,
  MAX_DIAG_TOTAL_HTML_BYTES,
  screenDiagnosticBundle,
} from "../src/diagbundle";
import { computeDomFingerprint, sanitizeHtml, scanFixtureViolations, sha256Hex } from "../src/htmlsanitize";
import { IDENT_OVERFLOW, bankIdentifyingWords } from "../src/privacy";
import { emptyBank } from "../src/types";
import { type FixtureManifest, runCli } from "../scripts/sanitize-fixture";

const SAMPLE_WORKDAY_CAPTURE = `<!doctype html>
<html lang="en">
<head><title>Acme Corp - Staff Engineer - Workday</title></head>
<body>
  <form id="wd-form" action="https://wd5.myworkdayjobs.com/apply" method="post">
    <input id="wd-first" name="legalNameSection_firstName" type="text" value="Ada">
    <input id="wd-last" name="legalNameSection_lastName" type="text" value="Lovelace">
    <textarea id="wd-why" name="whyAcme">Ada Lovelace built analytical engines</textarea>
    <label id="wd-country-label" for="wd-country">Country</label>
    <button id="wd-country" type="button" data-automation-id="countryDropdown" aria-haspopup="listbox" aria-labelledby="wd-country-label">United States</button>
    <label id="wd-spons-label" for="wd-spons">Visa Sponsorship</label>
    <button id="wd-spons" type="button" data-automation-id="sponsorshipDropdown" aria-haspopup="listbox" aria-labelledby="wd-spons-label">Yes, I require sponsorship</button>
    <div role="radiogroup" aria-label="Veteran Status">
      <div role="radio" aria-checked="true">I am not a protected veteran</div>
      <div role="radio" aria-checked="false">Prefer not to answer</div>
    </div>
    <ul role="listbox" aria-label="Gender">
      <li role="option" aria-selected="true">Female</li>
      <li role="option" aria-selected="false">Decline to self-identify</li>
    </ul>
    <button type="button" aria-pressed="true">Yes</button>
    <label><input type="radio" name="workAuth" value="Yes" checked> Yes</label>
    <label><input type="checkbox" name="consent" value="agree" checked="checked"> I agree</label>
    <select name="degree">
      <option value="">Select...</option>
      <option value="MS" selected>Master's Degree</option>
    </select>
    <div data-uxi-widget-type="multiselect" id="wd-skills" data-wd="skills">
      <ul role="listbox" data-automation-id="selectedItemList"><li>Go</li><li>TypeScript</li></ul>
    </div>
    <div data-automation-id="file-upload-item">Ada_Lovelace_Resume_2026.pdf</div>
    <div contenteditable="true" id="wd-notes">Personal cover note</div>
    <input id="wd-resume" data-automation-id="file-upload-input-ref" name="resume" type="file">
  </form>
</body>
</html>`;

function makeCleanBundle(html = "<!doctype html><html><body><form><label for=\"q1\">Primary language</label><input id=\"q1\" name=\"primary_language\" type=\"text\" value=\"\"></form></body></html>"): DiagnosticBundle {
  return {
    v: DIAG_BUNDLE_V,
    kind: DIAG_BUNDLE_KIND,
    capturedAt: "2026-12-19T12:00:00.000Z",
    meta: {
      version: "0.9.0",
      build: "20261219-abcdef0",
      userAgent: "Mozilla/5.0 Test",
      topHost: "wd5.myworkdayjobs.com",
      portal: "workday",
      frameCount: 1,
      truncated: false,
    },
    domFingerprint: computeDomFingerprint(html),
    frames: [
      {
        frameId: 0,
        host: "wd5.myworkdayjobs.com",
        portal: "workday",
        domFingerprint: computeDomFingerprint(html),
        html,
        htmlTruncated: false,
        nodeCount: 12,
        fields: [
          {
            kind: "text",
            widget: "native",
            cls: "standard",
            label: "Primary language",
            name: "primary_language",
            automationId: "",
            autocomplete: "",
            required: false,
            options: 0,
            hasValue: false,
          },
        ],
        fieldsDropped: 0,
      },
    ],
    trace: {
      v: 1,
      trigger: "fill",
      exit: "done",
      portal: "workday",
      scan: { fields: 1, capped: false, nodesCapped: false, unread: 0 },
      filled: 0,
      rowsDropped: 0,
      rows: [
        {
          reason: "no_match",
          kind: "text",
          widget: "native",
          cls: "standard",
          label: "Primary language",
          name: "primary_language",
          automationId: "",
          autocomplete: "",
          required: false,
          options: 0,
        },
      ],
    },
  };
}

describe("htmlsanitize shared module", () => {
  test("pure-JS sha256Hex matches node:crypto sha256 byte-for-byte", () => {
    for (const sample of ["", "hello world", "form|text|combobox|a|b|c|d|1\n".repeat(40), "unicode: \u00e9 \u2603 \u{1f600}"]) {
      const expected = createHash("sha256").update(sample).digest("hex");
      expect(sha256Hex(sample)).toBe(expected);
    }
  });

  test("strips Workday dropdown button text, selection states, checked inputs, prefilled values, selected chips, and file previews", () => {
    const bank = emptyBank();
    bank.answers["first name"] = {
      key: "first name",
      labels: ["First Name"],
      kind: "text",
      value: ["Ada"],
      sensitivity: "standard",
      signatures: [],
      uses: 1,
      fills: 0,
      updatedAt: "2026-12-19T00:00:00Z",
      review: false,
    };
    const idents = bankIdentifyingWords(bank, { full_name: "Ada Lovelace", email: "ada.lovelace@private.test" });

    const res = sanitizeHtml(SAMPLE_WORKDAY_CAPTURE, {
      portal: "workday",
      host: "wd5.myworkdayjobs.com",
      capturedAt: "2026-12-19",
      identifyingWords: idents,
    });
    expect(res.violations).toEqual([]);
    expect(res.html).not.toContain("Ada");
    expect(res.html).not.toContain("Lovelace");
    expect(res.html).not.toContain("United States");
    expect(res.html).not.toContain("Yes, I require sponsorship");
    expect(res.html).not.toContain("aria-checked=\"true\"");
    expect(res.html).not.toContain("aria-selected=\"true\"");
    expect(res.html).not.toContain("aria-pressed=\"true\"");
    expect(res.html).not.toMatch(/<input\b[^>]*\schecked(?:\s|=|>)/i);
    expect(res.html).not.toMatch(/<option\b[^>]*\bselected\b/i);
    expect(res.html).not.toContain("Ada_Lovelace_Resume_2026.pdf");
    expect(res.html).not.toContain("Personal cover note");
    expect(res.html).toContain(">Select One</button>");
    expect(res.html).toContain('data-automation-id="selectedItemList"></ul>');
  });

  test("scanFixtureViolations flags retained selection states, choice-echoing listbox buttons, and bank/Jarvis identifying words", () => {
    const dirtySelection = `<form>
      <button aria-haspopup="listbox">United States</button>
      <div role="radio" aria-checked="true">Yes</div>
      <li role="option" aria-selected="true">Female</li>
      <input type="radio" name="x" value="y" checked>
      <select name="s"><option value="1" selected>One</option></select>
    </form>`;
    const v = scanFixtureViolations(dirtySelection);
    expect(v.some(x => x.detail.includes("dropdown button"))).toBe(true);
    expect(v.some(x => x.detail.includes("aria-checked"))).toBe(true);
    expect(v.some(x => x.detail.includes("aria-selected"))).toBe(true);
    expect(v.some(x => x.detail.includes("checked radio"))).toBe(true);
    expect(v.some(x => x.detail.includes("selected <option>"))).toBe(true);

    const bank = emptyBank();
    bank.answers["full name"] = {
      key: "full name",
      labels: ["Full Name"],
      kind: "text",
      value: ["Grace Hopper"],
      sensitivity: "standard",
      signatures: [],
      uses: 1,
      fills: 0,
      updatedAt: "2026-12-19T00:00:00Z",
      review: false,
    };
    const idents = bankIdentifyingWords(bank, { full_name: "Ada Lovelace" });
    expect(scanFixtureViolations("<p>Welcome back, Hopper!</p>", { identifyingWords: idents }).some(x => x.kind === "pii")).toBe(true);
    expect(scanFixtureViolations("<p>Welcome back, Lovelace!</p>", { identifyingWords: idents }).some(x => x.kind === "pii")).toBe(true);
    expect(scanFixtureViolations("<p>Plain form</p>", { identifyingWords: [IDENT_OVERFLOW] }).some(x => x.kind === "pii")).toBe(true);
  });
});

describe("screenDiagnosticBundle background screener", () => {
  test("accepts a clean bundle with no leaks", () => {
    const bundle = makeCleanBundle();
    expect(screenDiagnosticBundle(bundle, ["ada", "lovelace"])).toEqual({ ok: true, reasons: [] });
  });

  test("fails closed on IDENT_OVERFLOW", () => {
    const bundle = makeCleanBundle();
    const res = screenDiagnosticBundle(bundle, [IDENT_OVERFLOW]);
    expect(res.ok).toBe(false);
    expect(res.reasons).toContain("ident_overflow");
  });

  test("blocks bank or Jarvis identifying words in HTML, field inventory, or fill trace", () => {
    const inHtml = makeCleanBundle("<form><p>Hello Lovelace</p></form>");
    expect(screenDiagnosticBundle(inHtml, ["lovelace"]).ok).toBe(false);

    const inField = makeCleanBundle();
    inField.frames[0]!.fields[0]!.label = "Question for Lovelace";
    expect(screenDiagnosticBundle(inField, ["lovelace"]).ok).toBe(false);

    const inTrace = makeCleanBundle();
    inTrace.trace!.rows[0]!.label = "Question for Hopper";
    expect(screenDiagnosticBundle(inTrace, ["hopper"]).ok).toBe(false);
  });

  test("blocks secrets, PII, active markup, retained selection states, withheld non-standard fields, and oversized HTML", () => {
    expect(screenDiagnosticBundle(makeCleanBundle("<form><p>AKIAIOSFODNN7EXAMPLE</p></form>"), []).ok).toBe(false);
    expect(screenDiagnosticBundle(makeCleanBundle("<form><p>candidate&#64;realcorp.io</p></form>"), []).ok).toBe(false);
    expect(screenDiagnosticBundle(makeCleanBundle("<form><p>123-45-6789</p></form>"), []).ok).toBe(false);
    expect(screenDiagnosticBundle(makeCleanBundle("<form><script>alert(1)</script></form>"), []).ok).toBe(false);
    expect(screenDiagnosticBundle(makeCleanBundle('<form><div role="radio" aria-checked="true">Yes</div></form>'), []).ok).toBe(false);

    const nonStd = makeCleanBundle();
    nonStd.frames[0]!.fields[0]!.cls = "self_id";
    nonStd.frames[0]!.fields[0]!.label = "Gender";
    expect(screenDiagnosticBundle(nonStd, []).ok).toBe(false);

    const huge = makeCleanBundle(`<form>${"a".repeat(MAX_DIAG_TOTAL_HTML_BYTES + 100)}</form>`);
    expect(screenDiagnosticBundle(huge, []).ok).toBe(false);
  });
});

describe("sanitize-fixture CLI --from-bundle import", () => {
  test("imports a valid diagnostic bundle, annotates widgets, writes fixture HTML, and updates manifest.json", async () => {
    const dir = await mkdtemp(join(tmpdir(), "vani-diag-import-"));
    try {
      const sanitized = sanitizeHtml(SAMPLE_WORKDAY_CAPTURE, { rejectViolations: false });
      expect(sanitized.violations).toEqual([]);
      const bundle = makeCleanBundle(sanitized.html);
      const bundlePath = join(dir, "vani-diag-workday-2026-12-19.json");
      const outPath = join(dir, "workday-imported-2026-12.html");
      const manifestPath = join(dir, "manifest.json");
      await writeFile(bundlePath, JSON.stringify(bundle, null, 2), "utf8");

      const checkCode = await runCli(["--from-bundle", bundlePath, "--check"]);
      expect(checkCode).toBe(0);

      const code = await runCli([
        "--from-bundle", bundlePath,
        "--out", outPath,
        "--manifest", manifestPath,
      ]);
      expect(code).toBe(0);

      const written = await readFile(outPath, "utf8");
      expect(scanFixtureViolations(written)).toEqual([]);
      expect(written).toContain("data-eval-widget=");
      expect(written).toContain('"kind":"listbox"');
      expect(written).toContain('"kind":"radiogroup"');
      expect(written).toContain('"kind":"prompt"');
      expect(written).toContain('"kind":"dropzone"');

      const manifest = JSON.parse(await readFile(manifestPath, "utf8")) as FixtureManifest;
      expect(manifest.fixtures.length).toBe(1);
      expect(manifest.fixtures[0]).toMatchObject({
        portal: "workday",
        file: "workday-imported-2026-12.html",
        host: "wd5.myworkdayjobs.com",
        capturedAt: "2026-12-19",
        sanitizedBy: "extension/scripts/sanitize-fixture.ts",
      });
      expect(manifest.fixtures[0]!.domFingerprint).toBe(computeDomFingerprint(written));
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });

  test("rejects dirty bundles in --from-bundle mode without writing output", async () => {
    const dir = await mkdtemp(join(tmpdir(), "vani-diag-dirty-"));
    try {
      const dirty = makeCleanBundle("<form><p>Contact candidate@private.org</p></form>");
      const bundlePath = join(dir, "dirty-bundle.json");
      const outPath = join(dir, "should-not-exist.html");
      await writeFile(bundlePath, JSON.stringify(dirty, null, 2), "utf8");

      expect(await runCli(["--from-bundle", bundlePath, "--check"])).toBe(1);
      await expect(runCli(["--from-bundle", bundlePath, "--out", outPath])).rejects.toThrow(/screening/i);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });
});
