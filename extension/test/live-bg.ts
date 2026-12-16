// Background entry for the live check and unpacked-extension CDP eval harness only
// (test/live.ts, test/eval-runner.ts): the real background worker, plus the frame fan-out
// exposed on the worker's global so the harness can call it the way the popup does, and
// deterministic test hooks for `similar` and `autofill` native-messaging jobs routed to
// local loopback (127.0.0.1) endpoints. The test build strips `key` and `nativeMessaging`,
// so it can never reach a developer's local Mac app or real saved answers.
// Never shipped.
import { similarCache, toTabFrames } from "../src/background";
import { mergeFill, sumCaptures } from "../src/frames";
import { postLoopbackJson } from "./loopback-post";

interface SimilarCall { startedAt: number; resolvedAt: number; texts: number; split: number }
interface SimilarStub {
  enabled: boolean;
  delayMs: number;
  /** Substrings: the page label (first side of the request) and the saved wording (second side) that read alike. */
  pair: { label: string; saved: string } | null;
  /** Optional loopback HTTP endpoint (http://127.0.0.1:PORT/similar) served by cmd/autofill-eval. */
  url: string | null;
  calls: SimilarCall[];
  /** The ops the stand-in refused, as the missing nativeMessaging permission would. */
  refused: string[];
}

interface AutofillStub {
  enabled: boolean;
  /** Loopback HTTP endpoint (http://127.0.0.1:PORT/autofill?portal=...&step=...) served by cmd/autofill-eval. */
  url: string | null;
  calls: number;
  lastRequest: unknown;
  lastReply: unknown;
  reset(): void;
}

interface SyntheticPdfDoc {
  name: string;
  pdf: string;
  bytes: number;
  pickedAt: string;
  body?: string;
}

interface DocumentsStub {
  enabled: boolean;
  resume: SyntheticPdfDoc | null;
  cover: SyntheticPdfDoc | null;
  calls: Array<{ op: string; key?: string }>;
  reset(): void;
}

const similar: SimilarStub = { enabled: false, delayMs: 0, pair: null, url: null, calls: [], refused: [] };
const autofillJobs = new Map<string, unknown>();
let nextJobId = 0;

const autofill: AutofillStub = {
  enabled: false,
  url: null,
  calls: 0,
  lastRequest: null,
  lastReply: null,
  reset() {
    this.calls = 0;
    this.lastRequest = null;
    this.lastReply = null;
    autofillJobs.clear();
  },
};

const documents: DocumentsStub = {
  enabled: false,
  resume: null,
  cover: null,
  calls: [],
  reset() {
    this.enabled = false;
    this.resume = null;
    this.cover = null;
    this.calls = [];
  },
};

function isLoopbackUrl(u: string | null): u is string {
  if (!u) return false;
  try {
    const parsed = new URL(u);
    return parsed.protocol === "http:" && parsed.hostname === "127.0.0.1";
  } catch {
    return false;
  }
}

function pairsFor(texts: string[], split: number): Array<{ a: number; b: number; cos: number; tier: "likely" }> {
  if (!similar.pair) return [];
  const { label, saved } = similar.pair;
  const a = texts.findIndex((t, i) => i < split && t.toLowerCase().includes(label));
  const b = texts.findIndex((t, i) => i >= split && t.toLowerCase().includes(saved));
  return a >= 0 && b >= 0 ? [{ a, b, cos: 0.97, tier: "likely" }] : [];
}

// Frozen and defined as a fixed property: Chrome 158 installs its own `browser` API surface onto this global the first time the worker uses
// an API, and onto a plain object it replaced `runtime`, so the stand-in below was there on some runs and gone on others.
const stubBrowserObj = {
  runtime: {
    async sendNativeMessage(_host: string, msg: unknown): Promise<unknown> {
      const m = msg as { op?: unknown; key?: unknown; kind?: unknown; request?: unknown; job?: unknown; texts?: unknown; split?: unknown; private?: unknown; min_cos?: unknown };

      if (documents.enabled && (m.op === "resumeGet" || m.op === "resumeInfo" || m.op === "coverGet" || m.op === "coverInfo")) {
        documents.calls.push({ op: m.op, ...(typeof m.key === "string" ? { key: m.key } : {}) });
        if (m.op === "resumeGet") {
          const doc = documents.resume;
          return doc
            ? { found: true, name: doc.name, pdf: doc.pdf, bytes: doc.bytes, pickedAt: doc.pickedAt }
            : { found: false };
        }
        if (m.op === "resumeInfo") {
          const doc = documents.resume;
          return doc
            ? { found: true, name: doc.name, bytes: doc.bytes, pickedAt: doc.pickedAt }
            : { found: false };
        }
        if (m.op === "coverGet") {
          const doc = documents.cover;
          return doc
            ? { found: true, name: doc.name, pdf: doc.pdf, bytes: doc.bytes, body: doc.body ?? "", pickedAt: doc.pickedAt }
            : { found: false };
        }
        if (m.op === "coverInfo") {
          const doc = documents.cover;
          return doc
            ? { found: true, name: doc.name, bytes: doc.bytes, pickedAt: doc.pickedAt }
            : { found: false };
        }
      }

      if (m.op === "similar") {
        if (!similar.enabled || !Array.isArray(m.texts) || typeof m.split !== "number") {
          similar.refused.push(String(m.op));
          throw new Error("native messaging is not available in the live build");
        }
        const call: SimilarCall = { startedAt: Date.now(), resolvedAt: 0, texts: m.texts.length, split: m.split };
        similar.calls.push(call);
        if (isLoopbackUrl(similar.url)) {
          const res = await postLoopbackJson(similar.url, {
            texts: m.texts,
            split: m.split,
            private: m.private === true,
            minCos: typeof m.min_cos === "number" ? m.min_cos : 0,
          });
          const reply = res.ok ? res.json : { available: false, reason: `HTTP ${res.status}` };
          call.resolvedAt = Date.now();
          return reply;
        }
        await new Promise(r => setTimeout(r, similar.delayMs));
        const reply = { available: true, split: m.split, private: m.private === true, pairs: pairsFor(m.texts as string[], m.split) };
        call.resolvedAt = Date.now();
        return reply;
      }

      if (autofill.enabled && isLoopbackUrl(autofill.url)) {
        if (m.op === "contacts") {
          // Signal that no Jarvis catalog exists behind this loopback test host so
          // content.ts's loadContainmentContacts() completes with {} without any production bypass.
          return { error: "no jarvis in eval host", code: "unsupported", jarvis_owns_contacts: false };
        }
        if (m.op === "jobStart" && m.kind === "autofill") {
          autofill.calls++;
          autofill.lastRequest = m.request;
          // A non-2xx bridge reply carries {error, code} as JSON; parse it like a 2xx one so the job reports it.
          const res = await postLoopbackJson(autofill.url, m.request, undefined, { parseErrorBody: true });
          const reply = res.json;
          autofill.lastReply = reply;
          const id = `eval-job-${++nextJobId}`;
          autofillJobs.set(id, reply);
          return { job: id };
        }
        if (m.op === "jobResult" && typeof m.job === "string") {
          if (!autofillJobs.has(m.job)) {
            return { error: "no such job", code: "no_such_job" };
          }
          const reply = autofillJobs.get(m.job);
          autofillJobs.delete(m.job);
          return { done: true, reply };
        }
      }

      similar.refused.push(String(m.op));
      throw new Error("native messaging is not available in the live build");
    },
  },
};
Object.freeze(stubBrowserObj.runtime);
Object.freeze(stubBrowserObj);
Object.defineProperty(globalThis, "browser", { configurable: false, writable: false, value: stubBrowserObj });

(globalThis as Record<string, unknown>).vaniLive = {
  toFrames: toTabFrames,
  mergeFill,
  sumCaptures,
  similar,
  autofill,
  documents,
  clearSimilarCache: () => similarCache.clear(),
};
