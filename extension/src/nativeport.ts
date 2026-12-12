// A persistent native-messaging port for the bank ops. chrome.runtime.sendNativeMessage launches the
// host once per message; one connectNative port keeps one host process for a burst of calls.
//
// Each port message carries a monotonic `reqId`, and in-flight calls are tracked in a Map keyed by
// `reqId`. Replies match their exact call by `reqId`, and late replies for calls that already timed
// out are silently ignored without dropping the port or disturbing live writes. When talking to an
// older host that omits `reqId` on its first reply, the connection falls back to FIFO matching for
// that connection's lifetime. A disconnect or a stray/unsolicited frame poisons the port: it is
// closed, every pending call is rejected, and the next call opens a fresh one. During connection
// backoff, fallback `opts.spawn` calls are bounded by `maxSpawnInFlight` and `maxQueued`, and any
// queued call whose deadline has already elapsed is rejected as a timeout before spawning a process.
import type { Transport } from "./store";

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
  /** Calls in flight plus waiting (port and backoff spawn); one more is rejected at once. */
  maxQueued?: number;
  /** Concurrent fallback `opts.spawn` calls allowed while backing off. */
  maxSpawnInFlight?: number;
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
 *  keeps the caller's 10 s. jobStart and jobResult are excluded so a cold host gets the caller's 10 s:
 *  the agent returns as soon as the job is queued, and the slow part is the hop, not the model. */
const PORT_OPS = new Set([
  "ping", "get", "getChunk", "put", "patch", "log", "fillReport",
  "resumePut", "resumeGet", "resumeInfo", "resumeDelete", "resumeRecent", "resumeUseRecent",
  "coverGet", "coverInfo",
]);
/** Ops that change nothing, so running one twice is harmless. resumeOpen is absent with resumeOpenData:
 *  opening Preview twice is not harmless, and resumeOpenData carries the PDF. */
const READ_ONLY_OPS = new Set(["ping", "get", "getChunk", "resumeGet", "resumeInfo", "resumeRecent", "coverGet", "coverInfo"]);

const MAX_TIMED_OUT_IDS = 1024;

interface Pending {
  reqId: string;
  msg: object;
  resolve: (reply: unknown) => void;
  reject: (err: Error) => void;
  timer: ReturnType<typeof setTimeout>;
  limit: number;
  deadlineAt: number;
  settled?: boolean;
}

interface Connection {
  port: NativePort;
  inFlight: Map<string, Pending>;
  /** Request IDs written to this connection that already timed out; late replies with these IDs are ignored. */
  timedOutIds: Set<string>;
  replied: boolean;
  /** Detected on the first non-notify reply: true if host echoes reqId, false for legacy FIFO-only hosts. */
  usesReqId: boolean | null;
  /** FIFO order kept only until usesReqId is known to be true (used for legacy host fallback). */
  legacyFifo: Pending[];
}

function isNotify(x: unknown): boolean {
  return typeof x === "object" && x !== null && !Array.isArray(x) && "notify" in x;
}

function replyReqId(x: unknown): string | undefined {
  if (typeof x !== "object" || x === null || Array.isArray(x)) return undefined;
  const id = (x as { reqId?: unknown }).reqId;
  return typeof id === "string" && id.length > 0 ? id : undefined;
}

function lastErrorMessage(): string | undefined {
  return typeof chrome === "undefined" ? undefined : chrome.runtime?.lastError?.message;
}

function positiveBound(raw: number | undefined, fallback: number, max?: number): number {
  const n = typeof raw === "number" && Number.isFinite(raw) ? Math.floor(raw) : fallback;
  const clamped = Math.max(1, n);
  return max === undefined ? clamped : Math.min(max, clamped);
}

export function createPortTransport(opts: PortTransportOptions): Transport & { close(): void } {
  const maxInFlight = positiveBound(opts.maxInFlight, 4);
  const maxQueued = positiveBound(opts.maxQueued, 64);
  const maxSpawnInFlight = positiveBound(opts.maxSpawnInFlight, 4, maxQueued);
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

  let nextReqId = 1;
  let conn: Connection | null = null;
  const queue: Pending[] = [];
  const spawnQueue: Pending[] = [];
  const spawning = new Set<Pending>();
  let activeSpawns = 0;
  let failures = 0;
  let retryAt = 0;
  let closed = false;

  function pendingCount(): number {
    return queue.length + (conn?.inFlight.size ?? 0) + spawnQueue.length + spawning.size;
  }

  /** A connection failed before it ever answered: wait before trusting the port again. */
  function failedConnect() {
    failures++;
    retryAt = now() + (backoff[Math.min(failures, backoff.length) - 1] ?? 0);
  }

  function rejectAll(err: (p: Pending) => Error, extra: Pending[]) {
    for (const p of [...extra, ...queue.splice(0)]) {
      clearTimeout(p.timer);
      if (p.settled) continue;
      p.settled = true;
      p.reject(err(p));
    }
  }

  /** Drop the connection and fail everything pending on it. */
  function poison(c: Connection, kind: PortFailure, message: string) {
    if (conn === c) conn = null;
    try { c.port.disconnect(); } catch { /* already gone */ }
    const stranded = [...c.inFlight.values()];
    c.inFlight.clear();
    c.timedOutIds.clear();
    c.legacyFifo.length = 0;
    rejectAll(() => new PortError(message, kind), stranded);
  }

  function rememberTimedOut(c: Connection, reqId: string) {
    c.timedOutIds.add(reqId);
    if (c.timedOutIds.size > MAX_TIMED_OUT_IDS) {
      const oldest = c.timedOutIds.values().next().value;
      if (oldest !== undefined) c.timedOutIds.delete(oldest);
    }
  }

  function settleSpawn(p: Pending, fn: () => void) {
    if (p.settled) return;
    p.settled = true;
    spawning.delete(p);
    clearTimeout(p.timer);
    fn();
  }

  function pumpSpawn() {
    while (!closed && activeSpawns < maxSpawnInFlight && spawnQueue.length > 0) {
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
      activeSpawns++;
      let prom: Promise<unknown>;
      try {
        prom = opts.spawn(p.msg, remaining);
      } catch (e) {
        activeSpawns--;
        settleSpawn(p, () => p.reject(e instanceof Error ? e : new Error(String(e))));
        continue;
      }
      prom.then(
        v => {
          activeSpawns--;
          settleSpawn(p, () => p.resolve(v));
          pumpSpawn();
        },
        e => {
          activeSpawns--;
          settleSpawn(p, () => p.reject(e));
          pumpSpawn();
        },
      );
    }
  }

  function drainToSpawn() {
    while (queue.length > 0) {
      const p = queue.shift()!;
      if (p.settled) continue;
      spawnQueue.push(p);
    }
    pumpSpawn();
  }

  function enqueueSpawn(msg: object, timeoutMs?: number, existingDeadlineAt?: number): Promise<unknown> {
    if (closed) return Promise.reject(new PortError("native port closed", "closed"));
    const limit = callDeadline(timeoutMs);
    const deadlineAt = existingDeadlineAt ?? now() + limit;
    const remaining = deadlineAt - now();
    if (remaining <= 0) {
      return Promise.reject(new PortError(`native call timed out after ${limit} ms`, "timeout"));
    }
    if (pendingCount() >= maxQueued) {
      return Promise.reject(new PortError("too many pending native calls", "overflow"));
    }
    const reqId = String(nextReqId++);
    return new Promise((resolve, reject) => {
      const p: Pending = {
        reqId, msg, resolve, reject, limit, deadlineAt,
        timer: setTimeout(() => {
          if (p.settled) return;
          const i = spawnQueue.indexOf(p);
          if (i >= 0) spawnQueue.splice(i, 1);
          spawning.delete(p);
          p.settled = true;
          p.reject(new PortError(`native call timed out after ${limit} ms`, "timeout"));
        }, remaining),
      };
      spawnQueue.push(p);
      pumpSpawn();
    });
  }

  function open(): Connection {
    const port = opts.connect();
    const c: Connection = {
      port,
      inFlight: new Map(),
      timedOutIds: new Set(),
      replied: false,
      usesReqId: null,
      legacyFifo: [],
    };
    port.onMessage.addListener(msg => {
      if (conn !== c) return; // a frame from a port we already gave up on
      if (isNotify(msg)) return; // reserved for a push; it is not a reply and takes no slot
      const id = replyReqId(msg);
      if (id !== undefined) {
        if (c.usesReqId === null) {
          c.usesReqId = true;
          c.legacyFifo.length = 0;
        }
        const match = c.inFlight.get(id);
        if (match) {
          c.inFlight.delete(id);
          clearTimeout(match.timer);
          c.replied = true;
          failures = 0;
          if (!match.settled) {
            match.settled = true;
            match.resolve(msg);
          }
          pump();
          return;
        }
        if (c.timedOutIds.delete(id)) {
          // Late reply for a call that already timed out: ignore without dropping the port.
          c.replied = true;
          failures = 0;
          pump();
          return;
        }
        poison(c, "protocol", "native host sent a reply nobody asked for");
        return;
      }

      // No reqId in reply: fall back to FIFO matching only for legacy hosts that omitted reqId on their first reply.
      if (c.usesReqId === null) c.usesReqId = false;
      if (c.usesReqId === false) {
        const head = c.legacyFifo.shift();
        if (!head) { poison(c, "protocol", "native host sent a reply nobody asked for"); return; }
        c.inFlight.delete(head.reqId);
        c.timedOutIds.delete(head.reqId);
        clearTimeout(head.timer);
        c.replied = true;
        failures = 0;
        if (head.settled) { pump(); return; } // late reply for a timed-out call on a legacy host
        head.settled = true;
        head.resolve(msg);
        pump();
        return;
      }

      poison(c, "protocol", "native host sent a reply nobody asked for");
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
      if (conn.inFlight.size >= maxInFlight) return;
      const p = queue.shift()!;
      if (p.settled) continue;
      conn.inFlight.set(p.reqId, p);
      if (conn.usesReqId !== true) conn.legacyFifo.push(p);
      try { conn.port.postMessage({ ...p.msg, reqId: p.reqId }); } catch (e) {
        poison(conn, "disconnect", e instanceof Error ? e.message : String(e));
        return;
      }
    }
  }

  function enqueue(msg: object, timeoutMs?: number): Promise<unknown> {
    if (closed) return Promise.reject(new PortError("native port closed", "closed"));
    if (pendingCount() >= maxQueued) {
      return Promise.reject(new PortError("too many pending native calls", "overflow"));
    }
    const limit = callDeadline(timeoutMs);
    const deadlineAt = now() + limit;
    const reqId = String(nextReqId++);
    return new Promise((resolve, reject) => {
      const p: Pending = {
        reqId, msg, resolve, reject, limit, deadlineAt,
        timer: setTimeout(() => {
          if (p.settled) return;
          const c = conn;
          if (c && c.inFlight.delete(p.reqId)) {
            // Written. Record its reqId so any late reply is silently ignored without dropping the port.
            rememberTimedOut(c, p.reqId);
            p.settled = true;
            p.reject(new PortError(`native call timed out after ${limit} ms`, "timeout"));
            pump();
            return;
          }
          const i = queue.indexOf(p);
          if (i >= 0) queue.splice(i, 1); // never written, so nothing can come back for it
          const si = spawnQueue.indexOf(p);
          if (si >= 0) spawnQueue.splice(si, 1);
          spawning.delete(p);
          p.settled = true;
          p.reject(new PortError(`native call timed out after ${limit} ms`, "timeout"));
        }, limit),
      };
      queue.push(p);
      pump();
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
    const drained = [...spawnQueue.splice(0), ...spawning];
    spawning.clear();
    rejectAll(() => new PortError("native port closed", "closed"), drained);
  };
  return transport;
}
