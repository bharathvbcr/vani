// Runtime bridge contract between content.js and the on-demand crawler.js bundle.
// Both bundles run in the extension's isolated world for the top frame and share globalThis.
import type { Bank } from "./types";
import type { BadgeTone, NoticeButton } from "./pageui";
import type { PageToBackground } from "./messages";
import type { ScrapeResult } from "./scraper";

export interface CrawlerUiHost {
  doc: Document;
  getBank: () => Bank | null;
  loadedHref: () => string;
  send: (msg: PageToBackground) => Promise<unknown>;
  toast: (text: string) => void;
  putNotice: (key: string, card: HTMLElement | null) => void;
  noticeCard: (text: string, buttons?: readonly NoticeButton[]) => HTMLElement;
  ensurePanelExpanded: () => void;
  restoreFocus: () => void;
  getScrapeBox: () => HTMLElement | null;
  setBoardRunning: (active: boolean) => void;
  setBoardText: (text: string) => void;
  makeDetails: () => HTMLDetailsElement;
  makeTitleRow: (label: string, count: number, tone?: BadgeTone) => HTMLElement;
  makeBtn: (kind: string, label: string) => HTMLButtonElement;
  makeBadge: (text: string, tone?: BadgeTone) => HTMLElement;
}

export interface CrawlerBridge {
  scrapeJobs: (host: CrawlerUiHost) => unknown;
  crawlToVani: (
    host: CrawlerUiHost,
    saveSearch: boolean,
    mode: "page" | "all" | "stop" | "status",
    urls?: string[],
  ) => Promise<unknown>;
  openScrapedDrawer: (host: CrawlerUiHost) => void;
  stopCrawl: () => boolean;
  isCrawlRunning: () => boolean;
  crawlStatus: () => { running: boolean; status: string };
  attachUi: (host: CrawlerUiHost) => void;
}

/** Why a scrape or a drawer opens nothing when crawler.js did not load: shown to the person, never worded as an empty page. */
export const CRAWLER_LOAD_FAILED = "Could not load the scraper on this page.";

/**
 * The scrape reply when crawler.js did not load. It sets `refused` (the one failure the popup reads), so a load failure
 * is shown as one and never as "No jobs found on this page": a check that could not run is not a clean empty result.
 */
export function scrapeLoadFailure(host: string, pageUrl: string, pageTitle: string): ScrapeResult {
  return { host, pageUrl, pageTitle, totalFound: 0, jobs: [], unread: 0, refused: CRAWLER_LOAD_FAILED };
}

/** After a failed load, an automatic caller (a rescan on every DOM change) waits this long before it asks the background again. */
export const CRAWLER_BOOT_RETRY_MS = 30_000;

/** Whether an automatic caller may ask for crawler.js now: never failed, or the back-off since the last failure has passed (a clock that went back counts as passed). */
export function crawlerBootDue(failedAt: number | null, now: number): boolean {
  return failedAt === null || now < failedAt || now - failedAt >= CRAWLER_BOOT_RETRY_MS;
}

export const CRAWLER_GLOBAL = "__vaniCrawler";

export function getCrawlerBridge(): CrawlerBridge | null {
  const b = (globalThis as Record<string, unknown>)[CRAWLER_GLOBAL];
  return b && typeof b === "object" ? (b as CrawlerBridge) : null;
}

export function setCrawlerBridge(bridge: CrawlerBridge): void {
  (globalThis as Record<string, unknown>)[CRAWLER_GLOBAL] = bridge;
}
