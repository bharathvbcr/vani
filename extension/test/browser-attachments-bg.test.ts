// End-to-end background router tests for browser-only mode (`storageMode() === "browser"`):
// resumePut, resumeInfo, resumeGet, resumeDelete, and coverGet serve from chrome.storage.local
// without returning resume_unavailable/cover_unavailable, while preserving sender isolation.
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { BROWSER_COVERS_KEY } from "../src/browserattachments";
import { parseCoverGet } from "../src/cover";
import { MAX_RESUME_BYTES, parseResumeGet, toBase64 } from "../src/resume";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
const EXT = "chrome-extension://browserattachidxxxxxxxxxxxxxxxx/";
let local: Record<string, unknown> = {};
const nativeOps: object[] = [];
let bgStore: { clear(): Promise<void>; putCover(key: string, input: { name?: string; pdf?: string; body?: string; pickedAt?: string }): Promise<Record<string, unknown>> } | undefined;

beforeAll(async () => {
  const on = { addListener() {} };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      // No Mac app installed: ping fails with host not found -> storageMode() === "browser".
      sendNativeMessage(_app: string, m: object, cb: (r: unknown) => void) {
        nativeOps.push(m);
        const runtime = (g.chrome as { runtime: { lastError?: { message: string } | undefined } }).runtime;
        runtime.lastError = { message: "host not found" };
        cb(undefined);
        runtime.lastError = undefined;
      },
      connectNative() { throw new Error("no host"); },
      getURL: (p: string) => EXT + p,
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
      get: async () => { throw new Error("No tab"); },
      sendMessage: async () => undefined,
    },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: on },
  };
  const bg = await import("../src/background.ts?browserattach");
  bgStore = bg.browserAttachments;
});

afterAll(() => {
  g.chrome = saved.chrome;
  g.browser = saved.browser;
});

beforeEach(async () => {
  local = {};
  nativeOps.length = 0;
  await bgStore?.clear();
});

async function ask(msg: unknown, sender: object = {}): Promise<unknown> {
  let reply: unknown;
  let done: () => void = () => undefined;
  const p = new Promise<void>(r => { done = r; });
  listener!(msg, sender, r => { reply = r; done(); });
  await Promise.race([p, new Promise(r => setTimeout(r, 2000))]);
  return reply;
}

function makePdf(size = 40): Uint8Array {
  const b = new Uint8Array(size);
  const head = new TextEncoder().encode("%PDF-1.4\n");
  const tail = new TextEncoder().encode("\n%%EOF");
  b.set(head, 0);
  b.set(tail, size - tail.length);
  return b;
}

describe("background browser-only attachments", () => {
  const jobUrl = "https://boards.greenhouse.io/acme/jobs/777";
  const pageSender = { tab: { id: 10, url: jobUrl }, frameId: 0, url: jobUrl };
  const pdf = makePdf(64);
  const pdfB64 = toBase64(pdf);

  test("resumePut, resumeInfo, resumeGet, and resumeDelete work in browser-only mode without unavailable errors", async () => {
    // Popup binds resume for jobUrl
    const put = await ask({ type: "resumePut", url: jobUrl, name: "Resume_Solo.pdf", pdf: pdfB64 }, {});
    expect(put).toMatchObject({ ok: true, name: "Resume_Solo.pdf", bytes: pdf.length });

    // Popup reads resumeInfo: never receives pdf bytes
    const info = await ask({ type: "resumeInfo", url: jobUrl }, {});
    expect(info).toMatchObject({ found: true, name: "Resume_Solo.pdf", bytes: pdf.length });
    expect(JSON.stringify(info)).not.toContain(pdfB64);

    // Content script fetches resumeGet for its own URL -> parseResumeGet returns ok:true
    const got = await ask({ type: "resumeGet" }, pageSender);
    const parsed = parseResumeGet(got);
    expect(parsed.ok).toBe(true);
    if (parsed.ok) {
      expect(parsed.name).toBe("Resume_Solo.pdf");
      expect(parsed.bytes.length).toBe(pdf.length);
    }

    // Sender isolation still enforced: popup cannot call resumeGet; cross-origin URL refused.
    expect(await ask({ type: "resumeGet", url: jobUrl }, {})).toMatchObject({ code: "bad_request" });
    expect(await ask({ type: "resumeGet", url: "https://evil.example/jobs/1" }, pageSender)).toMatchObject({ code: "bad_request" });

    // Oversized PDF (> MAX_RESUME_BYTES) is rejected.
    const big = await ask({ type: "resumePut", url: jobUrl, name: "TooBig.pdf", pdf: toBase64(makePdf(MAX_RESUME_BYTES + 1)) }, {});
    expect(big).toMatchObject({ code: "too_large" });

    // Delete clears binding
    expect(await ask({ type: "resumeDelete", url: jobUrl }, {})).toMatchObject({ ok: true });
    expect(await ask({ type: "resumeGet" }, pageSender)).toEqual({ found: false });

    // Never sent unbudgeted ping probes before attachment ops.
    expect(nativeOps.filter(m => (m as { op?: string }).op === "ping")).toEqual([]);
  });

  test("coverGet serves browser-local cover letter text and optional PDF without cover_unavailable", async () => {
    await bgStore!.putCover(jobUrl, {
      name: "Cover_Solo.pdf",
      body: "Dear Hiring Manager, excited to join Acme.",
      pdf: pdfB64,
      pickedAt: "2026-12-19T00:00:00Z",
    });
    const raw = await ask({ type: "coverGet" }, pageSender);
    const parsed = parseCoverGet(raw);
    expect(parsed.ok).toBe(true);
    if (parsed.ok) {
      expect(parsed.name).toBe("Cover_Solo.pdf");
      expect(parsed.body).toBe("Dear Hiring Manager, excited to join Acme.");
      expect(parsed.hasPDF).toBe(true);
      expect(parsed.bytes.length).toBe(pdf.length);
    }
    expect(nativeOps.filter(m => (m as { op?: string }).op === "ping")).toEqual([]);
  });

  test("Mac-app linked install does not fall back to browser-local attachments when native host is unreachable", async () => {
    local = {
      vaniBankHome: "mac-app",
      [BROWSER_COVERS_KEY]: {
        [jobUrl]: { name: "Cover_Solo.pdf", body: "Local cover", pickedAt: "2026-12-19T00:00:00Z" },
      },
    };
    expect(await ask({ type: "resumeGet" }, pageSender)).toMatchObject({ code: "unreachable" });
    expect(await ask({ type: "coverGet" }, pageSender)).toMatchObject({ code: "unreachable" });
    expect(nativeOps.filter(m => (m as { op?: string }).op === "ping")).toEqual([]);
  });
});
