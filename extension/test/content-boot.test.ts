import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  BOOT_ATTEMPTS,
  SETTINGS_REV_KEY,
  type BootStorageEvents,
  type BootWindow,
  type StorageChangeListener,
  bootContent,
  coveredByParent,
} from "../src/content-boot";
import { checkSender, checkToBackground, senderContext } from "../src/messages";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
let local: Record<string, unknown> = {};
const executeCalls: Array<{ target: { tabId: number; allFrames?: boolean; frameIds?: number[] }; files?: string[] }> = [];

beforeAll(async () => {
  const on = { addListener() {} };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendNativeMessage(_app: string, _m: object, cb: (r: unknown) => void) {
        (g.chrome as { runtime: { lastError?: { message: string } } }).runtime.lastError = { message: "host not found" };
        cb(undefined);
        (g.chrome as { runtime: { lastError?: unknown } }).runtime.lastError = undefined;
      },
      connectNative() { throw new Error("no host"); },
      lastError: undefined,
    },
    storage: {
      local: {
        get: async (k: string | string[]) => Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in local).map(x => [x, local[x]])),
        set: async (items: Record<string, unknown>) => { local = { ...local, ...items }; },
        remove: async (k: string | string[]) => { for (const x of Array.isArray(k) ? k : [k]) delete local[x]; },
      },
      session: undefined,
    },
    tabs: {
      onUpdated: on,
      onRemoved: on,
      query: async () => [],
      sendMessage: async () => undefined,
    },
    action: undefined,
    scripting: {
      executeScript: async (d: { target: { tabId: number; allFrames?: boolean; frameIds?: number[] }; files?: string[] }) => {
        executeCalls.push(d);
        return [];
      },
    },
    commands: { onCommand: on },
  };
  await import("../src/background.ts?content-boot");
});

afterAll(() => {
  g.chrome = saved.chrome;
  g.browser = saved.browser;
});

beforeEach(() => {
  executeCalls.length = 0;
  local = {};
});

async function ask(msg: unknown, sender: object): Promise<{ async: boolean; replies: unknown[] }> {
  const replies: unknown[] = [];
  let done: () => void = () => undefined;
  const answered = new Promise<void>(r => { done = r; });
  const async = listener!(msg, sender, r => { replies.push(r); done(); });
  await Promise.race([answered, new Promise(r => setTimeout(r, 2000))]);
  return { async, replies };
}

describe("content-boot frame gating", () => {
  test("top frame without __vaniApply sends bootContent once", () => {
    const sent: unknown[] = [];
    const top: BootWindow = { parent: {} };
    top.parent = top;
    expect(coveredByParent(top)).toBe(false);
    expect(bootContent(top, m => { sent.push(m); return Promise.resolve({ ok: true }); })).toBe(true);
    expect(sent).toEqual([{ type: "bootContent" }]);
  });

  test("frame with __vaniApply already set does not send bootContent", () => {
    const sent: unknown[] = [];
    const top: BootWindow = { parent: {}, __vaniApply: true };
    top.parent = top;
    expect(bootContent(top, m => sent.push(m))).toBe(false);
    expect(sent).toEqual([]);
  });

  test("same-origin child frame detects coveredByParent and exits without sending bootContent", () => {
    const sent: unknown[] = [];
    const child: BootWindow = { parent: { document: {} } };
    expect(coveredByParent(child)).toBe(true);
    expect(bootContent(child, m => sent.push(m))).toBe(false);
    expect(sent).toEqual([]);
  });

  test("cross-origin child frame where parent.document throws sends bootContent", () => {
    const sent: unknown[] = [];
    const parent = {};
    Object.defineProperty(parent, "document", {
      get() { throw new Error("Blocked a frame with origin from accessing a cross-origin frame."); },
    });
    const child: BootWindow = { parent };
    expect(coveredByParent(child)).toBe(false);
    expect(bootContent(child, m => sent.push(m))).toBe(true);
    expect(sent).toEqual([{ type: "bootContent" }]);
  });
});

describe("content-boot retries a failed injection", () => {
  const top = (): BootWindow => { const w: BootWindow = { parent: {} }; w.parent = w; return w; };
  const settle = (ms: number) => new Promise(r => setTimeout(r, ms));

  test("an { error } reply is asked again, at most BOOT_ATTEMPTS times", async () => {
    const sent: unknown[] = [];
    const warn = console.warn;
    const warned: unknown[] = [];
    console.warn = (...a: unknown[]) => { warned.push(a.join(" ")); };
    try {
      expect(bootContent(top(), m => { sent.push(m); return Promise.resolve({ error: "Cannot access contents of the page" }); }, 1)).toBe(true);
      await settle(50);
    } finally {
      console.warn = warn;
    }
    expect(sent.length).toBe(BOOT_ATTEMPTS);
    expect(warned.length).toBe(1);
    expect(String(warned[0])).toContain("Cannot access contents");
  });

  test("a rejected send is retried and stops once one succeeds", async () => {
    let calls = 0;
    bootContent(top(), () => { calls++; return calls === 1 ? Promise.reject(new Error("receiving end does not exist")) : Promise.resolve({ ok: true, injected: true }); }, 1);
    await settle(50);
    expect(calls).toBe(2);
  });

  test("a disabled-host decline is final, not retried", async () => {
    let calls = 0;
    bootContent(top(), () => { calls++; return Promise.resolve({ ok: true, injected: false, disabled: true }); }, 1);
    await settle(30);
    expect(calls).toBe(1);
  });

  test("a frame that started content.js meanwhile stops retrying", async () => {
    let calls = 0;
    const w = top();
    bootContent(w, () => { calls++; w.__vaniApply = true; return Promise.resolve(undefined); }, 1);
    await settle(30);
    expect(calls).toBe(1);
  });

  test("a send that throws synchronously ends quietly", () => {
    expect(bootContent(top(), () => { throw new Error("Extension context invalidated."); }, 1)).toBe(true);
  });
});

describe("content-boot standby listener for disabled hosts", () => {
  const top = (): BootWindow => { const w: BootWindow = { parent: {} }; w.parent = w; return w; };
  const settle = (ms = 10) => new Promise(r => setTimeout(r, ms));

  function mockStorageEvents() {
    const listeners = new Set<StorageChangeListener>();
    const storage: BootStorageEvents = {
      addListener(cb) { listeners.add(cb); },
      removeListener(cb) { listeners.delete(cb); },
    };
    const emit = (changes: Record<string, unknown>, areaName: string) => {
      for (const fn of [...listeners]) fn(changes, areaName);
    };
    return { storage, listeners, emit };
  }

  test("disabled frame enters standby, ignores unrelated changes, wakes on vaniSettingsRev, and removes listener after injection", async () => {
    const { storage, listeners, emit } = mockStorageEvents();
    let calls = 0;
    let enabled = false;
    const w = top();
    bootContent(w, () => {
      calls++;
      return Promise.resolve(enabled ? { ok: true, injected: true } : { ok: true, injected: false, disabled: true });
    }, 1, storage);
    await settle();
    expect(calls).toBe(1);
    expect(listeners.size).toBe(1);

    // Unrelated local key and non-local areas are ignored.
    emit({ vaniContactsCopied: { oldValue: false, newValue: true } }, "local");
    emit({ [SETTINGS_REV_KEY]: { oldValue: 1, newValue: 2 } }, "sync");
    emit({ [SETTINGS_REV_KEY]: { oldValue: 1, newValue: 2 } }, "session");
    await settle();
    expect(calls).toBe(1);
    expect(listeners.size).toBe(1);

    // A vaniSettingsRev bump while still disabled re-checks and stays in standby.
    emit({ [SETTINGS_REV_KEY]: { oldValue: 0, newValue: 1 } }, "local");
    await settle();
    expect(calls).toBe(2);
    expect(listeners.size).toBe(1);

    // Re-enabling the host wakes the frame, injects content.js, and removes the listener.
    enabled = true;
    emit({ [SETTINGS_REV_KEY]: { oldValue: 1, newValue: 2 } }, "local");
    await settle();
    expect(calls).toBe(3);
    expect(listeners.size).toBe(0);

    // Subsequent revisions do not re-invoke bootContent.
    emit({ [SETTINGS_REV_KEY]: { oldValue: 2, newValue: 3 } }, "local");
    await settle();
    expect(calls).toBe(3);
  });

  test("standby listener detaches without calling bootContent if __vaniApply was set externally", async () => {
    const { storage, listeners, emit } = mockStorageEvents();
    let calls = 0;
    const w = top();
    bootContent(w, () => {
      calls++;
      return Promise.resolve({ ok: true, injected: false, disabled: true });
    }, 1, storage);
    await settle();
    expect(calls).toBe(1);
    expect(listeners.size).toBe(1);

    w.__vaniApply = true;
    emit({ [SETTINGS_REV_KEY]: { oldValue: 0, newValue: 1 } }, "local");
    await settle();
    expect(calls).toBe(1);
    expect(listeners.size).toBe(0);
  });

  test("background setSettings increments numeric vaniSettingsRev only when disabledHosts updates", async () => {
    const selfIdOnly = await ask({ type: "setSettings", settings: { captureSelfId: true } }, {});
    expect(selfIdOnly.replies).toEqual([{ ok: true }]);
    expect(local[SETTINGS_REV_KEY]).toBeUndefined();

    const disableRes = await ask(
      { type: "setSettings", settings: { disabledHosts: ["boards.greenhouse.io"] } },
      {},
    );
    expect(disableRes.replies).toEqual([{ ok: true }]);
    expect(local[SETTINGS_REV_KEY]).toBe(1);

    const reenableRes = await ask(
      { type: "setSettings", settings: { disabledHosts: [] } },
      {},
    );
    expect(reenableRes.replies).toEqual([{ ok: true }]);
    expect(local[SETTINGS_REV_KEY]).toBe(2);
  });
});

describe("bootContent sender validation", () => {
  const own = "chrome-extension://clhaobdmkmapebgnmpcfmakbfakmgfip/";

  test("accepts valid topFrame and subframe senders", () => {
    expect(checkToBackground({ type: "bootContent" })).toEqual({ msg: { type: "bootContent" } });
    const top = senderContext({ tab: { id: 12 }, frameId: 0, url: "https://boards.greenhouse.io/acme/jobs/1" }, own);
    const sub = senderContext({ tab: { id: 12, url: "https://careers.acme.com/apply" }, frameId: 7, url: "https://job-boards.greenhouse.io/embed/job_app" }, own);
    expect(checkSender({ type: "bootContent" }, top)).toBeNull();
    expect(checkSender({ type: "bootContent" }, sub)).toBeNull();
  });

  test("refuses non-page senders and page senders with missing or invalid tabId/frameId", () => {
    expect(checkSender({ type: "bootContent" }, senderContext({}, own))).toEqual({
      error: "bootContent is not accepted from the popup",
      code: "bad_request",
    });
    expect(checkSender({ type: "bootContent" }, senderContext({ tab: { id: 4 }, url: own + "popup.html" }, own))).toEqual({
      error: "bootContent is not accepted from an extension page in a tab",
      code: "bad_request",
    });
    expect(checkSender({ type: "bootContent" }, senderContext({ url: "https://evil.example/" }, own))).toEqual({
      error: "bootContent is not accepted from an unrecognised sender",
      code: "bad_request",
    });
    for (const badSender of [
      { tab: {}, frameId: 0, url: "https://boards.greenhouse.io/acme" },
      { tab: { id: -1 }, frameId: 0, url: "https://boards.greenhouse.io/acme" },
      { tab: { id: 12 }, url: "https://boards.greenhouse.io/acme" },
      { tab: { id: 12 }, frameId: -1, url: "https://boards.greenhouse.io/acme" },
      { tab: { id: 12 }, frameId: 1.5, url: "https://boards.greenhouse.io/acme" },
    ]) {
      expect(checkSender({ type: "bootContent" }, senderContext(badSender, own))).toEqual({
        error: "bootContent requires a valid tab and frame",
        code: "bad_request",
      });
    }
    const top = senderContext({ tab: { id: 12 }, frameId: 0, url: "https://boards.greenhouse.io/acme" }, own);
    expect(checkSender({ type: "bootContent", tabId: 99 } as unknown as { type: "bootContent" }, top)).toEqual({
      error: "bootContent from a page carries no tabId",
      code: "bad_request",
    });
    expect(checkSender({ type: "bootContent", url: "https://evil.example/" } as unknown as { type: "bootContent" }, top)).toEqual({
      error: "bootContent from a page carries no url",
      code: "bad_request",
    });
  });
});

describe("background bootContent handler", () => {
  test("injects content.js into exact tabId and frameId for top frame and cross-origin ATS iframe", async () => {
    const topRes = await ask(
      { type: "bootContent" },
      { tab: { id: 14, url: "https://jobs.lever.co/acme/123" }, frameId: 0, url: "https://jobs.lever.co/acme/123" },
    );
    expect(topRes.replies).toEqual([{ ok: true, injected: true }]);
    expect(executeCalls).toEqual([{ target: { tabId: 14, frameIds: [0] }, files: ["content.js"] }]);

    executeCalls.length = 0;
    const iframeRes = await ask(
      { type: "bootContent" },
      { tab: { id: 15, url: "https://careers.acme.com/apply" }, frameId: 9, url: "https://boards.greenhouse.io/embed/job_app?for=acme" },
    );
    expect(iframeRes.replies).toEqual([{ ok: true, injected: true }]);
    expect(executeCalls).toEqual([{ target: { tabId: 15, frameIds: [9] }, files: ["content.js"] }]);
  });

  test("declines injection when sender host or top tab host is in disabledHosts", async () => {
    const setRes = await ask(
      { type: "setSettings", settings: { disabledHosts: ["boards.greenhouse.io", "careers.disabled.example"] } },
      {},
    );
    expect(setRes.replies).toEqual([{ ok: true }]);

    const directDisabled = await ask(
      { type: "bootContent" },
      { tab: { id: 20, url: "https://boards.greenhouse.io/acme/jobs/1" }, frameId: 0, url: "https://boards.greenhouse.io/acme/jobs/1" },
    );
    expect(directDisabled.replies).toEqual([{ ok: true, injected: false, disabled: true }]);
    expect(executeCalls).toEqual([]);

    const topDisabled = await ask(
      { type: "bootContent" },
      { tab: { id: 21, url: "https://careers.disabled.example/apply" }, frameId: 5, url: "https://jobs.lever.co/acme/1" },
    );
    expect(topDisabled.replies).toEqual([{ ok: true, injected: false, disabled: true }]);
    expect(executeCalls).toEqual([]);

    const enabled = await ask(
      { type: "bootContent" },
      { tab: { id: 22, url: "https://jobs.ashbyhq.com/acme/1" }, frameId: 0, url: "https://jobs.ashbyhq.com/acme/1" },
    );
    expect(enabled.replies).toEqual([{ ok: true, injected: true }]);
    expect(executeCalls).toEqual([{ target: { tabId: 22, frameIds: [0] }, files: ["content.js"] }]);
  });
});

describe("manifest bootstrap invariants", () => {
  test("content_scripts uses content-boot.js and host_permissions matches the exact ATS hosts", () => {
    const manifest = JSON.parse(readFileSync(join(import.meta.dir, "../static/manifest.json"), "utf8")) as {
      host_permissions: string[];
      content_scripts: Array<{ matches: string[]; js: string[]; run_at: string; all_frames: boolean }>;
    };
    expect(manifest.content_scripts.length).toBe(1);
    const cs = manifest.content_scripts[0]!;
    expect(cs.js).toEqual(["content-boot.js"]);
    expect(cs.run_at).toBe("document_idle");
    expect(cs.all_frames).toBe(true);
    expect(cs.matches.length).toBe(18); // the 12 original ATS hosts plus EU Greenhouse and SuccessFactors (#147)
    expect(manifest.host_permissions).toEqual(cs.matches);
  });
});
