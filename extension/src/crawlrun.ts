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

/** Progress in words. */
export function progressText(p: CrawlProgress): string {
  if (p.phase === "listing") return `Listing the board… ${p.jobs} jobs found${p.of ? ` (about ${p.of} pages)` : ""}`;
  if (p.phase === "details") return `Reading descriptions ${p.done}/${p.of ?? "?"}…`;
  return `Page ${p.done}: ${p.jobs} jobs so far…`;
}

/** A same-listing page fetched and parsed inert (no script runs, nothing loads), its size bounded. */
function pageLoader(deps: CrawlRunDeps): PageDeps["load"] {
  const parse = deps.parseHtml ?? (typeof DOMParser === "undefined" ? undefined : (html: string) => new DOMParser().parseFromString(html, "text/html"));
  if (!parse) return undefined;
  const get = deps.http?.fetch ?? ((u: string, i: RequestInit) => globalThis.fetch(u, i));
  return async (url, signal) => {
    const res = await get(url, { signal, credentials: "same-origin", redirect: "error", headers: { Accept: "text/html" } });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    if (!/html/i.test(res.headers.get("content-type") ?? "")) throw new Error("the page is not HTML");
    return parse(await readBody(res, MAX_PAGE_BYTES));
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
): Promise<{ text: string; report: CrawlReport }> {
  const host = (() => { try { return new URL(deps.pageUrl).hostname; } catch { return ""; } })();
  const blocked = unreadSite(host);
  if (blocked) {
    // No page is read, clicked through or fetched on a site whose terms forbid it.
    const report: CrawlReport = { mode: "pages", jobs: [], listed: 0, requests: 0, parts: 0, shortened: 0, complete: false, notes: [unreadSiteText(blocked)] };
    return { text: `${unreadSiteText(blocked)} Nothing was sent.`, report };
  }
  const scrape =(d: Document, url: string): PageScrape => {
    const r = scrapePageJobs(d, host, deps.profile, url);
    return { jobs: r.jobs.map(j => ({ title: j.title, company: j.company, location: j.location, url: j.url, snippet: j.description || j.snippet, posted: j.posted })), unread: r.unread, ...(r.boardTotal !== undefined ? { boardTotal: r.boardTotal } : {}) };
  };
  const loader = pageLoader(deps);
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
  const pageDeps: PageDeps = { scrape, load: loader, loadDetail: loader, sleep: abortSleep };
  const company = workdayCompany(deps.doc); // the board's API does not name it
  onStatus(opts?.maxPages === 1 ? "Reading full descriptions…" : "Starting the crawl…");
  const report = await crawlListing(deps.doc, deps.pageUrl, pageDeps, {
    signal,
    profile: deps.profile,
    company: company || undefined,
    ...(opts?.maxPages !== undefined ? { maxPages: opts.maxPages } : {}),
    ...(opts?.onlyUrls ? { onlyUrls: new Set(opts.onlyUrls) } : {}),
    onProgress: p => onStatus(progressText(p)),
  }, deps.http);
  const read = opts?.maxPages === 1 && report.complete
    ? `Read ${report.jobs.length} job${report.jobs.length === 1 ? "" : "s"} with full descriptions.`
    : describeCrawl(report);
  if (signal.aborted) return { text: `Stopped. ${read} Nothing was sent.`, report };
  if (report.jobs.length === 0) return { text: `${read} Nothing to send.`, report };

  const pageUrl = scrubPageUrl(deps.pageUrl);
  if (!pageUrl) return { text: `${read} This page has no web address Vani can use, so nothing was sent.`, report };
  const tooBig = report.mode === "workday" && Math.max(report.expected ?? 0, report.listed) > DAEMON_WORKDAY_MAX;
  const save = saveSearch && pageUrl.startsWith("https://") && !tooBig;
  const page = { url: pageUrl, title: bytes(deps.pageTitle) <= MAX_PAGE_TITLE_BYTES ? deps.pageTitle : "" };
  onStatus(`Sending ${report.jobs.length} jobs to Vani…`);
  const sent = await sendCrawl(report, page, save, deps.send, signal);
  // Each part is a sentence of its own; its own closing stop is dropped so none ends in "..".
  const bare = (s: string) => s.replace(/[.\s]+$/, "");
  const vani = bare(describeSend(sent).text);
  const notSaved = !saveSearch || save ? ""
    : tooBig ? ` The search was not saved: this board has over ${DAEMON_WORKDAY_MAX} jobs, more than Vani's daily Workday listing reads; narrow it with a search or filter and crawl again to save it.`
      : " The search was not saved (the page is not https).";
  return { text: `${read} Vani: ${vani}.${sent.leftOut ? ` ${bare(sent.leftOut)}.` : ""}${notSaved}`, report };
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
): Promise<{ ok: boolean; text: string; report: CrawlReport }> {
  const empty: CrawlReport = { mode: "pages", jobs: [], listed: 0, requests: 0, parts: 0, shortened: 0, complete: false, notes: [] };
  if (running) {
    return { ok: false, text: "A crawl is already running on this page.", report: empty };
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
    const ok = !ac.signal.aborted && r.report.jobs.length > 0 && !r.text.includes("does not read");
    return { ok, text: r.text, report: r.report };
  } catch (e: unknown) {
    const msg = `The crawl failed: ${e instanceof Error ? e.message : String(e)}`;
    notifyCrawlState(msg);
    return { ok: false, text: msg, report: empty };
  } finally {
    running = null;
    notifyCrawlState();
  }
}

/**
 * The drawer row: a "Crawl all pages → Vani" button, a Stop button while it runs, and its status.
 * One crawl at a time per page. Status text is set as text, never as markup.
 */
export function crawlRow(doc: Document, deps: () => CrawlRunDeps, saveSearch: () => boolean, toast: (text: string) => void): HTMLElement {
  const row = doc.createElement("div");
  row.style.cssText = "display:flex;flex-direction:column;gap:4px;margin-top:4px;";
  const buttons = doc.createElement("div");
  buttons.style.cssText = "display:flex;gap:4px;";
  const go = doc.createElement("button");
  go.type = "button";
  go.textContent = "Crawl all pages → Vani";
  go.title = "Read every page of this listing and send its jobs to Vani. On Workday it reads the board's API and fetches descriptions; on LinkedIn it scrolls each page and clicks cards in the split pane to capture full descriptions; elsewhere it walks pagination and fetches same-origin posting pages";
  const stop = doc.createElement("button");
  stop.type = "button";
  stop.textContent = "Stop";
  stop.className = "s";
  stop.hidden = running === null;
  go.disabled = running !== null;
  const status = doc.createElement("div");
  status.setAttribute("role", "status");
  status.style.cssText = "font-size:10px;color:#cbd5e1;";
  if (running !== null && lastCrawlStatus) status.textContent = lastCrawlStatus;
  buttons.append(go, stop);
  row.append(buttons, status);

  onCrawlState((active, text) => {
    go.disabled = active;
    stop.hidden = !active;
    stop.disabled = active && running?.signal.aborted === true;
    if (text) status.textContent = text;
  });

  go.addEventListener("click", () => {
    if (running) { status.textContent = "A crawl is already running on this page."; return; }
    void runLockedCrawl(deps(), saveSearch(), t => { status.textContent = t; })
      .then(r => {
        status.textContent = r.text;
        toast(r.ok ? "Crawl finished; see the drawer for what Vani took." : "Crawl ended; see the drawer.");
      });
  });
  stop.addEventListener("click", () => {
    stop.disabled = true;
    if (stopCrawl()) status.textContent = "Stopping…";
  });
  return row;
}
