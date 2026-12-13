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
import { AI_ATTR, ANSWER_OF_ATTR, type FieldRef, fillActing, fillWriting, filledBy, forgetFill, readRefValue, scanForm, withReviewTags, writeStatus } from "./extract";
import { DRAFT_VALUE_ATTR, clearDraftUserEdit, evaluateCoverGate, evaluateWrites, noteDraftUserEdit, requiredCoverRefs } from "./readback";
import { type ChooseBudget, type FillOutcome, beginFill, clearMarks, createEmptyListCollector, fillAll, fillRef, insertDraft, filledElements, newFillDeadline, newPromptBudget, peekLazyOptions, realClick, undoCount, undoFill } from "./fill";
import { type EntryOps, type Swept, entriesCount, entriesLine, runEntries, sweepEmptyEntries, undoEntries } from "./entries";
import { MAX_CONTACT_ASKS, NOT_RUN_NOTE, createFillContacts, jarvisKeyOf, loadReviewContacts, readGet } from "./contacts";
import { bankAnswerValues, buildFillReport, createFillTelemetry, errorOf, initialIfFresh, learnableSubmit, personalValues, rowOf, rowsFromAudit } from "./fillreport";
import type { FillReport, FillReportRow, Trigger } from "./fillreportwire";
import { type Coverage, type PageQuestion, bucketOf, coverageLine, coverageOf, noteLines } from "./coverage";
import { type FlushResult, MIN_FORM_FIELDS, type Tracker, createTracker, flushNotice } from "./tracker";
import {
  UNDRAFTED_NOTE, type DraftOffer, choiceMatch, currentText, draftEnabled, draftOffer, suggest,
} from "./suggest";
import { isReadableJob, navigationHref, postingKey, readJobInfo, scheduleJobInfoRead } from "./jobinfo";
import type { JobInfo } from "./draft";
import { bankIdentifyingWords } from "./privacy";
import { classify } from "./classify";
import { BANK_FULL, hostDisabled } from "./bank";
import { type AppliedFlow, type AppliedUi, createAppliedFlow, isFinalSubmit as appliedFinal, offerSubject, pageKey, postingKey as applicationKey } from "./applied";
import { type FieldSuggestion, runJob } from "./suggestjob";
import type { CaptureReply, FillReply, ScanReply, PageToBackground } from "./messages";
import { FILL_BUSY, contentListener, fillClaimHeld, fillInvokedByHolder } from "./frames";
import { FILLING, NO_FIELDS_TEXT, type OwnFill, createFillPhase, createPanelFill, ownOf, replyOf, stillFilling, totalsOf, totalsText } from "./fillpanel";
import { unreadSite } from "./jobsites";
import { detectPortal, type PortalInfo } from "./portal";
import { evaluateRelevance, targetProfileFromBank, type RelevanceResult } from "./relevance";
import { type FindRow, applyVaniRow, withRowError } from "./jobrow";
import { noticeOf } from "./formnote";
import { createRepeatNote } from "./repeatapply";
import { type ModalController, createModalController } from "./modal";
import {
  computeTipPosition, fillShortcutLabel,
  type BadgeTone, type NoticeButton, type PanelHandle, type Pos, type Ui, badge, createNoticeStack, mountUi, noticeCard as pageNoticeCard, panel as buildPanel, section, setHidden, tooltip,
} from "./pageui";
import { auditForm, jumpToField, resetUploadedFields, watchUploads, type FormAuditReport } from "./formaudit";
import { templateTailoring, openAnswerFill, OPEN_ANSWER_HOLD } from "./tailor";
import { heldReview, matchField, whyNoMatch } from "./match";
import { parseCoverGet, type CoverFetch } from "./cover";
import { askWithin, budgetField } from "./nativewait";
import { CONFIRM_WAIT_MS, POST_REDIRECT_CONFIRM_WAIT_MS, SUBMIT_PENDING_TTL_MS, decideSubmit, observeSubmitConfirmation, waitForSubmitConfirmation } from "./submit";
import { collectSubmitControls, findSubmitTarget, frameRectInWindow, scopedSubmitDocuments } from "./iframes";
import { scorePillText, scoreTone } from "./scorepill";
import { MAX_RESUME_BYTES, RESUME_JOB_TIMEOUT_MS, RESUME_KEYED_TIMEOUT_MS, type ResumeFetch, checkResumeFile, isResumeField, openHeldResume, parseResumeGet, parseResumeRecent, toBase64 } from "./resume";
import { type OfferAction, type OfferUi, type PickedFile, createResumeOffer } from "./resumeoffer";
import { TYPEAHEAD_KEY, TYPE_CITY_KEY, emptyBank, type Match, parseTypeCity, parseTypeahead } from "./types";
import { PROVIDER_KEY, type Provider, parseProvider, reviewTitle } from "./provider";
import { createBankMemo } from "./bankcache";
import { QUIET_MS, carryMatches, createPausableClock, observeRoots, runRounds, waitForQuiet } from "./rounds";
import { type SimilarRequest, awaitsMeaning, emptyReport, matchAll, optionPicker, settleBySimilarity, similarLine } from "./similar";
import type { CapabilityName, VaniCapabilities } from "./capabilities";

const PANEL_LIST = 8;

async function ensureCapability<K extends CapabilityName>(cap: K): Promise<NonNullable<VaniCapabilities[K]> | null> {
  const loaded = window.__vaniCapabilities?.[cap];
  if (loaded) return loaded;
  try {
    await send<{ ok?: boolean; error?: string }>({ type: "ensureCapability", capability: cap });
  } catch {
    return window.__vaniCapabilities?.[cap] ?? null;
  }
  return window.__vaniCapabilities?.[cap] ?? null;
}

function collectFillReasons(outcomes: readonly FillOutcome[]): Map<string, string> {
  const m = new Map<string, string>();
  for (const o of outcomes) {
    if (!o.filled && o.reason) m.set(o.label, o.reason);
  }
  return m;
}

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

/** A scan, and whether its bank read failed: with no bank nothing was matched, so its unknown list is not a finding. */
async function scanRead(cached: boolean): Promise<{ reply: ScanReply; bankUnreadable: boolean }> {
  const b = await (cached ? scanBank() : bank());
  const s = scanForm(document);
  wireDocuments(s.roots);
  lastBank = b;
  lastRefs = s.refs;
  lastStats = statsOf(s);
  const matches = new Map<FieldRef, Match | null>();
  const job = cached ? jobInfoPassive() : jobInfo();
  const coverage = coverageOf(s.refs, b, location.hostname, { capped: s.capped, unread: s.unread }, matches, job.description.trim().length, whyNoMatch, applicationKey(location.href));
  lastScan = { refs: s.refs, matches, bank: b };
  // A field is "unknown" exactly when it was matched (not skipped) and nothing matched; without a bank nothing is matched, so ask bucketOf.
  lastUnknown = b
    ? s.refs.filter(r => matches.has(r) && matches.get(r) === null && !r.manual)
    : s.refs.filter(r => bucketOf(r.info, r.manual, b, location.hostname).bucket === "unknown");
  const audit = auditForm(s.refs);
  lastAudit = audit;
  const portal = detectPortal(document, location.href);
  lastPortal = portal;
  // Only a posting actually read from this page is rated: a score for an empty or half-rendered read would look like a verdict.
  const estimate = isReadableJob(job)
    ? evaluateRelevance({ title: job.title, company: job.company, description: job.description }, targetProfileFromBank(b))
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
    },
  };
}

/** Watches the page, and every open shadow root the last scan walked, for elements being added or removed (not attributes, which marks and widgets churn constantly). */
function observeDom(roots: readonly Node[]): (onChange: () => void) => () => void {
  return onChange => observeRoots(roots.length ? roots : [document], onChange);
}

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
/** The contact texts the last fill fetched, for scrubbing the labels of later reports. */
let lastContactTexts: string[] = [];

function portalId(): string {
  try { return detectPortal(document, location.href).id; } catch { return "other"; }
}

function personalNow(): string[] {
  return personalValues({ bank: lastBank, contacts: lastContactTexts });
}

/** Builds and sends one report. A host the owner turned off sends nothing; a builder that throws or a report that does not validate sends nothing. */
function sendReport(make: () => FillReport | null): void {
  try {
    if (lastBank && disabledHere(lastBank)) return;
    const report = make();
    if (!report) return;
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
    if (routeChange) return rowsReport(trigger, rowsFromAudit(lastRefs, lastAudit!, personalNow(), { held }));
    const s = scanForm(document);
    return rowsReport(trigger, rowsFromAudit(s.refs, auditForm(s.refs), personalNow(), { held }), statsOf(s));
  });
}

/**
 * Whether the form as it is at this flush could be submitted: the audit finds no invalid field and no empty required one.
 * Learn-on-submit is told "submitted" only then; a check that cannot run is not a yes.
 */
function learnableNow(): boolean {
  try { return learnableSubmit(auditForm(scanForm(document).refs)); } catch { return false; }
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
let corrections: FieldRef[] = [];
const correctedEls = new WeakSet<Element>();
let correctionTimer: ReturnType<typeof setTimeout> | undefined;

function flushCorrections(): void {
  clearTimeout(correctionTimer);
  correctionTimer = undefined;
  const refs = corrections;
  corrections = [];
  if (refs.length === 0) return;
  sendReport(() => rowsReport("correction", refs.map(r => rowOf(r, "corrected", {}, personalNow()))));
}

/** The owner changed a value Fill wrote: batched per page for 2 s (each wait restarts it; 80 send at once), once per element. */
function noteCorrection(ref: FieldRef): void {
  const el = ref.els[0];
  if (!el || correctedEls.has(el) || corrections.length >= MAX_CORRECTIONS) return;
  correctedEls.add(el);
  corrections.push(ref);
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
    const first = scanForm(document);
    endScan();
    scanned = first;
    lastStats = statsOf(first);
    const page = applicationKey(location.href);
    const settled = matchAll(first.refs, bk, location.hostname, prior ? carryMatches(first.refs, prior) : undefined, page);
    // The meaning phase below can take seconds: say what it is about to read, and keep the phase for a second press.
    const answered = [...settled.values()].filter(m => m !== null).length;
    const toRead = settled.size - answered;
    fillPhase.set("writing");
    toast(`Filling… ${answered} of ${first.refs.length} fields have a saved answer` + (toRead > 0 ? `, checking up to ${toRead} questions by meaning` : ""));
    const similar = (req: SimilarRequest): Promise<unknown> => { tel.countSimilar(); return askSimilar(req); };
    // Jarvis contact values: each key is asked once per fill, the answers are kept for every round, and once one get or choose
    // did not run the rest are not asked (they would not run either). The keys the first scan will need are probed and fetched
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
    let roundsCut = false;
    const outcomes = await runRounds<FieldRef, FillOutcome>({
      ...(fresh ? { initial: fresh } : {}),
      scan: () => {
        const end = tel.span("scan");
        const s = scanForm(document);
        end();
        roots = s.roots;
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
        if (s.round === 1 && s.stop === undefined) toast(`Filled ${s.filled}, checking for new fields...`);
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
    lastFillReasons = collectFillReasons(outcomes); // Review tells the provider why Fill left a field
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
    lastContactTexts = tel.contactTexts();
    fillRan = true;
    stepsLeft = STEPS_PER_FILL;
    // A frame with no field sends no report: the background tells the top frame when no frame had one, and that frame reports it once (noFields).
    if (reply.exit === "done") sendReport(() => tel.toReport({
      trigger: "fill", exit: "done", portal: portalId(), scan: statsOf(first),
      meaning: { state: meaning.state, omitted: meaning.omitted }, personal: personalValues({ bank: bk, contacts: lastContactTexts }),
    }));
    syncUndo();
    return reply;
  } catch (e) {
    await sweepEmptyEntries(entryOps(deadline.hard)).catch(() => undefined);
    toast("Fill failed.");
    const stats = scanned ? statsOf(scanned) : lastStats;
    sendReport(() => tel.toReport({
      trigger: "fill", exit: "threw", portal: portalId(), scan: stats, meaning: { state: meaning.state, omitted: meaning.omitted },
      personal: personalValues({ bank: b, contacts: tel.contactTexts() }), values: bankAnswerValues(b),
      error: errorOf(e, [...bankAnswerValues(b), ...personalValues({ bank: b, contacts: tel.contactTexts() })]),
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
  return { root: document, host: location.hostname, where: location.origin + location.pathname, scan: root => scanForm(root).refs, read: readRefValue, click: realClick, ...(until !== undefined ? { until } : {}) };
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
  // A field Review's Apply wrote was committed for saving (tracker.commit): put back, it is no longer the owner's answer.
  const restored: FieldRef[] = [];
  const wrote = filledElements(); // before the undo spends the list: what Fill wrote, as against what the person typed
  const edited = new Set<Element>();
  const r = await undoFill(ref => {
    restored.push(ref);
    if (!reviewCommitted.has(ref)) return;
    reviewCommitted.delete(ref);
    tracker.retract({ ...ref.info });
  }, ref => { for (const e of ref.els) edited.add(e); });
  // The entries Fill made go after their fields are put back (entries.ts undoEntries): only those still on the page, and not one the person has put something into.
  const gone = await undoEntries(entryOps(), wrote, edited).catch(() => ({ deleted: 0, kept: 0, stuck: 0 }));
  syncUndo();
  if (restored.length > 0) sendReport(() => rowsReport("undo", restored.slice(0, MAX_CORRECTIONS).map(ref => rowOf(ref, "undone", {}, personalNow()))));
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
let missedBox: HTMLElement | null = null;
let scrapeBox: HTMLElement | null = null;
let listWrap: HTMLDetailsElement | null = null;
let listEl: HTMLElement | null = null;
let listBadge: HTMLElement | null = null;
/** What the status line says, for the scan that must not replace a message the owner has not read yet. */
let statusMain = "";
let portalBadge: { text: string; tone: BadgeTone } | null = null;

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
  const u = getUi();
  if (panelH?.el.isConnected) return; // one panel in this frame; a same-origin child never gets here (coveredByParent)
  const h = buildPanel(document, {
    name: "Vani",
    shortcut: fillShortcutLabel(),
    onFill: () => { void fill(); },
    onSave: () => { void capture("saved"); },
    onClear: () => { clearMarks(document); toast("Highlights cleared."); },
    onSuggest: () => { void ensureCapability("drafting").then(d => d ? d.suggestAll() : toast("Could not load drafting tools on this page.")); },
    onReview: () => { void ensureCapability("drafting").then(d => d ? d.reviewAll() : toast("Could not load review tools on this page.")); },
    onUndo: () => { void undoLastFill(); },
    onMinimize: m => { savedMin = m; syncExtras(); },
    onClose: () => dismissPanel(),
    board: {
      onScrape: () => { void ensureCapability("crawler").then(c => c ? c.openScrapeDrawer() : toast("Could not load scraper on this page.")); },
      onStop: () => {
        const c = window.__vaniCapabilities?.crawler;
        if (c) { c.stopCrawl(); toast("Stopping..."); }
      },
    },
  });
  panelH = h;
  h.review.title = reviewTitle("");
  void readProvider().then(p => { if (panelH === h) h.review.title = reviewTitle(p); });
  if (h.board) { setHidden(h.board.el, true); h.board.setRunning(window.__vaniCapabilities?.crawler?.isCrawlRunning() === true); }
  h.setMinimized(savedMin);
  h.setPortal(portalBadge);
  if (statusMain) h.setStatus(statusMain);

  relEl = details();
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

/** The missed required fields: a collapsible list whose rows jump to the field, and a line saying how many more there are. */
function renderMissed(audit: FormAuditReport): void {
  if (!missedBox) return;
  const wasOpen = missedBox.firstElementChild?.hasAttribute("open") === true;
  const items = audit.missed.map(m => ({
    text: m.description,
    onSelect: () => {
      const ref = lastRefs[m.refIndex];
      if (ref) { jumpToField(ref); toast("Jumped to \"" + preview(m.label) + "\""); }
    },
  }));
  const el = section(document, "Missed required fields", audit.missedCount, items, 10);
  if (wasOpen) el.setAttribute("open", "");
  missedBox.replaceChildren(el);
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
  draftEpoch++;
  if (!suggesting) helpBusy = false;
  reviewOpen = false;
  panelH?.el.remove();
  extraEl?.remove();
  panelH = null;
  extraEl = null;
  relEl = null;
  missedBox = null;
  scrapeBox = null;
  listWrap = null;
  listEl = null;
  listBadge = null;
  panelDismissed = true; // scans leave it closed until the route changes or Vani is asked for
  destroyIdleUi();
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
let jobCache: { key: string; job: JobInfo } | null = null;
let cancelIdleJobRead: (() => void) | null = null;

function jobInfo(): JobInfo {
  // A job site whose terms forbid automated reading (jobsites.ts): its posting text is not read,
  // so it is neither rated nor sent to Vani. Filling a form there still works.
  if (unreadSite(location.hostname)) return { company: "", title: "", description: "" };
  const key = postingKey(document, location.href);
  if (jobCache?.key !== key) {
    cancelIdleJobRead?.();
    cancelIdleJobRead = null;
    const ctx = { href: location.href, loadedHref: loadedHref(), portal: detectPortal(document, location.href).id };
    jobCache = { key, job: readJobInfo(document, ctx) };
  }
  return jobCache.job;
}

/** Passive scan path: returns cached posting immediately and schedules live extraction during browser idle time. */
function jobInfoPassive(): JobInfo {
  if (unreadSite(location.hostname)) return { company: "", title: "", description: "" };
  const key = postingKey(document, location.href);
  if (jobCache?.key === key) return jobCache.job;
  cancelIdleJobRead?.();
  const ctx = { href: location.href, loadedHref: loadedHref(), portal: detectPortal(document, location.href).id };
  cancelIdleJobRead = scheduleJobInfoRead(document, ctx, (job, resolvedKey) => {
    cancelIdleJobRead = null;
    const changed = jobCache?.key !== resolvedKey;
    jobCache = { key: resolvedKey, job };
    if (changed && isReadableJob(job)) {
      const estimate = evaluateRelevance({ title: job.title, company: job.company, description: job.description }, targetProfileFromBank(lastBank));
      lastRelevance = vaniRelevance(estimate);
      showRelevance(lastRelevance);
      if (!disabledHere(lastBank)) void requestVaniRow();
    }
  });
  return jobCache?.job ?? { company: "", title: "", description: "" };
}

/** Load Jarvis contact basics locally within the bounded budget; fails closed when configured and unreachable. */
async function loadContainmentContacts(): Promise<{ ok: true; contacts: Record<string, string> } | { ok: false; note: string }> {
  const contactsUntil = Date.now() + REVIEW_CONTACTS_BUDGET_MS;
  return loadReviewContacts(key =>
    askWithin(contactsUntil, budgetMs => send({ type: "contacts", op: "get", key, ...budgetField(budgetMs) })).then(readGet),
  );
}

/** Per question label: what Suggest said about it, shown in the panel list. */
const suggestNotes = new Map<string, FieldSuggestion>();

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

/** The last Fill's reason per field label, for Review's request. */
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

/** The list's one line when the bank could not be read, in place of every field listed as a new question; Fill stays enabled and a press reads the bank again. */
function renderBankUnreadable(): void {
  if (!listEl || helpBusy || reviewOpen) return;
  const li = document.createElement("li");
  li.className = "more";
  li.textContent = BANK_UNREADABLE + " Press Fill to try again.";
  listEl.replaceChildren(li);
}

/** The questions with no saved answer, with a draft or regenerate action for each free-text field. */
function renderUnknown(c: Coverage): void {
  if (!listEl || helpBusy || reviewOpen) return;
  listEl.textContent = "";
  const job = jobInfo();
  const posting = job.description.trim().length;
  const heldRows = Array.isArray(c.held) ? c.held : [];
  if (lastUnknown.length === 0 && c.manual === 0 && heldRows.length === 0) {
    const li = document.createElement("li");
    li.className = "more";
    li.textContent = c.found > 0 ? "Every detected field has a saved answer." : "No fields detected on this page yet.";
    listEl.append(li);
    return;
  }
  const idents = bankIdentifyingWords(lastBank);
  for (const ref of lastUnknown.slice(0, PANEL_LIST)) {
    const label = labelOf(ref);
    const o = draftOffer(ref.info, ref.manual, posting, idents);
    const li = document.createElement("li");
    li.dataset.q = label;
    li.dataset.i = String(lastRefs.indexOf(ref));
    const q = document.createElement("div");
    q.className = "q";
    q.textContent = label;
    const chip = document.createElement("span");
    chip.className = chipClass(o.offer);
    chip.textContent = o.chip;
    li.append(q, chip);
    const held = currentText(ref);
    if (o.offer === "regenerate" && held) {
      const snip = document.createElement("div");
      snip.className = "snip";
      snip.textContent = held;
      li.append(snip);
    }
    // Why a saved answer was not used, when there is one (match.whyNoMatch), leads in place of a bare "new question".
    const why = c.questions?.find(q => q.ordinal === lastRefs.indexOf(ref))?.why;
    const lines = noteLines({ offer: o.offer, note: o.note, why });
    if (why) {
      const w = document.createElement("div");
      w.className = "why";
      w.textContent = lines[0]!;
      li.append(w);
    }
    const rest = lines[why ? 1 : 0];
    const note = suggestNotes.get(label);
    if (note && note.status !== "drafted") {
      const m = document.createElement("div");
      m.className = "why";
      m.textContent = note.reason || "Left for you to answer.";
      li.append(m);
    } else if (note?.status === "drafted" && note.answerKind === "choice") {
      const snip = document.createElement("div");
      snip.className = "snip";
      snip.textContent = note.choice ?? "";
      const m = document.createElement("div");
      m.className = "why";
      m.textContent = ref.info.value.some(v => v.trim() === note.choice)
        ? "Suggest picked this option (yellow). Check it before you submit."
        : "Suggest picked this option from the question alone; it is not in the field yet.";
      li.append(snip, m);
    } else if (note?.status === "drafted" && o.offer !== "regenerate") {
      const snip = document.createElement("div");
      snip.className = "snip";
      snip.textContent = note.draft;
      const m = document.createElement("div");
      m.className = "why";
      m.textContent = "Suggest wrote a draft that is not in the field yet.";
      li.append(snip, m);
    } else if (rest) {
      const m = document.createElement("div");
      m.className = "why";
      m.textContent = rest;
      li.append(m);
    }
    const row = document.createElement("div");
    row.className = "h";
    if (o.button) {
      const d = btn(o.offer === "regenerate" ? "regen" : "d", o.button);
      d.title = o.note;
      d.disabled = !draftEnabled(o.offer);
      if (draftEnabled(o.offer)) {
        d.addEventListener("click", () => {
          void ensureCapability("drafting").then(cap => cap ? cap.startDraft(ref, job, li, o.offer) : toast("Could not load drafting tools on this page."));
        });
      }
      row.append(d);
    }
    if (note?.status === "drafted" && note.answerKind === "choice" && note.choice !== undefined && !ref.info.value.some(v => v.trim() === note.choice)) {
      const pick = btn("f", `Use: ${preview(note.choice)}`);
      pick.title = "Fill the option Suggest picked, yellow. An answer already in the field stays.";
      pick.addEventListener("click", () => {
        void fillChoice(ref, note.choice!).then(out => {
          toast(out.filled ? `Filled "${preview(label)}" with the option Suggest picked (yellow). Check it.` : `Couldn't fill: ${whyNot(out)}`);
          if (out.filled) void scheduleScan();
        });
      });
      row.append(pick);
    } else if (note?.status === "drafted" && note.answerKind !== "choice" && o.offer !== "regenerate" && note.draft.trim()) {
      const use = btn("f", "Insert draft");
      use.title = "Insert the draft Suggest wrote. Your text stays until you confirm a replace.";
      use.addEventListener("click", () => {
        let replace = false;
        const go = (): void => {
          const res = insertDraft(ref, note.draft, { overwrite: replace });
          if (!res.filled && res.reason === "has_value" && !replace) {
            replace = true;
            use.textContent = "Replace the field's text";
            toast(`"${preview(label)}" already has text. Click again to replace it.`);
            return;
          }
          toast(res.filled ? `Draft inserted into "${preview(label)}" (yellow). Read it before you submit.` : `Couldn't insert: ${whyNot(res)}`);
          if (res.filled) void scheduleScan();
        };
        go();
      });
      row.append(use);
    }
    if (lastBank && !ref.manual) {
      for (const s of suggest(ref.info, lastBank, location.hostname)) {
        const b = btn("c", `Use: ${preview(s.match.value.join(", "))}`);
        b.title = `Your answer to: ${s.question}`;
        b.addEventListener("click", () => {
          void fillRef(ref, s.match).then(out => {
            toast(out.filled ? `Filled "${preview(label)}" from a similar saved answer (yellow: check it).` : `Couldn't fill: ${whyNot(out)}`);
          });
        });
        row.append(b);
      }
      const held = heldReview(ref.info, lastBank, location.hostname, applicationKey(location.href));
      if (held) {
        const b = btn("c", `Use: ${preview(held.value.join(", "))}`);
        b.title = "Saved for a different posting. It is not filled on its own.";
        b.addEventListener("click", () => {
          void fillRef(ref, { ...held, review: true }).then(out => {
            toast(out.filled ? `Filled "${preview(label)}" from a saved answer for another posting (yellow: check it).` : `Couldn't fill: ${whyNot(out)}`);
          });
        });
        row.append(b);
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
      const tb = btn("d", initial.filled ? (initial.source === "stored" ? "Use saved answer" : "Use grounded draft") : "Why blank");
      tb.title = initial.reason ?? (initial.source === "stored" ? "Fill with the saved answer" : "Fill with the grounded draft");
      let overwrite = false;
      tb.addEventListener("click", () => {
        void (async () => {
          const offer = openAnswer();
          if (!offer.filled || (offer.source !== "stored" && offer.source !== "grounded_draft")) {
            toast(offer.reason || OPEN_ANSWER_HOLD);
            return;
          }
          const text = offer.text;
          const res = insertDraft(ref, text, { overwrite });
          if (!res.filled && res.reason === "has_value" && !overwrite) {
            overwrite = true;
            tb.textContent = "Replace the field's text";
            toast(`"${preview(label)}" already has text. Click again to replace it.`);
            return;
          }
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
      });
      row.append(tb);
    }
    if (classify(ref.info) !== "secret") {
      const sb = btn("s", "Save");
      sb.title = `Save the answer in "${preview(label)}". This does not save the rest of the page.`;
      sb.addEventListener("click", () => { void saveOne(ref); });
      row.append(sb);
    }
    if (row.childElementCount) li.append(row);
    listEl.append(li);
  }
  if (c.unknown > PANEL_LIST) {
    const li = document.createElement("li");
    li.className = "more";
    li.textContent = `+${c.unknown - PANEL_LIST} more in the Vani Apply popup.`;
    listEl.append(li);
  }
  const manuals = Array.isArray(c.manualQuestions) ? c.manualQuestions : [];
  for (const q of manuals) {
    const li = document.createElement("li");
    li.dataset.q = q.label;
    if (typeof q.ordinal === "number") li.dataset.i = String(q.ordinal);
    const title = document.createElement("div");
    title.className = "q";
    title.textContent = q.label;
    const chip = document.createElement("span");
    chip.className = "chip";
    chip.textContent = "By hand";
    li.append(title, chip);
    const why = document.createElement("div");
    why.className = "why";
    why.textContent = q.note;
    li.append(why);
    const ref = refForQuestion(q);
    if (ref && classify(ref.info) !== "secret") {
      const row = document.createElement("div");
      row.className = "h";
      const sb = btn("s", "Save");
      sb.title = `Save the answer in "${preview(q.label)}". This does not save the rest of the page.`;
      sb.addEventListener("click", () => { void saveOne(ref); });
      row.append(sb);
      li.append(row);
    }
    listEl.append(li);
  }
  for (const q of heldRows) {
    const li = document.createElement("li");
    const title = document.createElement("div");
    title.className = "q";
    title.textContent = q.label;
    const chip = document.createElement("span");
    chip.className = "chip";
    chip.textContent = "On the page";
    const why = document.createElement("div");
    why.className = "why";
    why.textContent = UNDRAFTED_NOTE;
    li.append(title, chip, why);
    listEl.append(li);
  }
}

/** The relevance card: its summary shows the score, and opens to the skills the posting asks for and the ones it names that are not saved. */
function showRelevance(rel: RelevanceResult | undefined): void {
  if (!relEl) return;
  if (!rel) { setHidden(relEl, true); return; }
  const sum = titleRow("Fit: " + rel.fitLabel);
  sum.append(badge(document, scorePillText(rel), scoreTone(rel.score)));
  const list = document.createElement("ul");
  list.className = "u";
  const line = (text: string, cls = ""): void => {
    const li = document.createElement("li");
    if (cls) li.className = cls;
    li.textContent = text;
    list.append(li);
  };
  if (rel.matchedSkills.length > 0) line("Skills: " + rel.matchedSkills.slice(0, 5).join(", "));
  if (rel.missingSkills.length > 0) line("JD mentions: " + rel.missingSkills.slice(0, 4).join(", "));
  if (rel.dealbreakers.length > 0) line("Dealbreakers: " + rel.dealbreakers.join("; "), "bad");
  relEl.replaceChildren(sum, list);
  setHidden(relEl, false);
}

/** Retries of a scan left for after a fill, and the wait between them: a fill that never settles must not leave a timer running for ever. */
let scanRetries = 0;
let scanDeferred: ReturnType<typeof setTimeout> | undefined;
const SCAN_RETRY_MS = 150;
const MAX_SCAN_RETRIES = 200;

async function scheduleScan(): Promise<void> {
  // A fill is writing: each field it fills fires input events that would rescan and redraw the panel under it. One scan runs once it has settled.
  if (fillClaimHeld()) {
    if (scanDeferred === undefined && scanRetries < MAX_SCAN_RETRIES) {
      scanRetries++;
      scanDeferred = setTimeout(() => { scanDeferred = undefined; void scheduleScan(); }, SCAN_RETRY_MS);
    }
    return;
  }
  scanRetries = 0;
  const { reply: s, bankUnreadable } = await scanRead(true);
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
  else missedBox?.replaceChildren();

  // The board card (Scrape, and Stop while a crawl runs) is there on a job board or a page with job listings.
  if (h.board) {
    const isBoard = s.portal?.isJobBoard || document.querySelectorAll(
      "a[href*='/jobs/'], a[href*='/job/'], a[href*='/careers/'], a[href*='/positions/'], .ashby-job-posting-brief, [class*='job-card'], [class*='job-post'], tr.job-post, .opening, .posting"
    ).length >= 2;
    setHidden(h.board.el, !(isBoard && !unreadSite(location.hostname)));
  }

  if (Date.now() >= heldUntil && !statusMain.startsWith("Filled") && !statusMain.startsWith("Saved")) {
    if (bankUnreadable) setStatus(BANK_UNREADABLE);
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
let appliedHide: ReturnType<typeof setTimeout> | undefined;

function offerText(o: Parameters<typeof offerSubject>[0]): string {
  return "Did your application go through? Mark " + offerSubject(o) + " as applied in Vani?";
}

/** The offer is a notice card: it works with no panel, and each state replaces the card. */
const appliedUi: AppliedUi = {
  offer(o) {
    clearTimeout(appliedHide);
    putNotice("applied", noticeCard(offerText(o), [
      { label: "Mark applied", primary: true, onClick: () => { void applied?.accept(); } },
      { label: "Not now", onClick: () => { void applied?.dismiss(); } },
    ]));
  },
  working() {
    if (notices.has("applied")) putNotice("applied", noticeCard("Marking as applied..."));
  },
  done(o) {
    putNotice("applied", noticeCard("Marked " + offerSubject(o) + " as applied."));
    clearTimeout(appliedHide);
    appliedHide = setTimeout(() => appliedUi.hide(), 4000);
  },
  failed(_o, message) {
    putNotice("applied", noticeCard("Could not mark it applied: " + preview(message, 160), [
      { label: "Try again", primary: true, onClick: () => { void applied?.accept(); } },
      { label: "Not now", onClick: () => { void applied?.dismiss(); } },
    ]));
  },
  hide() {
    clearTimeout(appliedHide);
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
  getUi().announce(label + ": " + why);
  fieldAnnounced = true;
}

function clearFieldAnnouncement(): void {
  fieldAnnounced = false;
  ui?.announce("");
  destroyIdleUi();
}

function showFieldTooltip(target: HTMLElement): void {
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
  const { left, top } = computeTipPosition(
    rect,
    { width: measured.width, height: measured.height },
    { width: window.innerWidth, height: window.innerHeight },
  );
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
    if (!(tipTarget === target && tipEl)) showFieldTooltip(target);
    announceFieldStatus(target);
  }, true);
  doc.addEventListener("focusout", (e: FocusEvent) => {
    const target = (e.target as HTMLElement | null)?.closest?.("[data-vani-fill]") as HTMLElement | null;
    if (!target) return;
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
  const target = ev?.target;
  const isNode = typeof Node !== "undefined" ? target instanceof Node : !!(target && typeof target === "object" && "nodeType" in target);
  const fromPanel = isNode && !!panelH?.el?.contains?.(target as Node);
  const userEdit = !fromPanel && ev?.isTrusted === true && !fillClaimHeld() && !fillWriting() && !fillActing();
  if (userEdit) {
    noteDraftUserEdit(target);
    if (submitUnconfirmed) {
      clearSubmitUnconfirmed();
      void send({ type: "submitClear" }).catch(() => undefined);
    }
  }
  clearTimeout(liveInputTimer);
  liveInputTimer = setTimeout(() => { void scheduleScan(); }, 300);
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
}

function wireDocuments(roots: readonly ParentNode[]): void {
  for (const r of roots) if (r.nodeType === 9) wireDocument(r as Document);
}
// --- build or choose a resume ---------------------------------------------------------
// After a Fill that left the resume box empty because no resume is chosen for this job,
// offer to build one (the agent runs `vani resume`) or choose a PDF. Only on a click; the
// PDF is then bound to the job and attached, outlined yellow. Text goes in as text.

let resumeHide: ReturnType<typeof setTimeout> | undefined;
/** The actions the offer last asked with, so a busy offer keeps its buttons (disabled) while it works. */
let resumeActions: readonly OfferAction[] = [];

const RESUME_BUTTONS: Record<OfferAction, { label: string; primary: boolean; run: () => void }> = {
  recent: { label: "Attach my recent resume", primary: true, run: () => { void resumeOffer.useRecent(); } },
  build: { label: "Build and attach", primary: false, run: () => { void resumeOffer.build(); } },
  choose: { label: "Choose PDF...", primary: false, run: () => { void resumeOffer.choose(); } },
  view: { label: "View resume", primary: true, run: () => { void resumeOffer.view(); } },
  dismiss: { label: "Not now", primary: false, run: () => resumeOffer.dismiss() },
};

/** The label of the "recent" button: it names the file and when it was chosen (resumeoffer.ts recentLabel). */
let resumeRecentLabel = RESUME_BUTTONS.recent.label;

function resumeCard(text: string, actions: readonly OfferAction[], disabled: boolean): HTMLElement {
  return noticeCard(text, actions.map(a => ({ label: a === "recent" ? resumeRecentLabel : RESUME_BUTTONS[a].label, primary: RESUME_BUTTONS[a].primary, onClick: RESUME_BUTTONS[a].run, disabled, trusted: true })));
}

let lastResumeBusy = "";

const resumeUi: OfferUi = {
  ask(text, actions, recentLabel) {
    clearTimeout(resumeHide);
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
    putNotice("resume", noticeCard(text));
    getUi().announce(text);
    clearTimeout(resumeHide);
    resumeHide = setTimeout(() => resumeUi.hide(), 8000);
  },
  hide() {
    lastResumeBusy = "";
    clearTimeout(resumeHide);
    putNotice("resume", null);
  },
};

let resumeView: { back: HTMLDialogElement; url: string; modal: ModalController } | null = null;
let resumeNoteTimer: ReturnType<typeof setTimeout> | undefined;

/** Preview opened. The popup closes when Preview takes focus, so the confirmation stays on the page. The name is text, in a closed shadow the page cannot read. No page URL. */
function showResumeNote(name: string): void {
  clearTimeout(resumeNoteTimer);
  putNotice("resumeNote", noticeCard("Opened " + name + " in Preview", [{ label: "Dismiss", onClick: () => { clearTimeout(resumeNoteTimer); putNotice("resumeNote", null); } }]));
  resumeNoteTimer = setTimeout(() => putNotice("resumeNote", null), 6000);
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
  const pdf = document.createElement("embed");
  pdf.className = "rv-pdf";
  pdf.setAttribute("type", "application/pdf");
  pdf.setAttribute("src", url);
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
  recent: async () => {
    try { return parseResumeRecent(await send<unknown>({ type: "resumeRecent" })); } catch { return null; }
  },
  useRecent: async url => {
    try {
      return parseResumeGet(await send<unknown>({ type: "resumeUseRecent", url }));
    } catch {
      return parseResumeGet({ error: "the extension's background did not answer", code: "background" });
    }
  },
  save: async (url, name, pdf) => {
    const r = await send<{ ok?: boolean; error?: string } | undefined>({ type: "resumePut", url, name, pdf });
    return r?.error ? { error: r.error } : {};
  },
  open: r => openHeldResume(
    r,
    msg => send(msg),
    { close: closeResumeOverlay, show: showResumeOverlay },
  ),
  attach: async r => {
    const localRefs = scanForm(document).refs.filter(x => x.info.kind === "file" && isResumeField(x.info));
    if (localRefs.length > 0) {
      return fillAll(localRefs, emptyBank(), location.hostname, { resume: async () => r, overwrite: true });
    }
    // If not found in current frame, route across frames via background
    try {
      const res = await send<{ outcomes?: FillOutcome[] }>({
        type: "attachResume",
        name: r.name,
        pdf: toBase64(r.bytes),
        pickedAt: r.pickedAt,
      });
      if (res?.outcomes && res.outcomes.length > 0) return res.outcomes;
    } catch {}
    return [];
  },
});

// --- wiring -------------------------------------------------------------------

let submitUnconfirmed = false;
let submitUnconfirmedUrl: string | null = null;
let submitUnconfirmedExpires = 0;
let submitInFlight = false;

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

function finalLabels(roots: readonly ParentNode[]): string[] {
  const out: string[] = [];
  for (const el of collectSubmitControls(roots)) {
    const label = controlText(el);
    if (appliedFinal(label)) out.push(label);
  }
  return out;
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
async function submitThisPage(): Promise<{ sent: boolean; code?: string; detail?: string }> {
  if (submitInFlight) {
    return { sent: false, code: "pending", detail: "A submit is already in progress." };
  }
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
    const scan = scanForm(document);
    const refs = scan.refs;
    const audit = auditForm(refs);
    const cover = await coverGate(refs);
    const decision = decideSubmit({
      armed: true,
      missed: audit.missedCount,
      finals: finalLabels(scan.roots),
      writes: writesOf(refs),
      cover,
      unconfirmed: submitUnconfirmed,
    });
    if (!decision.click) return { sent: false, code: decision.code, detail: decision.detail };
    const target = findSubmitTarget(scan.roots, decision.label, appliedFinal, controlText);
    if (!target) return { sent: false, code: "controls", detail: "The submit control is no longer on the page." };
    let began: { ok?: boolean; code?: string; detail?: string; expires?: number } | undefined;
    try {
      began = await send<{ ok?: boolean; code?: string; detail?: string; expires?: number }>({ type: "submitBegin", url: location.href });
    } catch { /* background unavailable; fall back to local guard */ }
    if (began && began.ok === false) {
      if (began.code === "unconfirmed") {
        setSubmitUnconfirmed(location.href, began.expires);
      }
      return { sent: false, code: began.code ?? "unconfirmed", detail: began.detail ?? "The last submit was not confirmed, so it will not be submitted again." };
    }

    const releasePending = async (): Promise<void> => {
      if (began?.ok === true) {
        try { await send({ type: "submitClear", abort: true }); } catch { /* ignore */ }
      }
    };

    if (location.href !== startHref) {
      await releasePending();
      return { sent: false, code: "controls", detail: "The page changed before submitting." };
    }
    if (!target.isConnected) {
      await releasePending();
      return { sent: false, code: "controls", detail: "The submit control is no longer on the page." };
    }
    const freshScan = scanForm(document);
    const freshAudit = auditForm(freshScan.refs);
    const freshDecision = decideSubmit({
      armed: true,
      missed: freshAudit.missedCount,
      finals: finalLabels(freshScan.roots),
      writes: writesOf(freshScan.refs),
      cover,
      unconfirmed: submitUnconfirmed,
    });
    if (!freshDecision.click) {
      await releasePending();
      return { sent: false, code: freshDecision.code, detail: freshDecision.detail };
    }
    const freshTarget = findSubmitTarget(freshScan.roots, freshDecision.label, appliedFinal, controlText);
    if (!freshTarget || !freshTarget.isConnected) {
      await releasePending();
      return { sent: false, code: "controls", detail: "The submit control is no longer on the page." };
    }

    // Attach the observers before the click so only post-click mutation deltas on the clicked control's document
    // and its same-origin ancestors (plus SPA route transitions) count, bounded by CONFIRM_WAIT_MS.
    observer = observeSubmitConfirmation({
      docs: scopedSubmitDocuments(document, freshTarget),
      win: window,
      startHref,
      timeoutMs: CONFIRM_WAIT_MS,
    });
    freshTarget.setAttribute("data-vani-suppress-applied", "1");
    try {
      freshTarget.click();
    } finally {
      freshTarget.removeAttribute("data-vani-suppress-applied");
    }
    // Observe only post-click mutation deltas on the clicked submit control's document and its ancestors
    // (plus SPA route transitions), bounded by CONFIRM_WAIT_MS so the background's submitPage wait outlasts it.
    const confirmed = await observer.wait();
    if (confirmed) {
      clearSubmitUnconfirmed();
      // The background turns the confirmation into the Applied offer (notifyAppliedAfterConfirm); the top frame shows it.
      try { await send({ type: "submitConfirm", url: location.href }); } catch { /* ignore */ }
      if (window.top === window) void applied?.resume();
      return { sent: true };
    }
    setSubmitUnconfirmed(location.href);
    void send({ type: "submitUnconfirmed" }).catch(() => undefined);
    return { sent: false, code: "unconfirmed", detail: "No confirmation is visible, so this page is not marked sent and will not be submitted again." };
  } finally {
    observer?.stop();
    submitInFlight = false;
  }
}

if (!window.__vaniApply && !coveredByParent()) {
  window.__vaniApply = true;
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
    onSubmit: () => { void applied?.submitted(); reportStep("submit"); },
    onStep: reason => {
      if (reason === "route change") {
        panelDismissed = false; // a new page: a panel the owner closed may come back
        resumeOffer.resetForRoute(location.href);
        if (submitUnconfirmed) void send({ type: "submitClear" }).catch(() => undefined);
        clearSubmitUnconfirmed();
        resetUploadedFields();
      }
      reportStep("step", reason === "route change");
    },
    onCorrection: noteCorrection,
    onLearned: fields => reportLearned(fields.map(info => ({ info }))),
  });
  applied = createAppliedFlow({ send, ui: appliedUi, href: () => location.href });
  if (window.top === window) void applied.resume();
  // Every frame running this answers every message, an empty result included: the
  // popup asks each frame on its own and adds the answers up (frames.ts).
  const flow = applied;
  chrome.runtime.onMessage.addListener(contentListener({
    scan,
    fill,
    submitPage: () => submitThisPage(),
    checkConfirm: async () => ({
      confirmed: await waitForSubmitConfirmation({ doc: document, win: window, href: () => location.href, timeoutMs: POST_REDIRECT_CONFIRM_WAIT_MS }),
    }),
    fillSettled: () => { void send({ type: "fillSettled" }).catch(() => undefined); },
    fillBusy: () => { sendReport(busyReport); toast(stillFillingNow()); },
    noFields: () => { sendReport(noFieldsReport); toast(NO_FIELDS_TEXT); },
    stillFilling: () => {
      if (!fillClaimHeld() && !panelFill.pending()) return false;
      toast(stillFillingNow());
      return true;
    },
    capture: () => capture("saved"),
    clearMarks: () => clearMarks(document),
    appliedShow: window.top === window ? () => flow.resume() : null,
    scrapeJobs: async () => {
      const c = await ensureCapability("crawler");
      if (!c) return { jobs: [], host: location.hostname, pageUrl: location.href, pageTitle: document.title, refused: "Could not load scraper on this page." };
      return c.scrapeJobs();
    },
    crawlToVani: async (saveSearch, mode, urls) => {
      if (window.top !== window) return { ok: false, error: "not top frame" };
      if (mode === "status" && !window.__vaniCapabilities?.crawler) {
        return { ok: true, running: false, text: "" };
      }
      if (mode === "stop" && !window.__vaniCapabilities?.crawler) {
        return { ok: true, stopped: false, text: "No crawl is running on this page." };
      }
      const c = await ensureCapability("crawler");
      if (!c) return { ok: false, error: "Could not load crawler on this page." };
      return c.crawlToVani(saveSearch, mode, urls);
    },
    // The popup's follow-up to a scan that did not wait: waits for the row of this page (joining the lookup the scan started,
    // or reading the one held; never a second lookup) and answers with the relevance as it stands. A page that moved on while
    // it waited gets none, so the popup never shows one page's row on another.
    getRelevance: async () => {
      const url = location.href;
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
    draftField: async (label, ordinal) => {
      const d = await ensureCapability("drafting");
      if (!d) return { ok: false, error: "Could not load drafting tools on this page." };
      return d.beginDraft(label, ordinal);
    },
    insertTailored: async (label, text, ordinal, overwrite) => {
      const d = await ensureCapability("drafting");
      if (!d) return { ok: false, error: "Could not load drafting tools on this page." };
      return d.insertTailored(label, text, ordinal, overwrite);
    },
    resumeNoted: name => showResumeNote(name),
    attachResume: async (name, pdf, pickedAt) => {
      const file = checkResumeFile(name, pdf);
      if ("error" in file) return { error: file.error };
      const bytes = file.bytes;
      const refs = scanForm(document).refs.filter(x => x.info.kind === "file" && isResumeField(x.info));
      if (refs.length === 0) return { outcomes: [] };
      const outcomes = await fillAll(refs, emptyBank(), location.hostname, {
        resume: async () => ({ ok: true, name: file.name, bytes, pickedAt }),
        overwrite: true,
      });
      return { outcomes };
    },
  }));
  // Expose the narrow bridge for lazy capability packs injected into this isolated world.
  window.__vaniCore = {
    send,
    toast,
    putNotice,
    noticeCard,
    ensurePanel,
    expandPanel,
    scheduleScan,
    loadedHref,
    jobInfo,
    getLastBank: () => lastBank,
    getLastRefs: () => lastRefs,
    getLastUnknown: () => lastUnknown,
    getLastFillReasons: () => lastFillReasons,
    getPanel: () => panelH,
    getScrapeBox: () => scrapeBox,
    getListEl: () => listEl,
    getListWrap: () => listWrap,
    setListForced: v => { listForced = v; },
    syncList,
    syncBadge,
    syncUndo,
    btn,
    preview,
    labelOf,
    whyNot,
    details,
    titleRow,
    rowFor,
    getSuggestNotes: () => suggestNotes,
    fillChoice,
    loadContainmentContacts,
    bank,
    disabledHere,
    readTypeahead,
    readTypeCity,
    sendReport,
    rowsReport,
    personalNow,
    getTracker: () => tracker,
    getReviewCommitted: () => reviewCommitted,
    getHelpBusy: () => helpBusy,
    setHelpBusy: v => { helpBusy = v; },
    getSuggesting: () => suggesting,
    setSuggesting: v => { suggesting = v; },
    getReviewing: () => reviewing,
    setReviewing: v => { reviewing = v; },
    getReviewOpen: () => reviewOpen,
    setReviewOpen: v => { reviewOpen = v; },
    getDraftEpoch: () => draftEpoch,
    jumpToField,
    readProvider,
  };
  // The popup cannot list a cross-origin frame it may not script; this frame tells the background it is here.
  void send({ type: "frameReady" }).catch(() => undefined);
  wireDocument(document);

  void scheduleScan();
}

export const __tooltipTest = { wireTooltips, getUi: () => ui, putNotice: (key: string, card: HTMLElement | null) => notices.put(key, card) };
