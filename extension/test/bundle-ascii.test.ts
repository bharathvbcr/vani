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
  // context) bring content.js to 461 KB minified. The a11y/popup lane (#47 modal controller, #58/#61 tooltip
  // focus and hover handling, #59 shared tokens, #191 picker) adds about 24 KB to content.js and 9 KB to
  // popup.js in the integrated build (484.9 KB and 168.6 KB). The fill lane (#152 contacts over AgentXPC and
  // frame-error classification, #159 async submit confirmation, #102 popup contact concurrency) and the crawler
  // lane then bring the integrated build to content.js 490.9 KB, popup.js 171.9 KB, background.js 120.2 KB
  // (782.9 KB total), so each ceiling keeps ~10 KB headroom. Main at ef1a0d30 built content.js at 496.3 KB and
  // background.js at 128.8 KB. The second Stitch batch (integrate/stitch-20261212b, 2026-12-12) adds the ext-ui lane
  // (#270 measured tooltip placement, #278 notice announcements and focus restore, #291, #292 runtime lifecycle and
  // deferred boot, #337 button states), the ext-visibility lane (#340 CSS visibility filter, #328 committed combobox
  // values, the LinkedIn hidden-text walk), the ext-submit lane (#331 post-click mutation deltas and origin-pinned
  // post-redirect checks, #334 submit revalidation and lock lifecycle) and the ext-session lane (#341 posting-scoped
  // tab job context and the shared session map store, #354 port and contacts-lane budgets, #279 live contacts, #296
  // pinned resume preview). Measured together (dist-chrome and dist-safari identical): content.js 529,004 B
  // (516.6 KB), popup.js 180,013 B (175.8 KB), background.js 146,583 B (143.1 KB), total 855,600 B (835.6 KB).
  // Each ceiling below is the measurement plus ~10 KB, rounded up to a whole KB.
  // Submit attempt tokens, CAS transitions, and scoped confirmation checks add ~4.3 KB across the
  // three bundles (content.js 535,387 B, popup.js 182,047 B, background.js 151,294 B; total 868,728 B
  // vs HEAD 864,367 B), staying within every per-bundle ceiling. The integ7 ext-a lane (#429, #450 panel input,
  // #500, #423, #425 draft flag, #460 dock geometry) measures content.js 537,783 B (525.2 KB, 1.8 KB under its
  // ceiling), popup.js 181,894 B, background.js 151,122 B, total 870,799 B (850.4 KB). A size review is due.
  "content.js": 527 * KB,
  "popup.js": 186 * KB,
  "background.js": 154 * KB,
};
const TOTAL_BUDGET_BYTES = 852 * KB;

/** Distinctive rules and host markers from src/pageui.ts (PAGE_CSS and mountUi). */
const PAGE_UI_MARKERS = [
  // pageui.ts builds its :host rule from tokens.ts (#59): renderTokenCss(":host", { extraRootDecls: ["all: initial;"] }).
  "all: initial;",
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
        // content.js measured 529,004 B with the second Stitch batch (see BUDGET_BYTES): 520 KB left 3.4 KB, below
        // the 527 KB budget, so this coarse ceiling moves to the next round 10 KB.
        "content.js": 530 * 1024,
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
