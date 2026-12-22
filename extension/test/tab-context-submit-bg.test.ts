// Background-coordinated tab job context (iframe fallback, multi-step /apply session cache, probe cap)
// and redirect-aware submit tracking (in-page confirmation, full-page POST redirect, unconfirmed lock,
// passive Mark Applied resumption without auto-marking, and TTL auto-expiry across worker restarts).
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { validateFillReport } from "../src/fillreportwire";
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
let nativeDelayMs = 0;
/** Delayed native replies still queued; cleared so none fires after this file restores globalThis.chrome. */
const nativeTimers = new Set<ReturnType<typeof setTimeout>>();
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
        const respond = () => {
          (g.chrome as { runtime: { lastError?: unknown } }).runtime.lastError = undefined;
          cb(JSON.parse(JSON.stringify(nativeReply(m))));
        };
        if (nativeDelayMs > 0) {
          const t = setTimeout(() => { nativeTimers.delete(t); respond(); }, nativeDelayMs);
          nativeTimers.add(t);
          (t as { unref?: () => void }).unref?.();
        } else respond();
      },
      connectNative() { throw new Error("no host"); },
      getURL: (p: string) => EXT + p,
      // Real chrome always has it; sendFillReport stamps the extension version on every report's meta.
      getManifest: () => ({ version: "9.8.7" }),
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
        const r = await tabReply(tabId, msg, opts?.frameId ?? 0);
        if (r === undefined && (msg as { type?: string } | null)?.type === "scan") {
          return {
            fields: 0,
            matched: 0,
            host: "careers.acme.com",
            disabled: false,
            audit: { totalFields: 0, missedCount: 0, missed: [], fileMissing: false, isReadyToSubmit: true },
          };
        }
        return r;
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

afterAll(() => { for (const t of nativeTimers) clearTimeout(t); nativeTimers.clear(); g.chrome = saved.chrome; g.browser = saved.browser; Date.now = saved.now; });

beforeEach(async () => {
  for (const t of nativeTimers) clearTimeout(t);
  nativeTimers.clear();
  sessionData = {};
  nativeSent = [];
  tabSent = [];
  injectCalls = 0;
  tabsById = [];
  activeTabs = [];
  nativeReply = () => ({ found: false });
  nativeDelayMs = 0;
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

  test("navigating from a tracked posting to an unrelated same-origin posting clears tabJobContext and returns { row: null }", async () => {
    const GH_ACME = "https://boards.greenhouse.io/acme/jobs/101";
    const GH_OTHER = "https://boards.greenhouse.io/otherco/jobs/202";
    const GH_TRACKED = { ...TRACKED, url: GH_ACME };
    nativeReply = m => (m.op === "jobFind" && m.url === GH_ACME ? GH_TRACKED : { found: false });

    const sender1 = { tab: { id: 7, url: GH_ACME }, frameId: 0, url: GH_ACME, origin: "https://boards.greenhouse.io" };
    const r1 = await ask({ type: "jobRow", url: GH_ACME }, sender1) as { repeatApply?: { count: number }; formNote?: string };
    expect(r1.repeatApply?.count).toBe(2);
    expect(r1.formNote).toBe("Requires US citizenship.");

    // Simulate top-level tab navigation to another company on the same ATS host.
    for (const cb of updatedCbs) cb(7, { url: GH_OTHER });
    await new Promise(r => setTimeout(r, 10));

    const sender2 = { tab: { id: 7, url: GH_OTHER }, frameId: 0, url: GH_OTHER, origin: "https://boards.greenhouse.io" };
    const r2 = await ask({ type: "jobRow", url: GH_OTHER }, sender2) as { row: unknown; repeatApply?: unknown; formNote?: unknown };
    expect(r2.row).toBeNull();
    expect(r2.repeatApply).toBeUndefined();
    expect(r2.formNote).toBeUndefined();
    expect((sessionData["vani.tabJobContext"] as Record<string, unknown> | undefined)?.["7"]).toBeUndefined();
  });

  test("a failing chrome.storage.session.set during tabJobContext clear never resurrects cleared entries", async () => {
    const GH_ACME = "https://boards.greenhouse.io/acme/jobs/101";
    const GH_APPLY = "https://boards.greenhouse.io/acme/apply/questions";
    const GH_OTHER = "https://boards.greenhouse.io/otherco/jobs/202";
    const GH_TRACKED = { ...TRACKED, url: GH_ACME };
    nativeReply = m => (m.op === "jobFind" && m.url === GH_ACME ? GH_TRACKED : { found: false });

    const sender1 = { tab: { id: 7, url: GH_ACME }, frameId: 0, url: GH_ACME, origin: "https://boards.greenhouse.io" };
    await ask({ type: "jobRow", url: GH_ACME }, sender1);
    expect((sessionData["vani.tabJobContext"] as Record<string, unknown>)["7"]).toBeDefined();

    // Fail session.set while tabs.onUpdated invalidates tab 7; sessionData still holds the stale entry.
    const sessionApi = (g.chrome as { storage: { session: { set: (items: Record<string, unknown>) => Promise<void> } } }).storage.session;
    const origSet = sessionApi.set;
    sessionApi.set = async () => { throw new Error("quota"); };
    try {
      for (const cb of updatedCbs) cb(7, { url: GH_OTHER });
      await new Promise(r => setTimeout(r, 10));
      // Even if a same-board /apply page asks now, the stale sessionData entry must NOT be resurrected.
      const applySender = { tab: { id: 7, url: GH_APPLY }, frameId: 0, url: GH_APPLY, origin: "https://boards.greenhouse.io" };
      const r = await ask({ type: "jobRow", url: GH_APPLY }, applySender) as { row: unknown; repeatApply?: unknown };
      expect(r.row).toBeNull();
      expect(r.repeatApply).toBeUndefined();
    } finally {
      sessionApi.set = origSet;
    }
  });

  test("jobKey resolves via ctx.tabURL for a cross-origin ATS iframe (unscored tracked job) and caches tabJobContext", async () => {
    nativeReply = m => (m.op === "jobFind" && m.url === PARENT ? TRACKED : { found: false });
    const iframeSender = { tab: { id: 7, url: PARENT }, frameId: 4, url: IFRAME, origin: "https://embed.ats.example" };
    const r = await ask({ type: "jobKey", url: IFRAME }, iframeSender);
    expect(r).toEqual({ key: "gh:acme:42" });
    expect(jobFinds().map(m => m.url)).toEqual([IFRAME, PARENT]);

    // Subsequent jobRow on the same tab/iframe reuses cached jobFind reply with zero extra native lookups.
    const row = await ask({ type: "jobRow", url: IFRAME }, iframeSender) as { repeatApply?: { count: number }; formNote?: string };
    expect(row.repeatApply?.count).toBe(2);
    expect(row.formNote).toBe("Requires US citizenship.");
    expect(jobFinds().length).toBe(2);
  });

  test("jobKey resolves via cross-origin frameRegistry and multi-step /apply tabJobContext for both scored and unscored jobs", async () => {
    const TAB_URL = "https://portal.example/start";
    const FRAME_HIT = "https://embed.ats.example/job/77";
    const SCORED_TRACKED = {
      ...TRACKED,
      url: FRAME_HIT,
      job: {
        ...TRACKED.job,
        key: "ashby:acme:77",
        row: {
          v: 1,
          key: "ashby:acme:77",
          title: "Staff Engineer",
          company: "Acme",
          status: "digested",
          status_label: "Digested",
          relevance: 92,
          priority: 88,
          similar: 0,
        },
      },
    };
    await ask({ type: "frameReady" }, { tab: { id: 8, url: TAB_URL }, frameId: 2, url: FRAME_HIT, origin: "https://embed.ats.example" });
    nativeReply = m => (m.op === "jobFind" && m.url === FRAME_HIT ? SCORED_TRACKED : { found: false });

    const topSender = { tab: { id: 8, url: TAB_URL }, frameId: 0, url: TAB_URL, origin: "https://portal.example" };
    expect(await ask({ type: "jobKey", url: TAB_URL }, topSender)).toEqual({ key: "ashby:acme:77" });

    // Multi-step /apply continuation on an unscored tracked posting uses tabJobContext for jobKey.
    nativeReply = m => (m.op === "jobFind" && m.url === PARENT ? TRACKED : { found: false });
    const step1 = { tab: { id: 7, url: PARENT }, frameId: 0, url: PARENT, origin: "https://careers.acme.com" };
    expect(await ask({ type: "jobKey", url: PARENT }, step1)).toEqual({ key: "gh:acme:42" });

    const STEP2 = "https://careers.acme.com/apply/questions";
    const step2 = { tab: { id: 7, url: STEP2 }, frameId: 0, url: STEP2, origin: "https://careers.acme.com" };
    expect(await ask({ type: "jobKey", url: STEP2 }, step2)).toEqual({ key: "gh:acme:42" });

    // Navigating to an unrelated origin must not leak the tracked posting key.
    const OTHER = "https://other.example/apply";
    const otherSender = { tab: { id: 7, url: OTHER }, frameId: 0, url: OTHER, origin: "https://other.example" };
    expect(await ask({ type: "jobKey", url: OTHER }, otherSender)).toEqual({ key: null });
  });

  test("jobKey refuses spoofed cross-origin url and never guesses when primaryUrl is ambiguous", async () => {
    const sender = { tab: { id: 7, url: PARENT }, frameId: 0, url: PARENT, origin: "https://careers.acme.com" };
    const spoofed = await ask({ type: "jobKey", url: "https://evil.example/jobs/1" }, sender) as { code?: string };
    expect(spoofed.code).toBe("bad_request");
    expect(jobFinds().length).toBe(0);

    // Seed tabJobContext on tab 7, then return ambiguous for an embedded frame URL: must not fall back.
    nativeReply = m => (m.op === "jobFind" && m.url === PARENT ? TRACKED : { found: false, matches: 2, ambiguous: true });
    expect(await ask({ type: "jobKey", url: PARENT }, sender)).toEqual({ key: "gh:acme:42" });
    const iframeSender = { tab: { id: 7, url: PARENT }, frameId: 4, url: IFRAME, origin: "https://embed.ats.example" };
    expect(await ask({ type: "jobKey", url: IFRAME }, iframeSender)).toEqual({ key: null, ambiguous: true });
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

  test("a post-redirect confirmation whose record expired during the check still reports sent, not an error", async () => {
    tabsById = [{ id: 7, url: CONFIRM_URL }];
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, frameSender);
    tabReply = (_tabId, msg) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") {
        return ask({ type: "submitBegin", url: APPLY_URL }, frameSender).then(() => {
          throw new Error("The message port closed before a response was received.");
        });
      }
      if (m.type === "checkConfirm") {
        clock += SUBMIT_PENDING_TTL_MS + 1; // the record expires while the landed page is read
        return { confirmed: true };
      }
      return undefined;
    };
    const submitPromise = ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    await new Promise(r => setTimeout(r, 20));
    for (const cb of updatedCbs) cb(7, { status: "loading", url: CONFIRM_URL });
    for (const cb of updatedCbs) cb(7, { status: "complete" });
    expect(await submitPromise).toEqual({ sent: true });
  });

  test("a post-redirect confirmation for an expired attempt leaves a newer attempt pending", async () => {
    tabsById = [{ id: 7, url: CONFIRM_URL }];
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, frameSender);
    let second: { ok?: boolean; attemptId?: string } | undefined;
    tabReply = async (_tabId, msg) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") {
        return ask({ type: "submitBegin", url: APPLY_URL }, frameSender).then(() => {
          throw new Error("The message port closed before a response was received.");
        });
      }
      if (m.type === "checkConfirm") {
        clock += SUBMIT_PENDING_TTL_MS + 1;
        second = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok?: boolean; attemptId?: string };
        return { confirmed: true };
      }
      return undefined;
    };
    const submitPromise = ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    await new Promise(r => setTimeout(r, 20));
    for (const cb of updatedCbs) cb(7, { status: "loading", url: CONFIRM_URL });
    for (const cb of updatedCbs) cb(7, { status: "complete" });
    const res = await submitPromise as { sent: boolean };
    expect(res.sent).toBe(false);
    expect(second?.ok).toBe(true);
    const again = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok: boolean; code?: string };
    expect(again).toMatchObject({ ok: false, code: "pending" });
  });

  test("unconfirmed submit blocks duplicate clicks until cleared by edit, navigation, or TTL expiry", async () => {
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, frameSender);
    const b1 = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok: boolean; attemptId?: string };
    expect(b1.ok).toBe(true);
    await ask({ type: "submitUnconfirmed", attemptId: b1.attemptId }, frameSender);

    // Duplicate click from popup is blocked without asking any frame.
    tabSent = [];
    const dup = await ask({ type: "submitPage", armed: true, tabId: 7 }, {}) as { sent: boolean; code?: string };
    expect(dup.sent).toBe(false);
    expect(dup.code).toBe("unconfirmed");
    expect(tabSent.length).toBe(0);

    // Clearing via submitClear (applicant edited a field) unlocks.
    await ask({ type: "submitClear" }, frameSender);
    const beganAgain = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok: boolean; attemptId?: string };
    expect(beganAgain.ok).toBe(true);

    // Mark unconfirmed again, then navigate to a different posting -> clears lock.
    await ask({ type: "submitUnconfirmed", attemptId: beganAgain.attemptId }, frameSender);
    for (const cb of updatedCbs) cb(7, { url: "https://careers.acme.com/jobs/99/apply" });
    await new Promise(r => setTimeout(r, 10));
    const afterNav = await ask({ type: "submitBegin", url: "https://careers.acme.com/jobs/99/apply" }, { ...frameSender, url: "https://careers.acme.com/jobs/99/apply" }) as { ok: boolean };
    expect(afterNav.ok).toBe(true);

    // Auto-expiry after SUBMIT_PENDING_TTL_MS unlocks even without clear/navigation.
    clock += SUBMIT_PENDING_TTL_MS + 1;
    const afterExpiry = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok: boolean };
    expect(afterExpiry.ok).toBe(true);
  });

  test("post-redirect checkConfirm queries origin-pinned cross-origin ATS iframe (frameId: 4) first without fanning out to unrelated frames", async () => {
    const TOP_URL = "https://careers.acme.com/jobs/42";
    const ATS_ORIGIN = "https://embed.ats.example";
    const ATS_APPLY = `${ATS_ORIGIN}/form/42`;
    const ATS_THANKS = `${ATS_ORIGIN}/form/42/thanks`;
    tabsById = [{ id: 7, url: TOP_URL }];
    nativeReply = m => (m.op === "jobFind" && (m.url === TOP_URL || m.url === ATS_APPLY) ? { ...TRACKED, url: TOP_URL } : { found: false });

    const topSender = { tab: { id: 7, url: TOP_URL }, frameId: 0, url: TOP_URL, origin: "https://careers.acme.com" };
    const atsSender = { tab: { id: 7, url: TOP_URL }, frameId: 4, url: ATS_APPLY, origin: ATS_ORIGIN };
    const unrelatedSender = { tab: { id: 7, url: TOP_URL }, frameId: 9, url: "https://analytics.example/widget", origin: "https://analytics.example" };
    await ask({ type: "frameReady" }, topSender);
    await ask({ type: "frameReady" }, atsSender);
    await ask({ type: "frameReady" }, unrelatedSender);

    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") {
        if (frameId === 4) {
          return ask({ type: "submitBegin", url: ATS_APPLY }, atsSender).then(() => {
            throw new Error("The message port closed before a response was received.");
          });
        }
        return { sent: false, code: "controls", detail: "Expected one submit control, found none." };
      }
      if (m.type === "checkConfirm") {
        return { confirmed: frameId === 4 };
      }
      if (m.type === "appliedShow") return { shown: true };
      return undefined;
    };

    const submitPromise = ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    await new Promise(r => setTimeout(r, 20));
    // Simulate ATS iframe reload on same origin (frame 4 re-registers after load).
    for (const cb of updatedCbs) cb(7, { status: "loading", url: TOP_URL });
    await ask({ type: "frameReady" }, topSender);
    await ask({ type: "frameReady" }, { ...atsSender, url: ATS_THANKS });
    await ask({ type: "frameReady" }, unrelatedSender);
    for (const cb of updatedCbs) cb(7, { status: "complete" });

    const res = await submitPromise;
    expect(res).toEqual({ sent: true });
    // checkConfirm was sent ONLY to the origin-pinned ATS iframe (frameId: 4), not frame 0 or 9.
    const checkFrames = tabSent.filter(s => (s.msg as { type?: string }).type === "checkConfirm").map(s => s.frameId);
    expect(checkFrames).toEqual([4]);
    expect(tabSent.some(s => (s.msg as { type?: string }).type === "appliedShow")).toBe(true);
    expect(jobMarks().length).toBe(0);
  });

  test("post-redirect checkConfirm falls back to all registered frames when a submit redirects across origins", async () => {
    const TOP_URL = "https://careers.acme.com/jobs/42";
    const ATS_ORIGIN = "https://embed.ats.example";
    const ATS_APPLY = `${ATS_ORIGIN}/form/42`;
    const THANKS_URL = "https://careers.acme.com/thank-you";
    tabsById = [{ id: 7, url: THANKS_URL }];
    nativeReply = m => (m.op === "jobFind" && (m.url === TOP_URL || m.url === ATS_APPLY) ? { ...TRACKED, url: TOP_URL } : { found: false });

    const atsSender = { tab: { id: 7, url: TOP_URL }, frameId: 4, url: ATS_APPLY, origin: ATS_ORIGIN };
    await ask({ type: "frameReady" }, atsSender);

    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") {
        if (frameId === 4) {
          return ask({ type: "submitBegin", url: ATS_APPLY }, atsSender).then(() => {
            throw new Error("The message port closed before a response was received.");
          });
        }
        return { sent: false, code: "controls", detail: "Expected one submit control, found none." };
      }
      if (m.type === "checkConfirm") {
        return { confirmed: frameId === 0 };
      }
      if (m.type === "appliedShow") return { shown: true };
      return undefined;
    };

    const submitPromise = ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    await new Promise(r => setTimeout(r, 20));
    // Simulate cross-origin redirect to the company's own thank-you page in frame 0 (no ATS origin frames remain).
    for (const cb of updatedCbs) cb(7, { status: "loading", url: THANKS_URL });
    await ask({ type: "frameReady" }, { tab: { id: 7, url: THANKS_URL }, frameId: 0, url: THANKS_URL, origin: "https://careers.acme.com" });
    for (const cb of updatedCbs) cb(7, { status: "complete" });

    const res = await submitPromise;
    expect(res).toEqual({ sent: true });
    // Fallback fan-out queried frame 0 and confirmed without calling jobMark automatically.
    const checkFrames = tabSent.filter(s => (s.msg as { type?: string }).type === "checkConfirm").map(s => s.frameId);
    expect(checkFrames).toContain(0);
    expect(tabSent.some(s => (s.msg as { type?: string }).type === "appliedShow")).toBe(true);
    expect(jobMarks().length).toBe(0);
  });

  test("slow notifyAppliedAfterConfirm does not delay submitConfirm and runTabSubmit returns { sent: true }", async () => {
    nativeDelayMs = 10_000;
    nativeReply = m => (m.op === "jobFind" && m.url === APPLY_URL ? TRACKED : { found: false });
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, frameSender);

    tabReply = (_tabId, msg) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") {
        return ask({ type: "submitBegin", url: APPLY_URL }, frameSender)
          .then(b => ask({ type: "submitConfirm", url: APPLY_URL, attemptId: (b as { attemptId?: string }).attemptId }, frameSender))
          .then(confirmReply => {
            expect(confirmReply).toEqual({ ok: true });
            return { sent: true };
          });
      }
      if (m.type === "appliedShow") return { shown: true };
      return undefined;
    };

    const t0 = performance.now();
    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    const elapsed = performance.now() - t0;
    expect(res).toEqual({ sent: true });
    expect(elapsed).toBeLessThan(1_000);
    // The pending lock was cleared immediately on submitConfirm.
    const nextBegin = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok: boolean };
    expect(nextBegin.ok).toBe(true);
  });

  test("runTabSubmit returns { sent: true } if toFrames loses its channel after submitConfirm already confirmed the tab", async () => {
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, frameSender);

    tabReply = (_tabId, msg) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") {
        return ask({ type: "submitBegin", url: APPLY_URL }, frameSender)
          .then(b => ask({ type: "submitConfirm", url: APPLY_URL, attemptId: (b as { attemptId?: string }).attemptId }, frameSender))
          .then(() => {
            throw new Error("The message port closed before a response was received.");
          });
      }
      return undefined;
    };

    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toEqual({ sent: true });
  });

  test("pre-redirect complete event does not wake pendingSubmitWaiters early; only complete after loading triggers checkPostRedirectConfirm", async () => {
    tabsById = [{ id: 7, url: CONFIRM_URL }];
    nativeReply = m => (m.op === "jobFind" && m.url === APPLY_URL ? TRACKED : { found: false });
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, frameSender);

    let checkConfirmCalls = 0;
    tabReply = (_tabId, msg) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") {
        return ask({ type: "submitBegin", url: APPLY_URL }, frameSender).then(() => {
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
    await new Promise(r => setTimeout(r, 20));

    // A stray pre-redirect "complete" without a preceding "loading" must NOT wake the waiter.
    for (const cb of updatedCbs) cb(7, { status: "complete" });
    await new Promise(r => setTimeout(r, 30));
    expect(checkConfirmCalls).toBe(0);

    // Now simulate the actual post-submit navigation: loading -> complete.
    for (const cb of updatedCbs) cb(7, { status: "loading", url: CONFIRM_URL });
    await new Promise(r => setTimeout(r, 10));
    expect(checkConfirmCalls).toBe(0);
    for (const cb of updatedCbs) cb(7, { status: "complete" });

    const res = await submitPromise;
    expect(res).toEqual({ sent: true });
    expect(checkConfirmCalls).toBe(1);
  });

  test("submitClear with abort: true releases a pending lock only for matching attemptId and owning frame", async () => {
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    const otherFrame = { tab: { id: 7, url: APPLY_URL }, frameId: 9, url: "https://analytics.example/widget", origin: "https://analytics.example" };
    const began = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok: boolean; attemptId?: string };
    expect(began.ok).toBe(true);
    expect(typeof began.attemptId).toBe("string");

    // Plain submitClear (field edit), untagged abort, mismatched attemptId, and non-owning frame abort all keep pending lock.
    await ask({ type: "submitClear" }, frameSender);
    await ask({ type: "submitClear", abort: true }, frameSender);
    await ask({ type: "submitClear", abort: true, attemptId: "wrong-attempt" }, frameSender);
    await ask({ type: "submitClear", abort: true, attemptId: began.attemptId }, otherFrame);
    const stillPending = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok: boolean; code?: string };
    expect(stillPending.ok).toBe(false);
    expect(stillPending.code).toBe("pending");

    // Owning frame with matching attemptId releases the pending lock.
    await ask({ type: "submitClear", abort: true, attemptId: began.attemptId }, frameSender);
    const beganNext = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok: boolean; attemptId?: string };
    expect(beganNext.ok).toBe(true);
    expect(beganNext.attemptId).not.toBe(began.attemptId);
  });

  test("late checkConfirm response from attempt 1 does not confirm attempt 2, trigger Applied offer, or re-lock tab", async () => {
    const JOB_A = "https://careers.acme.com/jobs/42/apply";
    const JOB_B = "https://careers.acme.com/jobs/99/apply";
    tabsById = [{ id: 7, url: JOB_A }];
    nativeReply = m => (m.op === "jobFind" ? TRACKED : { found: false });

    const senderA = { tab: { id: 7, url: JOB_A }, frameId: 0, url: JOB_A, origin: "https://careers.acme.com" };
    const senderB = { tab: { id: 7, url: JOB_B }, frameId: 0, url: JOB_B, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, senderA);

    const beganA = await ask({ type: "submitBegin", url: JOB_A }, senderA) as { ok: boolean; attemptId?: string };
    expect(beganA.ok).toBe(true);

    let resolveLateCheck!: (v: { confirmed: boolean; attemptId?: string }) => void;
    tabReply = (_tabId, msg) => {
      const m = msg as { type?: string; attemptId?: string };
      if (m.type === "checkConfirm") {
        return new Promise(resolve => { resolveLateCheck = resolve; });
      }
      if (m.type === "appliedShow") return { shown: true };
      return undefined;
    };

    // Start post-redirect check for attempt A (e.g. via tabs.onUpdated complete with no active popup waiter).
    for (const cb of updatedCbs) cb(7, { status: "complete" });
    await new Promise(r => setTimeout(r, 15));

    // Meanwhile, attempt A confirms via submitConfirm, and user opens Job B and starts attempt B.
    expect(await ask({ type: "submitConfirm", url: JOB_A, attemptId: beganA.attemptId }, senderA)).toEqual({ ok: true });
    await new Promise(r => setTimeout(r, 20));
    tabSent = [];
    const beganB = await ask({ type: "submitBegin", url: JOB_B }, senderB) as { ok: boolean; attemptId?: string };
    expect(beganB.ok).toBe(true);

    // Late checkConfirm for attempt A resolves confirmed: true -> must NOT confirm attempt B or show Applied offer.
    resolveLateCheck({ confirmed: true, attemptId: beganA.attemptId });
    await new Promise(r => setTimeout(r, 25));

    expect(tabSent.some(s => (s.msg as { type?: string }).type === "appliedShow")).toBe(false);
    // Attempt B is still pending (not cleared by A's late confirmation).
    const dupB = await ask({ type: "submitBegin", url: JOB_B }, senderB) as { ok: boolean; code?: string };
    expect(dupB.ok).toBe(false);
    expect(dupB.code).toBe("pending");

    // Stale submitUnconfirmed / submitConfirm for attempt A also do not touch attempt B.
    expect(await ask({ type: "submitUnconfirmed", attemptId: beganA.attemptId }, senderA)).toEqual({ ok: false });
    expect(await ask({ type: "submitConfirm", url: JOB_A, attemptId: beganA.attemptId }, senderA)).toEqual({ ok: false });
    const stillPendingB = await ask({ type: "submitBegin", url: JOB_B }, senderB) as { ok: boolean; code?: string };
    expect(stillPendingB.ok).toBe(false);
    expect(stillPendingB.code).toBe("pending");
  });

  test("unrelated registered subframe on another origin or application does not satisfy Stage 3 fallback", async () => {
    const TOP_URL = "https://careers.acme.com/jobs/42";
    const ATS_APPLY = "https://embed.ats.example/form/42";
    const UNRELATED_ORIGIN = "https://widget.other.example";
    const UNRELATED_URL = `${UNRELATED_ORIGIN}/thanks`;
    tabsById = [{ id: 7, url: TOP_URL }];
    nativeReply = m => (m.op === "jobFind" ? TRACKED : { found: false });

    const topSender = { tab: { id: 7, url: TOP_URL }, frameId: 0, url: TOP_URL, origin: "https://careers.acme.com" };
    const atsSender = { tab: { id: 7, url: TOP_URL }, frameId: 4, url: ATS_APPLY, origin: "https://embed.ats.example" };
    const unrelatedSender = { tab: { id: 7, url: TOP_URL }, frameId: 9, url: UNRELATED_URL, origin: UNRELATED_ORIGIN };
    await ask({ type: "frameReady" }, topSender);
    await ask({ type: "frameReady" }, atsSender);
    await ask({ type: "frameReady" }, unrelatedSender);

    const checkedFrames: number[] = [];
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") {
        if (frameId === 4) {
          return ask({ type: "submitBegin", url: ATS_APPLY }, atsSender).then(() => {
            throw new Error("The message port closed before a response was received.");
          });
        }
        return { sent: false, code: "controls", detail: "Expected one submit control, found none." };
      }
      if (m.type === "checkConfirm") {
        checkedFrames.push(frameId);
        // Only the unrelated frame 9 would falsely claim confirmed: true.
        return { confirmed: frameId === 9 };
      }
      if (m.type === "appliedShow") return { shown: true };
      return undefined;
    };

    const submitPromise = ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    await new Promise(r => setTimeout(r, 20));
    await ask({ type: "frameReady" }, { ...atsSender, url: ATS_APPLY });

    const res = await submitPromise as { sent: boolean; code?: string };
    expect(res.sent).toBe(false);
    expect(res.code).toBe("unconfirmed");
    // Unrelated frame 9 was never queried in Stage 3 fallback and did not trigger Applied offer.
    expect(checkedFrames).not.toContain(9);
    expect(tabSent.some(s => (s.msg as { type?: string }).type === "appliedShow")).toBe(false);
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
    // Lock was cleared on confirmation.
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

  test("attachResume forwards busy and replyFailed frame failure arrays alongside failed", async () => {
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 4, url: APPLY_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, frameSender);
    const pdf = Buffer.from("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n").toString("base64");

    tabReply = (_tabId, msg) => {
      if ((msg as { type?: string }).type === "attachResume") return { error: "a fill is already running" };
      return undefined;
    };
    const busyRes = await ask(
      { type: "attachResume", name: "Resume_Synthetic.pdf", pdf, pickedAt: "" },
      frameSender,
    ) as { outcomes?: unknown[]; busy?: number[]; failed?: Array<{ frameId: number; error: string }> };
    expect(busyRes.outcomes).toEqual([]);
    expect(busyRes.busy).toEqual([4]);
    expect(busyRes.failed).toEqual([{ frameId: 4, error: "a fill is already running" }]);

    tabReply = (_tabId, msg) => {
      if ((msg as { type?: string }).type === "attachResume") return { error: "frame handler failed" };
      return undefined;
    };
    const replyRes = await ask(
      { type: "attachResume", name: "Resume_Synthetic.pdf", pdf, pickedAt: "" },
      frameSender,
    ) as { outcomes?: unknown[]; replyFailed?: number[]; failed?: Array<{ frameId: number; error: string }> };
    expect(replyRes.outcomes).toEqual([]);
    expect(replyRes.replyFailed).toEqual([4]);
    expect(replyRes.failed).toEqual([{ frameId: 4, error: "frame handler failed" }]);
  });

  test("submitBegin snapshots cached resolvedJobUrl without native lookups and survives cross-subdomain confirmation redirect", async () => {
    const POSTING_URL = "https://careers.acme.com/jobs/42";
    const REVIEW_URL = "https://careers.acme.com/apply/review";
    const CONFIRM_SUBDOMAIN = "https://confirm.acme.com/thanks";
    const POSTING_TRACKED = { ...TRACKED, url: POSTING_URL };

    nativeReply = m => (m.op === "jobFind" && m.url === POSTING_URL ? POSTING_TRACKED : { found: false });

    // 1. User visits tracked posting -> seeds tabJobStore.
    const postingSender = { tab: { id: 7, url: POSTING_URL }, frameId: 0, url: POSTING_URL, origin: "https://careers.acme.com" };
    await ask({ type: "jobRow", url: POSTING_URL }, postingSender);
    expect(jobFinds().length).toBe(1);

    // 2. User advances to posting-ID-less /apply/review step and clicks Submit.
    const reviewSender = { tab: { id: 7, url: REVIEW_URL }, frameId: 0, url: REVIEW_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, reviewSender);
    tabsById = [{ id: 7, url: CONFIRM_SUBDOMAIN }];

    const findsBeforeBegin = jobFinds().length;
    tabReply = (_tabId, msg) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") {
        return ask({ type: "submitBegin", url: REVIEW_URL }, reviewSender).then(() => {
          // submitBegin must NOT spawn any native jobFind lookups.
          expect(jobFinds().length).toBe(findsBeforeBegin);
          throw new Error("The message port closed before a response was received.");
        });
      }
      if (m.type === "checkConfirm") return { confirmed: true };
      if (m.type === "appliedShow") return { shown: true };
      return undefined;
    };

    const submitPromise = ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    await new Promise(r => setTimeout(r, 20));

    // Verify SubmitRecord snapshotted resolvedJobUrl before redirect.
    const storedSubmit = (sessionData["vani.submitPending"] as Record<string, { resolvedJobUrl?: string }> | undefined)?.["7"];
    expect(storedSubmit?.resolvedJobUrl).toBe(POSTING_URL);

    // 3. Redirect to a separate confirmation subdomain invalidates tabJobStore.
    for (const cb of updatedCbs) cb(7, { status: "loading", url: CONFIRM_SUBDOMAIN });
    await new Promise(r => setTimeout(r, 10));
    expect((sessionData["vani.tabJobContext"] as Record<string, unknown> | undefined)?.["7"]).toBeUndefined();

    // 4. Confirmation page finishes loading -> runPostRedirectConfirm creates passive Mark Applied offer using done.resolvedJobUrl.
    for (const cb of updatedCbs) cb(7, { status: "complete" });
    expect(await submitPromise).toEqual({ sent: true });
    expect(tabSent.some(s => (s.msg as { type?: string }).type === "appliedShow")).toBe(true);
    expect(jobMarks().length).toBe(0);
    const pending = await ask({ type: "appliedPending", tabId: 7 }, {}) as { offer?: { key: string } | null };
    expect(pending.offer?.key).toBe("gh:acme:42");
  });

  test("submitConfirm on a posting-ID-less step creates passive Mark Applied offer via rec.resolvedJobUrl", async () => {
    const POSTING_URL = "https://careers.acme.com/jobs/42";
    const REVIEW_URL = "https://careers.acme.com/apply/review";
    const POSTING_TRACKED = { ...TRACKED, url: POSTING_URL };

    nativeReply = m => (m.op === "jobFind" && m.url === POSTING_URL ? POSTING_TRACKED : { found: false });
    const postingSender = { tab: { id: 7, url: POSTING_URL }, frameId: 0, url: POSTING_URL, origin: "https://careers.acme.com" };
    await ask({ type: "jobRow", url: POSTING_URL }, postingSender);

    const reviewSender = { tab: { id: 7, url: REVIEW_URL }, frameId: 0, url: REVIEW_URL, origin: "https://careers.acme.com" };
    const begin = await ask({ type: "submitBegin", url: REVIEW_URL }, reviewSender) as { ok: boolean; attemptId?: string };
    expect(begin.ok).toBe(true);
    expect(jobFinds().length).toBe(1);

    tabReply = (_tabId, msg) => ((msg as { type?: string }).type === "appliedShow" ? { shown: true } : undefined);
    const confirm = await ask({ type: "submitConfirm", attemptId: begin.attemptId }, reviewSender);
    expect(confirm).toEqual({ ok: true });
    await new Promise(r => setTimeout(r, 20));

    const pending = await ask({ type: "appliedPending", tabId: 7 }, {}) as { offer?: { key: string } | null };
    expect(pending.offer?.key).toBe("gh:acme:42");
    expect(jobMarks().length).toBe(0);
  });

  test("popup appliedSignal resolves Mark Applied offer for a page hosting a tracked cross-origin ATS iframe", async () => {
    const CAREER_PAGE = "https://careers.company.example/open-roles/staff-eng";
    const EMBED_ATS = "https://boards.greenhouse.io/company/jobs/12345";
    const EMBED_TRACKED = {
      found: true,
      url: EMBED_ATS,
      matches: 1,
      job: { key: "gh:company:12345", company: "Company", title: "Staff Engineer", status: "digested", matchedOn: "url", row: null },
    };

    await ask({ type: "frameReady" }, { tab: { id: 8, url: CAREER_PAGE }, frameId: 3, url: EMBED_ATS, origin: "https://boards.greenhouse.io" });
    nativeReply = m => (m.op === "jobFind" && m.url === EMBED_ATS ? EMBED_TRACKED : { found: false });

    // Popup sends appliedSignal with only top tab URL and tabId (same as popup.ts appliedRow).
    const reply = await ask({ type: "appliedSignal", url: CAREER_PAGE, tabId: 8 }, {}) as { offer?: { key: string; company: string; title: string } | null };
    expect(reply.offer).toEqual({ key: "gh:company:12345", company: "Company", title: "Staff Engineer" });
    expect((await ask({ type: "appliedPending", tabId: 8 }, {}) as { offer?: { key: string } | null }).offer?.key).toBe("gh:company:12345");
  });
});

describe("submit telemetry in background", () => {
  const APPLY_URL = "https://careers.acme.com/jobs/42/apply";
  const CONFIRM_URL = "https://careers.acme.com/confirmation";
  let disabledHosts: string[] = [];

  const fillReports = () => nativeSent.filter(m => m.op === "fillReport");
  // Date.now is pinned to `clock` in this file, so the deadline reads the real clock (saved.now).
  const until = async (cond: () => boolean, ms = 1000): Promise<void> => {
    const end = saved.now() + ms;
    while (!cond() && saved.now() < end) await new Promise(r => setTimeout(r, 5));
  };

  function enableMacHost(): void {
    nativeReply = m => {
      if (m.op === "ping") return { ok: true, protocol: 1, rev: 1 };
      if (m.op === "get") return { rev: 1, bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts } } };
      if (m.op === "fillReport" || m.op === "log") return { ok: true };
      return { found: false };
    };
  }

  beforeEach(async () => {
    disabledHosts = [];
    enableMacHost();
    await ask({ type: "getBank", fresh: true }, {});
    nativeSent = [];
  });

  afterAll(async () => {
    nativeReply = () => ({ found: false });
    await ask({ type: "getBank", fresh: true }, {});
  });

  test("submitPage with armed: false emits blocked(off) FillReport", async () => {
    tabsById = [{ id: 7, url: APPLY_URL }];
    const res = await ask({ type: "submitPage", armed: false, tabId: 7 }, {});
    expect(res).toMatchObject({ sent: false, code: "off" });
    await until(() => fillReports().length === 1);
    const rep = fillReports()[0]!.report as Record<string, unknown>;
    expect(validateFillReport(rep)).toEqual(rep);
    expect(rep).toMatchObject({ trigger: "submit", exit: "done", submit: { outcome: "blocked", gate: "off" } });
  });

  test("runTabSubmit tab lock emits blocked(unconfirmed) FillReport", async () => {
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, frameSender);
    const b1 = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok: boolean; attemptId?: string };
    await ask({ type: "submitUnconfirmed", attemptId: b1.attemptId }, frameSender);
    nativeSent = [];

    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toMatchObject({ sent: false, code: "unconfirmed" });
    await until(() => fillReports().length === 1);
    const rep = fillReports()[0]!.report as Record<string, unknown>;
    expect(validateFillReport(rep)).toEqual(rep);
    expect(rep).toMatchObject({ trigger: "submit", submit: { outcome: "blocked", gate: "unconfirmed" } });
  });

  test("runTabSubmit frame failure emits error FillReport with frame_no_answer row", async () => {
    tabsById = [{ id: 7, url: APPLY_URL }];
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, frameSender);
    tabReply = () => undefined;

    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toMatchObject({ sent: false });
    expect((res as { error?: string }).error).toBeTruthy();
    await until(() => fillReports().length === 1);
    const rep = fillReports()[0]!.report as Record<string, unknown>;
    expect(validateFillReport(rep)).toEqual(rep);
    expect(rep).toMatchObject({
      trigger: "submit",
      exit: "done",
      submit: { outcome: "error" },
      rows: [{ reason: "frame_no_answer" }],
    });
  });

  test("post-redirect confirmation emits confirmed(redirect) FillReport once", async () => {
    tabsById = [{ id: 7, url: CONFIRM_URL }];
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, frameSender);

    tabReply = (_tabId, msg) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") {
        return ask({ type: "submitBegin", url: APPLY_URL }, frameSender).then(() => {
          throw new Error("The message port closed before a response was received.");
        });
      }
      if (m.type === "checkConfirm") {
        clock += 450;
        return { confirmed: true };
      }
      return undefined;
    };

    const submitPromise = ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    await new Promise(r => setTimeout(r, 20));
    for (const cb of updatedCbs) cb(7, { status: "loading", url: CONFIRM_URL });
    for (const cb of updatedCbs) cb(7, { status: "complete" });
    expect(await submitPromise).toEqual({ sent: true });

    await until(() => fillReports().length === 1);
    await new Promise(r => setTimeout(r, 30));
    expect(fillReports()).toHaveLength(1);
    const rep = fillReports()[0]!.report as Record<string, unknown>;
    expect(validateFillReport(rep)).toEqual(rep);
    expect(rep).toMatchObject({
      trigger: "submit",
      exit: "done",
      submit: { outcome: "confirmed", confirmVia: "redirect", confirmMs: 450 },
    });
  });

  test("post-redirect timeout emits unconfirmed(none) FillReport once", async () => {
    tabsById = [{ id: 7, url: APPLY_URL }];
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    await ask({ type: "frameReady" }, frameSender);

    tabReply = (_tabId, msg) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") {
        return ask({ type: "submitBegin", url: APPLY_URL }, frameSender).then(() => {
          throw new Error("The message port closed before a response was received.");
        });
      }
      if (m.type === "checkConfirm") {
        clock += SUBMIT_REDIRECT_WAIT_MS + 10;
        return { confirmed: false };
      }
      return undefined;
    };

    const submitPromise = ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    await new Promise(r => setTimeout(r, 20));
    for (const cb of updatedCbs) cb(7, { status: "loading", url: CONFIRM_URL });
    for (const cb of updatedCbs) cb(7, { status: "complete" });
    expect(await submitPromise).toMatchObject({ sent: false, code: "unconfirmed" });

    await until(() => fillReports().length === 1);
    expect(fillReports()).toHaveLength(1);
    const rep = fillReports()[0]!.report as Record<string, unknown>;
    expect(validateFillReport(rep)).toEqual(rep);
    expect(rep).toMatchObject({
      trigger: "submit",
      exit: "timeout",
      submit: { outcome: "unconfirmed", confirmVia: "none" },
    });
  });

  test("same-document confirmation emits exactly one FillReport without duplicates", async () => {
    const frameSender = { tab: { id: 7, url: APPLY_URL }, frameId: 0, url: APPLY_URL, origin: "https://careers.acme.com" };
    const begin = await ask({ type: "submitBegin", url: APPLY_URL }, frameSender) as { ok: boolean; attemptId?: string };
    await ask({
      type: "fillReport",
      report: {
        v: 1,
        trigger: "submit",
        exit: "done",
        portal: "other",
        scan: { fields: 4, capped: false, nodesCapped: false, unread: 0 },
        filled: 0,
        rowsDropped: 0,
        rows: [],
        submit: { outcome: "confirmed", controls: 1, confirmVia: "mutation", confirmMs: 120 },
      },
    }, frameSender);
    await ask({ type: "submitConfirm", attemptId: begin.attemptId }, frameSender);
    await until(() => fillReports().length === 1);
    await new Promise(r => setTimeout(r, 30));
    expect(fillReports()).toHaveLength(1);
  });

  test("disabled host emits zero fillReports", async () => {
    disabledHosts = ["careers.acme.com"];
    await ask({ type: "getBank", fresh: true }, {});
    nativeSent = [];
    tabsById = [{ id: 7, url: APPLY_URL }];

    const res = await ask({ type: "submitPage", armed: false, tabId: 7 }, {});
    expect(res).toMatchObject({ sent: false, code: "off" });
    await new Promise(r => setTimeout(r, 40));
    expect(fillReports()).toHaveLength(0);
  });

  test("slow native host write does not block submitPage resolution", async () => {
    tabsById = [{ id: 7, url: APPLY_URL }];
    nativeDelayMs = 300;
    const t0 = performance.now();
    const res = await ask({ type: "submitPage", armed: false, tabId: 7 }, {});
    const elapsed = performance.now() - t0;
    expect(res).toMatchObject({ sent: false, code: "off" });
    expect(elapsed).toBeLessThan(150);
  });

  test("background submit reports classify portal from host first, then topHost, falling back to other", async () => {
    const GH_APPLY = "https://boards.greenhouse.io/acme/jobs/123";
    const GH_CONFIRM = "https://boards.greenhouse.io/acme/jobs/123/confirmation";

    // 1. Off-gate block on Greenhouse tab -> portal: "greenhouse"
    tabsById = [{ id: 8, url: GH_APPLY }];
    expect(await ask({ type: "submitPage", armed: false, tabId: 8 }, {})).toMatchObject({ sent: false, code: "off" });
    await until(() => fillReports().length === 1);
    expect(fillReports()[0]!.report).toMatchObject({ trigger: "submit", portal: "greenhouse", submit: { outcome: "blocked", gate: "off" } });
    expect(validateFillReport(fillReports()[0]!.report)).toEqual(fillReports()[0]!.report);

    // 2. Frame failure on Greenhouse tab -> portal: "greenhouse"
    nativeSent = [];
    const ghSender = { tab: { id: 8, url: GH_APPLY }, frameId: 0, url: GH_APPLY, origin: "https://boards.greenhouse.io" };
    await ask({ type: "frameReady" }, ghSender);
    tabReply = () => undefined;
    expect(await ask({ type: "submitPage", armed: true, tabId: 8 }, {})).toMatchObject({ sent: false });
    await until(() => fillReports().length === 1);
    expect(fillReports()[0]!.report).toMatchObject({ trigger: "submit", portal: "greenhouse", submit: { outcome: "error" } });

    // 3. Post-redirect confirmation on Greenhouse tab -> portal: "greenhouse"
    nativeSent = [];
    tabsById = [{ id: 8, url: GH_CONFIRM }];
    tabReply = (_tabId, msg) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") {
        return ask({ type: "submitBegin", url: GH_APPLY }, ghSender).then(() => {
          throw new Error("The message port closed before a response was received.");
        });
      }
      if (m.type === "checkConfirm") {
        clock += 200;
        return { confirmed: true };
      }
      return undefined;
    };
    const pConfirm = ask({ type: "submitPage", armed: true, tabId: 8 }, {});
    await new Promise(r => setTimeout(r, 20));
    for (const cb of updatedCbs) cb(8, { status: "loading", url: GH_CONFIRM });
    for (const cb of updatedCbs) cb(8, { status: "complete" });
    expect(await pConfirm).toEqual({ sent: true });
    await until(() => fillReports().length === 1);
    expect(fillReports()[0]!.report).toMatchObject({ trigger: "submit", portal: "greenhouse", submit: { outcome: "confirmed", confirmVia: "redirect" } });

    // 4. Embedded Greenhouse iframe on custom company tab (unconfirmed lock block) -> classifies host first ("greenhouse")
    nativeSent = [];
    const embeddedSender = { tab: { id: 9, url: APPLY_URL }, frameId: 2, url: "https://boards.greenhouse.io/embed/job_app?for=acme&token=123", origin: "https://boards.greenhouse.io" };
    await ask({ type: "frameReady" }, embeddedSender);
    const bEmbedded = await ask({ type: "submitBegin", url: embeddedSender.url }, embeddedSender) as { ok: boolean; attemptId?: string };
    await ask({ type: "submitUnconfirmed", attemptId: bEmbedded.attemptId }, embeddedSender);
    nativeSent = [];
    expect(await ask({ type: "submitPage", armed: true, tabId: 9 }, {})).toMatchObject({ sent: false, code: "unconfirmed" });
    await until(() => fillReports().length === 1);
    expect(fillReports()[0]!.meta).toMatchObject({ host: "boards.greenhouse.io", topHost: "careers.acme.com" });
    expect(fillReports()[0]!.report).toMatchObject({ trigger: "submit", portal: "greenhouse", submit: { outcome: "blocked", gate: "unconfirmed" } });

    // 5. Custom frame on Greenhouse tab (unconfirmed lock block) -> falls back to topHost ("greenhouse")
    nativeSent = [];
    const customInGh = { tab: { id: 10, url: GH_APPLY }, frameId: 3, url: "https://apply.acme.com/form", origin: "https://apply.acme.com" };
    await ask({ type: "frameReady" }, customInGh);
    const bCustom = await ask({ type: "submitBegin", url: customInGh.url }, customInGh) as { ok: boolean; attemptId?: string };
    await ask({ type: "submitUnconfirmed", attemptId: bCustom.attemptId }, customInGh);
    nativeSent = [];
    expect(await ask({ type: "submitPage", armed: true, tabId: 10 }, {})).toMatchObject({ sent: false, code: "unconfirmed" });
    await until(() => fillReports().length === 1);
    expect(fillReports()[0]!.meta).toMatchObject({ host: "apply.acme.com", topHost: "boards.greenhouse.io" });
    expect(fillReports()[0]!.report).toMatchObject({ trigger: "submit", portal: "greenhouse", submit: { outcome: "blocked", gate: "unconfirmed" } });

    // 6. Unknown host -> falls back to "other"
    nativeSent = [];
    tabsById = [{ id: 11, url: APPLY_URL }];
    expect(await ask({ type: "submitPage", armed: false, tabId: 11 }, {})).toMatchObject({ sent: false, code: "off" });
    await until(() => fillReports().length === 1);
    expect(fillReports()[0]!.report).toMatchObject({ trigger: "submit", portal: "other", submit: { outcome: "blocked", gate: "off" } });
  });

  test("multi-frame submit with empty wrapper frame 0 and confirmed ATS frame 1 emits one confirmed report and zero blocked reports", async () => {
    const WRAPPER_URL = "https://careers.acme.com/jobs/42";
    const ATS_URL = "https://boards.greenhouse.io/acme/jobs/42";
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    const frame0 = { tab: { id: 7, url: WRAPPER_URL }, frameId: 0, url: WRAPPER_URL, origin: "https://careers.acme.com" };
    const frame1 = { tab: { id: 7, url: WRAPPER_URL }, frameId: 1, url: ATS_URL, origin: "https://boards.greenhouse.io" };
    await ask({ type: "frameReady" }, frame0);
    await ask({ type: "frameReady" }, frame1);

    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type !== "submitPage") return undefined;
      if (frameId === 0) {
        return { sent: false, code: "controls", detail: "Expected one submit control, found none.", empty: true };
      }
      if (frameId === 1) {
        return ask({
          type: "fillReport",
          report: {
            v: 1,
            trigger: "submit",
            exit: "done",
            portal: "greenhouse",
            scan: { fields: 5, capped: false, nodesCapped: false, unread: 0 },
            filled: 0,
            rowsDropped: 0,
            rows: [],
            submit: { outcome: "confirmed", controls: 1, confirmVia: "mutation", confirmMs: 100 },
          },
        }, frame1).then(() => ({ sent: true }));
      }
      return undefined;
    };

    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toEqual({ sent: true });
    await until(() => fillReports().length === 1);
    await new Promise(r => setTimeout(r, 30));
    expect(fillReports()).toHaveLength(1);
    const rep = fillReports()[0]!.report as Record<string, unknown>;
    expect(validateFillReport(rep)).toEqual(rep);
    expect(rep).toMatchObject({
      trigger: "submit",
      exit: "done",
      submit: { outcome: "confirmed", controls: 1 },
    });
    expect(fillReports().filter(r => (r.report as { submit?: { outcome?: string } }).submit?.outcome === "blocked")).toHaveLength(0);
  });

  test("multi-frame submit where all answered frames are empty emits exactly one tab-level blocked(controls: 0) FillReport", async () => {
    const WRAPPER_URL = "https://careers.acme.com/jobs/42";
    const AUX_URL = "https://widgets.acme.com/chat";
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    await ask({ type: "frameReady" }, { tab: { id: 7, url: WRAPPER_URL }, frameId: 0, url: WRAPPER_URL, origin: "https://careers.acme.com" });
    await ask({ type: "frameReady" }, { tab: { id: 7, url: WRAPPER_URL }, frameId: 2, url: AUX_URL, origin: "https://widgets.acme.com" });

    tabReply = (_tabId, msg) => {
      if ((msg as { type?: string }).type === "submitPage") {
        return { sent: false, code: "controls", detail: "Expected one submit control, found none.", empty: true };
      }
      return undefined;
    };

    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toEqual({ sent: false, code: "controls", detail: "Expected one submit control, found none." });
    await until(() => fillReports().length === 1);
    await new Promise(r => setTimeout(r, 30));
    expect(fillReports()).toHaveLength(1);
    const rep = fillReports()[0]!.report as Record<string, unknown>;
    expect(validateFillReport(rep)).toEqual(rep);
    expect(rep).toMatchObject({
      trigger: "submit",
      exit: "done",
      submit: { outcome: "blocked", gate: "controls", controls: 0 },
    });
  });

  test("multi-frame submit with empty wrapper frame 0 and audit-blocked ATS frame 1 returns frame 1's audit reply and emits only frame 1's report", async () => {
    const WRAPPER_URL = "https://careers.acme.com/jobs/42";
    const ATS_URL = "https://boards.greenhouse.io/acme/jobs/42";
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    const frame0 = { tab: { id: 7, url: WRAPPER_URL }, frameId: 0, url: WRAPPER_URL, origin: "https://careers.acme.com" };
    const frame1 = { tab: { id: 7, url: WRAPPER_URL }, frameId: 1, url: ATS_URL, origin: "https://boards.greenhouse.io" };
    await ask({ type: "frameReady" }, frame0);
    await ask({ type: "frameReady" }, frame1);

    tabReply = (_tabId, msg, frameId) => {
      if ((msg as { type?: string }).type !== "submitPage") return undefined;
      if (frameId === 0) {
        return { sent: false, code: "controls", detail: "Expected one submit control, found none.", empty: true };
      }
      if (frameId === 1) {
        return ask({
          type: "fillReport",
          report: {
            v: 1,
            trigger: "submit",
            exit: "done",
            portal: "greenhouse",
            scan: { fields: 3, capped: false, nodesCapped: false, unread: 0 },
            filled: 0,
            rowsDropped: 0,
            rows: [{
              reason: "empty_required",
              kind: "text",
              widget: "native",
              cls: "standard",
              label: "First name",
              name: "first_name",
              automationId: "",
              autocomplete: "given-name",
              required: true,
              options: 0,
            }],
            submit: { outcome: "blocked", gate: "audit", controls: 1 },
          },
        }, frame1).then(() => ({ sent: false, code: "audit", detail: "1 required field is still missed." }));
      }
      return undefined;
    };

    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toEqual({ sent: false, code: "audit", detail: "1 required field is still missed." });
    await until(() => fillReports().length === 1);
    await new Promise(r => setTimeout(r, 30));
    expect(fillReports()).toHaveLength(1);
    const rep = fillReports()[0]!.report as Record<string, unknown>;
    expect(validateFillReport(rep)).toEqual(rep);
    expect(rep).toMatchObject({
      trigger: "submit",
      exit: "done",
      portal: "greenhouse",
      submit: { outcome: "blocked", gate: "audit", controls: 1 },
    });
  });

  test("multi-frame submit with empty wrapper frame 0 and failing frame 1 reports frame 1's failure, not the empty frame's controls block", async () => {
    // The frame that did not answer is the likelier form, so the tab reports its failure (outcome error, a
    // frame_no_answer row) and returns its error; the empty wrapper's "no submit control" is neither returned
    // nor logged. Before this, the empty reply won and nothing at all was logged for the attempt.
    const WRAPPER_URL = "https://careers.acme.com/jobs/42";
    const ATS_URL = "https://boards.greenhouse.io/acme/jobs/42";
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    await ask({ type: "frameReady" }, { tab: { id: 7, url: WRAPPER_URL }, frameId: 0, url: WRAPPER_URL, origin: "https://careers.acme.com" });
    await ask({ type: "frameReady" }, { tab: { id: 7, url: WRAPPER_URL }, frameId: 1, url: ATS_URL, origin: "https://boards.greenhouse.io" });

    tabReply = (_tabId, msg, frameId) => {
      if ((msg as { type?: string }).type !== "submitPage") return undefined;
      if (frameId === 0) {
        return { sent: false, code: "controls", detail: "Expected one submit control, found none.", empty: true };
      }
      throw new Error("The message port closed before a response was received.");
    };

    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toEqual({ sent: false, error: "The message port closed before a response was received." });
    await until(() => fillReports().length === 1);
    await new Promise(r => setTimeout(r, 40));
    expect(fillReports()).toHaveLength(1);
    const rep = fillReports()[0]!.report as Record<string, unknown>;
    expect(validateFillReport(rep)).toEqual(rep);
    expect(rep).toMatchObject({ trigger: "submit", exit: "done", submit: { outcome: "error" }, rows: [{ reason: "frame_no_answer" }] });
    expect(fillReports().filter(r => (r.report as { submit?: { outcome?: string } }).submit?.outcome === "blocked")).toHaveLength(0);
  });
});

describe("submit fan-out routing to recorded form frames", () => {
  const WRAPPER_URL = "https://careers.acme.com/jobs/42";
  const IFRAME_URL = "https://boards.greenhouse.io/embed/job_app?for=acme&token=42";
  const NEXT_POSTING_URL = "https://careers.acme.com/jobs/99";
  const topSender = (tabId = 7, url = WRAPPER_URL) => ({
    tab: { id: tabId, url }, frameId: 0, url, origin: "https://careers.acme.com",
  });
  const atsSender = (tabId = 7, frameId = 1, url = IFRAME_URL) => ({
    tab: { id: tabId, url: WRAPPER_URL }, frameId, url, origin: "https://boards.greenhouse.io",
  });
  const submitFramesSent = () => tabSent
    .filter(s => (s.msg as { type?: string } | null)?.type === "submitPage")
    .map(s => s.frameId);
  const fillReports = () => nativeSent.filter(m => m.op === "fillReport");

  // The Mac host answers, so a fill report the background sends reaches nativeSent: without this every
  // report is dropped before it is sent and a "no report" assertion here would hold vacuously.
  beforeEach(async () => {
    nativeReply = m => {
      if (m.op === "ping") return { ok: true, protocol: 1, rev: 1 };
      if (m.op === "get") return { rev: 1, bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } } };
      if (m.op === "fillReport" || m.op === "log") return { ok: true };
      return { found: false };
    };
    await ask({ type: "getBank", fresh: true }, {});
    nativeSent = [];
  });

  afterAll(async () => {
    nativeReply = () => ({ found: false });
    await ask({ type: "getBank", fresh: true }, {});
  });

  test("after multi-frame fill records frame 1 with fields and frame 0 with no_fields, submitPage targets only frame 1", async () => {
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    await ask({ type: "frameReady" }, topSender(7));
    await ask({ type: "frameReady" }, atsSender(7, 1));

    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "fill") {
        if (frameId === 0) return { outcomes: [], exit: "no_fields", fields: 0 };
        if (frameId === 1) return { outcomes: [{ label: "Email", filled: true }], exit: "done", fields: 1 };
      }
      if (m.type === "submitPage") {
        if (frameId === 0) {
          // If frame 0 were erroneously called, it would log a blocked(controls) report.
          void ask({
            type: "fillReport",
            report: {
              v: 1, trigger: "submit", exit: "done", portal: "other",
              scan: { fields: 0, capped: false, nodesCapped: false, unread: 0 },
              filled: 0, rowsDropped: 0, rows: [],
              submit: { outcome: "blocked", gate: "controls", controls: 0 },
            },
          }, topSender(7));
          return { sent: false, code: "controls" };
        }
        if (frameId === 1) return { sent: true };
      }
      return undefined;
    };

    const fillRes = await ask({ type: "fillRun", tabId: 7 }, {});
    expect(fillRes).toMatchObject({ asked: 2 });
    const persistedFrames = sessionData["vani.frames"] as Record<string, { hasForm?: Record<string, boolean> }>;
    expect(persistedFrames["7"]?.hasForm).toEqual({ "1": true });

    tabSent = [];
    nativeSent = [];
    const submitRes = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(submitRes).toEqual({ sent: true });
    expect(submitFramesSent()).toEqual([1]);
    await new Promise(r => setTimeout(r, 20));
    expect(fillReports()).toHaveLength(0);
  });

  test("when a tab has no recorded form frames, submitPage falls back to all registered frames", async () => {
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    await ask({ type: "frameReady" }, topSender(7));
    await ask({ type: "frameReady" }, atsSender(7, 1));

    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") return frameId === 1 ? { sent: true } : { sent: false, code: "controls" };
      return undefined;
    };

    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toEqual({ sent: true });
    expect(submitFramesSent().sort((a, b) => (a ?? 0) - (b ?? 0))).toEqual([0, 1]);
  });

  test("when all previously recorded form frames are gone (asked === 0), submitPage falls back to all registered frames without duplicating clicks", async () => {
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    await ask({ type: "frameReady" }, topSender(7));
    await ask({ type: "frameReady" }, atsSender(7, 1));

    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "fill") {
        if (frameId === 0) return { outcomes: [], exit: "no_fields", fields: 0 };
        if (frameId === 1) return { outcomes: [{ label: "Email", filled: true }], exit: "done", fields: 1 };
      }
      return undefined;
    };
    await ask({ type: "fillRun", tabId: 7 }, {});

    // Frame 1 is replaced by frame 2; frame 1 has no listener anymore.
    await ask({ type: "frameReady" }, atsSender(7, 2));
    tabSent = [];
    let frame2Clicks = 0;
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") {
        if (frameId === 1) throw new Error("Could not establish connection. Receiving end does not exist.");
        if (frameId === 2) { frame2Clicks++; return { sent: true }; }
        return { sent: false, code: "controls" };
      }
      return undefined;
    };

    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toEqual({ sent: true });
    expect(frame2Clicks).toBe(1);
    // First attempt targeted [1] (gone), then fallback fanned out to all registered frames including 0 and 2.
    expect(submitFramesSent()[0]).toBe(1);
    expect(submitFramesSent()).toContain(0);
    expect(submitFramesSent()).toContain(2);
    const persistedFrames = sessionData["vani.frames"] as Record<string, { hasForm?: Record<string, boolean> }>;
    expect(persistedFrames["7"]?.hasForm?.["1"]).toBeUndefined();
  });

  test("mid-flight disconnect on a targeted form frame never falls back to other frames or resends submitPage", async () => {
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    await ask({ type: "frameReady" }, topSender(7));
    await ask({ type: "frameReady" }, atsSender(7, 1));

    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "fill") {
        if (frameId === 0) return { outcomes: [], exit: "no_fields", fields: 0 };
        if (frameId === 1) return { outcomes: [{ label: "Email", filled: true }], exit: "done", fields: 1 };
      }
      return undefined;
    };
    await ask({ type: "fillRun", tabId: 7 }, {});

    tabSent = [];
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage" && frameId === 1) {
        return ask({ type: "submitBegin", url: IFRAME_URL }, atsSender(7, 1)).then(() => {
          throw new Error("The message port closed before a response was received.");
        });
      }
      if (m.type === "checkConfirm") return { confirmed: true };
      return undefined;
    };

    const submitPromise = ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    await new Promise(r => setTimeout(r, 20));
    await ask({ type: "frameReady" }, atsSender(7, 1, "https://boards.greenhouse.io/embed/thanks"));
    expect(await submitPromise).toEqual({ sent: true });
    // Only frame 1 received submitPage; frame 0 was never asked and frame 1 was never retried.
    expect(submitFramesSent()).toEqual([1]);
  });

  test("a stale form flag (the recorded frame has no submit control) falls back to the whole tab", async () => {
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    await ask({ type: "frameReady" }, topSender(7));
    await ask({ type: "frameReady" }, atsSender(7, 1));

    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "fill") {
        if (frameId === 0) return { outcomes: [], exit: "no_fields", fields: 0 };
        if (frameId === 1) return { outcomes: [{ label: "Email", filled: true }], exit: "done", fields: 1 };
      }
      return undefined;
    };
    await ask({ type: "fillRun", tabId: 7 }, {});

    // The submit control now lives in frame 0 (the form moved after Fill); frame 1, still flagged, has none and began no attempt.
    tabSent = [];
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") return frameId === 0 ? { sent: true } : { sent: false, code: "controls", noAttempt: true };
      return undefined;
    };
    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toEqual({ sent: true });
    expect(submitFramesSent()[0]).toBe(1);
    expect(submitFramesSent()).toContain(0);
  });

  test("a targeted form frame blocked on its own gate is reported, not bypassed", async () => {
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    await ask({ type: "frameReady" }, topSender(7));
    await ask({ type: "frameReady" }, atsSender(7, 1));

    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "fill") {
        if (frameId === 0) return { outcomes: [], exit: "no_fields", fields: 0 };
        if (frameId === 1) return { outcomes: [{ label: "Email", filled: true }], exit: "done", fields: 1 };
      }
      return undefined;
    };
    await ask({ type: "fillRun", tabId: 7 }, {});

    tabSent = [];
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") return frameId === 1 ? { sent: false, code: "audit", detail: "1 required field is still missed." } : { sent: true };
      return undefined;
    };
    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toMatchObject({ sent: false, code: "audit" });
    expect(submitFramesSent()).toEqual([1]);
  });

  test("top-level navigation resets recorded form-frame flags so stale frame IDs do not carry across postings", async () => {
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    await ask({ type: "frameReady" }, topSender(7));
    await ask({ type: "frameReady" }, atsSender(7, 1));

    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "fill") {
        if (frameId === 0) return { outcomes: [], exit: "no_fields", fields: 0 };
        if (frameId === 1) return { outcomes: [{ label: "Email", filled: true }], exit: "done", fields: 1 };
      }
      return undefined;
    };
    await ask({ type: "fillRun", tabId: 7 }, {});

    // Top-level navigation clears frameRegistry (including hasForm).
    for (const cb of updatedCbs) cb(7, { status: "loading", url: NEXT_POSTING_URL });
    await new Promise(r => setTimeout(r, 10));

    tabsById = [{ id: 7, url: NEXT_POSTING_URL }];
    await ask({ type: "frameReady" }, topSender(7, NEXT_POSTING_URL));
    await ask({ type: "frameReady" }, atsSender(7, 1, "https://boards.greenhouse.io/embed/job_app?for=acme&token=99"));

    tabSent = [];
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage") return frameId === 0 ? { sent: true } : { sent: false, code: "controls" };
      return undefined;
    };

    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toEqual({ sent: true });
    expect(submitFramesSent().sort((a, b) => (a ?? 0) - (b ?? 0))).toEqual([0, 1]);
  });

  test("a later fill returning no_fields clears a frame's stale form flag", async () => {
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    await ask({ type: "frameReady" }, topSender(7));
    await ask({ type: "frameReady" }, atsSender(7, 1));

    let frame1HasFields = true;
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "fill") {
        if (frameId === 0) return { outcomes: [], exit: "no_fields", fields: 0 };
        if (frameId === 1) {
          return frame1HasFields
            ? { outcomes: [{ label: "Email", filled: true }], exit: "done", fields: 1 }
            : { outcomes: [], exit: "no_fields", fields: 0 };
        }
      }
      if (m.type === "submitPage") return frameId === 0 ? { sent: true } : { sent: false, code: "controls" };
      return undefined;
    };

    await ask({ type: "fillRun", tabId: 7 }, {});
    frame1HasFields = false;
    await ask({ type: "fillRun", tabId: 7 }, {});

    tabSent = [];
    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toEqual({ sent: true });
    expect(submitFramesSent().sort((a, b) => (a ?? 0) - (b ?? 0))).toEqual([0, 1]);
  });

  test("a stale form flag whose frame now answers empty falls back to the whole tab and logs one tab-level controls block", async () => {
    // Cross-lane (#661 targeting x #665 empty frames): the recorded form frame re-rendered away and answers empty. The
    // targeted pass is stale, so the whole tab is asked; every frame is empty, so exactly one blocked(controls: 0) report.
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    await ask({ type: "frameReady" }, topSender(7));
    await ask({ type: "frameReady" }, atsSender(7, 1));
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "fill") {
        if (frameId === 0) return { outcomes: [], exit: "no_fields", fields: 0 };
        if (frameId === 1) return { outcomes: [{ label: "Email", filled: true }], exit: "done", fields: 1 };
      }
      return undefined;
    };
    await ask({ type: "fillRun", tabId: 7 }, {});

    tabSent = [];
    nativeSent = [];
    tabReply = (_tabId, msg) => {
      if ((msg as { type?: string }).type !== "submitPage") return undefined;
      return { sent: false, code: "controls", detail: "Expected one submit control, found none.", empty: true, noAttempt: true };
    };
    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toEqual({ sent: false, code: "controls", detail: "Expected one submit control, found none." });
    expect(submitFramesSent()[0]).toBe(1);
    expect(submitFramesSent()).toContain(0);
    for (let i = 0; i < 100 && fillReports().length < 1; i++) await new Promise(r => setTimeout(r, 10));
    await new Promise(r => setTimeout(r, 30));
    expect(fillReports()).toHaveLength(1);
    expect(fillReports()[0]!.report).toMatchObject({ trigger: "submit", submit: { outcome: "blocked", gate: "controls", controls: 0 } });
  });

  test("a targeted form frame that sent is never followed by a whole-tab submit, even when another frame answers empty", async () => {
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    await ask({ type: "frameReady" }, topSender(7));
    await ask({ type: "frameReady" }, atsSender(7, 1));
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "fill") {
        if (frameId === 0) return { outcomes: [], exit: "no_fields", fields: 0 };
        if (frameId === 1) return { outcomes: [{ label: "Email", filled: true }], exit: "done", fields: 1 };
      }
      return undefined;
    };
    await ask({ type: "fillRun", tabId: 7 }, {});

    tabSent = [];
    nativeSent = [];
    let frame1Clicks = 0;
    tabReply = (_tabId, msg, frameId) => {
      if ((msg as { type?: string }).type !== "submitPage") return undefined;
      if (frameId === 1) { frame1Clicks++; return { sent: true }; }
      return { sent: false, code: "controls", detail: "Expected one submit control, found none.", empty: true };
    };
    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toEqual({ sent: true });
    expect(frame1Clicks).toBe(1);
    expect(submitFramesSent()).toEqual([1]);
    await new Promise(r => setTimeout(r, 30));
    expect(fillReports().filter(r => (r.report as { submit?: { outcome?: string } }).submit?.outcome === "blocked")).toHaveLength(0);
  });
  test("a targeted frame whose attempt aborted after submitBegin is reported and no other frame is asked to submit", async () => {
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    await ask({ type: "frameReady" }, topSender(7));
    await ask({ type: "frameReady" }, atsSender(7, 1));
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "fill") {
        if (frameId === 0) return { outcomes: [], exit: "no_fields", fields: 0 };
        if (frameId === 1) return { outcomes: [{ label: "Email", filled: true }], exit: "done", fields: 1 };
      }
      return undefined;
    };
    await ask({ type: "fillRun", tabId: 7 }, {});

    tabSent = [];
    let frame0Clicks = 0;
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type !== "submitPage") return undefined;
      if (frameId === 1) {
        // The SPA moved on while submitBegin was pending: the frame lifts its own pending record and aborts.
        return ask({ type: "submitBegin", url: IFRAME_URL }, atsSender(7, 1)).then(async b => {
          const began = b as { attemptId?: string };
          await ask({ type: "submitClear", abort: true, ...(began.attemptId ? { attemptId: began.attemptId } : {}) }, atsSender(7, 1));
          return { sent: false, code: "controls", detail: "The page changed before submitting." };
        });
      }
      frame0Clicks++;
      return { sent: true };
    };
    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toMatchObject({ sent: false, code: "controls", detail: "The page changed before submitting." });
    expect(frame0Clicks).toBe(0);
    expect(submitFramesSent()).toEqual([1]);
  });

  test("a stale form flag asks only the frames not asked yet, so the flagged frame runs Submit once", async () => {
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    await ask({ type: "frameReady" }, topSender(7));
    await ask({ type: "frameReady" }, atsSender(7, 1));
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "fill") {
        if (frameId === 0) return { outcomes: [], exit: "no_fields", fields: 0 };
        if (frameId === 1) return { outcomes: [{ label: "Email", filled: true }], exit: "done", fields: 1 };
      }
      return undefined;
    };
    await ask({ type: "fillRun", tabId: 7 }, {});

    tabSent = [];
    const asked: Record<number, number> = {};
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type !== "submitPage") return undefined;
      asked[frameId] = (asked[frameId] ?? 0) + 1;
      // Frame 1 keeps a filled field but its submit control moved to frame 0; frame 1 logs its own blocked report.
      return frameId === 0 ? { sent: true } : { sent: false, code: "controls", noAttempt: true };
    };
    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toEqual({ sent: true });
    expect(asked).toEqual({ 0: 1, 1: 1 });
    expect(submitFramesSent()).toEqual([1, 0]);
  });

  test("a fill reply from a document its frame replaced before the fill settled does not flag the new document", async () => {
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    await ask({ type: "frameReady" }, topSender(7));
    await ask({ type: "frameReady" }, atsSender(7, 1));
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "fill") {
        if (frameId === 0) return { outcomes: [], exit: "no_fields", fields: 0 };
        // Frame 1 answers for its old document, which then reloads and registers again before the fill settles.
        if (frameId === 1) {
          return ask({ type: "frameReady" }, atsSender(7, 1, "https://boards.greenhouse.io/embed/job_app?for=acme&token=43"))
            .then(() => ({ outcomes: [{ label: "Email", filled: true }], exit: "done", fields: 1 }));
        }
      }
      return undefined;
    };
    await ask({ type: "fillRun", tabId: 7 }, {});
    const persistedFrames = sessionData["vani.frames"] as Record<string, { hasForm?: Record<string, boolean> }>;
    expect(persistedFrames["7"]?.hasForm?.["1"]).toBeUndefined();

    // A later fill answered by the document now in frame 1 records it.
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "fill") {
        if (frameId === 0) return { outcomes: [], exit: "no_fields", fields: 0 };
        if (frameId === 1) return { outcomes: [{ label: "Email", filled: true }], exit: "done", fields: 1 };
      }
      return undefined;
    };
    await ask({ type: "fillRun", tabId: 7 }, {});
    const again = sessionData["vani.frames"] as Record<string, { hasForm?: Record<string, boolean> }>;
    expect(again["7"]?.hasForm).toEqual({ "1": true });
  });

  test("runTabSubmit runs auditTab before submitPage and blocks when a cross-origin frame reports missed fields", async () => {
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    await ask({ type: "frameReady" }, topSender(7));
    await ask({ type: "frameReady" }, atsSender(7, 1));
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "scan") {
        if (frameId === 0) {
          return { fields: 0, matched: 0, host: "careers.acme.com", disabled: false, audit: { totalFields: 0, missedCount: 0, missed: [], fileMissing: false, isReadyToSubmit: true } };
        }
        return {
          fields: 2,
          matched: 1,
          host: "boards.greenhouse.io",
          disabled: false,
          audit: {
            totalFields: 2,
            missedCount: 1,
            missed: [{ id: "missed-0", label: "Resume", kind: "file", reason: "unattached_file", description: "Required file Resume is not attached.", refIndex: 0 }],
            fileMissing: true,
            isReadyToSubmit: false,
          },
        };
      }
      if (m.type === "submitPage") return { sent: true };
      return undefined;
    };

    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toMatchObject({ sent: false, code: "audit" });
    expect(submitFramesSent()).toEqual([]);
  });

  test("runTabSubmit blocks submitPage when any cross-origin frame has visible errorBanners and never leaks banner text into FillReport", async () => {
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    await ask({ type: "frameReady" }, topSender(7));
    await ask({ type: "frameReady" }, atsSender(7, 1));
    const secretBanner = "Phone 415-555-0199 for jane.secret@example.com is invalid";
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "scan") {
        if (frameId === 0) {
          return { fields: 0, matched: 0, host: "careers.acme.com", disabled: false, audit: { totalFields: 0, missedCount: 0, missed: [], fileMissing: false, isReadyToSubmit: true } };
        }
        return {
          fields: 1,
          matched: 1,
          host: "boards.greenhouse.io",
          disabled: false,
          audit: { totalFields: 1, missedCount: 0, missed: [], fileMissing: false, errorBanners: [secretBanner], isReadyToSubmit: false },
        };
      }
      if (m.type === "submitPage") return { sent: true };
      return undefined;
    };

    nativeSent = [];
    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toMatchObject({ sent: false, code: "audit" });
    expect(submitFramesSent()).toEqual([]);
    await new Promise(r => setTimeout(r, 20));
    const reports = nativeSent.filter(m => m.op === "fillReport");
    expect(reports.length).toBe(1);
    const serialized = JSON.stringify(reports[0]);
    expect(serialized).not.toContain("415-555-0199");
    expect(serialized).not.toContain("jane.secret@example.com");
  });

  test("runTabSubmit fails closed when any frame fails to answer auditTab (r.failed.length > 0)", async () => {
    tabsById = [{ id: 7, url: WRAPPER_URL }];
    await ask({ type: "frameReady" }, topSender(7));
    await ask({ type: "frameReady" }, atsSender(7, 1));
    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "scan") {
        if (frameId === 0) {
          return { fields: 0, matched: 0, host: "careers.acme.com", disabled: false, audit: { totalFields: 0, missedCount: 0, missed: [], fileMissing: false, isReadyToSubmit: true } };
        }
        return { error: "cross-origin frame stalled" };
      }
      if (m.type === "submitPage") return { sent: true };
      return undefined;
    };

    nativeSent = [];
    const res = await ask({ type: "submitPage", armed: true, tabId: 7 }, {});
    expect(res).toMatchObject({ sent: false, code: "audit" });
    expect((res as { detail?: string }).detail).toContain("did not answer");
    expect(submitFramesSent()).toEqual([]);
    await new Promise(r => setTimeout(r, 20));
    const reports = nativeSent.filter(m => m.op === "fillReport");
    expect(reports.length).toBe(1);
    expect(reports[0]!.report).toMatchObject({
      trigger: "submit",
      submit: { outcome: "blocked", gate: "audit" },
      rows: [{ reason: "frame_no_answer" }],
    });
  });
});
