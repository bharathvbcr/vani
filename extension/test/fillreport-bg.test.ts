// The fill report's background and transport side: what the background takes from a page, who it believes about the
// sender, what it sends the Mac app and how it counts what it could not deliver. Its own harness: the background
// registers its listener once per load.
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { createStore } from "../src/store";
import { type FillReport, validateFillReport } from "../src/fillreportwire";
import { createPortTransport, type NativePort } from "../src/nativeport";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
const EXT = "chrome-extension://testextensionidxxxxxxxxxxxxxxxx/";
let local: Record<string, unknown> = {};
let nativeSent: Array<Record<string, unknown>> = [];
let tabsById: Array<{ id: number; url?: string }> = [];
let disabledHosts: string[] = [];
let reportReply: () => unknown = () => ({ ok: true });
let tabReply: (tabId: number, frameId: number) => unknown = () => undefined;
const SIM_OK = { available: true, split: 1, private: false, pairs: [] };
let similarReply: () => unknown = () => ({ ...SIM_OK, timing: { ms: 420, via: "oneshot" } });
let contactsReply: (req: unknown) => unknown = () => ({ found: false });
// chrome.storage.session, so the background's similar cache writes somewhere a test can slow down.
let session: Record<string, unknown> = {};
let similarSaveMs = 0;

function host(m: Record<string, unknown>): unknown {
  switch (m.op) {
    case "ping": return { ok: true, protocol: 1, rev: 1 };
    case "get": return { rev: 1, bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts } } };
    case "fillReport": return reportReply();
    case "similar": return similarReply();
    case "contacts": return contactsReply(m.request);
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
      getURL: (p: string) => EXT + p,
      getManifest: () => ({ version: "9.8.7" }),
      lastError: undefined,
    },
    storage: {
      local: {
        get: async (k: string | string[]) => Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in local).map(x => [x, local[x]])),
        set: async (items: Record<string, unknown>) => { local = { ...local, ...items }; },
        remove: async (k: string | string[]) => { for (const x of Array.isArray(k) ? k : [k]) delete local[x]; },
      },
      session: {
        get: async (k: string | string[]) => Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in session).map(x => [x, session[x]])),
        set: async (items: Record<string, unknown>) => {
          if (similarSaveMs > 0 && "vani.similarCache" in items) await new Promise(r => setTimeout(r, similarSaveMs));
          session = { ...session, ...items };
        },
        remove: async (k: string | string[]) => { for (const x of Array.isArray(k) ? k : [k]) delete session[x]; },
      },
    },
    tabs: {
      onUpdated: on,
      onRemoved: on,
      query: async () => [],
      get: async (id: number) => { const t = tabsById.find(x => x.id === id); if (!t) throw new Error("No tab"); return t; },
      sendMessage: async (tabId: number, _msg: unknown, opts?: { frameId?: number }) => tabReply(tabId, opts?.frameId ?? 0),
    },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: on },
  };
  await import("../src/background.ts?fillreport-bg");
});
let hostGone = false;
afterAll(async () => {
  // The store module is shared by every test file in this process: leave it believing the Mac app is gone.
  hostGone = true;
  await ask({ type: "getBank", fresh: true }, {});
  g.chrome = saved.chrome;
  g.browser = saved.browser;
});
beforeEach(async () => {
  nativeSent = []; tabsById = []; disabledHosts = []; reportReply = () => ({ ok: true }); tabReply = () => undefined;
  similarReply = () => ({ ...SIM_OK, timing: { ms: 420, via: "oneshot" } });
  contactsReply = () => ({ found: false });
  similarSaveMs = 0;
  const bg = await import("../src/background.ts?fillreport-bg");
  await bg.similarCache.clear();
  await bg.sessionContacts.clear();
});

async function ask(msg: unknown, sender: object): Promise<unknown> {
  let reply: unknown;
  let done: () => void = () => undefined;
  const answered = new Promise<void>(r => { done = r; });
  listener!(msg, sender, r => { reply = r; done(); });
  await Promise.race([answered, new Promise(r => setTimeout(r, 2000))]);
  return reply;
}
const until = async (cond: () => boolean, ms = 1000): Promise<void> => {
  const end = Date.now() + ms;
  while (!cond() && Date.now() < end) await new Promise(r => setTimeout(r, 5));
};
const reports = (): Array<Record<string, any>> => nativeSent.filter(m => m.op === "fillReport");
const settle = (): Promise<void> => new Promise(r => setTimeout(r, 60));

const report: FillReport = {
  v: 1, trigger: "fill", exit: "done", portal: "other",
  scan: { fields: 3, capped: false, nodesCapped: false, unread: 0 }, filled: 2, rowsDropped: 0,
  rows: [{ reason: "no_match", kind: "text", widget: "native", cls: "standard", label: "Pronouns", name: "pn", automationId: "", autocomplete: "", required: false, options: 0 }],
};
const top = { tab: { id: 3, url: "https://jobs.example/apply" }, frameId: 0, url: "https://jobs.example/apply" };
const sub = { tab: { id: 3, url: "https://top.example/page" }, frameId: 2, url: "https://ats.example/form" };

describe("fillReport message", () => {
  test("the report is stamped from the browser's sender and the manifest, never from the page", async () => {
    const forged = { type: "fillReport", report, host: "evil.example", topHost: "evil.example", version: "6.6.6", build: "forged", meta: { host: "evil.example" } };
    expect(await ask(forged, sub)).toEqual({ ok: true });
    await until(() => reports().length === 1);
    expect(reports()).toHaveLength(1);
    expect(reports()[0]!.meta).toEqual({ host: "ats.example", topHost: "top.example", version: "9.8.7", build: "", dropped: 0 });
    expect(reports()[0]!.report).toEqual(report);
  });

  test("a top frame names itself as both hosts", async () => {
    await ask({ type: "fillReport", report }, top);
    await until(() => reports().length === 1);
    expect(reports()[0]!.meta).toMatchObject({ host: "jobs.example", topHost: "jobs.example" });
  });

  test("the popup is refused by sender policy and nothing is sent", async () => {
    const r = await ask({ type: "fillReport", report }, {});
    expect(r).toMatchObject({ code: "bad_request" });
    await settle();
    expect(reports()).toHaveLength(0);
  });

  test("an invalid report is refused before anything is asked of the Mac app", async () => {
    for (const bad of [{ ...report, v: 2 }, { ...report, trigger: "nope" }, { ...report, rows: "x" }, { ...report, extra: 1 }, null, 7]) {
      const r = await ask({ type: "fillReport", report: bad }, top);
      expect(r).toHaveProperty("error");
    }
    await settle();
    expect(reports()).toHaveLength(0);
  });

  test("a sender whose host cannot be read is refused", async () => {
    const r = await ask({ type: "fillReport", report }, { tab: { id: 3 }, frameId: 0 });
    expect(r).toMatchObject({ code: "bad_request" });
    await settle();
    expect(reports()).toHaveLength(0);
  });

  test("a report from a disabled site is dropped silently: ok reply, nothing sent", async () => {
    disabledHosts = ["JOBS.example"];
    expect(await ask({ type: "fillReport", report }, top)).toEqual({ ok: true });
    disabledHosts = ["top.example"]; // the tab's host governs a subframe too
    expect(await ask({ type: "fillReport", report }, sub)).toEqual({ ok: true });
    await settle();
    expect(reports()).toHaveLength(0);
  });
});

describe("fill fan-out frames that did not answer", () => {
  test("each failed frame yields one frame_no_answer report with the frame's own host", async () => {
    const A = { tab: { id: 40 }, url: "https://top.example/page" };
    await ask({ type: "frameReady" }, { ...A, frameId: 0 });
    await ask({ type: "frameReady" }, { ...A, frameId: 2, url: "https://ats.example/form" });
    tabsById = [{ id: 40, url: "https://top.example/page" }];
    tabReply = (_t, frameId) => (frameId === 0 ? { outcomes: [] } : undefined);
    await ask({ type: "fillRun", tabId: 40 }, {});
    await until(() => reports().length >= 1);
    await settle();
    expect(reports()).toHaveLength(1);
    const sent = reports()[0]!;
    expect(sent.meta).toMatchObject({ host: "ats.example", topHost: "top.example" });
    expect(validateFillReport(sent.report)).toEqual(sent.report);
    expect(sent.report).toMatchObject({ trigger: "frames", exit: "done", portal: "other", filled: 0, rowsDropped: 0 });
    expect(sent.report.rows).toEqual([{ reason: "frame_no_answer", kind: "", widget: "", cls: "standard", label: "", name: "", automationId: "", autocomplete: "", required: false, options: 0 }]);
  });

  test("at most ten reports per fill", async () => {
    const A = { tab: { id: 41 }, url: "https://top.example/page" };
    for (let f = 0; f < 30; f++) await ask({ type: "frameReady" }, { ...A, frameId: f });
    tabsById = [{ id: 41, url: "https://top.example/page" }];
    await ask({ type: "fillRun", tabId: 41 }, {});
    await settle();
    await settle();
    expect(reports().length).toBeLessThanOrEqual(10);
    expect(reports().length).toBeGreaterThan(0);
  });
});

describe("the meaning check's native timing", () => {
  const timedReport: FillReport = { ...report, ms: { total: 5000, firstWrite: 900, bank: 100, scan: 20, meaning: 2100, contacts: 0, choose: 0, rounds: [] }, calls: { contacts: 0, choose: 0, similar: 2 } };
  const sim = (texts = ["Notice period", "When can you start"]) => ({ type: "similar", texts, split: 1, private: false, minCos: 0.95 });

  test("each call's native time joins the fill report of its frame; a cached reply is reported as cached; the page never sees timing", async () => {
    const first = await ask(sim(), top);
    expect(first).toEqual(SIM_OK);
    const again = await ask(sim(), top); // the same request: answered by the background's cache
    expect(again).toEqual(SIM_OK);
    expect(nativeSent.filter(m => m.op === "similar")).toHaveLength(1);
    await ask({ type: "fillReport", report: timedReport }, top);
    await until(() => reports().length === 1);
    const calls = reports()[0]!.report.ms.similar as Array<Record<string, unknown>>;
    expect(calls.map(c => c.via)).toEqual(["oneshot", "cache"]);
    expect(calls[0]).toMatchObject({ native: 420 });
    expect(calls[1]!.native).toBeUndefined();
    expect(validateFillReport(reports()[0]!.report)).toEqual(reports()[0]!.report);
  });

  test("a call's wall time includes the cache write the page's request waits for", async () => {
    similarSaveMs = 250;
    const t0 = Date.now();
    await ask(sim(["Start date", "Available from"]), top);
    const waited = Date.now() - t0;
    expect(waited).toBeGreaterThanOrEqual(240);
    await ask({ type: "fillReport", report: timedReport }, top);
    await until(() => reports().length === 1);
    const calls = reports()[0]!.report.ms.similar as Array<Record<string, number>>;
    expect(calls).toHaveLength(1);
    expect(calls[0]!.native).toBe(420);
    expect(calls[0]!.wall).toBeGreaterThanOrEqual(240);
  });

  test("a reply with no timing (an older Mac app, an error) is reported untimed, never as 0 ms", async () => {
    similarReply = () => SIM_OK;
    await ask(sim(["A", "B"]), top);
    similarReply = () => ({ error: "unknown op", code: "bad_request" });
    await ask(sim(["C", "D"]), top);
    await ask({ type: "fillReport", report: timedReport }, top);
    await until(() => reports().length === 1);
    const calls = reports()[0]!.report.ms.similar as Array<Record<string, unknown>>;
    expect(calls.map(c => c.via)).toEqual(["untimed", "untimed"]);
    for (const c of calls) expect(c.native).toBeUndefined();
  });

  test("the page cannot supply ms.similar, and another frame's calls are not this report's", async () => {
    await ask(sim(["E", "F"]), sub);
    const forged = { ...timedReport, ms: { ...timedReport.ms!, similar: [{ via: "resident", wall: 1, native: 1, warm: true }] } };
    await ask({ type: "fillReport", report: forged }, top);
    await until(() => reports().length === 1);
    expect(reports()[0]!.report.ms.similar).toBeUndefined();
    await ask({ type: "fillReport", report: timedReport }, sub);
    await until(() => reports().length === 2);
    expect((reports()[1]!.report.ms.similar as unknown[]).length).toBe(1);
  });

  test("a step report leaves the calls for the fill report that follows", async () => {
    await ask(sim(["G", "H"]), top);
    await ask({ type: "fillReport", report: { ...timedReport, trigger: "step" } }, top);
    await ask({ type: "fillReport", report: timedReport }, top);
    await until(() => reports().length === 2);
    expect(reports()[0]!.report.ms.similar).toBeUndefined();
    expect((reports()[1]!.report.ms.similar as unknown[]).length).toBe(1);
  });
});

describe("logFillReport", () => {
  const meta = { host: "a.example", topHost: "a.example", version: "1.0.0", build: "" };
  const wire = (store: ReturnType<typeof createStore>) => store.logFillReport(report, meta);

  function mac(handle: (m: Record<string, unknown>) => unknown) {
    const seen: Array<Record<string, unknown>> = [];
    const store = createStore({
      transport: async m => { const msg = m as Record<string, unknown>; seen.push(msg); return handle(msg); },
      local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined },
      timeoutMs: 50,
    });
    return { seen, store, up: () => store.storageMode() };
  }
  const ok = (m: Record<string, unknown>): unknown => (m.op === "ping" ? { ok: true, protocol: 1, rev: 1 } : m.op === "get" ? { rev: 1, bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } } } : { ok: true });

  test("an old Mac app's unknown op: no throw, later reports are not sent, the drop count grows and rides on nothing", async () => {
    const m = mac(x => (x.op === "fillReport" ? { error: "unknown op fillReport" } : ok(x)));
    await m.up();
    await wire(m.store);
    await wire(m.store);
    await wire(m.store);
    expect(m.seen.filter(x => x.op === "fillReport")).toHaveLength(1);
  });

  test("a later delivery carries the drop count and resets it only once accepted", async () => {
    let refuse = true;
    const m = mac(x => (x.op === "fillReport" ? (refuse ? { error: "disk full" } : { ok: true }) : ok(x)));
    await m.up();
    await wire(m.store);
    await wire(m.store);
    refuse = false;
    await wire(m.store);
    await wire(m.store);
    const sent = m.seen.filter(x => x.op === "fillReport").map(x => (x.meta as { dropped: number }).dropped);
    expect(sent).toEqual([0, 1, 2, 0]);
  });

  test("a refused delivery keeps its count: the number is not reset before the report is accepted", async () => {
    let refuse = true;
    const m = mac(x => (x.op === "fillReport" ? (refuse ? { error: "no" } : { ok: true }) : ok(x)));
    await m.up();
    await wire(m.store);
    await wire(m.store);
    await wire(m.store);
    refuse = false;
    await wire(m.store);
    expect(m.seen.filter(x => x.op === "fillReport").map(x => (x.meta as { dropped: number }).dropped)).toEqual([0, 1, 2, 3]);
  });

  test("a Mac app that never answers: resolves, never rejects, counts the drop", async () => {
    let hang = true;
    const m = mac(x => (x.op === "fillReport" && hang ? new Promise(() => undefined) : ok(x)));
    await m.up();
    await expect(wire(m.store)).resolves.toBeUndefined();
    hang = false;
    await m.up(); // the timeout made it re-ping
    await wire(m.store);
    const last = m.seen.filter(x => x.op === "fillReport").at(-1)!;
    expect((last.meta as { dropped: number }).dropped).toBe(1);
  });

  test("without a reachable Mac app nothing is sent", async () => {
    const m = mac(() => { throw new Error("no host"); });
    await expect(wire(m.store)).resolves.toBeUndefined();
    expect(m.seen).toHaveLength(0);
  });
});

describe("session Jarvis contacts scrub across pages", () => {
  test("contacts fetched on an earlier page persist in session storage and scrub later fill reports", async () => {
    const sender = { tab: { id: 7, url: "https://jobs.example.com/step1" }, frameId: 0, url: "https://jobs.example.com/step1" };
    contactsReply = () => ({ found: true, text: "Ada Lovelace" });
    await ask({ type: "contacts", op: "get", key: "given_name" }, sender);
    expect(session["vani.sessionContacts"]).toEqual(["Ada Lovelace"]);

    const step2Report: FillReport = {
      v: 1, trigger: "fill", exit: "done", portal: "other",
      scan: { fields: 2, capped: false, nodesCapped: false, unread: 0 }, filled: 1, rowsDropped: 0,
      rows: [{
        reason: "no_match", kind: "text", widget: "native", cls: "standard",
        label: "Confirm availability for Ada Lovelace", name: "candidateAdaLovelace", automationId: "field_Ada",
        autocomplete: "", required: false, options: 0,
      }],
    };
    const sender2 = { tab: { id: 7, url: "https://jobs.example.com/step2" }, frameId: 0, url: "https://jobs.example.com/step2" };
    await ask({ type: "fillReport", report: step2Report }, sender2);
    await until(() => reports().length === 1);
    const sent = reports()[0]!.report as FillReport;
    expect(sent.rows[0]!.label).toBe("Confirm availability for [you]");
    expect(sent.rows[0]!.name).toBe("");
    expect(sent.rows[0]!.automationId).toBe("field_[you]");
    expect(JSON.stringify(sent)).not.toMatch(/ada|lovelace/i);
  });
});

describe("transport", () => {
  test("fillReport rides the persistent port, not a process per message", async () => {
    const posted: object[] = [];
    let onMsg: (m: unknown) => void = () => undefined;
    const port: NativePort = {
      postMessage(m) { posted.push(m); queueMicrotask(() => onMsg({ ok: true })); },
      disconnect() {},
      onMessage: { addListener(cb) { onMsg = cb; } },
      onDisconnect: { addListener() {} },
    };
    let spawned = 0;
    const t = createPortTransport({ connect: () => port, spawn: async () => { spawned++; return { ok: true }; } });
    await t({ op: "fillReport", report, meta: {} });
    expect(posted).toHaveLength(1);
    expect(spawned).toBe(0);
  });
});
