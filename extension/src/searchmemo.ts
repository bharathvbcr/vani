/**
 * Search boxes that Fill found to list nothing until something is typed, remembered so the next Fill does not wait for
 * a list that never opens (about 800 ms a field, fill.ts driveCombo). A field is told apart by the host and by its own
 * name or automation id; the page's label text is not kept, and nothing personal is in a key. The set is bounded,
 * newest last, each entry expires after SEARCH_MEMO_TTL_MS, and the set is pruned whenever it is written. It lives in a
 * store (chrome.storage.local: a content script cannot read chrome.storage.session) when there is one; without it, or
 * when it throws, in memory.
 */

export const SEARCH_MEMO_ENTRIES = 500;
export const SEARCH_MEMO_TTL_MS = 14 * 24 * 3_600_000;
/** Longest host and field id kept in a key: page-controlled strings do not grow the set without bound. */
const PART_MAX = 200;

/** Where the entries (key and when it was found), oldest first, are kept. `load` returns whatever was saved (validated here). */
export interface SearchMemoStore {
  load(): Promise<unknown>;
  save(entries: Array<[string, number]>): Promise<void>;
}

export interface SearchMemo {
  has(host: string, field: { name: string; automationId: string }): Promise<boolean>;
  add(host: string, field: { name: string; automationId: string }): Promise<void>;
  remove(host: string, field: { name: string; automationId: string }): Promise<void>;
}

/** The key for a field, or null when it has no name or id to tell it apart by (then nothing is remembered). */
export function searchKey(host: string, field: { name: string; automationId: string }): string | null {
  const id = field.automationId || field.name;
  if (typeof host !== "string" || host === "" || typeof id !== "string" || id === "") return null;
  return JSON.stringify([host.slice(0, PART_MAX), id.slice(0, PART_MAX)]);
}

export function createSearchMemo(store?: SearchMemoStore, entries = SEARCH_MEMO_ENTRIES, ttlMs = SEARCH_MEMO_TTL_MS, now: () => number = Date.now): SearchMemo {
  let memory: Array<[string, number]> = [];
  let behind = false; // the last save failed: memory is ahead of the store
  let chain: Promise<unknown> = Promise.resolve();
  const locked = <T>(fn: () => Promise<T>): Promise<T> => {
    const next = chain.then(fn, fn);
    chain = next.catch(() => undefined);
    return next;
  };

  /** Live entries only, within the bound. */
  const live = (list: Array<[string, number]>): Array<[string, number]> => {
    const t = now();
    return list.filter(e => t - e[1] < ttlMs).slice(-entries);
  };

  async function read(): Promise<Array<[string, number]>> {
    if (!store || behind) return live(memory);
    try {
      const raw = await store.load();
      if (!Array.isArray(raw)) return [];
      const ok: Array<[string, number]> = [];
      for (const e of raw) if (Array.isArray(e) && e.length === 2 && typeof e[0] === "string" && typeof e[1] === "number" && Number.isFinite(e[1])) ok.push([e[0], e[1]]);
      return live(ok);
    } catch { return live(memory); }
  }

  return {
    has: (host, field) => {
      const k = searchKey(host, field);
      return k === null ? Promise.resolve(false) : locked(async () => (await read()).some(e => e[0] === k));
    },
    add: (host, field) => {
      const k = searchKey(host, field);
      if (k === null) return Promise.resolve();
      return locked(async () => {
        const kept = (await read()).filter(e => e[0] !== k);
        kept.push([k, now()]);
        memory = kept.slice(-entries);
        if (!store) return;
        try { await store.save(memory); behind = false; } catch { behind = true; }
      });
    },
    remove: (host, field) => {
      const k = searchKey(host, field);
      if (k === null) return Promise.resolve();
      return locked(async () => {
        const current = await read();
        const kept = current.filter(e => e[0] !== k);
        if (kept.length === current.length) return;
        memory = kept;
        if (!store) return;
        try { await store.save(memory); behind = false; } catch { behind = true; }
      });
    },
  };
}
