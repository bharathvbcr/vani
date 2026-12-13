import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { PAGE_CSS } from "../src/pageui";
import { emptyBank } from "../src/types";
import { createFakePage } from "./fakepage";

// The Jobs tab: markup the script binds, and the empty states kept outside the list
// so a render cannot throw them away (they used to live inside #scraper-list).
const html = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf-8");
const popup = readFileSync(join(import.meta.dir, "../src/popup.ts"), "utf-8");
const content = readFileSync(join(import.meta.dir, "../src/content.ts"), "utf-8");
const start = html.indexOf('<section id="tab-scraper"');
const end = html.indexOf('<section id="tab-basics"');
const pane = html.slice(start, end);

describe("Jobs tab", () => {
  test("keeps the controls the script binds, with the scrape label in a span busy() can swap", () => {
    for (const id of [
      "scrape-page-btn", "scraper-save", "scraper-save-search", "export-csv", "export-json",
      "scraper-save-result", "scraper-scope", "scraper-filter", "scraper-remote-only", "scraper-count",
      "scraper-list", "scraper-empty", "scraper-nomatch", "scraper-clear-filters",
    ]) {
      expect(pane).toContain(`id="${id}"`);
    }
    expect(pane).toContain('<span class="lbl">Scrape this page</span>');
    expect(pane).toContain('<span class="lbl">Save to Vani</span>');
    for (const min of ["0", "50", "70", "85"]) expect(pane).toContain(`data-min="${min}"`);
  });

  test("empty states are siblings of the list, and a filtered miss starts hidden", () => {
    expect(pane).toMatch(/id="scraper-list"[^>]*><\/div>\s*<div id="scraper-empty"/);
    expect(pane).toContain('id="scraper-nomatch" class="empty-state" hidden');
    expect(pane).not.toContain("scraper-score-filter");
  });

  test("uses the icon set and no inline style or emoji", () => {
    expect(pane).not.toContain('style="');
    expect(pane.match(/[\u{1F300}-\u{1FAFF}\u{2600}-\u{27BF}]/gu) ?? []).toEqual([]);
    for (const m of pane.matchAll(/<svg class="ico[^"]*"([^>]*)>/g)) expect(m[1]).toContain('aria-hidden="true"');
  });

  test("save and export start disabled, and the score pills come from joblist", () => {
    expect(pane).toMatch(/id="scraper-save"[^>]*disabled/);
    expect(pane).toMatch(/id="export-csv"[^>]*disabled/);
    expect(pane).toMatch(/id="export-json"[^>]*disabled/);
    expect(popup).toContain("selectJobs");
    expect(popup).toContain("jobsToActOn");
    expect(popup).toContain("scorePillText");
    expect(popup).toContain("companyLine(j.company)");
    expect(popup).toContain("copyActionTitle(isHttpUrl(j.url), j.snippet.trim() !== \"\")");
    expect(popup).toContain("saveSendNote");
    expect(popup).toContain("(u, t, f) => window.open(u, t, f)");
    expect(popup).not.toContain("scraper-score-filter");
    expect(popup).not.toContain("% Match");
    expect(popup).toContain('out.textContent = ""');
  });

  test("dealbreakers are not clamped, and only one toolbar button is primary once jobs exist", () => {
    expect(html).not.toMatch(/\.job-fit, \.job-snippet, \.job-flag/);
    expect(html).toContain(".job-flag");
    expect(popup).toContain('scrape.classList.toggle("primary", total === 0)');
  });

  test("the in-page list scrolls the preview and keeps Save on screen", () => {
    const at = content.indexOf("function renderScrapedDrawer(");
    const drawer = content.slice(at, content.indexOf("/** The save row's crawl button", at));
    // The jobs are a list inside a details card; pageui's rule gives that list its height and scroll, and the save row is a sibling after it.
    expect(PAGE_CSS).toContain("details.card > ul { margin: var(--s2) 0 0; padding: var(--s1); list-style: none; max-height: 240px; overflow-y: auto; }");
    expect(drawer).toContain('list.className = "u"');
    expect(drawer).toContain('saveRow.className = "ssave"');
    expect(drawer).toContain("card.append(list, saveRow)");
    expect(drawer).not.toMatch(/saveRow\.append\([^)]*\blist\b/);
    // Only what can be acted on has a pointer: a score badge is plain text, a summary or a button is not.
    expect(PAGE_CSS.split("\n").find(l => l.startsWith(".badge {"))).not.toContain("cursor");
    expect(drawer).toContain("badge(document, scorePillText(j.relevance)");
    expect(drawer).not.toMatch(/scoreBadge|className = `pill/);
    // The panel's own rules (moved from content.ts into pageui's one sheet) start at .extra; the base button rules before it may point.
    const extra = PAGE_CSS.slice(PAGE_CSS.indexOf(".extra {"));
    expect(extra.length).toBeGreaterThan(0);
    expect(PAGE_CSS.indexOf(".extra {")).toBeGreaterThan(0);
    expect(extra).not.toContain("cursor: pointer");
    expect(extra).toContain(".snip, .why, .m, .dr, .sjob, .ssave { user-select: text; }");
    expect(drawer).toContain("drawerSummary(res.jobs.length, shown.length");
    expect(drawer).not.toContain("Math.max(res.totalFound");
    expect(drawer).toContain("companyLine(j.company)");
    expect(drawer).toContain('result.textContent = "Sending..."');
  });

  test("splits Scraped and Find jobs into a two-segment tablist with only filters sticky", () => {
    expect(pane).toContain('<div class="scraper-subtabs" role="tablist" aria-label="Jobs view">');
    expect(pane).toContain('id="scraper-subtab-scraped" class="scraper-subtab active" role="tab" data-scraper-view="scraped" aria-selected="true" aria-controls="scraper-view-scraped" tabindex="0"');
    expect(pane).toContain('id="scraper-subtab-find" class="scraper-subtab" role="tab" data-scraper-view="find" aria-selected="false" aria-controls="scraper-view-find" tabindex="-1"');
    expect(pane).toContain('<div id="scraper-view-scraped" role="tabpanel" aria-labelledby="scraper-subtab-scraped">');
    expect(pane).toContain('<div id="scraper-view-find" role="tabpanel" aria-labelledby="scraper-subtab-find" hidden>');

    const scrapedStart = pane.indexOf('<div id="scraper-view-scraped"');
    const findStart = pane.indexOf('<div id="scraper-view-find"');
    const scrapedView = pane.slice(scrapedStart, findStart);
    const findView = pane.slice(findStart);

    // Sticky .scraper-head holds only filter input, match chips, and count; scrape actions scroll above it.
    const headStart = scrapedView.indexOf('<div class="scraper-head">');
    const listStart = scrapedView.indexOf('<div id="scraper-list"');
    const stickyHead = scrapedView.slice(headStart, listStart);
    expect(stickyHead).toContain('id="scraper-filter"');
    expect(stickyHead).toContain('id="scraper-remote-only"');
    expect(stickyHead).toContain('id="scraper-count"');
    expect(stickyHead).not.toContain('id="scrape-page-btn"');
    expect(stickyHead).not.toContain('id="scraper-scope"');
    expect(stickyHead).not.toContain('id="jobsite-q"');

    // External job-site search lives inside a styled .section-card in the Find jobs sub-view.
    expect(findView).toContain('<div class="section-card jobsite-search" role="group" aria-labelledby="jobsite-head">');
    expect(findView).toContain('id="jobsite-head"');
    expect(findView).toContain('id="jobsite-q"');
    expect(findView).toContain('id="jobsite-loc"');
    for (const site of ["linkedin", "glassdoor", "naukri"]) {
      expect(findView).toContain(`data-jobsite="${site}"`);
    }
  });

  test("scopes 28px search-icon padding to .filter-input-wrap and unifies jobsite input styles", () => {
    const baseSearch = /input\[type=search\]\s*\{([^}]*)\}/.exec(html);
    expect(baseSearch).not.toBeNull();
    expect(baseSearch![1]).not.toContain("28px");

    const wrappedSearch = /\.filter-input-wrap input\[type=search\]\s*\{([^}]*)\}/.exec(html);
    expect(wrappedSearch).not.toBeNull();
    expect(wrappedSearch![1]).toContain("padding-left: 28px");

    const jobsiteInput = /\.jobsite-row input\s*\{([^}]*)\}/.exec(html);
    expect(jobsiteInput).not.toBeNull();
    expect(jobsiteInput![1]).toContain("padding: 6px 8px");
    expect(jobsiteInput![1]).toContain("border-radius: var(--radius-sm)");
    expect(jobsiteInput![1]).toContain("border: 1px solid var(--border)");
    expect(jobsiteInput![1]).toContain("font-size: 12px");
  });

  test("sub-tab switching toggles panels via click and keyboard, and prefill/launch work while Find jobs starts hidden", async () => {
    const g = globalThis as Record<string, unknown>;
    const KEYS = ["chrome", "document", "window", "browser", "navigator", "HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"];
    const saved: Record<string, unknown> = Object.fromEntries(KEYS.map(k => [k, g[k]]));

    try {
      const makeSubtab = (view: string, active: boolean) => {
        const classes = new Set<string>(active ? ["scraper-subtab", "active"] : ["scraper-subtab"]);
        const attrs = new Map<string, string>([
          ["aria-selected", String(active)],
          ["tabindex", active ? "0" : "-1"],
        ]);
        let focused = false;
        return {
          dataset: { scraperView: view },
          onclick: null as (() => void) | null,
          onkeydown: null as ((e: KeyboardEvent) => void) | null,
          focus() { focused = true; },
          get focused() { return focused; },
          resetFocus() { focused = false; },
          classList: {
            toggle(c: string, force?: boolean) {
              const on = force === undefined ? !classes.has(c) : force;
              if (on) classes.add(c); else classes.delete(c);
              return on;
            },
            contains: (c: string) => classes.has(c),
          },
          setAttribute(k: string, v: string) { attrs.set(k, v); },
          getAttribute(k: string) { return attrs.get(k) ?? null; },
        };
      };

      const fakePage = createFakePage("https://example.com/jobs", [], null);
      const stubCache = new Map<string, Record<string, unknown>>();
      const stub = (sel: string) => {
        let e = stubCache.get(sel);
        if (!e) {
          e = fakePage.doc.createElement("div") as unknown as Record<string, unknown>;
          e.value = "";
          e.checked = false;
          e.disabled = false;
          e.hidden = false;
          e.isConnected = true;
          e.focus = () => {};
          e.showModal = () => {};
          e.close = () => {};
          e.querySelectorAll = () => [];
          stubCache.set(sel, e);
        }
        return e;
      };

      const scrapedTab = makeSubtab("scraped", true);
      const findTab = makeSubtab("find", false);
      const scrapedPanel = { hidden: false };
      const findPanel = { hidden: true };
      const jobsiteQ = { value: "" };
      const jobsiteLoc = { value: "" };
      const siteBtns = ["linkedin", "glassdoor", "naukri"].map(id => ({
        dataset: { jobsite: id },
        onclick: null as (() => Promise<void>) | null,
      }));
      const openedUrls: string[] = [];

      const byId: Record<string, unknown> = {
        "scraper-view-scraped": scrapedPanel,
        "scraper-view-find": findPanel,
        "jobsite-q": jobsiteQ,
        "jobsite-loc": jobsiteLoc,
      };

      const winListeners: Record<string, Array<() => void>> = {};
      const bank = emptyBank();
      bank.answers["target title"] = { key: "target title", labels: ["Target title"], kind: "text", value: ["Platform Architect"], sensitivity: "standard", signatures: [], uses: 0, fills: 0, updatedAt: "2026-05-01T00:00:00Z", review: false };
      bank.answers.city = { key: "city", labels: ["City"], kind: "text", value: ["Austin"], sensitivity: "standard", signatures: [], uses: 0, fills: 0, updatedAt: "2026-05-01T00:00:00Z", review: false };

      g.chrome = {
        runtime: {
          sendMessage: async (msg: { type: string }) => {
            if (msg.type === "getBank") return { mode: "browser", note: null, bank };
            if (msg.type === "contacts") return { keys: [] };
            if (msg.type === "frames") return { frames: [] };
            if (msg.type === "appliedPending" || msg.type === "appliedSignal") return { offer: null };
            if (msg.type === "resumeInfo") return { found: false };
            return { ok: true, answered: [], failed: [] };
          },
          getURL: (p: string) => `chrome-extension://x/${p}`,
          getManifest: () => ({ version: "1.0.0" }),
          onMessage: { addListener: () => {} },
        },
        tabs: {
          query: async () => [{ id: 1, url: "https://example.com" }],
          create: async ({ url }: { url: string }) => { openedUrls.push(url); return { id: 2 }; },
          sendMessage: async () => ({ ok: true }),
        },
        storage: { local: { get: async () => ({}), set: async () => {} } },
        scripting: { executeScript: async () => [] },
      };
      for (const name of ["HTMLSelectElement", "HTMLInputElement", "HTMLTextAreaElement", "HTMLButtonElement", "HTMLElement"]) g[name] = class {};
      g.navigator = { clipboard: { writeText: async () => undefined } };

      g.window = {
        addEventListener: (t: string, fn: () => void) => { (winListeners[t] ??= []).push(fn); },
        open: () => null,
        location: { href: "chrome-extension://x/popup.html" },
        requestAnimationFrame: (cb: () => void) => cb(),
      };
      g.document = {
        ...fakePage.doc,
        querySelector: (sel: string) => {
          if (sel.startsWith("#") && sel.slice(1) in byId) return byId[sel.slice(1)];
          return stub(sel);
        },
        querySelectorAll: (sel: string) => {
          if (sel === "#tab-scraper .scraper-subtab") return [scrapedTab, findTab];
          if (sel === "[data-jobsite]") return siteBtns;
          return [];
        },
        getElementById: (id: string) => (id in byId ? byId[id] : stub(`#${id}`)),
        addEventListener: () => {},
      };

      await import(`../src/popup.ts?subtab_test=${Date.now()}`);
      for (let i = 0; i < 20; i++) await new Promise(r => setTimeout(r, 1));

      // Default view is Scraped, Find jobs is hidden, and prefillJobSites still populated inputs.
      expect(scrapedPanel.hidden).toBe(false);
      expect(findPanel.hidden).toBe(true);
      expect(scrapedTab.classList.contains("active")).toBe(true);
      expect(scrapedTab.getAttribute("aria-selected")).toBe("true");
      expect(scrapedTab.getAttribute("tabindex")).toBe("0");
      expect(findTab.classList.contains("active")).toBe(false);
      expect(findTab.getAttribute("aria-selected")).toBe("false");
      expect(findTab.getAttribute("tabindex")).toBe("-1");
      expect(jobsiteQ.value).toBe("platform architect");
      expect(jobsiteLoc.value).toBe("Austin");

      // Mouse click switches to Find jobs.
      findTab.onclick!();
      expect(scrapedPanel.hidden).toBe(true);
      expect(findPanel.hidden).toBe(false);
      expect(findTab.classList.contains("active")).toBe(true);
      expect(findTab.getAttribute("aria-selected")).toBe("true");
      expect(findTab.getAttribute("tabindex")).toBe("0");
      expect(scrapedTab.classList.contains("active")).toBe(false);
      expect(scrapedTab.getAttribute("aria-selected")).toBe("false");
      expect(scrapedTab.getAttribute("tabindex")).toBe("-1");

      // Launching LinkedIn, Glassdoor, and Naukri opens the expected search URLs.
      for (const btn of siteBtns) await btn.onclick!();
      expect(openedUrls.length).toBe(3);
      expect(openedUrls[0]).toContain("linkedin.com/jobs/search");
      expect(openedUrls[0]).toContain("platform+architect");
      expect(openedUrls[0]).toContain("Austin");
      expect(openedUrls[1]).toContain("glassdoor.com");
      expect(openedUrls[2]).toContain("naukri.com");

      // Keyboard ArrowLeft from Find jobs returns to Scraped and moves focus.
      scrapedTab.resetFocus();
      let prevented = false;
      findTab.onkeydown!({
        key: "ArrowLeft",
        altKey: false,
        ctrlKey: false,
        metaKey: false,
        preventDefault: () => { prevented = true; },
      } as unknown as KeyboardEvent);
      expect(prevented).toBe(true);
      expect(scrapedPanel.hidden).toBe(false);
      expect(findPanel.hidden).toBe(true);
      expect(scrapedTab.focused).toBe(true);
      expect(scrapedTab.getAttribute("aria-selected")).toBe("true");

      // Keyboard End jumps to Find jobs; Home jumps back to Scraped.
      findTab.resetFocus();
      scrapedTab.onkeydown!({
        key: "End",
        altKey: false,
        ctrlKey: false,
        metaKey: false,
        preventDefault: () => {},
      } as unknown as KeyboardEvent);
      expect(findPanel.hidden).toBe(false);
      expect(findTab.focused).toBe(true);

      scrapedTab.resetFocus();
      findTab.onkeydown!({
        key: "Home",
        altKey: false,
        ctrlKey: false,
        metaKey: false,
        preventDefault: () => {},
      } as unknown as KeyboardEvent);
      expect(scrapedPanel.hidden).toBe(false);
      expect(scrapedTab.focused).toBe(true);

      for (const fn of winListeners.pagehide ?? []) fn();
    } finally {
      for (const k of KEYS) g[k] = saved[k];
    }
  });
});
