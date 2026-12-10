// Regression guard for minified extension bundles and narrowed manifest all_frames.
// Runs extension/build.ts in isolated temp directories (VANI_DIST_ROOT) so parallel test runs
// never race with bundle-ascii.test.ts or leave unminified output in dist-chrome/ or dist-safari/.
import { afterAll, describe, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const root = join(import.meta.dir, "..");
const KIB = 1024;

const MAX_BYTES = {
  "content.js": 520 * KIB,
  "popup.js": 370 * KIB,
  "background.js": 170 * KIB,
} as const;
const MAX_TOTAL_BYTES = 1060 * KIB;
const MIN_REDUCTION_RATIO = 0.4;

const WORKDAY_MATCHES = [
  "https://*.myworkdayjobs.com/*",
  "https://*.myworkdaysite.com/*",
];

const EMBEDDABLE_MATCHES = [
  "https://boards.greenhouse.io/*",
  "https://job-boards.greenhouse.io/*",
  "https://jobs.lever.co/*",
  "https://jobs.eu.lever.co/*",
  "https://jobs.ashbyhq.com/*",
  "https://jobs.smartrecruiters.com/*",
  "https://apply.workable.com/*",
  "https://*.icims.com/*",
  "https://*.bamboohr.com/*",
  "https://jobs.jobvite.com/*",
];

interface ContentScriptEntry {
  matches: string[];
  js: string[];
  run_at: string;
  all_frames: boolean;
}

interface BuiltManifest {
  permissions: string[];
  host_permissions?: unknown;
  web_accessible_resources?: unknown;
  content_scripts: ContentScriptEntry[];
}

function runBuild(distRoot: string, unminified: boolean) {
  const env: Record<string, string | undefined> = { ...process.env, VANI_DIST_ROOT: distRoot };
  if (unminified) env.VANI_UNMINIFIED = "1";
  else delete env.VANI_UNMINIFIED;
  return spawnSync(process.execPath, ["run", join(root, "build.ts")], {
    encoding: "utf8",
    timeout: 120_000,
    env,
  });
}

function bundleSizes(distDir: string): Record<keyof typeof MAX_BYTES, number> {
  return {
    "content.js": statSync(join(distDir, "content.js")).size,
    "popup.js": statSync(join(distDir, "popup.js")).size,
    "background.js": statSync(join(distDir, "background.js")).size,
  };
}

describe("bundle size and manifest all_frames regression", () => {
  const minRoot = mkdtempSync(join(tmpdir(), "vani-ext-min-"));
  const unminRoot = mkdtempSync(join(tmpdir(), "vani-ext-unmin-"));
  const minBuild = runBuild(minRoot, false);
  const unminBuild = runBuild(unminRoot, true);

  afterAll(() => {
    rmSync(minRoot, { recursive: true, force: true });
    rmSync(unminRoot, { recursive: true, force: true });
  });

  test("default minified build and VANI_UNMINIFIED=1 debug build both succeed", () => {
    expect(minBuild.error).toBeUndefined();
    expect(minBuild.status).toBe(0);
    expect(unminBuild.error).toBeUndefined();
    expect(unminBuild.status).toBe(0);
  });

  for (const dist of ["dist-chrome", "dist-safari"]) {
    test(`${dist} minified bundles stay under size ceilings and shrink by >= 40% vs VANI_UNMINIFIED=1`, () => {
      const minSizes = bundleSizes(join(minRoot, dist));
      const unminSizes = bundleSizes(join(unminRoot, dist));

      for (const [file, maxBytes] of Object.entries(MAX_BYTES) as Array<[keyof typeof MAX_BYTES, number]>) {
        expect(minSizes[file]).toBeLessThanOrEqual(maxBytes);
        expect(minSizes[file]).toBeLessThan(unminSizes[file]);
      }

      const minTotal = minSizes["content.js"] + minSizes["popup.js"] + minSizes["background.js"];
      const unminTotal = unminSizes["content.js"] + unminSizes["popup.js"] + unminSizes["background.js"];
      expect(minTotal).toBeLessThanOrEqual(MAX_TOTAL_BYTES);
      expect(1 - minTotal / unminTotal).toBeGreaterThanOrEqual(MIN_REDUCTION_RATIO);
    });

    test(`${dist}/manifest.json narrows all_frames to embeddable hosts with unchanged permissions`, () => {
      const manifest = JSON.parse(readFileSync(join(minRoot, dist, "manifest.json"), "utf8")) as BuiltManifest;
      expect(manifest.host_permissions).toBeUndefined();
      expect(manifest.web_accessible_resources).toBeUndefined();
      expect(manifest.permissions).toEqual(["storage", "unlimitedStorage", "activeTab", "scripting", "nativeMessaging"]);

      expect(manifest.content_scripts).toHaveLength(2);
      const topOnly = manifest.content_scripts.find(entry => entry.all_frames === false);
      const embeddable = manifest.content_scripts.find(entry => entry.all_frames === true);
      expect(topOnly).toBeDefined();
      expect(embeddable).toBeDefined();

      expect(topOnly!.matches).toEqual(WORKDAY_MATCHES);
      expect(topOnly!.js).toEqual(["content.js"]);
      expect(topOnly!.run_at).toBe("document_idle");

      expect(embeddable!.matches).toEqual(EMBEDDABLE_MATCHES);
      expect(embeddable!.js).toEqual(["content.js"]);
      expect(embeddable!.run_at).toBe("document_idle");
    });
  }
});
