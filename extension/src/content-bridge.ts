// Typed isolated-world bridge between content-core.js and lazily injected feature
// bundles (content-crawl.js and content-ai.js). Lives only on the content script's
// isolated-world `window`, never exposed to page scripts in the main world.
import type { Bank, FieldInfo, Match } from "./types";
import type { FieldRef, WriteStatus } from "./extract";
import type { FillOutcome } from "./fill";
import type { DraftOffer } from "./suggest";
import type { JobInfo } from "./draft";
import type { FieldSuggestion, JobDriver, JobFailure } from "./suggestjob";
import type { PageToBackground } from "./messages";
import type { BadgeTone, NoticeButton, PanelHandle } from "./pageui";
import type { FillReport, FillReportRow, Trigger } from "./fillreportwire";
import type { ScrapeResult } from "./scraper";
import type { TargetProfile } from "./relevance";

export interface CrawlFeature {
  scrapeJobs(): ScrapeResult;
  renderScraped(): void;
  stopCrawl(): boolean;
  isCrawlRunning(): boolean;
  crawlToVani(saveSearch: boolean, mode: "page" | "all" | "stop" | "status", urls?: string[]): Promise<unknown>;
}

export interface AiFeature {
  startDraft(ref: FieldRef, job: JobInfo, li: HTMLElement, offer: DraftOffer): Promise<void>;
  beginDraft(label: string, ordinal?: number): { ok: true } | { ok: false; error: string };
  suggestAll(): Promise<void>;
  reviewAll(): Promise<void>;
  runJob(d: JobDriver, timeoutMs: number, pollMs?: number): Promise<{ ok: true; reply: unknown } | JobFailure>;
}

export interface ContentBridge {
  // Messaging and bank/state access
  send<T>(msg: PageToBackground): Promise<T>;
  bank(): Promise<Bank | null>;
  disabledHere(b: Bank | null): boolean;
  getLastBank(): Bank | null;
  getLastRefs(): FieldRef[];
  getLastUnknown(): FieldRef[];
  getLastFillOutcomes(): FillOutcome[];
  loadedHref(): string;
  jobInfo(): JobInfo;
  targetProfile(): TargetProfile;

  // UI & panel callbacks
  toast(text: string): void;
  ensurePanel(reopen?: boolean): void;
  expandPanel(): void;
  scheduleScan(): Promise<void>;
  getPanel(): PanelHandle | null;
  getScrapeBox(): HTMLElement | null;
  getListEl(): HTMLElement | null;
  getListWrap(): HTMLDetailsElement | null;
  setListForced(v: boolean | null): void;
  syncList(): void;
  syncBadge(): void;
  syncUndo(): void;
  putNotice(key: string, card: HTMLElement | null): void;
  noticeCard(text: string, buttons?: readonly NoticeButton[]): HTMLElement;
  btn(cls: string, text: string): HTMLButtonElement;
  details(): HTMLDetailsElement;
  titleRow(text: string, count?: number, tone?: BadgeTone): HTMLElement;
  badge(doc: Document, text: string, tone: BadgeTone): HTMLElement;
  rowFor(label: string, ordinal: number): HTMLElement | null;
  labelOf(ref: FieldRef): string;
  preview(s: string, n?: number): string;
  whyNot(o: Pick<FillOutcome, "reason" | "detail">): string;

  // Draft/Suggest/Review shared state
  getDraftEpoch(): number;
  isHelpBusy(): boolean;
  setHelpBusy(v: boolean): void;
  isSuggesting(): boolean;
  setSuggesting(v: boolean): void;
  isReviewing(): boolean;
  setReviewing(v: boolean): void;
  isReviewOpen(): boolean;
  setReviewOpen(v: boolean): void;
  setSuggestNote(label: string, s: FieldSuggestion): void;
  commitReviewField(ref: FieldRef, field: FieldInfo): void;

  // Telemetry & settings helpers
  sendReport(build: () => FillReport | null): void;
  rowsReport(trigger: Trigger, rows: FillReportRow[]): FillReport | null;
  personalNow(): Set<string>;
  readTypeahead(): Promise<boolean>;
  readTypeCity(): Promise<boolean>;

  // Core form helpers shared via bridge so feature IIFEs do not duplicate fill/extract/match/suggest/audit
  fillBusyText: string;
  fillClaimHeld(): boolean;
  beginFill(): void;
  fillRef(ref: FieldRef, match: Match, opts?: { overwrite?: boolean; typeahead?: boolean; typeCity?: boolean }): Promise<FillOutcome>;
  fillChoice(ref: FieldRef, choice: string): Promise<FillOutcome>;
  insertDraft(ref: FieldRef, text: string, opts?: { overwrite?: boolean }): FillOutcome;
  peekLazyOptions(refs: readonly FieldRef[]): Promise<Map<FieldRef, string[]>>;
  scanFormRefs(doc: Document): FieldRef[];
  readRefValue(ref: FieldRef): string[];
  filledBy(el: Element | undefined, value: string[]): "fill" | "draft" | undefined;
  forgetFill(ref: FieldRef): void;
  writeStatus(el: Element | undefined, value: string[]): WriteStatus;
  aiAttr: string;
  answerOfAttr: string;
  matchField(info: FieldInfo, bank: Bank, host: string, now?: number, pageKey?: string): Match | null;
  applicationKey(href: string): string | undefined;
  jumpToField(ref: FieldRef): void;
  rowOf(ref: FieldRef, reason: FillReportRow["reason"], extra?: Record<string, unknown>, personal?: ReadonlySet<string>): FillReportRow;
  splitUnknown: typeof import("./suggest").splitUnknown;
  postingTooShort: typeof import("./suggest").postingTooShort;
  askableChoice: typeof import("./suggest").askableChoice;
  currentText: typeof import("./suggest").currentText;
  draftOffer: typeof import("./suggest").draftOffer;
  draftEnabled: typeof import("./suggest").draftEnabled;
  newTally: typeof import("./suggest").newTally;
  pickOrdinal: typeof import("./suggest").pickOrdinal;
  suggestMessage: typeof import("./suggest").suggestMessage;
  tallyChoice: typeof import("./suggest").tallyChoice;
  tallyInsert: typeof import("./suggest").tallyInsert;

  // Feature registration slots (populated when content-crawl.js / content-ai.js execute)
  crawl?: CrawlFeature;
  ai?: AiFeature;
}

declare global {
  interface Window {
    __vaniBridge?: ContentBridge;
  }
}
