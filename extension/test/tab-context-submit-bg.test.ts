// Background-coordinated tab job context (iframe fallback, multi-step /apply session cache, probe cap)
// and redirect-aware submit tracking (in-page confirmation, full-page POST redirect, unconfirmed lock,
// passive Mark Applied resumption without auto-marking, and TTL auto-expiry across worker restarts).
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { SUBMIT_PENDING_TTL_MS, SUBMIT_REDIRECT_WAIT_MS } from "../src/submit";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
type UpdatedCb = (tabId: number, info: { status?: string; url?: string }) => void;
type RemovedCb = (tabId: number) => void;

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser, now: Date.now };

let listener: Listener | undefined;
let clearFindCache: () => void = () => undefined;
let clearSubmit: (tabId: number) => Promise<void> = async () => undefined;
let sessionData: Record<string, unknown> = {};
let nativeSent: Array<Record<string, unknown>> = [];
let nativeReply: (m: Record<string, unknown>) => unknown = () => ({ found: false });
let tabSent: Array<{ tabId: number; msg: unknown; frameId: number | undefined }> = [];
let injectCalls = 0;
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
        set: async (items: Record<string, unknown>) => { sessionData = { ...sessionData, ...items }; },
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
    scripting: {
      executeScript: async (d: { files?: string[] }) => {
        if (d.files) injectCalls++;
        return [];
      },
    },
    commands: { onCommand: on },
  };
  const bg = await import("../src/background.ts?tab-context-submit-bg");
  clearFindCache = bg.findCache.clear;
  clearSubmit = (tabId: number) => bg.submitTracker.clear(tabId);
});

afterAll(() => { g.chrome = saved.chrome; g.browser = saved.browser; Date.now = saved.now; });

beforeEach(async () => {
  sessionData = {};
  nativeSent = [];
  tabSent = [];
  injectCalls = 0;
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

  test("multi-step /apply navigation omitting posting ID retains cached tab job context, but another origin does not", async () => {
    nativeReply = m => (m.op === "jobFind" && m.url === PARENT ? TRACKED : { found: false });
    const step1 = { tab: { id: 7, url: PARENT }, frameId: 0, url: PARENT, origin: "https://careers.acme.com" };
    const r1 = await ask({ type: "jobRow", url: PARENT }, step1) as { repeatApply?: { count: number }; formNote?: string };
    expect(r1.repeatApply?.count).toBe(2);

    // Step 2 omits the posting ID from the URL on the same origin.
    const STEP2 = "https://careers.acme.com/apply/questions";
    const step2 = { tab: { id: 7, url: STEP2 }, frameId: 0, url: STEP2, origin: "https://careers.acme.com" };
    const r2 = await ask({ type: "jobRow", url: STEP2 }, step2) as { repeatApply?: { count: number }; formNote?: string };
    expect(r2.repeatApply?.count).toBe(2);
    expect(r2.formNote).toBe("Requires US citizenship.");

    // Navigating to an unrelated origin must not leak Acme's repeat-apply warning.
    const OTHER = "https://other.example/apply";
    const otherSender = { tab: { id: 7, url: OTHER }, frameId: 0, url: OTHER, origin: "https://other.example" };
    const r3 = await ask({ type: "jobRow", url: OTHER }, otherSender) as { repeatApply?: unknown; formNote?: unknown };
    expect(r3.repeatApply).toBeUndefined();
    expect(r3.formNote).toBeUndefined();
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
    const b1 = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok: boolean; attemptId: string };
    expect(b1.ok).toBe(true);
    expect(typeof b1.attemptId).toBe("string");
    expect(await ask({ type: "submitUnconfirmed", attemptId: b1.attemptId }, frameSender)).toEqual({ ok: true });

    // Duplicate click from popup is blocked without asking any frame.
    tabSent = [];
    const dup = await ask({ type: "submitPage", armed: true, tabId: 7 }, {}) as { sent: boolean; code?: string };
    expect(dup.sent).toBe(false);
    expect(dup.code).toBe("unconfirmed");
    expect(tabSent.length).toBe(0);

    // Clearing via submitClear (applicant edited a field) unlocks.
    await ask({ type: "submitClear" }, frameSender);
    const beganAgain = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok: boolean; attemptId: string };
    expect(beganAgain.ok).toBe(true);

    // Mark unconfirmed again, then navigate to a different posting -> clears lock.
    expect(await ask({ type: "submitUnconfirmed", attemptId: beganAgain.attemptId }, frameSender)).toEqual({ ok: true });
    for (const cb of updatedCbs) cb(7, { url: "https://careers.acme.com/jobs/99/apply" });
    await new Promise(r => setTimeout(r, 10));
    const afterNav = await ask({ type: "submitBegin", url: "https://careers.acme.com/jobs/99/apply" }, { ...frameSender, url: "https://careers.acme.com/jobs/99/apply" }) as { ok: boolean };
    expect(afterNav.ok).toBe(true);

    // Auto-expiry after SUBMIT_PENDING_TTL_MS unlocks even without clear/navigation.
    clock += SUBMIT_PENDING_TTL_MS + 1;
    const afterExpiry = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok: boolean };
    expect(afterExpiry.ok).toBe(true);
  });

  test("stale or missing attemptId is rejected without mutating active submit state", async () => {
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    const b1 = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok: boolean; attemptId: string };
    expect(b1.ok).toBe(true);

    // Missing attemptId is refused at message validation.
    expect(await ask({ type: "submitConfirm" }, frameSender)).toEqual({ error: "malformed submitConfirm message" });
    expect(await ask({ type: "submitUnconfirmed" }, frameSender)).toEqual({ error: "malformed submitUnconfirmed message" });
    expect(await ask({ type: "submitCancel" }, frameSender)).toEqual({ error: "malformed submitCancel message" });

    // Mismatched attemptId is ignored without mutating the active pending attempt.
    expect(await ask({ type: "submitConfirm", attemptId: "stale-id" }, frameSender)).toEqual({ ok: false });
    expect(await ask({ type: "submitUnconfirmed", attemptId: "stale-id" }, frameSender)).toEqual({ ok: false });
    expect(await ask({ type: "submitCancel", attemptId: "stale-id" }, frameSender)).toEqual({ ok: false });

    // Matching cancel releases the pending lock cleanly.
    expect(await ask({ type: "submitCancel", attemptId: b1.attemptId }, frameSender)).toEqual({ ok: true });
    const b2 = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok: boolean };
    expect(b2.ok).toBe(true);
  });

  test("slow notifyAppliedAfterConfirm does not delay submitConfirm and late toFrames failure still returns { sent: true } from confirmed grace window", async () => {
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, frameSender);

    // Simulate a very slow native jobFind (holds callback until released).
    let releaseNative: (() => void) | undefined;
    const origSendNative = (g.chrome as { runtime: { sendNativeMessage: unknown } }).runtime.sendNativeMessage;
    (g.chrome as { runtime: { sendNativeMessage: (app: string, m: Record<string, unknown>, cb: (r: unknown) => void) => void } }).runtime.sendNativeMessage = (_app, m, cb) => {
      nativeSent.push(m);
      if (m.op === "jobFind") {
        releaseNative = () => cb(JSON.parse(JSON.stringify(TRACKED)));
        return;
      }
      cb({ found: false });
    };

    try {
      // Frame begins, confirms via submitConfirm, and then its channel closes/fails before replying to submitPage.
      tabReply = (_tabId, msg) => {
        const m = msg as { type?: string };
        if (m.type === "submitPage") {
          return (async () => {
            const b = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok: boolean; attemptId: string };
            const t0 = Date.now();
            const c = await ask({ type: "submitConfirm", attemptId: b.attemptId, url: APPLY_URL }, frameSender);
            expect(c).toEqual({ ok: true });
            // submitConfirm must reply immediately without waiting for slow native jobFind.
            expect(Date.now() - t0).toBeLessThan(200);
            throw new Error("The message port closed before a response was received.");
          })();
        }
        if (m.type === "appliedShow") return { shown: true };
        return undefined;
      };

      const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
      expect(res).toEqual({ sent: true });
    } finally {
      releaseNative?.();
      (g.chrome as { runtime: { sendNativeMessage: unknown } }).runtime.sendNativeMessage = origSendNative;
    }
  });

  test("pre-redirect complete event does not satisfy redirect waiter until a post-attempt loading -> complete transition occurs", async () => {
    tabsById = [{ id: 7, url: CONFIRM_URL }];
    nativeReply = m => (m.op === "jobFind" && m.url === APPLY_URL ? TRACKED : { found: false });
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, frameSender);

    let checkConfirmCalls = 0;
    tabReply = (_tabId, msg) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") {
        return ask({ type: "submitBegin", url: APPLY_URL }, frameSender).then(() => {
          // A stray pre-redirect `complete` event fires before any post-attempt `loading` event.
          for (const cb of updatedCbs) cb(7, { status: "complete" });
          throw new Error("The message port closed before a response was received.");
        });
      }
      if (m.type === "checkConfirm") {
        checkConfirmCalls++;
        return { confirmed: true };
      }
      if (m.type === "appliedShow") return { shown: true };
      return undefined;
    };

    const submitPromise = ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    await new Promise(r => setTimeout(r, 30));
    // The stray pre-redirect `complete` must NOT have triggered checkConfirm yet.
    expect(checkConfirmCalls).toBe(0);

    // Now the actual post-attempt redirect fires loading -> complete.
    for (const cb of updatedCbs) cb(7, { status: "loading", url: CONFIRM_URL });
    for (const cb of updatedCbs) cb(7, { status: "complete" });

    const res = await submitPromise;
    expect(res).toEqual({ sent: true });
    expect(checkConfirmCalls).toBe(1);
  });

  test("cross-origin ATS iframe reload wakes pendingSubmitWaiters via frameReady, prioritizes submitting frame, and confirms", async () => {
    const HOST_URL = "https://careers.acme.com/jobs/42";
    const ATS_IFRAME = "https://boards.greenhouse.io/acme/jobs/42";
    const ATS_CONFIRM = "https://boards.greenhouse.io/acme/jobs/42/confirmation";
    tabsById = [{ id: 7, url: HOST_URL }];
    nativeReply = m => (m.op === "jobFind" && (m.url === ATS_IFRAME || m.url === HOST_URL) ? TRACKED : { found: false });

    const topSender = { tab: { id: 7, url: HOST_URL }, frameId: 0, url: HOST_URL, origin: "https://careers.acme.com" };
    const iframeSender = { tab: { id: 7, url: HOST_URL }, frameId: 4, url: ATS_IFRAME, origin: "https://boards.greenhouse.io" };
    await ask({ type: "frameReady" }, topSender);
    await ask({ type: "frameReady" }, iframeSender);

    const checkedFrames: number[] = [];
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") {
        if (frameId === 0) return { sent: false, code: "controls", detail: "Expected one submit control, found none." };
        return ask({ type: "submitBegin", url: ATS_IFRAME }, iframeSender).then(() => {
          throw new Error("The message port closed before a response was received.");
        });
      }
      if (m.type === "checkConfirm") {
        checkedFrames.push(frameId);
        return { confirmed: frameId === 4 };
      }
      if (m.type === "appliedShow") return { shown: true };
      return undefined;
    };

    const submitPromise = ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    await new Promise(r => setTimeout(r, 20));

    // Static host page never fires tabs.onUpdated; only the cross-origin ATS iframe reloads and sends frameReady.
    await ask({ type: "frameReady" }, { ...iframeSender, url: ATS_CONFIRM });

    const res = await submitPromise;
    expect(res).toEqual({ sent: true });
    // Priority query hit frame 4 first and confirmed without needing to query frame 0.
    expect(checkedFrames).toEqual([4]);
    expect(tabSent.some(s => (s.msg as { type?: string }).type === "appliedShow")).toBe(true);
    expect(jobMarks().length).toBe(0);
  });

  test("frameReady confirms a pending iframe submit even when no waiter is active (popup closed / worker restarted)", async () => {
    const HOST_URL = "https://careers.acme.com/jobs/42";
    const ATS_IFRAME = "https://jobs.lever.co/acme/42";
    tabsById = [{ id: 7, url: HOST_URL }];
    nativeReply = m => (m.op === "jobFind" && m.url === ATS_IFRAME ? { ...TRACKED, url: ATS_IFRAME } : { found: false });

    const iframeSender = { tab: { id: 7, url: HOST_URL }, frameId: 5, url: ATS_IFRAME, origin: "https://jobs.lever.co" };
    await ask({ type: "submitBegin", url: ATS_IFRAME }, iframeSender);

    // Submitting frameId 5 is gone; reload creates a new frameId 6 that reports frameReady and confirms.
    const checkedFrames: number[] = [];
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "checkConfirm") {
        checkedFrames.push(frameId);
        if (frameId === 5) throw new Error("Could not establish connection. Receiving end does not exist.");
        return { confirmed: frameId === 6 };
      }
      if (m.type === "appliedShow") return { shown: true };
      return undefined;
    };

    await ask({ type: "frameReady" }, { ...iframeSender, frameId: 6, url: `${ATS_IFRAME}/thanks` });
    await new Promise(r => setTimeout(r, 30));

    expect(checkedFrames[0]).toBe(5);
    expect(checkedFrames).toContain(6);
    expect(tabSent.some(s => (s.msg as { type?: string }).type === "appliedShow")).toBe(true);
    expect(jobMarks().length).toBe(0);
    // Lock was cleared on confirmation (grace-window confirmed record does not block a new submitBegin).
    const nextBegin = await ask({ type: "submitBegin", url: ATS_IFRAME }, iframeSender) as { ok: boolean };
    expect(nextBegin.ok).toBe(true);
  });

  test("slow redirect exceeding waitUntil reads live pending record, marks unconfirmed, and blocks duplicate clicks", async () => {
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, frameSender);

    tabReply = (_tabId, msg) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") {
        return ask({ type: "submitBegin", url: APPLY_URL }, frameSender).then(() => {
          // Advance virtual clock near waitUntil so the wait window elapses quickly while still < expires.
          clock += SUBMIT_REDIRECT_WAIT_MS - 25;
          throw new Error("The message port closed before a response was received.");
        });
      }
      if (m.type === "checkConfirm") return { confirmed: false };
      return undefined;
    };

    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {}) as { sent: boolean; code?: string };
    expect(res.sent).toBe(false);
    expect(res.code).toBe("unconfirmed");

    // Duplicate click is now blocked by the unconfirmed lock with a fresh TTL.
    tabSent = [];
    const dup = await ask({ type: "submitPage", armed: true, tabId: 7 }, {}) as { sent: boolean; code?: string };
    expect(dup.sent).toBe(false);
    expect(dup.code).toBe("unconfirmed");
    expect(tabSent.length).toBe(0);
  });

  test("Chrome 102+ message channel closed during submitPage does not re-inject content.js or resend submitPage", async () => {
    const ch102 = "A listener indicated an asynchronous response by returning true, but the message channel closed before a response was received";
    tabsById = [{ id: 7, url: CONFIRM_URL }];
    nativeReply = m => (m.op === "jobFind" && m.url === APPLY_URL ? TRACKED : { found: false });
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, frameSender);

    tabReply = (_tabId, msg) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") {
        return ask({ type: "submitBegin", url: APPLY_URL }, frameSender).then(() => {
          throw new Error(ch102);
        });
      }
      if (m.type === "checkConfirm") return { confirmed: true };
      if (m.type === "appliedShow") return { shown: true };
      return undefined;
    };

    const submitPromise = ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    await new Promise(r => setTimeout(r, 20));
    for (const cb of updatedCbs) cb(7, { status: "loading", url: CONFIRM_URL });
    for (const cb of updatedCbs) cb(7, { status: "complete" });

    const res = await submitPromise;
    expect(res).toEqual({ sent: true });
    expect(injectCalls).toBe(0);
    expect(tabSent.filter(s => (s.msg as { type?: string }).type === "submitPage").length).toBe(1);
  });

  test("attachResume returns a transport failure result instead of page-closed error on Chrome 102+ message channel closed", async () => {
    const ch102 = "A listener indicated an asynchronous response by returning true, but the message channel closed before a response was received";
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 4, url: APPLY_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, frameSender);
    tabReply = (_tabId, msg) => {
      if ((msg as { type?: string }).type === "attachResume") throw new Error(ch102);
      return undefined;
    };

    const res = await ask(
      { type: "attachResume", name: "Resume_Synthetic.pdf", pdf: Buffer.from("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n").toString("base64"), pickedAt: "" },
      frameSender,
    ) as { outcomes?: unknown[]; transportFailed?: number[]; failed?: Array<{ frameId: number; error: string }>; error?: string };

    expect(res.error).toBeUndefined();
    expect(res.outcomes).toEqual([]);
    expect(res.transportFailed).toEqual([4]);
    expect(res.failed).toEqual([{ frameId: 4, error: ch102 }]);
    expect(injectCalls).toBe(0);
  });
});
