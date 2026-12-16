// The background worker over a Mac app that holds the answer bank and has stopped answering: every check that reads
// the owner's disabled list fails closed (capture and fill reports for the page are skipped), every write is refused
// with an error, and getBank answers an error the page turns into Fill's no_bank exit. An install that never reached
// the Mac app keeps its browser bank. Its own harness: the background registers its listener once per load.
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import type { FillReport } from "../src/fillreportwire";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
let local: Record<string, unknown> = {};
let localSets: Array<Record<string, unknown>> = [];
let nativeSent: Array<Record<string, unknown>> = [];
let hostGone = false;
let disabledHosts: string[] = [];
let macAnswers: Record<string, unknown> = {};

function row(key: string, value: string): Record<string, unknown> {
  return { key, labels: [key], kind: "text", value: [value], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-05-01T00:00:00Z", review: false };
}

function host(m: Record<string, unknown>): unknown {
  switch (m.op) {
    case "ping": return { ok: true, protocol: 1, rev: 1 };
    case "get": return { rev: 1, bank: { version: 1, answers: macAnswers, settings: { captureSelfId: false, disabledHosts } } };
    case "fillReport": return { ok: true };
    case "log": return { ok: true };
    default: return { error: "unknown op" };
  }
}

beforeAll(async () => {
  const on = { addListener() {} };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendNativeMessage(_app: string, m: Record<string, unknown>, cb: (r: unknown) => void) {
        nativeSent.push(m);
        const runtime = (g.chrome as { runtime: { lastError?: { message: string } } }).runtime;
        if (hostGone) {
          runtime.lastError = { message: "host not found" };
          cb(undefined);
          runtime.lastError = undefined;
          return;
        }
        queueMicrotask(() => cb(JSON.parse(JSON.stringify(host(m)))));
      },
      connectNative() { throw new Error("no host"); },
      getURL: (p: string) => "chrome-extension://testextensionidxxxxxxxxxxxxxxxx/" + p,
      getManifest: () => ({ version: "9.8.7" }),
      lastError: undefined,
    },
    storage: {
      local: {
        get: async (k: string | string[]) => Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in local).map(x => [x, local[x]])),
        set: async (items: Record<string, unknown>) => { localSets.push(items); local = { ...local, ...items }; },
        remove: async (k: string | string[]) => { for (const x of Array.isArray(k) ? k : [k]) delete local[x]; },
      },
      session: undefined,
    },
    tabs: { onUpdated: on, onRemoved: on, query: async () => [], get: async () => { throw new Error("No tab"); }, sendMessage: async () => undefined },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: on },
  };
  await import("../src/background.ts?bank-unreachable-bg");
});
afterAll(async () => {
  // The store module is shared by every test file in this process: leave it believing the Mac app is gone, with no
  // record of a move in a storage area that is about to be replaced.
  hostGone = true;
  local = {};
  await ask({ type: "getBank", fresh: true }, {});
  g.chrome = saved.chrome;
  g.browser = saved.browser;
});
beforeEach(async () => {
  nativeSent = [];
  localSets = [];
  disabledHosts = [];
  macAnswers = { city: row("city", "Berlin") };
  // A failed native call ends the 30 s in which the last ping is trusted, so each test starts from a fresh ping.
  hostGone = true;
  await ask({ type: "getBank", fresh: true }, {});
  hostGone = false;
  local = {};
  nativeSent = [];
  localSets = [];
});

// eslint-disable-next-line @typescript-eslint/no-explicit-any
async function ask(msg: unknown, sender: object): Promise<any> {
  let reply: unknown;
  let done: () => void = () => undefined;
  const answered = new Promise<void>(r => { done = r; });
  listener!(msg, sender, r => { reply = r; done(); });
  await Promise.race([answered, new Promise(r => setTimeout(r, 2000))]);
  return reply;
}
const settle = (): Promise<void> => new Promise(r => setTimeout(r, 60));
const until = async (cond: () => boolean, ms = 1000): Promise<void> => {
  const end = Date.now() + ms;
  while (!cond() && Date.now() < end) await new Promise(r => setTimeout(r, 5));
};
// eslint-disable-next-line @typescript-eslint/no-explicit-any
const reports = (): Array<Record<string, any>> => nativeSent.filter(m => m.op === "fillReport");
const page = { tab: { id: 3, url: "https://jobs.example/apply" }, frameId: 0, url: "https://jobs.example/apply" };
const popup = {};
const report: FillReport = {
  v: 1, trigger: "fill", exit: "done", portal: "other",
  scan: { fields: 1, capped: false, nodesCapped: false, unread: 0 }, filled: 1, rowsDropped: 0, rows: [],
};
const field = { label: "Preferred name", name: "pn", kind: "text", value: ["Sam"], options: [], required: false, autocomplete: "", automationId: "" };

/** Talk to the Mac app once (the move to it is recorded), then lose it. */
async function migratedThenGone(): Promise<void> {
  const r = await ask({ type: "getBank", fresh: true }, popup);
  expect(r.mode).toBe("mac-app");
  hostGone = true;
  await ask({ type: "getBank", fresh: true }, popup); // ends the trusted window
}

describe("a migrated install whose Mac app does not answer", () => {
  test("getBank answers an error, never an empty browser bank", async () => {
    await migratedThenGone();
    for (const sender of [page, popup]) {
      for (const fresh of [true, false]) {
        const r = await ask(fresh ? { type: "getBank", fresh: true } : { type: "getBank" }, sender);
        expect(r.bank).toBeUndefined();
        expect(r.mode).toBeUndefined();
        expect(typeof r.error).toBe("string");
      }
    }
    expect(local.vaniBank).toBeUndefined();
  });

  test("a page's capture is refused because the disabled list cannot be read, and nothing is written", async () => {
    await migratedThenGone();
    const r = await ask({ type: "capture", fields: [field] }, page);
    expect(r).toMatchObject({ code: "bank_unreadable" });
    expect(local.vaniBank).toBeUndefined();
    expect(localSets.some(s => "vaniBank" in s)).toBe(false);
  });

  test("a capture from the popup, an edit, a delete and a settings change are errors, not quiet no-ops in the browser", async () => {
    await migratedThenGone();
    const replies = [
      await ask({ type: "capture", host: "vani-basics", fields: [field] }, popup),
      await ask({ type: "editAnswer", key: "city", value: ["Paris"] }, popup),
      await ask({ type: "deleteAnswer", key: "city" }, popup),
      await ask({ type: "setSettings", settings: { disabledHosts: ["jobs.example"] } }, popup),
    ];
    for (const r of replies) {
      expect(typeof r?.error).toBe("string");
      expect(r.ok).toBeUndefined();
    }
    expect(local.vaniBank).toBeUndefined();
    expect(localSets.some(s => "vaniBank" in s)).toBe(false);
  });

  test("fill counts are reported as not saved", async () => {
    await migratedThenGone();
    expect(await ask({ type: "filled", keys: ["city"] }, page)).toEqual({ ok: false, error: "fill counts were not saved" });
    expect(local.vaniBank).toBeUndefined();
  });

  test("a fill report for a site whose disabled list cannot be read is skipped, not counted as one that was allowed", async () => {
    // Deliver one report first so the count of undelivered ones starts at zero.
    expect(await ask({ type: "fillReport", report }, page)).toEqual({ ok: true });
    await until(() => reports().length === 1);
    expect(reports()).toHaveLength(1);
    // The owner turned Vani off for this site in the Mac app; then the Mac app stops answering.
    disabledHosts = ["jobs.example"];
    await migratedThenGone();
    expect(await ask({ type: "fillReport", report }, page)).toEqual({ ok: true });
    await settle();
    // Back: the next report for another site carries how many were lost. The disabled site's report is not among them.
    hostGone = false;
    disabledHosts = [];
    nativeSent = [];
    const other = { tab: { id: 4, url: "https://other.example/apply" }, frameId: 0, url: "https://other.example/apply" };
    expect(await ask({ type: "fillReport", report }, other)).toEqual({ ok: true });
    await until(() => reports().length === 1);
    expect(reports()).toHaveLength(1);
    expect(reports()[0]!.meta).toMatchObject({ host: "other.example", dropped: 0 });
  });

  test("after a background restart the record of the move is still there: getBank is still an error", async () => {
    // What the store reads after a restart is chrome.storage.local alone; this worker's memory plays no part.
    local = { vaniBankHome: "mac-app" };
    hostGone = true;
    const r = await ask({ type: "getBank", fresh: true }, page);
    expect(r.bank).toBeUndefined();
    expect(typeof r.error).toBe("string");
  });
});

describe("an install that never reached the Mac app", () => {
  test("getBank serves the browser bank and capture writes there, as before", async () => {
    hostGone = true;
    local = { vaniBank: { version: 1, answers: { own: row("own", "mine") }, settings: { captureSelfId: false, disabledHosts: [] } } };
    const r = await ask({ type: "getBank", fresh: true }, page);
    expect(r.mode).toBe("browser");
    expect(Object.keys(r.bank.answers)).toEqual(["own"]);
    const c = await ask({ type: "capture", fields: [field] }, page);
    expect(c.error).toBeUndefined();
    expect(Object.keys((local.vaniBank as { answers: object }).answers).length).toBeGreaterThan(1);
  });

  test("a site disabled in the browser bank still refuses capture and drops reports", async () => {
    hostGone = true;
    local = { vaniBank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: ["jobs.example"] } } };
    expect(await ask({ type: "capture", fields: [field] }, page)).toMatchObject({ code: "host_disabled" });
    expect(await ask({ type: "fillReport", report }, page)).toEqual({ ok: true });
    await settle();
    expect(reports()).toHaveLength(0);
  });
});
