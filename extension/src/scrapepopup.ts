// Pure scrape-formatting, export, and ingest-batching helpers shared by popup.ts, scraper.ts, crawler.ts, and linkedin.ts without pulling DOM scrapers into popup.js.
import { isRecord } from "./guards";
import {
  buildIngestBatch, describeIngest, type IngestOutcome, type IngestPage, type IngestSource,
  isIngestReply, leftOutText, MAX_INGEST_JOBS, prepareIngest, sendable,
} from "./ingest";
import { scorePillText } from "./joblist";
import type { ScrapedJob } from "./scraper";
import type { SendResult } from "./crawler";

const encoder = new TextEncoder();
const utf8Bytes = (s: string) => encoder.encode(s).byteLength;

/**
 * A batch's size as the Mac host measures it against its 1 MiB bound (JobIngest.maxPayloadBytes,
 * then `vani jobs ingest`'s stdin bound): JSONSerialization writes every "/" as "\/", which
 * JSON.stringify does not, so each one counts twice.
 */
export function wireBytes(x: unknown): number {
  const s = JSON.stringify(x);
  let slashes = 0;
  for (let i = s.indexOf("/"); i >= 0; i = s.indexOf("/", i + 1)) slashes++;
  return utf8Bytes(s) + slashes;
}

export { isLinkedInHost } from "./linkedinhost";

/** The most distinct job links the generic scraper reads on one page. */
export const MAX_PAGE_JOB_LINKS = 2000;

/** Words for navigation links left out of a scrape, or "" when none were. */
export function skippedText(skipped: number | undefined): string {
  if (skipped === undefined || !Number.isInteger(skipped) || skipped <= 0) return "";
  return `${skipped} link${skipped === 1 ? "" : "s"} that name${skipped === 1 ? "s" : ""} no posting left out as site navigation`;
}

/** Words for a board that lists more jobs than this page shows, or "" when it does not say so. */
export function boardTotalText(boardTotal: number | undefined, shown: number): string {
  if (boardTotal === undefined || !Number.isInteger(boardTotal) || boardTotal <= shown) return "";
  return `This board lists ${boardTotal} jobs and this page shows ${shown}; Crawl all pages reads the rest`;
}

/** Words for links the scraper did not read, or "" when there are none. */
export function unreadText(unread: number): string {
  if (!Number.isFinite(unread) || unread <= 0) return "";
  const n = Math.trunc(unread);
  return `${n} more job link${n === 1 ? "" : "s"} on this page not read (at most ${MAX_PAGE_JOB_LINKS} are read)`;
}

const TRACKING_PARAM = /^(utm_.*|gclid|fbclid|msclkid|ref|refid|trk|trackingid)$/i;

/** A listing page's URL without credentials, fragment and tracking parameters (search parameters stay); "" unless http(s). */
export function scrubPageUrl(href: string): string {
  let u: URL;
  try {
    u = new URL(href);
  } catch {
    return "";
  }
  if (u.protocol !== "http:" && u.protocol !== "https:") return "";
  u.username = "";
  u.password = "";
  u.hash = "";
  for (const k of [...new Set(u.searchParams.keys())]) {
    if (TRACKING_PARAM.test(k)) u.searchParams.delete(k);
  }
  return u.toString();
}

/** Escape and sanitize a CSV cell, preventing CSV Formula Injection (CWE-1236). */
function escapeCsvCell(raw: string): string {
  const s = raw.replace(/"/g, '""');
  const safe = /^[=+\-@\t\r]/.test(s) ? `'${s}` : s;
  return `"${safe}"`;
}

/** Export scraped jobs to CSV format. */
export function exportJobsAsCSV(jobs: ScrapedJob[]): string {
  const header = ["Title", "Company", "Score", "Fit", "Location", "Salary", "URL"];
  const rows = jobs.map(j => [
    escapeCsvCell(j.title),
    escapeCsvCell(j.company),
    escapeCsvCell(scorePillText(j.relevance)),
    escapeCsvCell(j.relevance.fitLabel),
    escapeCsvCell(j.location),
    escapeCsvCell(j.salary ?? ""),
    escapeCsvCell(j.url),
  ]);
  return [header.join(","), ...rows.map(r => r.join(","))].join("\n");
}

/** Export scraped jobs to formatted JSON. */
export function exportJobsAsJSON(jobs: ScrapedJob[]): string {
  return JSON.stringify(jobs.map(({ description: _description, ...rest }) => rest), null, 2);
}

/** Merge full descriptions/metadata returned by a split-pane capture back into scraped UI cards. */
export function mergeScrapedDescriptions(target: ScrapedJob[], sources: readonly IngestSource[]): void {
  const byUrl = new Map<string, IngestSource>();
  for (const s of sources) {
    const key = s.url.replace(/\/$/, "").toLowerCase();
    if (key) byUrl.set(key, s);
  }
  for (let i = 0; i < target.length; i++) {
    const cur = target[i]!;
    const hit = byUrl.get(cur.url.replace(/\/$/, "").toLowerCase());
    if (!hit) continue;
    target[i] = {
      ...cur,
      company: hit.company || cur.company,
      location: hit.location || cur.location,
      posted: hit.posted ?? cur.posted,
      ...(hit.snippet ? { description: hit.snippet } : {}),
    };
  }
}

/** A batch is closed before it passes this, well under the host's 1 MiB. */
export const MAX_BATCH_BYTES = 800 * 1024;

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

const joinLeftOut = (...parts: string[]): string => parts.filter(Boolean).join("; ");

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
      const why = e instanceof Error ? e.message : e === undefined || e === null ? "" : String(e);
      reply = { error: why || "the message was not delivered", code: "transport" };
    }
    batches++;
    const outcome = describeIngest(reply);
    outcomes.push(outcome);
    if (!isIngestReply(reply) || (isRecord(reply) && reply.error !== undefined)) {
      return { sent, batches, outcomes, leftOut: joinLeftOut(leftOutText({ skipped, overLimit: 0 }), `${report.jobs.length - start} not sent`), stopped: true };
    }
    skipped += batch.skipped;
    sent += reply.queued + (reply.duplicates ?? 0);
  }
  return { sent, batches, outcomes, leftOut: leftOutText({ skipped, overLimit: 0 }), stopped: false };
}

export function describeSend(sent: Pick<SendResult, "batches" | "outcomes" | "stopped">): IngestOutcome {
  const bare = (s: string) => s.replace(/[.\s]+$/, "");
  const ok = !sent.stopped && sent.outcomes.some(o => o.ok);
  if (sent.outcomes.length === 0) return { ok: false, text: "nothing was sent" };
  if (sent.outcomes.length === 1) return { ok, text: sent.outcomes[0]!.text };
  return { ok, text: `${sent.batches} batches: ${sent.outcomes.map(o => bare(o.text)).join("; ")}` };
}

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
