// On-demand crawler, scraper, LinkedIn walker, and scraped-jobs drawer entrypoint.
// Bundled into crawler.js and injected into the top frame via chrome.scripting.executeScript
// only when the user invokes scrapeJobs, crawlToVani, the panel's Scrape action, or LinkedIn reads.
import { isUnsupportedSaveHost } from "./jobsites";
import { isLinkedInHost, mergeScrapedDescriptions, readLinkedInDetail } from "./linkedin";
import { registerLinkedInDetailReader } from "./linkedin-host";
import { targetProfileFromBank } from "./relevance";
import { boardTotalText, scrapePageJobs, type ScrapeResult, skippedText, unreadText } from "./scraper";
import { DRAWER_PREVIEW, companyLine, drawerSummary, scorePillText, scoreTone, selectJobs } from "./joblist";
import { isHttpUrl } from "./joblink";
import { sendable } from "./ingest";
import { sendScrape } from "./crawler";
import { crawlStatus, isCrawlRunning, isCrawlSendOk, onCrawlState, runLockedCrawl, stopCrawl } from "./crawlrun";
import type { PageToBackground } from "./messages";
import { type CrawlerBridge, type CrawlerUiHost, getCrawlerBridge, setCrawlerBridge } from "./crawler-bridge";

if (!getCrawlerBridge()) {
  let attachedHost: CrawlerUiHost | null = null;
  let crawlSlot: { go: HTMLButtonElement; note: HTMLElement } | null = null;

  onCrawlState((active, text) => {
    attachedHost?.setBoardRunning(active);
    if (text) attachedHost?.setBoardText(text);
    if (crawlSlot?.go.isConnected) {
      crawlSlot.go.disabled = active;
      if (text) crawlSlot.note.textContent = text;
    }
  });

  function crawlDeps(host: CrawlerUiHost) {
    return {
      doc: host.doc,
      pageUrl: location.href,
      pageTitle: host.doc.title,
      profile: targetProfileFromBank(host.getBank()),
      send: (m: unknown) => host.send(m as PageToBackground),
    };
  }

  async function saveScrapeToVani(
    host: CrawlerUiHost,
    res: ScrapeResult,
    saveSearch: boolean,
    onBatch: (from: number, to: number, total: number) => void,
  ): Promise<string> {
    return (await sendScrape(res, saveSearch, m => host.send(m as PageToBackground), onBatch)).text;
  }

  function renderScrapedDrawer(host: CrawlerUiHost, res: ScrapeResult): void {
    attachedHost = host;
    const scrapeBox = host.getScrapeBox();
    if (!scrapeBox) return;
    const doc = host.doc;
    scrapeBox.replaceChildren();
    const ranked = selectJobs(res.jobs, { query: "", minScore: 0, remoteOnly: false });
    const shown = ranked.slice(0, DRAWER_PREVIEW);
    const can = sendable(res.jobs);
    const unread = unreadText(res.unread);
    const more = boardTotalText(res.boardTotal, res.jobs.length);
    const skipped = skippedText(res.skipped);

    const card = host.makeDetails();
    card.open = true;
    const note = doc.createElement("p");
    note.className = "card-note";
    note.textContent = res.refused || [drawerSummary(res.jobs.length, shown.length, can.count, can.leftOut), unread && unread + ".", more && more + ".", skipped && skipped + "."].filter(Boolean).join(" ");
    const close = host.makeBtn("s", "Close");
    close.addEventListener("click", () => {
      host.getScrapeBox()?.replaceChildren();
      host.restoreFocus();
    });
    card.append(host.makeTitleRow("Scraped jobs", res.jobs.length, "muted"), note);
    scrapeBox.append(card);
    if (res.refused) { card.append(close); return; }
    if (ranked.length === 0) {
      card.append(close);
      host.toast("No jobs found on this page.");
      return;
    }

    const list = doc.createElement("ul");
    list.className = "u";
    for (const j of shown) {
      const item = doc.createElement("li");
      item.className = "sjob";
      const textCol = doc.createElement("div");
      textCol.className = "sjob-main";
      const titleEl = doc.createElement(isHttpUrl(j.url) ? "a" : "div");
      titleEl.className = "stitle";
      titleEl.textContent = j.title;
      titleEl.title = j.title;
      if (titleEl instanceof HTMLAnchorElement) {
        titleEl.href = j.url;
        titleEl.target = "_blank";
        titleEl.rel = "noopener noreferrer";
      }
      const subEl = doc.createElement("div");
      subEl.className = "ssub";
      const place = j.location.trim() || (j.relevance.workplaceType && j.relevance.workplaceType !== "Unknown" ? j.relevance.workplaceType : "");
      subEl.textContent = [companyLine(j.company), place].filter(Boolean).join(" - ");
      textCol.append(titleEl, subEl);
      const score = host.makeBadge(scorePillText(j.relevance), scoreTone(j.relevance.score));
      score.title = j.relevance.fitLabel;
      item.append(textCol, score);
      list.append(item);
    }

    const saveRow = doc.createElement("div");
    saveRow.className = "ssave";
    const canSaveSearch = !isUnsupportedSaveHost(res.host || location.hostname);
    const again = doc.createElement("label");
    if (!canSaveSearch) again.title = "Vani does not poll this job site daily; jobs you scrape here are still saved.";
    const againBox = doc.createElement("input");
    againBox.type = "checkbox";
    againBox.checked = canSaveSearch;
    again.append(againBox, doc.createTextNode("Search this page again daily"));
    const saveBtn = host.makeBtn("f", "Save to Vani");
    const result = doc.createElement("p");
    result.className = "muted";
    result.setAttribute("role", "status");
    const answered = (text: string): void => {
      result.textContent = "";
      host.putNotice("scrape", host.noticeCard(text, [{ label: "Dismiss", onClick: () => host.putNotice("scrape", null) }]));
    };
    saveBtn.addEventListener("click", () => {
      saveBtn.disabled = true;
      if (isLinkedInHost(res.host || location.hostname) && res.jobs.some(j => !j.description)) {
        result.textContent = "Reading full JDs...";
        void runLockedCrawl(crawlDeps(host), againBox.checked, t => { result.textContent = t; host.toast(t); }, { maxPages: 1 })
          .then(r => {
            mergeScrapedDescriptions(res.jobs, r.report.jobs);
            answered(r.text);
            host.toast(r.text);
          })
          .finally(() => { saveBtn.disabled = false; });
      } else {
        result.textContent = "Sending...";
        void saveScrapeToVani(host, res, againBox.checked, (from, to, total) => {
          if (total > to - from + 1) result.textContent = "Sending " + from + "-" + to + " of " + total + "...";
        }).then(answered).finally(() => { saveBtn.disabled = false; });
      }
    });
    const crawlGo = host.makeBtn("s", "Crawl all pages to Vani");
    crawlGo.title = "Read every page of this listing and send its jobs to Vani. On Workday it reads the board's API and fetches descriptions; on LinkedIn it scrolls each page and clicks cards in the split pane to capture full descriptions; elsewhere it walks pagination and fetches same-origin posting pages";
    crawlGo.disabled = isCrawlRunning();
    const crawlNote = doc.createElement("p");
    crawlNote.className = "muted";
    crawlNote.setAttribute("role", "status");
    crawlSlot = { go: crawlGo, note: crawlNote };
    crawlGo.addEventListener("click", () => {
      if (isCrawlRunning()) { crawlNote.textContent = "A crawl is already running on this page."; return; }
      void runLockedCrawl(crawlDeps(host), againBox.checked, t => { crawlNote.textContent = t; })
        .then(r => {
          crawlNote.textContent = r.text;
          const ok = isCrawlSendOk(r);
          host.toast(
            ok ? "Crawl finished; see the list for what Vani took."
              : r.sendStatus === "partial" ? "Crawl partially sent; see the list for what failed."
                : "Crawl ended; see the list.",
          );
        });
    });
    const actions = doc.createElement("div");
    actions.className = "card-actions";
    actions.append(saveBtn, crawlGo, close);
    saveRow.append(again, actions, result, crawlNote);
    card.append(list, saveRow);
    host.setBoardText("Scraped " + ranked.length + (ranked.length === 1 ? " job." : " jobs."));
    host.toast("Scraped " + ranked.length + " " + (ranked.length === 1 ? "job" : "jobs") + ".");
  }

  const bridge: CrawlerBridge = {
    attachUi(host) {
      attachedHost = host;
      host.setBoardRunning(isCrawlRunning());
    },
    scrapeJobs(host) {
      attachedHost = host;
      return scrapePageJobs(host.doc, location.hostname, targetProfileFromBank(host.getBank()), location.href, host.loadedHref());
    },
    async crawlToVani(host, saveSearch, mode, urls) {
      attachedHost = host;
      if (window.top !== window) return { ok: false, error: "not top frame" };
      if (mode === "status") {
        const s = crawlStatus();
        return { ok: true, running: s.running, text: s.status };
      }
      if (mode === "stop") {
        const stopped = stopCrawl();
        if (stopped) host.toast("Stopping...");
        return { ok: true, stopped, text: stopped ? "Stopping crawl..." : "No crawl is running on this page." };
      }
      if (mode === "page") {
        host.ensurePanelExpanded();
        const r = await runLockedCrawl(crawlDeps(host), saveSearch, t => host.toast(t), { maxPages: 1, onlyUrls: urls });
        host.toast(r.text);
        return { ok: r.ok, sendStatus: r.sendStatus, sentCount: r.sentCount, text: r.text, jobs: r.report.jobs };
      }
      if (isCrawlRunning()) {
        return { ok: false, sendStatus: "skipped", sentCount: 0, started: false, text: "A crawl is already running on this page." };
      }
      host.ensurePanelExpanded();
      void runLockedCrawl(crawlDeps(host), saveSearch, t => host.toast(t)).then(r => { host.toast(r.text); });
      return {
        ok: true,
        started: true,
        text: "Crawling all pages with full JDs - check the on-page Vani panel for live progress.",
      };
    },
    openScrapedDrawer(host) {
      attachedHost = host;
      renderScrapedDrawer(host, scrapePageJobs(host.doc, location.hostname, targetProfileFromBank(host.getBank()), location.href, host.loadedHref()));
    },
    stopCrawl,
    isCrawlRunning,
    crawlStatus,
  };

  setCrawlerBridge(bridge);
  registerLinkedInDetailReader((doc, pageUrl) => {
    const detail = readLinkedInDetail(doc, pageUrl);
    return detail ? { company: detail.company, title: detail.title, description: detail.description, ...(detail.location ? { location: detail.location } : {}) } : null;
  });
}
