// A frame whose message port has closed is not still writing. The shortcut must be able to send
// again while the tab is still open. A sender timeout must not be what opens the gate.
import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import { FILL_BUSY, FRAME_REPLY_MS } from "../src/frames";
import { createFillPhase, createPanelFill, FILLING, stillFilling } from "../src/fillpanel";
import { isFillReply } from "../src/messages";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
type FillMode = "hang" | "closed" | "ch102" | "webkit-gone" | "busy-reply" | "malformed" | "ok";
type ProbeMode = "active-true" | "active-false" | "gone" | "ch102" | "unknown-msg" | "default";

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
        if (type === "fillProbe") {
          const pm = (opts?.frameId !== undefined ? probeMode[opts.frameId] : undefined) ?? "default";
          if (pm === "active-true") return { active: true };
          if (pm === "active-false") return { active: false };
          if (pm === "gone") throw new Error("Could not establish connection. Receiving end does not exist.");
          if (pm === "ch102") throw new Error(CH102_CLOSED);
          if (pm === "unknown-msg") return { error: "unknown message type" };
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

  test("dispatchFill retains FILL_BUSY frames in the lease while settling malformed replies", async () => {
    frameMode = { 0: "busy-reply", 5: "malformed" };
    expect(await ask({ type: "frameReady" }, { tab: { id: 14 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    expect(await ask({ type: "frameReady" }, { tab: { id: 14 }, frameId: 5, url: "https://embed.example/" })).toEqual([{ ok: true }]);
    sent.length = 0;
    const first = await ask({ type: "fillRun", tabId: 14 }, {});
    expect(first[0]).toMatchObject({ asked: 2, busy: [0], replyFailed: [5], timedOut: [] });

    // Frame 5 (malformed) was settled, but frame 0 (FILL_BUSY) remains leased while fillProbe reports active: true.
    probeMode = { 0: "active-true" };
    frameMode = { 0: "ok", 5: "ok" };
    expect(await ask({ type: "fillRun", tabId: 14 }, {})).toEqual([{ error: FILL_BUSY }]);

    // Once frame 0 settles (or reports idle / reloads), the next fillRun succeeds.
    const fillId = (fills(14)[0]?.msg as { fillId?: string } | undefined)?.fillId;
    expect(typeof fillId).toBe("string");
    expect(await ask({ type: "fillSettled", fillId }, { tab: { id: 14 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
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

    // Frame 0 was settled directly when it answered; only frame 5 remains leased and answers active: true.
    probeMode = { 5: "active-true" };
    expect(await ask({ type: "fillRun", tabId: 15 }, {})).toEqual([{ error: FILL_BUSY }]);

    // Subframe reloads and sends frameReady -> settles frame 5 and opens the gate.
    frameMode = { 0: "ok", 5: "ok" };
    expect(await ask({ type: "frameReady" }, { tab: { id: 15 }, frameId: 5, url: "https://embed.example/step2" })).toEqual([{ ok: true }]);
    const second = await ask({ type: "fillRun", tabId: 15 }, {});
    expect(second[0]).toMatchObject({ asked: 2 });
    for (const cb of removed) cb(15);
  });

  test("on-demand fillProbe liveness probe recovers a tab whose timed-out subframe unloaded, disconnected, or is idle", async () => {
    for (const [tabId, pm] of [[16, "gone"], [17, "ch102"], [18, "active-false"]] as Array<[number, ProbeMode]>) {
      installFastBudget();
      frameMode = { 0: "ok", 5: "hang" };
      expect(await ask({ type: "frameReady" }, { tab: { id: tabId }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
      expect(await ask({ type: "frameReady" }, { tab: { id: tabId }, frameId: 5, url: "https://embed.example/" })).toEqual([{ ok: true }]);
      sent.length = 0;
      const first = await ask({ type: "fillRun", tabId }, {});
      expect(first[0]).toMatchObject({ asked: 2, timedOut: [5] });
      const firstFillId = (fills(tabId)[0]?.msg as { fillId?: string } | undefined)?.fillId;
      expect(typeof firstFillId).toBe("string");

      // Next fillRun probes frame 5 with fillProbe carrying fillId; frame 5 is dead/idle so the gate self-heals and runs.
      probeMode = { 5: pm };
      frameMode = { 0: "ok", 5: "ok" };
      const recovered = await ask({ type: "fillRun", tabId }, {});
      expect(recovered[0]).toMatchObject({ asked: 2 });
      expect(sent.some(s => s.tabId === tabId && s.frameId === 5 && (s.msg as { type?: string; fillId?: string }).type === "fillProbe" && (s.msg as { fillId?: string }).fillId === firstFillId)).toBe(true);
      expect(sent.some(s => s.tabId === tabId && (s.msg as { type?: string }).type === "stillFilling")).toBe(false);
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

  test("stale lease probes fillProbe past TTL: live frame renews and stays locked, unresponsive wedged frame recovers", async () => {
    installFastBudget();
    frameMode = { 0: "hang" };
    expect(await ask({ type: "frameReady" }, { tab: { id: 20 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    sent.length = 0;
    const first = await ask({ type: "fillRun", tabId: 20 }, {});
    expect(first[0]).toMatchObject({ asked: 1, timedOut: [0] });

    // Past TTL: frame 0 still answers active: true, so the probe renews the lease and blocks overlap.
    clockOffset += fillGateTtlMs + 1;
    probeMode = { 0: "active-true" };
    expect(await ask({ type: "fillRun", tabId: 20 }, {})).toEqual([{ error: FILL_BUSY }]);

    // After the renewed TTL elapses and frame 0 stops answering active: true (wedged/unresponsive), the probe settles it.
    clockOffset += fillGateTtlMs + 1;
    probeMode = { 0: "default" };
    frameMode = { 0: "ok" };
    const recovered = await ask({ type: "fillRun", tabId: 20 }, {});
    expect(recovered[0]).toMatchObject({ asked: 1 });
    for (const cb of removed) cb(20);
  });

  test("older content script returning unknown message type to fillProbe fails closed until lease expiry", async () => {
    installFastBudget();
    frameMode = { 0: "hang" };
    expect(await ask({ type: "frameReady" }, { tab: { id: 23 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    sent.length = 0;
    const first = await ask({ type: "fillRun", tabId: 23 }, {});
    expect(first[0]).toMatchObject({ asked: 1, timedOut: [0] });

    // Before TTL expiry: unknown message type falls into unresponsiveIds and must NOT clear the active lease.
    probeMode = { 0: "unknown-msg" };
    frameMode = { 0: "ok" };
    expect(await ask({ type: "fillRun", tabId: 23 }, {})).toEqual([{ error: FILL_BUSY }]);

    // After TTL expiry: unresponsiveIds settles and a new fill proceeds.
    clockOffset += fillGateTtlMs + 1;
    const recovered = await ask({ type: "fillRun", tabId: 23 }, {});
    expect(recovered[0]).toMatchObject({ asked: 1 });
    for (const cb of removed) cb(23);
  });

  test("long fill past 120 s renews via fillHeartbeat and blocks overlapping fillRun across all frames", async () => {
    installFastBudget();
    frameMode = { 0: "ok", 5: "hang" };
    expect(await ask({ type: "frameReady" }, { tab: { id: 21 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    expect(await ask({ type: "frameReady" }, { tab: { id: 21 }, frameId: 5, url: "https://embed.example/" })).toEqual([{ ok: true }]);
    sent.length = 0;
    const first = await ask({ type: "fillRun", tabId: 21 }, {});
    expect(first[0]).toMatchObject({ asked: 2, timedOut: [5] });
    const fillId = (fills(21)[0]?.msg as { fillId?: string } | undefined)?.fillId;
    expect(typeof fillId).toBe("string");

    // Advance 90 s and send fillHeartbeat from frame 5, then advance another 60 s (150 s > 120 s TTL).
    clockOffset += 90_000;
    expect(await ask({ type: "fillHeartbeat", fillId }, { tab: { id: 21 }, frameId: 5, url: "https://embed.example/" })).toEqual([{ ok: true }]);
    clockOffset += 60_000;
    // Even if fillProbe is unresponsive ("default"), frame 5's renewed lease has not expired so overlap is refused.
    probeMode = { 5: "default" };
    expect(await ask({ type: "fillRun", tabId: 21 }, {})).toEqual([{ error: FILL_BUSY }]);
    expect(fills(21).length).toBe(2);
    for (const cb of removed) cb(21);
  });

  test("stale fillSettled carrying an old fillId does not clear a newer fill lease on the same tab", async () => {
    installFastBudget();
    frameMode = { 0: "hang" };
    expect(await ask({ type: "frameReady" }, { tab: { id: 22 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    sent.length = 0;
    const first = await ask({ type: "fillRun", tabId: 22 }, {});
    expect(first[0]).toMatchObject({ asked: 1, timedOut: [0] });
    const oldFillId = (fills(22)[0]?.msg as { fillId?: string } | undefined)?.fillId;
    expect(typeof oldFillId).toBe("string");

    // Frame reloads and a new fill starts with a fresh fillId.
    expect(await ask({ type: "frameReady" }, { tab: { id: 22 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    const second = await ask({ type: "fillRun", tabId: 22 }, {});
    expect(second[0]).toMatchObject({ asked: 1, timedOut: [0] });
    const newFillId = (fills(22)[1]?.msg as { fillId?: string } | undefined)?.fillId;
    expect(typeof newFillId).toBe("string");
    expect(newFillId).not.toBe(oldFillId);

    // Delayed fillSettled from the old attempt must be ignored.
    expect(await ask({ type: "fillSettled", fillId: oldFillId }, { tab: { id: 22 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    probeMode = { 0: "active-true" };
    expect(await ask({ type: "fillRun", tabId: 22 }, {})).toEqual([{ error: FILL_BUSY }]);

    // Matching fillSettled from the new attempt clears the lease.
    expect(await ask({ type: "fillSettled", fillId: newFillId }, { tab: { id: 22 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    frameMode = { 0: "ok" };
    const third = await ask({ type: "fillRun", tabId: 22 }, {});
    expect(third[0]).toMatchObject({ asked: 1 });
    for (const cb of removed) cb(22);
  });

  test("a WebKit-style transport rejection in dispatchFill settles the dead frame and releases fillGates", async () => {
    frameMode = { 0: "ok", 5: "webkit-gone" };
    mode = "ok";
    expect(await ask({ type: "frameReady" }, { tab: { id: 10 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
    expect(await ask({ type: "frameReady" }, { tab: { id: 10 }, frameId: 5, url: "https://embed.example/" })).toEqual([{ ok: true }]);
    sent.length = 0;
    const first = await ask({ type: "fillRun", tabId: 10 }, {});
    expect(first[0]).toMatchObject({ asked: 2, transportFailed: [5], gone: [] });
    // Frame 5 was settled by transport rejection and frame 0 was settled directly when it answered; no synthetic fillSettled needed.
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

  test("simulated MV3 service worker restart reloads active lease from chrome.storage.session and blocks overlapping fills", async () => {
    installFastBudget();
    const sessionData: Record<string, unknown> = {};
    const chromeObj = g.chrome as {
      runtime: { onMessage: { addListener(cb: Listener): void } };
      storage: { session?: { get(k: string): Promise<Record<string, unknown>>; set(v: Record<string, unknown>): Promise<void> } };
    };
    const prevSession = chromeObj.storage.session;
    const prevAddListener = chromeObj.runtime.onMessage.addListener;
    let workerListener: Listener | undefined;
    chromeObj.storage.session = {
      get: async (k: string) => ({ [k]: sessionData[k] !== undefined ? structuredClone(sessionData[k]) : undefined }),
      set: async (v: Record<string, unknown>) => {
        for (const [k, val] of Object.entries(v)) sessionData[k] = structuredClone(val);
      },
    };
    chromeObj.runtime.onMessage.addListener = (cb: Listener) => { workerListener = cb; };
    const askWorker = async (msg: unknown, sender: object = {}): Promise<unknown[]> => {
      const replies: unknown[] = [];
      let done = (): void => undefined;
      const answered = new Promise<void>(r => { done = r; });
      workerListener!(msg, sender, r => { replies.push(r); done(); });
      await Promise.race([answered, new Promise(r => savedGlobals.setTimeout(r, 2000))]);
      return replies;
    };

    try {
      // Worker 1 starts a long fill across two frames; frame 5 hangs past FRAME_REPLY_MS.
      await import("../src/background.ts?sw-restart-1");
      frameMode = { 0: "ok", 5: "hang" };
      expect(await askWorker({ type: "frameReady" }, { tab: { id: 30 }, frameId: 0, url: "https://a.example/" })).toEqual([{ ok: true }]);
      expect(await askWorker({ type: "frameReady" }, { tab: { id: 30 }, frameId: 5, url: "https://embed.example/" })).toEqual([{ ok: true }]);
      sent.length = 0;
      const first = await askWorker({ type: "fillRun", tabId: 30 }, {});
      expect(first[0]).toMatchObject({ asked: 2, timedOut: [5] });
      const fillId = (fills(30)[0]?.msg as { fillId?: string } | undefined)?.fillId;
      expect(typeof fillId).toBe("string");

      // Privacy guardrail: only tabId, frameId, fillId, sealed, and timestamps are stored in chrome.storage.session.
      // Frame 0 answered and settled directly without fillSettled; only timed-out frame 5 remains in lease.frames.
      const leaseTable = sessionData["vani.fillLeases"] as Record<string, Record<string, unknown>>;
      expect(leaseTable).toBeDefined();
      expect(Object.keys(leaseTable["30"]!).sort()).toEqual(["createdAt", "fillId", "frames", "sealed", "updatedAt"]);
      expect(Object.keys((leaseTable["30"]!.frames as Record<string, number>))).toEqual(["5"]);
      expect(JSON.stringify(leaseTable)).not.toContain("https://");

      // Simulate MV3 service worker restart: fresh background module with empty in-memory maps, same chrome.storage.session.
      await import("../src/background.ts?sw-restart-2");
      clockOffset += 90_000;
      expect(await askWorker({ type: "fillHeartbeat", fillId }, { tab: { id: 30 }, frameId: 5, url: "https://embed.example/" })).toEqual([{ ok: true }]);
      clockOffset += 60_000;

      // Second fillRun after restart reloads the lease from session storage and refuses overlapping fills.
      probeMode = { 5: "active-true" };
      frameMode = { 0: "ok", 5: "ok" };
      expect(await askWorker({ type: "fillRun", tabId: 30 }, {})).toEqual([{ error: FILL_BUSY }]);
      expect(fills(30).length).toBe(2);

      // Once frame 5 finishes and sends fillSettled with matching fillId, the restarted worker unlocks the tab.
      expect(await askWorker({ type: "fillSettled", fillId }, { tab: { id: 30 }, frameId: 5, url: "https://embed.example/" })).toEqual([{ ok: true }]);
      const afterSettle = await askWorker({ type: "fillRun", tabId: 30 }, {});
      expect(afterSettle[0]).toMatchObject({ asked: 2 });
    } finally {
      chromeObj.storage.session = prevSession;
      chromeObj.runtime.onMessage.addListener = prevAddListener;
    }
  });
});

describe("wired background + contentListener + createPanelFill integration", () => {
  async function setupWired(tag: string) {
    const sessionData: Record<string, unknown> = {};
    const chromeObj = g.chrome as {
      runtime: { onMessage: { addListener(cb: Listener): void } };
      storage: { session?: { get(k: string): Promise<Record<string, unknown>>; set(v: Record<string, unknown>): Promise<void> } };
      tabs: { sendMessage: (tabId: number, msg: unknown, opts?: { frameId?: number }) => Promise<unknown> };
      commands: { onCommand: { addListener(cb: (command: string) => void): void } };
    };
    const prevSession = chromeObj.storage.session;
    const prevAddListener = chromeObj.runtime.onMessage.addListener;
    const prevSendMessage = chromeObj.tabs.sendMessage;
    const prevOnCommand = chromeObj.commands.onCommand.addListener;

    let bgListener: Listener | undefined;
    const bgCommands: Array<(cmd: string) => void> = [];
    const wiredSent: Array<{ tabId: number; frameId: number | undefined; msg: unknown }> = [];
    const frameListeners = new Map<string, Listener>();

    chromeObj.storage.session = {
      get: async (k: string) => ({ [k]: sessionData[k] !== undefined ? structuredClone(sessionData[k]) : undefined }),
      set: async (v: Record<string, unknown>) => {
        for (const [k, val] of Object.entries(v)) sessionData[k] = structuredClone(val);
      },
    };
    chromeObj.runtime.onMessage.addListener = (cb: Listener) => { bgListener = cb; };
    chromeObj.commands.onCommand.addListener = (cb: (cmd: string) => void) => { bgCommands.push(cb); };
    chromeObj.tabs.sendMessage = (tabId: number, msg: unknown, opts?: { frameId?: number }) => {
      wiredSent.push({ tabId, frameId: opts?.frameId, msg });
      const l = frameListeners.get(`${tabId}:${opts?.frameId ?? 0}`);
      if (!l) return Promise.reject(new Error("Could not establish connection. Receiving end does not exist."));
      return new Promise(resolve => {
        l(msg, {}, r => resolve(r));
      });
    };

    await import(`../src/background.ts?wired-${tag}`);

    const askBg = async (msg: unknown, sender: object = {}): Promise<unknown> => {
      let reply: unknown;
      let done = (): void => undefined;
      const answered = new Promise<void>(r => { done = r; });
      bgListener!(msg, sender, r => { reply = r; done(); });
      await Promise.race([answered, new Promise(r => savedGlobals.setTimeout(r, 2000))]);
      return reply;
    };

    const cleanup = () => {
      chromeObj.storage.session = prevSession;
      chromeObj.runtime.onMessage.addListener = prevAddListener;
      chromeObj.tabs.sendMessage = prevSendMessage;
      chromeObj.commands.onCommand.addListener = prevOnCommand;
    };

    return { sessionData, wiredSent, frameListeners, bgCommands, askBg, cleanup };
  }

  test("answered frame leaves no active lease in vani.fillLeases even when fillSettled is dropped", async () => {
    const w = await setupWired("answered-drop");
    const frame0Mod = await import("../src/frames.ts?wired-f0-drop");
    try {
      const tabId = 41;
      let fillCalls = 0;
      const l0 = frame0Mod.contentListener({
        scan: async () => ({ fields: 0, matched: 0, host: "a.example", disabled: false }),
        fill: async () => { fillCalls++; return { outcomes: [{ label: "Email", filled: true }], exit: "done", fields: 1 }; },
        capture: async () => ({ added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, unchanged: 0 }),
        appliedShow: null,
        // Drop fillSettled intentionally (no background notification sent).
        fillSettled: () => undefined,
      });
      w.frameListeners.set(`${tabId}:0`, l0);
      expect(await w.askBg({ type: "frameReady" }, { tab: { id: tabId }, frameId: 0, url: "https://a.example/" })).toEqual({ ok: true });

      const first = await w.askBg({ type: "fillRun", tabId }, {});
      expect(first).toMatchObject({ asked: 1 });
      expect(fillCalls).toBe(1);

      // Lease must be completely cleared in chrome.storage.session without fillSettled.
      const leaseTable = w.sessionData["vani.fillLeases"] as Record<string, unknown> | undefined;
      expect(leaseTable?.[String(tabId)]).toBeUndefined();

      // Immediate second fillRun succeeds with no probe and no FILL_BUSY.
      const second = await w.askBg({ type: "fillRun", tabId }, {});
      expect(second).toMatchObject({ asked: 1 });
      expect(fillCalls).toBe(2);
      expect(w.wiredSent.filter(s => (s.msg as { type?: string }).type === "fillProbe")).toEqual([]);
    } finally {
      frame0Mod.releaseFillClaim();
      w.cleanup();
    }
  });

  test("clicking in-page Fill with a stale lease settles it via fillProbe, runs the fill, and emits zero busy toasts", async () => {
    const w = await setupWired("stale-panel-fill");
    const frame0Mod = await import("../src/frames.ts?wired-f0-stale");
    try {
      const tabId = 42;
      const toasts: string[] = [];
      let busyReports = 0;
      let fillCalls = 0;
      const phase = createFillPhase();
      let own: { filled: number; review: number; left: number; manual: number; tooLong: number; fields: number; stopped: number; text: string } | undefined;

      const panelFill = createPanelFill({
        send: msg => w.askBg(msg, { tab: { id: tabId }, frameId: 0, url: "https://a.example/" }),
        toast: t => { toasts.push(t); },
        append: t => { toasts.push(t); },
        own: () => own,
        clearOwn: () => { own = undefined; },
        phase,
        claimHeld: frame0Mod.fillClaimHeld,
        busy: () => { busyReports++; },
        threw: () => { throw new Error("unexpected send throw"); },
      });

      const l0 = frame0Mod.contentListener({
        scan: async () => ({ fields: 0, matched: 0, host: "a.example", disabled: false }),
        fill: async () => {
          fillCalls++;
          own = { filled: 1, review: 0, left: 0, manual: 0, tooLong: 0, fields: 1, stopped: 0, text: "Filled 1 field." };
          return { outcomes: [{ label: "Email", filled: true }], exit: "done", fields: 1 };
        },
        capture: async () => ({ added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, unchanged: 0 }),
        appliedShow: null,
        // Mirrors content.ts: stillFilling returns true and toasts whenever panelFill.pending() is true.
        stillFilling: () => {
          if (!frame0Mod.fillClaimHeld() && !panelFill.pending()) return false;
          toasts.push(stillFilling(phase.get()));
          return true;
        },
      });
      w.frameListeners.set(`${tabId}:0`, l0);
      expect(await w.askBg({ type: "frameReady" }, { tab: { id: tabId }, frameId: 0, url: "https://a.example/" })).toEqual({ ok: true });

      // Seed a stale lease in vani.fillLeases (as after a worker restart or dropped settlement), while frame 0 is idle.
      const now = Date.now();
      w.sessionData["vani.fillLeases"] = {
        [String(tabId)]: {
          fillId: "stale-fill-99",
          sealed: true,
          createdAt: now - 5_000,
          updatedAt: now - 5_000,
          frames: { "0": now + 60_000 },
        },
      };

      await panelFill.run(false, false);

      expect(fillCalls).toBe(1);
      expect(busyReports).toBe(0);
      expect(toasts).toEqual([FILLING, "Filled 1 fields. Check, then submit yourself."]);
      expect(toasts.some(t => t.startsWith("Still filling"))).toBe(false);
      // Background probed with fillProbe (carrying stale fillId), never stillFilling.
      expect(w.wiredSent.filter(s => (s.msg as { type?: string }).type === "fillProbe")).toEqual([
        { tabId, frameId: 0, msg: { type: "fillProbe", fillId: "stale-fill-99" } },
      ]);
      expect(w.wiredSent.filter(s => (s.msg as { type?: string }).type === "stillFilling")).toEqual([]);
      // Lease is gone after the new fill answered and settled.
      const leaseTable = w.sessionData["vani.fillLeases"] as Record<string, unknown> | undefined;
      expect(leaseTable?.[String(tabId)]).toBeUndefined();
    } finally {
      frame0Mod.releaseFillClaim();
      w.cleanup();
    }
  });

  test("clicking Fill while another frame holds fillClaimHeld for the leased fillId returns FILL_BUSY, renews only that active frame, and shows one busy toast", async () => {
    installFastBudget();
    const w = await setupWired("live-child-busy");
    const frame0Mod = await import("../src/frames.ts?wired-f0-busy");
    const frame5Mod = await import("../src/frames.ts?wired-f5-busy");
    try {
      const tabId = 43;
      const toasts0: string[] = [];
      const toasts5: string[] = [];
      let busyReports0 = 0;
      const phase0 = createFillPhase();
      let releaseFrame5!: (r: { outcomes: Array<{ label: string; filled: boolean }>; exit: "done"; fields: number }) => void;
      let frame5Calls = 0;

      const panelFill0 = createPanelFill({
        send: msg => w.askBg(msg, { tab: { id: tabId }, frameId: 0, url: "https://a.example/" }),
        toast: t => { toasts0.push(t); },
        append: t => { toasts0.push(t); },
        own: () => undefined,
        clearOwn: () => undefined,
        phase: phase0,
        claimHeld: frame0Mod.fillClaimHeld,
        busy: () => { busyReports0++; },
        threw: () => { throw new Error("unexpected send throw"); },
      });

      const l0 = frame0Mod.contentListener({
        scan: async () => ({ fields: 0, matched: 0, host: "a.example", disabled: false }),
        fill: async () => ({ outcomes: [], exit: "no_fields", fields: 0 }),
        capture: async () => ({ added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, unchanged: 0 }),
        appliedShow: null,
        stillFilling: () => {
          if (!frame0Mod.fillClaimHeld() && !panelFill0.pending()) return false;
          toasts0.push(stillFilling(phase0.get()));
          return true;
        },
      });
      const l5 = frame5Mod.contentListener({
        scan: async () => ({ fields: 1, matched: 1, host: "embed.example", disabled: false }),
        fill: () => {
          frame5Calls++;
          if (frame5Calls === 1) return new Promise(r => { releaseFrame5 = r; });
          return Promise.resolve({ outcomes: [{ label: "Email", filled: true }], exit: "done", fields: 1 });
        },
        capture: async () => ({ added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, unchanged: 0 }),
        appliedShow: null,
        fillSettled: fillId => {
          void w.askBg({ type: "fillSettled", ...(fillId ? { fillId } : {}) }, { tab: { id: tabId }, frameId: 5, url: "https://embed.example/" });
        },
        stillFilling: () => {
          if (!frame5Mod.fillClaimHeld()) return false;
          toasts5.push("Still filling: writing. One press is enough.");
          return true;
        },
      });

      w.frameListeners.set(`${tabId}:0`, l0);
      w.frameListeners.set(`${tabId}:5`, l5);
      expect(await w.askBg({ type: "frameReady" }, { tab: { id: tabId }, frameId: 0, url: "https://a.example/" })).toEqual({ ok: true });
      expect(await w.askBg({ type: "frameReady" }, { tab: { id: tabId }, frameId: 5, url: "https://embed.example/" })).toEqual({ ok: true });

      // First fill: frame 0 answers and settles; frame 5 times out while genuinely holding fillClaimHeld().
      const first = await w.askBg({ type: "fillRun", tabId }, {});
      expect(first).toMatchObject({ asked: 2, timedOut: [5] });
      expect(frame0Mod.fillClaimHeld()).toBe(false);
      expect(frame5Mod.fillClaimHeld()).toBe(true);

      const leaseBefore = (w.sessionData["vani.fillLeases"] as Record<string, { fillId: string; frames: Record<string, number> }>)[String(tabId)]!;
      expect(Object.keys(leaseBefore.frames)).toEqual(["5"]);
      const expBefore = leaseBefore.frames["5"]!;

      // Advance clock so renewal is observable, and also verify an idle frame 0 entry would be settled if present.
      clockOffset += 10_000;
      (w.sessionData["vani.fillLeases"] as Record<string, { frames: Record<string, number> }>)[String(tabId)]!.frames["0"] = Date.now() + 30_000;

      // User clicks Fill in top frame's panel while frame 5 is still actively filling.
      w.wiredSent.length = 0;
      await panelFill0.run(false, false);

      expect(busyReports0).toBe(1);
      // Exactly one busy toast in the panel (after the initial "Filling..." toast), and zero toasts in frame 5 from the probe.
      expect(toasts0).toEqual([FILLING, stillFilling("")]);
      expect(toasts5).toEqual([]);
      expect(w.wiredSent.filter(s => (s.msg as { type?: string }).type === "stillFilling")).toEqual([]);

      // Only active frame 5 was renewed; idle frame 0 was settled out of the lease.
      const leaseAfter = (w.sessionData["vani.fillLeases"] as Record<string, { fillId: string; frames: Record<string, number> }>)[String(tabId)]!;
      expect(Object.keys(leaseAfter.frames)).toEqual(["5"]);
      expect(leaseAfter.frames["5"]!).toBeGreaterThan(expBefore);

      // Keyboard shortcut during the same live child-frame fill triggers noticeStillFilling -> stillFilling busy toast in frame 5.
      active = [{ id: tabId, url: "https://a.example/" }];
      for (const cb of w.bgCommands) cb("fill-form");
      for (let i = 0; i < 30 && toasts5.length < 1; i++) await new Promise(r => savedGlobals.setTimeout(r, 5));
      expect(toasts5).toEqual(["Still filling: writing. One press is enough."]);

      // Releasing frame 5 sends fillSettled and clears the lease so the next Fill succeeds.
      releaseFrame5({ outcomes: [{ label: "Email", filled: true }], exit: "done", fields: 1 });
      await new Promise(r => savedGlobals.setTimeout(r, 10));
      expect(frame5Mod.fillClaimHeld()).toBe(false);
      toasts0.length = 0;
      busyReports0 = 0;
      await panelFill0.run(false, false);
      expect(busyReports0).toBe(0);
      expect(frame5Calls).toBe(2);
    } finally {
      frame0Mod.releaseFillClaim();
      frame5Mod.releaseFillClaim();
      active = [{ id: 6, url: "https://a.example/" }];
      w.cleanup();
    }
  });
});
