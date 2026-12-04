/**
 * A short memory of the meaning check's replies (background.ts, the "similar" message). Labels repeat from one Fill to the next
 * on the same portal, and every request is a native round trip of seconds; the same texts, split and floor give the same
 * pairs. Keyed by the request's content and never by the bank's revision, which changes after every Fill (fill counts).
 * Only a reading that ran (available) for a request that carried no values (private false) is kept: an error, a check that
 * did not run, and every private request go to the host each time.
 */

export const SIMILAR_CACHE_ENTRIES = 64;
export const SIMILAR_CACHE_TTL_MS = 10 * 60_000;
/** A request with more label text than this is not kept: the cache stays bounded in bytes as well as entries. */
export const SIMILAR_CACHE_MAX_CHARS = 20_000;

export interface SimilarKey { texts: readonly string[]; split: number; minCos: number; private: boolean }

export interface SimilarCache {
  /** The kept reply for this request, or undefined. A hit is moved to the newest place. */
  get(req: SimilarKey): unknown;
  /** Keep the reply when the request and the reply are both eligible. */
  set(req: SimilarKey, reply: unknown): void;
  clear(): void;
  readonly size: number;
}

function keyOf(req: SimilarKey): string | null {
  if (req.private) return null;
  let chars = 0;
  for (const t of req.texts) chars += t.length;
  if (chars > SIMILAR_CACHE_MAX_CHARS) return null;
  return JSON.stringify([req.texts, req.split, req.minCos]);
}

function ran(reply: unknown): boolean {
  return typeof reply === "object" && reply !== null && !Array.isArray(reply)
    && (reply as Record<string, unknown>).available === true && !("error" in reply);
}

export function createSimilarCache(now: () => number, entries = SIMILAR_CACHE_ENTRIES, ttlMs = SIMILAR_CACHE_TTL_MS): SimilarCache {
  const kept = new Map<string, { reply: unknown; at: number }>();
  return {
    get(req) {
      const k = keyOf(req);
      if (k === null) return undefined;
      const hit = kept.get(k);
      if (!hit) return undefined;
      if (now() - hit.at >= ttlMs) { kept.delete(k); return undefined; }
      kept.delete(k);
      kept.set(k, hit);
      return hit.reply;
    },
    set(req, reply) {
      const k = keyOf(req);
      if (k === null || !ran(reply)) return;
      kept.delete(k);
      kept.set(k, { reply, at: now() });
      while (kept.size > entries) kept.delete(kept.keys().next().value as string);
    },
    clear() { kept.clear(); },
    get size() { return kept.size; },
  };
}
