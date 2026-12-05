// One lookup of the Mac app's job row per page, shared by every asker. `vani jobs find` is a ~1.5 GB process that
// takes 2 to 10 s, and one page load asks for it from the panel (jobRow), the resume offer (jobKey), the popup
// and the Submit signal. This keeps at most one in flight per page and remembers the answer, the failures too.
// The state is in this worker's memory only: a restart forgets it and the next ask looks up again.
import { pageKey } from "./applied";

/** A good reply is reused for a minute: scans run on page activity, and the row changes only when the owner works in the Mac app. */
export const FIND_OK_TTL_MS = 60_000;
/**
 * After a failed lookup (timeout, unreachable, error) the same page is not asked again for 5 s, then 10, 20, 40, and
 * at most 60 s while it keeps failing. The first step outlasts a scan burst (page mutations rescan every 0.8 to 3 s)
 * yet is short enough that a transient miss recovers within a glance; the cap equals a good reply's lifetime, so a
 * page whose lookup never works costs one process a minute, never more than one that works.
 */
export const FIND_FAIL_BASE_MS = 5_000;
export const FIND_FAIL_MAX_MS = 60_000;
/** Pages remembered; the least recently used one goes first. A tab visits few postings, so this holds many tabs' worth. */
export const FIND_MAX_PAGES = 64;

interface Entry {
  /** The settled reply, until it expires. */
  reply?: unknown;
  expires: number;
  /** Failed lookups in a row; a good reply resets it. Kept past the expiry so the next failure backs off further. */
  failures: number;
  /** The lookup running now, joined by every asker. */
  pending?: Promise<unknown>;
}

export interface FindCache {
  /**
   * The reply for this page's job lookup. `fresh` skips a remembered reply (a person's own action wants a current
   * answer) but still joins a lookup already running, which started moments ago. A page with no usable URL is
   * looked up as given, uncached.
   */
  find(url: string, opts?: { fresh?: boolean }): Promise<unknown>;
  /** Forget every remembered reply (a mark or an ingest changed what the Mac app would answer); lookups running now still settle. */
  clear(): void;
}

/** A reply that is not an answer: an error body, or something that is not an object at all. */
export function isFindFailure(reply: unknown): boolean {
  return typeof reply !== "object" || reply === null || typeof (reply as { error?: unknown }).error === "string";
}

export function createFindCache(d: { native(url: string): Promise<unknown>; now?(): number }): FindCache {
  const now = d.now ?? Date.now;
  /** Insertion order is recency order: an entry that is used is moved to the end. */
  const entries = new Map<string, Entry>();

  function touch(key: string, e: Entry): void {
    entries.delete(key);
    entries.set(key, e);
    while (entries.size > FIND_MAX_PAGES) {
      const oldest = [...entries].find(([, v]) => v.pending === undefined);
      if (!oldest) break;
      entries.delete(oldest[0]);
    }
  }

  return {
    find(url, opts) {
      const key = pageKey(url) ?? url;
      let e = entries.get(key);
      if (e?.pending) return e.pending;
      if (e && !opts?.fresh && e.reply !== undefined && now() < e.expires) { touch(key, e); return Promise.resolve(e.reply); }
      const entry: Entry = e ?? { expires: 0, failures: 0 };
      e = entry;
      const run = (async (): Promise<unknown> => {
        let reply: unknown;
        try { reply = await d.native(url); } catch (err) { reply = { error: err instanceof Error ? err.message : "the lookup did not run", code: "unreachable" }; }
        return reply;
      })().then(reply => {
        // clear() may have dropped this entry while it ran; a late reply does not bring it back.
        if (entries.get(key) !== entry) return reply;
        entry.pending = undefined;
        entry.reply = reply;
        if (isFindFailure(reply)) {
          entry.failures++;
          entry.expires = now() + Math.min(FIND_FAIL_BASE_MS * 2 ** (entry.failures - 1), FIND_FAIL_MAX_MS);
        } else {
          entry.failures = 0;
          entry.expires = now() + FIND_OK_TTL_MS;
        }
        return reply;
      });
      entry.pending = run;
      touch(key, entry);
      return run;
    },
    clear() {
      entries.clear();
    },
  };
}
