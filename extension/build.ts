// Build the extension with Bun (no runtime dependencies; the one devDependency, typescript, is only for
// scripts/typecheck.sh and is never bundled or copied):
//   bun run /Users/bharath/Code/apps/Vani/extension/build.ts
// Pass --unminified (or set VANI_UNMINIFIED=1) for unminified local debugging builds.
// Writes dist-chrome/ (load unpacked in Chrome), dist-safari/ (input for the
// Safari web extension converter / Xcode project) and dist-test/ (DOM test page).
import { cp, mkdir, readdir, rm } from "node:fs/promises";
import { join } from "node:path";
import { injectHtmlTokens } from "./src/tokens";

const root = import.meta.dir;
const unminified = process.argv.includes("--unminified") || process.env.VANI_UNMINIFIED === "1";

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

type Manifest = Record<string, unknown> & { permissions: string[] };

async function bundleEntry(entry: string, outdir: string, minify: boolean, outName?: string): Promise<void> {
  const r = await Bun.build({
    entrypoints: [join(root, entry)],
    outdir,
    ...(outName ? { naming: outName } : {}),
    target: "browser",
    format: "iife",
    minify,
    define: { VANI_BUILD_ID: JSON.stringify(BUILD_ID) },
  });
  if (!r.success) {
    for (const log of r.logs) console.error(log);
    throw new Error(`build failed for ${entry}`);
  }
  for (const out of r.outputs) {
    if (out.path.endsWith(".js")) await Bun.write(out.path, asciiOnly(await out.text()));
  }
}

async function bundle(entries: string[], outdir: string, minify: boolean): Promise<void> {
  for (const entry of entries) {
    await bundleEntry(entry, outdir, minify);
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

async function readJson<T>(rel: string): Promise<T> {
  return (await Bun.file(join(root, rel)).json()) as T;
}

/** Stage and verify manifest-driven notice files (LICENSE, NOTICE) into an extension output directory. */
function stageComplianceNotices(target: "extension_chrome" | "extension_safari", outdir: string): void {
  const complianceScript = join(root, "..", "scripts", "compliance.sh");
  const proc = Bun.spawnSync(["bash", complianceScript, "stage", target, outdir], {
    stdout: "inherit",
    stderr: "inherit",
  });
  if (proc.exitCode !== 0) {
    throw new Error(`compliance staging failed for ${target} (${outdir}) with exit code ${proc.exitCode}`);
  }
}

/** Bundle the scripts, copy static/ (minus the key file), write this target's manifest, and stage notice files. */
async function buildTarget(outdir: string, manifest: Manifest, target: "extension_chrome" | "extension_safari"): Promise<void> {
  await rm(outdir, { recursive: true, force: true });
  await mkdir(outdir, { recursive: true });
  await bundle(["src/content.ts", "src/content-boot.ts", "src/background.ts", "src/popup.ts", "src/picker.ts"], outdir, !unminified);
  await bundleEntry("src/crawler-entry.ts", outdir, !unminified, "crawler.js");
  const staticDir = join(root, "static");
  await cp(staticDir, outdir, { recursive: true });
  for (const name of await readdir(staticDir)) {
    if (!name.endsWith(".html")) continue;
    const htmlPath = join(outdir, name);
    await Bun.write(htmlPath, injectHtmlTokens(await Bun.file(htmlPath).text(), name));
  }
  await rm(join(outdir, "chrome-key.json"), { force: true });
  await Bun.write(join(outdir, "manifest.json"), JSON.stringify(manifest, null, 2) + "\n");
  stageComplianceNotices(target, outdir);
}

const base = await readJson<Manifest>("static/manifest.json");
const { key } = await readJson<{ key: string; id: string }>("static/chrome-key.json");
if (typeof key !== "string" || key.length < 100) throw new Error("static/chrome-key.json has no key");
const permissions = [...base.permissions, "nativeMessaging"];

await rm(join(root, "dist"), { recursive: true, force: true }); // retired output directory
await buildTarget(distChrome, { ...base, permissions, key, background: { service_worker: "background.js" } }, "extension_chrome");
await buildTarget(distSafari, { ...base, permissions, background: { scripts: ["background.js"] } }, "extension_safari");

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
