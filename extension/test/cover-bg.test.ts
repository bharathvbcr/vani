// Unit tests for background.ts popup cover-letter helpers: coverInfo, coverOpen
// (top-level and embedded ATS iframes, tab-change guard, byte stripping), and coverDelete.
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { SENDER_POLICY } from "../src/messages";
import { resumeKey } from "../src/resume";

const TOP_HOST = "https://careers.acme.com/apply/senior-engineer";
const JOB_A = "https://boards.greenhouse.io/acme/jobs/101";
const JOB_B = "https://boards.greenhouse.io/acme/jobs/202";

const g = globalThis as Record<string, unknown>;
const savedChrome = g.chrome;

let tabUrls = new Map<number, string>();
let nativeCalls: Array<Record<string, unknown>> = [];
let nativeHandler: (msg: Record<string, unknown>) => unknown = () => ({ found: false });

const popupSender = { id: "ext-test", url: "chrome-extension://ext-test/popup.html" };

let listener: (msg: unknown, sender: unknown, sendResponse: (r: unknown) => void) => boolean;
const handleMessage = (msg: unknown, sender: unknown = popupSender): Promise<unknown> =>
  new Promise(resolve => { listener(msg, sender, resolve); });

beforeAll(async () => {
  const session: Record<string, unknown> = {};
  const local: Record<string, unknown> = {};
  g.chrome = {
    runtime: {
      id: "ext-test",
      lastError: undefined,
      getURL: (p: string) => `chrome-extension://ext-test/${p}`,
      onMessage: { addListener(cb: typeof listener) { listener = cb; } },
      onInstalled: { addListener() {} },
      sendNativeMessage: (_host: string, msg: Record<string, unknown>, cb: (r: unknown) => void) => {
        nativeCalls.push(msg);
        queueMicrotask(() => cb(nativeHandler(msg)));
      },
    },
    commands: {
      onCommand: { addListener() {} },
    },
    storage: {
      local: {
        get: async (k: string) => ({ [k]: local[k] }),
        set: async (o: Record<string, unknown>) => Object.assign(local, o),
        remove: async (k: string) => { delete local[k]; },
      },
      session: {
        get: async (k: string) => ({ [k]: session[k] }),
        set: async (o: Record<string, unknown>) => Object.assign(session, o),
        remove: async (k: string) => { delete session[k]; },
      },
    },
    tabs: {
      get: async (id: number) => {
        const url = tabUrls.get(id);
        if (url === undefined) throw new Error("no tab");
        return { id, url };
      },
      query: async () => {
        const first = tabUrls.entries().next().value as [number, string] | undefined;
        return first ? [{ id: first[0], url: first[1] }] : [];
      },
      sendMessage: async () => ({ shown: true }),
      onRemoved: { addListener() {} },
      onUpdated: { addListener() {} },
    },
    action: {
      getBadgeText: async () => "",
      setBadgeText: async () => {},
      setBadgeBackgroundColor: async () => {},
    },
  };
  await import("../src/background.ts?cover-bg");
});

afterAll(() => {
  g.chrome = savedChrome;
});

beforeEach(() => {
  tabUrls = new Map();
  nativeCalls = [];
  nativeHandler = () => ({ found: false });
});

describe("background coverInfo / coverOpen / coverDelete", () => {
  test("coverInfo with tabId resolves top-level job and strips pdf and body bytes", async () => {
    tabUrls.set(11, JOB_A);
    nativeHandler = m => {
      if (m.op === "coverInfo" && m.key === resumeKey(JOB_A)) {
        return {
          found: true,
          name: "Cover_A.pdf",
          bytes: 4096,
          textBytes: 900,
          pickedAt: "2026-10-19T00:00:00Z",
          pdf: "LEAKED_PDF",
          body: "LEAKED_BODY",
        };
      }
      return { found: false };
    };

    const reply = await handleMessage({ type: "coverInfo", url: "https://stale.example/jobs/999", tabId: 11 }, popupSender) as Record<string, unknown>;
    expect(reply).toEqual({
      found: true,
      name: "Cover_A.pdf",
      bytes: 4096,
      textBytes: 900,
      pickedAt: "2026-10-19T00:00:00Z",
      key: resumeKey(JOB_A),
    });
    expect("pdf" in reply).toBe(false);
    expect("body" in reply).toBe(false);
  });

  test("coverInfo and coverOpen resolve embedded ATS iframe cover letter and guard tab changes", async () => {
    tabUrls.set(22, TOP_HOST);
    // Register embedded Greenhouse iframe in tab 22
    await handleMessage({ type: "frameReady" }, { id: "ext-test", tab: { id: 22, url: TOP_HOST }, frameId: 5, url: JOB_A });

    nativeHandler = m => {
      if (m.op === "coverInfo" && m.key === resumeKey(JOB_A)) {
        return { found: true, name: "Cover_Embed.pdf", bytes: 8192, textBytes: 1200, pickedAt: "2026-10-19T00:00:00Z", body: "SECRET" };
      }
      if (m.op === "coverOpen" && m.key === resumeKey(JOB_A)) {
        return { ok: true, name: "Cover_Embed.pdf", bytes: 8192, pdf: "SECRET_PDF", body: "SECRET_BODY" };
      }
      return { found: false };
    };

    const info = await handleMessage({ type: "coverInfo", url: TOP_HOST, tabId: 22 }, popupSender) as Record<string, unknown>;
    expect(info).toEqual({
      found: true,
      name: "Cover_Embed.pdf",
      bytes: 8192,
      textBytes: 1200,
      pickedAt: "2026-10-19T00:00:00Z",
      key: resumeKey(JOB_A),
    });
    expect("body" in info).toBe(false);

    const opened = await handleMessage({ type: "coverOpen", key: resumeKey(JOB_A), tabId: 22 }, popupSender) as Record<string, unknown>;
    expect(opened).toEqual({ ok: true, name: "Cover_Embed.pdf", bytes: 8192 });
    expect("pdf" in opened).toBe(false);
    expect("body" in opened).toBe(false);

    // Claiming a key that is no longer on the tab returns changed: true and never calls coverOpen
    nativeCalls = [];
    const stale = await handleMessage({ type: "coverOpen", key: resumeKey(JOB_B), tabId: 22 }, popupSender);
    expect(stale).toEqual({ found: false, changed: true });
    expect(nativeCalls.filter(c => c.op === "coverOpen")).toEqual([]);
  });

  test("coverInfo reports several: true when multiple embedded frames have bound cover letters", async () => {
    tabUrls.set(33, TOP_HOST);
    await handleMessage({ type: "frameReady" }, { id: "ext-test", tab: { id: 33, url: TOP_HOST }, frameId: 2, url: JOB_A });
    await handleMessage({ type: "frameReady" }, { id: "ext-test", tab: { id: 33, url: TOP_HOST }, frameId: 3, url: JOB_B });

    nativeHandler = m => {
      if (m.op === "coverInfo" && (m.key === resumeKey(JOB_A) || m.key === resumeKey(JOB_B))) {
        return { found: true, name: "Cover.pdf", bytes: 2048, textBytes: 400, pickedAt: "2026-10-19T00:00:00Z" };
      }
      return { found: false };
    };

    const info = await handleMessage({ type: "coverInfo", url: TOP_HOST, tabId: 33 }, popupSender);
    expect(info).toEqual({ found: false, several: true });
  });

  test("coverDelete forwards normalized posting key to native host and is popup-only", async () => {
    expect(SENDER_POLICY.coverDelete).toEqual(["popup", "extensionTab"]);
    nativeHandler = m => (m.op === "coverDelete" ? { ok: true, removed: true } : { found: false });

    const reply = await handleMessage({ type: "coverDelete", url: JOB_A }, popupSender);
    expect(reply).toEqual({ ok: true, removed: true });
    expect(nativeCalls).toContainEqual({ op: "coverDelete", key: resumeKey(JOB_A) });

    // Content scripts cannot call coverDelete
    const refused = await handleMessage(
      { type: "coverDelete", url: JOB_A },
      { id: "ext-test", tab: { id: 1, url: JOB_A }, frameId: 0, url: JOB_A },
    ) as { error?: string };
    expect(typeof refused.error).toBe("string");
  });
});
