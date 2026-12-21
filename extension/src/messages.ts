// Messages between the content script, the popup and the background worker.
// The background worker is the only writer to storage.
import { isRecord } from "./guards";
import { scrubContactTokens } from "./legal";
import type { Bank, FieldInfo, Settings } from "./types";
import { type CaptureResult, MAX_BANK_BYTES, utf8Within } from "./bank";
import type { FillOutcome } from "./fill";
import type { Coverage } from "./coverage";
import { MAX_ATTEMPT, MAX_COMPANY_CHARS, MAX_DESCRIPTION_CHARS, MAX_TITLE_CHARS, type DraftReply, type JobInfo } from "./draft";
import { type SecretFilter, isPersonalOption, isPersonalQuestion, scrub, scrubJobInfo } from "./privacy";

import type { ScrapeResult, ScrapedJob } from "./scraper";
import type { RelevanceResult } from "./relevance";
import type { PortalInfo } from "./portal";
import type { RepeatApply } from "./repeatapplywire";
import type { FormAuditReport } from "./formaudit";
import type { ChallengeGate } from "./gates";
import { type FillReport, validateFillReport } from "./fillreportwire";
import type { JobKind } from "./suggestjob";
import { type IngestJob, type IngestPage, ingestJobsProblem } from "./ingest";
import { isAllowedJobUrl } from "./jobsites";
import { validBudget } from "./nativewait";
import type { FlowHaltReason, FlowState } from "./multistep";

/** A contacts message by operation; the sender table is keyed by type.op for it. */
type ContactsMessage =
  /** Jarvis contact catalog. put/get/import carry values to the host only; the background does not log them. */
  | { type: "contacts"; op: "put"; key: string; text: string }
  | { type: "contacts"; op: "get"; key: string; budgetMs?: number }
  | { type: "contacts"; op: "list" }
  | { type: "contacts"; op: "choose"; label: string; kind: string; budgetMs?: number }
  | { type: "contacts"; op: "import"; items: { key: string; text: string }[] };

/**
 * What a content script sends. A page message names no tab, and no URL except PAGE_URL_TYPES (appliedSignal, jobRow,
 * jobKey, coverGet, resumeGet, resumePut, resumeUseRecent and resumePreview), whose `url` is the page as it is now: the
 * browser's sender URL is fixed when the document loads and misses history.pushState on single-page boards. pageSentURL
 * accepts it only on the sender's own origin. The background reads everything else from the browser's sender
 * (SenderContext), so a page, or a script that has been taken over, cannot point a message at another site or another
 * tab. checkSender refuses any other message that carries either field, and the content scripts' `send` accepts only
 * this type, so the compiler proves they do not add one.
 */
export type PageToBackground =
  | { type: "getBank"; fresh?: boolean } // fresh: skip the background's 2 s memo (Fill: the Mac app may have changed behind it)
  | { type: "capture"; fields: FieldInfo[]; postingKey?: string; submitted?: boolean }
  | { type: "filled"; keys: string[] }
  /** What a Fill, step, Submit, Review, Apply, Suggest, correction or undo could not finish (fillreportwire.ts): page text and reasons, never values. The background adds the hosts from the sender. */
  | { type: "fillReport"; report: FillReport }
  /** Only the question label and the posting as shown on the page: never field values or bank content. */
  | { type: "draft"; question: string; job: JobInfo; maxWords?: number; attempt?: number }
  | Extract<ContactsMessage, { op: "get" | "choose" }>
  /**
   * A job in the Vani Apply agent: a request built by buildSuggestRequest or buildDraftRequest (labels and the posting only), a
   * resume build, or Review's buildAutofillRequest, which also carries field values and saved answers (autofilljob.ts says which).
   */
  | { type: "jobStart"; kind: JobKind; request: object }
  | { type: "jobPoll"; job: string }
  /**
   * Which texts read alike, by on-device embedding (the Mac app's similar op, similar.ts): the first `split` texts against the rest.
   * Labels and saved wordings, or (private: embedded and forgotten, never cached) one saved value and a field's options.
   */
  | { type: "similar"; texts: string[]; split: number; private: boolean; minCos: number }
  // Offering to mark a job Applied (applied.ts). The background looks the page up under the URL the page sends only if it
  // is on the sender's own origin (pageSentURL: a single-page board pushes new URLs the browser's sender.url never shows), else the sender URL; keeps the offer for the sender's tab, and marks only on appliedMark.
  | { type: "appliedSignal"; url?: string }
  | { type: "appliedPending" }
  | { type: "appliedMark"; key?: string }
  | { type: "appliedDismiss" }
  /** Vani's own jobs row for the sender's page (jobrow.ts), asked of the Mac app; `{ row: null }` when there is none. */
  | { type: "jobRow"; url?: string }
  /** The posting key Vani tracks the sender's page under (jobFind), to build a resume for that job; `{ key: null }` when none. */
  | { type: "jobKey"; url?: string }
  /** A minimal frame bootstrap asks the background to inject content.js into the sender's own frame. */
  | { type: "bootContent" }
  /** A top-frame content script asks the background to inject crawler.js on demand. */
  | { type: "bootCrawler" }
  /** A content script started in the sender's frame (frames.ts): the frame is listed for the popup to ask. */
  | { type: "frameReady" }
  /** The registered frames of the sender's own tab. */
  | { type: "frames" }
  /** Scraped jobs for Vani (docs/EXTENSION_INGEST.md); `saveSearch` also saves the page as a daily search. Bounds: ingest.ts. `page.url` must be on the sender's origin. */
  | { type: "ingestJobs"; page: IngestPage; saveSearch: boolean; jobs: IngestJob[] }
  // The resume and cover letter chosen for the sender's page (resume.ts keys them by pageURL: the page's same-origin
  // URL when sent, else the browser's sender URL). resumePreview asks the Mac app to open that file in Preview for the
  // sender's own frame. budgetMs: the time a Fill has left (nativewait.ts); the background waits on the Mac app no longer than that.
  | { type: "coverGet"; budgetMs?: number; url?: string }
  | { type: "resumeGet"; budgetMs?: number; url?: string }
  // The newest resume bound for any job (name and date only), and binding it to the sender's page: the one-click offer.
  | { type: "resumeRecent" }
  | { type: "resumeUseRecent"; url?: string }
  // Explicit opt-in reuse of a pre-#366 shared Workday legacy resume (mainEraResumeKey), never auto-attached.
  | { type: "resumeLegacyInfo"; url?: string }
  | { type: "resumeUseLegacy"; url?: string }
  | { type: "resumePut"; name: string; pdf: string; url?: string }
  | { type: "resumePreview"; url?: string }
  | { type: "resumeShow"; name: string; pdf: string }
  | { type: "attachResume"; name: string; pdf: string; pickedAt: string }
  /**
   * The in-page panel's Fill: the tab-wide fill, for the sender's own tab (the browser says which; the message names none).
   * The reply carries counts only (FillCounts), never another frame's outcomes or labels. A fill already in flight in the tab refuses it.
   */
  | { type: "fillRun"; overwrite?: boolean; typeahead?: boolean }
  /** Renew this frame's active fill lease while a long fill is still running. */
  | { type: "fillHeartbeat"; fillId?: string }
  /** The content fill() returned or threw. The sender's frame only. */
  | { type: "fillSettled"; fillId?: string }
  /** Record a pending submit for the sender's tab before clicking Submit. */
  | { type: "submitBegin"; url?: string }
  /** Confirmation text appeared on the sender's page after an explicit submit. */
  | { type: "submitConfirm"; url?: string; attemptId?: string }
  /** Explicit submit did not show confirmation within the wait window; keep the tab locked until cleared or expired. */
  | { type: "submitUnconfirmed"; attemptId?: string }
  /** Clear an unconfirmed submit lock for the sender's tab (applicant edited a field or navigated), or release a pending lock on pre-click abort. */
  | { type: "submitClear"; abort?: boolean; attemptId?: string }
  /** Check whether the sender's exact origin has a saved sign-in credential or a locked sign-in store (never returns password). */
  | { type: "signInStatus" }
  /** Request sign-in credentials strictly for the browser-verified sender origin on an explicit trusted user click. */
  | { type: "signInFill" }
  /** Start a background-coordinated multi-step flow on the sender's tab (trusted dock click only). */
  | { type: "flowStart"; portalId?: string; maxSteps?: number }
  /** Cancel the active multi-step flow on the sender's tab. */
  | { type: "flowStop"; flowId?: string }
  /** Read the active multi-step flow status for the sender's tab. */
  | { type: "flowStatus" }
  /** Notify the background that an SPA wizard step transition completed on the sender's tab. */
  | { type: "flowStepChanged"; flowId?: string; stepSignature: string }
  /** Origin-scoped portal credentials. Pages never name an origin: background derives it exclusively from SenderContext. */
  | { type: "credGet" }
  | { type: "credPut"; username: string; password: string }
  | { type: "credDelete" };

/**
 * What the popup, or an extension page opened in a tab, sends. Only these senders may name a page (a URL) or a
 * tab (`tabId`): the popup is in no tab, so it says which one it means, and the background validates the name.
 */
export type ExtensionToBackground =
  | { type: "getBank"; fresh?: boolean }
  | { type: "capture"; host?: string; fields: FieldInfo[]; postingKey?: string; submitted?: boolean }
  | { type: "setSettings"; settings: Partial<Settings> }
  | { type: "deleteAnswer"; key: string }
  | { type: "editAnswer"; key: string; value: string[]; review?: boolean }
  | { type: "replaceBank"; json: string }
  | { type: "clearBank" }
  | { type: "clearLocal"; includeVault?: boolean }
  | { type: "resetHome" }
  | ContactsMessage
  /** Whether the one-time copy of bank basics into Jarvis has finished. */
  | { type: "contactsCopied"; set?: boolean }
  // The popup is not in a tab, so it names the active one in `tabId` and sends its URL (opening the popup on a
  // tracked page offers the same question, on any host).
  | { type: "appliedSignal"; url: string; tabId?: number }
  | { type: "appliedPending"; tabId?: number }
  | { type: "appliedMark"; tabId?: number; key?: string }
  | { type: "appliedDismiss"; tabId?: number }
  /** The registered frames of a tab; the popup names the active tab. */
  | { type: "frames"; tabId?: number }
  | { type: "ingestJobs"; page: IngestPage; saveSearch: boolean; jobs: IngestJob[] }
  /** Arm a short-lived, single-use grant allowing `topFrame` on `(tabId, origin)` to send `ingestJobs` with `saveSearch: true` once. */
  | { type: "armSaveSearch"; tabId?: number; origin?: string }
  // The resume row of the active tab's page. The popup shows, binds and unbinds the resume for the page it names.
  // resumeInfo and resumePreview with a tabId make the background read that tab's URL itself; the reply names the
  // file and has no PDF.
  | { type: "coverInfo"; url: string }
  | { type: "coverOpen"; url: string }
  | { type: "resumeInfo"; url: string; tabId?: number }
  | { type: "resumeLegacyInfo"; url: string }
  | { type: "resumeUseLegacy"; url: string }
  | { type: "resumePut"; url: string; name: string; pdf: string }
  | { type: "resumeDelete"; url: string }
  | { type: "resumePreview"; key?: string; tabId?: number }
  /**
   * Fill the active tab (or `tabId`) from the popup. The background claims the tab's fill gate, then asks each frame.
   * Refused, with no frames asked, when that tab already has a fill in flight.
   */
  | { type: "fillRun"; overwrite?: boolean; typeahead?: boolean; tabId?: number }
  /** Explicit Submit this page from the popup, coordinated by the background across redirects. */
  | { type: "submitPage"; armed: true; tabId?: number }
  /** Browser-only AES-GCM vault status and lifecycle controls (extension popup only). */
  | { type: "vaultStatus" }
  | { type: "vaultEnable"; passphrase: string }
  | { type: "vaultUnlock"; passphrase: string }
  | { type: "vaultLock" }
  | { type: "vaultDisable"; passphrase: string }
  | { type: "vaultKeepOsDisk" }
  | { type: "vaultReset"; orphanOnly?: boolean }
  /** Isolated encrypted local sign-in credential store controls (extension popup only). */
  | { type: "signInStoreStatus" }
  | { type: "signInStoreEnable"; passphrase: string }
  | { type: "signInStoreUnlock"; passphrase: string }
  | { type: "signInStoreLock" }
  | { type: "signInStoreReset" }
  | { type: "signInCredPut"; origin: string; username: string; password: string }
  | { type: "signInCredDelete"; origin: string }
  /** Origin-scoped credential store controls (browser-only AES-GCM vault or macOS Keychain bridge). */
  | { type: "credStatus" }
  | { type: "credListOrigins" }
  | { type: "credUnlock"; passphrase: string }
  | { type: "credLock" }
  | { type: "credMigrate"; passphrase: string }
  | { type: "credGet"; origin?: string }
  | { type: "credPut"; origin?: string; username: string; password: string }
  | { type: "credDelete"; origin?: string }
  /** Export buffered browser-only redacted fill reports as JSONL (extension popup only). */
  | { type: "exportFillReports" }
  /** Explicit opt-in local diagnostic bundle export (extension popup only). */
  | { type: "exportDiagnosticBundle"; tabId?: number };


export type ToBackground = PageToBackground | ExtensionToBackground;

export type DraftResponse = DraftReply;

export type ToContent =
  | { type: "scan" }
  /** `reopen`: bring back this frame's panel if the owner closed it (the background sets it, from who asked: see background.ts reopenFor). */
  | { type: "fill"; overwrite?: boolean; typeahead?: boolean; reopen?: boolean; fillId?: string }
  /** A tab-wide fill found no form field in any frame: to the top frame only, which logs one report and says so in its panel (`shown`). */
  | { type: "noFields" }
  /** A Fill was pressed while this tab's fill is running: a frame that is filling says so in its panel; the others stay silent (`shown`). */
  | { type: "stillFilling" }
  /** Read-only liveness probe for a fill lease: returns `{ active: boolean }` without toasting or mutating UI state. */
  | { type: "fillProbe"; fillId?: string }
  /** The owner turned Submit this page on. Fill, Draft and scan do not send it. */
  | { type: "submitPage"; armed: true }
  /** Check whether the loaded post-redirect document shows visible confirmation text. */
  | { type: "checkConfirm"; attemptId?: string; expectedOrigin?: string }
  | { type: "capture" }
  | { type: "clearMarks" }
  /** To the top frame only: a form in a frame found a job to ask about, so show the question here. */
  | { type: "appliedShow" }
  /** Live scrape jobs on the current page */
  | { type: "scrapeJobs" }
  /** Capture full JDs, crawl, stop, or inspect active crawl status from the top frame */
  | { type: "crawlToVani"; saveSearch: boolean; mode: "page" | "all" | "stop" | "status"; urls?: string[] }
  /** Real-time relevance check and portal details */
  | { type: "getRelevance" }
  /** Scroll and highlight a missed filling */
  | { type: "jumpToMissed"; index: number }
  /**
   * Insert a tailored answer into one field. `ordinal` is that field's index in
   * the frame's scan. `overwrite` is the second click, after the field refused
   * because it already had text.
   */
  | { type: "insertTailored"; label: string; text: string; ordinal?: number; overwrite?: boolean }
  /**
   * Open the draft editor for one detected question. The label and its scan
   * index: the frame reads the posting itself and never receives what is typed
   * in the field.
   */
  | { type: "draftField"; label: string; ordinal?: number }
  /** Attach a resume PDF to the resume file input across frames */
  | { type: "attachResume"; name: string; pdf: string; pickedAt: string }
  /** The Mac app opened this file in Preview. `name` is the file name, never a page URL. */
  | { type: "resumeNoted"; name: string }
  /** Evaluate current page readiness, advance buttons, validation errors, and step signature for an active multi-step flow. */
  | { type: "flowEvaluate"; flowId: string }
  /** Click the single verified non-submit advance control and watch for SPA step transition. */
  | { type: "flowAdvance"; flowId: string; expectedLabel?: string; lastSignature?: string; timeoutMs?: number }
  /** Sync multi-step flow UI state (running progress or halt notice) to the dock. */
  | { type: "flowSync"; active: boolean; flowId?: string; state?: FlowState; stepCount?: number; maxSteps?: number; reason?: FlowHaltReason; detail?: string }
  /** Opt-in diagnostic capture of pre-stripped DOM, field inventory, and last attempt trace. */
  | { type: "captureDiagnostic" };

// Messages arrive as `unknown` (a buggy or stale script can send anything): each
// receiver checks the shape here before acting, and answers anything else with
// `{ error }`, never with nothing.

export const UNKNOWN_MESSAGE = "unknown message type";

const optBool = (x: unknown) => x === undefined || typeof x === "boolean";
/** A tab id the background will pass to chrome.tabs.get. A float or a negative is not one. */
const optTabId = (m: Record<string, unknown>) => m.tabId === undefined || (typeof m.tabId === "number" && Number.isInteger(m.tabId) && m.tabId >= 0 && m.tabId <= Number.MAX_SAFE_INTEGER);
const optOrdinal = (x: unknown) => x === undefined || (typeof x === "number" && Number.isInteger(x) && x >= 0 && x <= 10000);
/** The longest text, and the most texts, one similar request carries (the host's own bounds). */
export const MAX_SIMILAR_TEXT = 300;
export const MAX_SIMILAR_TEXTS = 600;
const simText = (x: unknown) => typeof x === "string" && x.length > 0 && x.length <= MAX_SIMILAR_TEXT && x.trim() !== "";
/** A well-formed similar message: the host checks the same again. */
export function similarMessage(m: Record<string, unknown>): boolean {
  const texts = m.texts;
  return Array.isArray(texts) && texts.length >= 2 && texts.length <= MAX_SIMILAR_TEXTS && texts.every(simText)
    && typeof m.split === "number" && Number.isInteger(m.split) && m.split >= 1 && m.split < texts.length
    && typeof m.private === "boolean"
    && typeof m.minCos === "number" && Number.isFinite(m.minCos) && m.minCos >= 0 && m.minCos <= 1;
}
const optBudget = (x: unknown) => x === undefined || validBudget(x);
const optAttempt = (x: unknown) => x === undefined || (typeof x === "number" && Number.isInteger(x) && x >= 0 && x <= MAX_ATTEMPT);
export const MAX_ATTEMPT_ID = 64;
const ATTEMPT_ID_RE = /^[A-Za-z0-9_-]{1,64}$/;
const optAttemptId = (x: unknown) => x === undefined || (typeof x === "string" && ATTEMPT_ID_RE.test(x));
const optOrigin = (x: unknown): boolean => {
  if (x === undefined) return true;
  if (typeof x !== "string" || x.length === 0 || x.length > 256) return false;
  try {
    const u = new URL(x);
    return (u.protocol === "http:" || u.protocol === "https:") && u.origin === x;
  } catch {
    return false;
  }
};

/** One check per message type; the mapped type makes a new message type fail to compile until it has one. */
export const TO_BACKGROUND: { [K in ToBackground["type"]]: (m: Record<string, unknown>) => boolean } = {
  getBank: m => m.fresh === undefined || typeof m.fresh === "boolean",
  capture: m => Array.isArray(m.fields) && (m.host === undefined || (typeof m.host === "string" && m.host.length > 0 && m.host.length <= 255)) && (m.postingKey === undefined || (typeof m.postingKey === "string" && m.postingKey.length <= 2048)) && (m.submitted === undefined || typeof m.submitted === "boolean"),
  filled: m => Array.isArray(m.keys) && m.keys.every(k => typeof k === "string"),
  fillReport: m => validateFillReport(m.report) !== null,
  exportFillReports: () => true,
  setSettings: m => isRecord(m.settings),
  deleteAnswer: m => typeof m.key === "string",
  editAnswer: m => typeof m.key === "string" && Array.isArray(m.value) && (m.review === undefined || typeof m.review === "boolean"),
  replaceBank: m => typeof m.json === "string" && utf8Within(m.json, MAX_BANK_BYTES),
  clearBank: () => true,
  clearLocal: m => optBool(m.includeVault),
  resetHome: () => true,
  draft: m => typeof m.question === "string" && optAttempt(m.attempt),
  contacts: m => (m.op === "list")
    || (m.op === "get" && typeof m.key === "string" && m.key.length > 0 && m.key.length <= 64 && optBudget(m.budgetMs))
    || (m.op === "put" && typeof m.key === "string" && m.key.length > 0 && m.key.length <= 64 && typeof m.text === "string" && m.text.length > 0 && m.text.length <= 10_000)
    || (m.op === "choose" && typeof m.label === "string" && m.label.length > 0 && m.label.length <= 1000 && typeof m.kind === "string" && m.kind.length <= 32 && optBudget(m.budgetMs))
    || (m.op === "import" && Array.isArray(m.items) && m.items.length <= 9 && m.items.every(item => isRecord(item) && typeof item.key === "string" && typeof item.text === "string" && item.text.length > 0 && item.text.length <= 10_000)),
  contactsCopied: m => m.set === undefined || typeof m.set === "boolean",
  jobStart: m => m.kind === "suggest" || m.kind === "draft" || m.kind === "resume" || m.kind === "resumeJob" || m.kind === "autofill",
  jobPoll: m => typeof m.job === "string",
  similar: similarMessage,
  appliedSignal: optTabId,
  appliedPending: optTabId,
  jobRow: () => true,
  jobKey: () => true,
  appliedMark: m => optTabId(m) && (m.key === undefined || (typeof m.key === "string" && m.key.length > 0 && m.key.length <= 512)),
  appliedDismiss: optTabId,
  bootContent: () => true,
  bootCrawler: () => true,
  frameReady: () => true,
  frames: optTabId,
  ingestJobs: m => ingestJobsProblem(m) === null,
  coverGet: m => optBudget(m.budgetMs),
  coverInfo: m => typeof m.url === "string",
  coverOpen: m => typeof m.url === "string",
  resumeGet: m => optBudget(m.budgetMs),
  resumeRecent: () => true,
  resumeUseRecent: () => true,
  resumeLegacyInfo: m => m.url === undefined || typeof m.url === "string",
  resumeUseLegacy: m => m.url === undefined || typeof m.url === "string",
  resumeInfo: m => typeof m.url === "string" && optTabId(m),
  resumePut: m => typeof m.name === "string" && typeof m.pdf === "string",
  resumeDelete: m => typeof m.url === "string",
  resumePreview: m => (m.key === undefined || (typeof m.key === "string" && m.key.length <= 2048)) && optTabId(m),
  resumeShow: m => typeof m.name === "string" && typeof m.pdf === "string",
  attachResume: m => typeof m.name === "string" && typeof m.pdf === "string" && typeof m.pickedAt === "string",
  fillHeartbeat: m => optAttemptId(m.fillId),
  fillSettled: m => optAttemptId(m.fillId),
  fillRun: m => optBool(m.overwrite) && optBool(m.typeahead) && optTabId(m),
  armSaveSearch: m => optTabId(m) && optOrigin(m.origin),
  submitPage: m => optBool(m.armed) && optTabId(m),
  submitBegin: () => true,
  submitConfirm: m => optAttemptId(m.attemptId),
  submitUnconfirmed: m => optAttemptId(m.attemptId),
  submitClear: m => optBool(m.abort) && optAttemptId(m.attemptId),
  flowStart: m => (m.portalId === undefined || (typeof m.portalId === "string" && m.portalId.length > 0 && m.portalId.length <= 40))
    && (m.maxSteps === undefined || (typeof m.maxSteps === "number" && Number.isInteger(m.maxSteps) && m.maxSteps >= 1 && m.maxSteps <= 12)),
  flowStop: m => optAttemptId(m.flowId),
  flowStatus: () => true,
  flowStepChanged: m => optAttemptId(m.flowId) && typeof m.stepSignature === "string" && m.stepSignature.length > 0 && m.stepSignature.length <= 1024,
  vaultStatus: () => true,
  vaultEnable: m => typeof m.passphrase === "string" && m.passphrase.length <= 512,
  vaultUnlock: m => typeof m.passphrase === "string" && m.passphrase.length <= 512,
  vaultLock: () => true,
  vaultDisable: m => typeof m.passphrase === "string" && m.passphrase.length <= 512,
  vaultKeepOsDisk: () => true,
  vaultReset: m => optBool(m.orphanOnly),
  signInStatus: () => true,
  signInFill: () => true,
  signInStoreStatus: () => true,
  signInStoreEnable: m => typeof m.passphrase === "string" && m.passphrase.length <= 512,
  signInStoreUnlock: m => typeof m.passphrase === "string" && m.passphrase.length <= 512,
  signInStoreLock: () => true,
  signInStoreReset: () => true,
  signInCredPut: m => typeof m.origin === "string" && m.origin.length > 0 && m.origin.length <= 512
    && typeof m.username === "string" && m.username.length > 0 && m.username.length <= 320
    && typeof m.password === "string" && m.password.length > 0 && m.password.length <= 512,
  signInCredDelete: m => typeof m.origin === "string" && m.origin.length > 0 && m.origin.length <= 512,
  credStatus: () => true,
  credListOrigins: () => true,
  credUnlock: m => typeof m.passphrase === "string" && m.passphrase.length <= 512,
  credLock: () => true,
  credMigrate: m => typeof m.passphrase === "string" && m.passphrase.length <= 512,
  credGet: m => optOrigin(m.origin),
  credPut: m => optOrigin(m.origin) && typeof m.username === "string" && m.username.length > 0 && m.username.length <= 512 && typeof m.password === "string" && m.password.length > 0 && m.password.length <= 4096,
  credDelete: m => optOrigin(m.origin),
  exportDiagnosticBundle: optTabId,

};

/**
 * The kinds of sender, told apart by the browser's own sender and never by the message:
 *   popup        an extension page in no tab (the toolbar popup);
 *   extensionTab an extension page opened in a tab of its own (the browser says its URL is this extension's);
 *   topFrame     a content script in a page's top frame;
 *   subframe     a content script in a frame inside a page;
 *   unknown      a sender in no tab whose URL is not this extension's (another extension, devtools, a web page):
 *                it holds no right, whatever it sends.
 */
export type SenderKind = "popup" | "extensionTab" | "topFrame" | "subframe" | "unknown";
export const isPageKind = (k: SenderKind): boolean => k === "topFrame" || k === "subframe";

/** What the browser says about one message's sender, built once per message (senderContext); handlers read only this. */
export interface SenderContext {
  kind: SenderKind;
  /** The tab the message acts for: a page sender's own tab, or for an extension sender the `tabId` it named (an integer; the background asks the browser what that tab is). */
  tabId?: number;
  /** The sending frame (a page sender only). */
  frameId?: number;
  /** The sender's URL as the browser reports it. */
  url?: string;
  /** The sender's origin as the browser reports it, else the URL's; null when neither is an origin. */
  origin: string | null;
  /** The tab's top-level URL, when the browser reports it (only for tabs the extension has host access to). */
  tabURL?: string;
  /** The hosts whose disabled setting governs this sender's capture: its own, plus the tab's for a subframe. null when its own cannot be read. */
  hosts: string[] | null;
}

export interface SenderLike { tab?: { id?: number; url?: string } | null; url?: string; origin?: string; frameId?: number }

export function senderContext(sender: SenderLike, ownURL: string, named?: unknown): SenderContext {
  const ok = (o: string): boolean => o !== "" && o !== "null";
  const originOf = (u: string | undefined): string | null => {
    try { const o = new URL(u ?? "").origin; return ok(o) ? o : null; } catch { return null; }
  };
  const hostOf = (u: string | undefined): string | null => {
    try { return new URL(u ?? "").hostname || null; } catch { return null; }
  };
  const inTab = sender.tab !== undefined && sender.tab !== null;
  const own = ownURL !== "" && typeof sender.url === "string" && sender.url.startsWith(ownURL);
  // A sender in no tab is the popup only when it names no URL (Safari may omit it) or one of this extension's own pages.
  const tablessKind: SenderKind = sender.url === undefined || own ? "popup" : "unknown";
  const kind: SenderKind = !inTab ? tablessKind : own ? "extensionTab" : sender.frameId === 0 ? "topFrame" : "subframe";
  const frame = hostOf(sender.url);
  const tabURL = inTab ? sender.tab?.url : undefined;
  const top = kind === "subframe" ? hostOf(tabURL) : null;
  const origin = typeof sender.origin === "string" ? (ok(sender.origin) ? sender.origin : null) : originOf(sender.url);
  const tabId = isPageKind(kind) ? sender.tab?.id : typeof named === "number" && Number.isInteger(named) ? named : undefined;
  return {
    kind,
    ...(tabId === undefined ? {} : { tabId }),
    ...(isPageKind(kind) && sender.frameId !== undefined ? { frameId: sender.frameId } : {}),
    ...(typeof sender.url === "string" ? { url: sender.url } : {}),
    origin,
    ...(typeof tabURL === "string" ? { tabURL } : {}),
    hosts: frame === null ? null : top === null ? [frame] : [frame, top],
  };
}

/** The longest page URL a page message names, or jobRow and jobKey ask the host about. */
export const MAX_JOB_URL = 2048;

/** The only page messages that may carry a `url`: the page being viewed, which the browser's sender.url misses after history.pushState. */
export const PAGE_URL_TYPES: ReadonlySet<string> = new Set([
  "appliedSignal", "jobRow", "jobKey",
  "coverGet", "resumeGet", "resumePut", "resumeUseRecent", "resumeLegacyInfo", "resumeUseLegacy", "resumePreview",
  "submitBegin", "submitConfirm",
]);

/**
 * The page URL a page sender's message names: {} when it names none (or is not a PAGE_URL_TYPES message, which
 * checkSender refuses for carrying one), {url} when it is a string within MAX_JOB_URL, an http(s) URL, and on exactly
 * the origin the browser reports for the sender; otherwise {error}. A url that is sent and bad is never replaced by a guess.
 */
export function pageSentURL(msg: object, ctx: SenderContext): { url?: string } | { error: string } {
  const own = Object.getOwnPropertyDescriptor(msg, "url");
  if (own === undefined || !("type" in msg) || typeof msg.type !== "string" || !PAGE_URL_TYPES.has(msg.type)) return {};
  const v: unknown = own.value;
  if (typeof v !== "string" || v === "" || v.length > MAX_JOB_URL) return { error: "carries a url that is not a bounded string" };
  let u: URL;
  try { u = new URL(v); } catch { return { error: "carries a url that does not parse" }; }
  if (u.protocol !== "http:" && u.protocol !== "https:") return { error: "carries a url that is not http(s)" };
  if (ctx.origin === null || u.origin !== ctx.origin) return { error: "carries a url that is not on the sender's origin" };
  return { url: v };
}

/** The sender-table key: the message type, or `type.op` for a type whose operations differ in who may send them. */
export type PolicyKey = Exclude<ToBackground["type"], "contacts"> | `contacts.${ContactsMessage["op"]}`;
export const policyKey = (m: { type: ToBackground["type"]; op?: unknown }): PolicyKey =>
  (m.type === "contacts" ? `contacts.${String(m.op)}` : m.type) as PolicyKey;

/**
 * Who may send each background message, by kind. The background refuses any other sender with `bad_request`
 * before it reads or writes anything, so a confused content script cannot rewrite the bank or its settings, and
 * the popup cannot ask for what only a page gets. The mapped type makes a new message type fail to compile until
 * it has a policy.
 *
 * The extension page in a tab holds the popup's rights wherever the popup holds them (the popup is also opened that
 * way to drive it), but it is its own kind: it is never a page, and handlers never act for the tab it sits in.
 */
const POPUP: readonly SenderKind[] = ["popup", "extensionTab"];
const TOP_FRAME: readonly SenderKind[] = ["topFrame"];
const POPUP_OR_TOP: readonly SenderKind[] = [...POPUP, ...TOP_FRAME];
const PAGE: readonly SenderKind[] = ["topFrame", "subframe"];
const ANY: readonly SenderKind[] = [...POPUP, ...PAGE];
export const SENDER_POLICY: { [K in PolicyKey]: readonly SenderKind[] } = {
  getBank: ANY,
  capture: ANY,
  filled: PAGE,
  fillReport: PAGE,
  exportFillReports: POPUP,
  setSettings: POPUP,
  deleteAnswer: POPUP,
  editAnswer: POPUP,
  replaceBank: POPUP,
  clearBank: POPUP,
  clearLocal: POPUP,
  resetHome: POPUP,
  draft: PAGE,
  // A page reads one contact and asks the owner to choose one; only the popup writes, lists or imports the catalog.
  "contacts.get": ANY,
  "contacts.choose": PAGE,
  "contacts.put": POPUP,
  "contacts.list": POPUP,
  "contacts.import": POPUP,
  contactsCopied: POPUP,
  jobStart: PAGE,
  jobPoll: PAGE,
  similar: PAGE,
  appliedSignal: ANY,
  appliedPending: ANY,
  jobRow: PAGE,
  jobKey: PAGE,
  appliedMark: ANY,
  appliedDismiss: ANY,
  bootContent: PAGE,
  bootCrawler: TOP_FRAME,
  frameReady: PAGE,
  frames: ANY,
  ingestJobs: POPUP_OR_TOP,
  armSaveSearch: POPUP,
  coverGet: PAGE,
  coverInfo: POPUP,
  coverOpen: POPUP,
  resumeGet: PAGE,
  resumeRecent: PAGE,
  resumeUseRecent: PAGE,
  resumeLegacyInfo: ANY,
  resumeUseLegacy: ANY,
  resumeInfo: POPUP,
  resumePut: ANY,
  resumeDelete: POPUP,
  resumePreview: ANY,
  resumeShow: PAGE,
  attachResume: PAGE,
  fillHeartbeat: PAGE,
  fillSettled: PAGE,
  // The popup and the shortcut ask for the active tab; a page asks for its own tab, which the browser names (checkSender refuses a tabId from it).
  fillRun: ANY,
  submitPage: POPUP,
  submitBegin: PAGE,
  submitConfirm: PAGE,
  submitUnconfirmed: PAGE,
  submitClear: PAGE,
  flowStart: PAGE,
  flowStop: PAGE,
  flowStatus: PAGE,
  flowStepChanged: PAGE,
  vaultStatus: POPUP,
  vaultEnable: POPUP,
  vaultUnlock: POPUP,
  vaultLock: POPUP,
  vaultDisable: POPUP,
  vaultKeepOsDisk: POPUP,
  vaultReset: POPUP,
  signInStatus: PAGE,
  signInFill: PAGE,
  signInStoreStatus: POPUP,
  signInStoreEnable: POPUP,
  signInStoreUnlock: POPUP,
  signInStoreLock: POPUP,
  signInStoreReset: POPUP,
  signInCredPut: POPUP,
  signInCredDelete: POPUP,
  credStatus: POPUP,
  credListOrigins: POPUP,
  credUnlock: POPUP,
  credLock: POPUP,
  credMigrate: POPUP,
  credGet: ANY,
  credPut: ANY,
  credDelete: ANY,
  exportDiagnosticBundle: POPUP,

};

const KIND_WORDS: Record<SenderKind, string> = { popup: "the popup", extensionTab: "an extension page in a tab", topFrame: "a page", subframe: "a page", unknown: "an unrecognised sender" };

/**
 * Null when this sender may send this message; otherwise the refusal to reply with. A page sender's message
 * carries no `tabId` (the browser's sender says it), no `url` except on PAGE_URL_TYPES (and then one that
 * pageSentURL accepts), no `host` for capture, no `key` for resumePreview, and an ingestJobs
 * `page.url` on the sender's own origin: a page cannot save a search for, or ingest jobs under, another site.
 */
export function checkSender(msg: ToBackground, ctx: SenderContext): { error: string; code: "bad_request" } | null {
  const key = policyKey(msg);
  const refuse = (error: string) => ({ error, code: "bad_request" as const });
  if (!SENDER_POLICY[key].includes(ctx.kind)) return refuse(`${key} is not accepted from ${KIND_WORDS[ctx.kind]}`);
  if (msg.type === "ingestJobs") {
    for (let i = 0; i < msg.jobs.length; i++) {
      if (!isAllowedJobUrl(msg.jobs[i]!.url, msg.page.url)) {
        return refuse(`ingestJobs job ${i} url host is not allowed for page`);
      }
    }
  }
  if (!isPageKind(ctx.kind)) return null;
  if (Object.hasOwn(msg, "tabId")) return refuse(`${key} from a page carries no tabId`);
  if (Object.hasOwn(msg, "url")) {
    if (!PAGE_URL_TYPES.has(msg.type)) return refuse(`${key} from a page carries no url`);
    const sent = pageSentURL(msg, ctx);
    if ("error" in sent) return refuse(`${key} ${sent.error}`);
  }
  if (msg.type === "bootContent") {
    if (ctx.tabId === undefined || !Number.isInteger(ctx.tabId) || ctx.tabId < 0 || ctx.frameId === undefined || !Number.isInteger(ctx.frameId) || ctx.frameId < 0) {
      return refuse("bootContent requires a valid tab and frame");
    }
  }
  if (msg.type === "bootCrawler") {
    if (ctx.tabId === undefined || !Number.isInteger(ctx.tabId) || ctx.tabId < 0 || ctx.frameId === undefined || !Number.isInteger(ctx.frameId) || ctx.frameId < 0) {
      return refuse("bootCrawler requires a valid tab and frame");
    }
  }
  if (msg.type === "capture" && Object.hasOwn(msg, "host")) return refuse("capture from a page carries no host");
  if (msg.type === "resumePreview" && Object.hasOwn(msg, "key")) return refuse("resumePreview from a page carries no key");
  if ((msg.type === "credGet" || msg.type === "credPut" || msg.type === "credDelete") && Object.hasOwn(msg, "origin")) return refuse(`${key} from a page carries no origin`);
  if (msg.type === "ingestJobs") {
    let pageOrigin: string | null = null;
    try { pageOrigin = new URL(msg.page.url).origin; } catch { /* refused below */ }
    if (pageOrigin === null || ctx.origin === null || pageOrigin !== ctx.origin) return refuse("ingestJobs page.url is not on the sender's origin");
  }
  return null;
}

export const TO_CONTENT: { [K in ToContent["type"]]: (m: Record<string, unknown>) => boolean } = {
  scan: () => true,
  fill: m => optBool(m.overwrite) && optBool(m.typeahead) && optBool(m.reopen) && optAttemptId(m.fillId),
  noFields: () => true,
  stillFilling: () => true,
  fillProbe: m => optAttemptId(m.fillId),
  submitPage: m => m.armed === true,
  checkConfirm: m => optAttemptId(m.attemptId) && optOrigin(m.expectedOrigin),
  capture: () => true,
  clearMarks: () => true,
  appliedShow: () => true,
  scrapeJobs: () => true,
  crawlToVani: m => typeof m.saveSearch === "boolean" &&
    (m.mode === "page" || m.mode === "all" || m.mode === "stop" || m.mode === "status") &&
    (m.urls === undefined || (Array.isArray(m.urls) && m.urls.length <= MAX_CRAWL_URLS && m.urls.every(u => typeof u === "string" && u.length <= 2048))),
  getRelevance: () => true,
  jumpToMissed: m => typeof m.index === "number",
  insertTailored: m => typeof m.label === "string" && m.label.length > 0 && m.label.length <= 1000 && typeof m.text === "string" && optOrdinal(m.ordinal) && optBool(m.overwrite),
  draftField: m => typeof m.label === "string" && m.label.length > 0 && m.label.length <= 1000 && optOrdinal(m.ordinal),
  attachResume: m => typeof m.name === "string" && typeof m.pdf === "string" && typeof m.pickedAt === "string",
  resumeNoted: m => typeof m.name === "string" && m.name.length > 0 && m.name.length <= 200,
  flowEvaluate: m => typeof m.flowId === "string" && ATTEMPT_ID_RE.test(m.flowId),
  flowAdvance: m => typeof m.flowId === "string" && ATTEMPT_ID_RE.test(m.flowId)
    && (m.expectedLabel === undefined || (typeof m.expectedLabel === "string" && m.expectedLabel.length <= 80))
    && (m.lastSignature === undefined || (typeof m.lastSignature === "string" && m.lastSignature.length <= 1024))
    && (m.timeoutMs === undefined || (typeof m.timeoutMs === "number" && Number.isFinite(m.timeoutMs) && m.timeoutMs >= 100 && m.timeoutMs <= 30_000)),
  flowSync: m => typeof m.active === "boolean"
    && optAttemptId(m.flowId)
    && (m.state === undefined || m.state === "running" || m.state === "waiting_transition")
    && (m.stepCount === undefined || (typeof m.stepCount === "number" && Number.isInteger(m.stepCount) && m.stepCount >= 0 && m.stepCount <= 100))
    && (m.maxSteps === undefined || (typeof m.maxSteps === "number" && Number.isInteger(m.maxSteps) && m.maxSteps >= 1 && m.maxSteps <= 100))
    && (m.reason === undefined || (typeof m.reason === "string" && m.reason.length <= 40))
    && (m.detail === undefined || (typeof m.detail === "string" && m.detail.length <= 300)),
  captureDiagnostic: () => true,
};

function check<M>(table: Record<string, (m: Record<string, unknown>) => boolean>, m: unknown): { msg: M } | { error: string } {
  if (!isRecord(m) || typeof m.type !== "string" || !Object.hasOwn(table, m.type)) return { error: UNKNOWN_MESSAGE };
  return table[m.type]!(m) ? { msg: m as M } : { error: `malformed ${m.type} message` };
}

export function checkToBackground(m: unknown): { msg: ToBackground } | { error: string } {
  return check<ToBackground>(TO_BACKGROUND, m);
}

export function checkToContent(m: unknown): { msg: ToContent } | { error: string } {
  return check<ToContent>(TO_CONTENT, m);
}

/** `fields`/`matched` are kept for older callers; `coverage` is the full breakdown. */
export interface ScanReply {
  fields: number;
  matched: number;
  host: string;
  disabled: boolean;
  coverage?: Coverage;
  audit?: FormAuditReport;
  relevance?: RelevanceResult;
  /** Other postings at this page's company were applied to lately (repeatapply.ts): a note for the panel, never a gate. */
  repeatApply?: RepeatApply;
  /** The posting's application form has a flagged question (formnote.ts): a note for the panel, never a gate. */
  formNote?: string;
  portal?: PortalInfo;
  job?: JobInfo;
  /** Active CAPTCHA or MFA verification challenge detected on this frame. */
  challengeGate?: ChallengeGate;
}
/**
 * Why a frame's fill ended: it filled (or found nothing to), it had no form field at all, it could not read the saved answers,
 * Vani is turned off on the site, or automation paused for a CAPTCHA/MFA challenge gate. Zero outcomes mean any of these, so a
 * frame says which; a frame that does not (an older one, an attachResume reply) says nothing, and nothing is assumed about it.
 */
export const FILL_EXITS = ["done", "no_fields", "no_bank", "disabled", "paused"] as const;
export type FillExit = (typeof FILL_EXITS)[number];
/** `fields`: how many form fields the frame found (never less than its outcomes). */
export interface FillReply { outcomes: FillOutcome[]; exit?: FillExit; fields?: number }
/** Cross-frame attachResume reply from background to content script. */
export interface AttachResumeReply {
  outcomes?: FillOutcome[];
  transportFailed?: number[];
  timedOut?: number[];
  replyFailed?: number[];
  busy?: number[];
  failed?: Array<{ frameId: number; error: string }>;
  error?: string;
}
/** `unchanged` counts answers the bank already held, which a repeat save skips. */
/** Most URLs one crawlToVani message may carry; the popup's chunked LinkedIn save (crawlrun.ts) sends exactly this many a message. */
export const MAX_CRAWL_URLS = 200;

/** `refused`: why a save was turned away (capture off for the site, bank unreadable), shown instead of a count of 0. */
export type CaptureReply = Omit<CaptureResult, "bank"> & { unchanged?: number; refused?: string };
/** `rev` is the Mac app's revision of `bank`; absent when the bank is kept in the browser (which has none). */
export type BankReply = { bank: Bank; mode: "mac-app" | "browser"; note: string | null; rev?: number } | { error: string };

const COUNTS = ["added", "updated", "skippedSecret", "skippedSelfId", "skippedEmpty"] as const;
const isCount = (x: unknown): x is number => typeof x === "number" && Number.isFinite(x) && x >= 0;

export function isFillReply(r: unknown): r is FillReply {
  return isRecord(r) && Array.isArray(r.outcomes) && r.outcomes.every(o => isRecord(o) && typeof o.filled === "boolean") &&
    (r.exit === undefined || (typeof r.exit === "string" && (FILL_EXITS as readonly string[]).includes(r.exit))) &&
    (r.fields === undefined || (typeof r.fields === "number" && Number.isInteger(r.fields) && r.fields >= 0 && r.fields <= 1_000_000));
}

/** A capture reply's stored rows: indexes into the message's fields, which the background caps at 500. */
const isStoredRows = (x: unknown): x is number[] =>
  Array.isArray(x) && x.length <= 500 && x.every(i => Number.isInteger(i) && (i as number) >= 0 && (i as number) < 500);

export function isCaptureReply(r: unknown): r is CaptureReply {
  return isRecord(r) && COUNTS.every(k => isCount(r[k])) && (r.unchanged === undefined || isCount(r.unchanged)) && (r.skippedFull === undefined || isCount(r.skippedFull)) && (r.stored === undefined || isStoredRows(r.stored)) && (r.refused === undefined || (typeof r.refused === "string" && r.refused.length <= 500));
}

export function isScanReply(r: unknown): r is ScanReply {
  return isRecord(r) && isCount(r.fields) && isCount(r.matched) && typeof r.host === "string" && typeof r.disabled === "boolean" &&
    (r.coverage === undefined || isRecord(r.coverage));
}

/** Structural keys whose values are identifiers, metadata, or URLs rather than free-text page content. */
const SANITIZE_SKIP_KEYS: ReadonlySet<string> = new Set([
  "id", "kind", "provider", "state", "via", "updated_at", "url", "key",
]);

function sanitizeValue(v: unknown, skipKeys: ReadonlySet<string>): unknown {
  if (typeof v === "string") return scrubContactTokens(v);
  if (Array.isArray(v)) return v.map(item => sanitizeValue(item, skipKeys));
  if (isRecord(v)) {
    const out: Record<string, unknown> = {};
    for (const [k, val] of Object.entries(v)) {
      out[k] = skipKeys.has(k) ? val : sanitizeValue(val, skipKeys);
    }
    return out;
  }
  return v;
}

/**
 * Request-boundary sanitizer for direct `draft` messages: strips contact-shaped tokens
 * (emails and phone numbers) from the question and posting before leaving the browser.
 */
export function sanitizeDraftPayload(question: string, job: JobInfo): { question: string; job: JobInfo } {
  return {
    question: scrubContactTokens(question),
    job: {
      company: scrubContactTokens(job.company),
      title: scrubContactTokens(job.title),
      description: scrubContactTokens(job.description),
    },
  };
}

/**
 * Request-boundary sanitizer for `jobStart` payloads: strips contact-shaped tokens from
 * outbound request strings before leaving the browser. `resumeJob` carries only a tracked
 * posting key (no page text) and is left intact.
 */
export function sanitizeJobStartPayload(kind: JobKind, request: object): object {
  if (kind === "resumeJob") return request;
  return sanitizeValue(request, SANITIZE_SKIP_KEYS) as object;
}

/**
 * Trust-boundary identifying-word scrubber for `jobStart` (`draft` and `suggest`) payloads.
 * Runs after `sanitizeJobStartPayload` so bank and Jarvis contact names/handles never leave
 * the browser even if a buggy content script omits local scrubbing.
 */
export function scrubJobStartIdentifying(
  kind: "draft" | "suggest",
  request: object,
  idents: readonly string[],
  secrets?: SecretFilter,
): { ok: true; request: object } | { ok: false; error: string; code: "bad_request" } {
  const safe = sanitizeJobStartPayload(kind, request);
  if (!isRecord(safe)) return { ok: true, request: safe };
  const out: Record<string, unknown> = { ...safe };
  if (isRecord(out.job)) {
    out.job = scrubJobInfo(
      {
        company: typeof out.job.company === "string" ? out.job.company : "",
        title: typeof out.job.title === "string" ? out.job.title : "",
        description: typeof out.job.description === "string" ? out.job.description : "",
      },
      idents,
      MAX_COMPANY_CHARS,
      MAX_TITLE_CHARS,
      MAX_DESCRIPTION_CHARS,
      secrets,
    );
  }
  if (kind === "draft") {
    if (typeof out.question === "string" && isPersonalQuestion(out.question, idents, "", secrets)) {
      return { ok: false, error: "Vani does not draft personal or contact questions.", code: "bad_request" };
    }
    return { ok: true, request: secrets ? scrub(out, [], secrets) : out };
  }
  if (Array.isArray(out.fields)) {
    const kept = out.fields.filter(f => {
      if (!isRecord(f) || typeof f.label !== "string") return false;
      if (isPersonalQuestion(f.label, idents, "", secrets)) return false;
      if (f.kind === "choice" && Array.isArray(f.options)) {
        if (f.options.some(o => typeof o === "string" && isPersonalOption(o, idents, secrets))) return false;
      }
      return true;
    });
    if (kept.length === 0) {
      return { ok: false, error: "no new free-text questions on this page to suggest answers for", code: "bad_request" };
    }
    out.fields = kept;
  }
  return { ok: true, request: secrets ? scrub(out, [], secrets) : out };
}
