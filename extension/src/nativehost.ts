// Shared native-messaging host identifier and transport contract.
// Kept side-effect-free so content.js and popup.js can import it without pulling in store.ts or nativeport.ts.

export const NATIVE_HOST = "dev.vbcr.vani_apply";

/** Sends one JSON request to the native host and resolves with its JSON reply; rejects when the host cannot be reached.
 *  `timeoutMs`, when a caller passes it, is that call's deadline only. It is never a field of `msg`. */
export type Transport = (msg: object, timeoutMs?: number) => Promise<unknown>;

/** Controls a single-settlement abortable transport call. */
export interface TransportSettlement {
  resolve(value: unknown): void;
  reject(err: Error): void;
  /** Register a cleanup hook (e.g. port.disconnect()) invoked at most once when the call settles or times out. */
  onCleanup(fn: () => void): void;
}

/**
 * Shared single-settlement deadline and cleanup helper for native transports (`spawnTransport` and `draftTransport`).
 * Enforces one settlement, clears the deadline timer on completion, catches synchronous throws from `start`,
 * and runs any registered cleanup callback at most once (wrapped in try/catch).
 */
export function runAbortableTransport(
  timeoutMs: number | undefined,
  start: (ctl: TransportSettlement) => void,
): Promise<unknown> {
  return new Promise((resolve, reject) => {
    let settled = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let cleanup: (() => void) | undefined;

    const runCleanup = () => {
      const fn = cleanup;
      cleanup = undefined;
      if (fn) {
        try { fn(); } catch { /* already closed */ }
      }
    };

    const finish = (fn: () => void) => {
      if (settled) return;
      settled = true;
      if (timer !== undefined) {
        clearTimeout(timer);
        timer = undefined;
      }
      runCleanup();
      fn();
    };

    const ctl: TransportSettlement = {
      resolve: value => finish(() => resolve(value)),
      reject: err => finish(() => reject(err)),
      onCleanup: fn => {
        if (settled) {
          try { fn(); } catch { /* already closed */ }
          return;
        }
        cleanup = fn;
      },
    };

    if (typeof timeoutMs === "number" && Number.isFinite(timeoutMs) && timeoutMs >= 0) {
      timer = setTimeout(() => finish(() => reject(new Error("timed out"))), timeoutMs);
    }

    try {
      start(ctl);
    } catch (e) {
      ctl.reject(e instanceof Error ? e : new Error(String(e)));
    }
  });
}
