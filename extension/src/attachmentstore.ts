// Browser-only IndexedDB store for bound resumes and cover letters when storageMode() is "browser".
// Enforces MAX_RESUME_BYTES, PDF magic bytes, and filename validation without native messaging.
// Never logs file names or PDF bytes.
import { isRecord } from "./guards";
import { MAX_RESUME_BYTES, checkResumeFile, checkResumeName, fromBase64, isPdf } from "./resume";

const DB_NAME = "vani.attachments";
const DB_VERSION = 1;
const STORE_NAME = "docs";
const MAX_ATTACHMENTS = 64;
const MAX_COVER_BODY = 64 * 1024;

export type AttachmentKind = "resume" | "cover";

export interface StoredAttachment {
  storeKey: string;
  kind: AttachmentKind;
  key: string;
  name: string;
  pdf: string;
  bytes: number;
  body?: string;
  pickedAt: string;
  updatedAt: number;
}

export interface AttachmentStore {
  dispatch(op: object): Promise<unknown>;
  putCover(key: string, input: { name?: string; pdf?: string; body?: string; pickedAt?: string }): Promise<Record<string, unknown>>;
  deleteCover(key: string): Promise<Record<string, unknown>>;
  clear(): Promise<void>;
}

interface AttachmentBacking {
  get(storeKey: string): Promise<StoredAttachment | undefined>;
  put(rec: StoredAttachment): Promise<void>;
  delete(storeKey: string): Promise<boolean>;
  getAll(): Promise<StoredAttachment[]>;
  clear(): Promise<void>;
}

function createMemoryBacking(): AttachmentBacking {
  const map = new Map<string, StoredAttachment>();
  return {
    async get(k) { return map.get(k); },
    async put(rec) { map.set(rec.storeKey, rec); },
    async delete(k) { return map.delete(k); },
    async getAll() { return Array.from(map.values()); },
    async clear() { map.clear(); },
  };
}

function createIdbBacking(factory: IDBFactory, dbName: string): AttachmentBacking {
  let dbPromise: Promise<IDBDatabase> | null = null;

  const openDb = (): Promise<IDBDatabase> => {
    if (dbPromise) return dbPromise;
    dbPromise = new Promise<IDBDatabase>((resolve, reject) => {
      let req: IDBOpenDBRequest;
      try {
        req = factory.open(dbName, DB_VERSION);
      } catch (e) {
        dbPromise = null;
        reject(e);
        return;
      }
      req.onupgradeneeded = () => {
        const db = req.result;
        if (!db.objectStoreNames.contains(STORE_NAME)) {
          db.createObjectStore(STORE_NAME, { keyPath: "storeKey" });
        }
      };
      req.onsuccess = () => {
        const db = req.result;
        db.onversionchange = () => { db.close(); dbPromise = null; };
        resolve(db);
      };
      req.onerror = () => {
        dbPromise = null;
        reject(req.error ?? new Error("IndexedDB open failed"));
      };
      req.onblocked = () => {
        dbPromise = null;
        reject(new Error("IndexedDB open blocked"));
      };
    });
    return dbPromise;
  };

  const withStore = async <T>(mode: IDBTransactionMode, fn: (store: IDBObjectStore) => IDBRequest<T>): Promise<T> => {
    const db = await openDb();
    return new Promise<T>((resolve, reject) => {
      const tx = db.transaction(STORE_NAME, mode);
      const store = tx.objectStore(STORE_NAME);
      const req = fn(store);
      let result: T;
      req.onsuccess = () => { result = req.result; };
      req.onerror = () => { reject(req.error ?? new Error("IndexedDB request failed")); };
      tx.oncomplete = () => { resolve(result); };
      tx.onerror = () => { reject(tx.error ?? new Error("IndexedDB transaction failed")); };
      tx.onabort = () => { reject(tx.error ?? new Error("IndexedDB transaction aborted")); };
    });
  };

  return {
    async get(k) {
      const raw = await withStore<unknown>("readonly", s => s.get(k));
      return isValidRecord(raw) ? raw : undefined;
    },
    async put(rec) {
      await withStore("readwrite", s => s.put(rec));
    },
    async delete(k) {
      const existed = (await this.get(k)) !== undefined;
      await withStore("readwrite", s => s.delete(k));
      return existed;
    },
    async getAll() {
      const raw = await withStore<unknown[]>("readonly", s => s.getAll());
      return Array.isArray(raw) ? raw.filter(isValidRecord) : [];
    },
    async clear() {
      await withStore("readwrite", s => s.clear());
    },
  };
}

function isValidRecord(x: unknown): x is StoredAttachment {
  if (!isRecord(x)) return false;
  return typeof x.storeKey === "string"
    && (x.kind === "resume" || x.kind === "cover")
    && typeof x.key === "string"
    && typeof x.name === "string"
    && typeof x.pdf === "string"
    && typeof x.bytes === "number"
    && Number.isSafeInteger(x.bytes)
    && x.bytes >= 0
    && x.bytes <= MAX_RESUME_BYTES
    && typeof x.pickedAt === "string"
    && typeof x.updatedAt === "number";
}

function storeKeyOf(kind: AttachmentKind, key: string): string {
  return `${kind}:${key}`;
}

export function createBrowserAttachmentStore(opts: {
  idb?: IDBFactory | null;
  dbName?: string;
  now?: () => number;
} = {}): AttachmentStore {
  const factory = opts.idb !== undefined ? opts.idb : (typeof indexedDB !== "undefined" ? indexedDB : null);
  const backing: AttachmentBacking = factory ? createIdbBacking(factory, opts.dbName ?? DB_NAME) : createMemoryBacking();
  const now = opts.now ?? Date.now;

  async function evictIfNeeded(keepKey: string): Promise<void> {
    const all = await backing.getAll();
    if (all.length <= MAX_ATTACHMENTS) return;
    all.sort((a, b) => a.updatedAt - b.updatedAt);
    let excess = all.length - MAX_ATTACHMENTS;
    for (const rec of all) {
      if (excess <= 0) break;
      if (rec.storeKey === keepKey) continue;
      await backing.delete(rec.storeKey);
      excess--;
    }
  }

  async function putResume(key: string, rawName: unknown, pdf: unknown): Promise<Record<string, unknown>> {
    const checked = checkResumeFile(rawName, pdf);
    if ("error" in checked) return checked;
    const ts = now();
    const rec: StoredAttachment = {
      storeKey: storeKeyOf("resume", key),
      kind: "resume",
      key,
      name: checked.name,
      pdf: pdf as string,
      bytes: checked.bytes.length,
      pickedAt: new Date(ts).toISOString(),
      updatedAt: ts,
    };
    await backing.put(rec);
    await evictIfNeeded(rec.storeKey);
    return { ok: true, name: rec.name, bytes: rec.bytes, pickedAt: rec.pickedAt };
  }

  async function putCover(
    key: string,
    input: { name?: string; pdf?: string; body?: string; pickedAt?: string },
  ): Promise<Record<string, unknown>> {
    if (!key) return { error: "bad cover key", code: "bad_request" };
    const body = typeof input.body === "string" ? input.body.slice(0, MAX_COVER_BODY) : "";
    let name = checkResumeName(input.name) ?? "Cover_Letter.pdf";
    let pdf = "";
    let bytes = 0;
    if (typeof input.pdf === "string" && input.pdf !== "") {
      const checked = checkResumeFile(name, input.pdf);
      if ("error" in checked) return checked;
      name = checked.name;
      pdf = input.pdf;
      bytes = checked.bytes.length;
    } else if (body.trim() === "") {
      return { error: "cover letter needs PDF bytes or text body", code: "bad_request" };
    }
    const ts = now();
    const rec: StoredAttachment = {
      storeKey: storeKeyOf("cover", key),
      kind: "cover",
      key,
      name,
      pdf,
      bytes,
      body,
      pickedAt: typeof input.pickedAt === "string" && input.pickedAt ? input.pickedAt.slice(0, 40) : new Date(ts).toISOString(),
      updatedAt: ts,
    };
    await backing.put(rec);
    await evictIfNeeded(rec.storeKey);
    return { ok: true, name: rec.name, bytes: rec.bytes, pickedAt: rec.pickedAt };
  }

  async function deleteCover(key: string): Promise<Record<string, unknown>> {
    const removed = await backing.delete(storeKeyOf("cover", key));
    return { ok: true, removed };
  }

  async function getResume(key: string, withBytes: boolean): Promise<Record<string, unknown>> {
    const rec = await backing.get(storeKeyOf("resume", key));
    if (!rec) return { found: false };
    const decoded = fromBase64(rec.pdf);
    if (!decoded || decoded.length > MAX_RESUME_BYTES || !isPdf(decoded) || decoded.length !== rec.bytes) {
      return { error: "stored resume is damaged", code: "unavailable" };
    }
    return withBytes
      ? { found: true, name: rec.name, pdf: rec.pdf, bytes: rec.bytes, pickedAt: rec.pickedAt }
      : { found: true, name: rec.name, bytes: rec.bytes, pickedAt: rec.pickedAt };
  }

  async function getCover(key: string, withBytes: boolean): Promise<Record<string, unknown>> {
    const rec = await backing.get(storeKeyOf("cover", key));
    if (!rec) return { found: false };
    if (rec.pdf !== "") {
      const decoded = fromBase64(rec.pdf);
      if (!decoded || decoded.length > MAX_RESUME_BYTES || !isPdf(decoded) || decoded.length !== rec.bytes) {
        return { error: "stored cover letter is damaged", code: "unavailable" };
      }
    }
    return withBytes
      ? { found: true, name: rec.name, pdf: rec.pdf, bytes: rec.bytes, body: rec.body ?? "", pickedAt: rec.pickedAt }
      : { found: true, name: rec.name, bytes: rec.bytes, body: rec.body ?? "", pickedAt: rec.pickedAt };
  }

  async function recentResume(): Promise<StoredAttachment | null> {
    const all = (await backing.getAll()).filter(r => r.kind === "resume");
    if (all.length === 0) return null;
    all.sort((a, b) => b.updatedAt - a.updatedAt);
    return all[0] ?? null;
  }

  async function dispatch(op: object): Promise<unknown> {
    if (!isRecord(op) || typeof op.op !== "string") return { error: "bad attachment op", code: "bad_request" };
    const key = typeof op.key === "string" ? op.key : "";
    try {
      switch (op.op) {
        case "resumeGet":
          return key ? getResume(key, true) : { found: false };
        case "resumeInfo":
          return key ? getResume(key, false) : { found: false };
        case "resumePut":
          return key ? putResume(key, op.name, op.pdf) : { error: "bad resume key", code: "bad_request" };
        case "resumeDelete":
          return key ? { ok: true, removed: await backing.delete(storeKeyOf("resume", key)) } : { ok: true, removed: false };
        case "resumeRecent": {
          const latest = await recentResume();
          return latest ? { found: true, name: latest.name, pickedAt: latest.pickedAt } : { found: false };
        }
        case "resumeUseRecent": {
          if (!key) return { error: "bad resume key", code: "bad_request" };
          const latest = await recentResume();
          if (!latest) return { found: false };
          return putResume(key, latest.name, latest.pdf);
        }
        case "resumeOpen":
          return { error: "Preview requires the Vani Apply Mac app", code: "unavailable" };
        case "coverGet":
          return key ? getCover(key, true) : { found: false };
        case "coverInfo":
          return key ? getCover(key, false) : { found: false };
        case "coverPut":
          return putCover(key, {
            ...(typeof op.name === "string" ? { name: op.name } : {}),
            ...(typeof op.pdf === "string" ? { pdf: op.pdf } : {}),
            ...(typeof op.body === "string" ? { body: op.body } : {}),
          });
        case "coverDelete":
          return deleteCover(key);
        case "coverOpen":
          return { error: "Preview requires the Vani Apply Mac app", code: "unavailable" };
        default:
          return { error: `unknown attachment op ${op.op}`, code: "bad_request" };
      }
    } catch {
      return { error: "browser attachment storage is unavailable", code: "unavailable" };
    }
  }

  return {
    dispatch,
    putCover,
    deleteCover,
    clear: () => backing.clear(),
  };
}
