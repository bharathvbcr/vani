// Verifies the dedicated store autofill-only builds (`bun run build.ts --store` and `--store-safari`):
// - dist-chrome-store/manifest.json omits `key` and `unlimitedStorage`, and adds no extra permissions or hosts.
// - dist-chrome-store/ JS bundles and popup.html contain zero scraping/crawling code or UI, and no crawler.js ships.
// - dist-chrome-store.zip is produced alongside dist-chrome-store/.
// - dist-safari-store/ omits `key`, `unlimitedStorage`, `crawler.js`, scraping code, and scraper popup UI,
//   sets Safari `background: { scripts: ["background.js"] }`, copies LICENSE and NOTICE, and is ASCII-only / windows-1252 parseable.
// Both flags write only their own store output directories, so they cannot overlap the default build that bundle-ascii.test.ts owns.
import { describe, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { existsSync, readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";

const root = join(import.meta.dir, "..");
const repoRoot = join(root, "..");
const storeDir = join(root, "dist-chrome-store");
const storeZip = join(root, "dist-chrome-store.zip");
const safariStoreDir = join(root, "dist-safari-store");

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

/** Parse `bytes` as windows-1252 text, the way Safari reads a script with no charset; returns the error, if any. */
function parseAs1252(bytes: Uint8Array): string | null {
  try {
    new Function(new TextDecoder("windows-1252").decode(bytes));
    return null;
  } catch (e) {
    return String(e);
  }
}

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
      host_permissions: string[];
    };
    const manifest = JSON.parse(readFileSync(join(storeDir, "manifest.json"), "utf8")) as {
      key?: unknown;
      permissions: string[];
      host_permissions: string[];
      background?: { service_worker?: string };
    };

    expect("key" in manifest).toBe(false);
    expect(manifest.permissions).not.toContain("unlimitedStorage");
    expect(manifest.permissions).toEqual(["storage", "activeTab", "scripting", "nativeMessaging"]);
    expect(manifest.host_permissions).toEqual(baseManifest.host_permissions);
    expect(manifest.host_permissions.length).toBe(18);
    expect(manifest.background?.service_worker).toBe("background.js");
    expect(existsSync(join(storeDir, "chrome-key.json"))).toBe(false);
    expect(existsSync(join(storeDir, "crawler.js"))).toBe(false);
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

  // The default build's side of this (dist-chrome keeps crawler.js, the key and unlimitedStorage) is asserted in
  // bundle-ascii.test.ts, the one owner of the default build: a second default build here could remove dist-chrome
  // while that suite reads it under `bun test --parallel`. This file builds only dist-chrome-store and dist-safari-store.
});

describe("Safari Mac App Store autofill-only build", () => {
  const built = spawnSync(process.execPath, ["run", join(root, "build.ts"), "--store-safari"], {
    encoding: "utf8",
    timeout: 120_000,
  });

  test("safari store build succeeds and copies LICENSE and NOTICE", () => {
    expect(built.error).toBeUndefined();
    expect(built.status).toBe(0);
    expect(existsSync(safariStoreDir)).toBe(true);
    for (const notice of ["LICENSE", "NOTICE"]) {
      expect(existsSync(join(safariStoreDir, notice))).toBe(true);
      expect(readFileSync(join(safariStoreDir, notice), "utf8")).toBe(readFileSync(join(repoRoot, notice), "utf8"));
    }
  });

  test("safari store manifest omits key and unlimitedStorage, uses background.scripts, and omits crawler.js", () => {
    const baseManifest = JSON.parse(readFileSync(join(root, "static/manifest.json"), "utf8")) as {
      host_permissions: string[];
    };
    const manifest = JSON.parse(readFileSync(join(safariStoreDir, "manifest.json"), "utf8")) as {
      key?: unknown;
      permissions: string[];
      host_permissions: string[];
      background?: { scripts?: string[]; service_worker?: string };
    };

    expect("key" in manifest).toBe(false);
    expect(manifest.permissions).not.toContain("unlimitedStorage");
    expect(manifest.permissions).toEqual(["storage", "activeTab", "scripting", "nativeMessaging"]);
    expect(manifest.host_permissions).toEqual(baseManifest.host_permissions);
    expect(manifest.host_permissions.length).toBe(18);
    expect(manifest.background).toEqual({ scripts: ["background.js"] });
    expect(existsSync(join(safariStoreDir, "chrome-key.json"))).toBe(false);
    expect(existsSync(join(safariStoreDir, "crawler.js"))).toBe(false);
  });

  test("safari store bundles contain zero scraping markers, are ASCII-only, and parse under windows-1252", () => {
    const jsFiles = readdirSync(safariStoreDir).filter(f => f.endsWith(".js"));
    expect(jsFiles).toEqual(expect.arrayContaining(["background.js", "content-boot.js", "content.js", "popup.js", "picker.js"]));
    expect(jsFiles).not.toContain("crawler.js");

    for (const file of jsFiles) {
      const bytes = readFileSync(join(safariStoreDir, file));
      const high = bytes.findIndex(b => b > 0x7f);
      expect({ file, high }).toEqual({ file, high: -1 });
      expect({ file, err: parseAs1252(bytes) }).toEqual({ file, err: null });
      const text = bytes.toString("utf8");
      for (const marker of FORBIDDEN_MARKERS) {
        expect({ file, marker, found: text.includes(marker) }).toEqual({ file, marker, found: false });
      }
    }
  });

  test("safari store popup.html strips scraper tab and quick action UI", () => {
    const html = readFileSync(join(safariStoreDir, "popup.html"), "utf8");
    expect(html).not.toContain('id="tab-btn-scraper"');
    expect(html).not.toContain('id="tab-scraper"');
    expect(html).not.toContain('id="btn-goto-scraper"');
    expect(html).not.toContain("Scrape this page");
    expect(html).not.toContain("Crawl all");
    expect(html).toContain('id="tab-btn-answers"');
  });
});
