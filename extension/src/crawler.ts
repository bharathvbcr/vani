// Crawling a whole listing, not just the page on screen, and handing it to Vani (docs/EXTENSION_INGEST.md).
//
// Two modes, both started by the user and both bounded:
// - Workday boards are read through the board's own JSON listing API (same origin as the page, so the
//   content script needs no host permission). That API serves at most WORKDAY_WINDOW rows of one query:
//   it reports `total` capped at that number, and past it it serves page 1 again instead of an error.
//   A board bigger than the window is split by one of its own facets (each bucket under the window),
//   and a page that repeats page 1 ends the walk. Each job's description is then fetched for the most
//   relevant jobs, because Vani analyses the description it is sent and fetches none itself.
// - Any other listing is walked through its own pagination: the page's "next" / "load more" control is
//   clicked, or a rel=next link that stays on the same listing is fetched and parsed. Links that lead
//   anywhere else are never followed.
//
// Page content is untrusted: it only ever becomes data in an ingest batch, bounded by ingest.ts.

import { ID_PARAMS, isWorkdaySharedHost, workdaySharedPath } from "./applied";
import { MAX_DETAIL_DEPTH, MAX_DETAIL_NODES, clipBytes, excerpt, extractDetail, normalizeCapturedLocation, plainText } from "./detail";
import { isRecord } from "./guards";
import { type IngestOutcome, type IngestPage, type IngestSource, MAX_INGEST_JOBS, MAX_SNIPPET, buildIngestBatch, describeIngest, isIngestReply, leftOutText, prepareIngest, sendable } from "./ingest";
import { findLinkedInCardButton, findLinkedInNextButton, findLinkedInScrollContainer, isLinkedInHost, linkedInJobId, readLinkedInDetail } from "./linkedin";
import { type UserTargetProfile, rankListing } from "./relevance";
import { type HtmlParser, extractVisibleHtml } from "./visibletext";

export { clipBytes, excerpt, plainText };

export const WORKDAY_PAGE = 20;
/** The most rows one Workday listing query serves; offsets at or past it return page 1 again. */
export const WORKDAY_WINDOW = 2000;
const MAX_SPLIT_DEPTH = 3;
const MAX_BODY_BYTES = 4 * 1024 * 1024;
const MAX_FACET_PARAMS = 20;
/** The longest search text a crawl sends Workday. */
const MAX_SEARCH_CHARS = 200;
/** Facet values taken from the page's URL. */
const MAX_FACET_VALUES = 200;
/** Facet values read from an answer; a facet with more is partial and never used to split. */
const MAX_ANSWER_FACET_VALUES = 1000;
const MAX_ROWS = 10_000;
const MAX_RETRIES = 2;
/** Descriptions that fail in a row before the rest are not tried: the board is refusing them. */
const MAX_DETAIL_FAILS_IN_ROW = 8;
/**
 * Workday descriptions a crawl fetches by default, most relevant first: one request to the board each, so a
 * budget of requests, not a send bound (the send itself takes any number, in MAX_INGEST_JOBS batches).
 * Jobs past it are listed, counted in the notes and not sent.
 */
export const DEFAULT_WORKDAY_DETAILS = 200;
/** Descriptions a generic DOM crawl fetches by default from same-origin posting URLs, most relevant first. */
export const DEFAULT_PAGE_DETAILS = 50;
/** Descriptions a live-DOM LinkedIn crawl captures by clicking cards in the split pane, most relevant first. */
export const DEFAULT_LINKEDIN_DETAILS = 1000;
/** Default maximum pages walked on LinkedIn search results. */
export const DEFAULT_LINKEDIN_PAGES = 40;
const MAX_PAGE_DETAIL_FAILS_IN_ROW = 5;
const THIN_SNIPPET_BYTES = 400;
const MAX_LINKEDIN_SCROLL_STEPS = 30;

function hostOfUrl(raw: string): string {
  try {
    return new URL(raw).hostname.toLowerCase();
  } catch {
    return "";
  }
}

export interface CrawlOptions {
  /** Stops the crawl; what was collected so far is still returned. */
  signal?: AbortSignal;
  /** Most HTTP requests in one crawl (listing pages plus details). */
  maxRequests?: number;
  /** Most job descriptions fetched; the most relevant jobs are fetched first. */
  maxDetails?: number;
  /** Most pages walked in DOM mode. */
  maxPages?: number;
  /** Most jobs kept. */
  maxJobs?: number;
  /** Pause before each request after the first, in ms. */
  delayMs?: number;
  /** Per-request timeout, in ms. */
  timeoutMs?: number;
  /** Requests in flight at once in Workday mode (facet buckets, descriptions); 1 to 6. */
  concurrency?: number;
  /** The whole Workday crawl's time bound, in ms (default 15 minutes). */
  deadlineMs?: number;
  /** How long a clicked "next" may take to change the list, in ms. */
  pageWaitMs?: number;
  /** How long a clicked split-pane job card may take to load its detail pane, in ms. */
  detailWaitMs?: number;
  /** Optional subset of listing job URLs whose descriptions and rows should be captured and returned. */
  onlyUrls?: ReadonlySet<string>;
  /** The company the jobs belong to; Workday's API does not name it. */
  company?: string;
  /** Optional inert HTML parser for filtering HTML descriptions (e.g. Workday CXS jobDescription). */
  parseHtml?: HtmlParser;
  /** Optional Document providing a defaultView/DOMParser context. */
  doc?: Document;
  profile?: Partial<UserTargetProfile>;
  onProgress?: (p: CrawlProgress) => void;
}

export interface CrawlProgress {
  phase: "listing" | "details" | "pages";
  /** Requests made, details fetched, or pages walked so far. */
  done: number;
  /** The phase's planned size when known. */
  of?: number;
  jobs: number;
}

export interface CrawlReport {
  mode: "workday" | "pages";
  /** Jobs ready to send, each with a description when one could be read. */
  jobs: IngestSource[];
  /** Jobs listed on the board. In Workday mode this counts rows whose description was not fetched too. */
  listed: number;
  /** The board's own count of matching jobs when it gives one (Workday, from its facets). */
  expected?: number;
  requests: number;
  /** Workday mode: queries the board was split into. DOM mode: pages walked. */
  parts: number;
  /** Descriptions shortened to fit the ingest bound. */
  shortened: number;
  /** True only when the walk reached the listing's end with nothing left out. */
  complete: boolean;
  /** Why the walk stopped early or what it left out, in words. Empty when complete. */
  notes: string[];
}

class Stop extends Error {}

export interface Http {
  fetch(url: string, init: RequestInit): Promise<Response>;
  sleep(ms: number): Promise<void>;
}

const defaultHttp = (): Http => ({
  fetch: (url, init) => globalThis.fetch(url, init),
  sleep: ms => new Promise(r => setTimeout(r, ms)),
});

const bytes = (s: string): number => new TextEncoder().encode(s).length;

function clean(s: unknown): string {
  return typeof s === "string" ? s.replace(/\s+/g, " ").trim() : "";
}

/** Text that says something: at least one letter or digit. */
const hasText = (s: string): boolean => /[\p{L}\p{N}]/u.test(s);

/**
 * `fn` over `items` with at most `n` in flight. After the first failure no new item starts, every
 * started one is awaited (nothing keeps running once this returns), and that failure is rethrown.
 */
export async function pool<T>(items: readonly T[], n: number, fn: (item: T) => Promise<void>): Promise<void> {
  let next = 0;
  let failure: { e: unknown } | null = null;
  const worker = async (): Promise<void> => {
    while (failure === null && next < items.length) {
      const item = items[next++]!;
      try {
        await fn(item);
      } catch (e) {
        failure ??= { e };
      }
    }
  };
  await Promise.all(Array.from({ length: Math.max(1, Math.min(n, items.length)) }, worker));
  if (failure !== null) throw (failure as { e: unknown }).e;
}

// ---------------------------------------------------------------- Workday

export interface WorkdayBoard {
  origin: string;
  tenant: string;
  site: string;
  searchText: string;
  /** Facets the page has applied (multi-select within a facet is OR, across facets AND). */
  facets: Record<string, string[]>;
  /** Set when the page's search or filters were past a bound and cut: the crawl is then not the listing the page shows. */
  cut?: string;
}

const WD_HOST = /^([a-z0-9][a-z0-9-]{0,62})\.wd\d{1,3}\.myworkdayjobs\.com$/i;
const WD_LOCALE = /^[a-z]{2}(-[A-Za-z]{2,4})?$/;
const WD_SITE = /^[A-Za-z0-9_-]{1,100}$/;
const WD_FACET_NAME = /^[A-Za-z][A-Za-z0-9_]{0,63}$/;
const WD_FACET_ID = /^[0-9a-f]{32}$/i;
const WD_PATH = /^\/job\/[^?#\s]{1,1000}$/;

/** The Workday board a page belongs to, with the search and facets it shows; null when it is not one. */
export function parseWorkdayBoard(href: string): WorkdayBoard | null {
  let u: URL;
  try {
    u = new URL(href);
  } catch {
    return null;
  }
  const shared = isWorkdaySharedHost(u.hostname);
  const host = shared ? null : WD_HOST.exec(u.hostname);
  if (u.protocol !== "https:" || (!shared && !host) || u.port !== "") return null;
  const segs = u.pathname.split("/").filter(Boolean);
  if (segs[0] && WD_LOCALE.test(segs[0])) segs.shift();
  // The shared host names no tenant, so the path does: recruiting/{tenant}/{site} (Go: deriveBoard).
  let tenant = host ? host[1]!.toLowerCase() : "";
  let site = segs[0] ?? "";
  if (shared) {
    const s = workdaySharedPath(segs);
    if (s === null || !WD_SITE.test(s.tenant)) return null;
    ({ tenant, site } = s);
  }
  if (!WD_SITE.test(site) || site === "job" || site === "wday") return null;
  const facets: Record<string, string[]> = {};
  // A cut filter or search changes which jobs the crawl reads (fewer values narrow it, a dropped filter
  // widens it), so every cut is named, never made in silence.
  const cuts: string[] = [];
  let names = 0;
  for (const name of new Set(u.searchParams.keys())) {
    if (name === "q" || !WD_FACET_NAME.test(name)) continue;
    const ids = u.searchParams.getAll(name).flatMap(v => v.split(",")).filter(v => WD_FACET_ID.test(v));
    if (ids.length === 0) continue;
    if (++names > MAX_FACET_PARAMS) continue;
    const unique = [...new Set(ids)];
    if (unique.length > MAX_FACET_VALUES) cuts.push(`the page's ${name} filter has ${unique.length} values and the crawl reads the first ${MAX_FACET_VALUES}`);
    facets[name] = unique.slice(0, MAX_FACET_VALUES);
  }
  if (names > MAX_FACET_PARAMS) cuts.unshift(`the page applies ${names} filters and the crawl reads the first ${MAX_FACET_PARAMS}`);
  const q = u.searchParams.get("q") ?? "";
  if (q.length > MAX_SEARCH_CHARS) cuts.push(`the page's search is ${q.length} characters and the crawl reads the first ${MAX_SEARCH_CHARS}`);
  return {
    origin: u.origin,
    tenant,
    site,
    searchText: q.slice(0, MAX_SEARCH_CHARS),
    facets,
    ...(cuts.length > 0 ? { cut: cuts.join("; ") } : {}),
  };
}

interface Row { title: string; path: string; location: string; posted: string }
interface FacetChoice {
  param: string;
  values: Array<{ id: string; count: number }>;
  /** Some values were unreadable or past the bound: its buckets do not cover what it counts. */
  partial?: boolean;
}
/** `total` is null when the answer gave none that can be believed. */
interface ListPage { total: number | null; rows: Row[]; facets: FacetChoice[] }

/** The facets a listing answer offers, nested groups (Workday's location group) flattened. */
export function readFacets(raw: unknown): FacetChoice[] {
  const out: FacetChoice[] = [];
  const visit = (f: unknown, depth: number): void => {
    if (!isRecord(f) || depth > 3 || out.length >= 50) return;
    const param = typeof f.facetParameter === "string" ? f.facetParameter : "";
    const all = Array.isArray(f.values) ? f.values : [];
    let partial = all.length > MAX_ANSWER_FACET_VALUES;
    const leaf: Array<{ id: string; count: number }> = [];
    const ids = new Set<string>();
    for (const v of all.slice(0, MAX_ANSWER_FACET_VALUES)) {
      if (!isRecord(v)) { partial = true; continue; }
      if (Array.isArray(v.values)) { visit(v, depth + 1); continue; }
      const id = typeof v.id === "string" ? v.id.toLowerCase() : "";
      const count = typeof v.count === "number" && Number.isFinite(v.count) && v.count >= 0 ? v.count : -1;
      if (!WD_FACET_ID.test(id) || count < 0) { partial = true; continue; }
      if (ids.has(id)) continue; // the same bucket twice would be walked twice
      ids.add(id);
      leaf.push({ id, count });
    }
    if (WD_FACET_NAME.test(param) && leaf.length > 0) out.push(partial ? { param, values: leaf, partial } : { param, values: leaf });
  };
  if (Array.isArray(raw)) for (const f of raw) visit(f, 0);
  return out;
}

/**
 * The facet to split an over-window query by: one the query has not applied, whose buckets add up to
 * every job (a facet some jobs lack would lose them), with the fewest buckets still over the window.
 * Location facets come last: a job in three places is in three buckets. Null when none can split.
 */
export function chooseSplit(facets: readonly FacetChoice[], applied: Record<string, string[]>): (FacetChoice & { sum: number }) | null {
  const open = facets
    .filter(f => !f.partial && !(f.param in applied) && f.values.filter(v => v.count > 0).length >= 2)
    .map(f => ({ ...f, sum: f.values.reduce((a, v) => a + v.count, 0), loc: /location/i.test(f.param) }));
  if (open.length === 0) return null;
  const plain = open.filter(f => !f.loc);
  const expected = Math.max(...(plain.length > 0 ? plain : open).map(f => f.sum));
  // Location before the oversized count: its counts are inflated, so "fewer buckets over" proves nothing.
  const rank = (f: (typeof open)[number]): number[] => [
    f.sum >= expected ? 0 : 1,
    f.loc ? 1 : 0,
    f.values.filter(v => v.count >= WORKDAY_WINDOW).length,
    f.values.length,
  ];
  open.sort((a, b) => {
    const ra = rank(a), rb = rank(b);
    for (let i = 0; i < ra.length; i++) if (ra[i] !== rb[i]) return ra[i]! - rb[i]!;
    return 0;
  });
  const best = open[0]!;
  return { param: best.param, values: best.values, sum: best.sum };
}

/**
 * The board's own count of jobs: the total when under the window, else the largest sum of a facet's
 * buckets (facets count past the window). `corroborated` says two independent facets agree on it (or
 * the total itself is believable); one facet alone cannot show which jobs it leaves out.
 */
export function expectedTotal(total: number | null, facets: readonly FacetChoice[], applied: Record<string, string[]> = {}): { count: number; corroborated: boolean } {
  // Under the window the total is the board's own count of this query.
  if (total !== null && total < WORKDAY_WINDOW) return { count: total, corroborated: true };
  // A facet the query applies counts its other options across the whole board (so they can be added),
  // never this query's jobs: it is left out.
  const plain = facets.filter(f => !f.partial && !(f.param in applied) && !/location/i.test(f.param));
  const sums = plain.map(f => f.values.reduce((a, v) => a + v.count, 0));
  const count = Math.max(total ?? 0, ...sums);
  return { count, corroborated: sums.filter(s => s === count).length >= 2 };
}

/** A listing row's job path: under /job/, with no dot segment, encoded separator or backslash to climb out of it. */
export function safeJobPath(p: string): boolean {
  if (!WD_PATH.test(p) || p.includes("\\") || p.includes("//") || /%(2e|2f|5c)/i.test(p)) return false;
  return p.split("/").every(s => s !== "." && s !== "..");
}

/** Rows read from one listing answer; it asks for WORKDAY_PAGE, so more is a board ignoring the limit. */
const MAX_ANSWER_ROWS = 100;

/** An answer's rows; `over` counts rows past MAX_ANSWER_ROWS, which are not read. */
export function readRows(raw: unknown): { rows: Row[]; bad: number; over: number } {
  const rows: Row[] = [];
  let bad = 0;
  if (!Array.isArray(raw)) return { rows, bad, over: 0 };
  const over = Math.max(0, raw.length - MAX_ANSWER_ROWS);
  for (const r of raw.slice(0, MAX_ANSWER_ROWS)) {
    const title = isRecord(r) ? clean(r.title) : "";
    const path = isRecord(r) && typeof r.externalPath === "string" ? r.externalPath : "";
    if (!title || !safeJobPath(path)) { bad++; continue; }
    rows.push({ title, path, location: clean(r.locationsText), posted: clean(r.postedOn) });
  }
  return { rows, bad, over };
}

interface Ctx {
  http: Http;
  opts: Required<Pick<CrawlOptions, "maxRequests" | "delayMs" | "timeoutMs">> & CrawlOptions;
  requests: number;
  notes: string[];
  concurrency: number;
  /** Epoch ms past which no request starts. */
  deadline: number;
  /** Cleared by anything that leaves a job out. */
  complete: boolean;
  parts: number;
  expected?: number;
  corroborated?: boolean;
}

/** A note once, however many parts of the board hit it. */
function note(ctx: Ctx, s: string): void {
  if (!ctx.notes.includes(s)) ctx.notes.push(s);
}

/** Progress to the caller; a throwing callback never ends the crawl. */
function progress(ctx: Ctx, p: CrawlProgress): void {
  try { ctx.opts.onProgress?.(p); } catch { /* the caller's problem, not the crawl's */ }
}

class TooLarge extends Error {}

/** The body as text, refused (and the stream cancelled) the moment it passes `max` bytes. */
export async function readBody(res: Response, max: number): Promise<string> {
  const declared = Number(res.headers.get("content-length") ?? "");
  if (Number.isFinite(declared) && declared > max) throw new TooLarge("the board's answer is too large");
  const reader = res.body?.getReader();
  if (!reader) {
    const t = await res.text();
    if (bytes(t) > max) throw new TooLarge("the board's answer is too large");
    return t;
  }
  const chunks: Uint8Array[] = [];
  let n = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    n += value.byteLength;
    if (n > max) {
      await reader.cancel().catch(() => {});
      throw new TooLarge("the board's answer is too large");
    }
    chunks.push(value);
  }
  const all = new Uint8Array(n);
  let at = 0;
  for (const c of chunks) { all.set(c, at); at += c.byteLength; }
  return new TextDecoder().decode(all);
}

/** Remaining request timeout clamped to `deadline`, or `null` when the crawl deadline has elapsed. */
function clampTimeoutToDeadline(timeoutMs: number, deadline: number): { ms: number; clampedToDeadline: boolean } | null {
  const remaining = deadline - Date.now();
  if (remaining <= 0) return null;
  const bounded = Math.max(0, timeoutMs);
  return remaining <= bounded
    ? { ms: remaining, clampedToDeadline: true }
    : { ms: bounded, clampedToDeadline: false };
}

/** One bounded request: paced, timed out, retried on 429/5xx, its body size checked, its JSON parsed. */
async function requestJson(ctx: Ctx, url: string, init: RequestInit): Promise<unknown> {
  const deadlineStop = () => new Stop(deadlineNote(ctx.opts.deadlineMs ?? DEFAULT_DEADLINE_MS));
  for (let attempt = 0; ; attempt++) {
    if (ctx.opts.signal?.aborted) throw new Stop("stopped");
    if (ctx.requests > 0) await ctx.http.sleep(attempt > 0 ? ctx.opts.delayMs * 4 * attempt : ctx.opts.delayMs);
    if (ctx.opts.signal?.aborted) throw new Stop("stopped");
    const timeout = clampTimeoutToDeadline(ctx.opts.timeoutMs, ctx.deadline);
    if (!timeout) throw deadlineStop();
    // Checked after the pause and counted with no await in between, so parallel workers cannot overshoot it.
    if (ctx.requests >= ctx.opts.maxRequests) throw new Stop(`stopped at the limit of ${ctx.opts.maxRequests} requests`);
    ctx.requests++;
    const ac = new AbortController();
    const onAbort = () => ac.abort();
    ctx.opts.signal?.addEventListener("abort", onAbort);
    let timedOut = false;
    const timer = setTimeout(() => {
      timedOut = true;
      ac.abort();
    }, timeout.ms);
    let res: Response;
    let body: string;
    try {
      res = await ctx.http.fetch(url, { ...init, signal: ac.signal, credentials: "same-origin", redirect: "error" });
      body = res.ok ? await readBody(res, MAX_BODY_BYTES) : "";
    } catch (e) {
      if (ctx.opts.signal?.aborted) throw new Stop("stopped");
      if ((timedOut && timeout.clampedToDeadline) || Date.now() >= ctx.deadline) throw deadlineStop();
      if (e instanceof TooLarge) throw e; // the same answer again would be as large
      if (attempt < MAX_RETRIES) continue;
      throw new Error(ac.signal.aborted ? `timed out after ${ctx.opts.timeoutMs} ms` : `request failed: ${e instanceof Error ? e.message : String(e)}`);
    } finally {
      clearTimeout(timer);
      ctx.opts.signal?.removeEventListener("abort", onAbort);
    }
    if (!res.ok) {
      if ((res.status === 429 || res.status >= 500) && attempt < MAX_RETRIES) continue;
      throw new Error(`the board answered HTTP ${res.status}`);
    }
    try {
      return JSON.parse(body);
    } catch {
      throw new Error("the board's answer is not JSON");
    }
  }
}

async function listPage(ctx: Ctx, b: WorkdayBoard, facets: Record<string, string[]>, offset: number): Promise<ListPage> {
  const raw = await requestJson(ctx, `${b.origin}/wday/cxs/${b.tenant}/${b.site}/jobs`, {
    method: "POST",
    headers: { "Content-Type": "application/json", Accept: "application/json" },
    body: JSON.stringify({ appliedFacets: facets, limit: WORKDAY_PAGE, offset, searchText: b.searchText }),
  });
  // A body without the array is an error page or a new shape, never an empty board.
  if (!isRecord(raw) || !Array.isArray(raw.jobPostings)) throw new Error(`the listing at offset ${offset} has no jobPostings`);
  const { rows, bad, over } = readRows(raw.jobPostings);
  if (bad > 0) {
    ctx.complete = false;
    note(ctx, `${bad} listing row${bad === 1 ? "" : "s"} at offset ${offset} had no title or usable job link`);
  }
  if (over > 0) {
    ctx.complete = false;
    note(ctx, `the listing at offset ${offset} answered ${over} row${over === 1 ? "" : "s"} past the ${MAX_ANSWER_ROWS} read from one answer`);
  }
  const total = typeof raw.total === "number" && Number.isInteger(raw.total) && raw.total >= 0 ? raw.total : null;
  return { total, rows, facets: readFacets(raw.facets) };
}

/**
 * Every row of one query into `seen`. Over the window the query is split by a facet; a page that
 * starts like page 1 is Workday serving page 1 again, and ends the walk.
 */
async function walkQuery(ctx: Ctx, b: WorkdayBoard, facets: Record<string, string[]>, depth: number, seen: Map<string, Row>): Promise<void> {
  const first = await listPage(ctx, b, facets, 0);
  ctx.parts++;
  const est = expectedTotal(first.total, first.facets, facets);
  if (depth === 0) {
    ctx.expected = est.count;
    ctx.corroborated = est.corroborated;
  }
  const here = new Set<string>(); // this query's rows, apart from what other buckets found
  const add = (rows: Row[]): number => {
    let n = 0;
    for (const r of rows) {
      if (here.has(r.path)) continue;
      here.add(r.path);
      n++;
      if (seen.has(r.path)) continue;
      if (seen.size >= MAX_ROWS) { ctx.complete = false; throw new Stop(`stopped at ${MAX_ROWS} jobs`); }
      seen.set(r.path, r);
    }
    return n;
  };
  const tell = () => progress(ctx, { phase: "listing", done: ctx.requests, of: ctx.expected ? Math.ceil(ctx.expected / WORKDAY_PAGE) : undefined, jobs: seen.size });
  add(first.rows);
  tell();

  // Over the window by the board's own count (its total, or its facets when the total is missing).
  if (est.count >= WORKDAY_WINDOW) {
    const split = depth < MAX_SPLIT_DEPTH ? chooseSplit(first.facets, facets) : null;
    if (split) {
      // Buckets of the top split run side by side; deeper splits run in turn, so in-flight requests stay at `concurrency`.
      const buckets = split.values.filter(v => v.count > 0);
      await pool(buckets, depth === 0 ? ctx.concurrency : 1, v => walkQuery(ctx, b, { ...facets, [split.param]: [v.id] }, depth + 1, seen));
      return;
    }
    ctx.complete = false;
    note(ctx, `a part of the board with ${WORKDAY_WINDOW}+ jobs could not be split further; only its first ${WORKDAY_WINDOW} were read`);
  }

  // Paged until a short page, an empty page, page 1 served again, or a page with nothing new; `total`
  // only says whether stopping there missed anything (a believable total, reached, means nothing was).
  const firstPath = first.rows[0]?.path;
  let ended: "short" | "empty" | "wrapped" | "stuck" | "window" = first.rows.length < WORKDAY_PAGE ? "short" : "window";
  for (let offset = WORKDAY_PAGE; ended === "window" && offset < WORKDAY_WINDOW; offset += WORKDAY_PAGE) {
    const page = await listPage(ctx, b, facets, offset);
    if (page.rows.length === 0) { ended = "empty"; break; }
    if (firstPath !== undefined && page.rows[0]?.path === firstPath) { ended = "wrapped"; break; }
    if (add(page.rows) === 0) { ended = "stuck"; break; }
    tell();
    if (page.rows.length < WORKDAY_PAGE) ended = "short";
  }
  const reached = first.total !== null && first.total < WORKDAY_WINDOW && here.size >= first.total;
  if (reached || ((ended === "short" || ended === "empty") && first.total === null)) return;
  if (ended === "short" || ended === "empty") {
    ctx.complete = false;
    note(ctx, `the board stopped listing at ${here.size} of the ${first.total} jobs it counts`);
  } else if (ended === "wrapped" || ended === "stuck") {
    ctx.complete = false;
    note(ctx, `the board ${ended === "wrapped" ? "served its first page again" : "repeated a page"} after ${here.size} jobs${first.total !== null ? ` of ${first.total}` : ""}`);
  } else if (est.count < WORKDAY_WINDOW) {
    ctx.complete = false;
    note(ctx, `a part of the board gave no usable count; only its first ${WORKDAY_WINDOW} jobs were read`);
  }
}

interface Detail { description: string; location: string; posted?: string; url?: string; title?: string; cut?: boolean }

/**
 * The leading path of a posting's public page: the site on a tenant host, recruiting/{tenant}/{site}
 * on the shared host, which has no tenant label to say whose site it is (Go: workday.pagePrefix).
 */
function pagePrefix(b: WorkdayBoard): { segs: string[]; sharedHost: boolean } {
  const sharedHost = isWorkdaySharedHost(b.origin.replace(/^https:\/\//, ""));
  return { segs: sharedHost ? ["recruiting", b.tenant, b.site] : [b.site], sharedHost };
}

/** The posting's own public link when it is this board's job page; anything else is ignored. */
function boardJobUrl(raw: unknown, b: WorkdayBoard): string | undefined {
  if (typeof raw !== "string" || raw.length > 2048) return undefined;
  try {
    const u = new URL(raw);
    if (u.origin !== b.origin || u.username || u.password) return undefined;
    const segs = u.pathname.split("/");
    const at = segs[1] && WD_LOCALE.test(segs[1]) ? 2 : 1;
    // Go compares the shared host's prefix without case (workday.storedPath); a tenant host's site is exact.
    const prefix = pagePrefix(b);
    const same = (a: string | undefined, want: string): boolean => (prefix.sharedHost ? a?.toLowerCase() === want.toLowerCase() : a === want);
    if (!prefix.segs.every((want, i) => same(segs[at + i], want)) || !safeJobPath(`/${segs.slice(at + prefix.segs.length).join("/")}`)) return undefined;
    u.hash = "";
    return u.href;
  } catch {
    return undefined;
  }
}

function readDetail(raw: unknown, b: WorkdayBoard, parseHtml?: HtmlParser, doc?: Document): Detail | null {
  const info = isRecord(raw) && isRecord(raw.jobPostingInfo) ? raw.jobPostingInfo : null;
  if (!info) return null;
  const places = [clean(info.location), ...(Array.isArray(info.additionalLocations) ? info.additionalLocations.slice(0, 200).map(clean) : [])].filter(Boolean);
  const location = normalizeCapturedLocation(places.join("; "));
  const start = typeof info.startDate === "string" && /^\d{4}-\d{2}-\d{2}$/.test(info.startDate) ? `${info.startDate}T00:00:00Z` : undefined;
  let cut = false;
  const text = extractVisibleHtml(typeof info.jobDescription === "string" ? info.jobDescription : "", {
    doc,
    parseHtml,
    maxNodes: MAX_DETAIL_NODES,
    maxDepth: MAX_DETAIL_DEPTH,
    onTruncated: () => { cut = true; },
  });
  return {
    description: hasText(text) ? text : "",
    ...(cut ? { cut } : {}),
    location,
    posted: start,
    url: boardJobUrl(info.externalUrl, b),
    title: clean(info.title) || undefined,
  };
}

/** The whole Workday board `b`: its listing, then the descriptions of its most relevant jobs. */
export async function crawlWorkday(b: WorkdayBoard, options: CrawlOptions = {}, http: Http = defaultHttp()): Promise<CrawlReport> {
  const deadlineMs = options.deadlineMs ?? 15 * 60_000;
  const ctx: Ctx = {
    http,
    opts: { maxRequests: 600, delayMs: 250, timeoutMs: 15_000, ...options, deadlineMs },
    requests: 0,
    notes: [],
    concurrency: Math.max(1, Math.min(6, Math.floor(options.concurrency ?? 3))),
    deadline: Date.now() + deadlineMs,
    complete: true,
    parts: 0,
  };
  const seen = new Map<string, Row>();
  const company = clean(options.company) || b.tenant;
  if (b.cut) {
    ctx.complete = false;
    note(ctx, b.cut);
  }
  try {
    await walkQuery(ctx, b, b.facets, 0, seen);
  } catch (e) {
    ctx.complete = false;
    note(ctx, e instanceof Stop ? e.message : `listing failed: ${e instanceof Error ? e.message : String(e)}`);
  }
  if (ctx.expected !== undefined && seen.size < ctx.expected && ctx.complete) {
    ctx.complete = false;
    note(ctx, `listed ${seen.size} of the ${ctx.expected} jobs the board counts`);
  }
  if (ctx.complete && ctx.expected !== undefined && ctx.expected >= WORKDAY_WINDOW && !ctx.corroborated) {
    ctx.complete = false;
    note(ctx, "the board's count rests on one facet, so jobs that facet leaves out cannot be ruled out");
  }

  const maxDetails = Math.max(0, Math.min(options.maxDetails ?? DEFAULT_WORKDAY_DETAILS, options.maxJobs ?? MAX_ROWS));
  const ranked = [...seen.values()]
    .map(r => ({ r, score: rankListing(r, options.profile) }))
    .sort((a, b2) => b2.score - a.score)
    .map(x => x.r);
  const slots: Array<IngestSource | undefined> = [];
  let shortened = 0;
  let failed = 0;
  let done = 0;
  const picked = ranked.slice(0, maxDetails);
  let failedInRow = 0;
  // A listing that failed part way still has its rows; only the user's stop ends the crawl here.
  if (options.signal?.aborted) {
    ctx.complete = false;
    note(ctx, "stopped");
  } else {
    try {
      await pool(picked.map((r, i) => ({ r, i })), ctx.concurrency, async ({ r, i }) => {
        let d: Detail | null = null;
        try {
          d = readDetail(
            await requestJson(ctx, `${b.origin}/wday/cxs/${b.tenant}/${b.site}${r.path}`, { method: "GET", headers: { Accept: "application/json" } }),
            b,
            options.parseHtml,
            options.doc,
          );
        } catch (e) {
          if (e instanceof Stop) throw e;
          d = null;
        }
        done++;
        if (!d || !d.description) {
          failed++;
          if (++failedInRow >= MAX_DETAIL_FAILS_IN_ROW) throw new Stop(`stopped after ${MAX_DETAIL_FAILS_IN_ROW} failures in a row`);
          return;
        }
        failedInRow = 0;
        const ex = excerpt(d.description);
        if (ex.shortened || d.cut) shortened++;
        const job: IngestSource = {
          title: d.title ?? r.title,
          company,
          location: d.location || r.location,
          url: d.url ?? `${b.origin}/${pagePrefix(b).segs.join("/")}${r.path}`,
          snippet: ex.text,
        };
        if (d.posted) job.posted = d.posted;
        slots[i] = job;
        progress(ctx, { phase: "details", done, of: picked.length, jobs: done - failed });
      });
    } catch (e) {
      ctx.complete = false;
      note(ctx, `descriptions ${e instanceof Error ? e.message : String(e)}`);
    }
  }
  const jobs = slots.filter((j): j is IngestSource => j !== undefined);
  if (failed > 0) {
    ctx.complete = false;
    note(ctx, `${failed} description${failed === 1 ? "" : "s"} could not be read; those jobs are not sent`);
  }
  if (seen.size > picked.length) {
    note(ctx, `${seen.size - picked.length} less relevant jobs were listed but not sent (descriptions fetched for the top ${picked.length})`);
  }
  const complete = ctx.complete && seen.size <= picked.length && jobs.length === picked.length;
  if (!complete && ctx.notes.length === 0) note(ctx, "stopped early");
  return {
    mode: "workday",
    jobs,
    listed: seen.size,
    expected: ctx.expected,
    requests: ctx.requests,
    parts: ctx.parts,
    shortened,
    complete,
    notes: ctx.notes,
  };
}

// ---------------------------------------------------------------- Any other listing

export interface PageJob { title: string; company: string; location: string; url: string; snippet: string; posted?: string }

/**
 * One document's listing; `unread` counts job links on it the scraper did not read (scraper.ts
 * MAX_PAGE_JOB_LINKS). `boardTotal` is the board's own count of its jobs when the page gives one.
 */
export interface PageScrape { jobs: readonly PageJob[]; unread: number; boardTotal?: number }

export interface PageDeps {
  /** The listing on one document (scraper.ts's scrapePageJobs, adapted). A bare array means nothing was left unread. */
  scrape(doc: Document, pageUrl: string): readonly PageJob[] | PageScrape;
  /** Fetch a same-listing URL and parse it; absent where no parser exists. */
  load?(url: string, signal: AbortSignal): Promise<Document>;
  /** Fetch a same-origin posting URL and parse it; absent where no parser exists. */
  loadDetail?(url: string, signal: AbortSignal): Promise<Document>;
  sleep(ms: number): Promise<void>;
}

// Whole-string matches only: "Next Gen Platform Engineer" or "Next slide" is not a pager.
const ARROWS = "[›»>→]{1,2}";
const NEXT_WORDS = "(go to |view )?(the )?next( page| results| set of results)?|more results";
const NEXT_TEXT = new RegExp(`^(${NEXT_WORDS})(\\s*${ARROWS})?$`, "i");
const ARROW_ONLY = new RegExp(`^${ARROWS}$`);
const MORE_TEXT = /^(load|show|see|view) more( jobs| results| positions| openings| roles)?$/i;
const PREV_TEXT = /^((go to )?(the )?(previous|prev)( page| results)?(\s*[‹«<←]{1,2})?|[‹«<←]{1,2}\s*(previous|prev)?)$/i;

/** A pager control's text (Next, Previous, Show more jobs, an arrow): a way through the listing, never a posting. */
export function isPagerText(text: string): boolean {
  const t = text.replace(/\s+/g, " ").trim();
  return NEXT_TEXT.test(t) || ARROW_ONLY.test(t) || MORE_TEXT.test(t) || PREV_TEXT.test(t);
}
/** Controls scanned for the pager; past this many, a missing pager is reported, never read as the end. */
const MAX_CONTROLS = 5000;

/** Disabled on itself or on one of its three nearest ancestors (Bootstrap disables the <li>). */
function disabled(el: Element): boolean {
  let n: Element | null = el;
  for (let up = 0; n && up < 4; up++, n = n.parentElement) {
    if (n.hasAttribute("disabled") || n.getAttribute("aria-disabled") === "true" || /\bdisabled\b/i.test(n.getAttribute("class") ?? "")) return true;
  }
  return false;
}

export type NextStep = { kind: "click"; el: HTMLElement } | { kind: "load"; url: string } | { kind: "none"; why?: string };

// Query parameters that only page through a listing; any other difference is a different search.
const PAGE_PARAM = /^(page|p|pg|pagenum|pagenumber|page_number|paged|offset|start|startrow|from|skip|cursor|after|pageindex|currentpage)$/i;

/**
 * Two URLs are pages of one listing: same origin, the same path (or one that differs only by a
 * trailing /page/N), and the same query apart from paging parameters.
 */
export function sameListing(a: string, b: string): boolean {
  let x: URL, y: URL;
  try {
    x = new URL(a);
    y = new URL(b);
  } catch {
    return false;
  }
  if (x.origin !== y.origin || (y.protocol !== "https:" && y.protocol !== "http:")) return false;
  const strip = (p: string) => p.replace(/\/+$/, "").replace(/\/page\/\d{1,5}$/i, "");
  if (strip(x.pathname) !== strip(y.pathname)) return false;
  const search = (u: URL) => [...u.searchParams].filter(([k]) => !PAGE_PARAM.test(k)).map(([k, v]) => `${k}=${v}`).sort().join("&");
  return search(x) === search(y);
}

/** The same document with only the fragment changed: a JS pager's link, to be clicked. */
function sameDocument(a: string, b: string): boolean {
  try {
    const x = new URL(a), y = new URL(b);
    x.hash = "";
    y.hash = "";
    return x.href === y.href;
  } catch {
    return false;
  }
}

/** A submit button inside a form would submit it and navigate the tab. */
function submits(el: HTMLElement): boolean {
  const form = (el as Partial<HTMLButtonElement>).form;
  return el.localName === "button" && form != null && (el.getAttribute("type") ?? "submit").toLowerCase() === "submit";
}

const UNSAFE_SCHEME = /^(javascript|vbscript|data):/i;
// eslint-disable-next-line no-control-regex
const hasUnsafeScheme = (href: string): boolean => UNSAFE_SCHEME.test(href.replace(/[\s\u0000-\u001f\u007f]+/g, ""));

/** The listing's own control for its next page, or why there is none to take. */
export function findNext(doc: Document, pageUrl: string): NextStep {
  const toStep = (el: HTMLElement | null, href: string): NextStep | null => {
    if (hasUnsafeScheme(href)) return { kind: "none", why: "the next-page link uses an unsafe scheme, so it was not followed" };
    let url = "";
    try { url = new URL(href, pageUrl).href; } catch { return { kind: "none", why: "the next-page link is not a link" }; }
    if (sameDocument(pageUrl, url)) return el ? { kind: "click", el } : null;
    if (!sameListing(pageUrl, url)) return { kind: "none", why: "the next-page link leaves this listing, so it was not followed" };
    // A real link would navigate the tab away (and end this script), so its page is fetched instead.
    return { kind: "load", url };
  };

  const rel = doc.querySelector('a[rel~="next"][href], link[rel~="next"][href]');
  const relHref = rel?.getAttribute("href");
  if (rel && relHref) {
    const step = toStep(rel.localName === "a" && !disabled(rel) ? rel as HTMLElement : null, relHref);
    if (step) return step;
  }

  const inCarousel = (el: HTMLElement): boolean => {
    if (typeof el.closest !== "function") return false;
    return el.closest('[aria-roledescription="carousel"], [data-testid*="carousel"]') !== null;
  };
  const found = doc.querySelectorAll('button, a, [role="button"]');
  const all = Array.from(found).slice(0, MAX_CONTROLS).filter(el => !inCarousel(el as HTMLElement)) as HTMLElement[];
  const label = (el: HTMLElement) => (el.getAttribute("aria-label") ?? "").replace(/\s+/g, " ").trim();
  const text = (el: HTMLElement) => (el.textContent ?? "").replace(/\s+/g, " ").trim();
  // Strongest signal first; a bare arrow (often a carousel's) only when nothing better is there.
  const tiers: Array<(el: HTMLElement) => boolean> = [
    el => el.getAttribute("data-uxi-element-id") === "next" || el.getAttribute("data-testid") === "pagination-controls-next-button-visible",
    el => NEXT_TEXT.test(label(el)) || NEXT_TEXT.test(text(el)),
    el => MORE_TEXT.test(text(el)) || MORE_TEXT.test(label(el)),
    el => ARROW_ONLY.test(text(el)) && label(el) === "",
  ];
  let next: HTMLElement | undefined;
  for (const tier of tiers) {
    const matches = all.filter(el => tier(el) && !submits(el));
    next = matches.find(el => !disabled(el));
    // Every match disabled is the last page: the listing's end.
    if (!next && matches.length > 0) return { kind: "none" };
    if (next) break;
  }
  if (!next) {
    return found.length > MAX_CONTROLS ? { kind: "none", why: `the page has over ${MAX_CONTROLS} links and buttons; its pager was not found among them` } : { kind: "none" };
  }
  const href = next.localName === "a" ? (next.getAttribute("href") ?? "").trim() : "";
  if (!href || href === "#") return { kind: "click", el: next };
  return toStep(next, href) ?? { kind: "none", why: "the next-page link could not be followed" };
}

const fingerprint = (jobs: readonly PageJob[]): string => `${jobs.length}|${jobs[0]?.url ?? ""}|${jobs[jobs.length - 1]?.url ?? ""}`;

const POSTING_UUID = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/i;
const POSTING_PATH_WORD = /\b(jobs?|careers?|positions?|openings?|apply|postings?|opportunities)\b/i;
const WORKABLE_SHORTCODE_PATH = /^\/(?:[^/]+\/)?j\/[A-Za-z0-9]{4,}(?:\/|$)/i;
const SENSITIVE_PATH_SEGMENT = /^(account|accounts|admin|api|auth|billing|graphql|login|logout|messages|oauth|profile|session|sessions|settings|signin|sign-in|signout|sign-out)$/i;
const NON_POSTING_PATH = /\/(?:premium|talent\/job-posting-redirect|jobs-tracker|jobs\/preferences|explore-career-insights)(?:\/|$)/i;

/** True when `path` matches a Workable shortcode posting path (`/j/<shortcode>` or `/<company>/j/<shortcode>`). */
export function isWorkableShortcodePath(path: string): boolean {
  return WORKABLE_SHORTCODE_PATH.test(path.replace(/\/{2,}/g, "/"));
}

/**
 * True when `rawUrl` is an http(s) URL without credentials whose path looks like a job posting
 * (matches `namesPosting` ID/UUID/Workable-shortcode patterns or `isJobLink` path keywords) and
 * avoids sensitive account/API/auth/billing/admin/settings paths.
 */
export function isAllowedPostingUrl(rawUrl: string): boolean {
  let u: URL;
  try {
    u = new URL(rawUrl);
  } catch {
    return false;
  }
  if ((u.protocol !== "http:" && u.protocol !== "https:") || u.username || u.password) return false;
  const rawPath = u.pathname.replace(/\/{2,}/g, "/");
  let decodedPath = rawPath;
  try {
    decodedPath = decodeURIComponent(rawPath).replace(/\/{2,}/g, "/");
  } catch {
    return false;
  }
  const hasSensitive = (path: string): boolean =>
    NON_POSTING_PATH.test(path) || path.split("/").some(seg => SENSITIVE_PATH_SEGMENT.test(seg));
  if (hasSensitive(rawPath) || hasSensitive(decodedPath)) return false;

  const hasPostingId =
    ID_PARAMS.some(p => (u.searchParams.get(p) ?? "").trim() !== "") ||
    rawPath.split("/").some(seg => /^\d+$/.test(seg) || /\d{4,}/.test(seg) || POSTING_UUID.test(seg)) ||
    isWorkableShortcodePath(rawPath);
  return hasPostingId || POSTING_PATH_WORD.test(rawPath);
}

/** Exact same http(s) origin as `a`, without credentials. */
function sameOriginHttp(a: string, b: string): boolean {
  try {
    const x = new URL(a);
    const y = new URL(b);
    return (x.protocol === "http:" || x.protocol === "https:") &&
      (y.protocol === "http:" || y.protocol === "https:") &&
      x.origin === y.origin &&
      !y.username &&
      !y.password;
  } catch {
    return false;
  }
}

/** Same-origin http(s) URL that also passes posting-path allowlist checks for detail fetching. */
export function isAllowedDetailUrl(pageUrl: string, detailUrl: string): boolean {
  return sameOriginHttp(pageUrl, detailUrl) && isAllowedPostingUrl(detailUrl);
}

/** A job link as a dedupe key: the URL as parsed (host lowercased, path case kept), without a trailing slash or fragment. */
function jobKey(url: string): string {
  try {
    const u = new URL(url);
    u.hash = "";
    return u.href.replace(/\/$/, "");
  } catch {
    return "";
  }
}

function readScrape(s: readonly PageJob[] | PageScrape): PageScrape {
  if (Array.isArray(s)) return { jobs: s, unread: 0 };
  const p = s as PageScrape;
  const unread = Number.isFinite(p.unread) && p.unread > 0 ? Math.trunc(p.unread) : 0;
  const total = p.boardTotal;
  const boardTotal = typeof total === "number" && Number.isInteger(total) && total > 0 ? total : undefined;
  return { jobs: Array.isArray(p.jobs) ? p.jobs : [], unread, ...(boardTotal !== undefined ? { boardTotal } : {}) };
}

const DEFAULT_DEADLINE_MS = 15 * 60_000;
const DEFAULT_PAGE_REQUESTS = 600;

function deadlineNote(deadlineMs: number): string {
  return deadlineMs >= 60_000
    ? `stopped at the crawl's time limit of ${Math.round(deadlineMs / 60_000)} min`
    : `stopped at the crawl's time limit of ${Math.max(1, Math.round(deadlineMs / 1000))} s`;
}

/** Current browser URL of a live document, falling back to `fallback` when detached or unreadable. */
export function liveUrl(doc: Document, fallback: string): string {
  try {
    return doc.defaultView?.location?.href || fallback;
  } catch {
    return fallback;
  }
}

type PaginationDecision =
  | { done: true; complete: boolean; note?: string }
  | { done: false; step: Exclude<NextStep, { kind: "none" }> };

/**
 * Shared lookahead pagination decision: checks whether a next control exists before applying
 * `maxPages` so exact-limit boards with no next control are marked complete instead of truncated.
 */
function resolveNextOrLimit(
  step: NextStep,
  pages: number,
  maxPages: number,
  completeOnSinglePageLimit = false,
): PaginationDecision {
  if (completeOnSinglePageLimit && maxPages === 1 && pages >= 1) {
    return { done: true, complete: true };
  }
  if (step.kind === "none") {
    return step.why ? { done: true, complete: false, note: step.why } : { done: true, complete: true };
  }
  if (pages >= maxPages) {
    return { done: true, complete: false, note: `stopped at the limit of ${maxPages} pages` };
  }
  return { done: false, step };
}

/** Every page of the listing on `doc`, walked through its own pagination. */
export async function crawlPages(doc: Document, pageUrl: string, deps: PageDeps, options: CrawlOptions = {}): Promise<CrawlReport> {
  const maxPages = Math.max(1, options.maxPages ?? 50);
  const maxJobs = Math.max(1, options.maxJobs ?? 2000);
  const waitMs = options.pageWaitMs ?? 10_000;
  const delay = options.delayMs ?? 400;
  const deadlineMs = options.deadlineMs !== undefined && Number.isFinite(options.deadlineMs) ? Math.max(0, options.deadlineMs) : DEFAULT_DEADLINE_MS;
  const deadline = Date.now() + deadlineMs;
  const maxRequests = options.maxRequests !== undefined && Number.isFinite(options.maxRequests) ? Math.max(0, Math.floor(options.maxRequests)) : DEFAULT_PAGE_REQUESTS;
  const notes: string[] = [];
  const seen = new Map<string, PageJob>();
  let cur = doc;
  let url = pageUrl;
  let pages = 0;
  let requests = 0;
  let actions = 0;
  let complete = false;
  let stoppedByBudget = false;
  let shortened = 0;
  let unread = 0;
  /** The largest count of its jobs the board gave on any page walked. */
  let expected: number | undefined;
  const recordDeadlineStop = (): void => {
    stoppedByBudget = true;
    complete = false;
    const msg = deadlineNote(deadlineMs);
    if (!notes.includes(msg)) notes.push(msg);
  };
  const budgetHit = (needAction: boolean): boolean => {
    if (Date.now() >= deadline) {
      recordDeadlineStop();
      return true;
    }
    if (needAction && actions >= maxRequests) {
      stoppedByBudget = true;
      complete = false;
      const msg = `stopped at the limit of ${maxRequests} requests`;
      if (!notes.includes(msg)) notes.push(msg);
      return true;
    }
    return false;
  };
  const keep = (jobs: readonly PageJob[]): number => {
    let n = 0;
    for (const j of jobs) {
      const key = jobKey(j.url);
      if (!key || seen.has(key)) continue;
      if (seen.size >= maxJobs) return n;
      const ex = excerpt(j.snippet);
      if (ex.shortened) shortened++;
      seen.set(key, { ...j, snippet: ex.text });
      n++;
    }
    return n;
  };
  try {
    for (;;) {
      if (options.signal?.aborted) { notes.push("stopped"); break; }
      if (budgetHit(false)) break;
      const read = readScrape(deps.scrape(cur, url));
      const found = read.jobs;
      const fresh = keep(found);
      pages++;
      if (read.boardTotal !== undefined) expected = Math.max(expected ?? 0, read.boardTotal);
      if (read.unread > 0) {
        unread += read.unread;
        notes.push(`page ${pages} had ${read.unread} job link${read.unread === 1 ? "" : "s"} past the per-page read limit, not read`);
      }
      options.onProgress?.({ phase: "pages", done: pages, jobs: seen.size });
      if (pages > 1 && fresh === 0) { notes.push(`page ${pages} showed no jobs not already seen`); break; }
      if (seen.size >= maxJobs) { notes.push(`stopped at ${maxJobs} jobs`); break; }
      const next = resolveNextOrLimit(findNext(cur, url), pages, maxPages);
      if (next.done) {
        if (next.note) notes.push(next.note);
        complete = next.complete;
        break;
      }
      const step = next.step;
      if (budgetHit(true)) break;
      await deps.sleep(delay);
      if (options.signal?.aborted) { notes.push("stopped"); break; }
      if (budgetHit(true)) break;
      if (step.kind === "load") {
        if (!deps.load) { notes.push("this page's next page is a separate page, which cannot be read here"); break; }
        const timeout = clampTimeoutToDeadline(options.timeoutMs ?? 15_000, deadline);
        if (!timeout) { recordDeadlineStop(); break; }
        const ac = new AbortController();
        const onAbort = () => ac.abort();
        options.signal?.addEventListener("abort", onAbort);
        let timedOut = false;
        const timer = setTimeout(() => {
          timedOut = true;
          ac.abort();
        }, timeout.ms);
        try {
          actions++;
          requests++;
          cur = await deps.load(step.url, ac.signal);
          url = step.url;
        } catch (e) {
          if (options.signal?.aborted) {
            notes.push("stopped");
          } else if ((timedOut && timeout.clampedToDeadline) || Date.now() >= deadline) {
            recordDeadlineStop();
          } else {
            notes.push(`page ${pages + 1} could not be loaded: ${e instanceof Error ? e.message : String(e)}`);
          }
          break;
        } finally {
          clearTimeout(timer);
          options.signal?.removeEventListener("abort", onAbort);
        }
        continue;
      }
      if (cur !== doc) { notes.push("a fetched page's controls cannot be clicked"); break; }
      const before = fingerprint(found);
      actions++;
      step.el.click();
      // The new page counts once the list has changed, is not empty, and reads the same on two polls in a
      // row: an emptied list while loading, or a half-rendered one, is never taken as the page.
      let changed = false;
      let last = "";
      for (let waited = 0; waited < waitMs; waited += 250) {
        if (budgetHit(false)) break;
        await deps.sleep(250);
        if (options.signal?.aborted) break;
        if (budgetHit(false)) break;
        const now = readScrape(deps.scrape(doc, liveUrl(doc, url))).jobs;
        const fp = fingerprint(now);
        if (now.length > 0 && fp !== before && fp === last) { changed = true; break; }
        last = now.length > 0 && fp !== before ? fp : "";
      }
      if (options.signal?.aborted) { notes.push("stopped"); break; }
      if (stoppedByBudget) break;
      if (!changed) { notes.push(`page ${pages + 1} did not load within ${Math.round(waitMs / 1000)} s`); break; }
      url = liveUrl(doc, url);
    }
  } catch (e) {
    notes.push(`the walk failed: ${e instanceof Error ? e.message : String(e)}`);
  }
  // The pager running out is not the listing read whole when a page held links that were not read, or
  // when the board counts more jobs than the walk found.
  const short = expected !== undefined && seen.size < expected;
  if (complete && short) notes.push(`the board lists ${expected} jobs and ${seen.size} were read`);

  const rawMaxDetails = options.maxDetails ?? DEFAULT_PAGE_DETAILS;
  const maxDetails = Number.isFinite(rawMaxDetails) ? Math.max(0, Math.min(Math.floor(rawMaxDetails), maxJobs)) : 0;
  if (deps.loadDetail && maxDetails > 0 && seen.size > 0 && !stoppedByBudget && !options.signal?.aborted) {
    const timeoutMs = options.timeoutMs ?? 15_000;
    const thin = [...seen.entries()].filter(([, j]) => bytes(j.snippet) < THIN_SNIPPET_BYTES && isAllowedDetailUrl(pageUrl, j.url));
    const ranked = thin
      .map(([key, j], idx) => ({ key, j, idx, score: rankListing(j, options.profile) }))
      .sort((a, b) => b.score - a.score || a.idx - b.idx);
    const picked = ranked.slice(0, maxDetails);
    let failedInRow = 0;
    let detailFailed = 0;
    let filled = 0;
    let done = 0;
    let stoppedByFails = false;
    for (const item of picked) {
      if (options.signal?.aborted) {
        if (!notes.includes("stopped")) notes.push("stopped");
        complete = false;
        break;
      }
      if (budgetHit(true)) break;
      await deps.sleep(delay);
      if (options.signal?.aborted) {
        if (!notes.includes("stopped")) notes.push("stopped");
        complete = false;
        break;
      }
      if (budgetHit(true)) break;
      const timeout = clampTimeoutToDeadline(timeoutMs, deadline);
      if (!timeout) { recordDeadlineStop(); break; }
      const ac = new AbortController();
      const onAbort = () => ac.abort();
      options.signal?.addEventListener("abort", onAbort);
      let timedOut = false;
      const timer = setTimeout(() => {
        timedOut = true;
        ac.abort();
      }, timeout.ms);
      let detailDoc: Document | null = null;
      let fetchErr = false;
      try {
        actions++;
        requests++;
        detailDoc = await deps.loadDetail(item.j.url, ac.signal);
      } catch {
        fetchErr = true;
      } finally {
        clearTimeout(timer);
        options.signal?.removeEventListener("abort", onAbort);
      }
      if (options.signal?.aborted) {
        if (!notes.includes("stopped")) notes.push("stopped");
        complete = false;
        break;
      }
      if ((fetchErr || !detailDoc) && ((timedOut && timeout.clampedToDeadline) || Date.now() >= deadline)) {
        recordDeadlineStop();
        break;
      }
      done++;
      if (fetchErr || !detailDoc) {
        detailFailed++;
        failedInRow++;
        complete = false;
        try { options.onProgress?.({ phase: "details", done, of: picked.length, jobs: filled }); } catch { /* ignore progress callback error */ }
        if (failedInRow >= MAX_PAGE_DETAIL_FAILS_IN_ROW) {
          stoppedByFails = true;
          break;
        }
        continue;
      }
      failedInRow = 0;
      const detail = extractDetail(detailDoc, item.j.url, options.parseHtml ? { parseHtml: options.parseHtml } : undefined);
      const updated: PageJob = { ...item.j };
      if (detail.description) {
        updated.snippet = detail.description;
        if (detail.shortened) shortened++;
        filled++;
      }
      if (!updated.location && detail.location) updated.location = detail.location;
      if (!updated.posted && detail.posted) updated.posted = detail.posted;
      seen.set(item.key, updated);
      try { options.onProgress?.({ phase: "details", done, of: picked.length, jobs: filled }); } catch { /* ignore progress callback error */ }
    }
    if (detailFailed > 0) {
      complete = false;
      notes.push(`${detailFailed} job description${detailFailed === 1 ? "" : "s"} could not be read; listing text kept`);
    }
    if (stoppedByFails) {
      complete = false;
      notes.push(`stopped reading descriptions after ${MAX_PAGE_DETAIL_FAILS_IN_ROW} failures in a row`);
    }
    if (thin.length > picked.length) {
      complete = false;
      const left = thin.length - picked.length;
      notes.push(`${left} thin job${left === 1 ? "" : "s"} left without full descriptions (descriptions fetched for the top ${picked.length})`);
    }
  }

  const whole = complete && !stoppedByBudget && unread === 0 && !short;
  return {
    mode: "pages",
    jobs: [...seen.values()],
    listed: seen.size,
    ...(expected !== undefined ? { expected } : {}),
    requests,
    parts: pages,
    shortened,
    complete: whole,
    notes: whole ? [] : notes,
  };
}

function mergePageJob(map: Map<string, PageJob>, key: string, incoming: PageJob): void {
  const cur = map.get(key);
  if (!cur) {
    map.set(key, incoming);
    return;
  }
  map.set(key, {
    ...cur,
    title: cur.title || incoming.title,
    company: cur.company || incoming.company,
    location: cur.location || incoming.location,
    posted: cur.posted || incoming.posted,
    snippet: bytes(incoming.snippet) > bytes(cur.snippet) ? incoming.snippet : cur.snippet,
  });
}

function dispatchScroll(el: HTMLElement): void {
  if (typeof el.dispatchEvent !== "function" || typeof Event !== "function") return;
  try { el.dispatchEvent(new Event("scroll")); } catch { /* ignore synthetic scroll error */ }
}

/**
 * Walk a live LinkedIn results page without background HTTP fetches: scroll its virtualized list
 * container to reveal all cards on the current page, click ranked thin cards to capture full split-pane
 * descriptions, and advance via the real search pagination control (never photo carousels).
 */
export async function crawlLinkedIn(doc: Document, pageUrl: string, deps: PageDeps, options: CrawlOptions = {}): Promise<CrawlReport> {
  const maxPages = Math.max(1, options.maxPages ?? DEFAULT_LINKEDIN_PAGES);
  const maxJobs = Math.max(1, options.maxJobs ?? 2000);
  const rawMaxDetails = options.maxDetails ?? DEFAULT_LINKEDIN_DETAILS;
  const maxDetails = Number.isFinite(rawMaxDetails) ? Math.max(0, Math.min(Math.floor(rawMaxDetails), maxJobs)) : 0;
  const waitMs = options.pageWaitMs ?? 10_000;
  const detailWaitMs = options.detailWaitMs ?? 5_000;
  const delay = options.delayMs ?? 450;
  const scrollDelay = options.delayMs !== undefined ? Math.min(options.delayMs, 250) : 250;
  const pollStep = delay === 0 ? 0 : 150;
  const pagePollStep = delay === 0 ? 0 : 250;
  const onlyKeys = options.onlyUrls && options.onlyUrls.size > 0
    ? new Set([...options.onlyUrls].map(jobKey).filter(Boolean))
    : null;
  const deadlineMs = options.deadlineMs !== undefined && Number.isFinite(options.deadlineMs) ? Math.max(0, options.deadlineMs) : DEFAULT_DEADLINE_MS;
  const deadline = Date.now() + deadlineMs;
  const maxRequests = options.maxRequests !== undefined && Number.isFinite(options.maxRequests) ? Math.max(0, Math.floor(options.maxRequests)) : undefined;

  const curLiveUrl = (): string => liveUrl(doc, pageUrl);

  const notes: string[] = [];
  const seen = new Map<string, PageJob>();
  const described = new Set<string>();
  let pages = 0;
  let ops = 0;
  let complete = false;
  let stoppedByBudget = false;
  let shortened = 0;
  let unread = 0;
  let expected: number | undefined;
  let detailsUsed = 0;
  let filled = 0;
  let detailFailed = 0;
  let failedInRow = 0;
  let stoppedByFails = false;

  const budgetHit = (needOp: boolean): boolean => {
    if (Date.now() >= deadline) {
      stoppedByBudget = true;
      complete = false;
      const msg = deadlineNote(deadlineMs);
      if (!notes.includes(msg)) notes.push(msg);
      return true;
    }
    if (needOp && maxRequests !== undefined && ops >= maxRequests) {
      stoppedByBudget = true;
      complete = false;
      const msg = `stopped at the limit of ${maxRequests} requests`;
      if (!notes.includes(msg)) notes.push(msg);
      return true;
    }
    return false;
  };

  const collectStep = (pageMap: Map<string, PageJob>, url: string): void => {
    const read = readScrape(deps.scrape(doc, url));
    if (read.boardTotal !== undefined) expected = Math.max(expected ?? 0, read.boardTotal);
    if (read.unread > 0) unread += read.unread;
    for (const j of read.jobs) {
      const k = jobKey(j.url);
      if (k) mergePageJob(pageMap, k, j);
    }
    const active = readLinkedInDetail(doc, url);
    if (active && active.description && active.url) {
      const ak = jobKey(active.url);
      const cur = ak ? pageMap.get(ak) : undefined;
      if (ak && cur && cur.snippet === excerpt(active.description, MAX_SNIPPET).text) {
        described.add(ak);
      }
    }
  };

  try {
    for (;;) {
      if (options.signal?.aborted) { notes.push("stopped"); break; }
      if (budgetHit(false)) break;

      const url = curLiveUrl();
      const pageMap = new Map<string, PageJob>();
      collectStep(pageMap, url);

      // Scroll virtualized LazyColumn / results pane to hydrate cards across the whole page.
      const scroller = findLinkedInScrollContainer(doc);
      if (scroller && typeof scroller.scrollHeight === "number" && typeof scroller.clientHeight === "number" && scroller.scrollHeight > scroller.clientHeight + 20) {
        const stepSize = Math.max(300, Math.floor(scroller.clientHeight * 0.75));
        let steps = 0;
        for (let top = stepSize; steps < MAX_LINKEDIN_SCROLL_STEPS; top += stepSize, steps++) {
          if (budgetHit(false)) break;
          const maxTop = Math.max(0, scroller.scrollHeight - scroller.clientHeight);
          const target = Math.min(top, maxTop);
          scroller.scrollTop = target;
          dispatchScroll(scroller);
          await deps.sleep(scrollDelay);
          if (options.signal?.aborted) break;
          if (budgetHit(false)) break;
          collectStep(pageMap, curLiveUrl());
          const updatedMaxTop = Math.max(0, scroller.scrollHeight - scroller.clientHeight);
          if (target >= updatedMaxTop) break;
        }
        scroller.scrollTop = 0;
        dispatchScroll(scroller);
      }

      if (options.signal?.aborted) { notes.push("stopped"); break; }

      let fresh = 0;
      const pageKeys: string[] = [];
      for (const [k, j] of pageMap) {
        if (!seen.has(k)) {
          if (seen.size >= maxJobs) break;
          const ex = excerpt(j.snippet);
          if (ex.shortened) shortened++;
          seen.set(k, { ...j, snippet: ex.text });
          fresh++;
        }
        if (seen.has(k)) pageKeys.push(k);
      }

      pages++;
      options.onProgress?.({ phase: "pages", done: pages, jobs: seen.size });

      if (stoppedByBudget) break;
      if (pages > 1 && fresh === 0) {
        notes.push(`page ${pages} showed no jobs not already seen`);
        break;
      }

      // Capture full JDs from the live split-pane for every job on this page before paginating away.
      if (maxDetails > 0 && detailsUsed < maxDetails && !stoppedByFails && !stoppedByBudget && !options.signal?.aborted) {
        const missing = pageKeys
          .filter(k => !described.has(k) && (!onlyKeys || onlyKeys.has(k)))
          .map(k => ({ key: k, j: seen.get(k)! }));
        const ranked = missing
          .map((item, idx) => ({ ...item, idx, score: rankListing(item.j, options.profile) }))
          .sort((a, b) => b.score - a.score || a.idx - b.idx);
        const budget = Math.max(0, maxDetails - detailsUsed);
        const picked = ranked.slice(0, budget);
        const detailTotal = onlyKeys
          ? Math.min(maxDetails, onlyKeys.size)
          : Math.min(maxDetails, Math.max(expected ?? 0, seen.size));

        for (const item of picked) {
          if (options.signal?.aborted) { notes.push("stopped"); break; }
          if (budgetHit(false)) break;
          const id = linkedInJobId(item.j.url);
          if (!id) continue;

          // Check whether this posting's full JD is already loaded in the right-hand pane.
          const currentDetail = readLinkedInDetail(doc, curLiveUrl(), { allowUrlFallback: false });
          if (currentDetail && currentDetail.description && currentDetail.jobId === id) {
            const ex = excerpt(currentDetail.description, MAX_SNIPPET);
            if (ex.shortened) shortened++;
            const company = currentDetail.company || item.j.company;
            const location = normalizeCapturedLocation(
              !item.j.location || item.j.location.toLowerCase() === company.toLowerCase()
                ? (currentDetail.location || item.j.location)
                : item.j.location,
            );
            seen.set(item.key, {
              ...item.j,
              snippet: ex.text,
              company,
              location,
              posted: item.j.posted || currentDetail.posted,
            });
            described.add(item.key);
            filled++;
            detailsUsed++;
            failedInRow = 0;
            try { options.onProgress?.({ phase: "details", done: detailsUsed, of: detailTotal, jobs: filled }); } catch { /* ignore progress callback error */ }
            continue;
          }

          if (budgetHit(true)) break;

          let btn = findLinkedInCardButton(doc, id);
          if (!btn && scroller && typeof scroller.scrollHeight === "number" && typeof scroller.clientHeight === "number" && scroller.scrollHeight > scroller.clientHeight + 20) {
            const stepSize = Math.max(300, Math.floor(scroller.clientHeight * 0.75));
            let steps = 0;
            for (let top = 0; steps < MAX_LINKEDIN_SCROLL_STEPS; top += stepSize, steps++) {
              if (budgetHit(false)) break;
              const maxTop = Math.max(0, scroller.scrollHeight - scroller.clientHeight);
              const target = Math.min(top, maxTop);
              scroller.scrollTop = target;
              dispatchScroll(scroller);
              await deps.sleep(scrollDelay);
              if (options.signal?.aborted) break;
              if (budgetHit(false)) break;
              btn = findLinkedInCardButton(doc, id);
              const updatedMaxTop = Math.max(0, scroller.scrollHeight - scroller.clientHeight);
              if (btn || target >= updatedMaxTop) break;
            }
          }

          if (options.signal?.aborted) { notes.push("stopped"); break; }
          if (stoppedByBudget) break;
          if (!btn) {
            detailFailed++;
            failedInRow++;
            if (failedInRow >= MAX_PAGE_DETAIL_FAILS_IN_ROW) { stoppedByFails = true; break; }
            continue;
          }

          if (detailsUsed > 0) await deps.sleep(delay);
          if (options.signal?.aborted) { notes.push("stopped"); break; }
          if (budgetHit(true)) break;

          const prevDesc = readLinkedInDetail(doc, curLiveUrl(), { allowUrlFallback: false })?.description ?? "";
          try { btn.scrollIntoView?.({ block: "nearest" }); } catch { /* ignore scrollIntoView error */ }
          ops++;
          btn.click();

          const maxPolls = Math.max(1, Math.min(40, pollStep > 0 ? Math.ceil(detailWaitMs / pollStep) : 2));
          let matched: ReturnType<typeof readLinkedInDetail> = null;
          for (let attempt = 0; attempt < maxPolls; attempt++) {
            if (budgetHit(false)) break;
            await deps.sleep(pollStep);
            if (options.signal?.aborted) break;
            if (budgetHit(false)) break;
            const d = readLinkedInDetail(doc, curLiveUrl(), { allowUrlFallback: false });
            // An ID-less pane is the clicked card's once its whole description differs from the one shown before the click.
            // linkedInPostingMarker is no gate here: it keys on length and the first 120 characters, so two postings that share
            // an introduction collide on it and the refreshed one would be refused.
            if (d && d.description && (d.jobId === id || (d.jobId === "" && d.description !== prevDesc))) {
              matched = d;
              break;
            }
          }

          if (options.signal?.aborted) { notes.push("stopped"); break; }
          if (stoppedByBudget) break;
          detailsUsed++;
          if (matched) {
            failedInRow = 0;
            filled++;
            const ex = excerpt(matched.description, MAX_SNIPPET);
            if (ex.shortened) shortened++;
            const company = matched.company || item.j.company;
            const location = normalizeCapturedLocation(
              !item.j.location || item.j.location.toLowerCase() === company.toLowerCase()
                ? (matched.location || item.j.location)
                : item.j.location,
            );
            seen.set(item.key, {
              ...item.j,
              snippet: ex.text,
              company,
              location,
              posted: item.j.posted || matched.posted,
            });
            described.add(item.key);
          } else {
            detailFailed++;
            failedInRow++;
          }
          try { options.onProgress?.({ phase: "details", done: detailsUsed, of: detailTotal, jobs: filled }); } catch { /* ignore progress callback error */ }
          if (failedInRow >= MAX_PAGE_DETAIL_FAILS_IN_ROW) { stoppedByFails = true; break; }
        }
      }

      if (options.signal?.aborted) { if (!notes.includes("stopped")) notes.push("stopped"); break; }
      if (stoppedByBudget) break;
      if (seen.size >= maxJobs) { notes.push(`stopped at ${maxJobs} jobs`); break; }

      const primaryNext = findLinkedInNextButton(doc);
      const rawStep: NextStep = primaryNext
        ? { kind: "click", el: primaryNext }
        : doc.querySelector('button[data-testid="pagination-controls-next-button-visible"], button.artdeco-pagination__button--next')
          ? { kind: "none" }
          : findNext(doc, curLiveUrl());
      const next = resolveNextOrLimit(rawStep, pages, maxPages, true);
      if (next.done) {
        if (next.note) notes.push(next.note);
        complete = next.complete;
        break;
      }
      if (next.step.kind === "load") {
        notes.push("LinkedIn next-page link navigates away and was not fetched");
        break;
      }
      const nextBtn = next.step.el;

      if (budgetHit(true)) break;
      await deps.sleep(delay);
      if (options.signal?.aborted) { notes.push("stopped"); break; }
      if (budgetHit(true)) break;

      const beforeSet = new Set(pageMap.keys());
      const beforeFp = [...pageMap.keys()].join("|");
      ops++;
      nextBtn.click();

      let changed = false;
      let lastFp = "";
      const maxPagePolls = Math.max(2, Math.min(80, pagePollStep > 0 ? Math.ceil(waitMs / pagePollStep) : 4));
      for (let attempt = 0; attempt < maxPagePolls; attempt++) {
        if (budgetHit(false)) break;
        await deps.sleep(pagePollStep);
        if (options.signal?.aborted) break;
        if (budgetHit(false)) break;
        const now = readScrape(deps.scrape(doc, curLiveUrl())).jobs;
        const nowKeys = now.map(j => jobKey(j.url)).filter(Boolean);
        const fp = nowKeys.join("|");
        const hasNew = nowKeys.length > 0 && fp !== beforeFp && nowKeys.some(k => !beforeSet.has(k));
        if (hasNew && fp === lastFp) {
          changed = true;
          break;
        }
        lastFp = hasNew ? fp : "";
      }

      if (options.signal?.aborted) { notes.push("stopped"); break; }
      if (stoppedByBudget) break;
      if (!changed) {
        notes.push(`page ${pages + 1} did not load within ${Math.round(waitMs / 1000)} s`);
        break;
      }
    }
  } catch (e) {
    notes.push(`the walk failed: ${e instanceof Error ? e.message : String(e)}`);
  }

  const outEntries = onlyKeys
    ? [...seen.entries()].filter(([k]) => onlyKeys.has(k))
    : [...seen.entries()];
  const remainingUnread = outEntries.filter(([k]) => !described.has(k)).length;
  if (detailFailed > 0) {
    complete = false;
    notes.push(`${detailFailed} job description${detailFailed === 1 ? "" : "s"} could not be read; listing text kept`);
  }
  if (stoppedByFails) {
    complete = false;
    notes.push(`stopped reading descriptions after ${MAX_PAGE_DETAIL_FAILS_IN_ROW} failures in a row`);
  }
  if (remainingUnread > 0 && detailsUsed >= maxDetails && maxDetails > 0) {
    complete = false;
    notes.push(`${remainingUnread} job${remainingUnread === 1 ? "" : "s"} left without full descriptions (descriptions read for the top ${detailsUsed})`);
  }

  const outJobs = outEntries.map(([, j]) => j);
  const short = !onlyKeys && maxPages > 1 && expected !== undefined && seen.size < expected;
  if (complete && short) notes.push(`the board lists ${expected} jobs and ${seen.size} were read`);

  const whole = complete && !stoppedByBudget && unread === 0 && !short && detailFailed === 0 && !stoppedByFails;
  return {
    mode: "pages",
    jobs: outJobs,
    listed: outJobs.length,
    ...(expected !== undefined ? { expected } : {}),
    requests: 0,
    parts: pages,
    shortened,
    complete: whole,
    notes: whole ? [] : notes,
  };
}

// ---------------------------------------------------------------- Handing the crawl to Vani

export interface SendResult {
  /** Jobs Vani took (queued, or already known), as its replies count them. */
  sent: number;
  batches: number;
  outcomes: IngestOutcome[];
  /** Words for jobs no batch could carry. */
  leftOut: string;
  /** The send ended before the last batch: one failed, or it was stopped. Jobs after it were not sent. */
  stopped: boolean;
}

/**
 * A batch's size as the Mac host measures it against its 1 MiB bound (JobIngest.maxPayloadBytes,
 * then `vani jobs ingest`'s stdin bound): JSONSerialization writes every "/" as "\/", which
 * JSON.stringify does not, so each one counts twice.
 */
export function wireBytes(x: unknown): number {
  const s = JSON.stringify(x);
  let slashes = 0;
  for (let i = s.indexOf("/"); i >= 0; i = s.indexOf("/", i + 1)) slashes++;
  return bytes(s) + slashes;
}

/** A batch is closed before it passes this, well under the host's 1 MiB. */
export const MAX_BATCH_BYTES = 800 * 1024;

/** The next batch from `start`: at most MAX_INGEST_JOBS jobs and MAX_BATCH_BYTES on the wire. */
function nextBatch(jobs: readonly IngestSource[], start: number, page: IngestPage): { jobs: ReturnType<typeof buildIngestBatch>["jobs"]; skipped: number; end: number } {
  const out: ReturnType<typeof buildIngestBatch>["jobs"] = [];
  let skipped = 0;
  let size = wireBytes({ op: "jobsIngest", page, save_search: true, jobs: [] });
  let i = start;
  for (; i < jobs.length && out.length < MAX_INGEST_JOBS; i++) {
    const one = buildIngestBatch([jobs[i]!]);
    const job = one.jobs[0];
    if (!job) { skipped += one.skipped; continue; }
    const add = wireBytes(job) + 1;
    if (out.length > 0 && size + add > MAX_BATCH_BYTES) break;
    out.push(job);
    size += add;
  }
  return { jobs: out, skipped, end: i };
}

/**
 * The crawl's jobs to the background as `ingestJobs` messages of at most MAX_INGEST_JOBS jobs and
 * MAX_BATCH_BYTES each. Only the first batch asks to save the search. A failed batch ends the send:
 * the next would fail alike.
 */
export async function sendCrawl(
  report: { readonly jobs: readonly IngestSource[] },
  page: IngestPage,
  saveSearch: boolean,
  send: (msg: unknown) => Promise<unknown> = m => chrome.runtime.sendMessage(m),
  signal?: AbortSignal,
  onBatch?: (from: number, to: number, total: number) => void,
): Promise<SendResult> {
  const outcomes: IngestOutcome[] = [];
  let sent = 0;
  let batches = 0;
  let skipped = 0;
  // Jobs handed to a batch so far, for progress: 1-based, as a person counts them, out of the jobs a batch
  // can carry (ingest.ts sendable's count, the number the note before sending names).
  let handed = 0;
  const total = onBatch ? sendable(report.jobs).count : 0;
  for (let i = 0; i < report.jobs.length;) {
    if (signal?.aborted) {
      return { sent, batches, outcomes, leftOut: joinLeftOut(leftOutText({ skipped, overLimit: 0 }), `${report.jobs.length - i} not sent (stopped)`), stopped: true };
    }
    const start = i;
    const batch = nextBatch(report.jobs, start, page);
    i = batch.end;
    if (batch.jobs.length === 0) { skipped += batch.skipped; continue; }
    onBatch?.(handed + 1, handed + batch.jobs.length, total);
    handed += batch.jobs.length;
    let reply: unknown;
    try {
      reply = await send({ type: "ingestJobs", page, saveSearch: saveSearch && batches === 0, jobs: batch.jobs });
    } catch (e) {
      // The message never reached Vani; describeIngest words this as not reached, never as refused.
      const why = e instanceof Error ? e.message : e === undefined || e === null ? "" : String(e);
      reply = { error: why || "the message was not delivered", code: "transport" };
    }
    batches++;
    const outcome = describeIngest(reply);
    outcomes.push(outcome);
    // Only a well-formed ingest result with no error is an answer to go on from; anything else ends the send.
    if (!isIngestReply(reply) || (isRecord(reply) && reply.error !== undefined)) {
      // This batch's own unusable jobs are in the remainder, so they are not counted again as skipped.
      // Why is the batch's own outcome (in `outcomes`); repeating it here would say it twice.
      return { sent, batches, outcomes, leftOut: joinLeftOut(leftOutText({ skipped, overLimit: 0 }), `${report.jobs.length - start} not sent`), stopped: true };
    }
    skipped += batch.skipped;
    sent += reply.queued + (reply.duplicates ?? 0);
  }
  return { sent, batches, outcomes, leftOut: leftOutText({ skipped, overLimit: 0 }), stopped: false };
}

const joinLeftOut = (...parts: string[]): string => parts.filter(Boolean).join("; ");

/**
 * Vani's answers to a send in words, the one wording Save and Crawl share: one batch reads as the host's
 * own answer; more read as a count, then each answer. Ok only when no batch failed or was cut off and some
 * batch took a job (one batch's own ok, as describeIngest rules it).
 */
export function describeSend(sent: Pick<SendResult, "batches" | "outcomes" | "stopped">): IngestOutcome {
  const bare = (s: string) => s.replace(/[.\s]+$/, "");
  const ok = !sent.stopped && sent.outcomes.some(o => o.ok);
  if (sent.outcomes.length === 0) return { ok: false, text: "nothing was sent" };
  if (sent.outcomes.length === 1) return { ok, text: sent.outcomes[0]!.text };
  return { ok, text: `${sent.batches} batches: ${sent.outcomes.map(o => bare(o.text)).join("; ")}` };
}

/**
 * Save: a scrape's jobs to Vani in as many bounded batches as it takes (sendCrawl), with what cannot be
 * sent at all refused first in prepareIngest's words. `onBatch` names the jobs in flight; a popup that
 * closes mid-send ends the batches after the one in flight, so the popup shows it.
 */
export async function sendScrape(
  scrape: { pageUrl: string; pageTitle: string; jobs: readonly IngestSource[] },
  saveSearch: boolean,
  send: (msg: unknown) => Promise<unknown>,
  onBatch?: (from: number, to: number, total: number) => void,
): Promise<IngestOutcome> {
  const p = prepareIngest(scrape, saveSearch);
  if ("error" in p) return { ok: false, text: p.error };
  const sent = await sendCrawl({ jobs: scrape.jobs }, p.req.page, p.req.saveSearch, send, undefined, onBatch);
  const said = describeSend(sent);
  const left = sent.leftOut.replace(/[.\s]+$/, "");
  return { ok: said.ok, text: left ? `${said.text.replace(/[.\s]+$/, "")}. ${left}` : said.text };
}

/** The crawl a page calls for: Workday's API on a Workday board, live-DOM crawl on LinkedIn, pagination anywhere else. */
export async function crawlListing(doc: Document, pageUrl: string, deps: PageDeps, options: CrawlOptions = {}, http?: Http): Promise<CrawlReport> {
  const wd = parseWorkdayBoard(pageUrl);
  if (wd) return crawlWorkday(wd, { doc, ...options }, http);
  if (isLinkedInHost(hostOfUrl(pageUrl))) return crawlLinkedIn(doc, pageUrl, deps, options);
  return crawlPages(doc, pageUrl, deps, options);
}

/** The crawl's outcome in one line, saying what was left out; never reads as complete when it was not. */
export function describeCrawl(r: CrawlReport): string {
  const of = r.expected !== undefined && r.expected > r.listed ? ` of ${r.expected}` : "";
  const head = r.mode === "workday"
    ? `Listed ${r.listed}${of} jobs in ${r.parts} quer${r.parts === 1 ? "y" : "ies"}; ${r.jobs.length} ready with descriptions`
    : `Read ${r.jobs.length}${of} jobs from ${r.parts} page${r.parts === 1 ? "" : "s"}`;
  const tail = r.complete ? "" : ` (incomplete: ${r.notes.join("; ") || "stopped early"})`;
  return `${head}${tail}.`;
}
