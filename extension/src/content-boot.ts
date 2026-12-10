// Lightweight frame gate (all_frames: true). Same-origin child frames exit immediately
// without parsing or injecting content-core.js; owning frames (top frame or cross-origin
// ATS embed) ask the background worker to inject content-core.js into this frameId only.
declare global {
  interface Window {
    __vaniApply?: boolean;
    __vaniBooted?: boolean;
  }
}

export function coveredByParent(win: Window = window): boolean {
  if (win.parent === win) return false;
  try { return !!win.parent.document; } catch { return false; }
}

export function bootFrame(win: Window = window, send: (msg: { type: "bootContent" }) => Promise<unknown> = m => chrome.runtime.sendMessage(m)): boolean {
  if (win.__vaniApply || win.__vaniBooted || coveredByParent(win)) return false;
  win.__vaniBooted = true;
  void send({ type: "bootContent" }).catch(() => {
    win.__vaniBooted = false;
  });
  return true;
}

if (typeof window !== "undefined" && typeof chrome !== "undefined" && chrome.runtime?.sendMessage) {
  bootFrame();
}
