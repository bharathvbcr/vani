// Long-lived per-frame runtime port sessions between content scripts and the background worker.
//
// Each content script opens a named chrome.runtime.connect port ("vani-frame") on startup and
// reconnects with bounded backoff when an MV3 service worker restarts or after BFCache restore.
// The background indexes live ports by (tabId, frameId), multiplexes all ToContent requests with
// correlation IDs, and treats port.onDisconnect as a structural transport disconnect rather than
// matching browser-specific error strings.
import { isRecord } from "./guards";
import { type ToContent, isPageKind, senderContext } from "./messages";

/** Named runtime port opened by each content script frame. */
export const FRAME_PORT_NAME = "vani-frame";

/** Thrown when a frame's port disconnects while a request is in flight (structural transport failure). */
export class FrameDisconnectError extends Error {
  constructor(message = "frame port disconnected") {
    super(message);
    this.name = "FrameDisconnectError";
  }
}

/** Thrown when a frame has no live port session (not connected, or port died before message delivery). */
export class FrameGoneError extends Error {
  constructor(message = "frame has no live session") {
    super(message);
    this.name = "FrameGoneError";
  }
}

export interface FramePortRequest {
  id: string;
  msg: ToContent;
}

export interface FramePortResponse {
  id: string;
  reply?: unknown;
  error?: string;
}

interface PendingCall {
  resolve: (reply: unknown) => void;
  reject: (err: Error) => void;
  timer?: ReturnType<typeof setTimeout>;
}

interface FrameSession {
  port: chrome.runtime.Port;
  tabId: number;
  frameId: number;
  origin?: string;
  pageURL?: string;
  pending: Map<string, PendingCall>;
  closed: boolean;
}

export interface FramePortBrokerOptions {
  /** Extension root URL for senderContext validation (e.g. chrome.runtime.getURL("")). */
  ownURL?: () => string;
  /** Called when a validated page frame connects a port. */
  onConnect?(tabId: number, frameId: number, origin?: string, pageURL?: string): void;
  /** Called when the current live port for (tabId, frameId) disconnects. */
  onDisconnect?(tabId: number, frameId: number): void;
}

export interface FramePortBroker {
  /** Handle an incoming chrome.runtime.onConnect port. Rejects non-page or wrong-name ports. */
  handleConnect(port: chrome.runtime.Port): boolean;
  /** True when (tabId, frameId) currently has an open port session. */
  has(tabId: number, frameId: number): boolean;
  /** Connected frameIds for a tab, optionally filtered by exact browser-reported origin. */
  list(tabId: number, origin?: string): number[];
  /** Send one ToContent request over the frame's live port with a correlation ID. */
  send(tabId: number, frameId: number, msg: ToContent, cleanupMs?: number): Promise<unknown>;
  /** Wait briefly for at least one frame port of `tabId` to connect (e.g. right after executeScript). */
  waitForTab(tabId: number, maxWaitMs?: number): Promise<boolean>;
  /** Disconnect and remove all sessions for a tab (e.g. on chrome.tabs.onRemoved). */
  disconnectTab(tabId: number): void;
}

const isValidId = (x: unknown): x is number => typeof x === "number" && Number.isInteger(x) && x >= 0;

/**
 * Background-side broker for per-frame chrome.runtime.Port sessions.
 */
export function createFramePortBroker(opts: FramePortBrokerOptions = {}): FramePortBroker {
  const sessions = new Map<number, Map<number, FrameSession>>();
  const tabWaiters = new Map<number, Set<() => void>>();
  let seq = 0;

  function wakeTabWaiters(tabId: number): void {
    const waiters = tabWaiters.get(tabId);
    if (!waiters) return;
    tabWaiters.delete(tabId);
    for (const wake of waiters) wake();
  }

  function rejectPending(session: FrameSession, err: Error): void {
    const entries = [...session.pending.values()];
    session.pending.clear();
    for (const p of entries) {
      if (p.timer !== undefined) clearTimeout(p.timer);
      p.reject(err);
    }
  }

  function safeDisconnect(port: chrome.runtime.Port): void {
    try { port.disconnect(); } catch { /* already closed */ }
  }

  function handleConnect(port: chrome.runtime.Port): boolean {
    if (port.name !== FRAME_PORT_NAME) {
      safeDisconnect(port);
      return false;
    }
    const own = opts.ownURL ? opts.ownURL() : "";
    const ctx = senderContext(port.sender ?? {}, own);
    if (!isPageKind(ctx.kind) || !isValidId(ctx.tabId) || !isValidId(ctx.frameId)) {
      safeDisconnect(port);
      return false;
    }
    const tabId = ctx.tabId;
    const frameId = ctx.frameId;

    let tabMap = sessions.get(tabId);
    if (!tabMap) {
      tabMap = new Map();
      sessions.set(tabId, tabMap);
    }

    // If a previous session exists for this (tabId, frameId), replace it and fail its in-flight calls.
    const prev = tabMap.get(frameId);
    if (prev) {
      prev.closed = true;
      tabMap.delete(frameId);
      rejectPending(prev, new FrameDisconnectError("frame port replaced"));
      safeDisconnect(prev.port);
    }

    const session: FrameSession = {
      port,
      tabId,
      frameId,
      origin: ctx.origin ?? undefined,
      pageURL: ctx.url,
      pending: new Map(),
      closed: false,
    };
    tabMap.set(frameId, session);

    port.onMessage.addListener(raw => {
      if (session.closed || !isRecord(raw) || typeof raw.id !== "string") return;
      const call = session.pending.get(raw.id);
      if (!call) return;
      session.pending.delete(raw.id);
      if (call.timer !== undefined) clearTimeout(call.timer);
      if (!("reply" in raw) && typeof raw.error === "string") {
        call.resolve({ error: raw.error });
      } else {
        call.resolve(raw.reply);
      }
    });

    port.onDisconnect.addListener(() => {
      const wasClosed = session.closed;
      session.closed = true;
      const currentTab = sessions.get(tabId);
      const isCurrent = currentTab?.get(frameId) === session;
      if (isCurrent && currentTab) {
        currentTab.delete(frameId);
        if (currentTab.size === 0) sessions.delete(tabId);
      }
      rejectPending(session, new FrameDisconnectError("frame port disconnected"));
      if (!wasClosed && isCurrent) {
        opts.onDisconnect?.(tabId, frameId);
      }
    });

    opts.onConnect?.(tabId, frameId, session.origin, session.pageURL);
    wakeTabWaiters(tabId);
    return true;
  }

  function has(tabId: number, frameId: number): boolean {
    const s = sessions.get(tabId)?.get(frameId);
    return s !== undefined && !s.closed;
  }

  function list(tabId: number, origin?: string): number[] {
    const tabMap = sessions.get(tabId);
    if (!tabMap) return [];
    const out: number[] = [];
    for (const s of tabMap.values()) {
      if (s.closed) continue;
      if (origin === undefined || s.origin === origin) out.push(s.frameId);
    }
    return out;
  }

  function send(tabId: number, frameId: number, msg: ToContent, cleanupMs?: number): Promise<unknown> {
    const session = sessions.get(tabId)?.get(frameId);
    if (!session || session.closed) {
      return Promise.reject(new FrameGoneError(`frame ${frameId} has no live port`));
    }
    const id = String(++seq);
    return new Promise<unknown>((resolve, reject) => {
      const call: PendingCall = { resolve, reject };
      if (typeof cleanupMs === "number" && Number.isFinite(cleanupMs) && cleanupMs > 0) {
        // Reclaim the pending slot slightly after the caller's bounded timeout so abandoned requests never leak.
        call.timer = setTimeout(() => {
          session.pending.delete(id);
        }, cleanupMs + 1_000);
      }
      session.pending.set(id, call);
      try {
        session.port.postMessage({ id, msg } satisfies FramePortRequest);
      } catch (e) {
        session.pending.delete(id);
        if (call.timer !== undefined) clearTimeout(call.timer);
        reject(new FrameGoneError(e instanceof Error ? e.message : String(e)));
      }
    });
  }

  function waitForTab(tabId: number, maxWaitMs = 500): Promise<boolean> {
    if (list(tabId).length > 0) return Promise.resolve(true);
    return new Promise<boolean>(resolve => {
      let done = false;
      const finish = (found: boolean): void => {
        if (done) return;
        done = true;
        clearTimeout(timer);
        tabWaiters.get(tabId)?.delete(onWake);
        if (tabWaiters.get(tabId)?.size === 0) tabWaiters.delete(tabId);
        resolve(found);
      };
      const onWake = (): void => finish(true);
      let set = tabWaiters.get(tabId);
      if (!set) {
        set = new Set();
        tabWaiters.set(tabId, set);
      }
      set.add(onWake);
      const timer = setTimeout(() => finish(list(tabId).length > 0), maxWaitMs);
    });
  }

  function disconnectTab(tabId: number): void {
    const tabMap = sessions.get(tabId);
    if (!tabMap) return;
    sessions.delete(tabId);
    for (const session of tabMap.values()) {
      const wasClosed = session.closed;
      session.closed = true;
      rejectPending(session, new FrameDisconnectError("tab closed"));
      safeDisconnect(session.port);
      if (!wasClosed) opts.onDisconnect?.(tabId, session.frameId);
    }
  }

  return { handleConnect, has, list, send, waitForTab, disconnectTab };
}

export type ContentPortListener = (
  msg: unknown,
  sender: chrome.runtime.MessageSender,
  sendResponse: (response?: unknown) => void,
) => boolean;

export interface ConnectFramePortOptions {
  /** Override chrome.runtime.connect for tests. */
  connect?: (info: { name: string }) => chrome.runtime.Port;
  /** Override extension-context check for tests. Defaults to checking chrome.runtime?.id. */
  contextAlive?: () => boolean;
  /** Backoff schedule in ms when reconnecting after service worker restarts. */
  backoffMs?: readonly number[];
  /** How long a port must stay open before resetting the reconnect backoff counter. */
  stableMs?: number;
  /** Optional window/document event targets for BFCache pagehide/pageshow and visibilitychange. */
  win?: { addEventListener(type: string, cb: (e: { persisted?: boolean }) => void): void; removeEventListener?(type: string, cb: (e: { persisted?: boolean }) => void): void };
  doc?: { visibilityState?: string; addEventListener(type: string, cb: () => void): void; removeEventListener?(type: string, cb: () => void): void };
}

export interface FramePortClient {
  /** Close the port and stop reconnecting permanently. */
  close(): void;
  /** Trigger an immediate reconnect attempt if currently disconnected and not closed. */
  reconnectNow(): void;
  /** True while a port is currently open. */
  connected(): boolean;
}

const DEFAULT_BACKOFF_MS = [100, 250, 500, 1_000, 2_000, 5_000] as const;

/**
 * Content-script side of the long-lived frame port. Connects on startup, multiplexes
 * incoming correlated requests through `contentListener`, and reconnects after MV3
 * service worker restarts or BFCache restores.
 */
export function connectFramePort(listener: ContentPortListener, opts: ConnectFramePortOptions = {}): FramePortClient {
  const backoff = opts.backoffMs ?? DEFAULT_BACKOFF_MS;
  const stableMs = opts.stableMs ?? 1_000;
  const connectFn = opts.connect ?? ((info: { name: string }) => chrome.runtime.connect(info));
  const isContextAlive = opts.contextAlive ?? (() => typeof chrome !== "undefined" && typeof chrome.runtime?.connect === "function" && chrome.runtime.id !== undefined);

  let port: chrome.runtime.Port | null = null;
  let retryTimer: ReturnType<typeof setTimeout> | undefined;
  let stableTimer: ReturnType<typeof setTimeout> | undefined;
  let attempt = 0;
  let closed = false;
  let frozen = false;

  function clearTimers(): void {
    if (retryTimer !== undefined) { clearTimeout(retryTimer); retryTimer = undefined; }
    if (stableTimer !== undefined) { clearTimeout(stableTimer); stableTimer = undefined; }
  }

  function scheduleReconnect(): void {
    if (closed || frozen || port !== null || retryTimer !== undefined) return;
    if (!isContextAlive()) {
      closed = true;
      return;
    }
    const delay = backoff[Math.min(attempt, backoff.length - 1)] ?? 5_000;
    attempt++;
    retryTimer = setTimeout(() => {
      retryTimer = undefined;
      open();
    }, delay);
  }

  function open(): void {
    if (closed || frozen || port !== null) return;
    if (!isContextAlive()) {
      closed = true;
      return;
    }
    let next: chrome.runtime.Port;
    try {
      next = connectFn({ name: FRAME_PORT_NAME });
    } catch {
      // Extension context invalidated or runtime unavailable; stop spinning if context is gone.
      if (!isContextAlive()) {
        closed = true;
      } else {
        scheduleReconnect();
      }
      return;
    }
    port = next;
    stableTimer = setTimeout(() => {
      stableTimer = undefined;
      if (port === next) attempt = 0;
    }, stableMs);

    next.onMessage.addListener(raw => {
      if (port !== next || !isRecord(raw) || typeof raw.id !== "string") return;
      const id = raw.id;
      let replied = false;
      const sendResponse = (reply?: unknown): void => {
        if (replied) return;
        replied = true;
        if (port !== next) return;
        try {
          next.postMessage({ id, reply } satisfies FramePortResponse);
        } catch {
          /* port closed while handling */
        }
      };
      try {
        listener(raw.msg, {}, sendResponse);
      } catch (e) {
        sendResponse({ error: e instanceof Error ? e.message : String(e) });
      }
    });

    next.onDisconnect.addListener(() => {
      if (stableTimer !== undefined) { clearTimeout(stableTimer); stableTimer = undefined; }
      if (port !== next) return;
      port = null;
      scheduleReconnect();
    });
  }

  const win = opts.win ?? (typeof window !== "undefined" ? window : undefined);
  const doc = opts.doc ?? (typeof document !== "undefined" ? document : undefined);

  const onPageHide = (e: { persisted?: boolean }): void => {
    clearTimers();
    if (e?.persisted === true) {
      // Entering BFCache: disconnect cleanly and wait for pageshow to reconnect.
      frozen = true;
    } else {
      closed = true;
    }
    const current = port;
    port = null;
    if (current) {
      try { current.disconnect(); } catch { /* already closed */ }
    }
  };

  const onPageShow = (): void => {
    if (closed) return;
    frozen = false;
    attempt = 0;
    if (retryTimer !== undefined) { clearTimeout(retryTimer); retryTimer = undefined; }
    open();
  };

  const onVisibilityChange = (): void => {
    if (closed || frozen) return;
    if (doc?.visibilityState === "visible" && port === null) {
      attempt = 0;
      if (retryTimer !== undefined) { clearTimeout(retryTimer); retryTimer = undefined; }
      open();
    }
  };

  win?.addEventListener("pagehide", onPageHide);
  win?.addEventListener("pageshow", onPageShow);
  doc?.addEventListener("visibilitychange", onVisibilityChange);

  open();

  return {
    close(): void {
      closed = true;
      clearTimers();
      win?.removeEventListener?.("pagehide", onPageHide);
      win?.removeEventListener?.("pageshow", onPageShow);
      doc?.removeEventListener?.("visibilitychange", onVisibilityChange);
      const current = port;
      port = null;
      if (current) {
        try { current.disconnect(); } catch { /* already closed */ }
      }
    },
    reconnectNow(): void {
      if (closed) return;
      frozen = false;
      attempt = 0;
      if (retryTimer !== undefined) { clearTimeout(retryTimer); retryTimer = undefined; }
      open();
    },
    connected(): boolean {
      return port !== null;
    },
  };
}
