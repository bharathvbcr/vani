import { describe, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import {
  APP_INFO_PLIST_PATH,
  EXTENSION_INFO_PLIST_PATH,
  EXTENSION_MANIFEST_PATH,
  VANI_ROOT,
  VERSION_PATH,
  loadVersion,
  validateVersion,
} from "../../scripts/sync-version.mjs";

const SYNC_SCRIPT = resolve(VANI_ROOT, "scripts/sync-version.mjs");

function makeTempRepo(): string {
  const dir = mkdtempSync(join(tmpdir(), "vani-version-sync-"));
  mkdirSync(join(dir, "scripts"), { recursive: true });
  mkdirSync(join(dir, "macos/Support"), { recursive: true });
  mkdirSync(join(dir, "extension/static"), { recursive: true });

  writeFileSync(join(dir, "scripts/sync-version.mjs"), readFileSync(SYNC_SCRIPT, "utf8"), "utf8");
  writeFileSync(join(dir, "version.json"), readFileSync(VERSION_PATH, "utf8"), "utf8");
  writeFileSync(join(dir, "macos/Support/App-Info.plist"), readFileSync(APP_INFO_PLIST_PATH, "utf8"), "utf8");
  writeFileSync(
    join(dir, "macos/Support/Extension-Info.plist"),
    readFileSync(EXTENSION_INFO_PLIST_PATH, "utf8"),
    "utf8",
  );
  writeFileSync(
    join(dir, "extension/static/manifest.json"),
    readFileSync(EXTENSION_MANIFEST_PATH, "utf8"),
    "utf8",
  );
  return dir;
}

function runSync(root: string, ...args: string[]) {
  return spawnSync("node", [join(root, "scripts/sync-version.mjs"), ...args], {
    encoding: "utf8",
    timeout: 30_000,
  });
}

describe("single-source version sync (scripts/sync-version.mjs)", () => {
  test("repository version files are in sync with version.json", () => {
    const version = loadVersion(VERSION_PATH);
    expect(version.marketingVersion).toMatch(/^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/);
    expect(version.buildNumber).toMatch(/^[1-9][0-9]*$/);

    const res = runSync(VANI_ROOT, "--check");
    expect(res.error).toBeUndefined();
    expect(res.status).toBe(0);
    expect(res.stdout).toContain(`v${version.marketingVersion}`);
  });

  test("write mode syncs all three target files while preserving exact XML and JSON formatting", () => {
    const tmp = makeTempRepo();
    try {
      const origAppPlist = readFileSync(join(tmp, "macos/Support/App-Info.plist"), "utf8");
      const origExtPlist = readFileSync(join(tmp, "macos/Support/Extension-Info.plist"), "utf8");
      const origManifest = readFileSync(join(tmp, "extension/static/manifest.json"), "utf8");

      writeFileSync(
        join(tmp, "version.json"),
        JSON.stringify({ marketingVersion: "2.4.1", buildNumber: "42" }, null, 2) + "\n",
        "utf8",
      );

      const writeRes = runSync(tmp);
      expect(writeRes.error).toBeUndefined();
      expect(writeRes.status).toBe(0);

      const newAppPlist = readFileSync(join(tmp, "macos/Support/App-Info.plist"), "utf8");
      const newExtPlist = readFileSync(join(tmp, "macos/Support/Extension-Info.plist"), "utf8");
      const newManifest = readFileSync(join(tmp, "extension/static/manifest.json"), "utf8");

      // Only the version strings changed; indentation, tabs, key order, and inline JSON arrays are preserved.
      expect(newAppPlist).toBe(
        origAppPlist
          .replace(
            "<key>CFBundleShortVersionString</key>\n\t<string>0.1.0</string>",
            "<key>CFBundleShortVersionString</key>\n\t<string>2.4.1</string>",
          )
          .replace(
            "<key>CFBundleVersion</key>\n\t<string>1</string>",
            "<key>CFBundleVersion</key>\n\t<string>42</string>",
          ),
      );
      expect(newExtPlist).toBe(
        origExtPlist
          .replace(
            "<key>CFBundleShortVersionString</key>\n\t<string>0.1.0</string>",
            "<key>CFBundleShortVersionString</key>\n\t<string>2.4.1</string>",
          )
          .replace(
            "<key>CFBundleVersion</key>\n\t<string>1</string>",
            "<key>CFBundleVersion</key>\n\t<string>42</string>",
          ),
      );
      expect(newManifest).toBe(origManifest.replace('"version": "0.1.0"', '"version": "2.4.1"'));

      const checkRes = runSync(tmp, "--check");
      expect(checkRes.status).toBe(0);
    } finally {
      rmSync(tmp, { recursive: true, force: true });
    }
  });

  test("--check exits non-zero with drifting file path and does not modify files", () => {
    const cases: Array<{
      name: string;
      relPath: string;
      mutate: (content: string) => string;
    }> = [
      {
        name: "App-Info.plist CFBundleShortVersionString drift",
        relPath: "macos/Support/App-Info.plist",
        mutate: (s) => s.replace("<string>0.1.0</string>", "<string>9.9.9</string>"),
      },
      {
        name: "App-Info.plist CFBundleVersion drift",
        relPath: "macos/Support/App-Info.plist",
        mutate: (s) =>
          s.replace(
            "<key>CFBundleVersion</key>\n\t<string>1</string>",
            "<key>CFBundleVersion</key>\n\t<string>99</string>",
          ),
      },
      {
        name: "Extension-Info.plist CFBundleShortVersionString drift",
        relPath: "macos/Support/Extension-Info.plist",
        mutate: (s) => s.replace("<string>0.1.0</string>", "<string>8.8.8</string>"),
      },
      {
        name: "Extension-Info.plist CFBundleVersion drift",
        relPath: "macos/Support/Extension-Info.plist",
        mutate: (s) =>
          s.replace(
            "<key>CFBundleVersion</key>\n\t<string>1</string>",
            "<key>CFBundleVersion</key>\n\t<string>77</string>",
          ),
      },
      {
        name: "extension/static/manifest.json version drift",
        relPath: "extension/static/manifest.json",
        mutate: (s) => s.replace('"version": "0.1.0"', '"version": "7.7.7"'),
      },
    ];

    for (const c of cases) {
      const tmp = makeTempRepo();
      try {
        const targetPath = join(tmp, c.relPath);
        const drifted = c.mutate(readFileSync(targetPath, "utf8"));
        writeFileSync(targetPath, drifted, "utf8");

        const res = runSync(tmp, "--check");
        expect({ case: c.name, status: res.status }).not.toEqual({ case: c.name, status: 0 });
        expect(res.stderr).toContain(c.relPath);
        expect(res.stderr).toContain("node scripts/sync-version.mjs");
        // --check must never mutate the drifted file.
        expect(readFileSync(targetPath, "utf8")).toBe(drifted);
      } finally {
        rmSync(tmp, { recursive: true, force: true });
      }
    }
  });

  test("validateVersion rejects malformed marketingVersion or buildNumber", () => {
    expect(() => validateVersion({ marketingVersion: "v0.1.0", buildNumber: "1" })).toThrow();
    expect(() => validateVersion({ marketingVersion: "01.0.0", buildNumber: "1" })).toThrow();
    expect(() => validateVersion({ marketingVersion: "0.1", buildNumber: "1" })).toThrow();
    expect(() => validateVersion({ marketingVersion: "0.1.0", buildNumber: "0" })).toThrow();
    expect(() => validateVersion({ marketingVersion: "0.1.0", buildNumber: "-1" })).toThrow();
    expect(() => validateVersion({ marketingVersion: "0.1.0", buildNumber: 1 as unknown as string })).toThrow();
  });

  test("bundle.sh and release.sh enforce sync-version.mjs --check and mas uses --store-safari", () => {
    const bundleSh = readFileSync(resolve(VANI_ROOT, "macos/scripts/bundle.sh"), "utf8");
    expect(bundleSh).toContain('node "$VANI/scripts/sync-version.mjs" --check');
    expect(bundleSh).toContain('bun run "$VANI/extension/build.ts" --store-safari');
    expect(bundleSh).toContain('SAFARI_EXT_DIR="$VANI/extension/dist-safari-store"');
    expect(bundleSh).toContain('SAFARI_EXT_DIR="$VANI/extension/dist-safari"');
    expect(bundleSh).toContain('cp -R "$SAFARI_EXT_DIR/." "$APPEX/Contents/Resources/"');

    const releaseSh = readFileSync(resolve(VANI_ROOT, "scripts/release.sh"), "utf8");
    expect(releaseSh).toContain('node "$ROOT/scripts/sync-version.mjs" --check');
    expect(releaseSh).toContain("version-unsynced");
  });
});
