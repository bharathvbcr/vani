/**
 * A short memory of the meaning check's replies (background.ts, the "similar" message). Labels repeat from one Fill to the next
 * on the same portal, and every request is a native round trip of seconds; the same texts, split and floor give the same
 * pairs. Keyed by the request's content and never by the bank's revision, which changes after every Fill (fill counts).
 * Only a reading that ran (available) for a request that carried no values (private false) is kept: an error, a check that
 * did not run, and every private request go to the host each time.
 *
 * Chrome's background is a service worker and Safari's a non-persistent script, so memory alone is gone before the next
 * application. The entries are therefore also kept in a store (chrome.storage.session, background.ts), labels and replies
 * only; when there is no store or it throws, the in-memory copy serves, as the frame registry's does.
 */

import { MAX_MS, MAX_REPORT_BYTES, MAX_SIMILAR_CALLS, type FillReport, type SimilarCall, validateFillReport } from "./fillreportwire";

export const SIMILAR_CACHE_ENTRIES = 64;
export const SIMILAR_CACHE_TTL_MS = 10 * 60_000;
/** A request with more label text than this is not kept: the cache stays bounded in bytes as well as entries. */
export const SIMILAR_CACHE_MAX_CHARS = 20_000;

export interface SimilarKey { texts: readonly string[]; split: number; minCos: number; private: boolean }

type Entry = { reply: unknown; at: number };
type Kept = Map<string, Entry>;

/** Where the entries are kept between worker runs, oldest first. `load` returns whatever was saved (validated here). */
export interface SimilarStore {
  load(): Promise<unknown>;
  save(entries: Array<[string, Entry]>): Promise<void>;
}

export interface SimilarCache {
  /** The kept reply for this request, or undefined. A hit is moved to the newest place. */
  get(req: SimilarKey): Promise<unknown>;
  /** Keep the reply when the request and the reply are both eligible. */
  set(req: SimilarKey, reply: unknown): Promise<void>;
  clear(): Promise<void>;
  size(): Promise<number>;
}

const SHA256_HEX = /^[0-9a-f]{64}$/;
const UTF8 = new TextEncoder();

async function keyOf(req: SimilarKey): Promise<string | null> {
  if (req.private) return null;
  let chars = 0;
  for (const t of req.texts) chars += t.length;
  if (chars > SIMILAR_CACHE_MAX_CHARS) return null;
  if (typeof crypto?.subtle?.digest !== "function") return null;
  const digest = await crypto.subtle.digest("SHA-256", UTF8.encode(JSON.stringify([req.texts, req.split, req.minCos])));
  const bytes = new Uint8Array(digest);
  let hex = "";
  for (let i = 0; i < bytes.length; i++) hex += bytes[i]!.toString(16).padStart(2, "0");
  return hex;
}

function ran(reply: unknown): boolean {
  return typeof reply === "object" && reply !== null && !Array.isArray(reply)
    && (reply as Record<string, unknown>).available === true && !("error" in reply);
}

export function createSimilarCache(now: () => number, entries = SIMILAR_CACHE_ENTRIES, ttlMs = SIMILAR_CACHE_TTL_MS, store?: SimilarStore): SimilarCache {
  let memory: Kept = new Map();
  /** The last save failed: the store is behind memory, so memory is read until a save gets through. */
  let behind = false;
  let chain: Promise<unknown> = Promise.resolve();
  // Every read-modify-write runs alone: two Fills' requests must not overwrite one another's save.
  const locked = <T>(fn: () => Promise<T>): Promise<T> => {
    const next = chain.then(fn, fn);
    chain = next.catch(() => undefined);
    return next;
  };

  /** What the store holds, keeping only well-formed, live, SHA-256-keyed entries within the bound; the memory copy when the store throws. */
  async function read(): Promise<{ map: Kept; pruned: boolean }> {
    if (!store || behind) return { map: memory, pruned: false };
    let raw: unknown;
    try { raw = await store.load(); } catch { return { map: memory, pruned: false }; }
    const out: Kept = new Map();
    if (!Array.isArray(raw)) return { map: out, pruned: raw !== undefined };
    const t = now();
    let pruned = false;
    for (const e of raw) {
      if (!Array.isArray(e) || e.length !== 2 || typeof e[0] !== "string" || !SHA256_HEX.test(e[0])) { pruned = true; continue; }
      const v = e[1] as Partial<Entry> | null;
      if (typeof v !== "object" || v === null || typeof v.at !== "number" || !ran(v.reply) || t - v.at >= ttlMs) { pruned = true; continue; }
      out.set(e[0], { reply: v.reply, at: v.at });
    }
    while (out.size > entries) { out.delete(out.keys().next().value as string); pruned = true; }
    return { map: out, pruned };
  }

  async function write(m: Kept): Promise<void> {
    memory = m;
    if (!store) return;
    try { await store.save([...m]); behind = false; } catch { behind = true; /* the in-memory copy still serves this worker */ }
  }

  return {
    get: req => locked(async () => {
      const k = await keyOf(req);
      if (k === null) return undefined;
      const { map: m, pruned } = await read();
      const hit = m.get(k);
      if (!hit) {
        if (pruned) await write(m);
        else memory = m;
        return undefined;
      }
      m.delete(k);
      if (now() - hit.at >= ttlMs) { await write(m); return undefined; }
      m.set(k, hit);
      await write(m);
      return hit.reply;
    }),
    set: (req, reply) => locked(async () => {
      const k = await keyOf(req);
      if (k === null || !ran(reply)) return;
      const { map: m } = await read();
      m.delete(k);
      m.set(k, { reply, at: now() });
      while (m.size > entries) m.delete(m.keys().next().value as string);
      await write(m);
    }),
    clear: () => locked(() => write(new Map())),
    size: () => locked(async () => (await read()).map.size),
  };
}

// MARK: the calls' native timing (the fill report's ms.similar)

/** A call may begin this long before the fill's own clock started (the page's report counts from its first step) and still be the fill's. */
export const SIMILAR_TIMING_SLACK_MS = 2000;
/** Calls kept per frame until a report takes them, frames kept, and how long an untaken call is kept. */
const TIMED_PER_FRAME = 32;
const TIMED_FRAMES = 64;
const TIMED_TTL_MS = 15 * 60_000;

/** What the Mac app says about one similar call (SimilarOp.Timing): the time inside it, what answered, and for the resident process whether the model was already loaded. */
export interface NativeSimilarTiming { ms: number; via: "oneshot" | "resident" | "fallback"; warm?: boolean }

const isObject = (x: unknown): x is Record<string, unknown> => typeof x === "object" && x !== null && !Array.isArray(x);
const msOf = (x: unknown): number | null => typeof x === "number" && Number.isInteger(x) && x >= 0 && x <= MAX_MS ? x : null;

/** A reply's timing field as read here, or null for any shape the Mac app does not send. */
function nativeTiming(x: unknown): NativeSimilarTiming | null {
  if (!isObject(x) || !Object.keys(x).every(k => k === "ms" || k === "via" || k === "warm")) return null;
  const ms = msOf(x.ms);
  if (ms === null) return null;
  if (x.via === "resident") return typeof x.warm === "boolean" ? { ms, via: "resident", warm: x.warm } : null;
  if ((x.via === "oneshot" || x.via === "fallback") && x.warm === undefined) return { ms, via: x.via };
  return null;
}

/**
 * The similar reply without its "timing" field, and that timing when it is well formed. The field is always taken off,
 * so neither the page nor the cache ever holds one; a reply that is not an object passes through. The input is not changed.
 */
export function splitSimilarTiming(reply: unknown): { reply: unknown; timing: NativeSimilarTiming | null } {
  if (!isObject(reply) || !("timing" in reply)) return { reply, timing: null };
  const { timing, ...rest } = reply;
  return { reply: rest, timing: nativeTiming(timing) };
}

type TimedCall = { at: number; done: boolean; call: SimilarCall };

/**
 * The meaning check's calls by frame ("tabId:frameId"), kept by the background until that frame's fill report takes them.
 * `start` is called as a call begins and returns what records how it ended: a native timing, "cache" (the background's
 * own cache answered), or null (a reply with no timing). `take` hands a fill report the calls that began inside it (its
 * total time plus SIMILAR_TIMING_SLACK_MS), a call still running as "pending", and forgets every call of that frame, so
 * none lands in a later report. Bounded per frame, in frames (the least recent goes first) and in age. Pure over `now`.
 */
export function createSimilarTimings(now: () => number) {
  const frames = new Map<string, TimedCall[]>();
  function prune(t: number): void {
    for (const [k, list] of frames) {
      const kept = list.filter(c => t - c.at < TIMED_TTL_MS);
      if (kept.length === 0) frames.delete(k); else if (kept.length !== list.length) frames.set(k, kept);
    }
  }
  return {
    start(frame: string): (ended: NativeSimilarTiming | "cache" | null) => void {
      const at = now();
      prune(at);
      const list = frames.get(frame) ?? [];
      frames.delete(frame); // re-inserted last: the map's order is least recent first
      const entry: TimedCall = { at, done: false, call: { via: "pending", wall: 0 } };
      list.push(entry);
      if (list.length > TIMED_PER_FRAME) list.splice(0, list.length - TIMED_PER_FRAME);
      frames.set(frame, list);
      for (const k of frames.keys()) {
        if (frames.size <= TIMED_FRAMES) break;
        frames.delete(k);
      }
      return ended => {
        if (entry.done) return;
        entry.done = true;
        const wall = Math.min(MAX_MS, Math.max(0, Math.round(now() - at)));
        if (ended === "cache") entry.call = { via: "cache", wall };
        else if (ended === null) entry.call = { via: "untimed", wall };
        else if (ended.via === "resident") entry.call = { via: "resident", wall, native: ended.ms, warm: ended.warm === true };
        else entry.call = { via: ended.via, wall, native: ended.ms };
      };
    },
    take(frame: string, totalMs: number): SimilarCall[] {
      const t = now();
      const list = frames.get(frame) ?? [];
      frames.delete(frame);
      const from = t - Math.max(0, totalMs) - SIMILAR_TIMING_SLACK_MS;
      const out: SimilarCall[] = [];
      for (const c of list) {
        if (c.at < from) continue;
        if (!c.done) {
          c.done = true; // its end, when it comes, is not recorded anywhere
          out.push({ via: "pending", wall: Math.min(MAX_MS, Math.max(0, Math.round(t - c.at))) });
        } else out.push(c.call);
        if (out.length === MAX_SIMILAR_CALLS) break;
      }
      return out;
    },
    /** Frames holding calls now (tests). */
    frames: (): number => frames.size,
  };
}

export type SimilarTimings = ReturnType<typeof createSimilarTimings>;

/**
 * The report with the background's calls as ms.similar: whatever the page put there is dropped first, on every report.
 * They join only a fill report that has timing (ms). The calls are halved until the report fits MAX_REPORT_BYTES and
 * dropped if it never does: the rows the page sent are never cut for them. The input is not changed.
 */
export function withSimilarCalls(report: FillReport, calls: readonly SimilarCall[]): FillReport {
  if (!report.ms) return report;
  const utf8 = new TextEncoder();
  const { similar: _page, ...ms } = report.ms;
  const bare: FillReport = { ...report, ms };
  if (report.trigger !== "fill" || calls.length === 0) return bare;
  let keep = Math.min(calls.length, MAX_SIMILAR_CALLS);
  while (keep > 0) {
    const r: FillReport = { ...report, ms: { ...ms, similar: calls.slice(0, keep) } };
    if (utf8.encode(JSON.stringify(r)).length <= MAX_REPORT_BYTES) {
      const checked = validateFillReport(r);
      if (checked !== null) return checked;
    }
    keep = Math.floor(keep / 2);
  }
  return bare;
}
