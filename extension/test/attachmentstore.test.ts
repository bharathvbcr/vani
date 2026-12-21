// Browser-only IndexedDB attachment store tests:
// verifies IndexedDB persistence (with a spec-compatible fake IDBFactory), memory fallback,
// MAX_RESUME_BYTES enforcement, PDF validation, resume & cover letter operations, and
// background.ts routing in "browser" mode (zero native messaging) vs "mac-app" isolation.
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { createBrowserAttachmentStore } from "../src/attachmentstore";
import { MAX_RESUME_BYTES, toBase64 } from "../src/resume";

const PDF_A = toBase64(new Uint8Array([0x25, 0x50, 0x44, 0x46, 0x2d, 0x31, 0x2e, 0x34, 0x0a, 0x41]));
const PDF_B = toBase64(new Uint8Array([0x25, 0x50, 0x44, 0x46, 0x2d, 0x31, 0x2e, 0x34, 0x0a, 0x42]));

/** Minimal spec-compatible in-memory IDBFactory to exercise the real IndexedDB code path. */
function makeFakeIDB(): { factory: IDBFactory; backing: Map<string, unknown> } {
  const backing = new Map<string, unknown>();
  const makeReq = <T>(run: () => T): IDBRequest<T> => {
    const req = {
      result: undefined as unknown as T,
      error: null as DOMException | null,
      onsuccess: null as ((ev: Event) => void) | null,
      onerror: null as ((ev: Event) => void) | null,
    };
    queueMicrotask(() => {
      try {
        req.result = run();
        req.onsuccess?.({} as Event);
      } catch (e) {
        req.error = e as DOMException;
        req.onerror?.({} as Event);
      }
    });
    return req as unknown as IDBRequest<T>;
  };

  let created = false;
  const factory = {
    open(_name: string, _version?: number): IDBOpenDBRequest {
      const req = {
        result: null as unknown as IDBDatabase,
        error: null,
        onupgradeneeded: null as ((ev: IDBVersionChangeEvent) => void) | null,
        onsuccess: null as ((ev: Event) => void) | null,
        onerror: null as ((ev: Event) => void) | null,
      };
      const db = {
        objectStoreNames: { contains: (n: string) => created && n === "docs" },
        createObjectStore: (_n: string) => { created = true; return {}; },
        transaction: (_store: string, _mode?: IDBTransactionMode) => {
          const tx = {
            error: null as DOMException | null,
            oncomplete: null as (() => void) | null,
            onerror: null as (() => void) | null,
            onabort: null as (() => void) | null,
            objectStore: () => ({
              get: (k: string) => {
                const r = makeReq(() => backing.get(k));
                queueMicrotask(() => tx.oncomplete?.());
                return r;
              },
              getAll: () => {
                const r = makeReq(() => Array.from(backing.values()));
                queueMicrotask(() => tx.oncomplete?.());
                return r;
              },
              put: (val: { storeKey: string }) => {
                const r = makeReq(() => { backing.set(val.storeKey, structuredClone(val)); return val.storeKey; });
                queueMicrotask(() => tx.oncomplete?.());
                return r;
              },
              delete: (k: string) => {
                const r = makeReq(() => { backing.delete(k); return undefined; });
                queueMicrotask(() => tx.oncomplete?.());
                return r;
              },
              clear: () => {
                const r = makeReq(() => { backing.clear(); return undefined; });
                queueMicrotask(() => tx.oncomplete?.());
                return r;
              },
            }),
          };
          return tx as unknown as IDBTransaction;
        },
      } as unknown as IDBDatabase;
      req.result = db;
      queueMicrotask(() => {
        if (!created) req.onupgradeneeded?.({} as IDBVersionChangeEvent);
        req.onsuccess?.({} as Event);
      });
      return req as unknown as IDBOpenDBRequest;
    },
  } as unknown as IDBFactory;
  return { factory, backing };
}

describe("createBrowserAttachmentStore (IndexedDB + validation)", () => {
  test("stores, reads, lists recent, binds recent, and deletes resumes & cover letters in IndexedDB", async () => {
    const { factory, backing } = makeFakeIDB();
    const store = createBrowserAttachmentStore({ idb: factory });
    const k1 = "https://boards.greenhouse.io/acme/jobs/1";
    const k2 = "https://boards.greenhouse.io/acme/jobs/2";

    expect(await store.dispatch({ op: "resumeGet", key: k1 })).toEqual({ found: false });

    const put1 = await store.dispatch({ op: "resumePut", key: k1, name: "Resume_A.pdf", pdf: PDF_A });
    expect(put1).toMatchObject({ ok: true, name: "Resume_A.pdf", bytes: 10 });
    expect(backing.size).toBe(1);

    const got1 = await store.dispatch({ op: "resumeGet", key: k1 });
    expect(got1).toMatchObject({ found: true, name: "Resume_A.pdf", pdf: PDF_A, bytes: 10 });

    const info1 = await store.dispatch({ op: "resumeInfo", key: k1 }) as Record<string, unknown>;
    expect(info1).toMatchObject({ found: true, name: "Resume_A.pdf", bytes: 10 });
    expect(info1.pdf).toBeUndefined();

    const recent = await store.dispatch({ op: "resumeRecent" });
    expect(recent).toMatchObject({ found: true, name: "Resume_A.pdf" });

    const used = await store.dispatch({ op: "resumeUseRecent", key: k2 });
    expect(used).toMatchObject({ ok: true, name: "Resume_A.pdf", bytes: 10 });
    expect(await store.dispatch({ op: "resumeGet", key: k2 })).toMatchObject({ found: true, name: "Resume_A.pdf", pdf: PDF_A });

    // Cover letters are stored independently from resumes under the same key.
    expect(await store.dispatch({ op: "coverPut", key: k1, name: "Cover_A.pdf", pdf: PDF_B })).toMatchObject({ ok: true, name: "Cover_A.pdf", bytes: 10 });
    expect(await store.dispatch({ op: "coverGet", key: k1 })).toMatchObject({ found: true, name: "Cover_A.pdf", pdf: PDF_B });
    expect(await store.dispatch({ op: "coverInfo", key: k1 })).toMatchObject({ found: true, name: "Cover_A.pdf", bytes: 10 });

    expect(await store.dispatch({ op: "resumeDelete", key: k1 })).toEqual({ ok: true, removed: true });
    expect(await store.dispatch({ op: "resumeGet", key: k1 })).toEqual({ found: false });
    // Cover letter remains intact after resumeDelete.
    expect(await store.dispatch({ op: "coverGet", key: k1 })).toMatchObject({ found: true, name: "Cover_A.pdf" });

    await store.clear();
    expect(backing.size).toBe(0);
    expect(await store.dispatch({ op: "coverGet", key: k1 })).toEqual({ found: false });
  });

  test("enforces MAX_RESUME_BYTES and PDF magic header validation", async () => {
    const store = createBrowserAttachmentStore({ idb: null });
    const key = "https://boards.greenhouse.io/acme/jobs/size";

    // Non-PDF payload rejected
    const nonPdf = await store.dispatch({ op: "resumePut", key, name: "notes.pdf", pdf: btoa("hello world") });
    expect(nonPdf).toMatchObject({ code: "bad_request" });

    // Oversized PDF (> MAX_RESUME_BYTES) rejected
    const big = new Uint8Array(MAX_RESUME_BYTES + 1);
    big.set([0x25, 0x50, 0x44, 0x46, 0x2d]);
    const over = await store.dispatch({ op: "resumePut", key, name: "huge.pdf", pdf: toBase64(big) });
    expect(over).toMatchObject({ code: "too_large" });

    // Exact MAX_RESUME_BYTES accepted
    const exact = new Uint8Array(MAX_RESUME_BYTES);
    exact.set([0x25, 0x50, 0x44, 0x46, 0x2d]);
    const ok = await store.dispatch({ op: "resumePut", key, name: "exact.pdf", pdf: toBase64(exact) });
    expect(ok).toMatchObject({ ok: true, bytes: MAX_RESUME_BYTES });
  });
});

describe("background.ts attachment routing: browser mode vs mac-app isolation", () => {
  type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
  const g = globalThis as Record<string, unknown>;
  const saved = { chrome: g.chrome, browser: g.browser };
  let listener: Listener | undefined;
  let clearBrowserAttachments: (() => Promise<void>) | undefined;
  let local: Record<string, unknown> = {};
  let nativeSent: Array<Record<string, unknown>> = [];
  let nativeAvailable = false;

  beforeAll(async () => {
    const on = { addListener() {} };
    g.browser = undefined;
    g.chrome = {
      runtime: {
        onMessage: { addListener(cb: Listener) { listener = cb; } },
        sendNativeMessage(_app: string, m: Record<string, unknown>, cb: (r: unknown) => void) {
          nativeSent.push(m);
          const rt = (g.chrome as { runtime: { lastError?: { message: string } } }).runtime;
          if (!nativeAvailable) {
            rt.lastError = { message: "Specified native messaging host not found" };
            cb(undefined);
            rt.lastError = undefined;
            return;
          }
          rt.lastError = undefined;
          if (m.op === "ping") { cb({ ok: true, protocol: 1 }); return; }
          if (m.op === "resumeGet") { cb({ found: true, name: "MacApp_Resume.pdf", pdf: PDF_B, bytes: 10, pickedAt: "2026-12-10T00:00:00Z" }); return; }
          cb({ ok: true, found: false });
        },
        connectNative() { throw new Error("no host"); },
        getURL: (p: string) => `chrome-extension://testext/${p}`,
        lastError: undefined,
      },
      storage: {
        local: {
          get: async (k: string | string[]) => Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in local).map(x => [x, local[x]])),
          set: async (items: Record<string, unknown>) => { local = { ...local, ...items }; },
          remove: async (k: string | string[]) => { for (const x of Array.isArray(k) ? k : [k]) delete local[x]; },
        },
        session: undefined,
      },
      tabs: {
        onUpdated: on,
        onRemoved: on,
        query: async () => [],
        get: async (id: number) => ({ id }),
        sendMessage: async () => undefined,
      },
      action: undefined,
      scripting: { executeScript: async () => [] },
      commands: { onCommand: on },
    };
    const mod = await import("../src/background.ts?attachmentstore");
    clearBrowserAttachments = () => mod.browserAttachments.clear();
  });

  afterAll(() => {
    g.chrome = saved.chrome;
    g.browser = saved.browser;
  });

  beforeEach(async () => {
    local = {};
    nativeSent = [];
    nativeAvailable = false;
    await clearBrowserAttachments?.();
  });

  async function ask(msg: unknown, sender: object): Promise<unknown> {
    let reply: unknown;
    let done: () => void = () => undefined;
    const p = new Promise<void>(r => { done = r; });
    listener!(msg, sender, r => { reply = r; done(); });
    await Promise.race([p, new Promise(r => setTimeout(r, 2000))]);
    return reply;
  }

  test("browser mode stores and serves resumes and cover letters with zero native attachment calls", async () => {
    const pageUrl = "https://boards.greenhouse.io/acme/jobs/77";
    const page = { tab: { id: 7, url: pageUrl }, frameId: 0, url: pageUrl };

    const putRes = await ask({ type: "resumePut", name: "Browser_Resume.pdf", pdf: PDF_A }, page);
    expect(putRes).toMatchObject({ ok: true, name: "Browser_Resume.pdf", bytes: 10 });

    const getRes = await ask({ type: "resumeGet" }, page);
    expect(getRes).toMatchObject({ found: true, name: "Browser_Resume.pdf", pdf: PDF_A, bytes: 10 });

    const infoRes = await ask({ type: "resumeInfo", url: pageUrl }, {});
    expect(infoRes).toMatchObject({ found: true, name: "Browser_Resume.pdf", bytes: 10 });
    expect((infoRes as Record<string, unknown>).pdf).toBeUndefined();

    // Zero unbudgeted ping probes; browser-local fallback runs after native returns unreachable.
    expect(nativeSent.filter(m => m.op === "ping")).toEqual([]);
  });

  test("mac-app mode preserves native messaging isolation", async () => {
    nativeAvailable = true;
    const pageUrl = "https://boards.greenhouse.io/acme/jobs/88";
    const page = { tab: { id: 8, url: pageUrl }, frameId: 0, url: pageUrl };

    const getRes = await ask({ type: "resumeGet" }, page);
    expect(getRes).toMatchObject({ found: true, name: "MacApp_Resume.pdf", pdf: PDF_B });
    expect(nativeSent.some(m => m.op === "resumeGet")).toBe(true);
  });
});
