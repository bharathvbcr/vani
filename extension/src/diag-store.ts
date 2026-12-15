// Local-first bounded IndexedDB ring buffer: max 50 runs, 10 MiB total, 14-day TTL.
import type { FillTraceV2, RedactedDomSnapshot } from "./fillreportwire";

export const DIAG_DB_NAME = "vani-diagnostics";
export const DIAG_STORE_NAME = "runs";
export const DIAG_MAX_RUNS = 50;
export const DIAG_MAX_BYTES = 10 * 1024 * 1024;
export const DIAG_TTL_MS = 14 * 24 * 60 * 60 * 1000;

export interface DiagRecord { id: string; createdAt: number; bytes: number; trace: FillTraceV2; snapshot?: RedactedDomSnapshot; }
export interface DiagStore { put(trace: FillTraceV2, snapshot?: RedactedDomSnapshot): Promise<void>; latest(): Promise<DiagRecord | null>; list(): Promise<DiagRecord[]>; clear(): Promise<void>; }

const req = <T>(r: IDBRequest<T>) => new Promise<T>((ok, no) => { r.onsuccess = () => ok(r.result); r.onerror = () => no(r.error); });

function pruneRecs(recs: DiagRecord[], nowMs = Date.now(), maxRuns = DIAG_MAX_RUNS, maxBytes = DIAG_MAX_BYTES, ttlMs = DIAG_TTL_MS) {
  const cut = nowMs - ttlMs, keep: DiagRecord[] = [], drop: string[] = [];
  let sum = 0;
  for (const r of recs.sort((a, b) => b.createdAt - a.createdAt)) (r.createdAt < cut || keep.length >= maxRuns || (keep.length > 0 && sum + r.bytes > maxBytes)) ? drop.push(r.id) : (keep.push(r), sum += r.bytes);
  return { keep, drop };
}

function openDiagDb(idb: IDBFactory, dbName = DIAG_DB_NAME): Promise<IDBDatabase> {
  return new Promise((ok, no) => {
    const r = idb.open(dbName, 1);
    r.onupgradeneeded = () => { if (!r.result.objectStoreNames.contains(DIAG_STORE_NAME)) r.result.createObjectStore(DIAG_STORE_NAME, { keyPath: "id" }); };
    r.onsuccess = () => ok(r.result);
    r.onerror = () => no(r.error);
  });
}

async function runTx<T>(db: IDBDatabase, mode: IDBTransactionMode, fn: (st: IDBObjectStore) => Promise<T>): Promise<T> {
  const tx = db.transaction(DIAG_STORE_NAME, mode), out = await fn(tx.objectStore(DIAG_STORE_NAME));
  await new Promise<void>((ok, no) => { tx.oncomplete = () => ok(); tx.onerror = tx.onabort = () => no(tx.error); });
  return out;
}

/** Lightweight write-only entrypoint for background.js (keeps list/clear out of the service worker bundle). */
export function putDiagRecord(trace: FillTraceV2, snapshot?: RedactedDomSnapshot): Promise<void> {
  if (typeof indexedDB === "undefined") return Promise.resolve();
  const ts = Date.parse(trace.createdAt), rec: DiagRecord = { id: trace.id, createdAt: ts === ts ? ts : Date.now(), bytes: 0, trace, ...(snapshot && { snapshot }) };
  if ((rec.bytes = JSON.stringify(rec).length) > DIAG_MAX_BYTES) return Promise.resolve();
  return openDiagDb(indexedDB).then(db => {
    const st = db.transaction(DIAG_STORE_NAME, "readwrite").objectStore(DIAG_STORE_NAME);
    return req(st.put(rec)).then(() => req(st.getAll())).then(all => { for (const id of pruneRecs(all as DiagRecord[]).drop) st.delete(id); });
  });
}

/** Lightweight read-latest entrypoint for popup.js. */
export function latestDiagRecord(): Promise<DiagRecord | null> {
  if (typeof indexedDB === "undefined") return Promise.resolve(null);
  return openDiagDb(indexedDB).then(db =>
    req(db.transaction(DIAG_STORE_NAME, "readonly").objectStore(DIAG_STORE_NAME).getAll())
      .then(all => pruneRecs(all as DiagRecord[]).keep[0] ?? null),
  );
}

export function createDiagStore(o: { idb?: IDBFactory | null; now?: () => number; maxRuns?: number; maxBytes?: number; ttlMs?: number; dbName?: string } = {}): DiagStore {
  const now = o.now ?? Date.now, maxRuns = o.maxRuns ?? DIAG_MAX_RUNS, maxBytes = o.maxBytes ?? DIAG_MAX_BYTES, ttlMs = o.ttlMs ?? DIAG_TTL_MS, dbName = o.dbName ?? DIAG_DB_NAME;
  const idb = o.idb !== undefined ? o.idb : (typeof indexedDB !== "undefined" ? indexedDB : null);
  let mem: DiagRecord[] = [], dbP: Promise<IDBDatabase> | null = null;
  const open = () => dbP ??= openDiagDb(idb!, dbName).catch(e => { dbP = null; throw e; });
  const prune = (recs: DiagRecord[]) => pruneRecs(recs, now(), maxRuns, maxBytes, ttlMs);
  const list = async (): Promise<DiagRecord[]> => !idb ? (mem = prune(mem).keep).slice() : prune((await runTx(await open(), "readonly", st => req(st.getAll()))) as DiagRecord[]).keep;
  return {
    async put(trace, snapshot) {
      const ts = Date.parse(trace.createdAt), rec: DiagRecord = { id: trace.id, createdAt: Number.isFinite(ts) ? ts : now(), bytes: 0, trace, ...(snapshot ? { snapshot } : {}) };
      rec.bytes = JSON.stringify(rec).length;
      if (rec.bytes > maxBytes) return;
      if (!idb) { mem = prune([...mem.filter(r => r.id !== rec.id), rec]).keep; return; }
      await runTx(await open(), "readwrite", async st => { await req(st.put(rec)); for (const id of prune((await req(st.getAll())) as DiagRecord[]).drop) st.delete(id); });
    },
    list,
    async latest() { return (await list())[0] ?? null; },
    async clear() { if (!idb) mem = []; else await runTx(await open(), "readwrite", async st => { st.clear(); }); },
  };
}
