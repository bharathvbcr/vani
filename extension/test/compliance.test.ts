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

  test("macos_app_mas covers the app and the Safari appex only: a mas build ships no Chrome extension", () => {
    const app = join(tmp(), "Vani Apply.app");
    try {
      mkdirSync(join(app, "Contents", "Resources"), { recursive: true });
      mkdirSync(join(app, "Contents", "PlugIns", "Vani Apply Extension.appex", "Contents", "Resources"), { recursive: true });
      // macos_app refuses this app (no chrome-extension), which is why bundle.sh's mas profile needs its own target.
      expect(run("stage", "macos_app", app).status).not.toBe(0);
      const staged = run("stage", "macos_app_mas", app);
      expect(staged.out).toBe("");
      expect(staged.status).toBe(0);
      for (const d of ["Contents/Resources", "Contents/PlugIns/Vani Apply Extension.appex/Contents/Resources"]) {
        expect(existsSync(join(app, d, "LICENSE"))).toBe(true);
        expect(existsSync(join(app, d, "NOTICE"))).toBe(true);
      }
      expect(existsSync(join(app, "Contents", "Resources", "chrome-extension"))).toBe(false);
      expect(run("verify", "macos_app_mas", app).status).toBe(0);
      rmSync(join(app, "Contents", "PlugIns", "Vani Apply Extension.appex", "Contents", "Resources", "NOTICE"));
      expect(run("verify", "macos_app_mas", app).status).not.toBe(0);
    } finally {
      rmSync(join(app, ".."), { recursive: true, force: true });
    }
  });

  test("bundle.sh stages the mas profile with macos_app_mas and every other profile with macos_app", () => {
    const sh = readFileSync(join(repo, "macos", "scripts", "bundle.sh"), "utf8");
    const stages = [...sh.matchAll(/compliance\.sh" stage (\S+) "\$APP"/g)].map(m => m[1]);
    expect(stages.sort()).toEqual(["macos_app", "macos_app_mas"]);
    expect(sh).toMatch(/if \[ "\$DISTRIBUTION" = "mas" \]; then\n\s+"\$VANI\/scripts\/compliance\.sh" stage macos_app_mas "\$APP"\nelse\n\s+"\$VANI\/scripts\/compliance\.sh" stage macos_app "\$APP"/);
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

  test("verify-zip verifies byte-identical LICENSE and NOTICE inside a zip archive and fails on missing or edited notices", () => {
    const d = tmp();
    try {
      const stageDir = join(d, "stage");
      const zipPath = join(d, "store.zip");
      mkdirSync(stageDir, { recursive: true });
      expect(run("stage", "extension", stageDir).status).toBe(0);

      const zipOk = spawnSync("zip", ["-r", "-q", "-X", zipPath, "."], { cwd: stageDir, encoding: "utf8", timeout: 30_000 });
      expect(zipOk.status).toBe(0);
      expect(run("verify-zip", zipPath).status).toBe(0);

      // Modified NOTICE fails verify-zip.
      writeFileSync(join(stageDir, "NOTICE"), "edited\n");
      rmSync(zipPath, { force: true });
      expect(spawnSync("zip", ["-r", "-q", "-X", zipPath, "."], { cwd: stageDir, encoding: "utf8", timeout: 30_000 }).status).toBe(0);
      const changed = run("verify-zip", zipPath);
      expect(changed.status).not.toBe(0);
      expect(changed.out).toContain("differs");

      // Missing LICENSE fails verify-zip.
      rmSync(join(stageDir, "LICENSE"));
      rmSync(zipPath, { force: true });
      expect(spawnSync("zip", ["-r", "-q", "-X", zipPath, "."], { cwd: stageDir, encoding: "utf8", timeout: 30_000 }).status).toBe(0);
      const missing = run("verify-zip", zipPath);
      expect(missing.status).not.toBe(0);
      expect(missing.out).toContain("missing LICENSE");

      // Missing archive fails verify-zip.
      expect(run("verify-zip", join(d, "nope.zip")).status).not.toBe(0);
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
