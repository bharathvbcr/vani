// Minimal frame bootstrap injected at document_idle on matched ATS hosts.
// Same-origin child frames exit immediately without loading content.js; only
// owning frames ask the background worker to inject the full content bundle.
import type { PageToBackground } from "./messages";

export interface BootWindow {
  parent: { document?: unknown } | BootWindow;
  document?: unknown;
  __vaniApply?: boolean;
}

/** Attempts at asking the background for content.js (the first plus retries), and the pause between them. */
export const BOOT_ATTEMPTS = 3;
export const BOOT_RETRY_MS = 1000;
/** Monotonic numeric revision in chrome.storage.local bumped when disabledHosts changes. */
export const SETTINGS_REV_KEY = "vaniSettingsRev";

export type StorageChangeListener = (changes: Record<string, unknown>, areaName: string) => void;
export interface BootStorageEvents {
  addListener(cb: StorageChangeListener): void;
  removeListener(cb: StorageChangeListener): void;
}

/** True when the background answered that it injected content.js or declined on purpose (a disabled host). */
function settledReply(r: unknown): boolean {
  return typeof r === "object" && r !== null && (r as { ok?: unknown }).ok === true;
}

/** True when the background declined injection because this host is currently disabled. */
function isDisabledReply(r: unknown): boolean {
  if (!settledReply(r)) return false;
  const o = r as { injected?: unknown; disabled?: unknown };
  return o.injected === false && o.disabled === true;
}

export function coveredByParent(win: BootWindow): boolean {
  if (win.parent === win) return false;
  try {
    return !!win.parent.document;
  } catch {
    return false;
  }
}

export function bootContent(
  win: BootWindow,
  send: (msg: PageToBackground) => unknown,
  retryMs = BOOT_RETRY_MS,
  storage?: BootStorageEvents,
): boolean {
  if (win.__vaniApply || coveredByParent(win)) return false;
  const onChanged = storage ?? (typeof chrome !== "undefined" ? (chrome.storage as { onChanged?: BootStorageEvents } | undefined)?.onChanged : undefined);
  let standby: StorageChangeListener | null = null;
  const detach = (): void => {
    if (!standby) return;
    const fn = standby;
    standby = null;
    try { onChanged?.removeListener(fn); } catch { /* extension context invalidated */ }
  };
  const enterStandby = (): void => {
    if (standby || win.__vaniApply || !onChanged || typeof onChanged.addListener !== "function") return;
    standby = (changes, area) => {
      if (win.__vaniApply) { detach(); return; }
      if (area !== "local" || !changes || !Object.prototype.hasOwnProperty.call(changes, SETTINGS_REV_KEY)) return;
      detach();
      attempt(0);
    };
    try { onChanged.addListener(standby); } catch { standby = null; }
  };
  // A failed injection answers { error } rather than rejecting; either way ask again, a bounded number of times,
  // and say so in the page console when it never loads (the frame then has no Vani listener).
  const attempt = (n: number): void => {
    if (win.__vaniApply) { detach(); return; }
    const retry = (why: string): void => {
      if (n + 1 >= BOOT_ATTEMPTS) {
        console.warn(`Vani Apply could not start on this frame: ${why}`);
        return;
      }
      setTimeout(() => attempt(n + 1), retryMs);
    };
    let reply: Promise<unknown>;
    try {
      reply = Promise.resolve(send({ type: "bootContent" }));
    } catch {
      detach();
      return; // extension context invalidated or frame unloading: nothing can answer
    }
    reply.then(
      r => {
        if (isDisabledReply(r)) { enterStandby(); return; }
        if (settledReply(r)) { detach(); return; }
        retry(typeof r === "object" && r !== null && typeof (r as { error?: unknown }).error === "string" ? String((r as { error: string }).error).slice(0, 200) : "no answer");
      },
      () => retry("the extension did not answer"),
    );
  };
  attempt(0);
  return true;
}

if (
  typeof window !== "undefined" &&
  typeof chrome !== "undefined" &&
  typeof chrome.runtime?.sendMessage === "function"
) {
  bootContent(window, msg => chrome.runtime.sendMessage(msg));
}
