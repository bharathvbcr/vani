// Round 2 of card ft-8ab8faff3c5f2995adea11dd40bc17a4: a single-page board pushes a new URL without a new document, so the
// browser's sender.url is the load URL. appliedSignal, jobRow and jobKey may name the page they are on, accepted only on the sender's own origin.
// Its own copy of the harness: the background registers its listener once per load.
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
const MAX_JOB_URL = 2048; // the bound the host lookup has had since the message carried the URL

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
let forgetLookups: () => void = () => undefined;
const EXT = "chrome-extension://testextensionidxxxxxxxxxxxxxxxx/";
let ownRoot: string | (() => string) = EXT;
let local: Record<string, unknown> = {};
let nativeSent: Array<Record<string, unknown>> = [];
let tabSent: Array<{ tabId: number; msg: unknown; frameId: number | undefined }> = [];
let nativeReply: (m: Record<string, unknown>) => unknown = () => ({ ok: true });
let tabsById: Array<{ id: number; url?: string }> = [];
let activeTabs: Array<{ id?: number; url?: string }> = [];

beforeAll(async () => {
  const on = { addListener() {} };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendNativeMessage(_app: string, m: Record<string, unknown>, cb: (r: unknown) => void) {
        nativeSent.push(m);
        (g.chrome as { runtime: { lastError?: unknown } }).runtime.lastError = undefined;
        cb(nativeReply(m));
      },
      connectNative() { throw new Error("no host"); },
      getURL: (p: string) => {
        const r = typeof ownRoot === "function" ? ownRoot() : ownRoot;
        return r + p;
      },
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
      query: async () => activeTabs,
      get: async (id: number) => { const t = tabsById.find(x => x.id === id); if (!t) throw new Error("No tab"); return t; },
      sendMessage: async (tabId: number, msg: unknown, opts?: { frameId?: number }) => { tabSent.push({ tabId, msg, frameId: opts?.frameId }); return undefined; },
    },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: on },
  };
  forgetLookups = (await import("../src/background.ts?spa-url")).findCache.clear;
});
afterAll(() => { g.chrome = saved.chrome; g.browser = saved.browser; });
beforeEach(() => { nativeSent = []; tabSent = []; ownRoot = EXT; nativeReply = () => ({ ok: true }); tabsById = []; activeTabs = []; });

// Each ask reaches the host here: what is looked up is under test, not the worker's reuse of an answer (jobfind.test.ts).
async function ask(msg: unknown, sender: object = {}): Promise<{ async: boolean; replies: unknown[] }> {
  forgetLookups();
  const replies: unknown[] = [];
  let done: () => void = () => undefined;
  const answered = new Promise<void>(r => { done = r; });
  const async = listener!(msg, sender, r => { replies.push(r); done(); });
  await Promise.race([answered, new Promise(r => setTimeout(r, 1500))]);
  return { async, replies };
}
const refused = (r: { replies: unknown[] }) => (r.replies[0] as { code?: string } | undefined)?.code === "bad_request";

const LOAD = "https://x.myworkdayjobs.com/en-US/careers";
const PUSHED = "https://x.myworkdayjobs.com/en-US/careers/job/123";
const ORIGIN = "https://x.myworkdayjobs.com";
const top = { tab: { id: 3, url: LOAD }, frameId: 0, url: LOAD, origin: ORIGIN };
const sub = { tab: { id: 3, url: "https://top.example/" }, frameId: 4, url: "https://x.myworkdayjobs.com/embed", origin: ORIGIN };
const lookups = () => nativeSent.filter(m => m.op === "jobFind");
const URL_TYPES = ["appliedSignal", "jobRow", "jobKey"] as const;

const DOC_TYPES = ["coverGet", "resumeGet", "resumePut", "resumeUseRecent", "resumePreview"] as const;
const PDF_B64 = btoa("%PDF-1.4\n%%EOF\n");
const bodyOf = (type: (typeof URL_TYPES)[number] | (typeof DOC_TYPES)[number]): Record<string, unknown> =>
  type === "resumePut" ? { type, name: "Resume_Test.pdf", pdf: PDF_B64 } : { type };
const expectedOp = (type: (typeof DOC_TYPES)[number]): string => (type === "resumePreview" ? "resumeOpen" : type);
const docCalls = (type: (typeof DOC_TYPES)[number]) => nativeSent.filter(m => m.op === expectedOp(type));

describe("page url on appliedSignal, jobRow and jobKey (single-page boards)", () => {
  test("a same-origin pushed URL is the one looked up, from the top frame and from a subframe", async () => {
    nativeReply = () => ({ row: null });
    for (const type of URL_TYPES) for (const s of [top, sub]) {
      nativeSent = [];
      const url = s === top ? PUSHED : "https://x.myworkdayjobs.com/embed/job/9";
      const r = await ask({ type, url }, s);
      expect([type, refused(r)]).toEqual([type, false]);
      // The pushed URL is looked up first. A cross-origin subframe whose own URL misses then probes the embedding
      // page (#195); a top frame never probes its own stale load URL.
      const fallback = s === sub && type === "jobRow" ? ["https://top.example/"] : [];
      expect([type, lookups().map(m => m.url)]).toEqual([type, [url, ...fallback]]);
    }
  });

  test("with no url the browser's sender URL is used, as before", async () => {
    nativeReply = () => ({ row: null });
    for (const type of URL_TYPES) {
      nativeSent = [];
      await ask({ type }, top);
      expect([type, lookups().map(m => m.url)]).toEqual([type, [LOAD]]);
    }
  });

  test("a subframe's url must match the subframe's origin, not the top frame's", async () => {
    nativeReply = () => ({ row: null });
    const topOnly = "https://top.example/jobs/1";
    for (const type of URL_TYPES) {
      nativeSent = [];
      expect([type, refused(await ask({ type, url: topOnly }, sub))]).toEqual([type, true]);
      expect(nativeSent).toEqual([]);
    }
    // and the reverse: a top frame cannot name the subframe's embed origin
    const other = { tab: { id: 3, url: "https://top.example/" }, frameId: 0, url: "https://top.example/", origin: "https://top.example" };
    for (const type of URL_TYPES) expect(refused(await ask({ type, url: PUSHED }, other))).toBe(true);
    expect(nativeSent).toEqual([]);
  });

  const bad: Array<[string, unknown]> = [
    ["cross-origin", "https://evil.example/job/1"],
    ["lookalike suffix", "https://x.myworkdayjobs.com.evil.example/job/1"],
    ["userinfo trick", "https://x.myworkdayjobs.com@evil.example/job/1"],
    ["http vs https", "http://x.myworkdayjobs.com/job/1"],
    ["explicit port", "https://x.myworkdayjobs.com:8443/job/1"],
    ["punycode host", "https://xn--x-myworkdayjobs.com/job/1"],
    ["unicode lookalike host", "https://x.myworkdayjоbs.com/job/1"],
    ["javascript:", "javascript:alert(1)"],
    ["data:", "data:text/html,x"],
    ["blob:", "blob:https://x.myworkdayjobs.com/abc"],
    ["relative", "/job/1"],
    ["empty", ""],
    ["number", 7],
    ["object", { href: PUSHED }],
    ["array", [PUSHED]],
    ["null", null],
    ["undefined", undefined],
    ["oversized", PUSHED + "?q=" + "x".repeat(MAX_JOB_URL)],
  ];
  test("every bad url is refused with bad_request, reaches no host, and is not replaced by the browser's URL", async () => {
    nativeReply = () => ({ row: null });
    for (const type of URL_TYPES) for (const s of [top, sub]) for (const [name, url] of bad) {
      nativeSent = [];
      const r = await ask({ type, url }, s);
      expect([type, name, refused(r)]).toEqual([type, name, true]);
      expect([type, name, nativeSent]).toEqual([type, name, []]);
    }
  });

  test("a url exactly at MAX_JOB_URL on the right origin is accepted; one byte more is refused", async () => {
    nativeReply = () => ({ row: null });
    const pad = (n: number) => PUSHED + "?q=" + "x".repeat(n - PUSHED.length - 3);
    nativeSent = [];
    expect(refused(await ask({ type: "jobRow", url: pad(MAX_JOB_URL) }, top))).toBe(false);
    expect(lookups().length).toBe(1);
    expect(refused(await ask({ type: "jobRow", url: pad(MAX_JOB_URL + 1) }, top))).toBe(true);
    expect(lookups().length).toBe(1);
  });

  test("a sender whose origin the browser does not give refuses any url", async () => {
    const noOrigin = { tab: { id: 3, url: "about:blank" }, frameId: 0, url: "about:blank", origin: "null" };
    for (const type of URL_TYPES) expect(refused(await ask({ type, url: PUSHED }, noOrigin))).toBe(true);
  });

  test("popup and extension-page senders are unchanged: the popup names its page; jobRow and jobKey stay page-only", async () => {
    nativeReply = () => ({ row: null });
    nativeSent = [];
    expect(refused(await ask({ type: "appliedSignal", url: "https://any.example/job/1", tabId: 5 }, {}))).toBe(false);
    expect(lookups().map(m => m.url)).toEqual(["https://any.example/job/1"]);
    for (const type of ["jobRow", "jobKey"]) {
      expect(refused(await ask({ type, url: PUSHED }, {}))).toBe(true);
      expect(refused(await ask({ type, url: PUSHED }, { tab: { id: 9 }, frameId: 0, url: EXT + "popup.html" }))).toBe(true);
    }
  });

  test("messages that use the browser's URL still refuse a page-sent url, even a same-origin one", async () => {
    nativeSent = [];
    for (const body of [{ type: "frameReady" }, { type: "frames" }, { type: "resumeRecent" }]) {
      for (const s of [top, sub]) {
        const r = await ask({ ...body, url: PUSHED }, s);
        expect([body.type, (r.replies[0] as { error?: string }).error]).toEqual([body.type, `${body.type} from a page carries no url`]);
      }
    }
    expect(nativeSent).toEqual([]);
  });

  test("a page-sent tabId and a resumePreview key stay refused; ingestJobs keeps its origin check", async () => {
    for (const type of [...URL_TYPES, ...DOC_TYPES]) expect(refused(await ask({ ...bodyOf(type), tabId: 9 }, top))).toBe(true);
    expect(refused(await ask({ type: "resumePreview", key: "k" }, top))).toBe(true);
    expect(refused(await ask({ type: "ingestJobs", page: { url: "https://evil.example/", title: "t" }, saveSearch: true, jobs: [{ title: "Engineer", company: "Acme", location: "Remote", url: "https://x.myworkdayjobs.com/j/1", snippet: "s" }] }, top))).toBe(true);
  });
});

const PUSHED_KEY = "https://x.myworkdayjobs.com/careers/job/123"; // postingKey strips Workday's locale prefix

describe("page url on coverGet, resumeGet, resumePut, resumeUseRecent and resumePreview (single-page boards)", () => {
  test("a same-origin pushed URL resolves keys from the pushed URL, from the top frame and from a subframe", async () => {
    nativeReply = m => (m.op === "resumePut" ? { ok: true }
      : m.op === "resumeOpen" ? { ok: true, name: "Resume_Test.pdf", bytes: 16 }
      : m.op === "resumeGet" && m.key === "https://top.example/" ? { found: false }
      : { found: true });
    for (const type of DOC_TYPES) for (const s of [top, sub]) {
      nativeSent = [];
      const url = s === top ? PUSHED : "https://x.myworkdayjobs.com/embed/job/9";
      const expectedKey = s === top ? PUSHED_KEY : url;
      const r = await ask({ ...bodyOf(type), url }, s);
      expect([type, refused(r)]).toEqual([type, false]);
      // Subframe resumeGet checks the embedding top-frame URL first (matching popupResumeInfo precedence),
      // then falls back to the subframe's pushed URL on a miss.
      const prefix = s === sub && type === "resumeGet" ? ["https://top.example/"] : [];
      expect([type, docCalls(type).map(m => m.key)]).toEqual([type, [...prefix, expectedKey]]);
    }
  });

  test("with no url the browser's sender URL is used, as before", async () => {
    nativeReply = m => (m.op === "resumePut" ? { ok: true } : m.op === "resumeOpen" ? { ok: true, name: "Resume_Test.pdf", bytes: 16 } : { found: true });
    for (const type of DOC_TYPES) {
      nativeSent = [];
      const r = await ask(bodyOf(type), top);
      expect([type, refused(r)]).toEqual([type, false]);
      expect([type, docCalls(type).map(m => m.key)]).toEqual([type, [LOAD]]);
    }
  });

  test("a subframe's url must match the subframe's origin, not the top frame's", async () => {
    nativeReply = () => ({ found: false });
    const topOnly = "https://top.example/jobs/1";
    for (const type of DOC_TYPES) {
      nativeSent = [];
      expect([type, refused(await ask({ ...bodyOf(type), url: topOnly }, sub))]).toEqual([type, true]);
      expect(nativeSent).toEqual([]);
    }
    const other = { tab: { id: 3, url: "https://top.example/" }, frameId: 0, url: "https://top.example/", origin: "https://top.example" };
    for (const type of DOC_TYPES) expect(refused(await ask({ ...bodyOf(type), url: PUSHED }, other))).toBe(true);
    expect(nativeSent).toEqual([]);
  });

  const badDoc: Array<[string, unknown]> = [
    ["cross-origin", "https://evil.example/job/1"],
    ["lookalike suffix", "https://x.myworkdayjobs.com.evil.example/job/1"],
    ["userinfo trick", "https://x.myworkdayjobs.com@evil.example/job/1"],
    ["http vs https", "http://x.myworkdayjobs.com/job/1"],
    ["explicit port", "https://x.myworkdayjobs.com:8443/job/1"],
    ["javascript:", "javascript:alert(1)"],
    ["data:", "data:text/html,x"],
    ["relative", "/job/1"],
    ["empty", ""],
    ["number", 7],
    ["object", { href: PUSHED }],
    ["array", [PUSHED]],
    ["null", null],
    ["undefined", undefined],
    ["oversized", PUSHED + "?q=" + "x".repeat(MAX_JOB_URL)],
  ];

  test("every bad url on document messages is refused with bad_request and makes zero native calls", async () => {
    nativeReply = () => ({ found: false });
    for (const type of DOC_TYPES) for (const s of [top, sub]) for (const [name, url] of badDoc) {
      nativeSent = [];
      const r = await ask({ ...bodyOf(type), url }, s);
      expect([type, name, refused(r)]).toEqual([type, name, true]);
      expect([type, name, nativeSent]).toEqual([type, name, []]);
    }
  });

  test("subframe coverGet falls back to ctx.tabURL when frame lookup returns found: false", async () => {
    const tabURL = "https://top.example/careers/job/42";
    const embed = { tab: { id: 3, url: tabURL }, frameId: 4, url: "https://x.myworkdayjobs.com/embed", origin: ORIGIN };
    const pushedFrame = "https://x.myworkdayjobs.com/embed/job/9";
    nativeReply = m => (m.key === tabURL ? { found: true, name: "Cover_Letter.pdf", body: "Hello team." } : { found: false });
    nativeSent = [];
    const r = await ask({ type: "coverGet", url: pushedFrame }, embed);
    expect(refused(r)).toBe(false);
    expect(nativeSent.map(m => ({ op: m.op, key: m.key }))).toEqual([
      { op: "coverGet", key: pushedFrame },
      { op: "coverGet", key: tabURL },
    ]);
    expect(r.replies[0]).toEqual({ found: true, name: "Cover_Letter.pdf", body: "Hello team." });
  });

  test("subframe coverGet does not fall back when ctx.tabURL has no valid coverKey", async () => {
    const embed = { tab: { id: 3, url: "chrome://extensions" }, frameId: 4, url: "https://x.myworkdayjobs.com/embed", origin: ORIGIN };
    nativeReply = () => ({ found: false });
    nativeSent = [];
    const r = await ask({ type: "coverGet" }, embed);
    expect(nativeSent.map(m => ({ op: m.op, key: m.key }))).toEqual([
      { op: "coverGet", key: "https://x.myworkdayjobs.com/embed" },
    ]);
    expect(r.replies[0]).toEqual({ found: false });
  });
});

describe("pinned extensionTab resumePreview vs popup tab drift", () => {
  const JOB_A = "https://boards.greenhouse.io/acme/jobs/1001";
  const JOB_B = "https://boards.greenhouse.io/acme/jobs/2002";
  const pickerSender = { tab: { id: 99, url: EXT + "picker.html?mode=resume" }, frameId: 0, url: EXT + "picker.html?mode=resume" };

  test("extensionTab resumePreview with a pinned key and no tabId calls resumeOpen for that key even when another tab is active", async () => {
    activeTabs = [{ id: 12, url: JOB_B }];
    nativeReply = m => (m.op === "resumeOpen"
      ? { ok: true, name: "JobA_Resume.pdf", bytes: 42, pdf: "SECRET_BYTES" }
      : { found: false });
    const r = await ask({ type: "resumePreview", key: JOB_A }, pickerSender);
    expect(refused(r)).toBe(false);
    expect(nativeSent.filter(m => m.op === "resumeOpen").map(m => m.key)).toEqual([JOB_A]);
    expect(r.replies[0]).toEqual({ ok: true, name: "JobA_Resume.pdf", bytes: 42 });
    expect(JSON.stringify(r.replies)).not.toContain("SECRET_BYTES");
  });

  test("popup resumePreview still returns { found: false, changed: true } on tab drift", async () => {
    activeTabs = [{ id: 12, url: JOB_B }];
    tabsById = [{ id: 12, url: JOB_B }];
    nativeReply = () => ({ ok: true, name: "JobA_Resume.pdf", bytes: 42 });

    // Popup with tabId pointing to a tab that drifted to JOB_B
    const withTab = await ask({ type: "resumePreview", key: JOB_A, tabId: 12 }, {});
    expect(withTab.replies[0]).toEqual({ found: false, changed: true });

    // Popup with no tabId checks activeTab(), which drifted to JOB_B
    const noTab = await ask({ type: "resumePreview", key: JOB_A }, {});
    expect(noTab.replies[0]).toEqual({ found: false, changed: true });

    expect(nativeSent.filter(m => m.op === "resumeOpen")).toEqual([]);
  });
});
