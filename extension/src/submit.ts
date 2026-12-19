// Submit this page is a separate action from Fill. It is off until the owner
// turns it on, and it clicks at most one final-submit control. It does not
// type a password, a captcha, or an agreement.
import { isFinalSubmit, pageKey, postingKey } from "./applied";
import { MAX_JOB_URL } from "./messages";
import { createSessionMapStore } from "./sessionstore";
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
  /** Unique token identifying this submit attempt (undefined only on legacy session records). */
  attemptId?: string;
  /** The frame or page URL where the submit click was initiated. */
  url: string;
  /** The tab's top-level URL when the submit click was initiated, if known. */
  tabURL?: string;
  /** The submitting frame's ID, if known. */
  frameId?: number;
  /** The submitting frame's origin, if known. */
  origin?: string;
  /** Normalized application identity (postingKey or pageKey) for scoping confirmation checks. */
  appKey?: string;
  /** Snapshotted canonical posting URL from tabJobStore at submitBegin time (undefined on legacy records or cache misses). */
  resolvedJobUrl?: string;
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
  | { ok: true; attemptId: string }
  | { ok: false; code: "pending" | "unconfirmed"; detail: string; expires: number }
  | { ok: false; code: "bad_request"; detail: string };

export interface SubmitBeginMeta {
  frameId?: number;
  origin?: string;
  appKey?: string;
  resolvedJobUrl?: string;
}

export interface SubmitCasOpts {
  attemptId?: string;
  frameId?: number;
}

export interface SubmitUnconfirmedOpts extends SubmitCasOpts {
  url?: string;
  tabURL?: string;
}

export interface SubmitClearOpts extends SubmitCasOpts {
  onlyUnconfirmed?: boolean;
  abort?: boolean;
}

export interface SubmitTracker {
  /** Record a pending submit for `tabId` before clicking the submit control; refuses duplicate clicks while live. */
  begin(tabId: number | undefined, url: string, tabURL?: string, meta?: SubmitBeginMeta | number): Promise<SubmitBeginReply>;
  /** Current live record for `tabId`, or null when absent or expired. */
  get(tabId: number | undefined): Promise<SubmitRecord | null>;
  /** Transition a matching pending record to unconfirmed with a bounded TTL; never creates a record when absent or mismatched. */
  markUnconfirmed(tabId: number | undefined, opts?: SubmitUnconfirmedOpts): Promise<boolean>;
  /** Atomically clear and return the tab's live record once confirmation is detected and CAS checks pass. */
  confirm(tabId: number | undefined, opts?: SubmitCasOpts): Promise<SubmitRecord | null>;
  /** Clear a record for `tabId`. With `onlyUnconfirmed`, pending records are kept; with `abort`, requires matching pending attemptId and frameId. */
  clear(tabId: number | undefined, opts?: SubmitClearOpts): Promise<boolean>;
}

let attemptSeq = 0;

function generateAttemptId(t: number): string {
  return typeof crypto !== "undefined" && typeof crypto.randomUUID === "function"
    ? crypto.randomUUID()
    : `a${t.toString(36)}-${(++attemptSeq >>> 0).toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
}

function normalizedAppKey(url?: string, tabURL?: string, explicit?: string): string | undefined {
  if (typeof explicit === "string" && explicit.length > 0 && explicit.length <= MAX_JOB_URL) return explicit;
  return (url && postingKey(url)) || (tabURL && postingKey(tabURL)) || undefined;
}

function normalizedResolvedJobUrl(raw: unknown): string | undefined {
  if (typeof raw !== "string" || raw.length === 0 || raw.length > MAX_JOB_URL) return undefined;
  const k = pageKey(raw);
  return k !== null && k.length <= MAX_JOB_URL ? k : undefined;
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
  const table = createSessionMapStore<SubmitRecord>({
    store: d.store,
    maxEntries: MAX_SUBMIT_RECORDS,
    sanitize: raw => {
      const e = raw as Partial<SubmitRecord> | null;
      if (
        e &&
        (e.status === "pending" || e.status === "unconfirmed") &&
        typeof e.url === "string" &&
        typeof e.expires === "number" &&
        e.expires > now() &&
        (e.attemptId === undefined || (typeof e.attemptId === "string" && e.attemptId.length > 0 && e.attemptId.length <= 64)) &&
        (e.appKey === undefined || (typeof e.appKey === "string" && e.appKey.length > 0 && e.appKey.length <= MAX_JOB_URL))
      ) {
        if (e.resolvedJobUrl !== undefined) {
          const cleanUrl = normalizedResolvedJobUrl(e.resolvedJobUrl);
          if (cleanUrl === undefined) return null;
          return { ...e, resolvedJobUrl: cleanUrl } as SubmitRecord;
        }
        return e as SubmitRecord;
      }
      return null;
    },
    sortKey: e => e.expires,
    // At the cap a pending record (a click in flight) outranks an unconfirmed one (#334).
    rank: e => (e.status === "pending" ? 1 : 0),
  });

  const slot = (tabId: number | undefined): string | null =>
    tabId === undefined || !Number.isInteger(tabId) || tabId < 0 ? null : String(tabId);
  const validFrameId = (frameId: number | undefined): number | undefined =>
    frameId !== undefined && Number.isInteger(frameId) && frameId >= 0 ? frameId : undefined;
  const attemptMatches = (prev: SubmitRecord, attemptId: string | undefined): boolean =>
    prev.attemptId !== undefined ? attemptId === prev.attemptId : attemptId === undefined;
  const frameMatches = (prev: SubmitRecord, frameId: number | undefined, strictFrame = false): boolean => {
    const prevFid = validFrameId(prev.frameId);
    if (prevFid === undefined) return true;
    const reqFid = validFrameId(frameId);
    if (reqFid === undefined) return !strictFrame;
    return reqFid === prevFid;
  };

  return {
    async begin(tabId, url, tabURL, meta) {
      const k = slot(tabId);
      if (k === null) return { ok: false, code: "bad_request", detail: "No tab for submit." };
      const rawFrameId = typeof meta === "number" ? meta : meta?.frameId;
      const fid = validFrameId(rawFrameId);
      const origin = typeof meta === "object" && meta !== null && typeof meta.origin === "string" && meta.origin.length > 0
        ? meta.origin
        : undefined;
      const appKey = normalizedAppKey(url, tabURL, typeof meta === "object" && meta !== null ? meta.appKey : undefined);
      const resolvedJobUrl = typeof meta === "object" && meta !== null ? normalizedResolvedJobUrl(meta.resolvedJobUrl) : undefined;
      return table.withLock(async ({ read, write }) => {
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
        const attemptId = generateAttemptId(t);
        m[k] = {
          status: "pending",
          attemptId,
          url,
          ...(tabURL ? { tabURL } : {}),
          ...(fid !== undefined ? { frameId: fid } : {}),
          ...(origin ? { origin } : {}),
          ...(appKey ? { appKey } : {}),
          ...(resolvedJobUrl ? { resolvedJobUrl } : {}),
          waitUntil: t + waitMs,
          expires: t + ttlMs,
        };
        await write(m);
        return { ok: true as const, attemptId };
      });
    },
    async get(tabId) {
      const k = slot(tabId);
      if (k === null) return null;
      return table.get(k);
    },
    async markUnconfirmed(tabId, opts) {
      const k = slot(tabId);
      if (k === null) return false;
      return table.withLock(async ({ read, write }) => {
        const m = await read();
        const prev = m[k];
        if (!prev || prev.status !== "pending") return false;
        if (!attemptMatches(prev, opts?.attemptId)) return false;
        if (!frameMatches(prev, opts?.frameId)) return false;
        const fid = validFrameId(opts?.frameId) ?? validFrameId(prev.frameId);
        const nextUrl = opts?.url ?? prev.url;
        const nextTabUrl = opts?.tabURL ?? prev.tabURL;
        const appKey = prev.appKey ?? normalizedAppKey(nextUrl, nextTabUrl);
        m[k] = {
          status: "unconfirmed",
          ...(prev.attemptId ? { attemptId: prev.attemptId } : {}),
          url: nextUrl,
          ...(nextTabUrl ? { tabURL: nextTabUrl } : {}),
          ...(fid !== undefined ? { frameId: fid } : {}),
          ...(prev.origin ? { origin: prev.origin } : {}),
          ...(appKey ? { appKey } : {}),
          ...(prev.resolvedJobUrl ? { resolvedJobUrl: prev.resolvedJobUrl } : {}),
          expires: now() + ttlMs,
        };
        await write(m);
        return true;
      });
    },
    async confirm(tabId, opts) {
      const k = slot(tabId);
      if (k === null) return null;
      return table.withLock(async ({ read, write }) => {
        const m = await read();
        const prev = m[k] ?? null;
        if (!prev) return null;
        if (!attemptMatches(prev, opts?.attemptId)) return null;
        if (!frameMatches(prev, opts?.frameId)) return null;
        delete m[k];
        await write(m);
        return prev;
      });
    },
    async clear(tabId, opts) {
      const k = slot(tabId);
      if (k === null) return false;
      return table.withLock(async ({ read, write }) => {
        const m = await read();
        const prev = m[k];
        if (!prev) return false;
        if (opts?.abort === true) {
          if (prev.status !== "pending") return false;
          if (!opts.attemptId || !attemptMatches(prev, opts.attemptId)) return false;
          if (!frameMatches(prev, opts.frameId, true)) return false;
          delete m[k];
          await write(m);
          return true;
        }
        if (opts?.onlyUnconfirmed && prev.status === "pending") return false;
        if (opts?.attemptId !== undefined && prev.attemptId !== opts.attemptId) return false;
        delete m[k];
        await write(m);
        return true;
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
    let coalesce: ReturnType<typeof setTimeout> | undefined;
    const finish = (confirmed: boolean): void => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      clearTimeout(coalesce);
      if (poll !== undefined) clearInterval(poll);
      try { observer?.disconnect(); } catch { /* ignore */ }
      resolve(confirmed);
    };
    const check = (): void => {
      if (isConfirmedNow()) finish(true);
    };
    const scheduleCheck = (): void => {
      if (settled || coalesce !== undefined) return;
      coalesce = setTimeout(() => {
        coalesce = undefined;
        if (!settled) check();
      }, MUTATION_COALESCE_MS);
    };
    const timer = setTimeout(() => { check(); finish(false); }, timeoutMs);
    const root = doc.documentElement ?? doc.body;
    if (typeof MutationObserver === "function" && root) {
      try {
        observer = new MutationObserver(scheduleCheck);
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
const MUTATION_COALESCE_MS = 32;
const CONFIRM_ATTR_FILTER = ["hidden", "aria-hidden", "style", "class", "role", "aria-live"];
const CONFIRM_ATTR_SET = new Set(CONFIRM_ATTR_FILTER);
const MAX_RENDERED_NODES = 10_000;
/** The confirmation phrases looksConfirmed matches; renderedConfirmationPhrases counts the same ones. */
const CONFIRMED_SOURCE = "thank you for (?:your |the )?application|application (?:has been |was )?(?:submitted|received)|we(?:'ve| have) received your application|your application (?:has been |was )?submitted";
const CONFIRMED_RE = new RegExp(CONFIRMED_SOURCE, "i");
const CONFIRMED_ROUTE_RE = /(?:^|[\/_-])(confirmation|confirmed|thank-?you|thanks|submitted|application-?(?:received|submitted|complete|completed))(?:$|[\/_.-])/;

/** Visible confirmation text. A page that does not say this is unconfirmed, not sent. */
export function looksConfirmed(text: string): boolean {
  return CONFIRMED_RE.test(text);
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

/** Whether a single element is rendered: not a non-rendered tag, no hidden/aria-hidden, no display:none or visibility:hidden. */
function elementRendered(n: Element, view: Window | null | undefined): boolean {
  const tag = typeof n.tagName === "string" ? n.tagName.toUpperCase() : "";
  if (tag === "TEMPLATE" || tag === "SCRIPT" || tag === "STYLE" || tag === "NOSCRIPT") return false;
  if (typeof n.hasAttribute === "function" && n.hasAttribute("hidden")) return false;
  if (typeof n.getAttribute === "function" && n.getAttribute("aria-hidden") === "true") return false;
  const cs = view?.getComputedStyle?.(n);
  if (cs && (cs.display === "none" || cs.visibility === "hidden" || cs.visibility === "collapse")) return false;
  if (!cs) {
    const inlineStyle = (n as HTMLElement).style;
    if (inlineStyle && (inlineStyle.display === "none" || inlineStyle.visibility === "hidden" || inlineStyle.visibility === "collapse")) {
      return false;
    }
    if (!inlineStyle && typeof n.getAttribute === "function") {
      const styleAttr = n.getAttribute("style");
      if (styleAttr && /(?:^|;)\s*(?:display\s*:\s*none|visibility\s*:\s*(?:hidden|collapse))\b/i.test(styleAttr)) {
        return false;
      }
    }
  }
  return true;
}

/** Whether an element and its ancestors are rendered. */
function rendered(el: Element): boolean {
  const rootView = el.ownerDocument?.defaultView;
  for (let n: Element | null = el; n; n = n.parentElement ?? null) {
    if (!elementRendered(n, n.ownerDocument?.defaultView ?? rootView)) return false;
  }
  return true;
}

/** Collect visible text from rendered descendants of `root`, pruning hidden subtrees top-down and reporting node-cap hits. */
function collectRenderedText(root: Node): { text: string; capped: boolean } {
  const out: string[] = [];
  let visited = 0;
  let capped = false;
  const rootView = (root as Element).ownerDocument?.defaultView;
  const walk = (node: Node, isRoot: boolean): void => {
    if (visited >= MAX_RENDERED_NODES) {
      capped = true;
      return;
    }
    visited++;
    if (node.nodeType === 3) {
      if (isRoot) {
        const parent = node.parentElement ?? (node.parentNode?.nodeType === 1 ? node.parentNode as Element : null);
        if (parent && !rendered(parent)) return;
      }
      const text = node.textContent;
      if (text) out.push(text);
      return;
    }
    if (node.nodeType === 1 || node.nodeType === undefined) {
      const el = node as Element;
      if (isRoot ? !rendered(el) : !elementRendered(el, el.ownerDocument?.defaultView ?? rootView)) return;
      const withChildren = node as { childNodes?: ArrayLike<Node>; children?: ArrayLike<Node> };
      const children = withChildren.childNodes ?? withChildren.children;
      if (children && children.length > 0) {
        for (let i = 0; i < children.length; i++) {
          const child = children[i];
          if (child) walk(child, false);
        }
        return;
      }
      const text = visibleText(node as HTMLElement);
      if (text) out.push(text);
    }
  };
  walk(root, true);
  return { text: out.join(" ").replace(/\s+/g, " ").trim(), capped };
}

/** Collect visible text from rendered descendants of `root`, skipping hidden/unrendered subtrees. */
function renderedText(root: Node): string {
  return collectRenderedText(root).text;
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

const CONFIRMED_COUNT_RE = new RegExp(CONFIRMED_SOURCE, "gi");

/** Count confirmation phrases in already collected text (lowercased, whitespace folded). */
function countConfirmationPhrases(text: string): Map<string, number> {
  const out = new Map<string, number>();
  for (const m of text.match(CONFIRMED_COUNT_RE) ?? []) {
    const k = m.toLowerCase().replace(/\s+/g, " ");
    out.set(k, (out.get(k) ?? 0) + 1);
  }
  return out;
}

/**
 * The confirmation phrases the document's rendered body text shows, by phrase (lowercased, whitespace folded) with how many
 * times each appears (bounded by renderedText's node cap).
 */
function renderedConfirmationPhrases(doc: Document): Map<string, number> {
  return doc.body ? countConfirmationPhrases(renderedText(doc.body)) : new Map();
}

function hasConfirmationInLiveRegions(doc: Document, bodyCapped: boolean): boolean {
  const live = doc.querySelectorAll?.('[role="status"], [role="alert"]');
  if (!live) return false;
  const skipInBody = !bodyCapped && typeof doc.body?.contains === "function";
  for (const el of live) {
    if (skipInBody && doc.body!.contains(el)) continue;
    // A hidden success template ("<div role=status hidden>Thank you...") is not a confirmation: innerText of an
    // unrendered element still returns its text, so the region's rendered state is checked first.
    if (!rendered(el)) continue;
    if (looksConfirmed(renderedText(el))) return true;
  }
  return false;
}

/** Checks rendered document text and rendered ARIA live regions ([role="status"], [role="alert"]) for confirmation text. */
export function hasConfirmationInDom(doc: Document): boolean {
  let bodyCapped = false;
  if (doc.body) {
    const { text, capped } = collectRenderedText(doc.body);
    if (looksConfirmed(text)) return true;
    bodyCapped = capped;
  }
  return hasConfirmationInLiveRegions(doc, bodyCapped);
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

export type ConfirmMethod = "mutation" | "poll" | "url" | "none";

export interface SubmitConfirmationResult {
  confirmed: boolean;
  via: ConfirmMethod;
}

export interface SubmitConfirmationObserver {
  wait(): Promise<SubmitConfirmationResult>;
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
  let resolvedVia: ConfirmMethod = "none";
  let stopped = false;
  let settleWait: ((res: SubmitConfirmationResult) => void) | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let pollTimer: ReturnType<typeof setInterval> | undefined;
  const observers: MutationObserver[] = [];
  const observerDocs = new Map<MutationObserver, Document>();
  // Every scoped document is also polled: a rendered confirmation can appear without a mutation under the observed
  // root (a class on <html>, a stylesheet rule, a CSSOM change), so the observers alone can miss it. The poll counts only
  // a rise over the pre-click baseline (isNew), so it is a delta check like the observers.
  const polledDocs: Document[] = [];
  const cleanups: Array<() => void> = [];
  // Rendered confirmation phrases each document already shows before the click. A page that says "once your
  // application has been submitted" on the form itself must not confirm when a click re-renders or restyles that
  // text: with a non-zero baseline a delta counts only if the document now shows some phrase more often than before. Phrases
  // are compared one by one, not as a total, so a success message that replaces the form's own phrase ("once your
  // application has been submitted" giving way to "thank you for your application") counts as new.
  const baselines = new Map<Document, Map<string, number>>();
  for (const doc of opts.docs) if (doc && !baselines.has(doc)) baselines.set(doc, renderedConfirmationPhrases(doc));
  const isNewText = (doc: Document, bodyText: string): boolean => {
    const before = baselines.get(doc);
    if (!before || before.size === 0) return true;
    for (const [phrase, n] of countConfirmationPhrases(bodyText)) if (n > (before.get(phrase) ?? 0)) return true;
    return false;
  };
  const isNew = (doc: Document): boolean => {
    const before = baselines.get(doc);
    if (!before || before.size === 0) return true;
    return isNewText(doc, doc.body ? renderedText(doc.body) : "");
  };
  const hasNewConfirmationInDom = (doc: Document): boolean => {
    let bodyText = "";
    let bodyCapped = false;
    let confirmedInBody = false;
    if (doc.body) {
      const res = collectRenderedText(doc.body);
      bodyText = res.text;
      bodyCapped = res.capped;
      confirmedInBody = looksConfirmed(bodyText);
    }
    if (!confirmedInBody && !hasConfirmationInLiveRegions(doc, bodyCapped)) return false;
    return isNewText(doc, bodyText);
  };
  const domConfirmed = (): boolean => polledDocs.some(hasNewConfirmationInDom);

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

  const resolveConfirmed = (via: ConfirmMethod): void => {
    confirmed = true;
    resolvedVia = via;
    stop();
    settleWait?.({ confirmed: true, via });
  };

  const onRouteUpdate = (): void => {
    if (stopped) return;
    if (checkUrl()) resolveConfirmed("url");
  };

  const onPoll = (): void => {
    if (stopped) return;
    if (checkUrl()) { resolveConfirmed("url"); return; }
    if (domConfirmed()) resolveConfirmed("poll");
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

  const immediateResult = (): SubmitConfirmationResult | null => {
    if (confirmed) return { confirmed: true, via: resolvedVia };
    if (checkUrl()) return { confirmed: true, via: "url" };
    if (drainObservers()) return { confirmed: true, via: "mutation" };
    if (domConfirmed()) return { confirmed: true, via: "poll" };
    return null;
  };

  for (const doc of opts.docs) {
    if (!doc) continue;
    polledDocs.push(doc);
    const docWin = doc.defaultView as (Window & { MutationObserver?: typeof MutationObserver }) | null | undefined;
    const MO = opts.MutationObserver
      ?? docWin?.MutationObserver
      ?? (win as unknown as { MutationObserver?: typeof MutationObserver } | undefined)?.MutationObserver
      ?? (typeof MutationObserver !== "undefined" ? MutationObserver : undefined);
    const root = doc.body ?? doc.documentElement ?? doc;
    if (MO && root) {
      try {
        const obs = new MO((records?: MutationRecord[]) => {
          if (stopped) return;
          if (Array.isArray(records) && records.length > 0) {
            if (confirmationFromMutations(records) && isNew(doc)) resolveConfirmed("mutation");
          } else if (hasNewConfirmationInDom(doc)) {
            // Compatibility fallback for fake MutationObserver harnesses that omit MutationRecord arrays.
            resolveConfirmed("mutation");
          } else if (checkUrl()) {
            resolveConfirmed("url");
          }
        });
        obs.observe(root, {
          childList: true,
          subtree: true,
          characterData: true,
          attributes: true,
          attributeFilter: CONFIRM_ATTR_FILTER,
        });
        observers.push(obs);
        observerDocs.set(obs, doc);
      } catch {
        /* the poll (domConfirmed) still reads this document */
      }
    }
  }

  if (win?.addEventListener) {
    for (const ev of ["popstate", "hashchange"]) {
      win.addEventListener(ev, onRouteUpdate);
      cleanups.push(() => win.removeEventListener?.(ev, onRouteUpdate));
    }
    const nav = (win as unknown as { navigation?: EventTarget }).navigation;
    if (nav?.addEventListener) {
      nav.addEventListener("navigate", onRouteUpdate);
      cleanups.push(() => nav.removeEventListener?.("navigate", onRouteUpdate));
    }
  }

  return {
    stop,
    wait(): Promise<SubmitConfirmationResult> {
      const hit = immediateResult();
      if (hit) {
        stop();
        return Promise.resolve(hit);
      }
      if (stopped || timeoutMs <= 0) {
        stop();
        return Promise.resolve({ confirmed: false, via: "none" });
      }
      return new Promise<SubmitConfirmationResult>(resolve => {
        let settled = false;
        const finish = (res: SubmitConfirmationResult): void => {
          if (settled) return;
          settled = true;
          stop();
          resolve(res);
        };
        settleWait = finish;

        if (pollMs > 0 && pollMs < timeoutMs) {
          pollTimer = setInterval(onPoll, pollMs);
        }

        timer = setTimeout(() => {
          finish(immediateResult() ?? { confirmed: false, via: "none" });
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
export function waitForSubmitConfirmation(opts: WaitConfirmationOptions): Promise<SubmitConfirmationResult> {
  if (opts.startHref !== undefined) {
    return observeSubmitConfirmation({
      docs: opts.roots ? collectSameOriginDocuments(opts.doc, opts.roots, opts.win) : [opts.doc],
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

  const check = (domVia: "mutation" | "poll"): SubmitConfirmationResult | null => {
    const docs = collectSameOriginDocuments(opts.doc, opts.roots, opts.win);
    for (const d of docs) {
      if (hasConfirmationInDom(d)) return { confirmed: true, via: domVia };
      if (d !== opts.doc) {
        try {
          const childHref = d.location?.href;
          if (typeof childHref === "string" && looksConfirmedUrl(childHref)) return { confirmed: true, via: "url" };
        } catch { /* ignore */ }
      }
    }
    const curHref = getHref();
    return curHref && looksConfirmedUrl(curHref) ? { confirmed: true, via: "url" } : null;
  };

  const initial = check("poll");
  if (initial) return Promise.resolve(initial);
  if (timeoutMs <= 0) return Promise.resolve({ confirmed: false, via: "none" });

  return new Promise<SubmitConfirmationResult>(resolve => {
    let settled = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let pollTimer: ReturnType<typeof setInterval> | undefined;
    let coalesceTimer: ReturnType<typeof setTimeout> | undefined;
    const observers: MutationObserver[] = [];
    const cleanups: Array<() => void> = [];

    const finish = (res: SubmitConfirmationResult): void => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      clearTimeout(coalesceTimer);
      clearInterval(pollTimer);
      for (const observer of observers) {
        try { observer.disconnect(); } catch { /* ignore */ }
      }
      for (const fn of cleanups) fn();
      resolve(res);
    };

    const onUpdate = (domVia: "mutation" | "poll"): void => {
      const hit = check(domVia);
      if (hit) finish(hit);
    };

    const scheduleUpdate = (): void => {
      if (settled || coalesceTimer !== undefined) return;
      coalesceTimer = setTimeout(() => {
        coalesceTimer = undefined;
        if (!settled) onUpdate("mutation");
      }, MUTATION_COALESCE_MS);
    };

    const win = opts.win ?? (typeof window !== "undefined" ? window : undefined);
    const MO = opts.MutationObserver
      ?? (win as unknown as { MutationObserver?: typeof MutationObserver } | undefined)?.MutationObserver
      ?? (typeof MutationObserver !== "undefined" ? MutationObserver : undefined);
    if (MO) {
      for (const d of collectSameOriginDocuments(opts.doc, opts.roots, win)) {
        const root = d.body ?? d.documentElement ?? d;
        if (!root) continue;
        try {
          const observer = new MO(scheduleUpdate);
          observer.observe(root, {
            childList: true,
            subtree: true,
            characterData: true,
            attributes: true,
            attributeFilter: CONFIRM_ATTR_FILTER,
          });
          observers.push(observer);
        } catch {
          // Fall back to route listeners and polling if the root cannot be observed.
        }
      }
    }

    const onRoute = (): void => onUpdate("poll");
    if (win?.addEventListener) {
      for (const ev of ["popstate", "hashchange"]) {
        win.addEventListener(ev, onRoute);
        cleanups.push(() => win.removeEventListener?.(ev, onRoute));
      }
      const nav = (win as unknown as { navigation?: EventTarget }).navigation;
      if (nav?.addEventListener) {
        nav.addEventListener("navigate", onRoute);
        cleanups.push(() => nav.removeEventListener?.("navigate", onRoute));
      }
    }

    if (pollMs > 0 && pollMs < timeoutMs) {
      pollTimer = setInterval(() => onUpdate("poll"), pollMs);
    }

    timer = setTimeout(() => {
      finish(check("poll") ?? { confirmed: false, via: "none" });
    }, timeoutMs);
  });
}

/** Labels this action must not click. isFinalSubmit is false for all of them. */
export function isNotASubmit(label: string): boolean {
  const t = label.replace(/\s+/g, " ").trim();
  return /^(next|continue|save|review)\b/i.test(t) && !isFinalSubmit(t);
}

/** Ambiguous submit/apply/exit/back labels that multi-step progression must never click. */
const UNSAFE_ADVANCE_RE = /\b(submit|apply|send\s+(?:my\s+|your\s+|the\s+)?application|exit|later|draft|cancel|back|previous)\b|^save$/i;

/**
 * Strict non-submit advance control check used by the opt-in multi-step progression controller.
 * Requires `isNotASubmit(label)` and `!isFinalSubmit(label)`, and rejects ambiguous Apply,
 * Review-and-Submit, Save-and-Exit, or Back controls.
 */
export function isSafeAdvanceControl(label: string): boolean {
  const t = label.replace(/\s+/g, " ").trim();
  if (t.length === 0 || t.length > 60) return false;
  return isNotASubmit(t) && !isFinalSubmit(t) && !UNSAFE_ADVANCE_RE.test(t);
}

export type AdvanceStopReason =
  | "inactive"
  | "step_cap"
  | "final_submit_reached"
  | "auth_or_captcha"
  | "validation_error"
  | "missed_required"
  | "file_missing"
  | "needs_review"
  | "readback_failed"
  | "ambiguous_advance"
  | "no_advance_control"
  | "signature_unchanged"
  | "origin_changed"
  | "user_stopped"
  | "frame_error";

export interface AdvanceGate {
  /** Opt-in multi-step progression is currently active. */
  active: boolean;
  /** Remaining step budget (> 0 required to advance). */
  stepsRemaining: number;
  /** null when auditForm did not run. That is not a pass. */
  missed: number | null;
  /** Required file input is missing an attachment. */
  fileMissing: boolean;
  /** Number of fields requiring human review or manual action. */
  reviewCount: number;
  /** Labels of controls matching isFinalSubmit. Any final submit control halts immediately. */
  finals: string[];
  /** Candidate advance control labels found on this step. */
  advances: string[];
  /** Fields the extension wrote. held false means readback did not hold. */
  writes: { label: string; held: boolean }[];
  /** Whether a sign-in, MFA, or CAPTCHA wall is present. */
  authOrCaptcha: boolean;
  /** Whether a visible form validation error is present. */
  hasValidationError: boolean;
}

export type AdvanceDecision =
  | { advance: false; reason: AdvanceStopReason; detail: string }
  | { advance: true; label: string };

/**
 * Gate every automatic step advance through a strict non-submit check and mandatory checkpoints.
 * Never returns `{ advance: true }` if any final Submit control exists, if any required field
 * or file is missed, if any field requires review, if write readback failed, or if the advance
 * control is missing or ambiguous.
 */
export function decideAdvance(g: AdvanceGate): AdvanceDecision {
  if (!g.active) return { advance: false, reason: "inactive", detail: "Multi-step progression is not active." };
  if (g.authOrCaptcha) return { advance: false, reason: "auth_or_captcha", detail: "Sign-in, verification, or CAPTCHA detected; handing control to you." };
  if (g.finals.length > 0) return { advance: false, reason: "final_submit_reached", detail: "Final Submit control reached; review and submit yourself." };
  if (g.stepsRemaining <= 0) return { advance: false, reason: "step_cap", detail: "Step limit reached; continue manually." };
  if (g.hasValidationError) return { advance: false, reason: "validation_error", detail: "Validation error detected on this step; review before continuing." };
  if (g.missed === null) return { advance: false, reason: "missed_required", detail: "The form was not checked, so Vani did not advance." };
  if (g.missed > 0) return { advance: false, reason: "missed_required", detail: `${g.missed} required field${g.missed === 1 ? " is" : "s are"} still missed.` };
  if (g.fileMissing) return { advance: false, reason: "file_missing", detail: "A required file attachment is still missing." };
  if (g.reviewCount > 0) return { advance: false, reason: "needs_review", detail: `${g.reviewCount} field${g.reviewCount === 1 ? " needs" : "s need"} your review before advancing.` };
  const bad = g.writes.find(w => !w.held);
  if (bad) return { advance: false, reason: "readback_failed", detail: `A value Vani wrote is no longer in "${bad.label}".` };

  const safeAdvances = g.advances
    .map(l => l.replace(/\s+/g, " ").trim())
    .filter(isSafeAdvanceControl);
  if (safeAdvances.length === 0) {
    return { advance: false, reason: "no_advance_control", detail: "No safe non-submit Next/Continue control found on this step." };
  }
  if (safeAdvances.length > 1) {
    return { advance: false, reason: "ambiguous_advance", detail: `Expected one advance control, found ${safeAdvances.join(", ")}.` };
  }
  return { advance: true, label: safeAdvances[0]! };
}
