import { afterAll, beforeAll, describe, expect, test } from "bun:test";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
let executeImpl: (d: { target: { tabId: number; frameIds?: number[]; allFrames?: boolean }; files?: string[] }) => Promise<unknown> = async () => [];
const executeCalls: Array<{ tabId: number; frameIds?: number[]; files?: string[] }> = [];

beforeAll(async () => {
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendNativeMessage(_app: string, _m: object, cb: (r: unknown) => void) { cb(undefined); },
      connectNative() { throw new Error("no host"); },
      getURL: (p: string) => "chrome-extension://testextensionid/" + p,
      lastError: undefined,
    },
    storage: {
      local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined },
      session: undefined,
    },
    tabs: {
      onUpdated: { addListener() {} },
      onRemoved: { addListener() {} },
      query: async () => [],
      get: async () => { throw new Error("no tab"); },
      sendMessage: async () => undefined,
    },
    action: undefined,
    scripting: {
      executeScript: async (d: { target: { tabId: number; frameIds?: number[]; allFrames?: boolean }; files?: string[] }) => {
        executeCalls.push({ tabId: d.target.tabId, frameIds: d.target.frameIds, files: d.files });
        return executeImpl(d);
      },
    },
    commands: { onCommand: { addListener() {} } },
  };
  await import("../src/background.ts?upgrade");
});

afterAll(() => {
  g.chrome = saved.chrome;
  g.browser = saved.browser;
});

async function ask(msg: unknown, sender: object = {}): Promise<{ async: boolean; replies: unknown[] }> {
  const replies: unknown[] = [];
  let done: () => void = () => undefined;
  const answered = new Promise<void>(r => { done = r; });
  const async = listener!(msg, sender, r => { replies.push(r); done(); });
  await Promise.race([answered, new Promise(r => setTimeout(r, 2000))]);
  return { async, replies };
}

describe("background upgradeFrame", () => {
  test("injects content.js into the sender's frameId", async () => {
    executeCalls.length = 0;
    executeImpl = async () => [{ frameId: 7 }];
    const r = await ask({ type: "upgradeFrame" }, { tab: { id: 10 }, frameId: 7, url: "https://boards.greenhouse.io/acme/jobs/1" });
    expect(r).toEqual({ async: true, replies: [{ ok: true }] });
    expect(executeCalls).toEqual([{ tabId: 10, frameIds: [7], files: ["content.js"] }]);
  });

  test("deduplicates concurrent upgradeFrame requests for the same tabId and frameId", async () => {
    executeCalls.length = 0;
    let release!: () => void;
    executeImpl = () => new Promise(r => { release = () => r([{ frameId: 3 }]); });
    const sender = { tab: { id: 11 }, frameId: 3, url: "https://jobs.ashbyhq.com/acme/1/application" };
    const p1 = ask({ type: "upgradeFrame" }, sender);
    const p2 = ask({ type: "upgradeFrame" }, sender);
    await Promise.resolve();
    expect(executeCalls).toHaveLength(1);
    release();
    const [r1, r2] = await Promise.all([p1, p2]);
    expect(r1.replies).toEqual([{ ok: true }]);
    expect(r2.replies).toEqual([{ ok: true }]);
    expect(executeCalls).toHaveLength(1);
  });

  test("returns ok: false cleanly when executeScript fails due to cross-origin permission limits", async () => {
    executeCalls.length = 0;
    executeImpl = async () => { throw new Error("Cannot access contents of url"); };
    const r = await ask({ type: "upgradeFrame" }, { tab: { id: 12 }, frameId: 5, url: "https://boards.greenhouse.io/embed/job_app" });
    expect(r).toEqual({ async: true, replies: [{ ok: false, error: "Cannot access contents of url" }] });
  });

  test("refuses upgradeFrame from the popup or a sender without frameId", async () => {
    expect(await ask({ type: "upgradeFrame" }, {})).toEqual({
      async: false,
      replies: [{ error: "upgradeFrame is not accepted from the popup", code: "bad_request" }],
    });
    expect(await ask({ type: "upgradeFrame" }, { tab: { id: 12 } })).toEqual({
      async: true,
      replies: [{ error: "not from a frame", code: "bad_request" }],
    });
  });
});
