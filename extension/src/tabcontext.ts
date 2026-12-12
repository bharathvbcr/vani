// Posting-scoped per-tab job context matching and tenant boundary extraction.
// Free of DOM and chrome.* globals so `bun test` runs it directly.
import { ID_PARAMS, isWorkdaySharedHost, pageKey, postingKey, workdaySharedPath } from "./applied";
import { isUnsupportedSaveHost } from "./jobsitehosts";

export interface TabJobEntry<T = unknown> {
  postingKey: string;
  pageKey: string;
  tenantPrefix: string | null;
  origin: string;
  tabPostingKey: string | null;
  result: T;
  expires: number;
}

const GREENHOUSE_HOST = /^boards(?:\.eu)?\.greenhouse\.io$/;
const LEVER_HOST = /^jobs(?:\.eu)?\.lever\.co$/;
const ASHBY_HOST = /^jobs(?:\.eu)?\.ashbyhq\.com$/;
const WORKDAY_TENANT_HOST = /\.myworkdayjobs\.com$/;
const WORKDAY_LOCALE = /^[a-z]{2}-[A-Z]{2}$/;

const POSTING_CONTAINERS = new Set([
  "job",
  "jobs",
  "details",
  "position",
  "positions",
  "role",
  "roles",
  "opening",
  "openings",
  "posting",
  "postings",
  "req",
  "requisition",
  "requisitions",
]);

const APPLY_STEP_EXACT = new Set([
  "apply",
  "application",
  "questions",
  "questionnaire",
  "review",
  "confirm",
  "confirmation",
  "submit",
  "submitted",
  "thank-you",
  "thankyou",
  "thanks",
  "autofillwithresume",
  "applymanually",
]);

const UUID_SEGMENT = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const NUMERIC_ID_SEGMENT = /^\d{4,}$/;
const WORKDAY_REQ_SEGMENT = /_(?:r|jr|req)?\d{3,}$/i;

function isApplyStepSegment(seg: string): boolean {
  const s = seg.toLowerCase();
  return APPLY_STEP_EXACT.has(s) || s.startsWith("apply-") || s.startsWith("application-");
}

/** Origin of an http(s) URL, or null. */
export function originOfURL(raw: string | undefined): string | null {
  try {
    const o = new URL(raw ?? "").origin;
    return o && o !== "null" ? o : null;
  } catch {
    return null;
  }
}

/** True when `host` is a multi-tenant ATS host whose URL path encodes the company/site boundary. */
export function isMultiTenantAtsHost(host: string): boolean {
  const h = host.toLowerCase().replace(/\.$/, "");
  return (
    GREENHOUSE_HOST.test(h) ||
    LEVER_HOST.test(h) ||
    ASHBY_HOST.test(h) ||
    isWorkdaySharedHost(h) ||
    WORKDAY_TENANT_HOST.test(h)
  );
}

/** True when `host` is a job aggregator where continuation reuse across URLs must never apply. */
export function isJobAggregatorHost(host: string): boolean {
  return isUnsupportedSaveHost(host);
}

interface ParsedTenant {
  host: string;
  origin: string;
  tenantPrefix: string | null;
  tail: string[];
  multiTenant: boolean;
  searchParams: URLSearchParams;
}

function parseNormalizedUrl(normalizedPageKey: string): ParsedTenant | null {
  let u: URL;
  try {
    u = new URL(normalizedPageKey);
  } catch {
    return null;
  }
  const host = u.hostname.toLowerCase();
  const origin = u.origin;
  if (!origin || origin === "null") return null;
  const segs = u.pathname.split("/").filter(Boolean);

  if (GREENHOUSE_HOST.test(host)) {
    if (segs.length >= 1 && segs[0]!.toLowerCase() !== "embed") {
      return { host, origin, tenantPrefix: `/${segs[0]!.toLowerCase()}`, tail: segs.slice(1), multiTenant: true, searchParams: u.searchParams };
    }
    return { host, origin, tenantPrefix: null, tail: segs, multiTenant: true, searchParams: u.searchParams };
  }

  if (LEVER_HOST.test(host) || ASHBY_HOST.test(host)) {
    if (segs.length >= 1) {
      return { host, origin, tenantPrefix: `/${segs[0]!.toLowerCase()}`, tail: segs.slice(1), multiTenant: true, searchParams: u.searchParams };
    }
    return { host, origin, tenantPrefix: null, tail: segs, multiTenant: true, searchParams: u.searchParams };
  }

  if (isWorkdaySharedHost(host)) {
    const rest = segs.length > 0 && WORKDAY_LOCALE.test(segs[0]!) ? segs.slice(1) : segs;
    const shared = workdaySharedPath(rest);
    if (shared) {
      return {
        host,
        origin,
        tenantPrefix: `/recruiting/${shared.tenant.toLowerCase()}/${shared.site.toLowerCase()}`,
        tail: shared.rest,
        multiTenant: true,
        searchParams: u.searchParams,
      };
    }
    return { host, origin, tenantPrefix: null, tail: rest, multiTenant: true, searchParams: u.searchParams };
  }

  if (WORKDAY_TENANT_HOST.test(host)) {
    const rest = segs.length > 0 && WORKDAY_LOCALE.test(segs[0]!) ? segs.slice(1) : segs;
    if (rest.length >= 1) {
      return { host, origin, tenantPrefix: `/${rest[0]!.toLowerCase()}`, tail: rest.slice(1), multiTenant: true, searchParams: u.searchParams };
    }
    return { host, origin, tenantPrefix: null, tail: rest, multiTenant: true, searchParams: u.searchParams };
  }

  return { host, origin, tenantPrefix: null, tail: segs, multiTenant: false, searchParams: u.searchParams };
}

/**
 * Extract the company/site tenant prefix for multi-tenant ATS hosts:
 * - Greenhouse: `/{board}`
 * - Lever: `/{company}`
 * - Ashby: `/{company}`
 * - Workday shared host: `/recruiting/{tenant}/{site}`
 * - Workday tenant host: `/{site}`
 * Returns `null` for single-company career sites or malformed/root multi-tenant paths.
 */
export function extractTenantPrefix(raw: unknown): string | null {
  const pKey = pageKey(raw);
  if (pKey === null) return null;
  return parseNormalizedUrl(pKey)?.tenantPrefix ?? null;
}

/** True when `segs` contains an application-step path segment such as `/apply`, `/application`, `/questions`, `/review`, or `/confirm`. */
export function isApplicationStepPath(pathname: string): boolean {
  const segs = pathname.split("/").filter(Boolean);
  return segs.some(isApplyStepSegment);
}

/** Extract lowercased posting IDs/slugs from a normalized URL's tail segments and ID query params. */
function extractPostingTokens(parsed: ParsedTenant): { queryIds: Map<string, string>; pathIds: Set<string> } {
  const queryIds = new Map<string, string>();
  for (const name of ID_PARAMS) {
    const v = parsed.searchParams.get(name);
    if (v !== null && v !== "") queryIds.set(name, v.toLowerCase());
  }

  const pathIds = new Set<string>();
  const tail = parsed.tail;

  // 1. Segments following a posting container (e.g. /jobs/42, /job/Location/Title_R1/apply).
  for (let i = 0; i < tail.length; i++) {
    const seg = tail[i]!.toLowerCase();
    if (!POSTING_CONTAINERS.has(seg)) continue;
    const after: string[] = [];
    for (let j = i + 1; j < tail.length; j++) {
      if (isApplyStepSegment(tail[j]!)) break;
      after.push(tail[j]!.toLowerCase());
    }
    const last = after.at(-1);
    if (last) pathIds.add(last);
  }

  // 2. Lever/Ashby direct posting slug immediately after tenantPrefix (/{company}/{postingId}/apply).
  if ((LEVER_HOST.test(parsed.host) || ASHBY_HOST.test(parsed.host)) && tail.length > 0 && !isApplyStepSegment(tail[0]!)) {
    pathIds.add(tail[0]!.toLowerCase());
  }

  // 3. Explicit UUID, long numeric ID, or Workday req slug anywhere in tail.
  for (const rawSeg of tail) {
    if (UUID_SEGMENT.test(rawSeg) || NUMERIC_ID_SEGMENT.test(rawSeg) || WORKDAY_REQ_SEGMENT.test(rawSeg)) {
      pathIds.add(rawSeg.toLowerCase());
    }
  }

  return { queryIds, pathIds };
}

function hasConflictingPostingIdentity(entry: TabJobEntry<unknown>, current: ParsedTenant): boolean {
  const curTokens = extractPostingTokens(current);
  if (curTokens.queryIds.size === 0 && curTokens.pathIds.size === 0) return false;

  const entryParsed = parseNormalizedUrl(entry.pageKey);
  if (!entryParsed) return true;
  const entryTokens = extractPostingTokens(entryParsed);
  const entryAllIds = new Set<string>([...entryTokens.pathIds, ...entryTokens.queryIds.values()]);

  for (const [param, val] of curTokens.queryIds) {
    const prev = entryTokens.queryIds.get(param);
    if (prev !== undefined) {
      if (prev !== val) return true;
    } else if (!entryAllIds.has(val)) {
      return true;
    }
  }

  for (const id of curTokens.pathIds) {
    if (!entryAllIds.has(id)) return true;
  }

  return false;
}

/** Build a posting-scoped TabJobEntry from a resolved job URL and optional parent tab URL. */
export function createTabJobEntry<T>(
  url: string,
  tabURL: string | undefined,
  result: T,
  expires: number,
): TabJobEntry<T> | null {
  const pKey = pageKey(url);
  const postKey = postingKey(url);
  if (pKey === null || postKey === null) return null;
  const parsed = parseNormalizedUrl(pKey);
  if (!parsed) return null;
  const tabPostingKey = tabURL ? postingKey(tabURL) : null;
  return {
    postingKey: postKey,
    pageKey: pKey,
    tenantPrefix: parsed.tenantPrefix,
    origin: parsed.origin,
    tabPostingKey,
    result,
    expires,
  };
}

/** Validate a stored TabJobEntry against its schema and expiry timestamp. */
export function sanitizeTabJobEntry<T>(raw: unknown, now: number): TabJobEntry<T> | null {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) return null;
  const e = raw as Partial<TabJobEntry<T>>;
  if (
    typeof e.postingKey !== "string" ||
    e.postingKey === "" ||
    typeof e.pageKey !== "string" ||
    e.pageKey === "" ||
    typeof e.origin !== "string" ||
    e.origin === "" ||
    (e.tenantPrefix !== null && typeof e.tenantPrefix !== "string") ||
    (e.tabPostingKey !== null && typeof e.tabPostingKey !== "string") ||
    typeof e.expires !== "number" ||
    e.expires <= now ||
    !e.result ||
    typeof e.result !== "object"
  ) {
    return null;
  }
  return {
    postingKey: e.postingKey,
    pageKey: e.pageKey,
    tenantPrefix: e.tenantPrefix ?? null,
    origin: e.origin,
    tabPostingKey: e.tabPostingKey ?? null,
    result: e.result,
    expires: e.expires,
  };
}

/**
 * Determine whether a cached TabJobEntry applies to `(url, tabURL)`:
 * - Rule A: Current URL's `postingKey` equals the cached `postingKey`.
 * - Rule B: Sender is a cross-origin embedded frame whose parent `tabURL` matches the cached `tabPostingKey` or `postingKey`.
 * - Rule C: Not a job aggregator host; shares `origin` and `tenantPrefix` (non-null on multi-tenant ATS hosts);
 *   carries no conflicting posting ID or slug; and has an application-step path.
 */
export function matchesTabJobContext(entry: TabJobEntry<unknown>, url: string, tabURL?: string): boolean {
  const curPageKey = pageKey(url);
  const curPostingKey = postingKey(url);
  if (curPageKey === null || curPostingKey === null) return false;

  // Rule A: exact posting match (including Workday route normalization and Greenhouse embeds).
  if (curPostingKey === entry.postingKey) return true;

  const parsed = parseNormalizedUrl(curPageKey);
  if (!parsed) return false;

  // Rule B: cross-origin embedded frame whose parent tab URL matches the cached posting.
  if (tabURL) {
    const tabPageKey = pageKey(tabURL);
    const tabOrigin = tabPageKey ? originOfURL(tabPageKey) : null;
    if (tabOrigin !== null && tabOrigin !== parsed.origin) {
      const curTabPostingKey = postingKey(tabURL);
      if (
        curTabPostingKey !== null &&
        (curTabPostingKey === entry.postingKey ||
          (entry.tabPostingKey !== null && curTabPostingKey === entry.tabPostingKey))
      ) {
        return true;
      }
    }
  }

  // Rule C: same-origin, same-tenant application-step continuation without conflicting posting ID.
  if (isJobAggregatorHost(parsed.host)) return false;
  if (parsed.origin !== entry.origin) return false;
  if (parsed.multiTenant) {
    if (parsed.tenantPrefix === null || entry.tenantPrefix === null || parsed.tenantPrefix !== entry.tenantPrefix) {
      return false;
    }
  } else if (parsed.tenantPrefix !== entry.tenantPrefix) {
    return false;
  }
  if (!parsed.tail.some(isApplyStepSegment)) return false;
  if (hasConflictingPostingIdentity(entry, parsed)) return false;
  return true;
}

/**
 * Determine whether `chrome.tabs.onUpdated` with `nextTabUrl` should retain `entry`.
 * Retains when the new top-level URL matches `entry` (Rules A/C) or still matches `entry.tabPostingKey`
 * (e.g. parent page hosting a tracked cross-origin ATS iframe).
 */
export function shouldRetainTabJobContext(entry: TabJobEntry<unknown>, nextTabUrl: string): boolean {
  if (matchesTabJobContext(entry, nextTabUrl, nextTabUrl)) return true;
  if (entry.tabPostingKey !== null) {
    const nextPosting = postingKey(nextTabUrl);
    if (nextPosting !== null && nextPosting === entry.tabPostingKey) return true;
  }
  return false;
}
