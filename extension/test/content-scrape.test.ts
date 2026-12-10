import { afterEach, describe, expect, test } from "bun:test";
import { contentListener, ensureScrapeInjected, toFrames } from "../src/frames";
import { checkSender, checkToBackground, senderContext } from "../src/messages";
import { initContentScrape } from "../src/content-scrape";

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, window: g.window, location: g.location, document: g.document };
afterEach(() => {
  g.chrome = saved.chrome;
  g.window = saved.window;
  g.location = saved.location;
  g.document = saved.document;
});

describe("on-demand content-scrape.js injection", () => {
  test("ensureScrapeInjected injects content-scrape.js once and skips re-injection when already present", async () => {
    const injectedFiles: string[][] = [];
    const targets: unknown[] = [];
    let loaded = false;
    g.chrome = {
      scripting: {
        executeScript: async (d: { target: unknown; files?: string[]; func?: () => unknown }) => {
          targets.push(d.target);
          if (d.files) {
            injectedFiles.push(d.files);
            loaded = true;
            return [{ frameId: 0 }];
          }
          g.window = loaded ? { __vaniScrape: {} } : {};
          return [{ frameId: 0, result: d.func!() }];
        },
      },
    };

    expect(await ensureScrapeInjected(42, 0)).toEqual({ ok: true });
    expect(injectedFiles).toEqual([["content-scrape.js"]]);
    expect(targets).toEqual([
      { tabId: 42, frameIds: [0] },
      { tabId: 42, frameIds: [0] },
    ]);

    // Second call sees __vaniScrape already present and does not re-inject.
    expect(await ensureScrapeInjected(42, 0)).toEqual({ ok: true });
    expect(injectedFiles).toEqual([["content-scrape.js"]]);
  });

  test("ensureScrapeInjected returns a clear non-throwing error reply on inaccessible frames", async () => {
    g.chrome = {
      scripting: {
        executeScript: async () => {
          throw new Error("Cannot access contents of the page");
        },
      },
    };

    const res = await ensureScrapeInjected(42, 0);
    expect(res).toEqual({ ok: false, error: "Cannot access contents of the page" });

    // Invalid frame id also returns a non-throwing error reply.
    const bad = await ensureScrapeInjected(42, -1);
    expect(bad).toEqual({ ok: false, error: "bad frame" });
  });

  test("toFrames routes scrapeJobs and crawlToVani through on-demand injection without throwing on denial", async () => {
    let loaded = false;
    const injected: string[][] = [];
    const sent: Array<{ frameId?: number; msg: unknown }> = [];
    g.chrome = {
      tabs: {
        query: async () => [{ id: 7 }],
        sendMessage: async (_tabId: number, msg: unknown, o?: { frameId?: number }) => {
          sent.push({ frameId: o?.frameId, msg });
          if (!loaded) throw new Error("Could not establish connection. Receiving end does not exist.");
          if ((msg as { type: string }).type === "scrapeJobs") return { jobs: [], host: "boards.example" };
          return { ok: true, running: false, text: "" };
        },
      },
      scripting: {
        executeScript: async (d: { target: { tabId: number; frameIds?: number[] }; files?: string[]; func?: () => unknown }) => {
          if (d.files) {
            injected.push(d.files);
            loaded = true;
            return [{ frameId: d.target.frameIds?.[0] ?? 0 }];
          }
          g.window = loaded ? { __vaniScrape: {} } : {};
          return [{ frameId: d.target.frameIds?.[0] ?? 0, result: d.func!() }];
        },
      },
    };

    const reg = { registered: async () => [] };
    const r1 = await toFrames<{ jobs: unknown[] }>({ type: "scrapeJobs" }, reg);
    expect(injected).toEqual([["content-scrape.js"]]);
    expect(r1.answered).toEqual([{ frameId: 0, reply: { jobs: [], host: "boards.example" } }]);

    const r2 = await toFrames<{ ok: boolean }>({ type: "crawlToVani", saveSearch: false, mode: "status" }, reg);
    expect(injected).toEqual([["content-scrape.js"]]);
    expect(r2.answered).toEqual([{ frameId: 0, reply: { ok: true, running: false, text: "" } }]);

    // When executeScript is denied, toFrames returns a failed frame instead of throwing.
    (g.chrome as { scripting: { executeScript: () => Promise<never> } }).scripting.executeScript = async () => {
      throw new Error("Cannot access a chrome:// URL");
    };
    const denied = await toFrames<{ jobs: unknown[] }>({ type: "scrapeJobs" }, reg);
    expect(denied).toEqual({ asked: 1, answered: [], failed: [{ frameId: 0, error: "Cannot access a chrome:// URL" }], gone: [] });
  });
});

describe("contentListener passthrough and content-scrape double-init guard", () => {
  test("contentListener without scrapeJobs/crawlToVani returns false without calling sendResponse", () => {
    const listener = contentListener({
      scan: async () => ({ fields: 0, matched: 0, host: "x", disabled: false }),
      fill: async () => ({ outcomes: [] }),
      capture: async () => ({ added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 }),
      appliedShow: null,
    });
    const replies: unknown[] = [];
    expect(listener({ type: "scrapeJobs" }, {}, r => replies.push(r))).toBe(false);
    expect(listener({ type: "crawlToVani", saveSearch: false, mode: "status" }, {}, r => replies.push(r))).toBe(false);
    expect(replies).toEqual([]);
  });

  test("initContentScrape guards against double initialization and only handles scrapeJobs/crawlToVani", async () => {
    const listeners: Array<(raw: unknown, sender: unknown, sendResponse: (r?: unknown) => void) => boolean> = [];
    const win: Record<string, unknown> = {};
    win.top = win;
    g.window = win;
    g.location = { href: "https://jobs.example.com/", hostname: "jobs.example.com" };
    g.document = { title: "Jobs", querySelectorAll: () => [], querySelector: () => null };
    g.chrome = {
      runtime: {
        onMessage: {
          addListener: (fn: (raw: unknown, sender: unknown, sendResponse: (r?: unknown) => void) => boolean) => {
            listeners.push(fn);
          },
        },
        sendMessage: async () => ({}),
      },
    };

    expect(initContentScrape()).toBe(true);
    expect(listeners.length).toBe(1);
    const firstModule = win.__vaniScrape;
    expect(firstModule).toBeDefined();

    // Repeated initialization is a no-op and reuses the existing module and listener.
    expect(initContentScrape()).toBe(false);
    expect(listeners.length).toBe(1);
    expect(win.__vaniScrape).toBe(firstModule);

    const listener = listeners[0]!;
    // Non-scrape messages are ignored without calling sendResponse.
    const ignored: unknown[] = [];
    expect(listener({ type: "scan" }, {}, r => ignored.push(r))).toBe(false);
    expect(listener({ type: "fill" }, {}, r => ignored.push(r))).toBe(false);
    expect(ignored).toEqual([]);

    // crawlToVani status and stop are answered asynchronously.
    const statusReplies: unknown[] = [];
    expect(listener({ type: "crawlToVani", saveSearch: false, mode: "status" }, {}, r => statusReplies.push(r))).toBe(true);
    await new Promise(r => setTimeout(r, 10));
    expect(statusReplies).toEqual([{ ok: true, running: false, text: "" }]);

    const stopReplies: unknown[] = [];
    expect(listener({ type: "crawlToVani", saveSearch: false, mode: "stop" }, {}, r => stopReplies.push(r))).toBe(true);
    await new Promise(r => setTimeout(r, 10));
    expect(stopReplies).toEqual([{ ok: true, stopped: false, text: "No crawl is running on this page." }]);
  });

  test("ensureScraper background message is page-only and rejects tabId from pages", () => {
    const checked = checkToBackground({ type: "ensureScraper" });
    expect("msg" in checked).toBe(true);
    if (!("msg" in checked)) return;
    const own = "chrome-extension://abc/";
    expect(checkSender(checked.msg, senderContext({ tab: { id: 1 }, frameId: 0, url: "https://jobs.example.com/" }, own))).toBeNull();
    expect(checkSender(checked.msg, senderContext({ url: `${own}popup.html` }, own))).not.toBeNull();
    expect(checkSender({ type: "ensureScraper", tabId: 9 } as never, senderContext({ tab: { id: 1 }, frameId: 0, url: "https://jobs.example.com/" }, own))).not.toBeNull();
  });
});
