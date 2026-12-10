// Lazily injected crawl & scrape feature bundle (loaded on demand via loadFeature("crawl")).
// Wraps crawler.ts, scraper.ts, linkedin.ts, crawlrun.ts, and ingest.ts and registers
// onto the isolated-world ContentBridge (window.__vaniBridge).
import type { PageToBackground } from "./messages";
import type { ContentBridge } from "./content-bridge";
import { isUnsupportedSaveHost } from "./jobsites";
import { isLinkedInHost, mergeScrapedDescriptions } from "./linkedin";
import { boardTotalText, scrapePageJobs, type ScrapeResult, skippedText, unreadText } from "./scraper";
import { DRAWER_PREVIEW, companyLine, drawerSummary, scorePillText, scoreTone, selectJobs } from "./joblist";
import { isHttpUrl } from "./joblink";
import { sendable } from "./ingest";
import { sendScrape } from "./crawler";
import { crawlStatus, isCrawlRunning, onCrawlState, runLockedCrawl, stopCrawl } from "./crawlrun";

function initCrawl(bridge: ContentBridge): void {
  if (bridge.crawl) return;

  /** The save row's crawl button and status line, kept current by the crawl state. */
  let crawlSlot: { go: HTMLButtonElement; note: HTMLElement } | null = null;

  const crawlDeps = () => ({
    doc: document,
    pageUrl: location.href,
    pageTitle: document.title,
    profile: bridge.targetProfile(),
    send: (m: unknown) => bridge.send<unknown>(m as PageToBackground),
  });

  /** Send every scraped job to Vani, in bounded batches (crawler.ts sendScrape), and say what Vani answered; a failure is reported, never swallowed. */
  async function saveScrapeToVani(res: ScrapeResult, saveSearch: boolean, onBatch: (from: number, to: number, total: number) => void): Promise<string> {
    return (await sendScrape(res, saveSearch, m => bridge.send<unknown>(m as PageToBackground), onBatch)).text;
  }

  function renderScrapedDrawer(res: ScrapeResult): void {
    const scrapeBox = bridge.getScrapeBox();
    if (!scrapeBox) return;
    scrapeBox.replaceChildren();
    const ranked = selectJobs(res.jobs, { query: "", minScore: 0, remoteOnly: false });
    const shown = ranked.slice(0, DRAWER_PREVIEW);
    // Save hands over every one of res.jobs, in batches. Job links the scraper did not read (past its bound) are res.unread, said below.
    const can = sendable(res.jobs);
    const unread = unreadText(res.unread);
    const more = boardTotalText(res.boardTotal, res.jobs.length);
    const skipped = skippedText(res.skipped);

    const card = bridge.details();
    card.open = true;
    const note = document.createElement("p");
    note.className = "card-note";
    note.textContent = res.refused || [drawerSummary(res.jobs.length, shown.length, can.count, can.leftOut), unread && unread + ".", more && more + ".", skipped && skipped + "."].filter(Boolean).join(" ");
    const close = bridge.btn("s", "Close");
    close.addEventListener("click", () => { bridge.getScrapeBox()?.replaceChildren(); });
    card.append(bridge.titleRow("Scraped jobs", res.jobs.length, "muted"), note);
    scrapeBox.append(card);
    if (res.refused) { card.append(close); return; }
    if (ranked.length === 0) {
      card.append(close);
      bridge.toast("No jobs found on this page.");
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
      const score = bridge.badge(document, scorePillText(j.relevance), scoreTone(j.relevance.score));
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
    const saveBtn = bridge.btn("f", "Save to Vani");
    const result = document.createElement("p");
    result.className = "muted";
    result.setAttribute("role", "status");
    /** What Vani answered to a save: a card of its own, so it stays when the list is closed. */
    const answered = (text: string): void => {
      result.textContent = "";
      bridge.putNotice("scrape", bridge.noticeCard(text, [{ label: "Dismiss", onClick: () => bridge.putNotice("scrape", null) }]));
    };
    saveBtn.addEventListener("click", () => {
      saveBtn.disabled = true;
      if (isLinkedInHost(res.host || location.hostname) && res.jobs.some(j => !j.description)) {
        result.textContent = "Reading full JDs...";
        void runLockedCrawl(crawlDeps(), againBox.checked, t => { result.textContent = t; bridge.toast(t); }, { maxPages: 1 })
          .then(r => {
            mergeScrapedDescriptions(res.jobs, r.report.jobs);
            answered(r.text);
            bridge.toast(r.text);
          })
          .finally(() => { saveBtn.disabled = false; });
      } else {
        result.textContent = "Sending...";
        void saveScrapeToVani(res, againBox.checked, (from, to, total) => {
          if (total > to - from + 1) result.textContent = "Sending " + from + "-" + to + " of " + total + "...";
        }).then(answered).finally(() => { saveBtn.disabled = false; });
      }
    });
    // The list shows one page; this walks every page of the listing (crawlrun.ts) and sends it the same way.
    const crawlGo = bridge.btn("s", "Crawl all pages to Vani");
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
          bridge.toast(r.ok ? "Crawl finished; see the list for what Vani took." : "Crawl ended; see the list.");
        });
    });
    const actions = document.createElement("div");
    actions.className = "card-actions";
    actions.append(saveBtn, crawlGo, close);
    saveRow.append(again, actions, result, crawlNote);
    // The list scrolls (pageui.css gives it a height) and the save row stays in view under it.
    card.append(list, saveRow);
    bridge.getPanel()?.board?.setText("Scraped " + ranked.length + (ranked.length === 1 ? " job." : " jobs."));
    bridge.toast("Scraped " + ranked.length + " " + (ranked.length === 1 ? "job" : "jobs") + ".");
  }

  onCrawlState((active, text) => {
    const panelH = bridge.getPanel();
    panelH?.board?.setRunning(active);
    if (text) panelH?.board?.setText(text);
    if (crawlSlot?.go.isConnected) {
      crawlSlot.go.disabled = active;
      if (text) crawlSlot.note.textContent = text;
    }
  });

  const scrapeJobs = (): ScrapeResult =>
    scrapePageJobs(document, location.hostname, bridge.targetProfile(), location.href, bridge.loadedHref());

  bridge.crawl = {
    scrapeJobs,
    renderScraped: () => { renderScrapedDrawer(scrapeJobs()); },
    stopCrawl,
    isCrawlRunning,
    crawlToVani: async (saveSearch, mode, urls) => {
      if (window.top !== window) return { ok: false, error: "not top frame" };
      if (mode === "status") {
        const s = crawlStatus();
        return { ok: true, running: s.running, text: s.status };
      }
      if (mode === "stop") {
        const stopped = stopCrawl();
        if (stopped) bridge.toast("Stopping...");
        return { ok: true, stopped, text: stopped ? "Stopping crawl..." : "No crawl is running on this page." };
      }
      if (mode === "page") {
        bridge.ensurePanel(true);
        bridge.expandPanel();
        const r = await runLockedCrawl(crawlDeps(), saveSearch, t => bridge.toast(t), { maxPages: 1, onlyUrls: urls });
        bridge.toast(r.text);
        return { ok: r.ok, text: r.text, jobs: r.report.jobs };
      }
      if (isCrawlRunning()) {
        return { ok: false, started: false, text: "A crawl is already running on this page." };
      }
      bridge.ensurePanel(true);
      bridge.expandPanel();
      void runLockedCrawl(crawlDeps(), saveSearch, t => bridge.toast(t)).then(r => { bridge.toast(r.text); });
      return {
        ok: true,
        started: true,
        text: "Crawling all pages with full JDs - check the on-page Vani panel for live progress.",
      };
    },
  };
}

if (typeof window !== "undefined" && window.__vaniBridge) {
  initCrawl(window.__vaniBridge);
}
