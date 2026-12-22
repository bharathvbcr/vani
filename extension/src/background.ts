// Background service worker: the single writer to the answer bank, and the
// keyboard shortcut. It makes no network requests.
import { createLock } from "./guards";
import { chunkDiagnosticPayload } from "./diagcapture";
import { type Answer, type Bank, emptyBank, ownAnswer } from "./types";
import { BASICS_HOST, type CaptureResult, MAX_OPTIONS, MAX_VALUE_CHARS, hostDisabled, mergeCapture, mergeCaptureDelta, parseBank } from "./bank";
import {
  BankUnreachableError,
  VaultDecryptionError,
  VaultLockedError,
  acknowledgeOsDiskProtection,
  disableVault,
  enableVault,
  lockVault,
  clearLocal,
  exportFillReportsJsonl,
  logActivity,
  logFillReport,
  loadBank,
  loadSnapshot,
  migrationNote,
  currentNativeTransport,
  patchAnswers,
  replaceBank,
  resetEncryptedVault,
  resetHome,
  isMacAppLinked,
  storageMode,
  unlockVault,
  updateBank,
  vaultStatus,
} from "./store";
import { CredentialOriginError, createCredentialStore, normalizeOrigin } from "./credentials";
import { type AttachResumeReply, type FillReply, MAX_JOB_URL, type SenderContext, type ToBackground, similarMessage, type ToContent, UNKNOWN_MESSAGE, checkSender, checkToBackground, isPageKind, pageSentURL, sanitizeDraftPayload, sanitizeJobStartPayload, scrubJobStartIdentifying, senderContext } from "./messages";
import { loadReviewContacts, readGet } from "./contacts";
import { bankIdentifyingWords, credentialSecrets, scrub } from "./privacy";
import { ACCEPT, AUDIT_TAB_TIMEOUT_MS, type CheckConfirmReply, FILL_BUSY, type FanOut, type FrameStore, MAX_FRAMES_PER_TAB, MAX_TABS, auditTab, createFrameRegistry, fanOut, mergeFill, toFrames } from "./frames";
import { countsOf } from "./fillpanel";
import { createSimilarCache, createSimilarTimings, splitSimilarTiming, withSimilarCalls } from "./simcache";
import { createDrafter, draftHelp } from "./draft";
import { type OfferStore, type StoredOffer, createBroker, pageKey, parseFindKey, postingKey } from "./applied";
import { classifyHost } from "./jobsites";
import { reconcileDynamicHostScripts } from "./customhosts";
import { parseFindRow } from "./jobrow";
import { createFindCache } from "./jobfind";
import { checkResumeFile, checkResumeName, legacyResumeInfo, resumeKey, reuseLegacyResume, runResume } from "./resume";
import { coverKey, runCover } from "./cover";
import { createBrowserAttachmentStore } from "./attachmentstore";
import { askWithin, budgeted } from "./nativewait";
import { type Exit, type FillReport, type FillReportMeta, type FillReportRow, MAX_MS, type SubmitOutcome, type SubmitReport, validateFillReport, validateFillReportMeta } from "./fillreportwire";
import {
  CONFIRM_WAIT_MS,
  POST_REDIRECT_CONFIRM_WAIT_MS,
  type SubmitRecord,
  type SubmitStore,
  createSubmitTracker,
} from "./submit";
import { type SessionMapBacking, createSessionMapStore } from "./sessionstore";
import {
  FILL_GATE_TTL_MS,
  FILL_LEASE_KEY,
  type FillLeaseRecord,
  createFillLeaseStore,
} from "./filllease";
import {
  DEFAULT_STEP_WAIT_MS,
  FLOW_STORE_KEY,
  type FlowHaltReason,
  type FrameStepEvaluation,
  type MultiStepFlowRecord,
  aggregateStepEvaluations,
  combineFrameSignatures,
  createFlowStore,
  flowHaltMessage,
  originOfUrl,
} from "./multistep";
import {
  type TabJobEntry,
  originOfURL,
  sanitizeTabJobEntry,
} from "./tabcontext";
import {
  MAX_TAB_JOBS,
  TAB_JOB_TTL_MS,
  type TabJobResult,
  createTabJobResolver,
  isFoundJobReply,
  normalizeResolvedJobUrl,
} from "./tabjobresolver";

const draft = createDrafter();

/** The build id build.ts injected; "" when the script was not bundled (tests, live checks). */
const BUILD = typeof VANI_BUILD_ID === "string" ? VANI_BUILD_ID : "";

/** Frames per fill that get a "did not answer" report: a page with many broken frames must not flood the log. */
const MAX_FRAME_REPORTS = 10;

/** The host of a page URL, or null. */
function hostOfURL(u: string | undefined): string | null {
  try { return new URL(u ?? "").hostname || null; } catch { return null; }
}

const FRAME_NO_ANSWER_ROW: FillReportRow = {
  reason: "frame_no_answer", kind: "", widget: "", cls: "standard", label: "", name: "", automationId: "", autocomplete: "", required: false, options: 0,
};

function bgReport(
  trigger: "frames" | "submit",
  exit: Exit,
  rows: FillReportRow[],
  host: string,
  topHost: string,
  submit?: SubmitReport,
  attemptId?: string,
): FillReport | null {
  const portal = classifyHost(host) ?? classifyHost(topHost) ?? "other";
  const raw: Record<string, unknown> = {
    v: 2, trigger, exit, portal,
    scan: { fields: 0, capped: false, nodesCapped: false, unread: 0 },
    filled: 0, rowsDropped: 0, rows,
  };
  if (submit) raw.submit = submit;
  if (attemptId) raw.attemptId = attemptId;
  return validateFillReport(raw);
}

/** Opaque correlation id per tab issued on fillRun; cleared on tab close or cross-origin navigation. */
const tabAttemptIds = new Map<number, { id: string; origin?: string }>();
const MAX_TAB_ATTEMPTS = 128;

function setTabAttemptId(tabId: number, id: string, origin?: string): void {
  tabAttemptIds.delete(tabId);
  tabAttemptIds.set(tabId, { id, origin });
  if (tabAttemptIds.size > MAX_TAB_ATTEMPTS) {
    const oldest = tabAttemptIds.keys().next().value;
    if (oldest !== undefined) tabAttemptIds.delete(oldest);
  }
}

function getTabAttemptId(tabId: number | undefined): string | undefined {
  return tabId === undefined ? undefined : tabAttemptIds.get(tabId)?.id;
}

/**
 * Report a validated fill report for hosts the browser named (never the page). Dropped silently, nothing sent, when the
 * owner turned Vani off for any of those hosts or the bank that says so cannot be read. The Mac app call is not awaited.
 * `held` is a bank the caller already read fresh for this same burst (reportSilentFrames); otherwise it is read fresh here.
 */
async function sendFillReport(report: FillReport, host: string, topHost: string, held?: Bank): Promise<void> {
  if (held === undefined) {
    try {
      held = await loadBank({ fresh: true }); // the owner's disabled list as it is now, as capture reads it
    } catch {
      return;
    }
  }
  if ([host, topHost].some(h => hostDisabled(held, h))) return;
  const meta = validateFillReportMeta({ host, topHost, version: chrome.runtime.getManifest().version, build: BUILD, dropped: 0 });
  if (meta === null) return;
  const { dropped: _dropped, ...rest } = meta;
  void logFillReport(report, rest);
}

/** Build and dispatch a background-originated submit FillReport without blocking the submission result. */
async function emitBackgroundSubmitReport(
  tabId: number | undefined,
  submit: SubmitReport,
  exit: Exit = "done",
  url?: string,
  tabURL?: string,
  rows: FillReportRow[] = [],
): Promise<void> {
  try {
    const tu = tabURL ?? (tabId !== undefined
      ? await namedTab(tabId)
      : (await chrome.tabs.query({ active: true, currentWindow: true }))[0])?.url;
    const th = hostOfURL(tu), h = hostOfURL(url) ?? th;
    if (!h) return;
    const topHost = th ?? h;
    if (submit.confirmMs !== undefined) submit.confirmMs = Math.min(MAX_MS, Math.max(0, submit.confirmMs | 0));
    const report = bgReport("submit", exit, rows, h, topHost, submit, getTabAttemptId(tabId));
    if (report) await sendFillReport(report, h, topHost);
  } catch { /* a report is never worth failing a submit */ }
}

function str(x: unknown): string {
  return typeof x === "string" ? x : "";
}

// Serialize every read-modify-write: two tabs capturing at once must not lose
// one another's answers. (The store also retries on a conflicting write from
// another process, e.g. the Safari extension.)
const locked = createLock();

async function update(fn: (b: Bank) => Bank): Promise<Bank> {
  return locked(() => updateBank(fn));
}

export type NativeOpBudgetKey =
  | "default"
  | "jobStart"
  | "jobResult"
  | "jobsIngest"
  | "diagnosticBundle"
  | "similar"
  | "contactsShort"
  | "contactsChoose"
  | "credentials";

/**
 * Extension-side native-call deadline budgets (ms). Each budget leaves headroom above the
 * corresponding Swift XPC / host timeout so the Mac app's own coded error (such as `code: "agent"`
 * or `"timeout"`) arrives before the extension timer fires and masks it as `"unreachable"`:
 *  - default (jobFind, jobMark, resume/cover ops): 10_000 ms (XPCAgentClient.callTimeout = 5 s; Chrome host JobsClient = 8 s)
 *  - jobStart / jobResult:                         15_000 ms (XPCAgentClient.jobCallTimeout = 10 s + NativeLanes.defaultMaxWaits[.jobs] = 4 s)
 *  - jobsIngest:                                   40_000 ms (XPCAgentClient.ingestCallTimeout = 35 s; JobsClient.ingestTimeout = 30 s)
 *  - similar:                                      10_000 ms (SimilarOp.xpcCallSeconds = 9 s; SimilarOp.processSeconds = 7 s)
 *  - contactsShort (get, put, list, import):       15_000 ms (ContactsOp.shortXPCSeconds = 13 s; ContactsOp.shortTimeout = 8 s)
 *  - contactsChoose (choose):                      55_000 ms (ContactsOp.chooseXPCSeconds = 50 s; ContactsOp.chooseTimeout = 45 s)
 *  - credentials (Keychain credPut/Get/List/Del):  10_000 ms
 */
export const NATIVE_OP_BUDGET_MS: Readonly<Record<NativeOpBudgetKey, number>> = {
  default: 10_000,
  jobStart: 15_000,
  jobResult: 15_000,
  jobsIngest: 40_000,
  diagnosticBundle: 40_000,
  similar: 10_000,
  contactsShort: 15_000,
  contactsChoose: 55_000,
  credentials: 10_000,
};

export const SIMILAR_MS = NATIVE_OP_BUDGET_MS.similar;
export const CONTACTS_SHORT_MS = NATIVE_OP_BUDGET_MS.contactsShort;
export const CONTACTS_CHOOSE_MS = NATIVE_OP_BUDGET_MS.contactsChoose;
export const CREDENTIALS_MS = NATIVE_OP_BUDGET_MS.credentials;

const credentials = createCredentialStore({
  storageMode,
  nativeCall: msg => native(msg, CREDENTIALS_MS),
  local: {
    get: k => chrome.storage.local.get(k),
    set: i => chrome.storage.local.set(i),
    remove: k => chrome.storage.local.remove(k),
  },
  get session() {
    const s = chrome.storage?.session;
    return s
      ? {
          get: (k: string | string[]) => s.get(k),
          set: (i: Record<string, unknown>) => s.set(i),
          ...(typeof s.remove === "function" ? { remove: (k: string | string[]) => s.remove(k) } : {}),
        }
      : undefined;
  },
});

function credErrorReply(e: unknown): { error: string; code: string } {
  if (e instanceof VaultLockedError) return { error: e.message, code: "vault_locked" };
  if (e instanceof VaultDecryptionError) return { error: e.message, code: "vault_decrypt_failed" };
  if (e instanceof BankUnreachableError) return { error: e.message, code: "unreachable" };
  if (e instanceof CredentialOriginError) return { error: e.message, code: "bad_request" };
  return { error: e instanceof Error ? e.message : String(e), code: "error" };
}

/** Target origin for credential operations: pages derive it exclusively from SenderContext; popup supplies an explicit origin. */
function credentialOrigin(ctx: SenderContext, msg: { origin?: string }): string | null {
  if (isPageKind(ctx.kind)) return normalizeOrigin(ctx.origin);
  return normalizeOrigin(msg.origin);
}

const SIMILAR_KEY = "vani.similarCache";
/** Replies of the meaning check, kept in memory only (simcache.ts). Exported for the tests to clear. */
export const similarCache = createSimilarCache(Date.now);
// Drop any entries an earlier build persisted in chrome.storage.session so serialized request texts never linger there.
try {
  void chrome.storage?.session?.remove?.(SIMILAR_KEY)?.catch?.(() => undefined);
} catch { /* session storage unavailable */ }

/** The meaning check's calls by frame, with what answered each and the Mac app's own time for it, until that frame's fill
 *  report takes them (ms.similar). The page never supplies or sees these. */
const similarTimings = createSimilarTimings(Date.now);

/** A page frame's key in similarTimings, or null for a sender with no tab or frame. */
function frameKey(ctx: SenderContext): string | null {
  return ctx.tabId === undefined || ctx.frameId === undefined ? null : `${ctx.tabId}:${ctx.frameId}`;
}

/** One bounded native call. `ms` is the transport's only timer for this call; an unreachable host is a coded reply, never a throw. */
const CONTAINMENT_CONTACTS_BUDGET_MS = 15_000;

/**
 * Load Jarvis catalog contacts at the background trust boundary using only `contacts.get`.
 * Always asks the host live (no negative cache: Jarvis may have been configured since the last ask); the first key is a
 * probe, so a host without Jarvis costs one call. Fails closed when Jarvis is configured and unreachable; returns
 * `{ ok: true, contacts: {} }` when Jarvis is absent.
 */
async function loadBackgroundContacts(): Promise<{ ok: true; contacts: Record<string, string> } | { ok: false; note: string }> {
  const until = Date.now() + CONTAINMENT_CONTACTS_BUDGET_MS;
  return loadReviewContacts(async key => readGet(await askWithin(until, budgetMs => {
    const call = budgeted(native, budgetMs);
    return call({ op: "contacts", request: { op: "get", key } }, CONTACTS_SHORT_MS);
  })));
}

export async function native(msg: object, ms = NATIVE_OP_BUDGET_MS.default): Promise<unknown> {
  try {
    return await currentNativeTransport()(msg, ms);
  } catch {
    return { error: "the Vani Apply Mac app isn't reachable", code: "unreachable" };
  }
}

/** A resume-open reply for the popup or the page: name and size, or an error. Never the PDF. */
function withoutResumeBytes(r: unknown): unknown {
  if (typeof r !== "object" || r === null || Array.isArray(r) || !("pdf" in r)) return r;
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(r)) if (k !== "pdf") out[k] = v;
  return out;
}

function replyRecord(r: unknown): Record<string, unknown> | null {
  return typeof r === "object" && r !== null && !Array.isArray(r) ? r as Record<string, unknown> : null;
}

function isFoundResume(r: unknown): boolean {
  const o = replyRecord(r);
  return o?.found === true && typeof o.name === "string";
}

function isMissingResume(r: unknown): boolean {
  return replyRecord(r)?.found === false;
}

function isHostError(r: unknown): boolean {
  return typeof replyRecord(r)?.error === "string";
}

/** How many other frames of a tab are asked whether they have a resume. More than this is "several", unasked. */
const MAX_FRAME_PROBES = 8;
/** One probe. The whole scan is this times the cap, and a down host stops at the first error. */
const FRAME_PROBE_MS = 2_000;
const NOTE_MS = 1_000;
const BADGE_MS = 4_000;

/** The tab the popup named, read here. A missing tab is null. The message's own URL is not used. */
async function namedTab(tabId: number): Promise<{ id: number; url: string } | null> {
  try {
    const t = await chrome.tabs.get(tabId);
    return { id: tabId, url: typeof t?.url === "string" ? t.url : "" };
  } catch {
    return null;
  }
}

/** The tab the popup is looking at, while the popup is open. A miss is null. */
async function activeTab(): Promise<{ id?: number; url: string } | null> {
  try {
    const tabs = await chrome.tabs.query({ active: true, currentWindow: true });
    const t = tabs[0];
    if (!t) return null;
    return { id: t.id, url: typeof t.url === "string" ? t.url : "" };
  } catch {
    return null;
  }
}

function withResumeKey(info: unknown, key: string): unknown {
  const o = replyRecord(info);
  if (!o || o.found !== true) return info;
  return withoutResumeBytes({ ...o, key });
}

const browserAttachments = createBrowserAttachmentStore();
export { browserAttachments };

/**
 * Attachment transport for resume/cover operations: tries bounded `native(...)` first (avoiding
 * unbudgeted `ping` probes), and falls back to browser-local `browserAttachments.dispatch` only
 * when the native host is unreachable AND this install is not linked to the Mac app.
 */
async function attachmentOp(budgetMs?: number, timeoutMs = NATIVE_OP_BUDGET_MS.default): Promise<(op: object) => Promise<unknown>> {
  const call = budgeted(native, budgetMs);
  return async (op: object) => {
    const r = await call(op, timeoutMs);
    if (replyRecord(r)?.code !== "unreachable") return r;
    try { if (await isMacAppLinked()) return r; } catch { return r; }
    return browserAttachments.dispatch(op);
  };
}

/**
 * Resumes saved for frames of this tab other than the top page. The top page wins when it has one,
 * so this runs only after the top page's own lookup said there is none. One hit is that frame.
 * Two hits, or more candidates than the probe cap, are "several": nothing is chosen.
 */
async function probeOtherFrames(tabId: number, topKey: string | null): Promise<
  | { kind: "none" }
  | { kind: "several" }
  | { kind: "one"; url: string; key: string; info: unknown }
  | { kind: "error"; reply: unknown }
> {
  let pages: string[] = [];
  try { pages = await frameRegistry.pages(tabId); } catch { return { kind: "none" }; }
  const seen = new Set<string>();
  const candidates: { url: string; key: string }[] = [];
  for (const url of pages) {
    const key = resumeKey(url);
    if (!key || key === topKey || seen.has(key)) continue;
    seen.add(key);
    candidates.push({ url, key });
    if (candidates.length > MAX_FRAME_PROBES) return { kind: "several" };
  }
  const opFn = await attachmentOp(undefined, FRAME_PROBE_MS);
  const hits: { url: string; key: string; info: unknown }[] = [];
  for (const c of candidates) {
    const info = await runResume({ type: "resumeInfo", url: c.url }, opFn);
    if (isHostError(info)) return { kind: "error", reply: info };
    if (!replyRecord(info)) return { kind: "error", reply: { error: "the Vani Apply Mac app isn't reachable", code: "unreachable" } };
    if (isFoundResume(info)) {
      hits.push({ ...c, info });
      if (hits.length > 1) return { kind: "several" };
    } else if (!isMissingResume(info)) {
      return { kind: "error", reply: info };
    }
  }
  if (hits.length === 1) return { kind: "one", url: hits[0]!.url, key: hits[0]!.key, info: hits[0]!.info };
  return { kind: "none" };
}

/** Tell the page Preview opened, so the note survives the popup closing. A page with no content script gets a toolbar badge. The name is checked; the page URL is not sent. */
async function confirmOpened(tabId: number | undefined, reply: unknown): Promise<void> {
  const o = replyRecord(reply);
  if (!o || o.ok !== true || tabId === undefined) return;
  const name = checkResumeName(o.name);
  let shown = false;
  if (name) {
    try {
      const r = await Promise.race([
        chrome.tabs.sendMessage(tabId, { type: "resumeNoted", name } satisfies ToContent, { frameId: 0 }),
        new Promise<never>((_, reject) => setTimeout(() => reject(new Error("note timeout")), NOTE_MS)),
      ]);
      shown = replyRecord(r)?.shown === true;
    } catch {
      shown = false;
    }
  }
  if (!shown) await pdfBadge(tabId);
}

async function pdfBadge(tabId: number): Promise<void> {
  const action = chrome.action;
  if (!action) return;
  try {
    const current = await action.getBadgeText({ tabId });
    // A "✓?" marks a question waiting. Covering it would also clear it four seconds later.
    if (current !== "" && current !== "PDF") return;
    await action.setBadgeText({ tabId, text: "PDF" });
    await action.setBadgeBackgroundColor({ tabId, color: "#2e8b57" });
  } catch { return; }
  setTimeout(() => {
    void action.getBadgeText({ tabId }).then(text => {
      if (text === "PDF") return action.setBadgeText({ tabId, text: "" });
    }).catch(() => undefined);
  }, BADGE_MS);
}

/**
 * The popup's (and picker's) resume row. `tabId` is re-read with chrome.tabs.get. A key is opened only when it is
 * that page, or one frame of that tab. When `expectedUrl` is given (a picker pinned to one job), the live tab must
 * still host `resumeKey(expectedUrl)`, as its top URL or as a registered frame, before the tab's frames are probed;
 * a tab that moved on, or is gone, is not probed and only `expectedUrl` itself is looked up.
 */
async function popupResumeInfo(tabId: number, expectedUrl?: string): Promise<unknown> {
  const opFn = await attachmentOp();
  const expectedKey = expectedUrl !== undefined ? resumeKey(expectedUrl) : null;
  const pinned = async (): Promise<unknown> => {
    if (expectedUrl === undefined) return { found: false };
    const info = await runResume({ type: "resumeInfo", url: expectedUrl }, opFn);
    return expectedKey && isFoundResume(info) ? withResumeKey(info, expectedKey) : withoutResumeBytes(info);
  };
  const tab = await namedTab(tabId);
  if (!tab) return pinned();
  const topKey = resumeKey(tab.url);
  if (expectedUrl !== undefined) {
    if (!expectedKey) return pinned();
    let verified = topKey === expectedKey;
    if (!verified) {
      let pages: string[] = [];
      try { pages = await frameRegistry.pages(tab.id); } catch { pages = []; }
      verified = pages.some(u => resumeKey(u) === expectedKey);
    }
    if (!verified) return pinned();
  }
  if (topKey) {
    const info = await runResume({ type: "resumeInfo", url: tab.url }, opFn);
    if (isFoundResume(info)) return withResumeKey(info, topKey);
    if (!isMissingResume(info)) return withoutResumeBytes(info);
  }
  const probe = await probeOtherFrames(tab.id, topKey);
  if (probe.kind === "error") return withoutResumeBytes(probe.reply);
  if (probe.kind === "several") return { found: false, several: true };
  if (probe.kind === "one") return withResumeKey(probe.info, probe.key);
  return { found: false };
}

/** The popup's View. No key: the active tab, then its one embed. A key that is no longer on the tab opens nothing. */
async function popupResumePreview(key: string | undefined, tabId: number | undefined): Promise<unknown> {
  const tab = tabId !== undefined ? await namedTab(tabId) : await activeTab();
  if (!tab) return { found: false };
  const topKey = resumeKey(tab.url);
  const claimed = key && key.length > 0 ? key : undefined;
  const open = async (url: string) => withoutResumeBytes(await runResume({ type: "resumeOpen", url }, native));
  const finish = async (reply: unknown) => {
    await confirmOpened(tab.id, reply);
    return reply;
  };
  if (claimed) {
    if (topKey && claimed === topKey) return finish(await open(tab.url));
    if (tab.id === undefined) return { found: false, changed: true };
    const pages = await frameRegistry.pages(tab.id);
    const match = pages.find(u => resumeKey(u) === claimed);
    if (!match) return { found: false, changed: true };
    return finish(await open(match));
  }
  if (!topKey) return { found: false };
  const opened = await open(tab.url);
  if (!isMissingResume(opened)) return finish(opened);
  if (tab.id === undefined) return opened;
  const probe = await probeOtherFrames(tab.id, topKey);
  if (probe.kind === "error") return withoutResumeBytes(probe.reply);
  if (probe.kind === "several") return { found: false, several: true };
  if (probe.kind === "one") return finish(await open(probe.url));
  return opened;
}

// Offers to mark a job Applied are kept per tab in chrome.storage.session, so a stopped
// worker still has them when the confirmation page loads (memory only where that API is
// missing). Nothing is ever marked unasked.
const OFFERS_KEY = "vani.appliedOffers";
const offerStore: OfferStore | undefined = chrome.storage.session
  ? {
    load: async () => {
      const r = (await chrome.storage.session!.get(OFFERS_KEY))[OFFERS_KEY];
      return typeof r === "object" && r !== null && !Array.isArray(r) ? r as Record<string, StoredOffer> : {};
    },
    save: offers => chrome.storage.session!.set({ [OFFERS_KEY]: offers }),
  }
  : undefined;
/** Every jobFind of this worker (the panel's row, the resume offer's key, the Submit signal) goes through one lookup per page. Exported for the tests to clear. */
const rawFindCache = createFindCache({ native: url => native({ op: "jobFind", url }) });

function chromeSessionBacking<T>(key: string): SessionMapBacking<T> | undefined {
  if (!chrome.storage.session) return undefined;
  return {
    load: async () => {
      const r = (await chrome.storage.session!.get(key))[key];
      return typeof r === "object" && r !== null && !Array.isArray(r) ? r as Record<string, T> : {};
    },
    save: entries => chrome.storage.session!.set({ [key]: entries }),
  };
}

// The frames of each tab whose content script started, for the popup to ask one by one (frames.ts).
const FRAMES_KEY = "vani.frames";
const frameRegistry = createFrameRegistry({
  store: chrome.storage.session
    ? {
      load: async () => {
        const r = (await chrome.storage.session!.get(FRAMES_KEY))[FRAMES_KEY];
        return typeof r === "object" && r !== null && !Array.isArray(r) ? r as Awaited<ReturnType<FrameStore["load"]>> : {};
      },
      save: v => chrome.storage.session!.set({ [FRAMES_KEY]: v }),
    }
    : undefined,
});

// Per-tab resolved jobFind reply kept in chrome.storage.session so multi-step /apply
// navigations without a posting ID retain repeat-apply, form-note, posting-key, and Mark Applied visibility
// for both scored and unscored tracked jobs.
const TAB_JOB_KEY = "vani.tabJobContext";

const tabJobStore = createSessionMapStore<TabJobEntry<TabJobResult>>({
  store: chromeSessionBacking<TabJobEntry<TabJobResult>>(TAB_JOB_KEY),
  maxEntries: MAX_TAB_JOBS,
  sanitize: raw => {
    const entry = sanitizeTabJobEntry<TabJobResult>(raw, Date.now());
    return entry && isFoundJobReply(entry.result) ? entry : null;
  },
  sortKey: e => e.expires,
});

const tabJobResolver = createTabJobResolver({
  findCache: rawFindCache,
  frameRegistry,
  tabJobStore,
  ttlMs: TAB_JOB_TTL_MS,
});

export async function clearTabJobContext(tabId?: number): Promise<void> {
  await tabJobResolver.clear(tabId);
}

export const findCache = {
  find: rawFindCache.find,
  clear() {
    rawFindCache.clear();
    void clearTabJobContext();
  },
};

// Pending/unconfirmed explicit submit records per tab in chrome.storage.session so full-page
// HTTP POST redirects and MV3 service worker restarts stay coordinated and auto-expire cleanly.
const SUBMIT_PENDING_KEY = "vani.submitPending";
const submitStore: SubmitStore | undefined = chrome.storage.session
  ? {
    load: async () => {
      const r = (await chrome.storage.session!.get(SUBMIT_PENDING_KEY))[SUBMIT_PENDING_KEY];
      return typeof r === "object" && r !== null && !Array.isArray(r) ? r as Record<string, SubmitRecord> : {};
    },
    save: records => chrome.storage.session!.set({ [SUBMIT_PENDING_KEY]: records }),
  }
  : undefined;

export const submitTracker = createSubmitTracker({ store: submitStore });

// Per-tab multi-step flow state persisted in chrome.storage.session so SPA transitions,
// full-page reloads, and MV3 service worker restarts resume safely within tab and origin bounds.
export const flowStore = createFlowStore({
  store: chromeSessionBacking<MultiStepFlowRecord>(FLOW_STORE_KEY),
});

/** Tunable timings for multi-step transition waits and reload resume debounce (overridden in tests). */
export const multiStepConfig = {
  stepWaitMs: DEFAULT_STEP_WAIT_MS,
  resumeDelayMs: 250,
};

const inFlightFlowSteps = new Map<number, string>();
const flowTransitionTimers = new Map<number, ReturnType<typeof setTimeout>>();
const flowResumeTimers = new Map<number, ReturnType<typeof setTimeout>>();

function clearFlowTimers(tabId: number): void {
  const t = flowTransitionTimers.get(tabId);
  if (t !== undefined) { clearTimeout(t); flowTransitionTimers.delete(tabId); }
  const r = flowResumeTimers.get(tabId);
  if (r !== undefined) { clearTimeout(r); flowResumeTimers.delete(tabId); }
}

async function broadcastFlowSync(tabId: number, msg: Extract<ToContent, { type: "flowSync" }>): Promise<void> {
  try {
    const ids = await frameRegistry.list(tabId);
    const targets = ids.length > 0 ? ids : [0];
    await fanOut(
      targets,
      frameId => chrome.tabs.sendMessage(tabId, msg satisfies ToContent, { frameId }),
      (x: unknown): x is { ok: boolean } => ACCEPT.flowSync(x),
      STILL_FILLING_MS,
    );
  } catch { /* sync notice never fails a flow */ }
}

async function haltMultiStepFlow(
  tabId: number,
  flowId: string | undefined,
  reason: FlowHaltReason,
  detail?: string,
  stepCount?: number,
  maxSteps?: number,
): Promise<void> {
  clearFlowTimers(tabId);
  await flowStore.clear(tabId, flowId);
  await broadcastFlowSync(tabId, {
    type: "flowSync",
    active: false,
    ...(flowId ? { flowId } : {}),
    reason,
    detail: flowHaltMessage(reason, detail),
    ...(stepCount !== undefined ? { stepCount } : {}),
    ...(maxSteps !== undefined ? { maxSteps } : {}),
  });
}

async function evaluateFlowFrames(tabId: number, flowId: string): Promise<FrameStepEvaluation[]> {
  try {
    const r = await toFrames<Omit<FrameStepEvaluation, "frameId">>(
      { type: "flowEvaluate", flowId },
      { registered: id => frameRegistry.list(id), tabId, timeoutMs: 5_000 },
    );
    return r.answered.map(a => ({ frameId: a.frameId, ...a.reply }));
  } catch {
    return [];
  }
}

function scheduleFlowTransitionTimeout(tabId: number, flowId: string, lastSignature: string): void {
  const prev = flowTransitionTimers.get(tabId);
  if (prev !== undefined) clearTimeout(prev);
  const timer = setTimeout(() => {
    flowTransitionTimers.delete(tabId);
    void (async () => {
      const live = await flowStore.get(tabId);
      if (!live || live.flowId !== flowId || live.state !== "waiting_transition") return;
      const evals = await evaluateFlowFrames(tabId, flowId);
      const nextSig = combineFrameSignatures(evals);
      if (nextSig && nextSig !== lastSignature) {
        const resumed = await flowStore.markRunning(tabId, flowId, nextSig);
        if (resumed) void runMultiStepStep(tabId, flowId);
        return;
      }
      await haltMultiStepFlow(tabId, flowId, "stagnation", undefined, live.stepCount, live.maxSteps);
    })().catch(() => undefined);
  }, multiStepConfig.stepWaitMs);
  flowTransitionTimers.set(tabId, timer);
}

function scheduleFlowResume(tabId: number, flowId: string): void {
  const prev = flowResumeTimers.get(tabId);
  if (prev !== undefined) clearTimeout(prev);
  const timer = setTimeout(() => {
    flowResumeTimers.delete(tabId);
    void (async () => {
      const live = await flowStore.get(tabId);
      if (!live || live.flowId !== flowId || live.state !== "waiting_transition") return;
      clearFlowTimers(tabId);
      const running = await flowStore.markRunning(tabId, flowId);
      if (running) void runMultiStepStep(tabId, flowId);
    })().catch(() => undefined);
  }, multiStepConfig.resumeDelayMs);
  flowResumeTimers.set(tabId, timer);
}

async function runMultiStepStep(tabId: number, flowId: string): Promise<void> {
  if (inFlightFlowSteps.get(tabId) === flowId) return;
  inFlightFlowSteps.set(tabId, flowId);
  try {
    const flow = await flowStore.get(tabId);
    if (!flow || flow.flowId !== flowId) return;
    if (flow.stepCount >= flow.maxSteps) {
      await haltMultiStepFlow(tabId, flowId, "max_steps", undefined, flow.stepCount, flow.maxSteps);
      return;
    }
    await broadcastFlowSync(tabId, {
      type: "flowSync",
      active: true,
      flowId,
      state: "running",
      stepCount: flow.stepCount,
      maxSteps: flow.maxSteps,
    });

    // Coordinate with fillLeases via runTabFill so two fills never run concurrently in one tab.
    const fillRes = await runTabFill(tabId, { type: "fill" });
    if ("error" in fillRes) {
      const msg = fillRes.error === FILL_BUSY
        ? "Stopped: a fill is already running in this tab."
        : `Stopped: ${fillRes.error}`;
      await haltMultiStepFlow(tabId, flowId, "fill_error", msg, flow.stepCount, flow.maxSteps);
      return;
    }

    const afterFill = await flowStore.get(tabId);
    if (!afterFill || afterFill.flowId !== flowId) return;

    const evals = await evaluateFlowFrames(tabId, flowId);
    const decision = aggregateStepEvaluations(evals, {
      stepCount: afterFill.stepCount,
      maxSteps: afterFill.maxSteps,
    });
    if (decision.action === "halt") {
      await haltMultiStepFlow(tabId, flowId, decision.reason, decision.detail, afterFill.stepCount, afterFill.maxSteps);
      return;
    }

    // Persist waiting_transition strictly before clicking Next so full-page reloads resume reliably.
    let waiting: MultiStepFlowRecord | null = null;
    try {
      waiting = await flowStore.markWaiting(tabId, flowId, decision.signature, true);
    } catch {
      await haltMultiStepFlow(tabId, flowId, "fill_error", "Stopped: could not save multi-step state.", afterFill.stepCount, afterFill.maxSteps);
      return;
    }
    if (!waiting) return;

    await broadcastFlowSync(tabId, {
      type: "flowSync",
      active: true,
      flowId,
      state: "waiting_transition",
      stepCount: waiting.stepCount,
      maxSteps: waiting.maxSteps,
    });
    scheduleFlowTransitionTimeout(tabId, flowId, decision.signature);

    const adv = await fanOut(
      [decision.frameId],
      frameId => chrome.tabs.sendMessage(tabId, {
        type: "flowAdvance",
        flowId,
        expectedLabel: decision.label,
        lastSignature: decision.signature,
        timeoutMs: multiStepConfig.stepWaitMs,
      } satisfies ToContent, { frameId }),
      (x: unknown): x is { clicked: boolean; reason?: FlowHaltReason; detail?: string } => ACCEPT.flowAdvance(x),
      5_000,
    );
    if (adv.answered.length > 0 && adv.answered[0]!.reply.clicked === false) {
      const r = adv.answered[0]!.reply;
      await haltMultiStepFlow(tabId, flowId, r.reason ?? "no_advance_button", r.detail, waiting.stepCount, waiting.maxSteps);
    }
  } finally {
    if (inFlightFlowSteps.get(tabId) === flowId) inFlightFlowSteps.delete(tabId);
  }
}

// Single-use, short-lived grants armed by the toolbar popup when starting `crawlToVani` with
// `saveSearch: true`. Persisted in chrome.storage.session so a multi-page crawl survives the
// popup closing or an MV3 worker restart, and consumed atomically on batch 0 for the exact
// `(tabId, pageOrigin)`.
const SAVE_SEARCH_GRANTS_KEY = "vani.saveSearchGrants";
const SAVE_SEARCH_GRANT_TTL_MS = 15 * 60 * 1000;
const MAX_SAVE_SEARCH_GRANTS = 32;

interface SaveSearchGrant {
  origin: string;
  expires: number;
}

const saveSearchGrantStore = createSessionMapStore<SaveSearchGrant>({
  store: chromeSessionBacking<SaveSearchGrant>(SAVE_SEARCH_GRANTS_KEY),
  maxEntries: MAX_SAVE_SEARCH_GRANTS,
  sanitize: raw => {
    if (typeof raw !== "object" || raw === null || Array.isArray(raw)) return null;
    const r = raw as Record<string, unknown>;
    if (typeof r.origin !== "string" || !r.origin.startsWith("https://")) return null;
    if (typeof r.expires !== "number" || !Number.isFinite(r.expires) || r.expires <= Date.now()) return null;
    return { origin: r.origin, expires: r.expires };
  },
  sortKey: e => e.expires,
});

async function armSaveSearchGrant(tabId: number, origin: string): Promise<void> {
  const key = String(tabId);
  const expires = Date.now() + SAVE_SEARCH_GRANT_TTL_MS;
  await saveSearchGrantStore.withLock(async io => {
    const live = await io.read();
    live[key] = { origin, expires };
    await io.write(live);
  });
}

async function consumeSaveSearchGrant(tabId: number, origin: string): Promise<boolean> {
  const key = String(tabId);
  return saveSearchGrantStore.withLock(async io => {
    const live = await io.read();
    const entry = live[key];
    if (!entry || entry.origin !== origin || entry.expires <= Date.now()) return false;
    delete live[key];
    await io.write(live);
    return true;
  });
}

async function clearSaveSearchGrant(tabId?: number): Promise<void> {
  if (tabId === undefined) {
    await saveSearchGrantStore.clear();
    return;
  }
  const key = String(tabId);
  await saveSearchGrantStore.withLock(async io => {
    const live = await io.read();
    if (!(key in live)) return;
    delete live[key];
    await io.write(live);
  });
}

interface SubmitWaiter {
  onLoading(): void;
  onComplete(): void;
  onFrameReady(): void;
  onRemoved(): void;
}
/** Tabs currently in the middle of a top-level load (status === "loading"). */
const tabLoading = new Set<number>();
/** Active popup submitPage requests waiting for a tab's post-redirect document to finish loading. */
const pendingSubmitWaiters = new Map<number, SubmitWaiter>();
/** Active popup submitPage requests notified when submitConfirm confirms the tab during toFrames. */
const pendingSubmitConfirmed = new Map<number, () => void>();
/** Deduplicates concurrent post-redirect confirmation checks per (tabId, attemptId) so a stale check never hijacks a newer attempt. */
const inFlightConfirmChecks = new Map<string, Promise<{ sent: boolean; code?: string; detail?: string } | null>>();

const sameAppKey = (url: string | undefined, expected: string | undefined): boolean =>
  Boolean(url && expected && postingKey(url) === expected);

const buildCheckConfirmMsg = (rec: SubmitRecord, expectedOrigin?: string): ToContent => ({
  type: "checkConfirm",
  ...(rec.attemptId ? { attemptId: rec.attemptId } : {}),
  ...(expectedOrigin ? { expectedOrigin } : {}),
});

const replyConfirmsAttempt = (r: CheckConfirmReply, id: string | undefined): boolean =>
  r.confirmed === true && (r.attemptId === undefined || id === undefined || r.attemptId === id);

/**
 * Create the passive Mark Applied offer for a confirmed submission and ask the top frame
 * to display it via applied.resume() without automatically marking the job Applied.
 */
async function notifyAppliedAfterConfirm(
  tabId: number | undefined,
  urls: Array<string | undefined>,
  tabURL?: string,
): Promise<{ shownInTop: boolean }> {
  if (tabId === undefined) return { shownInTop: false };
  const unique: string[] = [];
  const seen = new Set<string>();
  for (const raw of urls) {
    const k = normalizeResolvedJobUrl(raw);
    if (!k || seen.has(k)) continue;
    seen.add(k);
    unique.push(k);
  }
  const [primary, ...candidates] = unique;
  if (!primary) return { shownInTop: false };
  const r = await applied.signal(tabId, primary, {
    fresh: true,
    ...(tabURL ? { tabURL } : {}),
    ...(candidates.length > 0 ? { candidates } : {}),
  });
  if ("offer" in r && r.offer) {
    void badge(tabId, true);
    const shownInTop = await askTopToShow(tabId);
    return { shownInTop };
  }
  return { shownInTop: false };
}

/** Check the loaded post-redirect frames for visible confirmation text and resolve pending submit state. */
async function runPostRedirectConfirm(tabId: number, rec: SubmitRecord): Promise<{ sent: boolean; code?: string; detail?: string } | null> {
  const startedAt = Date.now();
  const isStillActive = async (): Promise<boolean> => {
    const live = await submitTracker.get(tabId);
    return live !== null && live.status === "pending" && live.attemptId === rec.attemptId;
  };
  const deadline = Date.now() + POST_REDIRECT_CONFIRM_WAIT_MS + 1_500;
  let confirmed = false;
  const tried = new Set<number>();

  // 1. Prioritize the recorded submitting frame first so iframe confirmations resolve without waiting on other frames.
  if (rec.frameId !== undefined) {
    tried.add(rec.frameId);
    const remaining = Math.max(1, deadline - Date.now());
    try {
      const primary = await toFrames<CheckConfirmReply>(
        buildCheckConfirmMsg(rec),
        { registered: async () => [rec.frameId!], tabId, frameId: rec.frameId, timeoutMs: remaining },
      );
      confirmed = primary.answered.some(a => replyConfirmsAttempt(a.reply, rec.attemptId));
    } catch {
      confirmed = false;
    }
  }

  // 2. Query any other frames matching the submitting frame's origin (captures cross-origin ATS iframe reloads
  // with a new frameId without fanning out to unrelated frames on the page).
  if (!confirmed && rec.origin) {
    if (!(await isStillActive())) return null;
    const remaining = deadline - Date.now();
    if (remaining > 0) {
      try {
        const sameOrigin = (await frameRegistry.list(tabId, rec.origin).catch((): number[] => []))
          .filter(id => !tried.has(id));
        if (sameOrigin.length > 0) {
          for (const id of sameOrigin) tried.add(id);
          const pinned = await toFrames<CheckConfirmReply>(
            buildCheckConfirmMsg(rec, rec.origin),
            { registered: async () => sameOrigin, tabId, origin: rec.origin, timeoutMs: remaining },
          );
          confirmed = pinned.answered.some(a => replyConfirmsAttempt(a.reply, rec.attemptId));
        }
      } catch {
        confirmed = false;
      }
    }
  }

  // 3. Scoped fallback when a cross-origin redirect occurred or no submitting/origin-pinned frame confirmed:
  // only query frames matching the recorded origin, application identity, or a top-level redirect from rec.tabURL.
  if (!confirmed && (await isStillActive())) {
    const remaining = deadline - Date.now();
    if (remaining > 0) {
      try {
        const [entries, tab] = await Promise.all([frameRegistry.entries(tabId).catch(() => []), namedTab(tabId)]);
        const topOrigin = originOfURL(rec.tabURL);
        const curTabOrigin = originOfURL(tab?.url);
        const topEligible = Boolean((tab?.url && rec.tabURL && tab.url !== rec.tabURL) || rec.frameId === 0 || !rec.tabURL || (topOrigin && curTabOrigin === topOrigin));
        const others: number[] = [];
        let sawTop = false;
        for (const e of entries) {
          if (e.frameId === 0) sawTop = true;
          if (tried.has(e.frameId)) continue;
          if (
            (rec.origin && e.origin === rec.origin)
            || sameAppKey(e.url, rec.appKey)
            || (e.frameId === 0 && (topEligible || Boolean(topOrigin && e.origin === topOrigin)))
          ) others.push(e.frameId);
        }
        if (!sawTop && !tried.has(0) && topEligible) others.push(0);
        if (others.length > 0) {
          const fallback = await toFrames<CheckConfirmReply>(
            buildCheckConfirmMsg(rec),
            { registered: async () => others, tabId, timeoutMs: remaining },
          );
          confirmed = fallback.answered.some(a => replyConfirmsAttempt(a.reply, rec.attemptId));
        }
      } catch {
        confirmed = false;
      }
    }
  }

  if (confirmed) {
    const done = await submitTracker.confirm(tabId, { attemptId: rec.attemptId });
    if (!done) {
      // This attempt's record is gone (expired, or confirmed by its own frame). The page shows confirmation for it,
      // so report it sent rather than inviting a second submit; only a newer attempt's live record is left alone.
      const live = await submitTracker.get(tabId);
      return live !== null && live.attemptId !== rec.attemptId ? null : { sent: true };
    }
    const tab = await namedTab(tabId);
    void emitBackgroundSubmitReport(tabId, { outcome: "confirmed", confirmVia: "redirect", confirmMs: Date.now() - startedAt }, "done", done.url ?? rec.url, tab?.url ?? done.tabURL ?? rec.tabURL);
    await notifyAppliedAfterConfirm(tabId, [done.resolvedJobUrl, done.url, done.tabURL, tab?.url], tab?.url);
    return { sent: true };
  }
  const marked = await submitTracker.markUnconfirmed(tabId, {
    attemptId: rec.attemptId,
    url: rec.url,
    tabURL: rec.tabURL,
    frameId: rec.frameId,
  });
  if (!marked) return null;
  void emitBackgroundSubmitReport(tabId, { outcome: "unconfirmed", confirmVia: "none", confirmMs: Date.now() - startedAt }, "timeout", rec.url, rec.tabURL);
  return {
    sent: false,
    code: "unconfirmed",
    detail: "No confirmation is visible, so this page is not marked sent and will not be submitted again.",
  };
}

async function checkPostRedirectConfirm(tabId: number, expectedAttemptId?: string): Promise<{ sent: boolean; code?: string; detail?: string } | null> {
  const rec = await submitTracker.get(tabId);
  if (!rec || rec.status !== "pending") return null;
  if (expectedAttemptId !== undefined && rec.attemptId !== expectedAttemptId) return null;
  const key = `${tabId}:${rec.attemptId ?? ""}`;
  const existing = inFlightConfirmChecks.get(key);
  if (existing) return existing;
  const p = runPostRedirectConfirm(tabId, rec).finally(() => {
    if (inFlightConfirmChecks.get(key) === p) inFlightConfirmChecks.delete(key);
  });
  inFlightConfirmChecks.set(key, p);
  return p;
}

async function runTabSubmit(tabId: number): Promise<{ sent: boolean; code?: string; detail?: string; error?: string }> {
  const existing = await submitTracker.get(tabId);
  if (existing) {
    void emitBackgroundSubmitReport(tabId, { outcome: "blocked", gate: existing.status }, existing.status === "pending" ? "busy" : "done", existing.url, existing.tabURL);
    return {
      sent: false,
      code: existing.status,
      detail: existing.status === "pending"
        ? "A submit is already in progress on this tab, so it will not be clicked again."
        : "The last submit was not confirmed, so it will not be clicked again.",
    };
  }
  // Read-only, bounded tab-wide readiness gate before dispatching any submitPage click across frames.
  // Fails closed if any frame reports missed fields, visible validation banners, or fails to reply.
  try {
    const tabAudit = await auditTab(tabId, {
      registered: id => frameRegistry.list(id),
      timeoutMs: AUDIT_TAB_TIMEOUT_MS,
    });
    if (!tabAudit.ready) {
      const timedOut = tabAudit.failed.some(f => /no answer in/.test(f.error));
      void emitBackgroundSubmitReport(
        tabId,
        { outcome: "blocked", gate: "audit" },
        timedOut ? "timeout" : "done",
        undefined,
        undefined,
        tabAudit.failed.length > 0 ? [FRAME_NO_ANSWER_ROW] : [],
      );
      return {
        sent: false,
        code: "audit",
        detail: tabAudit.reason ?? "The page did not pass the tab-wide readiness check.",
      };
    }
  } catch (e) {
    void emitBackgroundSubmitReport(tabId, { outcome: "blocked", gate: "audit" }, "threw");
    return {
      sent: false,
      code: "audit",
      detail: e instanceof Error ? e.message : String(e),
    };
  }

  // Register a waiter before fanning out so a fast redirect completing during toFrames still wakes us.
  // Require a post-submit "loading" event before "complete" marks the redirect finished.
  let sawLoading = false;
  let loadCompleted = false;
  let confirmedBySignal = false;
  let wakeWaiter: (() => void) | undefined;
  const waiter: SubmitWaiter = {
    onLoading() {
      sawLoading = true;
      loadCompleted = false;
    },
    onComplete() {
      if (!sawLoading) return;
      loadCompleted = true;
      wakeWaiter?.();
    },
    onFrameReady() {
      loadCompleted = true;
      wakeWaiter?.();
    },
    onRemoved() {
      loadCompleted = true;
      wakeWaiter?.();
    },
  };
  const onConfirmed = (): void => {
    confirmedBySignal = true;
    wakeWaiter?.();
  };
  pendingSubmitWaiters.set(tabId, waiter);
  pendingSubmitConfirmed.set(tabId, onConfirmed);
  try {
    type SubmitPageReply = { sent?: boolean; code?: string; detail?: string; error?: string; empty?: boolean; noAttempt?: boolean };
    const submitMsg: ToContent = { type: "submitPage", armed: true };
    const timeoutMs = CONFIRM_WAIT_MS + 3_000;
    const formIds = await frameRegistry.formFrames(tabId).catch((): number[] => []);
    let r: FanOut<SubmitPageReply> | undefined;
    if (formIds.length > 0) {
      const gens = await frameRegistry.generations(tabId).catch((): Record<number, number> => ({}));
      const targeted = await fanOut<SubmitPageReply>(
        formIds,
        frameId => chrome.tabs.sendMessage(tabId, submitMsg, { frameId }),
        (x: unknown): x is SubmitPageReply => ACCEPT.submitPage(x),
        timeoutMs,
      );
      if (targeted.gone.length > 0) {
        const goneUpdates: Record<number, boolean> = {};
        for (const f of targeted.gone) goneUpdates[f] = false;
        await frameRegistry.setHasForm(tabId, goneUpdates, gens).catch(() => undefined);
      }
      // Keep the targeted result whenever a targeted frame had a live listener, unless the form flags were stale: every targeted
      // frame answered that it holds no submit control and began no attempt (`noAttempt`, set only before submitBegin; an
      // abort after it, though also "controls", is the attempt's own result). Only then is the rest of the tab asked, and only
      // the frames not asked yet, so no frame runs Submit twice; a frame that clicked, blocked on its own gate, aborted, failed
      // or timed out is never bypassed.
      const stale = targeted.failed.length === 0 && targeted.answered.length > 0
        && targeted.answered.every(a => a.reply.sent !== true && a.reply.code === "controls" && a.reply.noAttempt === true)
        && !confirmedBySignal && !(await submitTracker.get(tabId));
      if (targeted.asked > 0 && !stale) r = targeted;
      else if (targeted.asked > 0) {
        const asked = [...targeted.answered.map(a => a.frameId), ...targeted.failed.map(f => f.frameId), ...targeted.gone];
        const rest = await toFrames<SubmitPageReply>(
          submitMsg,
          { registered: id => frameRegistry.list(id), tabId, timeoutMs, idempotent: false, exclude: asked },
        );
        r = mergeFanOut(targeted, rest);
      }
    }
    if (!r) {
      r = await toFrames<SubmitPageReply>(
        submitMsg,
        { registered: id => frameRegistry.list(id), tabId, timeoutMs, idempotent: false },
      );
    }
    const sentReply = r.answered.map(a => a.reply).find(x => x?.sent === true);
    if (sentReply || confirmedBySignal) return { sent: true };

    const pending = await submitTracker.get(tabId);
    if (pending?.status === "pending") {
      // The frame clicked Submit and unloaded during a full-page or iframe HTTP POST redirect.
      // Wait up to waitUntil (strictly before expires) so slow redirects still transition to unconfirmed.
      const deadline = pending.waitUntil ?? pending.expires;
      const remaining = Math.max(0, deadline - Date.now());
      if (!loadCompleted && !confirmedBySignal && remaining > 0) {
        await new Promise<void>(resolve => {
          const timer = setTimeout(resolve, remaining);
          wakeWaiter = () => { clearTimeout(timer); resolve(); };
          if (loadCompleted || confirmedBySignal) { clearTimeout(timer); resolve(); }
        });
      }
      if (confirmedBySignal) return { sent: true };
      const post = await checkPostRedirectConfirm(tabId, pending.attemptId);
      if (post) return post;
    }

    if (confirmedBySignal) return { sent: true };
    const replies = r.answered.map(a => a.reply);
    const isErrorReply = (x: typeof replies[number]): boolean =>
      Boolean(x && (typeof x.code === "string" || typeof x.error === "string"));
    const nonEmptyReply = replies.find(x => isErrorReply(x) && x?.empty !== true);
    // Only form-less frames answered with a code: when another frame did not answer, that frame is the likelier
    // form, so its failure (the error path below) is what the attempt reports and returns, not "no submit control".
    const reply = nonEmptyReply ?? (r.failed.length === 0 ? replies.find(isErrorReply) : undefined);
    if (reply) {
      const allEmpty = r.answered.length > 0 && r.failed.length === 0 && r.answered.every(a => a.reply?.empty === true);
      if (allEmpty) {
        void emitBackgroundSubmitReport(tabId, { outcome: "blocked", gate: "controls", controls: 0 });
      }
      return { sent: false, ...(reply.code ? { code: reply.code } : {}), ...(reply.detail ? { detail: reply.detail } : {}), ...(reply.error ? { error: reply.error } : {}) };
    }
    const timedOut = r.timedOut.length > 0 || r.failed.some(f => /no answer in/.test(f.error));
    void emitBackgroundSubmitReport(tabId, { outcome: "error" }, timedOut ? "timeout" : "done", undefined, undefined, r.failed.length > 0 ? [FRAME_NO_ANSWER_ROW] : []);
    return { sent: false, error: r.failed[0]?.error ?? "Submit did not get an answer from the page" };
  } catch (e) {
    if (confirmedBySignal) return { sent: true };
    void emitBackgroundSubmitReport(tabId, { outcome: "error" }, "threw");
    return { sent: false, error: e instanceof Error ? e.message : String(e) };
  } finally {
    if (pendingSubmitWaiters.get(tabId) === waiter) pendingSubmitWaiters.delete(tabId);
    if (pendingSubmitConfirmed.get(tabId) === onConfirmed) pendingSubmitConfirmed.delete(tabId);
  }
}

/**
 * The broker's native calls. A Submit signal asks for a current answer, so its jobFind skips a remembered reply (and
 * still joins a lookup already running); the popup's open reads an answer kept a minute (`fresh: false`). A mark or ingest changes what the Mac app would answer, so what the
 * cache holds is dropped once it has been sent, whatever its outcome.
 */
async function brokerNative(msg: object, opts?: { fresh?: boolean }): Promise<unknown> {
  const m = msg as { op?: unknown; url?: unknown };
  if (m.op === "jobFind" && typeof m.url === "string") return findCache.find(m.url, { fresh: opts?.fresh !== false });
  const r = await native(msg);
  if (m.op === "jobMark") findCache.clear();
  return r;
}

/** An ingest adds postings the cache may have answered "not tracked" for. */
function ingested(reply: unknown): unknown {
  findCache.clear();
  return reply;
}

const applied = createBroker({
  native: brokerNative,
  resolveJob: (tabId, url, opts) =>
    tabJobResolver.resolve(
      { tabId, tabURL: opts?.tabURL },
      url,
      { fresh: opts?.fresh, candidates: opts?.candidates },
    ),
  store: offerStore,
});

// Frames whose bootContent was declined because a host was disabled; re-enabling the host injects them without a reload.
const DEFERRED_BOOT_KEY = "vani.deferredBoot";
interface DeferredTab { frames: Record<string, string[]>; at: number }
function createDeferredBoot(store?: { load(): Promise<Record<string, DeferredTab>>; save(v: Record<string, DeferredTab>): Promise<void> }) {
  let memory: Record<string, DeferredTab> = {};
  const io = store ?? { load: async () => memory, save: async v => { memory = v; } };
  let cache: Record<string, DeferredTab> = {};
  let chain: Promise<unknown> = Promise.resolve();
  const serialize = <T>(fn: () => Promise<T>): Promise<T> => {
    const next = chain.then(fn, fn);
    chain = next.catch(() => undefined);
    return next;
  };
  const validId = (x: unknown): x is number => typeof x === "number" && Number.isInteger(x) && x >= 0;
  async function read(): Promise<Record<string, DeferredTab>> {
    let raw: unknown;
    try { raw = await io.load(); } catch { raw = cache; }
    const out: Record<string, DeferredTab> = {};
    if (typeof raw !== "object" || raw === null || Array.isArray(raw)) return out;
    for (const [k, v] of Object.entries(raw)) {
      const e = v as Partial<DeferredTab> | null;
      if (!e || typeof e.frames !== "object" || e.frames === null || Array.isArray(e.frames) || typeof e.at !== "number") continue;
      const frames: Record<string, string[]> = {};
      for (const [f, hosts] of Object.entries(e.frames)) {
        const fid = Number(f);
        if (validId(fid) && Array.isArray(hosts)) {
          const clean = hosts.filter((h): h is string => typeof h === "string" && h.length > 0);
          if (clean.length > 0) frames[String(fid)] = clean;
        }
      }
      if (Object.keys(frames).length > 0) out[k] = { frames, at: e.at };
    }
    return out;
  }
  async function write(m: Record<string, DeferredTab>): Promise<void> {
    cache = Object.fromEntries(Object.entries(m).sort((a, b) => b[1].at - a[1].at).slice(0, MAX_TABS));
    try { await io.save(cache); } catch { /* the in-memory copy still serves this worker */ }
  }
  return {
    record: (tabId: number, frameId: number, hosts: readonly string[]): Promise<void> => serialize(async () => {
      if (!validId(tabId) || !validId(frameId) || hosts.length === 0) return;
      const m = await read();
      const k = String(tabId);
      const prev = m[k]?.frames ?? {};
      const entries = Object.entries(prev).filter(([f]) => f !== String(frameId));
      entries.push([String(frameId), [...hosts]]);
      m[k] = { frames: Object.fromEntries(entries.slice(-MAX_FRAMES_PER_TAB)), at: Date.now() };
      await write(m);
    }),
    forget: (tabId: number): Promise<void> => serialize(async () => {
      if (!validId(tabId)) return;
      const k = String(tabId);
      const m = await read();
      if (!(k in m)) return;
      delete m[k];
      await write(m);
    }),
    takeEnabled: (isDisabled: (hosts: readonly string[]) => boolean): Promise<Array<{ tabId: number; frameId: number }>> => serialize(async () => {
      const m = await read();
      const ready: Array<{ tabId: number; frameId: number }> = [];
      let changed = false;
      for (const [tk, tab] of Object.entries(m)) {
        const tabId = Number(tk);
        if (!validId(tabId)) continue;
        for (const [fk, hosts] of Object.entries(tab.frames)) {
          const frameId = Number(fk);
          if (!validId(frameId)) continue;
          if (!isDisabled(hosts)) {
            ready.push({ tabId, frameId });
            delete tab.frames[fk];
            changed = true;
          }
        }
        if (Object.keys(tab.frames).length === 0) delete m[tk];
      }
      if (changed) await write(m);
      return ready;
    }),
  };
}
const deferredBoot = createDeferredBoot(
  chrome.storage.session
    ? {
      load: async () => {
        const r = (await chrome.storage.session!.get(DEFERRED_BOOT_KEY))[DEFERRED_BOOT_KEY];
        return typeof r === "object" && r !== null && !Array.isArray(r) ? r as Record<string, DeferredTab> : {};
      },
      save: v => chrome.storage.session!.set({ [DEFERRED_BOOT_KEY]: v }),
    }
    : undefined,
);

/** Send to every frame of the active tab that runs Vani: the keyboard shortcut here, and the live check (test/live-bg.ts). */
export function toTabFrames<T>(msg: ToContent, timeoutMs?: number): Promise<FanOut<T>> {
  return toFrames<T>(msg, { registered: tabId => frameRegistry.list(tabId), timeoutMs });
}

/**
 * One fill per tab, shared by the shortcut, panel, and popup. Persisted in chrome.storage.session
 * (falling back to memory when unavailable) with a unique `fillId` per attempt, periodic content-script
 * heartbeats, and serialized transitions via createSessionMapStore.
 */
export { FILL_GATE_TTL_MS };

const fillLeases = createFillLeaseStore({
  store: chromeSessionBacking<FillLeaseRecord>(FILL_LEASE_KEY),
});
const inFlightFillProbes = new Map<string, Promise<void>>();

/**
 * On-demand liveness probe against pending frames of a fill lease before refusing a new fill with FILL_BUSY
 * or expiring a stale lease. Settles frames that are gone, transport-failed, idle (`active: false`), or
 * unresponsive past their lease expiry. Live frames (`active: true`) renew their lease.
 */
async function probeFillLease(tabId: number, lease: FillLeaseRecord): Promise<void> {
  const key = `${tabId}:${lease.fillId}`;
  const existing = inFlightFillProbes.get(key);
  if (existing) return existing;
  const ids = Object.keys(lease.frames).map(Number).filter(id => Number.isInteger(id) && id >= 0);
  const probe = (async () => {
    try {
      if (ids.length === 0) {
        await fillLeases.applyProbe(tabId, lease.fillId, { settleIds: [], renewIds: [], unresponsiveIds: [] });
        return;
      }
      const r = await fanOut(
        ids,
        frameId => chrome.tabs.sendMessage(tabId, { type: "fillProbe", fillId: lease.fillId } satisfies ToContent, { frameId }),
        (x: unknown): x is { active: boolean } => ACCEPT.fillProbe(x),
        STILL_FILLING_MS,
      );
      const settleIds = [...r.gone, ...r.transportFailed];
      const renewIds: number[] = [];
      for (const a of r.answered) {
        if (a.reply.active === true) renewIds.push(a.frameId);
        else settleIds.push(a.frameId);
      }
      const unresponsiveIds = [...r.timedOut, ...r.replyFailed, ...r.busy];
      await fillLeases.applyProbe(tabId, lease.fillId, { settleIds, renewIds, unresponsiveIds });
    } catch { /* a probe error never clears a live lease */ }
  })();
  inFlightFillProbes.set(key, probe);
  try {
    await probe;
  } finally {
    if (inFlightFillProbes.get(key) === probe) inFlightFillProbes.delete(key);
  }
}

/**
 * One frame_no_answer report for each frame that failed the fill fan-out (at most MAX_FRAME_REPORTS): the page text is
 * not known, only the frame. The frame's host is the browser-reported URL the frame registry kept for it (matched to
 * the frame by position, and only when the registry holds a URL for every listed frame), else the tab's own URL.
 */
async function reportSilentFrames(tabId: number, failed: FanOut<FillReply>["failed"], timedOut: readonly number[] = [], attemptId?: string): Promise<void> {
  try {
    if (failed.length === 0) return;
    const timedOutSet = new Set(timedOut);
    let frameHosts = new Map<number, string>();
    try {
      const [ids, pages] = await Promise.all([frameRegistry.list(tabId), frameRegistry.pages(tabId)]);
      if (ids.length === pages.length) frameHosts = new Map(ids.map((id, i) => [id, hostOfURL(pages[i]) ?? ""]));
    } catch { /* fall back to the tab's URL */ }
    let tabHost: string | null | undefined;
    // One fresh read of the disabled list for the whole burst (up to MAX_FRAME_REPORTS reports), not one per frame.
    // Unreadable: send nothing, as sendFillReport does.
    let held: Bank;
    try {
      held = await loadBank({ fresh: true });
    } catch {
      return;
    }
    for (const f of failed.slice(0, MAX_FRAME_REPORTS)) {
      if (tabHost === undefined) {
        try { tabHost = hostOfURL((await chrome.tabs.get(tabId)).url); } catch { tabHost = null; }
      }
      const host = frameHosts.get(f.frameId) || tabHost;
      if (!host) continue;
      const topHost = tabHost || host;
      const report = bgReport("frames", timedOutSet.has(f.frameId) || /no answer in/.test(f.error) ? "timeout" : "done", [FRAME_NO_ANSWER_ROW], host, topHost, undefined, attemptId);
      if (report !== null) await sendFillReport(report, host, topHost, held);
    }
  } catch { /* a report is never worth failing a fill */ }
}

type FillMessage = Extract<ToContent, { type: "fill" }>;

/**
 * A tab with no form field: every frame that was asked answered, and each said so itself. A frame that did not answer, that
 * stopped, or that said nothing about why (an older one) may have had fields, so this is not claimed then. The top frame says so
 * in its panel and logs the one report (a frame with no field sends none on a tab-wide fill); the toolbar says so for a page with no panel.
 */
async function noticeNoFields(tabId: number, r: FanOut<FillReply>): Promise<void> {
  try {
    const empty = r.answered.length > 0 && r.failed.length === 0 && r.answered.every(a => a.reply.exit === "no_fields");
    if (!empty) {
      if (countsOf(r).fields > 0) await markNoFields(tabId, false);
      return;
    }
    await markNoFields(tabId, true);
    await fanOut([0], frameId => chrome.tabs.sendMessage(tabId, { type: "noFields" } satisfies ToContent, { frameId }), (x: unknown): x is { shown: boolean } => ACCEPT.noFields(x), STILL_FILLING_MS);
  } catch { /* a notice is never worth failing a fill */ }
}

/** Tabs whose toolbar button says "no form fields" because of a fill here, so a later fill that finds some takes it off and nothing else's. */
const noFieldsTabs = new Set<number>();

async function markNoFields(tabId: number, on: boolean): Promise<void> {
  if (on) {
    // A waiting question owns the button (the "✓?" below); the page says so in its own panel anyway.
    if (await applied.pending(tabId).catch(() => null)) return;
    noFieldsTabs.add(tabId);
    await badge(tabId, true, "none", "#6b7280");
    return;
  }
  if (!noFieldsTabs.delete(tabId)) return;
  await badge(tabId, false);
  if (await applied.pending(tabId).catch(() => null)) await badge(tabId, true);
}

/** One Submit's two passes as one result, in frame order (the order one fan-out reports). */
function mergeFanOut<T>(a: FanOut<T>, b: FanOut<T>): FanOut<T> {
  const byFrame = <X extends { frameId: number }>(x: X[]): X[] => x.sort((p, q) => p.frameId - q.frameId);
  const ids = (x: number[]): number[] => x.sort((p, q) => p - q);
  return {
    asked: a.asked + b.asked,
    answered: byFrame([...a.answered, ...b.answered]),
    failed: byFrame([...a.failed, ...b.failed]),
    gone: ids([...a.gone, ...b.gone]),
    transportFailed: ids([...a.transportFailed, ...b.transportFailed]),
    replyFailed: ids([...a.replyFailed, ...b.replyFailed]),
    busy: ids([...a.busy, ...b.busy]),
    timedOut: ids([...a.timedOut, ...b.timedOut]),
  };
}

/** `gens`: the frames' registration numbers read before they were asked; a frame registered since answered for a document that is gone. */
async function recordFillFormFrames(tabId: number, r: FanOut<FillReply>, gens: Readonly<Record<number, number>>): Promise<void> {
  const updates: Record<number, boolean> = {};
  for (const { frameId, reply } of r.answered) {
    if (reply.exit === "done" || (typeof reply.fields === "number" && reply.fields > 0) || reply.outcomes.length > 0) {
      updates[frameId] = true;
    } else if (reply.exit === "no_fields") {
      updates[frameId] = false;
    }
  }
  for (const frameId of r.gone) updates[frameId] = false;
  if (Object.keys(updates).length > 0) {
    await frameRegistry.setHasForm(tabId, updates, gens).catch(() => undefined);
  }
}

/** `reopenFrame`: the one frame whose closed panel this fill brings back (a panel's own press); the popup and the shortcut set `msg.reopen` for all. */
async function dispatchFill(tabId: number, fillId: string, msg: FillMessage, timeoutMs?: number, reopenFrame?: number): Promise<FanOut<FillReply>> {
  const fillMsg: FillMessage = { ...msg, fillId };
  // Read when the frames are about to be asked (after any injection), so form evidence lands only on the documents that gave it.
  let gens: Record<number, number> = {};
  try {
    const r = await toFrames<FillReply>(fillMsg, {
      registered: id => frameRegistry.list(id),
      tabId,
      timeoutMs,
      idempotent: false,
      // Awaited, and strict: the lease names its frames in session storage before any of them is handed the Fill.
      beforeAsk: async ids => {
        await fillLeases.arm(tabId, fillId, ids);
        gens = await frameRegistry.generations(tabId).catch((): Record<number, number> => ({}));
      },
      ...(reopenFrame === undefined ? {} : { forFrame: (id: number): ToContent => ({ ...fillMsg, reopen: id === reopenFrame }) }),
    });
    // Settle terminal outcomes (including frames that answered with a valid FillReply);
    // `r.busy` (FILL_BUSY) and `r.timedOut` stay leased until fillSettled, frameReady, navigation, or a liveness probe clears them.
    await fillLeases.settleMany(tabId, [...r.answered.map(a => a.frameId), ...r.gone, ...r.transportFailed, ...r.replyFailed], fillId);
    await recordFillFormFrames(tabId, r, gens);
    void reportSilentFrames(tabId, r.failed, r.timedOut, fillId);
    await noticeNoFields(tabId, r);
    return r;
  } catch (e) {
    // Nothing was left filling: a throw here is "could not start" or no tab, not a frame that timed out.
    await fillLeases.clear(tabId, fillId);
    throw e;
  } finally {
    await fillLeases.seal(tabId, fillId);
  }
}

async function runTabFill(tabId: number, msg: FillMessage, timeoutMs?: number, reopenFrame?: number): Promise<FanOut<FillReply> | { error: string }> {
  let claimed = await fillLeases.claim(tabId);
  if (!claimed.ok) {
    if (!claimed.inProcessActive) {
      await probeFillLease(tabId, claimed.lease);
      claimed = await fillLeases.claim(tabId);
    }
    if (!claimed.ok) return { error: FILL_BUSY };
  }
  const { fillId } = claimed;
  const tabOrigin = await namedTab(tabId).then(t => originOfURL(t?.url), () => undefined);
  setTabAttemptId(tabId, fillId, tabOrigin ?? undefined);
  try {
    return await dispatchFill(tabId, fillId, msg, timeoutMs, reopenFrame);
  } catch (e) {
    await fillLeases.clear(tabId, fillId);
    return { error: e instanceof Error ? e.message : String(e) };
  }
}

async function fillActiveTab(): Promise<void> {
  let tabId: number | undefined;
  try {
    const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
    tabId = tab?.id;
  } catch {
    return;
  }
  if (tabId === undefined) return;
  const r = await runTabFill(tabId, { type: "fill", reopen: true });
  // The press is refused with no frame asked: the page would show nothing. Tell the frames that are filling.
  if ("error" in r && r.error === FILL_BUSY) await noticeStillFilling(tabId);
}

/** Ask the frames of a tab to say, if they are the ones filling, that a press was refused. Registered frames only: nothing is injected for a notice. */
async function noticeStillFilling(tabId: number): Promise<void> {
  try {
    const ids = await frameRegistry.list(tabId);
    await fanOut(ids, frameId => chrome.tabs.sendMessage(tabId, { type: "stillFilling" } satisfies ToContent, { frameId }), (r: unknown): r is { shown: boolean } => ACCEPT.stillFilling(r), STILL_FILLING_MS);
  } catch { /* a notice is never worth failing the shortcut */ }
}

const STILL_FILLING_MS = 2_000;

/** This extension's own URL root ("chrome-extension://<id>/"), or "" where the runtime cannot say (a test's fake chrome). */
function ownURL(): string {
  try { return typeof chrome.runtime.getURL === "function" ? chrome.runtime.getURL("") : ""; } catch { return ""; }
}

/** A "✓?" on the toolbar button marks a tab that has a question waiting, for pages the content script does not run on. */
async function badge(tabId: number | undefined, show: boolean, text = "✓?", color = "#2e8b57"): Promise<void> {
  if (tabId === undefined || !chrome.action) return;
  try {
    await chrome.action.setBadgeText({ tabId, text: show ? text : "" });
    if (show) await chrome.action.setBadgeBackgroundColor({ tabId, color });
  } catch { /* the tab is gone */ }
}

/** Ask the top frame to show the question for a form that is in a frame. False when it cannot (no script there). */
async function askTopToShow(tabId: number): Promise<boolean> {
  try {
    const r = await chrome.tabs.sendMessage<{ shown?: boolean } | undefined>(tabId, { type: "appliedShow" } satisfies ToContent, { frameId: 0 });
    return r?.shown === true;
  } catch {
    return false;
  }
}

// Navigation clears a tab's badge; put it back while the question waits, and forget a closed tab's.
chrome.tabs.onUpdated.addListener((tabId, info) => {
  // Clear an unconfirmed submit lock when the applicant navigates to a different posting.
  if (typeof info.url === "string" && info.url !== "") {
    const prevAttempt = tabAttemptIds.get(tabId);
    const nextOrigin = originOfURL(info.url);
    if (prevAttempt?.origin && nextOrigin && prevAttempt.origin !== nextOrigin) tabAttemptIds.delete(tabId);
    const nextKey = postingKey(info.url);
    void submitTracker.get(tabId).then(rec => {
      const recKey = rec?.appKey ?? (rec ? postingKey(rec.tabURL ?? rec.url) : null);
      if (rec && rec.status === "unconfirmed" && nextKey !== recKey) {
        return submitTracker.clear(tabId, { onlyUnconfirmed: true, ...(rec.attemptId ? { attemptId: rec.attemptId } : {}) });
      }
      return undefined;
    }, () => undefined);
    void tabJobResolver.invalidate(tabId, info.url);
    const nextFlowOrigin = originOfUrl(info.url);
    if (nextFlowOrigin) {
      void flowStore.clearIfOriginMismatch(tabId, nextFlowOrigin).then(cleared => {
        if (cleared) {
          clearFlowTimers(tabId);
          void broadcastFlowSync(tabId, {
            type: "flowSync",
            active: false,
            flowId: cleared.flowId,
            reason: "origin_changed",
            detail: flowHaltMessage("origin_changed"),
            stepCount: cleared.stepCount,
            maxSteps: cleared.maxSteps,
          });
        }
      }, () => undefined);
    }
  }
  // A top-level navigation ends every document the tab's frames were registered for; the new page registers its own.
  if (info.status === "loading") {
    void fillLeases.clear(tabId);
    tabLoading.add(tabId);
    void frameRegistry.forget(tabId);
    void deferredBoot.forget(tabId);
    noFieldsTabs.delete(tabId);
    pendingSubmitWaiters.get(tabId)?.onLoading();
  } // the browser clears the tab's badge on a navigation too
  if (info.status === "complete") {
    tabLoading.delete(tabId);
    void applied.pending(tabId).then(o => { if (o) return badge(tabId, true); }, () => undefined);
    const waiter = pendingSubmitWaiters.get(tabId);
    if (waiter) {
      waiter.onComplete();
    } else {
      // If the popup closed or the MV3 service worker restarted during a redirect, still check the landed page.
      void submitTracker.get(tabId).then(rec => {
        if (rec?.status === "pending") return checkPostRedirectConfirm(tabId, rec.attemptId);
        return undefined;
      }, () => undefined);
    }
  }
});
chrome.tabs.onRemoved.addListener(tabId => {
  void fillLeases.clear(tabId);
  tabLoading.delete(tabId);
  const waiter = pendingSubmitWaiters.get(tabId);
  if (waiter) { pendingSubmitWaiters.delete(tabId); waiter.onRemoved(); }
  noFieldsTabs.delete(tabId);
  tabAttemptIds.delete(tabId);
  void applied.dismiss(tabId);
  void frameRegistry.forget(tabId);
  void deferredBoot.forget(tabId);
  void submitTracker.clear(tabId);
  void clearTabJobContext(tabId);
  void clearSaveSearchGrant(tabId);
  clearFlowTimers(tabId);
  inFlightFlowSteps.delete(tabId);
  void flowStore.clear(tabId);
});

/**
 * Count one more fill on each answer used (once per occurrence in `keys`). With the Mac app that is a
 * patch of just those rows against the revision they were read at; if the bank moved on, read it once
 * more and try once more. In the browser it is the ordinary read-modify-write.
 */
/** Reads and rev-checked writes one capture makes before it gives up on a Mac app bank that keeps moving under it. */
const CAPTURE_ATTEMPTS = 3;

async function bumpFills(keys: string[]): Promise<void> {
  const tally = new Map<string, number>();
  for (const k of keys) tally.set(k, (tally.get(k) ?? 0) + 1);
  const inBrowser = () => update(b => {
    const answers = { ...b.answers };
    for (const [k, n] of tally) {
      const a = ownAnswer(answers, k);
      if (a) answers[k] = { ...a, fills: a.fills + n };
    }
    return { ...b, answers };
  });
  if (await storageMode() !== "mac-app") { await inBrowser(); return; }
  for (let attempt = 0; attempt < 2; attempt++) {
    const { bank, rev } = await loadSnapshot({ fresh: attempt > 0 });
    if (rev === null) { await inBrowser(); return; } // the Mac app went away since the mode check
    const upsert: Answer[] = [];
    for (const [k, n] of tally) {
      const a = ownAnswer(bank.answers, k);
      if (a) upsert.push({ ...a, fills: a.fills + n });
    }
    if (upsert.length === 0) return;
    if (!(await patchAnswers(upsert, [], rev)).conflict) return;
  }
  throw new Error("answer bank changed concurrently");
}

/**
 * The Mac app screens every row again and drops the ones it classifies as secret. Those were counted
 * as saved here; move them to skippedSecret (from added first, then updated) so the reply never
 * claims a row the bank does not hold.
 */
function refusedByApp(counts: Omit<CaptureResult, "bank">, dropped: number): Omit<CaptureResult, "bank"> {
  const n = Math.max(0, Math.min(dropped, counts.added + counts.updated));
  const fromAdded = Math.min(n, counts.added);
  // Which rows the app dropped is not said, so none is claimed as stored.
  return { ...counts, added: counts.added - fromAdded, updated: counts.updated - (n - fromAdded), skippedSecret: counts.skippedSecret + n, ...(n > 0 ? { stored: [] } : {}) };
}

/** A field an extension sender's message may carry. A page's `url` is read only through pageSentURL (PAGE_URL_TYPES); a page's `key` and `host` are refused by checkSender. */
const claimed = (m: object, field: "url" | "key" | "host"): string | undefined => {
  if (!Object.hasOwn(m, field)) return undefined;
  const v = (m as Record<string, unknown>)[field];
  return typeof v === "string" ? v : undefined;
};

/**
 * The page a message is about. A page sender: the URL it sent on a PAGE_URL_TYPES message when it is on the
 * sender's own origin (pageSentURL; a single-page board changes the page URL without a new document, and the browser's
 * sender.url keeps the one it loaded at), else the browser's URL for the frame (its tab's when the frame's is unknown).
 * A url that was sent and fails pageSentURL gives undefined, never a guess (checkSender has refused it already). An
 * extension sender names the page it means.
 */
function pageURL(ctx: SenderContext, msg: object): string | undefined {
  if (!isPageKind(ctx.kind)) return claimed(msg, "url");
  const sent = pageSentURL(msg, ctx);
  if ("error" in sent) return undefined;
  return sent.url ?? ctx.url ?? ctx.tabURL ?? "";
}

/** The page URL for a jobFind, or the refusal to reply with when there is none or one past the bound. */
function jobPageURL(ctx: SenderContext, msg: object): string | { error: string; code: "bad_request" } {
  const url = pageURL(ctx, msg);
  if (url === undefined || url === "") return { error: "no page URL", code: "bad_request" };
  if (url.length > MAX_JOB_URL) return { error: "page URL too long", code: "bad_request" };
  return url;
}

/**
 * Handle one message from a sender the browser described in `ctx` (messages.ts senderContext), already checked
 * by checkSender. Handlers read the sender only from `ctx`: its tab, frame, URL and origin never come from the message.
 */
async function handle(msg: ToBackground, ctx: SenderContext): Promise<unknown> {
  switch (msg.type) {
    case "getBank": {
      try {
        const { bank, rev, native } = await loadSnapshot(msg.fresh === true ? { fresh: true } : {});
        // native: the time this read spent in the Mac app, only for a read this message asked for (fill report ms.bankNative).
        return { bank, mode: rev === null ? "browser" : "mac-app", note: migrationNote(), ...(rev === null ? {} : { rev }), ...(native ? { native } : {}) };
      } catch (e) {
        // A locked browser vault is an error with no bank: Fill and the popup stop rather than read an empty bank.
        if (e instanceof VaultLockedError) return { error: e.message, code: "vault_locked", mode: "browser" };
        throw e;
      }
    }
    case "capture": {
      if (!Array.isArray(msg.fields) || msg.fields.length > 500) return { error: "bad capture" };
      // A page's capture is checked here as well as on the page: a page script or a stale content script
      // cannot talk the background out of the owner's disabled list or spoof another site's host.
      // The popup (no tab) saves what the owner typed under BASICS_HOST (or its named host).
      let captureHost: string;
      if (isPageKind(ctx.kind)) {
        const hosts = ctx.hosts;
        if (hosts === null || hosts[0] === undefined) return { error: "capture refused: the page's host could not be determined", code: "bad_request" };
        captureHost = hosts[0];
        let held: Bank;
        try {
          held = await loadBank({ fresh: true });
        } catch {
          return { error: "capture refused: the answer bank could not be read to check the disabled sites", code: "bank_unreadable" };
        }
        if (hosts.some(h => hostDisabled(held, h))) return { error: "capture is turned off for this site", code: "host_disabled" };
      } else {
        captureHost = claimed(msg, "host") ?? BASICS_HOST;
      }
      let result: Omit<CaptureResult, "bank"> | undefined;
      const mode = await storageMode();
      const inBrowser = () => update(b => {
        const { bank, ...counts } = mergeCapture(b, msg.fields, captureHost, new Date(), msg.postingKey ?? null, msg.submitted === true);
        result = counts;
        return bank;
      });
      try {
        if (mode === "mac-app") {
          // The delta is computed against a fresh read and written against that read's revision: a save the person made in
          // the Mac app between the two is a conflict, and the delta is computed again on the bank that holds it.
          for (let attempt = 0; ; attempt++) {
            const { bank: b, rev } = await loadSnapshot({ fresh: true });
            if (rev === null) { await inBrowser(); break; } // the Mac app went away since the mode check
            // Each read is checked again: the owner may have turned capture off for this site in the save that moved the bank.
            if (isPageKind(ctx.kind) && ctx.hosts?.some(h => hostDisabled(b, h))) return { error: "capture is turned off for this site", code: "host_disabled" };
            const delta = mergeCaptureDelta(b, msg.fields, captureHost, new Date(), msg.postingKey ?? null, msg.submitted === true);
            const out = await patchAnswers(delta.upsert, delta.deleteKeys, rev);
            if (!out.conflict) { result = refusedByApp(delta.counts, out.droppedSecret); break; }
            if (attempt >= CAPTURE_ATTEMPTS - 1) throw new Error("answer bank changed concurrently; try again");
          }
        } else {
          await inBrowser();
        }
      } catch (e) {
        // Say which store refused: "Mac app" and "this browser" fail for different reasons and are fixed in different places.
        const where = mode === "mac-app" ? "the Mac app did not save it" : "this browser did not save it (the Mac app is not reachable)";
        throw new Error(`${where}: ${e instanceof Error ? e.message : String(e)}`, { cause: e });
      }
      if (result) { const { stored: _, ...counts } = result; void logActivity({ event: "capture", host: captureHost, counts }); }
      return result;
    }
    case "filled": {
      const keys = msg.keys.slice(0, 500);
      try {
        await bumpFills(keys);
      } catch (e) {
        // The page does not wait on this and must not see a rejection: say what was lost (counts only) and carry on.
        console.error(`Vani: fill counts for ${keys.length} answers were not saved: ${e instanceof Error ? e.message : String(e)}`);
        void logActivity({ event: "fill", counts: { filled: keys.length, countsLost: keys.length } });
        return { ok: false, error: "fill counts were not saved" };
      }
      void logActivity({ event: "fill", counts: { filled: keys.length } });
      return { ok: true };
    }
    case "setSettings": {
      const updated = await update(b => ({
        ...b,
        settings: {
          captureSelfId: typeof msg.settings.captureSelfId === "boolean" ? msg.settings.captureSelfId : b.settings.captureSelfId,
          disabledHosts: Array.isArray(msg.settings.disabledHosts) ? msg.settings.disabledHosts.slice(0, 500).map(String) : b.settings.disabledHosts,
        },
      }));
      const toInject = await deferredBoot.takeEnabled(hosts => hosts.some(h => hostDisabled(updated, h)));
      await Promise.all(toInject.map(({ tabId, frameId }) =>
        chrome.scripting.executeScript({ target: { tabId, frameIds: [frameId] }, files: ["content.js"] }).catch(() => undefined)
      ));
      void logActivity({ event: "settings" });
      return { ok: true };
    }
    case "deleteAnswer":
      await patchAnswers([], [msg.key]);
      void logActivity({ event: "delete" });
      return { ok: true };
    case "clearBank": {
      // Fail closed: a bank that cannot be read now, or a Mac app that does not answer, is an error reply and
      // nothing is written. Never fall back to an empty bank: that would wipe the owner's settings (disabled
      // hosts) or report a bank cleared that was never reached.
      // The settings are taken from the bank as the write reads it (update re-reads on a conflict), never from
      // an earlier or cached copy.
      let cleared = 0;
      await update(b => {
        cleared = Object.keys(b.answers).length;
        return { ...emptyBank(), settings: b.settings };
      });
      void logActivity({ event: "delete", counts: { answers: cleared } });
      return { ok: true };
    }
    case "clearLocal": {
      await clearLocal(msg.includeVault === true ? { includeVault: true } : undefined);
      await Promise.resolve(browserAttachments.clear()).catch(() => undefined);
      await Promise.resolve(chrome.storage?.local?.remove("vaniContactsCopied")).catch(() => undefined);
      return { ok: true };
    }
    case "resetHome": {
      await resetHome();
      return { ok: true };
    }
    case "editAnswer":
      await update(b => {
        const a = ownAnswer(b.answers, msg.key);
        if (!a || !Array.isArray(msg.value)) return b;
        const value = msg.value.slice(0, MAX_OPTIONS).map(v => String(v).slice(0, MAX_VALUE_CHARS)).filter(Boolean);
        const review = typeof msg.review === "boolean" ? msg.review : a.review;
        return { ...b, answers: { ...b.answers, [msg.key]: { ...a, value, review, updatedAt: new Date().toISOString() } } };
      });
      void logActivity({ event: "edit" });
      return { ok: true };
    case "contacts": {
      // The value, when this is a put or an import, is inside `request` for the host.
      // It is not written to the activity log.
      const ms = msg.op === "choose" ? CONTACTS_CHOOSE_MS : CONTACTS_SHORT_MS;
      const request = msg.op === "put" ? { op: "put", key: msg.key, text: msg.text }
        : msg.op === "get" ? { op: "get", key: msg.key }
        : msg.op === "list" ? { op: "list" }
        : msg.op === "choose" ? { op: "choose", label: msg.label, kind: msg.kind }
        : { op: "import", items: msg.items };
      // A Fill's get or choose carries the time the Fill has left (nativewait.ts): the wait ends with it.
      const call = budgeted(native, msg.op === "get" || msg.op === "choose" ? msg.budgetMs : undefined);
      return call({ op: "contacts", request }, ms);
    }
    case "contactsCopied": {
      const store = chrome.storage?.local;
      if (!store) return { copied: false, error: "the check did not run", code: "unavailable" };
      try {
        if (msg.set === true) await store.set({ vaniContactsCopied: true });
        const got = await store.get("vaniContactsCopied");
        return { copied: got.vaniContactsCopied === true };
      } catch {
        return { copied: false, error: "the check did not run", code: "unavailable" };
      }
    }
    case "draft": {
      // Messages cross a trust boundary (a compromised page can't send these,
      // but a buggy content script can): re-check the shape here and enforce
      // bank + Jarvis identifying-word scrubbing before leaving the browser.
      let held: Bank;
      try {
        held = await loadBank();
      } catch {
        return { ok: false, code: "unavailable", error: "Draft cancelled: could not read your saved answers." };
      }
      const loadedContacts = await loadBackgroundContacts();
      if (!loadedContacts.ok) {
        return { ok: false, code: "unavailable", error: `Draft cancelled: could not read your Jarvis contacts (${loadedContacts.note}).` };
      }
      const job = typeof msg.job === "object" && msg.job !== null ? msg.job : { company: "", title: "", description: "" };
      const pageOrigin = originOfUrl(ctx.tabURL) ?? ctx.origin;
      const activeSecrets = credentialSecrets(await credentials.hydrateActiveSecrets(pageOrigin));
      const hasSecrets = activeSecrets.passwords.length > 0 || activeSecrets.logins.length > 0;
      const safe = sanitizeDraftPayload(str(msg.question), { company: str(job.company), title: str(job.title), description: str(job.description) });
      const scrubbedDraft = hasSecrets ? scrub(safe, [], activeSecrets) : safe;
      const r = await draft(scrubbedDraft.question, scrubbedDraft.job,
        typeof msg.maxWords === "number" ? msg.maxWords : undefined,
        typeof msg.attempt === "number" ? msg.attempt : 0,
        held,
        loadedContacts.contacts);
      // The user sees our explanation; the host's own text is kept only where it adds detail.
      if (!r.ok && r.code !== "provider" && r.code !== "bad_request" && r.code !== "unavailable") return { ...r, error: draftHelp(r) };
      return r;
    }
    case "jobStart": {
      if (msg.kind !== "suggest" && msg.kind !== "draft" && msg.kind !== "resume" && msg.kind !== "resumeJob" && msg.kind !== "autofill") return { error: "unknown job kind", code: "bad_request" };
      if (typeof msg.request !== "object" || msg.request === null || Array.isArray(msg.request)) return { error: "bad job request", code: "bad_request" };
      const pageOrigin = originOfUrl(ctx.tabURL) ?? ctx.origin;
      const activeSecrets = credentialSecrets(await credentials.hydrateActiveSecrets(pageOrigin));
      const hasSecrets = activeSecrets.passwords.length > 0 || activeSecrets.logins.length > 0;
      if (msg.kind === "draft" || msg.kind === "suggest") {
        let held: Bank;
        try {
          held = await loadBank();
        } catch {
          return { error: `${msg.kind === "draft" ? "Draft" : "Suggest"} cancelled: could not read your saved answers.`, code: "unavailable" };
        }
        const loadedContacts = await loadBackgroundContacts();
        if (!loadedContacts.ok) {
          return { error: `${msg.kind === "draft" ? "Draft" : "Suggest"} cancelled: could not read your Jarvis contacts (${loadedContacts.note}).`, code: "unavailable" };
        }
        const idents = bankIdentifyingWords(held, loadedContacts.contacts);
        const scrubbed = scrubJobStartIdentifying(msg.kind, msg.request, idents, hasSecrets ? activeSecrets : undefined);
        if (!scrubbed.ok) return { error: scrubbed.error, code: scrubbed.code };
        return native({ op: "jobStart", kind: msg.kind, request: scrubbed.request }, NATIVE_OP_BUDGET_MS.jobStart);
      }
      const sanitized = sanitizeJobStartPayload(msg.kind, msg.request);
      return native({ op: "jobStart", kind: msg.kind, request: hasSecrets && msg.kind !== "resumeJob" ? scrub(sanitized, [], activeSecrets) : sanitized }, NATIVE_OP_BUDGET_MS.jobStart);
    }
    case "jobPoll":
      if (typeof msg.job !== "string" || msg.job.length === 0 || msg.job.length > 64) return { error: "bad job id", code: "bad_request" };
      return native({ op: "jobResult", job: msg.job }, NATIVE_OP_BUDGET_MS.jobResult);
    case "similar": {
      // The texts, the split, the privacy and the floor go to the host and nothing else, whatever else the message carried.
      if (!similarMessage(msg as unknown as Record<string, unknown>)) return { error: "bad similar request", code: "bad_request" };
      const req = { texts: msg.texts, split: msg.split, minCos: msg.minCos, private: msg.private };
      const key = frameKey(ctx);
      const ended = key === null ? null : similarTimings.start(key);
      const kept = await similarCache.get(req);
      if (kept !== undefined) { ended?.("cache"); return kept; }
      // The Mac app's timing is read here and taken off: the page and the cache get the reply without it.
      const { reply, timing } = splitSimilarTiming(await native({ op: "similar", texts: msg.texts, split: msg.split, private: msg.private, min_cos: msg.minCos }, SIMILAR_MS));
      // The call ends when the page gets its reply: after the cache write it waits for, recorded even if that write fails.
      try {
        await similarCache.set(req, reply);
      } finally {
        ended?.(timing);
      }
      return reply;
    }
    case "appliedSignal": {
      const tabId = ctx.tabId;
      const subframe = ctx.kind === "subframe";
      const fresh = isPageKind(ctx.kind); // the popup opening on a page reads a kept answer; a page's Submit wants a current one
      const ownUrl = pageURL(ctx, msg);
      const primary = pageKey(ownUrl) !== null ? ownUrl : (subframe && ctx.tabURL ? ctx.tabURL : ownUrl);
      let r = await applied.signal(tabId, primary, {
        fresh,
        ...(ctx.tabURL ? { tabURL: ctx.tabURL } : {}),
      });
      if ("offer" in r && r.offer && tabId !== undefined) {
        if (isPageKind(ctx.kind)) void badge(tabId, true); // the popup is open: no need to flag the button
        if (subframe) r = { ...r, shownInTop: await askTopToShow(tabId) };
      }
      return r;
    }
    case "appliedPending":
      return { offer: await applied.pending(ctx.tabId) };
    case "jobRow": {
      const url = jobPageURL(ctx, msg);
      if (typeof url !== "string") return url;
      return parseFindRow(await tabJobResolver.resolve(ctx, url));
    }
    case "jobKey": {
      // The same tab-level jobFind resolution as jobRow, read for the posting's key (scored or not).
      const url = jobPageURL(ctx, msg);
      if (typeof url !== "string") return url;
      const f = parseFindKey(await tabJobResolver.resolve(ctx, url));
      return f.ok ? (f.ambiguous ? { key: null, ambiguous: true } : { key: f.key }) : { error: f.error, code: f.code };
    }
    case "appliedMark": {
      const tabId = ctx.tabId;
      const r = await applied.mark(tabId, msg.key);
      if ("ok" in r) void badge(tabId, false);
      return r;
    }
    case "appliedDismiss": {
      const tabId = ctx.tabId;
      await applied.dismiss(tabId);
      void badge(tabId, false);
      return { ok: true };
    }
    case "replaceBank": {
      const { bank, droppedSecret } = parseBank(msg.json); // throws on a malformed file
      await locked(() => replaceBank(bank));
      const answers = Object.keys(bank.answers).length;
      void logActivity({ event: "import", counts: { answers, droppedSecret } });
      return { ok: true, answers, droppedSecret };
    }
    case "vaultStatus":
      return { ok: true, vault: await vaultStatus() };
    case "vaultEnable":
      await locked(() => enableVault(msg.passphrase));
      return { ok: true, vault: await vaultStatus() };
    case "vaultUnlock":
      await locked(() => unlockVault(msg.passphrase));
      return { ok: true, vault: await vaultStatus() };
    case "vaultLock":
      await locked(() => lockVault());
      return { ok: true, vault: await vaultStatus() };
    case "vaultDisable":
      await locked(() => disableVault(msg.passphrase));
      return { ok: true, vault: await vaultStatus() };
    case "vaultKeepOsDisk":
      await acknowledgeOsDiskProtection();
      return { ok: true, vault: await vaultStatus() };
    case "vaultReset":
      await locked(() => resetEncryptedVault({ orphanOnly: msg.orphanOnly === true }));
      return { ok: true, vault: await vaultStatus() };
    case "credCheck":
      try {
        return await credentials.checkOrigin(ctx.origin);
      } catch (e) {
        return credErrorReply(e);
      }
    case "credStatus":
      return { ok: true, credentials: await credentials.status() };
    case "credListOrigins":
      try {
        const items = await credentials.listSummaries();
        return { ok: true, origins: items.map(item => item.origin), items };
      } catch (e) {
        return credErrorReply(e);
      }
    case "credUnlock":
      try {
        await credentials.unlock(msg.passphrase);
        return { ok: true, credentials: await credentials.status() };
      } catch (e) {
        return credErrorReply(e);
      }
    case "credLock":
      try {
        await credentials.lock();
        return { ok: true, credentials: await credentials.status() };
      } catch (e) {
        return credErrorReply(e);
      }
    case "credReset":
      try {
        await credentials.reset();
        return { ok: true, credentials: await credentials.status() };
      } catch (e) {
        return credErrorReply(e);
      }
    case "credMigrate":
      try {
        const result = await credentials.migrate(msg.passphrase);
        return { ok: true, ...result, credentials: await credentials.status() };
      } catch (e) {
        return credErrorReply(e);
      }
    case "credGet": {
      const origin = credentialOrigin(ctx, msg as { origin?: string });
      if (!origin) return { error: "credential origin could not be determined", code: "bad_request" };
      try {
        const cred = await credentials.get(origin);
        return cred ? { found: true, ...cred } : { found: false };
      } catch (e) {
        return credErrorReply(e);
      }
    }
    case "credPut": {
      const origin = credentialOrigin(ctx, msg as { origin?: string });
      if (!origin) return { error: "credential origin could not be determined", code: "bad_request" };
      try {
        const saved = await credentials.put(origin, msg.username, msg.password);
        return { ok: true, ...saved };
      } catch (e) {
        return credErrorReply(e);
      }
    }
    case "credDelete": {
      const origin = credentialOrigin(ctx, msg as { origin?: string });
      if (!origin) return { error: "credential origin could not be determined", code: "bad_request" };
      try {
        const deleted = await credentials.delete(origin);
        return { ok: true, ...deleted };
      } catch (e) {
        return credErrorReply(e);
      }
    }
    case "exportDiagnosticBundle": {
      const tab = ctx.tabId !== undefined
        ? await namedTab(ctx.tabId)
        : (await chrome.tabs.query({ active: true, currentWindow: true }))[0];
      let host = "";
      try {
        const u = new URL(tab?.url ?? "");
        if (u.protocol === "http:" || u.protocol === "https:") host = u.hostname.toLowerCase();
      } catch { /* refused below */ }
      if (!tab?.id || !host) return { error: "No active web tab to capture.", code: "bad_request" };
      // Fresh read from the Mac app BEFORE touching any frame DOM.
      const snap = await loadSnapshot({ fresh: true });
      if (!snap.native) return { error: "Connect Vani Apply (Mac app) to export a diagnostic bundle.", code: "offline" };
      const pages = await frameRegistry.pages(tab.id).catch(() => [] as string[]);
      const hosts = new Set([host]);
      for (const p of pages) { try { const h = new URL(p).hostname.toLowerCase(); if (h) hosts.add(h); } catch { /* ignore */ } }
      for (const h of hosts) if (hostDisabled(snap.bank, h)) return { error: `Diagnostic capture is disabled for ${h}.`, code: "disabled" };

      const cap = await toFrames<Record<string, unknown>>(
        { type: "captureDiagnostic" },
        { registered: id => frameRegistry.list(id), tabId: tab.id, frameId: 0, timeoutMs: 10_000 },
      );
      const ans = cap.answered[0]?.reply;
      if (!ans || typeof ans.html !== "string" || !Array.isArray(ans.inventory)) {
        return { error: (typeof ans?.error === "string" && ans.error) || cap.failed[0]?.error || "Could not capture page.", code: "capture" };
      }
      let chunks: string[];
      try { chunks = chunkDiagnosticPayload(JSON.stringify(ans)); } catch (e) {
        return { error: e instanceof Error ? e.message : String(e), code: "too_large" };
      }
      const uploadId = `diag_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 10)}`;
      for (let i = 0; i < chunks.length; i++) {
        const ack = await native({ op: "diagnosticBundleChunk", uploadId, chunkIndex: i, chunkCount: chunks.length, chunk: chunks[i] }, NATIVE_OP_BUDGET_MS.default);
        if (!ack || typeof ack !== "object" || ("error" in ack && ack.error)) {
          const rec = ack as { error?: unknown; code?: unknown } | null;
          return { error: typeof rec?.error === "string" ? rec.error : "Chunk upload failed.", code: typeof rec?.code === "string" ? rec.code : "native" };
        }
      }
      return native({ op: "diagnosticBundleFinish", uploadId, chunkCount: chunks.length }, NATIVE_OP_BUDGET_MS.diagnosticBundle);

    }
    case "bootContent": {
      if (ctx.tabId === undefined || ctx.frameId === undefined) return { error: "not from a frame", code: "bad_request" };
      if (ctx.hosts !== null) {
        try {
          const held = await loadBank();
          if (ctx.hosts.some(h => hostDisabled(held, h))) {
            await deferredBoot.record(ctx.tabId, ctx.frameId, ctx.hosts);
            return { ok: true, injected: false, disabled: true };
          }
        } catch {
          // If the bank cannot be read yet, still inject content.js so the page can surface bank-unreadable UI.
        }
      }
      await chrome.scripting.executeScript({ target: { tabId: ctx.tabId, frameIds: [ctx.frameId] }, files: ["content.js"] });
      return { ok: true, injected: true };
    }
    case "bootCrawler": {
      if ((typeof VANI_STORE_BUILD === "boolean" && VANI_STORE_BUILD)) return { error: "Job scraping is not part of this build.", code: "unavailable" };
      if (ctx.tabId === undefined || ctx.frameId === undefined) return { error: "not from a frame", code: "bad_request" };
      await chrome.scripting.executeScript({ target: { tabId: ctx.tabId, frameIds: [ctx.frameId] }, files: ["crawler.js"] });
      return { ok: true, injected: true };
    }
    case "frameReady": {
      // Only a content script is in a frame; the popup has no tab and no frameId.
      // The page URL is the browser's sender.url; a message carries none (checkSender refuses one that does).
      if (ctx.tabId === undefined || ctx.frameId === undefined) return { error: "not from a frame", code: "bad_request" };
      await fillLeases.settle(ctx.tabId, ctx.frameId);
      await frameRegistry.add(ctx.tabId, ctx.frameId, ctx.origin ?? undefined, ctx.url);
      // If a submit is pending on this tab (e.g. an embedded ATS iframe reloaded inside a static host page),
      // wake an active waiter or check confirmation directly (e.g. after popup close or MV3 worker restart).
      const pending = await submitTracker.get(ctx.tabId);
      if (pending?.status === "pending") {
        const waiter = pendingSubmitWaiters.get(ctx.tabId);
        if (waiter) {
          waiter.onFrameReady();
        } else {
          void checkPostRedirectConfirm(ctx.tabId, pending.attemptId).catch(() => undefined);
        }
      }
      // Resume an active multi-step flow after a full-page reload or cross-frame wizard step.
      const activeFlow = await flowStore.get(ctx.tabId);
      if (activeFlow) {
        const topOrigin = ctx.frameId === 0 ? ctx.origin : (originOfUrl(ctx.tabURL) ?? ctx.origin);
        if (topOrigin && topOrigin !== activeFlow.origin) {
          void haltMultiStepFlow(ctx.tabId, activeFlow.flowId, "origin_changed", undefined, activeFlow.stepCount, activeFlow.maxSteps);
        } else if (activeFlow.state === "waiting_transition") {
          scheduleFlowResume(ctx.tabId, activeFlow.flowId);
        }
      }
      return { ok: true };
    }
    case "frames": {
      const tabId = ctx.tabId;
      return { frames: tabId === undefined ? [] : await frameRegistry.list(tabId) };
    }
    case "armSaveSearch": {
      if ((typeof VANI_STORE_BUILD === "boolean" && VANI_STORE_BUILD)) return { error: "Job scraping is not part of this build.", code: "unavailable" };
      let tabId = ctx.tabId;
      let tabUrl: string | undefined;
      if (tabId === undefined) {
        const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
        tabId = tab?.id;
        tabUrl = tab?.url;
      } else {
        try { tabUrl = (await chrome.tabs.get(tabId)).url; } catch { /* tab may not exist */ }
      }
      if (tabId === undefined || !Number.isSafeInteger(tabId) || tabId < 0) return { error: "no active tab", code: "bad_request" };
      let origin = msg.origin;
      if (origin === undefined && typeof tabUrl === "string") {
        try {
          const u = new URL(tabUrl);
          if (u.protocol === "https:") origin = u.origin;
        } catch { /* refused below */ }
      }
      if (origin === undefined || !origin.startsWith("https://")) {
        return { error: "saveSearch requires an https page origin", code: "bad_request" };
      }
      await armSaveSearchGrant(tabId, origin);
      return { ok: true };
    }
    case "ingestJobs": {
      if ((typeof VANI_STORE_BUILD === "boolean" && VANI_STORE_BUILD)) return { error: "Job scraping is not part of this build.", code: "unavailable" };
      if (ctx.kind === "topFrame" && msg.saveSearch) {
        const granted = ctx.tabId !== undefined && ctx.origin !== null && await consumeSaveSearchGrant(ctx.tabId, ctx.origin);
        if (!granted) return { error: "saveSearch from a page requires popup authorization", code: "bad_request" };
      }
      // Only the contract's fields go to the host, whatever else the message carried.
      return ingested(await native({
        op: "jobsIngest",
        page: { url: msg.page.url, title: msg.page.title },
        save_search: msg.saveSearch,
        jobs: msg.jobs.map(j => ({
          title: j.title, company: j.company, location: j.location, url: j.url, snippet: j.snippet,
          ...(j.posted === undefined ? {} : { posted: j.posted }),
        })),
      }, NATIVE_OP_BUDGET_MS.jobsIngest));
    }
    case "coverGet":
    case "coverInfo":
    case "coverOpen": {
      const url = pageURL(ctx, msg);
      if (url === undefined) return { error: "no page URL", code: "bad_request" };
      const opFn = await attachmentOp(msg.type === "coverGet" ? msg.budgetMs : undefined);
      const r = await runCover({ type: msg.type, url }, opFn);
      if (msg.type === "coverGet" && ctx.kind === "subframe" && ctx.tabURL && (r as { found?: unknown } | null)?.found === false && coverKey(ctx.tabURL)) {
        return runCover({ type: "coverGet", url: ctx.tabURL }, opFn);
      }
      return r;
    }
    case "resumeRecent":
      // The newest binding's name and date for the page's offer; the page names no job, and no bytes are in the reply.
      return runResume({ type: "resumeRecent" }, await attachmentOp());
    case "resumeLegacyInfo": {
      const url = pageURL(ctx, msg);
      if (url === undefined) return { error: "no page URL", code: "bad_request" };
      return withoutResumeBytes(await legacyResumeInfo(url, await attachmentOp()));
    }
    case "resumeUseLegacy": {
      const url = pageURL(ctx, msg);
      if (url === undefined) return { error: "no page URL", code: "bad_request" };
      const r = await reuseLegacyResume(url, await attachmentOp());
      // PDF bytes go only to a page content script so it can attach immediately; the popup never receives the file.
      return isPageKind(ctx.kind) ? r : withoutResumeBytes(r);
    }
    case "resumeGet":
    case "resumeUseRecent":
    case "resumePut":
    case "resumeDelete": {
      // The bytes go only to the content script that asked, for its own tab (resumeGet is content-only in
      // the sender policy); the popup binds and unbinds the active tab's page and never receives the file.
      // A content script acts for its own frame: the key is that frame's URL from the browser, and its message names none.
      // The popup is in no tab and names the page in the message (Choose and Remove).
      const url = pageURL(ctx, msg);
      if (url === undefined) return { error: "no page URL", code: "bad_request" };
      // A Fill's resumeGet carries the time the Fill has left: its legacy-key lookup and the tab's lookup below draw on the same budget.
      const opFn = await attachmentOp(msg.type === "resumeGet" ? msg.budgetMs : undefined);
      const r = await runResume({ ...msg, url }, opFn);
      // A form in a frame has a URL of its own; the resume may be bound to the page around it (as for appliedSignal).
      if (msg.type === "resumeGet" && ctx.kind === "subframe" && ctx.tabURL && (r as { found?: unknown } | null)?.found === false && resumeKey(ctx.tabURL)) {
        return runResume({ type: "resumeGet", url: ctx.tabURL }, opFn);
      }
      return r;
    }
    case "resumeInfo": {
      // A tab id means the popup or picker asked about that tab. The background reads the tab. For the popup the
      // message's URL is not the page that is looked up, so a stale URL cannot show another job's file. A picker is
      // pinned to one job: its URL is only a claim that popupResumeInfo checks against the live tab before probing
      // frames. With no tab id the popup still names the page, which is how the row worked before frames were recorded.
      if (ctx.tabId !== undefined) return popupResumeInfo(ctx.tabId, ctx.kind === "extensionTab" ? msg.url : undefined);
      return runResume({ type: "resumeInfo", url: msg.url }, await attachmentOp());
    }
    case "resumePreview": {
      // A content script is its own frame. A key or tab id it sends is ignored, so it cannot name
      // another page's file. The popup is not in a tab: the background reads the tab.
      if (isPageKind(ctx.kind)) {
        const frameURL = pageURL(ctx, msg);
        if (frameURL === undefined) return { error: "no page URL", code: "bad_request" };
        const frame = ctx.kind === "subframe" ? 1 : 0;
        const top = ctx.tabURL ?? "";
        const open = async (url: string) => withoutResumeBytes(await runResume({ type: "resumeOpen", url }, native));
        if (!resumeKey(frameURL)) {
          if (frame !== 0 && top !== frameURL && resumeKey(top)) return open(top);
          return { found: false };
        }
        const r = await runResume({ type: "resumeOpen", url: frameURL }, native);
        if (frame !== 0 && top && isMissingResume(r) && resumeKey(top)) return open(top);
        return withoutResumeBytes(r);
      }
      const key = claimed(msg, "key");
      if (ctx.kind === "extensionTab" && ctx.tabId === undefined && key && key.length > 0) {
        return withoutResumeBytes(await runResume({ type: "resumeOpen", url: key }, native));
      }
      return popupResumePreview(key, ctx.tabId);
    }
    case "resumeShow": {
      // The page already holds this PDF (it just built or chose it). Check it before the host sees it.
      // The host opens Preview and does not store it. The reply has no PDF, even if the host echoed one.
      const file = checkResumeFile(msg.name, msg.pdf);
      if ("error" in file) return file;
      return withoutResumeBytes(await native({ op: "resumeOpenData", name: file.name, pdf: msg.pdf }));
    }
    case "fillReport": {
      const checked = validateFillReport(msg.report);
      if (checked === null) return { error: "bad fill report", code: "bad_request" };
      // The meaning check's calls are this background's to report: a page-supplied ms.similar is dropped, and a fill
      // report with timing takes the calls its frame made during it (simcache.ts withSimilarCalls).
      const key = frameKey(ctx);
      let report = withSimilarCalls(checked, key !== null && checked.trigger === "fill" && checked.ms ? similarTimings.take(key, checked.ms.total) : []);
      const hosts = ctx.hosts;
      if (hosts === null) return { error: "fill report refused: the page's host could not be determined", code: "bad_request" };
      const [own, tabHost] = hosts;
      if (own === undefined) return { error: "fill report refused: the page's host could not be determined", code: "bad_request" };
      if (report.v === 2) {
        const { attemptId: _pageAttempt, ...restReport } = report;
        const attemptId = getTabAttemptId(ctx.tabId);
        let frameTopology = report.frameTopology;
        if (report.trigger === "fill" && ctx.tabId !== undefined) {
          try {
            const [ids, pages] = await Promise.all([frameRegistry.list(ctx.tabId), frameRegistry.pages(ctx.tabId)]);
            const frames = Math.max(1, ids.length);
            const topOrigin = originOfURL(ctx.tabURL) ?? ctx.origin;
            let crossOrigin = 0;
            if (topOrigin && ids.length === pages.length) {
              for (const p of pages) { const o = originOfURL(p); if (o && o !== topOrigin) crossOrigin++; }
            }
            frameTopology = { frames, crossOrigin, shadowRoots: frameTopology?.shadowRoots ?? 0 };
          } catch { /* keep page shadowRoots */ }
        }
        const enriched = validateFillReport({ ...restReport, ...(attemptId ? { attemptId } : {}), ...(frameTopology ? { frameTopology } : {}) });
        if (enriched !== null) report = enriched;
      }
      await sendFillReport(report, own, tabHost ?? own);
      return { ok: true };
    }
    case "exportFillReports": {
      return exportFillReportsJsonl();
    }
    case "fillHeartbeat": {
      const tabId = ctx.tabId;
      const frameId = ctx.frameId;
      if (tabId === undefined || frameId === undefined) return { error: "not from a frame", code: "bad_request" };
      const ok = await fillLeases.heartbeat(tabId, frameId, msg.fillId);
      return { ok };
    }
    case "fillSettled": {
      const tabId = ctx.tabId;
      const frameId = ctx.frameId;
      if (tabId === undefined || frameId === undefined) return { error: "not from a frame", code: "bad_request" };
      await fillLeases.settle(tabId, frameId, msg.fillId);
      return { ok: true };
    }
    case "fillRun": {
      // A page fills its own tab, as the browser names it (senderContext ignores any tabId a page sends): never the active one,
      // which may be another tab by now. The popup and an extension page name theirs, or mean the active one.
      const fromPage = isPageKind(ctx.kind);
      let tabId = ctx.tabId;
      if (tabId === undefined) {
        if (fromPage) return { error: "no tab" };
        const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
        tabId = tab?.id;
      }
      if (tabId === undefined) return { error: "no active tab" };
      if (!Number.isSafeInteger(tabId) || tabId < 0) return { error: "no tab" };
      // The popup's Fill brings back a panel the owner closed in every frame; a panel's own press only in the frame it was pressed in (the browser's sender says which, never the message).
      const r = fromPage
        ? await runTabFill(tabId, { type: "fill", overwrite: msg.overwrite, typeahead: msg.typeahead }, undefined, ctx.frameId)
        : await runTabFill(tabId, { type: "fill", overwrite: msg.overwrite, typeahead: msg.typeahead, reopen: true });
      // Every frame's outcomes carry its own labels, and a frame may be of another origin: the page that asked gets counts only.
      return fromPage && "answered" in r ? { counts: countsOf(r) } : r;
    }
    case "submitPage": {
      if (msg.armed !== true) {
        void emitBackgroundSubmitReport(ctx.tabId, { outcome: "blocked", gate: "off" });
        return { sent: false, code: "off", detail: "Submit this page is off." };
      }
      let tabId = ctx.tabId;
      if (tabId === undefined) {
        const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
        tabId = tab?.id;
      }
      if (tabId === undefined) return { sent: false, error: "no active tab" };
      if (!Number.isSafeInteger(tabId) || tabId < 0) return { sent: false, error: "no tab" };
      return runTabSubmit(tabId);
    }
    case "submitBegin": {
      const url = jobPageURL(ctx, msg);
      if (typeof url !== "string") return { ok: false, code: "bad_request", detail: url.error };
      const resolvedJobUrl = await tabJobResolver.cachedJobUrl(ctx.tabId, url, ctx.tabURL);
      return submitTracker.begin(ctx.tabId, url, ctx.tabURL, {
        frameId: ctx.frameId,
        origin: ctx.origin ?? undefined,
        ...(resolvedJobUrl ? { resolvedJobUrl } : {}),
      });
    }
    case "submitConfirm": {
      const url = pageURL(ctx, msg);
      const rec = await submitTracker.confirm(ctx.tabId, {
        attemptId: msg.attemptId,
        frameId: ctx.frameId,
      });
      if (!rec) return { ok: false };
      if (ctx.tabId !== undefined) pendingSubmitConfirmed.get(ctx.tabId)?.();
      void notifyAppliedAfterConfirm(
        ctx.tabId,
        [rec.resolvedJobUrl, url, ctx.tabURL, rec.url, rec.tabURL],
        ctx.tabURL,
      ).catch(() => undefined);
      return { ok: true };
    }
    case "submitUnconfirmed": {
      const ok = await submitTracker.markUnconfirmed(ctx.tabId, {
        attemptId: msg.attemptId,
        frameId: ctx.frameId,
        url: ctx.url,
        tabURL: ctx.tabURL,
      });
      return { ok };
    }
    case "submitClear": {
      // A field edit lifts an unconfirmed lock only; a pre-click abort from the submitting frame lifts its pending lock.
      const ok = await submitTracker.clear(
        ctx.tabId,
        msg.abort === true
          ? { abort: true, attemptId: msg.attemptId, frameId: ctx.frameId }
          : { onlyUnconfirmed: true, ...(msg.attemptId ? { attemptId: msg.attemptId } : {}) },
      );
      return { ok };
    }
    case "flowStart": {
      const tabId = ctx.tabId;
      if (tabId === undefined) return { ok: false, error: "no tab" };
      const origin = originOfUrl(ctx.tabURL) ?? ctx.origin;
      if (!origin) return { ok: false, error: "no origin" };
      clearFlowTimers(tabId);
      const rec = await flowStore.start({
        tabId,
        origin,
        portalId: msg.portalId,
        maxSteps: msg.maxSteps,
      });
      if (!rec) return { ok: false, error: "could not start multi-step flow" };
      void runMultiStepStep(tabId, rec.flowId).catch(() => undefined);
      return { ok: true, flow: rec };
    }
    case "flowStop": {
      const tabId = ctx.tabId;
      if (tabId === undefined) return { ok: false, error: "no tab" };
      const existing = await flowStore.get(tabId);
      await haltMultiStepFlow(tabId, msg.flowId ?? existing?.flowId, "user_stopped", undefined, existing?.stepCount, existing?.maxSteps);
      return { ok: true };
    }
    case "flowStatus": {
      const tabId = ctx.tabId;
      if (tabId === undefined) return { flow: null };
      const rec = await flowStore.get(tabId);
      const topOrigin = originOfUrl(ctx.tabURL) ?? ctx.origin;
      if (!rec || (topOrigin && rec.origin !== topOrigin)) return { flow: null };
      return { flow: rec };
    }
    case "flowStepChanged": {
      const tabId = ctx.tabId;
      if (tabId === undefined) return { ok: false };
      const rec = await flowStore.get(tabId);
      if (!rec || rec.state !== "waiting_transition") return { ok: false };
      if (msg.flowId && rec.flowId !== msg.flowId) return { ok: false };
      const topOrigin = originOfUrl(ctx.tabURL) ?? ctx.origin;
      if (topOrigin && rec.origin !== topOrigin) {
        await haltMultiStepFlow(tabId, rec.flowId, "origin_changed", undefined, rec.stepCount, rec.maxSteps);
        return { ok: false };
      }
      if (msg.stepSignature === rec.lastStepSignature) return { ok: false };
      clearFlowTimers(tabId);
      const running = await flowStore.markRunning(tabId, rec.flowId, msg.stepSignature);
      if (!running) return { ok: false };
      void runMultiStepStep(tabId, rec.flowId).catch(() => undefined);
      return { ok: true };
    }
    case "attachResume": {
      // Only a content script sends this (sender policy), and it acts for its own tab: never the active one,
      // which may be a different page by the time this runs.
      const tabId = ctx.tabId;
      if (tabId === undefined) return { error: "no tab" };
      // The same checks the page runs, before any frame is asked.
      const file = checkResumeFile(msg.name, msg.pdf);
      if ("error" in file) return file;
      // The file's name is the owner's: it goes only to frames of the page that offered it, never to whatever
      // else the tab now shows (it may have navigated) or to a frame of another origin.
      const origin = ctx.origin;
      if (origin === null) return { error: "no origin" };
      const r = await toFrames<FillReply>({
        type: "attachResume",
        name: file.name,
        pdf: msg.pdf,
        pickedAt: msg.pickedAt.slice(0, 40),
      }, { registered: (tid, o) => frameRegistry.list(tid, o), tabId, origin });
      const reply: AttachResumeReply = {
        outcomes: mergeFill(r),
        ...(r.transportFailed.length > 0 ? { transportFailed: r.transportFailed } : {}),
        ...(r.timedOut.length > 0 ? { timedOut: r.timedOut } : {}),
        ...(r.replyFailed.length > 0 ? { replyFailed: r.replyFailed } : {}),
        ...(r.busy.length > 0 ? { busy: r.busy } : {}),
        ...(r.failed.length > 0 ? { failed: r.failed } : {}),
      };
      return reply;
    }
    default:
      // Compile-time exhaustiveness check: fails typechecking if any ToBackground["type"] case is missing.
      return assertNever(msg);
  }
}

function assertNever(x: never): { error: string } {
  void x;
  return { error: UNKNOWN_MESSAGE };
}

chrome.runtime.onMessage.addListener((raw, sender, sendResponse) => {
  const c = checkToBackground(raw);
  if ("error" in c) {
    sendResponse({ error: c.error });
    return false;
  }
  // Who may send this type (messages.ts SENDER_POLICY): a refused sender gets an error and nothing runs.
  // The browser's description of the sender, built once; handlers read only this (an extension sender's named tab is validated into it).
  const ctx = senderContext(sender, ownURL(), (raw as { tabId?: unknown }).tabId);
  const refused = checkSender(c.msg, ctx);
  if (refused) {
    sendResponse(refused);
    return false;
  }
  handle(c.msg, ctx).then(
    r => sendResponse(r === undefined ? { error: "no result" } : r),
    (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }),
  );
  return true; // reply asynchronously
});

// The keyboard shortcut fills every frame of the active tab, like the popup's Fill button.
// Both claim the same per-tab gate first. A second shortcut while the fill is in flight sends nothing.
chrome.commands.onCommand.addListener(command => {
  if (command === "fill-form") void fillActiveTab().catch(() => undefined);
});

// Keep dynamically registered content-boot.js scripts in sync with browser-granted custom origins.
const syncCustomHostScripts = (): void => {
  void reconcileDynamicHostScripts().catch(() => undefined);
};
syncCustomHostScripts();
chrome.runtime.onStartup?.addListener(syncCustomHostScripts);
chrome.runtime.onInstalled?.addListener(syncCustomHostScripts);
chrome.permissions?.onRemoved?.addListener(syncCustomHostScripts);
chrome.permissions?.onAdded?.addListener(syncCustomHostScripts);
