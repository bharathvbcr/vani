// scripts/compliance.sh: the Required Notice files (LICENSE, NOTICE) are staged into, and verified in, every
// shipped copy; a miss fails loudly (release.sh and bundle.sh stop on it).
import { describe, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const repo = join(import.meta.dir, "..", "..");
const script = join(repo, "scripts", "compliance.sh");

function run(...args: string[]): { status: number | null; out: string } {
  const r = spawnSync("bash", [script, ...args], { encoding: "utf8", timeout: 30_000 });
  return { status: r.status, out: `${r.stdout}${r.stderr}` };
}

function tmp(): string {
  return mkdtempSync(join(tmpdir(), "vani-compliance-"));
}

describe("scripts/compliance.sh", () => {
  test("stage then verify a CLI stage dir; a changed or missing notice fails verify", () => {
    const d = tmp();
    try {
      expect(run("stage", "cli_stage", d).status).toBe(0);
      expect(readFileSync(join(d, "LICENSE"), "utf8")).toBe(readFileSync(join(repo, "LICENSE"), "utf8"));
      expect(run("verify", "cli_stage", d).status).toBe(0);

      writeFileSync(join(d, "NOTICE"), "edited\n");
      const changed = run("verify", "cli_stage", d);
      expect(changed.status).not.toBe(0);
      expect(changed.out).toContain("differs");

      rmSync(join(d, "LICENSE"));
      expect(run("verify", "cli_stage", d).status).not.toBe(0);
    } finally {
      rmSync(d, { recursive: true, force: true });
    }
  });

  test("macos_app covers the app, the Safari appex and the embedded Chrome extension, and refuses an incomplete app", () => {
    const app = join(tmp(), "Vani Apply.app");
    try {
      mkdirSync(join(app, "Contents", "Resources"), { recursive: true });
      const partial = run("stage", "macos_app", app);
      expect(partial.status).not.toBe(0);
      expect(partial.out).toContain("Vani Apply Extension.appex");

      mkdirSync(join(app, "Contents", "Resources", "chrome-extension"), { recursive: true });
      mkdirSync(join(app, "Contents", "PlugIns", "Vani Apply Extension.appex", "Contents", "Resources"), { recursive: true });
      expect(run("stage", "macos_app", app).status).toBe(0);
      for (const d of ["Contents/Resources", "Contents/Resources/chrome-extension", "Contents/PlugIns/Vani Apply Extension.appex/Contents/Resources"]) {
        expect(existsSync(join(app, d, "LICENSE"))).toBe(true);
        expect(existsSync(join(app, d, "NOTICE"))).toBe(true);
      }
      expect(run("verify", "macos_app", app).status).toBe(0);
    } finally {
      rmSync(join(app, ".."), { recursive: true, force: true });
    }
  });

  test("release notes must carry every Required Notice line", () => {
    const notices = run("required-notices");
    expect(notices.status).toBe(0);
    const lines = notices.out.trim().split("\n");
    expect(lines.length).toBeGreaterThanOrEqual(1);
    for (const l of lines) expect(l.startsWith("Required Notice:")).toBe(true);

    const d = tmp();
    try {
      const notes = join(d, "notes.md");
      writeFileSync(notes, `# Release\n\n${lines.join("\n")}\n`);
      expect(run("verify-notes", notes).status).toBe(0);
      writeFileSync(notes, `# Release\n\n${lines[0]}\n`.replace("Required Notice:", "Notice:"));
      expect(run("verify-notes", notes).status).not.toBe(0);
    } finally {
      rmSync(d, { recursive: true, force: true });
    }
  });

  test("license-url reads the URL named in LICENSE; bad arguments fail", () => {
    const u = run("license-url");
    expect(u.status).toBe(0);
    expect(u.out.trim()).toBe("https://polyformproject.org/licenses/noncommercial/1.0.0");
    expect(run("stage", "nope", tmpdir()).status).not.toBe(0);
    expect(run("verify").status).not.toBe(0);
    expect(run().status).not.toBe(0);
  });
});
