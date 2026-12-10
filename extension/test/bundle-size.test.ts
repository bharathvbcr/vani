// Regression guardrails for production extension bundle sizes and cross-entry CSS isolation.
// Each entrypoint is built separately with minification so dead code and in-page UI CSS
// (src/pageui.ts PAGE_CSS) stay out of background.js and popup.js.
import { describe, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { readFileSync, statSync } from "node:fs";
import { join } from "node:path";

const root = join(import.meta.dir, "..");
const KB = 1024;

const BUDGET_BYTES: Readonly<Record<string, number>> = {
  "content.js": 455 * KB,
  "popup.js": 162 * KB,
  "background.js": 111 * KB,
};
const TOTAL_BUDGET_BYTES = Math.floor(719.3 * KB);

/** Distinctive rules and host markers from src/pageui.ts (PAGE_CSS and mountUi). */
const PAGE_UI_MARKERS = [
  ":host { all: initial",
  "--surface-card",
  ".stack[data-yield]",
  "data-vani-ui",
];

describe("production bundle budgets and CSS decoupling", () => {
  const built = spawnSync(process.execPath, ["run", join(root, "build.ts")], { encoding: "utf8", timeout: 120_000 });

  test("default build succeeds", () => {
    expect(built.error).toBeUndefined();
    expect(built.status).toBe(0);
  });

  for (const dist of ["dist-chrome", "dist-safari"]) {
    test(`${dist} entrypoints stay within per-bundle and total size ceilings`, () => {
      let total = 0;
      for (const [file, maxBytes] of Object.entries(BUDGET_BYTES)) {
        const size = statSync(join(root, dist, file)).size;
        total += size;
        expect({ dist, file, size }).toEqual({ dist, file, size: expect.any(Number) });
        expect(size).toBeLessThanOrEqual(maxBytes);
      }
      expect(total).toBeLessThanOrEqual(TOTAL_BUDGET_BYTES);
    });

    test(`${dist} background.js and popup.js contain no PAGE_CSS or pageui.ts code`, () => {
      for (const file of ["background.js", "popup.js"]) {
        const code = readFileSync(join(root, dist, file), "utf8");
        for (const marker of PAGE_UI_MARKERS) {
          expect(code).not.toContain(marker);
        }
      }
      // Sanity check: content.js still contains the in-page UI kit so the check above is non-vacuous.
      const content = readFileSync(join(root, dist, "content.js"), "utf8");
      for (const marker of PAGE_UI_MARKERS) {
        expect(content).toContain(marker);
      }
    });
  }
});
