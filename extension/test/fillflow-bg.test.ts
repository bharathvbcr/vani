// The tab-wide fill in the background: the empty-frame notice and toolbar badge, the counts a panel gets, and which frames reopen a closed panel.
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { FrameDisconnectError } from "../src/frames";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const savedGlobals = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
const commands: Array<(command: string) => void> = [];
const sent: Array<{ tabId: number; frameId: number; msg: { type?: string; reopen?: unknown; [k: string]: unknown } }> = [];
const badges: Array<{ tabId?: number; text: string }> = [];
let active: Array<{ id?: number; url?: string }> = [];
/** What a frame answers to a fill, by frame id; a function throws or hangs the way a dead frame does. */
let fillReply: (frameId: number) => unknown = () => ({ outcomes: [] });
let noticeReply: (frameId: number) => unknown = () => ({ shown: true });
let local: Record<string, unknown> = {};

const URL_A = "https://jobs.example/apply";
const frame = (id: number, tab = 6) => ({ tab: { id: tab }, frameId: id, url: URL_A });
const NO_FIELDS = { outcomes: [], exit: "no_fields", fields: 0 };
const WITH_FIELDS = { outcomes: [{ label: "L", filled: true }, { label: "M", filled: false, reason: "no_match" }], exit: "done", fields: 2 };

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
      local: {
        get: async (k: string | string[]) => Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in local).map(x => [x, local[x]])),
        set: async (items: Record<string, unknown>) => { local = { ...local, ...items }; },
        remove: async () => undefined,
      },
      session: undefined,
    },
    tabs: {
      onUpdated: { addListener() {} },
      onRemoved: { addListener() {} },
      query: async () => active,
      get: async (id: number) => ({ id, url: URL_A }),
      sendMessage: async (tabId: number, msg: { type?: string }, opts?: { frameId?: number }) => {
        const frameId = opts?.frameId ?? 0;
        sent.push({ tabId, frameId, msg });
        if (msg.type === "fill") {
          // A frame tells the background when its fill is over (content.ts fillSettled), which is what frees the tab's gate.
          const reply = fillReply(frameId);
          setTimeout(() => { void ask({ type: "fillSettled" }, frame(frameId, tabId)); }, 0);
          return reply;
        }
        if (msg.type === "noFields") return noticeReply(frameId);
        return {};
      },
    },
    action: {
      setBadgeText: async (d: { tabId?: number; text: string }) => { badges.push({ tabId: d.tabId, text: d.text }); },
      setBadgeBackgroundColor: async () => undefined,
    },
    scripting: { executeScript: async () => [] },
    commands: { onCommand: { addListener(cb: (command: string) => void) { commands.push(cb); } } },
  };
  await import("../src/background.ts?fillflow");
});
afterAll(() => { g.chrome = savedGlobals.chrome; g.browser = savedGlobals.browser; });

beforeEach(async () => {
  await new Promise(r => setTimeout(r, 30)); // the last test's frames tell the background they are done, which frees the tab's gate
  sent.length = 0;
  badges.length = 0;
  active = [{ id: 6, url: URL_A }];
  fillReply = () => ({ outcomes: [] });
  noticeReply = () => ({ shown: true });
});

async function ask(msg: unknown, sender: object = {}): Promise<unknown> {
  let out: unknown;
  let done: () => void = () => undefined;
  const answered = new Promise<void>(r => { done = r; });
  listener!(msg, sender, r => { out = r; done(); });
  await Promise.race([answered, new Promise(r => setTimeout(r, 2000))]);
  return out;
}

/** Register frames 0 and 3 of tab 6, as their content scripts do. */
async function register(...frames: number[]): Promise<void> {
  for (const f of frames) await ask({ type: "frameReady" }, frame(f));
}

const fills = () => sent.filter(s => s.msg.type === "fill");
const notices = () => sent.filter(s => s.msg.type === "noFields");
/** The settle after a fill: fire-and-forget work (silent-frame reports, badges) lands. */
const settle = () => new Promise(r => setTimeout(r, 30));

describe("every answered frame found no field", () => {
  test("one notice goes to the top frame only, and the toolbar says so", async () => {
    await register(0, 3);
    fillReply = () => NO_FIELDS;
    const r = await ask({ type: "fillRun" }, frame(3)) as { counts: Record<string, number> };
    await settle();
    expect(notices().map(n => [n.tabId, n.frameId])).toEqual([[6, 0]]);
    expect(notices()[0]!.msg).toEqual({ type: "noFields" });
    expect(badges.filter(b => b.text !== "" && b.tabId === 6).length).toBe(1);
    expect(badges.find(b => b.text !== "")!.text).not.toBe("✓?"); // that is the waiting-question marker
    expect(r.counts).toMatchObject({ fields: 0, stopped: 0, answered: 2, failed: 0 });
  });

  test("the shortcut and the popup's Fill give the same one notice", async () => {
    await register(0, 3);
    fillReply = () => NO_FIELDS;
    for (const cb of commands) cb("fill-form");
    await settle();
    expect(notices().length).toBe(1);
    sent.length = 0;
    await ask({ type: "fillRun" }, {});
    await settle();
    expect(notices().length).toBe(1);
  });

  test("a frame that cannot show the notice does not fail the fill", async () => {
    await register(0);
    fillReply = () => NO_FIELDS;
    noticeReply = () => { throw new Error("Receiving end does not exist"); };
    const r = await ask({ type: "fillRun" }, frame(0)) as { counts?: unknown; error?: string };
    expect(r.error).toBeUndefined();
    expect(r.counts).toBeDefined();
  });
});

describe("the notice is not sent when 'no fields' is not what the frames said", () => {
  test("one frame had fields", async () => {
    await register(0, 3);
    fillReply = id => (id === 3 ? WITH_FIELDS : NO_FIELDS);
    await ask({ type: "fillRun" }, frame(3));
    await settle();
    expect(notices()).toEqual([]);
    expect(badges.filter(b => b.text !== "")).toEqual([]);
  });

  test("one frame did not answer: its fields are unknown", async () => {
    await register(0, 3);
    fillReply = id => { if (id === 3) throw new FrameDisconnectError("frame port disconnected"); return NO_FIELDS; };
    await ask({ type: "fillRun" }, frame(0));
    await settle();
    expect(notices()).toEqual([]);
  });

  test("a frame that stopped (no saved answers, Vani off here) is not an empty page", async () => {
    await register(0);
    for (const exit of ["no_bank", "disabled"]) {
      fillReply = () => ({ outcomes: [], exit, fields: 0 });
      await ask({ type: "fillRun" }, frame(0));
      await settle();
    }
    expect(notices()).toEqual([]);
  });

  test("an older frame's reply, which has no exit, says nothing about fields", async () => {
    await register(0);
    fillReply = () => ({ outcomes: [] });
    await ask({ type: "fillRun" }, frame(0));
    await settle();
    expect(notices()).toEqual([]);
  });

  test("no frame answered at all", async () => {
    // No frame is registered for tab 6 here and the page cannot be scripted: the fill is an error, not 'no fields'.
    active = [{ id: 77, url: URL_A }];
    const r = await ask({ type: "fillRun" }, {}) as { error?: string };
    expect(r.error).toBeDefined();
    expect(notices()).toEqual([]);
  });
});

describe("the toolbar mark of an empty page", () => {
  test("a later fill that finds fields takes it off again", async () => {
    await register(0);
    fillReply = () => NO_FIELDS;
    await ask({ type: "fillRun" }, frame(0));
    await settle();
    expect(badges.filter(b => b.text !== "").length).toBe(1);
    fillReply = () => WITH_FIELDS;
    badges.length = 0;
    await ask({ type: "fillRun" }, frame(0));
    await settle();
    expect(badges).toEqual([{ tabId: 6, text: "" }]);
  });

  test("a fill that never marked the tab does not clear a badge that is not its own", async () => {
    await register(0);
    fillReply = () => WITH_FIELDS;
    await ask({ type: "fillRun" }, frame(0));
    await settle();
    expect(badges).toEqual([]);
  });
});

describe("the counts a page gets", () => {
  test("fields and stopped frames are counted, and no frame's outcome or label is in them", async () => {
    await register(0, 3);
    fillReply = id => (id === 3 ? { outcomes: [], exit: "no_bank", fields: 0 } : WITH_FIELDS);
    const r = await ask({ type: "fillRun" }, frame(0));
    expect(r).toEqual({ counts: { filled: 1, review: 0, left: 1, manual: 0, tooLong: 0, fields: 2, stopped: 1, answered: 2, failed: 0 } });
    expect(JSON.stringify(r)).not.toContain("\"L\"");
  });
});

describe("which frames reopen a panel the owner closed", () => {
  const reopenOf = () => Object.fromEntries(fills().map(f => [f.frameId, f.msg.reopen]));

  test("the popup's Fill and the shortcut reopen it in every frame", async () => {
    await register(0, 3);
    await ask({ type: "fillRun" }, {});
    await settle();
    expect(reopenOf()).toEqual({ 0: true, 3: true });
    sent.length = 0;
    for (const cb of commands) cb("fill-form");
    await settle();
    expect(reopenOf()).toEqual({ 0: true, 3: true });
  });

  test("a panel's own press reopens only the frame it was pressed in", async () => {
    await register(0, 3);
    await ask({ type: "fillRun" }, frame(3));
    await settle();
    expect(reopenOf()).toEqual({ 0: false, 3: true });
    sent.length = 0;
    await ask({ type: "fillRun" }, frame(0));
    await settle();
    expect(reopenOf()).toEqual({ 0: true, 3: false });
  });

  test("a page cannot reopen other frames' panels by saying so", async () => {
    await register(0, 3);
    for (const extra of [{ reopen: true }, { reopen: [0, 3] }, { reopenFrame: 0 }, { frameId: 0 }]) {
      sent.length = 0;
      await ask({ type: "fillRun", ...extra }, frame(3));
      await settle();
      expect(reopenOf(), JSON.stringify(extra)).toEqual({ 0: false, 3: true });
    }
  });
});
