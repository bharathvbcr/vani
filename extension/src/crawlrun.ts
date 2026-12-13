// "Crawl all pages → Vani" in the scrape drawer: runs crawler.ts on the page the user is on, shows its
// progress in the page, and hands the jobs to Vani through the ingest path (ingestJobs). It runs in the
// content script, where the board's own API is same-origin, and keeps going if the popup closes.

import { type CrawlProgress, type CrawlReport, type Http, type PageDeps, type PageScrape, crawlListing, describeCrawl, describeSend, readBody, sendCrawl } from "./crawler";
import type { UserTargetProfile } from "./relevance";
import { unreadSite, unreadSiteText } from "./jobsites";
import { scrapePageJobs, scrubPageUrl, workdayCompany } from "./scraper";

const MAX_PAGE_TITLE_BYTES = 300;
/**
 * The most postings the daemon's Workday adapter lists for a board with no `max_postings` of its
 * own (internal/sources/workday MaxPostings), which a board saved from here never has; a bigger
 * board saved as a daily search would fail on every run.
 */
export const DAEMON_WORKDAY_MAX = 5_000;
const MAX_PAGE_BYTES = 4 * 1024 * 1024;

export interface CrawlRunDeps {
  doc: Document;
  pageUrl: string;
  pageTitle: string;
  profile?: Partial<UserTargetProfile>;
  /** chrome.runtime.sendMessage, to the background. */
  send(msg: unknown): Promise<unknown>;
  /** For tests: the Workday API and the page loader's transport. */
  http?: Http;
  parseHtml?(html: string): Document;
}

export type CrawlSendStatus = "sent" | "partial" | "failed" | "skipped";

export interface CrawlRunOutcome {
  ok: boolean;
  sendStatus: CrawlSendStatus;
  sentCount: number;
  text: string;
  report: CrawlReport;
}

/** True only when a crawl reply represents a full send success; tolerates legacy `{ ok }` payloads without `sendStatus`. */
export function isCrawlSendOk(reply: { ok?: boolean; sendStatus?: CrawlSendStatus } | null | undefined): boolean {
  if (!reply) return false;
  if (reply.sendStatus !== undefined) return reply.ok === true && reply.sendStatus === "sent";
  return reply.ok === true;
}

/** Progress in words. */
export function progressText(p: CrawlProgress): string {
  if (p.phase === "listing") return `Listing the board… ${p.jobs} jobs found${p.of ? ` (about ${p.of} pages)` : ""}`;
  if (p.phase === "details") return `Reading descriptions ${p.done}/${p.of ?? "?"}…`;
  return `Page ${p.done}: ${p.jobs} jobs so far…`;
}

/** A page fetched and parsed inert (no script runs, nothing loads), its size bounded. */
function htmlLoader(deps: CrawlRunDeps, credentials: RequestCredentials = "omit"): PageDeps["load"] {
  const parse = deps.parseHtml ?? (typeof DOMParser === "undefined" ? undefined : (html: string) => new DOMParser().parseFromString(html, "text/html"));
  if (!parse) return undefined;
  const get = deps.http?.fetch ?? ((u: string, i: RequestInit) => globalThis.fetch(u, i));
  return async (url, signal) => {
    const res = await get(url, { signal, credentials, redirect: "error", headers: { Accept: "text/html" } });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    if (!/html/i.test(res.headers.get("content-type") ?? "")) throw new Error("the page is not HTML");
    return parse(await readBody(res, MAX_PAGE_BYTES));
  };
}

/** Separate pagination and detail loaders so detail fetches always omit browser credentials. */
function pageLoader(deps: CrawlRunDeps): { load: PageDeps["load"]; loadDetail: PageDeps["loadDetail"] } {
  return {
    load: htmlLoader(deps, "omit"),
    loadDetail: htmlLoader(deps, "omit"),
  };
}

const bytes = (s: string): number => new TextEncoder().encode(s).length;

/**
 * Crawl the listing `deps.pageUrl` shows and send it to Vani. Stop (the signal) ends the crawl and
 * sends nothing. The answer says what was read, what was left out and what Vani said, never more.
 */
export async function runCrawlToVani(
  deps: CrawlRunDeps,
  saveSearch: boolean,
  signal: AbortSignal,
  onStatus: (text: string) => void,
  opts?: { maxPages?: number; onlyUrls?: readonly string[] },
): Promise<CrawlRunOutcome> {
  const host = (() => { try { return new URL(deps.pageUrl).hostname; } catch { return ""; } })();
  const blocked = unreadSite(host);
  if (blocked) {
    // No page is read, clicked through or fetched on a site whose terms forbid it.
    const report: CrawlReport = { mode: "pages", jobs: [], listed: 0, requests: 0, parts: 0, shortened: 0, complete: false, notes: [unreadSiteText(blocked)] };
    return { ok: false, sendStatus: "skipped", sentCount: 0, text: `${unreadSiteText(blocked)} Nothing was sent.`, report };
  }
  const scrape =(d: Document, url: string): PageScrape => {
    const r = scrapePageJobs(d, host, deps.profile, url);
    return { jobs: r.jobs.map(j => ({ title: j.title, company: j.company, location: j.location, url: j.url, snippet: j.description || j.snippet, posted: j.posted })), unread: r.unread, ...(r.boardTotal !== undefined ? { boardTotal: r.boardTotal } : {}) };
  };
  const { load, loadDetail } = pageLoader(deps);
  const abortSleep = (ms: number): Promise<void> => {
    if (deps.http) return deps.http.sleep(ms);
    if (signal.aborted) return Promise.resolve();
    return new Promise(resolve => {
      const done = () => {
        signal.removeEventListener("abort", onAbort);
        resolve();
      };
      const onAbort = () => {
        clearTimeout(timer);
        done();
      };
      const timer = setTimeout(done, ms);
      signal.addEventListener("abort", onAbort, { once: true });
    });
  };
  const pageDeps: PageDeps = { scrape, load, loadDetail, sleep: abortSleep };
  const company = workdayCompany(deps.doc); // the board's API does not name it
  onStatus(opts?.maxPages === 1 ? "Reading full descriptions…" : "Starting the crawl…");
  const report = await crawlListing(deps.doc, deps.pageUrl, pageDeps, {
    signal,
    profile: deps.profile,
    company: company || undefined,
    ...(deps.parseHtml ? { parseHtml: deps.parseHtml } : {}),
    ...(opts?.maxPages !== undefined ? { maxPages: opts.maxPages } : {}),
    ...(opts?.onlyUrls ? { onlyUrls: new Set(opts.onlyUrls) } : {}),
    onProgress: p => onStatus(progressText(p)),
  }, deps.http);
  const read = opts?.maxPages === 1 && report.complete
    ? `Read ${report.jobs.length} job${report.jobs.length === 1 ? "" : "s"} with full descriptions.`
    : describeCrawl(report);
  if (signal.aborted) return { ok: false, sendStatus: "skipped", sentCount: 0, text: `Stopped. ${read} Nothing was sent.`, report };
  if (report.jobs.length === 0) return { ok: false, sendStatus: "skipped", sentCount: 0, text: `${read} Nothing to send.`, report };

  const pageUrl = scrubPageUrl(deps.pageUrl);
  if (!pageUrl) return { ok: false, sendStatus: "skipped", sentCount: 0, text: `${read} This page has no web address Vani can use, so nothing was sent.`, report };
  const tooBig = report.mode === "workday" && Math.max(report.expected ?? 0, report.listed) > DAEMON_WORKDAY_MAX;
  const save = saveSearch && pageUrl.startsWith("https://") && !tooBig;
  const page = { url: pageUrl, title: bytes(deps.pageTitle) <= MAX_PAGE_TITLE_BYTES ? deps.pageTitle : "" };
  onStatus(`Sending ${report.jobs.length} jobs to Vani…`);
  const sent = await sendCrawl(report, page, save, deps.send, signal);
  const sendOutcome = describeSend(sent);
  const sendStatus: CrawlSendStatus = sendOutcome.ok
    ? "sent"
    : sent.stopped && (sent.sent > 0 || sent.outcomes.some(o => o.ok))
      ? "partial"
      : sent.outcomes.length === 0 && signal.aborted
        ? "skipped"
        : "failed";
  // Each part is a sentence of its own; its own closing stop is dropped so none ends in "..".
  const bare = (s: string) => s.replace(/[.\s]+$/, "");
  const vani = bare(sendOutcome.text);
  const notSaved = !saveSearch || save ? ""
    : tooBig ? ` The search was not saved: this board has over ${DAEMON_WORKDAY_MAX} jobs, more than Vani's daily Workday listing reads; narrow it with a search or filter and crawl again to save it.`
      : " The search was not saved (the page is not https).";
  return {
    ok: sendStatus === "sent",
    sendStatus,
    sentCount: sent.sent,
    text: `${read} Vani: ${vani}.${sent.leftOut ? ` ${bare(sent.leftOut)}.` : ""}${notSaved}`,
    report,
  };
}

let running: AbortController | null = null;
let lastCrawlStatus = "";
type CrawlStateListener = (active: boolean, status: string) => void;
const listeners = new Set<CrawlStateListener>();

function notifyCrawlState(status?: string): void {
  if (status !== undefined) lastCrawlStatus = status;
  const active = running !== null;
  for (const fn of listeners) {
    try { fn(active, lastCrawlStatus); } catch {}
  }
}

/** Subscribe to active crawl / full-JD save transitions across drawer, panel, and popup. */
export function onCrawlState(fn: CrawlStateListener): () => void {
  listeners.add(fn);
  return () => { listeners.delete(fn); };
}

/** Current crawl/full-JD state for reconnecting UI controls. */
export function crawlStatus(): { running: boolean; status: string } {
  return { running: running !== null, status: lastCrawlStatus };
}

/** Abort any running crawl or full-JD save on this page immediately. */
export function stopCrawl(): boolean {
  if (!running) return false;
  running.abort();
  notifyCrawlState("Stopping…");
  return true;
}

/** True while a live crawl or full-JD save is active on this page. */
export function isCrawlRunning(): boolean {
  return running !== null;
}

/**
 * Run a crawl/full-JD save under the page-level single-flight lock so the floating drawer
 * and the toolbar popup cannot overlap.
 */
export async function runLockedCrawl(
  deps: CrawlRunDeps,
  saveSearch: boolean,
  onStatus: (text: string) => void,
  opts?: { maxPages?: number; onlyUrls?: readonly string[] },
): Promise<CrawlRunOutcome> {
  const empty: CrawlReport = { mode: "pages", jobs: [], listed: 0, requests: 0, parts: 0, shortened: 0, complete: false, notes: [] };
  if (running) {
    return { ok: false, sendStatus: "skipped", sentCount: 0, text: "A crawl is already running on this page.", report: empty };
  }
  const ac = new AbortController();
  running = ac;
  const say = (t: string) => {
    notifyCrawlState(t);
    onStatus(t);
  };
  notifyCrawlState(opts?.maxPages === 1 ? "Reading full descriptions…" : "Starting the crawl…");
  try {
    const r = await runCrawlToVani(deps, saveSearch, ac.signal, say, opts);
    notifyCrawlState(r.text);
    return r;
  } catch (e: unknown) {
    const msg = `The crawl failed: ${e instanceof Error ? e.message : String(e)}`;
    notifyCrawlState(msg);
    return { ok: false, sendStatus: "failed", sentCount: 0, text: msg, report: empty };
  } finally {
    running = null;
    notifyCrawlState();
  }
}
