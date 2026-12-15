// A persistent native-messaging port for the bank ops. chrome.runtime.sendNativeMessage launches the
// host once per message; one connectNative port keeps one host process for a burst of calls.
//
// The protocol has no request ids, but the host (vani-apply-host/main.swift) is one synchronous loop,
// so replies come back strictly in request order and a reply is matched to its call by FIFO position.
// A disconnect or a stray frame poisons the port: it is closed, every pending call is rejected, and
// the next call opens a fresh one. A call that times out while still queued was never written, so it
// is dropped and the port stays up. A call that times out after it was written stays in line as one
// tombstone: its caller is rejected, the one reply that belongs to it is discarded, and calls that
// have not been written are not failed and the timeout is not a failed connect. The port stays up so
// a later bank call can use it. Once unreplied tombstones reach maxTombstones, the wedged port is
// dropped with backoff, any remaining live in-flight calls are rejected with "disconnect", and
// unwritten queued calls drain through opts.spawn while backoff is active. A caller's shorter
// deadline is that call's own timer and is not sent to the host. Its tombstone counts toward
// maxTombstones only once the port's full callTimeoutMs has passed since the write with no reply,
// so short deadlines do not tear down a healthy port but cannot wedge a full reply window forever.
import type { Transport } from "./nativehost";

/** The slice of chrome.runtime.Port this transport uses. */
export interface NativePort {
  postMessage(message: object): void;
  disconnect(): void;
  onMessage: { addListener(cb: (message: unknown) => void): void };
  onDisconnect: { addListener(cb: () => void): void };
}

export type PortFailure = "disconnect" | "timeout" | "overflow" | "protocol" | "closed";

/** Why a call was rejected; `kind` decides whether a retry is safe. */
export class PortError extends Error {
  constructor(message: string, readonly kind: PortFailure) {
    super(message);
  }
}

export interface PortTransportOptions {
  connect: () => NativePort;
  /** One process per message: used for ops that can take seconds, and while the port is backing off. */
  spawn: Transport;
  /** Calls written to the host before the first reply is back. */
  maxInFlight?: number;
  /** Concurrent fallback opts.spawn calls allowed during backoff (defaults to maxInFlight). */
  maxSpawnInFlight?: number;
  /** Calls in flight plus waiting; one more is rejected at once. */
  maxQueued?: number;
  /** Unreplied full-timeout written calls allowed on one port before dropping it with backoff (clamped to 1..maxQueued). */
  maxTombstones?: number;
  callTimeoutMs?: number;
  /** Wait after the k-th consecutive failed connection (a disconnect before its first reply), the last entry repeating. */
  backoff?: number[];
  now?: () => number;
}

/** Ops answered from the bank file at once. Anything else (draft, jobFind, jobMark, jobsIngest,
 *  jobStart, jobResult, resumeOpen, resumeOpenData, unknown) runs per message so it cannot hold up the
 *  serial host's bank ops, and so the caller's deadline is not clamped to callTimeoutMs.
 *  resumeOpen is excluded on purpose: the host then calls NSWorkspace.open, which can stall until the
 *  port's own timeout and would block every bank call queued behind it. similar is excluded for the
 *  same reason (it runs `vani answers similar`, seconds not milliseconds) and because the per-message spawn
 *  keeps the caller's 10 s. jobStart and jobResult are excluded so a cold host gets the caller's 15 s
 *  (background.ts NATIVE_OP_BUDGET_MS):
 *  the agent returns as soon as the job is queued, and the slow part is the hop, not the model. */
const PORT_OPS = new Set([
  "ping", "get", "getChunk", "put", "patch", "log", "fillReport", "submitReport",
  "resumePut", "resumeGet", "resumeInfo", "resumeDelete", "resumeRecent", "resumeUseRecent",
  "coverGet", "coverInfo",
]);
/** Ops that change nothing, so running one twice is harmless. resumeOpen is absent with resumeOpenData:
 *  opening Preview twice is not harmless, and resumeOpenData carries the PDF. */
const READ_ONLY_OPS = new Set(["ping", "get", "getChunk", "resumeGet", "resumeInfo", "resumeRecent", "coverGet", "coverInfo"]);

interface Pending {
  msg: object;
  resolve: (reply: unknown) => void;
  reject: (err: Error) => void;
  timer: ReturnType<typeof setTimeout>;
  limit: number;
  deadlineAt: number;
  /** True when the call used the full callTimeoutMs budget (not a shorter caller deadline). */
  fullTimeout: boolean;
  settled?: boolean;
  /** Set when a written call times out. The slot stays in FIFO order so its reply is not delivered later. */
  tombstone?: boolean;
  /** When the call was written to the port (opts.now). */
  writtenAt?: number;
  /** A short-deadline tombstone still unreplied after the port's full callTimeoutMs since it was written:
   *  the host is as unresponsive as for a full-timeout call, so it now counts toward abandonment. */
  overdue?: boolean;
}

interface Connection {
  port: NativePort;
  inFlight: Pending[];
  replied: boolean;
}

function isNotify(x: unknown): boolean {
  return typeof x === "object" && x !== null && !Array.isArray(x) && "notify" in x;
}

function lastErrorMessage(): string | undefined {
  return typeof chrome === "undefined" ? undefined : chrome.runtime?.lastError?.message;
}

export function createPortTransport(opts: PortTransportOptions): Transport & { close(): void } {
  const maxInFlight = opts.maxInFlight ?? 4;
  const rawMaxSpawnInFlight = opts.maxSpawnInFlight;
  const maxSpawnInFlight = Math.max(
    1,
    typeof rawMaxSpawnInFlight === "number" && Number.isFinite(rawMaxSpawnInFlight)
      ? Math.floor(rawMaxSpawnInFlight)
      : maxInFlight,
  );
  const maxQueued = opts.maxQueued ?? 64;
  const rawMaxTombstones = opts.maxTombstones;
  const maxTombstones = Math.max(
    1,
    Math.min(
      maxQueued,
      typeof rawMaxTombstones === "number" && Number.isFinite(rawMaxTombstones)
        ? Math.floor(rawMaxTombstones)
        : 4,
    ),
  );
  const maxTotalInFlight = Math.min(maxQueued, maxInFlight + maxTombstones);
  const callTimeoutMs = opts.callTimeoutMs ?? 5_000;
  const backoff = opts.backoff ?? [1_000, 2_000, 4_000, 8_000, 16_000, 30_000];
  const now = opts.now ?? Date.now;

  /** A passed deadline shorter than the port's own bound. Anything else (omitted, longer, or not a
   *  finite non-negative number) stays at callTimeoutMs. Short ops do not take a caller's longer budget. */
  function callDeadline(timeoutMs: number | undefined): number {
    if (typeof timeoutMs !== "number" || !Number.isFinite(timeoutMs) || timeoutMs < 0 || timeoutMs >= callTimeoutMs) {
      return callTimeoutMs;
    }
    return timeoutMs;
  }

  let conn: Connection | null = null;
  const queue: Pending[] = [];
  const spawnQueue: Pending[] = [];
  const spawning = new Set<Pending>();
  let pumpingSpawn = false;
  let failures = 0;
  let retryAt = 0;
  let closed = false;

  function totalPending(): number {
    return queue.length + (conn?.inFlight.length ?? 0) + spawnQueue.length + spawning.size;
  }

  /** A connection failed before it ever answered: wait before trusting the port again. */
  function failedConnect() {
    failures++;
    retryAt = now() + (backoff[Math.min(failures, backoff.length) - 1] ?? 0);
  }

  function rejectAll(err: (p: Pending) => Error, extra: Pending[]) {
    for (const p of [...extra, ...queue.splice(0)]) {
      clearTimeout(p.timer);
      if (p.tombstone || p.settled) continue;
      p.settled = true;
      p.reject(err(p));
    }
  }

  /** Drop the connection and fail everything pending on it. */
  function poison(c: Connection, kind: PortFailure, message: string) {
    if (conn === c) conn = null;
    try { c.port.disconnect(); } catch { /* already gone */ }
    const stranded = c.inFlight.splice(0);
    rejectAll(() => new PortError(message, kind), stranded);
  }

  /** Calls still waiting on the host. A tombstone is only a discarded-reply slot, so it does not hold the window. */
  function liveInFlight(c: Connection): number {
    let n = 0;
    for (const p of c.inFlight) if (!p.tombstone) n++;
    return n;
  }

  /** Unreplied calls that had the port's full budget count toward port abandonment: full-timeout calls when they
   *  time out, and short-deadline calls once callTimeoutMs has passed since they were written (overdue). A short
   *  caller deadline alone does not tear down a healthy port, but its slot cannot hold the reply window forever. */
  function tombstoneCount(c: Connection): number {
    let n = 0;
    for (const p of c.inFlight) if (p.tombstone && (p.fullTimeout || p.overdue)) n++;
    return n;
  }

  /** The recovery deadline of a short-deadline tombstone: when the port's full budget since the write passes with
   *  no reply, the slot counts as unreplied, so a window full of them still reaches abandonment and reconnects. */
  function watchShortTombstone(c: Connection, p: Pending) {
    const since = now() - (p.writtenAt ?? now());
    const wait = Math.min(callTimeoutMs, Math.max(0, callTimeoutMs - since));
    p.timer = setTimeout(() => {
      if (conn !== c || !c.inFlight.includes(p)) return; // replied, abandoned, or closed meanwhile
      p.overdue = true;
      if (tombstoneCount(c) >= maxTombstones) {
        abandonUnreplied(c);
        pump();
      }
    }, wait);
  }

  /** Too many written timeouts went unreplied. Drop the port, engage backoff, and reject any live
   *  in-flight calls with "disconnect" so read-only ops retry via opts.spawn and callers never hang. */
  function abandonUnreplied(c: Connection) {
    if (conn === c) conn = null;
    failedConnect();
    const stranded = c.inFlight.splice(0);
    try { c.port.disconnect(); } catch { /* already gone */ }
    for (const p of stranded) {
      clearTimeout(p.timer);
      if (!p.tombstone && !p.settled) {
        p.settled = true;
        p.reject(new PortError("native port disconnected after unreplied timeouts", "disconnect"));
      }
    }
  }

  function settleSpawn(p: Pending, fn: () => void) {
    if (p.settled) return;
    p.settled = true;
    spawning.delete(p);
    clearTimeout(p.timer);
    fn();
    pumpSpawn();
  }

  function pumpSpawn() {
    if (pumpingSpawn) return;
    pumpingSpawn = true;
    try {
      while (spawnQueue.length > 0 && spawning.size < maxSpawnInFlight) {
        const p = spawnQueue.shift()!;
        if (p.settled) continue;
        const remaining = p.deadlineAt - now();
        if (remaining <= 0) {
          clearTimeout(p.timer);
          p.settled = true;
          p.reject(new PortError(`native call timed out after ${p.limit} ms`, "timeout"));
          continue;
        }
        spawning.add(p);
        let prom: Promise<unknown>;
        try {
          prom = opts.spawn(p.msg, remaining);
        } catch (e) {
          if (!p.settled) {
            p.settled = true;
            spawning.delete(p);
            clearTimeout(p.timer);
            p.reject(e instanceof Error ? e : new Error(String(e)));
          }
          continue;
        }
        prom.then(
          v => settleSpawn(p, () => p.resolve(v)),
          e => settleSpawn(p, () => p.reject(e)),
        );
      }
    } finally {
      pumpingSpawn = false;
    }
  }

  function drainToSpawn() {
    while (queue.length > 0) {
      const p = queue.shift()!;
      if (p.settled) continue;
      if (p.deadlineAt <= now()) {
        clearTimeout(p.timer);
        p.settled = true;
        p.reject(new PortError(`native call timed out after ${p.limit} ms`, "timeout"));
        continue;
      }
      spawnQueue.push(p);
    }
    pumpSpawn();
  }

  function open(): Connection {
    const port = opts.connect();
    const c: Connection = { port, inFlight: [], replied: false };
    port.onMessage.addListener(msg => {
      if (conn !== c) return; // a frame from a port we already gave up on
      if (isNotify(msg)) return; // reserved for a push; it is not a reply and takes no FIFO slot
      const head = c.inFlight.shift();
      if (!head) { poison(c, "protocol", "native host sent a reply nobody asked for"); return; }
      clearTimeout(head.timer);
      c.replied = true;
      failures = 0;
      if (head.tombstone || head.settled) { pump(); return; } // the reply belongs to a call that already timed out
      head.settled = true;
      head.resolve(msg);
      pump();
    });
    port.onDisconnect.addListener(() => {
      if (conn !== c) return;
      if (!c.replied) failedConnect();
      poison(c, "disconnect", lastErrorMessage() ?? "native host disconnected");
    });
    return c;
  }

  function pump() {
    while (queue.length > 0) {
      if (!conn) {
        if (failures > 0 && now() < retryAt) {
          drainToSpawn();
          return;
        }
        try { conn = open(); } catch (e) {
          failedConnect();
          rejectAll(() => new PortError(e instanceof Error ? e.message : String(e), "disconnect"), []);
          return;
        }
      }
      if (liveInFlight(conn) >= maxInFlight || conn.inFlight.length >= maxTotalInFlight) return;
      const p = queue.shift()!;
      p.writtenAt = now();
      conn.inFlight.push(p);
      try { conn.port.postMessage(p.msg); } catch (e) {
        poison(conn, "disconnect", e instanceof Error ? e.message : String(e));
        return;
      }
    }
  }

  function makePending(
    msg: object,
    limit: number,
    deadlineAt: number,
    timerMs: number,
    resolve: (reply: unknown) => void,
    reject: (err: Error) => void,
  ): Pending {
    const p: Pending = {
      msg,
      resolve,
      reject,
      limit,
      deadlineAt,
      fullTimeout: limit >= callTimeoutMs,
      timer: setTimeout(() => {
        if (p.settled) return;
        const c = conn;
        const at = c?.inFlight.indexOf(p) ?? -1;
        if (c && at >= 0) {
          // Written. Keep the FIFO slot so the late reply is discarded, not handed to the next caller.
          p.tombstone = true;
          p.settled = true;
          p.reject(new PortError(`native call timed out after ${limit} ms`, "timeout"));
          if (!p.fullTimeout) watchShortTombstone(c, p);
          if (tombstoneCount(c) >= maxTombstones) abandonUnreplied(c);
          pump();
          return;
        }
        const i = queue.indexOf(p);
        if (i >= 0) queue.splice(i, 1); // never written, so nothing can come back for it
        const si = spawnQueue.indexOf(p);
        if (si >= 0) spawnQueue.splice(si, 1);
        const wasSpawning = spawning.delete(p);
        p.settled = true;
        p.reject(new PortError(`native call timed out after ${limit} ms`, "timeout"));
        if (wasSpawning) pumpSpawn();
      }, timerMs),
    };
    return p;
  }

  function enqueue(msg: object, timeoutMs?: number): Promise<unknown> {
    if (closed) return Promise.reject(new PortError("native port closed", "closed"));
    if (totalPending() >= maxQueued) {
      return Promise.reject(new PortError("too many pending native calls", "overflow"));
    }
    const limit = callDeadline(timeoutMs);
    const deadlineAt = now() + limit;
    return new Promise((resolve, reject) => {
      const p = makePending(msg, limit, deadlineAt, limit, resolve, reject);
      queue.push(p);
      pump();
    });
  }

  function enqueueSpawn(msg: object, timeoutMs?: number, deadlineAt?: number): Promise<unknown> {
    if (closed) return Promise.reject(new PortError("native port closed", "closed"));
    if (totalPending() >= maxQueued) {
      return Promise.reject(new PortError("too many pending native calls", "overflow"));
    }
    const limit = callDeadline(timeoutMs);
    const deadline = deadlineAt ?? now() + limit;
    const remaining = deadline - now();
    if (remaining <= 0) {
      return Promise.reject(new PortError(`native call timed out after ${limit} ms`, "timeout"));
    }
    return new Promise((resolve, reject) => {
      const p = makePending(msg, limit, deadline, remaining, resolve, reject);
      spawnQueue.push(p);
      pumpSpawn();
    });
  }

  function attempt(msg: object, op: string, retried: boolean, timeoutMs?: number, deadlineAt?: number): Promise<unknown> {
    // A closed transport sends nothing, not even through spawn while backoff is engaged.
    if (closed) return Promise.reject(new PortError("native port closed", "closed"));
    if (failures > 0 && now() < retryAt) return enqueueSpawn(msg, timeoutMs, deadlineAt);
    const limit = callDeadline(timeoutMs);
    const deadline = deadlineAt ?? now() + limit;
    return enqueue(msg, timeoutMs).catch(e => {
      if (!retried && e instanceof PortError && e.kind === "disconnect" && READ_ONLY_OPS.has(op)) {
        // The retry gets what is left of the caller's deadline, never a fresh one.
        const left = deadline - now();
        if (left <= 0) throw new PortError(`native call timed out after ${limit} ms`, "timeout");
        return attempt(msg, op, true, left, deadline);
      }
      throw e;
    });
  }

  const transport = ((msg: object, timeoutMs?: number) => {
    const op = (msg as { op?: unknown }).op;
    if (typeof op !== "string" || !PORT_OPS.has(op)) return opts.spawn(msg, timeoutMs);
    return attempt(msg, op, false, timeoutMs);
  }) as Transport & { close(): void };

  transport.close = () => {
    closed = true;
    if (conn) poison(conn, "closed", "native port closed");
    const drained = [...spawning, ...spawnQueue.splice(0)];
    spawning.clear();
    rejectAll(() => new PortError("native port closed", "closed"), drained);
  };
  return transport;
}
