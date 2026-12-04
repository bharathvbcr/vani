/**
 * A short memory of the meaning check's replies (background.ts, the "similar" message). Labels repeat from one Fill to the next
 * on the same portal, and every request is a native round trip of seconds; the same texts, split and floor give the same
 * pairs. Keyed by the request's content and never by the bank's revision, which changes after every Fill (fill counts).
 * Only a reading that ran (available) for a request that carried no values (private false) is kept: an error, a check that
 * did not run, and every private request go to the host each time.
 *
 * Chrome's background is a service worker and Safari's a non-persistent script, so memory alone is gone before the next
 * application. The entries are therefore also kept in a store (chrome.storage.session, background.ts), labels and replies
 * only; when there is no store or it throws, the in-memory copy serves, as the frame registry's does.
 */

export const SIMILAR_CACHE_ENTRIES = 64;
export const SIMILAR_CACHE_TTL_MS = 10 * 60_000;
/** A request with more label text than this is not kept: the cache stays bounded in bytes as well as entries. */
export const SIMILAR_CACHE_MAX_CHARS = 20_000;

export interface SimilarKey { texts: readonly string[]; split: number; minCos: number; private: boolean }

type Entry = { reply: unknown; at: number };
type Kept = Map<string, Entry>;

/** Where the entries are kept between worker runs, oldest first. `load` returns whatever was saved (validated here). */
export interface SimilarStore {
  load(): Promise<unknown>;
  save(entries: Array<[string, Entry]>): Promise<void>;
}

export interface SimilarCache {
  /** The kept reply for this request, or undefined. A hit is moved to the newest place. */
  get(req: SimilarKey): Promise<unknown>;
  /** Keep the reply when the request and the reply are both eligible. */
  set(req: SimilarKey, reply: unknown): Promise<void>;
  clear(): Promise<void>;
  size(): Promise<number>;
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

export function createSimilarCache(now: () => number, entries = SIMILAR_CACHE_ENTRIES, ttlMs = SIMILAR_CACHE_TTL_MS, store?: SimilarStore): SimilarCache {
  let memory: Kept = new Map();
  /** The last save failed: the store is behind memory, so memory is read until a save gets through. */
  let behind = false;
  let chain: Promise<unknown> = Promise.resolve();
  // Every read-modify-write runs alone: two Fills' requests must not overwrite one another's save.
  const locked = <T>(fn: () => Promise<T>): Promise<T> => {
    const next = chain.then(fn, fn);
    chain = next.catch(() => undefined);
    return next;
  };

  /** What the store holds, keeping only well-formed, live entries within the bound; the memory copy when the store throws. */
  async function read(): Promise<Kept> {
    if (!store || behind) return memory;
    let raw: unknown;
    try { raw = await store.load(); } catch { return memory; }
    const out: Kept = new Map();
    if (!Array.isArray(raw)) return out;
    const t = now();
    for (const e of raw) {
      if (!Array.isArray(e) || e.length !== 2 || typeof e[0] !== "string") continue;
      const v = e[1] as Partial<Entry> | null;
      if (typeof v !== "object" || v === null || typeof v.at !== "number" || !ran(v.reply) || t - v.at >= ttlMs) continue;
      out.set(e[0], { reply: v.reply, at: v.at });
    }
    while (out.size > entries) out.delete(out.keys().next().value as string);
    return out;
  }

  async function write(m: Kept): Promise<void> {
    memory = m;
    if (!store) return;
    try { await store.save([...m]); behind = false; } catch { behind = true; /* the in-memory copy still serves this worker */ }
  }

  return {
    get: req => locked(async () => {
      const k = keyOf(req);
      if (k === null) return undefined;
      const m = await read();
      const hit = m.get(k);
      if (!hit) { memory = m; return undefined; }
      m.delete(k);
      if (now() - hit.at >= ttlMs) { await write(m); return undefined; }
      m.set(k, hit);
      await write(m);
      return hit.reply;
    }),
    set: (req, reply) => locked(async () => {
      const k = keyOf(req);
      if (k === null || !ran(reply)) return;
      const m = await read();
      m.delete(k);
      m.set(k, { reply, at: now() });
      while (m.size > entries) m.delete(m.keys().next().value as string);
      await write(m);
    }),
    clear: () => locked(() => write(new Map())),
    size: () => locked(async () => (await read()).size),
  };
}
