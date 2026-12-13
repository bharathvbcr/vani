// Submit this page is a separate action from Fill. It is off until the owner
// turns it on, and it clicks at most one final-submit control. It does not
// type a password, a captcha, or an agreement.
import { isFinalSubmit, postingKey as normalizePostingKey } from "./applied";
import { createSessionMapStore } from "./sessionstore";
import { collectSameOriginDocuments, isFrameHidden, visibleText } from "./iframes";

/** How long runTabSubmit waits for a post-redirect load before checking confirmation. Strictly shorter than SUBMIT_PENDING_TTL_MS. */
export const SUBMIT_REDIRECT_WAIT_MS = 10_000;
/** How long a pending or unconfirmed submit record stays live before expiring automatically. */
export const SUBMIT_PENDING_TTL_MS = 15_000;
/** How long settled terminal records (confirmed/aborted/cleared) are retained for idempotent late-message handling. */
export const SUBMIT_SETTLED_TTL_MS = 30_000;
/** Bounded total number of attempt records kept in the submit tracker's session table. */
export const MAX_SUBMIT_RECORDS = 64;
/** How long submitThisPage waits on the same document for async XHR confirmation text. */
export const CONFIRM_WAIT_MS = 4_000;
/** How long checkConfirm waits on a post-redirect document for client-rendered confirmation text. */
export const POST_REDIRECT_CONFIRM_WAIT_MS = 2_500;

export type SubmitStatus = "pending" | "confirmed" | "unconfirmed" | "aborted" | "cleared";

export interface SubmitRecord {
  attemptId: string;
  tabId: number;
  status: SubmitStatus;
  /** The frame or page URL where the submit click was initiated. */
  url: string;
  /** The tab's top-level URL when the submit click was initiated, if known. */
  tabURL?: string;
  /** The submitting frame's ID, if known. */
  frameId?: number;
  /** The submitting frame's origin, if known. */
  origin?: string;
  /** Normalized posting key for the submitted application, if known. */
  postingKey?: string;
  /** Chrome MV3 documentId of the submitting frame, if available (absent on Safari). */
  documentId?: string;
  /** Epoch ms when the redirect wait window ends (strictly before `expires` so slow redirects still transition to `unconfirmed`). */
  waitUntil?: number;
  /** Epoch ms when this record expires so a restarted MV3 worker never leaves a tab locked or bloats storage. */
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
  settledTtlMs?: number;
  id?(): string;
  store?: SubmitStore;
}

export type SubmitBeginReply =
  | { ok: true; attemptId: string }
  | { ok: false; code: "pending" | "unconfirmed"; detail: string; expires: number; attemptId: string }
  | { ok: false; code: "bad_request"; detail: string };

export interface SubmitBeginMeta {
  frameId?: number;
  origin?: string;
  postingKey?: string;
  documentId?: string;
}

export interface SubmitTracker {
  /** Record a pending submit attempt for `tabId` before clicking the submit control; refuses duplicate clicks while an active attempt is live. */
  begin(tabId: number | undefined, url: string, tabURL?: string, meta?: SubmitBeginMeta | number): Promise<SubmitBeginReply>;
  /** Current active (pending or unconfirmed) record for `tabId`, or null when absent, settled, or expired. */
  get(tabId: number | undefined): Promise<SubmitRecord | null>;
  /** Look up any live or retained terminal record by `attemptId`, or null when absent or expired. */
  getAttempt(attemptId: string | undefined): Promise<SubmitRecord | null>;
  /** Transition `pending -> unconfirmed` for `attemptId`. Rejects terminal, missing, or wrong-tab records without mutating them. */
  markUnconfirmed(attemptId: string | undefined, opts?: { tabId?: number; url?: string; tabURL?: string; frameId?: number }): Promise<SubmitRecord | null>;
  /** Transition `pending -> confirmed` for `attemptId`. Returns the confirmed record only on the winning transition; null on idempotent retries or invalid states. */
  confirm(attemptId: string | undefined, opts?: { tabId?: number }): Promise<SubmitRecord | null>;
  /** Transition `pending -> aborted` for `attemptId`. Enforces tabId and frameId ownership so another frame cannot abort an active pending attempt. */
  abort(attemptId: string | undefined, opts?: { tabId?: number; frameId?: number }): Promise<SubmitRecord | null>;
  /** Transition `unconfirmed -> cleared` for `attemptId`. Rejects pending or terminal records. */
  clear(attemptId: string | undefined, opts?: { tabId?: number }): Promise<SubmitRecord | null>;
  /** Tab-level cleanup on navigation away or tab close: transitions unconfirmed -> cleared, and (unless onlyUnconfirmed) pending -> aborted. */
  clearTab(tabId: number | undefined, opts?: { onlyUnconfirmed?: boolean }): Promise<void>;
}

export const submitLockDetail = (s: "pending" | "unconfirmed"): string =>
  s === "pending"
    ? "A submit is already in progress on this tab, so it will not be clicked again."
    : "The last submit was not confirmed, so it will not be clicked again.";

const STATUS_RANK: Record<string, number> = { pending: 2, unconfirmed: 1, confirmed: 0, aborted: 0, cleared: 0 };
const isActiveStatus = (s: SubmitStatus): s is "pending" | "unconfirmed" => (STATUS_RANK[s] ?? 0) > 0;

/**
 * Attempt-keyed multi-record submit state machine with a per-tab active pointer.
 * Backed by chrome.storage.session when available so full-page redirects and service worker restarts
 * preserve active locks and short-lived terminal history while staying strictly bounded.
 */
export function createSubmitTracker(d: SubmitTrackerDeps = {}): SubmitTracker {
  const now = d.now ?? Date.now;
  const ttlMs = d.ttlMs ?? SUBMIT_PENDING_TTL_MS;
  const settledTtlMs = d.settledTtlMs ?? SUBMIT_SETTLED_TTL_MS;
  const waitMs = d.waitMs !== undefined
    ? Math.max(0, Math.min(d.waitMs, ttlMs))
    : Math.min(SUBMIT_REDIRECT_WAIT_MS, Math.floor((ttlMs * 2) / 3));
  let seq = 0;
  const genId = d.id ?? (() => `${now().toString(36)}-${(++seq).toString(36)}-${Math.random().toString(36).slice(2, 8)}`);
  const activeByTab = new Map<number, string>();

  const table = createSessionMapStore<SubmitRecord>({
    store: d.store,
    maxEntries: MAX_SUBMIT_RECORDS,
    sanitize: raw => {
      const e = raw as Partial<SubmitRecord> | null;
      return e && typeof e.attemptId === "string" && e.attemptId.length > 0
        && typeof e.tabId === "number" && Number.isInteger(e.tabId) && e.tabId >= 0
        && typeof e.status === "string" && Object.hasOwn(STATUS_RANK, e.status)
        && typeof e.url === "string" && typeof e.expires === "number" && e.expires > now()
        ? e as SubmitRecord
        : null;
    },
    sortKey: e => e.expires,
    // Pending outranks unconfirmed, and both outrank settled terminal history at the storage cap.
    rank: e => STATUS_RANK[e.status] ?? 0,
  });

  const validTab = (id: number | undefined): number | null =>
    id !== undefined && Number.isInteger(id) && id >= 0 ? id : null;
  const validFrameId = (id: number | undefined): number | undefined =>
    id !== undefined && Number.isInteger(id) && id >= 0 ? id : undefined;

  const findActive = (m: Record<string, SubmitRecord>, tabId: number): SubmitRecord | null => {
    const ptr = activeByTab.get(tabId);
    const hit = ptr ? m[ptr] : undefined;
    if (hit && hit.tabId === tabId && isActiveStatus(hit.status)) return hit;
    for (const r of Object.values(m)) {
      if (r.tabId === tabId && isActiveStatus(r.status)) {
        activeByTab.set(tabId, r.attemptId);
        return r;
      }
    }
    activeByTab.delete(tabId);
    return null;
  };

  const settle = (m: Record<string, SubmitRecord>, rec: SubmitRecord, status: "confirmed" | "aborted" | "cleared"): SubmitRecord => {
    const next: SubmitRecord = { ...rec, status, expires: now() + settledTtlMs };
    delete next.waitUntil;
    m[rec.attemptId] = next;
    if (activeByTab.get(rec.tabId) === rec.attemptId) activeByTab.delete(rec.tabId);
    return next;
  };

  const transition = (
    aid: string | undefined,
    expected: "pending" | "unconfirmed",
    opts: { tabId?: number; frameId?: number } | undefined,
    apply: (m: Record<string, SubmitRecord>, prev: SubmitRecord) => SubmitRecord,
  ): Promise<SubmitRecord | null> => {
    if (!aid) return Promise.resolve(null);
    return table.withLock(async ({ read, write }) => {
      const m = await read();
      const prev = m[aid];
      if (!prev || prev.status !== expected) return null;
      if (opts?.tabId !== undefined && prev.tabId !== opts.tabId) return null;
      if (opts?.frameId !== undefined && prev.frameId !== undefined && prev.frameId !== opts.frameId) return null;
      const next = apply(m, prev);
      await write(m);
      return next;
    });
  };

  return {
    async begin(tabId, url, tabURL, meta) {
      const tid = validTab(tabId);
      if (tid === null) return { ok: false, code: "bad_request", detail: "No tab for submit." };
      const obj = typeof meta === "object" && meta !== null ? meta : undefined;
      const fid = validFrameId(typeof meta === "number" ? meta : obj?.frameId);
      const origin = obj?.origin || undefined;
      const pKey = (obj?.postingKey || normalizePostingKey(url) || (tabURL ? normalizePostingKey(tabURL) : null)) ?? undefined;
      const documentId = obj?.documentId || undefined;
      return table.withLock(async ({ read, write }) => {
        const m = await read();
        const existing = findActive(m, tid);
        if (existing) {
          const code = existing.status as "pending" | "unconfirmed";
          return { ok: false as const, code, expires: existing.expires, attemptId: existing.attemptId, detail: submitLockDetail(code) };
        }
        const t = now();
        const attemptId = genId();
        m[attemptId] = {
          attemptId,
          tabId: tid,
          status: "pending",
          url,
          ...(tabURL ? { tabURL } : {}),
          ...(fid !== undefined ? { frameId: fid } : {}),
          ...(origin ? { origin } : {}),
          ...(pKey ? { postingKey: pKey } : {}),
          ...(documentId ? { documentId } : {}),
          waitUntil: t + waitMs,
          expires: t + ttlMs,
        };
        activeByTab.set(tid, attemptId);
        await write(m);
        return { ok: true as const, attemptId };
      });
    },
    async get(tabId) {
      const tid = validTab(tabId);
      return tid === null ? null : table.withLock(async ({ read }) => findActive(await read(), tid));
    },
    getAttempt: aid => (aid ? table.get(aid) : Promise.resolve(null)),
    markUnconfirmed: (aid, opts) => transition(aid, "pending", opts ? { tabId: opts.tabId } : undefined, (m, prev) => {
      const fid = validFrameId(opts?.frameId) ?? validFrameId(prev.frameId);
      const next: SubmitRecord = {
        ...prev,
        status: "unconfirmed",
        url: opts?.url ?? prev.url,
        ...(opts?.tabURL ? { tabURL: opts.tabURL } : {}),
        ...(fid !== undefined ? { frameId: fid } : {}),
        expires: now() + ttlMs,
      };
      delete next.waitUntil;
      m[prev.attemptId] = next;
      activeByTab.set(prev.tabId, prev.attemptId);
      return next;
    }),
    confirm: (aid, opts) => transition(aid, "pending", opts, (m, prev) => settle(m, prev, "confirmed")),
    abort: (aid, opts) => transition(aid, "pending", opts, (m, prev) => settle(m, prev, "aborted")),
    clear: (aid, opts) => transition(aid, "unconfirmed", opts, (m, prev) => settle(m, prev, "cleared")),
    async clearTab(tabId, opts) {
      const tid = validTab(tabId);
      if (tid === null) return;
      await table.withLock(async ({ read, write }) => {
        const m = await read();
        const prev = findActive(m, tid);
        if (!prev || (opts?.onlyUnconfirmed && prev.status === "pending")) return;
        settle(m, prev, prev.status === "unconfirmed" ? "cleared" : "aborted");
        await write(m);
      });
    },
  };
}

/**
 * Check immediately and then observe DOM mutations for up to `timeoutMs` for rendered
 * confirmation text or a confirmation route (used for post-redirect checks).
 */
export function waitForConfirmation(
  doc: Document,
  timeoutMs = CONFIRM_WAIT_MS,
  opts?: { pollMs?: number; href?: () => string },
): Promise<boolean> {
  const getHref = opts?.href ?? (() => doc.defaultView?.location?.href ?? doc.location?.href ?? "");
  const isConfirmedNow = (): boolean => {
    const href = getHref();
    if (href && looksConfirmedUrl(href)) return true;
    return hasConfirmationInDom(doc);
  };
  if (isConfirmedNow()) return Promise.resolve(true);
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
      if (isConfirmedNow()) finish(true);
    };
    const timer = setTimeout(() => { check(); finish(false); }, timeoutMs);
    const root = doc.documentElement ?? doc.body;
    if (typeof MutationObserver === "function" && root) {
      try {
        observer = new MutationObserver(check);
        observer.observe(root, {
          childList: true,
          subtree: true,
          characterData: true,
          attributes: true,
          attributeFilter: CONFIRM_ATTR_FILTER,
        });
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
const CONFIRM_ATTR_FILTER = ["hidden", "aria-hidden", "style", "class", "role", "aria-live"];
const CONFIRM_ATTR_SET = /*@__PURE__*/ new Set(CONFIRM_ATTR_FILTER);
const MAX_RENDERED_NODES = 10_000;
/** The confirmation phrases looksConfirmed matches; renderedConfirmationPhrases counts the same ones. */
const CONFIRMED_SOURCE = "thank you for (?:your |the )?application|application (?:has been |was )?(?:submitted|received)|we(?:'ve| have) received your application|your application (?:has been |was )?submitted";
const CONFIRMED_ROUTE_RE = /(?:^|[\/_-])(confirmation|confirmed|thank-?you|thanks|submitted|application-?(?:received|submitted|complete|completed))(?:$|[\/_.-])/;

/** Visible confirmation text. A page that does not say this is unconfirmed, not sent. */
export function looksConfirmed(text: string): boolean {
  return new RegExp(CONFIRMED_SOURCE, "i").test(text);
}

/** A URL pathname or SPA hash route (`#/` or `#!/`) that names a post-submit confirmation route. */
export function looksConfirmedUrl(href: string): boolean {
  try {
    const u = new URL(href);
    const pathname = u.pathname.toLowerCase();
    if (CONFIRMED_ROUTE_RE.test(pathname)) return true;
    const hash = u.hash.toLowerCase();
    if (hash.startsWith("#!/")) {
      const hashRoute = hash.slice(2).split("?")[0] ?? "";
      return CONFIRMED_ROUTE_RE.test(hashRoute);
    }
    if (hash.startsWith("#/")) {
      const hashRoute = hash.slice(1).split("?")[0] ?? "";
      return CONFIRMED_ROUTE_RE.test(hashRoute);
    }
    return false;
  } catch {
    return false;
  }
}

const hiddenStyle = (s: { display?: string; visibility?: string } | null | undefined): boolean =>
  !!s && (s.display === "none" || s.visibility === "hidden" || s.visibility === "collapse");

/** Whether an element and its ancestors are rendered: not a non-rendered tag, no hidden/aria-hidden, no display:none or visibility:hidden. */
function rendered(el: Element): boolean {
  const view = el.ownerDocument?.defaultView;
  for (let n: Element | null = el; n; n = n.parentElement ?? null) {
    const tag = typeof n.tagName === "string" ? n.tagName.toUpperCase() : "";
    if (tag === "TEMPLATE" || tag === "SCRIPT" || tag === "STYLE" || tag === "NOSCRIPT") return false;
    if (n.hasAttribute?.("hidden") || n.getAttribute?.("aria-hidden") === "true") return false;
    const cs = view?.getComputedStyle?.(n);
    if (cs) {
      if (hiddenStyle(cs)) return false;
    } else {
      const inline = (n as HTMLElement).style;
      if (inline ? hiddenStyle(inline) : /(?:^|;)\s*(?:display\s*:\s*none|visibility\s*:\s*(?:hidden|collapse))\b/i.test(n.getAttribute?.("style") ?? "")) {
        return false;
      }
    }
  }
  return true;
}

/** Collect visible text from rendered descendants of `root`, skipping hidden/unrendered subtrees. */
function renderedText(root: Node): string {
  const out: string[] = [];
  let visited = 0;
  const walk = (node: Node): void => {
    if (visited >= MAX_RENDERED_NODES) return;
    visited++;
    if (node.nodeType === 3) {
      const parent = node.parentElement ?? (node.parentNode?.nodeType === 1 ? node.parentNode as Element : null);
      if (parent && !rendered(parent)) return;
      const text = node.textContent;
      if (text) out.push(text);
      return;
    }
    if (node.nodeType === 1 || node.nodeType === undefined) {
      if (!rendered(node as Element)) return;
      const withChildren = node as { childNodes?: ArrayLike<Node>; children?: ArrayLike<Node> };
      const children = withChildren.childNodes ?? withChildren.children;
      if (children && children.length > 0) {
        for (let i = 0; i < children.length; i++) {
          const child = children[i];
          if (child) walk(child);
        }
        return;
      }
      const el = node as HTMLElement;
      const text = visibleText(el);
      if (text) out.push(text);
    }
  };
  walk(root);
  return out.join(" ").replace(/\s+/g, " ").trim();
}

/**
 * Inspect only post-click DOM mutation deltas (added nodes, characterData targets, and elements
 * whose visibility-related attributes changed) and return true only when a rendered mutated node
 * matches `looksConfirmed`.
 */
export function confirmationFromMutations(records: readonly MutationRecord[]): boolean {
  for (const rec of records) {
    if (!rec) continue;
    if (rec.type === "childList") {
      const added = rec.addedNodes;
      if (!added) continue;
      for (let i = 0; i < added.length; i++) {
        const node = added[i];
        if (!node) continue;
        if (node.nodeType === 3) {
          const parent = node.parentElement ?? (rec.target?.nodeType === 1 ? rec.target as Element : null);
          if (parent && !rendered(parent)) continue;
          if (looksConfirmed(node.textContent ?? "")) return true;
        } else if (node.nodeType === 1 || node.nodeType === undefined) {
          if (rendered(node as Element) && looksConfirmed(renderedText(node))) return true;
        }
      }
    } else if (rec.type === "characterData") {
      const target = rec.target;
      if (!target) continue;
      const parent = target.parentElement ?? (target.parentNode?.nodeType === 1 ? target.parentNode as Element : null);
      if (parent && !rendered(parent)) continue;
      if (looksConfirmed(target.textContent ?? "")) return true;
    } else if (rec.type === "attributes") {
      if (rec.attributeName && !CONFIRM_ATTR_SET.has(rec.attributeName)) continue;
      const target = rec.target;
      if (!target) continue;
      if ((target.nodeType === 1 || target.nodeType === undefined) && rendered(target as Element)) {
        if (looksConfirmed(renderedText(target))) return true;
      }
    }
  }
  return false;
}

const CONFIRMED_COUNT_RE = /*@__PURE__*/ new RegExp(CONFIRMED_SOURCE, "gi");

/**
 * The confirmation phrases the document's rendered body text shows, by phrase (lowercased, whitespace folded) with how many
 * times each appears (bounded by renderedText's node cap).
 */
function renderedConfirmationPhrases(doc: Document): Map<string, number> {
  const out = new Map<string, number>();
  const body = doc.body;
  if (!body) return out;
  for (const m of renderedText(body).match(CONFIRMED_COUNT_RE) ?? []) {
    const k = m.toLowerCase().replace(/\s+/g, " ");
    out.set(k, (out.get(k) ?? 0) + 1);
  }
  return out;
}

/** Checks rendered document text and rendered ARIA live regions ([role="status"], [role="alert"]) for confirmation text. */
export function hasConfirmationInDom(doc: Document): boolean {
  if (doc.body && looksConfirmed(renderedText(doc.body))) return true;
  const live = doc.querySelectorAll?.('[role="status"], [role="alert"]');
  if (live) {
    for (const el of live) {
      // A hidden success template ("<div role=status hidden>Thank you…") is not a confirmation: innerText of an
      // unrendered element still returns its text, so the region's rendered state is checked first.
      if (!rendered(el)) continue;
      if (looksConfirmed(renderedText(el))) return true;
    }
  }
  return false;
}

const CONFIRM_OBS_OPTS: MutationObserverInit = {
  childList: true,
  subtree: true,
  characterData: true,
  attributes: true,
  attributeFilter: CONFIRM_ATTR_FILTER,
};

function resolveMO(
  explicit: typeof MutationObserver | undefined,
  win: Window | undefined,
  doc?: Document,
): typeof MutationObserver | undefined {
  return explicit
    ?? (doc?.defaultView as { MutationObserver?: typeof MutationObserver } | null | undefined)?.MutationObserver
    ?? (win as { MutationObserver?: typeof MutationObserver } | undefined)?.MutationObserver
    ?? (typeof MutationObserver !== "undefined" ? MutationObserver : undefined);
}

function watchRoutes(win: Window | undefined, cb: () => void, cleanups: Array<() => void>): void {
  if (!win?.addEventListener) return;
  for (const ev of ["popstate", "hashchange"]) {
    win.addEventListener(ev, cb);
    cleanups.push(() => win.removeEventListener?.(ev, cb));
  }
  const nav = (win as unknown as { navigation?: EventTarget }).navigation;
  if (nav?.addEventListener) {
    nav.addEventListener("navigate", cb);
    cleanups.push(() => nav.removeEventListener?.("navigate", cb));
  }
}

export interface ObserveSubmitConfirmationOptions {
  docs: readonly Document[];
  win?: Window;
  startHref: string;
  href?: () => string;
  timeoutMs?: number;
  pollMs?: number;
  MutationObserver?: typeof MutationObserver;
}

export interface SubmitConfirmationObserver {
  wait(): Promise<boolean>;
  stop(): void;
}

/**
 * Attach MutationObservers across `opts.docs` BEFORE clicking Submit so only post-click DOM
 * mutation deltas (and post-click URL transitions from a non-confirmation startHref) are evaluated.
 */
export function observeSubmitConfirmation(opts: ObserveSubmitConfirmationOptions): SubmitConfirmationObserver {
  const timeoutMs = opts.timeoutMs ?? SUBMIT_CONFIRM_TIMEOUT_MS;
  const pollMs = opts.pollMs ?? SUBMIT_CONFIRM_POLL_MS;
  const win = opts.win ?? (typeof window !== "undefined" ? window : undefined);
  const getHref = opts.href ?? (() => win?.location?.href ?? (typeof location !== "undefined" ? location.href : opts.startHref));
  const startWasConfirmedUrl = looksConfirmedUrl(opts.startHref);

  const checkUrl = (): boolean => {
    if (startWasConfirmedUrl) return false;
    const curHref = getHref();
    return curHref !== opts.startHref && looksConfirmedUrl(curHref);
  };

  let confirmed = false;
  let stopped = false;
  let settleWait: ((ok: boolean) => void) | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let pollTimer: ReturnType<typeof setInterval> | undefined;
  const observers: MutationObserver[] = [];
  const observerDocs = new Map<MutationObserver, Document>();
  // Every scoped document is also polled: a rendered confirmation can appear without a mutation under the observed
  // root (a class on <html>, a stylesheet rule, a CSSOM change), so the observers alone can miss it. The poll counts only
  // a rise over the pre-click baseline (isNew), so it is a delta check like the observers.
  const polledDocs: Document[] = [];
  const domConfirmed = (): boolean => polledDocs.some(d => hasConfirmationInDom(d) && isNew(d));
  const cleanups: Array<() => void> = [];
  // Rendered confirmation phrases each document already shows before the click. A page that says "once your
  // application has been submitted" on the form itself must not confirm when a click re-renders or restyles that
  // text: with a non-zero baseline a delta counts only if the document now shows some phrase more often than before. Phrases
  // are compared one by one, not as a total, so a success message that replaces the form's own phrase ("once your
  // application has been submitted" giving way to "thank you for your application") counts as new.
  const baselines = new Map<Document, Map<string, number>>();
  for (const doc of opts.docs) if (doc && !baselines.has(doc)) baselines.set(doc, renderedConfirmationPhrases(doc));
  const isNew = (doc: Document): boolean => {
    const before = baselines.get(doc);
    if (!before || before.size === 0) return true;
    for (const [phrase, n] of renderedConfirmationPhrases(doc)) if (n > (before.get(phrase) ?? 0)) return true;
    return false;
  };

  const stop = (): void => {
    if (stopped) return;
    stopped = true;
    clearTimeout(timer);
    clearInterval(pollTimer);
    for (const obs of observers) {
      try { obs.disconnect(); } catch { /* ignore */ }
    }
    observers.length = 0;
    observerDocs.clear();
    for (const fn of cleanups) fn();
    cleanups.length = 0;
  };

  const resolveConfirmed = (): void => {
    confirmed = true;
    stop();
    settleWait?.(true);
  };

  const onRouteUpdate = (): void => {
    if (stopped) return;
    if (checkUrl()) resolveConfirmed();
  };

  const onPoll = (): void => {
    if (stopped) return;
    if (checkUrl() || domConfirmed()) resolveConfirmed();
  };

  const drainObservers = (): boolean => {
    for (const obs of observers) {
      if (typeof obs.takeRecords === "function") {
        try {
          const pending = obs.takeRecords();
          const doc = observerDocs.get(obs);
          if (pending.length > 0 && confirmationFromMutations(pending) && (!doc || isNew(doc))) return true;
        } catch { /* ignore */ }
      }
    }
    return false;
  };

  for (const doc of opts.docs) {
    if (!doc) continue;
    polledDocs.push(doc);
    const MO = resolveMO(opts.MutationObserver, win, doc);
    const root = doc.body ?? doc.documentElement ?? doc;
    if (MO && root) {
      try {
        const obs = new MO((records?: MutationRecord[]) => {
          if (stopped) return;
          if (Array.isArray(records) && records.length > 0) {
            if (confirmationFromMutations(records) && isNew(doc)) resolveConfirmed();
          } else if ((hasConfirmationInDom(doc) && isNew(doc)) || checkUrl()) {
            // Compatibility fallback for fake MutationObserver harnesses that omit MutationRecord arrays.
            resolveConfirmed();
          }
        });
        obs.observe(root, CONFIRM_OBS_OPTS);
        observers.push(obs);
        observerDocs.set(obs, doc);
      } catch {
        /* the poll (domConfirmed) still reads this document */
      }
    }
  }

  watchRoutes(win, onRouteUpdate, cleanups);

  return {
    stop,
    wait(): Promise<boolean> {
      if (confirmed || checkUrl() || drainObservers() || domConfirmed()) {
        stop();
        return Promise.resolve(true);
      }
      if (stopped || timeoutMs <= 0) {
        stop();
        return Promise.resolve(false);
      }
      return new Promise<boolean>(resolve => {
        let settled = false;
        const finish = (ok: boolean): void => {
          if (settled) return;
          settled = true;
          stop();
          resolve(ok);
        };
        settleWait = finish;

        if (pollMs > 0 && pollMs < timeoutMs) {
          pollTimer = setInterval(onPoll, pollMs);
        }

        timer = setTimeout(() => {
          const ok = confirmed || checkUrl() || drainObservers() || domConfirmed();
          finish(ok);
        }, timeoutMs);
      });
    },
  };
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
 * Observes post-click DOM mutation deltas and SPA URL transitions when `startHref` is provided,
 * or inspects rendered DOM text, same-origin child iframes, and confirmation URLs for a bounded
 * window on post-redirect checks when `startHref` is omitted.
 */
export function waitForSubmitConfirmation(opts: WaitConfirmationOptions): Promise<boolean> {
  if (opts.startHref !== undefined) {
    return observeSubmitConfirmation({
      docs: opts.roots ? collectSameOriginDocuments(opts.doc, opts.roots) : [opts.doc],
      win: opts.win,
      startHref: opts.startHref,
      href: opts.href,
      timeoutMs: opts.timeoutMs,
      pollMs: opts.pollMs,
      MutationObserver: opts.MutationObserver,
    }).wait();
  }

  const timeoutMs = opts.timeoutMs ?? SUBMIT_CONFIRM_TIMEOUT_MS;
  const pollMs = opts.pollMs ?? SUBMIT_CONFIRM_POLL_MS;
  const getHref = opts.href ?? (() => opts.win?.location?.href ?? (typeof location !== "undefined" ? location.href : ""));

  const check = (): boolean => {
    const docs = collectSameOriginDocuments(opts.doc, opts.roots);
    for (const d of docs) {
      if (d !== opts.doc) {
        try {
          const fe = d.defaultView?.frameElement;
          if (fe && isFrameHidden(fe, opts.win)) continue;
        } catch { /* ignore */ }
      }
      if (hasConfirmationInDom(d)) return true;
      if (d !== opts.doc) {
        try {
          const childHref = d.location?.href;
          if (typeof childHref === "string" && looksConfirmedUrl(childHref)) return true;
        } catch { /* ignore */ }
      }
    }
    const curHref = getHref();
    return Boolean(curHref && looksConfirmedUrl(curHref));
  };

  if (check()) return Promise.resolve(true);
  if (timeoutMs <= 0) return Promise.resolve(false);

  return new Promise<boolean>(resolve => {
    let settled = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let pollTimer: ReturnType<typeof setInterval> | undefined;
    const observers: MutationObserver[] = [];
    const cleanups: Array<() => void> = [];
    const finish = (ok: boolean): void => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      clearInterval(pollTimer);
      for (const o of observers) { try { o.disconnect(); } catch { /* ignore */ } }
      for (const fn of cleanups) fn();
      resolve(ok);
    };
    const onUpdate = (): void => { if (check()) finish(true); };
    const win = opts.win ?? (typeof window !== "undefined" ? window : undefined);
    const MO = resolveMO(opts.MutationObserver, win);
    if (MO) {
      for (const d of collectSameOriginDocuments(opts.doc, opts.roots)) {
        const root = d.body ?? d.documentElement ?? d;
        if (!root) continue;
        try {
          const o = new MO(onUpdate);
          o.observe(root, CONFIRM_OBS_OPTS);
          observers.push(o);
        } catch { /* fallback to route/poll */ }
      }
    }
    watchRoutes(win, onUpdate, cleanups);
    if (pollMs > 0 && pollMs < timeoutMs) pollTimer = setInterval(onUpdate, pollMs);
    timer = setTimeout(() => finish(check()), timeoutMs);
  });
}

/** Labels this action must not click. isFinalSubmit is false for all of them. */
export function isNotASubmit(label: string): boolean {
  const t = label.replace(/\s+/g, " ").trim();
  return /^(next|continue|save|review)\b/i.test(t) && !isFinalSubmit(t);
}
