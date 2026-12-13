// Background resume tab-identity verification, aligned top-frame-first lookup precedence,
// and retirement of shadowed iframe bindings on top-frame resumePut / resumeDelete.
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { toBase64 } from "../src/resume";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
type UpdatedCb = (tabId: number, info: { status?: string; url?: string }) => void;
type RemovedCb = (tabId: number) => void;

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
const EXT = "chrome-extension://testextensionidxxxxxxxxxxxxxxxx/";

let listener: Listener | undefined;
const updatedCbs: UpdatedCb[] = [];
const removedCbs: RemovedCb[] = [];
let tabsById: Array<{ id: number; url?: string }> = [];
let activeTabs: Array<{ id?: number; url?: string }> = [];
let nativeSent: Array<Record<string, unknown>> = [];
let resumes = new Map<string, { name: string; pdf: string; bytes: number; pickedAt: string }>();

const PDF_A = toBase64(new Uint8Array([0x25, 0x50, 0x44, 0x46, 0x2d, 0x31, 0x2e, 0x34, 0x0a, 0x41])); // %PDF-1.4\nA
const PDF_B = toBase64(new Uint8Array([0x25, 0x50, 0x44, 0x46, 0x2d, 0x31, 0x2e, 0x34, 0x0a, 0x42])); // %PDF-1.4\nB
const PDF_NEW = toBase64(new Uint8Array([0x25, 0x50, 0x44, 0x46, 0x2d, 0x31, 0x2e, 0x34, 0x0a, 0x4e])); // %PDF-1.4\nN

const TOP_A = "https://careers.acme.com/roles/1";
const IFRAME_A = "https://boards.greenhouse.io/acme/jobs/101";
const TOP_B = "https://careers.acme.com/roles/2";
const IFRAME_B = "https://boards.greenhouse.io/acme/jobs/202";
const PORTAL_GENERIC = "https://careers.acme.com/apply";

const pickerSender = { tab: { id: 999, url: `${EXT}picker.html?mode=resume` }, url: `${EXT}picker.html?mode=resume` };
const popupSender = {};

beforeAll(async () => {
  const on = { addListener() {} };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendNativeMessage(_app: string, m: Record<string, unknown>, cb: (r: unknown) => void) {
        nativeSent.push(m);
        (g.chrome as { runtime: { lastError?: unknown } }).runtime.lastError = undefined;
        const key = typeof m.key === "string" ? m.key : "";
        switch (m.op) {
          case "resumeInfo": {
            const hit = resumes.get(key);
            cb(hit ? { found: true, name: hit.name, bytes: hit.bytes, pickedAt: hit.pickedAt } : { found: false });
            return;
          }
          case "resumeGet": {
            const hit = resumes.get(key);
            cb(hit ? { found: true, name: hit.name, pdf: hit.pdf, bytes: hit.bytes, pickedAt: hit.pickedAt } : { found: false });
            return;
          }
          case "resumePut": {
            const pdf = String(m.pdf ?? "");
            resumes.set(key, { name: String(m.name), pdf, bytes: atob(pdf).length, pickedAt: "2026-12-13T00:00:00Z" });
            cb({ ok: true });
            return;
          }
          case "resumeDelete": {
            const existed = resumes.delete(key);
            cb({ ok: true, removed: existed });
            return;
          }
          case "resumeOpen": {
            const hit = resumes.get(key);
            cb(hit ? { ok: true, name: hit.name, bytes: hit.bytes } : { found: false });
            return;
          }
          default:
            cb({ found: false });
        }
      },
      connectNative() { throw new Error("no host"); },
      getURL: (p: string) => EXT + p,
      lastError: undefined,
    },
    storage: {
      local: {
        get: async () => ({}),
        set: async () => undefined,
        remove: async () => undefined,
      },
      session: undefined,
    },
    tabs: {
      onUpdated: { addListener(cb: UpdatedCb) { updatedCbs.push(cb); } },
      onRemoved: { addListener(cb: RemovedCb) { removedCbs.push(cb); } },
      query: async () => activeTabs,
      get: async (id: number) => {
        const t = tabsById.find(x => x.id === id);
        if (!t) throw new Error("No tab with id");
        return t;
      },
      sendMessage: async () => undefined,
    },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: on },
  };
  await import("../src/background.ts?resume-precedence-bg");
});

afterAll(() => {
  g.chrome = saved.chrome;
  g.browser = saved.browser;
});

async function ask(msg: unknown, sender: object = {}): Promise<unknown> {
  let reply: unknown;
  let done!: () => void;
  const p = new Promise<void>(r => { done = r; });
  listener!(msg, sender, r => { reply = r; done(); });
  await Promise.race([p, new Promise(r => setTimeout(r, 2000))]);
  return reply;
}

async function forgetTab(tabId: number): Promise<void> {
  for (const cb of updatedCbs) cb(tabId, { status: "loading" });
  await new Promise(r => setTimeout(r, 0));
}

beforeEach(async () => {
  nativeSent = [];
  resumes = new Map();
  tabsById = [];
  activeTabs = [];
  await forgetTab(10);
  await forgetTab(11);
  await forgetTab(12);
});

describe("tab identity verification for picker resumeInfo", () => {
  test("discovers an embedded iframe-bound resume when the source tab still hosts the pinned job", async () => {
    tabsById = [{ id: 10, url: TOP_A }];
    await ask({ type: "frameReady" }, { tab: { id: 10, url: TOP_A }, frameId: 4, url: IFRAME_A });
    resumes.set(IFRAME_A, { name: "Iframe_A.pdf", pdf: PDF_A, bytes: 10, pickedAt: "2026-12-10T00:00:00Z" });

    // Picker opened with top-frame URL + tabId discovers the iframe-bound resume and returns its key
    const fromTop = await ask({ type: "resumeInfo", url: TOP_A, tabId: 10 }, pickerSender);
    expect(fromTop).toEqual({
      found: true,
      name: "Iframe_A.pdf",
      bytes: 10,
      pickedAt: "2026-12-10T00:00:00Z",
      key: IFRAME_A,
    });

    // Picker opened with the iframe URL + tabId also verifies via frameRegistry and finds it
    const fromIframe = await ask({ type: "resumeInfo", url: IFRAME_A, tabId: 10 }, pickerSender);
    expect(fromIframe).toEqual({
      found: true,
      name: "Iframe_A.pdf",
      bytes: 10,
      pickedAt: "2026-12-10T00:00:00Z",
      key: IFRAME_A,
    });
  });

  test("skips subframe probing and stays pinned to Job A after the source tab navigates to Job B", async () => {
    tabsById = [{ id: 10, url: TOP_B }];
    await ask({ type: "frameReady" }, { tab: { id: 10, url: TOP_B }, frameId: 4, url: IFRAME_B });
    resumes.set(TOP_A, { name: "JobA_Resume.pdf", pdf: PDF_A, bytes: 10, pickedAt: "2026-12-10T00:00:00Z" });
    resumes.set(IFRAME_B, { name: "JobB_Iframe.pdf", pdf: PDF_B, bytes: 10, pickedAt: "2026-12-11T00:00:00Z" });

    const before = nativeSent.length;
    const reply = await ask({ type: "resumeInfo", url: TOP_A, tabId: 10 }, pickerSender);
    expect(reply).toEqual({
      found: true,
      name: "JobA_Resume.pdf",
      bytes: 10,
      pickedAt: "2026-12-10T00:00:00Z",
      key: TOP_A,
    });
    const askedKeys = nativeSent.slice(before).map(m => m.key);
    expect(askedKeys).toEqual([TOP_A]);
    expect(askedKeys).not.toContain(TOP_B);
    expect(askedKeys).not.toContain(IFRAME_B);
  });

  test("falls back to querying only msg.url when the source tab is closed", async () => {
    tabsById = [];
    resumes.set(TOP_A, { name: "JobA_Resume.pdf", pdf: PDF_A, bytes: 10, pickedAt: "2026-12-10T00:00:00Z" });

    const reply = await ask({ type: "resumeInfo", url: TOP_A, tabId: 10 }, pickerSender);
    expect(reply).toEqual({
      found: true,
      name: "JobA_Resume.pdf",
      bytes: 10,
      pickedAt: "2026-12-10T00:00:00Z",
      key: TOP_A,
    });
  });

  test("returns several: true to the picker when multiple subframes hold resumes on a verified tab", async () => {
    tabsById = [{ id: 10, url: TOP_A }];
    await ask({ type: "frameReady" }, { tab: { id: 10, url: TOP_A }, frameId: 2, url: IFRAME_A });
    await ask({ type: "frameReady" }, { tab: { id: 10, url: TOP_A }, frameId: 3, url: IFRAME_B });
    resumes.set(IFRAME_A, { name: "A.pdf", pdf: PDF_A, bytes: 10, pickedAt: "2026-12-10T00:00:00Z" });
    resumes.set(IFRAME_B, { name: "B.pdf", pdf: PDF_B, bytes: 10, pickedAt: "2026-12-11T00:00:00Z" });

    const reply = await ask({ type: "resumeInfo", url: TOP_A, tabId: 10 }, pickerSender);
    expect(reply).toEqual({ found: false, several: true });
  });
});

describe("aligned resume lookup precedence and shadowed iframe retirement", () => {
  test("subframe resumeGet checks top-frame key first and falls back to iframe key on a miss", async () => {
    resumes.set(TOP_A, { name: "Top_A.pdf", pdf: PDF_A, bytes: 10, pickedAt: "2026-12-10T00:00:00Z" });
    resumes.set(IFRAME_A, { name: "Iframe_A.pdf", pdf: PDF_B, bytes: 10, pickedAt: "2026-12-09T00:00:00Z" });
    const subframeSender = { tab: { id: 11, url: TOP_A }, frameId: 4, url: IFRAME_A };

    // Both exist: top-frame wins (matching popupResumeInfo)
    const both = await ask({ type: "resumeGet" }, subframeSender);
    expect(both).toMatchObject({ found: true, name: "Top_A.pdf", pdf: PDF_A });

    // Top-frame missing: falls back to iframe key
    resumes.delete(TOP_A);
    const fallback = await ask({ type: "resumeGet" }, subframeSender);
    expect(fallback).toMatchObject({ found: true, name: "Iframe_A.pdf", pdf: PDF_B });
  });

  test("top-frame resumePut from picker retires shadowed iframe binding so Fill gets the new PDF", async () => {
    tabsById = [{ id: 11, url: TOP_A }];
    await ask({ type: "frameReady" }, { tab: { id: 11, url: TOP_A }, frameId: 4, url: IFRAME_A });
    resumes.set(TOP_A, { name: "Old_Top.pdf", pdf: PDF_A, bytes: 10, pickedAt: "2026-12-09T00:00:00Z" });
    resumes.set(IFRAME_A, { name: "Stale_Iframe.pdf", pdf: PDF_B, bytes: 10, pickedAt: "2026-12-08T00:00:00Z" });

    const put = await ask({ type: "resumePut", url: TOP_A, name: "New_Top.pdf", pdf: PDF_NEW, tabId: 11 }, pickerSender);
    expect(put).toEqual({ ok: true });
    expect(resumes.get(TOP_A)?.name).toBe("New_Top.pdf");
    expect(resumes.has(IFRAME_A)).toBe(false);

    const fill = await ask({ type: "resumeGet" }, { tab: { id: 11, url: TOP_A }, frameId: 4, url: IFRAME_A });
    expect(fill).toMatchObject({ found: true, name: "New_Top.pdf", pdf: PDF_NEW });
  });

  test("top-frame resumeDelete from picker or popup retires shadowed iframe binding so Fill attaches nothing", async () => {
    tabsById = [{ id: 11, url: TOP_A }];
    await ask({ type: "frameReady" }, { tab: { id: 11, url: TOP_A }, frameId: 4, url: IFRAME_A });
    resumes.set(TOP_A, { name: "Top_A.pdf", pdf: PDF_A, bytes: 10, pickedAt: "2026-12-10T00:00:00Z" });
    resumes.set(IFRAME_A, { name: "Stale_Iframe.pdf", pdf: PDF_B, bytes: 10, pickedAt: "2026-12-08T00:00:00Z" });

    const del = await ask({ type: "resumeDelete", url: TOP_A, tabId: 11 }, popupSender);
    expect(del).toMatchObject({ ok: true });
    expect(resumes.has(TOP_A)).toBe(false);
    expect(resumes.has(IFRAME_A)).toBe(false);

    const fill = await ask({ type: "resumeGet" }, { tab: { id: 11, url: TOP_A }, frameId: 4, url: IFRAME_A });
    expect(fill).toEqual({ found: false });
  });

  test("cross-job navigation safety: resumePut/resumeDelete for Job A never retires Job B's iframe binding", async () => {
    tabsById = [{ id: 12, url: TOP_B }];
    await ask({ type: "frameReady" }, { tab: { id: 12, url: TOP_B }, frameId: 4, url: IFRAME_B });
    resumes.set(TOP_A, { name: "JobA.pdf", pdf: PDF_A, bytes: 10, pickedAt: "2026-12-10T00:00:00Z" });
    resumes.set(IFRAME_B, { name: "JobB.pdf", pdf: PDF_B, bytes: 10, pickedAt: "2026-12-11T00:00:00Z" });

    await ask({ type: "resumePut", url: TOP_A, name: "UpdatedA.pdf", pdf: PDF_NEW, tabId: 12 }, pickerSender);
    expect(resumes.get(TOP_A)?.name).toBe("UpdatedA.pdf");
    expect(resumes.get(IFRAME_B)?.name).toBe("JobB.pdf");

    await ask({ type: "resumeDelete", url: TOP_A, tabId: 12 }, pickerSender);
    expect(resumes.has(TOP_A)).toBe(false);
    expect(resumes.get(IFRAME_B)?.name).toBe("JobB.pdf");
  });

  test("per-frame key granularity: updating an iframe-bound resume on a generic top-frame portal keeps it under the iframe key", async () => {
    tabsById = [{ id: 12, url: PORTAL_GENERIC }];
    await ask({ type: "frameReady" }, { tab: { id: 12, url: PORTAL_GENERIC }, frameId: 4, url: IFRAME_A });
    resumes.set(IFRAME_A, { name: "Old_Iframe.pdf", pdf: PDF_A, bytes: 10, pickedAt: "2026-12-09T00:00:00Z" });
    resumes.set(IFRAME_B, { name: "Other_Job.pdf", pdf: PDF_B, bytes: 10, pickedAt: "2026-12-09T00:00:00Z" });

    await ask({ type: "resumePut", url: IFRAME_A, name: "New_Iframe.pdf", pdf: PDF_NEW, tabId: 12 }, pickerSender);
    expect(resumes.has(PORTAL_GENERIC)).toBe(false);
    expect(resumes.get(IFRAME_A)?.name).toBe("New_Iframe.pdf");
    expect(resumes.get(IFRAME_B)?.name).toBe("Other_Job.pdf");
  });

  test("page senders still cannot send tabId on resumePut", async () => {
    const pageSender = { tab: { id: 12, url: TOP_A }, frameId: 0, url: TOP_A };
    const before = nativeSent.length;
    const reply = await ask({ type: "resumePut", name: "X.pdf", pdf: PDF_A, tabId: 12 }, pageSender);
    expect(reply).toMatchObject({ code: "bad_request" });
    expect(nativeSent.length).toBe(before);
  });
});
