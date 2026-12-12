// Safari decodes an extension script with no charset as windows-1252. A literal non-ASCII character in a
// bundle then turns into mojibake, and inside a regex class it can be a SyntaxError that kills the whole
// background script ("Invalid regular expression: range out of order in character class").
// The bundles must therefore be pure ASCII and must parse the same under either decoding.
import { describe, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";

const root = join(import.meta.dir, "..");
const KB = 1024;

// Bundle budgets and CSS decoupling (#149) share this file's one build: two test files that each rebuilt
// dist-* could remove each other's output under `bun test --parallel`.
const BUDGET_BYTES: Readonly<Record<string, number>> = {
  // #149 measured 453.7 KB alone; the lane's merged features (#168 same-origin frames, #172, #195 submit
  // context) bring content.js to 461 KB minified, so the ceiling keeps the same ~9 KB headroom.
  "content.js": 470 * KB,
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

/** Parse `bytes` as windows-1252 text, the way Safari reads a script with no charset; returns the error, if any. */
function parseAs1252(bytes: Uint8Array): string | null {
  try {
    new Function(new TextDecoder("windows-1252").decode(bytes));
    return null;
  } catch (e) {
    return String(e);
  }
}

describe("built bundles", () => {
  const built = spawnSync(process.execPath, ["run", join(root, "build.ts")], { encoding: "utf8", timeout: 120_000 });

  test("build ran", () => {
    expect(built.error).toBeUndefined();
    expect(built.status).toBe(0);
  });

  for (const dist of ["dist-chrome", "dist-safari"]) {
    test(`${dist} scripts are ASCII and parse under windows-1252`, () => {
      const files = readdirSync(join(root, dist)).filter(f => f.endsWith(".js"));
      expect(files).toEqual(expect.arrayContaining(["background.js", "content-boot.js", "content.js", "popup.js", "picker.js"]));
      for (const f of files) {
        const bytes = readFileSync(join(root, dist, f));
        const high = bytes.findIndex(b => b > 0x7f);
        expect({ f, high }).toEqual({ f, high: -1 });
        expect({ f, err: parseAs1252(bytes) }).toEqual({ f, err: null });
      }
    });

    test(`${dist} minified bundles stay under size ceilings`, () => {
      const limits: Record<string, number> = {
        "content.js": 520 * 1024,
        "popup.js": 370 * 1024,
        "background.js": 170 * 1024,
        "content-boot.js": 2 * 1024,
      };
      for (const [file, maxBytes] of Object.entries(limits)) {
        const size = readFileSync(join(root, dist, file)).byteLength;
        expect({ dist, file, size, maxBytes, within: size <= maxBytes }).toEqual({ dist, file, size, maxBytes, within: true });
      }
    });
  }

  for (const dist of ["dist-chrome", "dist-safari"]) {
    test(`${dist} entrypoints stay within per-bundle and total size ceilings`, () => {
      let total = 0;
      for (const [file, maxBytes] of Object.entries(BUDGET_BYTES)) {
        const size = statSync(join(root, dist, file)).size;
        total += size;
        expect({ dist, file, size, within: size <= maxBytes }).toEqual({ dist, file, size, within: true });
      }
      expect(total).toBeLessThanOrEqual(TOTAL_BUDGET_BYTES);
    });

    test(`${dist} background.js and popup.js contain no PAGE_CSS or pageui.ts code`, () => {
      for (const file of ["background.js", "popup.js"]) {
        const code = readFileSync(join(root, dist, file), "utf8");
        for (const marker of PAGE_UI_MARKERS) {
          expect({ file, marker, found: code.includes(marker) }).toEqual({ file, marker, found: false });
        }
      }
      // Sanity check: content.js still contains the in-page UI kit so the check above is non-vacuous.
      const content = readFileSync(join(root, dist, "content.js"), "utf8");
      for (const marker of PAGE_UI_MARKERS) {
        expect(content).toContain(marker);
      }
    });
  }

  test("the probe catches the original failure", () => {
    // The pre-fix line from background.js: U+0300 and U+036F written as literal UTF-8.
    const bytes = new TextEncoder().encode('"café".normalize("NFD").replace(/[̀-ͯ]/g, "");');
    expect(parseAs1252(bytes)).toContain("range out of order");
  });

  test("escaped combining-mark regex still strips accents", () => {
    // Tree-shaking removes unused DOM field helpers (resume.ts/cover.ts) from background.js;
    // the combining-mark regex lives in content.js where those helpers run.
    const content = readFileSync(join(root, "dist-safari/content.js"), "latin1");
    expect(content).toContain("/[\\u0300-\\u036f]/g");
    expect(new Function('return "Renée".normalize("NFD").replace(/[\\u0300-\\u036f]/g, "")')()).toBe("Renee");
  });
});
