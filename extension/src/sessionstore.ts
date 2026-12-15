// Shared session-storage-backed bounded map store with write serialization and dirty-flag fallback.
// Free of DOM and chrome.* globals so `bun test` runs it directly.
import { createLock } from "./guards";

export interface SessionMapBacking<T> {
  load(): Promise<Record<string, T>>;
  save(entries: Record<string, T>): Promise<void>;
}

export interface SessionMapStoreOptions<T> {
  store?: SessionMapBacking<T>;
  maxEntries: number;
  /** Validate and optionally normalize one stored entry; return null to drop malformed or expired rows. */
  sanitize(raw: unknown): T | null;
  /** Higher value is kept when trimming to `maxEntries` (e.g. `entry.expires` or `entry.at`). */
  sortKey(entry: T): number;
  /** Optional class ranked ahead of sortKey when trimming: every entry of a higher rank is kept before any
   *  entry of a lower one (e.g. a pending submit outranks an unconfirmed one), sortKey ordering within a rank. */
  rank?(entry: T): number;
}

export interface SessionMapIO<T> {
  read(): Promise<Record<string, T>>;
  /**
   * `strict`: a failed save rejects (after keeping the cache as usual), for a write whose caller must know it will survive
   * a worker restart before acting on it.
   */
  write(next: Record<string, T>, opts?: { strict?: boolean }): Promise<void>;
}

export interface SessionMapStore<T> {
  withLock<R>(op: (io: SessionMapIO<T>) => Promise<R>): Promise<R>;
  get(key: string): Promise<T | null>;
  clear(): Promise<void>;
}

/**
 * A serialized key-value table backed by an optional session store (e.g. `chrome.storage.session`).
 * When `store.save` throws, the updated in-memory `cache` is kept and `unsaved` is set to `true` so
 * subsequent `read()` calls serve `cache` instead of stale session storage until a later `save` succeeds.
 */
export function createSessionMapStore<T>(opts: SessionMapStoreOptions<T>): SessionMapStore<T> {
  let memory: Record<string, T> = {};
  const backing: SessionMapBacking<T> = opts.store ?? {
    load: async () => memory,
    save: async v => { memory = v; },
  };
  let cache: Record<string, T> = {};
  let unsaved = false;
  const locked = createLock();

  async function read(): Promise<Record<string, T>> {
    let raw: unknown;
    if (unsaved) {
      raw = cache;
    } else {
      try {
        raw = await backing.load();
      } catch {
        raw = cache;
      }
    }
    const live: Record<string, T> = {};
    if (typeof raw === "object" && raw !== null && !Array.isArray(raw)) {
      for (const [k, v] of Object.entries(raw)) {
        const clean = opts.sanitize(v);
        if (clean !== null) live[k] = clean;
      }
    }
    return live;
  }

  async function write(next: Record<string, T>, wopts?: { strict?: boolean }): Promise<void> {
    const keep = Object.entries(next)
      .sort((a, b) => (opts.rank ? opts.rank(b[1]) - opts.rank(a[1]) : 0) || opts.sortKey(b[1]) - opts.sortKey(a[1]))
      .slice(0, opts.maxEntries);
    cache = Object.fromEntries(keep);
    try {
      await backing.save(cache);
      unsaved = false;
    } catch (e) {
      unsaved = true;
      if (wopts?.strict) throw e;
    }
  }

  const io: SessionMapIO<T> = { read, write };

  return {
    withLock: op => locked(() => op(io)),
    get: key => locked(async () => (await read())[key] ?? null),
    clear: () => locked(() => write({})),
  };
}
