// The release version lives in three files that ship together: the app's and the Safari extension's Info.plist and the
// web extension manifest. release.sh compares the tag with App-Info.plist only, so a bump that misses one file would
// ship a Safari extension or a Chrome build that reports another version. Ports the drift check of #697 without its
// version.json / sync script.
import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

const repo = join(import.meta.dir, "..", "..");

/** The string value of a top-level plist key, or null when the key or its <string> is missing. */
function plistString(xml: string, key: string): string | null {
  const m = xml.match(new RegExp(`<key>${key}</key>\\s*<string>([^<]*)</string>`));
  return m ? m[1]! : null;
}

describe("version agreement across shipped bundles", () => {
  const app = readFileSync(join(repo, "macos", "Support", "App-Info.plist"), "utf8");
  const ext = readFileSync(join(repo, "macos", "Support", "Extension-Info.plist"), "utf8");
  const manifest = JSON.parse(readFileSync(join(repo, "extension", "static", "manifest.json"), "utf8")) as { version?: unknown };

  test("App-Info.plist, Extension-Info.plist and manifest.json carry one marketing version", () => {
    const appVersion = plistString(app, "CFBundleShortVersionString");
    expect(appVersion).toMatch(/^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/);
    expect(plistString(ext, "CFBundleShortVersionString")).toBe(appVersion);
    expect(manifest.version).toBe(appVersion);
  });

  test("the app and the Safari extension carry one build number", () => {
    const build = plistString(app, "CFBundleVersion");
    expect(build).toMatch(/^[1-9][0-9]*$/);
    expect(plistString(ext, "CFBundleVersion")).toBe(build);
  });

  test("plistString reads only the named key and reports a missing one", () => {
    const xml = "<dict><key>CFBundleVersion</key>\n\t<string>7</string><key>CFBundleShortVersionString</key><string>1.2.3</string></dict>";
    expect(plistString(xml, "CFBundleVersion")).toBe("7");
    expect(plistString(xml, "CFBundleShortVersionString")).toBe("1.2.3");
    expect(plistString(xml, "CFBundleName")).toBeNull();
    expect(plistString("<dict><key>CFBundleVersion</key><integer>7</integer></dict>", "CFBundleVersion")).toBeNull();
  });
});
