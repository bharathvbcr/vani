// Tab-scoped jobFind resolver shared across jobRow, jobKey, appliedSignal, and post-submit confirmation.
// Free of DOM and chrome.* globals so `bun test` can test it directly.
import { pageKey } from "./applied";
import { type FindCache, isFindFailure } from "./jobfind";
import { MAX_JOB_URL } from "./messages";
import type { SessionMapStore } from "./sessionstore";
import {
  type TabJobEntry,
  createTabJobEntry,
  matchesTabJobContext,
  originOfURL,
  shouldRetainTabJobContext,
} from "./tabcontext";

/** Per-tab resolved job context TTL (30 minutes). */
export const TAB_JOB_TTL_MS = 30 * 60_000;
/** Bounded number of tabs kept in the tab job context session table. */
export const MAX_TAB_JOBS = 64;
/** Maximum fallback jobFind probes per tab on a primary miss (caps native process spawns). */
export const MAX_JOB_ROW_PROBES = 4;

export type TabJobResult = Record<string, unknown>;

export interface TabJobResolveContext {
  tabId?: number;
  tabURL?: string;
}

export interface TabJobResolveOptions {
  /** Skip remembered findCache replies and re-validate tabJobStore hits against the host. */
  fresh?: boolean;
  /** Explicit candidate URLs (e.g., snapshotted posting URL from submitBegin) to probe before frame/cache fallback. */
  candidates?: Array<string | undefined>;
}

export interface TabJobResolverDeps {
  findCache: Pick<FindCache, "find">;
  frameRegistry: { pages(tabId: number): Promise<string[]> };
  tabJobStore: SessionMapStore<TabJobEntry<TabJobResult>>;
  now?(): number;
  ttlMs?: number;
  maxProbes?: number;
  maxJobUrl?: number;
}

export interface TabJobResolver {
  /**
   * Resolve a tab's jobFind reply: try `primaryUrl` first, then explicit candidates, cross-origin
   * `ctx.tabURL` and `frameRegistry.pages` (capped at `MAX_JOB_ROW_PROBES`), and finally `tabJobStore`
   * (with fresh re-validation of `entry.pageKey` when `opts.fresh` is true).
   */
  resolve(ctx: TabJobResolveContext, primaryUrl: string, opts?: TabJobResolveOptions): Promise<unknown>;
  /**
   * Read any already-cached canonical posting URL for `(tabId, url, tabURL)` from `tabJobStore`
   * without spawning native lookups.
   */
  cachedJobUrl(tabId: number | undefined, url: string, tabURL?: string): Promise<string | undefined>;
  /** Drop a tab's cached job context when top-level navigation leaves the tracked posting / apply flow. */
  invalidate(tabId: number, nextTabUrl: string): Promise<void>;
  /** Clear cached job context for one tab, or all tabs when `tabId` is omitted. */
  clear(tabId?: number): Promise<void>;
}

function replyRecord(r: unknown): Record<string, unknown> | null {
  return typeof r === "object" && r !== null && !Array.isArray(r) ? r as Record<string, unknown> : null;
}

/** True when a jobFind reply names a found tracked job object. */
export function isFoundJobReply(reply: unknown): reply is TabJobResult {
  const r = replyRecord(reply);
  return r !== null && r.found === true && typeof r.job === "object" && r.job !== null;
}

/** Validate and normalize a posting URL with `pageKey` and `MAX_JOB_URL` bounds. */
export function normalizeResolvedJobUrl(raw: unknown, maxJobUrl = MAX_JOB_URL): string | undefined {
  if (typeof raw !== "string" || raw.length === 0 || raw.length > maxJobUrl) return undefined;
  const k = pageKey(raw);
  return k !== null && k.length <= maxJobUrl ? k : undefined;
}

export function createTabJobResolver(d: TabJobResolverDeps): TabJobResolver {
  const now = d.now ?? Date.now;
  const ttlMs = d.ttlMs ?? TAB_JOB_TTL_MS;
  const maxProbes = d.maxProbes ?? MAX_JOB_ROW_PROBES;
  const maxJobUrl = d.maxJobUrl ?? MAX_JOB_URL;

  const validTabId = (tabId: number | undefined): string | null =>
    tabId === undefined || !Number.isInteger(tabId) || tabId < 0 ? null : String(tabId);

  async function saveContext(
    tabId: number | undefined,
    url: string,
    tabURL: string | undefined,
    result: TabJobResult,
  ): Promise<void> {
    const k = validTabId(tabId);
    if (k === null) return;
    const entry = createTabJobEntry(url, tabURL, result, now() + ttlMs);
    if (!entry) return;
    await d.tabJobStore.withLock(async ({ read, write }) => {
      const m = await read();
      m[k] = entry;
      await write(m);
    });
  }

  async function readMatchingEntry(
    tabId: number | undefined,
    url: string,
    tabURL: string | undefined,
  ): Promise<TabJobEntry<TabJobResult> | null> {
    const k = validTabId(tabId);
    if (k === null) return null;
    const entry = await d.tabJobStore.get(k);
    if (!entry) return null;
    return matchesTabJobContext(entry, url, tabURL) ? entry : null;
  }

  return {
    async resolve(ctx, primaryUrl, opts) {
      const fresh = opts?.fresh === true;
      const findOpts = fresh ? { fresh: true } : undefined;

      const first = await d.findCache.find(primaryUrl, findOpts);
      if (isFoundJobReply(first)) {
        await saveContext(ctx.tabId, primaryUrl, ctx.tabURL, first);
        return first;
      }
      if (isFindFailure(first) || replyRecord(first)?.ambiguous === true) return first;

      const seen = new Set<string>([pageKey(primaryUrl) ?? primaryUrl]);
      const candidates: string[] = [];
      const ownOrigin = originOfURL(primaryUrl);

      const addCandidate = (raw: string | undefined, requireCrossOrigin: boolean): void => {
        if (!raw || raw.length > maxJobUrl || candidates.length >= maxProbes) return;
        if (!raw.startsWith("https://") && !raw.startsWith("http://")) return;
        if (requireCrossOrigin && ownOrigin !== null && originOfURL(raw) === ownOrigin) return;
        const k = pageKey(raw);
        if (k === null || k.length > maxJobUrl || seen.has(k)) return;
        seen.add(k);
        candidates.push(requireCrossOrigin ? raw : k);
      };

      // Explicit candidates (such as a snapshotted resolvedJobUrl from submitBegin) may share an origin
      // with a post-submit confirmation page, so they are bounded and validated without ownOrigin exclusion.
      if (opts?.candidates) {
        for (const c of opts.candidates) addCandidate(c, false);
      }

      if (ctx.tabId !== undefined) {
        // Only another origin's page (the posting that embeds a cross-origin ATS frame) is probed from
        // tabURL / frameRegistry. A URL on the sender's own origin may be a stale SPA load URL or frame.
        addCandidate(ctx.tabURL, true);
        try {
          const pages = await d.frameRegistry.pages(ctx.tabId);
          for (const p of pages) addCandidate(p, true);
        } catch { /* ignore frame registry read error */ }
      }

      for (const candidate of candidates) {
        const reply = await d.findCache.find(candidate, findOpts);
        if (isFoundJobReply(reply)) {
          await saveContext(ctx.tabId, candidate, ctx.tabURL, reply);
          return reply;
        }
        if (replyRecord(reply)?.ambiguous === true) return reply;
        if (isFindFailure(reply)) break;
      }

      if (ctx.tabId !== undefined) {
        const entry = await readMatchingEntry(ctx.tabId, primaryUrl, ctx.tabURL);
        if (entry) {
          if (fresh) {
            const entryKey = normalizeResolvedJobUrl(entry.pageKey, maxJobUrl);
            if (!entryKey || seen.has(entryKey)) return first;
            const refreshed = await d.findCache.find(entryKey, { fresh: true });
            if (isFoundJobReply(refreshed)) {
              await saveContext(ctx.tabId, entryKey, ctx.tabURL, refreshed);
            }
            return refreshed;
          }
          return entry.result;
        }
      }

      return first;
    },

    async cachedJobUrl(tabId, url, tabURL) {
      const entry = await readMatchingEntry(tabId, url, tabURL);
      if (!entry) return undefined;
      return normalizeResolvedJobUrl(entry.pageKey, maxJobUrl);
    },

    async invalidate(tabId, nextTabUrl) {
      const k = validTabId(tabId);
      if (k === null) return;
      await d.tabJobStore.withLock(async ({ read, write }) => {
        const m = await read();
        const entry = m[k];
        if (!entry || shouldRetainTabJobContext(entry, nextTabUrl)) return;
        delete m[k];
        await write(m);
      });
    },

    async clear(tabId) {
      if (tabId === undefined) {
        await d.tabJobStore.clear();
        return;
      }
      const k = validTabId(tabId);
      if (k === null) return;
      await d.tabJobStore.withLock(async ({ read, write }) => {
        const m = await read();
        if (k in m) {
          delete m[k];
          await write(m);
        }
      });
    },
  };
}
