// Tests for WebNavigation frame lifecycle tracking and alarm-backed submit locks in background.ts:
// - Cross-origin ATS iframe redirects (matched ATS host and unmatched off-origin confirmation URL)
// - Filtering webNavigation events by the submitting frameId (ignoring unrelated third-party iframes)
// - onHistoryStateUpdated and onErrorOccurred handling
// - URL-only confirmation guarded by actual URL change from recorded submit URL
// - MV3 service worker suspension/restart recovery via chrome.alarms.onAlarm and multi-frame checkConfirm fan-out
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { SUBMIT_REDIRECT_WAIT_MS, type SubmitRecord } from "../src/submit";

type MsgListener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
type NavCb = (details: { tabId: number; frameId: number; url: string; error?: string }) => void;
type AlarmCb = (alarm: { name: string; scheduledTime?: number }) => void;
type UpdatedCb = (tabId: number, info: { status?: string; url?: string }) => void;
type RemovedCb = (tabId: number) => void;

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser, now: Date.now };

let listener: MsgListener | undefined;
let clearFindCache: () => void = () => undefined;
let submitTrackerRef: {
  get(tabId: number | undefined): Promise<SubmitRecord | null>;
  clear(tabId: number | undefined): Promise<void>;
} | undefined;

let sessionData: Record<string, unknown> = {};
let nativeSent: Array<Record<string, unknown>> = [];
let nativeReply: (m: Record<string, unknown>) => unknown = () => ({ found: false });
let tabSent: Array<{ tabId: number; msg: unknown; frameId: number | undefined }> = [];
let tabReply: (tabId: number, msg: unknown, frameId: number) => unknown = () => undefined;
let tabsById: Array<{ id: number; url?: string }> = [];
let createdAlarms: Array<{ name: string; info: { when?: number; delayInMinutes?: number } }> = [];
let clearedAlarms: string[] = [];

const navCompletedCbs: NavCb[] = [];
const navHistoryCbs: NavCb[] = [];
const navErrorCbs: NavCb[] = [];
const alarmCbs: AlarmCb[] = [];
const updatedCbs: UpdatedCb[] = [];
const removedCbs: RemovedCb[] = [];

let clock = 20_000_000;
const EXT = "chrome-extension://testextensionidxxxxxxxxxxxxxxxx/";

beforeAll(async () => {
  const on = { addListener() {} };
  g.browser = undefined;
  Date.now = () => clock;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: MsgListener) { listener = cb; } },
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
      query: async () => [],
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
    webNavigation: {
      onCompleted: { addListener(cb: NavCb) { navCompletedCbs.push(cb); } },
      onHistoryStateUpdated: { addListener(cb: NavCb) { navHistoryCbs.push(cb); } },
      onErrorOccurred: { addListener(cb: NavCb) { navErrorCbs.push(cb); } },
    },
    alarms: {
      create: async (name: string, info: { when?: number; delayInMinutes?: number }) => {
        createdAlarms.push({ name, info });
      },
      clear: async (name: string) => {
        clearedAlarms.push(name);
        return true;
      },
      onAlarm: { addListener(cb: AlarmCb) { alarmCbs.push(cb); } },
    },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: on },
  };
  const bg = await import("../src/background.ts?webnav-submit-bg");
  clearFindCache = bg.findCache.clear;
  submitTrackerRef = bg.submitTracker;
});

afterAll(() => {
  g.chrome = saved.chrome;
  g.browser = saved.browser;
  Date.now = saved.now;
});

beforeEach(async () => {
  sessionData = {};
  nativeSent = [];
  tabSent = [];
  tabsById = [];
  createdAlarms = [];
  clearedAlarms = [];
  nativeReply = () => ({ found: false });
  tabReply = () => undefined;
  clearFindCache();
  await submitTrackerRef?.clear(21);
  await submitTrackerRef?.clear(22);
  await new Promise(r => setTimeout(r, 5));
});

function ask(msg: unknown, sender: object = {}): Promise<unknown> {
  return new Promise(resolve => { listener!(msg, sender, r => resolve(r)); });
}

const jobMarks = () => nativeSent.filter(m => m.op === "jobMark");

describe("manifest webNavigation and alarms permissions", () => {
  test("manifest.json declares webNavigation and alarms permissions", () => {
    const manifest = JSON.parse(readFileSync(join(import.meta.dir, "../static/manifest.json"), "utf8")) as {
      permissions: string[];
    };
    expect(manifest.permissions).toContain("webNavigation");
    expect(manifest.permissions).toContain("alarms");
  });
});

describe("WebNavigation frame lifecycle and alarm-backed submit locks", () => {
  const HOST_URL = "https://careers.acme.example/jobs/engineer";
  const IFRAME_APPLY_URL = "https://boards.greenhouse.io/embed/job_app?for=acme&token=42";
  const IFRAME_NORMALIZED_URL = "https://boards.greenhouse.io/acme/jobs/42";
  const OFF_ORIGIN_CONFIRM_URL = "https://employer-thanks.example/careers/thank-you";
  const ATS_CONFIRM_URL = "https://boards.greenhouse.io/embed/job_app/confirmation?token=42";

  const TRACKED = {
    found: true,
    url: IFRAME_NORMALIZED_URL,
    matches: 1,
    job: { key: "gh:acme:42", company: "Acme", title: "Staff Engineer", status: "digested", matchedOn: "url", row: null },
  };

  test("cross-origin ATS iframe redirecting to an unmatched off-origin confirmation URL confirms via webNavigation.onCompleted without auto-marking", async () => {
    tabsById = [{ id: 21, url: HOST_URL }];
    nativeReply = m => (m.op === "jobFind" && m.url === IFRAME_NORMALIZED_URL ? TRACKED : { found: false });

    const topSender = { tab: { id: 21, url: HOST_URL }, frameId: 0, url: HOST_URL, origin: "https://careers.acme.example" };
    const iframeSender = { tab: { id: 21, url: HOST_URL }, frameId: 4, url: IFRAME_APPLY_URL, origin: "https://boards.greenhouse.io" };
    await ask({ type: "frameReady" }, topSender);
    await ask({ type: "frameReady" }, iframeSender);

    tabReply = (_tabId, msg, frameId) => {
      const m = msg as { type?: string };
      if (m.type === "submitPage" && frameId === 4) {
        return ask({ type: "submitBegin", url: IFRAME_APPLY_URL }, iframeSender).then(() => {
          throw new Error("The message port closed before a response was received.");
        });
      }
      if (m.type === "submitPage" && frameId === 0) {
        return { sent: false, code: "controls", detail: "Expected one submit control, found none." };
      }
      if (m.type === "appliedShow" && frameId === 0) return { shown: true };
      // Unmatched off-origin confirmation host has no content script.
      if (m.type === "checkConfirm") throw new Error("Could not establish connection. Receiving end does not exist.");
      return undefined;
    };

    const submitPromise = ask({ type: "submitPage", armed: true, tabId: 21 }, {});
    await new Promise(r => setTimeout(r, 20));

    // Alarm was scheduled when submit entered pending.
    expect(createdAlarms.some(a => a.name === "vani.submit.21")).toBe(true);

    // Unrelated analytics iframe (frameId: 9) reloads during submission -> MUST NOT wake waiter!
    let settledEarly = false;
    void submitPromise.then(() => { settledEarly = true; });
    for (const cb of navCompletedCbs) cb({ tabId: 21, frameId: 9, url: "https://analytics.example/pixel" });
    await new Promise(r => setTimeout(r, 25));
    expect(settledEarly).toBe(false);

    // Submitting ATS iframe (frameId: 4) completes redirect to unmatched off-origin thank-you URL.
    for (const cb of navCompletedCbs) cb({ tabId: 21, frameId: 4, url: OFF_ORIGIN_CONFIRM_URL });
    const res = await submitPromise;

    expect(res).toEqual({ sent: true });
    expect(await submitTrackerRef?.get(21)).toBeNull();
    expect(clearedAlarms).toContain("vani.submit.21");
    // Passive Mark Applied offer was requested, and jobMark was never called automatically.
    expect(tabSent.some(s => (s.msg as { type?: string }).type === "appliedShow" && s.frameId === 0)).toBe(true);
    expect(jobMarks().length).toBe(0);
    // URL confirmation succeeded before fanning out checkConfirm.
    expect(tabSent.some(s => (s.msg as { type?: string }).type === "checkConfirm")).toBe(false);
  });

  test("cross-origin ATS iframe redirecting to a matched ATS confirmation URL confirms via webNavigation.onHistoryStateUpdated", async () => {
    tabsById = [{ id: 21, url: HOST_URL }];
    nativeReply = m => (m.op === "jobFind" && m.url === IFRAME_NORMALIZED_URL ? TRACKED : { found: false });

    const iframeSender = { tab: { id: 21, url: HOST_URL }, frameId: 4, url: IFRAME_APPLY_URL, origin: "https://boards.greenhouse.io" };
    await ask({ type: "frameReady" }, iframeSender);
    expect(await ask({ type: "submitBegin", url: IFRAME_APPLY_URL }, iframeSender)).toEqual({ ok: true });

    tabReply = (_tabId, msg) => {
      if ((msg as { type?: string }).type === "appliedShow") return { shown: true };
      return undefined;
    };

    for (const cb of navHistoryCbs) cb({ tabId: 21, frameId: 4, url: ATS_CONFIRM_URL });
    await new Promise(r => setTimeout(r, 20));

    expect(await submitTrackerRef?.get(21)).toBeNull();
    expect(clearedAlarms).toContain("vani.submit.21");
    expect(jobMarks().length).toBe(0);
    const pending = await ask({ type: "appliedPending", tabId: 21 }, {}) as { offer?: { key: string } | null };
    expect(pending.offer?.key).toBe("gh:acme:42");
  });

  test("same-URL reload does NOT trigger URL-only confirmation even if URL matches looksConfirmedUrl", async () => {
    const TRICKY_URL = "https://boards.greenhouse.io/acme/jobs/42/thanks-form";
    const iframeSender = { tab: { id: 21, url: HOST_URL }, frameId: 4, url: TRICKY_URL, origin: "https://boards.greenhouse.io" };
    await ask({ type: "frameReady" }, iframeSender);
    expect(await ask({ type: "submitBegin", url: TRICKY_URL }, iframeSender)).toEqual({ ok: true });

    tabReply = (_tabId, msg) => {
      if ((msg as { type?: string }).type === "checkConfirm") return { confirmed: false };
      return undefined;
    };

    // Frame reloads the exact same URL with validation errors (checkConfirm returns false).
    for (const cb of navCompletedCbs) cb({ tabId: 21, frameId: 4, url: TRICKY_URL });
    await new Promise(r => setTimeout(r, 25));

    expect(tabSent.some(s => (s.msg as { type?: string }).type === "checkConfirm" && s.frameId === 4)).toBe(true);
    const rec = await submitTrackerRef?.get(21);
    expect(rec?.status).toBe("unconfirmed");
  });

  test("webNavigation.onErrorOccurred on the submitting frame does not confirm by URL and transitions to unconfirmed", async () => {
    const iframeSender = { tab: { id: 21, url: HOST_URL }, frameId: 4, url: IFRAME_APPLY_URL, origin: "https://boards.greenhouse.io" };
    await ask({ type: "frameReady" }, iframeSender);
    expect(await ask({ type: "submitBegin", url: IFRAME_APPLY_URL }, iframeSender)).toEqual({ ok: true });

    tabReply = (_tabId, msg) => {
      if ((msg as { type?: string }).type === "checkConfirm") return { confirmed: false };
      return undefined;
    };

    for (const cb of navErrorCbs) cb({ tabId: 21, frameId: 4, url: ATS_CONFIRM_URL, error: "net::ERR_CONNECTION_REFUSED" });
    await new Promise(r => setTimeout(r, 25));

    const rec = await submitTrackerRef?.get(21);
    expect(rec?.status).toBe("unconfirmed");
    expect(clearedAlarms).toContain("vani.submit.21");
  });

  test("MV3 service worker restart: alarm handler fans out checkConfirm to all registered frames and transitions unresolved submit to unconfirmed", async () => {
    const topSender = { tab: { id: 22, url: HOST_URL }, frameId: 0, url: HOST_URL, origin: "https://careers.acme.example" };
    const iframeSender = { tab: { id: 22, url: HOST_URL }, frameId: 6, url: IFRAME_APPLY_URL, origin: "https://boards.greenhouse.io" };
    await ask({ type: "frameReady" }, topSender);
    await ask({ type: "frameReady" }, iframeSender);

    // Submit enters pending; alarm scheduled. No in-memory pendingSubmitWaiters (simulating worker suspension/restart).
    expect(await ask({ type: "submitBegin", url: IFRAME_APPLY_URL }, iframeSender)).toEqual({ ok: true });
    expect(createdAlarms.some(a => a.name === "vani.submit.22")).toBe(true);

    // Advance clock 30 s (MV3 minimum alarm granularity, past 15 s redirect wait).
    clock += Math.max(30_000, SUBMIT_REDIRECT_WAIT_MS + 15_000);
    const checkedFrames: number[] = [];
    tabReply = (_tabId, msg, frameId) => {
      if ((msg as { type?: string }).type === "checkConfirm") {
        checkedFrames.push(frameId);
        return { confirmed: false };
      }
      return undefined;
    };

    for (const cb of alarmCbs) cb({ name: "vani.submit.22", scheduledTime: clock });
    await new Promise(r => setTimeout(r, 25));

    // checkConfirm fanned out to both top frame and registered ATS iframe.
    expect(checkedFrames.sort((a, b) => a - b)).toEqual([0, 6]);
    // Unresolved submit transitioned to unconfirmed, keeping duplicate clicks blocked.
    const rec = await submitTrackerRef?.get(22);
    expect(rec?.status).toBe("unconfirmed");
    const dup = await ask({ type: "submitPage", armed: true, tabId: 22 }, {}) as { sent: boolean; code?: string };
    expect(dup.sent).toBe(false);
    expect(dup.code).toBe("unconfirmed");
  });
});
