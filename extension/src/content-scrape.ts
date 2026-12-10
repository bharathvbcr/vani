// On-demand cold-path bundle for job-board scraping, multi-page crawling, LinkedIn description merging,
// and the in-page scraped-jobs drawer. Injected via chrome.scripting.executeScript only when the user
// triggers a scrape or crawl from the popup or board drawer, so ATS form frames never parse this code.
import type { BadgeTone } from "./pageui";
import type { PageToBackground } from "./messages";
import { checkToContent } from "./messages";
import { isUnsupportedSaveHost } from "./jobsites";
import { isLinkedInHost, mergeScrapedDescriptions } from "./linkedin";
import { navigationHref } from "./jobinfo";
import { targetProfileFromBank } from "./relevance";
import { boardTotalText, scrapePageJobs, type ScrapeResult, skippedText, unreadText } from "./scraper";
import { DRAWER_PREVIEW, companyLine, drawerSummary, scorePillText, scoreTone, selectJobs } from "./joblist";
import { isHttpUrl } from "./joblink";
import { sendable } from "./ingest";
import { sendScrape } from "./crawler";
import { crawlStatus, isCrawlRunning, onCrawlState, runLockedCrawl, stopCrawl } from "./crawlrun";
import type { ContentScrapeHost } from "./scrapebridge";

const BTN_CLASS: Record<string, string> = { f: "primary sm", d: "accent sm", regen: "accent sm" };

function host(): ContentScrapeHost | undefined {
  return window.__vaniContentHost;
}

function send<T>(msg: PageToBackground): Promise<T> {
  return chrome.runtime.sendMessage<T>(msg);
}

function btn(cls: string, text: string): HTMLButtonElement {
  const b = document.createElement("button");
  b.type = "button";
  b.className = BTN_CLASS[cls] ?? "sm";
  b.textContent = text;
  return b;
}

function badge(doc: Document, text: string, tone: BadgeTone): HTMLElement {
  const h = host();
  if (h) return h.badge(doc, text, tone);
  const el = doc.createElement("span");
  el.className = tone === "muted" ? "badge" : `badge ${tone}`;
  el.textContent = text;
  return el;
}

function details(): HTMLDetailsElement {
  const d = document.createElement("details");
  d.className = "card";
  return d;
}

function titleRow(text: string, count?: number, tone: BadgeTone = "rev"): HTMLElement {
  const sum = document.createElement("summary");
  const t = document.createElement("span");
  t.className = "card-title";
  t.textContent = text;
  sum.append(t);
  if (count !== undefined) sum.append(badge(document, String(count), tone));
  return sum;
}

function toast(text: string): void {
  host()?.toast(text);
}

const INJECTED_HREF = typeof location !== "undefined" ? location.href : "";
function loadedHref(): string {
  return host()?.loadedHref() ?? navigationHref() ?? INJECTED_HREF;
}

function crawlDeps() {
  return {
    doc: document,
    pageUrl: location.href,
    pageTitle: document.title,
    profile: targetProfileFromBank(host()?.getBank() ?? null),
    send: (m: unknown) => send<unknown>(m as PageToBackground),
  };
}

function renderScrapedDrawer(res: ScrapeResult): void {
  const scrapeBox = host()?.scrapeBox();
  if (!scrapeBox) return;
  scrapeBox.replaceChildren();
  const ranked = selectJobs(res.jobs, { query: "", minScore: 0, remoteOnly: false });
  const shown = ranked.slice(0, DRAWER_PREVIEW);
  // Save hands over every one of res.jobs, in batches. Job links the scraper did not read (past its bound) are res.unread, said below.
  const can = sendable(res.jobs);
  const unread = unreadText(res.unread);
  const more = boardTotalText(res.boardTotal, res.jobs.length);
  const skipped = skippedText(res.skipped);

  const card = details();
  card.open = true;
  const note = document.createElement("p");
  note.className = "card-note";
  note.textContent = res.refused || [drawerSummary(res.jobs.length, shown.length, can.count, can.leftOut), unread && unread + ".", more && more + ".", skipped && skipped + "."].filter(Boolean).join(" ");
  const close = btn("s", "Close");
  close.addEventListener("click", () => { host()?.scrapeBox()?.replaceChildren(); });
  card.append(titleRow("Scraped jobs", res.jobs.length, "muted"), note);
  scrapeBox.append(card);
  if (res.refused) { card.append(close); return; }
  if (ranked.length === 0) {
    card.append(close);
    toast("No jobs found on this page.");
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
  const saveBtn = btn("f", "Save to Vani");
  const result = document.createElement("p");
  result.className = "muted";
  result.setAttribute("role", "status");
  /** What Vani answered to a save: a card of its own, so it stays when the list is closed. */
  const answered = (text: string): void => {
    result.textContent = "";
    const h = host();
    if (h) h.putNotice("scrape", h.noticeCard(text, [{ label: "Dismiss", onClick: () => h.putNotice("scrape", null) }]));
  };
  saveBtn.addEventListener("click", () => {
    saveBtn.disabled = true;
    if (isLinkedInHost(res.host || location.hostname) && res.jobs.some(j => !j.description)) {
      result.textContent = "Reading full JDs...";
      void runLockedCrawl(crawlDeps(), againBox.checked, t => { result.textContent = t; toast(t); }, { maxPages: 1 })
        .then(r => {
          mergeScrapedDescriptions(res.jobs, r.report.jobs);
          answered(r.text);
          toast(r.text);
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
  const crawlGo = btn("s", "Crawl all pages to Vani");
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
        toast(r.ok ? "Crawl finished; see the list for what Vani took." : "Crawl ended; see the list.");
      });
  });
  const actions = document.createElement("div");
  actions.className = "card-actions";
  actions.append(saveBtn, crawlGo, close);
  saveRow.append(again, actions, result, crawlNote);
  // The list scrolls (pageui.css gives it a height) and the save row stays in view under it.
  card.append(list, saveRow);
  host()?.setBoardText("Scraped " + ranked.length + (ranked.length === 1 ? " job." : " jobs."));
  toast("Scraped " + ranked.length + " " + (ranked.length === 1 ? "job" : "jobs") + ".");
}

/** The save row's crawl button and status line, kept current by the crawl state. */
let crawlSlot: { go: HTMLButtonElement; note: HTMLElement } | null = null;

/** Send every scraped job to Vani, in bounded batches (crawler.ts sendScrape), and say what Vani answered; a failure is reported, never swallowed. */
async function saveScrapeToVani(res: ScrapeResult, saveSearch: boolean, onBatch: (from: number, to: number, total: number) => void): Promise<string> {
  return (await sendScrape(res, saveSearch, m => send<unknown>(m as PageToBackground), onBatch)).text;
}

function scrapeJobsNow(): ScrapeResult {
  return scrapePageJobs(document, location.hostname, targetProfileFromBank(host()?.getBank() ?? null), location.href, loadedHref());
}

async function handleCrawlToVani(saveSearch: boolean, mode: "page" | "all" | "stop" | "status", urls?: string[]): Promise<unknown> {
  if (window.top !== window) return { ok: false, error: "not top frame" };
  if (mode === "status") {
    const s = crawlStatus();
    return { ok: true, running: s.running, text: s.status };
  }
  if (mode === "stop") {
    const stopped = stopCrawl();
    if (stopped) toast("Stopping...");
    return { ok: true, stopped, text: stopped ? "Stopping crawl..." : "No crawl is running on this page." };
  }
  if (mode === "page") {
    host()?.openPanel();
    const r = await runLockedCrawl(crawlDeps(), saveSearch, t => toast(t), { maxPages: 1, onlyUrls: urls });
    toast(r.text);
    return { ok: r.ok, text: r.text, jobs: r.report.jobs };
  }
  if (isCrawlRunning()) {
    return { ok: false, started: false, text: "A crawl is already running on this page." };
  }
  host()?.openPanel();
  void runLockedCrawl(crawlDeps(), saveSearch, t => toast(t)).then(r => { toast(r.text); });
  return {
    ok: true,
    started: true,
    text: "Crawling all pages with full JDs - check the on-page Vani panel for live progress.",
  };
}

/**
 * Initialize the scraper/crawler listener and isolated-world bridge once per frame.
 * Returns false if already initialized so repeated injections reuse the existing listener.
 */
export function initContentScrape(): boolean {
  if (window.__vaniScrape) return false;
  window.__vaniScrape = {
    scrapeAndRender: () => { renderScrapedDrawer(scrapeJobsNow()); },
    stop: () => {
      const stopped = stopCrawl();
      if (stopped) toast("Stopping...");
      return stopped;
    },
    isRunning: () => isCrawlRunning(),
  };

  onCrawlState((active, text) => {
    host()?.setBoardRunning(active);
    if (text) host()?.setBoardText(text);
    if (crawlSlot?.go.isConnected) {
      crawlSlot.go.disabled = active;
      if (text) crawlSlot.note.textContent = text;
    }
  });

  chrome.runtime.onMessage.addListener((raw, _sender, sendResponse) => {
    if (typeof raw !== "object" || raw === null || !("type" in raw)) return false;
    const t = (raw as { type?: unknown }).type;
    if (t !== "scrapeJobs" && t !== "crawlToVani") return false;
    const c = checkToContent(raw);
    if ("error" in c) {
      sendResponse({ error: c.error });
      return false;
    }
    const msg = c.msg;
    if (msg.type === "scrapeJobs") {
      void Promise.resolve().then(() => scrapeJobsNow()).then(sendResponse, (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "crawlToVani") {
      void Promise.resolve()
        .then(() => handleCrawlToVani(msg.saveSearch, msg.mode, msg.urls))
        .then(sendResponse, (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    return false;
  });

  return true;
}

if (typeof window !== "undefined" && typeof chrome !== "undefined" && chrome.runtime?.onMessage) {
  initContentScrape();
}
