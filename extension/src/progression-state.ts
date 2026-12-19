// Ephemeral, tab-scoped multi-step progression state machine (session/memory storage only).
// Contains strictly bounded, non-PII session metadata per tab: active flag, remaining step
// budget, last opaque step signature, stop reason, and allowed origins.
import { createSessionMapStore, type SessionMapBacking } from "./sessionstore";
import type { AdvanceStopReason } from "./submit";

/** Default step budget for one opt-in multi-step progression run. */
export const DEFAULT_STEP_BUDGET = 6;
/** Hard upper bound on steps per progression run. */
export const MAX_STEP_BUDGET = 10;
/** Bounded wait for a step transition to settle (well below frames.ts FRAME_REPLY_MS = 20_000). */
export const STEP_SETTLE_TIMEOUT_MS = 5_000;
/** Polling fallback interval during step settle waits. */
export const STEP_SETTLE_POLL_MS = 150;
/** Maximum lifetime of a tab progression state record before automatic expiry. */
export const PROGRESSION_TTL_MS = 5 * 60_000;
/** Maximum number of tabs tracked simultaneously in ephemeral progression state. */
export const MAX_PROGRESSION_TABS = 32;

const PROGRESSION_STORAGE_KEY = "vani_progression_v1";

/** Bounded, non-PII per-tab progression session state. */
export interface TabProgressionState {
  active: boolean;
  stepsRemaining: number;
  stepsCompleted: number;
  lastSignature: string;
  stopReason: AdvanceStopReason | null;
  stopDetail: string;
  origin: string;
  allowedOrigins: string[];
  updatedAt: number;
}

function originOf(urlOrOrigin: string | undefined): string {
  if (!urlOrOrigin) return "";
  try {
    const u = new URL(urlOrOrigin);
    return u.protocol === "http:" || u.protocol === "https:" ? u.origin : "";
  } catch {
    return "";
  }
}

function sanitizeState(raw: unknown): TabProgressionState | null {
  if (typeof raw !== "object" || raw === null) return null;
  const r = raw as Record<string, unknown>;
  if (typeof r.active !== "boolean") return null;
  if (typeof r.stepsRemaining !== "number" || !Number.isInteger(r.stepsRemaining) || r.stepsRemaining < 0 || r.stepsRemaining > MAX_STEP_BUDGET) return null;
  if (typeof r.stepsCompleted !== "number" || !Number.isInteger(r.stepsCompleted) || r.stepsCompleted < 0 || r.stepsCompleted > MAX_STEP_BUDGET) return null;
  if (typeof r.lastSignature !== "string" || r.lastSignature.length > 64) return null;
  if (r.stopReason !== null && typeof r.stopReason !== "string") return null;
  if (typeof r.stopDetail !== "string" || r.stopDetail.length > 240) return null;
  if (typeof r.origin !== "string" || r.origin.length > 256) return null;
  if (typeof r.updatedAt !== "number" || !Number.isFinite(r.updatedAt)) return null;
  const allowedOrigins = Array.isArray(r.allowedOrigins)
    ? r.allowedOrigins.filter((o): o is string => typeof o === "string" && o.length > 0 && o.length <= 256).slice(0, 8)
    : [];
  return {
    active: r.active,
    stepsRemaining: r.stepsRemaining,
    stepsCompleted: r.stepsCompleted,
    lastSignature: r.lastSignature,
    stopReason: r.stopReason as AdvanceStopReason | null,
    stopDetail: r.stopDetail,
    origin: r.origin,
    allowedOrigins,
    updatedAt: r.updatedAt,
  };
}

export interface ProgressionTracker {
  start(tabId: number, opts: { maxSteps?: number; origin?: string; allowedOrigins?: string[] }): Promise<TabProgressionState>;
  get(tabId: number): Promise<TabProgressionState | null>;
  recordAdvance(tabId: number, nextSignature: string, extraOrigin?: string): Promise<TabProgressionState | null>;
  stop(tabId: number, reason: AdvanceStopReason, detail: string): Promise<TabProgressionState | null>;
  onOriginChange(tabId: number, newUrlOrOrigin: string): Promise<TabProgressionState | null>;
  clear(tabId: number): Promise<void>;
}

function tabKey(tabId: number): string | null {
  return Number.isSafeInteger(tabId) && tabId >= 0 ? String(tabId) : null;
}

export function createProgressionTracker(opts: {
  store?: SessionMapBacking<TabProgressionState>;
  now?: () => number;
} = {}): ProgressionTracker {
  const now = opts.now ?? (() => Date.now());
  const table = createSessionMapStore<TabProgressionState>({
    store: opts.store,
    maxEntries: MAX_PROGRESSION_TABS,
    sanitize: sanitizeState,
    sortKey: s => s.updatedAt,
    rank: s => (s.active ? 1 : 0),
  });

  const isExpired = (s: TabProgressionState): boolean => now() - s.updatedAt > PROGRESSION_TTL_MS;

  return {
    async start(tabId, startOpts) {
      const k = tabKey(tabId);
      const budget = Math.max(1, Math.min(MAX_STEP_BUDGET, Math.floor(startOpts.maxSteps ?? DEFAULT_STEP_BUDGET)));
      const orig = originOf(startOpts.origin);
      const allowed = Array.from(new Set([
        ...(orig ? [orig] : []),
        ...(startOpts.allowedOrigins ?? []).map(originOf).filter(Boolean),
      ])).slice(0, 8);
      const next: TabProgressionState = {
        active: true,
        stepsRemaining: budget,
        stepsCompleted: 0,
        lastSignature: "",
        stopReason: null,
        stopDetail: "",
        origin: orig,
        allowedOrigins: allowed,
        updatedAt: now(),
      };
      if (k !== null) {
        await table.withLock(async ({ read, write }) => {
          const m = await read();
          for (const [id, rec] of Object.entries(m)) {
            if (isExpired(rec)) delete m[id];
          }
          m[k] = next;
          await write(m);
        });
      }
      return next;
    },

    async get(tabId) {
      const k = tabKey(tabId);
      if (k === null) return null;
      const s = await table.get(k);
      if (!s) return null;
      if (isExpired(s)) {
        await this.clear(tabId);
        return null;
      }
      return s;
    },

    async recordAdvance(tabId, nextSignature, extraOrigin) {
      const k = tabKey(tabId);
      if (k === null) return null;
      let updated: TabProgressionState | null = null;
      await table.withLock(async ({ read, write }) => {
        const m = await read();
        const cur = m[k];
        if (!cur || !cur.active || isExpired(cur)) return;
        const sig = nextSignature.slice(0, 64);
        const addedOrigin = originOf(extraOrigin);
        const allowed = addedOrigin && !cur.allowedOrigins.includes(addedOrigin)
          ? [...cur.allowedOrigins, addedOrigin].slice(0, 8)
          : cur.allowedOrigins;
        updated = {
          ...cur,
          stepsRemaining: Math.max(0, cur.stepsRemaining - 1),
          stepsCompleted: Math.min(MAX_STEP_BUDGET, cur.stepsCompleted + 1),
          lastSignature: sig,
          allowedOrigins: allowed,
          updatedAt: now(),
        };
        m[k] = updated;
        await write(m);
      });
      return updated;
    },

    async stop(tabId, reason, detail) {
      const k = tabKey(tabId);
      if (k === null) return null;
      let updated: TabProgressionState | null = null;
      await table.withLock(async ({ read, write }) => {
        const m = await read();
        const cur = m[k];
        if (!cur) return;
        updated = {
          ...cur,
          active: false,
          stopReason: reason,
          stopDetail: detail.slice(0, 240),
          updatedAt: now(),
        };
        m[k] = updated;
        await write(m);
      });
      return updated;
    },

    async onOriginChange(tabId, newUrlOrOrigin) {
      const k = tabKey(tabId);
      if (k === null) return null;
      const nextOrigin = originOf(newUrlOrOrigin);
      if (!nextOrigin) return null;
      let stopped: TabProgressionState | null = null;
      await table.withLock(async ({ read, write }) => {
        const m = await read();
        const cur = m[k];
        if (!cur || !cur.active || isExpired(cur)) return;
        const allowed = cur.allowedOrigins.length > 0 ? cur.allowedOrigins : (cur.origin ? [cur.origin] : []);
        if (allowed.length > 0 && !allowed.includes(nextOrigin)) {
          stopped = {
            ...cur,
            active: false,
            stopReason: "origin_changed",
            stopDetail: "Origin changed; multi-step progression stopped.",
            updatedAt: now(),
          };
          m[k] = stopped;
          await write(m);
        }
      });
      return stopped;
    },

    async clear(tabId) {
      const k = tabKey(tabId);
      if (k === null) return;
      await table.withLock(async ({ read, write }) => {
        const m = await read();
        if (!(k in m)) return;
        delete m[k];
        await write(m);
      });
    },
  };
}
