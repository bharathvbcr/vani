// End-to-end and unit tests for long-lived per-frame runtime port sessions:
// - Zero regex matching on browser disconnect error strings
// - Correlation-ID multiplexing of all ToContent message types over one port
// - Structural port.onDisconnect mid-flight: no re-injection, no operation resends
// - Subframe unload/navigation: frameRegistry.remove + immediate fillGates settlement
// - Reply errors (FILL_BUSY / malformed): immediate fillGates settlement without fillSettled
// - MV3 service worker restart: content reconnection, BFCache freeze/resume, and session-persisted fillGates
// - Cross-origin iframe cleanup, attachResume origin pinning, and popup toFrames brokering
import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  FILL_BUSY,
  FRAME_PORT_NAME,
  FrameDisconnectError,
  FrameGoneError,
  connectFramePort,
  contentListener,
  createFramePortBroker,
  createFrameRegistry,
  sumCaptures,
} from "../src/frames";
import { type CaptureReply, type FillReply, type ScanReply, TO_CONTENT, type ToContent } from "../src/messages";

/** In-memory paired Chrome runtime.Port pair connecting a content script to the background. */
function createPortPair(sender: chrome.runtime.MessageSender, name = FRAME_PORT_NAME) {
  const clientMsgListeners: Array<(m: unknown) => void> = [];
  const clientDiscListeners: Array<() => void> = [];
  const bgMsgListeners: Array<(m: unknown) => void> = [];
  const bgDiscListeners: Array<() => void> = [];
  let closed = false;

  const fireDisconnect = (side: "client" | "bg") => {
    if (closed) return;
    closed = true;
    const list = side === "client" ? bgDiscListeners : clientDiscListeners;
    for (const cb of [...list]) cb();
  };

  const clientPort: chrome.runtime.Port = {
    name,
    postMessage(msg: object) {
      if (closed) throw new Error("port closed");
      queueMicrotask(() => {
        if (closed) return;
        for (const cb of [...bgMsgListeners]) cb(msg);
      });
    },
    disconnect() {
      fireDisconnect("client");
    },
    onMessage: { addListener(cb) { clientMsgListeners.push(cb); } },
    onDisconnect: { addListener(cb) { clientDiscListeners.push(cb); } },
  };

  const bgPort: chrome.runtime.Port = {
    name,
    sender,
    postMessage(msg: object) {
      if (closed) throw new Error("port closed");
      queueMicrotask(() => {
        if (closed) return;
        for (const cb of [...clientMsgListeners]) cb(msg);
      });
    },
    disconnect() {
      fireDisconnect("bg");
    },
    onMessage: { addListener(cb) { bgMsgListeners.push(cb); } },
    onDisconnect: { addListener(cb) { bgDiscListeners.push(cb); } },
  };

  return {
    clientPort,
    bgPort,
    /** Simulate the frame unloading/navigating (fires bgPort.onDisconnect). */
    unloadFrame() { fireDisconnect("client"); },
    /** Simulate the MV3 service worker terminating (fires clientPort.onDisconnect). */
    killWorker() { fireDisconnect("bg"); },
    isClosed: () => closed,
  };
}

describe("structural disconnect invariant (no regex matching)", () => {
  test("frames.ts and frameport.ts contain no regex matching on Chrome or Safari disconnect strings", () => {
    for (const file of ["frames.ts", "frameport.ts"]) {
      const src = readFileSync(join(import.meta.dir, "../src", file), "utf8");
      expect(src).not.toMatch(/PORT_CLOSED/);
      expect(src).not.toMatch(/message port closed/i);
      expect(src).not.toMatch(/message channel closed/i);
    }
  });
});

describe("FramePortBroker & connectFramePort unit behavior", () => {
  test("multiplexes concurrent and out-of-order ToContent requests with correlation IDs", async () => {
    const connected: Array<[number, number, string | undefined]> = [];
    const disconnected: Array<[number, number]> = [];
    const broker = createFramePortBroker({
      ownURL: () => "chrome-extension://test/",
      onConnect: (t, f, o) => connected.push([t, f, o]),
      onDisconnect: (t, f) => disconnected.push([t, f]),
    });

    let releaseScan!: (r: ScanReply) => void;
    const listener = contentListener({
      scan: () => new Promise<ScanReply>(r => { releaseScan = r; }),
      fill: async () => ({ outcomes: [{ label: "Email", filled: true }] } satisfies FillReply),
      capture: async () => ({ added: 2, updated: 1, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 } satisfies CaptureReply),
      appliedShow: async () => undefined,
      noFields: () => undefined,
      stillFilling: () => false,
      submitPage: async () => ({ sent: true }),
      checkConfirm: async () => ({ confirmed: true }),
      clearMarks: () => undefined,
      scrapeJobs: async () => ({ jobs: [] }),
      crawlToVani: async () => ({ ok: true, running: false }),
      getRelevance: async () => ({ relevance: undefined }),
      jumpToMissed: () => undefined,
      insertTailored: async () => ({ ok: true }),
      draftField: async () => ({ ok: true }),
      attachResume: async () => ({ outcomes: [] }),
      resumeNoted: () => undefined,
    });

    const pair = createPortPair({ tab: { id: 10 }, frameId: 0, url: "https://boards.greenhouse.io/acme/jobs/1", origin: "https://boards.greenhouse.io" });
    const client = connectFramePort(listener, {
      connect: () => {
        broker.handleConnect(pair.bgPort);
        return pair.clientPort;
      },
      contextAlive: () => true,
      win: { addEventListener: () => undefined },
      doc: { addEventListener: () => undefined },
    });

    expect(connected).toEqual([[10, 0, "https://boards.greenhouse.io"]]);
    expect(broker.has(10, 0)).toBe(true);

    // Start slow scan first, then fast fill & capture that finish before scan resolves.
    const scanP = broker.send(10, 0, { type: "scan" }, 5_000);
    const fillP = broker.send(10, 0, { type: "fill" }, 5_000);
    const capP = broker.send(10, 0, { type: "capture" }, 5_000);

    expect(await fillP).toEqual({ outcomes: [{ label: "Email", filled: true }] });
    expect(await capP).toEqual({ added: 2, updated: 1, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 });

    releaseScan({ fields: 3, matched: 2, host: "boards.greenhouse.io", disabled: false });
    expect(await scanP).toEqual({ fields: 3, matched: 2, host: "boards.greenhouse.io", disabled: false });

    // Exercise all 17 ToContent types over the same port.
    const sampleMessages: ToContent[] = [
      { type: "scan" },
      { type: "fill" },
      { type: "noFields" },
      { type: "stillFilling" },
      { type: "submitPage", armed: true },
      { type: "checkConfirm" },
      { type: "capture" },
      { type: "clearMarks" },
      { type: "appliedShow" },
      { type: "scrapeJobs" },
      { type: "crawlToVani", saveSearch: false, mode: "status" },
      { type: "getRelevance" },
      { type: "jumpToMissed", index: 0 },
      { type: "insertTailored", label: "Why?", text: "Because." },
      { type: "draftField", label: "Why?" },
      { type: "attachResume", name: "R.pdf", pdf: "JVBERi0=", pickedAt: "" },
      { type: "resumeNoted", name: "R.pdf" },
    ];
    expect(sampleMessages.map(m => m.type).sort()).toEqual(Object.keys(TO_CONTENT).sort());
    for (const m of sampleMessages) {
      if (m.type === "scan") continue; // already tested above with deferred promise
      const r = await broker.send(10, 0, m, 5_000);
      expect(r).toBeDefined();
    }

    client.close();
    expect(disconnected).toEqual([[10, 0]]);
    expect(broker.has(10, 0)).toBe(false);
    await expect(broker.send(10, 0, { type: "scan" })).rejects.toBeInstanceOf(FrameGoneError);
  });

  test("rejects wrong-name, popup, and unknown-sender ports in handleConnect", () => {
    const broker = createFramePortBroker({ ownURL: () => "chrome-extension://ext/" });
    const badWrongName = createPortPair({ tab: { id: 1 }, frameId: 0, url: "https://a.example/" }, "other-port");
    expect(broker.handleConnect(badWrongName.bgPort)).toBe(false);
    expect(badWrongName.isClosed()).toBe(true);

    const badPopup = createPortPair({ url: "chrome-extension://ext/popup.html" });
    expect(broker.handleConnect(badPopup.bgPort)).toBe(false);
    expect(badPopup.isClosed()).toBe(true);

    const badExtTab = createPortPair({ tab: { id: 2 }, frameId: 0, url: "chrome-extension://ext/picker.html" });
    expect(broker.handleConnect(badExtTab.bgPort)).toBe(false);
    expect(badExtTab.isClosed()).toBe(true);

    const badUnknown = createPortPair({ url: "https://evil.example/" });
    expect(broker.handleConnect(badUnknown.bgPort)).toBe(false);
    expect(badUnknown.isClosed()).toBe(true);
  });

  test("content script reconnects after MV3 service worker restart and handles BFCache pagehide/pageshow", async () => {
    let connects = 0;
    const pairs: Array<ReturnType<typeof createPortPair>> = [];
    const winListeners = new Map<string, Array<(e: { persisted?: boolean }) => void>>();
    const docListeners = new Map<string, Array<() => void>>();
    let alive = true;

    const listener = contentListener({
      scan: async () => ({ fields: 0, matched: 0, host: "a.example", disabled: false }),
      fill: async () => ({ outcomes: [] }),
      capture: async () => ({ added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }),
      appliedShow: null,
    });

    const client = connectFramePort(listener, {
      backoffMs: [15, 30, 60],
      stableMs: 40,
      contextAlive: () => alive,
      connect: () => {
        connects++;
        const p = createPortPair({ tab: { id: 5 }, frameId: 0, url: "https://a.example/" });
        pairs.push(p);
        return p.clientPort;
      },
      win: {
        addEventListener(type, cb) {
          const list = winListeners.get(type) ?? [];
          list.push(cb);
          winListeners.set(type, list);
        },
      },
      doc: {
        visibilityState: "visible",
        addEventListener(type, cb) {
          const list = docListeners.get(type) ?? [];
          list.push(cb);
          docListeners.set(type, list);
        },
      },
    });

    expect(connects).toBe(1);
    expect(client.connected()).toBe(true);

    // Simulate MV3 service worker idle kill -> clientPort.onDisconnect fires -> reconnects after backoff.
    pairs[0]!.killWorker();
    expect(client.connected()).toBe(false);
    await new Promise(r => setTimeout(r, 40));
    expect(connects).toBe(2);
    expect(client.connected()).toBe(true);

    // Simulate BFCache freeze (pagehide with persisted: true) -> disconnects cleanly, does NOT auto-reconnect while frozen.
    for (const cb of winListeners.get("pagehide") ?? []) cb({ persisted: true });
    expect(client.connected()).toBe(false);
    await new Promise(r => setTimeout(r, 40));
    expect(connects).toBe(2);

    // Simulate BFCache restore (pageshow) -> reconnects immediately.
    for (const cb of winListeners.get("pageshow") ?? []) cb({ persisted: true });
    expect(connects).toBe(3);
    expect(client.connected()).toBe(true);

    // Simulate permanent navigation unload (pagehide with persisted: false) -> stops reconnecting.
    for (const cb of winListeners.get("pagehide") ?? []) cb({ persisted: false });
    expect(client.connected()).toBe(false);
    await new Promise(r => setTimeout(r, 40));
    expect(connects).toBe(3);

    // Extension context invalidation stops reconnects cleanly.
    alive = false;
    client.reconnectNow();
    expect(connects).toBe(3);
  });

  test("FrameRegistry.remove drops only the disconnected subframe and keeps other frames intact", async () => {
    const reg = createFrameRegistry();
    await reg.add(7, 0, "https://careers.acme.com", "https://careers.acme.com/apply");
    await reg.add(7, 5, "https://boards.greenhouse.io", "https://boards.greenhouse.io/embed/1");
    expect(await reg.list(7)).toEqual([0, 5]);
    await reg.remove(7, 5);
    expect(await reg.list(7)).toEqual([0]);
    expect(await reg.list(7, "https://boards.greenhouse.io")).toEqual([]);
    expect(await reg.pages(7)).toEqual(["https://careers.acme.com/apply"]);
  });
});

describe("background integration with live frame ports", () => {
  type MsgListener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
  type ConnectListener = (port: chrome.runtime.Port) => void;

  const g = globalThis as Record<string, unknown>;
  const saved = { chrome: g.chrome, browser: g.browser };
  let onMessage: MsgListener | undefined;
  let onConnect: ConnectListener | undefined;
  const removedCbs: Array<(tabId: number) => void> = [];
  let sessionStorage: Record<string, unknown> = {};
  let executeScriptCalls = 0;
  let activeTabs: Array<{ id?: number; url?: string }> = [{ id: 100, url: "https://careers.acme.com/apply" }];

  beforeAll(async () => {
    g.browser = undefined;
    g.chrome = {
      runtime: {
        id: "test-ext-id",
        getURL: (p: string) => `chrome-extension://test-ext-id/${p}`,
        getManifest: () => ({ version: "0.1.0" }),
        onMessage: { addListener(cb: MsgListener) { onMessage = cb; } },
        onConnect: { addListener(cb: ConnectListener) { onConnect = cb; } },
        sendNativeMessage(_a: string, _m: object, cb: (r: unknown) => void) { cb({ error: "no host" }); },
        connectNative() { throw new Error("no host"); },
        lastError: undefined,
      },
      storage: {
        local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined },
        session: {
          get: async (k: string | string[]) => {
            if (typeof k === "string") return { [k]: sessionStorage[k] };
            const out: Record<string, unknown> = {};
            for (const key of k) out[key] = sessionStorage[key];
            return out;
          },
          set: async (items: Record<string, unknown>) => { Object.assign(sessionStorage, items); },
          remove: async (k: string | string[]) => {
            for (const key of Array.isArray(k) ? k : [k]) delete sessionStorage[key];
          },
        },
      },
      tabs: {
        onUpdated: { addListener: () => undefined },
        onRemoved: { addListener(cb: (tabId: number) => void) { removedCbs.push(cb); } },
        query: async () => activeTabs,
        get: async (id: number) => ({ id, url: activeTabs[0]?.url ?? "https://careers.acme.com/apply" }),
        sendMessage: async () => { throw new Error("tabs.sendMessage should not be used when port transport is active"); },
      },
      action: undefined,
      scripting: {
        executeScript: async (d: { files?: string[] }) => {
          if (d.files) executeScriptCalls++;
          return [];
        },
      },
      commands: { onCommand: { addListener: () => undefined } },
    };
    await import("../src/background.ts?frameport-int");
  });

  afterAll(() => {
    g.chrome = saved.chrome;
    g.browser = saved.browser;
  });

  afterEach(() => {
    executeScriptCalls = 0;
    for (const id of [100, 101, 102, 103, 104]) {
      for (const cb of removedCbs) cb(id);
    }
  });

  async function askBg<T = unknown>(msg: unknown, sender: object = {}): Promise<T> {
    let reply: unknown;
    let done = () => undefined;
    const p = new Promise<void>(r => { done = r; });
    onMessage!(msg, sender, r => { reply = r; done(); });
    await Promise.race([p, new Promise(r => setTimeout(r, 2_000))]);
    return reply as T;
  }

  function connectMockFrame(
    tabId: number,
    frameId: number,
    url: string,
    handler: (msg: ToContent, pair: ReturnType<typeof createPortPair>) => Promise<unknown> | unknown,
  ) {
    const origin = new URL(url).origin;
    const pair = createPortPair({ tab: { id: tabId, url }, frameId, url, origin });
    let receivedCount = 0;
    pair.clientPort.onMessage.addListener(raw => {
      const r = raw as { id: string; msg: ToContent };
      receivedCount++;
      void Promise.resolve(handler(r.msg, pair)).then(reply => {
        if (!pair.isClosed()) pair.clientPort.postMessage({ id: r.id, reply });
      });
    });
    onConnect!(pair.bgPort);
    return { pair, receivedCount: () => receivedCount };
  }

  test("mid-flight port disconnect during fill and submitPage counts frame as asked and never re-injects or resends", async () => {
    // 1. Mid-flight disconnect during fill
    const fillFrame = connectMockFrame(100, 0, "https://careers.acme.com/apply", (_msg, pair) => {
      pair.unloadFrame();
      return new Promise(() => undefined);
    });
    const fillRes = await askBg<{ asked: number; transportFailed: number[]; failed: Array<{ frameId: number }> }>(
      { type: "fillRun", tabId: 100 },
      {},
    );
    expect(fillRes.asked).toBe(1);
    expect(fillRes.transportFailed).toEqual([0]);
    expect(executeScriptCalls).toBe(0);
    expect(fillFrame.receivedCount()).toBe(1);

    // 2. Mid-flight disconnect during submitPage
    const submitFrame = connectMockFrame(101, 0, "https://careers.acme.com/apply", (_msg, pair) => {
      pair.unloadFrame();
      return new Promise(() => undefined);
    });
    const submitRes = await askBg<{ sent: boolean; error?: string }>(
      { type: "submitPage", armed: true, tabId: 101 },
      {},
    );
    expect(submitRes.sent).toBe(false);
    expect(executeScriptCalls).toBe(0);
    expect(submitFrame.receivedCount()).toBe(1);
  });

  test("unloading a timed-out cross-origin subframe settles fillGates and removes it from frameRegistry immediately", async () => {
    const top = connectMockFrame(102, 0, "https://careers.acme.com/apply", async () => ({ outcomes: [] }));
    const sub = connectMockFrame(102, 5, "https://boards.greenhouse.io/embed/1", () => new Promise(() => undefined));

    // Start fill across both frames (frame 5 hangs).
    const fillPromise = askBg({ type: "fillRun", tabId: 102 }, {});
    await new Promise(r => setTimeout(r, 20));
    expect(top.receivedCount()).toBe(1);
    expect(sub.receivedCount()).toBe(1);

    // While frame 5 is still connected and pending, a second fill is refused with FILL_BUSY.
    expect(await askBg({ type: "fillRun", tabId: 102 }, {})).toEqual({ error: FILL_BUSY });

    // Top frame finishes and settles; frame 5 is still open so gate stays locked.
    await askBg({ type: "fillSettled" }, { tab: { id: 102 }, frameId: 0, url: "https://careers.acme.com/apply" });
    expect(await askBg({ type: "fillRun", tabId: 102 }, {})).toEqual({ error: FILL_BUSY });

    // Now the cross-origin subframe unloads -> port.onDisconnect fires -> settles fillGates & removes frame 5!
    sub.pair.unloadFrame();
    const firstResult = await fillPromise as { asked: number; transportFailed: number[] };
    expect(firstResult.asked).toBe(2);
    expect(firstResult.transportFailed).toEqual([5]);

    const framesAfter = await askBg<{ frames: number[] }>({ type: "frames", tabId: 102 }, {});
    expect(framesAfter.frames).toEqual([0]);

    // Next fillRun succeeds immediately on frame 0 without reloading the tab!
    const next = await askBg<{ asked: number; answered: Array<{ frameId: number }> }>({ type: "fillRun", tabId: 102 }, {});
    expect(next.asked).toBe(1);
    expect(next.answered.map(a => a.frameId)).toEqual([0]);
    top.pair.unloadFrame();
  });

  test("reply errors (FILL_BUSY and malformed replies) settle fillGates immediately without waiting for fillSettled", async () => {
    // Case 1: FILL_BUSY reply settles immediately
    let replyMode: "busy" | "malformed" | "ok" = "busy";
    const frame = connectMockFrame(103, 0, "https://careers.acme.com/apply", async () => {
      if (replyMode === "busy") return { error: FILL_BUSY };
      if (replyMode === "malformed") return { notOutcomes: true };
      return { outcomes: [{ label: "Name", filled: true }] };
    });

    const r1 = await askBg<{ asked: number; failed: Array<{ frameId: number; error: string }> }>({ type: "fillRun", tabId: 103 }, {});
    expect(r1.asked).toBe(1);
    expect(r1.failed).toEqual([{ frameId: 0, error: FILL_BUSY }]);

    // Without any fillSettled message, the gate is already free for the next fillRun!
    replyMode = "malformed";
    const r2 = await askBg<{ asked: number; failed: Array<{ frameId: number; error: string }> }>({ type: "fillRun", tabId: 103 }, {});
    expect(r2.asked).toBe(1);
    expect(r2.failed).toEqual([{ frameId: 0, error: "malformed reply" }]);

    // Still free immediately for a valid fillRun!
    replyMode = "ok";
    const r3 = await askBg<{ asked: number; answered: Array<{ frameId: number }> }>({ type: "fillRun", tabId: 103 }, {});
    expect(r3.asked).toBe(1);
    expect(r3.answered.map(a => a.frameId)).toEqual([0]);
    frame.pair.unloadFrame();
  });

  test("popup toFrames brokering routes capture over background ports and enforces SENDER_POLICY", async () => {
    const f0 = connectMockFrame(104, 0, "https://careers.acme.com/apply", async msg => {
      if (msg.type === "capture") return { added: 1, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 };
      return { outcomes: [] };
    });
    const f5 = connectMockFrame(104, 5, "https://boards.greenhouse.io/embed/1", async msg => {
      if (msg.type === "capture") return { added: 3, updated: 2, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 1 };
      return { outcomes: [] };
    });

    const res = await askBg<{ asked: number; answered: Array<{ frameId: number; reply: CaptureReply }>; failed: Array<{ frameId: number; error: string }>; gone: number[]; transportFailed: number[]; timedOut: number[] }>(
      { type: "toFrames", msg: { type: "capture" }, tabId: 104 },
      {},
    );
    expect(res.asked).toBe(2);
    expect(sumCaptures(res)).toMatchObject({ added: 4, updated: 2, skippedEmpty: 1 });

    // Gated operations cannot bypass their dedicated handlers via toFrames.
    for (const blocked of [{ type: "fill" }, { type: "submitPage", armed: true }, { type: "attachResume", name: "R.pdf", pdf: "JVBERi0=", pickedAt: "" }]) {
      const refused = await askBg<{ code?: string }>({ type: "toFrames", msg: blocked, tabId: 104 }, {});
      expect(refused.code).toBe("bad_request");
    }

    // Page senders cannot call toFrames.
    const pageRefused = await askBg<{ code?: string }>(
      { type: "toFrames", msg: { type: "scan" } },
      { tab: { id: 104 }, frameId: 0, url: "https://careers.acme.com/apply" },
    );
    expect(pageRefused.code).toBe("bad_request");

    // Cross-origin attachResume origin pinning over ports:
    const attachSender = { tab: { id: 104 }, frameId: 5, url: "https://boards.greenhouse.io/embed/1", origin: "https://boards.greenhouse.io" };
    const beforeCount0 = f0.receivedCount();
    const beforeCount5 = f5.receivedCount();
    const attachRes = await askBg<{ outcomes?: unknown[] }>(
      { type: "attachResume", name: "Resume_Acme.pdf", pdf: "JVBERi0xLjQ=", pickedAt: "" },
      attachSender,
    );
    expect(attachRes).toEqual({ outcomes: [] });
    expect(f0.receivedCount()).toBe(beforeCount0); // top frame of different origin was NOT asked
    expect(f5.receivedCount()).toBe(beforeCount5 + 1);

    // After subframe disconnects, attachResume rejects because its origin is no longer open.
    f5.pair.unloadFrame();
    const afterUnload = await askBg<{ error?: string }>(
      { type: "attachResume", name: "Resume_Acme.pdf", pdf: "JVBERi0xLjQ=", pickedAt: "" },
      attachSender,
    );
    expect(afterUnload.error).toContain("no longer open in the tab");
    f0.pair.unloadFrame();
  });
});

describe("MV3 service worker restart fillGates hydration", () => {
  test("hydrates active lock metadata from chrome.storage.session and auto-expires stale locks", async () => {
    const g = globalThis as Record<string, unknown>;
    const saved = { chrome: g.chrome, browser: g.browser };
    let onMessage: ((msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean) | undefined;
    let onConnect: ((port: chrome.runtime.Port) => void) | undefined;
    const now = Date.now();
    const sessionData: Record<string, unknown> = {
      "vani.fillGates": {
        // Tab 201 has a fresh hydrated lock on frame 3
        "201": { pending: [3], sealed: false, updatedAt: now - 5_000 },
        // Tab 202 has a stale hydrated lock (older than 60s TTL) that must expire automatically
        "202": { pending: [0], sealed: true, updatedAt: now - 120_000 },
      },
    };

    try {
      g.browser = undefined;
      g.chrome = {
        runtime: {
          id: "test-ext-id",
          getURL: (p: string) => `chrome-extension://test-ext-id/${p}`,
          getManifest: () => ({ version: "0.1.0" }),
          onMessage: { addListener(cb: typeof onMessage) { onMessage = cb; } },
          onConnect: { addListener(cb: typeof onConnect) { onConnect = cb; } },
          sendNativeMessage(_a: string, _m: object, cb: (r: unknown) => void) { cb({ error: "no host" }); },
          connectNative() { throw new Error("no host"); },
          lastError: undefined,
        },
        storage: {
          local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined },
          session: {
            get: async (k: string) => ({ [k]: sessionData[k] }),
            set: async (items: Record<string, unknown>) => { Object.assign(sessionData, items); },
            remove: async (k: string) => { delete sessionData[k]; },
          },
        },
        tabs: {
          onUpdated: { addListener: () => undefined },
          onRemoved: { addListener: () => undefined },
          query: async () => [{ id: 202, url: "https://a.example/" }],
          get: async (id: number) => ({ id, url: "https://a.example/" }),
          sendMessage: async () => { throw new Error("unexpected tabs.sendMessage"); },
        },
        action: undefined,
        scripting: { executeScript: async () => [] },
        commands: { onCommand: { addListener: () => undefined } },
      };

      await import("../src/background.ts?worker-restart-hydrate");
      // Let startup hydrateFillGates() microtask complete.
      await new Promise(r => setTimeout(r, 10));

      const ask = async <T>(msg: unknown, sender: object = {}): Promise<T> => {
        let reply: unknown;
        let done = () => undefined;
        const p = new Promise<void>(r => { done = r; });
        onMessage!(msg, sender, r => { reply = r; done(); });
        await Promise.race([p, new Promise(r => setTimeout(r, 1_000))]);
        return reply as T;
      };

      // Tab 201's fresh hydrated lock blocks fillRun until frame 3 disconnects or settles.
      expect(await ask({ type: "fillRun", tabId: 201 })).toEqual({ error: FILL_BUSY });

      // Frame 3 reconnects after worker restart, then unloads -> settles hydrated gate!
      const p201 = createPortPair({ tab: { id: 201 }, frameId: 3, url: "https://a.example/", origin: "https://a.example" });
      onConnect!(p201.bgPort);
      p201.unloadFrame();

      // Reconnect frame 0 on tab 201 and verify fillRun now succeeds!
      const p201Top = createPortPair({ tab: { id: 201 }, frameId: 0, url: "https://a.example/", origin: "https://a.example" });
      p201Top.clientPort.onMessage.addListener(raw => {
        const r = raw as { id: string };
        p201Top.clientPort.postMessage({ id: r.id, reply: { outcomes: [] } });
      });
      onConnect!(p201Top.bgPort);
      const r201 = await ask<{ asked: number }>({ type: "fillRun", tabId: 201 });
      expect(r201.asked).toBe(1);
      p201Top.unloadFrame();

      // Tab 202's stale hydrated lock expired automatically on startup, so fillRun succeeds immediately!
      const p202 = createPortPair({ tab: { id: 202 }, frameId: 0, url: "https://a.example/", origin: "https://a.example" });
      p202.clientPort.onMessage.addListener(raw => {
        const r = raw as { id: string };
        p202.clientPort.postMessage({ id: r.id, reply: { outcomes: [] } });
      });
      onConnect!(p202.bgPort);
      const r202 = await ask<{ asked: number }>({ type: "fillRun", tabId: 202 });
      expect(r202.asked).toBe(1);
      p202.unloadFrame();
    } finally {
      g.chrome = saved.chrome;
      g.browser = saved.browser;
    }
  });
});
