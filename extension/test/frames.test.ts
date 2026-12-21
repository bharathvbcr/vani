// Messages between the popup (or the keyboard command) and the content script
// in each frame of a tab, against a fake chrome that answers like Chrome 155
// does (test/live.ts checks the same things in the real browser):
// - a message sent to the tab without a frameId is delivered to every frame with
//   a listener and resolves with whichever frame replies first;
// - scripting.executeScript lists only frames the extension may script, never a
//   cross-origin iframe whose host is only in content_scripts.matches;
// - a message to a frame with no listener fails "Receiving end does not exist".
import { afterEach, describe, expect, test } from "bun:test";
import {
  ACCEPT, AUDIT_TAB_TIMEOUT_MS, type FrameStore, MAX_FRAMES_PER_TAB, MAX_TABS, aggregateTabAudit, auditTab, contentListener, createFrameRegistry, fanOut, mergeFill, notAnswered, sumCaptures, toFrames,
} from "../src/frames";
import { type CaptureReply, type FillReply, type ScanReply, SENDER_POLICY, TO_BACKGROUND, TO_CONTENT } from "../src/messages";
import { MAX_RESUME_BYTES, toBase64 } from "../src/resume";

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, window: g.window };
afterEach(() => { g.chrome = saved.chrome; g.window = saved.window; });

const never = <T>(): Promise<T> => new Promise<T>(() => undefined);
const later = <T>(ms: number, v: T): Promise<T> => new Promise<T>(r => setTimeout(() => r(v), ms));

/** `script`: a content script listener runs there. `scriptable`: executeScript may run there (default true). */
interface FakeFrame { id: number; script: boolean; scriptable?: boolean; reply: (msg: unknown) => Promise<unknown> }

function fakeChrome(frames: FakeFrame[]) {
  const calls = { injected: 0, sent: [] as Array<number | undefined> };
  const scriptable = () => frames.filter(f => f.scriptable !== false);
  g.chrome = {
    tabs: {
      query: async () => [{ id: 42 }],
      sendMessage: (tabId: number, msg: unknown, o?: { frameId?: number }) => {
        expect(tabId).toBe(42);
        calls.sent.push(o?.frameId);
        const live = frames.filter(f => f.script);
        const nobody = () => Promise.reject(new Error("Could not establish connection. Receiving end does not exist."));
        if (o?.frameId === undefined) return live.length ? Promise.race(live.map(f => f.reply(msg))) : nobody();
        const f = live.find(x => x.id === o.frameId);
        return f ? f.reply(msg) : nobody();
      },
    },
    scripting: {
      executeScript: async (d: { target: { tabId: number; allFrames?: boolean }; files?: string[]; func?: () => unknown }) => {
        expect(d.target).toEqual({ tabId: 42, allFrames: true });
        if (d.files) {
          calls.injected++;
          for (const f of scriptable()) f.script = true;
          return scriptable().map(f => ({ frameId: f.id }));
        }
        // Run the probe in each scriptable frame's own window.
        return scriptable().map(f => {
          g.window = { __vaniApply: f.script ? true : undefined };
          return { frameId: f.id, result: d.func!() };
        });
      },
    },
  };
  return calls;
}

const none = { registered: async () => [] };
const reg = (ids: number[]) => ({ registered: async (tabId: number) => { expect(tabId).toBe(42); return ids; } });
const filled = (label: string) => ({ label, filled: true, key: label.toLowerCase() });
const EMPTY_FILL: FillReply = { outcomes: [] };

describe("fill and save across frames", () => {
  test("a form whose fields are only in an iframe is reported, not the empty top frame's reply", async () => {
    fakeChrome([
      { id: 0, script: true, reply: async () => EMPTY_FILL },
      { id: 7, script: true, reply: () => later(20, { outcomes: [filled("Email"), filled("Phone"), { label: "Essay", filled: false, reason: "no_match" }] }) },
    ]);
    const r = await toFrames<FillReply>({ type: "fill" }, none);
    const outcomes = mergeFill(r);
    expect(outcomes.filter(o => o.filled).map(o => o.label)).toEqual(["Email", "Phone"]);
    expect(outcomes.length).toBe(3);
    expect(notAnswered(r)).toBe("");
  });

  test("an iframe executeScript cannot list (a manifest match only) is asked because its content script registered", async () => {
    const calls = fakeChrome([
      { id: 0, script: false, reply: async () => EMPTY_FILL },
      { id: 5, script: true, scriptable: false, reply: () => later(5, { outcomes: [filled("First Name"), filled("Email")] }) },
    ]);
    const r = await toFrames<FillReply>({ type: "fill" }, reg([5]));
    expect(mergeFill(r).map(o => o.label)).toEqual(["First Name", "Email"]);
    expect(r).toMatchObject({ asked: 1, failed: [], gone: [] });
    expect(calls.injected).toBe(0);
  });

  test("a registered frame that is also probed is asked once", async () => {
    const calls = fakeChrome([{ id: 0, script: true, reply: async () => ({ outcomes: [filled("Name")] }) }]);
    const r = await toFrames<FillReply>({ type: "fill" }, reg([0, 0]));
    expect(calls.sent).toEqual([0]);
    expect(mergeFill(r).length).toBe(1);
  });

  test("a registered frame with no listener any more is gone: not asked, not failed, not 'did not answer'", async () => {
    fakeChrome([
      { id: 0, script: true, reply: async () => ({ outcomes: [filled("Name")] }) },
      { id: 12, script: false, scriptable: false, reply: () => never() },
    ]);
    const r = await toFrames<FillReply>({ type: "fill" }, reg([12, 0]));
    expect(r).toMatchObject({ asked: 1, failed: [], gone: [12] });
    expect(notAnswered(r)).toBe("");
  });

  test("when every listed frame is gone, the content script is injected and the frames asked again", async () => {
    const calls = fakeChrome([
      { id: 0, script: false, reply: async () => ({ outcomes: [filled("City")] }) },
      { id: 12, script: false, scriptable: false, reply: () => never() },
    ]);
    const r = await toFrames<FillReply>({ type: "fill" }, reg([12]));
    expect(calls.injected).toBe(1);
    expect(mergeFill(r).map(o => o.label)).toEqual(["City"]);
    expect(r.gone).toEqual([12]);
  });

  test("the background's frame list failing or hanging still asks the frames the probe found", async () => {
    fakeChrome([{ id: 0, script: true, reply: async () => ({ outcomes: [filled("Name")] }) }]);
    const broken = await toFrames<FillReply>({ type: "fill" }, { registered: async () => { throw new Error("worker gone"); } });
    expect(mergeFill(broken).length).toBe(1);
    const hung = await toFrames<FillReply>({ type: "fill" }, { registered: () => never(), timeoutMs: 50 });
    expect(mergeFill(hung).length).toBe(1);
  });

  test("a frame that never answers does not hang the popup past the timeout, and the others still count", async () => {
    const calls = fakeChrome([
      { id: 0, script: true, reply: async () => EMPTY_FILL },
      { id: 3, script: true, reply: () => later(5, { outcomes: [filled("Name")] }) },
      { id: 9, script: true, reply: () => never() },
    ]);
    const start = Date.now();
    const r = await toFrames<FillReply>({ type: "fill" }, { ...none, timeoutMs: 80 });
    expect(Date.now() - start).toBeLessThan(1000);
    expect(mergeFill(r).map(o => o.label)).toEqual(["Name"]);
    expect(r.asked).toBe(3);
    expect(r.failed.map(f => f.frameId)).toEqual([9]);
    expect(notAnswered(r)).toContain("1 of 3 frames");
    expect(calls.sent.sort()).toEqual([0, 3, 9]);
  });

  test("a same-origin child frame (no listener of its own) is not asked, so it is not reported as silent", async () => {
    const calls = fakeChrome([
      { id: 0, script: true, reply: async () => ({ outcomes: [filled("Name")] }) },
      { id: 4, script: false, reply: () => never() },
    ]);
    const r = await toFrames<FillReply>({ type: "fill" }, { ...none, timeoutMs: 80 });
    expect(calls.sent).toEqual([0]);
    expect(r.asked).toBe(1);
    expect(calls.injected).toBe(0);
  });

  test("a page with no content script anywhere gets it injected once, then every frame is asked", async () => {
    const calls = fakeChrome([
      { id: 0, script: false, reply: async () => EMPTY_FILL },
      { id: 2, script: false, reply: async () => ({ outcomes: [filled("City")] }) },
    ]);
    const r = await toFrames<FillReply>({ type: "fill" }, none);
    expect(calls.injected).toBe(1);
    expect(mergeFill(r).map(o => o.label)).toEqual(["City"]);
  });

  test("a page Vani cannot start on is an error, not an empty result", async () => {
    fakeChrome([{ id: 0, script: false, scriptable: false, reply: () => never() }]);
    await expect(toFrames<FillReply>({ type: "fill" }, none)).rejects.toThrow("Vani could not start on this page");
  });

  test("an error reply or a malformed reply is a frame that failed, never a frame with nothing to fill", async () => {
    fakeChrome([
      { id: 0, script: true, reply: async () => ({ error: "storage refused" }) },
      { id: 1, script: true, reply: async () => undefined },
      { id: 2, script: true, reply: async () => ({ outcomes: "nope" }) },
      { id: 3, script: true, reply: async () => ({ outcomes: [filled("Name")] }) },
    ]);
    const r = await toFrames<FillReply>({ type: "fill" }, none);
    expect(mergeFill(r).map(o => o.label)).toEqual(["Name"]);
    expect(r.failed.map(f => f.frameId)).toEqual([0, 1, 2]);
    expect(r.failed[0]!.error).toBe("storage refused");
  });

  test("save adds every frame's counts", async () => {
    const c = (added: number, unchanged: number): CaptureReply => ({ added, updated: 1, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 2, unchanged });
    fakeChrome([
      { id: 0, script: true, reply: async () => c(0, 0) },
      { id: 5, script: true, scriptable: false, reply: () => later(10, c(4, 3)) },
    ]);
    const r = await toFrames<CaptureReply>({ type: "capture" }, reg([5]));
    expect(sumCaptures(r)).toEqual({ added: 4, updated: 2, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 4, skippedFull: 0, unchanged: 3 });
  });

  test("no active tab is an error, not an empty result", async () => {
    fakeChrome([]);
    (g.chrome as { tabs: { query: () => Promise<unknown[]> } }).tabs.query = async () => [];
    await expect(toFrames<FillReply>({ type: "fill" }, none)).rejects.toThrow("no active tab");
  });
});

describe("attachResume and tabId across frames", () => {
  const attach = { type: "attachResume", name: "Resume_Synthetic.pdf", pdf: "JVBERi0=", pickedAt: "" } as const;
  /** A chrome whose active tab is 42 and whose tabs reply as `reply` says; records every tab and frame asked. */
  function twoTabs(reply: (tabId: number, frameId: number) => unknown) {
    const asked: Array<[number, number | undefined]> = [];
    const queried = { n: 0 };
    g.chrome = {
      tabs: {
        query: async () => { queried.n++; return [{ id: 42 }]; },
        sendMessage: async (tabId: number, _msg: unknown, o?: { frameId?: number }) => { asked.push([tabId, o?.frameId]); return reply(tabId, o?.frameId ?? 0); },
      },
      scripting: { executeScript: async () => [] },
    };
    return { asked, queried };
  }

  test("attachResume is accepted by its own check: a reply with outcomes answers, anything else is a failed frame", async () => {
    twoTabs((_t, f) => (f === 3 ? { nope: true } : { outcomes: [{ label: "Resume", filled: true }] }));
    const r = await toFrames<FillReply>(attach, { registered: async () => [0, 3], tabId: 42 });
    expect(r.answered.map(a => a.frameId)).toEqual([0]);
    expect(r.failed).toEqual([{ frameId: 3, error: "malformed reply" }]);
    expect(mergeFill(r).map(o => o.label)).toEqual(["Resume"]);
  });

  test("tabId asks that tab's frames and never looks up the active tab", async () => {
    const { asked, queried } = twoTabs((t, f) => ({ outcomes: [{ label: `tab ${t} frame ${f}`, filled: true }] }));
    const r = await toFrames<FillReply>(attach, { registered: async tabId => (tabId === 7 ? [0, 4] : [9]), tabId: 7 });
    expect(asked).toEqual([[7, 0], [7, 4]]);
    expect(queried.n).toBe(0);
    expect(mergeFill(r).map(o => o.label)).toEqual(["tab 7 frame 0", "tab 7 frame 4"]);
  });

  // PR #587 review: a fill lease must be written (restart-visible) before any frame is handed the Fill, so beforeAsk is
  // awaited, and one that fails sends nothing.
  test("beforeAsk is awaited before any frame is asked, and a failing one asks no frame", async () => {
    const { asked } = twoTabs(() => ({ outcomes: [] }));
    let armed = false;
    const seenArmed: boolean[] = [];
    const sendOrder = (g.chrome as { tabs: { sendMessage: (...a: unknown[]) => Promise<unknown> } }).tabs;
    const inner = sendOrder.sendMessage;
    sendOrder.sendMessage = async (...a: unknown[]) => { if ((a[1] as { type?: string }).type === attach.type) seenArmed.push(armed); return inner(...a); };
    await toFrames<FillReply>(attach, {
      registered: async () => [0, 4], tabId: 7,
      beforeAsk: async () => { await new Promise(r => setTimeout(r, 20)); armed = true; },
    });
    expect(seenArmed.length).toBeGreaterThan(0);
    expect(seenArmed.every(Boolean)).toBe(true);
    asked.length = 0;
    await expect(toFrames<FillReply>(attach, {
      registered: async () => [0, 4], tabId: 7, frameId: 0,
      beforeAsk: async () => { throw new Error("lease not saved"); },
    })).rejects.toThrow("lease not saved");
    expect(asked).toEqual([]);
  });

  test("without tabId the active tab is asked, as before", async () => {
    const { asked, queried } = twoTabs(() => ({ outcomes: [] }));
    await toFrames<FillReply>(attach, { registered: async () => [0] });
    expect(asked).toEqual([[42, 0]]);
    expect(queried.n).toBe(1);
  });

  test("a tabId whose tab has gone (no listener anywhere) is an error, not an empty success", async () => {
    twoTabs(() => { throw new Error("Could not establish connection. Receiving end does not exist."); });
    await expect(toFrames<FillReply>(attach, { registered: async () => [0], tabId: 7 })).rejects.toThrow("Vani could not start on this page");
  });

  test("a frame that throws is reported as failed, with its error", async () => {
    twoTabs(() => ({ error: "boom" }));
    const r = await toFrames<FillReply>(attach, { registered: async () => [0], tabId: 7 });
    expect(r.failed).toEqual([{ frameId: 0, error: "boom" }]);
    expect(mergeFill(r)).toEqual([]);
  });

  test("Chrome 102+ channel close and unknown transport rejections fail closed without re-injecting content.js or resending", async () => {
    const failClosedErrors = [
      "A listener indicated an asynchronous response by returning true, but the message channel closed before a response was received",
      "The message port closed before a response was received.",
      "Invalid call to tabs.sendMessage(). The tab was closed.",
      "Unable to deliver message to frame",
      "A localized or unknown WebKit transport rejection",
    ];
    for (const msg of failClosedErrors) {
      const direct = await fanOut<FillReply>(
        [0, 5],
        async () => { throw new Error(msg); },
        (r): r is FillReply => ACCEPT.fill(r),
        100,
      );
      expect(direct.asked).toBe(2);
      expect(direct.failed).toEqual([{ frameId: 0, error: msg }, { frameId: 5, error: msg }]);
      expect(direct.gone).toEqual([]);
      expect(direct.timedOut).toEqual([]);
      expect(direct.transportFailed).toEqual([0, 5]);
    }

    // toFrames must not re-inject content.js or resend side-effecting ops on mid-flight channel close or unknown errors.
    for (const errMsg of [
      "A listener indicated an asynchronous response by returning true, but the message channel closed before a response was received",
      "Unexpected browser transport rejection",
    ]) {
      let injected = 0;
      const sent: Array<number | undefined> = [];
      g.chrome = {
        tabs: {
          query: async () => [{ id: 42 }],
          sendMessage: async (_tabId: number, _msg: unknown, o?: { frameId?: number }) => {
            sent.push(o?.frameId);
            throw new Error(errMsg);
          },
        },
        scripting: {
          executeScript: async (d: { files?: string[]; func?: () => unknown }) => {
            if (d.files) { injected++; return [{ frameId: 0 }]; }
            return [{ frameId: 0, result: true }];
          },
        },
      };
      const r = await toFrames<FillReply>({ type: "fill" }, reg([0]));
      expect(injected).toBe(0);
      expect(sent).toEqual([0]);
      expect(r.asked).toBe(1);
      expect(r.gone).toEqual([]);
      expect(r.transportFailed).toEqual([0]);
      expect(r.failed).toEqual([{ frameId: 0, error: errMsg }]);
    }

    // Explicit missing-listener errors still classify as gone and trigger content.js injection.
    let injected = 0;
    let frameScript = false;
    g.chrome = {
      tabs: {
        query: async () => [{ id: 42 }],
        sendMessage: async (_tabId: number, _msg: unknown, o?: { frameId?: number }) => {
          if (!frameScript) throw new Error("Invalid call to tabs.sendMessage(). The tab has no content script.");
          return { outcomes: [filled(`frame ${o?.frameId ?? 0}`)] };
        },
      },
      scripting: {
        executeScript: async (d: { files?: string[]; func?: () => unknown }) => {
          if (d.files) {
            injected++;
            frameScript = true;
            return [{ frameId: 0 }];
          }
          return frameScript ? [{ frameId: 0, result: true }] : [];
        },
      },
    };
    const r = await toFrames<FillReply>({ type: "fill" }, reg([0]));
    expect(injected).toBe(1);
    expect(r.asked).toBe(1);
    expect(mergeFill(r).map(o => o.label)).toEqual(["frame 0"]);
  });

  test("fanOut structurally separates bounded timeouts, content-script error replies, port/channel closes, unknown errors, and dead frames", async () => {
    const r = await fanOut<FillReply>(
      [0, 1, 2, 3, 4, 5, 6],
      async frameId => {
        if (frameId === 0) return { outcomes: [filled("Email")] };
        if (frameId === 1) return { error: "content script failed" };
        if (frameId === 2) return never();
        if (frameId === 3) throw new Error("The message port closed before a response was received.");
        if (frameId === 4) throw new Error("Could not establish connection. Receiving end does not exist.");
        if (frameId === 5) throw new Error("A listener indicated an asynchronous response by returning true, but the message channel closed before a response was received");
        throw new Error("Safari: message could not be delivered to frame");
      },
      (x): x is FillReply => ACCEPT.fill(x),
      40,
    );
    expect(r.answered.map(a => a.frameId)).toEqual([0]);
    expect(r.failed.map(f => f.frameId)).toEqual([1, 2, 3, 5, 6]);
    expect(r.failed[0]!.error).toBe("content script failed");
    expect(r.replyFailed).toEqual([1]);
    expect(r.timedOut).toEqual([2]);
    expect(r.transportFailed).toEqual([3, 5, 6]);
    expect(r.gone).toEqual([4]);
    expect(r.asked).toBe(6);
  });

  test("fanOut classifies Chrome 102+ message channel closed into failed/transportFailed and separates replyFailed from timedOut", async () => {
    const ch102 = "A listener indicated an asynchronous response by returning true, but the message channel closed before a response was received";
    const r = await fanOut<FillReply>(
      [0, 1, 2, 3, 4],
      async frameId => {
        if (frameId === 0) throw new Error(ch102);
        if (frameId === 1) return { error: "a fill is already running" };
        if (frameId === 2) return { malformed: true };
        if (frameId === 3) return never();
        throw new Error("Could not establish connection. Receiving end does not exist.");
      },
      (x): x is FillReply => ACCEPT.fill(x),
      40,
    );
    expect(r.asked).toBe(4);
    expect(r.answered).toEqual([]);
    expect(r.failed.map(f => f.frameId)).toEqual([0, 1, 2, 3]);
    expect(r.transportFailed).toEqual([0]);
    expect(r.busy).toEqual([1]);
    expect(r.replyFailed).toEqual([2]);
    expect(r.timedOut).toEqual([3]);
    expect(r.gone).toEqual([4]);
  });

  test("toFrames with idempotent: false does not re-inject or resend on Chrome 102+ channel closed or probed frame disconnect", async () => {
    const ch102 = "A listener indicated an asynchronous response by returning true, but the message channel closed before a response was received";
    const calls1 = fakeChrome([
      { id: 0, script: true, reply: async () => { throw new Error(ch102); } },
    ]);
    const r1 = await toFrames<CaptureReply>({ type: "capture" }, { ...reg([0]), idempotent: false });
    expect(calls1.injected).toBe(0);
    expect(calls1.sent).toEqual([0]);
    expect(r1.asked).toBe(1);
    expect(r1.transportFailed).toEqual([0]);
    expect(r1.gone).toEqual([]);

    // Even an unrecognized disconnect from a probed live frame fails closed without re-injecting or resending.
    const calls2 = fakeChrome([
      { id: 0, script: true, reply: async () => { throw new Error("Unrecognized browser disconnect"); } },
    ]);
    const r2 = await toFrames<CaptureReply>({ type: "capture" }, { ...none, idempotent: false });
    expect(calls2.injected).toBe(0);
    expect(calls2.sent).toEqual([0]);
    expect(r2.asked).toBe(1);
    expect(r2.transportFailed).toEqual([0]);
    expect(r2.gone).toEqual([]);

    // If a probed live frame explicitly loses its listener before sendMessage, no frame answered, so idempotent: false fails loud instead of resending.
    const calls2b = fakeChrome([
      { id: 0, script: true, reply: async () => { throw new Error("Could not establish connection. Receiving end does not exist."); } },
    ]);
    await expect(toFrames<CaptureReply>({ type: "capture" }, { ...none, idempotent: false })).rejects.toThrow(/not resent/);
    expect(calls2b.injected).toBe(0);
    expect(calls2b.sent).toEqual([0]);

    // A fresh page with no live frames still injects content.js once and sends.
    const calls3 = fakeChrome([
      { id: 0, script: false, reply: async () => ({ added: 1, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, unchanged: 0 }) },
    ]);
    const r3 = await toFrames<CaptureReply>({ type: "capture" }, { ...none, idempotent: false });
    expect(calls3.injected).toBe(1);
    expect(r3.asked).toBe(1);
  });

  test("pinned-origin toFrames treats Chrome 102+ message channel closed as transportFailed instead of throwing page-closed", async () => {
    const ch102 = "A listener indicated an asynchronous response by returning true, but the message channel closed before a response was received";
    twoTabs(() => { throw new Error(ch102); });
    const r = await toFrames<FillReply>(attach, { registered: async () => [5], tabId: 7, origin: "https://a.example" });
    expect(r.asked).toBe(1);
    expect(r.transportFailed).toEqual([5]);
    expect(r.gone).toEqual([]);
    expect(r.failed).toEqual([{ frameId: 5, error: ch102 }]);
  });

  test("every ToContent type has an ACCEPT check, and the shape tables list the same types", () => {
    expect(Object.keys(ACCEPT).sort()).toEqual(Object.keys(TO_CONTENT).sort());
    expect([...new Set(Object.keys(SENDER_POLICY).map(k => k.split(".")[0]))].sort()).toEqual(Object.keys(TO_BACKGROUND).sort());
  });
});

describe("frame registry", () => {
  test("frames of a tab register, are listed newest last, and are forgotten with the tab", async () => {
    const r = createFrameRegistry();
    await r.add(7, 5);
    await r.add(7, 0);
    await r.add(7, 5);
    await r.add(8, 3);
    expect(await r.list(7)).toEqual([0, 5]);
    expect(await r.list(8)).toEqual([3]);
    await r.forget(7);
    expect(await r.list(7)).toEqual([]);
    expect(await r.list(8)).toEqual([3]);
  });

  test("the top frame registering (the popup injecting into a loaded page) keeps the tab's iframes", async () => {
    const r = createFrameRegistry();
    await r.add(7, 5);
    await r.add(7, 0);
    expect(await r.list(7)).toEqual([5, 0]);
  });

  test("frames of one page registering at once are all kept", async () => {
    let stored: Awaited<ReturnType<FrameStore["load"]>> = {};
    const slow: FrameStore = { load: async () => { await later(2, 0); return structuredClone(stored); }, save: async v => { await later(1, 0); stored = structuredClone(v); } };
    const r = createFrameRegistry({ store: slow });
    await Promise.all([1, 2, 3, 4, 5, 6].map(f => r.add(9, f)));
    expect((await r.list(9)).sort()).toEqual([1, 2, 3, 4, 5, 6]);
  });

  test("bounded: the newest frames per tab and the most recent tabs are kept", async () => {
    let t = 0;
    const r = createFrameRegistry({ now: () => ++t });
    for (let f = 1; f <= MAX_FRAMES_PER_TAB + 5; f++) await r.add(1, f);
    expect(await r.list(1)).toEqual(Array.from({ length: MAX_FRAMES_PER_TAB }, (_, i) => i + 6));
    for (let tab = 100; tab < 100 + MAX_TABS; tab++) await r.add(tab, 1);
    expect(await r.list(1)).toEqual([]);
    expect(await r.list(100 + MAX_TABS - 1)).toEqual([1]);
  });

  test("a frame's page is the URL it was given, and a script URL or an over-long one is not kept", async () => {
    const r = createFrameRegistry();
    const job = "https://boards.greenhouse.io/acme/jobs/2";
    await r.add(7, 4, "https://boards.greenhouse.io", job);
    await r.add(7, 0, "https://careers.acme.com", "https://careers.acme.com/roles/1");
    expect(await r.pages(7)).toEqual([job, "https://careers.acme.com/roles/1"]);
    await r.add(7, 4, "https://evil.example", "javascript:alert(1)");
    expect(await r.pages(7)).toEqual(["https://careers.acme.com/roles/1"]);
    await r.add(7, 5, "https://evil.example", `https://evil.example/${"a".repeat(2100)}`);
    expect(await r.pages(7)).toEqual(["https://careers.acme.com/roles/1"]);
    await r.forget(7);
    expect(await r.pages(7)).toEqual([]);
  });

  test("a stored page that is not http is dropped on read", async () => {
    const stored = { 4: { frames: [1], at: 1, urls: { 1: "javascript:alert(1)", 2: "https://boards.greenhouse.io/acme/jobs/2" } } };
    const r = createFrameRegistry({ store: { load: async () => stored, save: async () => undefined } });
    expect(await r.pages(4)).toEqual([]);
  });

  test("bad ids are ignored, never stored", async () => {
    const r = createFrameRegistry();
    for (const [tab, f] of [[-1, 1], [1.5, 1], [Number.NaN, 1], [3, -2], [3, 0.5], [3, Number.POSITIVE_INFINITY]] as Array<[number, number]>) await r.add(tab, f);
    expect(await r.list(3)).toEqual([]);
    expect(await r.list(-1)).toEqual([]);
  });

  test("storage that fails keeps the worker's own copy; malformed stored rows are dropped", async () => {
    let fail = false;
    let stored: unknown = { 4: { frames: [1, "x", -3, 2], at: 1 }, 5: "junk", 6: { frames: "no", at: 1 } };
    const store = { load: async () => { if (fail) throw new Error("gone"); return stored as Awaited<ReturnType<FrameStore["load"]>>; }, save: async (v: unknown) => { if (fail) throw new Error("gone"); stored = v; } };
    const r = createFrameRegistry({ store });
    expect(await r.list(4)).toEqual([1, 2]);
    expect(await r.list(5)).toEqual([]);
    await r.add(4, 9);
    fail = true;
    expect(await r.list(4)).toEqual([1, 2, 9]);
    await r.add(4, 10);
    expect(await r.list(4)).toEqual([1, 2, 9, 10]);
  });

  test("a failing save followed by a succeeding load never resurrects forgotten tabs", async () => {
    let persisted: Awaited<ReturnType<FrameStore["load"]>> = {};
    let failSave = false;
    const store: FrameStore = {
      load: async () => structuredClone(persisted),
      save: async v => {
        if (failSave) throw new Error("quota");
        persisted = structuredClone(v);
      },
    };
    const r = createFrameRegistry({ store });
    await r.add(7, 0, "https://careers.acme.com", "https://careers.acme.com/jobs/42");
    expect(persisted["7"]?.frames).toEqual([0]);

    // Forget while save fails: persisted still has tab 7, but memory cache removed it.
    failSave = true;
    await r.forget(7);
    expect(await r.list(7)).toEqual([]);
    expect(await r.pages(7)).toEqual([]);

    // Once save recovers, persisted catches up and tab 7 stays gone.
    failSave = false;
    await r.add(8, 2, "https://careers.acme.com", "https://careers.acme.com/jobs/99");
    expect(persisted["7"]).toBeUndefined();
    expect(await r.list(7)).toEqual([]);
    expect(await r.list(8)).toEqual([2]);
  });

  test("hasForm flags persist across reloads, sanitize invalid entries, clear on frame navigation or false update, and clear on forget", async () => {
    let persisted: Awaited<ReturnType<FrameStore["load"]>> = {};
    const store: FrameStore = {
      load: async () => structuredClone(persisted),
      save: async v => { persisted = structuredClone(v); },
    };
    const r = createFrameRegistry({ store });
    await r.add(7, 0, "https://careers.acme.com", "https://careers.acme.com/jobs/42");
    await r.add(7, 1, "https://boards.greenhouse.io", "https://boards.greenhouse.io/embed/job_app");
    expect(await r.formFrames(7)).toEqual([]);

    // Recording form state marks only registered frames and ignores unknown frame ids.
    await r.setHasForm(7, { 0: false, 1: true, 99: true });
    expect(await r.formFrames(7)).toEqual([1]);

    // A fresh registry reading the same session store (MV3 service worker restart) keeps formFrames
    // and drops malformed or orphaned entries on read.
    persisted["7"] = {
      ...persisted["7"]!,
      hasForm: { ...persisted["7"]!.hasForm, "2": true, "0": "yes" as unknown as boolean },
    };
    const restarted = createFrameRegistry({ store });
    expect(await restarted.formFrames(7)).toEqual([1]);

    // Re-registering frame 1 (iframe navigation) clears its stale form flag without affecting other frames.
    await restarted.setHasForm(7, { 0: true, 1: true });
    expect(await restarted.formFrames(7)).toEqual([0, 1]);
    await restarted.add(7, 1, "https://boards.greenhouse.io", "https://boards.greenhouse.io/embed/next");
    expect(await restarted.formFrames(7)).toEqual([0]);

    // Explicit false clears a recorded flag; forget clears everything for the tab.
    await restarted.setHasForm(7, { 0: false });
    expect(await restarted.formFrames(7)).toEqual([]);
    await restarted.setHasForm(7, { 1: true });
    await restarted.forget(7);
    expect(await restarted.formFrames(7)).toEqual([]);
  });

  test("setHasForm with expected generations leaves a frame whose document was replaced since", async () => {
    let persisted: Awaited<ReturnType<FrameStore["load"]>> = {};
    const store: FrameStore = {
      load: async () => structuredClone(persisted),
      save: async v => { persisted = structuredClone(v); },
    };
    const clock = 1_000; // a fixed clock: registrations in one millisecond still get distinct numbers
    const r = createFrameRegistry({ store, now: () => clock });
    await r.add(7, 0, "https://careers.acme.com", "https://careers.acme.com/jobs/42");
    await r.add(7, 1, "https://boards.greenhouse.io", "https://boards.greenhouse.io/embed/job_app");
    const before = await r.generations(7);
    expect(Object.keys(before).sort()).toEqual(["0", "1"]);
    expect(before[0]).not.toBe(before[1]);

    // Frame 1 reloads after the request went out: its evidence is dropped, frame 0's is kept.
    await r.add(7, 1, "https://boards.greenhouse.io", "https://boards.greenhouse.io/embed/next");
    await r.setHasForm(7, { 0: true, 1: true }, before);
    expect(await r.formFrames(7)).toEqual([0]);
    await r.setHasForm(7, { 1: true }, await r.generations(7));
    expect(await r.formFrames(7)).toEqual([0, 1]);

    // Generations survive a worker restart, and a frame registered after a forget never reuses an old number.
    const restarted = createFrameRegistry({ store, now: () => clock });
    expect(await restarted.generations(7)).toEqual(await r.generations(7));
    const stale = await restarted.generations(7);
    await restarted.forget(7);
    await restarted.add(7, 1, "https://boards.greenhouse.io", "https://boards.greenhouse.io/embed/again");
    await restarted.setHasForm(7, { 1: true }, stale);
    expect(await restarted.formFrames(7)).toEqual([]);

    // No expectation: the update applies as before.
    await restarted.setHasForm(7, { 1: true });
    expect(await restarted.formFrames(7)).toEqual([1]);
  });
});

describe("content script replies", () => {
  const NOTHING: CaptureReply = { added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, unchanged: 0 };
  const NO_FIELDS: ScanReply = { fields: 0, matched: 0, host: "embed.example", disabled: false };
  const subframe = (over: Partial<Parameters<typeof contentListener>[0]> = {}) => contentListener({
    scan: async () => NO_FIELDS, fill: async () => EMPTY_FILL, capture: async () => NOTHING, appliedShow: null, ...over,
  });

  async function ask(listener: ReturnType<typeof contentListener>, msg: unknown) {
    const replies: unknown[] = [];
    const async = listener(msg, {}, r => replies.push(r));
    await later(5, undefined);
    return { async, replies };
  }

  test("a sub-frame with nothing to fill, save or scan still answers, so its message port is closed", async () => {
    const l = subframe();
    expect(await ask(l, { type: "fill" })).toEqual({ async: true, replies: [EMPTY_FILL] });
    expect(await ask(l, { type: "capture" })).toEqual({ async: true, replies: [NOTHING] });
    expect(await ask(l, { type: "scan" })).toEqual({ async: true, replies: [NO_FIELDS] });
  });

  test("a failing handler answers with the error, once", async () => {
    const l = subframe({ fill: async () => { throw new Error("bank unreadable"); } });
    expect(await ask(l, { type: "fill" })).toEqual({ async: true, replies: [{ error: "bank unreadable" }] });
    const sync = subframe({ capture: () => { throw new Error("boom"); } });
    expect(await ask(sync, { type: "capture" })).toEqual({ async: true, replies: [{ error: "boom" }] });
  });

  test("fill passes its options through", async () => {
    let seen: unknown[] = [];
    const l = subframe({ fill: async (o, t) => { seen = [o, t]; return EMPTY_FILL; } });
    await ask(l, { type: "fill", overwrite: true, typeahead: false });
    expect(seen).toEqual([true, false]);
  });

  test("resumeNoted shows a checked file name and refuses a disguised one", async () => {
    const names: string[] = [];
    const l = subframe({ resumeNoted: name => names.push(name) });
    expect(await ask(l, { type: "resumeNoted", name: "Resume_Acme.pdf" })).toEqual({ async: false, replies: [{ shown: true }] });
    expect(names).toEqual(["Resume_Acme.pdf"]);
    expect(await ask(l, { type: "resumeNoted", name: "Resume_\u202Efdp.pdf" })).toEqual({ async: false, replies: [{ shown: false }] });
    expect(await ask(l, { type: "resumeNoted", name: "../Resume_Acme.pdf" })).toEqual({ async: false, replies: [{ shown: false }] });
    expect(names).toEqual(["Resume_Acme.pdf"]);
    expect(await ask(subframe(), { type: "resumeNoted", name: "Resume_Acme.pdf" })).toEqual({ async: false, replies: [{ shown: false }] });
  });

  test("appliedShow: a sub-frame says it cannot show the question, the top frame answers after showing it", async () => {
    expect(await ask(subframe(), { type: "appliedShow" })).toEqual({ async: false, replies: [{ shown: false }] });
    let shown = 0;
    const top = subframe({ appliedShow: async () => { shown++; } });
    expect(await ask(top, { type: "appliedShow" })).toEqual({ async: true, replies: [{ shown: true }] });
    expect(shown).toBe(1);
    const broken = subframe({ appliedShow: async () => { throw new Error("x"); } });
    expect(await ask(broken, { type: "appliedShow" })).toEqual({ async: true, replies: [{ shown: false }] });
  });

  test("attachResume passes resume details through to the sub-frame handler", async () => {
    let received: unknown[] = [];
    const l = subframe({
      attachResume: async (name, pdf, pickedAt) => {
        received = [name, pdf, pickedAt];
        return { outcomes: [{ label: "Resume", filled: true }] };
      },
    });
    const reply = await ask(l, { type: "attachResume", name: "test.pdf", pdf: "JVBERi0=", pickedAt: "2026-10-19" });
    expect(received).toEqual(["test.pdf", "JVBERi0=", "2026-10-19"]);
    expect(reply.replies).toEqual([{ outcomes: [{ label: "Resume", filled: true }] }]);
  });

  test("attachResume refuses a bad name, a non-PDF or an over-cap file with an error, and never calls the handler", async () => {
    let ran = 0;
    const l = subframe({ attachResume: async () => { ran++; return { outcomes: [] }; } });
    const pdf = (n: number, sig = "%PDF-") => { const b = new Uint8Array(n).fill(0x20); b.set(new TextEncoder().encode(sig).subarray(0, n)); return toBase64(b); };
    const good = { type: "attachResume", name: "Resume_Synthetic.pdf", pdf: pdf(32), pickedAt: "" };
    for (const bad of [
      { name: "" }, { name: "a/b.pdf" }, { name: "..\\x.pdf" }, { name: "x.txt" }, { pdf: pdf(32, "<html") }, { pdf: "!!!" }, { pdf: pdf(MAX_RESUME_BYTES + 1) },
    ]) {
      const r = await ask(l, { ...good, ...bad });
      expect(r.async).toBe(false);
      expect(r.replies.length).toBe(1);
      expect((r.replies[0] as { error?: string }).error).toBeTruthy();
    }
    expect(ran).toBe(0);
    expect(await ask(l, { ...good, pdf: pdf(MAX_RESUME_BYTES) })).toEqual({ async: true, replies: [{ outcomes: [] }] });
    expect(ran).toBe(1);
  });

  test("draftField starts in the frame that has the handler, and a bad label never reaches it", async () => {
    let seen: unknown[] = [];
    const l = subframe({ draftField: (label, ordinal) => { seen = [label, ordinal]; return { ok: true }; } });
    expect(await ask(l, { type: "draftField", label: "Why us?" })).toEqual({ async: true, replies: [{ ok: true }] });
    expect(seen).toEqual(["Why us?", undefined]);
    expect(await ask(l, { type: "draftField", label: "Why us?", ordinal: 2 })).toEqual({ async: true, replies: [{ ok: true }] });
    expect(seen).toEqual(["Why us?", 2]);
    for (const label of [undefined, "", "x".repeat(1001)]) {
      const r = await ask(l, { type: "draftField", label });
      expect(r).toEqual({ async: false, replies: [{ error: "malformed draftField message" }] });
    }
    for (const ordinal of [1.5, -1, 10001]) {
      const r = await ask(l, { type: "draftField", label: "Why us?", ordinal });
      expect(r).toEqual({ async: false, replies: [{ error: "malformed draftField message" }] });
    }
    expect(seen).toEqual(["Why us?", 2]);
    const bare = subframe();
    expect(await ask(bare, { type: "draftField", label: "Why us?" })).toEqual({ async: true, replies: [{ ok: false, error: "This frame cannot draft." }] });
  });

  test("insertTailored returns the handler's result, including a refusal", async () => {
    const l = subframe({ insertTailored: (_label, _text, ordinal, overwrite) => ({ ok: false, error: "no", reason: ordinal === 3 && overwrite ? "has_value" : undefined }) });
    expect(await ask(l, { type: "insertTailored", label: "Why us?", text: "hello", ordinal: 3, overwrite: true })).toEqual({
      async: true, replies: [{ ok: false, error: "no", reason: "has_value" }],
    });
    const bare = subframe();
    expect(await ask(bare, { type: "insertTailored", label: "Why us?", text: "hello" })).toEqual({
      async: true, replies: [{ ok: false, error: "This frame cannot insert." }],
    });
    expect(await ask(l, { type: "insertTailored", label: "Why us?", text: "hello", ordinal: 1.5 })).toEqual({
      async: false, replies: [{ error: "malformed insertTailored message" }],
    });
  });

  test("checkConfirm returns the handler result and defaults to false on error or missing handler", async () => {
    const withHandler = subframe({ checkConfirm: async () => ({ confirmed: true }) });
    expect(await ask(withHandler, { type: "checkConfirm" })).toEqual({ async: true, replies: [{ confirmed: true }] });
    const failing = subframe({ checkConfirm: () => { throw new Error("boom"); } });
    expect(await ask(failing, { type: "checkConfirm" })).toEqual({ async: true, replies: [{ confirmed: false }] });
    const missing = subframe();
    expect(await ask(missing, { type: "checkConfirm" })).toEqual({ async: true, replies: [{ confirmed: false }] });
  });

  test("a message that is not one of ours is answered with an error and runs nothing", async () => {
    let ran = 0;
    const l = subframe({ fill: async () => { ran++; return EMPTY_FILL; }, scan: async () => { ran++; return NO_FIELDS; } });
    for (const m of [null, undefined, "fill", 7, [], {}, { type: 5 }, { type: "delete-everything" }, { type: "__proto__" }]) {
      expect(await ask(l, m)).toEqual({ async: false, replies: [{ error: "unknown message type" }] });
    }
    expect(ran).toBe(0);
  });

  test("contentListener sends periodic fillHeartbeat with fillId while fill runs and stops on settle", async () => {
    const heartbeats: Array<string | undefined> = [];
    const settled: Array<string | undefined> = [];
    let release!: (r: FillReply) => void;
    const l = subframe({
      fill: () => new Promise<FillReply>(r => { release = r; }),
      fillHeartbeat: id => { heartbeats.push(id); },
      fillHeartbeatMs: 15,
      fillSettled: id => { settled.push(id); },
    });
    const replies: unknown[] = [];
    let done!: () => void;
    const answered = new Promise<void>(r => { done = r; });
    const isAsync = l({ type: "fill", fillId: "attempt-42" }, {} as chrome.runtime.MessageSender, r => { replies.push(r); done(); });
    expect(isAsync).toBe(true);
    await new Promise(r => setTimeout(r, 55));
    expect(heartbeats.length).toBeGreaterThanOrEqual(2);
    expect(heartbeats.every(id => id === "attempt-42")).toBe(true);
    release(EMPTY_FILL);
    await answered;
    expect(replies).toEqual([EMPTY_FILL]);
    expect(settled).toEqual(["attempt-42"]);
    const countAfterSettle = heartbeats.length;
    await new Promise(r => setTimeout(r, 40));
    expect(heartbeats.length).toBe(countAfterSettle);
  });

  test("contentListener stops fillHeartbeat timer when fill throws", async () => {
    const heartbeats: Array<string | undefined> = [];
    const settled: Array<string | undefined> = [];
    let fail!: (e: Error) => void;
    const l = subframe({
      fill: () => new Promise<FillReply>((_res, rej) => { fail = rej; }),
      fillHeartbeat: id => { heartbeats.push(id); },
      fillHeartbeatMs: 15,
      fillSettled: id => { settled.push(id); },
    });
    const replies: unknown[] = [];
    let done!: () => void;
    const answered = new Promise<void>(r => { done = r; });
    const isAsync = l({ type: "fill", fillId: "attempt-err" }, {} as chrome.runtime.MessageSender, r => { replies.push(r); done(); });
    expect(isAsync).toBe(true);
    await new Promise(r => setTimeout(r, 35));
    expect(heartbeats.length).toBeGreaterThanOrEqual(1);
    fail(new Error("boom"));
    await answered;
    expect(replies).toEqual([{ error: "boom" }]);
    expect(settled).toEqual(["attempt-err"]);
    const countAfterErr = heartbeats.length;
    await new Promise(r => setTimeout(r, 40));
    expect(heartbeats.length).toBe(countAfterErr);
  });

  test("fillProbe reports active only while fillClaimHeld matches supplied fillId, without invoking stillFilling", async () => {
    let stillFillingCalls = 0;
    let release!: (r: FillReply) => void;
    const l = subframe({
      fill: () => new Promise<FillReply>(r => { release = r; }),
      stillFilling: () => { stillFillingCalls++; return true; },
    });
    // Idle frame: active is false regardless of fillId, and stillFilling is never called.
    expect(await ask(l, { type: "fillProbe" })).toEqual({ async: false, replies: [{ active: false }] });
    expect(await ask(l, { type: "fillProbe", fillId: "attempt-1" })).toEqual({ async: false, replies: [{ active: false }] });
    expect(stillFillingCalls).toBe(0);

    // Start a fill with fillId "attempt-1".
    const fillReplies: unknown[] = [];
    let done!: () => void;
    const answered = new Promise<void>(r => { done = r; });
    expect(l({ type: "fill", fillId: "attempt-1" }, {} as chrome.runtime.MessageSender, r => { fillReplies.push(r); done(); })).toBe(true);

    // Matching fillId or omitted fillId reports active: true; mismatched fillId reports active: false.
    expect(await ask(l, { type: "fillProbe", fillId: "attempt-1" })).toEqual({ async: false, replies: [{ active: true }] });
    expect(await ask(l, { type: "fillProbe" })).toEqual({ async: false, replies: [{ active: true }] });
    expect(await ask(l, { type: "fillProbe", fillId: "older-attempt" })).toEqual({ async: false, replies: [{ active: false }] });
    expect(stillFillingCalls).toBe(0);

    // Malformed fillId is refused.
    expect(await ask(l, { type: "fillProbe", fillId: "bad id!" })).toEqual({ async: false, replies: [{ error: "malformed fillProbe message" }] });

    // ACCEPT.fillProbe requires a boolean active field (older scripts returning { error } fail closed).
    expect(ACCEPT.fillProbe({ active: true })).toBe(true);
    expect(ACCEPT.fillProbe({ active: false })).toBe(true);
    expect(ACCEPT.fillProbe({ error: "unknown message type" })).toBe(false);
    expect(ACCEPT.fillProbe({ shown: true })).toBe(false);
    expect(ACCEPT.fillProbe({})).toBe(false);

    // Once fill finishes, fillClaimHeld and activeFillId are cleared.
    release(EMPTY_FILL);
    await answered;
    expect(fillReplies).toEqual([EMPTY_FILL]);
    expect(await ask(l, { type: "fillProbe", fillId: "attempt-1" })).toEqual({ async: false, replies: [{ active: false }] });
    expect(await ask(l, { type: "fillProbe" })).toEqual({ async: false, replies: [{ active: false }] });
    expect(stillFillingCalls).toBe(0);
  });
});

describe("aggregateTabAudit and auditTab", () => {
  const readyReply = (overrides: Partial<ScanReply> = {}): ScanReply => ({
    fields: 2,
    matched: 2,
    host: "boards.greenhouse.io",
    disabled: false,
    audit: { totalFields: 2, missedCount: 0, missed: [], fileMissing: false, isReadyToSubmit: true },
    ...overrides,
  });

  test("fails closed when any frame appears in r.failed even if answered frames have 0 missed fields", () => {
    const res = aggregateTabAudit({
      asked: 2,
      answered: [{ frameId: 0, reply: readyReply() }],
      failed: [{ frameId: 4, error: "frame 4: no answer in 3 s" }],
      gone: [],
      transportFailed: [],
      replyFailed: [],
      busy: [],
      timedOut: [4],
    });
    expect(res.ready).toBe(false);
    expect(res.audit.isReadyToSubmit).toBe(false);
    expect(res.audit.failedFrames).toBe(1);
    expect(res.blockedFrames).toEqual([4]);
    expect(res.reason).toContain("did not answer");
  });

  test("fails closed when any frame reports visible errorBanners or missed fields", () => {
    const res = aggregateTabAudit({
      asked: 2,
      answered: [
        { frameId: 0, reply: readyReply({ fields: 0, matched: 0, audit: { totalFields: 0, missedCount: 0, missed: [], fileMissing: false, isReadyToSubmit: true } }) },
        { frameId: 3, reply: readyReply({ audit: { totalFields: 3, missedCount: 0, missed: [], fileMissing: false, errorBanners: ["Please fix your start date"], isReadyToSubmit: false } }) },
      ],
      failed: [],
      gone: [],
      transportFailed: [],
      replyFailed: [],
      busy: [],
      timedOut: [],
    });
    expect(res.ready).toBe(false);
    expect(res.audit.isReadyToSubmit).toBe(false);
    expect(res.audit.errorBanners).toEqual(["Please fix your start date"]);
    expect(res.blockedFrames).toEqual([3]);
  });

  test("prefers frames that provide portal.stepInfo over frame 0 or non-stepInfo ATS frames", () => {
    const res = aggregateTabAudit({
      asked: 2,
      answered: [
        {
          frameId: 0,
          reply: readyReply({
            portal: { id: "workday", name: "Workday ATS", badge: "Workday", icon: "🏢", isATS: true, isJobBoard: false, isMultiStep: true, tips: [] },
          }),
        },
        {
          frameId: 2,
          reply: readyReply({
            portal: {
              id: "workday",
              name: "Workday ATS",
              badge: "Workday",
              icon: "🏢",
              isATS: true,
              isJobBoard: false,
              isMultiStep: true,
              stepInfo: { currentStep: 2, totalSteps: 4, stepName: "My Experience" },
              tips: [],
            },
          }),
        },
      ],
      failed: [],
      gone: [],
      transportFailed: [],
      replyFailed: [],
      busy: [],
      timedOut: [],
    });
    expect(res.ready).toBe(true);
    expect(res.portal?.stepInfo).toEqual({ currentStep: 2, totalSteps: 4, stepName: "My Experience" });
    expect(AUDIT_TAB_TIMEOUT_MS).toBeGreaterThan(0);
    expect(AUDIT_TAB_TIMEOUT_MS).toBeLessThanOrEqual(5_000);
  });

  test("auditTab sends strictly read-only scan messages across frames and fails closed on timeout", async () => {
    const seenTypes: string[] = [];
    fakeChrome([
      {
        id: 0,
        script: true,
        reply: async msg => {
          seenTypes.push((msg as { type: string }).type);
          return readyReply();
        },
      },
      {
        id: 5,
        script: true,
        reply: async msg => {
          seenTypes.push((msg as { type: string }).type);
          return never();
        },
      },
    ]);
    const res = await auditTab(42, { timeoutMs: 30, registered: async () => [] });
    expect(seenTypes).toEqual(["scan", "scan"]);
    expect(res.ready).toBe(false);
    expect(res.failed.map(f => f.frameId)).toEqual([5]);
    expect(res.audit.failedFrames).toBe(1);
    expect(res.audit.isReadyToSubmit).toBe(false);
  });
});
