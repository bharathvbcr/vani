// A frame whose message port has closed is not still writing. The shortcut must be able to send
// again while the tab is still open. A sender timeout must not be what opens the gate.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { FILL_BUSY } from "../src/frames";
import { isFillReply } from "../src/messages";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const savedGlobals = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
const commands: Array<(command: string) => void> = [];
const updated: Array<(tabId: number, info: { status?: string }) => void> = [];
const removed: Array<(tabId: number) => void> = [];
const sent: Array<{ tabId: number; frameId: number | undefined; msg: unknown }> = [];
let active: Array<{ id?: number; url?: string }> = [{ id: 6, url: "https://a.example/" }];
let mode: "hang" | "closed" | "webkit-gone" | "ok" = "ok";
let frameMode: Record<number, "hang" | "closed" | "webkit-gone" | "ok"> = {};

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
      onUpdated: { addListener(cb: (tabId: number, info: { status?: string }) => void) { updated.push(cb); } },
      onRemoved: { addListener(cb: (tabId: number) => void) { removed.push(cb); } },
      query: async () => active,
      get: async (id: number) => ({ id, url: "https://a.example/" }),
      sendMessage: async (tabId: number, msg: unknown, opts?: { frameId?: number }) => {
        sent.push({ tabId, frameId: opts?.frameId, msg });
        if ((msg as { type?: string }).type !== "fill") return {};
        const m = (opts?.frameId !== undefined ? frameMode[opts.frameId] : undefined) ?? mode;
        if (m === "hang") return new Promise(() => undefined);
        if (m === "closed") throw new Error("The message port closed before a response was received.");
        if (m === "webkit-gone") throw new Error("Invalid call to tabs.sendMessage(). The frame was removed.");
        return { outcomes: [{ label: "Note", filled: true }] };
      },
    },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: { addListener(cb: (command: string) => void) { commands.push(cb); } } },
  };
  await import("../src/background.ts?deadframe");
});

afterAll(() => {
  g.chrome = savedGlobals.chrome;
  g.browser = savedGlobals.browser;
});

async function ask(msg: unknown, sender: object = {}): Promise<unknown[]> {
  const replies: unknown[] = [];
  let done = (): void => undefined;
  const answered = new Promise<void>(r => { done = r; });
  listener!(msg, sender, r => { replies.push(r); done(); });
  await Promise.race([answered, new Promise(r => setTimeout(r, 2000))]);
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

  test("a WebKit-style transport rejection in dispatchFill settles the dead frame and releases fillGates", async () => {
    frameMode = { 0: "ok", 5: "webkit-gone" };
    mode = "ok";
    expect(await ask({ type: "frameReady" }, { tab: { id: 10 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    expect(await ask({ type: "frameReady" }, { tab: { id: 10 }, frameId: 5, url: "https://embed.example/" })).toEqual([{ ok: true }]);
    sent.length = 0;
    const first = await ask({ type: "fillRun", tabId: 10 }, {});
    expect(first[0]).toMatchObject({ asked: 2, gone: [], transportFailed: [5] });
    // Frame 5 was settled by the transport rejection; settling frame 0 releases the gate.
    expect(await ask({ type: "fillSettled" }, { tab: { id: 10 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    const second = await ask({ type: "fillRun", tabId: 10 }, {});
    expect(second[0]).toMatchObject({ asked: 2, gone: [], transportFailed: [5] });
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
