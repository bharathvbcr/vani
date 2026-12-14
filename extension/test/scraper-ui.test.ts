import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { PAGE_CSS } from "../src/pageui";

// The Jobs tab: markup the script binds, and the empty states kept outside the list
// so a render cannot throw them away (they used to live inside #scraper-list).
const html = readFileSync(join(import.meta.dir, "../static/popup.html"), "utf-8");
const popup = readFileSync(join(import.meta.dir, "../src/popup.ts"), "utf-8");
const content = readFileSync(join(import.meta.dir, "../src/content.ts"), "utf-8");
const crawlerEntry = readFileSync(join(import.meta.dir, "../src/crawler-entry.ts"), "utf-8");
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
    const at = crawlerEntry.indexOf("function renderScrapedDrawer(");
    expect(at).toBeGreaterThan(-1);
    const drawer = crawlerEntry.slice(at, crawlerEntry.indexOf("const bridge: CrawlerBridge", at));
    // The jobs are a list inside a details card; pageui's rule gives that list its height and scroll, and the save row is a sibling after it.
    expect(PAGE_CSS).toContain("details.card > ul { margin: var(--s2) 0 0; padding: var(--s1); list-style: none; max-height: 240px; overflow-y: auto; }");
    expect(drawer).toContain('list.className = "u"');
    expect(drawer).toContain('saveRow.className = "ssave"');
    expect(drawer).toContain("card.append(list, saveRow)");
    expect(drawer).not.toMatch(/saveRow\.append\([^)]*\blist\b/);
    // Only what can be acted on has a pointer: a score badge is plain text, a summary or a button is not.
    expect(PAGE_CSS.split("\n").find(l => l.startsWith(".badge {"))).not.toContain("cursor");
    expect(drawer).toContain("host.makeBadge(scorePillText(j.relevance)");
    expect(content).toContain("makeBadge: (text, tone) => badge(document, text, tone)");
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
});
