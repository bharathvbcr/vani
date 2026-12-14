import { describe, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadBundledLegalDocs } from "../src/legaldocs";

const REPO_ROOT = join(import.meta.dir, "../..");
const COMPLIANCE_SH = join(REPO_ROOT, "scripts/compliance.sh");

describe("bundled legal docs runtime loader", () => {
  test("loads full LICENSE and NOTICE text from staged extension output matching repo root", async () => {
    const dir = mkdtempSync(join(tmpdir(), "vani-legaldocs-ext-"));
    try {
      const stage = Bun.spawnSync(["bash", COMPLIANCE_SH, "stage", "extension_chrome", dir], {
        cwd: REPO_ROOT,
        stdout: "pipe",
        stderr: "pipe",
      });
      expect(stage.exitCode).toBe(0);

      const res = await loadBundledLegalDocs(
        (name) => join(dir, name),
        async (filePath) => {
          const text = readFileSync(filePath, "utf8");
          return { ok: true, status: 200, text: async () => text };
        },
      );
      expect(res.ok).toBe(true);
      if (!res.ok) return;
      expect(res.docs.license).toBe(readFileSync(join(REPO_ROOT, "LICENSE"), "utf8"));
      expect(res.docs.notice).toBe(readFileSync(join(REPO_ROOT, "NOTICE"), "utf8"));
      expect(res.docs.license).toContain("PolyForm Noncommercial License 1.0.0");
      expect(res.docs.notice.startsWith("Required Notice:")).toBe(true);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  test("returns explicit error when a packaged notice file cannot be fetched", async () => {
    const missing = await loadBundledLegalDocs(
      (name) => `chrome-extension://test/${name}`,
      async (url) => {
        if (url.endsWith("LICENSE")) return { ok: false, status: 404, text: async () => "" };
        return { ok: true, status: 200, text: async () => "Required Notice: ok\n" };
      },
    );
    expect(missing.ok).toBe(false);
    if (!missing.ok) {
      expect(missing.error).toContain("LICENSE");
      expect(missing.error).toContain("404");
    }
  });
});
