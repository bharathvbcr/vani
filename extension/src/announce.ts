// Shared visually-hidden polite live-region announcer for extension surfaces (popup.html, picker.html).
// Uses an always-mounted .sr-only status container so toggling `hidden` on visual banners never drops
// NVDA/VoiceOver announcements, and clears + re-inserts on the next animation frame so identical
// repeated messages still announce.

export const LIVE_ANNOUNCER_ID = "live-announcer";

export interface LiveAnnouncerTarget {
  textContent: string | null;
}

export interface LiveAnnouncerDocument {
  getElementById(id: string): LiveAnnouncerTarget | null;
}

const pendingFrames = new WeakMap<object, number>();

function resolveTarget(
  target?: LiveAnnouncerTarget | LiveAnnouncerDocument | null,
): LiveAnnouncerTarget | null {
  if (target) {
    if ("getElementById" in target && typeof target.getElementById === "function") {
      return target.getElementById(LIVE_ANNOUNCER_ID);
    }
    return target as LiveAnnouncerTarget;
  }
  if (typeof document !== "undefined" && typeof document.getElementById === "function") {
    return document.getElementById(LIVE_ANNOUNCER_ID);
  }
  return null;
}

/**
 * Announces a polite status message through the always-mounted `.sr-only` live region.
 * Repeated identical messages clear and re-insert on the next animation frame (with a
 * synchronous fallback when `requestAnimationFrame` is unavailable in unit tests).
 */
export function announce(
  message: string,
  target?: LiveAnnouncerTarget | LiveAnnouncerDocument | null,
): void {
  const msg = message.trim();
  if (!msg) return;
  const el = resolveTarget(target);
  if (!el) return;

  const prevFrame = pendingFrames.get(el);
  if (prevFrame !== undefined) {
    pendingFrames.delete(el);
    if (typeof cancelAnimationFrame === "function") {
      cancelAnimationFrame(prevFrame);
    }
  }

  if (el.textContent === msg) {
    el.textContent = "";
    if (typeof requestAnimationFrame === "function") {
      const frame = requestAnimationFrame(() => {
        pendingFrames.delete(el);
        el.textContent = msg;
      });
      pendingFrames.set(el, frame);
    } else {
      el.textContent = msg;
    }
  } else {
    el.textContent = msg;
  }
}
