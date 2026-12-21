// Content script: saves your answers as you commit them (and flushes on submit,
// Next/Continue, Enter, route change, tab hide) and fills a form from saved
// answers when you ask. Fill, Draft and scan never submit a form. Submit this
// page is a separate action, off until the owner turns it on.
//
// Frames: a frame whose parent is same-origin does nothing itself; the parent's
// script walks into it (extract.ts) and listens on its document, so one frame
// owns each page and nothing is counted twice. A cross-origin frame (an iCIMS
// or Greenhouse embed on a company site) runs its own copy where the manifest
// matches its host or the popup injected it. On a host the manifest does not
// match, the extension cannot enter a cross-origin frame at all. The popup asks
// each frame that runs a copy on its own and adds the answers up (frames.ts).
import type { Bank, FieldInfo } from "./types";
import { AI_ATTR, ANSWER_OF_ATTR, type FieldRef, type FillMatch, type ScanOptions, fillActing, fillMatch, fillWriting, filledBy, forgetFill, readRefValue, scanForm, withReviewTags, writeStatus } from "./extract";
import { getScanCoordinator } from "./scancache";
import { DRAFT_VALUE_ATTR, clearDraftUserEdit, evaluateCoverGate, evaluateWrites, noteDraftUserEdit, requiredCoverRefs } from "./readback";
import { FIELD_DESC_ID, type ChooseBudget, type FillOutcome, beginFill, clearMarks, createEmptyListCollector, fillAll, fillRef, insertDraft, filledElements, newFillDeadline, newPromptBudget, onFillTeardown, peekLazyOptions, realClick, recentGuardedWrites, stripFieldDescToken, undoCount, undoFill, unmarkField } from "./fill";
import { type EntryOps, type Swept, entriesCount, entriesLine, runEntries, sweepEmptyEntries, undoEntries } from "./entries";
import { MAX_CONTACT_ASKS, NOT_RUN_NOTE, createFillContacts, jarvisKeyOf, loadReviewContacts, readGet } from "./contacts";
import { bankAnswerValues, buildFillReport, createFillTelemetry, errorOf, initialIfFresh, learnableSubmit, mergeContactTexts, personalValues, rowOf, rowsFromAudit } from "./fillreport";
import type { Exit, FillReport, FillReportRow, SubmitGateCode, SubmitReport, Trigger } from "./fillreportwire";
import { type Coverage, type PageQuestion, bucketOf, coverageLine, coverageOf, noteLines } from "./coverage";
import { type FlushResult, MIN_FORM_FIELDS, type Tracker, createTracker, flushNotice } from "./tracker";
import {
  UNDRAFTED_NOTE, type DraftOffer, askableChoice, choiceMatch, currentText, draftEnabled, rawText, draftOffer, newTally, pickOrdinal, postingTooShort, splitUnknown, suggest,
  suggestMessage, tallyChoice, tallyInsert,
} from "./suggest";
import { isReadableJob, navigationHref, postingHeaderKey, postingKey, readJobInfo } from "./jobinfo";
import { DRAFT_FIELD_ABSENT, DRAFT_FIELD_AMBIGUOUS, DRAFT_FIELD_BUSY, DRAFT_HELP, MAX_ATTEMPT, MAX_COMPANY_CHARS, MAX_DESCRIPTION_CHARS, MAX_TITLE_CHARS, type DraftReply, type JobInfo, buildDraftRequest, draftHelp, maxWordsFor, parseDraftReply } from "./draft";
import { bankIdentifyingWords, isPersonalQuestion, scrubJobInfo } from "./privacy";
import { classify } from "./classify";
import { BANK_FULL, hostDisabled } from "./bank";
import { type AppliedFlow, type AppliedUi, createAppliedFlow, offerSubject, pageKey, postingKey as applicationKey } from "./applied";
import { classifyNavButton, type NavButtonContext } from "./navbutton";
import {
  DRAFT_JOB_TIMEOUT_MS, type FieldSuggestion, OLDER_VANI, SUGGEST_TIMEOUT_MS, type SuggestField, type SuggestRequest,
  buildSuggestRequest, runJob, runSuggest,
} from "./suggestjob";
import type { AttachResumeReply, CaptureReply, DraftResponse, FillReply, ScanReply, PageToBackground, ToContent } from "./messages";
import { DEFAULT_STEP_WAIT_MS, flowHaltMessage, type MultiStepFlowRecord } from "./multistep";
import { evaluatePageStep, hasDeterministicAdvanceControl, scanAdvanceControls } from "./stepgate";
import { FILL_BUSY, contentListener, fillClaimHeld, fillInvokedByHolder } from "./frames";
import { type DiagnosticCapturePayload, buildFieldInventory, prestripDocument } from "./diagcapture";
import { FILLING, NO_FIELDS_TEXT, type OwnFill, createFillPhase, createPanelFill, ownOf, replyOf, stillFilling, totalsOf, totalsText } from "./fillpanel";
import { unreadSite } from "./jobsites";
import { getLinkedInDetailReader, isLinkedInJobPage } from "./linkedin-host";
import { CRAWLER_LOAD_FAILED, type CrawlerBridge, type CrawlerUiHost, crawlerBootDue, getCrawlerBridge, scrapeLoadFailure } from "./crawler-bridge";
import { detectPortal, type PortalInfo } from "./portal";
import { evaluateRelevance, targetProfileFromBank, type RelevanceResult } from "./relevance";
import { type FindRow, applyVaniRow, scorePillText, scoreTone, withRowError } from "./jobrow";
import { renderSourceAttributionElement, sourceNoteOf } from "./attribution";
import { noticeOf } from "./formnote";
import { createRepeatNote } from "./repeatapply";
import { type ModalController, createModalController } from "./modal";
import {
  computeTipPosition, fillShortcutLabel, signInPill,
  type BadgeTone, type NoticeButton, type PanelHandle, type Pos, type SignInPillHandle, type SignInPillState, type Ui, badge, badgeClass, challengeNoticeCard, clip, createNoticeStack, mountUi, noticeCard as pageNoticeCard, panel as buildPanel, setHidden, tooltip,
} from "./pageui";
import { detectLoginForm, fillLoginForm } from "./login";
import {
  activeIn, focusLanded, hasFocusWithin, observeOverflowTabindex, patchAttr, patchText, reconcileKeyedChildren,
  setButtonHandler, stableElementKey, type OverflowTabindexController,
} from "./reconcile";
import { auditForm, jumpToField, onStepUploadTransition, pruneUploadedFields, resetUploadedFields, setUploadStep, watchUploads, type FormAuditReport } from "./formaudit";
import { challengeHandoffText, createChallengeHandoff, detectChallengeGate } from "./gates";
import { templateTailoring, openAnswerFill, OPEN_ANSWER_HOLD } from "./tailor";
import { heldReview, matchField, whyNoMatch } from "./match";
import { parseCoverGet, type CoverFetch } from "./cover";
import { askWithin, budgetField } from "./nativewait";
import { CONFIRM_WAIT_MS, POST_REDIRECT_CONFIRM_WAIT_MS, SUBMIT_PENDING_TTL_MS, decideAdvance, decideSubmit, hasAuthOrCaptchaGate, isNotASubmit, observeSubmitConfirmation, waitForSubmitConfirmation } from "./submit";
import { isHiddenStatic } from "./visibility";
import { collectSubmitControls, findSubmitTarget, frameRectInWindow, scopedSubmitDocuments } from "./iframes";
import { MAX_RESUME_BYTES, RESUME_JOB_TIMEOUT_MS, RESUME_KEYED_TIMEOUT_MS, type ResumeFetch, checkResumeFile, isResumeField, openHeldResume, parseResumeGet, parseResumeRecent, toBase64 } from "./resume";
import { type OfferAction, type OfferUi, type PickedFile, createResumeOffer } from "./resumeoffer";
import { TYPEAHEAD_KEY, TYPE_CITY_KEY, emptyBank, type Match, parseTypeCity, parseTypeahead } from "./types";
import {
  AUTOFILL_TIMEOUT_MS, type BuiltRequest, PROVIDER_KEY, type Proposal, type Provider, type ReviewReply, type ReviewSource, buildAutofillRequest, canApply,
  parseAutofillReply, parseProvider, providerName, reasonsByLabel, retell, reviewMatch, reviewTitle, summaryLine, trimmedNote, inApplyAll,
  changeText, proposedValue, settleApply,
} from "./autofilljob";
import { createBankMemo } from "./bankcache";
import { DEFAULT_OBSERVE_INIT, QUIET_MS, carryMatches, createPausableClock, observeRoots, runRounds, waitForQuiet } from "./rounds";
import { type PostFillGuard, createPostFillGuard } from "./postfillguard";
import { type SimilarRequest, awaitsMeaning, emptyReport, matchAll, optionPicker, settleBySimilarity, similarLine } from "./similar";

const PANEL_LIST = 8;
const MAX_APPLY_FAIL_REPORTS = 10;

function send<T>(msg: PageToBackground): Promise<T> {
  return chrome.runtime.sendMessage<T>(msg);
}

interface BankRead { bank: Bank; rev?: number; native?: { ms: number; chunks: number } }

/** `fresh`: the background must read the bank again rather than serve the copy it memoised in the last 2 s. */
async function readBank(fresh = false): Promise<BankRead> {
  const r = await send<{ bank?: Bank; rev?: number; native?: { ms?: unknown; chunks?: unknown }; error?: string }>(fresh ? { type: "getBank", fresh: true } : { type: "getBank" });
  if (!r?.bank) throw new Error(r?.error ?? "no bank");
  const n = r.native;
  const native = n && typeof n.ms === "number" && typeof n.chunks === "number" && Number.isFinite(n.ms) && Number.isFinite(n.chunks) && n.chunks >= 1
    ? { ms: n.ms, chunks: n.chunks } : undefined;
  return { bank: r.bank, rev: typeof r.rev === "number" ? r.rev : undefined, ...(native ? { native } : {}) };
}

// The last bank read, kept for the 2 s a scan may reuse it (bankcache.ts). A read with the same revision
// keeps the held object, so "the same bank" can be asked with ===. A failed read is never kept.
const bankMemo = createBankMemo<BankRead>({
  fetch: () => readBank(),
  reuse: (held, next) => (held.rev !== undefined && held.rev === next.rev ? held : next),
});

/**
 * The bank as it is now, not as the background memoised it a moment ago: fill, save and the popup's
 * scan use this, since a fill from a bank an edit in the Mac app has just changed would write stale
 * answers. The memo holds the result (keeping the object when the revision is the same, so `===` works).
 */
async function bank(): Promise<Bank | null> {
  return (await bankTimed())?.bank ?? null;
}

/** bank(), and with it what this read spent in the Mac app (undefined when the background did not time it): Fill's report. */
async function bankTimed(): Promise<{ bank: Bank; native?: { ms: number; chunks: number } } | null> {
  try {
    const read = await readBank(true);
    bankMemo.set(read);
    return { bank: (bankMemo.peek() ?? read).bank, ...(read.native ? { native: read.native } : {}) };
  } catch { return null; }
}

/** The bank for a scan the page triggered itself, which fires on every input: a copy under 2 s old will do. */
async function scanBank(): Promise<Bank | null> {
  try { return (await bankMemo.get()).bank; } catch { return null; }
}

function disabledHere(b: Bank | null): boolean {
  return !!b && hostDisabled(b, location.hostname);
}

function coveredByParent(): boolean {
  if (window.parent === window) return false;
  try { return !!window.parent.document; } catch { return false; }
}

const NOTHING: CaptureReply = { added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0, unchanged: 0 };

// Created only in the frame that owns the page (see the wiring at the bottom),
// so a deferring frame or a second injection never holds listeners.
let tracker: Tracker;

function announce(r: FlushResult): void {
  const notice = flushNotice(r);
  if (notice) toast(notice);
}

async function capture(reason: string): Promise<CaptureReply> {
  const r = await tracker.flush(reason, reason === "saved");
  return r ?? NOTHING;
}

// The last scan's unanswered fields, for the live-help rows in the panel.
let lastBank: Bank | null = null;
let lastUnknown: FieldRef[] = [];
let lastRefs: FieldRef[] = [];
let lastAudit: FormAuditReport | undefined;
let lastRelevance: RelevanceResult | undefined;
let lastPortal: PortalInfo | undefined;

// The matches the last scan computed, with the bank they came from, for fill to reuse (see fill()).
let lastScan: { refs: FieldRef[]; matches: Map<FieldRef, Match | null>; bank: Bank | null } | undefined;

const VANI_ROW_TTL_MS = 60_000;
/** A row that did not come (an error, or no answer from the worker) is asked for again after this; the background's own backoff decides whether the Mac app is. */
const VANI_ROW_RETRY_MS = 5_000;

interface VaniRowEntry {
  url: string;
  /** When the last lookup settled and how long it holds; 0 until one has. */
  at: number;
  ttl: number;
  /** The last row or error read for this page; it stays on screen while the next lookup runs. */
  result?: FindRow | { error: string };
  inflight?: Promise<void>;
}
let vaniRow: VaniRowEntry | undefined;

/** Vani's row for the page the scan is on, once one has been read for exactly this URL. */
function vaniRowResult(): FindRow | { error: string } | undefined {
  return vaniRow?.url === location.href ? vaniRow.result : undefined;
}

/**
 * Starts the lookup of Vani's own row for this page's posting unless one is running or a recent answer holds, and
 * returns it for a caller that must wait (the popup's scan). Only the top frame asks; the background joins every
 * ask for a page into one `vani` run. The page's own scans never wait on it: the panel is drawn from the page
 * first, and a row that arrives redraws it in place, only when the page is still on the URL it was asked for
 * and the owner has not closed the panel. An arriving row starts no lookup: the redraw finds it held.
 */
function requestVaniRow(): Promise<void> | undefined {
  const url = location.href;
  if (window.top !== window && (coveredByParent() || pageKey(url) === null)) return undefined;
  if (vaniRow?.url !== url) vaniRow = { url, at: 0, ttl: 0 };
  const entry = vaniRow;
  if (entry.inflight) return entry.inflight;
  if (entry.at !== 0 && Date.now() - entry.at < entry.ttl) return undefined;
  entry.inflight = (async () => {
    let result: FindRow | { error: string } | undefined;
    try {
      const r = await send<FindRow | { error: string }>({ type: "jobRow", url });
      result = r && typeof r === "object" ? r : { row: null };
    } catch { /* the worker is not there: the estimate stays and a later scan asks again */ }
    if (vaniRow !== entry) return; // the page moved to another URL while this ran: its answer is not this page's
    entry.inflight = undefined;
    entry.at = Date.now();
    if (result) entry.result = result;
    entry.ttl = !result || "error" in result ? VANI_ROW_RETRY_MS : VANI_ROW_TTL_MS;
    if (result && location.href === url && !panelDismissed) void scheduleScan();
  })();
  return entry.inflight;
}

/**
 * Vani's own row for this page's posting in place of the page-text estimate, from what requestVaniRow has read.
 * No row yet, no Mac app, or an older vani leaves the labelled estimate; an unreadable row says why.
 */
function vaniRelevance(estimate: RelevanceResult): RelevanceResult {
  const r = vaniRowResult();
  if (!r) return estimate;
  if ("error" in r) return withRowError(estimate, r.error);
  return r.row ? applyVaniRow(estimate, r.row) : estimate;
}

/** The repeat-apply note of the answer vaniRelevance reads for this page (repeatapply.ts); a note only. */
function vaniRepeatApply(): ScanReply["repeatApply"] {
  const r = vaniRowResult();
  return r && "repeatApply" in r ? r.repeatApply : undefined;
}

/** The form note of the same answer (formnote.ts); a note only. */
function vaniFormNote(): ScanReply["formNote"] {
  const r = vaniRowResult();
  return r && "formNote" in r ? r.formNote : undefined;
}

/** `cached`: a scan the page's own activity triggered may use a bank read under 2 s ago; a scan someone asked for reads it afresh. */
async function scan(cached = false): Promise<ScanReply> {
  return (await scanRead(cached)).reply;
}

/** The text the panel and Fill's toast give when the saved answers could not be read (Fill: "Fill stopped: " + this). */
const BANK_UNREADABLE = "Vani could not read your saved answers.";

const scanDoc = (opts?: ScanOptions) => getScanCoordinator(document).scan(opts);

/** A scan, and whether its bank read failed: with no bank nothing was matched, so its unknown list is not a finding. */
async function scanRead(cached: boolean, opts?: { liveInput?: boolean }): Promise<{ reply: ScanReply; bankUnreadable: boolean }> {
  const b = await (cached ? scanBank() : bank());
  const s = scanDoc();
  wireDocuments(s.roots);
  lastBank = b;
  lastRefs = s.refs;
  lastStats = statsOf(s);
  const matches = new Map<FieldRef, Match | null>();
  if (window.top === window && isLinkedInJobPage(document, location.href) && !getLinkedInDetailReader()) {
    await ensureCrawler({ auto: true });
    jobCache = null;
  }
  const job = jobInfo(opts?.liveInput === true);
  const coverage = coverageOf(s.refs, b, location.hostname, { capped: s.capped, unread: s.unread }, matches, job.description.trim().length, whyNoMatch, applicationKey(location.href));
  lastScan = { refs: s.refs, matches, bank: b };
  // A field is "unknown" exactly when it was matched (not skipped) and nothing matched; without a bank nothing is matched, so ask bucketOf.
  lastUnknown = b
    ? s.refs.filter(r => matches.has(r) && matches.get(r) === null && !r.manual)
    : s.refs.filter(r => bucketOf(r.info, r.manual, b, location.hostname).bucket === "unknown");
  const gate = detectChallengeGate(document, s.roots);
  challengeHandoff.sync(gate, s.roots);
  const audit = auditForm(s.refs, s.roots, gate);
  lastAudit = audit;
  const portal = detectPortal(document, location.href);
  lastPortal = portal;
  // Only a posting actually read from this page is rated: a score for an empty or half-rendered read would look like a verdict.
  const estimate = isReadableJob(job)
    ? evaluateRelevance({ title: job.title, company: job.company, description: job.description, ...(job.location ? { location: job.location } : {}) }, targetProfileFromBank(b))
    : undefined;
  const disabled = disabledHere(b);
  const shouldLookupRow = !disabled && (Boolean(estimate) || portal.isATS || coverage.found >= MIN_FORM_FIELDS);
  if (shouldLookupRow) void requestVaniRow(); // no scan waits for the row: the popup follows it with getRelevance
  const relevance = estimate ? vaniRelevance(estimate) : undefined;
  lastRelevance = relevance;
  const repeatApply = shouldLookupRow ? vaniRepeatApply() : undefined;
  const formNote = shouldLookupRow ? vaniFormNote() : undefined;

  return {
    bankUnreadable: b === null,
    reply: {
      fields: coverage.found,
      matched: coverage.known,
      host: location.hostname,
      disabled,
      coverage,
      audit,
      relevance,
      ...(repeatApply ? { repeatApply } : {}),
      ...(formNote ? { formNote } : {}),
      portal,
      job,
      ...(gate ? { challengeGate: gate } : {}),
    },
  };
}

/** Watches the page, and every open shadow root the last scan walked, for elements added/removed and filtered visibility/enablement attributes. */
function observeDom(roots: readonly Node[]): (onChange: () => void) => () => void {
  return onChange => observeRoots(roots.length ? roots : [document], onChange, DEFAULT_OBSERVE_INIT);
}

/** Active post-fill reconciliation guard for the most recent performFill, if any. */
let activeGuard: PostFillGuard | null = null;

function stopPostFillGuard(): void {
  const g = activeGuard;
  activeGuard = null;
  g?.stop();
}

onFillTeardown(stopPostFillGuard);

/**
 * The cover letter and the resume chosen for this page's job, from the Mac app (through the background); a reason when there
 * is none. `until`: a Fill's hard deadline (epoch ms), past which the wait is cut (nativewait.ts); absent outside a Fill.
 */
async function coverForThisJob(until?: number): Promise<CoverFetch> {
  try {
    return parseCoverGet(await askWithin(until, budgetMs => send<unknown>({ type: "coverGet", url: location.href, ...budgetField(budgetMs) })));
  } catch {
    return parseCoverGet({ error: "the extension's background did not answer", code: "background" });
  }
}

async function resumeForThisJob(until?: number): Promise<ResumeFetch> {
  try {
    return parseResumeGet(await askWithin(until, budgetMs => send<unknown>({ type: "resumeGet", url: location.href, ...budgetField(budgetMs) })));
  } catch {
    return parseResumeGet({ error: "the extension's background did not answer", code: "background" });
  }
}

/** One similar request, through the background. A throw (no worker) is read as "did not run" by similar.ts. */
function askSimilar(req: SimilarRequest): Promise<unknown> {
  return send<unknown>({ type: "similar", texts: req.texts, split: req.split, private: req.private, minCos: req.minCos });
}

/**
 * Fill the page. Every fill enters through the message path (contentListener, which holds this frame's lock and calls
 * fillInvokedByHolder): the popup's and the shortcut's fan-out, and the panel's own press, which asks the background for
 * that same tab-wide fill. A press that is not inside the holder's call is the panel's: fillFromPanel.
 */
async function fill(overwrite = false, typeahead = false, reopen = false): Promise<FillReply> {
  if (reopen) panelDismissed = false; // a Fill the owner asked for brings back a panel they closed, in the frames the background names (popup, shortcut: all; a panel's press: its own); the scan after it draws it
  if (fillInvokedByHolder()) {
    try {
      const reply = await performFill(overwrite, typeahead);
      ownFill = ownOf(reply);
      return reply;
    } catch (e) {
      ownFill = { exit: "threw", fields: 0, totals: totalsOf([]) };
      throw e;
    }
  }
  await panelFill.run(overwrite, typeahead);
  return { outcomes: [] };
}

/** This frame's own result of its latest fill, for the panel's press to read once the tab-wide fill returns (fillpanel.ts panelResult). */
let ownFill: OwnFill | undefined;

/** The step this frame's fill is in, for a second press's message. */
const fillPhase = createFillPhase();

/** What a second press says: the running fill's phase, here. */
const stillFillingNow = (): string => stillFilling(fillPhase.get());

/**
 * The panel's Fill. It takes no lock of its own: the background's fan-out sends this frame its own fill message, and a lock
 * taken here would refuse it. Its one claim is the background's per-tab gate, taken by fillRun. The reply is counts only.
 */
const panelFill = createPanelFill({
  send: m => send<unknown>(m),
  toast: text => (text === FILLING ? beginFillToast() : toast(text)),
  append: text => toast(`${statusMain} ${text}`.trim()),
  own: () => ownFill,
  clearOwn: () => { ownFill = undefined; },
  phase: fillPhase,
  claimHeld: fillClaimHeld,
  busy: () => sendReport(busyReport),
  // The throw is from the message to the background, before any fill ran.
  threw: e => sendReport(() => buildFillReport({ trigger: "fill", exit: "threw", portal: portalId(), scan: lastStats, filled: 0, rows: [], error: errorOf(e, [...bankAnswerValues(lastBank), ...personalNow()]) })),
});

/** The panel's status before a Fill put "Filling…" there: a frame that finds nothing to fill puts it back. */
let preFillStatus = "";

function beginFillToast(): void {
  if (!statusMain.startsWith(FILLING)) preFillStatus = statusMain;
  toast(FILLING);
}

/** The Fill ended in this frame with nothing to say here (no field in it): drop the held text, so the next scan owns the status line again. */
function endFillToast(): void {
  heldUntil = 0;
  setStatus(preFillStatus);
}

// --- fill reports -------------------------------------------------------------------------------
// What a Fill, page step, Submit, Review, Apply, correction or undo could not finish goes to the Mac app (through the
// background, which adds the hosts and the version) so a later version can be fixed against real pages. Labels and reasons
// only, never a value (fillreport.ts). Sending is fire and forget: a report never changes, delays or fails what the owner did.

type ScanStats = { fields: number; capped: boolean; nodesCapped: boolean; unread: number };
const statsOf = (s: { refs: readonly unknown[]; capped: boolean; nodesCapped: boolean; unread: number }): ScanStats =>
  ({ fields: s.refs.length, capped: s.capped, nodesCapped: s.nodesCapped, unread: s.unread });
let lastStats: ScanStats = { fields: 0, capped: false, nodesCapped: false, unread: 0 };
/** The contact texts fetched across wizard steps on this origin, for scrubbing labels of later reports. */
let lastContactTexts: string[] = [];
let lastContactOrigin = typeof location !== "undefined" ? location.origin : "";

function syncContactOrigin(): void {
  const cur = typeof location !== "undefined" ? location.origin : "";
  if (cur !== lastContactOrigin) {
    lastContactTexts = [];
    lastContactOrigin = cur;
  }
}

function portalId(): string {
  try { return detectPortal(document, location.href).id; } catch { return "other"; }
}

function personalNow(): string[] {
  syncContactOrigin();
  return personalValues({ bank: lastBank, contacts: lastContactTexts });
}

/** In-memory last fill report for the current page URL only; never persisted. */
let lastFillReport: { href: string; report: FillReport } | null = null;

/** Builds and sends one report. A host the owner turned off sends nothing; a builder that throws or a report that does not validate sends nothing. */
function sendReport(make: () => FillReport | null): void {
  try {
    if (lastBank && disabledHere(lastBank)) return;
    const report = make();
    if (!report) return;
    lastFillReport = { href: location.href, report };
    void send({ type: "fillReport", report }).catch(() => undefined);
  } catch { /* a report never changes what the owner did */ }
}

function rowsReport(trigger: Trigger, rows: readonly FillReportRow[], scan: ScanStats = lastStats): FillReport | null {
  return buildFillReport({ trigger, exit: "done", portal: portalId(), scan, filled: 0, rows });
}

/** A Fill that did not run: another one holds the claim. */
function busyReport(): FillReport | null {
  return buildFillReport({ trigger: "fill", exit: "busy", portal: portalId(), scan: lastStats, filled: 0, rows: [] });
}

/** A tab-wide fill that found no form field in any frame, reported once by the top frame. */
function noFieldsReport(): FillReport | null {
  return buildFillReport({ trigger: "fill", exit: "no_fields", portal: portalId(), scan: lastStats, filled: 0, rows: [] });
}

/** Fill has run on this page, so what a later step or Submit finds still empty is what Fill left. */
let fillRan = false;
const STEP_GAP_MS = 4000;
const STEPS_PER_FILL = 3;
let stepsLeft = 0;
let lastStepAt = -Infinity;

/**
 * The form audit at a step (Next, Continue, Enter, a route change) or at the final Submit, after a Fill on this page: what
 * is still empty, invalid or unattached. A Fill value the page marks invalid reads as rejected_value. Steps are limited to
 * a few per Fill and one per STEP_GAP_MS, so typing and Enter cannot fill the log.
 */
function reportStep(trigger: "step" | "submit", routeChange = false): void {
  if (!fillRan) return;
  // A route change has already replaced the page: the audit is the last scan taken before it, or nothing.
  if (routeChange && !lastAudit) return;
  const at = Date.now();
  if (trigger === "step") {
    if (stepsLeft <= 0 || at - lastStepAt < STEP_GAP_MS) return;
    stepsLeft--;
  }
  lastStepAt = at;
  sendReport(() => {
    const held = (ref: FieldRef): boolean => {
      try { return writeStatus(ref.els[0], readRefValue(ref)) === "held"; } catch { return false; }
    };
    const match = (ref: FieldRef): FillMatch | undefined => fillMatch(ref.els[0]);
    if (routeChange) return rowsReport(trigger, rowsFromAudit(lastRefs, lastAudit!, personalNow(), { held, match }));
    const s = scanDoc();
    return rowsReport(trigger, rowsFromAudit(s.refs, auditForm(s.refs, s.roots), personalNow(), { held, match }), statsOf(s));
  });
}

/**
 * Whether the form as it is at this flush could be submitted: the audit finds no invalid field and no empty required one.
 * Learn-on-submit is told "submitted" only then; a check that cannot run is not a yes.
 */
function learnableNow(): boolean {
  try {
    const s = scanDoc();
    return learnableSubmit(auditForm(s.refs, s.roots));
  } catch { return false; }
}

/**
 * A save the capture accepted: one "learned" row for each answer it newly saved or changed, in a report of its own (trigger
 * "capture"), so `vani autofill issues` can tell an earlier no_match, not_run or manual row on this host has since been
 * answered. Labels and ids only, never the answer; the builder keeps MAX_ROWS rows and counts the rest in rowsDropped.
 */
function reportLearned(fields: readonly { info: FieldInfo; widget?: string }[]): void {
  if (fields.length === 0) return;
  sendReport(() => {
    const personal = personalNow();
    return buildFillReport({
      trigger: "capture", exit: "done", portal: portalId(), scan: lastStats, filled: 0,
      rows: fields.map(f => rowOf(f, "learned", {}, personal)),
    });
  });
}

const CORRECTION_DEBOUNCE_MS = 2000;
const MAX_CORRECTIONS = 80;
let corrections: Array<{ ref: FieldRef; meta?: FillMatch }> = [];
const correctedEls = new WeakSet<Element>();
let correctionTimer: ReturnType<typeof setTimeout> | undefined;

function flushCorrections(): void {
  clearTimeout(correctionTimer);
  correctionTimer = undefined;
  const items = corrections;
  corrections = [];
  if (items.length === 0) return;
  sendReport(() => rowsReport("correction", items.map(({ ref, meta }) => rowOf(ref, "corrected", meta ?? {}, personalNow()))));
}

/** The owner changed a value Fill wrote: batched per page for 2 s (each wait restarts it; 80 send at once), once per element. */
function noteCorrection(ref: FieldRef): void {
  const el = ref.els[0];
  if (!el || correctedEls.has(el) || corrections.length >= MAX_CORRECTIONS) return;
  correctedEls.add(el);
  const meta = fillMatch(el);
  corrections.push({ ref, ...(meta ? { meta } : {}) });
  if (corrections.length >= MAX_CORRECTIONS) { flushCorrections(); return; }
  clearTimeout(correctionTimer);
  correctionTimer = setTimeout(flushCorrections, CORRECTION_DEBOUNCE_MS);
}

/** Jarvis keys asked for ahead of the meaning phase: at most one per distinct contact field of the first scan, and this many. */
const MAX_CONTACT_PREFETCH = 9;
/** Time one Fill may spend in all its contacts.choose asks together. */
const CHOOSE_BUDGET_MS = 15_000;

/** The popup's stored "Type into search-as-you-type fields"; off when unset or unreadable. */
async function readTypeahead(): Promise<boolean> {
  try {
    const store = chrome.storage?.local;
    if (!store) return false;
    return parseTypeahead((await store.get(TYPEAHEAD_KEY))[TYPEAHEAD_KEY]);
  } catch { return false; }
}

/** The popup's stored "Type my city into location search boxes"; on when unset, off when unreadable. */
async function readTypeCity(): Promise<boolean> {
  try {
    const store = chrome.storage?.local;
    if (!store) return false;
    return parseTypeCity((await store.get(TYPE_CITY_KEY))[TYPE_CITY_KEY]);
  } catch { return false; }
}

async function performFill(overwrite = false, typeahead = false): Promise<FillReply> {
  stopPostFillGuard();
  const tel = createFillTelemetry(() => performance.now());
  // The one deadline of this Fill (fill.ts FILL_SOFT_MS): the entries phase, the prompts, the rounds and the sweep all draw from it.
  const deadline = newFillDeadline();
  let scanned: ReturnType<typeof scanForm> | undefined;
  let meaning = emptyReport();
  let b: Bank | null = null;
  // Said before the first await: a Fill takes seconds to show anything else, and every exit below ends in a toast of its own.
  beginFillToast();
  fillPhase.set("reading saved answers");
  try {
    // The panel's Fill and the shortcut carry no choice of their own: the popup's stored one applies to them too.
    typeahead ||= await readTypeahead();
    const typeCity = await readTypeCity();
    const endBank = tel.span("bank");
    const timed = await bankTimed();
    b = timed?.bank ?? null;
    endBank();
    tel.onBankNative(timed?.native);
    if (!b) {
      sendReport(() => tel.toReport({ trigger: "fill", exit: "no_bank", portal: portalId(), scan: lastStats, personal: [] }));
      toast("Fill stopped: Vani could not read your saved answers.");
      return { outcomes: [], exit: "no_bank", fields: 0 };
    }
    if (disabledHere(b)) {
      toast("Vani is turned off on this site.");
      return { outcomes: [], exit: "disabled", fields: 0 };
    }
    const preGate = detectChallengeGate(document);
    if (preGate) {
      challengeHandoff.sync(preGate, [document]);
      toast(`Paused: ${preGate.label} detected. Complete verification, then click Resume.`);
      return { outcomes: [], exit: "paused", fields: 0 };
    }
    const bk = b;
    clearMarks(document, { forget: false }); // an earlier fill the user has not touched is still Vani's on save
    beginFill(); // the fill before this one can no longer be undone
    // Workday's repeatable sections open empty: press Add for the entries the saved answers fill, BEFORE the scan below, so a new
    // entry's fields are ordinary round-1 fields. It draws on the prompts' budget (fill.ts PROMPT_FILL_CAP_MS) and the Fill's deadline so the whole Fill answers in time.
    const promptBudget = newPromptBudget(deadline.soft);
    let entryResult: Awaited<ReturnType<typeof runEntries>> = { added: 0, notes: [] };
    fillPhase.set("adding entries");
    try {
      entryResult = await runEntries({
        ...entryOps(deadline.soft), budget: promptBudget, page: location.href, bankKey: bankKeyOf(bk),
        usable: info => matchField(info, bk, location.hostname, Date.now(), applicationKey(location.href)) !== null,
      }, "fill");
    } catch { entryResult.notes.push("could not add entries"); }
    // Taken now: filling fires input events, whose scans replace lastScan while this runs.
    const prior = lastScan?.bank === bk ? lastScan : undefined;
    const endScan = tel.span("scan");
    const first = scanDoc();
    endScan();
    scanned = first;
    lastStats = statsOf(first);
    const firstGate = detectChallengeGate(document, first.roots);
    if (firstGate) {
      challengeHandoff.sync(firstGate, first.roots);
      toast(`Paused: ${firstGate.label} detected. Complete verification, then click Resume.`);
      return { outcomes: [], exit: "paused", fields: 0 };
    }
    const page = applicationKey(location.href);
    const settled = matchAll(first.refs, bk, location.hostname, prior ? carryMatches(first.refs, prior) : undefined, page);
    // The meaning phase below can take seconds: say what it is about to read, and keep the phase for a second press.
    const answered = [...settled.values()].filter(m => m !== null).length;
    const toRead = settled.size - answered;
    fillPhase.set("writing");
    toast(`Filling… ${answered} of ${first.refs.length} fields have a saved answer` + (toRead > 0 ? `, checking up to ${toRead} questions by meaning` : ""));
    const similar = (req: SimilarRequest): Promise<unknown> => { tel.countSimilar(); return askSimilar(req); };
    // Jarvis contact values: each key is asked once per fill, the answers are kept for every round, and once one get or choose
    // did not run the rest are not asked (they would not run either), except that a choose whose model could not run
    // (failure_scope "model") stops only later chooses: gets still go to Jarvis. The keys the first scan will need are probed and fetched
    // now, together with the meaning phase below, instead of one after another inside round 1.
    const fillContacts = createFillContacts(
      key => askWithin(deadline.hard, budgetMs => send({ type: "contacts", op: "get", key, ...budgetField(budgetMs) })),
      (label, kind) => askWithin(deadline.hard, budgetMs => send({ type: "contacts", op: "choose", label, kind, ...budgetField(budgetMs) })),
      { onValue: text => tel.contactText(text) },
    );
    const keys = [...new Set(first.refs.map(r => jarvisKeyOf(r.info)).filter(k => k !== ""))].slice(0, MAX_CONTACT_PREFETCH);
    const prefetch = fillContacts.prefetch(keys);
    // Started now and not waited for: on-device embeddings (similar.ts) settle fields whose id and exact wording belong to different
    // saved answers, match fields with no saved answer, and pick options for saved choices a field does not list. Labels and
    // wordings only, values only in private requests. What it matches fills yellow; a check that did not run changes nothing and
    // the toast says so. Round 1 writes the fields it cannot change first (fillAll's early/hold) and waits for it only before the
    // rest; the wait is off the rounds' clock, so it does not spend the budget that rounds 2 and 3 live on.
    const endMeaning = tel.span("meaning");
    let meaningOver = false;
    const meaningRun = settleBySimilarity(first.refs, settled, similar, { overwrite, bank: bk, host: location.hostname, pageKey: page }, meaning)
      .then(r => r, () => meaning)
      .finally(() => { meaningOver = true; endMeaning(); });
    const clock = createPausableClock(Date.now);
    // A saved choice a list does not offer is read by meaning too: that waits for the phase, which shares the picker's report and its ask limit.
    const picker = optionPicker(similar, meaning);
    const pickOption = async (value: string, options: readonly string[], field: FieldInfo): Promise<string | null> => {
      await clock.excluding(meaningRun);
      return picker(value, options, field);
    };
    const chooseBudget: ChooseBudget = { chooseLeft: MAX_CONTACT_ASKS, chooseMsLeft: CHOOSE_BUDGET_MS };
    // Round 1 fills the page from the scan above; later rounds fill what the first made appear (rounds.ts). Only round 1 may overwrite.
    let roots: readonly Node[] = first.roots; // the roots the latest scan walked: the settle watches all of them
    // The first scan was taken before the meaning wait: round 1 fills from it only while every element is still on the page, else
    // the rounds scan again, and the matches carry over to the fields provably unchanged (carryMatches below).
    const fresh = initialIfFresh(first.refs);
    const emptyLists = createEmptyListCollector();
    const attempted = new WeakSet<Element>();
    let roundsCut = false;
    const outcomes = await runRounds<FieldRef, FillOutcome>({
      ...(fresh ? { initial: fresh } : {}),
      attempted,
      scan: () => {
        const end = tel.span("scan");
        const s = scanDoc();
        end();
        roots = s.roots;
        const roundGate = detectChallengeGate(document, s.roots);
        if (roundGate) {
          challengeHandoff.sync(roundGate, s.roots);
          return [];
        }
        return s.refs;
      },
      fill: (refs, round) => {
        tel.setRound(round);
        // The pre-fill pass matched every field of the page, so it is the one carried, with the model's answers in it (re-carried below once the phase is over).
        const carried = round === 1 ? carryMatches(refs, { refs: first.refs, matches: settled }) : undefined;
        // Fixed before the phase can change any match: the fields it cannot change are written first.
        const early = carried ? new Set(refs.filter(r => !awaitsMeaning(r, carried, overwrite))) : undefined;
        const late = early ? refs.length - early.size : 0;
        return fillAll(refs, bk, location.hostname, {
          overwrite: overwrite && round === 1,
          typeahead,
          typeCity,
          emptyLists,
          // Every native wait of the Fill ends by its hard deadline (nativewait.ts); the first fetch of a Fill that cannot be answered is a coded reason, as for an unreachable app.
          resume: () => resumeForThisJob(deadline.hard),
          cover: () => coverForThisJob(deadline.hard),
          pageKey: page,
          pickOption,
          contacts: {
            get: fillContacts.get,
            choose: fillContacts.choose,
          },
          chooseBudget,
          promptBudget,
          // A prompt's drive is off the rounds' clock, as the meaning wait is: it is bounded by its own budget, and rounds 2 and 3 live on this one.
          excluding: clock.excluding,
          until: deadline.soft,
          calls: tel.calls,
          onField: tel.onField,
          onWritten: tel.onWritten,
          // The scan made new field objects: the earlier scan's matches carry over only to fields provably unchanged (same bank, same elements).
          ...(carried && early ? {
            matches: carried,
            early: (r: FieldRef) => early.has(r),
            hold: async ({ filled }: { filled: number }) => {
              if (!meaningOver) {
                fillPhase.set(`reading ${late} questions by meaning`);
                toast(`Filled ${filled}, reading ${late} questions by meaning…`);
              }
              await clock.excluding(meaningRun);
              for (const [r, m] of carryMatches(refs, { refs: first.refs, matches: settled })) carried.set(r, m);
              fillPhase.set("writing");
            },
          } : {}),
        });
      },
      settle: ms => waitForQuiet(observeDom(roots), QUIET_MS, ms),
      now: clock.now,
      pastDeadline: () => { const past = Date.now() >= deadline.soft; if (past) roundsCut = true; return past; },
      onRound: s => {
        tel.onRound(s);
        if (s.round === 1 && s.stop === undefined) {
          toast(s.filled > 0 ? `Filled ${s.filled}, checking for new fields...` : "Checking for new fields...");
        }
      },
    });
    await emptyLists.flush();
    const cut = roundsCut || promptBudget.cut === true; // the deadline ended some of the work above (the entries phase and the sweep say so themselves)
    const swept: Swept = await sweepEmptyEntries(entryOps(deadline.hard)).catch(() => ({ removed: 0, stuck: 0, left: 0 })); // an entry Fill made and could not fill is not left empty
    meaning = await meaningRun; // already over when a late field waited for it; a fill with none to wait for ends it here
    await prefetch;
    // The contacts asked for are the ones sent, not the lookups fillAll counted (most of them were answered from the kept ones).
    const contactStats = fillContacts.stats();
    tel.calls.get = contactStats.sends;
    tel.calls.getMs = contactStats.sendMs;
    bankMemo.invalidate(); // the fill counts below change the bank's revision
    lastFillReasons = reasonsByLabel(outcomes); // Review tells the provider why Fill left a field
    const keysFilled = outcomes.filter(o => o.filled && o.key).map(o => o.key!);
    if (keysFilled.length) void send({ type: "filled", keys: keysFilled }).catch(() => undefined);
    const totals = totalsOf(outcomes);
    const coverNote = outcomes.find(o => o.reason === "no_cover" || o.reason === "cover_unavailable" || (o.reason === "refused" && (o.detail ?? "").includes("cover letter")));
    const resumeNote = outcomes.find(o => o !== coverNote && (o.reason === "no_resume" || o.reason === "resume_unavailable" || o.reason === "refused"));
    // With no resume chosen for this job, the offer (bottom left) says so; otherwise the reason goes in the toast.
    const offered = resumeOffer.offerAfterFill(outcomes);
    // A frame with no field in it has nothing to say: the tab-wide fill's result is the panel that asked for it, and a "Filled 0" here would be taken for it.
    const reply = replyOf(outcomes, first.refs.length);
    if (reply.exit === "no_fields") endFillToast();
    else toast(totalsText(totals) +
      // What the meaning check matched, ran out of time on, or could not run for (similar.ts); each yellow outline's note says why.
      similarLine(meaning) + entriesLine(entryResult, swept) + (cut ? ". Fill ran out of time: press Fill again" : "") +
      (resumeNote?.detail && !offered ? `. Resume not attached: ${resumeNote.detail}` : "") +
      (coverNote?.detail ? `. Cover letter not attached: ${coverNote.detail}` : "") + ". Check, then submit yourself.");
    syncContactOrigin();
    lastContactTexts = mergeContactTexts(lastContactTexts, tel.contactTexts());
    fillRan = true;
    stepsLeft = STEPS_PER_FILL;
    const shadowRoots = first.roots.filter(r => r !== document).length;
    // A frame with no field sends no report: the background tells the top frame when no frame had one, and that frame reports it once (noFields).
    if (reply.exit === "done") sendReport(() => tel.toReport({
      trigger: "fill", exit: "done", portal: portalId(), scan: statsOf(first),
      meaning: { state: meaning.state, omitted: meaning.omitted }, personal: personalValues({ bank: bk, contacts: lastContactTexts }),
      frameTopology: { frames: 1, crossOrigin: 0, shadowRoots },
    }));
    syncUndo();
    if (reply.exit === "done") {
      const guarded = recentGuardedWrites();
      const guardRoots = roots.length ? roots : [document];
      activeGuard = createPostFillGuard({
        entries: guarded,
        roots: guardRoots,
        attempted,
        win: window,
        reapply: async entry => {
          if (!entry.match) return false;
          const o = await fillRef(entry.ref, entry.match, {
            overwrite: true,
            typeahead,
            typeCity,
            host: location.hostname,
            pageKey: page,
            pickOption,
          });
          syncUndo();
          return o.filled;
        },
        onLost: entry => { unmarkField(entry.ref); },
        scan: () => {
          const s = scanForm(document);
          roots = s.roots;
          return s;
        },
        fillFollowUp: async freshRefs => {
          const beforeCount = undoCount();
          const followDeadline = newFillDeadline();
          const followOutcomes = await fillAll(freshRefs, bk, location.hostname, {
            overwrite: false,
            typeahead,
            typeCity,
            resume: () => resumeForThisJob(followDeadline.hard),
            cover: () => coverForThisJob(followDeadline.hard),
            pageKey: page,
            pickOption,
            until: followDeadline.soft,
          });
          const addedKeys = followOutcomes.filter(o => o.filled && o.key).map(o => o.key!);
          if (addedKeys.length) void send({ type: "filled", keys: addedKeys }).catch(() => undefined);
          syncUndo();
          const allRecent = recentGuardedWrites();
          const added = allRecent.slice(Math.min(beforeCount, allRecent.length));
          return { outcomes: followOutcomes, added };
        },
      });
    }
    return reply;
  } catch (e) {
    await sweepEmptyEntries(entryOps(deadline.hard)).catch(() => undefined);
    toast("Fill failed.");
    const stats = scanned ? statsOf(scanned) : lastStats;
    syncContactOrigin();
    const contacts = mergeContactTexts(lastContactTexts, tel.contactTexts());
    lastContactTexts = contacts;
    const shadowRoots = scanned ? scanned.roots.filter(r => r !== document).length : 0;
    sendReport(() => tel.toReport({
      trigger: "fill", exit: "threw", portal: portalId(), scan: stats, meaning: { state: meaning.state, omitted: meaning.omitted },
      personal: personalValues({ bank: b, contacts }), values: bankAnswerValues(b),
      frameTopology: { frames: 1, crossOrigin: 0, shadowRoots },
      error: errorOf(e, [...bankAnswerValues(b), ...personalValues({ bank: b, contacts })]),
    }));
    throw e;
  } finally {
    fillPhase.set("");
  }
}

/** The panel's Undo fill button is there while the last fill has something to put back. */
function syncUndo(): void {
  panelH?.setUndo(undoCount() + entriesCount(location.origin + location.pathname) > 0);
}

/** The page and the pointer sequence the entries phase works through (entries.ts). */
function entryOps(until?: number): EntryOps {
  return { root: document, host: location.hostname, where: location.origin + location.pathname, scan: root => (root === document ? scanDoc() : scanForm(root)).refs, read: readRefValue, click: realClick, ...(until !== undefined ? { until } : {}) };
}

/** The saved answers as far as the entries phase can tell they changed: how many, and the newest save. */
function bankKeyOf(b: Bank): string {
  let newest = "";
  let n = 0;
  for (const a of Object.values(b.answers)) { n++; if (a.updatedAt > newest) newest = a.updatedAt; }
  return n + "|" + newest;
}

/** Put back what the last fill wrote, keeping anything the person has changed since, and say what happened. */
async function undoLastFill(): Promise<void> {
  stopPostFillGuard();
  // A field Review's Apply wrote was committed for saving (tracker.commit): put back, it is no longer the owner's answer.
  const restored: Array<{ ref: FieldRef; meta?: FillMatch }> = [];
  const wrote = filledElements(); // before the undo spends the list: what Fill wrote, as against what the person typed
  const edited = new Set<Element>();
  const r = await undoFill((ref, meta) => {
    restored.push({ ref, ...(meta ? { meta } : {}) });
    if (!reviewCommitted.has(ref)) return;
    reviewCommitted.delete(ref);
    tracker.retract({ ...ref.info });
  }, ref => { for (const e of ref.els) edited.add(e); });
  // The entries Fill made go after their fields are put back (entries.ts undoEntries): only those still on the page, and not one the person has put something into.
  const gone = await undoEntries(entryOps(), wrote, edited).catch(() => ({ deleted: 0, kept: 0, stuck: 0 }));
  syncUndo();
  if (restored.length > 0) sendReport(() => rowsReport("undo", restored.slice(0, MAX_CORRECTIONS).map(({ ref, meta }) => rowOf(ref, "undone", meta ?? {}, personalNow()))));
  const parts = [`Undid ${r.restored} filled field${r.restored === 1 ? "" : "s"}`];
  if (r.edited) parts.push(`${r.edited} you have changed since were kept`);
  if (r.manual) parts.push(`${r.manual} could not be put back (clear ${r.manual === 1 ? "it" : "them"} by hand)`);
  if (r.gone) parts.push(`${r.gone} no longer on the page`);
  if (gone.deleted) parts.push(`removed ${gone.deleted} entr${gone.deleted === 1 ? "y" : "ies"} Fill added`);
  if (gone.kept) parts.push(`${gone.kept} Fill added but you have filled in were kept`);
  if (gone.stuck) parts.push(`${gone.stuck} Fill added could not be removed (delete ${gone.stuck === 1 ? "it" : "them"} by hand)`);
  toast(parts.join(", ") + ".");
}

// --- floating panel -----------------------------------------------------------
// The panel, its cards, the Applied and resume offers, the field tooltip and the resume preview all live in ONE closed
// shadow root (pageui.ts mountUi): the panel and the cards that belong to it in the dock, the offers in the notices, the
// tooltip and the preview in the overlay. Page and model text goes in as text only, nothing is styled inline, and every
// control is a real button.

let ui: Ui | null = null;
let panelH: PanelHandle | null = null;
/** The dock position and the minimised state outlive the panel: closing and reopening it, or a rebuilt host, keeps both. */
let savedPos: Pos | null = null;
let savedMin = false;
/** The owner closed the panel: scans do not bring it back until the page's route changes or Vani is asked for (popup, shortcut, Fill). */
let panelDismissed = false;
/** The cards under the panel, and the slots the scans fill. */
let extraEl: HTMLElement | null = null;
let relEl: HTMLDetailsElement | null = null;
let relOverflow: OverflowTabindexController | null = null;
let relOverflowTarget: HTMLElement | null = null;

function disconnectRelOverflow(): void {
  relOverflow?.disconnect();
  relOverflow = null;
  relOverflowTarget = null;
}
let missedBox: HTMLElement | null = null;
let scrapeBox: HTMLElement | null = null;
let listWrap: HTMLDetailsElement | null = null;
let listEl: HTMLElement | null = null;
let listBadge: HTMLElement | null = null;
/** What the status line says, for the scan that must not replace a message the owner has not read yet. */
let statusMain = "";
let portalBadge: { text: string; tone: BadgeTone } | null = null;
/** Last focused host-page control before focus moved into Vani's shadow root, restored when dismissPanel() runs. */
let lastHostFocus: HTMLElement | null = null;
function isValidHostFocusTarget(el: Element | null | undefined): el is HTMLElement {
  // nodeType, not instanceof: a control in a same-origin frame is another realm's HTMLElement.
  if (!el || el.nodeType !== 1 || typeof (el as HTMLElement).focus !== "function") return false;
  const owner = el.ownerDocument;
  if (el === owner?.body || el === owner?.documentElement) return false;
  if (ui?.host && (el === ui.host || ui.host.contains(el))) return false;
  return true;
}

function trackHostFocus(ev: Event): void {
  const target = ev.target as Element | null;
  if (isValidHostFocusTarget(target)) lastHostFocus = target;
}

function restoreHostFocus(): boolean {
  const target = lastHostFocus;
  if (!target || !target.isConnected) return false;
  if ((target as HTMLButtonElement).disabled) return false;
  if (typeof target.closest === "function" && target.closest("[hidden]")) return false;
  if (typeof target.focus === "function") return focusLanded(target, { preventScroll: true });
  return false;
}

/** The one host. A host the page removed is mounted again. */
function getUi(): Ui {
  const u = mountUi(document, { getPos: () => savedPos, setPos: p => { savedPos = p; } });
  ui = u;
  return u;
}

/**
 * True while a focused field's status is announced: the live region has to outlive its tooltip then. Other announcements
 * (a notice's text) are left in the live region after their card goes and must not keep an empty host alive.
 */
let fieldAnnounced = false;

/** Tear down the shadow host, timers, and observers once dock, notices and overlay are empty and no field status is announced. */
function destroyIdleUi(): void {
  if (!ui) return;
  if (ui.dock.children.length > 0 || ui.notices.children.length > 0 || ui.overlay.children.length > 0 || fieldAnnounced) return;
  disconnectRelOverflow();
  removeFieldDescription();
  ui.destroy();
  ui = null;
}

function details(): HTMLDetailsElement {
  const d = document.createElement("details");
  d.className = "card";
  return d;
}

function titleRow(text: string, count?: number, tone: BadgeTone = "rev"): HTMLElement {
  const sum = document.createElement("summary");
  const t = document.createElement("span");
  t.className = "card-title";
  t.textContent = text;
  sum.append(t);
  if (count !== undefined) sum.append(badge(document, String(count), tone));
  return sum;
}

function setStatus(main: string, sub = ""): void {
  statusMain = main;
  panelH?.setStatus(main, sub);
}

function syncExtras(): void {
  if (extraEl) setHidden(extraEl, savedMin);
  syncList();
}

/** The question list is there while it has rows, and counts them. */
function syncList(): void {
  if (!listWrap || !listEl) return;
  if (listBadge) listBadge.textContent = String(listEl.querySelectorAll("li:not(.more)").length);
  setHidden(listWrap, listEl.childElementCount === 0);
}

function expandPanel(): void {
  savedMin = false;
  panelH?.setMinimized(false);
  syncExtras();
}

function ensurePanel(reopen = false): void {
  if (reopen) panelDismissed = false;
  if (panelDismissed) return;
  if (!lastHostFocus && isValidHostFocusTarget(document.activeElement)) lastHostFocus = document.activeElement;
  const u = getUi();
  if (panelH?.el.isConnected) return; // one panel in this frame; a same-origin child never gets here (coveredByParent)
  const h = buildPanel(document, {
    name: "Vani",
    shortcut: fillShortcutLabel(),
    onFill: () => { void fill(); },
    onSave: () => { void capture("saved"); },
    onClear: () => { clearMarks(document); toast("Highlights cleared."); },
    onSuggest: () => { void suggestAll(); },
    onReview: () => { void reviewAll(); },
    onAdvance: () => { void advanceStep(); },
    onUndo: () => { void undoLastFill(); },
    onFillContinue: () => { void startMultiStepFlow(); },
    onStopFlow: () => { void stopMultiStepFlow(); },
    onMinimize: m => { savedMin = m; syncExtras(); },
    onClose: () => dismissPanel(),
    // The store build has no crawler.js: no board card (Scrape, Stop) at all.
    ...((typeof VANI_STORE_BUILD === "boolean" && VANI_STORE_BUILD) ? {} : {
      board: {
        onScrape: () => {
          void ensureCrawler().then(c => {
            if (!c) { toast(CRAWLER_LOAD_FAILED); return; }
            c.openScrapedDrawer(crawlerHost());
          });
        },
        onStop: () => { getCrawlerBridge()?.stopCrawl(); toast("Stopping..."); },
      },
    }),
  });
  panelH = h;
  h.review.title = reviewTitle("");
  void readProvider().then(p => { if (panelH === h) h.review.title = reviewTitle(p); });
  if (h.board) { setHidden(h.board.el, true); h.board.setRunning(getCrawlerBridge()?.isCrawlRunning() === true); }
  h.setMinimized(savedMin);
  h.setPortal(portalBadge);
  if (statusMain) h.setStatus(statusMain);

  relEl = details();
  relEl.addEventListener("toggle", () => { relOverflow?.sync(); });
  setHidden(relEl, true);
  missedBox = document.createElement("div");
  scrapeBox = document.createElement("div");
  listWrap = details();
  const sum = titleRow("Questions", 0);
  listBadge = sum.lastElementChild as HTMLElement;
  const wrap = listWrap;
  // The summary's own click is the owner's choice to show or hide the list; their choice sticks (listForced).
  sum.addEventListener("click", () => { listForced = !wrap.open; });
  listEl = document.createElement("ul");
  listEl.className = "u";
  listWrap.append(sum, listEl);
  setHidden(listWrap, true);
  extraEl = document.createElement("div");
  extraEl.className = "extra";
  extraEl.append(relEl, missedBox, scrapeBox, listWrap);
  u.dock.append(h.el, extraEl);
  u.drag(h.dragHandle, h.move);
  syncExtras();
  syncUndo();
  syncMultiStepUi();
}

// --- multi-step flow coordination -----------------------------------------------------
let multiStepActive = false;
let multiStepFlowId: string | null = null;
let multiStepAvailable = false;
let stepWatcherStop: (() => void) | null = null;
let stepWatcherCheck: (() => void) | null = null;

function syncMultiStepUi(): void {
  panelH?.setMultiStep({ available: multiStepAvailable, running: multiStepActive });
}

function stopStepWatcher(): void {
  stepWatcherStop?.();
  stepWatcherStop = null;
  stepWatcherCheck = null;
}

function evaluateCurrentStep() {
  const scanned = scanForm(document);
  const audit = auditForm(scanned.refs);
  const portal = detectPortal(document);
  return evaluatePageStep(document, scanned.refs, audit, location.href, portal.stepInfo);
}

function startStepTransitionWatcher(flowId: string, baselineSignature: string, timeoutMs: number): void {
  stopStepWatcher();
  let done = false;
  let observer: MutationObserver | undefined;
  let pollTimer: ReturnType<typeof setInterval> | undefined;
  let debounceTimer: ReturnType<typeof setTimeout> | undefined;
  let timeoutTimer: ReturnType<typeof setTimeout> | undefined;

  const cleanup = (): void => {
    if (done) return;
    done = true;
    observer?.disconnect();
    if (pollTimer !== undefined) clearInterval(pollTimer);
    if (debounceTimer !== undefined) clearTimeout(debounceTimer);
    if (timeoutTimer !== undefined) clearTimeout(timeoutTimer);
    stepWatcherStop = null;
    stepWatcherCheck = null;
  };

  const checkNow = (): void => {
    if (done) return;
    const ev = evaluateCurrentStep();
    if (ev.stepSignature && ev.stepSignature !== baselineSignature) {
      cleanup();
      void send({ type: "flowStepChanged", flowId, stepSignature: ev.stepSignature }).catch(() => undefined);
    }
  };

  const scheduleCheck = (): void => {
    if (done || debounceTimer !== undefined) return;
    debounceTimer = setTimeout(() => {
      debounceTimer = undefined;
      checkNow();
    }, 120);
  };

  const root = document.documentElement ?? document.body;
  if (typeof MutationObserver === "function" && root) {
    try {
      observer = new MutationObserver(scheduleCheck);
      observer.observe(root, { childList: true, subtree: true, attributes: true, attributeFilter: ["aria-current", "class", "hidden", "aria-hidden", "disabled"] });
    } catch { observer = undefined; }
  }
  pollTimer = setInterval(checkNow, 250);
  timeoutTimer = setTimeout(cleanup, Math.max(250, Math.min(timeoutMs, 30_000)));
  stepWatcherStop = cleanup;
  stepWatcherCheck = checkNow;
}

async function startMultiStepFlow(): Promise<void> {
  if (multiStepActive) return;
  const portal = lastPortal ?? detectPortal(document);
  multiStepActive = true;
  syncMultiStepUi();
  toast("Starting Fill & Continue...");
  const r = await send<{ ok?: boolean; flow?: MultiStepFlowRecord; error?: string }>({
    type: "flowStart",
    portalId: portal.id,
  }).catch((e: unknown) => ({ ok: false, error: e instanceof Error ? e.message : String(e) }));
  if (!r || r.ok !== true) {
    multiStepActive = false;
    multiStepFlowId = null;
    syncMultiStepUi();
    toast(r?.error ? `Could not start flow: ${r.error}` : "Could not start multi-step flow.");
    return;
  }
  multiStepFlowId = "flow" in r ? (r.flow?.flowId ?? null) : null;
}

async function stopMultiStepFlow(): Promise<void> {
  const id = multiStepFlowId;
  stopStepWatcher();
  multiStepActive = false;
  multiStepFlowId = null;
  syncMultiStepUi();
  toast("Multi-step flow stopped.");
  await send({ type: "flowStop", ...(id ? { flowId: id } : {}) }).catch(() => undefined);
}

function advanceCurrentStep(msg: Extract<ToContent, { type: "flowAdvance" }>): { clicked: boolean; label?: string; reason?: string; detail?: string } {
  stopStepWatcher();
  const scan = scanAdvanceControls(document);
  if (scan.hasFinalSubmit) {
    return { clicked: false, reason: "final_submit", detail: flowHaltMessage("final_submit") };
  }
  if (scan.advanceControls.length === 0) {
    return { clicked: false, reason: "no_advance_button", detail: flowHaltMessage("no_advance_button") };
  }
  if (scan.advanceControls.length > 1) {
    return { clicked: false, reason: "ambiguous_advance_buttons", detail: flowHaltMessage("ambiguous_advance_buttons") };
  }
  const target = scan.advanceControls[0]!;
  if (classifyNavButton(target.label) === "final_submit") {
    return { clicked: false, reason: "final_submit", detail: flowHaltMessage("final_submit") };
  }
  const baseline = msg.lastSignature || evaluateCurrentStep().stepSignature;
  startStepTransitionWatcher(msg.flowId, baseline, msg.timeoutMs ?? DEFAULT_STEP_WAIT_MS);
  realClick(target.el);
  return { clicked: true, label: target.label };
}

function applyFlowSync(msg: Extract<ToContent, { type: "flowSync" }>): void {
  if (msg.active) {
    multiStepActive = true;
    multiStepFlowId = msg.flowId ?? multiStepFlowId;
    ensurePanel();
    syncMultiStepUi();
    const stepNum = (msg.stepCount ?? 0) + 1;
    const text = msg.state === "waiting_transition"
      ? `Step ${stepNum}: advancing...`
      : `Step ${stepNum}: filling...`;
    toast(text);
    return;
  }
  stopStepWatcher();
  multiStepActive = false;
  multiStepFlowId = null;
  syncMultiStepUi();
  if (msg.reason) {
    const text = msg.detail || flowHaltMessage(msg.reason);
    toast(text);
    if (msg.reason === "missed_fields" || msg.reason === "file_missing" || msg.reason === "validation_error") {
      void scheduleScan();
    }
  }
}

/** The cards that hold an offer, a note or a result, stacked above the dock; each key keeps one card. */
const notices = createNoticeStack(() => getUi().notices);
const rawNoticePut = notices.put;
notices.put = (key, card) => {
  rawNoticePut(key, card);
  if (!card) destroyIdleUi();
  else if (key !== "resume") {
    const text = card.querySelector("p")?.textContent?.trim();
    if (text) getUi().announce(text);
  }
};

function putNotice(key: string, card: HTMLElement | null): void {
  notices.put(key, card);
}

function noticeCard(text: string, buttons: readonly NoticeButton[] = []): HTMLElement {
  return pageNoticeCard(document, text, buttons);
}

const challengeHandoff = createChallengeHandoff({
  detect: roots => detectChallengeGate(document, roots),
  observe: (roots, onChange) => observeDom(roots)(onChange),
  showNotice: (gate, onResume) => putNotice("challenge", challengeNoticeCard(document, challengeHandoffText(gate), onResume)),
  hideNotice: () => putNotice("challenge", null),
  onCleared: () => {
    toast("Verification cleared. Resuming.");
    void scheduleScan();
  },
  onStillActive: gate => {
    toast(`${gate.label} is still active. Complete it manually, then click Resume.`);
  },
});

/** Move focus to the first visible, enabled control in the panel when a focused row or card disappears. */
function restorePanelFocus(...preferred: Array<HTMLElement | null | undefined>): void {
  const collapsed = !!panelH?.el?.hasAttribute("data-min")
    || !!panelH?.el?.closest?.(".stack")?.hasAttribute("data-yield");
  const candidates = [...preferred, panelH?.fill, panelH?.minimize, panelH?.close];
  for (const el of candidates) {
    if (!el || !el.isConnected || (el as HTMLButtonElement).disabled) continue;
    if (typeof el.closest === "function" && el.closest("[hidden]")) continue;
    if (collapsed && (extraEl?.contains(el) || (typeof el.closest === "function" && !!el.closest(".body")))) continue;
    if (typeof el.focus === "function") {
      el.focus({ preventScroll: true });
      const active = activeIn(el);
      if (active === el || active === null) return;
    }
  }
}

function ensureChild<E extends HTMLElement>(
  parent: HTMLElement,
  selector: string,
  create: () => E,
): E {
  const existing = parent.querySelector<E>(selector);
  if (existing) return existing;
  const created = create();
  parent.append(created);
  return created;
}

function patchCardSummary(card: HTMLDetailsElement, title: string, pillText: string, tone: BadgeTone): HTMLElement {
  const sum = ensureChild(card, ":scope > summary", () => {
    const s = titleRow(title);
    s.append(badge(document, pillText, tone));
    return s;
  });
  const t = sum.firstElementChild as HTMLElement | null;
  if (t) patchText(t, title);
  const b = sum.lastElementChild as HTMLElement | null;
  if (b && b !== t) {
    patchAttr(b, "class", badgeClass(tone));
    patchText(b, pillText);
  }
  return sum;
}

/** The missed required fields: a collapsible list whose rows jump to the field, and a line saying how many more there are. */
function renderMissed(audit: FormAuditReport): void {
  if (!missedBox) return;
  const card = ensureChild(missedBox, ":scope > details.card", () => details());
  const sum = patchCardSummary(card, "Missed required fields", String(audit.missedCount), "rev");
  const ul = ensureChild(card, ":scope > ul", () => document.createElement("ul"));

  type MissedRow = { key: string; text: string; more?: boolean; onSelect?: () => void };
  const rows: MissedRow[] = audit.missed.slice(0, 10).map(m => ({
    key: stableElementKey(lastRefs[m.refIndex]?.els[0], m.label || m.description),
    // Page text, unbounded: clipped to MAX_TEXT as pageui's builders (the section this replaced) clip it.
    text: clip(m.description),
    onSelect: () => {
      const ref = m.refIndex >= 0 ? lastRefs[m.refIndex] : undefined;
      if (ref) { jumpToField(ref); toast("Jumped to \"" + preview(m.label) + "\""); }
      else toast(m.description);
    },
  }));
  if (audit.missedCount > 10) rows.push({ key: "__more__", text: `+${audit.missedCount - 10} more`, more: true });

  const res = reconcileKeyedChildren(ul, rows, {
    keyOf: r => r.key,
    create: r => {
      const li = document.createElement("li");
      if (r.more) {
        li.className = "more";
        li.textContent = r.text;
      } else {
        const b = document.createElement("button");
        b.type = "button";
        b.className = "link-btn";
        b.textContent = r.text;
        if (r.onSelect) setButtonHandler(b, r.onSelect);
        li.append(b);
      }
      return li;
    },
    update: (li, r) => {
      if (r.more) {
        patchAttr(li, "class", "more");
        patchText(li, r.text);
        return;
      }
      patchAttr(li, "class", null);
      let b = li.firstElementChild as HTMLButtonElement | null;
      if (!b || b.localName !== "button") {
        b = document.createElement("button");
        b.type = "button";
        b.className = "link-btn";
        li.replaceChildren(b);
      }
      patchText(b, r.text);
      if (r.onSelect) setButtonHandler(b, r.onSelect);
    },
  });
  if (res.lostFocus) restorePanelFocus(ul.querySelector<HTMLElement>("button:not(:disabled)"), sum);
}

function clearMissed(): void {
  if (!missedBox || missedBox.childElementCount === 0) return;
  const hadFocus = hasFocusWithin(missedBox);
  missedBox.replaceChildren();
  if (hadFocus) restorePanelFocus(panelH?.fill, panelH?.minimize);
}

let crawlerBoot: Promise<CrawlerBridge | null> | null = null;
/** When the last crawler.js load failed (null after a success); automatic callers back off from it (crawlerBootDue). */
let crawlerBootFailedAt: number | null = null;

function crawlerHost(): CrawlerUiHost {
  return {
    doc: document,
    getBank: () => lastBank,
    loadedHref,
    send: m => send<unknown>(m),
    toast,
    putNotice,
    noticeCard,
    ensurePanelExpanded: () => { ensurePanel(true); expandPanel(); },
    restoreFocus: () => { restorePanelFocus(panelH?.board?.scrape, panelH?.fill, panelH?.minimize); },
    getScrapeBox: () => scrapeBox,
    setBoardRunning: active => { panelH?.board?.setRunning(active); },
    setBoardText: text => { panelH?.board?.setText(text); },
    makeDetails: details,
    makeTitleRow: titleRow,
    makeBtn: btn,
    makeBadge: (text, tone) => badge(document, text, tone),
  };
}

/** Inject crawler.js on demand into this frame via the background's scripting permission. */
async function ensureCrawler(opts?: { auto?: boolean }): Promise<CrawlerBridge | null> {
  if ((typeof VANI_STORE_BUILD === "boolean" && VANI_STORE_BUILD)) return null; // no crawler.js ships in the store build; never ask the background to inject it
  const existing = getCrawlerBridge();
  if (existing) {
    existing.attachUi(crawlerHost());
    return existing;
  }
  // A rescan (every DOM change on a LinkedIn job page) must not ask again and again once a load failed; a person's click always may.
  if (opts?.auto === true && !crawlerBoot && !crawlerBootDue(crawlerBootFailedAt, Date.now())) return null;
  if (!crawlerBoot) {
    crawlerBoot = send<{ ok?: boolean; error?: string }>({ type: "bootCrawler" })
      .then(() => {
        const bridge = getCrawlerBridge();
        crawlerBootFailedAt = bridge ? null : Date.now();
        if (bridge) bridge.attachUi(crawlerHost());
        return bridge;
      }, () => { crawlerBootFailedAt = Date.now(); return null; })
      .finally(() => { crawlerBoot = null; });
  }
  return crawlerBoot;
}

/** How long a message stays up before a rescan may replace it with the coverage line. */
const HOLD_MS = 60_000;
let heldUntil = 0;

/** Show a message the user must be able to read; rescans (every DOM change) leave it alone for HOLD_MS. */
function toast(text: string): void {
  setStatus(text);
  heldUntil = Date.now() + HOLD_MS;
}

// --- live help ------------------------------------------------------------------
// Each question with no saved answer gets: the saved answers to similar
// questions (one click fills it yellow, for review), and for free text a
// Draft button that asks the Mac app for a draft from the posting. Nothing is
// filled without a click, and nothing here ever submits. Page and bank text
// goes into the panel as text, never as markup.

/** A draft request or preview is open: rescans must not redraw the list under the user. */
let helpBusy = false;
/** Bumped when the panel is dismissed, so an in-flight draft does not write into a removed panel or leave the page busy. */
let draftEpoch = 0;
/** Null until the user shows or hides the question list; then their choice sticks. */
let listForced: boolean | null = null;
/** Suggest is running. Dismissing the panel must not clear this; Suggest's own finish does. */
let suggesting = false;

function dismissPanel(): void {
  const hadFocus = (!!panelH && hasFocusWithin(panelH.el))
    || (!!extraEl && hasFocusWithin(extraEl))
    || (!!ui?.host && document.activeElement === ui.host);
  draftEpoch++;
  if (!suggesting) helpBusy = false;
  reviewOpen = false;
  panelH?.el.remove();
  extraEl?.remove();
  panelH = null;
  extraEl = null;
  disconnectRelOverflow();
  relEl = null;
  missedBox = null;
  scrapeBox = null;
  listWrap = null;
  listEl = null;
  listBadge = null;
  panelDismissed = true; // scans leave it closed until the route changes or Vani is asked for
  destroyIdleUi();
  if (hadFocus && !restoreHostFocus()) {
    const noticeBtn = ui?.notices.querySelector<HTMLElement>("button:not([disabled])");
    noticeBtn?.focus({ preventScroll: true });
  }
}

/** The panel's badge slot: the portal while nothing is open, "Draft open" while a draft or Suggest holds the list (a minimised panel still says so). */
function syncBadge(): void {
  panelH?.setPortal(helpBusy ? { text: "Draft open", tone: "ai" } : portalBadge);
}

const REASON: Record<NonNullable<FillOutcome["reason"]>, string> = {
  no_match: "no saved answer fits",
  has_value: "the field already has text (use Fill with overwrite, or clear it first)",
  no_option: "none of the field's options matches",
  untouchable: "this kind of field is never filled",
  manual: "this widget has to be filled by hand",
  detached: "the field is gone from the page",
  no_resume: "no resume chosen for this job (choose one in the Vani Apply popup)",
  resume_unavailable: "the resume could not be had from the Vani Apply Mac app",
  refused: "this page did not take the file; attach it by hand",
  no_cover: "no cover letter chosen for this job",
  cover_unavailable: "the cover letter could not be had from the Vani Apply Mac app",
  too_long: "the answer is longer than the field allows; shorten it by hand",
  // fill.ts notRun always sets its own detail; this is the words when one ever arrives without.
  not_run: NOT_RUN_NOTE,
};

/** Why a fill or insert did not happen, in words: the outcome's own sentence when it has one (a character limit names its numbers), else the reason's. */
function whyNot(o: Pick<FillOutcome, "reason" | "detail">): string {
  return o.detail ?? REASON[o.reason ?? "manual"];
}

/** The old row-button names, as the classes pageui.ts styles: f primary, d and regen the accent, anything else the plain small button. */
const BTN_CLASS: Record<string, string> = { f: "primary sm", d: "accent sm", regen: "accent sm" };

function btn(cls: string, text: string): HTMLButtonElement {
  const b = document.createElement("button");
  b.type = "button";
  b.className = BTN_CLASS[cls] ?? "sm";
  b.textContent = text;
  return b;
}

function preview(s: string, n = 40): string {
  const t = s.replace(/\s+/g, " ").trim();
  return t.length > n ? t.slice(0, n - 1) + "..." : t;
}


function labelOf(ref: FieldRef): string {
  return ref.info.label.trim() || ref.info.name || "(unlabelled)";
}

/** The URL this document was loaded at; a single-page board's <head> still describes it after in-app navigation. */
const INJECTED_HREF = location.href;
function loadedHref(): string {
  return navigationHref() ?? INJECTED_HREF; // no navigation timing: where this script started
}

/** Rescans happen on every DOM change; the posting is re-read only when something it is read from changed (postingKey). */
let jobCache: { key: string; headerKey: string; job: JobInfo } | null = null;
function jobInfo(reuseIfHeaderUnchanged = false): JobInfo {
  // A job site whose terms forbid automated reading (jobsites.ts): its posting text is not read,
  // so it is neither rated nor sent to Vani. Filling a form there still works.
  if (unreadSite(location.hostname)) return { company: "", title: "", description: "" };
  const headerKey = postingHeaderKey(document, location.href);
  if (reuseIfHeaderUnchanged && jobCache?.headerKey === headerKey) {
    return jobCache.job;
  }
  const key = postingKey(document, location.href);
  if (jobCache?.key !== key) {
    const ctx = { href: location.href, loadedHref: loadedHref(), portal: detectPortal(document, location.href).id };
    jobCache = { key, headerKey, job: readJobInfo(document, ctx) };
  } else {
    jobCache.headerKey = headerKey;
  }
  return jobCache.job;
}

/** Load Jarvis contact basics locally within the bounded budget; fails closed when configured and unreachable. */
async function loadContainmentContacts(): Promise<{ ok: true; contacts: Record<string, string> } | { ok: false; note: string }> {
  const contactsUntil = Date.now() + REVIEW_CONTACTS_BUDGET_MS;
  return loadReviewContacts(key =>
    askWithin(contactsUntil, budgetMs => send({ type: "contacts", op: "get", key, ...budgetField(budgetMs) })).then(readGet),
  );
}

/** One draft. The request is the question and the posting; the field's text never leaves the page. */
async function askDraft(question: string, job: JobInfo, attempt = 0, maxWords?: number): Promise<DraftReply> {
  const loadedContacts = await loadContainmentContacts();
  if (!loadedContacts.ok) {
    return { ok: false, code: "unavailable", error: `Draft cancelled: could not read your Jarvis contacts (${loadedContacts.note}).` };
  }
  const contacts = loadedContacts.contacts;
  const idents = bankIdentifyingWords(lastBank, contacts);
  if (isPersonalQuestion(question, idents)) return { ok: false, code: "not_drafted", error: DRAFT_HELP.not_drafted };
  const scrubbedJob = scrubJobInfo(job, idents, MAX_COMPANY_CHARS, MAX_TITLE_CHARS, MAX_DESCRIPTION_CHARS);
  let r: DraftResponse;
  try {
    r = await send<DraftResponse>({ type: "draft", question, job: scrubbedJob, attempt, ...(maxWords !== undefined ? { maxWords } : {}) });
  } catch (e) {
    r = { ok: false, code: "unreachable", error: e instanceof Error ? e.message : String(e) };
  }
  if (!r || typeof r !== "object" || !("ok" in r)) r = { ok: false, code: "bad_reply", error: "No reply from the extension." };
  // Safari's extension cannot start vani: the same draft runs as a job in the agent.
  if (!r.ok && r.code === "unsupported") r = await draftJob(question, scrubbedJob, attempt, maxWords, contacts);
  return r;
}

/** Focus a control inside the Questions list and reveal it in the list's own scrollport (block "nearest" leaves the page where it is). */
function focusInList(el: HTMLElement): void {
  el.focus({ preventScroll: true });
  el.scrollIntoView({ block: "nearest" });
}

async function startDraft(ref: FieldRef, job: JobInfo, li: HTMLElement, offer: DraftOffer): Promise<void> {
  if (helpBusy) return;
  // Review's reply replaces the list: a draft opened under it would lose its editor and leave the panel busy.
  if (reviewing || reviewOpen) { toast("Close Review's list first, then Draft."); return; }
  if (offer !== "draft" && offer !== "regenerate" && offer !== "replace") return;
  // A placeholder that repeats the question is not an answer, and it is not something to draft over.
  const own = currentText(ref);
  if (offer === "draft" && own && ref.info.label.toLowerCase().includes(own.toLowerCase())) {
    toast("Draft is only offered for an empty field with a readable question.");
    return;
  }
  const epoch = draftEpoch;
  helpBusy = true;
  // The editor lives in the full view. Minimizing only hides it; opening a draft shows it again.
  expandPanel();
  syncBadge();
  let closed = false;
  const dead = (): boolean => closed || epoch !== draftEpoch;
  const box = document.createElement("div");
  box.className = "dr";
  box.setAttribute("role", "region");
  box.setAttribute("aria-label", offer === "regenerate" ? "Regenerate this answer" : "Draft an answer");
  const meta = document.createElement("div");
  meta.className = "m";
  const ta = document.createElement("textarea");
  ta.hidden = true;
  ta.setAttribute("aria-label", "Draft answer. Edit it, then insert it into the field.");
  const row = document.createElement("div");
  row.className = "h";
  const insert = btn("f", offer === "regenerate" ? "Replace field" : "Insert for review");
  const regen = btn("regen", "Regenerate");
  regen.title = "Ask for another answer. Sends the question and the posting only, not the text in the field.";
  const copy = btn("s", "Copy");
  const retry = btn("d", "Retry");
  const discard = btn("s", "Discard");
  insert.hidden = regen.hidden = copy.hidden = retry.hidden = true;
  row.append(insert, regen, copy, retry, discard);
  box.append(meta, ta, row);
  li.append(box);

  let overwrite = offer === "regenerate";
  const close = (): void => {
    if (epoch !== draftEpoch) return;
    const hadFocus = hasFocusWithin(box);
    closed = true;
    box.remove();
    helpBusy = false;
    syncBadge();
    if (hadFocus) {
      restorePanelFocus(
        li.querySelector<HTMLElement>("button:not(:disabled)"),
        listWrap?.querySelector<HTMLElement>("summary"),
      );
    }
    void scheduleScan();
  };
  const showActions = (mode: "busy" | "text" | "failed"): void => {
    insert.hidden = regen.hidden = copy.hidden = mode !== "text";
    retry.hidden = mode !== "failed";
  };
  const setBusy = (on: boolean): void => {
    box.setAttribute("aria-busy", on ? "true" : "false");
    for (const b of [insert, regen, copy, retry]) b.disabled = on;
    ta.disabled = on;
  };
  const writing = (again: boolean): string => again
    ? "Writing another answer... The field keeps its current text until you insert this one."
    : offer === "regenerate"
      ? "Writing another answer... The field keeps the current draft until you replace it."
      : "Drafting from the job description... this can take a minute or two.";

  copy.addEventListener("click", () => {
    const text = ta.value.trim();
    if (!text) { toast("Nothing to copy yet."); return; }
    void navigator.clipboard.writeText(text).then(() => {
      copy.textContent = "Copied";
      setTimeout(() => { copy.textContent = "Copy"; }, 2000);
    }, () => {
      copy.textContent = "Copy failed";
      setTimeout(() => { copy.textContent = "Copy"; }, 2000);
    });
  });
  insert.addEventListener("click", () => {
    const text = ta.value.trim();
    if (!text) { toast("The draft is empty. Regenerate, or discard it."); return; }
    const o = insertDraft(ref, text, { overwrite });
    if (!o.filled && o.reason === "has_value" && !overwrite) {
      overwrite = true;
      insert.textContent = "Replace the field's text";
      toast(`"${preview(labelOf(ref))}" already has text. Click again to replace it.`);
      return;
    }
    toast(o.filled ? `Draft inserted into "${preview(labelOf(ref))}" (yellow). Read it before you submit.` : `Couldn't insert: ${whyNot(o)}`);
    if (o.filled) close();
  });
  discard.addEventListener("click", close);

  let attempt = offer === "regenerate" ? 1 : 0;
  const write = async (again: boolean): Promise<void> => {
    if (dead()) return;
    if (again) {
      if (attempt >= MAX_ATTEMPT) {
        toast("No further distinct wording is available for this question.");
        showActions("text");
        return;
      }
      attempt++;
    }
    const previous = ta.value;
    meta.textContent = writing(again);
    showActions("busy");
    setBusy(true);
    // A field with a limit gets a draft sized to it (draft.maxWordsFor); one without keeps the default length.
    const r = await askDraft(ref.info.label, job, attempt, maxWordsFor(ref.info.maxChars));
    if (dead()) return;
    setBusy(false);
    if (!r.ok) {
      const kept = previous.trim() !== "";
      if (kept) ta.value = previous;
      ta.hidden = !kept;
      meta.textContent = kept
        ? `${r.error} The previous draft is still in the box, and the field is unchanged.`
        : `${r.error} The field is unchanged.`;
      showActions(kept ? "text" : "failed");
      if (ui?.root.activeElement) {
        focusInList(kept ? regen : retry);
      } else {
        ui?.announce(meta.textContent ?? "Draft failed.");
      }
      return;
    }
    ta.hidden = false;
    ta.value = r.draft;
    meta.textContent = `Draft by ${r.model || "the model"}` + (r.evidenceItems ? `, using ${r.evidenceItems} knowledge-base items` : "") +
      ". Edit it here, then insert. It stays yellow and is saved for review, never as a confident answer." +
      (again ? " Regenerating replaced the text in this box only." : "");
    showActions("text");
    if (ui?.root.activeElement) {
      focusInList(ta);
    } else {
      ui?.announce(`Draft ready for "${preview(labelOf(ref))}".`);
    }
  };
  regen.addEventListener("click", () => { void write(true); });
  retry.addEventListener("click", () => { void write(false); });
  await write(false);
}

/** One draft through the agent (Safari's path). Never throws. */
async function draftJob(
  question: string,
  job: JobInfo,
  attempt = 0,
  maxWords?: number,
  preloadedContacts?: Readonly<Record<string, string>>,
): Promise<DraftReply> {
  let contacts = preloadedContacts;
  if (contacts === undefined) {
    const loadedContacts = await loadContainmentContacts();
    if (!loadedContacts.ok) {
      return { ok: false, code: "unavailable", error: `Draft cancelled: could not read your Jarvis contacts (${loadedContacts.note}).` };
    }
    contacts = loadedContacts.contacts;
  }
  let request: object;
  try {
    request = buildDraftRequest(question, job, maxWords, attempt, lastBank, contacts).request;
  } catch (e) {
    return { ok: false, code: "bad_request", error: e instanceof Error ? e.message : String(e) };
  }
  const r = await runJob({
    start: () => send({ type: "jobStart", kind: "draft", request }),
    poll: id => send({ type: "jobPoll", job: id }),
  }, DRAFT_JOB_TIMEOUT_MS);
  if (!r.ok) return { ok: false, code: "unreachable", error: r.error };
  const reply = parseDraftReply(r.reply);
  // Word what was unbacked the way the direct path does, not with the host's message.
  return !reply.ok && reply.code === "ungrounded" ? { ...reply, error: draftHelp(reply) } : reply;
}

// --- suggest ----------------------------------------------------------------------
// One click for the whole page: the new free-text questions (labels only) go
// to the decision model, Claude drafts the ones it reads as essays, and each
// draft is inserted yellow, for review, into a field that is still empty. The
// rest are listed with the reason they are left to you.

/** Per question label: what Suggest said about it, shown in the panel list. */
const suggestNotes = new Map<string, FieldSuggestion>();

function suggestButton(): HTMLButtonElement | null {
  return panelH?.suggest ?? null;
}

async function suggestAll(): Promise<void> {
  if (suggesting) { toast("Suggest is already running on this page."); return; }
  if (helpBusy) { toast("Finish or close the open draft in the list first, then Suggest."); return; }
  if (reviewing || reviewOpen) { toast("Close Review's list first, then Suggest."); return; }
  suggesting = true;
  helpBusy = true;
  const b = suggestButton();
  if (b) b.disabled = true;
  let ran = false;
  try {
    const loadedContacts = await loadContainmentContacts();
    if (!loadedContacts.ok) {
      toast(`Suggest cancelled: could not read your Jarvis contacts (${loadedContacts.note}).`);
      return;
    }
    const contacts = loadedContacts.contacts;
    const job = jobInfo();
    const idents = bankIdentifyingWords(lastBank, contacts);
    // Only empty free-text fields and single-choice selects and radio groups that are neither secret nor self-identification;
    // the rest are counted by kind (suggest.splitUnknown). A field the bank already matches is not in lastUnknown at all.
    const split = splitUnknown(lastUnknown, idents);
    const refs = split.eligible;
    const asks = split.choiceAsk;
    // Nothing is started for a posting too short to draft from: the model would be asked, and paid, for a draft that has nothing to stand on.
    const tooShort = refs.length + asks.length > 0 ? postingTooShort(job.description.trim().length) : null;
    if (tooShort) { toast(tooShort); return; }
    // `max_chars` goes with a field only when the page gives it a limit, so an essay is written to fit. A choice question
    // goes with its option labels and nothing else (never the field's current value, which is empty).
    const fields: SuggestField[] = [
      ...refs.map((r, i): SuggestField => ({
        id: `f${i}`, label: labelOf(r), kind: r.info.kind === "text" ? "text" : "textarea",
        ...(r.info.maxChars !== undefined ? { maxChars: r.info.maxChars } : {}),
      })),
      ...asks.map((r, i): SuggestField => ({ id: `c${i}`, label: labelOf(r), kind: "choice", options: askableChoice(r, idents) ?? [] })),
    ];
    let request: SuggestRequest;
    try {
      request = buildSuggestRequest(fields, job, lastBank, contacts);
    } catch (e) {
      const why = e instanceof Error ? e.message : String(e);
      // Counts only, never labels or values: enough to tell which filter emptied the list.
      console.warn("Vani Suggest:", why, { unknown: lastUnknown.length, eligible: refs.length, posting: job.description.length });
      toast(`Suggest: ${why} (${lastUnknown.length} new questions: ${split.choice} choice, ${split.prefilled} already have text, ${split.byHand} self-identification or by hand, ${split.other} other).`);
      return;
    }
    const byId = new Map<string, FieldRef>([...refs.map((r, i): [string, FieldRef] => [`f${i}`, r]), ...asks.map((r, i): [string, FieldRef] => [`c${i}`, r])]);
    ran = true;
    const count = request.fields.length;
    toast(`Asking Vani about ${count} questions...`);
    // An older vani refuses the newer request shape whole; runSuggest resends it once in the old one (suggestjob.ts).
    const run = await runSuggest(request, req => ({
      start: () => send({ type: "jobStart", kind: "suggest", request: req }),
      poll: id => send({ type: "jobPoll", job: id }),
      onTick: ms => toast(`Vani is reading ${count} questions and drafting the answers... ${Math.round(ms / 1000)} s`),
    }), SUGGEST_TIMEOUT_MS);
    const parsed = run.result;
    if (!parsed.ok) {
      toast(parsed.code === "older" || !run.older ? parsed.error : `${parsed.error} ${OLDER_VANI}`);
      return;
    }
    const tally = newTally();
    for (const s of parsed.fields) {
      const ref = byId.get(s.id);
      if (!ref) continue;
      suggestNotes.set(labelOf(ref), s);
      if (s.status === "drafted" && s.answerKind === "choice" && s.choice !== undefined) {
        // The option goes through Fill's own machinery (mapped onto this field's options, checked after the write), yellow,
        // never over an answer already there. It is saved for review like a draft, not as a confident answer.
        const o = await fillChoice(ref, s.choice);
        tallyChoice(tally, o, whyNot(o));
      } else if (s.status === "drafted") {
        // Never over text typed while Suggest ran. A draft that did not go in says why, each reason as itself.
        const o = insertDraft(ref, s.draft, { overwrite: false });
        tallyInsert(tally, o, whyNot(o));
      } else if (s.status === "failed") {
        tally.failed++;
      } else {
        tally.left++;
      }
    }
    // A choice question that was not sent (an older vani, or a field the request left out) is still the person's.
    const sent = new Set(run.sent.fields.map(f => f.id));
    const unsent = asks.filter((_, i) => !sent.has(`c${i}`)).length;
    toast(suggestMessage(tally, { ...split, choice: split.choice + unsent }) + (run.older ? ` ${OLDER_VANI}` : ""));
  } finally {
    suggesting = false;
    helpBusy = false;
    if (b) b.disabled = false;
    if (ran) void scheduleScan();
  }
}

/**
 * Fill the option Suggest picked into a select or radio group, yellow. The match is a synthetic review answer ("fuzzy",
 * suggest.choiceMatch), so fillRef maps it onto the field's options with mapChoice and refuses a field that already has an
 * answer. A filled field is then tagged a draft and its fill record dropped: capture saves it for review, never as a
 * confident answer (a fill record would make capture skip it as Vani's own fill coming back).
 */
async function fillChoice(ref: FieldRef, choice: string): Promise<FillOutcome> {
  const o = await fillRef(ref, choiceMatch(labelOf(ref), ref.info.kind, choice));
  if (o.filled) {
    forgetFill(ref);
    clearDraftUserEdit(ref);
    const el = ref.els[0];
    if (el) {
      el.setAttribute("data-vani-draft", "1");
      el.setAttribute(DRAFT_VALUE_ATTR, JSON.stringify(readRefValue(ref)));
      el.removeAttribute("data-vani-draft-text");
    }
  }
  return o;
}

// --- Review -------------------------------------------------------------------------------------
// One click asks the provider the person chose (popup: "AI review provider") to check the whole form against
// the saved answers: autofilljob.ts builds the request (values and saved answers go; secrets and essays never)
// and reads the reply. The proposals are shown in the panel list; nothing is written until the person applies
// one, and then only into a field that is empty or still holds exactly what Fill wrote.

/** The last Fill's reason per field label (autofilljob.reasonsByLabel), for Review's request. */
let lastFillReasons = new Map<string, string>();
/** Review is waiting for its reply. */
let reviewing = false;
/** Review's preview is in the list: rescans must not redraw it. */
let reviewOpen = false;
/**
 * Fields Review's Apply committed for saving (tracker.commit), so Undo fill takes back those commits and only those:
 * the undo of an overwriting Fill puts back a value the person typed, whose pending save must stay.
 */
const reviewCommitted = new WeakSet<FieldRef>();

function reviewButton(): HTMLButtonElement | null {
  return panelH?.review ?? null;
}

/** The provider chosen in the popup (an extension-local preference); Vani's default when unset, unknown or unreadable. */
async function readProvider(): Promise<Provider> {
  try {
    const store = chrome.storage?.local;
    if (!store) return "";
    return parseProvider((await store.get(PROVIDER_KEY))[PROVIDER_KEY]);
  } catch { return ""; }
}


/** Bounded budget for reading Jarvis contact basics before AI Review builds its request. */
const REVIEW_CONTACTS_BUDGET_MS = 15_000;

async function reviewAll(): Promise<void> {
  if (reviewing) { toast("Review is already running on this page."); return; }
  if (suggesting || helpBusy) { toast("Finish Suggest or the open draft first, then Review."); return; }
  const provider = await readProvider();
  const name = providerName(provider);
  const button = reviewButton();
  if (button) button.title = reviewTitle(provider);
  const b = await bank();
  if (!b) { toast("Review needs your saved answers, and they could not be read."); return; }
  if (disabledHere(b)) { toast("Vani is turned off on this site."); return; }
  const refs = scanDoc().refs;
  const page = applicationKey(location.href);
  reviewing = true;
  if (button) button.disabled = true;
  try {
    // Load Jarvis contact basics locally before building the request so Jarvis-only PII is scrubbed.
    // Fails closed if Jarvis is configured and unreachable; succeeds with {} if Jarvis is absent.
    const loadedContacts = await loadContainmentContacts();
    if (!loadedContacts.ok) {
      toast(`Review cancelled: could not read your Jarvis contacts (${loadedContacts.note}).`);
      return;
    }
    // A dropdown that loads its choices only when opened is read first, so the provider picks one of them
    // instead of guessing words no option has (it is closed again with nothing chosen).
    const peeked = await peekLazyOptions(refs);
    const sources: ReviewSource[] = refs.map(ref => {
      let value: string[] = [];
      try { value = readRefValue(ref); } catch { value = [...ref.info.value]; }
      const opts = peeked.get(ref);
      const info: FieldInfo = opts ? { ...ref.info, options: opts } : ref.info;
      return {
        info, value, filledBy: filledBy(ref.els[0], value),
        match: matchField(info, b, location.hostname, Date.now(), page), reason: lastFillReasons.get(ref.info.label),
      };
    });
    const made = buildAutofillRequest(sources, { provider, job: jobInfo(), href: location.href, bank: b, pageKey: page, contacts: loadedContacts.contacts });
    if (!made.ok) { toast(`Review: ${made.error}.`); return; }
    const built = made.built;
    const count = built.request.fields.length;
    const note = trimmedNote(built.trimmed);
    toast(`Asking ${name} to review ${count} fields...` + (note ? ` (${note})` : ""));
    const r = await runJob({
      start: () => send({ type: "jobStart", kind: "autofill", request: built.request }),
      poll: id => send({ type: "jobPoll", job: id }),
      onTick: ms => toast(`${name} is reviewing ${count} fields... ${Math.round(ms / 1000)} s`),
    }, AUTOFILL_TIMEOUT_MS);
    if (!r.ok) { toast(retell(r, provider).error); return; }
    const parsed = parseAutofillReply(r.reply, built, provider);
    if (!parsed.ok) { toast(parsed.error); return; }
    showReview(parsed, built, refs, note);
  } finally {
    reviewing = false;
    if (button) button.disabled = false;
  }
}

function closeReview(): void {
  const hadFocus = (!!listEl && hasFocusWithin(listEl)) || (!!listWrap && hasFocusWithin(listWrap));
  reviewOpen = false;
  listForced = null;
  if (hadFocus) restorePanelFocus(panelH?.review, panelH?.fill, panelH?.minimize);
  void scheduleScan();
}

/** The preview: a header with Apply all and Close, then one row per proposal. Page and reply text go in as text, never markup. */
function showReview(r: ReviewReply, built: BuiltRequest, refs: readonly FieldRef[], note: string): void {
  ensurePanel(true); // the reply to a Review the owner asked for is shown even if the panel was closed meanwhile
  if (!listEl) return;
  reviewOpen = true;
  listForced = true;
  if (listWrap) listWrap.open = true;
  listEl.textContent = "";
  expandPanel();
  const refOf = (id: string): FieldRef | undefined => { const i = built.index.get(id); return i === undefined ? undefined : refs[i]; };
  const head = document.createElement("li");
  const q = document.createElement("div");
  q.className = "q";
  q.textContent = summaryLine(r, built.request.fields);
  head.append(q);
  if (note) { const m = document.createElement("div"); m.className = "why"; m.textContent = note; head.append(m); }
  const bar = document.createElement("div");
  bar.className = "h";
  const sets = r.proposals.filter(p => p.action === "set");
  const all = btn("f", "Apply all changes");
  all.hidden = !sets.some(inApplyAll);
  const close = btn("s", "Close");
  close.addEventListener("click", closeReview);
  bar.append(all, close);
  head.append(bar);
  listEl.append(head);
  const appliers: Array<() => Promise<boolean | null>> = [];
  /** Failed applies reported for this preview: a bound, so Apply all on a page that takes none sends a few reports, not one per field. */
  let applyFailsReported = 0;
  /** An Apply or Apply all is writing: a second one would start a new undo under it. */
  let applying = false;
  for (const p of r.proposals) {
    const ref = refOf(p.id);
    const sent = built.fields.get(p.id);
    if (!ref || !sent) continue;
    const li = document.createElement("li");
    const label = document.createElement("div");
    label.className = "q";
    label.textContent = sent.label;
    li.append(label);
    const why = document.createElement("div");
    why.className = "why";
    why.textContent = p.reason;
    const status = document.createElement("div");
    status.className = "m";
    const row = document.createElement("div");
    row.className = "h";
    if (p.action === "set") {
      const change = document.createElement("div");
      change.className = "snip";
      // The field as it is now: the person may have changed it while the provider worked.
      let live: string[] | null = null;
      try { if (ref.els.every(e => e.isConnected)) live = readRefValue(ref); } catch { live = null; }
      change.textContent = changeText(p, sent, live);
      const basis = document.createElement("span");
      basis.className = "chip";
      basis.textContent = p.basis === "bank" ? "from your answers" : "built from your answers";
      const conf = document.createElement("span");
      conf.className = p.confidence === "high" ? "chip on" : "chip warn";
      conf.textContent = p.confidence === "high" ? "sure" : "check";
      const apply = btn("f", "Apply");
      const run = async (): Promise<boolean | null> => {
        if (apply.disabled) return null;
        const ok = await applyProposal(p, ref, r.provider, status);
        if (ok) apply.disabled = true;
        else if (applyFailsReported++ < MAX_APPLY_FAIL_REPORTS) sendReport(() => rowsReport("apply", [rowOf(ref, "apply_failed", {}, personalNow())]));
        return ok;
      };
      apply.addEventListener("click", () => {
        if (applying) { toast("Review is still applying changes. Wait for it to finish."); return; }
        if (fillClaimHeld()) { toast(FILL_BUSY); return; }
        applying = true;
        beginFill();
        void run().finally(() => { applying = false; syncUndo(); });
      });
      if (inApplyAll(p)) appliers.push(run);
      else status.textContent = "Text the AI wrote: read it, then Apply it here. Apply all leaves it out.";
      row.append(apply);
      li.append(change, why, basis, document.createTextNode(" "), conf);
    } else {
      const show = btn("s", "Show field");
      show.addEventListener("click", () => { if (ref.els[0]?.isConnected) jumpToField(ref); else status.textContent = "The field is gone from the page."; });
      row.append(show);
      li.append(why);
    }
    li.append(row, status);
    listEl.append(li);
  }
  const unused = [...r.rejected, ...r.dropped];
  if (unused.length) {
    const li = document.createElement("li");
    li.className = "more";
    li.textContent = `Not used: ${unused.slice(0, 5).map(u => u.why).join("; ")}${unused.length > 5 ? `; and ${unused.length - 5} more` : ""}.`;
    listEl.append(li);
  }
  // One report for the reply: the fields the provider flagged and the proposals that were not used. Labels only, never the provider's reasons.
  sendReport(() => {
    const personal = personalNow();
    const rows: FillReportRow[] = [];
    for (const p of r.proposals) if (p.action === "flag") { const f = refOf(p.id); if (f) rows.push(rowOf(f, "review_flag", {}, personal)); }
    for (const u of unused) { const f = refOf(u.id); if (f) rows.push(rowOf(f, "review_unused", {}, personal)); }
    return rowsReport("review", rows);
  });
  all.addEventListener("click", () => {
    if (applying) { toast("Review is still applying changes. Wait for it to finish."); return; }
    if (fillClaimHeld()) { toast(FILL_BUSY); return; }
    applying = true;
    all.disabled = true;
    beginFill(); // one undo for the whole batch
    void (async () => {
      let done = 0, left = 0;
      try {
        for (const run of appliers) {
          const ok = await run();
          if (ok === true) done++; else if (ok === false) left++;
        }
      } finally {
        applying = false;
        syncUndo();
      }
      toast(`Applied ${done} change${done === 1 ? "" : "s"}` + (left ? `, ${left} left as they are (see the list)` : "") + ". Check, then submit yourself.");
    })();
  });
}

/**
 * Write one proposal, if the field is still empty or still holds exactly what Fill wrote. Outlined yellow with the
 * review note. A value copied from a saved answer the provider is sure of, and that the field then shows, is saved next
 * time like the person's own answer (its fill record is dropped); anything else is tagged a draft and the provider's
 * (FieldInfo.aiApplied), saved for review only. The tags go on the field's elements, so every later read carries them.
 */
async function applyProposal(p: Proposal, ref: FieldRef, provider: string, status: HTMLElement): Promise<boolean> {
  if (ref.els.some(e => !e.isConnected)) { status.textContent = "The field is gone from the page."; return false; }
  let value: string[];
  try { value = readRefValue(ref); } catch { status.textContent = "The field could not be read, so it was left alone."; return false; }
  const check = canApply(ref.info, value, writeStatus(ref.els[0], value));
  if (!check.ok) { status.textContent = check.why; return false; }
  // The popup's "Type into search-as-you-type fields" applies to Apply too: a city search lists nothing until typed into.
  const o = await fillRef(ref, reviewMatch(labelOf(ref), ref.info.kind, proposedValue(p), provider, p.reason), { overwrite: check.overwrite, typeahead: await readTypeahead(), typeCity: await readTypeCity() });
  if (!o.filled) { status.textContent = `Not applied: ${whyNot(o)}.`; return false; }
  forgetFill(ref);
  // What the field shows now decides the save: a widget can settle on a near option, a page can rewrite the value.
  let after: string[] | null = null;
  try { after = readRefValue(ref); } catch { /* unreadable now: saved for review, and a later Save reads it again */ }
  const { save, shows } = settleApply(p, after, o.check === true);
  // A saved answer copied as it is: this wording joins that answer, so the next Fill needs no review for it.
  const of = save === "answer" && p.from.length === 1 ? p.from[0]! : "";
  for (const e of ref.els) {
    if (of) e.setAttribute(ANSWER_OF_ATTR, of); else e.removeAttribute(ANSWER_OF_ATTR);
    // The tag records the value written, so a later edit by the person is told from the provider's value (bank.mergeCapture).
    if (save === "review") e.setAttribute(AI_ATTR, JSON.stringify(after ?? proposedValue(p))); else e.removeAttribute(AI_ATTR);
  }
  // The click on Apply is the owner's commit: the next Submit, Next or Save carries the value (tracker.commit).
  if (after !== null) {
    // Not a draft: an AI value is held for review by aiApplied, which an edit by the person ends (drafted would not).
    const field: FieldInfo = { ...ref.info, value: after, drafted: false };
    if (of) field.answerOf = of; else delete field.answerOf;
    if (save === "review") { field.aiApplied = true; field.aiValue = after; } else { delete field.aiApplied; delete field.aiValue; }
    delete field.filledBy;
    delete field.draftText;
    tracker.commit(field);
    reviewCommitted.add(ref);
  }
  status.textContent = !shows
    ? "Applied, but the field shows something else: check it. Saved for review only."
    : save === "answer"
      ? "Applied. Saved as your answer to this question when you submit or save."
      : "Applied, yellow. Saved for review when you submit or save.";
  return true;
}

function chipClass(offer: DraftOffer): string {
  if (offer === "regenerate") return "chip on";
  if (offer === "replace" || offer === "needs-posting") return "chip warn";
  return "chip";
}

function rowFor(label: string, ordinal: number): HTMLElement | null {
  if (!listEl) return null;
  const want = String(ordinal);
  for (const li of listEl.querySelectorAll<HTMLElement>("li[data-q]")) {
    if (li.dataset.q === label && li.dataset.i === want) return li;
  }
  return null;
}

/** The scanned field a coverage row names, or null when the scan has moved on. */
function refForQuestion(q: PageQuestion): FieldRef | null {
  if (typeof q.ordinal !== "number") return null;
  const ref = lastRefs[q.ordinal];
  if (!ref || labelOf(ref) !== q.label) return null;
  return ref;
}

/** Save one field. A secret is refused here, and its value is not sent. */
async function saveOne(ref: FieldRef): Promise<void> {
  const label = labelOf(ref);
  if (classify(ref.info) === "secret") {
    toast("Vani does not save this.");
    return;
  }
  // Review's tags as the field carries them now: the last scan can predate an Apply or an undo (extract.withReviewTags).
  const field: FieldInfo = withReviewTags(ref.info, ref.els[0]);
  delete field.draftText;
  // Whether this is still Vani's own fill is read from the field now, not from the last scan: an edit since then ends the claim.
  const by = filledBy(ref.els[0], readRefValue(ref));
  if (by) field.filledBy = by; else delete field.filledBy;
  if (ref.info.kind === "text" || ref.info.kind === "textarea" || ref.widget === "contenteditable") {
    const live = currentText(ref);
    field.value = live === "" ? [] : [live];
  }
  if (field.value.every(v => v.trim() === "")) {
    toast("This field is empty, so there is nothing to save.");
    return;
  }
  let reply: CaptureReply | { error?: string } | undefined;
  try {
    reply = await send<CaptureReply | { error: string }>({ type: "capture", fields: [field] });
  } catch (e) {
    toast(`Could not save: ${e instanceof Error ? e.message : String(e)}`);
    return;
  }
  bankMemo.invalidate();
  if (!reply || typeof reply !== "object" || !("added" in reply)) {
    const why = reply && typeof reply === "object" && typeof reply.error === "string" ? reply.error : "";
    toast(why ? `Not saved: ${why}` : "Could not save answers: the extension's storage did not accept them");
    return;
  }
  // The background accepted this value. Remember it so a later page-wide Save does not count it again.
  const stored = reply.added + reply.updated > 0;
  // A "learned" row only when the background names this one field (index 0) as stored as the person's answer.
  if (reply.stored?.includes(0) === true) reportLearned([ref]);
  const alreadyHeld = reply.added + reply.updated + reply.skippedSecret + reply.skippedSelfId + reply.skippedEmpty + (reply.skippedFull ?? 0) === 0;
  if (stored || alreadyHeld) tracker.noteSent(field, lastBank?.settings.captureSelfId === true);
  void scheduleScan();
  if ((reply.skippedFull ?? 0) > 0) {
    toast(`Not saved: ${BANK_FULL}`);
    return;
  }
  if (reply.skippedSecret > 0) {
    toast("Vani does not save this.");
    return;
  }
  if (reply.skippedSelfId > 0) {
    toast("Self-identification answers are saved only when that setting is on.");
    return;
  }
  const saved = reply.added + reply.updated;
  toast(saved > 0 ? `Saved the answer for "${preview(label)}".` : `Nothing new to save for "${preview(label)}".`);
}

/** Open the draft editor for one question already detected in this frame. The reply does not wait for the model. */
function beginDraft(label: string, ordinal?: number): { ok: true } | { ok: false; error: string } {
  if (suggesting || helpBusy || reviewing || reviewOpen) return { ok: false, error: DRAFT_FIELD_BUSY };
  const picked = pickOrdinal(lastRefs.length, label, ordinal, i => labelOf(lastRefs[i]!));
  if (picked === "ambiguous") return { ok: false, error: DRAFT_FIELD_AMBIGUOUS };
  if (picked === "absent") return { ok: false, error: DRAFT_FIELD_ABSENT };
  const ref = lastRefs[picked];
  if (!ref) return { ok: false, error: DRAFT_FIELD_ABSENT };
  const job = jobInfo();
  const o = draftOffer(ref.info, ref.manual, job.description.trim().length, bankIdentifyingWords(lastBank));
  if (!draftEnabled(o.offer)) return { ok: false, error: o.note };
  ensurePanel(true); // the popup asked for this draft: it reopens a panel the owner closed
  if (!listEl) return { ok: false, error: "This frame has no panel to show the draft in." };
  listForced = true;
  if (listWrap) listWrap.open = true;
  let li = rowFor(labelOf(ref), picked);
  if (!li) {
    li = document.createElement("li");
    li.dataset.q = labelOf(ref);
    li.dataset.i = String(picked);
    const q = document.createElement("div");
    q.className = "q";
    q.textContent = labelOf(ref);
    li.append(q);
    listEl.prepend(li);
  }
  syncList();
  li.scrollIntoView({ block: "nearest" });
  void startDraft(ref, job, li, o.offer);
  return { ok: true };
}

/** Bind two-step replace confirmation on a reused button to the exact field element, live value, and replacement text. */
interface PendingReplace { el: Element | null; fieldVal: string; replacement: string }
const pendingReplace = new WeakMap<HTMLButtonElement, PendingReplace>();

function sameReplace(btnEl: HTMLButtonElement, el: Element | null, fieldVal: string, replacement: string): boolean {
  const cur = pendingReplace.get(btnEl);
  if (!cur) return false;
  if (cur.el === el && cur.fieldVal === fieldVal && cur.replacement === replacement) return true;
  pendingReplace.delete(btnEl);
  return false;
}

/** The list's one line when the bank could not be read, in place of every field listed as a new question; Fill stays enabled and a press reads the bank again. */
function renderBankUnreadable(): void {
  if (!listEl || helpBusy || reviewOpen) return;
  const msg = BANK_UNREADABLE + " Press Fill to try again.";
  const res = reconcileKeyedChildren(listEl, [{ key: "__bank_unreadable__", text: msg }], {
    keyOf: r => r.key,
    create: r => {
      const li = document.createElement("li");
      li.className = "more";
      li.textContent = r.text;
      return li;
    },
    update: (li, r) => {
      patchAttr(li, "class", "more");
      patchText(li, r.text);
    },
  });
  if (res.lostFocus) restorePanelFocus(listWrap?.querySelector<HTMLElement>("summary"), panelH?.minimize);
}

type RowPartSpec = [key: string, tag: "div" | "span", cls: string, text: string];
interface RowActionSpec {
  key: string;
  cls: string;
  text: string;
  title: string;
  disabled?: boolean;
  confirm?: PendingReplace;
  onClick?: (btnEl: HTMLButtonElement) => void;
}

function reconcileRowContent(
  li: HTMLElement,
  parts: readonly RowPartSpec[],
  actions: readonly RowActionSpec[],
): boolean {
  type Block = { kind: "p"; s: RowPartSpec } | { kind: "a" };
  const blocks: Block[] = parts.map(s => ({ kind: "p", s }));
  if (actions.length > 0) blocks.push({ kind: "a" });

  let lostActionFocus = false;
  const patchActions = (row: HTMLElement): void => {
    const res = reconcileKeyedChildren(row, actions, {
      keyOf: a => a.key,
      create: a => {
        const b = btn(a.cls, a.text);
        b.title = a.title;
        b.disabled = !!a.disabled;
        setButtonHandler(b, () => { a.onClick?.(b); });
        return b;
      },
      update: (b, a) => {
        const el = b as HTMLButtonElement;
        patchAttr(el, "class", BTN_CLASS[a.cls] ?? "sm");
        const keepConfirm = !!a.confirm && sameReplace(el, a.confirm.el, a.confirm.fieldVal, a.confirm.replacement);
        patchText(el, keepConfirm ? "Replace the field's text" : a.text);
        if (el.title !== a.title) el.title = a.title;
        el.disabled = !!a.disabled;
        setButtonHandler(el, () => { a.onClick?.(el); });
      },
    });
    if (res.lostFocus) lostActionFocus = true;
  };

  const outer = reconcileKeyedChildren(li, blocks, {
    keyOf: b => (b.kind === "p" ? b.s[0] : "actions"),
    create: b => {
      if (b.kind === "p") {
        const el = document.createElement(b.s[1]);
        el.className = b.s[2];
        el.textContent = b.s[3];
        return el;
      }
      const row = document.createElement("div");
      row.className = "h";
      patchActions(row);
      return row;
    },
    update: (el, b) => {
      if (b.kind === "p") {
        patchAttr(el, "class", b.s[2]);
        patchText(el, b.s[3]);
      } else {
        patchAttr(el, "class", "h");
        patchActions(el);
      }
    },
  });
  return outer.lostFocus || lostActionFocus;
}

function setRowData(li: HTMLElement, q: string | null, i: string | null): void {
  if (q === null) delete li.dataset.q; else li.dataset.q = q;
  if (i === null) delete li.dataset.i; else li.dataset.i = i;
}

/** The questions with no saved answer, with a draft or regenerate action for each free-text field. */
function renderUnknown(c: Coverage): void {
  if (!listEl || helpBusy || reviewOpen) return;
  const job = jobInfo();
  const posting = job.description.trim().length;
  const heldRows = Array.isArray(c.held) ? c.held : [];

  type ListRow =
    | { kind: "more"; key: string; text: string }
    | { kind: "unknown"; key: string; ref: FieldRef; ordinal: number; label: string }
    | { kind: "manual"; key: string; q: PageQuestion }
    | { kind: "held"; key: string; label: string };

  const rows: ListRow[] = [];
  if (lastUnknown.length === 0 && c.manual === 0 && heldRows.length === 0) {
    rows.push({
      kind: "more",
      key: "__empty__",
      text: c.found > 0 ? "Every detected field has a saved answer." : "No fields detected on this page yet.",
    });
  } else {
    for (const ref of lastUnknown.slice(0, PANEL_LIST)) {
      const label = labelOf(ref);
      rows.push({
        kind: "unknown",
        key: "u:" + stableElementKey(ref.els[0], label),
        ref,
        ordinal: lastRefs.indexOf(ref),
        label,
      });
    }
    if (c.unknown > PANEL_LIST) {
      rows.push({ kind: "more", key: "__more__", text: `+${c.unknown - PANEL_LIST} more in the Vani Apply popup.` });
    }
    const manuals = Array.isArray(c.manualQuestions) ? c.manualQuestions : [];
    for (const q of manuals) {
      const ref = refForQuestion(q);
      rows.push({ kind: "manual", key: "m:" + stableElementKey(ref?.els[0], q.label), q });
    }
    for (const q of heldRows) {
      rows.push({ kind: "held", key: "h:" + q.label, label: q.label });
    }
  }

  const idents = bankIdentifyingWords(lastBank);
  let lostInnerFocus = false;
  let focusedRow: HTMLElement | null = null;

  const patchRow = (li: HTMLElement, r: ListRow): void => {
    if (r.kind === "more") {
      patchAttr(li, "class", "more");
      setRowData(li, null, null);
      patchText(li, r.text);
      return;
    }
    patchAttr(li, "class", null);
    if (r.kind === "unknown") {
      const { ref, label, ordinal } = r;
      const o = draftOffer(ref.info, ref.manual, posting, idents);
      setRowData(li, label, String(ordinal));
      const parts: RowPartSpec[] = [
        ["q", "div", "q", label],
        ["chip", "span", chipClass(o.offer), o.chip],
      ];
      const held = currentText(ref);
      // A replace confirmation is bound to the raw text: an edit that only changes whitespace still asks again.
      const heldRaw = rawText(ref);
      if (o.offer === "regenerate" && held) parts.push(["held-snip", "div", "snip", held]);
      const why = c.questions?.find(q => q.ordinal === ordinal)?.why;
      const lines = noteLines({ offer: o.offer, note: o.note, why });
      if (why) parts.push(["why", "div", "why", lines[0]!]);
      const rest = lines[why ? 1 : 0];
      const note = suggestNotes.get(label);
      if (note && note.status !== "drafted") {
        parts.push(["note", "div", "why", note.reason || "Left for you to answer."]);
      } else if (note?.status === "drafted" && note.answerKind === "choice") {
        parts.push(
          ["note-snip", "div", "snip", note.choice ?? ""],
          ["note", "div", "why", ref.info.value.some(v => v.trim() === note.choice)
            ? "Suggest picked this option (yellow). Check it before you submit."
            : "Suggest picked this option from the question alone; it is not in the field yet."],
        );
      } else if (note?.status === "drafted" && o.offer !== "regenerate") {
        parts.push(
          ["note-snip", "div", "snip", note.draft],
          ["note", "div", "why", "Suggest wrote a draft that is not in the field yet."],
        );
      } else if (rest) {
        parts.push(["note", "div", "why", rest]);
      }

      const actions: RowActionSpec[] = [];
      if (o.button) {
        actions.push({
          key: "draft",
          cls: o.offer === "regenerate" ? "regen" : "d",
          text: o.button,
          title: o.note,
          disabled: !draftEnabled(o.offer),
          onClick: draftEnabled(o.offer) ? () => { void startDraft(ref, job, li, o.offer); } : undefined,
        });
      }
      if (note?.status === "drafted" && note.answerKind === "choice" && note.choice !== undefined && !ref.info.value.some(v => v.trim() === note.choice)) {
        actions.push({
          key: "suggest-choice",
          cls: "f",
          text: `Use: ${preview(note.choice)}`,
          title: "Fill the option Suggest picked, yellow. An answer already in the field stays.",
          onClick: () => {
            void fillChoice(ref, note.choice!).then(out => {
              toast(out.filled ? `Filled "${preview(label)}" with the option Suggest picked (yellow). Check it.` : `Couldn't fill: ${whyNot(out)}`);
              if (out.filled) void scheduleScan();
            });
          },
        });
      } else if (note?.status === "drafted" && note.answerKind !== "choice" && o.offer !== "regenerate" && note.draft.trim()) {
        const el0 = ref.els[0] ?? null;
        actions.push({
          key: "suggest-draft",
          cls: "f",
          text: "Insert draft",
          title: "Insert the draft Suggest wrote. Your text stays until you confirm a replace.",
          confirm: { el: el0, fieldVal: heldRaw, replacement: note.draft },
          onClick: useBtn => {
            const liveVal = rawText(ref);
            const replace = sameReplace(useBtn, el0, liveVal, note.draft);
            pendingReplace.delete(useBtn);
            const res = insertDraft(ref, note.draft, { overwrite: replace });
            if (!res.filled && res.reason === "has_value" && !replace) {
              pendingReplace.set(useBtn, { el: el0, fieldVal: liveVal, replacement: note.draft });
              patchText(useBtn, "Replace the field's text");
              toast(`"${preview(label)}" already has text. Click again to replace it.`);
              return;
            }
            patchText(useBtn, "Insert draft");
            toast(res.filled ? `Draft inserted into "${preview(label)}" (yellow). Read it before you submit.` : `Couldn't insert: ${whyNot(res)}`);
            if (res.filled) void scheduleScan();
          },
        });
      }
      if (lastBank && !ref.manual) {
        for (const s of suggest(ref.info, lastBank, location.hostname)) {
          actions.push({
            key: "similar:" + s.question,
            cls: "c",
            text: `Use: ${preview(s.match.value.join(", "))}`,
            title: `Your answer to: ${s.question}`,
            onClick: () => {
              void fillRef(ref, s.match).then(out => {
                toast(out.filled ? `Filled "${preview(label)}" from a similar saved answer (yellow: check it).` : `Couldn't fill: ${whyNot(out)}`);
              });
            },
          });
        }
        const heldAns = heldReview(ref.info, lastBank, location.hostname, applicationKey(location.href));
        if (heldAns) {
          actions.push({
            key: "held",
            cls: "c",
            text: `Use: ${preview(heldAns.value.join(", "))}`,
            title: "Saved for a different posting. It is not filled on its own.",
            onClick: () => {
              void fillRef(ref, { ...heldAns, review: true }).then(out => {
                toast(out.filled ? `Filled "${preview(label)}" from a saved answer for another posting (yellow: check it).` : `Couldn't fill: ${whyNot(out)}`);
              });
            },
          });
        }
      }
      const tailorable = templateTailoring(label, job.company);
      if (tailorable && (o.offer === "draft" || o.offer === "regenerate" || o.offer === "replace" || o.offer === "needs-posting")) {
        const openAnswer = () => openAnswerFill({
          label,
          companyName: job.company,
          stored: lastBank ? (matchField(ref.info, lastBank, location.hostname)?.value.join(", ") ?? "") : "",
          groundedDraft: note?.status === "drafted" && note.answerKind !== "choice" ? note.draft.trim() : "",
        });
        const initial = openAnswer();
        const el0 = ref.els[0] ?? null;
        const baseText = initial.filled ? (initial.source === "stored" ? "Use saved answer" : "Use grounded draft") : "Why blank";
        actions.push({
          key: "tailor",
          cls: "d",
          text: baseText,
          title: initial.reason ?? (initial.source === "stored" ? "Fill with the saved answer" : "Fill with the grounded draft"),
          confirm: initial.filled ? { el: el0, fieldVal: heldRaw, replacement: initial.text } : undefined,
          onClick: tb => {
            void (async () => {
              const offer = openAnswer();
              if (!offer.filled || (offer.source !== "stored" && offer.source !== "grounded_draft")) {
                pendingReplace.delete(tb);
                toast(offer.reason || OPEN_ANSWER_HOLD);
                return;
              }
              const text = offer.text;
              const liveVal = rawText(ref);
              const overwrite = sameReplace(tb, el0, liveVal, text);
              pendingReplace.delete(tb);
              const res = insertDraft(ref, text, { overwrite });
              if (!res.filled && res.reason === "has_value" && !overwrite) {
                pendingReplace.set(tb, { el: el0, fieldVal: liveVal, replacement: text });
                patchText(tb, "Replace the field's text");
                toast(`"${preview(label)}" already has text. Click again to replace it.`);
                return;
              }
              patchText(tb, baseText);
              if (!res.filled) {
                toast(`Couldn't insert: ${whyNot(res)}`);
                return;
              }
              const from = offer.source === "stored" ? "a saved answer" : "a grounded draft";
              try {
                await navigator.clipboard.writeText(text);
                toast(`Filled "${preview(label)}" from ${from} (yellow: review before submit). Copied.`);
              } catch {
                toast(`Filled "${preview(label)}" from ${from} (yellow: review before submit). Copy failed.`);
              }
              void scheduleScan();
            })();
          },
        });
      }
      if (classify(ref.info) !== "secret") {
        actions.push({
          key: "save",
          cls: "s",
          text: "Save",
          title: `Save the answer in "${preview(label)}". This does not save the rest of the page.`,
          onClick: () => { void saveOne(ref); },
        });
      }
      if (reconcileRowContent(li, parts, actions)) {
        lostInnerFocus = true;
        focusedRow = li;
      }
      return;
    }
    if (r.kind === "manual") {
      const { q } = r;
      setRowData(li, q.label, typeof q.ordinal === "number" ? String(q.ordinal) : null);
      const ref = refForQuestion(q);
      const actions: RowActionSpec[] = ref && classify(ref.info) !== "secret"
        ? [{
          key: "save",
          cls: "s",
          text: "Save",
          title: `Save the answer in "${preview(q.label)}". This does not save the rest of the page.`,
          onClick: () => { void saveOne(ref); },
        }]
        : [];
      if (reconcileRowContent(li, [
        ["q", "div", "q", q.label],
        ["chip", "span", "chip", "By hand"],
        ["why", "div", "why", q.note],
      ], actions)) {
        lostInnerFocus = true;
        focusedRow = li;
      }
      return;
    }
    setRowData(li, null, null);
    if (reconcileRowContent(li, [
      ["q", "div", "q", r.label],
      ["chip", "span", "chip", "On the page"],
      ["why", "div", "why", UNDRAFTED_NOTE],
    ], [])) {
      lostInnerFocus = true;
      focusedRow = li;
    }
  };

  const res = reconcileKeyedChildren(listEl, rows, {
    keyOf: r => r.key,
    create: r => {
      const li = document.createElement("li");
      patchRow(li, r);
      return li;
    },
    update: patchRow,
  });

  if (res.lostFocus || lostInnerFocus) {
    const row = focusedRow as HTMLElement | null;
    restorePanelFocus(
      row?.querySelector<HTMLElement>("button:not(:disabled)"),
      listEl.querySelector<HTMLElement>("button:not(:disabled)"),
      listWrap?.querySelector<HTMLElement>("summary"),
      panelH?.minimize,
    );
  }
}

/** The relevance card: its summary shows the score, and opens to the skills the posting asks for and the ones it names that are not saved. */
function showRelevance(rel: RelevanceResult | undefined): void {
  if (!relEl) return;
  if (!rel) {
    const hadFocus = hasFocusWithin(relEl);
    setHidden(relEl, true);
    relOverflow?.sync();
    disconnectRelOverflow();
    if (hadFocus) restorePanelFocus(panelH?.fill, panelH?.minimize);
    return;
  }
  patchCardSummary(relEl, "Fit: " + rel.fitLabel, scorePillText(rel), scoreTone(rel.score));
  const list = ensureChild(relEl, ":scope > ul.u", () => {
    const u = document.createElement("ul");
    u.className = "u";
    return u;
  });
  const lines: Array<{ key: string; text: string; cls: string }> = [];
  if (rel.matchedSkills.length > 0) lines.push({ key: "matched", text: "Skills: " + rel.matchedSkills.slice(0, 5).join(", "), cls: "" });
  if (rel.missingSkills.length > 0) lines.push({ key: "missing", text: "JD mentions: " + rel.missingSkills.slice(0, 4).join(", "), cls: "" });
  if (rel.dealbreakers.length > 0) lines.push({ key: "dealbreakers", text: "Dealbreakers: " + rel.dealbreakers.join("; "), cls: "bad" });
  reconcileKeyedChildren(list, lines, {
    keyOf: l => l.key,
    create: l => {
      const li = document.createElement("li");
      if (l.cls) li.className = l.cls;
      li.textContent = l.text;
      return li;
    },
    update: (li, l) => {
      patchAttr(li, "class", l.cls || null);
      patchText(li, l.text);
    },
  });
  // The board's attribution note (posting.SourceOf) closes the card when the reading has one.
  const sourceNote = sourceNoteOf(rel);
  const noteEl = relEl.querySelector<HTMLElement>(":scope > p.why[role=note]");
  if (!sourceNote) noteEl?.remove();
  else if (noteEl) patchText(noteEl, sourceNote);
  else relEl.append(renderSourceAttributionElement(document, sourceNote, "why"));
  setHidden(relEl, false);
  if (relOverflowTarget !== list) {
    disconnectRelOverflow();
    relOverflow = observeOverflowTabindex(list, "Job relevance details");
    relOverflowTarget = list;
  } else {
    relOverflow?.sync();
  }
}

let signInPillH: SignInPillHandle | null = null;
let signInPillState: SignInPillState | null = null;
let signInDismissedHref: string | null = null;
let signInCheckSeq = 0;

function removeSignInPill(): void {
  const had = signInPillH !== null;
  if (signInPillH) {
    signInPillH.el.remove();
    signInPillH = null;
  }
  signInPillState = null;
  if (had) destroyIdleUi();
}

async function runSignInAction(): Promise<void> {
  if (!signInPillH || !signInPillState) return;
  if (signInPillState.kind === "locked") {
    signInPillH.setNote("Open the Vani popup to unlock sign-in credentials.");
    return;
  }
  const match = detectLoginForm(document, location.href);
  if (!match) {
    removeSignInPill();
    return;
  }
  signInPillH.setBusy(true);
  try {
    const r = await send<{ found?: boolean; username?: string; password?: string; error?: string; code?: string }>({ type: "credGet" });
    if (!signInPillH) return;
    if (r?.code === "vault_locked") {
      signInPillState = { kind: "locked" };
      signInPillH.setState(signInPillState);
      signInPillH.setNote("Open the Vani popup to unlock sign-in credentials.");
      return;
    }
    if (r?.found === true && typeof r.username === "string" && typeof r.password === "string") {
      const filled = fillLoginForm(match, { username: r.username, password: r.password });
      signInPillH.setNote(filled.filledCount > 0 ? "Filled sign-in fields. Review and sign in." : "Could not write to sign-in fields.");
      return;
    }
    if (r?.code === "unreachable") {
      signInPillH.setNote(r.error ? r.error : "Vani Apply Mac app is unreachable.");
      return;
    }
    signInPillH.setNote(r?.error ? r.error : "No saved sign-in credential for this site.");
  } catch {
    signInPillH?.setNote("Could not reach Vani background worker.");
  } finally {
    signInPillH?.setBusy(false);
  }
}

async function syncSignInPill(disabled: boolean): Promise<void> {
  const href = location.href;
  if (disabled || signInDismissedHref === href) {
    removeSignInPill();
    return;
  }
  const match = detectLoginForm(document, href);
  if (!match) {
    removeSignInPill();
    return;
  }
  const seq = ++signInCheckSeq;
  let r: { state?: string; username?: string } | undefined;
  try {
    r = await send<{ state?: string; username?: string }>({ type: "credCheckOrigin" });
  } catch {
    return;
  }
  if (seq !== signInCheckSeq || location.href !== href || signInDismissedHref === href) return;
  let next: SignInPillState | null = null;
  if (r?.state === "ready") {
    next = { kind: "ready", ...(typeof r.username === "string" && r.username !== "" ? { username: r.username } : {}) };
  } else if (r?.state === "locked") {
    next = { kind: "locked" };
  }
  if (!next) {
    removeSignInPill();
    return;
  }
  signInPillState = next;
  if (signInPillH?.el.isConnected) {
    signInPillH.setState(next);
    return;
  }
  const u = getUi();
  const h = signInPill(document, {
    state: next,
    onAction: () => { void runSignInAction(); },
    onClose: () => {
      signInDismissedHref = location.href;
      removeSignInPill();
    },
  });
  signInPillH = h;
  u.dock.append(h.el);
}

/** Retries of a scan left for after a fill, and the wait between them: a fill that never settles must not leave a timer running for ever. */
let scanRetries = 0;
let scanDeferred: ReturnType<typeof setTimeout> | undefined;
const SCAN_RETRY_MS = 150;
const MAX_SCAN_RETRIES = 200;

async function scheduleScan(opts?: { liveInput?: boolean }): Promise<void> {
  // A fill is writing: each field it fills fires input events that would rescan and redraw the panel under it. One scan runs once it has settled.
  if (fillClaimHeld()) {
    if (scanDeferred === undefined && scanRetries < MAX_SCAN_RETRIES) {
      scanRetries++;
      scanDeferred = setTimeout(() => { scanDeferred = undefined; void scheduleScan(opts); }, SCAN_RETRY_MS);
    }
    return;
  }
  scanRetries = 0;
  const { reply: s, bankUnreadable } = await scanRead(true, opts);
  void syncSignInPill(s.disabled);
  const c = s.coverage;
  // relevance is present only for a posting read from this page (scan()); the score bar is home.ts's looksLikeJob's.
  const isJobPage = s.portal?.isJobBoard || (s.relevance !== undefined && s.relevance.score > 0);
  const note = noticeOf(s.repeatApply, s.formNote);
  if (s.disabled || (!isJobPage && (!c || c.found < MIN_FORM_FIELDS) && !(s.portal?.isATS && note))) {
    // An in-app navigation away from a posting: its score must not stay on a panel left open.
    showRelevance(undefined);
    showRepeat(undefined, location.href);
    return;
  }
  // The owner closed the panel: nothing of it is drawn again until the route changes or Vani is asked for (popup, shortcut, Fill).
  if (panelDismissed) { showRepeat(undefined, location.href); return; }
  ensurePanel();
  const h = panelH;
  if (!h) return;
  if (bankUnreadable) renderBankUnreadable();
  else if (c && c.found >= MIN_FORM_FIELDS) renderUnknown(c);
  if (listWrap && !helpBusy && !reviewOpen && listForced === null) {
    listWrap.open = bankUnreadable || !!c && (c.unknown > 0 || c.manual > 0 || (Array.isArray(c.held) && c.held.length > 0));
  }
  syncList();

  portalBadge = s.portal && s.portal.id !== "general"
    ? { text: s.portal.badge + (s.portal.stepInfo ? " " + s.portal.stepInfo.currentStep + "/" + s.portal.stepInfo.totalSteps : ""), tone: "muted" }
    : null;
  syncBadge();

  showRelevance(s.relevance);
  showRepeat(note, location.href);

  if (s.audit && s.audit.missedCount > 0) renderMissed(s.audit);
  else clearMissed();

  multiStepAvailable = Boolean(s.portal?.isMultiStep || hasDeterministicAdvanceControl(document));
  syncMultiStepUi();

  // The board card (Scrape, and Stop while a crawl runs) is there on a job board or a page with job listings.
  if (h.board) {
    const isBoard = s.portal?.isJobBoard || document.querySelectorAll(
      "a[href*='/jobs/'], a[href*='/job/'], a[href*='/careers/'], a[href*='/positions/'], .ashby-job-posting-brief, [class*='job-card'], [class*='job-post'], tr.job-post, .opening, .posting"
    ).length >= 2;
    setHidden(h.board.el, !(isBoard && !unreadSite(location.hostname)));
  }

  // Show the explicit Next step action only on non-final steps with one unambiguous advance control
  // and no auth/CAPTCHA gate. Final Submit pages never offer Next step.
  const scanRoots = lastRefs.length > 0
    ? Array.from(new Set([document as ParentNode, ...lastRefs.map(r => r.els[0]?.ownerDocument).filter((d): d is Document => !!d)]))
    : [document as ParentNode];
  const authGate = hasAuthOrCaptchaGate(scanRoots);
  const finals = finalLabels(scanRoots);
  const advances = finals.length === 0 && !authGate ? advanceLabels(scanRoots) : [];
  h.setAdvance(!authGate && finals.length === 0 && advances.length === 1);

  if (Date.now() >= heldUntil && !statusMain.startsWith("Filled") && !statusMain.startsWith("Saved")) {
    if (authGate) setStatus("Sign-in or verification required. Complete it manually.");
    else if (bankUnreadable) setStatus(BANK_UNREADABLE);
    else if (c && c.found >= MIN_FORM_FIELDS) setStatus(coverageLine(c));
    else if (isJobPage) setStatus(s.relevance ? s.relevance.fitLabel : "Job page");
  }
}

/** The repeat-apply note, as a notice card that stays closed on a page the owner dismissed it for (repeatapply.ts holds the behaviour). */
const repeatNote = createRepeatNote(document, notices);

function showRepeat(note: { text: string } | undefined, page: string): void {
  repeatNote.show(note, page);
}

// --- mark Applied ---------------------------------------------------------------------
// After a final Submit on a page Vani tracks as a job, ask whether to mark it
// Applied in the Jobs tab. It only asks: the mark is written when you click, never
// before. A confirmation page is a new document, so the question can also appear
// there (the background holds it for the tab). A form in a frame asks the top
// frame to show the question and shows it itself only if the top frame cannot.
// Posting text goes into the bar as text, never as markup.

let applied: AppliedFlow | null = null;

function offerText(o: Parameters<typeof offerSubject>[0]): string {
  return "Did your application go through? Mark " + offerSubject(o) + " as applied in Vani?";
}

/** The offer is a notice card: it works with no panel, and each state replaces the card. */
const appliedUi: AppliedUi = {
  offer(o) {
    putNotice("applied", noticeCard(offerText(o), [
      { label: "Mark applied", primary: true, onClick: () => { void applied?.accept(); } },
      { label: "Not now", onClick: () => { void applied?.dismiss(); } },
    ]));
  },
  working() {
    if (notices.has("applied")) putNotice("applied", noticeCard("Marking as applied..."));
  },
  done(o) {
    putNotice("applied", noticeCard("Marked " + offerSubject(o) + " as applied.", [
      { label: "Dismiss", onClick: () => appliedUi.hide() },
    ]));
  },
  failed(_o, message) {
    putNotice("applied", noticeCard("Could not mark it applied: " + preview(message, 160), [
      { label: "Try again", primary: true, onClick: () => { void applied?.accept(); } },
      { label: "Not now", onClick: () => { void applied?.dismiss(); } },
    ]));
  },
  hide() {
    putNotice("applied", null);
  },
};

// --- field tooltips -------------------------------------------------------------

const TIP_HIDE_DELAY_MS = 150;
let tipEl: HTMLElement | null = null;
let tipTarget: HTMLElement | null = null;
let tipHovered = false;
let tipHideTimer: ReturnType<typeof setTimeout> | undefined;
let tipDismissedTarget: HTMLElement | null = null;
let fieldDescEl: HTMLElement | null = null;
let fieldDescDoc: Document | null = null;
let describedTarget: HTMLElement | null = null;

function linkFieldDescription(target: HTMLElement, text: string): void {
  if (describedTarget && describedTarget !== target) {
    stripFieldDescToken(describedTarget);
  }
  const doc = target.ownerDocument ?? document;
  if (fieldDescEl && fieldDescDoc !== doc) {
    fieldDescEl.remove();
    fieldDescEl = null;
    fieldDescDoc = null;
  }
  if (!fieldDescEl || !fieldDescEl.isConnected) {
    const existing = doc.getElementById?.(FIELD_DESC_ID);
    if (existing) {
      fieldDescEl = existing;
    } else {
      const span = doc.createElement("span");
      span.setAttribute("id", FIELD_DESC_ID);
      span.setAttribute("hidden", "");
      (doc.body ?? doc.documentElement).append(span);
      fieldDescEl = span;
    }
    fieldDescDoc = doc;
  }
  fieldDescEl.textContent = clip(text);
  const existing = target.getAttribute("aria-describedby") ?? "";
  const tokens = existing.trim() ? existing.trim().split(/\s+/) : [];
  if (!tokens.includes(FIELD_DESC_ID)) {
    tokens.push(FIELD_DESC_ID);
    target.setAttribute("aria-describedby", tokens.join(" "));
  }
  describedTarget = target;
}

function clearFieldDescription(): void {
  if (describedTarget) {
    stripFieldDescToken(describedTarget);
    describedTarget = null;
  }
  if (fieldDescEl) fieldDescEl.textContent = "";
}

function removeFieldDescription(): void {
  clearFieldDescription();
  fieldDescEl?.remove();
  fieldDescEl = null;
  fieldDescDoc = null;
}

function cancelHideTooltip(): void {
  if (tipHideTimer !== undefined) {
    clearTimeout(tipHideTimer);
    tipHideTimer = undefined;
  }
}

function scheduleHideTooltip(): void {
  cancelHideTooltip();
  tipHideTimer = setTimeout(() => {
    tipHideTimer = undefined;
    if (!tipHovered) hideFieldTooltip();
  }, TIP_HIDE_DELAY_MS);
}

function announceFieldStatus(target: HTMLElement): void {
  const fillType = target.getAttribute("data-vani-fill");
  const why = target.getAttribute("data-vani-why");
  if (!fillType || !why) return;
  const label = fillType === "ok" ? "Confident" : "Review";
  const text = label + ": " + why;
  getUi().announce(text);
  linkFieldDescription(target, text);
  fieldAnnounced = true;
}

function clearFieldAnnouncement(): void {
  fieldAnnounced = false;
  clearFieldDescription();
  ui?.announce("");
  destroyIdleUi();
}

function showFieldTooltip(target: HTMLElement, onFocus = false): void {
  const fillType = target.getAttribute("data-vani-fill");
  const why = target.getAttribute("data-vani-why");
  if (!fillType || !why) return;
  hideFieldTooltip(true);
  const u = getUi();
  const tone: BadgeTone = fillType === "ok" ? "ok" : "rev";
  tipEl = tooltip(document, fillType === "ok" ? "Confident" : "Review", why, tone);
  tipTarget = target;
  tipEl.addEventListener("pointerenter", () => {
    tipHovered = true;
    cancelHideTooltip();
  });
  tipEl.addEventListener("pointerleave", () => {
    tipHovered = false;
    if (!tipTarget?.contains(tipTarget.ownerDocument.activeElement)) scheduleHideTooltip();
  });
  u.overlay.append(tipEl);
  u.placeTip(0, 0);
  const measured = tipEl.getBoundingClientRect();
  const rect = frameRectInWindow(target, window);
  const { left, top, overlaps } = computeTipPosition(
    rect,
    { width: measured.width, height: measured.height },
    { width: window.innerWidth, height: window.innerHeight },
  );
  if (onFocus && overlaps) {
    hideFieldTooltip(true);
    return;
  }
  u.placeTip(left, top);
}

function hideFieldTooltip(replacing = false): void {
  cancelHideTooltip();
  tipHovered = false;
  tipTarget = null;
  if (!tipEl) return;
  tipEl.remove();
  tipEl = null;
  if (!replacing) destroyIdleUi();
}

const tooltipDocs = new WeakSet<Document>();
/** Hover, focus and Escape handling for filled fields, attached once per same-origin Document (the top page and each wired frame). */
function wireTooltips(doc: Document): void {
  if (tooltipDocs.has(doc)) return;
  tooltipDocs.add(doc);
  doc.addEventListener("pointerover", (e: PointerEvent) => {
    const target = (e.target as HTMLElement | null)?.closest?.("[data-vani-fill]") as HTMLElement | null;
    if (!target || target === tipDismissedTarget) return;
    cancelHideTooltip();
    if (tipTarget === target && tipEl) return;
    showFieldTooltip(target);
  }, true);
  doc.addEventListener("pointerout", (e: PointerEvent) => {
    const target = (e.target as HTMLElement | null)?.closest?.("[data-vani-fill]") as HTMLElement | null;
    if (!target) return;
    const related = (e.relatedTarget as HTMLElement | null)?.closest?.("[data-vani-fill]") as HTMLElement | null;
    if (related === target) return;
    if (tipDismissedTarget === target && !target.contains(doc.activeElement)) {
      tipDismissedTarget = null;
    }
    if (tipTarget === target && !target.contains(doc.activeElement)) {
      scheduleHideTooltip();
    }
  }, true);
  doc.addEventListener("focusin", (e: FocusEvent) => {
    const target = (e.target as HTMLElement | null)?.closest?.("[data-vani-fill]") as HTMLElement | null;
    if (!target || target === tipDismissedTarget) return;
    cancelHideTooltip();
    if (!(tipTarget === target && tipEl)) showFieldTooltip(target, true);
    announceFieldStatus(target);
  }, true);
  doc.addEventListener("focusout", (e: FocusEvent) => {
    const target = (e.target as HTMLElement | null)?.closest?.("[data-vani-fill]") as HTMLElement | null;
    if (!target) {
      if (tipTarget && e.target === tipTarget && !tipHovered) hideFieldTooltip();
      if (describedTarget && e.target === describedTarget) clearFieldAnnouncement();
      return;
    }
    const related = (e.relatedTarget as HTMLElement | null)?.closest?.("[data-vani-fill]") as HTMLElement | null;
    if (related === target) return;
    if (tipDismissedTarget === target) tipDismissedTarget = null;
    clearFieldAnnouncement();
    if (tipTarget === target && !tipHovered) hideFieldTooltip();
  }, true);
  doc.addEventListener("keydown", (e: KeyboardEvent) => {
    if (e.key !== "Escape" || !tipEl) return;
    tipDismissedTarget = tipTarget;
    hideFieldTooltip();
    clearFieldAnnouncement();
    e.stopPropagation();
  }, true);
  const dismissOnMove = (): void => {
    if (tipEl) hideFieldTooltip();
  };
  doc.addEventListener("scroll", dismissOnMove, { capture: true, passive: true });
  doc.defaultView?.addEventListener("resize", dismissOnMove, { passive: true });
}

// Real-time reactivity as user types or selects options in form controls
let liveInputTimer: ReturnType<typeof setTimeout> | undefined;
function onLiveInput(ev?: Event): void {
  // Only a trusted user edit outside an active fill lifts this frame's unconfirmed lock and asks the background to clear its record (#195).
  // Typing in Vani's own panel is not an edit of the application (#159).
  // A document capture listener sees an event from inside the closed shadow root retargeted to its host.
  const target = ev?.target;
  if (ui && target === ui.host) return;
  const isNode = typeof Node !== "undefined" ? target instanceof Node : !!(target && typeof target === "object" && "nodeType" in target);
  const fromPanel = isNode && (
    !!panelH?.el?.contains?.(target as Node)
    || !!extraEl?.contains?.(target as Node)
    || !!ui?.host?.contains?.(target as Node)
  );
  if (fromPanel) return;
  const userEdit = ev?.isTrusted === true && !fillClaimHeld() && !fillWriting() && !fillActing();
  if (userEdit) {
    noteDraftUserEdit(target);
    if (submitUnconfirmed) {
      clearSubmitUnconfirmed();
      void send({ type: "submitClear" }).catch(() => undefined);
    }
  }
  clearTimeout(liveInputTimer);
  liveInputTimer = setTimeout(() => { void scheduleScan({ liveInput: true }); }, 300);
}

const wiredDocs = new WeakSet<Document>();
/** Attach parent-owned listeners once per discovered same-origin Document. */
function wireDocument(doc: Document): void {
  if (wiredDocs.has(doc)) return;
  wiredDocs.add(doc);
  watchUploads(doc); // the owner's own uploads count as attached in the audit even when the page clears the input
  wireTooltips(doc);
  doc.addEventListener("input", onLiveInput, true);
  doc.addEventListener("change", onLiveInput, true);
  doc.addEventListener("focusin", trackHostFocus, true);
}

function wireDocuments(roots: readonly ParentNode[]): void {
  for (const r of roots) if (r.nodeType === 9) wireDocument(r as Document);
}
// --- build or choose a resume ---------------------------------------------------------
// After a Fill that left the resume box empty because no resume is chosen for this job,
// offer to build one (the agent runs `vani resume`) or choose a PDF. Only on a click; the
// PDF is then bound to the job and attached, outlined yellow. Text goes in as text.

/** The actions the offer last asked with, so a busy offer keeps its buttons (disabled) while it works. */
let resumeActions: readonly OfferAction[] = [];

const RESUME_BUTTONS: Record<OfferAction, { label: string; primary: boolean; run: () => void }> = {
  legacy: { label: "Reuse legacy resume", primary: true, run: () => { void resumeOffer.useLegacy(); } },
  recent: { label: "Attach my recent resume", primary: true, run: () => { void resumeOffer.useRecent(); } },
  build: { label: "Build and attach", primary: false, run: () => { void resumeOffer.build(); } },
  choose: { label: "Choose PDF...", primary: false, run: () => { void resumeOffer.choose(); } },
  retry: { label: "Retry", primary: true, run: () => { void resumeOffer.retry(); } },
  view: { label: "View resume", primary: true, run: () => { void resumeOffer.view(); } },
  dismiss: { label: "Not now", primary: false, run: () => resumeOffer.dismiss() },
};

/** The label of the "recent" / "legacy" button: names the file and when it was chosen. */
let resumeRecentLabel = RESUME_BUTTONS.recent.label;

function resumeCard(text: string, actions: readonly OfferAction[], disabled: boolean): HTMLElement {
  return noticeCard(text, actions.map(a => ({
    label: a === "recent" || a === "legacy" ? resumeRecentLabel : RESUME_BUTTONS[a].label,
    primary: RESUME_BUTTONS[a].primary,
    onClick: RESUME_BUTTONS[a].run,
    disabled,
    trusted: true,
  })));
}

let lastResumeBusy = "";

const resumeUi: OfferUi = {
  ask(text, actions, recentLabel) {
    lastResumeBusy = "";
    resumeActions = actions;
    if (recentLabel) resumeRecentLabel = recentLabel;
    putNotice("resume", resumeCard(text, actions, false));
    getUi().announce(text);
  },
  busy(text) {
    putNotice("resume", resumeCard(text, resumeActions, true));
    const base = text.replace(/\s+\d+\s*s$/, "");
    if (base && base !== lastResumeBusy) {
      lastResumeBusy = base;
      getUi().announce(text);
    }
  },
  done(text) {
    lastResumeBusy = "";
    putNotice("resume", noticeCard(text, [
      { label: "Dismiss", onClick: () => resumeUi.hide() },
    ]));
    getUi().announce(text);
  },
  hide() {
    lastResumeBusy = "";
    putNotice("resume", null);
  },
};

let resumeView: { back: HTMLDialogElement; url: string; modal: ModalController } | null = null;

/** Preview opened. The popup closes when Preview takes focus, so the confirmation stays on the page. The name is text, in a closed shadow the page cannot read. No page URL. */
function showResumeNote(name: string): void {
  putNotice("resumeNote", noticeCard("Opened " + name + " in Preview", [
    { label: "Dismiss", onClick: () => putNotice("resumeNote", null) },
  ]));
}

function closeResumeOverlay(): void {
  if (!resumeView) return;
  resumeView.modal.close();
}

/**
 * The PDF the page already holds, drawn in the overlay of the closed shadow root so the page cannot read it.
 * Used only when Preview did not open. Clicks inside the shadow are not treated as clicks
 * on the host: a closed shadow retargets those, so only the backdrop and Close dismiss it.
 */
function showResumeOverlay(name: string, bytes: Uint8Array): void {
  closeResumeOverlay();
  const u = getUi();
  const url = URL.createObjectURL(new Blob([bytes.slice()], { type: "application/pdf" }));
  const back = document.createElement("dialog");
  back.className = "rv-back";
  const box = document.createElement("div");
  box.className = "card rv-box";
  const bar = document.createElement("div");
  bar.className = "rv-bar";
  const title = document.createElement("h3");
  title.id = "vani-rv-title";
  title.className = "card-title";
  title.textContent = name;
  back.setAttribute("aria-labelledby", title.id);
  const close = btn("s", "Close");
  close.addEventListener("click", () => closeResumeOverlay());
  bar.append(title, close);
  const note = document.createElement("p");
  note.className = "card-note";
  note.textContent = "If the preview is blank, this page blocked it. View resume in the Vani Apply popup opens it in Preview.";
  const pdfLabel = `Resume preview: ${name}`;
  const pdf = document.createElement("embed");
  pdf.className = "rv-pdf";
  pdf.setAttribute("type", "application/pdf");
  pdf.setAttribute("src", url);
  pdf.setAttribute("title", pdfLabel);
  pdf.setAttribute("aria-label", pdfLabel);
  box.append(bar, note, pdf);
  back.append(box);
  u.overlay.append(back);
  const modal = createModalController(back, {
    captureEscape: true,
    fallbackFocus: () =>
      ui?.notices.querySelector<HTMLElement>("button:not([disabled])")
      ?? panelH?.minimize
      ?? panelH?.close
      ?? ui?.dock.querySelector<HTMLElement>("button:not([disabled])")
      ?? null,
    onClose: () => {
      URL.revokeObjectURL(url);
      back.remove();
      if (resumeView?.back === back) resumeView = null;
      destroyIdleUi();
    },
  });
  resumeView = { back, url, modal };
  modal.open({ initialFocus: close });
}

/** A file input clicked from the button press (a user gesture), resolved on its choice or Cancel. */
function pickPdf(): Promise<PickedFile | null> {
  return new Promise(resolve => {
    let resolved = false;
    const finish = (result: PickedFile | null) => {
      if (resolved) return;
      resolved = true;
      window.removeEventListener("focus", onWindowFocus);
      resolve(result);
    };

    const input = document.createElement("input");
    input.type = "file";
    input.accept = "application/pdf,.pdf";
    input.addEventListener("change", async () => {
      const f = input.files?.[0];
      if (!f) { finish(null); return; }
      // A file over the cap is never read.
      if (f.size > MAX_RESUME_BYTES) { finish({ name: f.name, size: f.size, bytes: null }); return; }
      try { finish({ name: f.name, size: f.size, bytes: new Uint8Array(await f.arrayBuffer()) }); } catch { finish(null); }
    }, { once: true });
    input.addEventListener("cancel", () => finish(null), { once: true });

    // Fallback for Safari < 17.4 where cancel event is not fired on file inputs
    const onWindowFocus = () => {
      setTimeout(() => {
        if (!resolved && (!input.files || input.files.length === 0)) {
          finish(null);
        }
      }, 500);
    };
    window.addEventListener("focus", onWindowFocus, { once: true });

    input.click();
  });
}

const sendResumeReuse = (type: "resumeUseRecent" | "resumeUseLegacy") => async (url: string) =>
  send<unknown>({ type, url }).then(parseResumeGet, () => parseResumeGet({ error: "the extension's background did not answer", code: "background" }));

const resumeOffer = createResumeOffer({
  ui: resumeUi,
  currentUrl: () => location.href,
  job: () => jobInfo(),
  find: async url => {
    try {
      const r = await send<{ key: string | null; ambiguous?: boolean } | { error: string } | undefined>({ type: "jobKey", url });
      if (r && typeof r === "object" && "error" in r && typeof r.error === "string") return { error: r.error };
      if (r && typeof r === "object" && "key" in r && (r.key === null || (typeof r.key === "string" && r.key !== ""))) {
        return r.ambiguous === true ? { key: null, ambiguous: true } : { key: r.key };
      }
      return { error: "no answer from the Vani Apply Mac app" };
    } catch (e) {
      return { error: e instanceof Error ? e.message : String(e) };
    }
  },
  build: async ({ kind, request }, onTick) => {
    const r = await runJob({
      start: () => send({ type: "jobStart", kind, request }),
      poll: id => send({ type: "jobPoll", job: id }),
      onTick,
    }, kind === "resumeJob" ? RESUME_KEYED_TIMEOUT_MS : RESUME_JOB_TIMEOUT_MS);
    return r.ok ? r.reply : { error: r.error, code: r.code };
  },
  pick: pickPdf,
  recent: async () => send<unknown>({ type: "resumeRecent" }).then(parseResumeRecent, () => null),
  useRecent: sendResumeReuse("resumeUseRecent"),
  legacy: async url => {
    const r = await send<unknown>({ type: "resumeLegacyInfo", url });
    // The Mac app being down is an error reply, not "no legacy resume": reject so the offer says it could not check.
    if (typeof r === "object" && r !== null && typeof (r as { error?: unknown }).error === "string") throw new Error((r as { error: string }).error);
    return parseResumeRecent(r);
  },
  useLegacy: sendResumeReuse("resumeUseLegacy"),
  save: async (url, name, pdf) => {
    const r = await send<{ ok?: boolean; error?: string } | undefined>({ type: "resumePut", url, name, pdf });
    return r?.error ? { error: r.error } : {};
  },
  open: r => openHeldResume(
    r,
    msg => send(msg),
    { close: closeResumeOverlay, show: showResumeOverlay },
  ),
  attach: async (r): Promise<AttachResumeReply> => {
    const localRefs = scanDoc().refs.filter(x => x.info.kind === "file" && isResumeField(x.info));
    if (localRefs.length > 0) {
      return { outcomes: await fillAll(localRefs, emptyBank(), location.hostname, { resume: async () => r, overwrite: true }) };
    }
    // If not found in current frame, route across frames via background
    try {
      const res = await send<AttachResumeReply | undefined>({
        type: "attachResume",
        name: r.name,
        pdf: toBase64(r.bytes),
        pickedAt: r.pickedAt,
      });
      if (res && typeof res === "object") {
        return {
          outcomes: Array.isArray(res.outcomes) ? res.outcomes : [],
          ...(Array.isArray(res.transportFailed) && res.transportFailed.length > 0 ? { transportFailed: res.transportFailed } : {}),
          ...(Array.isArray(res.timedOut) && res.timedOut.length > 0 ? { timedOut: res.timedOut } : {}),
          ...(Array.isArray(res.replyFailed) && res.replyFailed.length > 0 ? { replyFailed: res.replyFailed } : {}),
          ...(Array.isArray(res.busy) && res.busy.length > 0 ? { busy: res.busy } : {}),
          ...(Array.isArray(res.failed) && res.failed.length > 0 ? { failed: res.failed } : {}),
          ...(typeof res.error === "string" && res.error ? { error: res.error } : {}),
        };
      }
      return { outcomes: [], error: "no reply" };
    } catch {
      return { outcomes: [], transportFailed: [-1] };
    }
  },
});

// --- wiring -------------------------------------------------------------------

let submitUnconfirmed = false;
let submitUnconfirmedUrl: string | null = null;
let submitUnconfirmedExpires = 0;
let submitInFlight = false;
let advanceInFlight = false;

function setSubmitUnconfirmed(url: string, expires?: number): void {
  const maxExpires = Date.now() + SUBMIT_PENDING_TTL_MS;
  submitUnconfirmed = true;
  submitUnconfirmedUrl = url;
  submitUnconfirmedExpires = typeof expires === "number" && Number.isFinite(expires)
    ? Math.min(expires, maxExpires)
    : maxExpires;
}

function clearSubmitUnconfirmed(): void {
  submitUnconfirmed = false;
  submitUnconfirmedUrl = null;
  submitUnconfirmedExpires = 0;
}

function controlText(el: Element): string {
  const input = el as HTMLInputElement;
  return (el.textContent || input.value || el.getAttribute("aria-label") || "").replace(/\s+/g, " ").trim().slice(0, 80);
}

function isUsableControl(el: Element): boolean {
  if (ui?.host && (el === ui.host || ui.host.contains(el))) return false;
  if (typeof el.hasAttribute === "function" && el.hasAttribute("disabled")) return false;
  if (typeof el.getAttribute === "function" && el.getAttribute("aria-disabled") === "true") return false;
  if (isHiddenStatic(el)) return false;
  return true;
}

function navContextFor(el: Element, portal: PortalInfo | null, hasForm: boolean): NavButtonContext {
  return {
    type: el.getAttribute?.("type") ?? "",
    automationId: el.getAttribute?.("data-automation-id") ?? "",
    stepInfo: portal?.stepInfo,
    isMultiStep: portal?.isMultiStep,
    isATS: portal ? portal.isATS && !portal.isJobBoard : undefined,
    hasForm: hasForm || Boolean(el.closest?.("form")),
  };
}

function isFinalSubmitControl(label: string, el: Element, portal: PortalInfo | null, hasForm: boolean): boolean {
  return classifyNavButton(label, navContextFor(el, portal, hasForm)) === "final_submit";
}

function finalLabels(roots: readonly ParentNode[], portal: PortalInfo | null = null, hasForm = true): string[] {
  const out: string[] = [];
  for (const el of collectSubmitControls(roots)) {
    if (!isUsableControl(el)) continue;
    const label = controlText(el);
    if (isFinalSubmitControl(label, el, portal, hasForm)) out.push(label);
  }
  return out;
}

function advanceLabels(roots: readonly ParentNode[]): string[] {
  const out: string[] = [];
  for (const el of collectSubmitControls(roots)) {
    if (!isUsableControl(el)) continue;
    const label = controlText(el);
    if (isNotASubmit(label) && classifyNavButton(label) !== "final_submit") out.push(label);
  }
  return out;
}

/**
 * Explicit user-triggered single-step non-submit advance action.
 * Strictly separate from fill() and submitThisPage(): clicks at most one verified non-submit
 * control per explicit user click, never chains, and never clicks any final Submit control.
 */
async function advanceStep(): Promise<{ advanced: boolean; code?: string; detail?: string; label?: string }> {
  if (advanceInFlight || submitInFlight) {
    return { advanced: false, code: "busy", detail: "An action is already in progress." };
  }
  advanceInFlight = true;
  try {
    const scan = scanForm(document);
    const refs = scan.refs;
    const audit = auditForm(refs);
    const authOrCaptcha = hasAuthOrCaptchaGate(scan.roots);
    const finals = finalLabels(scan.roots);
    const advances = advanceLabels(scan.roots);
    const decision = decideAdvance({
      missed: audit.missedCount,
      advances,
      finals,
      writes: writesOf(refs),
      authOrCaptcha,
    });
    if (!decision.click) {
      toast(decision.detail);
      return { advanced: false, code: decision.code, detail: decision.detail };
    }
    const target = findSubmitTarget(
      scan.roots,
      decision.label,
      t => isNotASubmit(t) && classifyNavButton(t) !== "final_submit",
      el => (isUsableControl(el) ? controlText(el) : ""),
    );
    if (!target || !isUsableControl(target) || classifyNavButton(controlText(target)) === "final_submit") {
      const detail = "The step-advance control is no longer available.";
      toast(detail);
      return { advanced: false, code: "controls", detail };
    }
    target.click();
    // Re-check immediately in case the click synchronously swapped a same-URL SPA step.
    tracker?.checkStep();
    return { advanced: true, label: decision.label };
  } finally {
    advanceInFlight = false;
  }
}

function writesOf(refs: FieldRef[]): { label: string; held: boolean }[] {
  return evaluateWrites(refs);
}

async function coverGate(refs: FieldRef[]): Promise<"absent" | "attached" | "missing"> {
  if (requiredCoverRefs(refs).length === 0) return "absent";
  const got = await coverForThisJob();
  const expected = got.ok && got.hasPDF ? { name: got.name, size: got.bytes.length } : null;
  return evaluateCoverGate(refs, expected);
}

/** The explicit Submit this page action. Fill, Draft and scan do not call it, and it does not mark a job. */
async function submitThisPage(): Promise<{ sent: boolean; code?: string; detail?: string; empty?: boolean; noAttempt?: boolean }> {
  const heldByFill = (ref: FieldRef): boolean => {
    try { return writeStatus(ref.els[0], readRefValue(ref)) === "held"; } catch { return false; }
  };
  const matchByFill = (ref: FieldRef): FillMatch | undefined => fillMatch(ref.els[0]);
  const auditRowsFor = (refs: readonly FieldRef[], audit: FormAuditReport): FillReportRow[] =>
    rowsFromAudit(refs, audit, personalNow(), { held: heldByFill, match: matchByFill });
  const reportSubmit = (
    submit: SubmitReport,
    opts: { exit?: Exit; scan?: ScanStats; rows?: readonly FillReportRow[]; error?: FillReport["error"] } = {},
  ): void => {
    sendReport(() => buildFillReport({
      trigger: "submit",
      exit: opts.exit ?? "done",
      portal: portalId(),
      scan: opts.scan ?? lastStats,
      filled: 0,
      rows: opts.rows ?? [],
      submit,
      ...(opts.error ? { error: opts.error } : {}),
    }));
  };
  if (submitInFlight) {
    reportSubmit({ outcome: "blocked", gate: "pending" }, { exit: "busy" });
    return { sent: false, code: "pending", detail: "A submit is already in progress." };
  }
  stopPostFillGuard();
  submitInFlight = true;
  let observer: ReturnType<typeof observeSubmitConfirmation> | undefined;
  try {
    if (submitUnconfirmed && (
      (submitUnconfirmedUrl !== null && location.href !== submitUnconfirmedUrl)
      || Date.now() >= submitUnconfirmedExpires
    )) {
      clearSubmitUnconfirmed();
    }
    const startHref = location.href;
    const scan = scanDoc();
    const scanStats = statsOf(scan);
    const refs = scan.refs;
    const gate = detectChallengeGate(document, scan.roots);
    const audit = auditForm(refs, scan.roots, gate);
    const cover = await coverGate(refs);
    const portal = (() => { try { return detectPortal(document, location.href); } catch { return null; } })();
    const hasForm = refs.length > 0 || Boolean(document.querySelector?.("form"));
    const finals = finalLabels(scan.roots, portal, hasForm);
    const isFinalEl = (text: string, el: Element): boolean => isFinalSubmitControl(text, el, portal, hasForm);
    const decision = decideSubmit({
      armed: true,
      missed: audit.missedCount,
      errorBanners: audit.errorBanners,
      finals,
      writes: writesOf(refs),
      cover,
      unconfirmed: submitUnconfirmed,
      challenge: gate ? gate.description : false,
    });
    if (!decision.click) {
      if (decision.code === "challenge" && gate) {
        challengeHandoff.sync(gate, scan.roots);
      }
      // `noAttempt`: this frame has no submit control and began no attempt, the one reply the background may
      // read as a stale form flag. A "controls" abort after submitBegin never carries it.
      if (decision.code === "controls" && finals.length === 0 && refs.length === 0) {
        return { sent: false, code: "controls", detail: decision.detail, empty: true, noAttempt: true };
      }
      const withAudit = decision.code === "audit" || decision.code === "readback" || decision.code === "unconfirmed" || decision.code === "challenge";
      reportSubmit(
        { outcome: "blocked", gate: decision.code, controls: finals.length },
        { scan: scanStats, rows: withAudit ? auditRowsFor(refs, audit) : [] },
      );
      return { sent: false, code: decision.code, detail: decision.detail, ...(decision.code === "controls" ? { noAttempt: true } : {}) };
    }
    const target = findSubmitTarget(scan.roots, decision.label, isFinalEl, controlText);
    if (!target) {
      reportSubmit({ outcome: "blocked", gate: "controls", controls: 0 }, { scan: scanStats });
      return { sent: false, code: "controls", detail: "The submit control is no longer on the page.", noAttempt: true };
    }
    let began: { ok?: boolean; attemptId?: string; code?: string; detail?: string; expires?: number } | undefined;
    try {
      began = await send<{ ok?: boolean; attemptId?: string; code?: string; detail?: string; expires?: number }>({ type: "submitBegin", url: location.href });
    } catch { /* background unavailable; fall back to local guard */ }
    if (began && began.ok === false) {
      if (began.code === "unconfirmed") {
        setSubmitUnconfirmed(location.href, began.expires);
      }
      const gate: SubmitGateCode = began.code === "pending" ? "pending" : "unconfirmed";
      reportSubmit(
        { outcome: "blocked", gate, controls: 1 },
        { scan: scanStats, rows: gate === "unconfirmed" ? auditRowsFor(refs, audit) : [] },
      );
      return { sent: false, code: began.code ?? "unconfirmed", detail: began.detail ?? "The last submit was not confirmed, so it will not be submitted again." };
    }
    const attemptId = typeof began?.attemptId === "string" && began.attemptId.length > 0 ? began.attemptId : undefined;

    const releasePending = async (): Promise<void> => {
      if (began?.ok === true) {
        try { await send({ type: "submitClear", abort: true, ...(attemptId ? { attemptId } : {}) }); } catch { /* ignore */ }
      }
    };

    if (location.href !== startHref) {
      await releasePending();
      reportSubmit({ outcome: "aborted", gate: "controls", controls: 1 }, { scan: scanStats });
      return { sent: false, code: "controls", detail: "The page changed before submitting." };
    }
    if (!target.isConnected) {
      await releasePending();
      reportSubmit({ outcome: "aborted", gate: "controls", controls: 0 }, { scan: scanStats });
      return { sent: false, code: "controls", detail: "The submit control is no longer on the page." };
    }
    const freshScan = scanDoc();
    const freshStats = statsOf(freshScan);
    const freshGate = detectChallengeGate(document, freshScan.roots);
    const freshAudit = auditForm(freshScan.refs, freshScan.roots, freshGate);
    const freshPortal = (() => { try { return detectPortal(document, location.href); } catch { return null; } })();
    const freshHasForm = freshScan.refs.length > 0;
    const freshFinals = finalLabels(freshScan.roots, freshPortal, freshHasForm);
    const isFreshFinalEl = (text: string, el: Element): boolean => isFinalSubmitControl(text, el, freshPortal, freshHasForm);
    const freshDecision = decideSubmit({
      armed: true,
      missed: freshAudit.missedCount,
      errorBanners: freshAudit.errorBanners,
      finals: freshFinals,
      writes: writesOf(freshScan.refs),
      cover,
      unconfirmed: submitUnconfirmed,
      challenge: freshGate ? freshGate.description : false,
    });
    if (!freshDecision.click) {
      await releasePending();
      if (freshDecision.code === "challenge" && freshGate) {
        challengeHandoff.sync(freshGate, freshScan.roots);
      }
      const withAudit = freshDecision.code === "audit" || freshDecision.code === "readback" || freshDecision.code === "unconfirmed" || freshDecision.code === "challenge";
      reportSubmit(
        { outcome: "aborted", gate: freshDecision.code, controls: freshFinals.length },
        { scan: freshStats, rows: withAudit ? auditRowsFor(freshScan.refs, freshAudit) : [] },
      );
      return { sent: false, code: freshDecision.code, detail: freshDecision.detail };
    }
    const freshTarget = findSubmitTarget(freshScan.roots, freshDecision.label, isFreshFinalEl, controlText);
    if (!freshTarget || !freshTarget.isConnected) {
      await releasePending();
      reportSubmit({ outcome: "aborted", gate: "controls", controls: 0 }, { scan: freshStats });
      return { sent: false, code: "controls", detail: "The submit control is no longer on the page." };
    }

    const preBanners = new Set((freshAudit.errorBanners ?? []).map(b => b.toLowerCase()));
    const preMissed = freshAudit.missedCount;
    const preStep = detectPortal(document, startHref).stepInfo;

    // Attach the observers before the click so only post-click mutation deltas on the clicked control's document
    // and its same-origin ancestors (plus SPA route transitions) count, bounded by CONFIRM_WAIT_MS.
    observer = observeSubmitConfirmation({
      docs: scopedSubmitDocuments(document, freshTarget),
      win: window,
      startHref,
      timeoutMs: CONFIRM_WAIT_MS,
    });
    const clickAt = Date.now();
    freshTarget.setAttribute("data-vani-suppress-applied", "1");
    try {
      freshTarget.click();
    } finally {
      freshTarget.removeAttribute("data-vani-suppress-applied");
    }
    // Observe only post-click mutation deltas on the clicked submit control's document and its ancestors
    // (plus SPA route transitions), bounded by CONFIRM_WAIT_MS so the background's submitPage wait outlasts it.
    const confirmResult = await observer.wait();
    const confirmMs = Math.max(0, Date.now() - clickAt);
    if (confirmResult.confirmed) {
      clearSubmitUnconfirmed();
      reportSubmit(
        { outcome: "confirmed", controls: freshFinals.length, confirmVia: confirmResult.via, confirmMs },
        { scan: freshStats },
      );
      // The background turns the confirmation into the Applied offer (notifyAppliedAfterConfirm); the top frame shows it.
      try {
        await send({
          type: "submitConfirm",
          url: location.href,
          ...(attemptId ? { attemptId } : {}),
        });
      } catch { /* ignore */ }
      if (window.top === window) void applied?.resume();
      return { sent: true };
    }
    setSubmitUnconfirmed(location.href);
    const postScan = scanDoc({ fresh: true });
    const postAudit = auditForm(postScan.refs, postScan.roots);
    const postStep = detectPortal(document, location.href).stepInfo;
    const postBanners = postAudit.errorBanners ?? [];
    const newBanners = postBanners.filter(b => !preBanners.has(b.toLowerCase()));
    const missedIncreased = postAudit.missedCount > preMissed;
    const stepStalled = Boolean(
      preStep && postStep &&
      preStep.currentStep === postStep.currentStep &&
      preStep.totalSteps === postStep.totalSteps &&
      location.href === startHref,
    );
    const validationStall = newBanners.length > 0 || missedIncreased || stepStalled;
    reportSubmit(
      { outcome: "unconfirmed", controls: freshFinals.length, confirmVia: "none", confirmMs, postClickMissed: postAudit.missedCount },
      { exit: "timeout", scan: statsOf(postScan), rows: auditRowsFor(postScan.refs, postAudit) },
    );
    void send({
      type: "submitUnconfirmed",
      ...(attemptId ? { attemptId } : {}),
    }).catch(() => undefined);
    if (validationStall) {
      const detail = newBanners.length > 0
        ? `Validation stall: ${newBanners.length} new validation error banner${newBanners.length === 1 ? "" : "s"} appeared after clicking.`
        : missedIncreased
          ? `Validation stall: ${postAudit.missedCount} required field${postAudit.missedCount === 1 ? " is" : "s are"} now flagged after clicking.`
          : `Validation stall: step ${postStep!.currentStep} of ${postStep!.totalSteps} did not advance.`;
      return { sent: false, code: "validation_stall", detail };
    }
    return { sent: false, code: "unconfirmed", detail: "No confirmation is visible, so this page is not marked sent and will not be submitted again." };
  } catch (e) {
    reportSubmit(
      { outcome: "error" },
      { exit: "threw", error: errorOf(e, [...bankAnswerValues(lastBank), ...personalNow()]) },
    );
    throw e;
  } finally {
    observer?.stop();
    submitInFlight = false;
  }
}

if (!window.__vaniApply && !coveredByParent()) {
  window.__vaniApply = true;
  getScanCoordinator(document).acquire();
  tracker = createTracker({
    doc: document,
    host: location.hostname,
    // A scan's copy (under 2 s old) serves the commit timer's read; an explicit save reads the bank as it is now.
    getBank: fresh => (fresh ? bank() : scanBank()),
    send: async (fields, ctx) => {
      const key = applicationKey(location.href);
      const r = await send<CaptureReply | { error: string }>({ type: "capture", fields, ...(key ? { postingKey: key } : {}), ...(ctx?.final && learnableNow() ? { submitted: true } : {}) });
      bankMemo.invalidate(); // the scan that follows must see what was just saved
      if (r && "added" in r) return r;
      return r && typeof r.error === "string" ? { error: r.error } : null;
    },
    onDom: () => { void scheduleScan(); },
    onRoot: root => { if (root.nodeType === 9) wireDocument(root as Document); },
    onResult: r => announce(r),
    onSubmit: () => { stopPostFillGuard(); void applied?.submitted(); reportStep("submit"); },
    onStep: reason => {
      const isConfirmedTransition = reason === "route change" || reason === "step change";
      if (isConfirmedTransition) {
        stopPostFillGuard();
        panelDismissed = false; // a new page or step: a panel the owner closed may come back
        statusMain = "";
        heldUntil = 0;
        panelH?.setStatus("");
        lastFillReasons = new Map();
        if (submitUnconfirmed) void send({ type: "submitClear" }).catch(() => undefined);
        clearSubmitUnconfirmed();
        challengeHandoff.clear();
        if (reason === "route change") {
          resetUploadedFields();
          setUploadStep(tracker.stepSignature());
        } else {
          onStepUploadTransition(tracker.stepSignature());
        }
        resumeOffer.resetForRoute(location.href);
        void scheduleScan();
      } else if (reason === "hash change") {
        stopPostFillGuard();
        pruneUploadedFields();
      }
      stepWatcherCheck?.();
      reportStep("step", isConfirmedTransition);
    },
    onCorrection: noteCorrection,
    onLearned: fields => reportLearned(fields.map(info => ({ info }))),
  });
  setUploadStep(tracker.stepSignature());
  applied = createAppliedFlow({ send, ui: appliedUi, href: () => location.href });
  if (window.top === window) {
    void applied.resume();
    void send<{ flow?: MultiStepFlowRecord | null }>({ type: "flowStatus" }).then(r => {
      if (r?.flow) {
        applyFlowSync({
          type: "flowSync",
          active: true,
          flowId: r.flow.flowId,
          state: r.flow.state,
          stepCount: r.flow.stepCount,
          maxSteps: r.flow.maxSteps,
        });
      }
    }).catch(() => undefined);
  }
  // Every frame running this answers every message, an empty result included: the
  // popup asks each frame on its own and adds the answers up (frames.ts).
  const flow = applied;
  chrome.runtime.onMessage.addListener(contentListener({
    scan,
    fill,
    submitPage: () => submitThisPage(),
    checkConfirm: async meta => {
      if (meta?.expectedOrigin && location.origin !== meta.expectedOrigin) {
        return { confirmed: false, ...(meta.attemptId ? { attemptId: meta.attemptId } : {}) };
      }
      const res = await waitForSubmitConfirmation({ doc: document, win: window, href: () => location.href, timeoutMs: POST_REDIRECT_CONFIRM_WAIT_MS });
      return {
        confirmed: res.confirmed,
        ...(meta?.attemptId ? { attemptId: meta.attemptId } : {}),
      };
    },
    fillSettled: fillId => { void send({ type: "fillSettled", ...(fillId ? { fillId } : {}) }).catch(() => undefined); },
    fillHeartbeat: fillId => { void send({ type: "fillHeartbeat", ...(fillId ? { fillId } : {}) }).catch(() => undefined); },
    fillBusy: () => { sendReport(busyReport); toast(stillFillingNow()); },
    noFields: () => { sendReport(noFieldsReport); toast(NO_FIELDS_TEXT); },
    stillFilling: () => {
      if (!fillClaimHeld() && !panelFill.pending()) return false;
      toast(stillFillingNow());
      return true;
    },
    flowEvaluate: () => evaluateCurrentStep(),
    flowAdvance: msg => advanceCurrentStep(msg),
    flowSync: msg => applyFlowSync(msg),
    capture: () => capture("saved"),
    captureDiagnostic: (): DiagnosticCapturePayload => {
      const s = scanForm(document);
      const trace = lastFillReport && lastFillReport.href === location.href ? lastFillReport.report : undefined;
      return {
        version: 1,
        portal: portalId(),
        host: location.hostname.toLowerCase(),
        captured_at: new Date().toISOString(),
        html: prestripDocument(document),
        inventory: buildFieldInventory(s.refs, info => classify(info as FieldInfo)),
        ...(trace ? { trace } : {}),
      };
    },
    clearMarks: () => clearMarks(document),
    appliedShow: window.top === window ? () => flow.resume() : null,
    scrapeJobs: async () => {
      const crawler = await ensureCrawler();
      if (!crawler) return scrapeLoadFailure(location.hostname, location.href, document.title);
      return crawler.scrapeJobs(crawlerHost());
    },
    crawlToVani: async (saveSearch, mode, urls) => {
      if (window.top !== window) return { ok: false, error: "not top frame" };
      const loaded = getCrawlerBridge();
      if (!loaded) {
        if (mode === "status") return { ok: true, running: false, text: "" };
        if (mode === "stop") return { ok: true, stopped: false, text: "No crawl is running on this page." };
      }
      const crawler = loaded ?? await ensureCrawler();
      if (!crawler) return { ok: false, error: "Could not load the crawler on this page." };
      return crawler.crawlToVani(crawlerHost(), saveSearch, mode, urls);
    },
    // The popup's follow-up to a scan that did not wait: waits for the row of this page (joining the lookup the scan started,
    // or reading the one held; never a second lookup) and answers with the relevance as it stands. A page that moved on while
    // it waited gets none, so the popup never shows one page's row on another.
    getRelevance: async () => {
      const url = location.href;
      if (window.top === window && isLinkedInJobPage(document, location.href) && !getLinkedInDetailReader()) {
        await ensureCrawler({ auto: true });
        jobCache = null;
      }
      if (isReadableJob(jobInfo())) await requestVaniRow();
      const estimate = isReadableJob(jobInfo()) ? evaluateRelevance(jobInfo(), targetProfileFromBank(lastBank)) : undefined;
      return {
        url,
        relevance: location.href === url && estimate ? vaniRelevance(estimate) : undefined,
        job: jobInfo(),
        portal: lastPortal ?? detectPortal(document),
      };
    },
    jumpToMissed: idx => {
      const ref = lastRefs[idx];
      if (ref) jumpToField(ref);
    },
    draftField: (label, ordinal) => beginDraft(label, ordinal),
    insertTailored: (label, text, ordinal, overwrite) => {
      const picked = pickOrdinal(lastRefs.length, label, ordinal, i => labelOf(lastRefs[i]!));
      if (picked === "ambiguous") return { ok: false, error: DRAFT_FIELD_AMBIGUOUS };
      if (picked === "absent") return { ok: false, error: DRAFT_FIELD_ABSENT };
      const ref = lastRefs[picked];
      if (!ref) return { ok: false, error: DRAFT_FIELD_ABSENT };
      const res = insertDraft(ref, text, { overwrite: overwrite === true });
      if (!res.filled && res.reason === "has_value") return { ok: false, reason: "has_value" };
      if (!res.filled) return { ok: false, error: whyNot(res) };
      void scheduleScan();
      return { ok: true };
    },
    resumeNoted: name => showResumeNote(name),
    attachResume: async (name, pdf, pickedAt) => {
      const file = checkResumeFile(name, pdf);
      if ("error" in file) return { error: file.error };
      const bytes = file.bytes;
      const refs = scanDoc().refs.filter(x => x.info.kind === "file" && isResumeField(x.info));
      if (refs.length === 0) return { outcomes: [] };
      const outcomes = await fillAll(refs, emptyBank(), location.hostname, {
        resume: async () => ({ ok: true, name: file.name, bytes, pickedAt }),
        overwrite: true,
      });
      return { outcomes };
    },
  }));
  // The popup cannot list a cross-origin frame it may not script; this frame tells the background it is here.
  void send({ type: "frameReady" }).catch(() => undefined);
  wireDocument(document);
  getCrawlerBridge()?.attachUi(crawlerHost());

  void scheduleScan();
}

export const __tooltipTest = {
  wireTooltips,
  getUi: () => ui,
  putNotice: (key: string, card: HTMLElement | null) => notices.put(key, card),
  appliedUi,
  resumeUi,
  showResumeNote,
  destroyIdleUi,
};
