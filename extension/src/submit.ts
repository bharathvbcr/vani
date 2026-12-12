// Submit this page is a separate action from Fill. It is off until the owner
// turns it on, and it clicks at most one final-submit control. It does not
// type a password, a captcha, or an agreement.
import { isFinalSubmit } from "./applied";
import { createLock } from "./guards";
import { collectSameOriginDocuments, visibleText } from "./iframes";

/** How long runTabSubmit waits for a post-redirect load before checking confirmation. Strictly shorter than SUBMIT_PENDING_TTL_MS. */
export const SUBMIT_REDIRECT_WAIT_MS = 10_000;
/** How long a pending or unconfirmed submit record stays live before expiring automatically. */
export const SUBMIT_PENDING_TTL_MS = 15_000;
/** Bounded number of tabs kept in the submit tracker's session table. */
export const MAX_SUBMIT_RECORDS = 32;
/** How long submitThisPage waits on the same document for async XHR confirmation text. */
export const CONFIRM_WAIT_MS = 4_000;
/** How long checkConfirm waits on a post-redirect document for client-rendered confirmation text. */
export const POST_REDIRECT_CONFIRM_WAIT_MS = 2_500;

export type SubmitStatus = "pending" | "unconfirmed";

export interface SubmitRecord {
  status: SubmitStatus;
  /** The frame or page URL where the submit click was initiated. */
  url: string;
  /** The tab's top-level URL when the submit click was initiated, if known. */
  tabURL?: string;
  /** The frameId where the submit click was initiated, if known. */
  frameId?: number;
  /** Epoch ms when the redirect wait window ends (strictly before `expires` so slow redirects still transition to `unconfirmed`). */
  waitUntil?: number;
  /** Epoch ms when this record expires so a restarted MV3 worker never leaves a tab locked. */
  expires: number;
}

export interface SubmitStore {
  load(): Promise<Record<string, SubmitRecord>>;
  save(records: Record<string, SubmitRecord>): Promise<void>;
}

export interface SubmitTrackerDeps {
  now?(): number;
  ttlMs?: number;
  waitMs?: number;
  store?: SubmitStore;
}

export type SubmitBeginReply =
  | { ok: true }
  | { ok: false; code: "pending" | "unconfirmed"; detail: string; expires: number }
  | { ok: false; code: "bad_request"; detail: string };

export interface SubmitTracker {
  /** Record a pending submit for `tabId` before clicking the submit control; refuses duplicate clicks while live. */
  begin(tabId: number | undefined, url: string, tabURL?: string, frameId?: number): Promise<SubmitBeginReply>;
  /** Current live record for `tabId`, or null when absent or expired. */
  get(tabId: number | undefined): Promise<SubmitRecord | null>;
  /** Transition the tab's record to unconfirmed with a bounded TTL so duplicate clicks remain blocked until cleared or expired. */
  markUnconfirmed(tabId: number | undefined, url?: string, tabURL?: string, frameId?: number): Promise<void>;
  /** Atomically clear and return the tab's live record once confirmation is detected. */
  confirm(tabId: number | undefined): Promise<SubmitRecord | null>;
  /** Clear any record for `tabId` (navigated to another posting, or closed the tab). With `onlyUnconfirmed`
   *  (a field edit), a pending record is kept: an edit in one frame must not lift another frame's in-flight lock. */
  clear(tabId: number | undefined, opts?: { onlyUnconfirmed?: boolean }): Promise<void>;
}

/**
 * Per-tab pending/unconfirmed submit state, modeled on applied.ts createBroker().
 * Backed by chrome.storage.session when available so full-page redirects and service worker restarts
 * preserve the lock while always expiring cleanly after `ttlMs`.
 */
export function createSubmitTracker(d: SubmitTrackerDeps = {}): SubmitTracker {
  const now = d.now ?? Date.now;
  const ttlMs = d.ttlMs ?? SUBMIT_PENDING_TTL_MS;
  const waitMs = d.waitMs !== undefined
    ? Math.max(0, Math.min(d.waitMs, ttlMs))
    : Math.min(SUBMIT_REDIRECT_WAIT_MS, Math.floor((ttlMs * 2) / 3));
  let memory: Record<string, SubmitRecord> = {};
  const store: SubmitStore = d.store ?? { load: async () => memory, save: async v => { memory = v; } };
  let cache: Record<string, SubmitRecord> = {};
  /** True while the last save failed: the store then lags this worker's state, so reads serve the cache. */
  let unsaved = false;
  const locked = createLock();

  const slot = (tabId: number | undefined): string | null =>
    tabId === undefined || !Number.isInteger(tabId) || tabId < 0 ? null : String(tabId);
  const validFrameId = (frameId: number | undefined): number | undefined =>
    frameId !== undefined && Number.isInteger(frameId) && frameId >= 0 ? frameId : undefined;

  async function read(): Promise<Record<string, SubmitRecord>> {
    let m: Record<string, SubmitRecord>;
    if (unsaved) m = cache;
    else {
      try { m = await store.load(); } catch { m = cache; }
    }
    const live: Record<string, SubmitRecord> = {};
    const t = now();
    for (const [k, e] of Object.entries(m ?? {})) {
      if (
        e &&
        (e.status === "pending" || e.status === "unconfirmed") &&
        typeof e.url === "string" &&
        typeof e.expires === "number" &&
        e.expires > t
      ) {
        live[k] = e;
      }
    }
    return live;
  }

  async function write(m: Record<string, SubmitRecord>): Promise<void> {
    const keep = Object.entries(m)
      .sort((a, b) => {
        const rankA = a[1].status === "pending" ? 1 : 0;
        const rankB = b[1].status === "pending" ? 1 : 0;
        if (rankA !== rankB) return rankB - rankA;
        return b[1].expires - a[1].expires;
      })
      .slice(0, MAX_SUBMIT_RECORDS);
    cache = Object.fromEntries(keep);
    try {
      await store.save(cache);
      unsaved = false;
    } catch {
      unsaved = true; // the in-memory copy serves this worker's reads until a save succeeds
    }
  }

  return {
    async begin(tabId, url, tabURL, frameId) {
      const k = slot(tabId);
      if (k === null) return { ok: false, code: "bad_request", detail: "No tab for submit." };
      return locked(async () => {
        const m = await read();
        const existing = m[k];
        if (existing) {
          return {
            ok: false as const,
            code: existing.status,
            expires: existing.expires,
            detail: existing.status === "pending"
              ? "A submit is already in progress on this tab, so it will not be clicked again."
              : "The last submit was not confirmed, so it will not be clicked again.",
          };
        }
        const t = now();
        const fid = validFrameId(frameId);
        m[k] = {
          status: "pending",
          url,
          ...(tabURL ? { tabURL } : {}),
          ...(fid !== undefined ? { frameId: fid } : {}),
          waitUntil: t + waitMs,
          expires: t + ttlMs,
        };
        await write(m);
        return { ok: true as const };
      });
    },
    async get(tabId) {
      const k = slot(tabId);
      if (k === null) return null;
      return locked(async () => (await read())[k] ?? null);
    },
    async markUnconfirmed(tabId, url, tabURL, frameId) {
      const k = slot(tabId);
      if (k === null) return;
      await locked(async () => {
        const m = await read();
        const prev = m[k];
        const fid = validFrameId(frameId) ?? validFrameId(prev?.frameId);
        m[k] = {
          status: "unconfirmed",
          url: url ?? prev?.url ?? "",
          ...(tabURL ?? prev?.tabURL ? { tabURL: tabURL ?? prev?.tabURL } : {}),
          ...(fid !== undefined ? { frameId: fid } : {}),
          expires: now() + ttlMs,
        };
        await write(m);
      });
    },
    async confirm(tabId) {
      const k = slot(tabId);
      if (k === null) return null;
      return locked(async () => {
        const m = await read();
        const prev = m[k] ?? null;
        if (prev) {
          delete m[k];
          await write(m);
        }
        return prev;
      });
    },
    async clear(tabId, opts) {
      const k = slot(tabId);
      if (k === null) return;
      await locked(async () => {
        const m = await read();
        if (k in m && !(opts?.onlyUnconfirmed && m[k]!.status === "pending")) {
          delete m[k];
          await write(m);
        }
      });
    },
  };
}

/** Visible body text of a document, safely read even in minimal fake DOMs. */
function documentText(doc: Document): string {
  return visibleText(doc.body);
}

/**
 * Check immediately and then observe DOM mutations for up to `timeoutMs` for visible
 * confirmation text (handles both synchronous updates and async XHR responses).
 */
export function waitForConfirmation(
  doc: Document,
  timeoutMs = CONFIRM_WAIT_MS,
  opts?: { pollMs?: number },
): Promise<boolean> {
  if (looksConfirmed(documentText(doc))) return Promise.resolve(true);
  if (timeoutMs <= 0) return Promise.resolve(false);
  return new Promise<boolean>(resolve => {
    let settled = false;
    let observer: MutationObserver | undefined;
    let poll: ReturnType<typeof setInterval> | undefined;
    const finish = (confirmed: boolean): void => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      if (poll !== undefined) clearInterval(poll);
      try { observer?.disconnect(); } catch { /* ignore */ }
      resolve(confirmed);
    };
    const check = (): void => {
      if (looksConfirmed(documentText(doc))) finish(true);
    };
    const timer = setTimeout(() => { check(); finish(false); }, timeoutMs);
    const root = doc.documentElement ?? doc.body;
    if (typeof MutationObserver === "function" && root) {
      try {
        observer = new MutationObserver(check);
        observer.observe(root, { childList: true, subtree: true, characterData: true });
      } catch {
        observer = undefined;
      }
    }
    if (!observer) {
      const step = Math.max(10, Math.min(opts?.pollMs ?? 50, timeoutMs));
      poll = setInterval(check, step);
    }
  });
}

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
  const bodyText = visibleText(doc.body);
  if (looksConfirmed(bodyText)) return true;
  const live = doc.querySelectorAll?.('[role="status"], [role="alert"]');
  if (live) {
    for (const el of live) {
      // A hidden success template ("<div role=status hidden>Thank you…") is not a confirmation: innerText of an
      // unrendered element still returns its text, so the region's rendered state is checked first.
      if (!rendered(el)) continue;
      const text = visibleText(el as HTMLElement);
      if (looksConfirmed(text)) return true;
    }
  }
  return false;
}

export interface WaitConfirmationOptions {
  doc: Document;
  win?: Window;
  /** Optional same-origin roots (e.g. from scanForm) to inspect alongside `doc` and any same-origin child iframes. */
  roots?: readonly ParentNode[];
  /**
   * The URL before clicking Submit. When provided, confirmation URLs only match after the URL changes from `startHref`.
   * When omitted (e.g. post-redirect `checkConfirm` on a newly loaded document), the current URL itself is checked.
   */
  startHref?: string;
  href?: () => string;
  timeoutMs?: number;
  pollMs?: number;
  MutationObserver?: typeof MutationObserver;
}

/**
 * Observes DOM mutations (body text, same-origin child iframes, and rendered ARIA live regions) and confirmation URLs
 * for a bounded window, resolving true as soon as confirmation appears or false on timeout.
 */
export function waitForSubmitConfirmation(opts: WaitConfirmationOptions): Promise<boolean> {
  const timeoutMs = opts.timeoutMs ?? SUBMIT_CONFIRM_TIMEOUT_MS;
  const pollMs = opts.pollMs ?? SUBMIT_CONFIRM_POLL_MS;
  const getHref = opts.href ?? (() => opts.win?.location?.href ?? (typeof location !== "undefined" ? location.href : opts.startHref ?? ""));

  const check = (): boolean => {
    const docs = collectSameOriginDocuments(opts.doc, opts.roots);
    for (const d of docs) {
      if (hasConfirmationInDom(d)) return true;
      if (opts.startHref === undefined && d !== opts.doc) {
        try {
          const childHref = d.location?.href;
          if (typeof childHref === "string" && looksConfirmedUrl(childHref)) return true;
        } catch { /* ignore */ }
      }
    }
    const curHref = getHref();
    if (!curHref) return false;
    return opts.startHref !== undefined
      ? curHref !== opts.startHref && looksConfirmedUrl(curHref)
      : looksConfirmedUrl(curHref);
  };

  if (check()) return Promise.resolve(true);
  if (timeoutMs <= 0) return Promise.resolve(false);

  return new Promise<boolean>(resolve => {
    let settled = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let pollTimer: ReturnType<typeof setInterval> | undefined;
    const observers: MutationObserver[] = [];
    const cleanups: Array<() => void> = [];

    const finish = (confirmed: boolean): void => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      clearInterval(pollTimer);
      for (const observer of observers) {
        try { observer.disconnect(); } catch { /* ignore */ }
      }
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
    if (MO) {
      for (const d of collectSameOriginDocuments(opts.doc, opts.roots)) {
        const root = d.body ?? d.documentElement ?? d;
        if (!root) continue;
        try {
          const observer = new MO(() => onUpdate());
          observer.observe(root, {
            childList: true,
            subtree: true,
            characterData: true,
            attributes: true,
            attributeFilter: ["role", "aria-live", "hidden", "style", "class"],
          });
          observers.push(observer);
        } catch {
          // Fall back to route listeners and polling if the root cannot be observed.
        }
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
