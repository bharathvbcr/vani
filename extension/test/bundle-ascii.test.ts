// Safari decodes an extension script with no charset as windows-1252. A literal non-ASCII character in a
// bundle then turns into mojibake, and inside a regex class it can be a SyntaxError that kills the whole
// background script ("Invalid regular expression: range out of order in character class").
// The bundles must therefore be pure ASCII and must parse the same under either decoding.
import { describe, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { existsSync, readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";

const root = join(import.meta.dir, "..");
const KB = 1024;

// Bundle budgets and CSS decoupling (#149) share this file's one build: two test files that each rebuilt
// dist-* could remove each other's output under `bun test --parallel`. This file is the only owner of the default
// build (store-build.test.ts runs only `--store`, which writes dist-chrome-store/ alone); store-build-owner below
// checks that no other test file starts one.
const BUDGET_BYTES: Readonly<Record<string, number>> = {
  // Ports #454: the crawler, scraper, LinkedIn and ingest modules moved out of content.js into the on-demand
  // crawler.js, and store.ts/nativeport.ts left content.js and popup.js (draft.ts reaches them through nativehost.ts).
  // Main at ebe6540c built (dist-chrome and dist-safari identical): content.js 533,809 B, popup.js 181,839 B,
  // background.js 148,144 B, no crawler.js (863,792 B for the three). Measured after the split and the
  // later ports in this bundle (#428, #439, #489): content.js 424,635 B (414.7 KB), popup.js 167,520 B (163.6 KB),
  // background.js 148,687 B (145.2 KB), crawler.js 159,090 B (155.4 KB), total of the four 899,932 B (878.8 KB). crawler.js loads only on a LinkedIn job page
  // or a scrape, so it is budgeted but is not on every page. Re-measured on the combined integ7/ext-b branch (with
  // #419/#421/#432/#440/#466/#477/#420/#504/#505 too): content.js 428,326 B (418.3 KB), popup.js 169,900 B (165.9 KB),
  // background.js 151,494 B (147.9 KB), crawler.js 160,370 B (156.6 KB), total of the four 910,090 B (888.8 KB).
  // Measured on the combined integ7/all branch (all ten integ7 lanes: ext-a #429/#450/#500/#423/#425/#460, ext-b,
  // ext-ui's popup cover-letter row), dist-chrome and dist-safari identical: content.js 432,041 B (421.9 KB),
  // popup.js 174,759 B (170.7 KB), background.js 154,517 B (150.9 KB), crawler.js 160,370 B (156.6 KB),
  // total of the four 921,687 B (900.1 KB).
  // Measured on the combined integ9/all branch (integ9/dist-mac: #530 popup "not connected" banner, #533 popup data
  // controls, #535 support links; integ9/dist-ext: #536 vault card, #542 attribution, #528 wording), dist-chrome
  // and dist-safari identical: content.js 432,687 B (422.5 KB), popup.js 183,717 B (179.4 KB), background.js
  // 162,463 B (158.7 KB), crawler.js 160,370 B (156.6 KB), total of the four 939,237 B (917.2 KB). Only the popup.js
  // and total budgets were exceeded, so only those two moved.
  // Measured on integ9/all after merging integ10/b10 (#545 keyed panel cards, #547 neardup) and the PR #550 review
  // fixes (vault revocation, session cleanup that reports failure, quota wording, vaultview.ts), dist-chrome and
  // dist-safari identical: content.js 436,511 B (426.3 KB), popup.js 184,111 B (179.8 KB), background.js 163,692 B
  // (159.9 KB), crawler.js 160,370 B (156.6 KB), total of the four 944,684 B (922.5 KB). Only background.js was over
  // its budget, so only it moved.
  // Measured on integ11/c-ext (#554, #571, #575, #577, #578, #564, #580, #582 and their review fixes; against integ9/all
  // above, content.js grew 6,113 B and background.js 6,112 B), dist-chrome and dist-safari identical: content.js 442,624 B
  // (432.3 KB), popup.js 184,389 B (180.1 KB), background.js 169,804 B (165.8 KB), crawler.js 160,873 B (157.1 KB),
  // total of the four 957,690 B (935.2 KB). Only content.js and the total were over, so only those two moved.
  // Measured on integ13/d-ext (#591 submit outcome reports, #590 drop count kept across worker restarts), dist-chrome
  // and dist-safari identical: content.js 446,217 B (435.8 KB), popup.js 184,486 B (180.2 KB), background.js 172,149 B
  // (168.1 KB), crawler.js 160,873 B (157.1 KB), total of the four 963,725 B (941.1 KB). Only background.js was over
  // (by 117 B), so only it moved.
  // Measured on integ15/e-ui (#603 contrast tokens and forced-colors rules, #602 focus restoration and labels, #605
  // focus-aware dock and tooltip placement; against main 601e9c10 at 963,993 B: #603 +2,246 B, #602 +2,187 B, #605
  // +1,265 B, the frame-focus fix +26 B), dist-chrome and dist-safari identical: content.js 451,290 B (440.7 KB), popup.js 185,092 B (180.8 KB),
  // background.js 172,199 B (168.2 KB), crawler.js 160,890 B (157.1 KB), total of the four 969,471 B (946.7 KB). Only
  // the total was over (by 767 B), so only it moved.
  // Measured after keeping currentJobId in ID_PARAMS and adding the LinkedIn posting fold in applied.ts,
  // dist-chrome and dist-safari identical: content.js 452,077 B (441.5 KB), popup.js 185,761 B (181.4 KB),
  // background.js 172,868 B (168.8 KB), crawler.js 161,422 B (157.6 KB), total of the four 972,128 B (949.3 KB).
  // Only content.js was over (by 493 B), so only it moved.
  // Measured on the combined integ22/all branch (Stitch batch 22: k-mix #670/#674 wrapper combobox helpers, k-pipe,
  // k-eval #675/#681/#686; main at 04e7cafe), dist-chrome and dist-safari identical: content.js 455,159 B (444.5 KB),
  // popup.js 186,581 B (182.2 KB), background.js 177,572 B (173.4 KB), crawler.js 160,677 B (156.9 KB), total of the
  // four 979,989 B (957.0 KB). Only the total was over (by 21 B), so only it moved.
  // Measured on the combined integ23/all branch (Stitch batch 23: l-ext #694 popup Track fields, #700 popup field
  // validation, #702 focus handoff and overflow tabindex; l-pipe and l-mac add no extension code; main at 0ba5d4ed),
  // dist-chrome and dist-safari identical: content.js 456,469 B (445.8 KB), popup.js 192,663 B (188.1 KB),
  // background.js 177,572 B (173.4 KB), crawler.js 160,677 B (156.9 KB), total of the four 987,381 B (964.2 KB).
  // Only popup.js was over (by 151 B), so only it moved.
  // Measured after adding explicit step advance (decideAdvance, Next step panel action), unified SPA step-change
  // detection, step-scoped upload resets, and cross-portal stepInfo extraction, dist-chrome and dist-safari identical:
  // content.js 464,193 B (453.3 KB), popup.js 192,795 B (188.3 KB), background.js 177,994 B (173.8 KB),
  // crawler.js 160,778 B (157.0 KB), total of the four 995,760 B (972.4 KB).
  // Measured after unifying portal sign-in onto credentials.ts and restoring multi-step flow orchestration and
  // reconcileDynamicHostScripts into background.ts (dropped by 0ddc9887), dist-chrome and dist-safari identical:
  // content.js 536,367 B (523.8 KB), popup.js 212,601 B (207.6 KB), background.js 226,564 B (221.3 KB),
  // crawler.js 162,509 B (158.7 KB), total of the four 1,138,041 B (1,111.4 KB). Only background.js was over, so only it moved.
  // Each ceiling is the measurement plus ~8 KB, rounded up to a whole KB; the total is the measured total plus ~10 KB.
  "content.js": 536 * KB,
  "popup.js": 216 * KB,
  "background.js": 230 * KB,
  "crawler.js": 168 * KB,
};
const TOTAL_BUDGET_BYTES = 1132 * KB;

/** Distinctive markers from src/store.ts and src/nativeport.ts (must stay in background.js only). */
const STORE_NATIVE_MARKERS = [
  "sendNativeMessage",
  "connectNative",
  "Mac app unreachable:",
];

/** Distinctive markers from crawler/scraper/linkedin/joblist/ingest modules (must stay in crawler.js, not content.js). */
const CRAWLER_MARKERS = [
  "jobs-search-results__list-item",
  "job-card-container",
  "Scraped jobs",
  "ingestJobs",
];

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
      expect(files).toEqual(expect.arrayContaining(["background.js", "content-boot.js", "content.js", "crawler.js", "popup.js", "picker.js"]));
      for (const f of files) {
        const bytes = readFileSync(join(root, dist, f));
        const high = bytes.findIndex(b => b > 0x7f);
        expect({ f, high }).toEqual({ f, high: -1 });
        expect({ f, err: parseAs1252(bytes) }).toEqual({ f, err: null });
      }
    });

    test(`${dist} minified bundles stay under size ceilings`, () => {
      // One owner for the per-bundle ceilings: BUDGET_BYTES above. A second table here drifted (background.js
      // stayed at 160 KB after BUDGET_BYTES moved to 168 KB) and failed CI on #550. Only the boot stub is extra.
      const limits: Record<string, number> = { ...BUDGET_BYTES, "content-boot.js": 2 * KB };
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

    test(`${dist} content.js and popup.js contain no store.ts or nativeport.ts code`, () => {
      for (const file of ["content.js", "popup.js"]) {
        const code = readFileSync(join(root, dist, file), "utf8");
        for (const marker of STORE_NATIVE_MARKERS) {
          expect({ file, marker, found: code.includes(marker) }).toEqual({ file, marker, found: false });
        }
      }
      // Sanity check: background.js still contains store/nativeport code so the check above is non-vacuous.
      const background = readFileSync(join(root, dist, "background.js"), "utf8");
      for (const marker of STORE_NATIVE_MARKERS) {
        expect(background).toContain(marker);
      }
    });

    test(`${dist} content.js contains no crawler, scraper, joblist, or ingest code`, () => {
      const content = readFileSync(join(root, dist, "content.js"), "utf8");
      for (const marker of CRAWLER_MARKERS) {
        expect({ file: "content.js", marker, found: content.includes(marker) }).toEqual({ file: "content.js", marker, found: false });
      }
      // Sanity check: crawler.js contains these markers so the check above is non-vacuous.
      const crawler = readFileSync(join(root, dist, "crawler.js"), "utf8");
      for (const marker of CRAWLER_MARKERS) {
        expect(crawler).toContain(marker);
      }
    });
  }

  test("the default build is untouched by --store: dist-chrome keeps crawler.js, the key and unlimitedStorage", () => {
    const manifest = JSON.parse(readFileSync(join(root, "dist-chrome", "manifest.json"), "utf8")) as { key?: string; permissions: string[] };
    expect(typeof manifest.key).toBe("string");
    expect(manifest.permissions).toContain("unlimitedStorage");
    expect(existsSync(join(root, "dist-chrome", "crawler.js"))).toBe(true);
    expect(readFileSync(join(root, "dist-chrome", "popup.html"), "utf8")).toContain('id="tab-scraper"');
  });

  test("store-build-owner: no other test file runs the default build", () => {
    // A default build is build.ts run without --store; it deletes and rewrites dist-chrome, dist-safari and dist-test.
    const testDir = import.meta.dir;
    const owners = readdirSync(testDir)
      .filter(f => f.endsWith(".test.ts") && f !== "bundle-ascii.test.ts") // live.ts is a manual harness, never run by `bun test`
      .filter(f => {
        const src = readFileSync(join(testDir, f), "utf8");
        const runs = [...src.matchAll(/\["run",\s*join\(root,\s*"build\.ts"\)([^\]]*)\]/g)];
        return runs.some(m => !m[1]!.includes('"--store"'));
      });
    expect(owners).toEqual([]);
  });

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
