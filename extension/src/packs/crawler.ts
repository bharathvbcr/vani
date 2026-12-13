// On-demand crawler & scraper capability pack (built as crawler.js).
// Loaded via chrome.scripting.executeScript only when the user scrapes or crawls a job board.
// Idempotent: guarded by window.__vaniCrawler so repeated injections reuse the loaded pack.

import type { PageToBackground } from "../messages";
import { badge } from "../pageui";
import { targetProfileFromBank } from "../relevance";
import { isUnsupportedSaveHost } from "../jobsites";
import { isHttpUrl } from "../joblink";
import { isLinkedInHost, mergeScrapedDescriptions } from "../linkedin";
import { boardTotalText, scrapePageJobs, type ScrapeResult, skippedText, unreadText } from "../scraper";
import { DRAWER_PREVIEW, companyLine, drawerSummary, scorePillText, scoreTone, selectJobs } from "../joblist";
import { sendable } from "../ingest";
import { sendScrape } from "../crawler";
import { crawlStatus, isCrawlRunning, isCrawlSendOk, onCrawlState, runLockedCrawl, stopCrawl } from "../crawlrun";
import type { CrawlerCapability, VaniCoreBridge } from "../capabilities";

function installCrawlerPack(win: Window): void {
  if (win.__vaniCrawler) return;
  win.__vaniCrawler = true;

  let crawlSlot: { go: HTMLButtonElement; note: HTMLElement } | null = null;

  const core = (): VaniCoreBridge | undefined => win.__vaniCore;

  async function saveScrapeToVani(
    res: ScrapeResult,
    saveSearch: boolean,
    onBatch: (from: number, to: number, total: number) => void,
  ): Promise<string> {
    const c = core();
    if (!c) return "Vani core is not ready on this page.";
    return (await sendScrape(res, saveSearch, m => c.send<unknown>(m as PageToBackground), onBatch)).text;
  }

  function renderScrapedDrawer(res: ScrapeResult): void {
    const c = core();
    if (!c) return;
    const scrapeBox = c.getScrapeBox();
    if (!scrapeBox) return;
    scrapeBox.replaceChildren();
    const ranked = selectJobs(res.jobs, { query: "", minScore: 0, remoteOnly: false });
    const shown = ranked.slice(0, DRAWER_PREVIEW);
    const can = sendable(res.jobs);
    const unread = unreadText(res.unread);
    const more = boardTotalText(res.boardTotal, res.jobs.length);
    const skipped = skippedText(res.skipped);

    const card = c.details();
    card.open = true;
    const note = document.createElement("p");
    note.className = "card-note";
    note.textContent = res.refused || [drawerSummary(res.jobs.length, shown.length, can.count, can.leftOut), unread && unread + ".", more && more + ".", skipped && skipped + "."].filter(Boolean).join(" ");
    const close = c.btn("s", "Close");
    close.addEventListener("click", () => { c.getScrapeBox()?.replaceChildren(); });
    card.append(c.titleRow("Scraped jobs", res.jobs.length, "muted"), note);
    scrapeBox.append(card);
    if (res.refused) { card.append(close); return; }
    if (ranked.length === 0) {
      card.append(close);
      c.toast("No jobs found on this page.");
      return;
    }

    const list = document.createElement("ul");
    list.className = "u";
    for (const j of shown) {
      const item = document.createElement("li");
      item.className = "sjob";
      const textCol = document.createElement("div");
      textCol.className = "sjob-main";
      const titleEl = document.createElement(isHttpUrl(j.url) ? "a" : "div");
      titleEl.className = "stitle";
      titleEl.textContent = j.title;
      titleEl.title = j.title;
      if (titleEl instanceof HTMLAnchorElement) {
        titleEl.href = j.url;
        titleEl.target = "_blank";
        titleEl.rel = "noopener noreferrer";
      }
      const subEl = document.createElement("div");
      subEl.className = "ssub";
      const place = j.location.trim() || (j.relevance.workplaceType && j.relevance.workplaceType !== "Unknown" ? j.relevance.workplaceType : "");
      subEl.textContent = [companyLine(j.company), place].filter(Boolean).join(" - ");
      textCol.append(titleEl, subEl);
      const score = badge(document, scorePillText(j.relevance), scoreTone(j.relevance.score));
      score.title = j.relevance.fitLabel;
      item.append(textCol, score);
      list.append(item);
    }

    const saveRow = document.createElement("div");
    saveRow.className = "ssave";
    const canSaveSearch = !isUnsupportedSaveHost(res.host || location.hostname);
    const again = document.createElement("label");
    if (!canSaveSearch) again.title = "Vani does not poll this job site daily; jobs you scrape here are still saved.";
    const againBox = document.createElement("input");
    againBox.type = "checkbox";
    againBox.checked = canSaveSearch;
    again.append(againBox, document.createTextNode("Search this page again daily"));
    const saveBtn = c.btn("f", "Save to Vani");
    const result = document.createElement("p");
    result.className = "muted";
    result.setAttribute("role", "status");
    const crawlDeps = () => ({
      doc: document,
      pageUrl: location.href,
      pageTitle: document.title,
      profile: targetProfileFromBank(c.getLastBank()),
      send: (m: unknown) => c.send<unknown>(m as PageToBackground),
    });
    const answered = (text: string): void => {
      result.textContent = "";
      c.putNotice("scrape", c.noticeCard(text, [{ label: "Dismiss", onClick: () => c.putNotice("scrape", null) }]));
    };
    saveBtn.addEventListener("click", () => {
      saveBtn.disabled = true;
      if (isLinkedInHost(res.host || location.hostname) && res.jobs.some(j => !j.description)) {
        result.textContent = "Reading full JDs...";
        void runLockedCrawl(crawlDeps(), againBox.checked, t => { result.textContent = t; c.toast(t); }, { maxPages: 1 })
          .then(r => {
            mergeScrapedDescriptions(res.jobs, r.report.jobs);
            answered(r.text);
            c.toast(r.text);
          })
          .finally(() => { saveBtn.disabled = false; });
      } else {
        result.textContent = "Sending...";
        void saveScrapeToVani(res, againBox.checked, (from, to, total) => {
          if (total > to - from + 1) result.textContent = "Sending " + from + "-" + to + " of " + total + "...";
        }).then(answered).finally(() => { saveBtn.disabled = false; });
      }
    });
    const crawlGo = c.btn("s", "Crawl all pages to Vani");
    crawlGo.title = "Read every page of this listing and send its jobs to Vani. On Workday it reads the board's API and fetches descriptions; on LinkedIn it scrolls each page and clicks cards in the split pane to capture full descriptions; elsewhere it walks pagination and fetches same-origin posting pages";
    crawlGo.disabled = isCrawlRunning();
    const crawlNote = document.createElement("p");
    crawlNote.className = "muted";
    crawlNote.setAttribute("role", "status");
    crawlSlot = { go: crawlGo, note: crawlNote };
    crawlGo.addEventListener("click", () => {
      if (isCrawlRunning()) { crawlNote.textContent = "A crawl is already running on this page."; return; }
      void runLockedCrawl(crawlDeps(), againBox.checked, t => { crawlNote.textContent = t; })
        .then(r => {
          crawlNote.textContent = r.text;
          const ok = isCrawlSendOk(r);
          c.toast(
            ok ? "Crawl finished; see the list for what Vani took."
              : r.sendStatus === "partial" ? "Crawl partially sent; see the list for what failed."
                : "Crawl ended; see the list.",
          );
        });
    });
    const actions = document.createElement("div");
    actions.className = "card-actions";
    actions.append(saveBtn, crawlGo, close);
    saveRow.append(again, actions, result, crawlNote);
    card.append(list, saveRow);
    c.getPanel()?.board?.setText("Scraped " + ranked.length + (ranked.length === 1 ? " job." : " jobs."));
    c.toast("Scraped " + ranked.length + " " + (ranked.length === 1 ? "job" : "jobs") + ".");
  }

  onCrawlState((active, text) => {
    const c = core();
    const panelH = c?.getPanel();
    panelH?.board?.setRunning(active);
    if (text) panelH?.board?.setText(text);
    if (crawlSlot?.go.isConnected) {
      crawlSlot.go.disabled = active;
      if (text) crawlSlot.note.textContent = text;
    }
  });

  const cap: CrawlerCapability = {
    scrapeJobs: () => {
      const c = core();
      return scrapePageJobs(document, location.hostname, targetProfileFromBank(c?.getLastBank() ?? null), location.href, c?.loadedHref());
    },
    openScrapeDrawer: () => {
      const c = core();
      if (!c) return;
      renderScrapedDrawer(scrapePageJobs(document, location.hostname, targetProfileFromBank(c.getLastBank()), location.href, c.loadedHref()));
    },
    crawlToVani: async (saveSearch, mode, urls) => {
      if (win.top !== win) return { ok: false, error: "not top frame" };
      const c = core();
      if (!c) return { ok: false, error: "Vani core is not ready on this page." };
      if (mode === "status") {
        const s = crawlStatus();
        return { ok: true, running: s.running, text: s.status };
      }
      if (mode === "stop") {
        const stopped = stopCrawl();
        if (stopped) c.toast("Stopping...");
        return { ok: true, stopped, text: stopped ? "Stopping crawl..." : "No crawl is running on this page." };
      }
      const deps = () => ({
        doc: document,
        pageUrl: location.href,
        pageTitle: document.title,
        profile: targetProfileFromBank(c.getLastBank()),
        send: (m: unknown) => c.send<unknown>(m as PageToBackground),
      });
      if (mode === "page") {
        c.ensurePanel(true);
        c.expandPanel();
        const r = await runLockedCrawl(deps(), saveSearch, t => c.toast(t), { maxPages: 1, onlyUrls: urls });
        c.toast(r.text);
        return { ok: r.ok, sendStatus: r.sendStatus, sentCount: r.sentCount, text: r.text, jobs: r.report.jobs };
      }
      if (isCrawlRunning()) {
        return { ok: false, sendStatus: "skipped", sentCount: 0, started: false, text: "A crawl is already running on this page." };
      }
      c.ensurePanel(true);
      c.expandPanel();
      void runLockedCrawl(deps(), saveSearch, t => c.toast(t)).then(r => { c.toast(r.text); });
      return {
        ok: true,
        started: true,
        text: "Crawling all pages with full JDs - check the on-page Vani panel for live progress.",
      };
    },
    stopCrawl,
    isCrawlRunning,
  };

  win.__vaniCapabilities = { ...win.__vaniCapabilities, crawler: cap };
}

if (typeof window !== "undefined") {
  installCrawlerPack(window);
}
