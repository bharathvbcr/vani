import { describe, expect, test } from "bun:test";
import { TO_BACKGROUND, checkSender, senderContext } from "../src/messages";
import { NATIVE_HOST } from "../src/transport";
import { toFrames } from "../src/frames";
import { isHiddenLive } from "../src/visibility";
import { postingKey, scheduleJobInfoRead } from "../src/jobinfo";
import { mountUi, panel, PRIMARY_SELECTOR } from "../src/pageui";

describe("shared transport and capability protocol", () => {
  test("transport.ts exports NATIVE_HOST with zero browser globals", () => {
    expect(NATIVE_HOST).toBe("dev.vbcr.vani_apply");
  });

  test("messages.ts validates ensureCapability for crawler and drafting only from content scripts", () => {
    expect(TO_BACKGROUND.ensureCapability({ type: "ensureCapability", capability: "crawler" })).toBe(true);
    expect(TO_BACKGROUND.ensureCapability({ type: "ensureCapability", capability: "drafting" })).toBe(true);
    expect(TO_BACKGROUND.ensureCapability({ type: "ensureCapability", capability: "unknown" })).toBe(false);
    expect(TO_BACKGROUND.ensureCapability({ type: "ensureCapability" })).toBe(false);

    const extBase = "chrome-extension://test-ext-id/";
    const pageCtx = senderContext({ tab: { id: 1 }, frameId: 0, url: "https://boards.greenhouse.io/acme" }, extBase);
    const popupCtx = senderContext({ url: `${extBase}popup.html` }, extBase);
    expect(checkSender({ type: "ensureCapability", capability: "crawler" }, pageCtx)).toBeNull();
    expect(checkSender({ type: "ensureCapability", capability: "crawler" }, popupCtx)).not.toBeNull();
  });

  test("frames.ts injects crawler.js or drafting.js lazily only for capability-gated messages", async () => {
    const executed: Array<{ tabId: number; frameIds?: number[]; files?: string[] }> = [];
    const sent: Array<{ tabId: number; frameId: number; type: string }> = [];

    const chromeMock = {
      tabs: {
        query: async () => [{ id: 7, url: "https://www.linkedin.com/jobs/search/" }],
        sendMessage: async (tabId: number, msg: { type: string }, opts: { frameId: number }) => {
          sent.push({ tabId, frameId: opts.frameId, type: msg.type });
          if (msg.type === "scrapeJobs") return { jobs: [], portal: "linkedin", pageUrl: "https://www.linkedin.com/jobs/search/" };
          if (msg.type === "draftField") return { ok: true };
          if (msg.type === "scan") return { fields: 0, matched: 0, host: "www.linkedin.com", disabled: false };
          return {};
        },
      },
      scripting: {
        executeScript: async (details: { target: { tabId: number; frameIds?: number[]; allFrames?: boolean }; files?: string[]; func?: () => unknown }) => {
          if (details.func) return [{ frameId: 0, result: true }];
          executed.push({ tabId: details.target.tabId, frameIds: details.target.frameIds, files: details.files });
          return [{ frameId: details.target.frameIds?.[0] ?? 0, result: undefined }];
        },
      },
      runtime: {
        sendMessage: async () => ({ frames: [0] }),
      },
    };

    const realChrome = (globalThis as Record<string, unknown>).chrome;
    (globalThis as Record<string, unknown>).chrome = chromeMock;
    try {
      await toFrames({ type: "scan" } as never, { tabId: 7, registered: async () => [0] });
      expect(executed).toEqual([]);

      await toFrames({ type: "scrapeJobs" } as never, { tabId: 7, registered: async () => [0] });
      expect(executed).toEqual([{ tabId: 7, frameIds: [0], files: ["crawler.js"] }]);

      executed.length = 0;
      await toFrames({ type: "draftField", label: "Why us?" } as never, { tabId: 7, registered: async () => [0] });
      expect(executed).toEqual([{ tabId: 7, frameIds: [0], files: ["drafting.js"] }]);
    } finally {
      (globalThis as Record<string, unknown>).chrome = realChrome;
    }
  });
});

describe("visibility cache and idle form-free jobinfo pipeline", () => {
  test("isHiddenLive caches computed-style lookups per WeakMap without bypassing hidden detection", () => {
    let calls = 0;
    const hiddenEl = { getAttribute: () => null } as unknown as Element;
    const visibleEl = { getAttribute: () => null } as unknown as Element;
    const view = {
      getComputedStyle: (el: Element) => {
        calls++;
        if (el === hiddenEl) return { display: "none", visibility: "visible", opacity: "1", fontSize: "14px", color: "rgb(0,0,0)" };
        return { display: "block", visibility: "visible", opacity: "1", fontSize: "14px", color: "rgb(0,0,0)" };
      },
    } as unknown as Window;

    const cache = new WeakMap<Element, boolean>();
    expect(isHiddenLive(hiddenEl, view, cache)).toBe(true);
    expect(isHiddenLive(hiddenEl, view, cache)).toBe(true);
    expect(isHiddenLive(visibleEl, view, cache)).toBe(false);
    expect(isHiddenLive(visibleEl, view, cache)).toBe(false);
    expect(calls).toBe(2);
  });

  test("postingKey ignores form edits inside generic #content containers but reacts to posting prose changes", () => {
    const mkNode = (tag: string, children: unknown[] = [], text = "") => ({
      nodeType: 1,
      tagName: tag.toUpperCase(),
      getAttribute: () => null,
      childNodes: children,
      children,
      textContent: text,
    });
    const mkText = (text: string) => ({ nodeType: 3, textContent: text });

    const prose = mkNode("div", [mkText("Build distributed systems at Example Corp.")]);
    const formMsg = mkText("");
    const form = mkNode("form", [mkNode("textarea", [], ""), formMsg]);
    const content = mkNode("div", [prose, form]);

    const doc = {
      title: "Staff Engineer - Example Corp",
      querySelector: (sel: string) => (sel.includes("#content") ? content : null),
      querySelectorAll: () => [],
    } as unknown as Document;

    const keyBefore = postingKey(doc, "https://boards.greenhouse.io/example/jobs/123");
    formMsg.textContent = "Please fill out this required field and enter a long cover letter answer here.";
    const keyAfterFormEdit = postingKey(doc, "https://boards.greenhouse.io/example/jobs/123");
    expect(keyAfterFormEdit).toBe(keyBefore);

    prose.childNodes = [mkText("Lead frontend architecture at Example Corp in Berlin.")];
    const keyAfterProseChange = postingKey(doc, "https://boards.greenhouse.io/example/jobs/123");
    expect(keyAfterProseChange).not.toBe(keyBefore);
  });

  test("scheduleJobInfoRead uses requestIdleCallback when available and supports cancellation", () => {
    let idleCb: (() => void) | null = null;
    let cancelledId = -1;
    const view = {
      requestIdleCallback: (cb: () => void) => {
        idleCb = cb;
        return 42;
      },
      cancelIdleCallback: (id: number) => {
        cancelledId = id;
      },
      setTimeout,
      clearTimeout,
    };
    const doc = {
      title: "Engineer",
      defaultView: view,
      querySelector: () => null,
      querySelectorAll: () => [],
    } as unknown as Document;

    let calls = 0;
    const cancel = scheduleJobInfoRead(doc, { href: "https://jobs.example/1" }, () => { calls++; });
    expect(idleCb).not.toBeNull();
    cancel();
    expect(cancelledId).toBe(42);
    idleCb!();
    expect(calls).toBe(0);

    let received = false;
    scheduleJobInfoRead(doc, { href: "https://jobs.example/1" }, () => { received = true; });
    idleCb!();
    expect(received).toBe(true);
  });
});

describe("pageui observer-driven dock avoidance", () => {
  test("when IntersectionObserver is available, mountUi registers zero setInterval timers and zero scroll listeners", () => {
    const intervals = new Map<number, () => void>();
    const listeners = new Map<string, Set<() => void>>();
    const frames: Array<() => void> = [];
    let barScans = 0;
    let nextId = 1;

    class FakeEl {
      nodeType = 1;
      attrs = new Map<string, string>();
      children: FakeEl[] = [];
      parent: FakeEl | null = null;
      shadow: FakeEl | null = null;
      own = "";
      rect = { left: 0, top: 0, right: 0, bottom: 0, width: 0, height: 0 };
      constructor(public tagName: string) {}
      get isConnected(): boolean { let n: FakeEl | null = this; while (n?.parent) n = n.parent; return n?.tagName === "#document-root"; }
      get textContent(): string { return this.own + this.children.map(c => c.textContent).join(""); }
      set textContent(v: string) { this.own = v; this.children = []; }
      getBoundingClientRect() { return this.rect; }
      contains(n: FakeEl | null): boolean { return n === this || this.children.some(c => c.contains(n)); }
      setAttribute(k: string, v: string) { this.attrs.set(k, String(v)); }
      removeAttribute(k: string) { this.attrs.delete(k); }
      hasAttribute(k: string) { return this.attrs.has(k); }
      getAttribute(k: string) { return this.attrs.get(k) ?? null; }
      matches(sel: string) { return sel.includes("button") && this.tagName === "button"; }
      append(...nodes: FakeEl[]) { for (const n of nodes) { n.parent = this; this.children.push(n); } }
      remove() { if (this.parent) this.parent.children = this.parent.children.filter(c => c !== this); this.parent = null; }
      attachShadow() { this.shadow = new FakeEl("#shadow-root"); this.shadow.parent = this; return this.shadow; }
      addEventListener() {}
      removeEventListener() {}
      querySelector() { return null; }
      querySelectorAll(sel: string) {
        if (sel === PRIMARY_SELECTOR) return [nextBtn];
        return [];
      }
    }

    const root = new FakeEl("#document-root");
    const body = new FakeEl("body");
    const nextBtn = new FakeEl("button");
    nextBtn.setAttribute("type", "submit");
    nextBtn.own = "Next";
    nextBtn.rect = { left: 1120, top: 730, right: 1240, bottom: 770, width: 120, height: 40 };
    body.append(nextBtn);
    root.append(body);

    const view = {
      innerWidth: 1280,
      innerHeight: 800,
      requestAnimationFrame: (cb: () => void) => { frames.push(cb); return nextId++; },
      cancelAnimationFrame: () => {},
      addEventListener: (t: string, fn: () => void) => { (listeners.get(t) ?? listeners.set(t, new Set()).get(t)!).add(fn); },
      removeEventListener: (t: string, fn: () => void) => { listeners.get(t)?.delete(fn); },
      setTimeout: () => nextId++,
      clearTimeout: () => {},
      setInterval: (fn: () => void) => { const id = nextId++; intervals.set(id, fn); return id; },
      clearInterval: (id: number) => { intervals.delete(id); },
      getComputedStyle: () => ({ position: "static" }),
    };
    const doc = {
      documentElement: Object.assign(root, { clientWidth: 1280, clientHeight: 800 }),
      body,
      defaultView: view,
      hidden: false,
      createElement: (t: string) => new FakeEl(t),
      createElementNS: (_ns: string, t: string) => new FakeEl(t),
      addEventListener: () => {},
      removeEventListener: () => {},
      querySelectorAll: (sel: string) => (sel === PRIMARY_SELECTOR ? [nextBtn] : []),
      elementsFromPoint: () => { barScans++; return []; },
    } as unknown as Document;

    let ioDisconnected = 0;
    const ioCallbacks: Array<{ cb: IntersectionObserverCallback; observed: Element[] }> = [];
    class FakeIO {
      observed: Element[] = [];
      constructor(public cb: IntersectionObserverCallback) { ioCallbacks.push(this); }
      observe(el: Element) { this.observed.push(el); }
      unobserve() {}
      disconnect() { ioDisconnected++; }
    }
    class FakeMO { observe() {} disconnect() {} }
    class FakeRO { observe() {} disconnect() {} }

    const g = globalThis as Record<string, unknown>;
    const realIO = g.IntersectionObserver;
    const realMO = g.MutationObserver;
    const realRO = g.ResizeObserver;
    g.IntersectionObserver = FakeIO;
    g.MutationObserver = FakeMO;
    g.ResizeObserver = FakeRO;

    const realNow = Date.now;
    let now = 10_000;
    Date.now = () => now;
    try {
      const ui = mountUi(doc);
      const p = panel(doc, {
        name: "Vani", portal: { text: "Greenhouse", tone: "ok" }, shortcut: "Alt+F",
        onFill: () => {}, onSave: () => {}, onClear: () => {}, onSuggest: () => {}, onReview: () => {}, onUndo: () => {}, onClose: () => {},
      });
      ui.dock.append(p.el);
      (p.el as unknown as FakeEl).rect = { left: 884, top: 584, right: 1264, bottom: 784, width: 380, height: 200 };
      const stack = (ui.root as unknown as FakeEl).children.find(c => c.getAttribute("class") === "stack")!;
      stack.rect = { left: 884, top: 584, right: 1264, bottom: 784, width: 380, height: 200 };

      expect(intervals.size).toBe(0);
      expect(listeners.get("scroll")?.size ?? 0).toBe(0);
      expect(ioCallbacks.length).toBeGreaterThanOrEqual(1);
      expect(ioCallbacks[0]!.observed).toContain(nextBtn as unknown as Element);

      // Run initial frame (populates cachedBars once).
      while (frames.length) frames.shift()!();
      const barsAfterMount = barScans;
      expect(barsAfterMount).toBeGreaterThan(0);

      // Advance past MIN_MOVE_MS and simulate IntersectionObserver reporting Next button overlapping bottom-right corner.
      now += 500;
      ioCallbacks[0]!.cb([{
        target: nextBtn as unknown as Element,
        isIntersecting: true,
        boundingClientRect: nextBtn.rect as DOMRectReadOnly,
      } as IntersectionObserverEntry], {} as IntersectionObserver);
      while (frames.length) frames.shift()!();

      // scanBars stayed cached (zero re-runs on intersection change), and dock moved left.
      expect(barScans).toBe(barsAfterMount);
      expect(stack.getAttribute("data-side")).toBe("left");

      ui.destroy();
      expect(ioDisconnected).toBe(ioCallbacks.length);
    } finally {
      Date.now = realNow;
      g.IntersectionObserver = realIO;
      g.MutationObserver = realMO;
      g.ResizeObserver = realRO;
    }
  });
});
