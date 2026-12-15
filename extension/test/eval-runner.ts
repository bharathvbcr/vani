#!/usr/bin/env bun
// Headless Chromium cross-runtime autofill stage runner.
//
// Runs Stage 1 (deterministic fill) and Stage 2 (embedding similarity: replay or live) across all
// six ATS portal fixtures in extension/test/fixtures/manifest.json and exports structured
// per-portal JSON payloads containing observed DOM field states and AutofillRequest objects
// matching extension/src/autofilljob.ts and internal/autofill/autofill.go.
//
// Usage:
//   bun run extension/test/eval-runner.ts \
//     [--chrome /usr/bin/google-chrome] \
//     [--fixtures extension/test/fixtures] \
//     [--persona extension/test/fixtures/eval-persona-bank.json] \
//     [--similar-replay extension/test/fixtures/eval-similar-replay.json] \
//     [--similar-url http://127.0.0.1:PORT/similar] \
//     [--mode replay|live] \
//     --out /tmp/autofill-eval-payloads
import { type ChildProcess, spawn } from "node:child_process";
import { existsSync } from "node:fs";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, normalize, resolve } from "node:path";
import type { Readable, Writable } from "node:stream";
import { type FixtureManifest, fixtureIdOf } from "../scripts/sanitize-fixture";
import type { EvalStageOutput, PersonaBankFixture } from "./eval-page";

type Json = Record<string, unknown>;

interface SimilarReplayEntry {
  a: string;
  b: string;
  cos: number;
  tier: "likely" | "possible";
}

interface SimilarReplayFile {
  version: number;
  pairs: SimilarReplayEntry[];
}

interface PortalEvalPayload {
  version: 1;
  fixture_id: string;
  portal: string;
  fixture: string;
  host: string;
  url: string;
  mode: "replay" | "live";
  deterministic: EvalStageOutput;
  embedding: EvalStageOutput;
}

const STEP_MS = 20_000;
const root = normalize(join(import.meta.dir, ".."));

function resolveChromePath(explicit?: string): string {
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

function parseArgs(argv: string[]): Record<string, string> {
  const out: Record<string, string> = {};
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i]!;
    if (!arg.startsWith("--")) continue;
    const key = arg.slice(2);
    const val = argv[i + 1];
    if (!val || val.startsWith("--")) throw new Error(`Missing value for --${key}`);
    out[key] = val;
    i++;
  }
  return out;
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
    await Bun.sleep(50);
  }
}

class Cdp {
  private next = 0;
  private readonly pending = new Map<number, { resolve: (v: Json) => void; reject: (e: Error) => void }>();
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
  async eval<T>(session: string, expression: string): Promise<T> {
    const r = await this.send("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true }, session);
    if (r.exceptionDetails) throw new Error(JSON.stringify(r.exceptionDetails).slice(0, 600));
    return (r.result as { value: T }).value;
  }
}

function answerSimilarReplay(
  replay: SimilarReplayFile,
  req: { texts?: unknown; split?: unknown; private?: unknown; minCos?: unknown },
): Json {
  const texts = Array.isArray(req.texts) ? req.texts.filter((t): t is string => typeof t === "string") : [];
  const split = typeof req.split === "number" ? req.split : 0;
  const minCos = typeof req.minCos === "number" ? req.minCos : 0;
  const lookup = new Map<string, { cos: number; tier: "likely" | "possible" }>();
  for (const p of replay.pairs) {
    lookup.set(`${p.a.toLowerCase()}\0${p.b.toLowerCase()}`, { cos: p.cos, tier: p.tier });
    lookup.set(`${p.b.toLowerCase()}\0${p.a.toLowerCase()}`, { cos: p.cos, tier: p.tier });
  }
  const pairs: Array<{ a: number; b: number; cos: number; tier: "likely" | "possible" }> = [];
  for (let a = 0; a < split && a < texts.length; a++) {
    for (let b = split; b < texts.length; b++) {
      const hit = lookup.get(`${texts[a]!.toLowerCase()}\0${texts[b]!.toLowerCase()}`);
      if (hit && hit.cos >= minCos) {
        pairs.push({ a, b, cos: hit.cos, tier: hit.tier });
      }
    }
  }
  return { available: true, split, private: req.private === true, pairs };
}

async function main(): Promise<void> {
  const args = parseArgs(process.argv.slice(2));
  const outDir = resolve(args.out ?? "/tmp/autofill-eval-payloads");
  const fixturesDir = resolve(args.fixtures ?? join(root, "test/fixtures"));
  const personaPath = resolve(args.persona ?? join(fixturesDir, "eval-persona-bank.json"));
  const similarReplayPath = resolve(args["similar-replay"] ?? join(fixturesDir, "eval-similar-replay.json"));
  const mode = (args.mode === "live" ? "live" : "replay") as "replay" | "live";
  const externalSimilarUrl = args["similar-url"];
  const chromePath = resolveChromePath(args.chrome);

  const manifest = JSON.parse(await readFile(join(fixturesDir, "manifest.json"), "utf8")) as FixtureManifest;
  const persona = JSON.parse(await readFile(personaPath, "utf8")) as PersonaBankFixture;
  const similarReplay = JSON.parse(await readFile(similarReplayPath, "utf8")) as SimilarReplayFile;

  // Build browser-side harness bundle into a temp directory.
  const tmp = await mkdtemp(join(tmpdir(), "vani-eval-"));
  let chrome: ChildProcess | undefined;
  let server: { port: number; stop(force?: boolean): void } | undefined;

  try {
    const build = await Bun.build({
      entrypoints: [join(root, "test/eval-page.ts")],
      outdir: tmp,
      naming: "eval-page.js",
      target: "browser",
      format: "iife",
    });
    if (!build.success) {
      throw new Error(`eval-page.ts build failed: ${build.logs.map(String).join("\n")}`);
    }
    const harnessJs = await readFile(join(tmp, "eval-page.js"), "utf8");

    const fixturesById = new Map<string, { html: string; host: string; file: string; portal: string }>();
    const hosts = new Set<string>();
    for (const entry of manifest.fixtures) {
      const fixtureId = fixtureIdOf(entry);
      const html = await readFile(join(fixturesDir, entry.file), "utf8");
      fixturesById.set(fixtureId, { html, host: entry.host, file: entry.file, portal: entry.portal });
      hosts.add(entry.host);
    }

    const served = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(req) {
        const url = new URL(req.url);
        if (url.pathname === "/__eval-page.js") {
          return new Response(harnessJs, { headers: { "content-type": "application/javascript; charset=utf-8" } });
        }
        if (url.pathname === "/__similar" && req.method === "POST") {
          const body = await req.json() as Record<string, unknown>;
          if (mode === "live" && externalSimilarUrl) {
            const upstream = await fetch(externalSimilarUrl, {
              method: "POST",
              headers: { "content-type": "application/json" },
              body: JSON.stringify(body),
            });
            return new Response(await upstream.text(), {
              status: upstream.status,
              headers: { "content-type": "application/json" },
            });
          }
          return Response.json(answerSimilarReplay(similarReplay, body));
        }
        const m = /^\/fixture\/([a-zA-Z0-9._-]+)$/.exec(url.pathname);
        if (m) {
          const item = fixturesById.get(m[1]!);
          if (!item) return new Response("not found", { status: 404 });
          // Inject harness script into the served response only; committed fixtures stay script-free.
          const injected = item.html.includes("</body>")
            ? item.html.replace("</body>", `<script src="/__eval-page.js"></script></body>`)
            : `${item.html}\n<script src="/__eval-page.js"></script>`;
          return new Response(injected, { headers: { "content-type": "text/html; charset=utf-8" } });
        }
        return new Response("not found", { status: 404 });
      },
    });
    server = { port: served.port ?? 0, stop: served.stop.bind(served) };

    chrome = spawn(chromePath, [
      "--headless=new",
      "--no-sandbox",
      "--disable-gpu",
      "--disable-dev-shm-usage",
      `--user-data-dir=${join(tmp, "profile")}`,
      "--remote-debugging-pipe",
      "about:blank",
    ], { stdio: ["ignore", "ignore", "pipe", "pipe", "pipe"] });

    const cdp = new Cdp(chrome.stdio[3] as Writable, chrome.stdio[4] as Readable);
    const { targetInfos } = await cdp.send("Target.getTargets") as { targetInfos: Array<{ targetId: string; type: string }> };
    let pageTarget = targetInfos.find(t => t.type === "page");
    if (!pageTarget) {
      const created = await cdp.send("Target.createTarget", { url: "about:blank" }) as { targetId: string };
      pageTarget = { targetId: created.targetId, type: "page" };
    }
    const { sessionId: pg } = await cdp.send("Target.attachToTarget", { targetId: pageTarget.targetId, flatten: true }) as { sessionId: string };
    await cdp.send("Page.enable", {}, pg);
    await cdp.send("Runtime.enable", {}, pg);

    await mkdir(outDir, { recursive: true });
    const exportedFiles: Array<{ fixture_id: string; portal: string; payload_file: string; labels_file: string }> = [];

    for (const entry of manifest.fixtures) {
      const fixtureId = fixtureIdOf(entry);
      const url = `http://127.0.0.1:${server.port}/fixture/${encodeURIComponent(fixtureId)}`;
      const job = {
        company: entry.portal === "greenhouse" ? "Anthropic" : "Acme",
        title: "Software Engineer",
        description: "Build reliable systems.",
      };

      const runStage = async (stage: "deterministic" | "embedding"): Promise<EvalStageOutput> => {
        await cdp.send("Page.navigate", { url }, pg);
        await until(
          () => cdp.eval<boolean>(pg, `document.readyState === "complete" && typeof window.__vaniEvalRun === "function"`),
          STEP_MS,
          `${fixtureId} (${stage}) page ready`,
        );
        const evalOpts = {
          host: entry.host,
          href: `https://${entry.host}/apply`,
          job,
          stage,
          ...(stage === "embedding" ? { similarUrl: "/__similar" } : {}),
        };
        return cdp.eval<EvalStageOutput>(
          pg,
          `window.__vaniEvalRun(${JSON.stringify(persona)}, ${JSON.stringify(evalOpts)})`,
        );
      };

      const deterministic = await runStage("deterministic");
      const embedding = await runStage("embedding");

      if (deterministic.submit_attempted || embedding.submit_attempted) {
        throw new Error(`${fixtureId}: no-auto-submit invariant violated`);
      }

      const payload: PortalEvalPayload = {
        version: 1,
        fixture_id: fixtureId,
        portal: entry.portal,
        fixture: entry.file,
        host: entry.host,
        url: `https://${entry.host}/apply`,
        mode,
        deterministic,
        embedding,
      };
      const payloadFile = `${fixtureId}.payload.json`;
      await writeFile(join(outDir, payloadFile), JSON.stringify(payload, null, 2) + "\n", "utf8");
      const labelsFile = entry.file.replace(/\.html$/i, ".labels.json");
      exportedFiles.push({ fixture_id: fixtureId, portal: entry.portal, payload_file: payloadFile, labels_file: labelsFile });
      console.log(
        `exported ${fixtureId.padEnd(28)} portal=${entry.portal.padEnd(14)} fields=${deterministic.observed.length} det_filled=${deterministic.observed.filter(f => f.filled).length} emb_filled=${embedding.observed.filter(f => f.filled).length} wire_fields=${embedding.request?.fields.length ?? 0}`,
      );
    }

    await writeFile(
      join(outDir, "index.json"),
      JSON.stringify({ version: 1, mode, portals: exportedFiles }, null, 2) + "\n",
      "utf8",
    );
    console.log(`wrote ${exportedFiles.length} portal payloads to ${outDir}`);
  } finally {
    server?.stop(true);
    chrome?.kill("SIGKILL");
    await rm(tmp, { recursive: true, force: true }).catch(() => {});
  }
}

main().catch(err => {
  console.error(err instanceof Error ? err.stack ?? err.message : String(err));
  process.exit(1);
});
