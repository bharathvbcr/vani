import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { SUPPORT_URLS, formatExtensionDiagnostics } from "../src/support";

describe("extension support helpers", () => {
  test("formatExtensionDiagnostics includes only extension version, browser, and active host", () => {
    const out = formatExtensionDiagnostics({
      version: "0.4.2",
      userAgent: "Mozilla/5.0 Chrome/131.0.0.0",
      host: "boards.greenhouse.io",
    });

    expect(out).toBe([
      "Vani Apply Extension: 0.4.2",
      "Browser: Mozilla/5.0 Chrome/131.0.0.0",
      "Active Host: boards.greenhouse.io",
    ].join("\n"));
    expect(out.split("\n").length).toBe(3);
  });

  test("formatExtensionDiagnostics handles blank fields gracefully", () => {
    const out = formatExtensionDiagnostics({
      version: "",
      userAgent: "   ",
      host: "",
    });

    expect(out).toBe([
      "Vani Apply Extension: unknown",
      "Browser: unknown",
      "Active Host: (none)",
    ].join("\n"));
  });

  test("SUPPORT_URLS point to canonical Vani GitHub support, bug, and security targets", () => {
    expect(SUPPORT_URLS.bugReport).toBe("https://github.com/bharathvbcr/vani/issues/new?template=bug_report.yml");
    expect(SUPPORT_URLS.supportGuide).toBe("https://github.com/bharathvbcr/vani/blob/main/SUPPORT.md");
    expect(SUPPORT_URLS.securityPolicy).toBe("https://github.com/bharathvbcr/vani/blob/main/SECURITY.md");
  });
});

describe("popup.html Support & Feedback card", () => {
  const popupHtmlPath = join(import.meta.dir, "../static/popup.html");
  const popupTsPath = join(import.meta.dir, "../src/popup.ts");
  const html = readFileSync(popupHtmlPath, "utf-8");
  const popupTs = readFileSync(popupTsPath, "utf-8");

  test("renders Support & Feedback card after Backup & Restore in Settings tab", () => {
    const backupIdx = html.indexOf("Backup & Restore");
    const supportIdx = html.indexOf('id="support-card"');
    const footerIdx = html.indexOf("Passwords, Social Security, and card numbers are never saved or sent to any model.");

    expect(backupIdx).toBeGreaterThan(-1);
    expect(supportIdx).toBeGreaterThan(backupIdx);
    expect(footerIdx).toBeGreaterThan(supportIdx);
  });

  test("contains Report a Bug, Copy diagnostics, Support Guide, and Security Policy controls", () => {
    expect(html).toContain('id="support-bug"');
    expect(html).toContain("Report a Bug");
    expect(html).toContain('id="support-copy-diag"');
    expect(html).toContain("Copy diagnostics");
    expect(html).toContain('id="support-export-diag"');
    expect(html).toContain("Export diagnostic bundle");
    expect(html).toContain("Copies extension version, browser, and active host only.");
    expect(html).toContain('id="support-guide-link"');
    expect(html).toContain(SUPPORT_URLS.supportGuide);
    expect(html).toContain('id="support-security-link"');
    expect(html).toContain(SUPPORT_URLS.securityPolicy);
  });

  test("does not lock support controls behind BANK_CONTROLS or bank readiness", () => {
    const bankControlsMatch = popupTs.match(/const BANK_CONTROLS = \[([^\]]+)\]/);
    expect(bankControlsMatch).not.toBeNull();
    const list = bankControlsMatch![1]!;
    expect(list).not.toContain("support-bug");
    expect(list).not.toContain("support-copy-diag");
    expect(list).not.toContain("support-export-diag");
    expect(list).not.toContain("support-guide-link");
    expect(list).not.toContain("support-security-link");
  });
});
