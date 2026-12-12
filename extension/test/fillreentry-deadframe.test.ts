// A frame whose message port has closed is not still writing. The shortcut must be able to send
// again while the tab is still open. A sender timeout must not be what opens the gate.
import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import { FILL_BUSY, FRAME_REPLY_MS } from "../src/frames";
import { isFillReply } from "../src/messages";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
type FillMode = "hang" | "closed" | "ch102" | "webkit-gone" | "busy-reply" | "malformed" | "ok";
type ProbeMode = "shown-true" | "shown-false" | "gone" | "ch102" | "default";

const CH102_CLOSED = "A listener indicated an asynchronous response by returning true, but the message channel closed before a response was received";

const g = globalThis as Record<string, unknown>;
const savedGlobals = { chrome: g.chrome, browser: g.browser, setTimeout: globalThis.setTimeout, clearTimeout: globalThis.clearTimeout, now: Date.now };
let listener: Listener | undefined;
let fillGateTtlMs = 120_000;
const commands: Array<(command: string) => void> = [];
const updated: Array<(tabId: number, info: { status?: string }) => void> = [];
const removed: Array<(tabId: number) => void> = [];
const sent: Array<{ tabId: number; frameId: number | undefined; msg: unknown }> = [];
let injectCalls = 0;
let active: Array<{ id?: number; url?: string }> = [{ id: 6, url: "https://a.example/" }];
let mode: FillMode = "ok";
let frameMode: Record<number, FillMode> = {};
let probeMode: Record<number, ProbeMode> = {};
let clockOffset = 0;

function installFastBudget(): void {
  globalThis.setTimeout = ((fn: TimerHandler, ms?: number, ...args: unknown[]) => {
    const wait = typeof ms === "number" && ms >= FRAME_REPLY_MS ? 0 : ms;
    return savedGlobals.setTimeout(fn as () => void, wait, ...args);
  }) as typeof setTimeout;
  globalThis.clearTimeout = savedGlobals.clearTimeout;
}

function restoreBudget(): void {
  globalThis.setTimeout = savedGlobals.setTimeout;
  globalThis.clearTimeout = savedGlobals.clearTimeout;
}

beforeAll(async () => {
  g.browser = undefined;
  Date.now = () => savedGlobals.now() + clockOffset;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendNativeMessage(_a: string, _m: object, cb: (r: unknown) => void) {
        const runtime = (g.chrome as { runtime: { lastError?: { message: string } } }).runtime;
        runtime.lastError = { message: "host not found" };
        cb(undefined);
        runtime.lastError = undefined;
      },
      connectNative() { throw new Error("no host"); },
      lastError: undefined,
    },
    storage: {
      local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined },
      session: undefined,
    },
    tabs: {
      onUpdated: { addListener(cb: (tabId: number, info: { status?: string }) => void) { updated.push(cb); } },
      onRemoved: { addListener(cb: (tabId: number) => void) { removed.push(cb); } },
      query: async () => active,
      get: async (id: number) => ({ id, url: "https://a.example/" }),
      sendMessage: async (tabId: number, msg: unknown, opts?: { frameId?: number }) => {
        sent.push({ tabId, frameId: opts?.frameId, msg });
        const type = (msg as { type?: string }).type;
        if (type === "stillFilling") {
          const pm = (opts?.frameId !== undefined ? probeMode[opts.frameId] : undefined) ?? "default";
          if (pm === "shown-true") return { shown: true };
          if (pm === "shown-false") return { shown: false };
          if (pm === "gone") throw new Error("Could not establish connection. Receiving end does not exist.");
          if (pm === "ch102") throw new Error(CH102_CLOSED);
          return {};
        }
        if (type !== "fill") return {};
        const m = (opts?.frameId !== undefined ? frameMode[opts.frameId] : undefined) ?? mode;
        if (m === "hang") return new Promise(() => undefined);
        if (m === "closed") throw new Error("The message port closed before a response was received.");
        if (m === "ch102") throw new Error(CH102_CLOSED);
        if (m === "webkit-gone") throw new Error("Invalid call to tabs.sendMessage(). The frame was removed.");
        if (m === "busy-reply") return { error: FILL_BUSY };
        if (m === "malformed") return { bogus: 123 };
        return { outcomes: [{ label: "Note", filled: true }] };
      },
    },
    action: undefined,
    scripting: {
      executeScript: async (d: { files?: string[] }) => {
        if (d.files) injectCalls++;
        return [];
      },
    },
    commands: { onCommand: { addListener(cb: (command: string) => void) { commands.push(cb); } } },
  };
  const bg = await import("../src/background.ts?deadframe");
  fillGateTtlMs = bg.FILL_GATE_TTL_MS;
});

afterEach(() => {
  restoreBudget();
  frameMode = {};
  probeMode = {};
  injectCalls = 0;
  clockOffset = 0;
});

afterAll(() => {
  restoreBudget();
  Date.now = savedGlobals.now;
  g.chrome = savedGlobals.chrome;
  g.browser = savedGlobals.browser;
});

async function ask(msg: unknown, sender: object = {}): Promise<unknown[]> {
  const replies: unknown[] = [];
  let done = (): void => undefined;
  const answered = new Promise<void>(r => { done = r; });
  listener!(msg, sender, r => { replies.push(r); done(); });
  await Promise.race([answered, new Promise(r => savedGlobals.setTimeout(r, 2000))]);
  return replies;
}

const fills = (tabId?: number) => sent.filter(s => (s.msg as { type?: string }).type === "fill" && (tabId === undefined || s.tabId === tabId));

describe("dead content script, tab still open", () => {
  test("a closed message port is not a live fill, so a later shortcut sends", async () => {
    frameMode = {};
    expect(await ask({ type: "frameReady" }, { tab: { id: 6 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    mode = "closed";
    sent.length = 0;
    for (const cb of commands) cb("fill-form");
    for (let i = 0; i < 30 && fills().length < 1; i++) await new Promise(r => setTimeout(r, 5));
    expect(fills().length).toBe(1);
    await new Promise(r => setTimeout(r, 20));
    for (const cb of commands) cb("fill-form");
    await new Promise(r => setTimeout(r, 30));
    expect(isFillReply({ outcomes: [] })).toBe(true);
    expect(isFillReply({ error: FILL_BUSY })).toBe(false);
    // The port is already closed and the tab is still open. A later shortcut has to send.
    expect(fills().length).toBe(2);
    for (const cb of removed) cb(6);
  });

  test("Chrome 102+ message channel closed during fill does not re-inject or resend, and settles fillGates", async () => {
    mode = "ch102";
    expect(await ask({ type: "frameReady" }, { tab: { id: 13 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    sent.length = 0;
    injectCalls = 0;
    const first = await ask({ type: "fillRun", tabId: 13 }, {});
    expect(first[0]).toMatchObject({ asked: 1, transportFailed: [0], gone: [] });
    expect(injectCalls).toBe(0);
    expect(fills(13).length).toBe(1);

    // Gate was settled by the transport failure, so a subsequent fill runs immediately.
    mode = "ok";
    const second = await ask({ type: "fillRun", tabId: 13 }, {});
    expect(second[0]).toMatchObject({ asked: 1 });
    expect(fills(13).length).toBe(2);
    for (const cb of removed) cb(13);
  });

  test("dispatchFill releases fillGates immediately on FILL_BUSY or malformed reply without fillSettled", async () => {
    frameMode = { 0: "busy-reply", 5: "malformed" };
    expect(await ask({ type: "frameReady" }, { tab: { id: 14 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    expect(await ask({ type: "frameReady" }, { tab: { id: 14 }, frameId: 5, url: "https://embed.example/" })).toEqual([{ ok: true }]);
    sent.length = 0;
    const first = await ask({ type: "fillRun", tabId: 14 }, {});
    expect(first[0]).toMatchObject({ asked: 2, replyFailed: [0, 5], timedOut: [] });

    // No fillSettled was sent, yet fillGates is already clear so the next fillRun succeeds.
    frameMode = { 0: "ok", 5: "ok" };
    const second = await ask({ type: "fillRun", tabId: 14 }, {});
    expect(second[0]).toMatchObject({ asked: 2 });
    for (const cb of removed) cb(14);
  });

  test("frameReady from a reloaded subframe settles its pending fillGates entry", async () => {
    installFastBudget();
    frameMode = { 0: "ok", 5: "hang" };
    expect(await ask({ type: "frameReady" }, { tab: { id: 15 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    expect(await ask({ type: "frameReady" }, { tab: { id: 15 }, frameId: 5, url: "https://embed.example/step1" })).toEqual([{ ok: true }]);
    sent.length = 0;
    const first = await ask({ type: "fillRun", tabId: 15 }, {});
    expect(first[0]).toMatchObject({ asked: 2, timedOut: [5] });
    expect(await ask({ type: "fillSettled" }, { tab: { id: 15 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);

    // Frame 5 is still actively filling -> probe returns shown: true, so gate stays locked.
    probeMode = { 5: "shown-true" };
    expect(await ask({ type: "fillRun", tabId: 15 }, {})).toEqual([{ error: FILL_BUSY }]);

    // Subframe reloads and sends frameReady -> settles frame 5 and opens the gate.
    frameMode = { 0: "ok", 5: "ok" };
    expect(await ask({ type: "frameReady" }, { tab: { id: 15 }, frameId: 5, url: "https://embed.example/step2" })).toEqual([{ ok: true }]);
    const second = await ask({ type: "fillRun", tabId: 15 }, {});
    expect(second[0]).toMatchObject({ asked: 2 });
    for (const cb of removed) cb(15);
  });

  test("on-demand stillFilling liveness probe recovers a tab whose timed-out subframe unloaded, disconnected, or is idle", async () => {
    for (const [tabId, pm] of [[16, "gone"], [17, "ch102"], [18, "shown-false"]] as Array<[number, ProbeMode]>) {
      installFastBudget();
      frameMode = { 0: "ok", 5: "hang" };
      expect(await ask({ type: "frameReady" }, { tab: { id: tabId }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
      expect(await ask({ type: "frameReady" }, { tab: { id: tabId }, frameId: 5, url: "https://embed.example/" })).toEqual([{ ok: true }]);
      sent.length = 0;
      const first = await ask({ type: "fillRun", tabId }, {});
      expect(first[0]).toMatchObject({ asked: 2, timedOut: [5] });
      expect(await ask({ type: "fillSettled" }, { tab: { id: tabId }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);

      // Next fillRun probes frame 5 with stillFilling; frame 5 is dead/idle so the gate self-heals and runs.
      probeMode = { 5: pm };
      frameMode = { 0: "ok", 5: "ok" };
      const recovered = await ask({ type: "fillRun", tabId }, {});
      expect(recovered[0]).toMatchObject({ asked: 2 });
      expect(sent.some(s => s.tabId === tabId && s.frameId === 5 && (s.msg as { type?: string }).type === "stillFilling")).toBe(true);
      for (const cb of removed) cb(tabId);
    }

    // Keyboard shortcut also recovers via the same on-demand probe when a timed-out subframe unloaded.
    installFastBudget();
    active = [{ id: 19, url: "https://a.example/" }];
    frameMode = { 0: "hang" };
    expect(await ask({ type: "frameReady" }, { tab: { id: 19 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    sent.length = 0;
    const timed = await ask({ type: "fillRun", tabId: 19 }, {});
    expect(timed[0]).toMatchObject({ asked: 1, timedOut: [0] });
    probeMode = { 0: "gone" };
    frameMode = { 0: "ok" };
    for (const cb of commands) cb("fill-form");
    for (let i = 0; i < 30 && fills(19).length < 2; i++) await new Promise(r => savedGlobals.setTimeout(r, 5));
    expect(fills(19).length).toBe(2);
    for (const cb of removed) cb(19);
    active = [{ id: 6, url: "https://a.example/" }];
  });

  test("hard FillGate TTL expires a wedged gate so an unreachable frame cannot lock a tab indefinitely", async () => {
    installFastBudget();
    frameMode = { 0: "hang" };
    expect(await ask({ type: "frameReady" }, { tab: { id: 20 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    sent.length = 0;
    const first = await ask({ type: "fillRun", tabId: 20 }, {});
    expect(first[0]).toMatchObject({ asked: 1, timedOut: [0] });

    // Before TTL: probe returns shown: true, so the gate stays locked.
    probeMode = { 0: "shown-true" };
    expect(await ask({ type: "fillRun", tabId: 20 }, {})).toEqual([{ error: FILL_BUSY }]);

    // After TTL: claimFillGate expires the wedged gate and allows the new fill.
    clockOffset += fillGateTtlMs + 1;
    frameMode = { 0: "ok" };
    const afterTtl = await ask({ type: "fillRun", tabId: 20 }, {});
    expect(afterTtl[0]).toMatchObject({ asked: 1 });
    for (const cb of removed) cb(20);
  });

  test("a WebKit-style transport rejection in dispatchFill settles the dead frame and releases fillGates", async () => {
    frameMode = { 0: "ok", 5: "webkit-gone" };
    mode = "ok";
    expect(await ask({ type: "frameReady" }, { tab: { id: 10 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    expect(await ask({ type: "frameReady" }, { tab: { id: 10 }, frameId: 5, url: "https://embed.example/" })).toEqual([{ ok: true }]);
    sent.length = 0;
    const first = await ask({ type: "fillRun", tabId: 10 }, {});
    expect(first[0]).toMatchObject({ asked: 2, transportFailed: [5], gone: [] });
    // Frame 5 was settled by the transport rejection; settling frame 0 releases the gate.
    expect(await ask({ type: "fillSettled" }, { tab: { id: 10 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    const second = await ask({ type: "fillRun", tabId: 10 }, {});
    expect(second[0]).toMatchObject({ asked: 2, transportFailed: [5], gone: [] });
    for (const cb of removed) cb(10);
  });

  test("chrome.tabs.onUpdated with status loading clears fillGates for that tab only", async () => {
    frameMode = {};
    mode = "hang";
    expect(await ask({ type: "frameReady" }, { tab: { id: 11 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    expect(await ask({ type: "frameReady" }, { tab: { id: 12 }, frameId: 0, url: "https://b.example/" })).toEqual([{ ok: true }]);
    sent.length = 0;
    // Start fills that hang in both tabs (fillGates held).
    void ask({ type: "fillRun", tabId: 11 }, {});
    void ask({ type: "fillRun", tabId: 12 }, {});
    for (let i = 0; i < 30 && fills().length < 2; i++) await new Promise(r => setTimeout(r, 5));
    expect(await ask({ type: "fillRun", tabId: 11 }, {})).toEqual([{ error: FILL_BUSY }]);
    expect(await ask({ type: "fillRun", tabId: 12 }, {})).toEqual([{ error: FILL_BUSY }]);

    // Top-level navigation ("loading") in tab 11 clears tab 11's fillGate, not tab 12's.
    for (const cb of updated) cb(11, { status: "loading" });
    mode = "ok";
    expect(await ask({ type: "frameReady" }, { tab: { id: 11 }, frameId: 0, url: "https://a.example/step2" })).toEqual([{ ok: true }]);
    const afterNav = await ask({ type: "fillRun", tabId: 11 }, {});
    expect(afterNav[0]).toMatchObject({ asked: 1 });
    expect(await ask({ type: "fillRun", tabId: 12 }, {})).toEqual([{ error: FILL_BUSY }]);

    for (const cb of removed) cb(11);
    for (const cb of removed) cb(12);
  });
});
