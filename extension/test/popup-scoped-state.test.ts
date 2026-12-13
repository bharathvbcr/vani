import { afterEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { type Answer, type Bank, emptyBank } from "../src/types";
import { createFakePage } from "./fakepage";

type Any = any; // eslint-disable-line @typescript-eslint/no-explicit-any
const g = globalThis as Record<string, unknown>;
const KEYS = ["chrome", "document", "window", "browser", "navigator", "HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"];
const saved: Record<string, unknown> = Object.fromEntries(KEYS.map(k => [k, g[k]]));

const popupHtml = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf8");
const pickerHtml = readFileSync(join(import.meta.dir, "../static/picker.html"), "utf8");

/** Compute WCAG 2.1 relative luminance for an sRGB triple (0-255). */
function luminance(r: number, gCol: number, b: number): number {
  const lin = (c: number) => {
    const s = c / 255;
    return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * lin(r) + 0.7152 * lin(gCol) + 0.0722 * lin(b);
}

function hexToRgb(hex: string): [number, number, number] {
  const clean = hex.replace("#", "");
  const full = clean.length === 3 ? clean.split("").map(c => c + c).join("") : clean;
  return [parseInt(full.slice(0, 2), 16), parseInt(full.slice(2, 4), 16), parseInt(full.slice(4, 6), 16)];
}

function alphaBlend(fg: [number, number, number], alpha: number, bg: [number, number, number]): [number, number, number] {
  return [
    Math.round(fg[0] * alpha + bg[0] * (1 - alpha)),
    Math.round(fg[1] * alpha + bg[1] * (1 - alpha)),
    Math.round(fg[2] * alpha + bg[2] * (1 - alpha)),
  ];
}

function contrastRatio(a: [number, number, number], b: [number, number, number]): number {
  const l1 = luminance(a[0], a[1], a[2]);
  const l2 = luminance(b[0], b[1], b[2]);
  return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
}

function answer(key: string): Answer {
  return { key, labels: [key], kind: "text", value: ["val"], sensitivity: "standard", signatures: [], uses: 0, fills: 0, updatedAt: "2026-05-01T00:00:00Z", review: false };
}

function bankOf(...keys: string[]): Bank {
  const b = emptyBank();
  for (const k of keys) b.answers[k] = answer(k);
  return b;
}

const settle = async (n = 25): Promise<void> => { for (let i = 0; i < n; i++) await new Promise(r => setTimeout(r, 1)); };
let boots = 0;

function makeChip(attrs: Record<string, string>, active = false) {
  const classes = new Set<string>(active ? ["chip-btn", "active"] : ["chip-btn"]);
  const attrMap = new Map<string, string>(Object.entries(attrs));
  const dataset: Record<string, string> = {};
  for (const [k, v] of Object.entries(attrs)) {
    if (k.startsWith("data-")) dataset[k.slice(5)] = v;
  }
  return {
    dataset,
    onclick: null as (() => void) | null,
    classList: {
      toggle(c: string, force?: boolean) {
        const on = force === undefined ? !classes.has(c) : force;
        if (on) classes.add(c); else classes.delete(c);
        return on;
      },
      contains: (c: string) => classes.has(c),
    },
    setAttribute(k: string, v: string) { attrMap.set(k, v); },
    getAttribute(k: string) { return attrMap.get(k) ?? null; },
  };
}

async function bootPopup(opts?: {
  onAppliedPending?: (tabId: number) => Promise<unknown>;
  onAppliedMark?: (msg: Any) => Promise<unknown>;
  onAppliedDismiss?: (msg: Any) => Promise<unknown>;
  onResumeInfo?: (url: string) => Promise<unknown>;
  onScan?: () => Promise<unknown>;
  tabs?: Array<{ id: number; url: string }>;
}) {
  const fakePage = createFakePage("https://boards.greenhouse.io/acme/jobs/1", [], null);
  const byId = new Map<string, Any>();
  let activeEl: Any = null;
  const dialogs: Any[] = [];
  const el = (sel: string): Any => {
    let e = byId.get(sel);
    if (!e) {
      e = fakePage.doc.createElement("div");
      e.value = "";
      e.checked = false;
      e.disabled = false;
      e.hidden = sel === "#modal-edit" || sel === "#modal-add" || sel === "#applied";
      e.focus = () => { activeEl = e; };
      e.isConnected = true;
      if (sel === "#modal-edit" || sel === "#modal-add" || sel === "#modal-confirm") {
        // A native <dialog>: showModal()/close() toggle open; the browser fires "cancel" on Escape.
        const dl = new Map<string, Array<(ev: Any) => void>>();
        e.open = false;
        e.addEventListener = (t: string, fn: (ev: Any) => void) => { (dl.get(t) ?? dl.set(t, []).get(t)!).push(fn); };
        e.removeEventListener = (t: string, fn: (ev: Any) => void) => { dl.set(t, (dl.get(t) ?? []).filter(f => f !== fn)); };
        e.fire = (t: string, ev: Any) => { for (const fn of [...(dl.get(t) ?? [])]) fn(ev); };
        e.showModal = () => { e.open = true; e.hidden = false; };
        e.close = () => { e.open = false; e.hidden = true; };
        dialogs.push(e);
      }
      byId.set(sel, e);
    }
    return e;
  };

  const answerChips = [
    makeChip({ "data-filter": "all", "aria-pressed": "true" }, true),
    makeChip({ "data-filter": "contact", "aria-pressed": "false" }, false),
    makeChip({ "data-filter": "work", "aria-pressed": "false" }, false),
  ];
  const scraperChips = [
    makeChip({ "data-min": "0", "aria-pressed": "false" }, false),
    makeChip({ "data-min": "70", "aria-pressed": "true" }, true),
  ];

  // Focusable items inside #modal-add
  const addClose = el("#modal-add-close");
  const addLabel = el("#add-label");
  const addValue = el("#add-value");
  const addSave = el("#modal-add-save");
  const addModal = el("#modal-add");
  addModal.querySelectorAll = () => [addClose, addLabel, addValue, addSave];

  const editClose = el("#modal-edit-close");
  const editValue = el("#edit-value");
  const editSave = el("#modal-edit-save");
  const editModal = el("#modal-edit");
  editModal.querySelectorAll = () => [editClose, editValue, editSave];

  const docObj: Any = {
    ...fakePage.doc,
    get activeElement() { return activeEl; },
    querySelector: (sel: string) => {
      if (sel === "#tab-scraper [data-min].active") return scraperChips.find(c => c.classList.contains("active")) ?? null;
      return el(sel);
    },
    querySelectorAll: (sel: string) => {
      if (sel === "#tab-answers .chip-btn") return answerChips;
      if (sel === ".chip-btn") return [...scraperChips, ...answerChips];
      if (sel === "#tab-scraper [data-min]") return scraperChips;
      return [];
    },
    getElementById: (id: string) => el(`#${id}`),
    body: el("body"),
    documentElement: el("html"),
    addEventListener() {},
  };
  g.document = docObj;

  const keyListeners: Array<(e: Any) => void> = [];
  const winListeners: Record<string, Array<(e?: Any) => void>> = {};
  g.window = {
    addEventListener(t: string, fn: (e?: Any) => void) {
      if (t === "keydown") keyListeners.push(fn);
      (winListeners[t] ??= []).push(fn);
    },
    location: { href: "chrome-extension://x/popup.html" },
  };
  g.browser = undefined;

  let tabIndex = 0;
  const tabList = opts?.tabs ?? [{ id: 1, url: "https://boards.greenhouse.io/acme/jobs/1" }];
  let currentTab = tabList[0]!;
  const createdTabs: string[] = [];
  let holdFill: ((v: unknown) => void) | null = null;
  let holdingFill = false;

  const defaultScan = {
    fields: 2, matched: 0, host: "boards.greenhouse.io", disabled: false,
    coverage: { found: 2, known: 0, fillable: 0, unknown: 2, manual: 0, skipped: 0, capped: false, unread: 0, unknownLabels: ["Q1"], unknownListed: 1, questions: [], manualLabels: [], manualQuestions: [], held: [] },
    portal: { id: "general", name: "General", badge: "", isJobBoard: false },
  };

  g.chrome = {
    runtime: {
      sendMessage(m: Any) {
        if (m.type === "getBank") return Promise.resolve({ bank: bankOf("city", "email"), mode: "mac-app" });
        if (m.type === "contacts") return Promise.resolve({ keys: [] });
        if (m.type === "frames") return Promise.resolve({ frames: [0] });
        if (m.type === "appliedPending") return opts?.onAppliedPending ? opts.onAppliedPending(m.tabId) : Promise.resolve({ offer: null });
        if (m.type === "appliedSignal") return Promise.resolve({ offer: null });
        if (m.type === "appliedMark" && opts?.onAppliedMark) return opts.onAppliedMark(m);
        if (m.type === "appliedDismiss" && opts?.onAppliedDismiss) return opts.onAppliedDismiss(m);
        if (m.type === "resumeInfo") return opts?.onResumeInfo ? opts.onResumeInfo(m.url) : Promise.resolve({ found: false });
        if (m.type === "fillRun" && holdingFill) return new Promise(r => { holdFill = r; });
        return Promise.resolve({ ok: true, answered: [], failed: [] });
      },
      getURL: (p: string) => "chrome-extension://x/" + p,
      getManifest: () => ({ version: "1.0.0" }),
    },
    tabs: {
      create: async ({ url }: { url: string }) => { createdTabs.push(url); return { id: 99, url }; },
      query: async () => [currentTab],
      sendMessage: async (_id: number, m: Any) => {
        if (m.type === "scan") return opts?.onScan ? opts.onScan() : defaultScan;
        return { ok: true };
      },
    },
    storage: { local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined }, session: undefined },
    scripting: { executeScript: async () => [] },
  };
  for (const name of ["HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"]) g[name] = class {};
  g.navigator = { clipboard: { writeText: async () => undefined } };

  await import(`../src/popup.ts?scoped-${++boots}`);
  await settle();

  return {
    el,
    answerChips,
    scraperChips,
    createdTabs,
    setTab(t: { id: number; url: string }) { currentTab = t; tabIndex++; },
    getActiveElement: () => activeEl,
    setActiveElement: (e: Any) => { activeEl = e; },
    dispatchKey(key: string, shiftKey = false) {
      let prevented = false;
      const ev = { key, code: key, shiftKey, altKey: false, preventDefault() { prevented = true; } };
      for (const fn of keyListeners) fn(ev);
      // Keys reach an open modal dialog first: Tab as keydown on the dialog, Escape as its "cancel" event.
      for (const d of dialogs) {
        if (!d.open) continue;
        d.fire(key === "Escape" ? "cancel" : "keydown", ev);
      }
      return prevented;
    },
    holdFill() { holdingFill = true; },
    releaseFill() { holdingFill = false; holdFill?.({ answered: [], failed: [] }); holdFill = null; },
    tabIndex: () => tabIndex,
  };
}

afterEach(() => { for (const k of KEYS) g[k] = saved[k]; });

describe("scoped popup filter chips", () => {
  test("clicking an Answers chip updates aria-pressed and leaves Jobs tab [data-min].active untouched", async () => {
    const env = await bootPopup();
    expect(env.scraperChips[1]!.classList.contains("active")).toBe(true);
    expect(env.answerChips[0]!.getAttribute("aria-pressed")).toBe("true");
    expect(env.answerChips[1]!.getAttribute("aria-pressed")).toBe("false");

    env.answerChips[1]!.onclick!();

    expect(env.answerChips[0]!.classList.contains("active")).toBe(false);
    expect(env.answerChips[0]!.getAttribute("aria-pressed")).toBe("false");
    expect(env.answerChips[1]!.classList.contains("active")).toBe(true);
    expect(env.answerChips[1]!.getAttribute("aria-pressed")).toBe("true");
    // Jobs tab 70%+ chip remains active
    expect(env.scraperChips[1]!.classList.contains("active")).toBe(true);
    expect(env.scraperChips[1]!.getAttribute("aria-pressed")).toBe("true");
  });
});

describe("rescan sequence guards for appliedRow and resumeRow", () => {
  test("rapid rescans across tabs hide stale #applied banners and ignore late replies from older scans", async () => {
    const pendingResolvers = new Map<number, (v: unknown) => void>();
    const env = await bootPopup({
      onAppliedPending: tabId => new Promise(r => { pendingResolvers.set(tabId, r); }),
    });

    // Tab 1 is still pending; switch to tab 2 and rescan
    env.setTab({ id: 2, url: "https://boards.greenhouse.io/beta/jobs/2" });
    env.el("#btn-rescan").onclick();
    await settle();

    // Tab 2 resolves with no offer -> #applied stays hidden
    pendingResolvers.get(2)?.({ offer: null });
    await settle();
    expect(env.el("#applied").hidden).toBe(true);

    // Now tab 1's older appliedPending resolves late with an offer -> must be dropped!
    pendingResolvers.get(1)?.({ offer: { key: "k1", company: "Acme", title: "Old Job" }, token: "1:k1" });
    await settle();
    expect(env.el("#applied").hidden).toBe(true);
  });

  test("appliedRow sends token and key on Mark Applied and refreshes the row on stale_offer", async () => {
    const first = { offer: { key: "gh:acme:1", company: "Acme", title: "Old Role" }, token: "1:gh:acme:1" };
    const second = { offer: { key: "lv:beta:2", company: "Beta", title: "New Role" }, token: "2:lv:beta:2" };
    let current = first;
    const marks: Any[] = [];
    const env = await bootPopup({
      onAppliedPending: async () => current,
      onAppliedMark: async m => {
        marks.push(m);
        if (m.token !== current.token) return { error: "this offer is no longer active", code: "stale_offer" };
        return { ok: true, offer: current.offer };
      },
    });
    expect(env.el("#applied").hidden).toBe(false);
    expect(env.el("#applied-text").textContent).toContain("Old Role");

    // Background moves to a newer offer before the user clicks Mark Applied on the stale popup row.
    current = second;
    await env.el("#applied-yes").onclick();
    await settle();
    expect(marks[0]).toEqual({ type: "appliedMark", tabId: 1, token: first.token, key: first.offer.key });
    expect(env.el("#applied").hidden).toBe(false);
    expect(env.el("#applied-text").textContent).toContain("New Role");

    // Clicking Mark Applied now sends the fresh token and succeeds.
    await env.el("#applied-yes").onclick();
    await settle();
    expect(marks[1]).toEqual({ type: "appliedMark", tabId: 1, token: second.token, key: second.offer.key });
    expect(env.el("#applied-text").textContent).toContain("Marked");
  });
});

describe("busy() disabled-state preservation", () => {
  test("completing Fill after a rescan finds no form leaves #fill disabled", async () => {
    let foundFields = 2;
    const env = await bootPopup({
      onScan: async () => ({
        fields: foundFields, matched: 0, host: "boards.greenhouse.io", disabled: false,
        coverage: { found: foundFields, known: 0, fillable: 0, unknown: foundFields, manual: 0, skipped: 0, capped: false, unread: 0, unknownLabels: [], unknownListed: 0, questions: [], manualLabels: [], manualQuestions: [], held: [] },
        portal: { id: "general", name: "General", badge: "", isJobBoard: false },
      }),
    });

    expect(env.el("#fill").disabled).toBe(false);
    env.holdFill();
    const fillPromise = env.el("#fill").onclick();
    await settle();
    expect(env.el("#fill").disabled).toBe(true);

    // While Fill is running, page changes to have no form and rescan updates formFound = false
    foundFields = 0;
    env.el("#btn-rescan").onclick();
    await settle();
    expect(env.el("#fill").disabled).toBe(true);

    // Now Fill finishes: busy()'s restore must keep #fill disabled because formFound is false!
    env.releaseFill();
    await fillPromise;
    await settle();
    expect(env.el("#fill").disabled).toBe(true);
  });
});

describe("modal accessibility and keyboard management", () => {
  test("#modal-edit, #modal-add, and #toast declare required ARIA attributes in popup.html", () => {
    expect(popupHtml).toContain('<dialog id="modal-edit" class="modal-overlay" aria-modal="true" aria-labelledby="modal-edit-title"');
    expect(popupHtml).toContain('id="modal-edit-title"');
    expect(popupHtml).toContain('<dialog id="modal-add" class="modal-overlay" aria-modal="true" aria-labelledby="modal-add-title"');
    expect(popupHtml).toContain('id="modal-add-title"');
    expect(popupHtml).toContain('id="toast" class="toast" role="status" aria-live="polite"');
  });

  test("Tab traps focus inside #modal-add, Escape closes it, and focus returns to the triggering button", async () => {
    const env = await bootPopup();
    const addBtn = env.el("#add-btn");
    env.setActiveElement(addBtn);

    addBtn.onclick();
    expect(env.el("#modal-add").open).toBe(true);
    expect(env.getActiveElement()).toBe(env.el("#add-label"));

    // Move to last focusable element and press Tab -> wraps to first
    env.setActiveElement(env.el("#modal-add-save"));
    expect(env.dispatchKey("Tab", false)).toBe(true);
    expect(env.getActiveElement()).toBe(env.el("#modal-add-close"));

    // Shift+Tab from first -> wraps to last
    expect(env.dispatchKey("Tab", true)).toBe(true);
    expect(env.getActiveElement()).toBe(env.el("#modal-add-save"));

    // Escape closes modal and restores focus to #add-btn
    expect(env.dispatchKey("Escape", false)).toBe(true);
    expect(env.el("#modal-add").open).toBe(false);
    expect(env.getActiveElement()).toBe(addBtn);
  });
});

describe("WCAG AA contrast (>= 4.5:1) for button.danger and .chip-btn.active", () => {
  test("popup.html uses --danger-text for button.danger and --accent-text for .chip-btn.active", () => {
    expect(popupHtml).toMatch(/button\.danger\s*\{[^}]*color:\s*var\(--danger-text\)/);
    expect(popupHtml).toMatch(/\.chip-btn\.active\s*\{[^}]*color:\s*var\(--accent-text\)/);
    expect(pickerHtml).toMatch(/button\.danger\s*\{[^}]*color:\s*var\(--danger-text\)/);
  });

  test("computed contrast ratios meet WCAG AA 4.5:1 in both light and dark modes", () => {
    // Light mode: --bg #ffffff, --danger-bg rgba(239,68,68,0.12), --danger-text #b91c1c
    const lightDangerBg = alphaBlend([239, 68, 68], 0.12, hexToRgb("#ffffff"));
    const lightDangerText = hexToRgb("#b91c1c");
    expect(contrastRatio(lightDangerText, lightDangerBg)).toBeGreaterThanOrEqual(4.5);

    // Dark mode: --surface-card #141e33, --danger-bg rgba(239,68,68,0.12), --danger-text #f87171
    const darkDangerBg = alphaBlend([239, 68, 68], 0.12, hexToRgb("#141e33"));
    const darkDangerText = hexToRgb("#f87171");
    expect(contrastRatio(darkDangerText, darkDangerBg)).toBeGreaterThanOrEqual(4.5);

    // Hover danger (light & dark): #ffffff on --danger-hover #b91c1c
    expect(contrastRatio(hexToRgb("#ffffff"), hexToRgb("#b91c1c"))).toBeGreaterThanOrEqual(4.5);

    // Light mode active chip: --ok-bg rgba(16,185,129,0.12) over #ffffff, --accent-text #047857
    const lightChipBg = alphaBlend([16, 185, 129], 0.12, hexToRgb("#ffffff"));
    const lightChipText = hexToRgb("#047857");
    expect(contrastRatio(lightChipText, lightChipBg)).toBeGreaterThanOrEqual(4.5);

    // Dark mode active chip: --ok-bg rgba(16,185,129,0.12) over #0f172a, --accent-text #34d399
    const darkChipBg = alphaBlend([16, 185, 129], 0.12, hexToRgb("#0f172a"));
    const darkChipText = hexToRgb("#34d399");
    expect(contrastRatio(darkChipText, darkChipBg)).toBeGreaterThanOrEqual(4.5);
  });
});
