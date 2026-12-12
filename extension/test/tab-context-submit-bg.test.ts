// Background-coordinated tab job context (iframe fallback, multi-step /apply session cache, probe cap)
// and redirect-aware submit tracking (in-page confirmation, full-page POST redirect, unconfirmed lock,
// passive Mark Applied resumption without auto-marking, and TTL auto-expiry across worker restarts).
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { SUBMIT_PENDING_TTL_MS } from "../src/submit";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
type UpdatedCb = (tabId: number, info: { status?: string; url?: string }) => void;
type RemovedCb = (tabId: number) => void;

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser, now: Date.now };

let listener: Listener | undefined;
let clearFindCache: () => void = () => undefined;
let clearTabJobContext: (tabId?: number) => Promise<void> = async () => undefined;
let clearSubmit: (tabId: number) => Promise<void> = async () => undefined;
let sessionData: Record<string, unknown> = {};
let sessionSetError: Error | null = null;
let nativeSent: Array<Record<string, unknown>> = [];
let nativeReply: (m: Record<string, unknown>) => unknown = () => ({ found: false });
let tabSent: Array<{ tabId: number; msg: unknown; frameId: number | undefined }> = [];
let tabReply: (tabId: number, msg: unknown, frameId: number) => unknown = () => undefined;
let tabsById: Array<{ id: number; url?: string }> = [];
let activeTabs: Array<{ id?: number; url?: string }> = [];
const updatedCbs: UpdatedCb[] = [];
const removedCbs: RemovedCb[] = [];
let clock = 10_000_000;

const EXT = "chrome-extension://testextensionidxxxxxxxxxxxxxxxx/";

const NOTE = {
  count: 2,
  window_days: 60,
  latest_key: "gh:acme:99",
  latest_title: "Senior Engineer",
  latest_at: "2026-10-01T00:00:00Z",
  text: "You applied to 2 other roles at Acme in the last 60 days.",
};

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
        cb(JSON.parse(JSON.stringify(nativeReply(m))));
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
      session: {
        get: async (k: string | string[]) => Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in sessionData).map(x => [x, sessionData[x]])),
        set: async (items: Record<string, unknown>) => {
          if (sessionSetError) throw sessionSetError;
          sessionData = { ...sessionData, ...items };
        },
        remove: async (k: string | string[]) => { for (const x of Array.isArray(k) ? k : [k]) delete sessionData[x]; },
      },
    },
    tabs: {
      onUpdated: { addListener(cb: UpdatedCb) { updatedCbs.push(cb); } },
      onRemoved: { addListener(cb: RemovedCb) { removedCbs.push(cb); } },
      query: async () => activeTabs,
      get: async (id: number) => {
        const t = tabsById.find(x => x.id === id);
        if (!t) throw new Error("No tab");
        return t;
      },
      sendMessage: async (tabId: number, msg: unknown, opts?: { frameId?: number }) => {
        tabSent.push({ tabId, msg, frameId: opts?.frameId });
        return tabReply(tabId, msg, opts?.frameId ?? 0);
      },
    },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: on },
  };
  const bg = await import("../src/background.ts?tab-context-submit-bg");
  clearFindCache = bg.findCache.clear;
  clearTabJobContext = bg.clearTabJobContext;
  clearSubmit = (tabId: number) => bg.submitTracker.clear(tabId);
});

afterAll(() => { g.chrome = saved.chrome; g.browser = saved.browser; Date.now = saved.now; });

beforeEach(async () => {
  sessionData = {};
  sessionSetError = null;
  nativeSent = [];
  tabSent = [];
  tabsById = [];
  activeTabs = [];
  nativeReply = () => ({ found: false });
  tabReply = () => undefined;
  clearFindCache();
  await clearSubmit(7);
  await clearSubmit(8);
  await new Promise(r => setTimeout(r, 5));
});

function ask(msg: unknown, sender: object = {}): Promise<unknown> {
  return new Promise(resolve => { listener!(msg, sender, r => resolve(r)); });
}

const jobFinds = () => nativeSent.filter(m => m.op === "jobFind");
const jobMarks = () => nativeSent.filter(m => m.op === "jobMark");

describe("jobRow fallback and tab job context cache", () => {
  const PARENT = "https://careers.acme.com/jobs/42";
  const IFRAME = "https://embed.ats.example/form/internal-999";
  const TRACKED = {
    found: true,
    url: PARENT,
    matches: 1,
    job: {
      key: "gh:acme:42",
      company: "Acme",
      title: "Staff Engineer",
      status: "digested",
      matchedOn: "url",
      row: null,
      repeatApply: NOTE,
      applyFormNote: "Requires US citizenship.",
    },
  };

  test("cross-origin ATS iframe falls back to ctx.tabURL and returns repeatApply and formNote", async () => {
    nativeReply = m => (m.op === "jobFind" && m.url === PARENT ? TRACKED : { found: false });
    const iframeSender = { tab: { id: 7, url: PARENT }, frameId: 4, url: IFRAME, origin: "https://embed.ats.example" };
    const r = await ask({ type: "jobRow", url: IFRAME }, iframeSender) as { repeatApply?: { count: number }; formNote?: string };
    expect(r.repeatApply?.count).toBe(2);
    expect(r.formNote).toBe("Requires US citizenship.");
    expect(jobFinds().map(m => m.url)).toEqual([IFRAME, PARENT]);

    // Second ask reuses findCache without spawning new native lookups.
    const r2 = await ask({ type: "jobRow", url: IFRAME }, iframeSender) as { repeatApply?: { count: number } };
    expect(r2.repeatApply?.count).toBe(2);
    expect(jobFinds().length).toBe(2);
  });

  test("navigating to a different posting or ID-less /apply path on the same host does not inherit cached tab job context", async () => {
    nativeReply = m => (m.op === "jobFind" && m.url === PARENT ? TRACKED : { found: false });
    const step1 = { tab: { id: 7, url: PARENT }, frameId: 0, url: PARENT, origin: "https://careers.acme.com" };
    const r1 = await ask({ type: "jobRow", url: PARENT }, step1) as { repeatApply?: { count: number }; formNote?: string };
    expect(r1.repeatApply?.count).toBe(2);

    // Step 2 omits the posting ID from the URL on the same origin: strict postingKey matching does not inherit step 1's context.
    const STEP2 = "https://careers.acme.com/apply/questions";
    const step2 = { tab: { id: 7, url: STEP2 }, frameId: 0, url: STEP2, origin: "https://careers.acme.com" };
    const r2 = await ask({ type: "jobRow", url: STEP2 }, step2) as { row: unknown; repeatApply?: unknown; formNote?: unknown };
    expect(r2.row).toBeNull();
    expect(r2.repeatApply).toBeUndefined();
    expect(r2.formNote).toBeUndefined();

    // Navigating to an unrelated origin must not leak Acme's repeat-apply warning.
    const OTHER = "https://other.example/apply";
    const otherSender = { tab: { id: 7, url: OTHER }, frameId: 0, url: OTHER, origin: "https://other.example" };
    const r3 = await ask({ type: "jobRow", url: OTHER }, otherSender) as { row: unknown; repeatApply?: unknown; formNote?: unknown };
    expect(r3.row).toBeNull();
    expect(r3.repeatApply).toBeUndefined();
    expect(r3.formNote).toBeUndefined();
  });

  test("navigating between two postings on a shared ATS host clears tabJobContext and returns { row: null }", async () => {
    const POSTING_A = "https://jobs.lever.co/acme/111";
    const POSTING_B = "https://jobs.lever.co/otherco/222";
    const TRACKED_A = {
      ...TRACKED,
      url: POSTING_A,
      job: {
        ...TRACKED.job,
        key: "lv:acme:111",
        row: {
          v: 1,
          key: "lv:acme:111",
          title: "Staff Engineer",
          company: "Acme",
          status: "digested",
          status_label: "Digested",
          relevance: 91,
          priority: 88,
          fit: "strong_fit",
          fit_label: "Strong fit",
          similar: 2,
        },
      },
    };
    nativeReply = m => (m.op === "jobFind" && m.url === POSTING_A ? TRACKED_A : { found: false });

    const senderA = { tab: { id: 7, url: POSTING_A }, frameId: 0, url: POSTING_A, origin: "https://jobs.lever.co" };
    const rA = await ask({ type: "jobRow", url: POSTING_A }, senderA) as { row?: { key?: string; relevance?: number } | null; repeatApply?: { count: number }; formNote?: string };
    expect(rA.row?.key).toBe("lv:acme:111");
    expect(rA.row?.relevance).toBe(91);
    expect(rA.repeatApply?.count).toBe(2);
    expect(rA.formNote).toBe("Requires US citizenship.");
    expect(sessionData["vani.tabJobContext"]).toBeDefined();

    // SPA navigation (url change without loading) clears tabJobContext for tab 7.
    for (const cb of updatedCbs) cb(7, { url: POSTING_B });
    await new Promise(r => setTimeout(r, 10));
    expect((sessionData["vani.tabJobContext"] as Record<string, unknown>)["7"]).toBeUndefined();

    const senderB = { tab: { id: 7, url: POSTING_B }, frameId: 0, url: POSTING_B, origin: "https://jobs.lever.co" };
    const rB = await ask({ type: "jobRow", url: POSTING_B }, senderB) as { row: unknown; repeatApply?: unknown; formNote?: unknown };
    expect(rB.row).toBeNull();
    expect(rB.repeatApply).toBeUndefined();
    expect(rB.formNote).toBeUndefined();

    // Full-page navigation (status: "loading") also clears tabJobContext.
    await ask({ type: "jobRow", url: POSTING_A }, senderA);
    expect((sessionData["vani.tabJobContext"] as Record<string, unknown>)["7"]).toBeDefined();
    for (const cb of updatedCbs) cb(7, { status: "loading" });
    await new Promise(r => setTimeout(r, 10));
    expect((sessionData["vani.tabJobContext"] as Record<string, unknown>)["7"]).toBeUndefined();
  });

  test("cross-origin ATS iframe reuses cached parent posting via tabPostingKey when native lookup misses", async () => {
    nativeReply = m => (m.op === "jobFind" && m.url === PARENT ? TRACKED : { found: false });
    const topSender = { tab: { id: 7, url: PARENT }, frameId: 0, url: PARENT, origin: "https://careers.acme.com" };
    const r1 = await ask({ type: "jobRow", url: PARENT }, topSender) as { repeatApply?: { count: number } };
    expect(r1.repeatApply?.count).toBe(2);

    // Expire rawFindCache (60s) while tabJobContext (5m TTL) is still live, and make native lookups miss.
    clock += 61_000;
    nativeReply = () => ({ found: false });
    const iframe2 = "https://embed.ats.example/form/step-2";
    const iframeSender = { tab: { id: 7, url: PARENT }, frameId: 5, url: iframe2, origin: "https://embed.ats.example" };
    const r2 = await ask({ type: "jobRow", url: iframe2 }, iframeSender) as { repeatApply?: { count: number }; formNote?: string };
    expect(r2.repeatApply?.count).toBe(2);
    expect(r2.formNote).toBe("Requires US citizenship.");
  });

  test("failed chrome.storage.session.set sets tabJobUnsaved and prevents stale get from resurrecting cleared entries", async () => {
    nativeReply = m => (m.op === "jobFind" && m.url === PARENT ? TRACKED : { found: false });
    const topSender = { tab: { id: 7, url: PARENT }, frameId: 0, url: PARENT, origin: "https://careers.acme.com" };
    const r1 = await ask({ type: "jobRow", url: PARENT }, topSender) as { repeatApply?: { count: number } };
    expect(r1.repeatApply?.count).toBe(2);
    expect((sessionData["vani.tabJobContext"] as Record<string, unknown>)["7"]).toBeDefined();

    // Session storage writes fail while reads still return the stale entry.
    sessionSetError = new Error("quota exceeded");
    await clearTabJobContext(7);
    // Stale entry is still in sessionData because set failed.
    expect((sessionData["vani.tabJobContext"] as Record<string, unknown>)["7"]).toBeDefined();

    // Expire rawFindCache (60s) so resolveTabJobRow must consult readTabJobContext; stale sessionData must NOT resurrect tab 7.
    clock += 61_000;
    nativeReply = () => ({ found: false });
    const iframeSender = { tab: { id: 7, url: PARENT }, frameId: 4, url: IFRAME, origin: "https://embed.ats.example" };
    const r2 = await ask({ type: "jobRow", url: IFRAME }, iframeSender) as { row: unknown; repeatApply?: unknown; formNote?: unknown };
    expect(r2.row).toBeNull();
    expect(r2.repeatApply).toBeUndefined();
    expect(r2.formNote).toBeUndefined();

    // Once session storage writes recover, a later write clears tabJobUnsaved and persists to sessionData.
    sessionSetError = null;
    const PARENT_8 = "https://careers.acme.com/jobs/88";
    nativeReply = m => (m.op === "jobFind" && m.url === PARENT_8 ? { ...TRACKED, url: PARENT_8 } : { found: false });
    const r3 = await ask({ type: "jobRow", url: PARENT_8 }, { tab: { id: 8, url: PARENT_8 }, frameId: 0, url: PARENT_8, origin: "https://careers.acme.com" }) as { repeatApply?: { count: number } };
    expect(r3.repeatApply?.count).toBe(2);
    expect((sessionData["vani.tabJobContext"] as Record<string, unknown>)["7"]).toBeUndefined();
    expect((sessionData["vani.tabJobContext"] as Record<string, unknown>)["8"]).toBeDefined();
  });

  test("fallback probes registered frame URLs and caps probes per tab", async () => {
    const TAB_URL = "https://portal.example/start";
    const FRAME_HIT = "https://embed.ats.example/job/77";
    // Register 6 frames (more than the probe cap of 4)
    for (let i = 1; i <= 6; i++) {
      const url = i === 3 ? FRAME_HIT : `https://embed.ats.example/frame/${i}`;
      await ask({ type: "frameReady" }, { tab: { id: 8, url: TAB_URL }, frameId: i, url, origin: "https://embed.ats.example" });
    }
    nativeReply = m => (m.op === "jobFind" && m.url === FRAME_HIT ? { ...TRACKED, url: FRAME_HIT } : { found: false });
    const topSender = { tab: { id: 8, url: TAB_URL }, frameId: 0, url: TAB_URL, origin: "https://portal.example" };
    const r = await ask({ type: "jobRow", url: TAB_URL }, topSender) as { repeatApply?: { count: number } };
    expect(r.repeatApply?.count).toBe(2);

    // When nothing matches, total fallback probes are capped at 4 (+ 1 primary = 5 max).
    nativeSent = [];
    clearFindCache();
    nativeReply = () => ({ found: false });
    await ask({ type: "jobRow", url: TAB_URL }, topSender);
    expect(jobFinds().length).toBeLessThanOrEqual(5);
  });

  test("spoofed cross-origin url on jobRow is refused and makes no native lookup", async () => {
    const sender = { tab: { id: 7, url: PARENT }, frameId: 0, url: PARENT, origin: "https://careers.acme.com" };
    const r = await ask({ type: "jobRow", url: "https://evil.example/jobs/1" }, sender) as { code?: string };
    expect(r.code).toBe("bad_request");
    expect(jobFinds().length).toBe(0);
  });
});

describe("redirect-aware submit tracking", () => {
  const APPLY_URL = "https://careers.acme.com/jobs/42/apply";
  const CONFIRM_URL = "https://careers.acme.com/confirmation";
  const TRACKED = {
    found: true,
    url: APPLY_URL,
    matches: 1,
    job: { key: "gh:acme:42", company: "Acme", title: "Staff Engineer", status: "digested", matchedOn: "url", row: null },
  };

  test("full-page HTTP POST redirect resolves { sent: true }, clears lock, and prompts Mark Applied passively", async () => {
    tabsById = [{ id: 7, url: CONFIRM_URL }];
    nativeReply = m => (m.op === "jobFind" && m.url === APPLY_URL ? TRACKED : { found: false });
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, frameSender);

    // Frame calls submitBegin, then unloads with PORT_CLOSED; after redirect, frame 0 confirms.
    tabReply = (_tabId, msg) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") {
        // Simulate content script calling submitBegin right before click, then dying on redirect.
        return ask({ type: "submitBegin", url: APPLY_URL }, frameSender).then(() => {
          throw new Error("The message port closed before a response was received.");
        });
      }
      if (m.type === "checkConfirm") return { confirmed: true };
      if (m.type === "appliedShow") return { shown: true };
      return undefined;
    };

    const submitPromise = ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    // Let submitPage dispatch and frame unload
    await new Promise(r => setTimeout(r, 20));
    // Simulate browser navigating to /confirmation and finishing load
    for (const cb of updatedCbs) cb(7, { status: "loading", url: CONFIRM_URL });
    for (const cb of updatedCbs) cb(7, { status: "complete" });

    const res = await submitPromise;
    expect(res).toEqual({ sent: true });
    // Passive Mark Applied prompt was requested via appliedShow, and jobMark was never called automatically.
    expect(tabSent.some(s => (s.msg as { type?: string }).type === "appliedShow")).toBe(true);
    expect(jobMarks().length).toBe(0);
    // Pending offer is available for applied.resume()
    const pending = await ask({ type: "appliedPending", tabId: 7 }, {}) as { offer?: { key: string } | null };
    expect(pending.offer?.key).toBe("gh:acme:42");
  });

  test("unconfirmed submit blocks duplicate clicks until cleared by edit, navigation, or TTL expiry", async () => {
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, frameSender);
    await ask({ type: "submitBegin", url: APPLY_URL }, frameSender);
    await ask({ type: "submitUnconfirmed" }, frameSender);

    // Duplicate click from popup is blocked without asking any frame.
    tabSent = [];
    const dup = await ask({ type: "submitPage", armed: true, tabId: 7 }, {}) as { sent: boolean; code?: string };
    expect(dup.sent).toBe(false);
    expect(dup.code).toBe("unconfirmed");
    expect(tabSent.length).toBe(0);

    // Clearing via submitClear (applicant edited a field) unlocks.
    await ask({ type: "submitClear" }, frameSender);
    const beganAgain = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok: boolean };
    expect(beganAgain.ok).toBe(true);

    // Mark unconfirmed again, then navigate to a different posting -> clears lock.
    await ask({ type: "submitUnconfirmed" }, frameSender);
    for (const cb of updatedCbs) cb(7, { url: "https://careers.acme.com/jobs/99/apply" });
    await new Promise(r => setTimeout(r, 10));
    const afterNav = await ask({ type: "submitBegin", url: "https://careers.acme.com/jobs/99/apply" }, { ...frameSender, url: "https://careers.acme.com/jobs/99/apply" }) as { ok: boolean };
    expect(afterNav.ok).toBe(true);

    // Auto-expiry after SUBMIT_PENDING_TTL_MS unlocks even without clear/navigation.
    clock += SUBMIT_PENDING_TTL_MS + 1;
    const afterExpiry = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok: boolean };
    expect(afterExpiry.ok).toBe(true);
  });
});
