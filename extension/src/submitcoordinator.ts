// Persisted per-tab submit state machine backed by chrome.storage.session.
import { postingKey } from "./applied";
import type { CheckConfirmReply, FanOut } from "./frames";
import { createLock } from "./guards";
import {
  CONFIRM_WAIT_MS,
  type ConfirmationBaseline,
  MAX_JOB_URL,
  MAX_SUBMIT_RECORDS,
  POST_REDIRECT_CONFIRM_WAIT_MS,
  SUBMIT_LOADING_CAP_MS,
  SUBMIT_PENDING_TTL_MS,
  SUBMIT_REDIRECT_WAIT_MS,
  type ToContent,
  parseHttpUrl,
  sanitizeBaseline,
} from "./messages";
import { type SessionMapBacking, createSessionMapStore } from "./sessionstore";

export type SubmitBeginReply =
  | { ok: true; attemptId: string }
  | { ok: false; code: "pending" | "unconfirmed"; detail: string; expires: number }
  | { ok: false; code: "bad_request"; detail: string };

export type SubmitPhase =
  | "arming"
  | "clicking"
  | "awaiting_navigation"
  | "checking_confirm"
  | "unconfirmed";

export interface SubmitStateRecord {
  phase: SubmitPhase;
  attemptId: string;
  startedAt: number;
  phaseDeadline: number;
  expiresAt: number;
  url: string;
  tabURL?: string;
  frameId?: number;
  origin?: string;
  appKey?: string;
  startHref?: string;
  baseline?: ConfirmationBaseline;
}

export interface SubmitOutcome {
  sent: boolean;
  code?: string;
  detail?: string;
  error?: string;
}

export interface SubmitStatusReply {
  phase: SubmitPhase | "idle";
  attemptId?: string;
  detail?: string;
  expiresAt?: number;
}

export interface SubmitBeginInput {
  url: string;
  tabURL?: string;
  frameId?: number;
  origin?: string;
  appKey?: string;
  startHref?: string;
  baseline?: ConfirmationBaseline;
}

export interface SubmitConfirmInput {
  url?: string;
  tabURL?: string;
  attemptId?: string;
  frameId?: number;
}

export interface SubmitUnconfirmedInput {
  url?: string;
  tabURL?: string;
  attemptId?: string;
  frameId?: number;
}

export interface SubmitClearInput {
  abort?: boolean;
  onlyUnconfirmed?: boolean;
  attemptId?: string;
  frameId?: number;
}

export interface FrameReadyInput {
  frameId: number;
  origin?: string;
  url?: string;
}

export interface TabUpdateInput {
  status?: string;
  url?: string;
}

export interface FrameEntryLike {
  frameId: number;
  origin?: string;
  url?: string;
}

export interface TabLike {
  id?: number;
  url?: string;
  status?: string;
}

export interface SubmitCoordinatorDeps {
  now?(): number;
  store?: SessionMapBacking<SubmitStateRecord>;
  navWaitMs?: number;
  loadingCapMs?: number;
  ttlMs?: number;
  dispatchSubmit(tabId: number, timeoutMs: number): Promise<FanOut<{ sent?: boolean; code?: string; detail?: string; error?: string }>>;
  queryCheckConfirm(
    tabId: number,
    msg: ToContent,
    opts: { frames: number[]; frameId?: number; origin?: string; timeoutMs: number },
  ): Promise<FanOut<CheckConfirmReply>>;
  listFrames(tabId: number, origin?: string): Promise<number[]>;
  listFrameEntries(tabId: number): Promise<FrameEntryLike[]>;
  getTab(tabId: number): Promise<TabLike | undefined>;
  notifyAppliedAfterConfirm(tabId: number, urls: Array<string | undefined>): Promise<unknown>;
}

export interface SubmitCoordinator {
  submitPage(tabId: number): Promise<SubmitOutcome>;
  submitStatus(tabId: number, opts?: { wait?: boolean; attemptId?: string }): Promise<SubmitStatusReply | SubmitOutcome>;
  submitBegin(tabId: number | undefined, input: SubmitBeginInput): Promise<SubmitBeginReply>;
  submitConfirm(tabId: number | undefined, input: SubmitConfirmInput): Promise<{ ok: boolean }>;
  submitUnconfirmed(tabId: number | undefined, input: SubmitUnconfirmedInput): Promise<{ ok: boolean }>;
  submitClear(tabId: number | undefined, input?: SubmitClearInput): Promise<{ ok: boolean }>;
  onTabUpdated(tabId: number, info: TabUpdateInput): Promise<void>;
  onFrameReady(tabId: number, input: FrameReadyInput): Promise<void>;
  onTabRemoved(tabId: number): Promise<void>;
  get(tabId: number | undefined): Promise<SubmitStateRecord | null>;
  clear(tabId: number | undefined, input?: SubmitClearInput): Promise<boolean>;
  /** Clears only in-memory runtime maps (timers, loading set, waiters) to simulate an MV3 worker restart. */
  resetInMemoryState(): void;
}

const VALID_PHASES = new Set<string>(["arming", "clicking", "awaiting_navigation", "checking_confirm", "unconfirmed"]);
const ATTEMPT_ID_RE = /^[A-Za-z0-9_-]{1,64}$/;
const UNCONFIRMED_MSG = "No confirmation is visible, so this page is not marked sent and will not be submitted again.";
const PENDING_MSG = "A submit is already in progress on this tab, so it will not be clicked again.";
const PRIOR_UNCONFIRMED_MSG = "The last submit was not confirmed, so it will not be clicked again.";
const TAB_CLOSED_OUTCOME: SubmitOutcome = { sent: false, error: "Tab closed before submit confirmation." };
const unconfOutcome = (detail = UNCONFIRMED_MSG): SubmitOutcome => ({ sent: false, code: "unconfirmed", detail });
const isFiniteNum = (x: unknown): x is number => typeof x === "number" && Number.isFinite(x);
const MAX_RECENT = 32;
const RECENT_TTL_MS = 15_000;

let seq = 0;
const genId = (t: number): string =>
  typeof crypto !== "undefined" && typeof crypto.randomUUID === "function"
    ? crypto.randomUUID()
    : `a${t.toString(36)}-${(++seq >>> 0).toString(36)}-${Math.random().toString(36).slice(2, 10)}`;

const validUrl = (raw: unknown): string | undefined => (parseHttpUrl(raw) ? (raw as string) : undefined);
const validOrigin = (raw: unknown): string | undefined => {
  const u = parseHttpUrl(raw, 256);
  return u && u.origin === raw ? raw : undefined;
};
const validFid = (fid: unknown): number | undefined =>
  typeof fid === "number" && Number.isInteger(fid) && fid >= 0 ? fid : undefined;
const appKeyOf = (url?: string, tabURL?: string, explicit?: string): string | undefined =>
  typeof explicit === "string" && explicit.length > 0 && explicit.length <= MAX_JOB_URL
    ? explicit
    : (url && postingKey(url)) || (tabURL && postingKey(tabURL)) || undefined;
const isActive = (p: SubmitPhase): boolean => p !== "unconfirmed";

/** Strict schema sanitizer for persisted chrome.storage.session records; strips unknown fields and rejects invalid/expired entries. */
export function sanitizeSubmitStateRecord(raw: unknown, nowMs: number, maxTtlMs = SUBMIT_PENDING_TTL_MS): SubmitStateRecord | null {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) return null;
  const e = raw as Record<string, unknown>;
  if (typeof e.phase !== "string" || !VALID_PHASES.has(e.phase)) return null;
  if (typeof e.attemptId !== "string" || !ATTEMPT_ID_RE.test(e.attemptId)) return null;
  if (!isFiniteNum(e.startedAt) || !isFiniteNum(e.phaseDeadline) || !isFiniteNum(e.expiresAt) || e.expiresAt <= nowMs) return null;
  if (e.startedAt > e.expiresAt || e.expiresAt - nowMs > maxTtlMs + 5_000) return null;
  if (typeof e.url !== "string" || (e.url.length > 0 && !validUrl(e.url))) return null;

  const out: SubmitStateRecord = {
    phase: e.phase as SubmitPhase,
    attemptId: e.attemptId,
    startedAt: e.startedAt,
    phaseDeadline: e.phaseDeadline,
    expiresAt: e.expiresAt,
    url: e.url,
  };
  if (e.tabURL !== undefined) { const v = validUrl(e.tabURL); if (!v) return null; out.tabURL = v; }
  if (e.frameId !== undefined) { const v = validFid(e.frameId); if (v === undefined) return null; out.frameId = v; }
  if (e.origin !== undefined) { const v = validOrigin(e.origin); if (!v) return null; out.origin = v; }
  if (e.appKey !== undefined) {
    if (typeof e.appKey !== "string" || e.appKey.length === 0 || e.appKey.length > MAX_JOB_URL) return null;
    out.appKey = e.appKey;
  }
  if (e.startHref !== undefined) { const v = validUrl(e.startHref); if (!v) return null; out.startHref = v; }
  if (e.baseline !== undefined) { const v = sanitizeBaseline(e.baseline); if (!v) return null; out.baseline = v; }
  return out;
}

interface TabRuntime {
  attemptId: string;
  promise: Promise<SubmitOutcome>;
  resolve: (o: SubmitOutcome) => void;
  settled: boolean;
  hasCaller: boolean;
  inDispatch: boolean;
  sawLoading: boolean;
  loadDone: boolean;
  frameMatched: boolean;
  checking: boolean;
  timer?: ReturnType<typeof setTimeout>;
}

const sameApp = (url: string | undefined, expected: string | undefined): boolean =>
  Boolean(url && expected && postingKey(url) === expected);
const replyConfirms = (r: CheckConfirmReply, id: string): boolean =>
  r.confirmed === true && (r.attemptId === undefined || r.attemptId === id);

export function createSubmitCoordinator(deps: SubmitCoordinatorDeps): SubmitCoordinator {
  const now = deps.now ?? Date.now;
  const ttlMs = deps.ttlMs ?? SUBMIT_PENDING_TTL_MS;
  const loadingCapMs = Math.min(deps.loadingCapMs ?? SUBMIT_LOADING_CAP_MS, ttlMs);
  const navWaitMs = Math.min(deps.navWaitMs ?? SUBMIT_REDIRECT_WAIT_MS, loadingCapMs);

  const table = createSessionMapStore<SubmitStateRecord>({
    store: deps.store,
    maxEntries: MAX_SUBMIT_RECORDS,
    sanitize: raw => sanitizeSubmitStateRecord(raw, now(), ttlMs),
    sortKey: e => e.expiresAt,
    rank: e => (isActive(e.phase) ? 1 : 0),
  });

  const locks = new Map<number, ReturnType<typeof createLock>>();
  const tabLoading = new Set<number>();
  const runtimes = new Map<number, TabRuntime>();
  const confirmedIds = new Set<string>();
  const recent = new Map<number, { attemptId: string; outcome: SubmitOutcome; at: number }>();

  const slot = (tabId: number | undefined): string | null =>
    tabId === undefined || !Number.isInteger(tabId) || tabId < 0 ? null : String(tabId);
  const enqueue = <R>(tabId: number, fn: () => Promise<R>): Promise<R> => {
    let lock = locks.get(tabId);
    if (!lock) { lock = createLock(); locks.set(tabId, lock); }
    return lock(fn);
  };
  const editRow = <R>(k: string, fn: (cur: SubmitStateRecord | undefined) => { next?: SubmitStateRecord | null; out: R }): Promise<R> =>
    table.withLock(async ({ read, write }) => {
      const m = await read();
      const res = fn(m[k]);
      if (res.next !== undefined) {
        if (res.next === null) delete m[k];
        else m[k] = res.next;
        await write(m);
      }
      return res.out;
    });

  const noteConfirmed = (id: string): void => {
    confirmedIds.add(id);
    if (confirmedIds.size > MAX_RECENT) confirmedIds.delete(confirmedIds.values().next().value!);
  };
  const clearTimer = (rt: TabRuntime | undefined): void => {
    if (rt?.timer !== undefined) { clearTimeout(rt.timer); rt.timer = undefined; }
  };
  const ensureRt = (tabId: number, attemptId: string, hasCaller = false): TabRuntime => {
    const cur = runtimes.get(tabId);
    if (cur && cur.attemptId === attemptId && !cur.settled) {
      if (hasCaller) cur.hasCaller = true;
      return cur;
    }
    if (cur) clearTimer(cur);
    let resolve!: (o: SubmitOutcome) => void;
    const promise = new Promise<SubmitOutcome>(r => { resolve = r; });
    const rt: TabRuntime = {
      attemptId, promise, resolve, settled: false, hasCaller,
      inDispatch: false, sawLoading: false, loadDone: false, frameMatched: false, checking: false,
    };
    runtimes.set(tabId, rt);
    return rt;
  };
  const settleRt = (tabId: number, attemptId: string, outcome: SubmitOutcome): void => {
    recent.set(tabId, { attemptId, outcome, at: now() });
    if (recent.size > MAX_RECENT) recent.delete(recent.keys().next().value!);
    const rt = runtimes.get(tabId);
    if (!rt || rt.attemptId !== attemptId) return;
    clearTimer(rt);
    if (!rt.settled) { rt.settled = true; rt.resolve(outcome); }
    if (runtimes.get(tabId) === rt) runtimes.delete(tabId);
  };
  const armTimer = (tabId: number, rec: SubmitStateRecord): void => {
    const rt = ensureRt(tabId, rec.attemptId);
    clearTimer(rt);
    const t = setTimeout(() => { void onDeadline(tabId, rec.attemptId); }, Math.max(0, rec.phaseDeadline - now()));
    (t as { unref?: () => void }).unref?.();
    rt.timer = t;
  };

  const frameOk = (rec: SubmitStateRecord, fid: number | undefined, strict = false): boolean => {
    const prev = validFid(rec.frameId);
    if (prev === undefined) return true;
    const req = validFid(fid);
    return req === undefined ? !strict : req === prev;
  };
  const scopeMatches = (rec: SubmitStateRecord, input: FrameReadyInput): boolean =>
    (rec.frameId !== undefined && input.frameId === rec.frameId)
    || (rec.origin !== undefined && input.origin === rec.origin)
    || (rec.appKey !== undefined && sameApp(input.url, rec.appKey))
    || (input.frameId === 0 && (
      rec.frameId === 0
      || Boolean(input.url && rec.tabURL && input.url !== rec.tabURL)
      || Boolean(input.url && rec.startHref && input.url !== rec.startHref)
    ));

  const checkMsg = (rec: SubmitStateRecord, expectedOrigin?: string): ToContent => ({
    type: "checkConfirm",
    attemptId: rec.attemptId,
    ...(expectedOrigin ? { expectedOrigin } : {}),
    ...(rec.startHref || rec.url ? { startHref: rec.startHref ?? rec.url } : {}),
    ...(rec.baseline ? { baseline: rec.baseline } : {}),
  });

  const toChecking = (tabId: number, attemptId: string): Promise<SubmitStateRecord | null> =>
    editRow<SubmitStateRecord | null>(String(tabId), cur => {
      if (!cur || cur.attemptId !== attemptId || !isActive(cur.phase) || cur.phase === "checking_confirm") return { out: null };
      const next: SubmitStateRecord = { ...cur, phase: "checking_confirm", phaseDeadline: Math.min(cur.expiresAt, now() + POST_REDIRECT_CONFIRM_WAIT_MS + 3_000) };
      return { next, out: next };
    });

  const launchCheck = (tabId: number, rec: SubmitStateRecord): void => {
    const rt = ensureRt(tabId, rec.attemptId);
    if (rt.checking) return;
    rt.checking = true;
    clearTimer(rt);
    void runCheck(tabId, rec);
  };

  const runCheck = async (tabId: number, rec: SubmitStateRecord): Promise<void> => {
    const stillActive = async (): Promise<boolean> => {
      const live = await table.get(String(tabId));
      return live !== null && isActive(live.phase) && live.attemptId === rec.attemptId;
    };
    const deadline = now() + POST_REDIRECT_CONFIRM_WAIT_MS + 1_500;
    let confirmed = false;
    const tried = new Set<number>();
    const probe = async (frames: number[], opts: { frameId?: number; origin?: string }, expectedOrigin?: string): Promise<boolean> => {
      const rem = deadline - now();
      if (rem <= 0 || frames.length === 0) return false;
      for (const id of frames) tried.add(id);
      try {
        const r = await deps.queryCheckConfirm(tabId, checkMsg(rec, expectedOrigin), { frames, ...opts, timeoutMs: rem });
        return r.answered.some(a => replyConfirms(a.reply, rec.attemptId));
      } catch {
        return false;
      }
    };

    if (rec.frameId !== undefined) {
      confirmed = await probe([rec.frameId], { frameId: rec.frameId });
    }
    if (!confirmed && rec.origin) {
      if (!(await stillActive())) { await finishCheck(tabId, rec, false, true); return; }
      const ids = (await deps.listFrames(tabId, rec.origin).catch((): number[] => [])).filter(id => !tried.has(id));
      confirmed = await probe(ids, { origin: rec.origin }, rec.origin);
    }
    if (!confirmed && (await stillActive()) && deadline > now()) {
      const [entries, tab] = await Promise.all([deps.listFrameEntries(tabId).catch((): FrameEntryLike[] => []), deps.getTab(tabId).catch(() => undefined)]);
      const topOrig = parseHttpUrl(rec.tabURL)?.origin;
      const curOrig = parseHttpUrl(tab?.url)?.origin;
      const topOk = Boolean((tab?.url && rec.tabURL && tab.url !== rec.tabURL) || rec.frameId === 0 || !rec.tabURL || (topOrig && curOrig === topOrig));
      const others: number[] = [];
      let sawTop = false;
      for (const e of entries) {
        if (e.frameId === 0) sawTop = true;
        if (tried.has(e.frameId)) continue;
        if ((rec.origin && e.origin === rec.origin) || sameApp(e.url, rec.appKey) || (e.frameId === 0 && (topOk || Boolean(topOrig && e.origin === topOrig)))) {
          others.push(e.frameId);
        }
      }
      if (!sawTop && !tried.has(0) && topOk) others.push(0);
      confirmed = await probe(others, {});
    }
    await finishCheck(tabId, rec, confirmed, false);
  };

  const isTabLoading = async (tabId: number): Promise<boolean> => {
    if (tabLoading.has(tabId)) return true;
    const tab = await deps.getTab(tabId).catch(() => undefined);
    if (tab?.status === "loading") { tabLoading.add(tabId); return true; }
    return false;
  };
  const attachActive = (tabId: number, rec: SubmitStateRecord, hasCaller = false): { p: Promise<SubmitOutcome>; chk?: SubmitStateRecord } => {
    const rt = ensureRt(tabId, rec.attemptId, hasCaller);
    let chk: SubmitStateRecord | undefined;
    if (!rt.inDispatch && !rt.checking) {
      if (rec.phase === "checking_confirm") chk = rec;
      else if (rec.phase === "awaiting_navigation" && (hasCaller || rt.timer === undefined)) armTimer(tabId, rec);
    }
    return chk ? { p: rt.promise, chk } : { p: rt.promise };
  };

  const finishCheck = async (tabId: number, rec: SubmitStateRecord, confirmed: boolean, aborted: boolean): Promise<void> => {
    let notifyUrls: Array<string | undefined> | null = null;
    await enqueue(tabId, async () => {
      const rt = runtimes.get(tabId);
      if (rt && rt.attemptId === rec.attemptId) rt.checking = false;
      if (aborted) { settleRt(tabId, rec.attemptId, unconfOutcome()); return; }
      const k = String(tabId);
      if (confirmed) {
        const res = await editRow<"notify" | "expired" | "newer">(k, cur => {
          if (cur && cur.attemptId !== rec.attemptId) return { out: "newer" };
          if (cur) return { next: null, out: "notify" };
          return { out: "expired" };
        });
        if (res === "newer") { settleRt(tabId, rec.attemptId, unconfOutcome()); return; }
        noteConfirmed(rec.attemptId);
        if (res === "notify") {
          const tab = await deps.getTab(tabId).catch(() => undefined);
          notifyUrls = [rec.url, rec.tabURL, tab?.url];
        } else {
          settleRt(tabId, rec.attemptId, { sent: true });
        }
        return;
      }
      const marked = await editRow<boolean>(k, cur => {
        if (!cur || cur.attemptId !== rec.attemptId || !isActive(cur.phase)) return { out: false };
        const t = now();
        return { next: { ...cur, phase: "unconfirmed", startedAt: t, phaseDeadline: t + ttlMs, expiresAt: t + ttlMs }, out: true };
      });
      if (marked) settleRt(tabId, rec.attemptId, unconfOutcome());
    });
    if (notifyUrls) {
      await deps.notifyAppliedAfterConfirm(tabId, notifyUrls).catch(() => undefined);
      settleRt(tabId, rec.attemptId, { sent: true });
    }
  };

  const onDeadline = async (tabId: number, attemptId: string): Promise<void> => {
    const toCheck = await enqueue(tabId, async (): Promise<SubmitStateRecord | null> => {
      const k = String(tabId);
      const live = await table.get(k);
      if (!live || live.attemptId !== attemptId || live.phase !== "awaiting_navigation") return null;
      const hardCap = live.startedAt + loadingCapMs;
      const t = now();
      if (t < hardCap && (await isTabLoading(tabId))) {
        const ext = await editRow<SubmitStateRecord | null>(k, cur => {
          if (!cur || cur.attemptId !== attemptId || cur.phase !== "awaiting_navigation") return { out: null };
          const dl = Math.min(hardCap, t + navWaitMs);
          const next: SubmitStateRecord = { ...cur, phaseDeadline: dl, expiresAt: Math.min(cur.startedAt + ttlMs, Math.max(cur.expiresAt, dl + 15_000)) };
          return { next, out: next };
        });
        if (ext) armTimer(tabId, ext);
        return null;
      }
      return toChecking(tabId, attemptId);
    });
    if (toCheck) launchCheck(tabId, toCheck);
  };

  return {
    async submitPage(tabId) {
      const k = slot(tabId);
      if (k === null) return { sent: false, error: "no tab" };
      const start = await enqueue(tabId, async (): Promise<
        | { action: "ret"; out: SubmitOutcome }
        | { action: "att"; p: Promise<SubmitOutcome>; chk?: SubmitStateRecord }
        | { action: "go"; id: string; p: Promise<SubmitOutcome> }
      > => {
        const ex = await table.get(k);
        if (ex) {
          if (ex.phase === "unconfirmed") return { action: "ret", out: unconfOutcome(PRIOR_UNCONFIRMED_MSG) };
          return { action: "att", ...attachActive(tabId, ex, true) };
        }
        const t = now();
        const id = genId(t);
        await editRow(k, () => ({
          next: { phase: "arming", attemptId: id, startedAt: t, phaseDeadline: t + CONFIRM_WAIT_MS + 4_000, expiresAt: t + ttlMs, url: "" },
          out: undefined,
        }));
        const rt = ensureRt(tabId, id, true);
        rt.inDispatch = true;
        return { action: "go", id, p: rt.promise };
      });
      if (start.action === "ret") return start.out;
      if (start.action === "att") { if (start.chk) launchCheck(tabId, start.chk); return start.p; }

      const { id, p } = start;
      let fan: FanOut<{ sent?: boolean; code?: string; detail?: string; error?: string }> | null = null;
      let err: unknown = null;
      try { fan = await deps.dispatchSubmit(tabId, CONFIRM_WAIT_MS + 3_000); } catch (e) { err = e; }

      const chk = await enqueue(tabId, async (): Promise<SubmitStateRecord | null> => {
        const rt = runtimes.get(tabId);
        if (rt && rt.attemptId === id) rt.inDispatch = false;
        if (confirmedIds.has(id)) { settleRt(tabId, id, { sent: true }); return null; }
        if (err !== null) {
          await editRow(k, cur => (cur?.attemptId === id && cur.phase === "arming" ? { next: null, out: 0 } : { out: 0 }));
          settleRt(tabId, id, { sent: false, error: err instanceof Error ? err.message : String(err) });
          return null;
        }
        const ans = fan?.answered ?? [];
        if (ans.some(a => a.reply?.sent === true)) {
          await editRow(k, cur => (cur?.attemptId === id ? { next: null, out: 0 } : { out: 0 }));
          noteConfirmed(id);
          settleRt(tabId, id, { sent: true });
          return null;
        }
        const live = await table.get(k);
        if (live && live.attemptId === id) {
          if (live.phase === "clicking" || live.phase === "awaiting_navigation") {
            const awaiting = live.phase === "clicking"
              ? await editRow<SubmitStateRecord | null>(k, cur => {
                if (!cur || cur.attemptId !== id || cur.phase !== "clicking") return { out: null };
                const next: SubmitStateRecord = { ...cur, phase: "awaiting_navigation", phaseDeadline: Math.min(cur.startedAt + loadingCapMs, cur.phaseDeadline) };
                return { next, out: next };
              })
              : live;
            if (awaiting) {
              if (rt && (rt.loadDone || (rt.frameMatched && !tabLoading.has(tabId)))) return toChecking(tabId, id);
              armTimer(tabId, awaiting);
            }
            return null;
          }
          if (live.phase === "checking_confirm") return rt?.checking ? null : live;
          if (live.phase === "arming") await editRow(k, cur => (cur?.attemptId === id && cur.phase === "arming" ? { next: null, out: 0 } : { out: 0 }));
        }
        const rep = ans.map(a => a.reply).find(x => x && (typeof x.code === "string" || typeof x.error === "string"));
        settleRt(tabId, id, rep
          ? { sent: false, ...(rep.code ? { code: rep.code } : {}), ...(rep.detail ? { detail: rep.detail } : {}), ...(rep.error ? { error: rep.error } : {}) }
          : { sent: false, error: fan?.failed[0]?.error ?? "Submit did not get an answer from the page" });
        return null;
      });
      if (chk) launchCheck(tabId, chk);
      return p;
    },

    async submitStatus(tabId, opts) {
      const k = slot(tabId);
      if (k === null) return { phase: "idle" };
      const res = await enqueue(tabId, async (): Promise<
        | { kind: "s"; v: SubmitStatusReply }
        | { kind: "o"; v: SubmitOutcome }
        | { kind: "w"; p: Promise<SubmitOutcome>; chk?: SubmitStateRecord }
      > => {
        const live = await table.get(k);
        if (!opts?.wait) {
          if (!live) return { kind: "s", v: { phase: "idle" } };
          return { kind: "s", v: { phase: live.phase, attemptId: live.attemptId, expiresAt: live.expiresAt, ...(live.phase === "unconfirmed" ? { detail: PRIOR_UNCONFIRMED_MSG } : {}) } };
        }
        if (!live) {
          const rec = recent.get(tabId);
          if (rec && now() - rec.at <= RECENT_TTL_MS && (!opts.attemptId || rec.attemptId === opts.attemptId)) return { kind: "o", v: rec.outcome };
          return { kind: "s", v: { phase: "idle" } };
        }
        if (live.phase === "unconfirmed") return { kind: "o", v: unconfOutcome(PRIOR_UNCONFIRMED_MSG) };
        return { kind: "w", ...attachActive(tabId, live) };
      });
      if (res.kind !== "w") return res.v;
      if (res.chk) launchCheck(tabId, res.chk);
      return res.p;
    },

    async submitBegin(tabId, input) {
      const k = slot(tabId);
      if (k === null || tabId === undefined) return { ok: false, code: "bad_request", detail: "No tab for submit." };
      const baseline = input.baseline !== undefined ? sanitizeBaseline(input.baseline) : undefined;
      if (input.baseline !== undefined && baseline === null) return { ok: false, code: "bad_request", detail: "Invalid confirmation baseline." };
      const fid = validFid(input.frameId);
      const origin = validOrigin(input.origin);
      const startHref = validUrl(input.startHref) ?? validUrl(input.url);
      const appKey = appKeyOf(input.url, input.tabURL, input.appKey);
      return enqueue(tabId, () => editRow<SubmitBeginReply>(k, ex => {
        if (ex && ex.phase !== "arming") {
          const code = ex.phase === "unconfirmed" ? "unconfirmed" : "pending";
          return { out: { ok: false, code, expires: ex.expiresAt, detail: code === "pending" ? PENDING_MSG : PRIOR_UNCONFIRMED_MSG } };
        }
        const t = now();
        const attemptId = ex ? ex.attemptId : genId(t);
        const startedAt = ex ? ex.startedAt : t;
        const next: SubmitStateRecord = {
          phase: "clicking",
          attemptId,
          startedAt,
          phaseDeadline: Math.min(startedAt + loadingCapMs, t + navWaitMs),
          expiresAt: startedAt + ttlMs,
          url: input.url,
        };
        if (input.tabURL) next.tabURL = input.tabURL;
        if (fid !== undefined) next.frameId = fid;
        if (origin) next.origin = origin;
        if (appKey) next.appKey = appKey;
        if (startHref) next.startHref = startHref;
        if (baseline) next.baseline = baseline;
        return { next, out: { ok: true, attemptId } };
      }));
    },

    async submitConfirm(tabId, input) {
      const k = slot(tabId);
      if (k === null || tabId === undefined) return { ok: false };
      const rec = await enqueue(tabId, () => editRow<SubmitStateRecord | null>(k, prev => {
        if (!prev || input.attemptId !== prev.attemptId || !frameOk(prev, input.frameId)) return { out: null };
        noteConfirmed(prev.attemptId);
        settleRt(tabId, prev.attemptId, { sent: true });
        return { next: null, out: prev };
      }));
      if (!rec) return { ok: false };
      void deps.notifyAppliedAfterConfirm(tabId, [input.url, input.tabURL, rec.url, rec.tabURL]).catch(() => undefined);
      return { ok: true };
    },

    async submitUnconfirmed(tabId, input) {
      const k = slot(tabId);
      if (k === null || tabId === undefined) return { ok: false };
      const ok = await enqueue(tabId, () => editRow<boolean>(k, prev => {
        if (!prev || !isActive(prev.phase) || input.attemptId !== prev.attemptId || !frameOk(prev, input.frameId)) return { out: false };
        const t = now();
        const fid = validFid(input.frameId) ?? prev.frameId;
        const url = input.url ?? prev.url;
        const tabURL = input.tabURL ?? prev.tabURL;
        const appKey = prev.appKey ?? appKeyOf(url, tabURL);
        settleRt(tabId, prev.attemptId, unconfOutcome());
        const next: SubmitStateRecord = { ...prev, phase: "unconfirmed", url, startedAt: t, phaseDeadline: t + ttlMs, expiresAt: t + ttlMs };
        if (tabURL) next.tabURL = tabURL;
        if (fid !== undefined) next.frameId = fid;
        if (appKey) next.appKey = appKey;
        return { next, out: true };
      }));
      return { ok };
    },

    async submitClear(tabId, input) {
      return { ok: await this.clear(tabId, input) };
    },

    async clear(tabId, input) {
      const k = slot(tabId);
      if (k === null || tabId === undefined) return false;
      return enqueue(tabId, () => editRow<boolean>(k, prev => {
        if (!prev) return { out: false };
        if (input?.abort === true) {
          if (!isActive(prev.phase) || prev.phase === "arming" || !input.attemptId || input.attemptId !== prev.attemptId || !frameOk(prev, input.frameId, true)) return { out: false };
        } else {
          if (input?.onlyUnconfirmed && prev.phase !== "unconfirmed") return { out: false };
          if (input?.attemptId !== undefined && prev.attemptId !== input.attemptId) return { out: false };
        }
        const rt = runtimes.get(tabId);
        if (rt && rt.attemptId === prev.attemptId) clearTimer(rt);
        return { next: null, out: true };
      }));
    },

    async onTabUpdated(tabId, info) {
      const k = slot(tabId);
      if (k === null) return;
      if (info.status === "loading") tabLoading.add(tabId);
      if (info.status === "complete") tabLoading.delete(tabId);
      const chk = await enqueue(tabId, async (): Promise<SubmitStateRecord | null> => {
        if (typeof info.url === "string" && info.url !== "") {
          const nextKey = postingKey(info.url);
          await editRow(k, cur => {
            if (!cur || cur.phase !== "unconfirmed") return { out: 0 };
            return nextKey !== (cur.appKey ?? postingKey(cur.tabURL ?? cur.url)) ? { next: null, out: 0 } : { out: 0 };
          });
        }
        if (info.status === "loading") {
          const live = await table.get(k);
          if (!live || !isActive(live.phase) || live.phase === "checking_confirm") return null;
          const rt = runtimes.get(tabId);
          if (rt && rt.attemptId === live.attemptId) { rt.sawLoading = true; rt.loadDone = false; }
          if (live.phase === "clicking" || live.phase === "awaiting_navigation") {
            const t = now();
            const dl = Math.min(live.startedAt + loadingCapMs, Math.max(live.phaseDeadline, t + navWaitMs));
            const upd = await editRow<SubmitStateRecord | null>(k, cur => {
              if (!cur || cur.attemptId !== live.attemptId || (cur.phase !== "clicking" && cur.phase !== "awaiting_navigation")) return { out: null };
              const next: SubmitStateRecord = {
                ...cur,
                phase: cur.phase === "clicking" && !rt?.inDispatch ? "awaiting_navigation" : cur.phase,
                phaseDeadline: dl,
                expiresAt: Math.min(cur.startedAt + ttlMs, Math.max(cur.expiresAt, dl + 15_000)),
              };
              return { next, out: next };
            });
            if (upd && upd.phase === "awaiting_navigation") armTimer(tabId, upd);
          }
          return null;
        }
        if (info.status === "complete") {
          const live = await table.get(k);
          if (!live || !isActive(live.phase) || live.phase === "arming" || live.phase === "checking_confirm") return null;
          const rt = runtimes.get(tabId);
          if (rt && rt.attemptId === live.attemptId && rt.hasCaller) {
            if (!rt.sawLoading) return null;
            rt.loadDone = true;
            if (rt.inDispatch) return null;
          }
          return toChecking(tabId, live.attemptId);
        }
        return null;
      });
      if (chk) launchCheck(tabId, chk);
    },

    async onFrameReady(tabId, input) {
      const k = slot(tabId);
      if (k === null) return;
      const chk = await enqueue(tabId, async (): Promise<SubmitStateRecord | null> => {
        const live = await table.get(k);
        if (!live || !isActive(live.phase) || live.phase === "arming" || live.phase === "checking_confirm") return null;
        if (!scopeMatches(live, input) || (await isTabLoading(tabId))) return null;
        const rt = runtimes.get(tabId);
        if (rt && rt.attemptId === live.attemptId && rt.inDispatch) { rt.frameMatched = true; return null; }
        return toChecking(tabId, live.attemptId);
      });
      if (chk) launchCheck(tabId, chk);
    },

    async onTabRemoved(tabId) {
      const k = slot(tabId);
      if (k === null) return;
      tabLoading.delete(tabId);
      await enqueue(tabId, async () => {
        const live = await editRow<SubmitStateRecord | null>(k, cur => (cur ? { next: null, out: cur } : { out: null }));
        const rt = runtimes.get(tabId);
        if (rt) settleRt(tabId, rt.attemptId, TAB_CLOSED_OUTCOME);
        else if (live) recent.set(tabId, { attemptId: live.attemptId, outcome: TAB_CLOSED_OUTCOME, at: now() });
      });
    },

    async get(tabId) {
      const k = slot(tabId);
      return k === null ? null : table.get(k);
    },

    resetInMemoryState() {
      for (const rt of runtimes.values()) clearTimer(rt);
      runtimes.clear();
      tabLoading.clear();
      confirmedIds.clear();
      recent.clear();
    },
  };
}
