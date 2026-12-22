// Talking to every frame of a tab. ATS forms often sit in a cross-origin iframe
// (a Greenhouse embed on a company page), where a copy of the content script runs
// beside the top frame's. A message sent to the whole tab resolves with whichever
// frame replies first, so an empty top frame used to answer "filled 0" while the
// frame holding the form was dropped. Instead each frame that holds a listener
// is asked on its own (by frameId), every one is bounded by a timeout, and the
// answers are added up. A frame that fails or does not answer is counted and
// reported, never taken as "nothing to fill".
//
// Finding the frames. scripting.executeScript lists only frames the extension
// may script: the activeTab page, not a cross-origin iframe whose host is only
// in content_scripts.matches (seen in Chrome 155, test/live.ts). So each frame's
// content script also registers itself with the background when it starts
// (`frameReady`; the sender's frameId needs no host permission), and a tab's
// frames are the registered ones plus the probed ones. A registered frame whose
// listener has gone (the frame navigated away) is dropped as gone, not counted.
//
// The content side answers every message it accepts, empty results included,
// so no sender is left with an open port.
import {
  type CaptureReply, type FillReply, type ScanReply, type ToContent,
  checkToContent, isCaptureReply, isFillReply, isScanReply,
} from "./messages";
import type { FillOutcome } from "./fill";
import type { FormAuditReport } from "./formaudit";
import type { PortalInfo } from "./portal";
import { checkResumeFile, checkResumeName } from "./resume";
import { createSessionMapStore } from "./sessionstore";

/** Reply when a fill is already writing. Not an empty outcome list: that would look like a successful fill of nothing. */
export const FILL_BUSY = "a fill is already running";
/** Interval between content-script fill lease heartbeats while a fill is running. */
export const FILL_HEARTBEAT_MS = 30_000;

let fillClaimed = false;
let fillRecording = false;
let activeFillId: string | undefined;

/**
 * Per-realm fill lock. Taken synchronously, before any await on the fill path.
 * The frame reply budget does not release it; releaseFillClaim does, when the fill returns or throws.
 */
export function tryClaimFill(fillId?: string): boolean {
  if (fillClaimed) return false;
  fillClaimed = true;
  activeFillId = fillId;
  return true;
}

export function releaseFillClaim(): void {
  fillClaimed = false;
  fillRecording = false;
  activeFillId = undefined;
}

/** A claimed fill has already called beginFill and is still recording writes. */
export function fillAlreadyRecording(): boolean {
  return fillClaimed && fillRecording;
}

export function noteFillRecording(): void {
  if (fillClaimed) fillRecording = true;
}

/** True while this realm's lock is held. A panel click uses it to refuse a second fill before any await. */
export function fillClaimHeld(): boolean {
  return fillClaimed;
}

/**
 * True only through the synchronous start of the fill the lock holder just called.
 * Cleared before that fill's first await resumes, so a later click is not treated as the holder.
 */
let fillCaller = false;

export function fillInvokedByHolder(): boolean {
  return fillCaller;
}

function callHeldFill<T>(fn: () => T): T {
  fillCaller = true;
  try {
    return fn();
  } finally {
    fillCaller = false;
  }
}

declare global {
  interface Window {
    /** Set by the content script in the frame that owns a page (a same-origin child frame leaves it to its parent). */
    __vaniApply?: boolean;
  }
}

/**
 * Fill polls up to 600 ms per widget, so a whole form can take seconds; past this a frame is reported as not answering.
 * Workday prompts, which wait on the page much longer, are capped for the whole fill (fill.ts PROMPT_FILL_CAP_MS) so this holds.
 */
export const FRAME_REPLY_MS = 20_000;

export interface FanOut<T> {
  /** Frames with a live listener that were asked (answered + failed). */
  asked: number;
  answered: Array<{ frameId: number; reply: T }>;
  /** Asked but no usable answer: an error reply, a malformed one, or no answer in time. */
  failed: Array<{ frameId: number; error: string }>;
  /** Listed but with no listener any more (the frame navigated or was removed): not Vani frames, not counted. */
  gone: number[];
  /** Subset of `failed` whose `tabs.sendMessage` promise rejected (browser transport failure, not a reply timeout). */
  transportFailed: number[];
  /** Subset of `failed` that returned an explicit terminal `{ error }` or malformed reply (not `FILL_BUSY`, not still running). */
  replyFailed: number[];
  /** Subset of `failed` that returned `{ error: FILL_BUSY }` (still actively filling in that frame). */
  busy: number[];
  /** Subset of `failed` that hit the `bounded` reply timeout. */
  timedOut: number[];
}

/** Mid-flight port/channel disconnects (Chrome <102 and Chrome 102+): a listener existed, so never re-inject. */
const PORT_CLOSED = /message (?:port|channel) closed before a response was received|message channel closed/i;
/** Explicit missing-listener errors where no content script received the message; anything else fails closed. */
const NO_LISTENER = /Receiving end does not exist|has no content script/i;

/** Thrown only by `bounded` when a frame's reply budget elapses, separating timeouts from browser transport rejections. */
class FrameTimeoutError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "FrameTimeoutError";
  }
}

function errorText(x: unknown): string | null {
  return typeof x === "object" && x !== null && "error" in x && typeof x.error === "string" ? x.error : null;
}

/** Reject after `ms`, clearing the timer either way. */
async function bounded<T>(p: Promise<T>, ms: number, what: string): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    return await Promise.race([p, new Promise<never>((_, reject) => { timer = setTimeout(() => reject(new FrameTimeoutError(`${what}: no answer in ${Math.round(ms / 1000)} s`)), ms); })]);
  } finally {
    clearTimeout(timer);
  }
}

/** Ask each frame on its own and wait for all of them, each for at most `timeoutMs`. Never throws. */
export async function fanOut<T>(frameIds: number[], send: (frameId: number) => Promise<unknown>, accept: (r: unknown) => r is T, timeoutMs: number): Promise<FanOut<T>> {
  const out: FanOut<T> = { asked: 0, answered: [], failed: [], gone: [], transportFailed: [], replyFailed: [], busy: [], timedOut: [] };
  type Settled =
    | { kind: "answered"; frameId: number; reply: T }
    | { kind: "busy"; frameId: number; error: string }
    | { kind: "reply"; frameId: number; error: string }
    | { kind: "timeout"; frameId: number; error: string }
    | { kind: "transport"; frameId: number; error: string };
  const settled = await Promise.all([...new Set(frameIds)].map(async (frameId): Promise<Settled> => {
    try {
      const r = await bounded(send(frameId), timeoutMs, `frame ${frameId}`);
      if (accept(r)) return { kind: "answered", frameId, reply: r };
      const err = errorText(r);
      if (err === FILL_BUSY) return { kind: "busy", frameId, error: err };
      return { kind: "reply", frameId, error: err ?? "malformed reply" };
    } catch (e) {
      const error = e instanceof Error ? e.message : String(e);
      if (e instanceof FrameTimeoutError) return { kind: "timeout", frameId, error };
      return { kind: "transport", frameId, error };
    }
  }));
  for (const s of settled.sort((a, b) => a.frameId - b.frameId)) {
    if (s.kind === "answered") {
      out.answered.push({ frameId: s.frameId, reply: s.reply });
    } else if (s.kind === "timeout") {
      out.failed.push({ frameId: s.frameId, error: s.error });
      out.timedOut.push(s.frameId);
    } else if (s.kind === "busy") {
      out.failed.push({ frameId: s.frameId, error: s.error });
      out.busy.push(s.frameId);
    } else if (s.kind === "reply") {
      out.failed.push({ frameId: s.frameId, error: s.error });
      out.replyFailed.push(s.frameId);
    } else if (!PORT_CLOSED.test(s.error) && NO_LISTENER.test(s.error)) {
      out.gone.push(s.frameId);
    } else {
      out.failed.push({ frameId: s.frameId, error: s.error });
      out.transportFailed.push(s.frameId);
    }
  }
  out.asked = out.answered.length + out.failed.length;
  return out;
}

/** The frames of a tab that hold a content script listener as far as the extension may script them. */
async function probeFrames(tabId: number, timeoutMs: number): Promise<number[]> {
  const rs = await bounded(chrome.scripting.executeScript<boolean>({ target: { tabId, allFrames: true }, func: () => window.__vaniApply === true }), timeoutMs, "listing the page's frames");
  return rs.filter(r => r.result === true).map(r => r.frameId);
}

export const ACCEPT: { [K in ToContent["type"]]: (r: unknown) => boolean } = {
  scan: isScanReply,
  fill: isFillReply,
  stillFilling: r => typeof r === "object" && r !== null && "shown" in r,
  fillProbe: r => typeof r === "object" && r !== null && typeof (r as { active?: unknown }).active === "boolean",
  noFields: r => typeof r === "object" && r !== null && "shown" in r,
  submitPage: r => typeof r === "object" && r !== null
    && ("sent" in r || "code" in r || "error" in r)
    && ((r as { empty?: unknown }).empty === undefined || typeof (r as { empty?: unknown }).empty === "boolean")
    && ((r as { noAttempt?: unknown }).noAttempt === undefined || typeof (r as { noAttempt?: unknown }).noAttempt === "boolean"),
  checkConfirm: r => typeof r === "object" && r !== null
    && typeof (r as { confirmed?: unknown }).confirmed === "boolean"
    && ((r as { attemptId?: unknown }).attemptId === undefined || typeof (r as { attemptId?: unknown }).attemptId === "string"),
  capture: isCaptureReply,
  clearMarks: () => true,
  appliedShow: r => typeof r === "object" && r !== null && "shown" in r,
  scrapeJobs: r => typeof r === "object" && r !== null && "jobs" in r,
  crawlToVani: r => typeof r === "object" && r !== null && ("ok" in r || "started" in r || "running" in r || "stopped" in r || "error" in r),
  getRelevance: r => typeof r === "object" && r !== null,
  jumpToMissed: () => true,
  insertTailored: () => true,
  draftField: r => typeof r === "object" && r !== null && !Array.isArray(r) &&
    ((r as { ok?: unknown }).ok === true || typeof (r as { error?: unknown }).error === "string"),
  attachResume: isFillReply,
  resumeNoted: r => typeof r === "object" && r !== null && "shown" in r,
  flowEvaluate: r => typeof r === "object" && r !== null
    && typeof (r as { missedCount?: unknown }).missedCount === "number"
    && typeof (r as { fileMissing?: unknown }).fileMissing === "boolean"
    && typeof (r as { hasFinalSubmit?: unknown }).hasFinalSubmit === "boolean"
    && typeof (r as { advanceCount?: unknown }).advanceCount === "number"
    && typeof (r as { stepSignature?: unknown }).stepSignature === "string",
  flowAdvance: r => typeof r === "object" && r !== null && typeof (r as { clicked?: unknown }).clicked === "boolean",
  flowSync: r => typeof r === "object" && r !== null && "ok" in r,
  captureDiagnostic: r => typeof r === "object" && r !== null && ("html" in r || "error" in r),
};

export interface ToFramesOptions {
  /** The message for one frame, when frames are not all sent the same one (the fill's `reopen`). The type stays `msg.type`: replies are read by it. */
  forFrame?(frameId: number): ToContent;
  /** The frames of this tab whose content script registered (FrameRegistry.list, through the background from the popup). */
  registered(tabId: number, origin?: string): Promise<number[]>;
  timeoutMs?: number;
  /**
   * Pin the ask to the page that made the request: only registered frames whose recorded origin is this one are asked.
   * Nothing is probed or injected (a frame the registry has no origin for cannot be vouched for), and no such frame
   * is an error, never a fallback to the other frames of the tab.
   */
  origin?: string;
  /** The tab to ask. Absent, the active tab (the popup's and the shortcut's own); a content script's request names its own tab, never the active one. */
  tabId?: number;
  /**
   * Called with the frame ids about to be asked, and awaited, before any frame is sent a message.
   * A fill gate records those frames here (restart-visible before the work is handed out); a rejection asks no frame
   * and rejects the call. A reply timeout is not this callback and does not clear the gate.
   */
  beforeAsk?(frameIds: readonly number[]): void | Promise<void>;
  /**
   * Ask only this frame. A field action must not run in every frame that
   * happens to show the same question: that would start two paid drafts.
   */
  frameId?: number;
  /**
   * When false, never re-inject `content.js` and resend if a known live (probed) frame
   * disconnected mid-flight on the first ask. Use for non-idempotent operations (`submitPage`, `fill`, `capture`).
   */
  idempotent?: boolean;
  /**
   * Frames already asked by the caller: they are not asked again, and when no other frame has a listener the
   * result is empty (asked 0) rather than an injection, since the caller's frames were live.
   */
  exclude?: readonly number[];
}

/** The one frame a field action may message. Throws when the id is not a frame id. */
export function pinnedFrame(frameId: number): number {
  if (!Number.isInteger(frameId) || frameId < 0) throw new Error("bad frame");
  return frameId;
}

/**
 * Send a message to every frame of a tab that runs Vani (the active tab unless `tabId` names one) and
 * collect each frame's answer. Where no frame has a live listener, the content script is injected into
 * every frame the extension may script (activeTab grants the popup's page, for this click) and the frames
 * are asked again.
 */
export async function toFrames<T>(msg: ToContent, opts: ToFramesOptions): Promise<FanOut<T>> {
  const timeoutMs = opts.timeoutMs ?? FRAME_REPLY_MS;
  let tabId = opts.tabId;
  if (tabId === undefined) {
    const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
    if (tab?.id === undefined) throw new Error("no active tab");
    tabId = tab.id;
  }
  const target = tabId;
  const accept = ACCEPT[msg.type] as (r: unknown) => r is T;
  const to = (frameId: number): ToContent => opts.forFrame?.(frameId) ?? msg;
  const excluded = new Set(opts.exclude ?? []);
  const askIds = async (ids: readonly number[]): Promise<number[]> => {
    const uniq = [...new Set(ids)].filter(f => !excluded.has(f));
    await opts.beforeAsk?.(uniq);
    return uniq;
  };
  if (opts.frameId !== undefined) {
    const only = pinnedFrame(opts.frameId);
    return fanOut(await askIds([only]), frameId => chrome.tabs.sendMessage(target, to(frameId), { frameId }), accept, timeoutMs);
  }
  if (opts.origin !== undefined) {
    const ids = await bounded(opts.registered(target, opts.origin), timeoutMs, "the background's frame list");
    const pinned = await fanOut(await askIds(ids), frameId => chrome.tabs.sendMessage(target, to(frameId), { frameId }), accept, timeoutMs);
    if (pinned.asked === 0) throw new Error("the page that offered this is no longer open in the tab");
    return pinned;
  }
  const ask = async (): Promise<{ result: FanOut<T>; probedCount: number }> => {
    const [probed, registered] = await Promise.all([
      probeFrames(target, timeoutMs).catch((): number[] => []),
      bounded(opts.registered(target), timeoutMs, "the background's frame list").catch((): number[] => []),
    ]);
    const result = await fanOut(await askIds([...probed, ...registered]), frameId => chrome.tabs.sendMessage(target, to(frameId), { frameId }), accept, timeoutMs);
    return { result, probedCount: probed.length };
  };
  const first = await ask();
  if (first.result.asked > 0 || excluded.size > 0) return first.result;
  // A non-idempotent request that a live frame may have taken is never resent; with no frame answering, that is a failure,
  // not an empty success (a Save would otherwise report "Saved 0 answers").
  if (opts.idempotent === false && first.probedCount > 0) throw new Error("the page's frame went away before answering; not resent");
  await bounded(chrome.scripting.executeScript({ target: { tabId: target, allFrames: true }, files: ["content.js"] }), timeoutMs, "starting Vani on the page");
  const second = await ask();
  if (second.result.asked === 0) throw new Error("Vani could not start on this page");
  return second.result;
}

// --- the background's per-tab frame list ---------------------------------------------

export const MAX_FRAMES_PER_TAB = 32;
export const MAX_TABS = 64;

/** `origins` maps a frame id to the origin its content script reported; a frame with no entry has no known origin.
 *  `urls` maps a frame id to the page URL the browser put on that frame's sender, never a URL a message claimed.
 *  `hasForm` records frames known to hold form state (from fill/scan replies) so submit can target them directly.
 *  `gens` gives each frame's registration a number no earlier registration of any frame had, so evidence gathered
 *  from one document is not written onto the next document that reuses its frame id. */
interface TabFrames {
  frames: number[]; at: number; origins?: Record<string, string>; urls?: Record<string, string>; hasForm?: Record<string, boolean>;
  gens?: Record<string, number>;
}

/** A frame page the browser reported. Anything else (a script URL, an over-long string) is not kept. */
function keptPage(raw: string | undefined): string | undefined {
  if (typeof raw !== "string" || raw.length === 0 || raw.length > 2048) return undefined;
  if (raw.startsWith("https://") || raw.startsWith("http://")) return raw;
  return undefined;
}

/** Where the list is kept: chrome.storage.session survives the worker being stopped; without it, memory only. */
export interface FrameStore {
  load(): Promise<Record<string, TabFrames>>;
  save(v: Record<string, TabFrames>): Promise<void>;
}

export interface FrameEntry {
  frameId: number;
  origin?: string;
  url?: string;
}

export interface FrameRegistry {
  /** A content script started in this frame (at `origin`, when known). `pageURL` is the browser's frame URL. The newest MAX_FRAMES_PER_TAB frames of a tab are kept. */
  add(tabId: number, frameId: number, origin?: string, pageURL?: string): Promise<void>;
  /**
   * Record or clear per-frame form presence flags for already-registered frames of a tab. With `expect` (from
   * `generations`, read before the frames were asked), a frame whose registration changed since is left alone:
   * its evidence came from the document that was replaced.
   */
  setHasForm(tabId: number, updates: Readonly<Record<number, boolean>>, expect?: Readonly<Record<number, number>>): Promise<void>;
  /** Each registered frame's registration number, to pass to `setHasForm` as `expect`. */
  generations(tabId: number): Promise<Record<number, number>>;
  /** Registered frame IDs currently marked as holding form state, in frame order. */
  formFrames(tabId: number): Promise<number[]>;
  /** The tab's frames; with `origin`, only those registered at exactly that origin. */
  list(tabId: number, origin?: string): Promise<number[]>;
  /** Registered frames with their recorded origin and page URL, in frame order. */
  entries(tabId: number): Promise<FrameEntry[]>;
  /** Page URLs recorded for this tab's frames, in frame order. Empty when none were recorded. */
  pages(tabId: number): Promise<string[]>;
  forget(tabId: number): Promise<void>;
}

const isFrameId = (x: unknown): x is number => typeof x === "number" && Number.isInteger(x) && x >= 0;

export function createFrameRegistry(d: { store?: FrameStore; now?: () => number } = {}): FrameRegistry {
  const now = d.now ?? Date.now;
  // Every read-modify-write runs alone: frames of one page register at once and must not lose one another.
  const table = createSessionMapStore<TabFrames>({
    store: d.store,
    maxEntries: MAX_TABS,
    sanitize: raw => {
      const e = raw as Partial<TabFrames> | null;
      if (!e || !Array.isArray(e.frames) || typeof e.at !== "number") return null;
      const frames = e.frames.filter(isFrameId);
      const origins: Record<string, string> = {};
      if (typeof e.origins === "object" && e.origins !== null) {
        for (const [f, o] of Object.entries(e.origins)) {
          if (typeof o === "string" && frames.includes(Number(f))) origins[f] = o;
        }
      }
      const urls: Record<string, string> = {};
      if (typeof e.urls === "object" && e.urls !== null) {
        for (const [f, u] of Object.entries(e.urls)) {
          const page = typeof u === "string" ? keptPage(u) : undefined;
          if (page && frames.includes(Number(f))) urls[f] = page;
        }
      }
      const hasForm: Record<string, boolean> = {};
      if (typeof e.hasForm === "object" && e.hasForm !== null) {
        for (const [f, v] of Object.entries(e.hasForm)) {
          if (typeof v === "boolean" && frames.includes(Number(f))) hasForm[f] = v;
        }
      }
      const gens: Record<string, number> = {};
      if (typeof e.gens === "object" && e.gens !== null) {
        for (const [f, v] of Object.entries(e.gens)) {
          if (typeof v === "number" && Number.isFinite(v) && frames.includes(Number(f))) gens[f] = v;
        }
      }
      return { frames, at: e.at, origins, urls, hasForm, gens };
    },
    sortKey: e => e.at,
  });

  const slot = (tabId: number): string | null => (Number.isInteger(tabId) && tabId >= 0 ? String(tabId) : null);
  // Registration numbers rise for the life of the worker and start from the clock, so one issued after a restart
  // (or after the tab's entry was forgotten) is never one an in-flight request captured before.
  // A tab's stored numbers raise the floor too, so a restarted worker on a clock that has not moved still issues a new one.
  let lastGen = 0;
  const nextGen = (floor: number): number => (lastGen = Math.max(now(), lastGen + 1, floor + 1));

  return {
    add: (tabId, frameId, origin, pageURL) => table.withLock(async ({ read, write }) => {
      const k = slot(tabId);
      if (k === null || !isFrameId(frameId)) return;
      const m = await read();
      // No reset when frame 0 registers: the popup injecting into a loaded top frame is not a new
      // document, and its iframes are still there. Frames that did go are dropped when asked (gone).
      const old = (m[k]?.frames ?? []).filter(f => f !== frameId);
      const frames = [...old, frameId].slice(-MAX_FRAMES_PER_TAB);
      // A frame id is reused by the next document in that frame: its origin, page, and form flag are replaced or dropped.
      const origins: Record<string, string> = {};
      const urls: Record<string, string> = {};
      const hasForm: Record<string, boolean> = {};
      const gens: Record<string, number> = {};
      const floor = Math.max(0, ...Object.values(m[k]?.gens ?? {}));
      for (const f of frames) {
        const g = f === frameId ? nextGen(floor) : m[k]?.gens?.[String(f)];
        if (typeof g === "number") gens[String(f)] = g;
        const o = f === frameId ? origin : m[k]?.origins?.[String(f)];
        if (typeof o === "string" && o !== "") origins[String(f)] = o;
        const u = f === frameId ? keptPage(pageURL) : m[k]?.urls?.[String(f)];
        if (typeof u === "string") urls[String(f)] = u;
        if (f !== frameId) {
          const hf = m[k]?.hasForm?.[String(f)];
          if (typeof hf === "boolean") hasForm[String(f)] = hf;
        }
      }
      m[k] = { frames, at: now(), origins, urls, hasForm, gens };
      await write(m);
    }),
    setHasForm: (tabId, updates, expect) => table.withLock(async ({ read, write }) => {
      const k = slot(tabId);
      if (k === null) return;
      const pairs = Object.entries(updates);
      if (pairs.length === 0) return;
      const m = await read();
      const cur = m[k];
      if (!cur) return;
      const hasForm: Record<string, boolean> = { ...(cur.hasForm ?? {}) };
      let changed = false;
      for (const [f, v] of pairs) {
        const fid = Number(f);
        if (!isFrameId(fid) || !cur.frames.includes(fid) || typeof v !== "boolean") continue;
        const fk = String(fid);
        if (expect !== undefined && expect[fid] !== cur.gens?.[fk]) continue;
        if (v) {
          if (hasForm[fk] !== true) { hasForm[fk] = true; changed = true; }
        } else if (fk in hasForm) {
          delete hasForm[fk];
          changed = true;
        }
      }
      if (!changed) return;
      m[k] = { ...cur, at: now(), hasForm };
      await write(m);
    }),
    generations: async tabId => {
      const k = slot(tabId);
      if (k === null) return {};
      const e = await table.get(k);
      const out: Record<number, number> = {};
      for (const f of e?.frames ?? []) {
        const g = e?.gens?.[String(f)];
        if (typeof g === "number") out[f] = g;
      }
      return out;
    },
    formFrames: async tabId => {
      const k = slot(tabId);
      if (k === null) return [];
      const e = await table.get(k);
      if (!e) return [];
      return e.frames.filter(f => e.hasForm?.[String(f)] === true);
    },
    list: async (tabId, origin) => {
      const k = slot(tabId);
      if (k === null) return [];
      const e = await table.get(k);
      if (!e) return [];
      return origin === undefined ? [...e.frames] : e.frames.filter(f => e.origins?.[String(f)] === origin);
    },
    entries: async tabId => {
      const k = slot(tabId);
      if (k === null) return [];
      const e = await table.get(k);
      if (!e) return [];
      return e.frames.map(frameId => {
        const origin = e.origins?.[String(frameId)];
        const url = e.urls?.[String(frameId)];
        return {
          frameId,
          ...(typeof origin === "string" ? { origin } : {}),
          ...(typeof url === "string" ? { url } : {}),
        };
      });
    },
    pages: async tabId => {
      const k = slot(tabId);
      if (k === null) return [];
      const e = await table.get(k);
      if (!e) return [];
      const out: string[] = [];
      for (const f of e.frames) {
        const u = e.urls?.[String(f)];
        if (typeof u === "string") out.push(u);
      }
      return out;
    },
    forget: tabId => table.withLock(async ({ read, write }) => {
      const k = slot(tabId);
      if (k === null) return;
      const m = await read();
      if (!(k in m)) return;
      delete m[k];
      await write(m);
    }),
  };
}

export function mergeFill(r: FanOut<FillReply>): FillOutcome[] {
  return r.answered.flatMap(a => a.reply.outcomes);
}

export function sumCaptures(r: FanOut<CaptureReply>): Required<Omit<CaptureReply, "refused" | "stored">> & { refused?: string } {
  const s: Required<Omit<CaptureReply, "refused" | "stored">> & { refused?: string } = { added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, skippedFull: 0, unchanged: 0 };
  for (const { reply: c } of r.answered) {
    if (c.refused !== undefined && s.refused === undefined) s.refused = c.refused;
    s.added += c.added; s.updated += c.updated; s.skippedSecret += c.skippedSecret;
    s.skippedSelfId += c.skippedSelfId; s.skippedEmpty += c.skippedEmpty; s.skippedFull += c.skippedFull ?? 0; s.unchanged += c.unchanged ?? 0;
  }
  return s;
}

/** Bounded timeout for read-only tab-wide readiness audits so responsive tabs never stall. */
export const AUDIT_TAB_TIMEOUT_MS = 3_000;

export interface TabAuditResult {
  ready: boolean;
  audit: FormAuditReport;
  portal?: PortalInfo;
  failed: FanOut<ScanReply>["failed"];
  blockedFrames: number[];
  reason?: string;
}

/**
 * Aggregate per-frame ScanReply audit reports and portal metadata into a single tab-wide readiness verdict.
 * Fails closed whenever any frame reports missed fields, visible error banners, `isReadyToSubmit === false`,
 * or appears in `r.failed`. Prefers frames that provide `portal.stepInfo`.
 */
export function aggregateTabAudit(r: FanOut<ScanReply>): TabAuditResult {
  let totalFields = 0;
  let missedCount = 0;
  let fileMissing = false;
  let allAnsweredReady = true;
  const missed: Array<FormAuditReport["missed"][number] & { frameId?: number }> = [];
  const errorBanners: string[] = [];
  const seenBanners = new Set<string>();
  const blockedFrames = new Set<number>();

  for (const f of r.failed) {
    blockedFrames.add(f.frameId);
  }

  for (const a of r.answered) {
    const audit = a.reply.audit;
    if (!audit) continue;
    totalFields += audit.totalFields;
    missedCount += audit.missedCount;
    fileMissing = fileMissing || audit.fileMissing;
    const frameBanners = Array.isArray(audit.errorBanners) ? audit.errorBanners : [];
    for (const b of frameBanners) {
      if (typeof b !== "string") continue;
      const trimmed = b.trim();
      if (!trimmed) continue;
      const key = trimmed.toLowerCase();
      if (seenBanners.has(key)) continue;
      seenBanners.add(key);
      errorBanners.push(trimmed);
    }
    const frameBlocked = audit.missedCount > 0 || frameBanners.length > 0 || audit.isReadyToSubmit === false;
    if (frameBlocked) {
      allAnsweredReady = false;
      blockedFrames.add(a.frameId);
    }
    for (const m of audit.missed) {
      missed.push({ ...m, frameId: a.frameId });
    }
  }

  // Prefer frames that provide stepInfo, then explicit ATS/job board over general, then top frame.
  const portalReply =
    r.answered.find(a => a.reply.portal?.stepInfo)?.reply ??
    r.answered.find(a => a.reply.portal && a.reply.portal.id !== "general")?.reply ??
    r.answered.find(a => a.frameId === 0)?.reply ??
    r.answered[0]?.reply;

  const failedFrames = r.failed.length;
  const ready = r.answered.length > 0 && failedFrames === 0 && missedCount === 0 && errorBanners.length === 0 && allAnsweredReady;

  let reason: string | undefined;
  if (!ready) {
    if (failedFrames > 0) {
      reason = `${failedFrames} frame${failedFrames === 1 ? "" : "s"} did not answer the readiness check; cannot verify the page is ready.`;
    } else if (missedCount > 0) {
      reason = `${missedCount} required field${missedCount === 1 ? " is" : "s are"} still missed.`;
    } else if (errorBanners.length > 0) {
      reason = `${errorBanners.length} validation error banner${errorBanners.length === 1 ? " is" : "s are"} visible on the page.`;
    } else if (r.answered.length === 0) {
      reason = "No frame answered the readiness check.";
    } else {
      reason = "One or more frames reported that the form is not ready.";
    }
  }

  const audit: FormAuditReport = {
    totalFields,
    missedCount,
    missed,
    fileMissing,
    ...(errorBanners.length > 0 ? { errorBanners } : {}),
    ...(failedFrames > 0 ? { failedFrames } : {}),
    isReadyToSubmit: ready,
  };

  return {
    ready,
    audit,
    ...(portalReply?.portal ? { portal: portalReply.portal } : {}),
    failed: r.failed,
    blockedFrames: [...blockedFrames].sort((a, b) => a - b),
    ...(reason ? { reason } : {}),
  };
}

/**
 * Read-only, bounded tab-wide readiness audit across every active frame in `tabId`.
 * Never triggers clicks or mutates page state; fails closed on any missed field, visible error banner, or frame RPC failure.
 */
export async function auditTab(
  tabId: number,
  opts: { registered: (tabId: number) => Promise<number[]>; timeoutMs?: number },
): Promise<TabAuditResult> {
  const timeoutMs = opts.timeoutMs ?? AUDIT_TAB_TIMEOUT_MS;
  const r = await toFrames<ScanReply>({ type: "scan" }, { registered: opts.registered, tabId, timeoutMs });
  return aggregateTabAudit(r);
}

/** A sentence for the status line when any frame gave no usable answer; empty when all did. */
export function notAnswered(r: FanOut<unknown>): string {
  if (r.failed.length === 0) return "";
  return ` ${r.failed.length} of ${r.asked} frames did not answer (${r.failed[0]!.error}${r.failed.length > 1 ? ", …" : ""}); their fields are not counted.`;
}

export interface CheckConfirmMeta {
  attemptId?: string;
  expectedOrigin?: string;
}

export interface CheckConfirmReply {
  confirmed: boolean;
  attemptId?: string;
}

export interface ContentHandlers {
  scan(): Promise<ScanReply>;
  fill(overwrite?: boolean, typeahead?: boolean, reopen?: boolean): Promise<FillReply>;
  /** Say in this frame's panel that the tab-wide fill found no form field anywhere, and report it once. Only the top frame is asked. */
  noFields?(): void;
  submitPage?(): Promise<unknown> | unknown;
  checkConfirm?(meta?: CheckConfirmMeta): Promise<CheckConfirmReply> | CheckConfirmReply;
  capture(): Promise<CaptureReply>;
  clearMarks?(): void | Promise<void>;
  /** Show a pending Applied question; only the top frame has one (null in a sub-frame). */
  appliedShow: (() => Promise<void>) | null;
  scrapeJobs?(): Promise<unknown> | unknown;
  crawlToVani?(saveSearch: boolean, mode: "page" | "all" | "stop" | "status", urls?: string[]): Promise<unknown> | unknown;
  getRelevance?(): Promise<unknown> | unknown;
  jumpToMissed?(index: number): void | Promise<void>;
  insertTailored?(label: string, text: string, ordinal?: number, overwrite?: boolean): { ok: boolean; error?: string; reason?: string } | Promise<{ ok: boolean; error?: string; reason?: string }>;
  /** Start a draft for one question. Returns immediately; the editor stays on the page. */
  draftField?(label: string, ordinal?: number): { ok: boolean; error?: string } | Promise<{ ok: boolean; error?: string }>;
  attachResume?(name: string, pdf: string, pickedAt: string): Promise<unknown> | unknown;
  /** The Mac app opened this file in Preview. The name is already checked. */
  resumeNoted?(name: string): void;
  /** The fill that held the lock has returned or thrown. Not called when a second fill is rejected. */
  fillSettled?(fillId?: string): void;
  /** Periodic liveness heartbeat while this frame's fill holds `fillClaimed`. */
  fillHeartbeat?(fillId?: string): void;
  /** Optional heartbeat interval override in ms (defaults to FILL_HEARTBEAT_MS; for tests). */
  fillHeartbeatMs?: number;
  /** A fill message was refused because a fill is already writing in this realm (the page reports it as a busy fill). */
  fillBusy?(): void;
  /** A press was refused elsewhere while a fill runs: true when this frame is filling and said so. */
  stillFilling?(): boolean;
  /** Evaluate this frame for a multi-step flow step. */
  flowEvaluate?(flowId: string): Promise<unknown> | unknown;
  /** Click the verified non-submit advance control and begin watching for SPA transition. */
  flowAdvance?(msg: Extract<ToContent, { type: "flowAdvance" }>): Promise<unknown> | unknown;
  /** Sync multi-step flow status/halt notice to this frame's dock. */
  flowSync?(msg: Extract<ToContent, { type: "flowSync" }>): void;
  /** Opt-in diagnostic capture of pre-stripped DOM, field inventory, and last attempt trace. */
  captureDiagnostic?(): unknown | Promise<unknown>;
}

type Listener = (msg: unknown, sender: chrome.runtime.MessageSender, sendResponse: (response?: unknown) => void) => boolean;

/**
 * The content script's runtime.onMessage listener. It returns true (an answer
 * will follow) only when it will call sendResponse exactly once, with the
 * result, however empty, or with `{ error }`.
 */
export function contentListener(h: ContentHandlers): Listener {
  return (raw, _sender, sendResponse) => {
    const c = checkToContent(raw);
    if ("error" in c) {
      sendResponse({ error: c.error });
      return false;
    }
    const msg = c.msg;
    if (msg.type === "appliedShow") {
      const show = h.appliedShow;
      // Only the top frame is asked; answering "shown" is what lets the frame stay quiet.
      if (!show) { sendResponse({ shown: false }); return false; }
      void Promise.resolve().then(show).then(() => sendResponse({ shown: true }), () => sendResponse({ shown: false }));
      return true;
    }
    if (msg.type === "noFields") {
      let shown = false;
      try { if (h.noFields) { h.noFields(); shown = true; } } catch { /* a notice is never worth an error reply */ }
      sendResponse({ shown });
      return false;
    }
    if (msg.type === "stillFilling") {
      let shown = false;
      try { shown = h.stillFilling?.() === true; } catch { /* a notice is never worth an error reply */ }
      sendResponse({ shown });
      return false;
    }
    if (msg.type === "fillProbe") {
      const active = fillClaimHeld() && (msg.fillId === undefined || activeFillId === msg.fillId);
      sendResponse({ active });
      return false;
    }
    if (msg.type === "clearMarks") {
      const clear = h.clearMarks;
      void Promise.resolve().then(() => clear?.()).then(() => sendResponse({ ok: true }), (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "scrapeJobs") {
      void Promise.resolve().then(() => h.scrapeJobs?.()).then(sendResponse, (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "crawlToVani") {
      void Promise.resolve()
        .then(() => h.crawlToVani ? h.crawlToVani(msg.saveSearch, msg.mode, msg.urls) : { ok: false, error: "This frame cannot crawl." })
        .then(sendResponse, (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "getRelevance") {
      void Promise.resolve().then(() => h.getRelevance?.()).then(sendResponse, (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "jumpToMissed") {
      void Promise.resolve().then(() => h.jumpToMissed?.(msg.index)).then(() => sendResponse({ ok: true }), (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "insertTailored") {
      void Promise.resolve()
        .then(() => h.insertTailored ? h.insertTailored(msg.label, msg.text, msg.ordinal, msg.overwrite) : { ok: false, error: "This frame cannot insert." })
        .then(result => sendResponse(result && typeof result === "object" ? result : { ok: false, error: "This frame cannot insert." }),
          (e: unknown) => sendResponse({ ok: false, error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "draftField") {
      void Promise.resolve()
        .then(() => h.draftField ? h.draftField(msg.label, msg.ordinal) : { ok: false, error: "This frame cannot draft." })
        .then(sendResponse, (e: unknown) => sendResponse({ ok: false, error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "attachResume") {
      // The file is checked again here: whoever sent this, a page never gets a name or bytes the checks refuse.
      const file = checkResumeFile(msg.name, msg.pdf);
      if ("error" in file) { sendResponse({ error: file.error }); return false; }
      void Promise.resolve().then(() => h.attachResume?.(msg.name, msg.pdf, msg.pickedAt)).then(sendResponse, (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "resumeNoted") {
      // A disguised name is not shown. A frame with no note handler does not claim it showed one.
      const name = checkResumeName(msg.name);
      if (!name || !h.resumeNoted) { sendResponse({ shown: false }); return false; }
      h.resumeNoted(name);
      sendResponse({ shown: true });
      return false;
    }
    if (msg.type === "flowEvaluate") {
      void Promise.resolve()
        .then(() => h.flowEvaluate ? h.flowEvaluate(msg.flowId) : { error: "This frame cannot evaluate multi-step flow." })
        .then(sendResponse, (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "flowAdvance") {
      void Promise.resolve()
        .then(() => h.flowAdvance ? h.flowAdvance(msg) : { clicked: false, reason: "no_advance_button" })
        .then(sendResponse, (e: unknown) => sendResponse({ clicked: false, error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "flowSync") {
      try { h.flowSync?.(msg); } catch { /* sync error never fails delivery */ }
      sendResponse({ ok: true });
      return false;
    }
    if (msg.type === "captureDiagnostic") {
      if (!h.captureDiagnostic) { sendResponse({ error: "This frame cannot capture diagnostics." }); return false; }
      void Promise.resolve().then(() => h.captureDiagnostic?.()).then(sendResponse, (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "submitPage") {
      void Promise.resolve().then(() => h.submitPage?.() ?? { error: "This frame cannot submit.", code: "off" })
        .then(sendResponse, (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e), code: "off" }));
      return true;
    }
    if (msg.type === "checkConfirm") {
      const fallback: CheckConfirmReply = { confirmed: false, ...(msg.attemptId ? { attemptId: msg.attemptId } : {}) };
      void Promise.resolve().then(() => h.checkConfirm?.(msg) ?? fallback)
        .then(sendResponse, () => sendResponse(fallback));
      return true;
    }
    if (msg.type === "fill") {
      // Synchronous: a second message in this realm is rejected before h.fill, including before its first await.
      // Released when that fill returns or throws, not when the sender's frame budget expires.
      if (!tryClaimFill(msg.fillId)) {
        try { h.fillBusy?.(); } catch { /* the refusal is still delivered */ }
        sendResponse({ error: FILL_BUSY });
        return false;
      }
      const fillId = msg.fillId;
      const hbMs = h.fillHeartbeatMs ?? FILL_HEARTBEAT_MS;
      const hb = h.fillHeartbeat && hbMs > 0
        ? setInterval(() => {
          if (!fillClaimHeld()) return;
          try { h.fillHeartbeat?.(fillId); } catch { /* a heartbeat error never aborts the fill */ }
        }, hbMs)
        : undefined;
      const finish = (send: () => void): void => {
        if (hb !== undefined) clearInterval(hb);
        releaseFillClaim();
        try { h.fillSettled?.(fillId); } catch { /* the fill result is still delivered */ }
        send();
      };
      void Promise.resolve()
        .then(() => callHeldFill(() => h.fill(msg.overwrite, msg.typeahead, msg.reopen)))
        .then(
          res => finish(() => sendResponse(res)),
          (e: unknown) => finish(() => sendResponse({ error: e instanceof Error ? e.message : String(e) })),
        );
      return true;
    }
    const run = (): Promise<unknown> => msg.type === "scan" ? h.scan() : h.capture();
    void Promise.resolve().then(run).then(sendResponse, (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
    return true;
  };
}
