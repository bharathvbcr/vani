// Runtime and structural tests for popup focus handoff, overflow-aware tabindex, and Shadow DOM observer cleanup.
import { afterEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { PAGE_CSS } from "../src/pageui";
import { type Bank, emptyBank } from "../src/types";
import { createFakePage } from "./fakepage";

type Any = any; // eslint-disable-line @typescript-eslint/no-explicit-any
const g = globalThis as Record<string, unknown>;
const KEYS = [
  "chrome", "document", "window", "browser", "navigator", "confirm", "ResizeObserver",
  "HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement",
];
const saved: Record<string, unknown> = Object.fromEntries(KEYS.map(k => [k, g[k]]));
const PAGE = "https://jobs.example/role/9001";
const settle = async (n = 25): Promise<void> => { for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1)); };
let boots = 0;

interface MockROInstance {
  cb: ResizeObserverCallback;
  observed: Element[];
  disconnected: boolean;
  trigger: () => void;
}

interface Env {
  el: (sel: string) => Any;
  tabs: Any[];
  panes: Any[];
  observers: MockROInstance[];
  firePagehide: () => void;
  setScanReply: (reply: Record<string, unknown>) => void;
  setHandler: (type: string, fn: (m: Record<string, unknown>) => Promise<unknown>) => void;
}

async function boot(initialBank: Bank = emptyBank()): Promise<Env> {
  const fakePage = createFakePage(PAGE, [], null);
  const byId = new Map<string, Any>();
  const observers: MockROInstance[] = [];

  class MockResizeObserver {
    inst: MockROInstance;
    constructor(cb: ResizeObserverCallback) {
      this.inst = {
        cb,
        observed: [],
        disconnected: false,
        trigger: () => {
          if (!this.inst.disconnected) cb([], this as unknown as ResizeObserver);
        },
      };
      observers.push(this.inst);
    }
    observe(target: Element): void { this.inst.observed.push(target); }
    unobserve(target: Element): void { this.inst.observed = this.inst.observed.filter(t => t !== target); }
    disconnect(): void { this.inst.disconnected = true; this.inst.observed = []; }
  }
  g.ResizeObserver = MockResizeObserver;

  const origCreate = fakePage.doc.createElement.bind(fakePage.doc);
  const docCreate = (tag: string): Any => {
    const node = origCreate(tag);
    const classes = new Set<string>();
    node.classList = {
      add(...cs: string[]) { for (const c of cs) classes.add(c); },
      remove(...cs: string[]) { for (const c of cs) classes.delete(c); },
      toggle(c: string, force?: boolean) {
        const next = force !== undefined ? !!force : !classes.has(c);
        if (next) classes.add(c);
        else classes.delete(c);
        return next;
      },
      contains(c: string) { return classes.has(c); },
    };
    node.scrollHeight = 0;
    node.clientHeight = 0;
    node.getRootNode = () => g.document;
    node.focus = function (this: Any) {
      if (this.disabled || this.hidden || this.style?.display === "none") return;
      let cur: Any = this;
      while (cur) {
        if (cur.hidden || cur.style?.display === "none") return;
        if (cur.classList?.contains?.("tab-pane") && !cur.classList?.contains?.("active")) return;
        cur = cur.parentNode;
      }
      (g.document as Any).activeElement = this;
    };
    const origClosest = node.closest?.bind(node);
    node.closest = function (this: Any, sel: string): Any {
      if (sel === "[hidden]") {
        let cur: Any = this;
        while (cur) {
          if (cur.hidden || cur.hasAttribute?.("hidden")) return cur;
          cur = cur.parentNode;
        }
        return null;
      }
      if (sel === ".tab-pane") {
        let cur: Any = this;
        while (cur) {
          if (cur.classList?.contains?.("tab-pane")) return cur;
          cur = cur.parentNode;
        }
        return null;
      }
      return origClosest ? origClosest(sel) : null;
    };
    node.click = function (this: Any) {
      if (typeof this.onclick === "function") this.onclick({});
      for (const fn of this.listeners?.click ?? []) fn({});
    };
    // Simulate real browser behavior: disabling or hiding the focused element blurs to document.body.
    let disabledVal = false;
    Object.defineProperty(node, "disabled", {
      configurable: true,
      get: () => disabledVal,
      set: (v: boolean) => {
        disabledVal = !!v;
        const doc = g.document as Any;
        if (disabledVal && doc?.activeElement === node) doc.activeElement = doc.body;
      },
    });
    let hiddenVal = false;
    Object.defineProperty(node, "hidden", {
      configurable: true,
      get: () => hiddenVal,
      set: (v: boolean) => {
        hiddenVal = !!v;
        if (hiddenVal) node.setAttribute("hidden", "");
        else node.removeAttribute("hidden");
        const doc = g.document as Any;
        if (hiddenVal && doc?.activeElement && node.contains(doc.activeElement)) {
          doc.activeElement = doc.body;
        }
      },
    });
    return node;
  };

  const el = (sel: string): Any => {
    let e = byId.get(sel);
    if (!e) {
      e = docCreate(sel.includes("btn") || sel.startsWith("#applied-") ? "button" : "div");
      if (sel.startsWith("#")) e.id = sel.slice(1);
      e.value = "";
      e.checked = false;
      e.open = false;
      e.showModal = function (this: Any) { this.open = true; this.hidden = false; };
      e.close = function (this: Any) { this.open = false; this.hidden = true; };
      byId.set(sel, e);
    }
    return e;
  };

  // Build realistic parent-child relationships for tabs, panes, Home sections, and banners.
  const tabNames = ["page", "scraper", "basics", "answers", "settings"];
  const tabs: Any[] = [];
  const panes: Any[] = [];
  const nav = docCreate("nav");
  const main = docCreate("main");
  const body = el("body");
  body.append(el("#btn-rescan"), nav, main);

  for (const name of tabNames) {
    const btn = el(`#tab-btn-${name}`);
    btn.classList.add("tab-btn");
    btn.dataset.tab = name;
    if (name === "page") btn.classList.add("active");
    nav.append(btn);
    tabs.push(btn);

    const pane = el(`#tab-${name}`);
    pane.id = `tab-${name}`;
    pane.classList.add("tab-pane");
    pane.setAttribute("role", "tabpanel");
    pane.setAttribute("tabindex", "0");
    if (name === "page") pane.classList.add("active");
    main.append(pane);
    panes.push(pane);
  }

  // Home tab hierarchy
  const tabPage = el("#tab-page");
  const applied = el("#applied");
  applied.append(el("#applied-text"), el("#applied-yes"), el("#applied-no"));
  applied.hidden = true;

  const formView = el("#form-view");
  formView.append(el("#fill"), el("#save"), el("#clear-marks"));
  formView.hidden = true;

  const formExtra = el("#form-extra");
  formExtra.hidden = true;

  const missedCard = el("#missed-card");
  missedCard.style.display = "none";

  const jobArea = el("#job-area");
  jobArea.append(el("#job-details-card"), el("#toggle-job-desc"), el("#job-desc-full"), el("#job-desc-snippet"));
  jobArea.hidden = true;

  const homeEmpty = el("#home-empty-card");
  const homeProfile = el("#home-profile");
  homeProfile.append(el("#btn-profile-next"));
  homeEmpty.append(
    el("#btn-empty-rescan"),
    homeProfile,
    el("#btn-goto-scraper"),
    el("#btn-goto-basics"),
    el("#btn-goto-answers"),
  );
  tabPage.append(applied, formView, homeEmpty, missedCard, jobArea, formExtra);

  // Answers & Settings error banners
  const answersErr = el("#answers-error");
  answersErr.append(el("#answers-error-text"), el("#answers-error-retry"), el("#answers-error-dismiss"));
  answersErr.hidden = true;
  el("#tab-answers").append(answersErr, el("#filter"), el("#add-btn"), el("#answers"));

  const settingsErr = el("#settings-error");
  settingsErr.append(el("#settings-error-text"), el("#settings-error-retry"), el("#settings-error-dismiss"));
  settingsErr.hidden = true;
  el("#tab-settings").append(el("#disabled"), el("#selfid"), settingsErr);

  el("#tab-scraper").append(el("#scrape-page-btn"));

  const querySelector = (sel: string): Any => {
    const tabMatch = /^\.tab-btn\[data-tab="([^"]+)"\]$/.exec(sel);
    if (tabMatch) return tabs.find(t => t.dataset.tab === tabMatch[1]) ?? null;
    if (sel === ".tab-btn.active") return tabs.find(t => t.classList.contains("active")) ?? null;
    if (sel === ".tab-pane.active") return panes.find(p => p.classList.contains("active")) ?? null;
    return el(sel);
  };
  const querySelectorAll = (sel: string): Any[] => {
    if (sel === ".tab-btn") return tabs;
    if (sel === ".tab-pane") return panes;
    return [];
  };

  const windowListeners = new Map<string, Array<(ev: unknown) => void>>();
  g.document = {
    ...fakePage.doc,
    activeElement: body,
    createElement: docCreate,
    querySelector,
    querySelectorAll,
    getElementById: (id: string) => el(`#${id}`),
    body,
    documentElement: el("html"),
    addEventListener() {},
  };
  g.window = {
    addEventListener(type: string, fn: (ev: unknown) => void) {
      windowListeners.set(type, [...(windowListeners.get(type) ?? []), fn]);
    },
    location: { href: "chrome-extension://x/popup.html" },
  };
  g.browser = undefined;
  g.confirm = () => true;

  let scanReply: Record<string, unknown> = {
    fields: 0, matched: 0, host: "jobs.example", disabled: false,
    coverage: { found: 0, known: 0, fillable: 0, unknown: 0, manual: 0, skipped: 0, capped: false, unread: 0, unknownLabels: [], unknownListed: 0, questions: [], manualLabels: [], manualQuestions: [], held: [] },
    portal: { id: "general", name: "General", badge: "", isJobBoard: false },
  };
  const handlers = new Map<string, (m: Record<string, unknown>) => Promise<unknown>>();
  const createdTabs: Array<{ url: string }> = [];
  g.chrome = {
    runtime: {
      sendMessage(m: Record<string, unknown>) {
        const type = String(m.type);
        const custom = handlers.get(type);
        if (custom) return custom(m);
        if (type === "getBank") return Promise.resolve({ bank: initialBank, mode: "mac-app" });
        if (type === "frames") return Promise.resolve({ frames: [0] });
        if (type === "contacts") return Promise.resolve({ keys: [] });
        if (type === "appliedPending") return Promise.resolve({ offer: null });
        if (type === "contactsCopied") return Promise.resolve({ copied: true });
        return Promise.resolve({ ok: true });
      },
      getURL: (p: string) => "chrome-extension://x/" + p,
      getManifest: () => ({ version: "1.0.0" }),
    },
    tabs: {
      query: async () => [{ id: 5, url: PAGE }],
      create: async (p: { url: string }) => { createdTabs.push(p); return { id: 99, url: p.url }; },
      sendMessage: async (_id: number, m: { type: string }) => m.type === "scan" ? scanReply : { ok: true },
    },
    storage: { local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined }, session: undefined },
    scripting: { executeScript: async () => [] },
  };
  for (const name of ["HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"]) {
    g[name] = class {};
  }
  g.navigator = { clipboard: { writeText: async () => undefined } };

  await import(`../src/popup.ts?focus-${++boots}`);
  await settle();

  return {
    el,
    tabs,
    panes,
    observers,
    firePagehide: () => { for (const fn of windowListeners.get("pagehide") ?? []) fn({}); },
    setScanReply: r => { scanReply = r; },
    setHandler: (type, fn) => { handlers.set(type, fn); },
    createdTabs,
  };
}

afterEach(() => {
  for (const k of KEYS) g[k] = saved[k];
});

describe("popup focus handoff across tabs, Home views, rescan, and dismissible banners", () => {
  test("Home quick-action buttons hand off focus to the target tabpanel instead of document.body", async () => {
    const env = await boot();
    const doc = g.document as Any;

    // #btn-goto-basics -> #tab-basics
    env.el("#btn-goto-basics").focus();
    expect(doc.activeElement).toBe(env.el("#btn-goto-basics"));
    env.el("#btn-goto-basics").click();
    expect(doc.activeElement).toBe(env.el("#tab-basics"));
    expect(doc.activeElement).not.toBe(doc.body);

    // Return to Home via tab button, then test #btn-goto-answers -> #tab-answers
    env.el("#tab-btn-page").focus();
    env.el("#tab-btn-page").click();
    expect(doc.activeElement).toBe(env.el("#tab-btn-page"));

    env.el("#btn-goto-answers").focus();
    env.el("#btn-goto-answers").click();
    expect(doc.activeElement).toBe(env.el("#tab-answers"));

    // Return to Home, test #btn-profile-next -> #tab-basics
    env.el("#tab-btn-page").click();
    env.el("#btn-profile-next").hidden = false;
    env.el("#btn-profile-next").dataset.tab = "basics";
    env.el("#btn-profile-next").focus();
    env.el("#btn-profile-next").click();
    expect(doc.activeElement).toBe(env.el("#tab-basics"));

    // Return to Home, test #btn-goto-scraper -> #tab-scraper
    env.el("#tab-btn-page").click();
    env.el("#btn-goto-scraper").focus();
    env.el("#btn-goto-scraper").click();
    expect(doc.activeElement).toBe(env.el("#tab-scraper"));
    await settle();
    env.firePagehide();
  });

  test("arrow-key navigation inside .nav-tabs keeps focus on the target .tab-btn", async () => {
    const env = await boot();
    const doc = g.document as Any;
    const homeTab = env.el("#tab-btn-page");
    const scraperTab = env.el("#tab-btn-scraper");
    homeTab.focus();
    let prevented = false;
    homeTab.onkeydown({ key: "ArrowRight", altKey: false, ctrlKey: false, metaKey: false, preventDefault: () => { prevented = true; } });
    expect(prevented).toBe(true);
    expect(doc.activeElement).toBe(scraperTab);
    expect(env.el("#tab-scraper").classList.contains("active")).toBe(true);
  });

  test("re-scanning from #btn-empty-rescan into a form view never resets focus to document.body", async () => {
    const env = await boot();
    const doc = g.document as Any;

    env.setScanReply({
      fields: 4, matched: 2, host: "jobs.example", disabled: false,
      coverage: { found: 4, known: 2, fillable: 2, unknown: 2, manual: 0, skipped: 0, capped: false, unread: 0, unknownLabels: ["Q1"], unknownListed: 1, questions: [], manualLabels: [], manualQuestions: [], held: [] },
      portal: { id: "greenhouse", name: "Greenhouse", icon: "GH", tips: [], isJobBoard: false, isATS: true },
    });

    const emptyRescan = env.el("#btn-empty-rescan");
    emptyRescan.focus();
    expect(doc.activeElement).toBe(emptyRescan);
    emptyRescan.click();
    // Immediately after click (when emptyRescan becomes disabled), focus must already be inside popup, not body.
    expect(doc.activeElement).not.toBe(doc.body);
    await settle();
    expect(env.el("#home-empty-card").hidden).toBe(true);
    expect(env.el("#form-view").hidden).toBe(false);
    expect(doc.activeElement).toBe(env.el("#tab-page"));
    expect(doc.activeElement).not.toBe(doc.body);
  });

  test("dismissing #applied, #answers-error, and #settings-error restores focus to a visible control or active tabpanel", async () => {
    const env = await boot();
    const doc = g.document as Any;

    // 1. Trigger #applied banner via rescan with an appliedPending offer, then dismiss with #applied-no
    env.setHandler("appliedPending", async () => ({
      offer: { key: "acme:1", company: "Acme", title: "Engineer", url: PAGE },
    }));
    env.el("#btn-rescan").click();
    await settle();
    expect(env.el("#applied").hidden).toBe(false);

    env.el("#applied-no").focus();
    expect(doc.activeElement).toBe(env.el("#applied-no"));
    env.el("#applied-no").click();
    await settle();
    expect(env.el("#applied").hidden).toBe(true);
    expect(doc.activeElement).toBe(env.el("#tab-page"));

    // 2. Trigger #settings-error via failed setSettings mutation, then dismiss with #settings-error-dismiss
    env.el("#tab-btn-settings").click();
    env.setHandler("setSettings", async () => ({ error: "Mac app unreachable" }));
    const selfIdBox = env.el("#selfid");
    selfIdBox.checked = true;
    selfIdBox.onchange();
    await settle();
    expect(env.el("#settings-error").hidden).toBe(false);

    env.el("#settings-error-dismiss").focus();
    expect(doc.activeElement).toBe(env.el("#settings-error-dismiss"));
    env.el("#settings-error-dismiss").click();
    expect(env.el("#settings-error").hidden).toBe(true);
    expect([env.el("#selfid"), env.el("#disabled"), env.el("#tab-settings")]).toContain(doc.activeElement);
    expect(doc.activeElement).not.toBe(doc.body);

    // 3. Trigger #answers-error via failed deleteAnswer mutation, then dismiss with #answers-error-dismiss
    const bankWithAnswer = emptyBank();
    bankWithAnswer.answers["city"] = {
      key: "city", labels: ["City"], kind: "text", value: ["Austin"],
      sensitivity: "standard", signatures: [], uses: 1, fills: 1, updatedAt: "2026-05-01T00:00:00Z", review: false,
    };
    const env2 = await boot(bankWithAnswer);
    const doc2 = g.document as Any;
    env2.el("#tab-btn-answers").click();
    env2.setHandler("deleteAnswer", async () => ({ error: "Mac app unreachable" }));
    const row = env2.el("#answers").kids?.[0];
    const delBtn = row?.kids?.[3]?.kids?.[0]?.kids?.[2];
    expect(delBtn).toBeDefined();
    delBtn.click();
    env2.el("#modal-confirm-ok").click();
    await settle();
    expect(env2.el("#answers-error").hidden).toBe(false);
    env2.el("#answers-error-dismiss").focus();
    expect(doc2.activeElement).toBe(env2.el("#answers-error-dismiss"));
    env2.el("#answers-error-dismiss").click();
    expect(env2.el("#answers-error").hidden).toBe(true);
    expect([env2.el("#filter"), env2.el("#add-btn"), env2.el("#tab-answers")]).toContain(doc2.activeElement);
    expect(doc2.activeElement).not.toBe(doc2.body);
  });
});

describe("popup #job-desc-full overflow-aware tabindex and ResizeObserver cleanup", () => {
  test("toggles tabindex=0, role=region, and aria-label on reveal/overflow and disconnects observer on pagehide", async () => {
    const env = await boot();
    const longDesc = "Detailed engineering role description. ".repeat(12);
    env.setScanReply({
      fields: 0, matched: 0, host: "jobs.example", disabled: false,
      coverage: { found: 0, known: 0, fillable: 0, unknown: 0, manual: 0, skipped: 0, capped: false, unread: 0, unknownLabels: [], unknownListed: 0, questions: [], manualLabels: [], manualQuestions: [], held: [] },
      portal: { id: "greenhouse", name: "Greenhouse", icon: "GH", tips: [], isJobBoard: true, isATS: false },
      job: { title: "Staff Engineer", company: "Acme", description: longDesc },
    });

    env.el("#btn-rescan").click();
    await settle();

    const fullDesc = env.el("#job-desc-full");
    const toggleBtn = env.el("#toggle-job-desc");

    // Collapsed (display: none -> scrollHeight 0, clientHeight 0): no tabindex.
    expect(fullDesc.getAttribute("tabindex")).toBeNull();
    expect(fullDesc.getAttribute("role")).toBeNull();
    expect(fullDesc.getAttribute("aria-label")).toBeNull();

    // Expand with overflowing dimensions -> gains tabindex="0", role="region", aria-label.
    fullDesc.scrollHeight = 420;
    fullDesc.clientHeight = 180;
    toggleBtn.click();
    expect(fullDesc.getAttribute("tabindex")).toBe("0");
    expect(fullDesc.getAttribute("role")).toBe("region");
    expect(fullDesc.getAttribute("aria-label")).toBe("Full job description");

    // ResizeObserver callback when content fits without scrolling -> removes tabindex/role/aria-label.
    expect(env.observers.length).toBeGreaterThanOrEqual(1);
    const ro = env.observers[env.observers.length - 1]!;
    fullDesc.scrollHeight = 140;
    fullDesc.clientHeight = 180;
    ro.trigger();
    expect(fullDesc.getAttribute("tabindex")).toBeNull();
    expect(fullDesc.getAttribute("role")).toBeNull();
    expect(fullDesc.getAttribute("aria-label")).toBeNull();

    // Pagehide disconnects the ResizeObserver.
    expect(ro.disconnected).toBe(false);
    env.firePagehide();
    expect(ro.disconnected).toBe(true);
  });
});

describe("static markup, :focus-visible rules, and Shadow DOM relEl observer lifecycle", () => {
  const popupHtml = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf8");
  const contentSrc = readFileSync(join(import.meta.dir, "../src/content.ts"), "utf8");

  test("all five .tab-pane sections have static tabindex=0 and :focus-visible outline rules", () => {
    for (const id of ["tab-page", "tab-scraper", "tab-basics", "tab-answers", "tab-settings"]) {
      const re = new RegExp(`<section id="${id}"[^>]*class="tab-pane[^"]*"[^>]*role="tabpanel"[^>]*tabindex="0"`);
      expect(popupHtml).toMatch(re);
    }
    expect(popupHtml).toContain(".tab-pane:focus-visible");
    expect(popupHtml).toContain('#job-desc-full[tabindex="0"]:focus-visible');
  });

  test("PAGE_CSS styles focus-visible on scrollable details.card > ul[tabindex=0]", () => {
    expect(PAGE_CSS).toContain('details.card > ul[tabindex="0"]:focus-visible');
  });

  test("content.ts observes relEl ul.u overflow, re-syncs on details toggle, and disconnects on unmount", () => {
    expect(contentSrc).toContain('observeOverflowTabindex(list, "Job relevance details")');
    expect(contentSrc).toContain('relEl.addEventListener("toggle", () => { relOverflow?.sync(); })');
    expect(contentSrc).toContain("function disconnectRelOverflow()");
    const dismissStart = contentSrc.indexOf("function dismissPanel(");
    const dismissEnd = contentSrc.indexOf("function syncBadge(", dismissStart);
    expect(contentSrc.slice(dismissStart, dismissEnd)).toContain("disconnectRelOverflow()");
    const idleStart = contentSrc.indexOf("function destroyIdleUi(");
    const idleEnd = contentSrc.indexOf("function details(", idleStart);
    expect(contentSrc.slice(idleStart, idleEnd)).toContain("disconnectRelOverflow()");
  });

  test("shows #blocked-frames notice when zero fields are found with unscripted cross-origin iframe and opens tab only on click", async () => {
    const env = await boot();
    env.setScanReply({
      fields: 0,
      matched: 0,
      host: "careers.acme.example",
      origin: "https://careers.acme.example",
      disabled: false,
      crossOriginIframes: [{ origin: "https://apply.unlisted-ats.example", url: "https://apply.unlisted-ats.example/form/7" }],
      coverage: { found: 0, known: 0, fillable: 0, unknown: 0, manual: 0, skipped: 0, capped: false, unread: 0, unknownLabels: [], unknownListed: 0, questions: [], manualLabels: [], manualQuestions: [], held: [] },
      portal: { id: "general", name: "Web Page", badge: "Web Page", isJobBoard: false, isATS: false, isMultiStep: false, icon: "", tips: [] },
    });
    env.el("#btn-rescan").click();
    await settle();

    expect(env.el("#blocked-frames").hidden).toBe(false);
    expect(env.el("#blocked-frames-text").textContent).toContain("apply.unlisted-ats.example");
    // Must never auto-open a tab without an explicit click.
    expect(env.createdTabs).toEqual([]);

    const actions = env.el("#blocked-frames-actions");
    expect(actions.children.length).toBe(1);
    const btn = actions.children[0]!;
    expect(btn.textContent).toContain("apply.unlisted-ats.example");
    btn.click();
    expect(env.createdTabs).toEqual([{ url: "https://apply.unlisted-ats.example/form/7" }]);
  });
});
