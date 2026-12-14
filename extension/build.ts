// Build the extension with Bun (no runtime dependencies; the one devDependency, typescript, is only for
// scripts/typecheck.sh and is never bundled or copied):
//   bun run /Users/bharath/Code/apps/Vani/extension/build.ts
// Pass --unminified (or set VANI_UNMINIFIED=1) for unminified local debugging builds.
// Pass --store to build dist-chrome-store/ and dist-chrome-store.zip (autofill-only Chrome Web Store bundle:
// omits manifest `key` and `unlimitedStorage`, strips job-board scraping/crawling via VANI_STORE_BUILD=true).
// Default writes dist-chrome/ (load unpacked in Chrome), dist-safari/ (input for the
// Safari web extension converter / Xcode project) and dist-test/ (DOM test page).
import { cp, mkdir, readdir, rm } from "node:fs/promises";
import { join } from "node:path";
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
const distChromeStore = join(root, "dist-chrome-store");
const distChromeStoreZip = join(root, "dist-chrome-store.zip");
const distSafari = join(root, "dist-safari");
const distTest = join(root, "dist-test");

type Manifest = Record<string, unknown> & { permissions: string[] };

const STORE_STRIPPED_MODULES = new Set([
  join(root, "src/scraper.ts"),
  join(root, "src/crawler.ts"),
  join(root, "src/crawlrun.ts"),
  join(root, "src/linkedin.ts"),
]);

function storeStripPlugin(): Bun.BunPlugin {
  return {
    name: "vani-store-strip",
    setup(build) {
      build.onLoad({ filter: /\/src\/(scraper|crawler|crawlrun|linkedin)\.ts$/ }, args => {
        if (!STORE_STRIPPED_MODULES.has(args.path)) return undefined;
        return {
          loader: "ts",
          contents: [
            "// Stripped from Chrome Web Store autofill-only build.",
            "const nope = () => { throw new Error('Disabled in Chrome Web Store build'); };",
            "export const boardTotalText = nope;",
            "export const exportJobsAsCSV = nope;",
            "export const exportJobsAsJSON = nope;",
            "export const scrapePageJobs = nope;",
            "export const scrubPageUrl = nope;",
            "export const skippedText = nope;",
            "export const unreadText = nope;",
            "export const sendScrape = nope;",
            "export const crawlStatus = nope;",
            "export const isCrawlRunning = () => false;",
            "export const isCrawlSendOk = () => false;",
            "export const onCrawlState = () => () => {};",
            "export const runLockedCrawl = nope;",
            "export const sendCrawlUrlChunks = nope;",
            "export const stopCrawl = () => false;",
            "export const isLinkedInHost = () => false;",
            "export const linkedInPostingMarker = () => '';",
            "export const readLinkedInDetail = () => null;",
            "export const mergeScrapedDescriptions = nope;",
          ].join("\n"),
        };
      });
    },
  };
}

async function bundleEntry(entry: string, outdir: string, minify: boolean, storeBuild = false, outName?: string): Promise<void> {
  const r = await Bun.build({
    entrypoints: [join(root, entry)],
    outdir,
    ...(outName ? { naming: outName } : {}),
    target: "browser",
    format: "iife",
    minify,
    plugins: storeBuild ? [storeStripPlugin()] : [],
    define: {
      VANI_BUILD_ID: JSON.stringify(BUILD_ID),
      VANI_STORE_BUILD: JSON.stringify(storeBuild),
    },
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
    await bundleEntry(entry, outdir, minify, storeBuild);
  }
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

/** Strip job-board scraper tab and quick-action markup from popup.html for the autofill-only store build. */
function stripStorePopupHtml(html: string): string {
  return html
    .replace(/\s*<button class="tab-btn" data-tab="scraper"[\s\S]*?<\/button>/, "")
    .replace(/\s*<!-- TAB: Job Scraper[\s\S]*?<section id="tab-scraper"[\s\S]*?<\/section>/, "")
    .replace(/\s*<button type="button" class="quick-btn" id="btn-goto-scraper"[\s\S]*?<\/button>/, "")
    .replace(
      "Open an application on Greenhouse, Lever, Ashby or Workday to fill it, or find roles with the scraper.",
      "Open an application on Greenhouse, Lever, Ashby or Workday to fill it.",
    );
}

async function readJson<T>(rel: string): Promise<T> {
  return (await Bun.file(join(root, rel)).json()) as T;
}

/** Bundle the scripts, copy static/ (minus the key file) and write this target's manifest. */
async function buildTarget(outdir: string, manifest: Manifest, storeBuild = false): Promise<void> {
  await rm(outdir, { recursive: true, force: true });
  await mkdir(outdir, { recursive: true });
  await bundle(["src/content.ts", "src/content-boot.ts", "src/background.ts", "src/popup.ts", "src/picker.ts"], outdir, !unminified, storeBuild);
  if (!storeBuild) await bundleEntry("src/crawler-entry.ts", outdir, !unminified, false, "crawler.js");
  const staticDir = join(root, "static");
  await cp(staticDir, outdir, { recursive: true });
  for (const name of await readdir(staticDir)) {
    if (!name.endsWith(".html")) continue;
    const htmlPath = join(outdir, name);
    let html = injectHtmlTokens(await Bun.file(htmlPath).text(), name);
    if (storeBuild && name === "popup.html") html = stripStorePopupHtml(html);
    await Bun.write(htmlPath, html);
  }
  await rm(join(outdir, "chrome-key.json"), { force: true });
  await Bun.write(join(outdir, "manifest.json"), JSON.stringify(manifest, null, 2) + "\n");
}

async function zipDirectory(sourceDir: string, zipPath: string): Promise<void> {
  await rm(zipPath, { force: true });
  const p = Bun.spawn(["zip", "-r", "-q", zipPath, "."], { cwd: sourceDir, stdout: "ignore", stderr: "pipe" });
  const exitCode = await p.exited;
  if (exitCode !== 0) {
    const err = (await new Response(p.stderr).text()).trim();
    throw new Error(`zip failed (${exitCode}): ${err}`);
  }
}

const base = await readJson<Manifest>("static/manifest.json");
const permissions = [...base.permissions, "nativeMessaging"];

if (storeOnly) {
  const storePermissions = permissions.filter(p => p !== "unlimitedStorage");
  const storeManifest: Manifest = { ...base, permissions: storePermissions, background: { service_worker: "background.js" } };
  delete storeManifest.key;
  await buildTarget(distChromeStore, storeManifest, true);
  await zipDirectory(distChromeStore, distChromeStoreZip);
  console.log(`built ${distChromeStore} and ${distChromeStoreZip}${unminified ? " (unminified)" : ""}`);
} else {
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
