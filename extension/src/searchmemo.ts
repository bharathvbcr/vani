/**
 * Search boxes that Fill found to list nothing until something is typed, remembered so the next Fill does not wait for
 * a list that never opens (about 800 ms a field, fill.ts driveCombo). A field is told apart by the host and by its own
 * name or automation id; the page's label text is not kept. The set is bounded, newest last, and lives in a store
 * (chrome.storage.session) when there is one; without it, or when it throws, in memory.
 */

export const SEARCH_MEMO_ENTRIES = 500;
/** Longest host and field id kept in a key: page-controlled strings do not grow the set without bound. */
const PART_MAX = 200;

/** Where the keys are kept, oldest first. `load` returns whatever was saved (validated here). */
export interface SearchMemoStore {
  load(): Promise<unknown>;
  save(keys: string[]): Promise<void>;
}

export interface SearchMemo {
  has(host: string, field: { name: string; automationId: string }): Promise<boolean>;
  add(host: string, field: { name: string; automationId: string }): Promise<void>;
}

/** The key for a field, or null when it has no name or id to tell it apart by (then nothing is remembered). */
export function searchKey(host: string, field: { name: string; automationId: string }): string | null {
  const id = field.automationId || field.name;
  if (typeof host !== "string" || host === "" || typeof id !== "string" || id === "") return null;
  return JSON.stringify([host.slice(0, PART_MAX), id.slice(0, PART_MAX)]);
}

export function createSearchMemo(store?: SearchMemoStore, entries = SEARCH_MEMO_ENTRIES): SearchMemo {
  let memory: string[] = [];
  let behind = false; // the last save failed: memory is ahead of the store
  let chain: Promise<unknown> = Promise.resolve();
  const locked = <T>(fn: () => Promise<T>): Promise<T> => {
    const next = chain.then(fn, fn);
    chain = next.catch(() => undefined);
    return next;
  };

  async function read(): Promise<string[]> {
    if (!store || behind) return memory;
    try {
      const raw = await store.load();
      return Array.isArray(raw) ? raw.filter((k): k is string => typeof k === "string").slice(-entries) : [];
    } catch { return memory; }
  }

  return {
    has: (host, field) => {
      const k = searchKey(host, field);
      return k === null ? Promise.resolve(false) : locked(async () => (await read()).includes(k));
    },
    add: (host, field) => {
      const k = searchKey(host, field);
      if (k === null) return Promise.resolve();
      return locked(async () => {
        const keys = (await read()).filter(x => x !== k);
        keys.push(k);
        memory = keys.slice(-entries);
        if (!store) return;
        try { await store.save(memory); behind = false; } catch { behind = true; }
      });
    },
  };
}
