// Popup: act on the current page and manage saved answers.
import { type Answer, type Bank, type FieldInfo, TYPEAHEAD_KEY, TYPE_CITY_KEY, ownAnswer, parseTypeCity, parseTypeahead } from "./types";
import { BANK_FULL, MAX_BANK_BYTES, answerKey, bankBytes, exportBank, hostDisabled, withHostDisabled } from "./bank";
import { ANSWER_KEY_BY_JARVIS, CONTACT_BY_ID, type ContactGet, NOT_RUN_NOTE, contactEdits, contactFallback, contactItems, mergeContactsForExport, noJarvisHere, omitContactAnswers, putStored, readGet, readImport } from "./contacts";
import type { CaptureReply, ExtensionToBackground, FillReply, ScanReply, ToContent } from "./messages";
import { type FanOut, aggregateTabAudit, sumCaptures, mergeFill, notAnswered, toFrames } from "./frames";
import { type Coverage, type FrameAnswer, type PageQuestion, type TabCoverage, coverageLine, noteLines, questionRows, tabCoverage } from "./coverage";
import { type Offer, offerSubject } from "./applied";
import { BASICS, BASICS_HOST, basicsFields, basicsSaveOutcome, basicsValues } from "./basics";
import { intentOf } from "./intents";
import { boardTotalText, exportJobsAsCSV, exportJobsAsJSON, scrubPageUrl, type ScrapedJob, type ScrapeResult, skippedText, unreadText } from "./scraper";
import { type IngestSource, MAX_COMPANY, MAX_PAGE_TITLE, MAX_TITLE, sendable } from "./ingest";
import { clipBytes, excerpt, normalizeCapturedLocation } from "./detail";
import { sendScrape } from "./crawler";
import { type CrawlSendStatus, isCrawlSendOk, sendCrawlUrlChunks } from "./crawlrun";
import { type RelevanceResult, targetProfileFromBank } from "./relevance";
import { JOB_SITES, isUnsupportedSaveHost, searchDefaults, searchUrl } from "./jobsites";
import {
  type CustomOriginInfo,
  hasCustomOriginPermission,
  isCustomOriginEligible,
  listGrantedCustomOrigins,
  requestAndRegisterCustomOrigin,
  revokeCustomOrigin,
} from "./customhosts";
import { isLinkedInHost, mergeScrapedDescriptions } from "./linkedin-host";
import { scoreWord } from "./jobrow";
import { deduplicatedSourceNotes, renderSourceAttributionElement, renderSourceAttributionFooter, sourceNoteOf } from "./attribution";
import type { PortalInfo } from "./portal";
import { aggregateFormAudits, type FormAuditReport } from "./formaudit";
import { templateTailoring, openAnswerFill, OPEN_ANSWER_HOLD } from "./tailor";
import { draftStartError, type JobInfo } from "./draft";
import { UNDRAFTED_NOTE, draftButton, draftEnabled, isDraftOffer } from "./suggest";
import { formatJobDetails } from "./jobinfo";
import { coverRow } from "./coverrow";
import { resumeRow } from "./resumerow";
import { buildPickerPath } from "./picker";
import { isHttpUrl, openButton, titleElement } from "./joblink";
import { type JobFilter, actionTitle, companyLine, copyActionTitle, countLabel, filtering, jobsToActOn, saveLabel, saveSendNote, scopeNote, scorePillText, scoreTone, selectJobs, workplaceLabel } from "./joblist";
import { PROVIDERS, PROVIDER_KEY, PROVIDER_OPTIONS, parseProvider } from "./autofilljob";
import type { VaultStatus } from "./store";
import type { CredentialStoreStatus } from "./credentials";
import { vaultView } from "./vaultview";
import { type FriendlyError, type HomeView, bankSummary, basicsCompleteness, compactCount, friendlyError, homeHeadline, homeState, meterModel, nextStep, ratedFrame, viewSections } from "./home";
import { type MutationResult, runMutation } from "./mutation";
import { createModalController } from "./modal";
import { addDescribedBy, clearFieldError, clearOnInput, removeDescribedBy, setFieldError, validateFields } from "./formvalidation";
import { handoffFocus, hasFocusWithin, observeOverflowTabindex, type OverflowTabindexController } from "./reconcile";
import { SUPPORT_URLS, formatExtensionDiagnostics } from "./support";
import { announce } from "./announce";

const $ = <T extends HTMLElement>(sel: string) => document.querySelector(sel) as T;

function bg<T>(msg: ExtensionToBackground): Promise<T> {
  return chrome.runtime.sendMessage<T>(msg);
}

/** Send a mutating message to the background worker and normalize any error reply or rejection. */
function bgMutate<T = { ok?: boolean }>(msg: ExtensionToBackground, fallback?: string): Promise<MutationResult<T>> {
  return runMutation<T>(() => bg<unknown>(msg), fallback);
}

/** The frames of a tab whose content script registered with the background (frames.ts). */
async function registered(tabId: number): Promise<number[]> {
  const r = await bg<{ frames?: unknown }>({ type: "frames", tabId });
  return Array.isArray(r?.frames) ? r.frames.filter((f): f is number => typeof f === "number") : [];
}

export interface TabScanExtended {
  tabCoverage: TabCoverage;
  replies: Array<{ frameId: number; reply: ScanReply }>;
  primary?: ScanReply;
  audit?: FormAuditReport;
  portal?: PortalInfo;
  relevance?: RelevanceResult;
  job?: JobInfo;
}

/** Every frame's own coverage and features aggregated across all frames. */
async function scanTabExtended(): Promise<TabScanExtended> {
  const r = await toFrames<ScanReply>({ type: "scan" }, { registered });
  const answers: FrameAnswer[] = [
    ...r.answered.map(a => ({ frameId: a.frameId, result: a.reply })),
    ...r.failed.map(f => ({ frameId: f.frameId, result: null })),
  ];
  const cov = tabCoverage(answers);

  const tabAudit = aggregateTabAudit(r);
  const portal = tabAudit.portal;

  const relReply = ratedFrame(r.answered)?.reply;
  const relevance = relReply?.relevance;

  // Pick job description info
  const portalReply =
    r.answered.find(a => a.reply.portal?.stepInfo)?.reply ??
    r.answered.find(a => a.reply.portal && a.reply.portal.id !== "general")?.reply ??
    r.answered.find(a => a.frameId === 0)?.reply ??
    r.answered[0]?.reply;
  const jobReply =
    relReply ??
    r.answered.find(a => a.reply.job && a.reply.job.description)?.reply ??
    portalReply ??
    r.answered.find(a => a.frameId === 0)?.reply ??
    r.answered[0]?.reply;
  const job = jobReply?.job;

  const audit = tabAudit.audit;

  const primary = r.answered.find(a => a.frameId === 0)?.reply ?? r.answered[0]?.reply;

  return {
    tabCoverage: cov,
    replies: r.answered,
    primary,
    audit,
    portal,
    relevance,
    job,
  };
}

let current: Bank | null = null;
/** True once a refresh has read the bank and contacts and drawn them. Every control that writes waits for it. */
let bankReady = false;
/** The newest refresh; an older one that settles later draws nothing. */
let refreshSeq = 0;
/** The popup is going away: a read that settles after this draws nothing. */
let closed = false;
let jobDescOverflow: OverflowTabindexController | null = null;
let jobDescOverflowTarget: HTMLElement | null = null;
window.addEventListener("pagehide", () => {
  closed = true;
  jobDescOverflow?.disconnect();
  jobDescOverflow = null;
  jobDescOverflowTarget = null;
});
let activeJob: JobInfo | undefined;
let host = "";
let mode: "mac-app" | "browser" = "browser";
let note: string | null = null;
let lastNativeBannerAnnouncement = "";
let activeFilter = "all";
let activeSort = "recent";

function iconSpan(symbol: string): HTMLSpanElement {
  const s = document.createElement("span");
  s.setAttribute("aria-hidden", "true");
  s.textContent = symbol;
  return s;
}

let toastTimer: ReturnType<typeof setTimeout> | undefined;
let toastFrame: number | undefined;
function toast(msg: string): void {
  const el = $("#toast");
  if (!el) return;
  clearTimeout(toastTimer);
  if (toastFrame !== undefined && typeof cancelAnimationFrame === "function") {
    cancelAnimationFrame(toastFrame);
    toastFrame = undefined;
  }
  if (el.textContent === msg) {
    el.textContent = "";
    if (typeof requestAnimationFrame === "function") {
      toastFrame = requestAnimationFrame(() => {
        toastFrame = undefined;
        el.textContent = msg;
      });
    } else {
      el.textContent = msg;
    }
  } else {
    el.textContent = msg;
  }
  el.classList.add("show");
  toastTimer = setTimeout(() => {
    el.classList.remove("show");
    el.textContent = "";
  }, 2400);
}

function flashCopied(btn: HTMLButtonElement | null, text = "✓ Copied", announcement?: string): void {
  if (!btn) return;
  if (!btn.dataset.origHtml) {
    btn.dataset.origHtml = btn.innerHTML;
  }
  btn.textContent = text;
  btn.classList.add("btn-copied");
  const spoken = (announcement ?? text.replace(/^[✓✔]\s*/, "")).trim();
  if (spoken) toast(spoken);
  setTimeout(() => {
    if (btn.dataset.origHtml) {
      btn.innerHTML = btn.dataset.origHtml;
      delete btn.dataset.origHtml;
    }
    btn.classList.remove("btn-copied");
  }, 1600);
}

type Tone = "info" | "ok" | "warn" | "error";

/** One line under the header. `detail` (a raw message) goes in the tooltip, not on screen. */
function status(t: string, tone: Tone = "info", detail = ""): void {
  const el = $("#status");
  if (!el) return;
  el.textContent = t;
  el.dataset.tone = tone;
  el.title = detail;
}

/** An exception shown as a plain sentence; `prefix` names the action that failed. */
function statusError(e: unknown, prefix = ""): void {
  const f = friendlyError(e);
  status(prefix ? `${prefix}: ${f.line}` : f.line, "error", f.detail);
}

/** Show an inline error banner inside a modal (plain copy + raw detail tooltip). */
function showModalError(id: string, err: FriendlyError): void {
  const banner = $(id);
  if (!banner) return;
  banner.textContent = err.line;
  banner.title = err.detail;
  banner.hidden = false;
}

function clearModalError(id: string): void {
  const banner = $(id);
  if (!banner) return;
  banner.hidden = true;
  banner.textContent = "";
  banner.title = "";
}

/** Show a contextual dismissible inline error banner with an optional Retry action. */
function showBannerError(id: string, err: FriendlyError, onRetry?: () => void): void {
  const banner = $(id);
  if (!banner) return;
  const textEl = $(`${id}-text`);
  if (textEl) textEl.textContent = err.line;
  banner.title = err.detail;
  const retryBtn = $(`${id}-retry`) as HTMLButtonElement | null;
  if (retryBtn) {
    retryBtn.hidden = !onRetry;
    retryBtn.disabled = false;
    retryBtn.onclick = onRetry ?? null;
  }
  const dismissBtn = $(`${id}-dismiss`) as HTMLButtonElement | null;
  if (dismissBtn) {
    dismissBtn.onclick = () => clearBannerError(id);
  }
  banner.hidden = false;
}

function bannerFallbacks(id: string, banner: HTMLElement): Array<HTMLElement | null> {
  const activeTabBtn = document.querySelector<HTMLButtonElement>(".tab-btn.active");
  const rescanBtn = $("#btn-rescan");
  if (id === "#answers-error") {
    return [$("#filter"), $("#add-btn"), $("#tab-answers"), activeTabBtn, rescanBtn];
  }
  if (id === "#settings-error") {
    return [$("#selfid"), $("#disabled"), $("#tab-settings"), activeTabBtn, rescanBtn];
  }
  return [banner.closest<HTMLElement>(".tab-pane"), activeTabBtn, rescanBtn];
}

function clearBannerError(id: string): void {
  const banner = $(id);
  if (!banner) return;
  handoffFocus(banner, bannerFallbacks(id, banner), { preventScroll: true });
  banner.hidden = true;
  banner.title = "";
  const textEl = $(`${id}-text`);
  if (textEl) textEl.textContent = "";
  const retryBtn = $(`${id}-retry`) as HTMLButtonElement | null;
  if (retryBtn) {
    retryBtn.onclick = null;
    retryBtn.disabled = false;
  }
}

/** Swap a button's label while it works; returns the restore. The icon stays. */
function busy(btn: HTMLButtonElement | null, label: string, isDisabled?: () => boolean): () => void {
  if (!btn) return () => undefined;
  const lbl = btn.querySelector<HTMLElement>(".lbl");
  const before = lbl?.textContent ?? "";
  const wasDisabled = btn.disabled;
  btn.disabled = true;
  working.add(btn);
  if (lbl) lbl.textContent = label;
  return () => {
    working.delete(btn);
    btn.disabled = isDisabled ? isDisabled() : wasDisabled;
    if (lbl) lbl.textContent = before;
  };
}

function preview(a: Answer): string {
  if (a.sensitivity === "self_id") return "••• (self-ID)";
  const v = a.value.join(", ");
  return v.length > 70 ? v.slice(0, 67) + "…" : v;
}

function categoryOf(a: Answer): "contact" | "work" | "self_id" | "other" {
  if (a.sensitivity === "self_id") return "self_id";
  const intent = intentOf(a.key) || a.labels.map(l => intentOf(l)).find(Boolean);
  if (intent) {
    if (intent === "self_id") return "self_id";
    return "work";
  }
  const k = a.key.toLowerCase();
  const contactTokens = [
    "first name", "last name", "full name", "middle name", "email", "phone",
    "city", "state", "country", "street address", "postal code", "linkedin",
    "github", "website", "current company", "current title",
  ];
  if (contactTokens.some(c => k.includes(c))) return "contact";
  return "other";
}

/** Controls that save, delete, fill or teach: off until the first refresh has read the bank, so none acts on an empty or stale one. */
const BANK_CONTROLS = ["#fill", "#save", "#basic-save", "#add-btn", "#modal-add-save", "#modal-edit-save", "#disabled", "#selfid", "#export", "#import-btn"];
const BANK_LOADING_TITLE = "Waiting for your saved answers to load";
const BANK_UNAVAILABLE_TITLE = "Your saved answers could not be read. Re-scan to try again";
/** Whether the first read is still going or has failed; picks the reason the locked controls give. */
let bankState: "loading" | "failed" = "loading";
/** Set once the loading lock has been released. After that busy() and updateMeter own each control's disabled state. */
let controlsOpened = false;
/** Buttons whose action is running (busy()); a redraw never re-enables one of them. */
const working = new Set<HTMLButtonElement>();
/** Whether the page has a form to fill (the last meter); Fill needs that as well as the bank. */
let formFound = false;

function syncBankControls(): void {
  if (controlsOpened) return;
  for (const sel of BANK_CONTROLS) {
    const control = $(sel) as HTMLButtonElement | HTMLInputElement | null;
    if (!control) continue;
    if (bankReady) {
      if (control.dataset.readyTitle !== undefined) {
        control.title = control.dataset.readyTitle;
        delete control.dataset.readyTitle;
      }
      control.disabled = sel === "#fill" ? !formFound : false;
    } else {
      if (control.dataset.readyTitle === undefined) control.dataset.readyTitle = control.title;
      control.disabled = true;
      control.title = bankState === "failed" ? BANK_UNAVAILABLE_TITLE : BANK_LOADING_TITLE;
    }
  }
  controlsOpened = bankReady;
}

/** What the parts that need the bank say until it is read: not an empty list that looks real. */
function showBankLoading(): void {
  bankState = "loading";
  syncBankControls();
  status("Checking this page and loading your saved answers…");
  $("#count").textContent = "Loading saved answers…";
  $("#storage").textContent = "Reading your saved answers…";
}

/** The first read failed: the parts that need the bank say it is unavailable, not that it is loading and not an empty list. */
function showBankUnavailable(): void {
  bankState = "failed";
  syncBankControls();
  $("#count").textContent = "Saved answers unavailable";
  $("#storage").textContent = "Your saved answers could not be read.";
}

function updateMeter(c: Coverage): void {
  const m = meterModel(c);
  $("#bar-ok").style.width = `${m.okPct}%`;
  $("#bar-rev").style.width = `${m.revPct}%`;
  $("#bar-unk").style.width = `${m.unkPct}%`;
  const percentEl = $("#meter-percent");
  percentEl.textContent = `${m.badge} ready`;
  percentEl.className = `badge meter-badge badge-${m.tone}`;
  $("#meter-subtitle").textContent = m.subtitle;
  $("#stat-ok").textContent = m.ok;
  $("#stat-rev").textContent = m.review;
  $("#stat-unk").textContent = m.fresh;
  const meterTrack = document.querySelector<HTMLElement>(".meter-bar-track");
  if (meterTrack) {
    meterTrack.setAttribute(
      "aria-label",
      c.found > 0
        ? `Form readiness: ${m.badge} ready (${m.ok} ready, ${m.review} to review, ${m.fresh} new)`
        : "Form readiness: no form fields detected",
    );
  }
  formFound = c.found > 0;
  const fillBtn = $("#fill") as HTMLButtonElement;
  fillBtn.disabled = !formFound || !bankReady || working.has(fillBtn);
}

interface AnswerRowElements {
  tr: HTMLTableRowElement;
  keyCell: HTMLTableCellElement;
  valCell: HTMLTableCellElement;
  countCell: HTMLTableCellElement;
  copyBtn: HTMLButtonElement;
  editBtn: HTMLButtonElement;
  delBtn: HTMLButtonElement;
}

const answerRowParts = new WeakMap<HTMLTableRowElement, AnswerRowElements>();

function updateAnswerRow(parts: AnswerRowElements, a: Answer): void {
  parts.tr.dataset.answerKey = a.key;

  parts.keyCell.textContent = a.key;
  parts.keyCell.title = a.labels.join("\n");
  if (a.labels.length > 1) {
    const badge = document.createElement("span");
    badge.className = "badge badge-muted";
    badge.style.marginLeft = "4px";
    badge.textContent = `+${a.labels.length - 1}`;
    badge.title = `${a.labels.length} matching wordings`;
    parts.keyCell.append(badge);
  }

  parts.valCell.textContent = preview(a);
  if (a.review) {
    parts.valCell.className = "review";
    const chip = document.createElement("span");
    chip.className = "badge badge-rev";
    chip.style.marginLeft = "6px";
    chip.textContent = "Review";
    parts.valCell.append(chip);
  } else {
    parts.valCell.className = "";
  }

  parts.countCell.textContent = `${a.fills}`;
  parts.countCell.title = `${a.uses} times used on page, ${a.fills} times submitted`;

  parts.copyBtn.setAttribute("aria-label", `Copy answer for ${a.key}`);
  parts.copyBtn.onclick = async () => {
    try {
      await navigator.clipboard.writeText(a.value.join(", "));
      flashCopied(parts.copyBtn, "✓ Copied");
      toast("Copied to clipboard!");
    } catch {
      toast("Could not copy to clipboard.");
    }
  };

  parts.editBtn.dataset.editKey = a.key;
  parts.editBtn.setAttribute("aria-label", `Edit answer for ${a.key}`);
  parts.editBtn.onclick = () => openEditModal(a);

  parts.delBtn.title = `Forget "${a.key}"`;
  parts.delBtn.setAttribute("aria-label", `Delete answer for ${a.key}`);
  parts.delBtn.disabled = deletingKeys.has(a.key);
  parts.delBtn.onclick = async () => {
    if (!bankReady || parts.delBtn.disabled || deletingKeys.has(a.key)) return;
    const ok = await openConfirmModal({
      title: "Forget Saved Answer?",
      message: `Forget "${a.key}"? Future forms will leave this question blank until you answer it again.`,
      confirmLabel: "Forget Answer",
      destructive: true,
      trigger: parts.delBtn,
    });
    if (!ok) return;
    await runDeleteAnswer(a.key, parts.delBtn);
  };
}

function createAnswerRow(a: Answer): AnswerRowElements {
  const tr = document.createElement("tr");
  const keyCell = document.createElement("td");
  const valCell = document.createElement("td");
  const countCell = document.createElement("td");
  const act = document.createElement("td");

  const copyBtn = document.createElement("button");
  copyBtn.className = "sm";
  copyBtn.textContent = "Copy";
  copyBtn.title = "Copy answer value to clipboard";

  const editBtn = document.createElement("button");
  editBtn.className = "sm";
  editBtn.textContent = "Edit";

  const delBtn = document.createElement("button");
  delBtn.className = "sm danger";
  delBtn.textContent = "Del";

  const actions = document.createElement("div");
  actions.className = "answer-actions";
  actions.append(copyBtn, editBtn, delBtn);
  act.append(actions);
  tr.append(keyCell, valCell, countCell, act);

  const parts: AnswerRowElements = { tr, keyCell, valCell, countCell, copyBtn, editBtn, delBtn };
  answerRowParts.set(tr, parts);
  updateAnswerRow(parts, a);
  return parts;
}

function render(): void {
  if (!current) return;
  const q = ($("#filter") as HTMLInputElement).value.toLowerCase();
  let rows = Object.values(current.answers).filter(a => {
    if (q && !a.key.includes(q) && !a.value.join(" ").toLowerCase().includes(q)) return false;
    if (activeFilter === "all") return true;
    if (activeFilter === "review") return a.review === true;
    return categoryOf(a) === activeFilter;
  });

  // Sorting
  if (activeSort === "alpha") {
    rows.sort((x, y) => x.key.localeCompare(y.key));
  } else if (activeSort === "uses") {
    rows.sort((x, y) => (y.fills + y.uses) - (x.fills + x.uses));
  } else {
    rows.sort((x, y) => y.updatedAt.localeCompare(x.updatedAt));
  }

  const tbody = $("#answers");
  const emptyEl = $("#empty-answers");
  if (emptyEl) emptyEl.hidden = rows.length > 0;

  const activeBefore = document.activeElement as HTMLElement | null;
  const wantedKeys = new Set(rows.map(a => a.key));
  const existing = new Map<string, HTMLTableRowElement>();
  let survivingFocused: HTMLElement | null = null;

  for (const child of Array.from(tbody.children)) {
    const tr = child as HTMLTableRowElement;
    const key = tr.dataset.answerKey;
    if (key !== undefined && wantedKeys.has(key) && !existing.has(key)) {
      existing.set(key, tr);
      if (activeBefore) {
        const parts = answerRowParts.get(tr);
        if (
          activeBefore === parts?.editBtn ||
          activeBefore === parts?.delBtn ||
          activeBefore === parts?.copyBtn ||
          tr.contains(activeBefore)
        ) {
          survivingFocused = activeBefore;
        }
      }
    } else {
      tr.remove();
    }
  }

  let cursor: Element | null = tbody.firstElementChild;
  for (const a of rows) {
    let tr = existing.get(a.key);
    let parts = tr ? answerRowParts.get(tr) : undefined;
    if (!tr || !parts) {
      parts = createAnswerRow(a);
      tr = parts.tr;
    } else {
      updateAnswerRow(parts, a);
    }
    if (tr === cursor) {
      cursor = cursor.nextElementSibling;
    } else {
      tbody.insertBefore(tr, cursor);
    }
  }

  if (
    survivingFocused &&
    document.activeElement !== survivingFocused &&
    survivingFocused.isConnected &&
    !(survivingFocused as HTMLButtonElement).disabled
  ) {
    survivingFocused.focus();
  }

  $("#count").textContent = `${Object.keys(current.answers).length} saved answers`;
  $("#storage").textContent = (mode === "mac-app" ? "Stored by the Vani Apply Mac app." : "Stored in this browser only.") + (note ? ` ${note}` : "");
  const browserOnly = mode === "browser";
  const nativeBanner = $("#native-host-banner");
  const wasHidden = nativeBanner?.hidden ?? true;
  if (nativeBanner) nativeBanner.hidden = !browserOnly;
  const nativeNote = $("#native-host-note");
  const baseNote = "Answers are saved in this browser only. Open Vani Apply or follow the setup guide to sync your answer bank, tracked jobs, and tailored review.";
  const fullNote = note ? `${baseNote} ${note}` : baseNote;
  if (nativeNote) {
    nativeNote.textContent = fullNote;
  }
  if (browserOnly) {
    const bannerAnnouncement = `Not connected to Vani Apply Mac app. ${fullNote}`;
    if (wasHidden || bannerAnnouncement !== lastNativeBannerAnnouncement) {
      lastNativeBannerAnnouncement = bannerAnnouncement;
      announce(bannerAnnouncement);
    }
  } else {
    lastNativeBannerAnnouncement = "";
  }
  const storageActions = $("#storage-connect-actions");
  if (storageActions) storageActions.hidden = !browserOnly;
  const bytes = bankBytes(current);
  $("#size").textContent = `${Math.round(bytes / 1000)} KB`;

  renderBasics();
  ($("#selfid") as HTMLInputElement).checked = current.settings.captureSelfId;
  ($("#disabled") as HTMLInputElement).checked = hostDisabled(current, host);
}

// --- answer delete mutation -----------------------------------------------------------

const deletingKeys = new Set<string>();

function neighborAnswerKey(tbody: HTMLElement, key: string): string | null {
  const rows = Array.from(tbody.children) as HTMLTableRowElement[];
  const idx = rows.findIndex(r => r.dataset.answerKey === key);
  if (idx === -1) return null;
  const next = rows[idx + 1]?.dataset.answerKey;
  if (next !== undefined) return next;
  const prev = rows[idx - 1]?.dataset.answerKey;
  return prev !== undefined ? prev : null;
}

function focusAfterDelete(neighborKey: string | null): void {
  const tbody = $("#answers");
  if (tbody && neighborKey !== null) {
    for (const child of Array.from(tbody.children) as HTMLTableRowElement[]) {
      if (child.dataset.answerKey === neighborKey) {
        const parts = answerRowParts.get(child);
        if (parts && !parts.delBtn.disabled && parts.delBtn.isConnected) {
          parts.delBtn.focus();
          return;
        }
      }
    }
  }
  if (tbody && tbody.firstElementChild) {
    const parts = answerRowParts.get(tbody.firstElementChild as HTMLTableRowElement);
    if (parts && !parts.delBtn.disabled && parts.delBtn.isConnected) {
      parts.delBtn.focus();
      return;
    }
  }
  const addBtn = $("#add-btn") as HTMLButtonElement | null;
  if (addBtn && !addBtn.disabled && addBtn.isConnected) {
    addBtn.focus();
    return;
  }
  const filterInput = $("#filter") as HTMLInputElement | null;
  if (filterInput && !filterInput.disabled && filterInput.isConnected) {
    filterInput.focus();
  }
}

async function runDeleteAnswer(key: string, triggerBtn?: HTMLButtonElement | null): Promise<void> {
  if (!bankReady || deletingKeys.has(key)) return;
  deletingKeys.add(key);
  const retryBtn = $("#answers-error-retry") as HTMLButtonElement | null;
  if (triggerBtn) triggerBtn.disabled = true;
  if (retryBtn) retryBtn.disabled = true;
  let deleted = false;
  let failed = false;
  let neighborKey: string | null = null;
  try {
    const res = await bgMutate(
      { type: "deleteAnswer", key },
      `Could not delete "${key}". Try again.`,
    );
    if (!res.ok) {
      failed = true;
      showBannerError("#answers-error", res.error, () => {
        void runDeleteAnswer(key, $("#answers-error-retry") as HTMLButtonElement | null);
      });
    } else {
      const tbody = $("#answers");
      neighborKey = tbody ? neighborAnswerKey(tbody, key) : null;
      clearBannerError("#answers-error");
      toast("Answer deleted.");
      await refresh({ reloadContacts: false });
      deleted = true;
    }
  } finally {
    deletingKeys.delete(key);
    if (triggerBtn) triggerBtn.disabled = false;
    if (retryBtn) retryBtn.disabled = false;
  }
  if (failed) {
    const retryTarget = $("#answers-error-retry") as HTMLButtonElement | null;
    if (retryTarget && !retryTarget.hidden && !retryTarget.disabled && retryTarget.isConnected) {
      retryTarget.focus();
    } else if (triggerBtn && !triggerBtn.disabled && triggerBtn.isConnected) {
      triggerBtn.focus();
    }
  } else if (deleted) {
    focusAfterDelete(neighborKey);
  }
}

// --- interactive confirm modal --------------------------------------------------------

interface ConfirmModalOptions {
  title: string;
  message: string;
  confirmLabel: string;
  destructive?: boolean;
  trigger?: HTMLElement | null;
}

/** Resolves the pending openConfirmModal() promise; set only while the dialog is open. */
let confirmResolve: ((confirmed: boolean) => void) | null = null;
let confirmAnswer = false;

const confirmModal = createModalController($("#modal-confirm") as HTMLDialogElement, {
  onClose: () => {
    const resolve = confirmResolve;
    confirmResolve = null;
    resolve?.(confirmAnswer);
  },
});

function finishConfirm(confirmed: boolean): void {
  if (!confirmResolve) return;
  confirmAnswer = confirmed;
  confirmModal.close();
}

$("#modal-confirm-ok").onclick = () => finishConfirm(true);
$("#modal-confirm-cancel").onclick = () => finishConfirm(false);
$("#modal-confirm-close").onclick = () => finishConfirm(false);

/** One confirmation at a time: a second request declines the first. Escape and backdrop clicks decline. */
function openConfirmModal(opts: ConfirmModalOptions): Promise<boolean> {
  if (confirmResolve) finishConfirm(false);
  ($("#modal-confirm-title") as HTMLElement).textContent = opts.title;
  ($("#modal-confirm-body") as HTMLElement).textContent = opts.message;
  const okBtn = $<HTMLButtonElement>("#modal-confirm-ok");
  okBtn.textContent = opts.confirmLabel;
  okBtn.className = opts.destructive === false ? "primary" : "danger";
  confirmAnswer = false;
  return new Promise<boolean>(resolve => {
    confirmResolve = resolve;
    confirmModal.open({
      initialFocus: $<HTMLButtonElement>("#modal-confirm-cancel"),
      fallbackFocus: () => opts.trigger ?? null,
    });
  });
}

// --- interactive edit modal -----------------------------------------------------------

let editingKey: string | null = null;
function editFallbackFocus(key: string | null): HTMLElement | null {
  if (key) {
    for (const el of document.querySelectorAll<HTMLButtonElement>("#answers button[data-edit-key]")) {
      if (el.dataset.editKey === key) return el;
    }
  }
  return ($("#answers button") as HTMLElement | null) ?? ($("#add-btn") as HTMLElement | null) ?? ($("#filter") as HTMLElement | null);
}

const editValueInput = $("#edit-value") as HTMLTextAreaElement;
const editValueError = $("#edit-value-error");
clearOnInput(editValueInput, editValueError);

function clearEditFieldErrors(): void {
  clearFieldError(editValueInput, editValueError);
}

const editModal = createModalController($("#modal-edit") as HTMLDialogElement, {
  onClose: () => {
    editingKey = null;
    clearModalError("#modal-edit-error");
    clearEditFieldErrors();
  },
  fallbackFocus: () => editFallbackFocus(null),
});

function openEditModal(a: Answer): void {
  editingKey = a.key;
  clearModalError("#modal-edit-error");
  clearEditFieldErrors();
  ($("#edit-key") as HTMLInputElement).value = a.key;
  editValueInput.value = a.value.join(", ");
  ($("#edit-review") as HTMLInputElement).checked = !!a.review;
  editModal.open({
    initialFocus: editValueInput,
    fallbackFocus: () => editFallbackFocus(a.key),
  });
}

function closeEditModal(): void {
  clearModalError("#modal-edit-error");
  clearEditFieldErrors();
  editModal.close();
}

$("#modal-edit-close").onclick = closeEditModal;
$("#modal-edit-cancel").onclick = closeEditModal;
$("#modal-edit-save").onclick = async () => {
  if (!bankReady || !editingKey) return;
  const saveBtn = $("#modal-edit-save") as HTMLButtonElement;
  if (saveBtn.disabled || working.has(saveBtn)) return;
  const key = editingKey;
  clearModalError("#modal-edit-error");
  const next = editValueInput.value.trim();
  const review = ($("#edit-review") as HTMLInputElement).checked;
  const a = current ? ownAnswer(current.answers, key) : undefined;
  const kind = a?.kind ?? "text";
  const val = kind === "checkbox" || kind === "select" || kind === "radio"
    ? next.split(",").map(s => s.trim()).filter(Boolean)
    : [next];
  if (!validateFields([
    {
      control: editValueInput,
      errorEl: editValueError,
      message: !next || val.length === 0 ? "Answer value is required." : null,
    },
  ])) {
    return;
  }
  const done = busy(saveBtn, "Saving…");
  try {
    const res = await bgMutate(
      { type: "editAnswer", key, value: val, review },
      "Could not save your changes. Try again.",
    );
    if (!res.ok) {
      if (editingKey === key) showModalError("#modal-edit-error", res.error);
      return;
    }
    if (editingKey === key) closeEditModal();
    toast("Answer updated.");
    await refresh({ reloadContacts: false });
  } finally {
    done();
  }
};

// --- interactive add modal -------------------------------------------------------------

const addLabelInput = $("#add-label") as HTMLInputElement;
const addLabelError = $("#add-label-error");
const addValueInput = $("#add-value") as HTMLTextAreaElement;
const addValueError = $("#add-value-error");
clearOnInput(addLabelInput, addLabelError);
clearOnInput(addValueInput, addValueError);

function clearAddFieldErrors(): void {
  clearFieldError(addLabelInput, addLabelError);
  clearFieldError(addValueInput, addValueError);
}

const addModal = createModalController($("#modal-add") as HTMLDialogElement, {
  onClose: () => {
    clearModalError("#modal-add-error");
    clearAddFieldErrors();
  },
  fallbackFocus: () => ($("#add-btn") as HTMLElement | null) ?? ($("#filter") as HTMLElement | null) ?? ($("#fill") as HTMLElement | null),
});

function openAddModal(label?: string): void {
  if (!bankReady) return;
  clearModalError("#modal-add-error");
  clearAddFieldErrors();
  addLabelInput.value = typeof label === "string" ? label : "";
  addValueInput.value = "";
  ($("#add-review") as HTMLInputElement).checked = false;
  const initialFocus = typeof label === "string" && label
    ? addValueInput
    : addLabelInput;
  addModal.open({ initialFocus });
}

function closeAddModal(): void {
  clearModalError("#modal-add-error");
  clearAddFieldErrors();
  addModal.close();
}

$("#add-btn").onclick = () => openAddModal();
$("#modal-add-close").onclick = closeAddModal;
$("#modal-add-cancel").onclick = closeAddModal;
$("#modal-add-save").onclick = async () => {
  if (!bankReady) return;
  const saveBtn = $("#modal-add-save") as HTMLButtonElement;
  if (saveBtn.disabled || working.has(saveBtn)) return;
  clearModalError("#modal-add-error");
  const label = addLabelInput.value.trim();
  const val = addValueInput.value.trim();
  const review = ($("#add-review") as HTMLInputElement).checked;
  if (!validateFields([
    { control: addLabelInput, errorEl: addLabelError, message: label ? null : "Question or field label is required." },
    { control: addValueInput, errorEl: addValueError, message: val ? null : "Answer value is required." },
  ])) {
    return;
  }
  const f: FieldInfo = {
    kind: "text",
    label,
    name: "",
    autocomplete: "",
    automationId: "",
    options: [],
    required: false,
    value: [val],
  };
  const done = busy(saveBtn, "Adding…");
  try {
    const cap = await bgMutate<CaptureReply>(
      {
        type: "capture",
        host: BASICS_HOST,
        fields: [f],
      },
      "Could not save answer. Try again.",
    );
    if (!cap.ok || !("added" in cap.data)) {
      const err = cap.ok ? friendlyError("", "Could not save answer. Try again.") : cap.error;
      showModalError("#modal-add-error", err);
      return;
    }
    if (review) {
      const key = answerKey(f);
      const ed = await bgMutate(
        { type: "editAnswer", key, value: [val], review: true },
        "Answer was saved, but the review flag could not be set. Try again.",
      );
      if (!ed.ok) {
        showModalError("#modal-add-error", ed.error);
        await refresh({ reloadContacts: false });
        return;
      }
    }
    closeAddModal();
    toast("Answer added to bank.");
    await refresh({ reloadContacts: false });
  } finally {
    done();
  }
};

// --- your basics ---------------------------------------------------------------------

let basicsTyped = false;
/** Contact values read from Jarvis. Null means that read did not run, so the boxes are not shown as empty. */
let contactOverlay: Record<string, string> | null = null;
let copyTask: Promise<void> | null = null;

function basicInput(id: string): HTMLInputElement | HTMLSelectElement | null {
  return $(`#basic-${id}`) as HTMLInputElement | HTMLSelectElement | null;
}

function option(value: string, text = value): HTMLOptionElement {
  const o = document.createElement("option");
  o.value = value;
  o.textContent = text;
  return o;
}

/** One row per basic, in its group: a dropdown where the answer is a choice, else a text box. */
function buildBasics(): void {
  for (const b of BASICS) {
    const label = document.createElement("label");
    label.htmlFor = `basic-${b.id}`;
    label.textContent = b.label;
    let box: HTMLInputElement | HTMLSelectElement;
    if (b.options) {
      box = document.createElement("select");
      box.append(option("", "—"), ...b.options.map(o => option(o)));
      box.onchange = () => { basicsTyped = true; };
      box.onkeydown = (e) => {
        if (e.key === "Enter") {
          e.preventDefault();
          void saveBasics();
        }
      };
    } else {
      box = document.createElement("input");
      box.type = b.kind === "email" || b.kind === "tel" || b.kind === "url" ? b.kind : "text";
      box.setAttribute("autocomplete", b.autocomplete || "off");
      if (b.list) box.placeholder = "Go, Rust, SQL";
      box.oninput = () => { basicsTyped = true; };
      box.onkeydown = (e) => {
        if (e.key === "Enter") {
          e.preventDefault();
          void saveBasics();
        }
      };
    }
    box.id = `basic-${b.id}`;
    const group = $(`#basic-${b.group}`);
    if (b.list) {
      const hint = document.createElement("div");
      hint.id = `basic-${b.id}-hint`;
      hint.className = "field-hint grid-hint";
      hint.textContent = "Comma-separated, such as Go, Rust, SQL";
      addDescribedBy(box, hint.id);
      group?.append(label, box, hint);
    } else {
      group?.append(label, box);
    }
  }
}

function renderBasics(): void {
  const v = basicsValues(current, contactOverlay);
  if (!basicsTyped) {
    for (const b of BASICS) {
      const box = basicInput(b.id);
      if (!box) continue;
      const saved = v[b.id] ?? "";
      if (box instanceof HTMLSelectElement && saved && !Array.from(box.options).some(o => o.value === saved)) {
        box.append(option(saved));
      }
      box.value = saved;
    }
  }
  const selfIdBox = $("#basic-selfid-box");
  if (selfIdBox) selfIdBox.hidden = !current?.settings.captureSelfId;
}

let savingBasics = false;

async function saveBasics(): Promise<void> {
  if (savingBasics || !bankReady) return; // Enter and the button both save: one capture at a time; nothing saves before the bank is read
  const out = $("#basic-status");
  const button = $<HTMLButtonElement>("#basic-save");
  const values: Record<string, string> = {};
  for (const b of BASICS) {
    const el = basicInput(b.id);
    if (el) values[b.id] = el.value;
  }
  const saved = basicsValues(current, contactOverlay);
  const edits = contactEdits(values, saved);
  const allFields = basicsFields(values, saved);
  const groupOf = (f: FieldInfo) => BASICS.find(b => b.label === f.label);
  let fields = allFields.filter(f => groupOf(f)?.group !== "contact");
  const basicsVisible = (): boolean => !!out && ($("#tab-basics")?.classList?.contains("active") ?? false);
  if (fields.length === 0 && edits.puts.length === 0 && edits.cleared.length === 0) {
    if (out) out.textContent = "Nothing new to save.";
    if (!basicsVisible()) toast("No changes in basics.");
    return;
  }
  savingBasics = true;
  if (button) button.disabled = true;
  if (out) out.textContent = "Saving basics...";
  const putNotes: string[] = [];
  let storedPuts = 0;
  // A contact Jarvis could not store is saved with the answers instead, as before Jarvis: Fill reads it from there
  // whenever Jarvis cannot be asked (fill.ts), so it is never lost.
  const unstored = new Set<string>();
  let noJarvis = edits.puts.length > 0;
  let abortedNoJarvis = false;
  const putResults = await mapBounded(
    edits.puts,
    CONTACTS_CONCURRENCY,
    async put => {
      const raw = await bg({ type: "contacts", op: "put", key: put.key, text: put.text }).catch(() => null);
      if (noJarvisHere(raw)) abortedNoJarvis = true;
      return raw;
    },
    () => abortedNoJarvis,
  );
  const nextOverlay = { ...(contactOverlay ?? saved) };
  for (let i = 0; i < edits.puts.length; i++) {
    const put = edits.puts[i]!;
    const raw = putResults[i];
    if (abortedNoJarvis && raw === undefined) {
      unstored.add(idForJarvis(put.key));
      continue;
    }
    noJarvis &&= noJarvisHere(raw);
    if (putStored(raw)) {
      storedPuts++;
      nextOverlay[idForJarvis(put.key)] = put.text;
    } else {
      unstored.add(idForJarvis(put.key));
    }
  }
  if (storedPuts > 0) contactOverlay = nextOverlay;
  const fallback = contactFallback(allFields, unstored, noJarvis);
  fields = [...fields, ...fallback.fields];
  if (fallback.note) putNotes.push(fallback.note);
  if (edits.cleared.length > 0) putNotes.push("A stored contact cannot be cleared from here.");
  if (fields.length === 0 && storedPuts === 0) {
    savingBasics = false;
    if (button) button.disabled = false;
    const why = putNotes[0] ?? NOT_RUN_NOTE;
    if (out) out.textContent = why;
    if (!basicsVisible()) toast(why);
    return;
  }
  let reply: unknown;
  try {
    reply = fields.length > 0 ? await bg<CaptureReply | { error?: string } | undefined>({ type: "capture", host: BASICS_HOST, fields }) : { added: 0, updated: 0, skippedSecret: 0, skippedSelfId: 0, skippedEmpty: 0 };
  } catch (e) {
    reply = { error: friendlyError(e, "the extension did not answer").detail || "the extension did not answer" };
  } finally {
    savingBasics = false;
    if (button) button.disabled = false;
  }
  const o = basicsSaveOutcome(reply);
  const extra = putNotes.length ? ` ${putNotes[0]}` : storedPuts ? ` Saved ${storedPuts} contact ${storedPuts === 1 ? "value" : "values"} in Jarvis.` : "";
  if (out) out.textContent = `${o.status}${extra}`;
  if (!basicsVisible()) toast(o.toast + extra);
  if (!o.saved) return; // what was typed stays in the boxes for another try
  basicsTyped = false;
  // The save landed; a failure to redraw from the bank is reported as that, not as a failed save.
  try {
    await refresh({ reloadContacts: unstored.size > 0 && !noJarvis });
  } catch (e) {
    if (out) out.textContent = `${o.status} The list could not be redrawn: ${friendlyError(e).line}`;
  }
}

/** Maximum concurrent native contact calls from the popup (matches nativeport.ts maxInFlight). */
const CONTACTS_CONCURRENCY = 4;

/**
 * Run `fn` over `items` with at most `limit` in flight at once, preserving result order.
 * Once `stop()` returns true, no further items are started.
 */
async function mapBounded<T, R>(
  items: readonly T[],
  limit: number,
  fn: (item: T, index: number) => Promise<R>,
  stop: () => boolean = () => false,
): Promise<Array<R | undefined>> {
  const out = new Array<R | undefined>(items.length);
  let next = 0;
  const worker = async (): Promise<void> => {
    while (!stop()) {
      const i = next++;
      if (i >= items.length) return;
      out[i] = await fn(items[i]!, i);
    }
  };
  const count = Math.min(Math.max(1, limit), items.length);
  await Promise.all(Array.from({ length: count }, worker));
  return out;
}

type ContactsLoadResult =
  | { ok: true; overlay: Record<string, string> }
  | { ok: false; errorMsg?: string };

async function refresh(opts: { reloadContacts?: boolean; fresh?: boolean } = {}): Promise<void> {
  const mine = ++refreshSeq;
  let aborted = false;
  // An older read that settles after a newer one started, or after the popup went away, draws nothing.
  const stale = (): boolean => closed || aborted || mine !== refreshSeq;
  const shouldLoadContacts = opts.reloadContacts !== false;
  const bankPromise = bg<{ bank?: Bank; mode?: "mac-app" | "browser"; note?: string | null; error?: string }>(
    opts.fresh ? { type: "getBank", fresh: true } : { type: "getBank" },
  );
  const contactsPromise: Promise<ContactsLoadResult | null> = shouldLoadContacts ? loadContacts(stale) : Promise.resolve(null);
  let r: { bank?: Bank; mode?: "mac-app" | "browser"; note?: string | null; error?: string };
  try {
    r = await bankPromise;
  } catch (e) {
    aborted = true;
    if (closed || mine !== refreshSeq) return; // a read that was superseded fails quietly; the current one's failure propagates
    throw e;
  }
  if (stale()) return;
  if (r.error || !r.bank) {
    aborted = true;
    status("Could not read your saved answers.", "error", r.error ?? "no reply from the extension");
    if (!bankReady) showBankUnavailable();
    return;
  }
  // The bank is held until its contacts are read too: nothing draws or acts on a bank whose contact overlay is still missing.
  const bank = r.bank;
  const contactsResult = await contactsPromise;
  if (stale()) return;
  let contactsRead = false;
  if (contactsResult) {
    if (contactsResult.ok) {
      contactOverlay = contactsResult.overlay;
      contactsRead = true;
    } else {
      if (!contactOverlay) contactOverlay = null;
      const out = $("#basic-status");
      if (out && !out.textContent && contactsResult.errorMsg) out.textContent = contactsResult.errorMsg;
    }
  }
  current = bank;
  prefillJobSites(current);
  mode = r.mode ?? "browser";
  note = r.note ?? null;
  if (contactsRead) void copyContactsOnce();
  bankReady = true;
  syncBankControls();
  render();
  renderDashboard();
}

function idForJarvis(key: string): string {
  return Object.entries(CONTACT_BY_ID).find(([, jarvis]) => jarvis === key)?.[0] ?? key;
}

/** Read stored contact keys. A failed read leaves the overlay unchanged so blank boxes are not an empty catalog. */
async function loadContacts(stale: () => boolean = () => false): Promise<ContactsLoadResult> {
  const listed = await bg<{ keys?: string[]; error?: string }>({ type: "contacts", op: "list" }).catch(() => null);
  if (stale()) return { ok: false };
  if (!listed || listed.error || !Array.isArray(listed.keys)) {
    // A failed read is not an empty catalog. Keep values a put just stored.
    const errorMsg = listed && typeof listed.error === "string" && listed.error.includes("bank executable is missing")
      ? `${NOT_RUN_NOTE}: bank executable is missing`
      : NOT_RUN_NOTE;
    return { ok: false, errorMsg };
  }
  const overlay: Record<string, string> = {};
  for (const id of Object.keys(CONTACT_BY_ID)) overlay[id] = "";
  let failed = false;
  let missingExec = false;
  const replies = await mapBounded(
    listed.keys,
    CONTACTS_CONCURRENCY,
    async key => {
      const got = await bg<{ text?: string; error?: string }>({ type: "contacts", op: "get", key }).catch(() => null);
      if (stale()) return null;
      if (!got || got.error || typeof got.text !== "string") {
        failed = true;
        if (got?.error?.includes("bank executable is missing")) missingExec = true;
        return null;
      }
      return got.text;
    },
    () => stale() || failed,
  );
  if (stale()) return { ok: false };
  if (failed) {
    return { ok: false, errorMsg: missingExec ? `${NOT_RUN_NOTE}: bank executable is missing` : NOT_RUN_NOTE };
  }
  for (let i = 0; i < listed.keys.length; i++) {
    const text = replies[i];
    if (typeof text !== "string") return { ok: false, errorMsg: NOT_RUN_NOTE };
    overlay[idForJarvis(listed.keys[i]!)] = text;
  }
  return { ok: true, overlay };
}

function copyContactsOnce(): Promise<void> {
  if (!copyTask) copyTask = runCopy();
  return copyTask;
}

async function runCopy(): Promise<void> {
  if (!current) return;
  const flag = await bg<{ copied?: boolean }>({ type: "contactsCopied" }).catch(() => null);
  if (flag?.copied) return;
  const items = contactItems(current);
  if (items.length === 0) {
    await bg({ type: "contactsCopied", set: true });
    return;
  }
  const imported = readImport(await bg({ type: "contacts", op: "import", items }).catch(() => null));
  if (!imported.ok) {
    copyTask = null;
    const out = $("#basic-status");
    if (out) out.textContent = imported.note;
    return;
  }
  await bg({ type: "contactsCopied", set: true });
  for (const key of imported.stored) {
    const answer = ANSWER_KEY_BY_JARVIS[key];
    if (answer && current && ownAnswer(current.answers, answer)) {
      await bg({ type: "deleteAnswer", key: answer });
      delete current.answers[answer];
    }
  }
}

// --- home tab: which blocks show, and the dashboard -------------------------------------

function homeFocusFallbacks(): Array<HTMLElement | null> {
  return [
    $("#tab-page"),
    document.querySelector<HTMLButtonElement>(".tab-btn.active"),
    $("#btn-rescan"),
  ];
}

/** Show the blocks the view calls for and hide the rest. home.ts decides the view; this only toggles. */
function setHomeView(view: HomeView): void {
  const s = viewSections(view);
  const outgoing: Array<HTMLElement | null> = [];
  if (!s.form) outgoing.push($("#form-view"), $("#form-extra"), $("#missed-card"));
  if (!s.job) outgoing.push($("#job-area"));
  if (!s.dashboard) outgoing.push($("#home-empty-card"));
  const focusedOutgoing = outgoing.find(el => hasFocusWithin(el)) ?? null;
  $("#tab-page").dataset.view = view;
  $("#form-view").hidden = !s.form;
  $("#form-extra").hidden = !s.form;
  $("#job-area").hidden = !s.job;
  $("#home-empty-card").hidden = !s.dashboard;
  if (!s.form) $("#missed-card").style.display = "none";
  const h = homeHeadline(view, host);
  $("#home-title").textContent = h.title;
  $("#home-desc").textContent = h.desc;
  renderDashboard();
  if (focusedOutgoing) {
    handoffFocus(focusedOutgoing, homeFocusFallbacks(), { hadFocus: true, preventScroll: true });
  }
}

/** Profile completeness, saved-answer counts and the next step, from the bank the background returned. Nothing when it could not be read. */
function renderDashboard(): void {
  const card = $("#home-profile");
  if (current === null) {
    handoffFocus(card, [$("#btn-goto-basics"), ...homeFocusFallbacks()], { preventScroll: true });
  }
  card.hidden = current === null;
  if (!current) return;
  const c = basicsCompleteness(current, contactOverlay);
  const s = bankSummary(current);
  const step = nextStep(c, s);
  const pct = $("#profile-pct");
  pct.textContent = `${c.pct}%`;
  pct.className = `badge badge-${c.pct >= 70 ? "ok" : c.pct > 0 ? "rev" : "muted"}`;
  $("#profile-bar").style.width = `${c.pct}%`;
  $("#profile-track").setAttribute("aria-valuenow", String(c.pct));
  $("#profile-text").textContent = step ? step.text : "Your basics are saved, so Fill can complete the usual first fields.";
  const answers = `${compactCount(s.answers)} saved ${s.answers === 1 ? "answer" : "answers"}`;
  $("#profile-meta").textContent = `${c.filled} of ${c.total} basics · ${answers} · ${mode === "mac-app" ? "kept by the Mac app" : "kept in this browser"}`;
  const next = $("#btn-profile-next");
  if (step === null) {
    handoffFocus(next, [$("#btn-goto-basics"), ...homeFocusFallbacks()], { preventScroll: true });
  }
  next.hidden = step === null;
  if (step) {
    next.textContent = step.button;
    next.dataset.tab = step.tab;
  }
  $("#answers-label").textContent = s.answers > 0 ? answers : "Saved answers";
}

function openTab(name: string): void {
  document.querySelector<HTMLButtonElement>(`.tab-btn[data-tab="${name}"]`)?.click();
}

function chipFor(offer: PageQuestion["offer"]): string {
  if (offer === "regenerate") return "q-chip on";
  if (offer === "replace" || offer === "needs-posting") return "q-chip warn";
  return "q-chip";
}

const CHIP_TEXT: Record<PageQuestion["offer"], string> = {
  draft: "Empty",
  regenerate: "Drafted",
  replace: "Your text",
  "needs-posting": "No posting",
  choice: "Choice",
  manual: "By hand",
  other: "On the page",
};

/** Ask one frame to open the draft editor. A row with no frame is not fanned out. */
async function askDraftField(q: PageQuestion, button: HTMLButtonElement): Promise<void> {
  if (q.frameId === undefined) {
    toast("Open the question list on the page to draft this one.");
    return;
  }
  const before = button.textContent ?? "";
  button.disabled = true;
  button.textContent = "Opening…";
  try {
    const r = await toFrames<{ ok?: boolean; error?: string }>(
      { type: "draftField", label: q.label, ordinal: q.ordinal },
      { registered, frameId: q.frameId },
    );
    const replies = r.answered.map(a => a.reply);
    const err = draftStartError(replies);
    if (err) {
      const failed = r.failed[0]?.error;
      toast(failed && replies.length === 0 ? failed : err);
      return;
    }
    toast("The draft is opening on the page. Read it, then insert it. Nothing is submitted for you.");
  } catch (e) {
    toast(e instanceof Error ? e.message : String(e));
  } finally {
    button.disabled = false;
    button.textContent = before;
  }
}

function questionItem(q: PageQuestion): HTMLElement {
  const offer = isDraftOffer(q.offer) ? q.offer : "other";
  const li = document.createElement("li");
  li.className = "q-row";
  const top = document.createElement("div");
  top.className = "q-top";
  const text = document.createElement("div");
  text.className = "q-label";
  const label = document.createElement("div");
  label.textContent = q.label;
  label.title = q.label;
  const chip = document.createElement("span");
  chip.className = chipFor(offer);
  chip.textContent = CHIP_TEXT[offer];
  text.append(label, chip);
  const actions = document.createElement("div");
  actions.className = "q-actions";
  const buttonLabel = draftButton(offer);
  const prose = offer === "draft" || offer === "regenerate" || offer === "replace" || offer === "needs-posting";
  if (buttonLabel) {
    const draftBtn = document.createElement("button");
    draftBtn.type = "button";
    draftBtn.className = offer === "regenerate" || offer === "draft" ? "sm accent" : "sm";
    draftBtn.textContent = buttonLabel;
    draftBtn.title = q.note;
    draftBtn.disabled = !draftEnabled(offer);
    if (draftEnabled(offer)) draftBtn.addEventListener("click", () => { void askDraftField(q, draftBtn); });
    actions.append(draftBtn);
  }
  const tailorable = prose ? templateTailoring(q.label, activeJob?.company) : null;
  if (tailorable) {
    const decision = openAnswerFill({ label: q.label, companyName: activeJob?.company });
    const tb = document.createElement("button");
    tb.type = "button";
    tb.className = "sm";
    tb.textContent = "Why blank";
    tb.title = decision.reason ?? OPEN_ANSWER_HOLD;
    tb.addEventListener("click", () => {
      const again = openAnswerFill({ label: q.label, companyName: activeJob?.company });
      toast(again.reason ?? OPEN_ANSWER_HOLD);
    });
    actions.append(tb);
  }
  if (q.note !== UNDRAFTED_NOTE) {
    const save = document.createElement("button");
    save.type = "button";
    save.className = "sm";
    save.textContent = "Answer";
    save.title = bankReady ? `Save an answer for "${q.label}"` : bankState === "failed" ? BANK_UNAVAILABLE_TITLE : BANK_LOADING_TITLE;
    save.disabled = !bankReady;
    save.addEventListener("click", () => openAddModal(q.label));
    actions.append(save);
  }
  top.append(text, actions);
  li.append(top);
  // A reason a saved answer was not used (match.whyNoMatch) leads, in place of the offer's generic note.
  for (const line of noteLines(q)) {
    const note = document.createElement("p");
    note.className = "q-note";
    note.textContent = line;
    li.append(note);
  }
  return li;
}

/** Per-page breakdown and the questions with no saved answer. */
function renderCoverage(c: Coverage): void {
  const list = $("#unknown");
  list.textContent = "";
  for (const q of questionRows(c)) list.append(questionItem(q));
  if (c.unknown > c.unknownLabels.length) {
    const li = document.createElement("li");
    li.className = "q-note";
    li.textContent = `+${c.unknown - c.unknownLabels.length} more not listed. The scan stopped at ${c.unknownLabels.length}.`;
    list.append(li);
  }
  const manuals = Array.isArray(c.manualQuestions)
    ? c.manualQuestions
    : c.manualLabels.map(label => ({ label, offer: "manual" as const, note: "Fill this one by hand." }));
  for (const q of manuals) list.append(questionItem(q));
  for (const q of (Array.isArray(c.held) ? c.held : [])) list.append(questionItem(q));
  const card = $("#coverage");
  const heldCount = Array.isArray(c.held) ? c.held.length : 0;
  card.hidden = c.unknown === 0 && c.manual === 0 && heldCount === 0;
  updateMeter(c);
}

/** Which frame found what, when the form is not all in the top frame. */
function renderFrames(t: TabCoverage): void {
  const list = $("#frames");
  list.textContent = "";
  const unanswered = t.asked - t.answered;
  if (t.frames.length > 1) {
    for (const f of t.frames) {
      const li = document.createElement("li");
      li.textContent = `${f.frameId === 0 ? "This page" : "Frame"} (${f.host || "?"}): ${coverageLine(f.coverage)}`;
      list.append(li);
    }
  }
  if (unanswered > 0 && t.frames.length > 0) {
    const li = document.createElement("li");
    li.textContent = `${unanswered} of ${t.asked} frames running Vani did not answer in time; their fields are not counted.`;
    list.append(li);
  }
  $("#framebox").hidden = list.childElementCount === 0;
}

function hideAppliedRow(row: HTMLElement): void {
  handoffFocus(row, homeFocusFallbacks(), { preventScroll: true });
  row.hidden = true;
}

/**
 * A page Vani tracks as a job: offer to mark it Applied.
 */
async function appliedRow(tabId: number, url: string | undefined, seq: number): Promise<void> {
  const row = $("#applied");
  const text = $("#applied-text");
  const yes = $("#applied-yes") as HTMLButtonElement;
  const no = $("#applied-no") as HTMLButtonElement;
  hideAppliedRow(row);
  let offer = (await bg<{ offer?: Offer | null }>({ type: "appliedPending", tabId }).catch(() => undefined))?.offer ?? null;
  if (closed || seq !== rescanSeq) return;
  if (!offer && url) {
    const r = await bg<{ offer?: Offer | null }>({ type: "appliedSignal", url, tabId }).catch(() => undefined);
    if (closed || seq !== rescanSeq) return;
    offer = r?.offer ?? null;
  }
  if (!offer) {
    hideAppliedRow(row);
    return;
  }
  const subject = offerSubject(offer);
  text.textContent = `Tracked job on this page: ${subject}.`;
  yes.hidden = no.hidden = false;
  yes.disabled = no.disabled = false;
  row.hidden = false;
  yes.onclick = async () => {
    if (closed || seq !== rescanSeq) return;
    handoffFocus(row, homeFocusFallbacks(), { preventScroll: true });
    yes.disabled = no.disabled = true;
    const r: { ok?: boolean; error?: string; code?: string } | undefined = await bg<{ ok?: boolean; error?: string; code?: string }>({ type: "appliedMark", tabId, key: offer.key })
      .catch((e: unknown) => ({ error: e instanceof Error ? e.message : String(e) }));
    if (closed || seq !== rescanSeq) return;
    if (r?.code === "offer_changed") {
      // The tab now holds another job: show that one (or nothing), which needs its own click.
      await appliedRow(tabId, undefined, seq);
      return;
    }
    if (r?.ok) {
      text.textContent = `Marked ${subject} as Applied.`;
      handoffFocus(row, homeFocusFallbacks(), { preventScroll: true });
      yes.hidden = no.hidden = true;
      toast(`Marked ${subject} as Applied!`);
    } else {
      text.textContent = `Could not mark it Applied: ${r?.error ?? "no reply"}`;
      yes.disabled = no.disabled = false;
    }
  };
  no.onclick = async () => {
    if (closed || seq !== rescanSeq) return;
    await bg({ type: "appliedDismiss", tabId }).catch(() => undefined);
    if (closed || seq !== rescanSeq) return;
    hideAppliedRow(row);
  };
}

function initTabs(): void {
  const tabs = Array.from(document.querySelectorAll<HTMLButtonElement>(".tab-btn"));
  const activateTab = (btn: HTMLButtonElement): void => {
    const target = btn.dataset.tab;
    if (!target) return;
    if (basicsTyped && target !== "basics") {
      void saveBasics();
    }
    const panes = Array.from(document.querySelectorAll<HTMLElement>(".tab-pane"));
    const outgoingPane = panes.find(p => p.classList.contains("active")) ?? null;
    const targetPane = panes.find(p => p.id === `tab-${target}`) ?? document.querySelector<HTMLElement>(`#tab-${target}`);
    const hadFocus = !!outgoingPane && outgoingPane !== targetPane && hasFocusWithin(outgoingPane);
    tabs.forEach(t => {
      const selected = t === btn;
      t.classList.toggle("active", selected);
      t.setAttribute("aria-selected", String(selected));
      t.setAttribute("tabindex", selected ? "0" : "-1");
    });
    panes.forEach(pane => {
      pane.classList.toggle("active", pane.id === `tab-${target}`);
    });
    if (hadFocus) {
      handoffFocus(outgoingPane, [targetPane, btn, $("#btn-rescan")], { hadFocus: true, preventScroll: true });
    }
  };
  tabs.forEach((btn, idx) => {
    btn.onclick = () => activateTab(btn);
    btn.onkeydown = (e: KeyboardEvent) => {
      if (e.altKey || e.ctrlKey || e.metaKey) return;
      let nextIdx: number | null = null;
      if (e.key === "ArrowRight") nextIdx = (idx + 1) % tabs.length;
      else if (e.key === "ArrowLeft") nextIdx = (idx - 1 + tabs.length) % tabs.length;
      else if (e.key === "Home") nextIdx = 0;
      else if (e.key === "End") nextIdx = tabs.length - 1;
      if (nextIdx === null) return;
      e.preventDefault();
      const nextTab = tabs[nextIdx];
      if (!nextTab) return;
      activateTab(nextTab);
      nextTab.focus();
    };
  });

  // Filter chips on Answers tab
  const chips = document.querySelectorAll<HTMLButtonElement>("#tab-answers .chip-btn");
  chips.forEach(chip => {
    chip.onclick = () => {
      chips.forEach(c => {
        const selected = c === chip;
        c.classList.toggle("active", selected);
        c.setAttribute("aria-pressed", String(selected));
      });
      activeFilter = chip.dataset.filter || "all";
      render();
    };
  });

  // Sort dropdown on Answers tab
  const sortSelect = $("#sort-answers") as HTMLSelectElement | null;
  if (sortSelect) {
    sortSelect.onchange = () => {
      activeSort = sortSelect.value;
      render();
    };
  }
}

let scrapedJobs: ScrapedJob[] = [];
/** Bumped when a scrape replaces the list, so an in-flight save cannot write its result onto the new page. */
let scrapeGen = 0;
/** The listing page the scrape came from (ScrapeResult.pageUrl is already scrubbed). */
let scrapedPage = { pageUrl: "", pageTitle: "" };
/** Job links on the scraped page past the scraper's bound (ScrapeResult.unread); 0 from a page that sent none. */
let scrapedUnread = 0;
/** The board's own count of its jobs when the scraped page gave one (ScrapeResult.boardTotal). */
let scrapedBoardTotal: number | undefined;
/** Navigation links the scraped page's link reader left out (ScrapeResult.skipped). */
let scrapedSkipped = 0;
/** Hostname reported by the most recent scrape. */
let scrapedHost = "";

/** Ask the active tab's top frame, falling back to toFrames (auto-injects on activeTab sites like LinkedIn). */
async function sendToTopFrame<T>(msg: ToContent, valid?: (x: T) => boolean): Promise<T | null> {
  const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
  if (tab?.id === undefined) return null;
  let r = await chrome.tabs.sendMessage<T>(tab.id, msg, { frameId: 0 }).catch(() => null);
  if (r === null || r === undefined || (valid && !valid(r))) {
    const fan = await toFrames<T>(msg, { tabId: tab.id, registered }).catch(() => null);
    const hit = fan?.answered.find(a => a.frameId === 0)?.reply ?? fan?.answered[0]?.reply ?? null;
    if (hit !== null && hit !== undefined && (!valid || valid(hit))) return hit;
    return null;
  }
  return r;
}

function syncCrawlButtons(active: boolean): void {
  if ((typeof VANI_STORE_BUILD === "boolean" && VANI_STORE_BUILD)) return; // no scraper panel in the store build
  const crawlBtn = $("#scraper-crawl") as HTMLButtonElement | null;
  const stopBtn = $("#scraper-stop") as HTMLButtonElement | null;
  if (crawlBtn) crawlBtn.disabled = active;
  if (stopBtn) {
    stopBtn.hidden = !active;
    if (!active) stopBtn.disabled = false;
  }
}

/** Arm a one-shot saveSearch grant in the background for the active tab before starting `crawlToVani`. */
async function armPopupSaveSearch(): Promise<{ ok: true } | { ok: false; error: string }> {
  const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
  if (tab?.id === undefined) return { ok: false, error: "No active tab to save a search for." };
  let origin: string | undefined;
  if (typeof tab.url === "string") {
    try {
      const u = new URL(tab.url);
      if (u.protocol === "https:") origin = u.origin;
    } catch { /* handled by background */ }
  }
  const reply = await bg<{ ok?: boolean; error?: string }>({
    type: "armSaveSearch",
    tabId: tab.id,
    ...(origin === undefined ? {} : { origin }),
  });
  if (reply?.ok === true) return { ok: true };
  return { ok: false, error: reply?.error ?? "Could not authorize saving this search." };
}

/**
 * Send jobs to Vani, every one, in bounded batches (crawler.ts sendScrape), and say what Vani answered, or
 * why nothing was sent; a failure is shown, never swallowed. `onBatch` names the jobs in flight.
 */
async function sendToVani(
  scrape: { pageUrl: string; pageTitle: string; jobs: readonly IngestSource[] },
  saveSearch: boolean,
  onBatch?: (from: number, to: number, total: number) => void,
): Promise<{ ok: boolean; text: string }> {
  return sendScrape(scrape, saveSearch, async m => {
    try {
      return await bg<unknown>(m as ExtensionToBackground);
    } catch (e) {
      throw new Error(friendlyError(e).line);
    }
  }, onBatch);
}

function renderPortal(portal?: PortalInfo): void {
  const card = $("#portal-card");
  if (!card) return;
  if (!portal || portal.id === "general") {
    card.style.display = "none";
    return;
  }
  card.style.display = "block";
  $("#portal-icon").textContent = portal.icon;
  $("#portal-name").textContent = portal.name;
  const stepEl = $("#portal-step");
  if (stepEl) {
    if (portal.stepInfo) {
      stepEl.textContent = `Step ${portal.stepInfo.currentStep} of ${portal.stepInfo.totalSteps}`;
      stepEl.style.display = "inline-flex";
    } else {
      stepEl.style.display = "none";
    }
  }
  $("#portal-tips").textContent = portal.tips.join(" ");
}

/** "Track in Vani" for the posting on this page: only for an http(s) page with a title, sent as the scraper's Track button sends it. */
function renderJobActions(job: JobInfo | undefined, pageUrl: string | undefined, pageTitle?: string): void {
  const row = $("#job-actions");
  if ((typeof VANI_STORE_BUILD === "boolean" && VANI_STORE_BUILD)) { row.hidden = true; return; } // tracking a posting sends it to the vani daemon: not in the store build
  const btn = $("#job-track") as HTMLButtonElement;
  const rawTitle = typeof job?.title === "string" ? job.title.trim() : "";
  row.hidden = !rawTitle || !pageUrl || !/^https?:\/\//i.test(pageUrl);
  btn.onclick = async () => {
    btn.disabled = true;
    try {
      const url = scrubPageUrl(pageUrl ?? "");
      const title = clipBytes(rawTitle, MAX_TITLE);
      const company = clipBytes((typeof job?.company === "string" ? job.company.trim() : "") || host, MAX_COMPANY);
      const location = typeof job?.location === "string" ? normalizeCapturedLocation(job.location) : "";
      const rawDescription = typeof job?.description === "string" ? job.description.trim() : "";
      const snippet = rawDescription ? excerpt(rawDescription).text : "";
      const rawPageTitle = typeof pageTitle === "string" ? pageTitle.trim() : "";
      const boundedPageTitle = rawPageTitle ? clipBytes(rawPageTitle, MAX_PAGE_TITLE) : "";
      const r = await sendToVani({ pageUrl: url, pageTitle: boundedPageTitle, jobs: [{ title, company, location, url, snippet }] }, false);
      status(r.ok ? `Vani: ${r.text}.` : r.text, r.ok ? "ok" : "error");
    } finally {
      btn.disabled = false;
    }
  };
}

function renderJobDetails(job?: JobInfo, pageUrl?: string): void {
  const card = $("#job-details-card");
  if (!card) return;
  const title = job?.title?.trim() ?? "";
  const desc = job?.description?.trim() ?? "";
  const company = job?.company?.trim() ?? "";

  if (!title && !desc) {
    card.style.display = "none";
    return;
  }
  card.style.display = "block";

  const titleEl = $("#job-title-text");
  if (titleEl) {
    titleEl.textContent = title || "Job Details";
    titleEl.title = title || "Job Details";
  }

  const compEl = $("#job-company-text");
  if (compEl) {
    compEl.textContent = "";
    if (company) {
      compEl.append(iconSpan("🏢"), ` ${company}`);
    } else if (host) {
      compEl.append(iconSpan("🌐"), ` ${host}`);
    }
  }

  const snippetEl = $("#job-desc-snippet");
  const toggleBtn = $("#toggle-job-desc") as HTMLButtonElement | null;
  const fullDescEl = $("#job-desc-full");

  if (snippetEl) {
    if (desc) {
      snippetEl.textContent = desc.slice(0, 240) + (desc.length > 240 ? "…" : "");
      snippetEl.style.display = "-webkit-box";
    } else {
      snippetEl.style.display = "none";
    }
  }

  if (toggleBtn && fullDescEl) {
    if (jobDescOverflowTarget !== fullDescEl) {
      jobDescOverflow?.disconnect();
      jobDescOverflow = observeOverflowTabindex(fullDescEl, "Full job description");
      jobDescOverflowTarget = fullDescEl;
    }
    toggleBtn.setAttribute("aria-expanded", "false");
    fullDescEl.style.display = "none";
    if (desc && desc.length > 200) {
      toggleBtn.style.display = "inline-flex";
      toggleBtn.textContent = "Show full description ▾";
      fullDescEl.textContent = desc;
      jobDescOverflow?.sync();
      let expanded = false;
      toggleBtn.onclick = () => {
        expanded = !expanded;
        fullDescEl.style.display = expanded ? "block" : "none";
        toggleBtn.setAttribute("aria-expanded", String(expanded));
        toggleBtn.textContent = expanded ? "Hide description ▴" : "Show full description ▾";
        jobDescOverflow?.sync();
      };
    } else {
      toggleBtn.style.display = "none";
      toggleBtn.onclick = null;
      fullDescEl.textContent = "";
      jobDescOverflow?.sync();
    }
  }

  const copyDetailsBtn = $("#copy-job-details") as HTMLButtonElement | null;
  if (copyDetailsBtn) {
    copyDetailsBtn.onclick = async () => {
      const textToCopy = formatJobDetails(job ?? {}, pageUrl);
      try {
        await navigator.clipboard.writeText(textToCopy);
        flashCopied(copyDetailsBtn, "✓ Copied Details!");
        toast("Job details copied to clipboard!");
      } catch {
        toast("Could not copy job details.");
      }
    };
  }

  const copyTitleBtn = $("#copy-job-title") as HTMLButtonElement | null;
  if (copyTitleBtn) {
    copyTitleBtn.disabled = !title;
    copyTitleBtn.onclick = async () => {
      try {
        await navigator.clipboard.writeText(title);
        flashCopied(copyTitleBtn, "✓ Copied!");
        toast("Job title copied!");
      } catch {
        toast("Could not copy title.");
      }
    };
  }

  const copyDescBtn = $("#copy-job-desc") as HTMLButtonElement | null;
  if (copyDescBtn) {
    copyDescBtn.disabled = !desc;
    copyDescBtn.onclick = async () => {
      try {
        await navigator.clipboard.writeText(desc);
        flashCopied(copyDescBtn, "✓ Copied!");
        toast("Job description copied!");
      } catch {
        toast("Could not copy description.");
      }
    };
  }
}

function renderRelevance(rel?: RelevanceResult): void {
  const card = $("#relevance-card");
  if (!card) return;
  if (!rel) {
    card.style.display = "none";
    return;
  }
  card.style.display = "block";
  const scoreBadge = $("#rel-score-badge");
  scoreBadge.textContent = `${rel.score}% ${scoreWord(rel).toLowerCase()}`;
  scoreBadge.className = `badge ${rel.score >= 80 ? "badge-ok" : rel.score >= 60 ? "badge-rev" : "badge-muted"}`;

  const clampedScore = Math.min(100, Math.max(0, Math.round(rel.score)));
  const scoreTrack = document.querySelector<HTMLElement>(".rel-score-bar-track");
  if (scoreTrack) {
    scoreTrack.setAttribute("aria-valuenow", String(clampedScore));
  }
  const scoreBar = $("#rel-score-bar-fill");
  if (scoreBar) {
    scoreBar.style.width = `${Math.min(100, Math.max(0, rel.score))}%`;
    scoreBar.className = `rel-bar-fill ${rel.score >= 80 ? "fill-ok" : rel.score >= 60 ? "fill-rev" : "fill-muted"}`;
  }

  $("#rel-fit-label").textContent = rel.fitLabel;
  const wpEl = $("#rel-workplace");
  if (wpEl) {
    wpEl.textContent = "";
    const items: Array<{ icon?: string; text: string }> = [];
    if (rel.workplaceType && rel.workplaceType !== "Unknown") {
      const icon = rel.workplaceType === "Remote" ? "🏡" : rel.workplaceType === "Hybrid" ? "🏢" : "📍";
      items.push({ icon, text: rel.workplaceType });
    }
    if (rel.salaryRange) {
      items.push({ icon: "💰", text: rel.salaryRange });
    }
    if (items.length === 0 && rel.workplaceType) {
      items.push({ text: rel.workplaceType });
    }
    items.forEach((item, idx) => {
      if (idx > 0) wpEl.append(" · ");
      if (item.icon) wpEl.append(iconSpan(item.icon), ` ${item.text}`);
      else wpEl.append(item.text);
    });
    wpEl.style.display = items.length > 0 ? "inline-flex" : "none";
  }

  const skillsRow = $("#rel-skills-row");
  skillsRow.textContent = "";
  for (const s of rel.matchedSkills.slice(0, 5)) {
    const chip = document.createElement("span");
    chip.className = "badge badge-ok";
    chip.textContent = `✓ ${s}`;
    chip.title = `Matched in your profile: ${s}`;
    skillsRow.append(chip);
  }
  for (const s of rel.missingSkills.slice(0, 3)) {
    const chip = document.createElement("span");
    chip.className = "badge badge-muted";
    chip.textContent = `+ ${s}`;
    chip.title = `Mentioned in job description: ${s}`;
    skillsRow.append(chip);
  }
  const totalExtra = Math.max(0, rel.matchedSkills.length - 5) + Math.max(0, rel.missingSkills.length - 3);
  if (totalExtra > 0) {
    const moreChip = document.createElement("span");
    moreChip.className = "badge badge-muted";
    moreChip.textContent = `+${totalExtra} more`;
    moreChip.title = `${totalExtra} additional skills analyzed`;
    skillsRow.append(moreChip);
  }

  const dbEl = $("#rel-dealbreaker");
  if (dbEl) {
    if (rel.dealbreakers.length > 0) {
      dbEl.textContent = "";
      dbEl.append(iconSpan("⛔"), ` Dealbreaker: ${rel.dealbreakers.join("; ")}`);
      dbEl.style.display = "block";
    } else {
      dbEl.style.display = "none";
    }
  }

  // A posting read from a job board (Dice, Adzuna) carries that board's required notice: shown, not only on hover.
  const sourceNoteEl = $("#rel-source-note");
  if (sourceNoteEl) {
    const note = sourceNoteOf(rel);
    sourceNoteEl.textContent = note ?? "";
    sourceNoteEl.hidden = !note;
  }
}

let submitReady = false;

function syncSubmit(): void {
  const arm = document.querySelector<HTMLInputElement>("#submit-arm");
  const button = document.querySelector<HTMLButtonElement>("#submit-page");
  if (!arm || !button) return;
  button.disabled = !arm.checked || !submitReady || working.has(button);
}

function renderMissedChecklist(audit?: FormAuditReport): void {
  const bannerCount = audit?.errorBanners?.length ?? 0;
  const failedFrames = audit?.failedFrames ?? 0;
  submitReady = Boolean(audit && audit.isReadyToSubmit && audit.missedCount === 0 && bannerCount === 0 && failedFrames === 0);
  syncSubmit();
  const card = $("#missed-card");
  if (!card) return;
  const issueCount = (audit?.missedCount ?? 0) + bannerCount + (failedFrames > 0 ? 1 : 0);
  if (!audit || issueCount === 0) {
    card.style.display = "none";
    return;
  }
  card.style.display = "block";
  const badgeParts: string[] = [];
  if (audit.missedCount > 0) badgeParts.push(`${audit.missedCount} Missed`);
  if (bannerCount > 0) badgeParts.push(`${bannerCount} Error${bannerCount === 1 ? "" : "s"}`);
  if (failedFrames > 0) badgeParts.push(`${failedFrames} Unchecked Frame${failedFrames === 1 ? "" : "s"}`);
  $("#missed-count-badge").textContent = badgeParts.join(" · ");

  const list = $("#missed-list");
  list.textContent = "";
  if (failedFrames > 0) {
    const li = document.createElement("li");
    const descWrap = document.createElement("div");
    descWrap.style.cssText = "display:flex;align-items:center;gap:6px;flex:1;overflow:hidden;";
    const icon = iconSpan("⚠️");
    icon.style.cssText = "font-size:12px;flex-shrink:0;";
    const msg = `${failedFrames} frame${failedFrames === 1 ? "" : "s"} did not answer; readiness is incomplete.`;
    const desc = document.createElement("span");
    desc.textContent = msg;
    desc.style.cssText = "overflow:hidden;text-overflow:ellipsis;white-space:nowrap;font-size:11.5px;";
    desc.title = msg;
    descWrap.append(icon, desc);
    li.append(descWrap);
    list.append(li);
  }
  for (const b of audit.errorBanners ?? []) {
    const li = document.createElement("li");
    const descWrap = document.createElement("div");
    descWrap.style.cssText = "display:flex;align-items:center;gap:6px;flex:1;overflow:hidden;";
    const icon = iconSpan("❌");
    icon.style.cssText = "font-size:12px;flex-shrink:0;";
    const desc = document.createElement("span");
    desc.textContent = b;
    desc.style.cssText = "overflow:hidden;text-overflow:ellipsis;white-space:nowrap;font-size:11.5px;";
    desc.title = b;
    descWrap.append(icon, desc);
    li.append(descWrap);
    list.append(li);
  }
  for (const m of audit.missed) {
    const li = document.createElement("li");

    const descWrap = document.createElement("div");
    descWrap.style.cssText = "display:flex;align-items:center;gap:6px;flex:1;overflow:hidden;";

    const icon = iconSpan(m.reason === "invalid" || m.reason === "too_long" ? "❌" : "⚠️");
    icon.style.cssText = "font-size:12px;flex-shrink:0;";

    const desc = document.createElement("span");
    desc.textContent = m.description;
    desc.style.cssText = "overflow:hidden;text-overflow:ellipsis;white-space:nowrap;font-size:11.5px;";
    desc.title = m.description;

    descWrap.append(icon, desc);

    if (m.reason === "challenge_gate" || m.refIndex < 0) {
      li.append(descWrap);
      list.append(li);
      continue;
    }

    const jump = document.createElement("button");
    jump.className = "sm";
    jump.textContent = "Jump";
    jump.title = `Scroll to "${m.label}" and highlight on page`;
    jump.setAttribute("aria-label", `Jump to ${m.label || m.description}`);
    jump.onclick = async () => {
      const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
      if (tab?.id !== undefined) {
        if (m.frameId !== undefined) {
          await chrome.tabs.sendMessage(tab.id, { type: "jumpToMissed", index: m.refIndex }, { frameId: m.frameId });
        } else {
          await chrome.tabs.sendMessage(tab.id, { type: "jumpToMissed", index: m.refIndex });
        }
        flashCopied(jump, "✓ Focused");
        toast(`Jumped to "${m.label}"`);
      }
    };

    li.append(descWrap, jump);
    list.append(li);
  }
}

function readJobFilter(): JobFilter {
  const query = ($("#scraper-filter") as HTMLInputElement | null)?.value ?? "";
  const active = document.querySelector<HTMLButtonElement>("#tab-scraper [data-min].active");
  const parsed = parseInt(active?.dataset.min ?? "0", 10);
  const remoteOnly = $("#scraper-remote-only")?.getAttribute("aria-pressed") === "true";
  return { query, minScore: Number.isFinite(parsed) ? parsed : 0, remoteOnly };
}

function setScoreChip(min: string): void {
  document.querySelectorAll<HTMLButtonElement>("#tab-scraper [data-min]").forEach(b => {
    const on = b.dataset.min === min;
    b.classList.toggle("active", on);
    b.setAttribute("aria-pressed", on ? "true" : "false");
  });
}

/** Save and export follow the jobs on screen. Scrape is the green button only before the first result. A save in flight is left disabled. */
function setScraperActions(shown: number, total: number, active: boolean, saveTitle = ""): void {
  const has = shown > 0;
  for (const id of ["export-csv", "export-json"] as const) {
    const el = document.getElementById(id) as HTMLButtonElement | null;
    if (!el) continue;
    el.disabled = !has;
    el.title = actionTitle(id === "export-csv" ? "csv" : "json", shown, total, active);
  }
  const scrape = document.getElementById("scrape-page-btn");
  if (scrape) scrape.classList.toggle("primary", total === 0);
  const save = document.getElementById("scraper-save") as HTMLButtonElement | null;
  if (!save || save.dataset.sending === "1") return;
  save.title = saveTitle || actionTitle("save", shown, total, active);
  const lbl = save.querySelector(".lbl");
  if (lbl) lbl.textContent = saveLabel(shown, total, active);
  save.disabled = !has;
  save.classList.toggle("primary", has);
}

function jobCard(j: ScrapedJob): HTMLElement {
  const card = document.createElement("article");
  card.className = "job-card";

  const top = document.createElement("div");
  top.className = "job-top";
  const titleEl = titleElement(document, j.title, j.url);
  titleEl.classList.add("job-card-title");
  titleEl.title = j.title;
  const pill = document.createElement("span");
  pill.className = `badge badge-${scoreTone(j.relevance.score)}`;
  pill.textContent = scorePillText(j.relevance);
  pill.title = j.relevance.fitLabel;
  top.append(titleEl, pill);

  const meta = document.createElement("div");
  meta.className = "job-meta";
  const comp = document.createElement("span");
  comp.className = "co";
  comp.textContent = companyLine(j.company);
  const loc = document.createElement("span");
  loc.textContent = j.location.trim() || "Location not listed";
  meta.append(comp, loc);
  const place = workplaceLabel(j);
  if (place) {
    const wp = document.createElement("span");
    wp.className = "badge badge-muted";
    wp.textContent = place;
    meta.append(wp);
  }
  if (j.salary) {
    const sal = document.createElement("span");
    sal.className = "badge badge-muted";
    sal.textContent = j.salary;
    meta.append(sal);
  }
  if (j.posted) {
    const posted = document.createElement("span");
    posted.textContent = j.posted;
    meta.append(posted);
  }

  const fit = document.createElement("div");
  fit.className = "job-fit";
  fit.textContent = j.relevance.fitLabel;
  fit.title = j.relevance.fitLabel;

  const parts: HTMLElement[] = [top, meta, fit];
  const cardSourceNote = sourceNoteOf(j.relevance);
  if (cardSourceNote) parts.push(renderSourceAttributionElement(document, cardSourceNote, "job-source-note"));
  const snippet = j.snippet.trim();
  if (snippet) {
    const sn = document.createElement("p");
    sn.className = "job-snippet";
    sn.textContent = snippet;
    parts.push(sn);
  }
  if (j.relevance.dealbreakers.length > 0) {
    const flag = document.createElement("p");
    flag.className = "job-flag";
    flag.textContent = j.relevance.dealbreakers.join("; ");
    parts.push(flag);
  }
  const skills = j.relevance.matchedSkills;
  if (skills.length > 0) {
    const row = document.createElement("div");
    row.className = "job-skills";
    for (const s of skills.slice(0, 4)) {
      const chip = document.createElement("span");
      chip.className = "badge badge-ok";
      chip.textContent = s;
      row.append(chip);
    }
    if (skills.length > 4) {
      const more = document.createElement("span");
      more.className = "badge badge-muted";
      const rest = skills.slice(4).join(", ");
      more.textContent = `+${skills.length - 4}`;
      more.title = rest;
      more.setAttribute("aria-label", `${skills.length - 4} more: ${rest}`);
      row.append(more);
    }
    parts.push(row);
  }

  const jobContext = j.company?.trim() ? `${j.title} at ${j.company.trim()}` : j.title;
  const act = document.createElement("div");
  act.className = "job-card-actions";
  const copyBtn = document.createElement("button");
  copyBtn.type = "button";
  copyBtn.className = "sm";
  copyBtn.textContent = "Copy";
  copyBtn.title = copyActionTitle(isHttpUrl(j.url), j.snippet.trim() !== "");
  copyBtn.setAttribute("aria-label", `Copy details for ${jobContext}`);
  copyBtn.onclick = async () => {
    const text = formatJobDetails({ title: j.title, company: j.company, description: j.snippet }, isHttpUrl(j.url) ? j.url : "");
    try {
      await navigator.clipboard.writeText(text);
      flashCopied(copyBtn, "Copied", `Copied details for ${jobContext}`);
    } catch {
      toast("Could not copy job details.");
    }
  };
  const trackBtn = document.createElement("button");
  trackBtn.type = "button";
  trackBtn.className = "sm";
  trackBtn.textContent = "Track";
  trackBtn.title = "Send this job to Vani";
  trackBtn.setAttribute("aria-label", `Track ${jobContext}`);
  trackBtn.onclick = async () => {
    trackBtn.disabled = true;
    try {
      let r: { ok: boolean; text: string };
      if (isLinkedInHost(scrapedHost || host) && !j.description && isHttpUrl(j.url)) {
        const reply = await sendToTopFrame<{ ok?: boolean; sendStatus?: CrawlSendStatus; sentCount?: number; text?: string; error?: string; jobs?: IngestSource[] }>({
          type: "crawlToVani",
          saveSearch: false,
          mode: "page",
          urls: [j.url],
        });
        if (!reply) {
          r = { ok: false, text: "This page did not answer. Reload it, then try again." };
        } else {
          if (Array.isArray(reply.jobs)) mergeScrapedDescriptions(scrapedJobs, reply.jobs);
          r = { ok: isCrawlSendOk(reply), text: reply.text ?? reply.error ?? "No answer from Vani." };
        }
      } else {
        r = await sendToVani({ pageUrl: scrapedPage.pageUrl, pageTitle: scrapedPage.pageTitle, jobs: [j] }, false);
      }
      status(r.ok ? `Vani: ${r.text}.` : r.text, r.ok ? "ok" : "error");
      if (r.ok) flashCopied(trackBtn, "Sent");
      else toast(r.text);
    } finally {
      trackBtn.disabled = false;
    }
  };
  const openBtn = openButton(document, j.url, (u, t, f) => window.open(u, t, f), jobContext);
  act.append(copyBtn, trackBtn, ...(openBtn ? [openBtn] : []));
  parts.push(act);
  card.append(...parts);
  return card;
}

function renderScraper(): void {
  const list = $("#scraper-list");
  if (!list) return;

  const filter = readJobFilter();
  const filtered = selectJobs(scrapedJobs, filter);
  const active = filtering(filter);
  const acted = jobsToActOn(scrapedJobs, filter);
  const can = sendable(acted);
  const sendNote = saveSendNote(acted.length, can.count, can.leftOut);
  const countEl = $("#scraper-count");
  if (countEl) countEl.textContent = countLabel(filtered.length, scrapedJobs.length, active);
  const scope = $("#scraper-scope");
  const unread = unreadText(scrapedUnread);
  const more = boardTotalText(scrapedBoardTotal, scrapedJobs.length);
  const skipped = skippedText(scrapedSkipped);
  if (scope) scope.textContent = [scopeNote(filtered.length, scrapedJobs.length, active), sendNote, unread && `${unread}.`, more && `${more}.`, skipped && `${skipped}.`].filter(Boolean).join(" ");
  setScraperActions(filtered.length, scrapedJobs.length, active, sendNote);

  // The empty states live outside the list. Clearing the list must not remove them.
  list.replaceChildren();
  const attrFooterHost = $("#scraper-attribution-footer");
  if (attrFooterHost) {
    attrFooterHost.replaceChildren();
    attrFooterHost.hidden = true;
  }
  const none = scrapedJobs.length === 0;
  const nomatch = !none && filtered.length === 0;
  const empty = $("#scraper-empty");
  const missed = $("#scraper-nomatch");
  if (empty) empty.hidden = !none;
  if (missed) missed.hidden = !nomatch;
  if (none || nomatch) return;

  for (const j of filtered) list.append(jobCard(j));
  // One line per distinct board notice under the list (the digest's footer, posting.SourceNotes).
  const footer = attrFooterHost ? renderSourceAttributionFooter(document, deduplicatedSourceNotes(filtered.map(j => j.relevance))) : null;
  if (attrFooterHost && footer) {
    attrFooterHost.append(footer);
    attrFooterHost.hidden = false;
  }
}

/** Fills the empty job-site search boxes from the saved profile; what the user typed is kept. */
function prefillJobSites(bank: Bank | null): void {
  const q = $("#jobsite-q") as HTMLInputElement | null;
  const loc = $("#jobsite-loc") as HTMLInputElement | null;
  if (!q || !loc || !bank) return;
  const d = searchDefaults(targetProfileFromBank(bank));
  if (!q.value) q.value = d.terms;
  if (!loc.value) loc.value = d.location;
}

/** The job-site buttons: each opens that site's own search in a new tab, on the user's click, and reads nothing from it. */
function initJobSites(): void {
  const q = $("#jobsite-q") as HTMLInputElement | null;
  const errEl = $("#jobsite-error") as HTMLElement | null;
  clearOnInput(q, errEl);
  for (const btn of Array.from(document.querySelectorAll<HTMLButtonElement>("[data-jobsite]"))) {
    btn.onclick = async () => {
      const site = JOB_SITES.find(s => s.id === btn.dataset.jobsite);
      if (!site) return;
      const terms = q?.value ?? "";
      const location = ($("#jobsite-loc") as HTMLInputElement | null)?.value ?? "";
      const url = searchUrl(site.id, terms, location);
      if (!url) {
        const msg = terms.trim()
          ? `${site.name} searches need letters or digits in the job title.`
          : "Type a job title or keywords first.";
        if (q && errEl) {
          setFieldError(q, errEl, msg, { focus: true });
        } else {
          toast(msg);
        }
        return;
      }
      clearFieldError(q, errEl);
      try {
        await chrome.tabs.create({ url });
      } catch (e) {
        toast(`Could not open ${site.name}: ${e instanceof Error ? e.message : String(e)}`);
      }
    };
  }
}

function initScraper(): void {
  initJobSites();
  const scrapeBtn = $("#scrape-page-btn");
  if (scrapeBtn) {
    scrapeBtn.onclick = async () => {
      const b = scrapeBtn as HTMLButtonElement;
      const done = busy(b, "Scraping...");
      try {
        const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
        if (tab?.id === undefined) {
          toast("No page to scrape.");
          return;
        }
        const r = await sendToTopFrame<ScrapeResult>({ type: "scrapeJobs" }, x => Array.isArray(x.jobs));
        if (!r || !Array.isArray(r.jobs)) {
          toast("This page did not answer. Reload it, then scrape again.");
          return;
        }
        if (typeof r.refused === "string" && r.refused) {
          toast(r.refused);
          return;
        }
        scrapeGen += 1;
        scrapedHost = typeof r.host === "string" ? r.host : host;
        const save = $("#scraper-save") as HTMLButtonElement | null;
        if (save) delete save.dataset.sending;
        const saveSearchBox = $("#scraper-save-search") as HTMLInputElement | null;
        if (saveSearchBox) saveSearchBox.checked = !isUnsupportedSaveHost(scrapedHost);
        const out = $("#scraper-save-result");
        if (out) out.textContent = "";
        scrapedJobs = r.jobs;
        scrapedPage = { pageUrl: typeof r.pageUrl === "string" ? r.pageUrl : "", pageTitle: typeof r.pageTitle === "string" ? r.pageTitle : "" };
        scrapedUnread = typeof r.unread === "number" && Number.isFinite(r.unread) && r.unread > 0 ? Math.trunc(r.unread) : 0;
        scrapedBoardTotal = typeof r.boardTotal === "number" && Number.isInteger(r.boardTotal) && r.boardTotal > 0 ? r.boardTotal : undefined;
        scrapedSkipped = typeof r.skipped === "number" && Number.isInteger(r.skipped) && r.skipped > 0 ? r.skipped : 0;
        renderScraper();
        const unread = unreadText(scrapedUnread);
        toast(r.jobs.length === 0 ? "No jobs found on this page." : `Scraped ${r.jobs.length} ${r.jobs.length === 1 ? "job" : "jobs"}${unread ? `; ${unread}` : ""}.`);
      } catch (e) {
        toast(`Scrape failed: ${e instanceof Error ? e.message : String(e)}`);
      } finally {
        done();
      }
    };
  }

  const saveBtn = $("#scraper-save") as HTMLButtonElement | null;
  if (saveBtn) {
    saveBtn.onclick = async () => {
      const out = $("#scraper-save-result");
      const jobs = jobsToActOn(scrapedJobs, readJobFilter());
      if (jobs.length === 0) {
        if (out) out.textContent = scrapedJobs.length === 0 ? "Scrape a page first." : "Nothing matches these filters.";
        return;
      }
      const gen = scrapeGen;
      saveBtn.dataset.sending = "1";
      saveBtn.disabled = true;
      if (out) out.textContent = "Sending...";
      try {
        const again = ($("#scraper-save-search") as HTMLInputElement | null)?.checked ?? false;
        if (isLinkedInHost(scrapedHost || host) && jobs.some(j => !j.description)) {
          if (again) {
            const armed = await armPopupSaveSearch();
            if (!armed.ok) {
              if (out) out.textContent = armed.error;
              status(armed.error, "error");
              return;
            }
          }
          // TO_CONTENT.crawlToVani caps each message at 200 URLs (messages.ts), so saves above 200 jobs
          // run in sequential 200-URL chunks driven by the popup. UX tradeoff: closing the popup during a
          // multi-chunk save stops remaining chunks after the active 200-URL batch completes.
          syncCrawlButtons(true);
          try {
            const reply = await sendCrawlUrlChunks(
              jobs.map(j => j.url),
              again,
              msg => sendToTopFrame<{ ok?: boolean; sendStatus?: CrawlSendStatus; sentCount?: number; text?: string; error?: string; jobs?: IngestSource[] }>(msg),
              {
                shouldContinue: () => gen === scrapeGen,
                onChunk: ({ totalChunks, from, to, totalUrls }) => {
                  if (!out || gen !== scrapeGen) return;
                  out.textContent = totalChunks > 1
                    ? `Reading full JDs for ${from}-${to} of ${totalUrls} LinkedIn jobs... keep this popup open until it finishes.`
                    : `Reading full JDs for ${totalUrls} LinkedIn job${totalUrls === 1 ? "" : "s"}... (keeps running even if popup closes)`;
                },
                onJobs: chunkJobs => {
                  if (gen === scrapeGen) mergeScrapedDescriptions(scrapedJobs, chunkJobs);
                },
              },
            );
            if (gen !== scrapeGen) return;
            const ok = isCrawlSendOk(reply);
            const text = reply?.text ?? reply?.error ?? "This page did not answer. Reload it, then try again.";
            if (out) out.textContent = text;
            status(ok ? `Vani: ${text}` : text, ok ? "ok" : "error");
          } finally {
            syncCrawlButtons(false);
          }
        } else {
          // Past one batch the popup must stay open: closing it ends the batches after the one in flight.
          const r = await sendToVani({ ...scrapedPage, jobs }, again, (from, to, total) => {
            if (out && gen === scrapeGen && total > to - from + 1) out.textContent = `Sending ${from}–${to} of ${total}… keep this popup open until it finishes.`;
          });
          if (gen !== scrapeGen) return;
          if (out) out.textContent = r.text;
          status(r.ok ? `Vani: ${r.text}.` : r.text, r.ok ? "ok" : "error");
        }
      } finally {
        if (gen !== scrapeGen) return;
        delete saveBtn.dataset.sending;
        renderScraper();
      }
    };
  }

  const crawlBtn = $("#scraper-crawl") as HTMLButtonElement | null;
  if (crawlBtn) {
    crawlBtn.onclick = async () => {
      const out = $("#scraper-save-result");
      const done = busy(crawlBtn, "Starting…");
      try {
        const again = ($("#scraper-save-search") as HTMLInputElement | null)?.checked ?? false;
        if (again) {
          const armed = await armPopupSaveSearch();
          if (!armed.ok) {
            if (out) out.textContent = armed.error;
            status(armed.error, "error");
            toast(armed.error);
            done();
            return;
          }
        }
        const reply = await sendToTopFrame<{ ok?: boolean; started?: boolean; text?: string; error?: string }>({
          type: "crawlToVani",
          saveSearch: again,
          mode: "all",
        });
        const ok = reply?.ok === true || reply?.started === true;
        const text = reply?.text ?? reply?.error ?? "This page did not answer. Reload it, then try again.";
        if (out) out.textContent = text;
        status(text, ok ? "ok" : "error");
        toast(text);
        done();
        if (reply?.started === true) syncCrawlButtons(true);
      } catch (e) {
        done();
        toast(`Crawl failed: ${e instanceof Error ? e.message : String(e)}`);
      }
    };
  }

  const stopBtn = $("#scraper-stop") as HTMLButtonElement | null;
  if (stopBtn) {
    stopBtn.onclick = async () => {
      stopBtn.disabled = true;
      const out = $("#scraper-save-result");
      const reply = await sendToTopFrame<{ ok?: boolean; stopped?: boolean; text?: string; error?: string }>({
        type: "crawlToVani",
        saveSearch: false,
        mode: "stop",
      });
      const text = reply?.text ?? reply?.error ?? "Could not reach the page to stop.";
      if (out) out.textContent = text;
      toast(text);
      syncCrawlButtons(false);
    };
  }

  const exportCsv = $("#export-csv");
  if (exportCsv) {
    exportCsv.onclick = () => {
      const jobs = jobsToActOn(scrapedJobs, readJobFilter());
      if (jobs.length === 0) { toast(scrapedJobs.length === 0 ? "No scraped jobs to export." : "Nothing matches these filters."); return; }
      const csv = exportJobsAsCSV(jobs);
      const blob = new Blob([csv], { type: "text/csv" });
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = `vani-jobs-${new Date().toISOString().slice(0, 10)}.csv`;
      a.click();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
      toast("Exported jobs to CSV!");
    };
  }

  const exportJson = $("#export-json");
  if (exportJson) {
    exportJson.onclick = () => {
      const jobs = jobsToActOn(scrapedJobs, readJobFilter());
      if (jobs.length === 0) { toast(scrapedJobs.length === 0 ? "No scraped jobs to export." : "Nothing matches these filters."); return; }
      const json = exportJobsAsJSON(jobs);
      const blob = new Blob([json], { type: "application/json" });
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = `vani-jobs-${new Date().toISOString().slice(0, 10)}.json`;
      a.click();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
      toast("Exported jobs to JSON!");
    };
  }

  $("#scraper-filter").oninput = renderScraper;

  document.querySelectorAll<HTMLButtonElement>("#tab-scraper [data-min]").forEach(btn => {
    btn.onclick = () => {
      setScoreChip(btn.dataset.min ?? "0");
      renderScraper();
    };
  });

  $("#scraper-remote-only").onclick = () => {
    const on = $("#scraper-remote-only").getAttribute("aria-pressed") !== "true";
    $("#scraper-remote-only").setAttribute("aria-pressed", on ? "true" : "false");
    $("#scraper-remote-only").classList.toggle("active", on);
    renderScraper();
  };

  $("#scraper-clear-filters").onclick = () => {
    const input = $("#scraper-filter") as HTMLInputElement;
    input.value = "";
    setScoreChip("0");
    $("#scraper-remote-only").setAttribute("aria-pressed", "false");
    $("#scraper-remote-only").classList.remove("active");
    renderScraper();
  };

  renderScraper();
}

async function init(): Promise<void> {
  initTabs();
  // The store build strips the scraper tab from popup.html (build.ts) and ships none of its code.
  if (!(typeof VANI_STORE_BUILD === "boolean" && VANI_STORE_BUILD)) initScraper();
  const gotoScraper = (typeof VANI_STORE_BUILD === "boolean" && VANI_STORE_BUILD) ? null : $("#btn-goto-scraper");
  if (gotoScraper) {
    // "Scrape this page": open the scraper and run its own Scrape button (the existing scrapeJobs message).
    gotoScraper.onclick = () => {
      openTab("scraper");
      $("#scrape-page-btn")?.click();
    };
  }
  $("#btn-goto-basics").onclick = () => openTab("basics");
  $("#btn-goto-answers").onclick = () => openTab("answers");
  $("#btn-profile-next").onclick = () => openTab($("#btn-profile-next").dataset.tab ?? "basics");
  const btnRescan = $("#btn-rescan");
  if (btnRescan) {
    btnRescan.onclick = () => void rescanTab(true);
  }
  const btnEmptyRescan = $("#btn-empty-rescan");
  if (btnEmptyRescan) {
    btnEmptyRescan.onclick = () => void rescanTab(true);
  }

  // Keyboard shortcut for re-scan: ⌥⇧R
  window.addEventListener("keydown", (e: KeyboardEvent) => {
    // By the physical key: on a Mac, Option+Shift+R types "‰", so e.key never reads "R" there.
    if (e.altKey && e.shiftKey && (e.code === "KeyR" || e.key === "R" || e.key === "r")) {
      e.preventDefault();
      void rescanTab(true);
    }
  });

  await rescanTab(false);
}

/** The newest rescan; a follow-up row for an older one is dropped. */
let rescanSeq = 0;
/** The top frame's job lookup is bounded at 10 s by the background; this outlasts it so the host's own answer arrives. */
const ROW_FOLLOW_MS = 12_000;

/**
 * The relevance with the Mac app's row in it, for a scan that rendered from the page alone. One ask of the tab's top frame,
 * which joins the lookup its scan started or reads the one held (never a second); the answer is drawn only while this popup
 * is still on the same rescan, tab and URL. A row that cannot come leaves the estimate on screen.
 */
async function followRow(t: TabScanExtended, input: Parameters<typeof homeState>[0], view: HomeView, tab: chrome.tabs.Tab | undefined, seq: number): Promise<void> {
  if (!t.relevance || tab?.id === undefined) return; // no posting read from the page: nothing was rated
  let rel: RelevanceResult | undefined;
  try {
    const r = await toFrames<{ relevance?: RelevanceResult }>({ type: "getRelevance" }, { registered, tabId: tab.id, frameId: 0, timeoutMs: ROW_FOLLOW_MS });
    rel = r.answered[0]?.reply.relevance;
  } catch { return; }
  if (!rel || seq !== rescanSeq) return;
  const [now] = await chrome.tabs.query({ active: true, currentWindow: true }).catch(() => []);
  if (now?.id !== tab.id || now?.url !== tab.url) return;
  renderRelevance(rel);
  const next = homeState({ ...input, relevance: rel });
  if (next !== view) setHomeView(next);
}

async function rescanTab(notify = false): Promise<void> {
  const seq = ++rescanSeq;
  const rescanBtn = $("#btn-rescan");
  if (rescanBtn) rescanBtn.classList.add("spinning");
  const emptyRescan = $("#btn-empty-rescan") as HTMLButtonElement | null;
  if (emptyRescan) {
    handoffFocus(emptyRescan, homeFocusFallbacks(), { preventScroll: true });
    emptyRescan.disabled = true;
  }

  try {
    const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
    if (closed || seq !== rescanSeq) return; // a newer rescan, or a closed popup, owns the shared state and the screen
    host = tab?.url ? new URL(tab.url).hostname : "";
    const hostEl = $("#host");
    if (hostEl) hostEl.textContent = host || "(no page)";
    void refreshCustomHostBanner(tab?.url, seq);
    if (scrapedJobs.length === 0) {
      const saveSearchBox = $("#scraper-save-search") as HTMLInputElement | null;
      if (saveSearchBox) saveSearchBox.checked = !isUnsupportedSaveHost(host);
    }
    if (tab?.id !== undefined) {
      void appliedRow(tab.id, tab.url, seq);
      if (!(typeof VANI_STORE_BUILD === "boolean" && VANI_STORE_BUILD)) void chrome.tabs
        .sendMessage<{ running?: boolean; text?: string }>(tab.id, { type: "crawlToVani", saveSearch: false, mode: "status" }, { frameId: 0 })
        .then(r => {
          if (closed || seq !== rescanSeq) return;
          syncCrawlButtons(r?.running === true);
          const out = $("#scraper-save-result");
          if (r?.running === true && out && r.text) out.textContent = r.text;
        })
        .catch(() => { if (!closed && seq === rescanSeq) syncCrawlButtons(false); });
    } else {
      hideAppliedRow($("#applied"));
    }
    void resumeRow(tab?.url, {
      row: $("#resume"), name: $("#resume-name"), status: $("#resume-status"),
      pick: $("#resume-pick") as HTMLButtonElement, view: $("#resume-view") as HTMLButtonElement, remove: $("#resume-remove") as HTMLButtonElement,
      useLegacy: ($("#resume-use-legacy") as HTMLButtonElement | null) ?? undefined,
    }, bg, async () => {
      const [t] = await chrome.tabs.query({ active: true, currentWindow: true });
      return { url: t?.url, tabId: t?.id };
    }, tab?.id, {
      isCurrent: () => !closed && seq === rescanSeq,
      openPicker: async target => {
        const path = buildPickerPath({ mode: "resume", url: target.url, tabId: target.tabId, title: activeJob?.title });
        await chrome.tabs.create({ url: chrome.runtime.getURL(path) });
      },
    });
    void coverRow(tab?.url, {
      row: $("#cover"), name: $("#cover-name"), status: $("#cover-status"),
      view: $("#cover-view") as HTMLButtonElement,
    }, bg, async () => {
      const [t] = await chrome.tabs.query({ active: true, currentWindow: true });
      return { url: t?.url, tabId: t?.id };
    }, {
      isCurrent: () => !closed && seq === rescanSeq,
    });
    // The popup is already drawn: the bank read (up to the store's own 5 s per native call, store.ts CALL_TIMEOUT_MS) runs
    // beside the page scan, and what needs the bank says so until it lands. A rejected read is held and thrown below,
    // after the scan, so it reaches the same error state as before.
    if (!bankReady) showBankLoading();
    const bankRead = refresh().then(() => null, (e: unknown) => ({ e }));
    let scan: TabScanExtended | { e: unknown };
    try { scan = await scanTabExtended(); } catch (e) { scan = { e }; }
    const failed = await bankRead;
    if (closed || seq !== rescanSeq) return; // a newer rescan, or a closed popup, owns the screen
    if (failed) {
      if (!bankReady) showBankUnavailable();
      throw failed.e;
    }
    if ("e" in scan) throw scan.e;
    // The scan does not wait on the Mac app's job lookup: everything below renders from the page alone, and the row
    // that follows updates the relevance in place (followRow).
    const t = scan;
    activeJob = t.job;
    renderFrames(t.tabCoverage);
    renderPortal(t.portal);
    renderJobDetails(t.job, tab?.url);
    renderRelevance(t.relevance);
    renderMissedChecklist(t.audit);
    // The scan only reports "disabled" for frames that found fields; the saved setting says it for the host outright.
    const off = t.tabCoverage.disabled || (host !== "" && current !== null && current !== undefined && hostDisabled(current, host));
    const homeInput = {
      found: off ? 0 : t.tabCoverage.total.found,
      disabled: off,
      portal: t.portal,
      job: t.job,
      relevance: t.relevance,
    };
    const view = homeState(homeInput);
    if (view === "form") {
      status(coverageLine(t.tabCoverage.total) + (t.tabCoverage.frames.length > 1 ? ` Across ${t.tabCoverage.frames.length} frames.` : ""));
      renderCoverage(t.tabCoverage.total);
    } else {
      if (current) status(""); // keep "Could not read your saved answers" when that is why the dashboard has no profile
      updateMeter(t.tabCoverage.total);
    }
    renderJobActions(t.job, tab?.url, tab?.title);
    setHomeView(view);
    void followRow(t, homeInput, view, tab, seq);
    if (notify) toast("Tab scan refreshed!");
  } catch (e) {
    if (closed || seq !== rescanSeq) return;
    statusError(e);
    renderPortal(undefined);
    setHomeView("error");
    updateMeter({
      found: 0,
      known: 0,
      fillable: 0,
      unknown: 0,
      manual: 0,
      skipped: 0,
      capped: false,
      unread: 0,
      unknownLabels: [],
      unknownListed: 0,
      questions: [],
      manualLabels: [],
      manualQuestions: [],
      held: [],
    });
    if (notify) toast("Re-scan failed.");
  } finally {
    if (seq === rescanSeq) {
      if (rescanBtn) rescanBtn.classList.remove("spinning");
      if (emptyRescan) emptyRescan.disabled = false;
    }
  }
}

document.querySelector("#submit-arm")?.addEventListener("change", syncSubmit);
$("#submit-page")?.addEventListener("click", async () => {
  const button = $("#submit-page") as HTMLButtonElement | null;
  if (!button || button.disabled) return;
  const done = busy(button, "Submitting…", () => !($("#submit-arm") as HTMLInputElement | null)?.checked || !submitReady);
  try {
    const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
    const reply = await bg<{ sent?: boolean; code?: string; detail?: string; error?: string }>({
      type: "submitPage",
      armed: true,
      ...(typeof tab?.id === "number" ? { tabId: tab.id } : {}),
    });
    if (!reply || typeof reply !== "object") {
      status("Submit did not get an answer from the page", "error");
      return;
    }
    if (reply.sent === true) status("Submitted. A confirmation is on the page. This does not mark the job Applied.", "ok");
    else status(reply.detail || reply.error || "Not submitted.", "error");
  } catch (e) {
    statusError(e, "Submit failed");
  } finally {
    done();
  }
});

$("#fill").onclick = async () => {
  if (!bankReady) return;
  const done = busy($("#fill") as HTMLButtonElement | null, "Filling…", () => !formFound || !bankReady);
  try {
    // busy() only covers this click. The background gate is what stops a second fill, including after a frame timeout.
    const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
    const r = await bg<FanOut<FillReply> | { error?: string }>({
      type: "fillRun",
      overwrite: ($("#overwrite") as HTMLInputElement).checked,
      typeahead: ($("#typeahead") as HTMLInputElement).checked,
      ...(typeof tab?.id === "number" ? { tabId: tab.id } : {}),
    });
    if (!r || !("answered" in r) || !Array.isArray(r.answered)) {
      const failed = r !== null && r !== undefined && "error" in r && typeof r.error === "string" ? r.error : "Fill failed";
      status(failed, "error");
      return;
    }
    const outcomes = mergeFill(r);
    const f = outcomes.filter(o => o.filled);
    const manual = outcomes.filter(o => !o.filled && o.reason === "manual").length;
    const tooLong = outcomes.filter(o => !o.filled && o.reason === "too_long").length;
    status(`Filled ${f.length} (${f.filter(o => o.review).length} to review)` + (manual ? `, ${manual} to do by hand` : "") +
      (tooLong ? `, ${tooLong} too long for the field (left empty, yellow: shorten by hand)` : "") +
      (r.answered.length > 1 ? ` across ${r.answered.length} frames` : "") + ". Check the page, then submit yourself." + notAnswered(r), "ok");
    toast(`Filled ${f.length} fields!`);
    await refresh({ reloadContacts: false });
    const t = await scanTabExtended().catch(() => null);
    if (t) {
      renderMissedChecklist(t.audit);
      renderCoverage(t.tabCoverage.total);
    }
  } catch (e) {
    statusError(e, "Fill failed");
  } finally {
    done();
  }
};

$("#save").onclick = async () => {
  if (!bankReady) return;
  const done = busy($("#save") as HTMLButtonElement | null, "Saving…", () => !bankReady);
  try {
    const r = await toFrames<CaptureReply>({ type: "capture" }, { registered, idempotent: false });
    const c = sumCaptures(r);
    if (c.refused && c.added + c.updated === 0) {
      status(`Not saved: ${c.refused}` + notAnswered(r), "warn");
      toast("Not saved");
      return;
    }
    status(`Saved ${c.added + c.updated} answers` + (c.unchanged ? ` (${c.unchanged} already saved)` : "") + (c.skippedSecret ? `; ${c.skippedSecret} sensitive fields not saved.` : ".") + (c.skippedFull ? ` ${c.skippedFull} not saved: ${BANK_FULL}` : "") + notAnswered(r), "ok");
    toast(`Saved ${c.added + c.updated} answers!`);
    await refresh({ reloadContacts: false });
  } catch (e) {
    statusError(e, "Save failed");
  } finally {
    done();
  }
};

const clearMarksBtn = $("#clear-marks");
if (clearMarksBtn) {
  clearMarksBtn.onclick = async () => {
    try {
      await toFrames({ type: "clearMarks" }, { registered });
      toast("Field highlights cleared from page.");
    } catch (e) {
      statusError(e, "Could not clear highlights");
    }
  };
}

$("#basic-save").onclick = () => { void saveBasics(); };
$("#filter").oninput = render;
async function saveSelfIdSetting(targetChecked: boolean): Promise<void> {
  if (!bankReady) return;
  const box = $("#selfid") as HTMLInputElement;
  if (box.disabled) return;
  const prev = !targetChecked;
  const retryBtn = $("#settings-error-retry") as HTMLButtonElement | null;
  box.checked = targetChecked;
  box.disabled = true;
  if (retryBtn) retryBtn.disabled = true;
  clearBannerError("#settings-error");
  try {
    const res = await bgMutate(
      { type: "setSettings", settings: { captureSelfId: targetChecked } },
      "Could not save Voluntary Self-ID setting. Try again.",
    );
    if (!res.ok) {
      box.checked = prev;
      showBannerError("#settings-error", res.error, () => {
        void saveSelfIdSetting(targetChecked);
      });
      return;
    }
    toast(targetChecked ? "Voluntary Self-ID answers enabled." : "Voluntary Self-ID answers disabled.");
    await refresh({ reloadContacts: false });
  } finally {
    box.disabled = !bankReady;
    if (retryBtn) retryBtn.disabled = false;
  }
}

$("#selfid").onchange = async () => {
  if (!bankReady) return;
  await saveSelfIdSetting(($("#selfid") as HTMLInputElement).checked);
};
// "Type into search-as-you-type fields" is kept (chrome.storage.local), so the panel's Fill and the shortcut use it too.
const typeaheadBox = $("#typeahead") as HTMLInputElement | null;
if (typeaheadBox) {
  void (async () => {
    try { typeaheadBox.checked = parseTypeahead((await chrome.storage.local.get(TYPEAHEAD_KEY))[TYPEAHEAD_KEY]); } catch { typeaheadBox.checked = false; }
  })();
  typeaheadBox.onchange = async () => {
    const on = typeaheadBox.checked;
    try {
      await chrome.storage.local.set({ [TYPEAHEAD_KEY]: on });
      toast(on ? "Fill types into search-as-you-type fields, from the page panel and the shortcut too." : "Fill no longer types into search-as-you-type fields.");
    } catch (e) {
      typeaheadBox.checked = !on;
      toast(`Could not save that setting: ${e instanceof Error ? e.message : String(e)}`);
    }
  };
}
// "Type my city into location search boxes" is kept the same way, and is on until turned off.
const typeCityBox = $("#typecity") as HTMLInputElement | null;
if (typeCityBox) {
  void (async () => {
    try { typeCityBox.checked = parseTypeCity((await chrome.storage.local.get(TYPE_CITY_KEY))[TYPE_CITY_KEY]); } catch { typeCityBox.checked = false; }
  })();
  typeCityBox.onchange = async () => {
    const on = typeCityBox.checked;
    try {
      await chrome.storage.local.set({ [TYPE_CITY_KEY]: on });
      toast(on ? "Fill types your city into location search boxes, from the page panel and the shortcut too." : "Fill no longer types your city into location search boxes.");
    } catch (e) {
      typeCityBox.checked = !on;
      toast(`Could not save that setting: ${e instanceof Error ? e.message : String(e)}`);
    }
  };
}
// Review's provider is this browser's own preference (chrome.storage.local), not a bank setting: the Mac app validates those.
const providerSelect = $("#autofill-provider") as HTMLSelectElement | null;
if (providerSelect) {
  for (const p of PROVIDERS) {
    const o = document.createElement("option");
    o.value = p;
    o.textContent = PROVIDER_OPTIONS[p];
    providerSelect.append(o);
  }
  void (async () => {
    try { providerSelect.value = parseProvider((await chrome.storage.local.get(PROVIDER_KEY))[PROVIDER_KEY]); } catch { providerSelect.value = ""; }
  })();
  providerSelect.onchange = async () => {
    const p = parseProvider(providerSelect.value);
    try {
      await chrome.storage.local.set({ [PROVIDER_KEY]: p });
      toast(`AI review provider: ${providerSelect.selectedOptions[0]?.text ?? "Vani's configured autofill route"}`);
    } catch (e) {
      toast(`Could not save the AI review provider: ${e instanceof Error ? e.message : String(e)}`);
    }
  };
}
async function saveDisabledSetting(targetChecked: boolean): Promise<void> {
  if (!bankReady || !current || !host) return;
  const box = $("#disabled") as HTMLInputElement;
  if (box.disabled) return;
  const prev = !targetChecked;
  const retryBtn = $("#settings-error-retry") as HTMLButtonElement | null;
  box.checked = targetChecked;
  box.disabled = true;
  if (retryBtn) retryBtn.disabled = true;
  clearBannerError("#settings-error");
  const hosts = withHostDisabled(current.settings.disabledHosts, host, targetChecked);
  try {
    const res = await bgMutate(
      { type: "setSettings", settings: { disabledHosts: hosts } },
      "Could not save site setting. Try again.",
    );
    if (!res.ok) {
      box.checked = prev;
      showBannerError("#settings-error", res.error, () => {
        void saveDisabledSetting(targetChecked);
      });
      return;
    }
    toast(targetChecked ? `Disabled on ${host}.` : `Enabled on ${host}.`);
    await refresh({ reloadContacts: false });
  } finally {
    box.disabled = !bankReady;
    if (retryBtn) retryBtn.disabled = false;
  }
}

$("#disabled").onchange = async () => {
  if (!bankReady || !current || !host) return;
  await saveDisabledSetting(($("#disabled") as HTMLInputElement).checked);
};
$("#export").onclick = async () => {
  if (!bankReady || !current) return;
  await copyContactsOnce();
  const flag = await bg<{ copied?: boolean }>({ type: "contactsCopied" }).catch(() => ({ copied: false }));
  const includeContacts = ($("#export-include-contacts") as HTMLInputElement | null)?.checked === true;
  const warnEl = $("#export-warning");
  if (warnEl) { warnEl.textContent = ""; warnEl.hidden = true; }

  let body: string;
  let warning = "";
  if (flag?.copied) {
    if (includeContacts) {
      // Each contacts get is its own host process (not on the serial bank port), so they run side by side,
      // bounded like loadContacts; mapBounded keeps the order.
      const replies = (await mapBounded(Object.entries(ANSWER_KEY_BY_JARVIS), CONTACTS_CONCURRENCY, async ([jarvisKey, bankKey]) => {
        const reply = await bg<unknown>({ type: "contacts", op: "get", key: jarvisKey }).catch(() => null);
        return [bankKey, readGet(reply)] as [string, ContactGet];
      })).filter((r): r is [string, ContactGet] => r !== undefined);
      const merged = mergeContactsForExport(current.answers, replies, new Date().toISOString());
      const mergedAnswers = merged.answers;
      const unreachable = merged.unreachable;
      body = exportBank({ ...current, answers: mergedAnswers });
      if (unreachable > 0) {
        warning = "Warning: Jarvis was unreachable, so migrated contact details could not be included in this export.";
      }
    } else {
      body = exportBank(omitContactAnswers(current));
    }
  } else {
    body = exportBank(current);
    const out = $("#basic-status");
    if (out) out.textContent = `${NOT_RUN_NOTE}. This export still has contact basics because they were not copied.`;
  }

  if (warning && warnEl) {
    warnEl.textContent = warning;
    warnEl.hidden = false;
    announce(warning);
  }
  const url = URL.createObjectURL(new Blob([body], { type: "application/json" }));
  const a = document.createElement("a");
  a.href = url; a.download = `vani-answers-${new Date().toISOString().slice(0, 10)}.json`; a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
  toast(warning ? "Answers exported (Jarvis unreachable; contacts omitted)." : "Answers exported to JSON.");
};
$("#import-btn").onclick = () => {
  if (!bankReady) return;
  void chrome.tabs.create({ url: chrome.runtime.getURL(buildPickerPath({ mode: "import" })) });
};
$("#clear-bank-btn").onclick = async () => {
  if (!bankReady || !current) return;
  const count = Object.keys(current.answers).length;
  const ok = await openConfirmModal({
    title: "Clear Answer Bank?",
    message: `Clear all ${count} saved answer${count === 1 ? "" : "s"} from the answer bank? This cannot be undone.`,
    confirmLabel: "Clear Bank",
    destructive: true,
    trigger: $<HTMLButtonElement>("#clear-bank-btn"),
  });
  if (!ok) return;
  const res = await bgMutate({ type: "clearBank" }, "Could not clear the answer bank.");
  if (!res.ok) { toast(res.error.line); return; }
  toast("Answer bank cleared.");
  await refresh({ reloadContacts: false });
};
$("#clear-local-btn").onclick = async () => {
  let vault = currentVaultStatus;
  try {
    const r = await bg<{ vault?: VaultStatus }>({ type: "vaultStatus" });
    if (r?.vault) {
      vault = r.vault;
      renderVault(r.vault);
    }
  } catch { /* fall back to last known vault status; store still guards clearLocal */ }
  const includeVault = vault?.encrypted === true;
  const ok = await openConfirmModal(includeVault ? {
    title: "Reset Local Storage & Vault Encryption?",
    message: "Browser vault encryption is active. Use Clear bank to empty answers while keeping encryption. Resetting local storage will permanently wipe both local browser storage and vault encryption (including your encrypted answers and session key). Continue?",
    confirmLabel: "Reset Storage & Vault",
    destructive: true,
    trigger: $<HTMLButtonElement>("#clear-local-btn"),
  } : {
    title: "Reset Local Storage?",
    message: "Clear Vani browser storage (vaniBank, vaniBankMerged, and vaniBankHome) from chrome.storage.local and chrome.storage.session?",
    confirmLabel: "Reset Local Storage",
    destructive: true,
    trigger: $<HTMLButtonElement>("#clear-local-btn"),
  });
  if (!ok) return;
  const msg: ExtensionToBackground = includeVault ? { type: "clearLocal", includeVault: true } : { type: "clearLocal" };
  const res = await bgMutate(msg, "Could not reset local browser storage.");
  if (!res.ok) { toast(res.error.line); return; }
  toast(includeVault ? "Local browser storage and vault encryption cleared." : "Local browser storage cleared.");
  await refresh({ reloadContacts: false });
  await refreshVault();
};
$("#reset-home-btn").onclick = async () => {
  const ok = await openConfirmModal({
    title: "Reset Mac App Link?",
    message: "Reset the Mac app storage link (vaniBankHome)? The extension will re-detect whether to use the Mac app or browser storage.",
    confirmLabel: "Reset Link",
    destructive: true,
    trigger: $<HTMLButtonElement>("#reset-home-btn"),
  });
  if (!ok) return;
  const res = await bgMutate({ type: "resetHome" }, "Could not reset the Mac app link.");
  if (!res.ok) { toast(res.error.line); return; }
  toast("Mac app link reset.");
  await refresh({ reloadContacts: false });
};

function openSupportUrl(url: string): void {
  if (typeof chrome !== "undefined" && chrome.tabs?.create) {
    void chrome.tabs.create({ url });
  } else {
    window.open(url, "_blank", "noopener,noreferrer");
  }
}

const supportBugBtn = $("#support-bug") as HTMLButtonElement | null;
if (supportBugBtn) {
  supportBugBtn.onclick = () => openSupportUrl(SUPPORT_URLS.bugReport);
}

const supportGuideLink = $("#support-guide-link") as HTMLAnchorElement | null;
if (supportGuideLink) {
  supportGuideLink.href = SUPPORT_URLS.supportGuide;
  supportGuideLink.onclick = (e) => {
    e.preventDefault();
    openSupportUrl(SUPPORT_URLS.supportGuide);
  };
}

const supportSecurityLink = $("#support-security-link") as HTMLAnchorElement | null;
if (supportSecurityLink) {
  supportSecurityLink.href = SUPPORT_URLS.securityPolicy;
  supportSecurityLink.onclick = (e) => {
    e.preventDefault();
    openSupportUrl(SUPPORT_URLS.securityPolicy);
  };
}

const supportCopyDiagBtn = $("#support-copy-diag") as HTMLButtonElement | null;
if (supportCopyDiagBtn) {
  supportCopyDiagBtn.onclick = async () => {
    const version = (typeof chrome !== "undefined" && chrome.runtime?.getManifest?.()?.version) || "unknown";
    const text = formatExtensionDiagnostics({
      version,
      userAgent: typeof navigator !== "undefined" ? navigator.userAgent : "unknown",
      host,
    });
    try {
      await navigator.clipboard.writeText(text);
      flashCopied(supportCopyDiagBtn, "✓ Copied");
      toast("Diagnostics copied.");
    } catch {
      toast("Could not copy diagnostics.");
    }
  };
}

const supportExportBundleBtn = $("#support-export-bundle") as HTMLButtonElement | null;
const supportExportStatus = $("#support-export-status") as HTMLElement | null;
if (supportExportBundleBtn) {
  supportExportBundleBtn.onclick = async () => {
    const label = supportExportBundleBtn.querySelector("span");
    const orig = label?.textContent ?? "Export diagnostic bundle";
    supportExportBundleBtn.disabled = true;
    if (label) label.textContent = "Exporting...";
    const show = (msg: string) => {
      if (supportExportStatus) { supportExportStatus.textContent = msg; supportExportStatus.hidden = false; }
      toast(msg);
    };
    try {
      const r = await bg<{ dir?: string; path?: string; error?: string }>({ type: "exportDiagnosticBundle" });
      const dest = !r?.error ? (r?.dir || r?.path) : undefined;
      show(dest ? `Saved locally: ${dest}` : (r?.error || "Could not export diagnostic bundle."));
    } catch (e) {
      show(e instanceof Error ? e.message : String(e));
    } finally {
      supportExportBundleBtn.disabled = false;
      if (label) label.textContent = orig;
    }
  };
}

let retryingNativeHost = false;
async function retryNativeHostConnection(triggerBtn?: HTMLButtonElement | null): Promise<void> {
  if (retryingNativeHost) return;
  retryingNativeHost = true;
  const btns = [
    $("#native-host-retry") as HTMLButtonElement | null,
    $("#storage-retry-connection") as HTMLButtonElement | null,
  ].filter((b): b is HTMLButtonElement => b !== null);
  const orig = new Map<HTMLButtonElement, string>();
  for (const b of btns) {
    orig.set(b, b.textContent ?? "Retry connection");
    b.disabled = true;
  }
  if (triggerBtn) triggerBtn.textContent = "Checking...";
  try {
    await refresh({ fresh: true });
    if (mode === "mac-app") {
      toast("Connected to Vani Apply Mac app.");
    } else {
      toast("Still in browser-only mode. Open Vani Apply or check the setup guide.");
    }
  } catch (e) {
    statusError(e, "Connection check failed");
  } finally {
    retryingNativeHost = false;
    for (const b of btns) {
      b.disabled = false;
      b.textContent = orig.get(b) ?? "Retry connection";
    }
  }
}

const nativeHostRetryBtn = $("#native-host-retry") as HTMLButtonElement | null;
if (nativeHostRetryBtn) {
  nativeHostRetryBtn.onclick = () => { void retryNativeHostConnection(nativeHostRetryBtn); };
}
const storageRetryBtn = $("#storage-retry-connection") as HTMLButtonElement | null;
if (storageRetryBtn) {
  storageRetryBtn.onclick = () => { void retryNativeHostConnection(storageRetryBtn); };
}

// --- Browser vault encryption (browser-only installs) -------------------------------------
// The card shows when answers live in this browser, and while an encrypted browser copy waits to move to the Mac
// app (Unlock only): the Mac app's bank is its own file (vaultview.ts).

function setVaultError(msg: string | FriendlyError | null, opts: { invalid?: boolean; focus?: boolean } = {}): void {
  const box = $("#vault-error") as HTMLElement | null;
  const text = $("#vault-error-text") as HTMLElement | null;
  const pass = $("#vault-passphrase") as HTMLInputElement | null;
  if (!box || !text) return;
  if (!msg) {
    clearFieldError(pass, box, { textEl: text });
    return;
  }
  const line = typeof msg === "string" ? msg : msg.line;
  const detail = typeof msg === "string" ? "" : msg.detail;
  const passRow = $("#vault-passphrase-row");
  const passVisible = !!pass && (!passRow || !passRow.hidden);
  if (opts.invalid && passVisible) {
    setFieldError(pass, box, line, { textEl: text, detail, focus: opts.focus });
  } else {
    if (pass) {
      pass.removeAttribute("aria-invalid");
      removeDescribedBy(pass, box.id);
    }
    text.textContent = line;
    box.title = detail;
    box.hidden = false;
  }
}

let currentVaultStatus: VaultStatus | null = null;

function renderVault(vault: VaultStatus): void {
  currentVaultStatus = vault;
  const card = $("#vault-card");
  if (!card) return;
  const v = vaultView(vault);
  card.hidden = !v.card;
  if (!v.card) return;
  $("#vault-status-badge").textContent = v.badge;
  $("#vault-legacy-banner").hidden = !v.legacyBanner;
  const orphan = $("#vault-orphaned-banner");
  if (orphan) orphan.hidden = !v.orphanedBanner;
  $("#vault-passphrase-row").hidden = !v.passphraseRow;
  if (!v.passphraseRow) {
    const pass = $("#vault-passphrase");
    pass?.removeAttribute("aria-invalid");
    removeDescribedBy(pass, "vault-error");
  }
  $("#vault-enable").hidden = !v.enable;
  $("#vault-unlock").hidden = !v.unlock;
  $("#vault-lock").hidden = !v.lock;
  $("#vault-disable").hidden = !v.disable;
  const reset = $("#vault-reset");
  reset.hidden = !v.reset;
  reset.textContent = v.orphanedBanner ? "Reset vault to recover" : "Forgot passphrase: reset";
}

async function refreshVault(): Promise<void> {
  try {
    const r = await bg<{ vault?: VaultStatus }>({ type: "vaultStatus" });
    if (r?.vault) renderVault(r.vault);
  } catch (e) {
    setVaultError(`Could not read the vault state: ${e instanceof Error ? e.message : String(e)}`);
  }
}

function wireVaultControls(): void {
  const pass = $("#vault-passphrase") as HTMLInputElement | null;
  if (!pass) return;
  const vaultError = $("#vault-error") as HTMLElement | null;
  const vaultErrorText = $("#vault-error-text") as HTMLElement | null;
  clearOnInput(pass, vaultError, { textEl: vaultErrorText });
  const take = (): string => { const v = pass.value; pass.value = ""; return v; };
  // Each vault action takes a sequence number: a failed one shows its error
  // after its status refresh only if no later action started meanwhile, so a
  // retry that succeeded is not painted with the earlier attempt's error.
  let runSeq = 0;
  const run = async (msg: ExtensionToBackground, fallback: string, done: string, markPassphrase = false): Promise<void> => {
    const seq = ++runSeq;
    setVaultError(null);
    const res = await bgMutate<{ vault?: VaultStatus }>(msg, fallback);
    if (!res.ok) {
      await refreshVault();
      if (seq !== runSeq) return;
      setVaultError(res.error, { invalid: markPassphrase, focus: markPassphrase });
      return;
    }
    if (res.data?.vault) renderVault(res.data.vault);
    toast(done);
    await refresh({ reloadContacts: false });
  };
  $("#vault-enable").onclick = () => {
    if (pass.value.length < 8) {
      setVaultError("The passphrase needs at least 8 characters.", { invalid: true, focus: true });
      return;
    }
    const passphrase = take();
    void run({ type: "vaultEnable", passphrase }, "Could not encrypt the answers.", "Answers in this browser are encrypted.", true);
  };
  $("#vault-unlock").onclick = () => {
    if (!pass.value) {
      setVaultError("Enter your vault passphrase.", { invalid: true, focus: true });
      return;
    }
    const passphrase = take();
    void run({ type: "vaultUnlock", passphrase }, "Wrong passphrase.", "Unlocked until the browser quits.", true);
  };
  $("#vault-lock").onclick = () => { void run({ type: "vaultLock" }, "Could not lock the vault.", "Vault locked."); };
  $("#vault-disable").onclick = () => {
    if (!pass.value) {
      setVaultError("Enter your current passphrase to turn encryption off.", { invalid: true, focus: true });
      return;
    }
    const passphrase = take();
    void run({ type: "vaultDisable", passphrase }, "Could not turn encryption off.", "Encryption is off; answers are kept.", true);
  };
  $("#vault-keep-os-disk").onclick = () => { void run({ type: "vaultKeepOsDisk" }, "Could not save the choice.", "Keeping disk protection."); };
  const reset = $("#vault-reset") as HTMLButtonElement;
  reset.onclick = async () => {
    const orphaned = currentVaultStatus?.orphanedPref === true;
    const ok = await openConfirmModal(orphaned ? {
      title: "Reset browser vault?",
      message: "Browser vault encryption is marked active, but no encrypted answers were found in this browser. Resetting clears the leftover encryption setting so you can save or import answers again.",
      confirmLabel: "Reset vault",
      destructive: true,
      trigger: reset,
    } : {
      title: "Reset the encrypted vault?",
      message: "There is no way to recover a forgotten passphrase. Reset deletes the encrypted answers in this browser; you can then import a JSON backup or save answers again.",
      confirmLabel: "Delete encrypted answers",
      destructive: true,
      trigger: reset,
    });
    // The setting-only prompt promised no answers would be deleted: the store holds the reset to that (orphanOnly) and refuses it if
    // encrypted answers were saved since; run() then shows why and redraws the card, whose reset asks for the deleting confirmation.
    if (ok) await run({ type: "vaultReset", ...(orphaned ? { orphanOnly: true } : {}) }, "Could not reset the vault.", orphaned ? "Browser vault reset." : "Encrypted answers deleted.");
  };
}

// --- Isolated encrypted local sign-in credential store ------------------------------------

function setSignInError(msg: string | FriendlyError | null, target?: HTMLInputElement | null): void {
  const box = $("#signin-error") as HTMLElement | null;
  const text = $("#signin-error-text") as HTMLElement | null;
  if (!box || !text) return;
  if (!msg) {
    clearFieldError(target ?? null, box, { textEl: text });
    return;
  }
  const line = typeof msg === "string" ? msg : msg.line;
  const detail = typeof msg === "string" ? "" : msg.detail;
  if (target && !target.hidden) {
    setFieldError(target, box, line, { textEl: text, detail, focus: true });
  } else {
    text.textContent = line;
    box.title = detail;
    box.hidden = false;
  }
}

function normalizeSignInOriginInput(raw: string): string | null {
  try {
    const u = new URL(raw);
    if ((u.protocol !== "http:" && u.protocol !== "https:") || u.username !== "" || u.password !== "" || u.origin === "null") {
      return null;
    }
    return u.origin;
  } catch {
    return null;
  }
}

function renderSignInStore(state: CredentialStoreStatus, origins: string[], listError: string | null = null): void {
  const card = $("#signin-card") as HTMLElement | null;
  if (!card) return;
  const isMacApp = state.mode === "mac-app";
  const isUnlockedBrowser = !isMacApp && state.initialized && !state.locked;
  const canManage = (isMacApp && listError === null) || isUnlockedBrowser;

  const badgeEl = $("#signin-status-badge") as HTMLElement | null;
  if (badgeEl) {
    if (isMacApp) {
      badgeEl.textContent = listError ? "Keychain unavailable" : `macOS Keychain (${origins.length})`;
    } else if (!state.initialized) {
      badgeEl.textContent = "Off";
    } else if (state.locked) {
      badgeEl.textContent = "Locked";
    } else {
      badgeEl.textContent = `Unlocked (${origins.length})`;
    }
  }

  const descEl = $("#signin-desc") as HTMLElement | null;
  if (descEl) {
    descEl.textContent = isMacApp
      ? state.migrationPending
        ? "Portal credentials are stored in macOS Keychain via Vani Apply. Enter your previous browser passphrase below to migrate existing browser credentials to Keychain."
        : "Optional: store per-origin portal email and password in macOS Keychain via the Vani Apply Mac app for one-click sign-in fill. Never auto-captured, exported, or sent to any model. Vani never clicks Sign In automatically."
      : "Optional: store per-origin portal email and password locally in an isolated AES-256-GCM encrypted store for one-click sign-in fill. Never auto-captured, exported, or sent to any model. Vani never clicks Sign In automatically.";
  }

  const passLabel = $("#signin-passphrase-label") as HTMLElement | null;
  const passInput = $("#signin-passphrase") as HTMLInputElement | null;
  if (passLabel) {
    passLabel.textContent = isMacApp && state.migrationPending
      ? "Browser passphrase (for Keychain migration)"
      : "Sign-in store passphrase";
  }
  if (passInput) {
    passInput.placeholder = isMacApp && state.migrationPending
      ? "Enter browser passphrase"
      : state.initialized
        ? "Enter passphrase"
        : "At least 8 characters";
  }

  const passRow = $("#signin-passphrase-row") as HTMLElement | null;
  if (passRow) passRow.hidden = isMacApp ? !state.migrationPending : isUnlockedBrowser;

  const enableBtn = $("#signin-enable") as HTMLButtonElement | null;
  const unlockBtn = $("#signin-unlock") as HTMLButtonElement | null;
  const lockBtn = $("#signin-lock") as HTMLButtonElement | null;
  const migrateBtn = $("#signin-migrate") as HTMLButtonElement | null;
  const resetBtn = $("#signin-reset") as HTMLButtonElement | null;
  const actionsRow = $("#signin-actions") as HTMLElement | null;
  const manager = $("#signin-manager") as HTMLElement | null;

  if (enableBtn) enableBtn.hidden = isMacApp || state.initialized;
  if (unlockBtn) unlockBtn.hidden = isMacApp || !(state.initialized && state.locked);
  if (lockBtn) lockBtn.hidden = isMacApp || !isUnlockedBrowser;
  if (migrateBtn) migrateBtn.hidden = !(isMacApp && state.migrationPending);
  if (resetBtn) resetBtn.hidden = isMacApp || !state.initialized;
  if (actionsRow) actionsRow.hidden = isMacApp && !state.migrationPending;
  if (manager) manager.hidden = !canManage;

  if (listError) setSignInError(listError);

  const list = $("#signin-list") as HTMLElement | null;
  if (!list) return;
  list.replaceChildren();
  if (!canManage) return;
  if (origins.length === 0) {
    const empty = document.createElement("li");
    empty.className = "muted";
    empty.textContent = "No saved portal credentials yet.";
    list.append(empty);
    return;
  }
  for (const origin of origins) {
    const li = document.createElement("li");
    li.className = "row-between";
    li.style.gap = "6px";
    const info = document.createElement("div");
    info.style.minWidth = "0";
    info.style.flex = "1";
    const orig = document.createElement("div");
    orig.className = "setting-title";
    orig.textContent = origin;
    info.append(orig);

    const actions = document.createElement("div");
    actions.className = "row";
    actions.style.gap = "4px";
    const editBtn = document.createElement("button");
    editBtn.type = "button";
    editBtn.className = "sm";
    editBtn.textContent = "Edit";
    editBtn.onclick = () => {
      const originIn = $("#signin-origin") as HTMLInputElement | null;
      const userIn = $("#signin-username") as HTMLInputElement | null;
      const passIn = $("#signin-password") as HTMLInputElement | null;
      const cancelBtn = $("#signin-cancel-edit") as HTMLButtonElement | null;
      if (originIn) originIn.value = origin;
      if (userIn) { userIn.value = ""; userIn.focus(); }
      if (passIn) passIn.value = "";
      if (cancelBtn) cancelBtn.hidden = false;
    };
    const delBtn = document.createElement("button");
    delBtn.type = "button";
    delBtn.className = "sm danger";
    delBtn.textContent = "Delete";
    delBtn.onclick = () => {
      void (async () => {
        setSignInError(null);
        const res = await bgMutate<{ ok?: boolean; removed?: boolean }>({ type: "credDelete", origin }, "Could not delete credential.");
        if (!res.ok) { setSignInError(res.error); return; }
        await refreshSignInStore();
        toast("Credential deleted.");
      })();
    };
    actions.append(editBtn, delBtn);
    li.append(info, actions);
    list.append(li);
  }
}

// --- Custom site permissions (opt-in dynamic host registration) ----------------------------

let activeCustomOrigin: CustomOriginInfo | null = null;
let customOriginSeq = 0;

function hideCustomHostBanner(): void {
  activeCustomOrigin = null;
  const banner = $("#custom-host-banner");
  if (banner) banner.hidden = true;
}

async function refreshCustomHostBanner(tabUrl: string | undefined, seq: number): Promise<void> {
  const banner = $("#custom-host-banner");
  if (!banner) return;
  const info = tabUrl ? isCustomOriginEligible(tabUrl) : null;
  if (!info || typeof chrome === "undefined" || typeof chrome.permissions?.request !== "function") {
    hideCustomHostBanner();
    return;
  }
  const granted = await hasCustomOriginPermission(info.pattern).catch(() => false);
  if (closed || seq !== rescanSeq) return;
  if (granted) {
    hideCustomHostBanner();
    return;
  }
  activeCustomOrigin = info;
  const title = $("#custom-host-title");
  if (title) title.textContent = `Auto-attach on ${info.host}`;
  banner.hidden = false;
}

function setCustomOriginsError(msg: string | null): void {
  const box = $("#custom-origins-error");
  const text = $("#custom-origins-error-text");
  if (!box || !text) return;
  if (!msg) {
    box.hidden = true;
    text.textContent = "";
    return;
  }
  text.textContent = msg;
  box.hidden = false;
}

async function refreshCustomOrigins(): Promise<void> {
  const list = $("#custom-origins-list");
  const empty = $("#custom-origins-empty");
  if (!list || !empty) return;
  const mySeq = ++customOriginSeq;
  setCustomOriginsError(null);
  let patterns: string[];
  try {
    patterns = await listGrantedCustomOrigins();
  } catch (e) {
    if (closed || mySeq !== customOriginSeq) return;
    setCustomOriginsError(friendlyError(e, "Could not load custom site permissions.").line);
    return;
  }
  if (closed || mySeq !== customOriginSeq) return;
  list.textContent = "";
  empty.hidden = patterns.length > 0;
  for (const pattern of patterns) {
    const displayOrigin = pattern.endsWith("/*") ? pattern.slice(0, -2) : pattern;
    const li = document.createElement("li");
    const label = document.createElement("span");
    label.className = "custom-origin-label";
    label.textContent = displayOrigin;
    label.title = displayOrigin;
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "sm danger";
    btn.textContent = "Revoke";
    btn.setAttribute("aria-label", `Revoke access for ${displayOrigin}`);
    btn.onclick = async () => {
      btn.disabled = true;
      setCustomOriginsError(null);
      try {
        await revokeCustomOrigin(pattern);
        toast(`Revoked access for ${displayOrigin}.`);
        await refreshCustomOrigins();
        const [tab] = await chrome.tabs.query({ active: true, currentWindow: true }).catch(() => []);
        await refreshCustomHostBanner(tab?.url, rescanSeq);
      } catch (e) {
        btn.disabled = false;
        setCustomOriginsError(friendlyError(e, "Could not revoke site permission.").line);
      }
    };
    li.append(label, btn);
    list.append(li);
  }
}

async function refreshSignInStore(): Promise<void> {
  try {
    const r = await bg<{ ok?: boolean; credentials?: CredentialStoreStatus; error?: string }>({ type: "credStatus" });
    if (r?.error) {
      setSignInError(r.error);
      return;
    }
    const status = r?.credentials;
    if (!status) return;
    let origins: string[] = [];
    let listError: string | null = null;
    if (status.mode === "mac-app" || (status.initialized && !status.locked)) {
      const listReply = await bg<{ ok?: boolean; origins?: string[]; error?: string }>({ type: "credListOrigins" });
      if (listReply?.error) {
        listError = listReply.error;
      } else if (Array.isArray(listReply?.origins)) {
        origins = listReply.origins.filter((o): o is string => typeof o === "string");
      }
    }
    renderSignInStore(status, origins, listError);
  } catch (e) {
    setSignInError(`Could not read sign-in store state: ${e instanceof Error ? e.message : String(e)}`);
  }
}

function wireSignInControls(): void {
  const pass = $("#signin-passphrase") as HTMLInputElement | null;
  if (!pass) return;
  const errBox = $("#signin-error") as HTMLElement | null;
  const errText = $("#signin-error-text") as HTMLElement | null;
  clearOnInput(pass, errBox, { textEl: errText });
  const originIn = $("#signin-origin") as HTMLInputElement | null;
  const userIn = $("#signin-username") as HTMLInputElement | null;
  const credPassIn = $("#signin-password") as HTMLInputElement | null;
  const cancelBtn = $("#signin-cancel-edit") as HTMLButtonElement | null;

  const takePass = (): string => { const v = pass.value; pass.value = ""; return v; };
  const clearForm = (): void => {
    if (originIn) originIn.value = "";
    if (userIn) userIn.value = "";
    if (credPassIn) credPassIn.value = "";
    if (cancelBtn) cancelBtn.hidden = true;
  };

  let seq = 0;
  const run = async <T = { ok?: boolean }>(
    msg: ExtensionToBackground,
    fallback: string,
    done: string | ((data: T | undefined) => string),
    target?: HTMLInputElement | null,
  ): Promise<boolean> => {
    const mine = ++seq;
    setSignInError(null, target);
    const res = await bgMutate<T>(msg, fallback);
    if (!res.ok) {
      await refreshSignInStore();
      if (mine === seq) setSignInError(res.error, target);
      return false;
    }
    await refreshSignInStore();
    toast(typeof done === "function" ? done(res.data) : done);
    return true;
  };

  const enableBtn = $("#signin-enable") as HTMLButtonElement | null;
  if (enableBtn) {
    enableBtn.onclick = () => {
      if (pass.value.length < 8) {
        setSignInError("The passphrase needs at least 8 characters.", pass);
        return;
      }
      void run({ type: "credUnlock", passphrase: takePass() }, "Could not enable sign-in store.", "Sign-in store enabled.", pass);
    };
  }
  const unlockBtn = $("#signin-unlock") as HTMLButtonElement | null;
  if (unlockBtn) {
    unlockBtn.onclick = () => {
      if (!pass.value) {
        setSignInError("Enter your sign-in store passphrase.", pass);
        return;
      }
      void run({ type: "credUnlock", passphrase: takePass() }, "Wrong passphrase.", "Sign-in store unlocked.", pass);
    };
  }
  const lockBtn = $("#signin-lock") as HTMLButtonElement | null;
  if (lockBtn) {
    lockBtn.onclick = () => {
      clearForm();
      void run({ type: "credLock" }, "Could not lock sign-in store.", "Sign-in store locked.");
    };
  }
  const migrateBtn = $("#signin-migrate") as HTMLButtonElement | null;
  if (migrateBtn) {
    migrateBtn.onclick = () => {
      if (!pass.value) {
        setSignInError("Enter your browser credential passphrase to migrate to macOS Keychain.", pass);
        return;
      }
      void run<{ migrated?: number }>(
        { type: "credMigrate", passphrase: takePass() },
        "Could not migrate credentials to macOS Keychain.",
        data => {
          const n = typeof data?.migrated === "number" ? data.migrated : 0;
          return n === 1 ? "Migrated 1 credential to macOS Keychain." : `Migrated ${n} credentials to macOS Keychain.`;
        },
        pass,
      );
    };
  }
  const resetBtn = $("#signin-reset") as HTMLButtonElement | null;
  if (resetBtn) {
    resetBtn.onclick = async () => {
      const ok = await openConfirmModal({
        title: "Reset sign-in credential store?",
        message: "There is no way to recover a forgotten passphrase. Reset deletes all encrypted sign-in credentials saved in this browser.",
        confirmLabel: "Delete sign-in credentials",
        destructive: true,
        trigger: resetBtn,
      });
      if (ok) {
        clearForm();
        await run({ type: "credReset" }, "Could not reset sign-in store.", "Sign-in store reset.");
      }
    };
  }
  const useTabBtn = $("#signin-use-tab") as HTMLButtonElement | null;
  if (useTabBtn) {
    useTabBtn.onclick = async () => {
      try {
        const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
        if (tab?.url && originIn) {
          const origin = normalizeSignInOriginInput(tab.url);
          if (origin) originIn.value = origin;
        }
      } catch { /* ignore */ }
    };
  }
  const saveBtn = $("#signin-save") as HTMLButtonElement | null;
  if (saveBtn) {
    saveBtn.onclick = async () => {
      const rawOrigin = originIn?.value.trim() ?? "";
      const username = userIn?.value.trim() ?? "";
      const password = credPassIn?.value ?? "";
      const origin = normalizeSignInOriginInput(rawOrigin);
      if (!origin) { setSignInError("Enter a valid http(s) portal origin (for example https://company.myworkdayjobs.com).", originIn); return; }
      if (!username) { setSignInError("Enter an email or username.", userIn); return; }
      if (!password) { setSignInError("Enter a password.", credPassIn); return; }
      const ok = await run({ type: "credPut", origin, username, password }, "Could not save credential.", "Sign-in credential saved.", originIn);
      if (ok) clearForm();
    };
  }
  if (cancelBtn) {
    cancelBtn.onclick = () => {
      clearForm();
      setSignInError(null);
    };
  }
}

function wireCustomHostControls(): void {
  const enableBtn = $("#custom-host-enable") as HTMLButtonElement | null;
  if (!enableBtn) return;
  enableBtn.onclick = () => {
    const info = activeCustomOrigin;
    if (!info || enableBtn.disabled) return;
    enableBtn.disabled = true;
    // Call chrome.permissions.request synchronously inside the click handler to preserve the user gesture.
    void requestAndRegisterCustomOrigin(info.pattern).then(
      async res => {
        enableBtn.disabled = false;
        if (!res.granted) {
          toast("Permission not granted; Vani still works on demand when you open the popup.");
          return;
        }
        hideCustomHostBanner();
        toast(`Auto-attach enabled for ${info.host}.`);
        await refreshCustomOrigins();
        await rescanTab(false);
      },
      e => {
        enableBtn.disabled = false;
        statusError(e, "Could not enable auto-attach");
      },
    );
  };
}

buildBasics();
wireVaultControls();
wireSignInControls();
wireCustomHostControls();
syncBankControls();
void init();
void refreshVault();
void refreshSignInStore();
void refreshCustomOrigins();
