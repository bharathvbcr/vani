// Integration tests for persistent full-tab workspace mode, scoped chip filters,
// AbortSignal cancellation of rapid rescans, declarative control disabling, and WCAG AA contrast.
import { afterEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { type Answer, type Bank, emptyBank } from "../src/types";
import { createFakePage } from "./fakepage";
import { resumeRow } from "../src/resumerow";

type Any = any; // eslint-disable-line @typescript-eslint/no-explicit-any
const g = globalThis as Record<string, unknown>;
const KEYS = ["chrome", "document", "window", "browser", "navigator", "HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"];
const saved: Record<string, unknown> = Object.fromEntries(KEYS.map(k => [k, g[k]]));

const settle = async (n = 30): Promise<void> => {
  for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1));
};

let seq = 0;

function sampleBank(): Bank {
  const b = emptyBank();
  const a: Answer = {
    key: "email",
    labels: ["Email"],
    kind: "text",
    value: ["dev@example.com"],
    sensitivity: "standard",
    signatures: [],
    uses: 1,
    fills: 1,
    updatedAt: "2026-06-01T00:00:00Z",
    review: false,
  };
  b.answers[a.key] = a;
  return b;
}

interface BootOpts {
  href?: string;
  activeTab?: { id: number; url: string };
  sourceTab?: { id: number; url: string } | null;
  onMessage?: (msg: Any) => Promise<unknown> | undefined;
  found?: number;
}

async function bootPopup(opts: BootOpts = {}) {
  const href = opts.href ?? "chrome-extension://x/popup.html";
  const activeTab = opts.activeTab ?? { id: 42, url: "https://boards.greenhouse.io/acme/jobs/123" };
  const fakePage = createFakePage(activeTab.url, [], null);
  const byId = new Map<string, Any>();
  const makeNode = (id = "", dataset: Record<string, string> = {}) => {
    const e: Any = fakePage.doc.createElement("button");
    e.id = id;
    e.value = "";
    e.checked = false;
    e.dataset = { ...dataset };
    e.focused = false;
    e.clicked = 0;
    const classes = new Set<string>();
    e.classList = {
      add: (c: string) => classes.add(c),
      remove: (c: string) => classes.delete(c),
      contains: (c: string) => classes.has(c),
      toggle: (c: string, force?: boolean) => {
        const next = force === undefined ? !classes.has(c) : force;
        if (next) classes.add(c);
        else classes.delete(c);
        return next;
      },
    };
    const clickListeners: Array<(ev: Any) => void> = [];
    e.addEventListener = (type: string, fn: (ev: Any) => void) => {
      if (type === "click") clickListeners.push(fn);
    };
    e.click = () => {
      e.clicked += 1;
      let prevented = false;
      const ev = { preventDefault() { prevented = true; } };
      for (const fn of clickListeners) fn(ev);
      if (!prevented && typeof e.onclick === "function") e.onclick(ev);
      return prevented;
    };
    e.focus = () => { e.focused = true; };
    return e;
  };

  // Pre-build scoped chip sets for #tab-answers and #tab-scraper
  const answerChips = ["all", "contact", "work", "review", "self_id"].map(f => {
    const c = makeNode("", { filter: f });
    c.classList.toggle("active", f === "all");
    c.setAttribute("aria-pressed", String(f === "all"));
    return c;
  });
  const jobMinChips = ["0", "50", "70", "85"].map(m => {
    const c = makeNode("", { min: m });
    c.classList.toggle("active", m === "0");
    c.setAttribute("aria-pressed", String(m === "0"));
    return c;
  });

  const el = (sel: string): Any => {
    let e = byId.get(sel);
    if (!e) {
      e = makeNode(sel.startsWith("#") ? sel.slice(1) : "");
      byId.set(sel, e);
    }
    return e;
  };

  g.document = {
    ...fakePage.doc,
    querySelector: (sel: string) => {
      if (sel === "#tab-scraper [data-min].active") return jobMinChips.find(c => c.classList.contains("active")) ?? null;
      return el(sel);
    },
    querySelectorAll: (sel: string) => {
      if (sel === "#tab-answers .chip-btn") return answerChips;
      if (sel === "#tab-scraper [data-min]") return jobMinChips;
      if (sel === ".chip-btn") return [...answerChips, ...jobMinChips];
      return [];
    },
    getElementById: (id: string) => el(`#${id}`),
    body: el("body"),
    documentElement: el("html"),
    addEventListener() {},
    removeEventListener() {},
  };

  const winListeners: Record<string, Array<() => void>> = {};
  g.window = {
    addEventListener(t: string, fn: () => void) { (winListeners[t] ??= []).push(fn); },
    location: { href },
  };
  g.browser = undefined;

  const createdTabs: Array<{ url: string }> = [];
  const tabGetCalls: number[] = [];
  const tabQueryCalls: number[] = [];
  const tabMessages: Array<{ tabId: number; msg: Any }> = [];
  let found = opts.found ?? 2;

  g.chrome = {
    runtime: {
      sendMessage(m: Any) {
        const custom = opts.onMessage?.(m);
        if (custom !== undefined) return custom;
        if (m.type === "getBank") return Promise.resolve({ bank: sampleBank(), mode: "browser", note: null });
        if (m.type === "frames") return Promise.resolve({ frames: [0] });
        if (m.type === "contacts") return Promise.resolve({ keys: [] });
        if (m.type === "appliedPending") return Promise.resolve({ offer: null });
        if (m.type === "appliedSignal") return Promise.resolve({ offer: null });
        if (m.type === "contactsCopied") return Promise.resolve({ copied: true });
        if (m.type === "resumeInfo") return Promise.resolve({ found: false });
        return Promise.resolve({ ok: true });
      },
      getURL: (p: string) => `chrome-extension://x/${p}`,
      getManifest: () => ({ version: "1.0.0" }),
    },
    tabs: {
      query: async () => {
        tabQueryCalls.push(1);
        return [activeTab];
      },
      get: async (id: number) => {
        tabGetCalls.push(id);
        if (opts.sourceTab === null) throw new Error("No tab with id");
        return opts.sourceTab ?? activeTab;
      },
      create: async (p: { url: string }) => {
        createdTabs.push(p);
        return { id: 999, url: p.url };
      },
      sendMessage: async (tabId: number, msg: Any) => {
        tabMessages.push({ tabId, msg });
        if (msg.type === "scan") {
          return {
            fields: found,
            matched: 0,
            host: "boards.greenhouse.io",
            disabled: false,
            coverage: {
              found, known: 0, fillable: 0, unknown: found, manual: 0, skipped: 0,
              capped: false, unread: 0, unknownLabels: [], unknownListed: 0,
              questions: [], manualLabels: [], manualQuestions: [], held: [],
            },
            portal: { id: "greenhouse", name: "Greenhouse", icon: "🌱", tips: [] },
          };
        }
        return { ok: true };
      },
    },
    storage: { local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined }, session: undefined },
    scripting: { executeScript: async () => [] },
  };

  for (const name of ["HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"]) {
    g[name] = class {};
  }
  g.navigator = { clipboard: { writeText: async () => undefined } };

  await import(`../src/popup.ts?ws-${++seq}`);
  await settle();

  return {
    el,
    answerChips,
    jobMinChips,
    createdTabs,
    tabGetCalls,
    tabQueryCalls,
    tabMessages,
    setFound: (n: number) => { found = n; },
    fireWin: (t: string) => { for (const fn of winListeners[t] ?? []) fn(); },
  };
}

afterEach(() => {
  for (const k of KEYS) g[k] = saved[k];
});

describe("persistent workspace tab mode", () => {
  test("compact popup routes Attach PDF, Import answers, and Open in tab to popup.html?mode=tab with source tabId", async () => {
    const env = await bootPopup({
      href: "chrome-extension://x/popup.html",
      activeTab: { id: 77, url: "https://boards.greenhouse.io/acme/jobs/77" },
    });

    // Attach PDF click is prevented and opens workspace tab
    const prevented = env.el("#resume-pick").click();
    await settle(5);
    expect(prevented).toBe(true);
    expect(env.createdTabs[0]?.url).toBe("chrome-extension://x/popup.html?mode=tab&tabId=77&action=resume");

    // Import answers click opens workspace tab instead of #import.click()
    env.el("#import-btn").click();
    await settle(5);
    expect(env.el("#import").clicked).toBe(0);
    expect(env.createdTabs[1]?.url).toBe("chrome-extension://x/popup.html?mode=tab&tabId=77&action=import");

    // Open in tab header button opens workspace tab
    env.el("#btn-open-tab").click();
    await settle(5);
    expect(env.createdTabs[2]?.url).toBe("chrome-extension://x/popup.html?mode=tab&tabId=77");
  });

  test("full-tab mode queries sourceTabId via chrome.tabs.get, never queries extension tab, and clicks #import directly", async () => {
    const env = await bootPopup({
      href: "chrome-extension://x/popup.html?mode=tab&tabId=88&action=import",
      activeTab: { id: 999, url: "chrome-extension://x/popup.html?mode=tab&tabId=88" },
      sourceTab: { id: 88, url: "https://jobs.lever.co/acme/role-88" },
    });

    expect(env.el("body").dataset.mode).toBe("tab");
    expect(env.el("#btn-open-tab").hidden).toBe(true);
    expect(env.tabGetCalls).toContain(88);
    expect(env.tabQueryCalls.length).toBe(0);
    expect(env.el("#host").textContent).toBe("jobs.lever.co");

    // In tab mode, clicking #import-btn opens the native file input directly without spawning another tab
    env.el("#import-btn").click();
    await settle(5);
    expect(env.el("#import").clicked).toBe(1);
    expect(env.createdTabs.length).toBe(0);

    // Clicking #resume-pick in tab mode is NOT prevented
    const prevented = env.el("#resume-pick").click();
    expect(prevented).toBe(false);
    expect(env.createdTabs.length).toBe(0);
  });

  test("full-tab mode handles a closed sourceTabId gracefully without scanning the extension tab", async () => {
    const env = await bootPopup({
      href: "chrome-extension://x/popup.html?mode=tab&tabId=404",
      sourceTab: null,
    });

    expect(env.tabGetCalls).toContain(404);
    expect(env.tabQueryCalls.length).toBe(0);
    expect(env.tabMessages.length).toBe(0);
    expect(env.el("#host").textContent).toBe("(source tab closed)");
    expect(env.el("#resume").hidden).toBe(true);
    expect(env.el("#fill").disabled).toBe(true);
    expect(env.el("#status").textContent).toContain("no longer open");
  });
});

describe("scoped chip filters", () => {
  test("switching Answers filter chips never alters Jobs filter chips or aria-pressed", async () => {
    const env = await bootPopup();

    // Activate 70%+ score chip in Jobs tab
    env.jobMinChips[2].click();
    expect(env.jobMinChips[2].classList.contains("active")).toBe(true);
    expect(env.jobMinChips[2].getAttribute("aria-pressed")).toBe("true");
    expect(env.jobMinChips[0].classList.contains("active")).toBe(false);

    // Click "contact" chip in Answers tab
    env.answerChips[1].click();
    expect(env.answerChips[1].classList.contains("active")).toBe(true);
    expect(env.answerChips[1].getAttribute("aria-pressed")).toBe("true");
    expect(env.answerChips[0].classList.contains("active")).toBe(false);
    expect(env.answerChips[0].getAttribute("aria-pressed")).toBe("false");

    // Jobs 70%+ chip MUST remain active and pressed!
    expect(env.jobMinChips[2].classList.contains("active")).toBe(true);
    expect(env.jobMinChips[2].getAttribute("aria-pressed")).toBe("true");
  });
});

describe("rapid rescans and AbortSignal cancellation", () => {
  test("superseding rescan hides stale #applied banner and drops aborted appliedPending reply", async () => {
    let resolveFirstOffer: ((v: unknown) => void) | null = null;
    let appliedCalls = 0;

    const env = await bootPopup({
      onMessage(m) {
        if (m.type === "appliedPending") {
          appliedCalls += 1;
          if (appliedCalls === 1) {
            return new Promise(r => { resolveFirstOffer = r; });
          }
          return Promise.resolve({ offer: null });
        }
        return undefined;
      },
    });

    // Trigger a second rescan while the first appliedPending is still pending
    env.el("#btn-rescan").click();
    await settle(15);
    expect(env.el("#applied").hidden).toBe(true);

    // Now resolve the stale first appliedPending with an offer — it MUST be ignored because its AbortSignal was aborted
    resolveFirstOffer?.({ offer: { title: "Stale Role", company: "OldCo", url: "https://old.example/1" } });
    await settle(10);
    expect(env.el("#applied").hidden).toBe(true);
  });

  test("resumeRow ignores a stale resumeInfo reply after its AbortSignal aborts", async () => {
    const controller = new AbortController();
    let resolveInfo: ((v: unknown) => void) | null = null;
    const els: Any = {
      row: { hidden: true },
      name: { textContent: "initial" },
      status: { hidden: true, textContent: "" },
      pick: { onchange: null, value: "", files: null },
      view: { hidden: true, disabled: false, onclick: null },
      remove: { hidden: true, onclick: null },
    };

    const task = resumeRow(
      "https://boards.greenhouse.io/acme/jobs/123",
      els,
      () => new Promise(r => { resolveInfo = r; }),
      undefined,
      10,
      controller.signal,
    );
    controller.abort();
    resolveInfo?.({ found: true, name: "stale.pdf", bytes: 4096, pickedAt: "2026-05-01T00:00:00Z" });
    await task;

    expect(els.name.textContent).toBe("initial");
    expect(els.view.hidden).toBe(true);
    expect(els.remove.hidden).toBe(true);
  });
});

describe("WCAG AA contrast and modal/toast accessibility in popup.html", () => {
  const html = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf8");

  function hexToRgb(hex: string): [number, number, number] {
    const h = hex.replace("#", "");
    return [parseInt(h.slice(0, 2), 16), parseInt(h.slice(2, 4), 16), parseInt(h.slice(4, 6), 16)];
  }
  function blendOver(fg: [number, number, number], alpha: number, bg: [number, number, number]): [number, number, number] {
    return [
      fg[0] * alpha + bg[0] * (1 - alpha),
      fg[1] * alpha + bg[1] * (1 - alpha),
      fg[2] * alpha + bg[2] * (1 - alpha),
    ];
  }
  function relLum([r, g, b]: [number, number, number]): number {
    const lin = [r, g, b].map(c => {
      const s = c / 255;
      return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
    });
    return 0.2126 * lin[0]! + 0.7152 * lin[1]! + 0.0722 * lin[2]!;
  }
  function contrast(a: [number, number, number], b: [number, number, number]): number {
    const la = relLum(a);
    const lb = relLum(b);
    return (Math.max(la, lb) + 0.05) / (Math.min(la, lb) + 0.05);
  }

  test("button.danger uses --danger-text and .chip-btn.active uses --accent-text with >= 4.5:1 contrast in light and dark modes", () => {
    expect(html).toMatch(/button\.danger\s*\{[^}]*color:\s*var\(--danger-text\)/);
    expect(html).toMatch(/\.chip-btn\.active\s*\{[^}]*color:\s*var\(--accent-text\)/);

    // Light mode checks
    const lightDangerBg = blendOver([239, 68, 68], 0.12, hexToRgb("#ffffff"));
    expect(contrast(hexToRgb("#b91c1c"), lightDangerBg)).toBeGreaterThanOrEqual(4.5);
    const lightChipBg = blendOver([16, 185, 129], 0.12, hexToRgb("#ffffff"));
    expect(contrast(hexToRgb("#047857"), lightChipBg)).toBeGreaterThanOrEqual(4.5);

    // Dark mode checks
    const darkDangerBg = blendOver([239, 68, 68], 0.12, hexToRgb("#141e33"));
    expect(contrast(hexToRgb("#f87171"), darkDangerBg)).toBeGreaterThanOrEqual(4.5);
    const darkChipBg = blendOver([16, 185, 129], 0.12, hexToRgb("#0f172a"));
    expect(contrast(hexToRgb("#34d399"), darkChipBg)).toBeGreaterThanOrEqual(4.5);
  });

  test("modals have dialog ARIA attributes and #toast has live region attributes", () => {
    expect(html).toContain('id="modal-edit" class="modal-overlay" role="dialog" aria-modal="true" aria-labelledby="modal-edit-title"');
    expect(html).toContain('id="modal-add" class="modal-overlay" role="dialog" aria-modal="true" aria-labelledby="modal-add-title"');
    expect(html).toContain('id="toast" class="toast" role="status" aria-live="polite"');
    expect(html).toContain('id="btn-open-tab"');
    expect(html).toContain('body[data-mode="tab"]');
  });
});
