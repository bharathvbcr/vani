import { describe, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const REPO_ROOT = join(import.meta.dir, "../..");
const COMPLIANCE_SH = join(REPO_ROOT, "scripts/compliance.sh");
const MANIFEST_PATH = join(REPO_ROOT, "docs/compliance-manifest.json");

function runCompliance(args: string[]): { exitCode: number; stdout: string; stderr: string } {
  const proc = Bun.spawnSync(["bash", COMPLIANCE_SH, ...args], {
    cwd: REPO_ROOT,
    stdout: "pipe",
    stderr: "pipe",
  });
  return {
    exitCode: proc.exitCode,
    stdout: new TextDecoder().decode(proc.stdout),
    stderr: new TextDecoder().decode(proc.stderr),
  };
}

describe("compliance manifest and scripts/compliance.sh", () => {
  test("docs/compliance-manifest.json defines LICENSE, NOTICE, and all distribution targets", () => {
    const manifest = JSON.parse(readFileSync(MANIFEST_PATH, "utf8")) as {
      version: number;
      notice_files: Array<{ source: string; required_notice_prefix: string; required_notice_line: number }>;
      targets: Record<string, { paths: string[] }>;
    };
    expect(manifest.version).toBe(1);
    expect(manifest.notice_files.map((f) => f.source)).toEqual(["LICENSE", "NOTICE"]);
    for (const f of manifest.notice_files) {
      expect(f.required_notice_prefix).toBe("Required Notice:");
      expect(f.required_notice_line).toBe(1);
    }
    expect(Object.keys(manifest.targets).sort()).toEqual([
      "cli_stage",
      "extension_chrome",
      "extension_safari",
      "macos_app",
    ]);
  });

  test("verify-source and required-notices succeed against repository root files", () => {
    const src = runCompliance(["verify-source"]);
    expect(src.exitCode).toBe(0);

    const notices = runCompliance(["required-notices"]);
    expect(notices.exitCode).toBe(0);
    const lines = notices.stdout.trim().split("\n").filter(Boolean);
    expect(lines.length).toBeGreaterThanOrEqual(2);
    for (const line of lines) {
      expect(line.startsWith("Required Notice:")).toBe(true);
    }
  });

  for (const target of ["macos_app", "cli_stage", "extension_chrome", "extension_safari"] as const) {
    test(`stage and verify pass for ${target}, and removing LICENSE or NOTICE fails non-zero`, () => {
      const dir = mkdtempSync(join(tmpdir(), `vani-compliance-${target}-`));
      try {
        const staged = runCompliance(["stage", target, dir]);
        expect(staged.exitCode).toBe(0);

        const verified = runCompliance(["verify", target, dir]);
        expect(verified.exitCode).toBe(0);

        const manifest = JSON.parse(readFileSync(MANIFEST_PATH, "utf8")) as {
          targets: Record<string, { paths: string[] }>;
        };
        const firstRel = manifest.targets[target]!.paths[0]!;
        const basePath = firstRel === "." ? dir : join(dir, firstRel);

        // Removing LICENSE must fail verification.
        rmSync(join(basePath, "LICENSE"));
        const missingLicense = runCompliance(["verify", target, dir]);
        expect(missingLicense.exitCode).not.toBe(0);
        expect(missingLicense.stderr).toContain("missing LICENSE");

        // Re-stage, then remove NOTICE: must fail verification.
        expect(runCompliance(["stage", target, dir]).exitCode).toBe(0);
        rmSync(join(basePath, "NOTICE"));
        const missingNotice = runCompliance(["verify", target, dir]);
        expect(missingNotice.exitCode).not.toBe(0);
        expect(missingNotice.stderr).toContain("missing NOTICE");

        // Re-stage, then tamper with NOTICE: must fail verification.
        expect(runCompliance(["stage", target, dir]).exitCode).toBe(0);
        writeFileSync(join(basePath, "NOTICE"), "tampered notice\n", "utf8");
        const tampered = runCompliance(["verify", target, dir]);
        expect(tampered.exitCode).not.toBe(0);
        expect(tampered.stderr).toContain("differs from");
      } finally {
        rmSync(dir, { recursive: true, force: true });
      }
    });
  }

  test("verify-notes passes when all Required Notice lines are present and fails when omitted", () => {
    const dir = mkdtempSync(join(tmpdir(), "vani-compliance-notes-"));
    try {
      const notices = runCompliance(["required-notices"]);
      expect(notices.exitCode).toBe(0);

      const goodNotes = join(dir, "good.md");
      writeFileSync(goodNotes, `# Vani v1.0.0\n\n## License and notices\n\n${notices.stdout}`, "utf8");
      expect(runCompliance(["verify-notes", goodNotes]).exitCode).toBe(0);

      const badNotes = join(dir, "bad.md");
      writeFileSync(badNotes, "# Vani v1.0.0\n\nNo notices here.\n", "utf8");
      const badRes = runCompliance(["verify-notes", badNotes]);
      expect(badRes.exitCode).not.toBe(0);
      expect(badRes.stderr).toContain("missing Required Notice line");
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });
});
