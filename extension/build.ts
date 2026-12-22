// Build the extension with Bun (no runtime dependencies; the one devDependency, typescript, is only for
// scripts/typecheck.sh and is never bundled or copied):
//   bun run /Users/bharath/Code/apps/Vani/extension/build.ts
// Pass --unminified (or set VANI_UNMINIFIED=1) for unminified local debugging builds.
// Writes dist-chrome/ (load unpacked in Chrome), dist-safari/ (input for the
// Safari web extension converter / Xcode project) and dist-test/ (DOM test page).
// Pass --store to build ONLY dist-chrome-store/ and dist-chrome-store.zip instead: an autofill-only bundle for a
// Chrome Web Store listing (no manifest `key`, no `unlimitedStorage`, no crawler.js, scraping UI stripped). It is
// an additional, opt-in output: the default build above is unchanged and is what macos/scripts/bundle.sh ships.
import { cp, mkdir, readdir, rm } from "node:fs/promises";
import { basename, dirname, join } from "node:path";
import { injectHtmlTokens } from "./src/tokens";

const root = import.meta.dir;
const unminified = process.argv.includes("--unminified") || process.env.VANI_UNMINIFIED === "1";
const storeOnly = process.argv.includes("--store");

/** Longest a git call for the build id may take; past it the id is "" and the build goes on. */
const BUILD_ID_MS = 5000;

/** YYYYMMDD-<sha7> (UTC date of the build, short commit), or "" when git cannot say. Never fails the build. */
async function buildId(): Promise<string> {
  try {
    const p = Bun.spawn(["git", "-C", root, "rev-parse", "--short=7", "HEAD"], { stdout: "pipe", stderr: "ignore", timeout: BUILD_ID_MS, killSignal: "SIGKILL" });
    const sha = (await new Response(p.stdout).text()).trim();
    if (await p.exited !== 0 || !/^[0-9a-f]{7}$/.test(sha)) return "";
    return `${new Date().toISOString().slice(0, 10).replaceAll("-", "")}-${sha}`;
  } catch {
    return "";
  }
}
const BUILD_ID = await buildId();
const distChrome = join(root, "dist-chrome");
const distSafari = join(root, "dist-safari");
const distTest = join(root, "dist-test");
const distChromeStore = join(root, "dist-chrome-store");
const distChromeStoreZip = join(root, "dist-chrome-store.zip");
/** Longest the store zip may take; past it the build fails rather than ship a partial archive. */
const ZIP_MS = 60_000;

type Manifest = Record<string, unknown> & { permissions: string[] };

/** Repository files copied into every extension output (the PolyForm Required Notice; see scripts/compliance.sh). */
const NOTICE_FILES = ["LICENSE", "NOTICE"] as const;

/**
 * The store build replaces the scraping and crawling modules the popup imports with stubs that throw, so none of
 * their code ships (content.js already loads them only through crawler.js, which the store build does not emit).
 * A stub that lacks an export the popup imports fails the build ("No matching export"), never the runtime.
 */
const STORE_STUBS: Readonly<Record<string, readonly string[]>> = {
  "scraper.ts": ["boardTotalText", "exportJobsAsCSV", "exportJobsAsJSON", "scrubPageUrl", "skippedText", "unreadText"],
  "crawler.ts": ["sendScrape"],
  "crawlrun.ts": ["isCrawlSendOk", "sendCrawlUrlChunks"],
};

function storeStubPlugin(): Bun.BunPlugin {
  const srcDir = join(root, "src");
  return {
    name: "vani-store-stubs",
    setup(build) {
      build.onLoad({ filter: /(scraper|crawler|crawlrun)\.ts$/ }, args => {
        if (dirname(args.path) !== srcDir) return undefined;
        const names = STORE_STUBS[basename(args.path)];
        if (!names) return undefined;
        return {
          loader: "ts",
          contents: [
            "// Not in the Chrome Web Store build (autofill only).",
            "const off = (): never => { throw new Error(\"Job scraping is not part of this build.\"); };",
            ...names.map(n => `export const ${n} = off;`),
          ].join("\n"),
        };
      });
    },
  };
}

async function bundleEntry(entry: string, outdir: string, minify: boolean, outName?: string, storeBuild = false): Promise<void> {
  const r = await Bun.build({
    entrypoints: [join(root, entry)],
    outdir,
    ...(outName ? { naming: outName } : {}),
    target: "browser",
    format: "iife",
    minify,
    ...(storeBuild ? { plugins: [storeStubPlugin()] } : {}),
    define: { VANI_BUILD_ID: JSON.stringify(BUILD_ID), VANI_STORE_BUILD: JSON.stringify(storeBuild) },
  });
  if (!r.success) {
    for (const log of r.logs) console.error(log);
    throw new Error(`build failed for ${entry}`);
  }
  for (const out of r.outputs) {
    if (out.path.endsWith(".js")) await Bun.write(out.path, asciiOnly(await out.text()));
  }
}

async function bundle(entries: string[], outdir: string, minify: boolean, storeBuild = false): Promise<void> {
  for (const entry of entries) {
    await bundleEntry(entry, outdir, minify, undefined, storeBuild);
  }
}

/** Remove the scraper tab, its panel and the "Scrape this page" quick action from the store build's popup; throws if one is not found. */
function stripStorePopupHtml(html: string): string {
  const cuts: Array<[RegExp, string]> = [
    [/\s*<button class="tab-btn" data-tab="scraper"[\s\S]*?<\/button>/, "scraper tab button"],
    [/\s*<section id="tab-scraper"[\s\S]*?<\/section>/, "scraper panel"],
    [/\s*<button type="button" class="quick-btn" id="btn-goto-scraper"[\s\S]*?<\/button>/, "scrape quick action"],
  ];
  let out = html;
  for (const [re, what] of cuts) {
    if (!re.test(out)) throw new Error(`store build: popup.html has no ${what} to strip`);
    out = out.replace(re, "");
  }
  return out;
}

/**
 * Escape every non-ASCII UTF-16 unit as \uXXXX. Bun turns source escapes back into literal characters, and
 * Safari reads an extension script that has no charset as windows-1252, so `/[̀-ͯ]/` became
 * `/[Ì€-Í¯]/` there ("range out of order in character class") and every other literal was mojibake.
 * The escape means the same thing in strings, templates and regexes (with or without the u flag); only a
 * String.raw template would see it differ, and none of ours holds a non-ASCII character.
 */
function asciiOnly(js: string): string {
  return js.replace(/[^\x00-\x7f]/g, c => `\\u${c.charCodeAt(0).toString(16).padStart(4, "0")}`);
}

async function readJson<T>(rel: string): Promise<T> {
  return (await Bun.file(join(root, rel)).json()) as T;
}

/** Store metadata limits: Chrome Web Store & Safari (ITMS-90862) cap description at 112 chars and name at 45 chars. */
export const MAX_MANIFEST_NAME_LENGTH = 45;
export const MAX_MANIFEST_DESCRIPTION_LENGTH = 112;

/**
 * Validate manifest `name` and `description` against store length limits before writing manifest.json.
 * Rejects missing, non-string, empty/whitespace-only, or over-length values (including trailing whitespace).
 */
export function validateManifest(manifest: Manifest): void {
  for (const [field, max] of [
    ["name", MAX_MANIFEST_NAME_LENGTH],
    ["description", MAX_MANIFEST_DESCRIPTION_LENGTH],
  ] as const) {
    const value = manifest[field];
    if (typeof value !== "string") {
      throw new Error(`manifest.${field} must be a non-empty string (max ${max} characters)`);
    }
    const trimmed = value.trim();
    if (trimmed.length === 0) {
      throw new Error(`manifest.${field} must not be empty`);
    }
    if (value.length > max) {
      throw new Error(`manifest.${field} length ${value.length} exceeds store limit of ${max} characters`);
    }
  }
}

/** Bundle the scripts, copy static/ (minus the key file) and write this target's manifest. */
async function buildTarget(outdir: string, manifest: Manifest, storeBuild = false): Promise<void> {
  validateManifest(manifest);
  await rm(outdir, { recursive: true, force: true });
  await mkdir(outdir, { recursive: true });
  await bundle(["src/content.ts", "src/content-boot.ts", "src/shadow-hook.ts", "src/background.ts", "src/popup.ts", "src/picker.ts"], outdir, !unminified, storeBuild);
  if (!storeBuild) await bundleEntry("src/crawler-entry.ts", outdir, !unminified, "crawler.js");
  const staticDir = join(root, "static");
  await cp(staticDir, outdir, { recursive: true });
  for (const name of await readdir(staticDir)) {
    if (!name.endsWith(".html")) continue;
    const htmlPath = join(outdir, name);
    const html = injectHtmlTokens(await Bun.file(htmlPath).text(), name);
    await Bun.write(htmlPath, storeBuild && name === "popup.html" ? stripStorePopupHtml(html) : html);
  }
  await rm(join(outdir, "chrome-key.json"), { force: true });
  const contentScripts = Array.isArray(manifest.content_scripts)
    ? [
        ...manifest.content_scripts,
        {
          matches: Array.isArray(manifest.host_permissions) ? manifest.host_permissions : [],
          js: ["shadow-hook.js"],
          run_at: "document_start",
          world: "MAIN",
          all_frames: true,
        },
      ]
    : manifest.content_scripts;
  await Bun.write(join(outdir, "manifest.json"), JSON.stringify({ ...manifest, ...(contentScripts ? { content_scripts: contentScripts } : {}) }, null, 2) + "\n");
  // The license's Required Notice travels with every copy (LICENSE, NOTICE); scripts/compliance.sh verifies them.
  for (const name of NOTICE_FILES) await cp(join(root, "..", name), join(outdir, name));
}

/** Zip a directory with the system zip(1), bounded; a failure or timeout fails the build. */
async function zipDirectory(sourceDir: string, zipPath: string): Promise<void> {
  await rm(zipPath, { force: true });
  const p = Bun.spawn(["zip", "-r", "-q", "-X", zipPath, "."], { cwd: sourceDir, stdout: "ignore", stderr: "pipe", timeout: ZIP_MS, killSignal: "SIGKILL" });
  const code = await p.exited;
  if (code !== 0) throw new Error(`zip failed (${code}): ${(await new Response(p.stderr).text()).trim().slice(0, 500)}`);
}

if (import.meta.main) {
  const base = await readJson<Manifest>("static/manifest.json");
  const permissions = [...base.permissions, "nativeMessaging"];

  if (storeOnly) {
    // No `key`: the store assigns the listing's id. No unlimitedStorage: browser-only banks are capped (store.ts).
    const { key: _key, ...rest } = base;
    const storeManifest: Manifest = { ...rest, permissions: permissions.filter(p => p !== "unlimitedStorage"), background: { service_worker: "background.js" } };
    await buildTarget(distChromeStore, storeManifest, true);
    await zipDirectory(distChromeStore, distChromeStoreZip);
    console.log(`built ${distChromeStore} and ${distChromeStoreZip}${unminified ? " (unminified)" : ""}`);
    process.exit(0);
  }

  const { key } = await readJson<{ key: string; id: string }>("static/chrome-key.json");
  if (typeof key !== "string" || key.length < 100) throw new Error("static/chrome-key.json has no key");

  await rm(join(root, "dist"), { recursive: true, force: true }); // retired output directory
  await buildTarget(distChrome, { ...base, permissions, key, background: { service_worker: "background.js" } });
  await buildTarget(distSafari, { ...base, permissions, background: { scripts: ["background.js"] } });

  await rm(distTest, { recursive: true, force: true });
  await bundle([
    "test/dom-runner.ts",
    "test/workdayprompt-runner.ts",
    "test/workdayentries-runner.ts",
    "test/workdayresume-runner.ts",
    "test/dockavoid-runner.ts",
    "test/leverform-runner.ts",
    "test/ashbyform-runner.ts",
    "test/icimsform-runner.ts",
    "test/successfactorsform-runner.ts",
  ], distTest, false);
  console.log(`built ${distChrome}, ${distSafari} and ${distTest}${unminified ? " (unminified)" : ""}`);
}
