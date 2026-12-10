// Types-only contract for isolated-world coordination between core content.js and on-demand content-scrape.js.
// Both scripts execute in the extension's isolated world for the same frame, so they share `window` privately
// from the host page without requiring web_accessible_resources.
import type { Bank } from "./types";
import type { BadgeTone, NoticeButton } from "./pageui";

/** Capabilities core content.ts exposes to the on-demand scraper bundle when both run in the same frame. */
export interface ContentScrapeHost {
  getBank(): Bank | null;
  loadedHref(): string;
  scrapeBox(): HTMLElement | null;
  openPanel(): void;
  toast(text: string): void;
  putNotice(key: string, card: HTMLElement | null): void;
  noticeCard(text: string, buttons?: readonly NoticeButton[]): HTMLElement;
  badge(doc: Document, text: string, tone: BadgeTone): HTMLElement;
  setBoardRunning(active: boolean): void;
  setBoardText(text: string): void;
}

/** Capabilities on-demand content-scrape.ts exposes to core content.ts once injected. */
export interface ScrapeModule {
  scrapeAndRender(): void;
  stop(): boolean;
  isRunning(): boolean;
}

declare global {
  interface Window {
    __vaniContentHost?: ContentScrapeHost;
    __vaniScrape?: ScrapeModule;
  }
}
