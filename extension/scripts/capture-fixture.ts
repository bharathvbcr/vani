#!/usr/bin/env bun
// Real-page ATS fixture capture & DOM drift CLI (zero external dependencies; Bun/Node stdlib only).
// Reuses the zero-dependency Chrome DevTools Protocol pipe pattern from extension/test/live.ts.
//
// Usage:
//   Single capture:
//     bun run extension/scripts/capture-fixture.ts \
//       --url https://jobs.lever.co/example/1234/apply \
//       --portal lever \
//       --out extension/test/fixtures/lever-example-2026-12.html \
//       [--host jobs.lever.co] [--wait-ms 15000] [--wait-selector "form"] \
//       [--click-selector "button.apply"] [--modal-selector ".jobs-easy-apply-modal"] \
//       [--interactive] [--allow-email legal@example.com] [--chrome /usr/bin/google-chrome]
//
//   Batch seed capture:
//     bun run extension/scripts/capture-fixture.ts --seeds extension/test/fixtures/seeds.json
//
//   DOM drift check (non-blocking by default):
//     bun run extension/scripts/capture-fixture.ts \
//       --drift --seeds extension/test/fixtures/seeds.json \
//       [--fixtures-dir extension/test/fixtures] \
//       [--report /tmp/portal-drift-report.json] \
//       [--summary /tmp/portal-drift-summary.md]

import { type ChildProcess, spawn } from "node:child_process";
import { existsSync } from "node:fs";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { basename, dirname, join, relative, resolve } from "node:path";
import { createInterface } from "node:readline";
import type { Readable, Writable } from "node:stream";
import { unreadSite } from "../src/jobsites";
import {
  ALL_ATS_PORTALS,
  type AtsPortal,
  computeDomFingerprint,
  type FixtureManifest,
  type FixtureViolation,
  sanitizeHtml,
  scanFixtureViolations,
  updateFixtureManifest,
} from "./sanitize-fixture";

export const AUTHENTICATED_PORTALS = new Set<string>(["linkedin", "indeed"]);

export interface PortalSeed {
  portal: AtsPortal;
  url: string;
  host?: string;
  out?: string;
  waitSelector?: string;
  clickSelector?: string;
  clickText?: string;
  modalSelector?: string;
  waitMs?: number;
  allowEmails?: string[];
}

export interface CaptureOptions {
  url: string;
  portal: string;
  host?: string;
  capturedAt?: string;
  waitMs?: number;
  waitSelector?: string;
  clickSelector?: string;
  clickText?: string;
  modalSelector?: string;
  interactive?: boolean;
  allowEmails?: string[];
  chromePath?: string;
  /** Default true: reject and throw if scanFixtureViolations reports any violation. */
  rejectViolations?: boolean;
}

export interface CaptureResult {
  portal: string;
  host: string;
  url: string;
  capturedAt: string;
  html: string;
  domFingerprint: string;
  fromIframe: boolean;
  violations: FixtureViolation[];
}

export interface FieldSignature {
  label: string;
  kind: string;
  required: boolean;
  name: string;
  automationId: string;
  widget: string;
}

export interface PortalDriftEntry {
  portal: string;
  url: string;
  fixtureFile: string;
  status: "ok" | "drifted" | "error";
  error?: string;
  committedFingerprint: string;
  liveFingerprint?: string;
  committedFieldCount: number;
  liveFieldCount?: number;
  addedFields: string[];
  removedFields: string[];
  changedFields: string[];
  violations: FixtureViolation[];
}

export interface DriftReport {
  generatedAt: string;
  totalChecked: number;
  okCount: number;
  driftedCount: number;
  errorCount: number;
  portals: PortalDriftEntry[];
}

type Json = Record<string, unknown>;

const STEP_MS = 25_000;
const DEFAULT_WAIT_MS = 12_000;

export function resolveChromePath(explicit?: string): string {
  if (explicit) return explicit;
  if (process.env.CHROME_PATH) return process.env.CHROME_PATH;
  if (process.platform === "darwin") return "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome";
  for (const candidate of [
    "/usr/bin/google-chrome",
    "/usr/bin/google-chrome-stable",
    "/usr/bin/chromium",
    "/usr/bin/chromium-browser",
  ]) {
    if (existsSync(candidate)) return candidate;
  }
  return "google-chrome";
}

/**
 * Enforce portal/site policy guardrails before navigating to any URL:
 * - Never crawl excluded job sites from extension/src/jobsites.ts (Glassdoor, Naukri).
 * - Never run authenticated portals (LinkedIn, Indeed) in automated or CI capture jobs.
 */
export function assertAllowedCaptureTarget(
  rawUrl: string,
  portal: string,
  opts: { interactive?: boolean; isCi?: boolean } = {},
): URL {
  const parsed = new URL(rawUrl);
  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
    throw new Error(`Unsupported capture URL scheme: ${parsed.protocol}`);
  }
  const excluded = unreadSite(parsed.hostname);
  if (excluded) {
    throw new Error(`Refusing to capture excluded site ${excluded.name} (${parsed.hostname}): prohibited by jobsites.ts`);
  }
  const normPortal = portal.trim().toLowerCase();
  if (!(ALL_ATS_PORTALS as readonly string[]).includes(normPortal)) {
    throw new Error(`Unknown portal ${JSON.stringify(portal)}; expected one of: ${ALL_ATS_PORTALS.join(", ")}`);
  }
  const isCi = opts.isCi ?? Boolean(process.env.CI || process.env.GITHUB_ACTIONS);
  if (AUTHENTICATED_PORTALS.has(normPortal)) {
    if (isCi) {
      throw new Error(`Refusing to capture authenticated portal ${normPortal} in CI; use local --interactive mode.`);
    }
    if (!opts.interactive) {
      throw new Error(`Authenticated portal ${normPortal} requires --interactive mode with a local throwaway profile.`);
    }
  }
  if (opts.interactive && isCi) {
    throw new Error("--interactive capture mode cannot run in CI.");
  }
  return parsed;
}

async function bounded<T>(p: Promise<T>, ms: number, what: string): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    return await Promise.race([
      p,
      new Promise<never>((_, reject) => {
        timer = setTimeout(() => reject(new Error(`${what}: timed out after ${ms} ms`)), ms);
      }),
    ]);
  } finally {
    clearTimeout(timer);
  }
}

async function until<T>(fn: () => Promise<T | undefined | null | false>, ms: number, what: string): Promise<T> {
  const end = Date.now() + ms;
  for (;;) {
    const v = await fn().catch(() => undefined);
    if (v) return v;
    if (Date.now() > end) throw new Error(`${what}: not reached in ${ms} ms`);
    await Bun.sleep(150);
  }
}

/** Zero-dependency CDP client over --remote-debugging-pipe (NUL-separated JSON, fd 3 in, fd 4 out). */
class CdpPipe {
  private next = 0;
  private readonly pending = new Map<number, { resolve: (v: Json) => void; reject: (e: Error) => void }>();
  private readonly events: Json[] = [];
  private buf = "";

  constructor(private readonly w: Writable, r: Readable) {
    r.setEncoding("utf8");
    r.on("data", (chunk: string) => {
      this.buf += chunk;
      for (let i = this.buf.indexOf("\0"); i >= 0; i = this.buf.indexOf("\0")) {
        const msg = JSON.parse(this.buf.slice(0, i)) as Json;
        this.buf = this.buf.slice(i + 1);
        if (typeof msg.id === "number") {
          const p = this.pending.get(msg.id);
          this.pending.delete(msg.id);
          if (msg.error) p?.reject(new Error(JSON.stringify(msg.error)));
          else p?.resolve((msg.result ?? {}) as Json);
        } else {
          this.events.push(msg);
        }
      }
    });
  }

  send(method: string, params: Json = {}, sessionId?: string): Promise<Json> {
    const id = ++this.next;
    const p = new Promise<Json>((resolve, reject) => this.pending.set(id, { resolve, reject }));
    this.w.write(JSON.stringify({ id, method, params, ...(sessionId ? { sessionId } : {}) }) + "\0");
    return bounded(p, STEP_MS, method);
  }

  seen(pred: (m: Json) => boolean): Json[] {
    return this.events.filter(pred);
  }

  clearEvents(): void {
    this.events.length = 0;
  }

  async eval<T>(session: string, expression: string): Promise<T> {
    const r = await this.send(
      "Runtime.evaluate",
      { expression, awaitPromise: true, returnByValue: true },
      session,
    );
    if (r.exceptionDetails) {
      throw new Error(JSON.stringify(r.exceptionDetails).slice(0, 500));
    }
    return (r.result as { value: T }).value;
  }
}

interface ChromeSession {
  chrome: ChildProcess;
  cdp: CdpPipe;
  pageSessionId: string;
  profileDir: string;
  close(): Promise<void>;
}

async function launchChrome(opts: { chromePath: string; interactive?: boolean }): Promise<ChromeSession> {
  const profileDir = await mkdtemp(join(tmpdir(), "vani-capture-"));
  const linuxFlags = process.platform === "linux"
    ? ["--no-sandbox", "--disable-setuid-sandbox", "--disable-dev-shm-usage", "--disable-gpu"]
    : [];
  const args = [
    ...(opts.interactive ? [] : ["--headless=new"]),
    "--remote-debugging-pipe",
    ...linuxFlags,
    `--user-data-dir=${profileDir}`,
    "--no-first-run",
    "--no-default-browser-check",
    "--disable-sync",
    "--disable-background-networking",
    "--window-size=1280,960",
    "about:blank",
  ];
  const chrome = spawn(opts.chromePath, args, { stdio: ["ignore", "ignore", "pipe", "pipe", "pipe"] });
  let stderr = "";
  chrome.stderr!.on("data", (d: Buffer) => {
    stderr = (stderr + d.toString()).slice(-4000);
  });
  const cdp = new CdpPipe(chrome.stdio[3] as Writable, chrome.stdio[4] as Readable);
  await cdp.send("Browser.getVersion").catch(e => {
    throw new Error(`Chrome did not answer on the pipe: ${e}\n${stderr}`);
  });
  await cdp.send("Target.setDiscoverTargets", { discover: true });
  let target = await until(async () => {
    const { targetInfos } = await cdp.send("Target.getTargets") as {
      targetInfos: Array<{ targetId: string; type: string }>;
    };
    return targetInfos.find(t => t.type === "page");
  }, 5_000, "initial page target").catch(() => undefined);
  if (!target) {
    const { targetId } = await cdp.send("Target.createTarget", { url: "about:blank" }) as { targetId: string };
    target = { targetId, type: "page" };
  }
  const { sessionId: pageSessionId } = await cdp.send("Target.attachToTarget", {
    targetId: target.targetId,
    flatten: true,
  }) as { sessionId: string };
  await cdp.send("Page.enable", {}, pageSessionId);
  await cdp.send("Runtime.enable", {}, pageSessionId);
  await cdp.send("Target.setAutoAttach", { autoAttach: true, waitForDebuggerOnStart: false, flatten: true }, pageSessionId);
  return {
    chrome,
    cdp,
    pageSessionId,
    profileDir,
    async close() {
      if (chrome.pid !== undefined && chrome.exitCode === null) {
        chrome.kill("SIGTERM");
        await bounded(new Promise(r => chrome.once("exit", r)), 5000, "Chrome exit").catch(() => chrome.kill("SIGKILL"));
      }
      await rm(profileDir, { recursive: true, force: true });
    },
  };
}

const COUNT_CONTROLS_EXPR = `(() => {
  const els = document.querySelectorAll("input:not([type=hidden]):not([type=submit]):not([type=button]), select, textarea, [role=combobox], [role=radiogroup]");
  return els.length;
})()`;

function extractDomExpr(modalSelector?: string): string {
  if (!modalSelector) {
    return `"<!doctype html>\\n" + document.documentElement.outerHTML`;
  }
  return `(() => {
    const el = document.querySelector(${JSON.stringify(modalSelector)});
    if (!el) return "";
    const title = (document.title || "Apply Modal").replace(/[<>]/g, "");
    return "<!doctype html><html lang=\\"en\\"><head><meta charset=\\"utf-8\\"><title>" + title + "</title></head><body>" + el.outerHTML + "</body></html>";
  })()`;
}

async function promptForInteractiveReady(modalSelector?: string): Promise<void> {
  const rl = createInterface({ input: process.stdin, output: process.stdout });
  try {
    await new Promise<void>(resolvePrompt => {
      const hint = modalSelector ? ` and ensure ${modalSelector} is open` : "";
      rl.question(`Sign in using the throwaway browser window${hint}, then press Enter to capture... `, () => resolvePrompt());
    });
  } finally {
    rl.close();
  }
}

async function captureInChrome(session: ChromeSession, opts: CaptureOptions): Promise<CaptureResult> {
  const parsed = assertAllowedCaptureTarget(opts.url, opts.portal, { interactive: opts.interactive });
  const portal = opts.portal.trim().toLowerCase();
  const host = (opts.host?.trim() || parsed.hostname).toLowerCase();
  const capturedAt = opts.capturedAt ?? new Date().toISOString().slice(0, 10);
  const waitMs = opts.waitMs ?? DEFAULT_WAIT_MS;

  const pg = session.pageSessionId;
  session.cdp.clearEvents();

  try {
    await session.cdp.send("Page.navigate", { url: parsed.toString() }, pg);

    await until(
      () => session.cdp.eval<boolean>(pg, `location.href !== "about:blank" && document.readyState === "complete"`),
      STEP_MS,
      "page load",
    );

    if (opts.interactive) {
      await promptForInteractiveReady(opts.modalSelector);
    }

    if (opts.clickSelector) {
      await until(
        () => session.cdp.eval<boolean>(
          pg,
          `(() => { const el = document.querySelector(${JSON.stringify(opts.clickSelector)}); if (el && typeof el.click === "function") { el.click(); return true; } return false; })()`,
        ),
        6_000,
        `clickSelector ${opts.clickSelector}`,
      ).catch(() => false);
      await Bun.sleep(1000);
    }

    if (opts.clickText) {
      await until(
        () => session.cdp.eval<boolean>(
          pg,
          `(() => {
            const want = ${JSON.stringify(opts.clickText.toLowerCase())};
            const el = Array.from(document.querySelectorAll("button, a, [role=button]")).find(e => (e.textContent || "").toLowerCase().includes(want));
            if (el && typeof el.click === "function") { el.click(); return true; }
            return false;
          })()`,
        ),
        6_000,
        `clickText ${opts.clickText}`,
      ).catch(() => false);
      await Bun.sleep(1200);
    }

    const collectIframeSessions = (): Array<{ sessionId: string; url: string }> => {
      const attached = session.cdp.seen(
        m => m.method === "Target.attachedToTarget" && m.sessionId === pg &&
          ((m.params as Json).targetInfo as Json)?.type === "iframe",
      );
      const out: Array<{ sessionId: string; url: string }> = [];
      for (const ev of attached) {
        const params = ev.params as Json;
        const info = params.targetInfo as Json;
        const frameUrl = String(info.url ?? "");
        if (/recaptcha|hcaptcha|turnstile|googletagmanager|doubleclick|analytics/i.test(frameUrl)) continue;
        out.push({ sessionId: String(params.sessionId), url: frameUrl });
      }
      return out;
    };

    // Wait for form hydration in either the top frame or an embedded ATS iframe.
    const waitDeadline = Date.now() + waitMs;
    let bestSession = pg;
    let fromIframe = false;
    let bestCount = 0;

    while (Date.now() < waitDeadline) {
      if (opts.modalSelector) {
        const hasModal = await session.cdp.eval<boolean>(pg, `!!document.querySelector(${JSON.stringify(opts.modalSelector)})`).catch(() => false);
        if (hasModal) {
          bestSession = pg;
          fromIframe = false;
          break;
        }
      }

      if (opts.waitSelector) {
        const matched = await session.cdp.eval<boolean>(pg, `!!document.querySelector(${JSON.stringify(opts.waitSelector)})`).catch(() => false);
        if (matched) {
          bestSession = pg;
          fromIframe = false;
          bestCount = await session.cdp.eval<number>(pg, COUNT_CONTROLS_EXPR).catch(() => 0);
          if (bestCount > 0) break;
        }
      }

      const mainCount = await session.cdp.eval<number>(pg, COUNT_CONTROLS_EXPR).catch(() => 0);
      if (mainCount > bestCount) {
        bestCount = mainCount;
        bestSession = pg;
        fromIframe = false;
      }

      for (const fr of collectIframeSessions()) {
        await session.cdp.send("Runtime.enable", {}, fr.sessionId).catch(() => {});
        const frCount = await session.cdp.eval<number>(fr.sessionId, COUNT_CONTROLS_EXPR).catch(() => 0);
        if (frCount > bestCount) {
          bestCount = frCount;
          bestSession = fr.sessionId;
          fromIframe = true;
        }
      }

      if (bestCount >= 3 && !opts.waitSelector && !opts.modalSelector) {
        // Give SPAs a brief settle window after initial controls render.
        await Bun.sleep(800);
        break;
      }
      await Bun.sleep(250);
    }

    const rawHtml = await session.cdp.eval<string>(bestSession, extractDomExpr(opts.modalSelector));
    if (!rawHtml || rawHtml.trim().length === 0) {
      throw new Error(
        opts.modalSelector
          ? `Modal selector ${JSON.stringify(opts.modalSelector)} did not match any element on ${parsed.toString()}`
          : `Captured empty HTML from ${parsed.toString()}`,
      );
    }

    const sanitized = sanitizeHtml(rawHtml, {
      portal,
      host,
      capturedAt,
      rejectViolations: opts.rejectViolations ?? true,
      allowedEmails: opts.allowEmails,
    });

    if (opts.rejectViolations ?? true) {
      const residual = scanFixtureViolations(sanitized.html, { allowedEmails: opts.allowEmails });
      if (residual.length > 0) {
        const detail = residual.map(v => `[${v.kind}] ${v.detail}`).join("; ");
        throw new Error(`Captured fixture failed scanFixtureViolations (${residual.length}): ${detail}`);
      }
    }

    const domFingerprint = computeDomFingerprint(sanitized.html);
    return {
      portal,
      host,
      url: parsed.toString(),
      capturedAt,
      html: sanitized.html,
      domFingerprint,
      fromIframe,
      violations: sanitized.violations,
    };
  } finally {
    await session.cdp.send("Page.navigate", { url: "about:blank" }, pg).catch(() => {});
  }
}

export async function captureUrl(opts: CaptureOptions): Promise<CaptureResult> {
  assertAllowedCaptureTarget(opts.url, opts.portal, { interactive: opts.interactive });
  const session = await launchChrome({
    chromePath: resolveChromePath(opts.chromePath),
    interactive: opts.interactive,
  });
  try {
    return await captureInChrome(session, opts);
  } finally {
    await session.close();
  }
}

/** Build an IIFE browser helper that exposes `window.__vaniScanForm()` using the real extension/src/extract.ts. */
async function buildScanFormBundle(tmpDir: string): Promise<string> {
  const entry = join(tmpDir, "scan-entry.ts");
  const extractPath = resolve(import.meta.dir, "../src/extract.ts");
  await writeFile(
    entry,
    `import { scanForm } from ${JSON.stringify(extractPath)};
(globalThis as Record<string, unknown>).__vaniScanForm = () => {
  const s = scanForm(document);
  return s.refs.map(r => ({
    label: r.info.label,
    kind: r.info.kind,
    required: r.info.required,
    name: r.info.name,
    automationId: r.info.automationId,
    widget: r.widget,
  }));
};
`,
    "utf8",
  );
  const built = await Bun.build({
    entrypoints: [entry],
    outdir: tmpDir,
    naming: "scan-bundle.js",
    target: "browser",
    format: "iife",
  });
  if (!built.success) {
    throw new Error(`Failed to bundle scanForm for drift check: ${built.logs.join("\n")}`);
  }
  return await readFile(join(tmpDir, "scan-bundle.js"), "utf8");
}

async function extractScanFormSignatures(
  session: ChromeSession,
  html: string,
  scanBundleJs: string,
): Promise<FieldSignature[]> {
  const srv = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch() {
      return new Response(html, { headers: { "content-type": "text/html; charset=utf-8" } });
    },
  });
  const pg = session.pageSessionId;
  try {
    await session.cdp.send("Page.navigate", { url: `http://127.0.0.1:${srv.port}/` }, pg);
    await until(
      () => session.cdp.eval<boolean>(pg, `location.port === ${JSON.stringify(String(srv.port))} && document.readyState === "complete"`),
      STEP_MS,
      "fixture doc load",
    );
    await session.cdp.eval(pg, scanBundleJs);
    return await session.cdp.eval<FieldSignature[]>(pg, `window.__vaniScanForm()`);
  } finally {
    await session.cdp.send("Page.navigate", { url: "about:blank" }, pg).catch(() => {});
    srv.stop(true);
  }
}

export function diffFieldSignatures(
  committed: readonly FieldSignature[],
  live: readonly FieldSignature[],
): { addedFields: string[]; removedFields: string[]; changedFields: string[] } {
  const keyOf = (f: FieldSignature) =>
    (f.label || f.name || f.automationId || "(unlabeled)").trim().toLowerCase();
  const committedMap = new Map<string, FieldSignature>();
  for (const f of committed) committedMap.set(keyOf(f), f);
  const liveMap = new Map<string, FieldSignature>();
  for (const f of live) liveMap.set(keyOf(f), f);

  const addedFields: string[] = [];
  const removedFields: string[] = [];
  const changedFields: string[] = [];

  for (const [k, f] of liveMap) {
    const prev = committedMap.get(k);
    if (!prev) {
      addedFields.push(`${f.label || f.name} [${f.kind}]`);
    } else if (prev.kind !== f.kind || prev.required !== f.required || prev.widget !== f.widget) {
      changedFields.push(
        `${f.label || f.name}: ${prev.kind}/${prev.widget}/req=${prev.required} -> ${f.kind}/${f.widget}/req=${f.required}`,
      );
    }
  }
  for (const [k, f] of committedMap) {
    if (!liveMap.has(k)) {
      removedFields.push(`${f.label || f.name} [${f.kind}]`);
    }
  }
  return { addedFields, removedFields, changedFields };
}

export function formatDriftMarkdown(report: DriftReport): string {
  const lines: string[] = [
    `# Portal DOM Drift Report`,
    ``,
    `- Generated: \`${report.generatedAt}\``,
    `- Checked: **${report.totalChecked}** | OK: **${report.okCount}** | Drifted: **${report.driftedCount}** | Errors: **${report.errorCount}**`,
    ``,
    `| Portal | Status | Committed Fields | Live Fields | Fingerprint | Details |`,
    `| --- | --- | ---: | ---: | --- | --- |`,
  ];
  for (const p of report.portals) {
    const fp = p.liveFingerprint
      ? (p.liveFingerprint === p.committedFingerprint ? `\`${p.committedFingerprint}\`` : `\`${p.committedFingerprint}\` -> \`${p.liveFingerprint}\``)
      : `\`${p.committedFingerprint}\``;
    const details: string[] = [];
    if (p.error) details.push(`error: ${p.error}`);
    if (p.addedFields.length) details.push(`+${p.addedFields.length} added`);
    if (p.removedFields.length) details.push(`-${p.removedFields.length} removed`);
    if (p.changedFields.length) details.push(`~${p.changedFields.length} changed`);
    if (p.violations.length) details.push(`${p.violations.length} sanitizer warning(s)`);
    lines.push(
      `| ${p.portal} | ${p.status} | ${p.committedFieldCount} | ${p.liveFieldCount ?? "-"} | ${fp} | ${details.join("; ") || "no drift"} |`,
    );
  }
  return lines.join("\n") + "\n";
}

export async function runDriftCheck(opts: {
  seeds: readonly PortalSeed[];
  fixturesDir: string;
  chromePath?: string;
}): Promise<DriftReport> {
  const manifestPath = join(opts.fixturesDir, "manifest.json");
  const manifest = JSON.parse(await readFile(manifestPath, "utf8")) as FixtureManifest;
  const byPortal = new Map(manifest.fixtures.map(f => [f.portal, f]));

  const tmpDir = await mkdtemp(join(tmpdir(), "vani-drift-"));
  const scanBundleJs = await buildScanFormBundle(tmpDir);
  const session = await launchChrome({ chromePath: resolveChromePath(opts.chromePath), interactive: false });

  const portals: PortalDriftEntry[] = [];
  try {
    for (const seed of opts.seeds) {
      if (AUTHENTICATED_PORTALS.has(seed.portal)) continue;
      // Validate URL against jobsites.ts exclusions before touching network.
      assertAllowedCaptureTarget(seed.url, seed.portal, { interactive: false, isCi: false });

      const committedEntry = byPortal.get(seed.portal);
      if (!committedEntry) {
        portals.push({
          portal: seed.portal,
          url: seed.url,
          fixtureFile: "(missing)",
          status: "error",
          error: "No committed fixture in manifest.json",
          committedFingerprint: "",
          committedFieldCount: 0,
          addedFields: [],
          removedFields: [],
          changedFields: [],
          violations: [],
        });
        continue;
      }

      const committedHtml = await readFile(join(opts.fixturesDir, committedEntry.file), "utf8");
      const committedFingerprint = committedEntry.domFingerprint ?? computeDomFingerprint(committedHtml);
      const committedSigs = await extractScanFormSignatures(session, committedHtml, scanBundleJs);

      try {
        const liveCapture = await captureInChrome(session, {
          url: seed.url,
          portal: seed.portal,
          host: seed.host,
          waitMs: seed.waitMs,
          waitSelector: seed.waitSelector,
          clickSelector: seed.clickSelector,
          clickText: seed.clickText,
          modalSelector: seed.modalSelector,
          allowEmails: seed.allowEmails,
          rejectViolations: false,
        });
        const liveSigs = await extractScanFormSignatures(session, liveCapture.html, scanBundleJs);
        const diff = diffFieldSignatures(committedSigs, liveSigs);
        const hasDrift =
          liveCapture.domFingerprint !== committedFingerprint ||
          diff.addedFields.length > 0 ||
          diff.removedFields.length > 0 ||
          diff.changedFields.length > 0;
        portals.push({
          portal: seed.portal,
          url: seed.url,
          fixtureFile: committedEntry.file,
          status: hasDrift ? "drifted" : "ok",
          committedFingerprint,
          liveFingerprint: liveCapture.domFingerprint,
          committedFieldCount: committedSigs.length,
          liveFieldCount: liveSigs.length,
          ...diff,
          violations: liveCapture.violations,
        });
      } catch (err) {
        portals.push({
          portal: seed.portal,
          url: seed.url,
          fixtureFile: committedEntry.file,
          status: "error",
          error: err instanceof Error ? err.message : String(err),
          committedFingerprint,
          committedFieldCount: committedSigs.length,
          addedFields: [],
          removedFields: [],
          changedFields: [],
          violations: [],
        });
      }
    }
  } finally {
    await session.close();
    await rm(tmpDir, { recursive: true, force: true });
  }

  return {
    generatedAt: new Date().toISOString(),
    totalChecked: portals.length,
    okCount: portals.filter(p => p.status === "ok").length,
    driftedCount: portals.filter(p => p.status === "drifted").length,
    errorCount: portals.filter(p => p.status === "error").length,
    portals,
  };
}

function parseArgs(argv: string[]): Record<string, string | boolean> {
  const out: Record<string, string | boolean> = {};
  const boolFlags = new Set(["help", "h", "interactive", "drift", "dry-run", "fail-on-drift"]);
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i]!;
    if (arg === "-h" || arg === "--help") {
      out.help = true;
    } else if (arg.startsWith("--")) {
      const key = arg.slice(2);
      if (boolFlags.has(key)) {
        out[key] = true;
      } else {
        const val = argv[i + 1];
        if (!val || val.startsWith("--")) throw new Error(`Missing value for --${key}`);
        out[key] = val;
        i++;
      }
    } else {
      throw new Error(`Unexpected positional argument: ${arg}`);
    }
  }
  return out;
}

export async function runCli(argv: string[]): Promise<number> {
  const args = parseArgs(argv);
  if (args.help || (!args.url && !args.seeds)) {
    console.log(
      "Usage:\n" +
      "  bun run extension/scripts/capture-fixture.ts --url <url> --portal <portal> [--out <dest.html>] [--host <host>] [--wait-ms <ms>] [--wait-selector <css>] [--click-selector <css>] [--modal-selector <css>] [--interactive] [--allow-email <csv>] [--manifest <manifest.json>] [--chrome <path>]\n" +
      "  bun run extension/scripts/capture-fixture.ts --seeds <seeds.json> [--out-dir <dir>] [--manifest <manifest.json>] [--chrome <path>]\n" +
      "  bun run extension/scripts/capture-fixture.ts --drift --seeds <seeds.json> [--fixtures-dir <dir>] [--report <report.json>] [--summary <summary.md>] [--fail-on-drift] [--chrome <path>]",
    );
    return args.help ? 0 : 2;
  }

  const defaultFixturesDir = resolve(import.meta.dir, "../test/fixtures");
  const chromePath = args.chrome ? String(args.chrome) : undefined;

  if (args.drift) {
    if (!args.seeds) throw new Error("--drift requires --seeds <seeds.json>");
    const seeds = JSON.parse(await readFile(resolve(String(args.seeds)), "utf8")) as PortalSeed[];
    const fixturesDir = resolve(args["fixtures-dir"] ? String(args["fixtures-dir"]) : defaultFixturesDir);
    const report = await runDriftCheck({ seeds, fixturesDir, chromePath });
    const markdown = formatDriftMarkdown(report);
    if (args.report) {
      const reportPath = resolve(String(args.report));
      await mkdir(dirname(reportPath), { recursive: true });
      await writeFile(reportPath, JSON.stringify(report, null, 2) + "\n", "utf8");
    }
    if (args.summary) {
      const summaryPath = resolve(String(args.summary));
      await mkdir(dirname(summaryPath), { recursive: true });
      await writeFile(summaryPath, markdown, "utf8");
    }
    console.log(markdown);
    if (args["fail-on-drift"] && (report.driftedCount > 0 || report.errorCount > 0)) {
      return 1;
    }
    return 0;
  }

  const capturedAt = String(args["captured-at"] ?? new Date().toISOString().slice(0, 10));
  const outDir = resolve(args["out-dir"] ? String(args["out-dir"]) : defaultFixturesDir);
  const manifestPath = resolve(args.manifest ? String(args.manifest) : join(outDir, "manifest.json"));

  if (args.seeds) {
    const seeds = JSON.parse(await readFile(resolve(String(args.seeds)), "utf8")) as PortalSeed[];
    const session = await launchChrome({ chromePath: resolveChromePath(chromePath), interactive: false });
    try {
      for (const seed of seeds) {
        if (AUTHENTICATED_PORTALS.has(seed.portal)) {
          console.log(`skip ${seed.portal}: authenticated portal requires --interactive`);
          continue;
        }
        const res = await captureInChrome(session, {
          url: seed.url,
          portal: seed.portal,
          host: seed.host,
          capturedAt,
          waitMs: seed.waitMs,
          waitSelector: seed.waitSelector,
          clickSelector: seed.clickSelector,
          clickText: seed.clickText,
          modalSelector: seed.modalSelector,
          allowEmails: seed.allowEmails,
          rejectViolations: true,
        });
        const outPath = resolve(outDir, seed.out ?? `${seed.portal}-capture-${capturedAt.slice(0, 7)}.html`);
        if (!args["dry-run"]) {
          await mkdir(dirname(outPath), { recursive: true });
          await writeFile(outPath, res.html, "utf8");
          const relFile = relative(dirname(manifestPath), outPath).replaceAll("\\", "/");
          await updateFixtureManifest(manifestPath, {
            portal: res.portal,
            file: relFile,
            host: res.host,
            capturedAt: res.capturedAt,
            sanitizedBy: "extension/scripts/capture-fixture.ts",
            sourceKind: "real_capture",
            domFingerprint: res.domFingerprint,
          });
        }
        console.log(`captured ${res.portal} -> ${basename(outPath)} (iframe=${res.fromIframe}, fingerprint=${res.domFingerprint})`);
      }
    } finally {
      await session.close();
    }
    return 0;
  }

  const portal = String(args.portal ?? "").trim().toLowerCase();
  if (!portal) throw new Error("--portal is required");
  const allowEmails = args["allow-email"]
    ? String(args["allow-email"]).split(",").map(s => s.trim()).filter(Boolean)
    : undefined;
  const res = await captureUrl({
    url: String(args.url),
    portal,
    host: args.host ? String(args.host) : undefined,
    capturedAt,
    waitMs: args["wait-ms"] ? Number(args["wait-ms"]) : undefined,
    waitSelector: args["wait-selector"] ? String(args["wait-selector"]) : undefined,
    clickSelector: args["click-selector"] ? String(args["click-selector"]) : undefined,
    clickText: args["click-text"] ? String(args["click-text"]) : undefined,
    modalSelector: args["modal-selector"] ? String(args["modal-selector"]) : undefined,
    interactive: Boolean(args.interactive),
    allowEmails,
    chromePath,
    rejectViolations: true,
  });

  const outPath = resolve(args.out ? String(args.out) : join(outDir, `${portal}-capture-${capturedAt.slice(0, 7)}.html`));
  if (!args["dry-run"]) {
    await mkdir(dirname(outPath), { recursive: true });
    await writeFile(outPath, res.html, "utf8");
    const relFile = relative(dirname(manifestPath), outPath).replaceAll("\\", "/");
    await updateFixtureManifest(manifestPath, {
      portal: res.portal,
      file: relFile,
      host: res.host,
      capturedAt: res.capturedAt,
      sanitizedBy: "extension/scripts/capture-fixture.ts",
      sourceKind: "real_capture",
      domFingerprint: res.domFingerprint,
    });
  }
  console.log(`captured ${res.portal} -> ${outPath} (iframe=${res.fromIframe}, fingerprint=${res.domFingerprint})`);
  return 0;
}

if (import.meta.main) {
  runCli(process.argv.slice(2)).then(
    code => process.exit(code),
    err => {
      console.error(err instanceof Error ? err.message : String(err));
      process.exit(1);
    },
  );
}
