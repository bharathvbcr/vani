// Offering to mark a job Applied. When the user presses Submit on a page that is
// a posting Vani tracks, the Jobs tab should say Applied, but only if the user
// agrees: the extension never marks anything by itself. The pieces here have no
// DOM and no chrome.* in them, so `bun test` covers each:
//
//   pageKey          page URL -> scheme, host, path and the parameters that name a job
//                    (the rest of the query and the fragment are dropped before the URL
//                    leaves the browser; internal/joburl is the Go twin, and
//                    test/vectors/joburl.json holds the cases both must agree on)
//   postingKey       pageKey with one key per Workday posting across its routes (the per-job
//                    resume's key; pageKey itself stays what jobFind sends to Go)
//   isFinalSubmit    the button label that means "send the application"
//   parseFind        the host's jobFind reply -> an offer, or nothing to offer
//   createBroker     the background's side: find on a submit signal (or the popup being
//                    opened on a tracked page), keep the offer for its tab (a confirmation
//                    page is a new document, so the page that asked is gone by the time
//                    the user sees the question), mark only the job that was offered,
//                    only when asked
//   createAppliedFlow the content script's side: ask, show, accept or dismiss
import { createSessionMapStore } from "./sessionstore";
import type { PageToBackground } from "./messages";

/** internal/joburl.MaxBytes: a longer page URL is not sent, never cut. */
export const MAX_URL_BYTES = 2048;
const MAX_TEXT = 200;
export const MAX_OFFER_KEY = 512;
export const MAX_OFFER_TOKEN = 600;
/** An offer is forgotten after this long: a stale question about an old tab is worse than none. */
export const OFFER_TTL_MS = 10 * 60_000;
/** Short TTL for recent dismissals, closures, and in-flight lookup reservations so late writes cannot resurrect them. */
export const TOMBSTONE_TTL_MS = 60_000;
export const MAX_OFFERS = 32;
/** After "Not now", the same job is not asked about again for this long. */
export const DISMISS_QUIET_MS = 10_000;

const REFUSED = /[\s<>\\\u0000-\u001f\u007f-\u009f]/;
const HTTP_WITH_HOST = /^https?:\/\/[^/?#\s]/i;

/**
 * The query parameters that name a job on boards serving every posting from one path
 * (internal/joburl.IDParams, in the same order). Every other parameter stays in the browser.
 */
export const ID_PARAMS = ["gh_jid", "jid", "job_id", "jobid", "req_id", "career_job_req_id", "jobId"];
const ID_VALUE = /^[A-Za-z0-9_-]{1,64}$/;
const GH_BOARD = /^[A-Za-z0-9_-]{1,100}$/;
const GH_TOKEN = /^[0-9]{1,20}$/;

/**
 * Scheme, host and path of an http(s) page, plus the job-naming parameters, or null. A Greenhouse
 * embedded form is the posting it embeds. Mirrors internal/joburl.Normalize.
 */
export function pageKey(raw: unknown): string | null {
  if (typeof raw !== "string" || raw.length > MAX_URL_BYTES || new TextEncoder().encode(raw).length > MAX_URL_BYTES) return null;
  const s = raw.trim();
  if (s === "" || REFUSED.test(s) || !HTTP_WITH_HOST.test(s)) return null;
  let u: URL;
  try { u = new URL(s); } catch { return null; }
  if (u.protocol !== "http:" && u.protocol !== "https:") return null;
  let host = u.hostname.toLowerCase().replace(/\.$/, "");
  if (host === "") return null;
  if (host === "job-boards.greenhouse.io") host = "boards.greenhouse.io";
  else if (host === "job-boards.eu.greenhouse.io") host = "boards.eu.greenhouse.io";
  const hostPort = `${host}${u.port ? `:${u.port}` : ""}`;
  let path = u.pathname.replace(/\/{2,}/g, "/");
  if (path.length > 1 && path.endsWith("/")) path = path.slice(0, -1);
  path = path || "/";
  if ((hostPort === "boards.greenhouse.io" || hostPort === "boards.eu.greenhouse.io") && path === "/embed/job_app") {
    const board = u.searchParams.get("for") ?? "", token = u.searchParams.get("token") ?? "";
    if (GH_BOARD.test(board) && GH_TOKEN.test(token)) return `${u.protocol}//${hostPort}/${board}/jobs/${token}`;
  }
  const kept: string[] = [];
  for (const name of ID_PARAMS) {
    const v = u.searchParams.get(name);
    if (v !== null && ID_VALUE.test(v)) kept.push(`${name}=${v}`);
  }
  return `${u.protocol}//${hostPort}${path}${kept.length ? `?${kept.join("&")}` : ""}`;
}

const WORKDAY_HOST = /\.myworkdayjobs\.com$/;
/** Workday's shared host (Go: sources.WorkdaySiteHost): no tenant label, its pages are /recruiting/{tenant}/{site}/job/.... */
const WORKDAY_SHARED_HOST = /^wd[0-9]{1,3}\.myworkdaysite\.com$/;

/** Whether a host name is Workday's shared host, whatever its case (Go: sources.WorkdaySiteHost). A port, path or extra label is not one. */
export function isWorkdaySharedHost(host: string): boolean {
  return WORKDAY_SHARED_HOST.test(host.toLowerCase());
}

/**
 * The site a shared-host page belongs to: `segs` are its path segments with any locale already
 * dropped (each caller has its own locale shape), and a page of the site is
 * recruiting/{tenant}/{site}[/rest...]. Null when the path names no tenant or site.
 */
export function workdaySharedPath(segs: readonly string[]): { tenant: string; site: string; rest: string[] } | null {
  if (segs[0] !== "recruiting" || segs.length < 3) return null;
  return { tenant: segs[1]!, site: segs[2]!, rest: segs.slice(3) };
}
/** Workday's language-region path prefix (en-US, fr-CA). A site called "ext" or "careers" never has this shape. */
const WORKDAY_LOCALE = /^[a-z]{2}-[A-Z]{2}$/;

const WORKDAY_GEO_POSTAL = " AL AK AZ AR CA CO CT DE DC FL GA HI ID IL IN IA KS KY LA ME MD MA MI MN MS MO MT NE NV NH NJ NM NY NC ND OH OK OR PA RI SC SD TN TX UT VT VA WA WV WI WY PR US FR IT ES SE FI PL MX BR KR TH MY PK UA TR GR HR EE LT SK CZ TW ";
const WORKDAY_UUID = /^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$/;
const WORKDAY_DIGITS = /^[0-9]{6,64}$/;
const WORKDAY_PREFIX_ID = /^([A-Z]{1,4})(?:([-_])([0-9]{2,})|([0-9]{3,}))(?:([-_])([0-9]{1,6}))?$/;

/**
 * Whether an intermediate Workday path segment (between /job or /details and the
 * final slug) carries a requisition or posting identifier, excluding location
 * tokens (city names, state/country codes, postal codes). Mirrors
 * internal/joburl.workdaySegmentIsID in O(seg.length) with no backtracking.
 */
function workdaySegmentIsID(seg: string): boolean {
  if (seg.length < 4 || seg.length > 64) return false;
  if (WORKDAY_UUID.test(seg) && /[0-9]/.test(seg)) return true;
  if (WORKDAY_DIGITS.test(seg)) return true;
  const m = WORKDAY_PREFIX_ID.exec(seg);
  if (!m) return false;
  const [, prefix, sep, d1Sep, , sep2, d2] = m;
  if (prefix!.length === 2 && sep === "-" && d1Sep!.length === 5 && (!d2 || (sep2 === "-" && d2.length === 4)) && WORKDAY_GEO_POSTAL.includes(` ${prefix} `)) {
    return false;
  }
  return true;
}

/**
 * One escaped path segment with its percent-encoded unreserved characters (RFC 3986 2.3: ALPHA,
 * DIGIT, "-", ".", "_", "~") decoded and the hex of every escape it keeps upper-cased, so
 * JR%2D1001 and JR-1001 are one segment to the ID check and to the key, while an encoded "/", ","
 * or "%" stays encoded. The URL parser keeps the escapes a page used, so two routes of one posting
 * can spell a segment differently. Mirrors internal/joburl.canonicalSegment.
 */
function canonicalSegment(seg: string): string {
  return seg.replace(/%([0-9A-Fa-f]{2})/g, (_, hex: string) => {
    const c = String.fromCharCode(parseInt(hex, 16));
    return /^[A-Za-z0-9._~-]$/.test(c) ? c : `%${hex.toUpperCase()}`;
  });
}

/**
 * One key per posting. Same as pageKey except on Workday, where one posting has several routes
 * (/site/job/Location/Title_ID, /en-US/site/job/..., /en-US/site/details/Title_ID from a search,
 * and its /apply/... pages, whose location may be encoded differently): they fold to
 * scheme://host/site/job/[idSegs/]Title_ID[?id=...], preserving any ID-bearing intermediate path
 * segment and job-naming query parameters so distinct requisitions stay separate while route
 * variants of one posting share a per-job resume key.
 *
 * pageKey itself stays route-specific: it is what jobFind sends to internal/joburl, which compares
 * it with the ledger's own URLs, so changing it is a change to that shared contract.
 */
export function postingKey(raw: unknown): string | null {
  const page = pageKey(raw);
  if (page === null) return null;
  const p = workdayPostingParts(page, true);
  if (p === null) return page;
  return `${p.base}/${[...p.posting.slice(0, -1).filter(workdaySegmentIsID), p.slug].join("/")}${p.search}`;
}

/**
 * The postingKey main computed before Workday ID segments and job-naming queries were kept (5e6e8e0e):
 * scheme://host/site/job/Title_ID, nothing else. Resumes the Mac app saved before then are bound under it,
 * so resume.ts reads it as a fallback. It is never written: it folds same-title requisitions into one key.
 * Off Workday it is pageKey, as main's was. Vectors: legacy_posting_cases in test/vectors/joburl.json.
 */
export function legacyPostingKey(raw: unknown): string | null {
  const page = pageKey(raw);
  if (page === null) return null;
  const p = workdayPostingParts(page, false);
  return p === null ? page : `${p.base}/${p.slug}`;
}

/**
 * `key` with each path segment canonical (canonicalSegment), the rest as written: how a legacy key, which kept the escapes its
 * page used (legacyPostingKey), compares with one derived from a current postingKey, whose segments are canonical already.
 * Unchanged when it has no escape or is not a URL.
 */
export function canonicalKeyPath(key: string): string {
  if (!key.includes("%")) return key;
  let u: URL;
  try { u = new URL(key); } catch { return key; }
  const path = u.pathname.split("/").map(canonicalSegment).join("/");
  return `${u.protocol}//${u.host}${path}${u.search}`;
}

/**
 * A Workday posting page's parts: `base` is scheme://host/site/job; null for any other page.
 * `canonical` applies canonicalSegment to each path segment (postingKey); legacyPostingKey passes
 * false so it reproduces main's key, which kept a segment's escapes as the page wrote them.
 */
function workdayPostingParts(page: string, canonical: boolean): { base: string; posting: string[]; slug: string; search: string } | null {
  const u = new URL(page);
  const shared = isWorkdaySharedHost(u.hostname);
  if (!shared && !WORKDAY_HOST.test(u.hostname)) return null;
  // Main's legacy key took the segments as the page spelled them; the current key canonicalizes their escapes.
  let segs = u.pathname.split("/").filter(Boolean);
  if (canonical) segs = segs.map(canonicalSegment);
  if (segs.length > 0 && WORKDAY_LOCALE.test(segs[0]!)) segs.shift();
  // On the shared host the site is recruiting/{tenant}/{site}; elsewhere it is the first segment.
  let site: string | undefined;
  if (shared) {
    const s = workdaySharedPath(segs);
    if (s === null) return null;
    site = segs.slice(0, 3).join("/");
    segs = s.rest;
  } else {
    site = segs.shift();
  }
  const [kind, ...rest] = segs;
  if (site === undefined || (kind !== "job" && kind !== "details")) return null;
  const apply = rest.findIndex(s => s.toLowerCase() === "apply");
  const posting = apply < 0 ? rest : rest.slice(0, apply);
  const slug = posting.at(-1);
  if (slug === undefined) return null;
  return { base: `${u.protocol}//${u.host}/${site}/job`, posting, slug, search: u.search };
}

/**
 * The label of a button that sends the application: Submit, Submit application,
 * Send application. Not Next, Continue, Save or Review (steps along the way), not
 * "Review and submit" (a step before it), and not "Apply" (which usually opens
 * the form).
 */
export function isFinalSubmit(label: string): boolean {
  const t = label.replace(/\s+/g, " ").trim();
  return t.length > 0 && t.length <= 40 && /^(submit\b|send (my |your |the )?application\b)/i.test(t);
}

export interface Offer {
  key: string;
  company: string;
  title: string;
}

const TOKEN_REV = /^[1-9][0-9]{0,15}$/;

export function offerToken(rev: number, key: string): string {
  return `${rev}:${key}`;
}

export function parseOfferToken(token: unknown): { rev: number; key: string } | null {
  if (typeof token !== "string" || token.length === 0 || token.length > MAX_OFFER_TOKEN) return null;
  const sep = token.indexOf(":");
  if (sep <= 0 || sep >= token.length - 1) return null;
  const revStr = token.slice(0, sep);
  if (!TOKEN_REV.test(revStr)) return null;
  const rev = Number(revStr);
  if (!Number.isSafeInteger(rev) || rev < 1) return null;
  const key = token.slice(sep + 1);
  if (key.length === 0 || key.length > MAX_OFFER_KEY) return null;
  return { rev, key };
}

export function isValidOfferToken(token: unknown): token is string {
  return parseOfferToken(token) !== null;
}

export function isValidOffer(x: unknown): x is Offer {
  if (typeof x !== "object" || x === null) return false;
  const o = x as Record<string, unknown>;
  return typeof o.key === "string" && o.key.length > 0 && o.key.length <= MAX_OFFER_KEY
    && typeof o.company === "string" && o.company.length <= MAX_TEXT
    && typeof o.title === "string" && o.title.length <= MAX_TEXT;
}

/** “Title” at Company, for a bar or a popup row. Posting text, so it is only ever set as text. */
export function offerSubject(o: Offer): string {
  const title = o.title ? `“${o.title.length > 80 ? o.title.slice(0, 79) + "…" : o.title}”` : "this job";
  const company = o.company.length > 60 ? o.company.slice(0, 59) + "…" : o.company;
  return company ? `${title} at ${company}` : title;
}

export type FindOutcome =
  | { ok: true; offer: Offer | null; why: "match" | "none" | "ambiguous" | "applied" }
  | { ok: false; error: string; code: string };

function clip(x: unknown): string {
  return typeof x === "string" ? x.replace(/[\u0000-\u001f\u007f-\u009f]/g, " ").trim().slice(0, MAX_TEXT) : "";
}

/** What a jobFind reply says, before anyone decides what to do about it. */
type Found =
  | { ok: true; found: false; ambiguous: boolean }
  | { ok: true; found: true; posting: string; job: Record<string, unknown> }
  | { ok: false; error: string; code: string };

function readFind(r: unknown): Found {
  if (typeof r !== "object" || r === null) return { ok: false, error: "no reply from the Mac app", code: "bad_reply" };
  const o = r as Record<string, unknown>;
  if (typeof o.error === "string") return { ok: false, error: o.error.slice(0, 300), code: typeof o.code === "string" ? o.code : "error" };
  if (typeof o.found !== "boolean") return { ok: false, error: "bad reply from the Mac app", code: "bad_reply" };
  if (!o.found) return { ok: true, found: false, ambiguous: o.ambiguous === true };
  const j = o.job;
  if (typeof j !== "object" || j === null) return { ok: false, error: "bad reply from the Mac app", code: "bad_reply" };
  const job = j as Record<string, unknown>;
  if (typeof job.key !== "string" || job.key === "" || job.key.length > 512) return { ok: false, error: "bad reply from the Mac app", code: "bad_reply" };
  return { ok: true, found: true, posting: job.key, job };
}

/**
 * The host's jobFind reply. A job already past applying, or a page two postings claim, is not offered. Past
 * applying is: marked Applied, at a stage (the Jobs tab records screening to withdrawn after Applied; the host
 * keeps the mark "applied" and adds `stage`), or carrying a mark this version does not know. Only no mark,
 * saved and hidden are offered: Applied again would otherwise undo a later stage.
 */
export function parseFind(r: unknown): FindOutcome {
  const f = readFind(r);
  if (!f.ok) return f;
  if (!f.found) return { ok: true, offer: null, why: f.ambiguous ? "ambiguous" : "none" };
  const { mark, stage } = f.job;
  const beforeApplying = mark === undefined || mark === null || mark === "" || mark === "saved" || mark === "hidden";
  if (!beforeApplying || (stage !== undefined && stage !== null && stage !== "")) return { ok: true, offer: null, why: "applied" };
  return { ok: true, offer: { key: f.posting, company: clip(f.job.company), title: clip(f.job.title) }, why: "match" };
}

/**
 * The posting a jobFind reply names, for building a resume against that job. Unlike parseFind it keeps a job
 * marked Applied (still tracked, and its resume may still be wanted). `key: null` is a page Vani does not
 * track, or one two postings claim (`ambiguous`: no guess is made between them).
 */
export type FoundKey = { ok: true; key: string | null; ambiguous?: true } | { ok: false; error: string; code: string };
export function parseFindKey(r: unknown): FoundKey {
  const f = readFind(r);
  if (!f.ok) return f;
  if (f.found) return { ok: true, key: f.posting };
  return f.ambiguous ? { ok: true, key: null, ambiguous: true } : { ok: true, key: null };
}

// --- background side -------------------------------------------------------------

export interface StoredOffer {
  rev: number;
  offer: Offer | null;
  expires: number;
  /** True only while a jobFind lookup is in flight so a 33rd tab's reservation is not immediately evicted by MAX_OFFERS. */
  pending?: true;
}

export interface PendingOffer {
  offer: Offer;
  token: string;
}

/**
 * Where offers are kept between messages. chrome.storage.session survives the worker being
 * stopped (and is cleared when the browser closes); without it they live in memory only.
 */
export interface OfferStore {
  load(): Promise<Record<string, StoredOffer>>;
  save(offers: Record<string, StoredOffer>): Promise<void>;
}

export interface BrokerDeps {
  /** One bounded native call; an unreachable host is a coded reply, never a throw. */
  native(msg: object, opts?: { fresh?: boolean }): Promise<unknown>;
  now?(): number;
  store?: OfferStore;
}

export type SignalReply =
  | { offer: Offer; token: string; shownInTop?: boolean }
  | { offer: null }
  | { error: string; code: string };
export type MarkReply = { ok: true; offer: Offer } | { error: string; code: string };
export type DismissReply = { ok: true } | { error: string; code: string };

export interface Broker {
  /** A page pressed Submit (`fresh`, the default: a current answer) or the popup was opened on it (`fresh: false`: an answer kept a minute will do): find its job and keep the offer for this tab. */
  signal(tabId: number | undefined, url: unknown, opts?: { fresh?: boolean }): Promise<SignalReply>;
  /** The offer waiting for this tab, if it has not expired. */
  pending(tabId: number | undefined): Promise<PendingOffer | null>;
  /** The user said yes: mark the exact offer this tab was offered, and no other. */
  mark(tabId: number | undefined, token: string, key?: string): Promise<MarkReply>;
  /** Dismiss a specific offer (`token` provided) or unconditionally invalidate a tab's slot on tab closure (`token` omitted). */
  dismiss(tabId: number | undefined, token?: string, key?: string): Promise<DismissReply>;
}

export function createBroker(d: BrokerDeps): Broker {
  const now = d.now ?? Date.now;
  /** Reads and writes of the table run one at a time; a native call never holds the lock. */
  const table = createSessionMapStore<StoredOffer>({
    store: d.store,
    maxEntries: MAX_OFFERS,
    sanitize: raw => {
      if (typeof raw !== "object" || raw === null) return null;
      const e = raw as Record<string, unknown>;
      if (typeof e.rev !== "number" || !Number.isSafeInteger(e.rev) || e.rev < 1) return null;
      if (typeof e.expires !== "number" || !Number.isFinite(e.expires) || e.expires <= now()) return null;
      if (e.offer === null) {
        return e.pending === true
          ? { rev: e.rev, offer: null, expires: e.expires, pending: true }
          : { rev: e.rev, offer: null, expires: e.expires };
      }
      if (!isValidOffer(e.offer)) return null;
      return {
        rev: e.rev,
        offer: { key: e.offer.key, company: e.offer.company, title: e.offer.title },
        expires: e.expires,
      };
    },
    rank: e => (e.pending === true ? 2 : e.offer !== null ? 1 : 0),
    sortKey: e => e.expires,
  });

  const slot = (tabId: number | undefined): string | null => (tabId === undefined || !Number.isInteger(tabId) ? null : String(tabId));

  return {
    async signal(tabId, url, opts) {
      const k = slot(tabId);
      if (k === null) return { error: "not from a tab", code: "bad_request" };
      const page = pageKey(url);
      if (page === null) return { offer: null };
      let reservedRev = 0;
      await table.withLock(async ({ read, write }) => {
        const m = await read();
        reservedRev = (m[k]?.rev ?? 0) + 1;
        m[k] = { rev: reservedRev, offer: null, expires: now() + TOMBSTONE_TTL_MS, pending: true };
        await write(m);
      });
      let outcome: FindOutcome;
      try { outcome = parseFind(await d.native({ op: "jobFind", url: page }, { fresh: opts?.fresh !== false })); } catch {
        outcome = { ok: false, error: "the Vani Apply Mac app isn't reachable", code: "unreachable" };
      }
      if (!outcome.ok) {
        await table.withLock(async ({ read, write }) => {
          const m = await read();
          if (m[k]?.rev === reservedRev && m[k]?.pending === true) {
            m[k] = { rev: reservedRev, offer: null, expires: now() + TOMBSTONE_TTL_MS };
            await write(m);
          }
        });
        return { error: outcome.error, code: outcome.code };
      }
      let committed = false;
      await table.withLock(async ({ read, write }) => {
        const m = await read();
        if (m[k]?.rev !== reservedRev) return;
        m[k] = outcome.offer
          ? { rev: reservedRev, offer: outcome.offer, expires: now() + OFFER_TTL_MS }
          : { rev: reservedRev, offer: null, expires: now() + TOMBSTONE_TTL_MS };
        await write(m);
        committed = true;
      });
      if (!committed || !outcome.offer) return { offer: null };
      return { offer: outcome.offer, token: offerToken(reservedRev, outcome.offer.key) };
    },
    async pending(tabId) {
      const k = slot(tabId);
      if (k === null) return null;
      const entry = await table.get(k);
      if (!entry || !entry.offer) return null;
      return { offer: entry.offer, token: offerToken(entry.rev, entry.offer.key) };
    },
    async mark(tabId, token, key) {
      const k = slot(tabId);
      if (k === null) return { error: "there is nothing to mark", code: "no_offer" };
      const parsed = parseOfferToken(token);
      if (!parsed || (key !== undefined && key !== parsed.key)) {
        return { error: "this offer is no longer active", code: "stale_offer" };
      }
      const entry = await table.get(k);
      if (!entry) return { error: "there is nothing to mark", code: "no_offer" };
      if (!entry.offer || entry.rev !== parsed.rev || entry.offer.key !== parsed.key) {
        return { error: "this offer is no longer active", code: "stale_offer" };
      }
      const offer = entry.offer;
      let r: unknown;
      try { r = await d.native({ op: "jobMark", key: offer.key }); } catch {
        return { error: "the Vani Apply Mac app isn't reachable", code: "unreachable" };
      }
      const o = typeof r === "object" && r !== null ? r as Record<string, unknown> : {};
      if (o.ok === true && o.mark === "applied" && o.key === offer.key) {
        await table.withLock(async ({ read, write }) => {
          const m = await read();
          const cur = m[k];
          if (cur && cur.rev === parsed.rev && cur.offer?.key === parsed.key) {
            m[k] = { rev: cur.rev + 1, offer: null, expires: now() + TOMBSTONE_TTL_MS };
            await write(m);
          }
        });
        return { ok: true, offer };
      }
      // A refusal keeps the offer, so the user can try again.
      return { error: typeof o.error === "string" ? o.error.slice(0, 300) : "the Mac app did not confirm the mark", code: typeof o.code === "string" ? o.code : "error" };
    },
    async dismiss(tabId, token, key) {
      const k = slot(tabId);
      if (k === null) return { ok: true };
      if (token === undefined) {
        await table.withLock(async ({ read, write }) => {
          const m = await read();
          const cur = m[k];
          if (!cur) return;
          m[k] = { rev: cur.rev + 1, offer: null, expires: now() + TOMBSTONE_TTL_MS };
          await write(m);
        });
        return { ok: true };
      }
      const parsed = parseOfferToken(token);
      if (!parsed || (key !== undefined && key !== parsed.key)) {
        return { error: "this offer is no longer active", code: "stale_offer" };
      }
      return table.withLock(async ({ read, write }) => {
        const m = await read();
        const cur = m[k];
        if (!cur || !cur.offer || cur.rev !== parsed.rev || cur.offer.key !== parsed.key) {
          return { error: "this offer is no longer active", code: "stale_offer" };
        }
        m[k] = { rev: cur.rev + 1, offer: null, expires: now() + TOMBSTONE_TTL_MS };
        await write(m);
        return { ok: true };
      });
    },
  };
}

// --- content side ----------------------------------------------------------------

export interface AppliedUi {
  /** Ask: Mark "title" at company as Applied? */
  offer(o: Offer): void;
  working(o: Offer): void;
  done(o: Offer): void;
  failed(o: Offer, message: string): void;
  hide(): void;
}

export interface FlowDeps {
  send(msg: PageToBackground): Promise<unknown>;
  ui: AppliedUi;
  href(): string;
  now?(): number;
}

export interface AppliedFlow {
  /** The user pressed a final Submit on this page. */
  submitted(): Promise<void>;
  /** A page just loaded: show an offer waiting for this tab. */
  resume(): Promise<void>;
  /** The background pushed an offer directly to the top frame; returns true when shown. */
  show(offer: Offer, token: string): boolean;
  /** The popup marked or dismissed an offer; hides the card when its token matches. */
  clear(token: string): boolean;
  /** "Mark Applied" was clicked. */
  accept(): Promise<void>;
  /** "Not now" was clicked. */
  dismiss(): Promise<void>;
}

export function createAppliedFlow(d: FlowDeps): AppliedFlow {
  const now = d.now ?? Date.now;
  let shown: { offer: Offer; token: string } | null = null;
  let marking = false;
  let asking = false;
  const dismissedAt = new Map<string, number>();

  function present(offer: Offer, token: string): void {
    shown = { offer, token };
    d.ui.offer(offer);
  }

  async function resume(): Promise<void> {
    let r: unknown;
    try { r = await d.send({ type: "appliedPending" }); } catch { return; }
    const reply = typeof r === "object" && r !== null ? r as { offer?: unknown; token?: unknown } : {};
    if (!isValidOffer(reply.offer) || !isValidOfferToken(reply.token)) return;
    const parsed = parseOfferToken(reply.token);
    if (!parsed || parsed.key !== reply.offer.key) return;
    if (!shown && !marking) present(reply.offer, reply.token);
  }

  return {
    async submitted() {
      if (marking || asking) return;
      const url = pageKey(d.href());
      if (url === null) return; // not an http(s) page: nothing to look up
      asking = true;
      let r: unknown;
      try { r = await d.send({ type: "appliedSignal", url }); } catch { return; } finally { asking = false; }
      // An unreachable app, an untracked page and an ambiguous one are all silent: this is a convenience, not a gate.
      const reply = typeof r === "object" && r !== null ? r as { offer?: unknown; token?: unknown; shownInTop?: unknown } : {};
      if (!isValidOffer(reply.offer) || !isValidOfferToken(reply.token)) return;
      const parsed = parseOfferToken(reply.token);
      if (!parsed || parsed.key !== reply.offer.key) return;
      // A form in a frame: the top frame already shows the question, so it is not asked twice.
      if (reply.shownInTop === true) return;
      const t = dismissedAt.get(reply.offer.key);
      if (t !== undefined && now() - t < DISMISS_QUIET_MS) return;
      if (shown?.offer.key === reply.offer.key) {
        shown = { offer: reply.offer, token: reply.token };
      } else {
        present(reply.offer, reply.token);
      }
    },
    resume,
    show(offer, token) {
      if (marking) return false;
      if (!isValidOffer(offer) || !isValidOfferToken(token)) return false;
      const next = parseOfferToken(token);
      if (!next || next.key !== offer.key) return false;
      if (shown?.token === token) return true;
      const cur = shown ? parseOfferToken(shown.token) : null;
      if (cur && next.rev < cur.rev) return false;
      present(offer, token);
      return true;
    },
    clear(token) {
      if (marking || !shown || shown.token !== token) return false;
      shown = null;
      d.ui.hide();
      return true;
    },
    async accept() {
      const current = shown;
      if (!current || marking) return;
      marking = true;
      d.ui.working(current.offer);
      let refresh = false;
      try {
        let r: unknown;
        try { r = await d.send({ type: "appliedMark", token: current.token, key: current.offer.key }); } catch {
          r = { error: "the Vani Apply Mac app isn't reachable" };
        }
        const o = typeof r === "object" && r !== null ? r as Record<string, unknown> : {};
        if (o.ok === true) {
          shown = null;
          d.ui.done(current.offer);
        } else if (o.code === "stale_offer" || o.code === "no_offer") {
          shown = null;
          d.ui.hide();
          refresh = true;
        } else {
          d.ui.failed(current.offer, typeof o.error === "string" ? o.error : "could not mark the job");
        }
      } finally {
        marking = false;
      }
      if (refresh) await resume();
    },
    async dismiss() {
      const current = shown;
      if (!current || marking) return;
      shown = null;
      dismissedAt.set(current.offer.key, now());
      d.ui.hide();
      try { await d.send({ type: "appliedDismiss", token: current.token, key: current.offer.key }); } catch { /* the offer expires by itself */ }
    },
  };
}
