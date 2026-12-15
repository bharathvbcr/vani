// Session-backed per-tab fill lease store with unique fillId tokens and frame expiry tracking.
// Free of DOM and chrome.* globals so `bun test` runs it directly.
// Privacy: stores only tabId (map key), frameId, fillId, sealed flag, and timestamps — never URLs or form data.
import { createSessionMapStore, type SessionMapBacking } from "./sessionstore";

/** Storage key in chrome.storage.session for active per-tab fill leases. */
export const FILL_LEASE_KEY = "vani.fillLeases";
/** Default lease window per frame; heartbeats and live `stillFilling` probes renew it. */
export const FILL_GATE_TTL_MS = 120_000;
/**
 * Hard bound on one lease's life however often it is renewed. A tab-wide Fill replies within frames.ts
 * FRAME_REPLY_MS (20 s), so a frame still heartbeating or answering `stillFilling` this long after the claim is a
 * hung fill: past it a new claim replaces the lease instead of the tab refusing Fill until it navigates.
 */
export const FILL_LEASE_MAX_MS = 5 * FILL_GATE_TTL_MS;
/** Bounded number of tabs kept in the fill lease session table. */
export const MAX_FILL_LEASES = 64;

export interface FillLeaseRecord {
  /** Unique token identifying this tab fill attempt. */
  fillId: string;
  /** True once dispatchFill finished its fan-out (pending frame set is fixed). */
  sealed: boolean;
  /** Epoch ms when the lease was created. */
  createdAt: number;
  /** Epoch ms when the lease was last created, armed, or renewed. */
  updatedAt: number;
  /** Map from stringified frameId to that frame's lease expiry timestamp (epoch ms). */
  frames: Record<string, number>;
}

export type FillLeaseStoreBacking = SessionMapBacking<FillLeaseRecord>;

export interface FillLeaseStoreDeps {
  store?: FillLeaseStoreBacking;
  now?(): number;
  ttlMs?: number;
  /** Hard bound on a lease's life from its claim (default FILL_LEASE_MAX_MS). */
  maxLeaseMs?: number;
}

export type ClaimFillLeaseResult =
  | { ok: true; fillId: string }
  | { ok: false; lease: FillLeaseRecord; inProcessActive: boolean };

export interface ProbeApplyInput {
  /** Frames confirmed dead or idle (`gone`, `transportFailed`, or `shown: false`). */
  settleIds: readonly number[];
  /** Frames confirmed still actively filling (`shown: true`). */
  renewIds: readonly number[];
  /** Frames that timed out or returned an unrecognized reply; settled only past their expiry window. */
  unresponsiveIds: readonly number[];
}

export interface FillLeaseStore {
  claim(tabId: number): Promise<ClaimFillLeaseResult>;
  /** Record the frames a Fill is handed to. Rejects when session storage could not save them (fail closed: ask no frame). */
  arm(tabId: number, fillId: string, frameIds: readonly number[]): Promise<void>;
  heartbeat(tabId: number, frameId: number, fillId?: string): Promise<boolean>;
  settle(tabId: number, frameId: number, fillId?: string): Promise<boolean>;
  settleMany(tabId: number, frameIds: readonly number[], fillId?: string): Promise<boolean>;
  seal(tabId: number, fillId: string): Promise<void>;
  clear(tabId: number, fillId?: string): Promise<void>;
  applyProbe(tabId: number, fillId: string, res: ProbeApplyInput): Promise<void>;
  get(tabId: number): Promise<FillLeaseRecord | null>;
}

const isValidId = (x: unknown): x is number => typeof x === "number" && Number.isInteger(x) && x >= 0;
const FILL_ID_RE = /^[A-Za-z0-9_-]{1,64}$/;

let fillSeq = 0;

function generateFillId(t: number): string {
  return typeof crypto !== "undefined" && typeof crypto.randomUUID === "function"
    ? crypto.randomUUID()
    : `f${t.toString(36)}-${(++fillSeq >>> 0).toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
}

function cloneLease(lease: FillLeaseRecord): FillLeaseRecord {
  return {
    fillId: lease.fillId,
    sealed: lease.sealed,
    createdAt: lease.createdAt,
    updatedAt: lease.updatedAt,
    frames: { ...lease.frames },
  };
}

export function createFillLeaseStore(d: FillLeaseStoreDeps = {}): FillLeaseStore {
  const now = d.now ?? Date.now;
  const ttlMs = d.ttlMs ?? FILL_GATE_TTL_MS;
  const maxLeaseMs = d.maxLeaseMs ?? FILL_LEASE_MAX_MS;
  /** A renewed frame expiry, never past the lease's hard bound. */
  const renewedExpiry = (lease: FillLeaseRecord, t: number): number => Math.min(t + ttlMs, lease.createdAt + maxLeaseMs);
  const pastHardBound = (lease: FillLeaseRecord, t: number): boolean => t >= lease.createdAt + maxLeaseMs;
  /** Tracks tabs currently inside `dispatchFill` in this worker process (empty after a worker restart). */
  const activeInProcess = new Map<number, string>();

  const table = createSessionMapStore<FillLeaseRecord>({
    store: d.store,
    maxEntries: MAX_FILL_LEASES,
    sanitize: raw => {
      const e = raw as Partial<FillLeaseRecord> | null;
      if (
        !e ||
        typeof e.fillId !== "string" ||
        !FILL_ID_RE.test(e.fillId) ||
        typeof e.sealed !== "boolean" ||
        typeof e.createdAt !== "number" ||
        !Number.isFinite(e.createdAt) ||
        typeof e.updatedAt !== "number" ||
        !Number.isFinite(e.updatedAt) ||
        typeof e.frames !== "object" ||
        e.frames === null ||
        Array.isArray(e.frames)
      ) {
        return null;
      }
      const frames: Record<string, number> = {};
      for (const [fk, exp] of Object.entries(e.frames)) {
        const fid = Number(fk);
        if (isValidId(fid) && String(fid) === fk && typeof exp === "number" && Number.isFinite(exp)) {
          frames[fk] = exp;
        }
      }
      if (e.sealed && Object.keys(frames).length === 0) return null;
      return {
        fillId: e.fillId,
        sealed: e.sealed,
        createdAt: e.createdAt,
        updatedAt: e.updatedAt,
        frames,
      };
    },
    sortKey: e => e.updatedAt,
  });

  const slot = (tabId: number): string | null => (isValidId(tabId) ? String(tabId) : null);

  const settleMany = (tabId: number, frameIds: readonly number[], fillId?: string): Promise<boolean> => {
    const k = slot(tabId);
    if (k === null || frameIds.length === 0) return Promise.resolve(false);
    return table.withLock(async ({ read, write }) => {
      const m = await read();
      const lease = m[k];
      if (!lease) return false;
      if (fillId !== undefined && lease.fillId !== fillId) return false;
      let changed = false;
      for (const fid of frameIds) {
        if (!isValidId(fid)) continue;
        const fk = String(fid);
        if (fk in lease.frames) {
          delete lease.frames[fk];
          changed = true;
        }
      }
      if (!changed) return false;
      if (lease.sealed && Object.keys(lease.frames).length === 0) {
        delete m[k];
        if (activeInProcess.get(tabId) === lease.fillId) activeInProcess.delete(tabId);
      }
      await write(m);
      return true;
    });
  };

  return {
    claim: tabId => {
      const k = slot(tabId);
      if (k === null) {
        return Promise.resolve({
          ok: false,
          lease: { fillId: "", sealed: true, createdAt: 0, updatedAt: 0, frames: {} },
          inProcessActive: true,
        });
      }
      return table.withLock(async ({ read, write }) => {
        const m = await read();
        const existing = m[k];
        if (existing) {
          const inProcessActive = activeInProcess.get(tabId) === existing.fillId;
          if (pastHardBound(existing, now())) {
            if (inProcessActive) activeInProcess.delete(tabId);
            delete m[k];
          } else if (!inProcessActive && Object.keys(existing.frames).length === 0) {
            delete m[k];
          } else {
            return { ok: false as const, lease: cloneLease(existing), inProcessActive };
          }
        }
        const t = now();
        const fillId = generateFillId(t);
        m[k] = { fillId, sealed: false, createdAt: t, updatedAt: t, frames: {} };
        activeInProcess.set(tabId, fillId);
        await write(m);
        return { ok: true as const, fillId };
      });
    },

    arm: (tabId, fillId, frameIds) => {
      const k = slot(tabId);
      if (k === null) return Promise.resolve();
      return table.withLock(async ({ read, write }) => {
        const m = await read();
        const lease = m[k];
        if (!lease || lease.fillId !== fillId) return;
        const t = now();
        const expiresAt = t + ttlMs;
        const frames: Record<string, number> = {};
        for (const fid of frameIds) {
          if (isValidId(fid)) frames[String(fid)] = expiresAt;
        }
        lease.frames = frames;
        lease.updatedAt = t;
        // Strict: the frames a Fill is about to be handed to must be in session storage first, so a worker that restarts
        // mid-Fill finds them (and probes them) instead of an empty lease it would discard. A failed save rejects, and the
        // caller asks no frame.
        await write(m, { strict: true });
      });
    },

    heartbeat: (tabId, frameId, fillId) => {
      const k = slot(tabId);
      if (k === null || !isValidId(frameId) || !fillId) return Promise.resolve(false);
      return table.withLock(async ({ read, write }) => {
        const m = await read();
        const lease = m[k];
        if (!lease || lease.fillId !== fillId) return false;
        const fk = String(frameId);
        if (!(fk in lease.frames)) return false;
        const t = now();
        if (pastHardBound(lease, t)) return false;
        lease.frames[fk] = renewedExpiry(lease, t);
        lease.updatedAt = t;
        await write(m);
        return true;
      });
    },

    settle: (tabId, frameId, fillId) => settleMany(tabId, [frameId], fillId),

    settleMany,

    seal: (tabId, fillId) => {
      const k = slot(tabId);
      if (k === null) return Promise.resolve();
      return table.withLock(async ({ read, write }) => {
        if (activeInProcess.get(tabId) === fillId) activeInProcess.delete(tabId);
        const m = await read();
        const lease = m[k];
        if (!lease || lease.fillId !== fillId) return;
        lease.sealed = true;
        if (Object.keys(lease.frames).length === 0) delete m[k];
        await write(m);
      });
    },

    clear: (tabId, fillId) => {
      const k = slot(tabId);
      if (k === null) return Promise.resolve();
      return table.withLock(async ({ read, write }) => {
        if (fillId === undefined || activeInProcess.get(tabId) === fillId) {
          activeInProcess.delete(tabId);
        }
        const m = await read();
        const lease = m[k];
        if (!lease) return;
        if (fillId !== undefined && lease.fillId !== fillId) return;
        delete m[k];
        await write(m);
      });
    },

    applyProbe: (tabId, fillId, res) => {
      const k = slot(tabId);
      if (k === null) return Promise.resolve();
      return table.withLock(async ({ read, write }) => {
        const m = await read();
        const lease = m[k];
        if (!lease || lease.fillId !== fillId) return;
        const t = now();
        let changed = false;
        for (const fid of res.settleIds) {
          const fk = String(fid);
          if (fk in lease.frames) {
            delete lease.frames[fk];
            changed = true;
          }
        }
        for (const fid of res.renewIds) {
          const fk = String(fid);
          if (fk in lease.frames) {
            lease.frames[fk] = renewedExpiry(lease, t);
            lease.updatedAt = t;
            changed = true;
          }
        }
        for (const fid of res.unresponsiveIds) {
          const fk = String(fid);
          const exp = lease.frames[fk];
          if (exp !== undefined && t >= exp) {
            delete lease.frames[fk];
            changed = true;
          }
        }
        if (Object.keys(lease.frames).length === 0 && (lease.sealed || activeInProcess.get(tabId) !== fillId)) {
          delete m[k];
          changed = true;
        }
        if (changed) await write(m);
      });
    },

    get: async tabId => {
      const k = slot(tabId);
      if (k === null) return null;
      const lease = await table.get(k);
      return lease ? cloneLease(lease) : null;
    },
  };
}
