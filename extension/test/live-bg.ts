// Background entry for the live check only (test/live.ts): the real background
// worker, plus the frame fan-out exposed on the worker's global so the harness
// can call it the way the popup does, and a stand-in for the Mac app's `similar`
// op. The live build has no nativeMessaging, so every native call is refused as it
// always was; only `similar`, and only once the harness turns it on, is answered:
// after a delay, with one pair the harness names (a page question and a saved
// wording that read alike), and every call is logged with its start and end time.
// Never shipped.
import { toTabFrames } from "../src/background";
import { mergeFill, sumCaptures } from "../src/frames";

interface SimilarCall { startedAt: number; resolvedAt: number; texts: number; split: number }
interface SimilarStub {
  enabled: boolean;
  delayMs: number;
  /** Substrings: the page label (first side of the request) and the saved wording (second side) that read alike. */
  pair: { label: string; saved: string } | null;
  calls: SimilarCall[];
  /** The ops the stand-in refused, as the missing nativeMessaging permission would. */
  refused: string[];
}

const similar: SimilarStub = { enabled: false, delayMs: 0, pair: null, calls: [], refused: [] };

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
      const m = msg as { op?: unknown; texts?: unknown; split?: unknown; private?: unknown };
      if (!similar.enabled || m.op !== "similar" || !Array.isArray(m.texts) || typeof m.split !== "number") {
        similar.refused.push(String(m.op));
        throw new Error("native messaging is not available in the live build");
      }
      const call: SimilarCall = { startedAt: Date.now(), resolvedAt: 0, texts: m.texts.length, split: m.split };
      similar.calls.push(call);
      await new Promise(r => setTimeout(r, similar.delayMs));
      const reply = { available: true, split: m.split, private: m.private === true, pairs: m.private === true ? [] : pairsFor(m.texts as string[], m.split) };
      call.resolvedAt = Date.now();
      return reply;
    },
  },
};
Object.freeze(stubBrowserObj.runtime);
Object.freeze(stubBrowserObj);
Object.defineProperty(globalThis, "browser", { configurable: false, writable: false, value: stubBrowserObj });

(globalThis as Record<string, unknown>).vaniLive = { toFrames: toTabFrames, mergeFill, sumCaptures, similar };
