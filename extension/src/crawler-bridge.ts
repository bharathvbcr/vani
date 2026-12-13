// Runtime bridge contract between content.js and the on-demand crawler.js bundle.
// Both bundles run in the extension's isolated world for the top frame and share globalThis.
import type { Bank } from "./types";
import type { BadgeTone, NoticeButton } from "./pageui";
import type { PageToBackground } from "./messages";

export interface CrawlerUiHost {
  doc: Document;
  getBank: () => Bank | null;
  loadedHref: () => string;
  send: (msg: PageToBackground) => Promise<unknown>;
  toast: (text: string) => void;
  putNotice: (key: string, card: HTMLElement | null) => void;
  noticeCard: (text: string, buttons?: readonly NoticeButton[]) => HTMLElement;
  ensurePanelExpanded: () => void;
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

export const CRAWLER_GLOBAL = "__vaniCrawler";

export function getCrawlerBridge(): CrawlerBridge | null {
  const b = (globalThis as Record<string, unknown>)[CRAWLER_GLOBAL];
  return b && typeof b === "object" ? (b as CrawlerBridge) : null;
}

export function setCrawlerBridge(bridge: CrawlerBridge): void {
  (globalThis as Record<string, unknown>)[CRAWLER_GLOBAL] = bridge;
}
