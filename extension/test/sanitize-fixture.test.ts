import { describe, expect, test } from "bun:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  ALL_ATS_PORTALS,
  computeDomFingerprint,
  runCli,
  sanitizeHtml,
  scanFixtureViolations,
  updateFixtureManifest,
} from "../scripts/sanitize-fixture";

describe("sanitize-fixture", () => {
  test("strips <script>, <noscript>, inline event handlers, and javascript: URIs", () => {
    const raw = `<!doctype html>
      <html>
        <head>
          <script src="https://cdn.example.com/app.js"></script>
          <script>window.leak = 1;</script>
          <NOSCRIPT><img src="https://track.example.com/px.gif"></NOSCRIPT>
        </head>
        <body ONLOAD="evil()">
          <form action="javascript:alert(1)">
            <a href="JAVASCRIPT:void(0)" onclick="steal()">Link</a>
            <label for="fn">First Name</label>
            <input id="fn" name="first_name" onfocus="track()">
          </form>
        </body>
      </html>`;
    const res = sanitizeHtml(raw, { portal: "lever", host: "jobs.lever.co", capturedAt: "2026-12-11" });
    expect(res.violations).toEqual([]);
    expect(res.stats.scriptsRemoved).toBeGreaterThanOrEqual(3);
    expect(res.stats.eventHandlersRemoved).toBeGreaterThanOrEqual(3);
    expect(res.html).not.toMatch(/<script\b/i);
    expect(res.html).not.toMatch(/<noscript\b/i);
    expect(res.html).not.toMatch(/\bon(?:load|click|focus)\s*=/i);
    expect(res.html).not.toMatch(/javascript:/i);
    expect(res.html).toContain('action="#"');
    expect(res.html).toContain('href="#"');
  });

  test("strips remote asset URLs from links, images, forms, iframes, and CSS", () => {
    const raw = `<!doctype html>
      <html>
        <head>
          <base href="https://jobs.lever.co/">
          <link rel="stylesheet" href="https://cdn.lever.co/main.css">
          <link rel="icon" href="//cdn.lever.co/favicon.ico">
          <style>
            @import url("https://fonts.example.com/inter.css");
            .hero { background-image: url("https://cdn.lever.co/bg.png"); }
          </style>
        </head>
        <body>
          <img src="https://cdn.lever.co/logo.png" srcset="https://cdn.lever.co/logo@2x.png 2x" alt="Logo">
          <iframe src="https://www.google.com/recaptcha/api2/anchor"></iframe>
          <form action="https://jobs.lever.co/acme/apply" method="post">
            <a href="https://acme.example.com/privacy">Privacy</a>
            <label for="em">Email</label>
            <input id="em" type="email" name="email">
          </form>
        </body>
      </html>`;
    const res = sanitizeHtml(raw, { portal: "lever", host: "jobs.lever.co", capturedAt: "2026-12-11" });
    expect(res.violations).toEqual([]);
    expect(res.stats.remoteUrlsStripped).toBeGreaterThanOrEqual(6);
    expect(res.html).not.toContain("https://");
    expect(res.html).not.toContain("//cdn.lever.co");
    expect(res.html).not.toContain("<iframe");
    expect(res.html).toContain('action="#"');
    expect(res.html).toContain('href="#"');
  });

  test("strips CSRF tokens, captcha fields, and prefilled user values while preserving choice values", () => {
    const raw = `<!doctype html>
      <html>
        <head><meta name="csrf-token" content="secret-csrf-123"></head>
        <body>
          <form action="#">
            <input type="hidden" name="authenticity_token" value="tok-abc">
            <input type="hidden" name="__RequestVerificationToken" value="tok-def">
            <textarea name="g-recaptcha-response">captcha-val</textarea>
            <label for="fn">First Name</label>
            <input id="fn" name="first_name" type="text" value="Jane">
            <label for="em">Email</label>
            <input id="em" name="email" type="email" value="jane@private.org">
            <label for="why">Why us?</label>
            <textarea id="why" name="why">Personal essay draft</textarea>
            <label><input type="radio" name="spons" value="Yes"> Yes</label>
            <label><input type="radio" name="spons" value="No"> No</label>
            <select name="country"><option value="US">United States</option></select>
          </form>
        </body>
      </html>`;
    const res = sanitizeHtml(raw, { portal: "ashby", host: "jobs.ashbyhq.com", capturedAt: "2026-12-11" });
    expect(res.violations).toEqual([]);
    expect(res.stats.csrfTokensRemoved).toBe(4);
    expect(res.stats.valuesCleared).toBe(3);
    expect(res.html).not.toContain("authenticity_token");
    expect(res.html).not.toContain("__RequestVerificationToken");
    expect(res.html).not.toContain("csrf-token");
    expect(res.html).not.toContain("Jane");
    expect(res.html).not.toContain("jane@private.org");
    expect(res.html).not.toContain("Personal essay draft");
    expect(res.html).toContain('value="Yes"');
    expect(res.html).toContain('value="No"');
    expect(res.html).toContain('value="US"');
  });

  test("rejects residual PII (SSN, email, phone) and secrets (JWT, API keys) in page text", () => {
    expect(() => sanitizeHtml("<form><p>SSN: 123-45-6789</p></form>")).toThrow(/pii/i);
    expect(() => sanitizeHtml("<form><p>Contact: candidate@realdomain.com</p></form>")).toThrow(/pii/i);
    expect(() => sanitizeHtml("<form><p>Call (415) 867-5309</p></form>")).toThrow(/pii/i);
    const fakeJwt = ["eyJhbGciOiJIUzI1NiJ9", "eyJzdWIiOiIxMjM0NTY3ODkwIn0", "abc123def456ghi789"].join(".");
    expect(() =>
      sanitizeHtml(`<form><p>Token: ${fakeJwt}</p></form>`),
    ).toThrow(/secret/i);
    expect(() => sanitizeHtml("<form><p>Key: AKIAIOSFODNN7EXAMPLE</p></form>")).toThrow(/secret/i);
    expect(() => sanitizeHtml("<form><p>Auth: Bearer abcdefghijklmnopqrstuvwxyz123456</p></form>")).toThrow(/secret/i);
  });

  test("scanFixtureViolations detects all forbidden categories", () => {
    const dirty = `<script>x()</script><img src="https://evil.example/a.png"><input type="hidden" name="csrf_token" value="1"><p>123-45-6789</p>`;
    const kinds = new Set(scanFixtureViolations(dirty).map(v => v.kind));
    expect(kinds.has("script")).toBe(true);
    expect(kinds.has("remote_url")).toBe(true);
    expect(kinds.has("csrf_token")).toBe(true);
    expect(kinds.has("pii")).toBe(true);
  });

  test("CLI sanitizes a saved HTML file, writes clean output, updates manifest, and rejects PII files", async () => {
    const dir = await mkdtemp(join(tmpdir(), "vani-sanitize-cli-"));
    try {
      const rawFile = join(dir, "raw.html");
      const outFile = join(dir, "lever-test.html");
      const manifestFile = join(dir, "manifest.json");

      await writeFile(
        rawFile,
        `<!doctype html><html><head><script>alert(1)</script></head><body><form action="https://jobs.lever.co/x"><input type="hidden" name="csrf_token" value="abc"><label for="fn">First Name</label><input id="fn" value="Alice"></form></body></html>`,
      );

      const rc = await runCli([
        "--input", rawFile,
        "--portal", "lever",
        "--out", outFile,
        "--host", "jobs.lever.co",
        "--captured-at", "2026-12-11",
        "--manifest", manifestFile,
      ]);
      expect(rc).toBe(0);

      const written = await readFile(outFile, "utf8");
      expect(scanFixtureViolations(written)).toEqual([]);
      expect(written).toContain('action="#"');
      expect(written).not.toContain("Alice");

      const manifest = JSON.parse(await readFile(manifestFile, "utf8")) as { fixtures: Array<{ portal: string; file: string; host: string }> };
      expect(manifest.fixtures).toHaveLength(1);
      expect(manifest.fixtures[0]!.portal).toBe("lever");
      expect(manifest.fixtures[0]!.file).toBe("lever-test.html");
      expect(manifest.fixtures[0]!.host).toBe("jobs.lever.co");

      // --check passes on the sanitized file
      expect(await runCli(["--check", outFile])).toBe(0);

      // PII in raw text causes CLI to reject
      const piiFile = join(dir, "pii.html");
      await writeFile(piiFile, `<form><p>Applicant email: personal@domain.org</p></form>`);
      await expect(
        runCli(["--input", piiFile, "--portal", "lever", "--out", join(dir, "should-not-exist.html"), "--manifest", manifestFile]),
      ).rejects.toThrow(/pii/i);

      // --allow-email allows an explicitly allowlisted corporate email in both --check and sanitization
      const legalOut = join(dir, "legal-test.html");
      expect(
        await runCli([
          "--input", piiFile,
          "--portal", "lever",
          "--out", legalOut,
          "--manifest", manifestFile,
          "--allow-email", "personal@domain.org",
        ]),
      ).toBe(0);
      expect(await runCli(["--check", legalOut, "--allow-email", "personal@domain.org"])).toBe(0);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });

  test("strips and flags iframe srcdoc, entity-encoded script URIs, unquoted remote URLs, and sensitive comments", () => {
    // 1. iframe srcdoc
    const withSrcdoc = `<div><iframe srcdoc="<script>alert(1)</script>"></iframe><form><input id="a"></form></div>`;
    expect(scanFixtureViolations(withSrcdoc).some(v => v.kind === "script" && /srcdoc/i.test(v.detail))).toBe(true);
    const cleanedSrcdoc = sanitizeHtml(withSrcdoc);
    expect(cleanedSrcdoc.html).not.toContain("srcdoc");
    expect(cleanedSrcdoc.violations).toEqual([]);

    // 2. Entity-encoded javascript: URI
    const encodedJs = `<a href="java&#x73;cript:alert(1)">Click</a><a href="&#106;avascript&colon;alert(2)">Click2</a>`;
    expect(scanFixtureViolations(encodedJs).some(v => v.kind === "script")).toBe(true);
    const cleanedJs = sanitizeHtml(encodedJs);
    expect(cleanedJs.html).not.toContain("&#x73;");
    expect(cleanedJs.html).not.toContain("&#106;");
    expect(cleanedJs.violations).toEqual([]);

    // 3. Unquoted remote URLs
    const unquoted = `<form action=https://evil.example/post><a href=https://evil.example/x>x</a><img src=https://evil.example/a.png></form>`;
    const unquotedViolations = scanFixtureViolations(unquoted).filter(v => v.kind === "remote_url");
    expect(unquotedViolations.length).toBeGreaterThanOrEqual(3);
    const cleanedUnquoted = sanitizeHtml(unquoted);
    expect(cleanedUnquoted.html).not.toContain("evil.example");
    expect(cleanedUnquoted.violations).toEqual([]);

    // 4. Sensitive HTML comments
    const commentPii = `<!-- applicant SSN 123-45-6789 --><form><input id="x"></form>`;
    expect(scanFixtureViolations(commentPii).some(v => v.kind === "pii")).toBe(true);
    const cleanedComment = sanitizeHtml(commentPii);
    expect(cleanedComment.html).not.toContain("123-45-6789");
    expect(cleanedComment.violations).toEqual([]);
  });

  test("updateFixtureManifest preserves all entries under concurrent updates", async () => {
    const dir = await mkdtemp(join(tmpdir(), "vani-manifest-lock-"));
    try {
      const manifestFile = join(dir, "manifest.json");
      await Promise.all([
        updateFixtureManifest(manifestFile, { portal: "lever", file: "lever-1.html", host: "jobs.lever.co", capturedAt: "2026-12-11", sanitizedBy: "cli" }),
        updateFixtureManifest(manifestFile, { portal: "ashby", file: "ashby-1.html", host: "jobs.ashbyhq.com", capturedAt: "2026-12-11", sanitizedBy: "cli" }),
        updateFixtureManifest(manifestFile, { portal: "icims", file: "icims-1.html", host: "careers.icims.com", capturedAt: "2026-12-11", sanitizedBy: "cli" }),
      ]);
      const manifest = JSON.parse(await readFile(manifestFile, "utf8")) as { fixtures: Array<{ portal: string; file: string }> };
      expect(manifest.fixtures.map(f => f.portal)).toEqual(["ashby", "icims", "lever"]);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });

  test("recapturing a multi-step fixture keeps its step definitions unless new ones are given", async () => {
    const dir = await mkdtemp(join(tmpdir(), "vani-manifest-steps-"));
    try {
      const manifestFile = join(dir, "manifest.json");
      const steps = [
        { step: 1, name: "Profile", file: "icims-1.html" },
        { step: 2, name: "Questions", file: "icims-1-step2.html" },
      ];
      const base = { portal: "icims", file: "icims-1.html", host: "careers.icims.com", sanitizedBy: "cli" };
      await updateFixtureManifest(manifestFile, { ...base, capturedAt: "2026-12-11", steps });
      // The CLI's recapture carries no steps: the existing ones stay.
      const kept = await updateFixtureManifest(manifestFile, { ...base, capturedAt: "2026-12-14", domFingerprint: "abc" });
      expect(kept.fixtures).toHaveLength(1);
      expect(kept.fixtures[0]!.capturedAt).toBe("2026-12-14");
      expect(kept.fixtures[0]!.domFingerprint).toBe("abc");
      expect(kept.fixtures[0]!.steps).toEqual(steps);
      // Steps given explicitly replace them.
      const replaced = await updateFixtureManifest(manifestFile, { ...base, capturedAt: "2026-12-15", steps: [steps[0]!] });
      expect(replaced.fixtures[0]!.steps).toEqual([steps[0]!]);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });
});

describe("sanitize-fixture attribute-name boundaries", () => {
  test("a data-value attribute before value neither hides nor absorbs the real prefilled value", () => {
    const emptyFirst = `<form><input type="text" name="full_name" data-value="" value="Jane Candidate"></form>`;
    expect(scanFixtureViolations(emptyFirst).some(v => v.kind === "pii")).toBe(true);
    const a = sanitizeHtml(emptyFirst, { rejectViolations: false });
    expect(a.html).not.toContain("Jane Candidate");
    expect(a.html).toContain('data-value=""');
    expect(a.violations).toEqual([]);

    const fullFirst = `<form><input type="text" name="full_name" data-value="opt-1" value="Jane Candidate"></form>`;
    const b = sanitizeHtml(fullFirst, { rejectViolations: false });
    expect(b.html).not.toContain("Jane Candidate");
    expect(b.html).toContain('data-value="opt-1"');
    expect(b.violations).toEqual([]);
  });

  test("choice inputs keep their value even next to data-value", () => {
    const raw = `<form><input type="radio" name="relocate" data-value="r" value="yes"><input type="checkbox" name="agree" aria-value="1" value="on"></form>`;
    const res = sanitizeHtml(raw);
    expect(res.html).toContain('value="yes"');
    expect(res.html).toContain('value="on"');
    expect(res.stats.valuesCleared).toBe(0);
  });

  test("attribute text inside another attribute's quoted value is not read as an attribute", () => {
    // A title that mentions type=radio must not grant the choice-input exemption to a text input.
    const fakeType = `<form><input title="pick type=radio" name="full_name" value="Jane Candidate"></form>`;
    expect(scanFixtureViolations(fakeType).some(v => v.kind === "pii")).toBe(true);
    const a = sanitizeHtml(fakeType, { rejectViolations: false });
    expect(a.html).not.toContain("Jane Candidate");
    expect(a.html).toContain('title="pick type=radio"');
    expect(a.stats.valuesCleared).toBe(1);
    expect(a.violations).toEqual([]);

    // A title that mentions value=... must neither hide the real value nor be the one rewritten.
    const fakeValue = `<form><input type="text" title="value=x" name="full_name" value="Jane Candidate"></form>`;
    expect(scanFixtureViolations(fakeValue).some(v => v.kind === "pii")).toBe(true);
    const b = sanitizeHtml(fakeValue, { rejectViolations: false });
    expect(b.html).not.toContain("Jane Candidate");
    expect(b.html).toContain('title="value=x"');
    expect(b.violations).toEqual([]);

    // Single-quoted lookalikes too, and a real radio whose title mentions type=text keeps its value.
    const singleQuoted = `<form><input title='type=checkbox' name='email' value='jane@private.invalid'></form>`;
    const c = sanitizeHtml(singleQuoted, { rejectViolations: false });
    expect(c.html).not.toContain("jane@private.invalid");
    expect(c.violations).toEqual([]);
    const realRadio = `<form><input title="type=text" type="radio" name="relocate" value="yes"></form>`;
    const d = sanitizeHtml(realRadio);
    expect(d.html).toContain('value="yes"');
    expect(d.stats.valuesCleared).toBe(0);
  });

  test("the CLI does not write a personal value hidden behind a quoted type=radio lookalike", async () => {
    const dir = await mkdtemp(join(tmpdir(), "vani-attr-quoted-"));
    try {
      const input = join(dir, "raw.html");
      const out = join(dir, "out.html");
      await writeFile(input, `<form><input title="type=radio" name="full_name" value="Jane Candidate"></form>`, "utf8");
      const rc = await runCli(["--input", input, "--portal", "lever", "--out", out, "--manifest", join(dir, "manifest.json"), "--captured-at", "2026-12-11"]);
      expect(rc).toBe(0);
      const written = await readFile(out, "utf8");
      expect(written).not.toContain("Jane Candidate");
      expect(await runCli(["--check", out])).toBe(0);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });
});

describe("sanitize-fixture entity-encoded personal data", () => {
  test("an entity-encoded email, phone or SSN is reported like the literal one", () => {
    for (const encoded of [
      "<p>Contact candidate&#64;private.invalid</p>",
      "<p>Contact candidate&#x40;private.invalid</p>",
      "<p>Contact candidate&commat;private.invalid</p>",
      "<p>SSN 123&#45;45&#45;6789</p>",
      "<p>Call 312&#45;555&#45;7788</p>",
    ]) {
      expect(scanFixtureViolations(encoded).some(v => v.kind === "pii")).toBe(true);
      expect(() => sanitizeHtml(encoded)).toThrow(/pii/);
    }
  });

  test("allowlisted encoded email passes and escaped markup stays inert text", () => {
    expect(scanFixtureViolations("<p>legal&#64;acme.example</p>", { allowedEmails: ["legal@acme.example"] })).toEqual([]);
    expect(scanFixtureViolations("<p>Use &lt;script&gt; tags carefully</p>")).toEqual([]);
  });
});

describe("sanitize-fixture SPA state, cookies, and structural fingerprint", () => {
  test("ALL_ATS_PORTALS covers all 14 supported portals", () => {
    expect(ALL_ATS_PORTALS).toHaveLength(14);
    for (const portal of [
      "greenhouse", "workday", "lever", "ashby", "smartrecruiters", "bamboohr",
      "workable", "jobvite", "icims", "successfactors", "taleo", "rippling",
      "linkedin", "indeed",
    ]) {
      expect((ALL_ATS_PORTALS as readonly string[]).includes(portal)).toBe(true);
    }
  });

  test("strips vendor JSON state blocks, serialized profile attributes, viewstate inputs, and session cookies", () => {
    const raw = `<!doctype html>
      <html>
        <head>
          <meta name="session-id" content="abc123session">
          <meta property="og:url" content="https://jobs.example.com/123">
        </head>
        <body>
          <div id="__INITIAL_STATE__">{"user":{"email":"jane@private.org"}}</div>
          <template data-apollo-state="1">{"Candidate:1":{"phone":"415-555-9999"}}</template>
          <div data-react-props='{"candidate":"Jane"}' data-user='{"id":42}' data-session="sess_abc123456">
            <form action="#">
              <input type="hidden" name="__VIEWSTATE" value="dGVzdA==">
              <input type="hidden" name="payload" value='{"user":"Jane"}'>
              <a href="mailto:recruiting@example.com">Email us</a>
              <a href="tel:+14155551234">Call us</a>
              <p>Cookie: JSESSIONID=ABC123DEF456GHI789</p>
              <label for="fn">First Name</label>
              <input id="fn" name="first_name" type="text" required>
            </form>
          </div>
        </body>
      </html>`;
    const res = sanitizeHtml(raw, { portal: "workable", host: "apply.workable.com", capturedAt: "2026-12-13" });
    expect(res.violations).toEqual([]);
    expect(res.stats.stateBlocksRemoved).toBeGreaterThanOrEqual(4);
    expect(res.html).not.toContain("__INITIAL_STATE__");
    expect(res.html).not.toContain("data-react-props");
    expect(res.html).not.toContain("data-user");
    expect(res.html).not.toContain("__VIEWSTATE");
    expect(res.html).not.toContain("JSESSIONID=");
    expect(res.html).not.toContain("mailto:");
    expect(res.html).not.toContain("tel:");
  });

  test("scanFixtureViolations flags residual session cookies and serialized user state attributes", () => {
    const dirtyCookie = `<form><p>li_at=AQEDAR1234567890abcdef</p></form>`;
    expect(scanFixtureViolations(dirtyCookie).some(v => v.kind === "secret")).toBe(true);

    const dirtyState = `<div data-candidate='{"name":"Jane"}'><form><input id="a"></form></div>`;
    expect(scanFixtureViolations(dirtyState).some(v => v.kind === "embedded_state")).toBe(true);
  });

  test("computeDomFingerprint is stable across prose/whitespace changes and sensitive to control changes", () => {
    const htmlA = `<!-- comment A --><form><label for="fn">First Name</label><input id="fn" name="first_name" type="text" required></form>`;
    const htmlB = `<!-- comment B -->  <form>  <p>Updated marketing copy</p> <label for="fn">Given Name</label><input id="fn" name="first_name" type="text" required>  </form>`;
    const htmlC = `<form><label for="fn">First Name</label><input id="fn" name="givenName" type="text" required></form>`;
    expect(computeDomFingerprint(htmlA)).toHaveLength(16);
    expect(computeDomFingerprint(htmlA)).toBe(computeDomFingerprint(htmlB));
    expect(computeDomFingerprint(htmlA)).not.toBe(computeDomFingerprint(htmlC));
  });
});

describe("sanitize-fixture prefilled user values", () => {
  test("clears input values, textarea content and selected options", () => {
    const raw = '<form><input name="x" value="Jane Doe"><input type="email" value="jane@corp.io"><input type="tel" value="415-555-0199"><select name="s"><option value="1" selected>Remote</option><option value="2" SELECTED="selected">c</option><option>b</option></select><textarea name="t">My phone 415-555-0199 jane@corp.io</textarea><input type="text" value=\'Jane\' name=y><input value=Jane name=z></form>';
    const res = sanitizeHtml(raw, { portal: "lever", host: "jobs.lever.co", capturedAt: "2026-12-13" });
    expect(res.violations).toEqual([]);
    expect(res.html).not.toMatch(/Jane|jane@|415-555/);
    expect(res.html).not.toMatch(/\bselected\b/i);
    expect(res.html).toContain("<option>b</option>");
    expect(res.stats.valuesCleared).toBeGreaterThanOrEqual(7);
  });

  test("a prefilled text value cannot survive a mixed-case or unquoted attribute form", () => {
    const res = sanitizeHtml('<input VALUE="Jane Doe" name=a><textarea>Jane Doe</textarea>', { portal: "lever", host: "jobs.lever.co", capturedAt: "2026-12-13" });
    expect(res.html).not.toContain("Jane");
  });
});

describe("sanitize-fixture chrome pruning, widget descriptors, and multi-step CLI", () => {
  test("pruneChrome removes unrelated header/nav/footer/aside chrome while preserving application forms", () => {
    const raw = `<!doctype html><html><body>
      <header><nav><a href="#">Careers</a><a href="#">About</a></nav></header>
      <aside class="sidebar-promo"><p>Join our newsletter!</p></aside>
      <main><form><label for="fn">First Name</label><input id="fn" name="first_name" type="text"></form></main>
      <footer><p>Copyright Acme</p></footer>
    </body></html>`;
    const res = sanitizeHtml(raw, { pruneChrome: true });
    expect(res.violations).toEqual([]);
    expect(res.stats.chromePruned).toBeGreaterThanOrEqual(3);
    expect(res.html).not.toContain("Join our newsletter!");
    expect(res.html).not.toContain("Copyright Acme");
    expect(res.html).toContain('id="fn"');
  });

  test("annotateWidgets emits declarative data-eval-widget descriptors without triggering violations", () => {
    const raw = `<!doctype html><html><body><form>
      <div class="select__control"><input id="loc" role="combobox" aria-autocomplete="list" name="location"></div>
      <div data-automation-id="file-upload-drop-zone"><input id="res" type="file" name="resume"></div>
    </form></body></html>`;
    const res = sanitizeHtml(raw, { annotateWidgets: true });
    expect(res.violations).toEqual([]);
    expect(res.stats.widgetsAnnotated).toBeGreaterThanOrEqual(2);
    expect(res.html).toContain('"kind":"combobox"');
    expect(res.html).toContain('"kind":"dropzone"');
  });

  test("CLI supports multi-step capture via --step, --step-name, and --base-file", async () => {
    const dir = await mkdtemp(join(tmpdir(), "vani-multistep-cli-"));
    try {
      const s1In = join(dir, "s1.html");
      const s2In = join(dir, "s2.html");
      const s1Out = join(dir, "linkedin-test.html");
      const s2Out = join(dir, "linkedin-test-step2.html");
      const manifestFile = join(dir, "manifest.json");
      await writeFile(s1In, `<form><label for="fn">First Name</label><input id="fn" name="first_name"></form>`);
      await writeFile(s2In, `<form><label for="q1">Work Authorization</label><select id="q1" name="auth"><option>Yes</option></select></form>`);

      expect(await runCli([
        "--input", s1In, "--portal", "linkedin", "--out", s1Out,
        "--host", "www.linkedin.com", "--captured-at", "2026-12-15",
        "--step", "1", "--step-name", "Contact Info", "--manifest", manifestFile,
      ])).toBe(0);

      expect(await runCli([
        "--input", s2In, "--portal", "linkedin", "--out", s2Out,
        "--host", "www.linkedin.com", "--captured-at", "2026-12-15",
        "--step", "2", "--step-name", "Screening Questions", "--base-file", "linkedin-test.html",
        "--manifest", manifestFile,
      ])).toBe(0);

      const manifest = JSON.parse(await readFile(manifestFile, "utf8")) as {
        fixtures: Array<{ portal: string; file: string; steps?: Array<{ step: number; name: string; file: string }> }>;
      };
      expect(manifest.fixtures).toHaveLength(1);
      expect(manifest.fixtures[0]!.file).toBe("linkedin-test.html");
      expect(manifest.fixtures[0]!.steps).toEqual([
        { step: 1, name: "Contact Info", file: "linkedin-test.html" },
        { step: 2, name: "Screening Questions", file: "linkedin-test-step2.html" },
      ]);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });
});

describe("sanitize-fixture review fixes (PR #687)", () => {
  test("pruneChrome reads a nested chrome element whole and keeps the controls in it", () => {
    const raw = `<form><aside><label for="name">Name</label><aside>Help</aside><input id="name" name="nm"></aside></form>`;
    const res = sanitizeHtml(raw, { pruneChrome: true });
    expect(res.html).toContain('<label for="name">Name</label>');
    expect(res.html).toContain('id="name"');
    expect(res.html.match(/<aside\b/g)?.length ?? 0).toBe(res.html.match(/<\/aside>/g)?.length ?? 0);
  });

  test("pruneChrome keeps chrome holding an ARIA control, a button or an editable region, and still prunes plain chrome", () => {
    const raw = `<form>
      <aside><div role="radiogroup" aria-label="Relocate"><div role="radio" aria-checked="false">Yes</div></div></aside>
      <nav><button type="button">Next</button></nav>
      <aside><div contenteditable="true">notes</div></aside>
      <footer><p>Copyright Acme</p></footer>
    </form>`;
    const res = sanitizeHtml(raw, { pruneChrome: true });
    expect(res.html).toContain('role="radiogroup"');
    expect(res.html).toContain(">Next</button>");
    expect(res.html).toContain('contenteditable="true"');
    expect(res.html).not.toContain("notes");
    expect(res.html).not.toContain("Copyright Acme");
    expect(res.stats.chromePruned).toBe(1);
  });

  test("an invalid --step is refused before the destination or manifest is written", async () => {
    const dir = await mkdtemp(join(tmpdir(), "vani-step-validate-"));
    try {
      const input = join(dir, "in.html");
      const out = join(dir, "out.html");
      const manifestFile = join(dir, "manifest.json");
      await writeFile(input, `<form><input id="fn" name="first_name"></form>`);
      await writeFile(out, "previous fixture");
      for (const bad of ["0", "2.5", "2junk", "-1", "9007199254740993"]) {
        await expect(runCli(["--input", input, "--portal", "lever", "--out", out, "--manifest", manifestFile, "--step", bad])).rejects.toThrow(/--step/);
        expect(await readFile(out, "utf8")).toBe("previous fixture");
        await expect(readFile(manifestFile, "utf8")).rejects.toThrow();
      }
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });

  test("a later step joins the --base-file fixture's steps, not another fixture of the same portal", async () => {
    const dir = await mkdtemp(join(tmpdir(), "vani-base-file-"));
    try {
      const manifestFile = join(dir, "manifest.json");
      const common = { portal: "linkedin", host: "www.linkedin.com", capturedAt: "2026-12-11", sanitizedBy: "cli" };
      await updateFixtureManifest(manifestFile, { ...common, file: "a.html", steps: [{ step: 1, name: "One", file: "a.html" }, { step: 2, name: "Two", file: "a-step2.html" }] });
      await updateFixtureManifest(manifestFile, { ...common, file: "b.html", steps: [{ step: 1, name: "One", file: "b.html" }] });
      const input = join(dir, "in.html");
      await writeFile(input, `<form><input id="q" name="q"></form>`);
      expect(await runCli(["--input", input, "--portal", "linkedin", "--out", join(dir, "b-step2.html"), "--host", "www.linkedin.com",
        "--captured-at", "2026-12-15", "--step", "2", "--step-name", "Two", "--base-file", "b.html", "--manifest", manifestFile])).toBe(0);
      const m = JSON.parse(await readFile(manifestFile, "utf8")) as { fixtures: Array<{ file: string; steps?: Array<{ step: number; file: string }> }> };
      expect(m.fixtures.find(f => f.file === "a.html")?.steps?.map(s => s.file)).toEqual(["a.html", "a-step2.html"]);
      expect(m.fixtures.find(f => f.file === "b.html")?.steps?.map(s => s.file)).toEqual(["b.html", "b-step2.html"]);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });

  test("two step captures for one fixture running together both stay recorded", async () => {
    const dir = await mkdtemp(join(tmpdir(), "vani-step-race-"));
    try {
      const manifestFile = join(dir, "manifest.json");
      const input = join(dir, "in.html");
      await writeFile(input, `<form><input id="q" name="q"></form>`);
      const cap = (step: number, out: string) => runCli(["--input", input, "--portal", "lever", "--out", join(dir, out), "--host", "jobs.lever.co",
        "--captured-at", "2026-12-15", "--step", String(step), "--base-file", "lever-x.html", "--manifest", manifestFile]);
      expect(await cap(1, "lever-x.html")).toBe(0);
      expect(await Promise.all([cap(2, "lever-x-step2.html"), cap(3, "lever-x-step3.html")])).toEqual([0, 0]);
      const m = JSON.parse(await readFile(manifestFile, "utf8")) as { fixtures: Array<{ file: string; steps?: Array<{ step: number }> }> };
      expect(m.fixtures.find(f => f.file === "lever-x.html")?.steps?.map(s => s.step)).toEqual([1, 2, 3]);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });
});

describe("sanitize-fixture HTMLRewriter hardening", () => {
  test("strips checked on radio/checkbox and resets aria-checked, aria-selected, and aria-pressed to false", () => {
    const raw = `<form>
      <label><input type="radio" name="spons" value="Yes" checked> Yes</label>
      <label><input type="checkbox" name="terms" value="1" CHECKED="checked"> Agree</label>
      <div role="radio" aria-checked="true">Option A</div>
      <div role="checkbox" aria-checked="mixed">Option B</div>
      <div role="option" aria-selected="true">San Francisco</div>
      <button type="button" aria-pressed="true">Remote</button>
    </form>`;

    const beforeViolations = scanFixtureViolations(raw);
    expect(beforeViolations.some(v => v.kind === "pii" && /checked radio/i.test(v.detail))).toBe(true);
    expect(beforeViolations.some(v => v.kind === "pii" && /checked checkbox/i.test(v.detail))).toBe(true);
    expect(beforeViolations.some(v => v.kind === "pii" && /aria-checked/i.test(v.detail))).toBe(true);
    expect(beforeViolations.some(v => v.kind === "pii" && /aria-selected/i.test(v.detail))).toBe(true);
    expect(beforeViolations.some(v => v.kind === "pii" && /aria-pressed/i.test(v.detail))).toBe(true);

    const res = sanitizeHtml(raw);
    expect(res.violations).toEqual([]);
    expect(res.html).not.toMatch(/<input\b[^>]*\bchecked\b/i);
    expect(res.html).toContain('value="Yes"');
    expect(res.html).toContain('value="1"');
    expect(res.html).not.toContain('aria-checked="true"');
    expect(res.html).not.toContain('aria-checked="mixed"');
    expect(res.html).not.toContain('aria-selected="true"');
    expect(res.html).not.toContain('aria-pressed="true"');
    expect(res.html).toContain('aria-checked="false"');
    expect(res.html).toContain('aria-selected="false"');
    expect(res.html).toContain('aria-pressed="false"');
  });

  test("clears contenteditable inner text and child markup while preserving host element and fingerprint", () => {
    const raw = `<form>
      <div id="cover-ed" contenteditable="true" aria-label="Cover note"><p>Dear team, my name is <b>Jane Doe</b>.</p></div>
      <div id="plain-ed" contenteditable="plaintext-only">Plaintext draft</div>
      <div id="bare-ed" contenteditable>Bare editable draft</div>
      <div id="ro-ed" contenteditable="false">Static helper copy</div>
    </form>`;

    const beforeViolations = scanFixtureViolations(raw);
    expect(beforeViolations.filter(v => v.kind === "pii" && /contenteditable/i.test(v.detail))).toHaveLength(3);

    const res = sanitizeHtml(raw);
    expect(res.violations).toEqual([]);
    expect(res.html).toContain('id="cover-ed"');
    expect(res.html).toContain('id="plain-ed"');
    expect(res.html).toContain('id="bare-ed"');
    expect(res.html).not.toContain("Jane Doe");
    expect(res.html).not.toContain("Plaintext draft");
    expect(res.html).not.toContain("Bare editable draft");
    expect(res.html).toContain("Static helper copy");
    expect(computeDomFingerprint(res.html)).toBe(computeDomFingerprint(raw));
  });

  test("clears non-CSRF hidden input values and flags personal hidden inputs in scanFixtureViolations", () => {
    const raw = `<form>
      <input type="hidden" name="applicant_email" value="jane@private.invalid">
      <input type="hidden" name="candidate_name" value="Jane Candidate">
      <input type="hidden" name="jobOpeningId" value="job-42">
    </form>`;

    const beforeViolations = scanFixtureViolations(raw);
    expect(beforeViolations.some(v => v.kind === "pii" && /personal hidden input.*applicant_email/i.test(v.detail))).toBe(true);
    expect(beforeViolations.some(v => v.kind === "pii" && /personal hidden input.*candidate_name/i.test(v.detail))).toBe(true);

    // Non-personal hidden ID alone does not trigger a false positive in scanFixtureViolations.
    expect(scanFixtureViolations(`<form><input type="hidden" name="jobOpeningId" value="job-42"></form>`)).toEqual([]);

    const res = sanitizeHtml(raw);
    expect(res.violations).toEqual([]);
    expect(res.html).not.toContain("jane@private.invalid");
    expect(res.html).not.toContain("Jane Candidate");
    expect(res.html).not.toContain("job-42");
    expect(res.html).toContain('name="jobOpeningId"');
  });

  test("handles quoted > characters in attributes without truncating input/textarea sanitization or scanning", () => {
    const raw = `<form>
      <input title="a > b" name="full_name" value="Jane Doe">
      <textarea data-hint="click > submit" name="essay">My private essay by Jane Doe</textarea>
      <input title="x > y" type="radio" name="relocate" value="Yes" checked>
    </form>`;

    const beforeViolations = scanFixtureViolations(raw);
    expect(beforeViolations.some(v => v.kind === "pii" && /full_name/i.test(v.detail))).toBe(true);
    expect(beforeViolations.some(v => v.kind === "pii" && /checked radio/i.test(v.detail))).toBe(true);

    const res = sanitizeHtml(raw);
    expect(res.violations).toEqual([]);
    expect(res.html).not.toContain("Jane Doe");
    expect(res.html).not.toContain("My private essay");
    expect(res.html).not.toMatch(/\bchecked\b/i);
    expect(res.html).toContain('title="a > b"');
    expect(res.html).toContain('data-hint="click > submit"');
    expect(res.html).toContain('value="Yes"');
  });

  test("detects international E.164 and multi-country phone numbers while preserving 555-01xx and avoiding false positives", () => {
    for (const phone of [
      "+44 20 7946 0958",
      "+91 98765 43210",
      "+33 1 42 68 53 00",
      "+49 30 12345678",
      "+44 (0) 20 7946 0958",
      "+442079460958",
      "+919876543210",
    ]) {
      const violations = scanFixtureViolations(`<p>Phone: ${phone}</p>`);
      expect(violations.some(v => v.kind === "pii" && /phone/i.test(v.detail)), `expected violation for ${phone}`).toBe(true);
    }

    // Synthetic RFC 555-01xx, dates, floats, and plain numeric IDs must not trigger phone violations.
    for (const safe of [
      "<p>Synthetic: (415) 555-0199 and +1 415-555-0142</p>",
      "<p>Date: 2026-10-15T12:00:00Z</p>",
      "<p>Metric: +1.2345678 and ID 1234567890</p>",
      "<p>Req: REQ-2026-1001</p>",
    ]) {
      expect(scanFixtureViolations(safe), `unexpected violation for ${safe}`).toEqual([]);
    }
  });

  test("supports redactTerms in sanitizeHtml, scanFixtureViolations, and repeatable --redact-term CLI flag", async () => {
    const raw = `<form>
      <header><h2>Welcome back, Jane Doe</h2></header>
      <div aria-label="Uploaded file Jane_Doe_Resume_2026.pdf">File: Jane_Doe_Resume_2026.pdf</div>
      <p>Annual review stays intact.</p>
      <input name="first_name" type="text">
    </form>`;

    const beforeViolations = scanFixtureViolations(raw, {
      redactTerms: ["Jane Doe", "Jane_Doe_Resume_2026.pdf"],
    });
    expect(beforeViolations.filter(v => v.kind === "pii" && /redacted term/i.test(v.detail))).toHaveLength(2);

    const res = sanitizeHtml(raw, {
      redactTerms: ["Jane Doe", "Jane_Doe_Resume_2026.pdf", "Ann"],
    });
    expect(res.violations).toEqual([]);
    expect(res.html).not.toContain("Jane Doe");
    expect(res.html).not.toContain("Jane_Doe_Resume_2026.pdf");
    // Word boundary protection: "Ann" must not corrupt "Annual".
    expect(res.html).toContain("Annual review stays intact.");

    const dir = await mkdtemp(join(tmpdir(), "vani-redact-cli-"));
    try {
      const inFile = join(dir, "raw.html");
      const outFile = join(dir, "clean.html");
      const manifestFile = join(dir, "manifest.json");
      await writeFile(inFile, raw, "utf8");

      // --check fails when --redact-term matches raw file
      expect(
        await runCli(["--check", inFile, "--redact-term", "Jane Doe", "--redact-term", "Jane_Doe_Resume_2026.pdf"]),
      ).toBe(1);

      // Sanitize with repeatable --redact-term strips both terms and passes --check
      expect(
        await runCli([
          "--input", inFile,
          "--portal", "lever",
          "--out", outFile,
          "--manifest", manifestFile,
          "--captured-at", "2026-12-19",
          "--redact-term", "Jane Doe",
          "--redact-term", "Jane_Doe_Resume_2026.pdf",
        ]),
      ).toBe(0);

      const written = await readFile(outFile, "utf8");
      expect(written).not.toContain("Jane Doe");
      expect(written).not.toContain("Jane_Doe_Resume_2026.pdf");
      expect(
        await runCli(["--check", outFile, "--redact-term", "Jane Doe", "--redact-term", "Jane_Doe_Resume_2026.pdf"]),
      ).toBe(0);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });
});

describe("sanitize-fixture real-capture PII injection", () => {
  const realCaptures: Array<{ file: string; portal: string; allowedEmails?: string[] }> = [
    { file: "greenhouse-anthropic-2026-10.html", portal: "greenhouse", allowedEmails: ["arbdemands@anthropic.com"] },
    { file: "revolutpeople-biorce-2026-10.html", portal: "revolutpeople" },
  ];

  for (const capture of realCaptures) {
    test(`strips all injected PII, choice states, ARIA states, contenteditable prose, hidden values, and quoted > markup from ${capture.file}`, async () => {
      const fixturePath = join(import.meta.dir, "fixtures", capture.file);
      const baseHtml = await readFile(fixturePath, "utf8");

      const injectedPayload = `
        <section id="injected-pii-test">
          <div class="applicant-banner">Applying as Priya Sharma (priya_sharma_cv_2026.pdf)</div>
          <input title="step 1 > step 2" type="text" name="first_name" value="Priya">
          <input title="contact > phone" type="tel" name="phone" value="+44 20 7946 0958">
          <input type="email" name="email" value="priya.sharma@private-applicant.invalid">
          <input type="hidden" name="candidate_email" value="priya.sharma@private-applicant.invalid">
          <input type="hidden" name="applicant_phone" value="+91 98765 43210">
          <input type="radio" name="work_auth" value="Yes" checked>
          <input type="checkbox" name="consent" value="agreed" checked="checked">
          <div role="radio" aria-checked="true">Yes</div>
          <div role="option" aria-selected="true">London</div>
          <button type="button" aria-pressed="true">Hybrid</button>
          <textarea title="notes > essay" name="cover_letter">Hi, call me at +44 20 7946 0958 or +91 98765 43210.</textarea>
          <div id="rich-bio" contenteditable="true"><p>Priya Sharma lives in London. <span>priya.sharma@private-applicant.invalid</span></p></div>
        </section>
      `;

      const dirtyHtml = baseHtml.includes("</form>")
        ? baseHtml.replace("</form>", `${injectedPayload}</form>`)
        : baseHtml.includes("</body>")
          ? baseHtml.replace("</body>", `${injectedPayload}</body>`)
          : `${baseHtml}\n${injectedPayload}`;

      const redactTerms = ["Priya Sharma", "priya_sharma_cv_2026.pdf"];
      const preViolations = scanFixtureViolations(dirtyHtml, {
        allowedEmails: capture.allowedEmails,
        redactTerms,
      });
      expect(preViolations.length).toBeGreaterThanOrEqual(8);

      const res = sanitizeHtml(dirtyHtml, {
        portal: capture.portal,
        capturedAt: "2026-12-19",
        allowedEmails: capture.allowedEmails,
        redactTerms,
      });

      expect(res.violations).toEqual([]);
      for (const leaked of [
        "Priya",
        "Priya Sharma",
        "priya_sharma_cv_2026.pdf",
        "priya.sharma@private-applicant.invalid",
        "+44 20 7946 0958",
        "+91 98765 43210",
        "lives in London",
      ]) {
        expect(res.html).not.toContain(leaked);
      }
      expect(res.html).not.toMatch(/<input\b[^>]*\bchecked\b/i);
      expect(res.html).not.toContain('aria-checked="true"');
      expect(res.html).not.toContain('aria-selected="true"');
      expect(res.html).not.toContain('aria-pressed="true"');
      // Structural controls remain intact.
      expect(res.html).toContain('id="rich-bio"');
      expect(res.html).toContain('value="Yes"');
      expect(res.html).toContain('value="agreed"');
    });
  }
});
