// A frame whose message transport rejects is not still writing. The shortcut must be able to send
// again while the tab is still open. A sender timeout must keep the gate held until fillSettled or navigation.
import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import { FILL_BUSY, FRAME_REPLY_MS } from "../src/frames";
import { isFillReply } from "../src/messages";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const savedGlobals = { chrome: g.chrome, browser: g.browser };
const realSetTimeout = globalThis.setTimeout;
const realClearTimeout = globalThis.clearTimeout;
let listener: Listener | undefined;
const commands: Array<(command: string) => void> = [];
const updated: Array<(tabId: number, info: { status?: string; url?: string }) => void> = [];
const removed: Array<(tabId: number) => void> = [];
const sent: Array<{ tabId: number; frameId?: number; msg: unknown }> = [];
let active: Array<{ id?: number; url?: string }> = [{ id: 6, url: "https://a.example/" }];
let mode: "hang" | "closed" | "safari" | "mixed-safari" | "ok" = "ok";

function installFastBudget(): void {
  globalThis.setTimeout = ((fn: TimerHandler, ms?: number, ...args: unknown[]) => {
    const wait = typeof ms === "number" && ms >= FRAME_REPLY_MS ? 0 : ms;
    return realSetTimeout(fn as () => void, wait, ...args);
  }) as typeof setTimeout;
  globalThis.clearTimeout = realClearTimeout;
}

function restoreBudget(): void {
  globalThis.setTimeout = realSetTimeout;
  globalThis.clearTimeout = realClearTimeout;
}

beforeAll(async () => {
  g.browser = undefined;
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
      onUpdated: { addListener(cb: (tabId: number, info: { status?: string; url?: string }) => void) { updated.push(cb); } },
      onRemoved: { addListener(cb: (tabId: number) => void) { removed.push(cb); } },
      query: async () => active,
      get: async (id: number) => ({ id, url: "https://a.example/" }),
      sendMessage: async (tabId: number, msg: unknown, opts?: { frameId?: number }) => {
        sent.push({ tabId, frameId: opts?.frameId, msg });
        if ((msg as { type?: string }).type !== "fill") return {};
        if (mode === "hang") return new Promise(() => undefined);
        if (mode === "closed") throw new Error("The message port closed before a response was received.");
        if (mode === "safari") throw new Error("Unable to send message");
        if (mode === "mixed-safari") {
          if (opts?.frameId === 3) throw new Error("Unable to send message");
          return { outcomes: [{ label: "Note", filled: true }] };
        }
        return { outcomes: [{ label: "Note", filled: true }] };
      },
    },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: { addListener(cb: (command: string) => void) { commands.push(cb); } } },
  };
  await import("../src/background.ts?deadframe");
});

afterEach(() => {
  restoreBudget();
  for (const id of [6, 7]) for (const cb of removed) cb(id);
  sent.length = 0;
  mode = "ok";
  active = [{ id: 6, url: "https://a.example/" }];
});

afterAll(() => {
  restoreBudget();
  g.chrome = savedGlobals.chrome;
  g.browser = savedGlobals.browser;
});

async function ask(msg: unknown, sender: object = {}): Promise<unknown[]> {
  const replies: unknown[] = [];
  let done = (): void => undefined;
  const answered = new Promise<void>(r => { done = r; });
  listener!(msg, sender, r => { replies.push(r); done(); });
  await Promise.race([answered, new Promise(r => realSetTimeout(r, 2000))]);
  return replies;
}

const fills = () => sent.filter(s => (s.msg as { type?: string }).type === "fill");

describe("dead content script, tab still open", () => {
  test("a closed message port is not a live fill, so a later shortcut sends", async () => {
    expect(await ask({ type: "frameReady" }, { tab: { id: 6 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    mode = "closed";
    sent.length = 0;
    for (const cb of commands) cb("fill-form");
    for (let i = 0; i < 30 && fills().length < 1; i++) await new Promise(r => realSetTimeout(r, 5));
    await new Promise(r => realSetTimeout(r, 20));
    const afterFirst = fills().length;
    expect(afterFirst).toBeGreaterThanOrEqual(1);
    mode = "ok";
    for (const cb of commands) cb("fill-form");
    await new Promise(r => realSetTimeout(r, 30));
    expect(isFillReply({ outcomes: [] })).toBe(true);
    expect(isFillReply({ error: FILL_BUSY })).toBe(false);
    // The port is already closed and the tab is still open. A later shortcut has to send.
    expect(fills().length).toBe(afterFirst + 1);
  });

  test("a non-Chromium transport rejection settles the unloaded frame and frees fillGates", async () => {
    expect(await ask({ type: "frameReady" }, { tab: { id: 6 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    expect(await ask({ type: "frameReady" }, { tab: { id: 6 }, frameId: 3, url: "https://a.example/embed" })).toEqual([{ ok: true }]);
    mode = "mixed-safari";
    const first = await ask({ type: "fillRun", tabId: 6 }, {});
    expect(first[0]).toMatchObject({ asked: 1, gone: [3], failed: [] });
    // Frame 3 was already settled as gone; settling frame 0 frees the gate completely.
    expect(await ask({ type: "fillSettled" }, { tab: { id: 6 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    mode = "ok";
    const second = await ask({ type: "fillRun", tabId: 6 }, {});
    expect(second[0]).toMatchObject({ asked: 2, failed: [] });
    expect(second[0]).not.toEqual({ error: FILL_BUSY });
  });

  test("a bounded timeout keeps fillGates locked until fillSettled or tab navigation", async () => {
    installFastBudget();
    expect(await ask({ type: "frameReady" }, { tab: { id: 6 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    expect(await ask({ type: "frameReady" }, { tab: { id: 7 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    mode = "hang";
    const timedOut6 = await ask({ type: "fillRun", tabId: 6 }, {});
    expect(timedOut6[0]).toMatchObject({ asked: 1 });
    expect((timedOut6[0] as { failed: Array<{ frameId: number }> }).failed.map(f => f.frameId)).toEqual([0]);
    const timedOut7 = await ask({ type: "fillRun", tabId: 7 }, {});
    expect(timedOut7[0]).toMatchObject({ asked: 1 });

    // Non-loading updates do not clear the gate; both tabs stay locked with FILL_BUSY.
    for (const cb of updated) cb(6, { status: "complete" });
    expect(await ask({ type: "fillRun", tabId: 6 }, {})).toEqual([{ error: FILL_BUSY }]);
    expect(await ask({ type: "fillRun", tabId: 7 }, {})).toEqual([{ error: FILL_BUSY }]);

    // Top-level navigation (status: "loading") clears tab 6's gate without touching tab 7.
    for (const cb of updated) cb(6, { status: "loading" });
    await new Promise(r => realSetTimeout(r, 10));
    expect(await ask({ type: "fillRun", tabId: 7 }, {})).toEqual([{ error: FILL_BUSY }]);

    // After tab 6 navigates and registers its new frame, a new fill succeeds.
    mode = "ok";
    expect(await ask({ type: "frameReady" }, { tab: { id: 6 }, frameId: 0, url: "https://a.example/next" })).toEqual([{ ok: true }]);
    const afterNav = await ask({ type: "fillRun", tabId: 6 }, {});
    expect(afterNav[0]).toMatchObject({ asked: 1, failed: [] });
    expect(afterNav[0]).not.toEqual({ error: FILL_BUSY });

    // Tab 7 only unlocks once fillSettled arrives.
    expect(await ask({ type: "fillSettled" }, { tab: { id: 7 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    const afterSettle = await ask({ type: "fillRun", tabId: 7 }, {});
    expect(afterSettle[0]).toMatchObject({ asked: 1, failed: [] });
  });
});
