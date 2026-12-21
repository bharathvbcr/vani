// Verifies the dedicated Chrome Web Store autofill-only build (`bun run build.ts --store`):
// - dist-chrome-store/manifest.json omits `key` and `unlimitedStorage`, and adds no extra permissions or hosts.
// - dist-chrome-store/ JS bundles and popup.html contain zero scraping/crawling code or UI, and no crawler.js ships.
// - dist-chrome-store.zip is produced alongside dist-chrome-store/.
// It runs only `build.ts --store`, which writes nothing but dist-chrome-store/ and its zip, so it cannot overlap the
// default build that bundle-ascii.test.ts owns.
import { describe, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { existsSync, readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";
import { OPTIONAL_HOST_PATTERNS, STATIC_HOST_PATTERNS } from "../src/hostregistry";
import { MAX_MANIFEST_DESCRIPTION_LENGTH, MAX_MANIFEST_NAME_LENGTH, validateManifest } from "../build";

const root = join(import.meta.dir, "..");
const repo = join(root, "..");
const storeDir = join(root, "dist-chrome-store");
const storeZip = join(root, "dist-chrome-store.zip");
const complianceScript = join(repo, "scripts", "compliance.sh");

const FORBIDDEN_MARKERS = [
  "scrapeLinkedInPage",
  "scrapeIndeed",
  "DEFAULT_LINKEDIN_PAGES",
  "crawlListing",
  "readLinkedInDetail",
  "Scrape Jobs",
  "Crawl all pages",
  "scraper-crawl",
];

describe("Chrome Web Store autofill-only build", () => {
  const built = spawnSync(process.execPath, ["run", join(root, "build.ts"), "--store"], {
    encoding: "utf8",
    timeout: 120_000,
  });

  test("store build succeeds and creates dist-chrome-store.zip", () => {
    expect(built.error).toBeUndefined();
    expect(built.status).toBe(0);
    expect(existsSync(storeDir)).toBe(true);
    expect(existsSync(storeZip)).toBe(true);
    expect(statSync(storeZip).size).toBeGreaterThan(1024);
  });

  test("store manifest omits key and unlimitedStorage and adds no extra permissions or hosts", () => {
    const baseManifest = JSON.parse(readFileSync(join(root, "static/manifest.json"), "utf8")) as {
      name: string;
      description: string;
      host_permissions: string[];
      optional_host_permissions?: string[];
      content_scripts: Array<{ matches: string[] }>;
    };
    const manifest = JSON.parse(readFileSync(join(storeDir, "manifest.json"), "utf8")) as {
      key?: unknown;
      name: string;
      description: string;
      permissions: string[];
      host_permissions: string[];
      optional_host_permissions?: string[];
      content_scripts: Array<{ matches: string[] }>;
      background?: { service_worker?: string };
    };

    expect("key" in manifest).toBe(false);
    expect(manifest.permissions).not.toContain("unlimitedStorage");
    expect(manifest.permissions).toEqual(["storage", "activeTab", "scripting", "nativeMessaging"]);
    expect(manifest.host_permissions).toEqual(baseManifest.host_permissions);
    expect(manifest.host_permissions).toEqual([...STATIC_HOST_PATTERNS]);
    expect(manifest.content_scripts[0]?.matches).toEqual([...STATIC_HOST_PATTERNS]);
    expect(manifest.optional_host_permissions).toEqual([...OPTIONAL_HOST_PATTERNS]);
    expect(manifest.host_permissions).not.toContain("<all_urls>");
    expect(manifest.host_permissions).not.toContain("https://*/*");
    expect(manifest.background?.service_worker).toBe("background.js");
    expect(existsSync(join(storeDir, "chrome-key.json"))).toBe(false);
    expect(existsSync(join(storeDir, "crawler.js"))).toBe(false);

    expect(typeof manifest.name).toBe("string");
    expect(manifest.name.trim().length).toBeGreaterThan(0);
    expect(manifest.name.length).toBeLessThanOrEqual(MAX_MANIFEST_NAME_LENGTH);

    expect(typeof manifest.description).toBe("string");
    expect(manifest.description.trim().length).toBeGreaterThan(0);
    expect(manifest.description.length).toBeLessThanOrEqual(MAX_MANIFEST_DESCRIPTION_LENGTH);
    expect(manifest.description).toBe(baseManifest.description);

    const plist = readFileSync(join(repo, "macos/Support/Extension-Info.plist"), "utf8");
    const plistMatch = plist.match(/<key>NSHumanReadableDescription<\/key>\s*<string>([^<]*)<\/string>/);
    expect(plistMatch?.[1]).toBe(manifest.description);
  });

  test("validateManifest enforces name and description store length limits", () => {
    const ok = { name: "a".repeat(MAX_MANIFEST_NAME_LENGTH), description: "b".repeat(MAX_MANIFEST_DESCRIPTION_LENGTH), permissions: [] };
    expect(() => validateManifest(ok)).not.toThrow();

    expect(() => validateManifest({ ...ok, name: "" })).toThrow(/manifest\.name/);
    expect(() => validateManifest({ ...ok, name: "   " })).toThrow(/manifest\.name/);
    expect(() => validateManifest({ ...ok, name: "a".repeat(MAX_MANIFEST_NAME_LENGTH + 1) })).toThrow(/manifest\.name/);
    expect(() => validateManifest({ ...ok, name: "a".repeat(MAX_MANIFEST_NAME_LENGTH) + " " })).toThrow(/manifest\.name/);

    expect(() => validateManifest({ ...ok, description: "" })).toThrow(/manifest\.description/);
    expect(() => validateManifest({ ...ok, description: "   " })).toThrow(/manifest\.description/);
    expect(() => validateManifest({ ...ok, description: "b".repeat(MAX_MANIFEST_DESCRIPTION_LENGTH + 1) })).toThrow(/manifest\.description/);
    expect(() => validateManifest({ ...ok, description: "b".repeat(MAX_MANIFEST_DESCRIPTION_LENGTH) + " " })).toThrow(/manifest\.description/);
  });

  test("store bundles contain zero scraping or multi-page crawling references and are ASCII-only", () => {
    const jsFiles = readdirSync(storeDir).filter(f => f.endsWith(".js"));
    expect(jsFiles).toEqual(expect.arrayContaining(["background.js", "content-boot.js", "content.js", "popup.js", "picker.js"]));

    for (const file of jsFiles) {
      const bytes = readFileSync(join(storeDir, file));
      const high = bytes.findIndex(b => b > 0x7f);
      expect({ file, high }).toEqual({ file, high: -1 });
      const text = bytes.toString("utf8");
      for (const marker of FORBIDDEN_MARKERS) {
        expect({ file, marker, found: text.includes(marker) }).toEqual({ file, marker, found: false });
      }
    }
  });

  test("store popup.html strips scraper tab and quick action UI", () => {
    const html = readFileSync(join(storeDir, "popup.html"), "utf8");
    expect(html).not.toContain('id="tab-btn-scraper"');
    expect(html).not.toContain('id="tab-scraper"');
    expect(html).not.toContain('id="btn-goto-scraper"');
    expect(html).not.toContain("Scrape this page");
    expect(html).not.toContain("Crawl all");
    // Everything else the popup needs is still there (fill, answers, settings).
    expect(html).toContain('id="tab-btn-answers"');
  });

  test("store build and zip ship byte-identical LICENSE and NOTICE files", () => {
    for (const noticeFile of ["LICENSE", "NOTICE"]) {
      const expected = readFileSync(join(repo, noticeFile));
      const inDir = readFileSync(join(storeDir, noticeFile));
      expect(inDir.equals(expected)).toBe(true);

      const unzipped = spawnSync("unzip", ["-p", storeZip, noticeFile], { timeout: 30_000 });
      expect(unzipped.error).toBeUndefined();
      expect(unzipped.status).toBe(0);
      expect(Buffer.from(unzipped.stdout).equals(expected)).toBe(true);
    }

    const check = spawnSync("bash", [complianceScript, "verify-store-extension"], {
      encoding: "utf8",
      timeout: 30_000,
    });
    expect(check.error).toBeUndefined();
    expect(check.status, `${check.stdout}${check.stderr}`).toBe(0);
  });

  // The default build's side of this (dist-chrome keeps crawler.js, the key and unlimitedStorage) is asserted in
  // bundle-ascii.test.ts, the one owner of the default build: a second default build here could remove dist-chrome
  // while that suite reads it under `bun test --parallel`. This file builds only dist-chrome-store.
});
