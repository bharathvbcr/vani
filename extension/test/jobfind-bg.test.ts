// The background's one lookup per page: the panel's row, the resume offer's key, the Submit signal and the popup all reach the
// host's jobFind through one call; a failed lookup is not re-sent on every scan; a mark or an ingest drops what was kept.
// Its own copy of the harness: the background registers its listener once per load.
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { FIND_FAIL_BASE_MS, FIND_OK_TTL_MS } from "../src/jobfind";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser, now: Date.now };
let listener: Listener | undefined;
let forget: () => void = () => undefined;
let local: Record<string, unknown> = {};
let nativeSent: Array<Record<string, unknown>> = [];
let nativeReply: (m: Record<string, unknown>) => unknown = () => ({ ok: true });
/** Native callbacks held back until releaseNative, so lookups can overlap. */
let hold = false;
let held: Array<() => void> = [];
let clock = 5_000_000;

beforeAll(async () => {
  const on = { addListener() {} };
  g.browser = undefined;
  Date.now = () => clock;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendNativeMessage(_app: string, m: Record<string, unknown>, cb: (r: unknown) => void) {
        nativeSent.push(m);
        (g.chrome as { runtime: { lastError?: unknown } }).runtime.lastError = undefined;
        const answer = (): void => cb(JSON.parse(JSON.stringify(nativeReply(m))));
        if (hold && m.op === "jobFind") held.push(answer); else answer();
      },
      connectNative() { throw new Error("no host"); },
      getURL: (p: string) => "chrome-extension://testextensionidxxxxxxxxxxxxxxxx/" + p,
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
    tabs: { onUpdated: on, onRemoved: on, query: async () => [], get: async () => { throw new Error("No tab"); }, sendMessage: async () => undefined },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: on },
  };
  forget = (await import("../src/background.ts?jobfind-bg")).findCache.clear;
});
afterAll(() => { g.chrome = saved.chrome; g.browser = saved.browser; Date.now = saved.now; });
beforeEach(() => { nativeSent = []; hold = false; held = []; forget(); nativeReply = () => ({ ok: true }); });

const PAGE = "https://jobs.example/role/9";
const ORIGIN = "https://jobs.example";
const top = { tab: { id: 3, url: PAGE }, frameId: 0, url: PAGE, origin: ORIGIN };
const lookups = () => nativeSent.filter(m => m.op === "jobFind");
const TRACKED = { found: true, url: PAGE, matches: 1, job: { key: "gh:acme:1", company: "Acme", title: "Engineer", status: "digested", matchedOn: "url", row: null } };

function ask(msg: unknown, sender: object = top): Promise<unknown> {
  return new Promise(resolve => { listener!(msg, sender, r => resolve(r)); });
}
async function settle(): Promise<void> { for (let i = 0; i < 20; i++) await new Promise(r => setTimeout(r, 0)); }
async function releaseNative(): Promise<void> { hold = false; for (const h of held.splice(0)) h(); await settle(); }

describe("one jobFind per page", () => {
  test("the row, the key, the Submit signal and the popup asked together send one native lookup", async () => {
    hold = true;
    nativeReply = () => TRACKED;
    const popup = { tabId: 3 };
    const asks = [
      ask({ type: "jobRow", url: PAGE }), ask({ type: "jobRow", url: PAGE }), ask({ type: "jobKey", url: PAGE }),
      ask({ type: "appliedSignal", url: PAGE }), ask({ type: "appliedSignal", url: PAGE, ...popup }, {}),
      ask({ type: "jobKey", url: PAGE }),
    ];
    await settle();
    expect(lookups().length).toBe(1);
    await releaseNative();
    const [row1, row2, key, signal, popupSignal, key2] = await Promise.all(asks);
    expect(lookups().length).toBe(1);
    expect(row1).toEqual(row2);
    expect(key).toEqual({ key: "gh:acme:1" });
    expect(key2).toEqual(key);
    expect(signal).toMatchObject({ offer: { key: "gh:acme:1" } });
    expect(popupSignal).toMatchObject({ offer: { key: "gh:acme:1" } });
  });

  test("a second page is its own lookup", async () => {
    nativeReply = () => TRACKED;
    await Promise.all([ask({ type: "jobRow", url: PAGE }), ask({ type: "jobRow", url: PAGE + "-b" }, { ...top, url: PAGE + "-b" })]);
    expect(lookups().length).toBe(2);
  });

  test("a reply is reused for a minute across the three message types", async () => {
    nativeReply = () => TRACKED;
    await ask({ type: "jobRow", url: PAGE });
    clock += FIND_OK_TTL_MS - 1;
    await ask({ type: "jobKey", url: PAGE });
    await ask({ type: "jobRow", url: PAGE });
    expect(lookups().length).toBe(1);
    clock += 2;
    await ask({ type: "jobRow", url: PAGE });
    expect(lookups().length).toBe(2);
  });
});

describe("a failing lookup", () => {
  test("is not re-sent on every scan: none inside the backoff, one after it, and the reply says why", async () => {
    nativeReply = () => ({ error: "vani jobs find timed out", code: "agent" });
    const first = await ask({ type: "jobRow", url: PAGE });
    expect(first).toEqual({ row: null }); // parseFindRow reads an error reply as no row; the note below is what matters
    for (let i = 0; i < 6; i++) { clock += 500; await ask({ type: i % 2 ? "jobKey" : "jobRow", url: PAGE }); }
    expect(lookups().length).toBe(1);
    clock = clock - 3_000 + FIND_FAIL_BASE_MS; // past the first wait
    await ask({ type: "jobRow", url: PAGE });
    expect(lookups().length).toBe(2);
    clock += FIND_FAIL_BASE_MS; // the second wait is longer than the first
    await ask({ type: "jobRow", url: PAGE });
    expect(lookups().length).toBe(2);
  });

  test("an unreachable Mac app is remembered the same way, and recovers on the first good reply", async () => {
    nativeReply = () => { throw new Error("no host"); };
    const k = await ask({ type: "jobKey", url: PAGE });
    expect(k).toMatchObject({ code: expect.any(String) });
    await ask({ type: "jobKey", url: PAGE });
    expect(lookups().length).toBe(1);
    nativeReply = () => TRACKED;
    clock += FIND_FAIL_BASE_MS;
    expect(await ask({ type: "jobKey", url: PAGE })).toEqual({ key: "gh:acme:1" });
    expect(lookups().length).toBe(2);
  });
});

describe("a person's own action", () => {
  test("Submit gets a current answer even while a reply is kept", async () => {
    nativeReply = () => TRACKED;
    await ask({ type: "jobRow", url: PAGE });
    await ask({ type: "appliedSignal", url: PAGE });
    expect(lookups().length).toBe(2);
  });

  test("the popup opening on a page reads the answer the panel's lookup kept, and a Submit after it is still current", async () => {
    nativeReply = () => TRACKED;
    await ask({ type: "jobRow", url: PAGE });
    expect(await ask({ type: "appliedSignal", url: PAGE, tabId: 3 }, {})).toMatchObject({ offer: { key: "gh:acme:1" } });
    expect(lookups().length).toBe(1);
    await ask({ type: "appliedSignal", url: PAGE });
    expect(lookups().length).toBe(2);
  });

  test("Submit during a failure backoff still asks the Mac app", async () => {
    nativeReply = () => ({ error: "down", code: "unreachable" });
    await ask({ type: "jobRow", url: PAGE });
    nativeReply = () => TRACKED;
    expect(await ask({ type: "appliedSignal", url: PAGE })).toMatchObject({ offer: { key: "gh:acme:1" } });
    expect(lookups().length).toBe(2);
    // and what it learned is kept for the page
    await ask({ type: "jobRow", url: PAGE });
    expect(lookups().length).toBe(2);
  });

  test("marking applied is sent as asked, and the row read after it is a new lookup", async () => {
    nativeReply = m => (m.op === "jobMark" ? { ok: true, key: m.key, mark: "applied" } : TRACKED);
    await ask({ type: "appliedSignal", url: PAGE });
    await ask({ type: "jobRow", url: PAGE }); // kept
    expect(lookups().length).toBe(1);
    expect(await ask({ type: "appliedMark" })).toMatchObject({ ok: true });
    expect(nativeSent.filter(m => m.op === "jobMark")).toEqual([{ op: "jobMark", key: "gh:acme:1" }]);
    await ask({ type: "jobRow", url: PAGE });
    expect(lookups().length).toBe(2);
  });

  test("a refused mark also drops what was kept: the host's state is not known", async () => {
    nativeReply = m => (m.op === "jobMark" ? { error: "jobs: no posting", code: "jobs" } : TRACKED);
    await ask({ type: "appliedSignal", url: PAGE });
    await ask({ type: "appliedMark" });
    await ask({ type: "jobRow", url: PAGE });
    expect(lookups().length).toBe(2);
  });

  test("an ingest drops what was kept", async () => {
    nativeReply = m => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "contacts") return { code: "unsupported", error: "no jarvis", jarvis_owns_contacts: false };
      if (m.op === "get") return { bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } }, rev: 1 };
      return TRACKED;
    };
    await ask({ type: "jobRow", url: PAGE });
    const job = { title: "Engineer", company: "Acme", location: "Remote", url: PAGE + "/x", snippet: "s" };
    await ask({ type: "ingestJobs", page: { url: PAGE, title: "Jobs" }, saveSearch: false, jobs: [job] });
    expect(nativeSent.some(m => m.op === "jobsIngest")).toBe(true);
    await ask({ type: "jobRow", url: PAGE });
    expect(lookups().length).toBe(2);
  });
});
