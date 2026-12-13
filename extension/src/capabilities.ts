// Lazy capability pack registry and typed bridge between always-on content.js
// and on-demand packs injected via chrome.scripting.executeScript.

import type { Bank, FieldInfo } from "./types";
import type { FieldRef } from "./extract";
import type { FillOutcome } from "./fill";
import type { FillReport, FillReportRow, Trigger } from "./fillreportwire";
import type { JobInfo } from "./draft";
import type { DraftOffer } from "./suggest";
import type { FieldSuggestion } from "./suggestjob";
import type { PageToBackground } from "./messages";
import type { NoticeButton, PanelHandle } from "./pageui";
import type { Tracker } from "./tracker";

export type CapabilityName = "crawler" | "drafting";

export const CAPABILITY_FILES: Readonly<Record<CapabilityName, string>> = {
  crawler: "crawler.js",
  drafting: "drafting.js",
};

export const CAPABILITY_GUARDS: Readonly<Record<CapabilityName, "__vaniCrawler" | "__vaniDrafting">> = {
  crawler: "__vaniCrawler",
  drafting: "__vaniDrafting",
};

export function isCapabilityName(x: unknown): x is CapabilityName {
  return x === "crawler" || x === "drafting";
}

export interface CrawlerCapability {
  scrapeJobs(): unknown;
  openScrapeDrawer(): void;
  crawlToVani(saveSearch: boolean, mode: "page" | "all" | "stop" | "status", urls?: string[]): Promise<unknown>;
  stopCrawl(): boolean;
  isCrawlRunning(): boolean;
}

export interface DraftingCapability {
  startDraft(ref: FieldRef, job: JobInfo, li: HTMLElement, offer: DraftOffer): Promise<void>;
  suggestAll(): Promise<void>;
  reviewAll(): Promise<void>;
  beginDraft(label: string, ordinal?: number): { ok: true } | { ok: false; error: string };
  insertTailored(label: string, text: string, ordinal?: number, overwrite?: boolean): { ok: boolean; error?: string; reason?: string };
  closeReview(): void;
}

export interface VaniCapabilities {
  crawler?: CrawlerCapability;
  drafting?: DraftingCapability;
}

/** Narrow bridge exposed by content.js on `window.__vaniCore` for lazy packs in the same isolated world. */
export interface VaniCoreBridge {
  send<T>(msg: PageToBackground): Promise<T>;
  toast(text: string): void;
  putNotice(key: string, card: HTMLElement | null): void;
  noticeCard(text: string, buttons?: readonly NoticeButton[]): HTMLElement;
  ensurePanel(force?: boolean): void;
  expandPanel(): void;
  scheduleScan(): Promise<void> | void;
  loadedHref(): string;
  jobInfo(): JobInfo;
  getLastBank(): Bank | null;
  getLastRefs(): FieldRef[];
  getLastUnknown(): FieldRef[];
  getLastFillReasons(): Map<string, string>;
  getPanel(): PanelHandle | null;
  getScrapeBox(): HTMLElement | null;
  getListEl(): HTMLElement | null;
  getListWrap(): HTMLDetailsElement | null;
  setListForced(v: boolean | null): void;
  syncList(): void;
  syncBadge(): void;
  syncUndo(): void;
  btn(cls: string, text: string): HTMLButtonElement;
  preview(s: string, n?: number): string;
  labelOf(ref: FieldRef): string;
  whyNot(o: Pick<FillOutcome, "reason" | "detail">): string;
  details(): HTMLDetailsElement;
  titleRow(title: string, count: number, tone?: "ok" | "rev" | "muted"): HTMLElement;
  rowFor(label: string, ordinal: number): HTMLElement | null;
  getSuggestNotes(): Map<string, FieldSuggestion>;
  fillChoice(ref: FieldRef, choice: string): Promise<FillOutcome>;
  loadContainmentContacts(): Promise<{ ok: true; contacts: Record<string, string> } | { ok: false; note: string }>;
  bank(): Promise<Bank | null>;
  disabledHere(b: Bank | null): boolean;
  readTypeahead(): Promise<boolean>;
  readTypeCity(): Promise<boolean>;
  sendReport(build: () => FillReport | null): void;
  rowsReport(trigger: Trigger, rows: FillReportRow[]): FillReport | null;
  personalNow(): ReadonlySet<string>;
  getTracker(): Tracker;
  getReviewCommitted(): WeakSet<FieldRef>;
  // Shared busy flags between core and drafting pack
  getHelpBusy(): boolean;
  setHelpBusy(v: boolean): void;
  getSuggesting(): boolean;
  setSuggesting(v: boolean): void;
  getReviewing(): boolean;
  setReviewing(v: boolean): void;
  getReviewOpen(): boolean;
  setReviewOpen(v: boolean): void;
  getDraftEpoch(): number;
  jumpToField(ref: FieldRef): void;
  readProvider(): Promise<import("./provider").Provider>;
}

declare global {
  interface Window {
    __vaniCrawler?: boolean;
    __vaniDrafting?: boolean;
    __vaniCapabilities?: VaniCapabilities;
    __vaniCore?: VaniCoreBridge;
  }
}
