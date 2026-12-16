import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { BOOT_ATTEMPTS, type BootWindow, bootContent, coveredByParent } from "../src/content-boot";
import { checkSender, checkToBackground, senderContext } from "../src/messages";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
let onUpdated: ((tabId: number, info: { status?: string; url?: string }) => void) | undefined;
let onRemoved: ((tabId: number) => void) | undefined;
let onPermAdded: ((p: { origins?: string[] }) => void) | undefined;
let onPermRemoved: ((p: { origins?: string[] }) => void) | undefined;
let local: Record<string, unknown> = {};
const executeCalls: Array<{ target: { tabId: number; allFrames?: boolean; frameIds?: number[] }; files?: string[] }> = [];
const registeredScripts = new Map<string, { id: string; matches?: string[]; js?: string[]; runAt?: string; allFrames?: boolean; persistAcrossSessions?: boolean }>();
let executeError: ((d: { target: { tabId: number; frameIds?: number[] } }) => Error | null) | undefined;

beforeAll(async () => {
  const on = { addListener() {} };
  const staticManifest = JSON.parse(readFileSync(join(import.meta.dir, "../static/manifest.json"), "utf8")) as {
    version: string;
    host_permissions: string[];
    optional_host_permissions?: string[];
    content_scripts: Array<{ matches: string[] }>;
  };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      getManifest: () => staticManifest,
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
      onUpdated: { addListener(cb: (tabId: number, info: { status?: string; url?: string }) => void) { onUpdated = cb; } },
      onRemoved: { addListener(cb: (tabId: number) => void) { onRemoved = cb; } },
      query: async () => [],
      sendMessage: async () => undefined,
    },
    action: undefined,
    scripting: {
      executeScript: async (d: { target: { tabId: number; allFrames?: boolean; frameIds?: number[] }; files?: string[] }) => {
        executeCalls.push(d);
        const err = executeError?.(d);
        if (err) throw err;
        return [];
      },
      registerContentScripts: async (scripts: Array<{ id: string; matches?: string[]; js?: string[]; runAt?: string; allFrames?: boolean; persistAcrossSessions?: boolean }>) => {
        for (const s of scripts) registeredScripts.set(s.id, s);
      },
      unregisterContentScripts: async (filter?: { ids?: string[] }) => {
        for (const id of filter?.ids ?? []) registeredScripts.delete(id);
      },
      getRegisteredContentScripts: async (filter?: { ids?: string[] }) => {
        const all = [...registeredScripts.values()];
        if (!filter?.ids) return all;
        const wanted = new Set(filter.ids);
        return all.filter(s => wanted.has(s.id));
      },
    },
    permissions: {
      onAdded: { addListener(cb: (p: { origins?: string[] }) => void) { onPermAdded = cb; } },
      onRemoved: { addListener(cb: (p: { origins?: string[] }) => void) { onPermRemoved = cb; } },
    },
    commands: { onCommand: on },
  };
  await import("../src/background.ts?content-boot");
});

afterAll(() => {
  g.chrome = saved.chrome;
  g.browser = saved.browser;
});

beforeEach(async () => {
  executeError = undefined;
  local = {};
  registeredScripts.clear();
  await ask({ type: "setSettings", settings: { disabledHosts: [] } }, {});
  executeCalls.length = 0;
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

  test("records disabled top frames and cross-origin ATS iframes and injects content.js when setSettings re-enables their hosts", async () => {
    await ask(
      { type: "setSettings", settings: { disabledHosts: ["boards.greenhouse.io", "careers.disabled.example"] } },
      {},
    );
    executeCalls.length = 0;

    // Top frame disabled by its own host
    const topDeclined = await ask(
      { type: "bootContent" },
      { tab: { id: 30, url: "https://boards.greenhouse.io/acme/jobs/1" }, frameId: 0, url: "https://boards.greenhouse.io/acme/jobs/1" },
    );
    expect(topDeclined.replies).toEqual([{ ok: true, injected: false, disabled: true }]);

    // Cross-origin ATS iframe disabled by its top tab host
    const iframeDeclined = await ask(
      { type: "bootContent" },
      { tab: { id: 31, url: "https://careers.disabled.example/apply" }, frameId: 7, url: "https://jobs.lever.co/acme/1" },
    );
    expect(iframeDeclined.replies).toEqual([{ ok: true, injected: false, disabled: true }]);
    expect(executeCalls).toEqual([]);

    // Re-enable boards.greenhouse.io only: top frame 30/0 injects, iframe 31/7 stays deferred
    const partialEnable = await ask(
      { type: "setSettings", settings: { disabledHosts: ["careers.disabled.example"] } },
      {},
    );
    expect(partialEnable.replies).toEqual([{ ok: true }]);
    expect(executeCalls).toEqual([{ target: { tabId: 30, frameIds: [0] }, files: ["content.js"] }]);

    // Re-enable careers.disabled.example: iframe 31/7 injects, 30/0 is not injected again
    executeCalls.length = 0;
    const fullEnable = await ask(
      { type: "setSettings", settings: { disabledHosts: [] } },
      {},
    );
    expect(fullEnable.replies).toEqual([{ ok: true }]);
    expect(executeCalls).toEqual([{ target: { tabId: 31, frameIds: [7] }, files: ["content.js"] }]);

    // Subsequent setSettings does not re-inject already-injected frames
    executeCalls.length = 0;
    await ask({ type: "setSettings", settings: { disabledHosts: [] } }, {});
    expect(executeCalls).toEqual([]);
  });

  test("clears deferred frames on tab navigation/removal and ignores executeScript errors from gone frames", async () => {
    await ask(
      { type: "setSettings", settings: { disabledHosts: ["boards.greenhouse.io"] } },
      {},
    );
    executeCalls.length = 0;

    await ask(
      { type: "bootContent" },
      { tab: { id: 40, url: "https://boards.greenhouse.io/acme/jobs/1" }, frameId: 0, url: "https://boards.greenhouse.io/acme/jobs/1" },
    );
    await ask(
      { type: "bootContent" },
      { tab: { id: 41, url: "https://boards.greenhouse.io/acme/jobs/2" }, frameId: 0, url: "https://boards.greenhouse.io/acme/jobs/2" },
    );
    await ask(
      { type: "bootContent" },
      { tab: { id: 42, url: "https://boards.greenhouse.io/acme/jobs/3" }, frameId: 0, url: "https://boards.greenhouse.io/acme/jobs/3" },
    );
    await ask(
      { type: "bootContent" },
      { tab: { id: 43, url: "https://boards.greenhouse.io/acme/jobs/4" }, frameId: 0, url: "https://boards.greenhouse.io/acme/jobs/4" },
    );

    // Tab 40 navigates, tab 41 closes -> both are forgotten
    onUpdated?.(40, { status: "loading" });
    onRemoved?.(41);
    // Tab 42 fails executeScript (e.g. closed mid-flight) -> error ignored, tab 43 still injects
    executeError = d => (d.target.tabId === 42 ? new Error("No tab with id: 42") : null);

    const res = await ask(
      { type: "setSettings", settings: { disabledHosts: [] } },
      {},
    );
    expect(res.replies).toEqual([{ ok: true }]);
    expect(executeCalls).toEqual([
      { target: { tabId: 42, frameIds: [0] }, files: ["content.js"] },
      { target: { tabId: 43, frameIds: [0] }, files: ["content.js"] },
    ]);
  });
});

describe("background dynamic content-script registration for optional host grants", () => {
  test("permissions.onAdded registers content-boot.js for granted custom origins and permissions.onRemoved unregisters them", async () => {
    expect(onPermAdded).toBeDefined();
    expect(onPermRemoved).toBeDefined();

    onPermAdded!({
      origins: [
        "https://careers.acme.com/*",
        "https://apply.custom-ats.example/*",
        "https://acme.taleo.net/*", // already covered by static manifest
        "https://*/*", // broad wildcard rejected
      ],
    });
    await new Promise(r => setTimeout(r, 20));

    expect([...registeredScripts.values()]).toEqual([
      {
        id: "vani-opt-careers.acme.com",
        matches: ["https://careers.acme.com/*"],
        js: ["content-boot.js"],
        runAt: "document_idle",
        allFrames: true,
        persistAcrossSessions: true,
      },
      {
        id: "vani-opt-apply.custom-ats.example",
        matches: ["https://apply.custom-ats.example/*"],
        js: ["content-boot.js"],
        runAt: "document_idle",
        allFrames: true,
        persistAcrossSessions: true,
      },
    ]);

    onPermRemoved!({ origins: ["https://careers.acme.com/*"] });
    await new Promise(r => setTimeout(r, 20));

    expect([...registeredScripts.keys()]).toEqual(["vani-opt-apply.custom-ats.example"]);
  });

  test("frames message returns registered frame origins when withOrigins is true and omits origins by default", async () => {
    await ask({ type: "frameReady" }, { tab: { id: 88 }, frameId: 0, url: "https://careers.acme.com/apply" });
    await ask({ type: "frameReady" }, { tab: { id: 88 }, frameId: 4, url: "https://boards.greenhouse.io/embed/job_app" });

    const plain = await ask({ type: "frames", tabId: 88 }, {});
    expect(plain.replies).toEqual([{ frames: [0, 4] }]);

    const detailed = await ask({ type: "frames", tabId: 88, withOrigins: true }, {});
    expect(detailed.replies).toEqual([{
      frames: [0, 4],
      origins: ["https://careers.acme.com", "https://boards.greenhouse.io"],
    }]);
  });
});

describe("manifest bootstrap invariants", () => {
  test("content_scripts uses content-boot.js, host_permissions matches the exact 23 ATS hosts, and optional_host_permissions enables runtime grants", () => {
    const manifest = JSON.parse(readFileSync(join(import.meta.dir, "../static/manifest.json"), "utf8")) as {
      host_permissions: string[];
      optional_host_permissions?: string[];
      content_scripts: Array<{ matches: string[]; js: string[]; run_at: string; all_frames: boolean }>;
    };
    expect(manifest.content_scripts.length).toBe(1);
    const cs = manifest.content_scripts[0]!;
    expect(cs.js).toEqual(["content-boot.js"]);
    expect(cs.run_at).toBe("document_idle");
    expect(cs.all_frames).toBe(true);
    expect(cs.matches.length).toBe(23); // 18 prior ATS hosts plus Taleo, Oracle Cloud, Rippling, and *.myworkday.com
    expect(manifest.host_permissions).toEqual(cs.matches);
    for (const required of [
      "https://*.taleo.net/*",
      "https://*.oraclecloud.com/*",
      "https://*.rippling-ats.com/*",
      "https://*.rippling.com/*",
      "https://*.myworkday.com/*",
    ]) {
      expect(manifest.host_permissions).toContain(required);
      expect(cs.matches).toContain(required);
    }
    expect(manifest.optional_host_permissions).toEqual(["https://*/*"]);
    for (const broad of ["https://*/*", "<all_urls>", "http://*/*"]) {
      expect(manifest.host_permissions).not.toContain(broad);
      expect(cs.matches).not.toContain(broad);
    }
  });
});
