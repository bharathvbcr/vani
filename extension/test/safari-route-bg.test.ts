// Background tabs.onUpdated -> tabUrlChanged forwarding for Safari pushState/replaceState route detection.
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";

type UpdatedCb = (tabId: number, info: { status?: string; url?: string }) => void;
const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
const updatedCbs: UpdatedCb[] = [];
let tabSent: Array<{ tabId: number; msg: unknown; frameId: number | undefined }> = [];

beforeAll(async () => {
  const noop = { addListener() {} };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: noop,
      sendNativeMessage(_app: string, _m: unknown, cb: (r: unknown) => void) { cb({ ok: true }); },
      connectNative() { throw new Error("no host"); },
      getURL: (p: string) => `chrome-extension://testid/${p}`,
      lastError: undefined,
    },
    storage: {
      local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined },
      session: undefined,
    },
    tabs: {
      onUpdated: { addListener(cb: UpdatedCb) { updatedCbs.push(cb); } },
      onRemoved: noop,
      query: async () => [],
      get: async () => { throw new Error("No tab"); },
      sendMessage: async (tabId: number, msg: unknown, opts?: { frameId?: number }) => {
        tabSent.push({ tabId, msg, frameId: opts?.frameId });
        return { ok: true };
      },
    },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: noop },
  };
  await import("../src/background.ts?safari-route-bg");
});

afterAll(() => {
  g.chrome = saved.chrome;
  g.browser = saved.browser;
});

beforeEach(() => {
  tabSent = [];
});

describe("Safari route fallback in background tabs.onUpdated", () => {
  test("forwards http/https tab URL changes to frameId 0 via tabUrlChanged and ignores non-http URLs", async () => {
    for (const cb of updatedCbs) {
      cb(42, { url: "https://acme.wd5.myworkdayjobs.com/en-US/Careers/apply/step2" });
      cb(42, { url: "chrome://extensions" });
      cb(42, { status: "complete" });
    }
    await new Promise(r => setTimeout(r, 10));
    const urlMsgs = tabSent.filter(x => (x.msg as { type?: string } | undefined)?.type === "tabUrlChanged");
    expect(urlMsgs).toEqual([
      {
        tabId: 42,
        msg: { type: "tabUrlChanged", url: "https://acme.wd5.myworkdayjobs.com/en-US/Careers/apply/step2" },
        frameId: 0,
      },
    ]);
  });
});
