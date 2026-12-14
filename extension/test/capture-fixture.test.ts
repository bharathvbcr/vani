import { describe, expect, test } from "bun:test";
import { existsSync } from "node:fs";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  assertAllowedCaptureTarget,
  diffFieldSignatures,
  formatDriftMarkdown,
  resolveChromePath,
  runCli,
} from "../scripts/capture-fixture";
import { type FixtureManifest, scanFixtureViolations } from "../scripts/sanitize-fixture";

const CHROME = resolveChromePath();
const HAS_CHROME = existsSync(CHROME);

describe("capture-fixture guardrails", () => {
  test("refuses Glassdoor and Naukri URLs per jobsites.ts exclusions", () => {
    expect(() => assertAllowedCaptureTarget("https://www.glassdoor.com/Job/jobs.htm", "lever")).toThrow(/excluded site/i);
    expect(() => assertAllowedCaptureTarget("https://www.naukri.com/software-jobs", "lever")).toThrow(/excluded site/i);
  });

  test("refuses authenticated portals (linkedin, indeed) in non-interactive or CI mode", () => {
    expect(() => assertAllowedCaptureTarget("https://www.linkedin.com/jobs/view/123/", "linkedin", { interactive: false, isCi: false })).toThrow(/--interactive/);
    expect(() => assertAllowedCaptureTarget("https://www.indeed.com/viewjob?jk=123", "indeed", { interactive: false, isCi: false })).toThrow(/--interactive/);
    expect(() => assertAllowedCaptureTarget("https://www.linkedin.com/jobs/view/123/", "linkedin", { interactive: true, isCi: true })).toThrow(/CI/i);
    expect(() => assertAllowedCaptureTarget("https://www.linkedin.com/jobs/view/123/", "linkedin", { interactive: true, isCi: false })).not.toThrow();
  });

  test("diffFieldSignatures detects added, removed, and changed fields", () => {
    const committed = [
      { label: "First Name", kind: "text", required: true, name: "fn", automationId: "", widget: "native" },
      { label: "Phone", kind: "tel", required: false, name: "ph", automationId: "", widget: "native" },
      { label: "Country", kind: "select", required: true, name: "c", automationId: "", widget: "native" },
    ];
    const live = [
      { label: "First Name", kind: "text", required: true, name: "fn", automationId: "", widget: "native" },
      { label: "Country", kind: "select", required: true, name: "c", automationId: "", widget: "combobox" },
      { label: "LinkedIn", kind: "url", required: false, name: "li", automationId: "", widget: "native" },
    ];
    const diff = diffFieldSignatures(committed, live);
    expect(diff.addedFields).toEqual(["LinkedIn [url]"]);
    expect(diff.removedFields).toEqual(["Phone [tel]"]);
    expect(diff.changedFields).toHaveLength(1);
    expect(diff.changedFields[0]).toContain("combobox");

    const md = formatDriftMarkdown({
      generatedAt: "2026-12-13T00:00:00.000Z",
      totalChecked: 1,
      okCount: 0,
      driftedCount: 1,
      errorCount: 0,
      portals: [{
        portal: "ashby",
        url: "https://jobs.ashbyhq.com/example/123/application",
        fixtureFile: "ashby-example.html",
        status: "drifted",
        committedFingerprint: "aaaa1111bbbb2222",
        liveFingerprint: "cccc3333dddd4444",
        committedFieldCount: 3,
        liveFieldCount: 3,
        ...diff,
        violations: [],
      }],
    });
    expect(md).toContain("| ashby | drifted |");
    expect(md).toContain("+1 added");
  });
});

describe.if(HAS_CHROME)("capture-fixture end-to-end CDP capture and drift check", () => {
  test("captures hydrated SPA form, strips scripts/state, writes manifest, rejects PII, and runs drift diff", async () => {
    const dir = await mkdtemp(join(tmpdir(), "vani-capture-e2e-"));
    let driftMode = false;
    const srv = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(req) {
        const path = new URL(req.url).pathname;
        if (path === "/spa") {
          const extraField = driftMode
            ? `const w = document.createElement("div"); const l = document.createElement("label"); l.htmlFor = "gh"; l.textContent = "GitHub"; const i = document.createElement("input"); i.id = "gh"; i.name = "github"; i.type = "url"; w.append(l, i); form.append(w);`
            : "";
          return new Response(
            `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Workable Apply</title></head><body>
              <div id="__INITIAL_STATE__">{"secret":"should-be-stripped"}</div>
              <div id="root" data-user='{"id":1}'></div>
              <script>
                setTimeout(() => {
                  const root = document.getElementById("root");
                  const form = document.createElement("form");
                  form.setAttribute("data-ui", "application-form");
                  form.action = "https://apply.workable.com/submit";
                  const fields = [
                    ["fn", "first_name", "First Name", "text"],
                    ["ln", "last_name", "Last Name", "text"],
                    ["em", "email", "Email", "email"],
                  ];
                  for (const [id, name, label, type] of fields) {
                    const l = document.createElement("label"); l.htmlFor = id; l.textContent = label;
                    const i = document.createElement("input"); i.id = id; i.name = name; i.type = type; i.required = true;
                    form.append(l, i);
                  }
                  ${extraField}
                  root.append(form);
                }, 150);
              </script>
            </body></html>`,
            { headers: { "content-type": "text/html; charset=utf-8" } },
          );
        }
        if (path === "/pii") {
          return new Response(
            `<!doctype html><html><body><form><p>Applicant SSN: 123-45-6789</p><input name="first_name"><input name="last_name"><input name="email"></form></body></html>`,
            { headers: { "content-type": "text/html; charset=utf-8" } },
          );
        }
        return new Response("not found", { status: 404 });
      },
    });

    try {
      const outFile = join(dir, "workable-local-2026-12.html");
      const manifestFile = join(dir, "manifest.json");
      const rc = await runCli([
        "--url", `http://127.0.0.1:${srv.port}/spa`,
        "--portal", "workable",
        "--host", "apply.workable.com",
        "--out", outFile,
        "--manifest", manifestFile,
        "--captured-at", "2026-12-13",
        "--wait-selector", "#fn",
        "--chrome", CHROME,
      ]);
      expect(rc).toBe(0);

      const captured = await readFile(outFile, "utf8");
      expect(scanFixtureViolations(captured)).toEqual([]);
      expect(captured).toContain('id="fn"');
      expect(captured).toContain('data-ui="application-form"');
      expect(captured).not.toContain("<script");
      expect(captured).not.toContain("__INITIAL_STATE__");
      expect(captured).not.toContain("data-user");

      const manifest = JSON.parse(await readFile(manifestFile, "utf8")) as FixtureManifest;
      expect(manifest.fixtures).toHaveLength(1);
      expect(manifest.fixtures[0]!.portal).toBe("workable");
      expect(manifest.fixtures[0]!.sourceKind).toBe("real_capture");
      expect(manifest.fixtures[0]!.domFingerprint).toHaveLength(16);

      // Must reject PII capture before writing to disk.
      const badFile = join(dir, "should-not-write.html");
      await expect(
        runCli([
          "--url", `http://127.0.0.1:${srv.port}/pii`,
          "--portal", "workable",
          "--out", badFile,
          "--manifest", manifestFile,
          "--chrome", CHROME,
        ]),
      ).rejects.toThrow(/pii/i);
      expect(existsSync(badFile)).toBe(false);

      // Drift check: first matching (status === "ok"), then with extra field (status === "drifted").
      const seedsFile = join(dir, "seeds.json");
      await writeFile(
        seedsFile,
        JSON.stringify([{ portal: "workable", url: `http://127.0.0.1:${srv.port}/spa`, host: "apply.workable.com", waitSelector: "#fn" }]),
        "utf8",
      );
      const report1Path = join(dir, "report1.json");
      const summary1Path = join(dir, "summary1.md");
      expect(
        await runCli([
          "--drift",
          "--seeds", seedsFile,
          "--fixtures-dir", dir,
          "--report", report1Path,
          "--summary", summary1Path,
          "--chrome", CHROME,
        ]),
      ).toBe(0);
      const report1 = JSON.parse(await readFile(report1Path, "utf8")) as { okCount: number; driftedCount: number };
      expect(report1.okCount).toBe(1);
      expect(report1.driftedCount).toBe(0);

      driftMode = true;
      const report2Path = join(dir, "report2.json");
      expect(
        await runCli([
          "--drift",
          "--seeds", seedsFile,
          "--fixtures-dir", dir,
          "--report", report2Path,
          "--chrome", CHROME,
        ]),
      ).toBe(0);
      const report2 = JSON.parse(await readFile(report2Path, "utf8")) as {
        driftedCount: number;
        portals: Array<{ status: string; addedFields: string[] }>;
      };
      expect(report2.driftedCount).toBe(1);
      expect(report2.portals[0]!.status).toBe("drifted");
      expect(report2.portals[0]!.addedFields.some(f => f.includes("GitHub"))).toBe(true);
    } finally {
      srv.stop(true);
      await rm(dir, { recursive: true, force: true });
    }
  }, 60_000);
});
