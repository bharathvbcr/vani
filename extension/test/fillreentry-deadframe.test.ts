// A frame whose message port has closed is not still writing. The shortcut must be able to send
// again while the tab is still open. A sender timeout must not be what opens the gate.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { FILL_BUSY, FRAME_REPLY_MS } from "../src/frames";
import { isFillReply } from "../src/messages";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
type NavCb = (details: { tabId: number; frameId: number }) => void;

const g = globalThis as Record<string, unknown>;
const savedGlobals = { chrome: g.chrome, browser: g.browser, now: Date.now };
let listener: Listener | undefined;
let fillGateTtlMs = 60_000;
let clock = 1_000_000;
const commands: Array<(command: string) => void> = [];
const updated: Array<(tabId: number, info: { status?: string }) => void> = [];
const removed: Array<(tabId: number) => void> = [];
const navCommitted: NavCb[] = [];
const navError: NavCb[] = [];
const sent: Array<{ tabId: number; frameId: number | undefined; msg: unknown }> = [];
let active: Array<{ id?: number; url?: string }> = [{ id: 6, url: "https://a.example/" }];
type FrameMode = "hang" | "closed" | "channel-closed" | "webkit-gone" | "busy-reply" | "malformed-reply" | "ok";
let mode: FrameMode = "ok";
let frameMode: Record<number, FrameMode> = {};

beforeAll(async () => {
  g.browser = undefined;
  Date.now = () => clock;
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
        if (m === "channel-closed") throw new Error("A listener indicated an asynchronous response by returning true, but the message channel closed before a response was received");
        if (m === "webkit-gone") throw new Error("Invalid call to tabs.sendMessage(). The frame was removed.");
        if (m === "busy-reply") return { error: FILL_BUSY };
        if (m === "malformed-reply") return { unexpected: true };
        return { outcomes: [{ label: "Note", filled: true }] };
      },
    },
    webNavigation: {
      onCommitted: { addListener(cb: NavCb) { navCommitted.push(cb); } },
      onErrorOccurred: { addListener(cb: NavCb) { navError.push(cb); } },
    },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: { addListener(cb: (command: string) => void) { commands.push(cb); } } },
  };
  const bg = await import("../src/background.ts?deadframe");
  fillGateTtlMs = bg.FILL_GATE_TTL_MS;
});

afterAll(() => {
  g.chrome = savedGlobals.chrome;
  g.browser = savedGlobals.browser;
  Date.now = savedGlobals.now;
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
    expect(first[0]).toMatchObject({ asked: 1, gone: [5] });
    // Frame 5 was settled by the transport rejection; settling frame 0 releases the gate.
    expect(await ask({ type: "fillSettled" }, { tab: { id: 10 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    const second = await ask({ type: "fillRun", tabId: 10 }, {});
    expect(second[0]).toMatchObject({ asked: 1, gone: [5] });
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

  test("Chrome 102+ message channel closed settles fillGates without re-injecting or deadlocking", async () => {
    frameMode = {};
    mode = "channel-closed";
    expect(await ask({ type: "frameReady" }, { tab: { id: 13 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    sent.length = 0;
    const first = await ask({ type: "fillRun", tabId: 13 }, {});
    expect(first[0]).toMatchObject({ asked: 1, transportFailed: [0] });
    expect(fills(13).length).toBe(1);

    mode = "ok";
    const second = await ask({ type: "fillRun", tabId: 13 }, {});
    expect(second[0]).toMatchObject({ asked: 1, answered: [{ frameId: 0 }] });
    for (const cb of removed) cb(13);
  });

  test("FILL_BUSY and malformed reply errors settle immediately in fillGates via replyFailed", async () => {
    frameMode = { 0: "busy-reply", 5: "malformed-reply" };
    mode = "ok";
    expect(await ask({ type: "frameReady" }, { tab: { id: 14 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    expect(await ask({ type: "frameReady" }, { tab: { id: 14 }, frameId: 5, url: "https://embed.example/" })).toEqual([{ ok: true }]);
    sent.length = 0;
    const first = await ask({ type: "fillRun", tabId: 14 }, {});
    expect(first[0]).toMatchObject({ asked: 2, replyFailed: [0, 5] });

    // Neither frame sends fillSettled after a reply error, yet fillGates is already released.
    frameMode = {};
    mode = "ok";
    const second = await ask({ type: "fillRun", tabId: 14 }, {});
    expect(second[0]).toMatchObject({ asked: 2 });
    for (const cb of removed) cb(14);
  });

  test("webNavigation.onCommitted and onErrorOccurred settle only the affected subframe and unblock subsequent fills", async () => {
    frameMode = { 0: "ok", 5: "ok", 9: "ok" };
    mode = "ok";
    expect(await ask({ type: "frameReady" }, { tab: { id: 15 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    expect(await ask({ type: "frameReady" }, { tab: { id: 15 }, frameId: 5, url: "https://embed1.example/" })).toEqual([{ ok: true }]);
    expect(await ask({ type: "frameReady" }, { tab: { id: 15 }, frameId: 9, url: "https://embed2.example/" })).toEqual([{ ok: true }]);
    sent.length = 0;

    // First fill answers; gate stays sealed with pending {0, 5, 9} until each frame settles.
    const first = await ask({ type: "fillRun", tabId: 15 }, {});
    expect(first[0]).toMatchObject({ asked: 3 });
    expect(await ask({ type: "fillRun", tabId: 15 }, {})).toEqual([{ error: FILL_BUSY }]);

    // frameId 0 on webNavigation is ignored (top-level uses tabs.onUpdated).
    for (const cb of navCommitted) cb({ tabId: 15, frameId: 0 });
    for (const cb of navError) cb({ tabId: 15, frameId: 0 });
    expect(await ask({ type: "fillRun", tabId: 15 }, {})).toEqual([{ error: FILL_BUSY }]);

    // Frame 0 settles normally via fillSettled; frames 5 and 9 are still pending.
    expect(await ask({ type: "fillSettled" }, { tab: { id: 15 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    expect(await ask({ type: "fillRun", tabId: 15 }, {})).toEqual([{ error: FILL_BUSY }]);

    // Subframe 5 commits navigation -> settles only frame 5; frame 9 still holds the gate.
    for (const cb of navCommitted) cb({ tabId: 15, frameId: 5 });
    expect(await ask({ type: "fillRun", tabId: 15 }, {})).toEqual([{ error: FILL_BUSY }]);

    // Subframe 9 fails to load -> settles frame 9; gate is now empty and released.
    for (const cb of navError) cb({ tabId: 15, frameId: 9 });
    const second = await ask({ type: "fillRun", tabId: 15 }, {});
    expect(second[0]).toMatchObject({ asked: 3 });
    for (const cb of removed) cb(15);
  });

  test("removed DOM iframe emitting no webNavigation event releases fillGates after fallback TTL expires", async () => {
    frameMode = { 0: "ok", 7: "ok" };
    mode = "ok";
    expect(await ask({ type: "frameReady" }, { tab: { id: 16 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    expect(await ask({ type: "frameReady" }, { tab: { id: 16 }, frameId: 7, url: "https://spa-embed.example/" })).toEqual([{ ok: true }]);
    sent.length = 0;

    const first = await ask({ type: "fillRun", tabId: 16 }, {});
    expect(first[0]).toMatchObject({ asked: 2 });
    // Frame 0 settles, but frame 7 is removed from the DOM without emitting webNavigation or fillSettled.
    expect(await ask({ type: "fillSettled" }, { tab: { id: 16 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);

    // Past FRAME_REPLY_MS (20 s) but before FILL_GATE_TTL_MS, the gate must remain locked.
    expect(fillGateTtlMs).toBeGreaterThan(FRAME_REPLY_MS);
    clock += FRAME_REPLY_MS + 1_000;
    expect(await ask({ type: "fillRun", tabId: 16 }, {})).toEqual([{ error: FILL_BUSY }]);

    // Once the fallback TTL elapses, the gate expires and a new fill can start immediately.
    clock += fillGateTtlMs;
    const second = await ask({ type: "fillRun", tabId: 16 }, {});
    expect(second[0]).toMatchObject({ asked: 2 });
    for (const cb of removed) cb(16);
  });

  test("manifest.json declares webNavigation permission", () => {
    const manifest = JSON.parse(readFileSync(join(import.meta.dir, "../static/manifest.json"), "utf8")) as { permissions: string[] };
    expect(manifest.permissions).toContain("webNavigation");
  });
});
