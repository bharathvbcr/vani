// Minimal frame bootstrap injected at document_idle on matched ATS hosts.
// Same-origin child frames exit immediately without loading content.js; only
// owning frames ask the background worker to inject the full content bundle.
import type { PageToBackground } from "./messages";

export interface BootWindow {
  parent: { document?: unknown } | BootWindow;
  __vaniApply?: boolean;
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
): boolean {
  if (win.__vaniApply || coveredByParent(win)) return false;
  try {
    void Promise.resolve(send({ type: "bootContent" })).catch(() => undefined);
  } catch {
    // Extension context invalidated or frame unloading.
  }
  return true;
}

if (
  typeof window !== "undefined" &&
  typeof chrome !== "undefined" &&
  typeof chrome.runtime?.sendMessage === "function"
) {
  bootContent(window, msg => chrome.runtime.sendMessage(msg));
}
