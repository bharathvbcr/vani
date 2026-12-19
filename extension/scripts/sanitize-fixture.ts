#!/usr/bin/env bun
// Local fixture capture & sanitization CLI (zero external dependencies; Bun/Node stdlib only).
//
// Usage:
//   bun run extension/scripts/sanitize-fixture.ts \
//     --input /path/to/saved-page.html \
//     --portal lever \
//     --out extension/test/fixtures/lever-acme-2026-12.html \
//     [--host jobs.lever.co] \
//     [--captured-at 2026-12-11] \
//     [--manifest extension/test/fixtures/manifest.json]
//
// Or import a downloaded diagnostic bundle from the extension popup:
//   bun run extension/scripts/sanitize-fixture.ts \
//     --from-bundle /path/to/vani-diag-workday-2026-12-19.json \
//     [--portal workday] \
//     [--out extension/test/fixtures/workday-capture-2026-12.html] \
//     [--frame 0] \
//     [--manifest extension/test/fixtures/manifest.json]
//
// Strips <script> tags, inline event handlers, remote asset URLs, CSRF/captcha tokens,
// prefilled user input values, selection states, and choice-echoing dropdown button text;
// validates that no forbidden scripts, remote URLs, secrets, or PII remain; writes the clean
// HTML fixture and updates the fixture manifest.

import { mkdir, open, readFile, rename, unlink, writeFile } from "node:fs/promises";
import { basename, dirname, join, relative, resolve } from "node:path";
import {
  DIAG_BUNDLE_KIND,
  DIAG_BUNDLE_V,
  type DiagnosticBundle,
  screenDiagnosticBundle,
} from "../src/diagbundle";
import {
  ALL_ATS_PORTALS,
  type AtsPortal,
  type FixtureSourceKind,
  type FixtureViolation,
  type SanitizeOptions,
  type SanitizeResult,
  type ScanViolationOptions,
  computeDomFingerprint,
  sanitizeHtml as sanitizeHtmlCore,
  scanFixtureViolations,
} from "../src/htmlsanitize";
import { type MultiStepCaptureInput, annotateEvalWidgets, upsertManifestSteps } from "../test/eval-capture";

export {
  ALL_ATS_PORTALS,
  type AtsPortal,
  type FixtureSourceKind,
  type FixtureViolation,
  type SanitizeOptions,
  type SanitizeResult,
  type ScanViolationOptions,
  computeDomFingerprint,
  scanFixtureViolations,
};

export interface FixtureStepEntry {
  step: number;
  name: string;
  file: string;
}

export interface FixtureManifestEntry {
  portal: string;
  file: string;
  host: string;
  capturedAt: string;
  sanitizedBy: string;
  sourceKind?: FixtureSourceKind;
  domFingerprint?: string;
  sourceUrl?: string;
  steps?: FixtureStepEntry[];
}

export interface FixtureManifest {
  version: number;
  fixtures: FixtureManifestEntry[];
}

/**
 * Strip scripts, active content, remote asset URLs, CSRF/captcha tokens, prefilled
 * personal values, selection states, and choice-echoing dropdown button text from raw ATS HTML.
 * Automatically wires `annotateEvalWidgets` when `options.annotateWidgets` is true.
 */
export function sanitizeHtml(rawHtml: string, options: SanitizeOptions = {}): SanitizeResult {
  return sanitizeHtmlCore(rawHtml, {
    ...options,
    annotateHtml: options.annotateHtml ?? (options.annotateWidgets ? annotateEvalWidgets : undefined),
  });
}

/** Validate the structural schema of a downloaded diagnostic bundle JSON object. */
export function parseDiagnosticBundle(raw: unknown): DiagnosticBundle {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
    throw new Error("Invalid diagnostic bundle: expected a JSON object");
  }
  const b = raw as Partial<DiagnosticBundle>;
  if (b.v !== DIAG_BUNDLE_V || b.kind !== DIAG_BUNDLE_KIND) {
    throw new Error(`Invalid diagnostic bundle: expected v=${DIAG_BUNDLE_V} and kind=${JSON.stringify(DIAG_BUNDLE_KIND)}`);
  }
  if (!b.meta || typeof b.meta !== "object" || typeof b.meta.topHost !== "string") {
    throw new Error("Invalid diagnostic bundle: missing meta.topHost");
  }
  if (!Array.isArray(b.frames) || b.frames.length === 0) {
    throw new Error("Invalid diagnostic bundle: frames must be a non-empty array");
  }
  for (let i = 0; i < b.frames.length; i++) {
    const f = b.frames[i];
    if (!f || typeof f !== "object" || typeof f.html !== "string") {
      throw new Error(`Invalid diagnostic bundle: frames[${i}] missing html`);
    }
  }
  return b as DiagnosticBundle;
}

async function acquireLock(lockPath: string, timeoutMs = 5000): Promise<void> {
  const deadline = Date.now() + timeoutMs;
  while (true) {
    try {
      const fh = await open(lockPath, "wx");
      await fh.close();
      return;
    } catch (err) {
      const code = (err as NodeJS.ErrnoException)?.code;
      if (code !== "EEXIST" || Date.now() >= deadline) throw err;
      await new Promise(r => setTimeout(r, 20));
    }
  }
}

/** Read, update, and atomically write the fixture manifest JSON file with file-lock serialization. */
export async function updateFixtureManifest(
  manifestPath: string,
  entry: FixtureManifestEntry,
  opts: { addStep?: MultiStepCaptureInput } = {},
): Promise<FixtureManifest> {
  await mkdir(dirname(manifestPath), { recursive: true });
  const lockPath = `${manifestPath}.lock`;
  await acquireLock(lockPath);
  try {
    let manifest: FixtureManifest = { version: 1, fixtures: [] };
    try {
      const existing = JSON.parse(await readFile(manifestPath, "utf8")) as Partial<FixtureManifest>;
      if (Array.isArray(existing.fixtures)) {
        manifest = { version: existing.version ?? 1, fixtures: existing.fixtures };
      }
    } catch {
      // Manifest does not exist yet; start a fresh one.
    }

    const idx = manifest.fixtures.findIndex(f => f.file === entry.file);
    if (opts.addStep) {
      entry = { ...entry, steps: upsertManifestSteps(idx >= 0 ? manifest.fixtures[idx]!.steps : undefined, opts.addStep) };
    }
    if (idx >= 0) {
      const prevSteps = manifest.fixtures[idx]!.steps;
      manifest.fixtures[idx] = entry.steps === undefined && prevSteps !== undefined ? { ...entry, steps: prevSteps } : entry;
    } else {
      manifest.fixtures.push(entry);
    }
    manifest.fixtures.sort((a, b) => a.portal.localeCompare(b.portal) || a.file.localeCompare(b.file));

    const tmpPath = `${manifestPath}.${process.pid}.${Date.now()}.${Math.random().toString(36).slice(2)}.tmp`;
    await writeFile(tmpPath, JSON.stringify(manifest, null, 2) + "\n", "utf8");
    await rename(tmpPath, manifestPath);
    return manifest;
  } finally {
    await unlink(lockPath).catch(() => {});
  }
}

function parseArgs(argv: string[]): Record<string, string | boolean> {
  const out: Record<string, string | boolean> = {};
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i]!;
    if (arg === "--help" || arg === "-h") {
      out.help = true;
    } else if (arg === "--check") {
      out.check = true;
    } else if (arg === "--prune-chrome") {
      out["prune-chrome"] = true;
    } else if (arg === "--annotate-widgets") {
      out["annotate-widgets"] = true;
    } else if (arg.startsWith("--")) {
      const key = arg.slice(2);
      const val = argv[i + 1];
      if (!val || val.startsWith("--")) {
        throw new Error(`Missing value for --${key}`);
      }
      out[key] = val;
      i++;
    } else if (!out.input) {
      out.input = arg;
    } else {
      throw new Error(`Unexpected positional argument: ${arg}`);
    }
  }
  return out;
}

export async function runCli(argv: string[]): Promise<number> {
  const args = parseArgs(argv);
  const fromBundle = typeof args["from-bundle"] === "string" ? args["from-bundle"] : undefined;
  if (args.help || (!args.input && !fromBundle)) {
    console.log(
      "Usage: bun run extension/scripts/sanitize-fixture.ts (--input <file.html> | --from-bundle <bundle.json>) [--portal <portal>] [--out <dest.html>] [--host <hostname>] [--captured-at YYYY-MM-DD] [--manifest <manifest.json>] [--frame <N>] [--step <N> --step-name <Name> [--base-file <step1.html>]] [--prune-chrome] [--annotate-widgets] [--check]",
    );
    return args.help ? 0 : 2;
  }

  const allowedEmails = args["allow-email"]
    ? String(args["allow-email"])
        .split(",")
        .map(s => s.trim())
        .filter(Boolean)
    : undefined;

  let inputPath: string;
  let rawHtml: string;
  let bundleMeta: { portal: string; host: string; capturedAt: string } | undefined;

  if (fromBundle) {
    inputPath = resolve(fromBundle);
    let parsedJson: unknown;
    try {
      parsedJson = JSON.parse(await readFile(inputPath, "utf8"));
    } catch (e) {
      throw new Error(`Failed to parse bundle JSON ${basename(inputPath)}: ${e instanceof Error ? e.message : String(e)}`);
    }
    const bundle = parseDiagnosticBundle(parsedJson);
    const screen = screenDiagnosticBundle(bundle, []);
    if (!screen.ok) {
      const summary = screen.reasons.join(", ");
      if (args.check) {
        console.error(`FAIL [bundle] ${summary}`);
        return 1;
      }
      throw new Error(`Diagnostic bundle failed screening: ${summary}`);
    }
    let frameIndex = 0;
    if (args.frame !== undefined) {
      const rawIdx = String(args.frame).trim();
      if (!/^[0-9]+$/.test(rawIdx)) {
        throw new Error(`Invalid --frame value: ${String(args.frame)} (must be a non-negative integer)`);
      }
      frameIndex = Number(rawIdx);
    }
    const frame = bundle.frames[frameIndex];
    if (!frame) {
      throw new Error(`Frame index ${frameIndex} out of range (bundle has ${bundle.frames.length} frame(s))`);
    }
    rawHtml = frame.html;
    bundleMeta = {
      portal: (frame.portal || bundle.meta.portal || "").trim().toLowerCase(),
      host: (frame.host || bundle.meta.topHost || "").trim().toLowerCase(),
      capturedAt: (bundle.capturedAt || new Date().toISOString()).slice(0, 10),
    };
  } else {
    inputPath = resolve(String(args.input));
    rawHtml = await readFile(inputPath, "utf8");
  }

  if (args.check) {
    const violations = scanFixtureViolations(rawHtml, { allowedEmails });
    if (violations.length > 0) {
      for (const v of violations) console.error(`FAIL [${v.kind}] ${v.detail}`);
      return 1;
    }
    console.log(`ok ${basename(inputPath)}: 0 violations`);
    return 0;
  }

  const portal = String(args.portal ?? bundleMeta?.portal ?? "").trim().toLowerCase();
  if (!portal) {
    throw new Error("--portal is required (e.g. greenhouse, lever, ashby, workday, icims, successfactors)");
  }
  const defaultFixturesDir = resolve(import.meta.dir, "../test/fixtures");
  const capturedAt = String(args["captured-at"] ?? bundleMeta?.capturedAt ?? new Date().toISOString().slice(0, 10));
  const outPath = resolve(
    args.out ? String(args.out) : join(defaultFixturesDir, `${portal}-${capturedAt.slice(0, 7)}.html`),
  );
  const host = String(args.host ?? bundleMeta?.host ?? "");
  const manifestPath = resolve(args.manifest ? String(args.manifest) : join(dirname(outPath), "manifest.json"));

  // --step is checked whole before anything is written: "2.5" or "2junk" is refused, not read as 2.
  let stepNum: number | undefined;
  if (args.step !== undefined) {
    const raw = String(args.step).trim();
    const n = Number(raw);
    if (!/^[1-9][0-9]*$/.test(raw) || !Number.isSafeInteger(n)) {
      throw new Error(`Invalid --step value: ${String(args.step)} (must be a whole number >= 1)`);
    }
    stepNum = n;
  }

  // --from-bundle always annotates interactive widgets via annotateEvalWidgets so cmd/autofill-eval can replay it.
  const annotateWidgets = Boolean(fromBundle) || args["annotate-widgets"] === true;

  const result = sanitizeHtml(rawHtml, {
    portal,
    host,
    capturedAt,
    rejectViolations: true,
    allowedEmails,
    pruneChrome: args["prune-chrome"] === true,
    annotateWidgets,
  });

  await mkdir(dirname(outPath), { recursive: true });
  await writeFile(outPath, result.html, "utf8");

  const relFile = relative(dirname(manifestPath), outPath).replaceAll("\\", "/");
  const sourceKind = (args["source-kind"] === "synthetic" ? "synthetic" : "real_capture") as FixtureSourceKind;
  const domFingerprint = computeDomFingerprint(result.html);

  const stepName = args["step-name"] ? String(args["step-name"]).trim() : undefined;

  let entryFile = relFile;
  let addStep: MultiStepCaptureInput | undefined;
  if (stepNum !== undefined) {
    const baseFile = args["base-file"] ? String(args["base-file"]) : relFile;
    entryFile = stepNum === 1 ? relFile : baseFile;
    addStep = { step: stepNum, name: stepName || (stepNum === 1 ? "Application" : `Step ${stepNum}`), file: relFile };
  }

  await updateFixtureManifest(manifestPath, {
    portal,
    file: entryFile,
    host,
    capturedAt,
    sanitizedBy: "extension/scripts/sanitize-fixture.ts",
    sourceKind,
    domFingerprint,
  }, { addStep });

  console.log(
    `sanitized ${basename(inputPath)} -> ${outPath} (scripts=${result.stats.scriptsRemoved}, handlers=${result.stats.eventHandlersRemoved}, urls=${result.stats.remoteUrlsStripped}, csrf=${result.stats.csrfTokensRemoved}, state=${result.stats.stateBlocksRemoved}, chrome=${result.stats.chromePruned}, widgets=${result.stats.widgetsAnnotated}, valuesCleared=${result.stats.valuesCleared}, fingerprint=${domFingerprint})`,
  );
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
