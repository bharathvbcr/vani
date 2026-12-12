// Submit this page is a separate action from Fill. It is off until the owner
// turns it on, and it clicks at most one final-submit control. It does not
// type a password, a captcha, or an agreement.
import { isFinalSubmit } from "./applied";

export interface SubmitGate {
  /** The popup checkbox. Off is not a click. */
  armed: boolean;
  /** null when auditForm did not run. That is not a pass. */
  missed: number | null;
  /** Labels of controls that match isFinalSubmit. Next, Continue, Save and Review are not in this list. */
  finals: string[];
  /** Fields the extension wrote. held false means the page no longer has that value. */
  writes: { label: string; held: boolean }[];
  /** absent: no required cover-letter file. attached: the used letter is on it. missing: it is not. */
  cover: "absent" | "attached" | "missing";
  /** The previous click did not show a confirmation. A second click is refused. */
  unconfirmed: boolean;
}

export type SubmitDecision =
  | { click: false; code: "off" | "audit" | "controls" | "readback" | "cover" | "unconfirmed"; detail: string }
  | { click: true; label: string };

export function decideSubmit(g: SubmitGate): SubmitDecision {
  if (!g.armed) return { click: false, code: "off", detail: "Submit this page is off." };
  if (g.unconfirmed) return { click: false, code: "unconfirmed", detail: "The last submit was not confirmed, so it will not be clicked again." };
  if (g.missed === null) return { click: false, code: "audit", detail: "The form was not checked, so it was not submitted." };
  if (g.missed > 0) return { click: false, code: "audit", detail: `${g.missed} required field${g.missed === 1 ? " is" : "s are"} still missed.` };
  if (g.finals.length !== 1) {
    const which = g.finals.length === 0 ? "none" : g.finals.join(", ");
    return { click: false, code: "controls", detail: `Expected one submit control, found ${which}.` };
  }
  const bad = g.writes.find(w => !w.held);
  if (bad) return { click: false, code: "readback", detail: `A value Vani wrote is no longer in "${bad.label}".` };
  if (g.cover === "missing") return { click: false, code: "cover", detail: "The required cover letter is not the letter chosen for this job." };
  return { click: true, label: g.finals[0]! };
}

/** Bounded wait for async ATS confirmation after clicking Submit (well below frames.ts FRAME_REPLY_MS). */
export const SUBMIT_CONFIRM_TIMEOUT_MS = 8_000;
const SUBMIT_CONFIRM_POLL_MS = 200;

/** Visible confirmation text. A page that does not say this is unconfirmed, not sent. */
export function looksConfirmed(text: string): boolean {
  return /thank you for (?:your |the )?application|application (?:has been |was )?(?:submitted|received)|we(?:'ve| have) received your application|your application (?:has been |was )?submitted/i.test(text);
}

/** A URL path or hash that names a post-submit confirmation route (only checked after the URL changes). */
export function looksConfirmedUrl(href: string): boolean {
  try {
    const u = new URL(href);
    const target = `${u.pathname}${u.hash}`.toLowerCase();
    return /(?:^|[\/_#-])(confirmation|confirmed|thank-?you|thanks|submitted|application-?(?:received|submitted|complete|completed))(?:$|[\/_#.-])/.test(target);
  } catch {
    return false;
  }
}

/** Whether an element and its ancestors are rendered: no hidden / aria-hidden attribute, no display:none or visibility:hidden. */
function rendered(el: Element): boolean {
  const view = el.ownerDocument?.defaultView;
  for (let n: Element | null = el; n; n = n.parentElement ?? null) {
    if (typeof n.hasAttribute === "function" && n.hasAttribute("hidden")) return false;
    if (typeof n.getAttribute === "function" && n.getAttribute("aria-hidden") === "true") return false;
    const cs = view?.getComputedStyle?.(n);
    if (cs && (cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse")) return false;
  }
  return true;
}

/** Checks document text and ARIA live regions ([role="status"], [role="alert"]) for confirmation text. */
export function hasConfirmationInDom(doc: Document): boolean {
  const bodyText = doc.body?.innerText || doc.body?.textContent || "";
  if (looksConfirmed(bodyText)) return true;
  const live = doc.querySelectorAll?.('[role="status"], [role="alert"]');
  if (live) {
    for (const el of live) {
      // A hidden success template ("<div role=status hidden>Thank you…") is not a confirmation: innerText of an
      // unrendered element still returns its text, so the region's rendered state is checked first.
      if (!rendered(el)) continue;
      const text = (el as HTMLElement).innerText || el.textContent || "";
      if (looksConfirmed(text)) return true;
    }
  }
  return false;
}

export interface WaitConfirmationOptions {
  doc: Document;
  win?: Window;
  startHref: string;
  href?: () => string;
  timeoutMs?: number;
  pollMs?: number;
  MutationObserver?: typeof MutationObserver;
}

/**
 * Observes DOM mutations (body text and ARIA live regions) and SPA URL changes for a bounded
 * window after clicking Submit, resolving true as soon as confirmation appears or false on timeout.
 */
export function waitForSubmitConfirmation(opts: WaitConfirmationOptions): Promise<boolean> {
  const timeoutMs = opts.timeoutMs ?? SUBMIT_CONFIRM_TIMEOUT_MS;
  const pollMs = opts.pollMs ?? SUBMIT_CONFIRM_POLL_MS;
  const getHref = opts.href ?? (() => opts.win?.location?.href ?? (typeof location !== "undefined" ? location.href : opts.startHref));

  const check = (): boolean => {
    if (hasConfirmationInDom(opts.doc)) return true;
    const curHref = getHref();
    return curHref !== opts.startHref && looksConfirmedUrl(curHref);
  };

  if (check()) return Promise.resolve(true);
  if (timeoutMs <= 0) return Promise.resolve(false);

  return new Promise<boolean>(resolve => {
    let settled = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let pollTimer: ReturnType<typeof setInterval> | undefined;
    let observer: MutationObserver | undefined;
    const cleanups: Array<() => void> = [];

    const finish = (confirmed: boolean): void => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      clearInterval(pollTimer);
      observer?.disconnect();
      for (const fn of cleanups) fn();
      resolve(confirmed);
    };

    const onUpdate = (): void => {
      if (check()) finish(true);
    };

    const win = opts.win ?? (typeof window !== "undefined" ? window : undefined);
    const MO = opts.MutationObserver
      ?? (win as unknown as { MutationObserver?: typeof MutationObserver } | undefined)?.MutationObserver
      ?? (typeof MutationObserver !== "undefined" ? MutationObserver : undefined);
    const root = opts.doc.body ?? opts.doc.documentElement ?? opts.doc;
    if (MO && root) {
      try {
        observer = new MO(() => onUpdate());
        observer.observe(root, {
          childList: true,
          subtree: true,
          characterData: true,
          attributes: true,
          attributeFilter: ["role", "aria-live", "hidden", "style", "class"],
        });
      } catch {
        // Fall back to route listeners and polling if the root cannot be observed.
      }
    }

    if (win?.addEventListener) {
      for (const ev of ["popstate", "hashchange"]) {
        win.addEventListener(ev, onUpdate);
        cleanups.push(() => win.removeEventListener?.(ev, onUpdate));
      }
      const nav = (win as unknown as { navigation?: EventTarget }).navigation;
      if (nav?.addEventListener) {
        nav.addEventListener("navigate", onUpdate);
        cleanups.push(() => nav.removeEventListener?.("navigate", onUpdate));
      }
    }

    if (pollMs > 0 && pollMs < timeoutMs) {
      pollTimer = setInterval(onUpdate, pollMs);
    }

    timer = setTimeout(() => {
      finish(check());
    }, timeoutMs);
  });
}

/** Labels this action must not click. isFinalSubmit is false for all of them. */
export function isNotASubmit(label: string): boolean {
  const t = label.replace(/\s+/g, " ").trim();
  return /^(next|continue|save|review)\b/i.test(t) && !isFinalSubmit(t);
}
