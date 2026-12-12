// Dedicated extension tab for file selection (PDF resume attachment and JSON answer-bank import).
// Opening native OS file pickers inside the toolbar popup dismisses the popup on Safari and macOS Chrome
// before onchange runs; this extension tab stays open and uses the existing extensionTab sender rights
// (messages.ts) to send resumePut / resumeInfo / resumePreview / resumeDelete / replaceBank directly.
import type { ExtensionToBackground } from "./messages";
import { isRecord } from "./guards";
import { MAX_RESUME_BYTES, checkResumeName, isPdf, parseResumeInfo, parseResumeOpen, resumeKey, toBase64 } from "./resume";
import { MAX_BANK_BYTES, parseBank } from "./bank";

export type PickerMode = "resume" | "import";

export interface PickerParams {
  mode: PickerMode;
  url?: string;
  tabId?: number;
  title?: string;
}

/** Build the relative picker.html URL with query parameters for chrome.runtime.getURL. */
export function buildPickerPath(params: PickerParams): string {
  const qs = new URLSearchParams();
  qs.set("mode", params.mode);
  if (params.url) qs.set("url", params.url);
  if (params.tabId !== undefined && Number.isInteger(params.tabId) && params.tabId >= 0) {
    qs.set("tabId", String(params.tabId));
  }
  if (params.title) qs.set("title", params.title.slice(0, 140));
  return `picker.html?${qs.toString()}`;
}

/** Parse query string parameters for picker.html. */
export function parsePickerParams(search: string): PickerParams {
  const qs = new URLSearchParams(search);
  const rawMode = qs.get("mode");
  const mode: PickerMode = rawMode === "import" ? "import" : "resume";
  const rawUrl = qs.get("url")?.trim() || undefined;
  const rawTabId = qs.get("tabId");
  const parsedTabId = rawTabId !== null && /^\d+$/.test(rawTabId) ? Number(rawTabId) : undefined;
  const tabId = parsedTabId !== undefined && Number.isSafeInteger(parsedTabId) ? parsedTabId : undefined;
  const title = qs.get("title")?.trim().slice(0, 140) || undefined;
  return { mode, url: rawUrl, tabId, title };
}

/** Format a concise job posting display label for the header pill. */
export function formatJobContext(url?: string, title?: string): string {
  if (!url) return "";
  let host = "";
  try { host = new URL(url).hostname; } catch { host = url; }
  if (title) return `${host} · ${title}`;
  return host;
}

const kb = (n: number): string => `${Math.max(1, Math.round(n / 1024))} KB`;

type Send = <T>(msg: ExtensionToBackground) => Promise<T>;

export interface PickerEnv {
  doc: Document;
  search: string;
  send: Send;
  confirmFn: (msg: string) => boolean;
  closeTab: () => void;
  replaceUrl?: (path: string) => void;
}

export interface PickerController {
  getMode(): PickerMode;
  setMode(next: PickerMode): void;
  handleResumeFile(file: { name: string; size: number; arrayBuffer(): Promise<ArrayBuffer> }): Promise<void>;
  handleImportFile(file: { name: string; size?: number; text(): Promise<string> }): Promise<void>;
  refreshResume(): Promise<void>;
}

export async function initPicker(env: PickerEnv): Promise<PickerController> {
  const { doc, send, confirmFn, closeTab } = env;
  const params = parsePickerParams(env.search);
  let jobUrl = params.url;
  let validJobKey = jobUrl ? resumeKey(jobUrl) : null;
  let jobTitle = params.title;
  let shownKey: string | null = validJobKey;
  let mode: PickerMode = params.mode;

  const byId = <T extends HTMLElement = HTMLElement>(id: string): T => doc.getElementById(id) as T;

  const contextPill = byId("context-pill");
  const contextLabel = byId("context-label");
  const contextValue = byId("context-value");

  const resumeSection = byId("mode-resume");
  const importSection = byId("mode-import");
  const switcherSection = byId("mode-switcher");
  const switcherTitle = byId("switcher-title");
  const switcherLinkText = byId("switcher-link-text");
  const modeSwitchBtn = byId<HTMLButtonElement>("mode-switch-btn");

  const resumeDropzone = byId("resume-dropzone");
  const resumeInput = byId<HTMLInputElement>("resume-file");
  const choosePdfBtn = byId<HTMLButtonElement>("choose-pdf-btn");
  const attachmentRow = byId("attachment-row");
  const resumeFileName = byId("resume-file-name");
  const viewResumeBtn = byId<HTMLButtonElement>("view-resume-btn");
  const removeResumeBtn = byId<HTMLButtonElement>("remove-resume-btn");
  const resumeBanner = byId("resume-banner");
  const resumeBannerText = byId("resume-banner-text");
  const resumeBannerAction = byId<HTMLButtonElement>("resume-banner-action");
  const closeTabBtn = byId<HTMLButtonElement>("close-tab-btn");

  const importDropzone = byId("import-dropzone");
  const importInput = byId<HTMLInputElement>("import-file");
  const chooseJsonBtn = byId<HTMLButtonElement>("choose-json-btn");
  const importBanner = byId("import-banner");
  const importBannerText = byId("import-banner-text");
  const closeImportTabBtn = byId<HTMLButtonElement>("close-import-tab-btn");

  function setBanner(
    el: HTMLElement,
    textEl: HTMLElement,
    msg: string,
    tone: "ok" | "error" | "info",
    action?: { label: string; onClick: () => void },
  ): void {
    textEl.textContent = msg;
    el.dataset.tone = tone;
    el.hidden = !msg;
    if (el === resumeBanner && resumeBannerAction) {
      if (action) {
        resumeBannerAction.textContent = action.label;
        resumeBannerAction.onclick = action.onClick;
        resumeBannerAction.hidden = false;
      } else {
        resumeBannerAction.textContent = "";
        resumeBannerAction.onclick = null;
        resumeBannerAction.hidden = true;
      }
    }
  }

  function syncModeUi(): void {
    const isResume = mode === "resume";
    resumeSection.hidden = !isResume;
    importSection.hidden = isResume;

    if (isResume) {
      doc.title = "Vani Apply — Attach Job Resume (PDF)";
      contextLabel.textContent = "Bound to job posting:";
      contextValue.textContent = validJobKey ? formatJobContext(jobUrl, jobTitle) : "No job posting bound";
      contextPill.hidden = false;
      switcherTitle.textContent = "Backup & Restore";
      switcherLinkText.textContent = "Switch to Import answers (JSON) mode";
      switcherSection.hidden = false;
    } else {
      doc.title = "Vani Apply — Import Saved Answers (JSON)";
      contextLabel.textContent = "Mode:";
      contextValue.textContent = "Backup & Restore (JSON)";
      contextPill.hidden = false;
      if (validJobKey) {
        switcherTitle.textContent = "Job Resume";
        switcherLinkText.textContent = "Switch to Attach Job Resume (PDF) mode";
        switcherSection.hidden = false;
      } else {
        switcherSection.hidden = true;
      }
    }
  }

  function setMode(next: PickerMode): void {
    mode = next;
    syncModeUi();
    env.replaceUrl?.(buildPickerPath({ mode, url: jobUrl, tabId: params.tabId, title: jobTitle }));
    if (mode === "resume" && validJobKey) void refreshResume();
  }

  function rebindTarget(nextUrl: string, nextKey: string, nextTitle?: string): void {
    jobUrl = nextUrl;
    validJobKey = nextKey;
    shownKey = nextKey;
    jobTitle = nextTitle;
    syncModeUi();
    env.replaceUrl?.(buildPickerPath({ mode, url: jobUrl, tabId: params.tabId, title: jobTitle }));
    setBanner(resumeBanner, resumeBannerText, "", "info");
    void refreshResume();
  }

  async function checkSourceTabDrift(): Promise<void> {
    if (params.tabId === undefined || !validJobKey) return;
    let raw: unknown;
    try {
      raw = await send<unknown>({
        type: "resumeSessionStatus",
        tabId: params.tabId,
        expectedKey: validJobKey,
      });
    } catch {
      return;
    }
    if (!isRecord(raw) || raw.drifted !== true) return;
    const nextUrl = typeof raw.currentUrl === "string" ? raw.currentUrl : null;
    const nextKey = typeof raw.currentKey === "string" && resumeKey(raw.currentKey) === raw.currentKey ? raw.currentKey : null;
    const nextTitle = typeof raw.currentTitle === "string" && raw.currentTitle.trim() !== "" ? raw.currentTitle.trim().slice(0, 140) : undefined;
    const pinnedLabel = formatJobContext(jobUrl, jobTitle);
    if (nextUrl && nextKey) {
      const nextLabel = formatJobContext(nextUrl, nextTitle);
      setBanner(
        resumeBanner,
        resumeBannerText,
        `Source tab navigated to ${nextLabel}. Still pinned to ${pinnedLabel}.`,
        "info",
        {
          label: "Switch to new job",
          onClick: () => rebindTarget(nextUrl, nextKey, nextTitle),
        },
      );
    } else {
      setBanner(
        resumeBanner,
        resumeBannerText,
        `Source tab left this posting. Still pinned to ${pinnedLabel}.`,
        "info",
      );
    }
  }

  async function refreshResume(opts: { preserveBanner?: boolean } = {}): Promise<void> {
    if (!jobUrl || !validJobKey) {
      choosePdfBtn.disabled = true;
      attachmentRow.hidden = true;
      setBanner(resumeBanner, resumeBannerText, "This picker tab is not bound to a valid job posting URL.", "error");
      return;
    }
    choosePdfBtn.disabled = false;
    let info;
    try {
      // Query by pinned jobUrl only (never pass tabId here) so source-tab navigation cannot silently swap shownKey.
      info = parseResumeInfo(await send<unknown>({ type: "resumeInfo", url: jobUrl }));
    } catch (e) {
      info = { error: e instanceof Error ? e.message : String(e) };
    }
    shownKey = validJobKey;
    let hasError = false;
    if ("error" in info) {
      hasError = true;
      attachmentRow.hidden = true;
      const msg = /reachable/.test(info.error)
        ? "Needs the Vani Apply Mac app, which keeps the resume."
        : `Could not read resume status: ${info.error}`;
      setBanner(resumeBanner, resumeBannerText, msg, "error");
    } else if (!info.found) {
      attachmentRow.hidden = true;
      if (info.several) {
        setBanner(resumeBanner, resumeBannerText, "More than one resume is saved on this page.", "info");
      }
    } else {
      const datePart = info.pickedAt ? `, chosen ${info.pickedAt.slice(0, 10)}` : "";
      resumeFileName.textContent = `${info.name} (${kb(info.bytes)}${datePart})`;
      attachmentRow.hidden = false;
    }
    if (!hasError && !opts.preserveBanner) {
      await checkSourceTabDrift();
    }
  }

  async function handleResumeFile(file: { name: string; size: number; arrayBuffer(): Promise<ArrayBuffer> }): Promise<void> {
    if (!jobUrl || !validJobKey) {
      setBanner(resumeBanner, resumeBannerText, "Cannot attach resume: no valid job posting key.", "error");
      return;
    }
    const checkedName = checkResumeName(file.name);
    if (!checkedName) {
      setBanner(resumeBanner, resumeBannerText, "Choose a .pdf file with a valid file name.", "error");
      return;
    }
    if (file.size <= 0) {
      setBanner(resumeBanner, resumeBannerText, `${checkedName} is empty; not attached.`, "error");
      return;
    }
    if (file.size > MAX_RESUME_BYTES) {
      setBanner(resumeBanner, resumeBannerText, `${checkedName} is over ${MAX_RESUME_BYTES / 1024} KB; not attached.`, "error");
      return;
    }

    choosePdfBtn.disabled = true;
    try {
      const bytes = new Uint8Array(await file.arrayBuffer());
      if (bytes.length > MAX_RESUME_BYTES) {
        setBanner(resumeBanner, resumeBannerText, `${checkedName} is over ${MAX_RESUME_BYTES / 1024} KB; not attached.`, "error");
        return;
      }
      if (!isPdf(bytes)) {
        setBanner(resumeBanner, resumeBannerText, `${checkedName} is not a valid PDF file.`, "error");
        return;
      }
      const pdf = toBase64(bytes);
      const r = await send<{ ok?: boolean; error?: string }>({
        type: "resumePut",
        url: shownKey ?? validJobKey,
        name: checkedName,
        pdf,
      });
      if (r?.error) {
        setBanner(resumeBanner, resumeBannerText, `Not attached: ${r.error}`, "error");
        return;
      }
      resumeFileName.textContent = `${checkedName} (${kb(bytes.length)})`;
      attachmentRow.hidden = false;
      setBanner(resumeBanner, resumeBannerText, "Resume attached for this job posting.", "ok");
      await refreshResume({ preserveBanner: true });
    } catch (e) {
      setBanner(resumeBanner, resumeBannerText, `Not attached: ${e instanceof Error ? e.message : String(e)}`, "error");
    } finally {
      choosePdfBtn.disabled = false;
    }
  }

  /** The file is size-checked and parsed before anything is asked or sent, so a bad file never reaches the confirmation. */
  async function handleImportFile(file: { name: string; size?: number; text(): Promise<string> }): Promise<void> {
    let json: string;
    let parsed: ReturnType<typeof parseBank>;
    try {
      if (typeof file.size === "number" && file.size > MAX_BANK_BYTES) {
        throw new Error(`bank file is larger than ${MAX_BANK_BYTES} bytes`);
      }
      json = await file.text();
      parsed = parseBank(json);
    } catch (e) {
      setBanner(importBanner, importBannerText, `Import refused: ${e instanceof Error ? e.message : String(e)}`, "error");
      return;
    }
    const incoming = Object.keys(parsed.bank.answers).length;
    const dropped = parsed.droppedSecret > 0
      ? ` ${parsed.droppedSecret} secret-looking ${parsed.droppedSecret === 1 ? "entry" : "entries"} will be dropped.`
      : "";
    const ask = `Replace all saved answers with "${file.name}" (${incoming} ${incoming === 1 ? "answer" : "answers"})?${dropped}`;
    if (!confirmFn(ask)) return;
    chooseJsonBtn.disabled = true;
    try {
      const r = await send<{ ok?: boolean; answers?: number; droppedSecret?: number; error?: string }>({
        type: "replaceBank",
        json,
      });
      if (r?.error) {
        setBanner(importBanner, importBannerText, `Import refused: ${r.error}`, "error");
        return;
      }
      const count = typeof r?.answers === "number" ? r.answers : 0;
      const dropped = r?.droppedSecret ? `; ${r.droppedSecret} sensitive entries dropped.` : ".";
      setBanner(importBanner, importBannerText, `Imported ${count} answers${dropped}`, "ok");
    } catch (e) {
      setBanner(importBanner, importBannerText, `Import failed: ${e instanceof Error ? e.message : String(e)}`, "error");
    } finally {
      chooseJsonBtn.disabled = false;
    }
  }

  // Wire buttons and file inputs
  choosePdfBtn.onclick = () => { resumeInput.click(); };
  resumeInput.onchange = async () => {
    const file = resumeInput.files?.[0];
    resumeInput.value = "";
    if (!file) return;
    await handleResumeFile(file);
  };

  viewResumeBtn.onclick = async () => {
    if (!validJobKey) return;
    viewResumeBtn.disabled = true;
    try {
      const key = shownKey ?? validJobKey;
      // Omit tabId so preview opens the pinned posting key even if the source tab drifted.
      const r = parseResumeOpen(await send<unknown>({
        type: "resumePreview",
        key,
      }));
      if ("ok" in r) {
        setBanner(resumeBanner, resumeBannerText, `Opened ${r.name} in Preview.`, "ok");
      } else if ("found" in r && r.changed) {
        setBanner(resumeBanner, resumeBannerText, "This page changed, so that resume was not opened.", "error");
      } else if ("found" in r && r.several) {
        attachmentRow.hidden = true;
        setBanner(resumeBanner, resumeBannerText, "More than one resume is saved on this page, so none was opened.", "info");
      } else if ("found" in r) {
        attachmentRow.hidden = true;
        setBanner(resumeBanner, resumeBannerText, "No resume is saved for this job posting.", "info");
      } else {
        setBanner(resumeBanner, resumeBannerText, `Could not open it: ${r.error}`, "error");
      }
    } catch (e) {
      setBanner(resumeBanner, resumeBannerText, `Could not open it: ${e instanceof Error ? e.message : String(e)}`, "error");
    } finally {
      viewResumeBtn.disabled = false;
    }
  };

  removeResumeBtn.onclick = async () => {
    if (!validJobKey) return;
    removeResumeBtn.disabled = true;
    try {
      const r = await send<{ ok?: boolean; error?: string }>({
        type: "resumeDelete",
        url: shownKey ?? validJobKey,
      });
      if (r?.error) {
        setBanner(resumeBanner, resumeBannerText, `Not removed: ${r.error}`, "error");
        return;
      }
      attachmentRow.hidden = true;
      setBanner(resumeBanner, resumeBannerText, "Resume removed from this job posting.", "info");
      await refreshResume({ preserveBanner: true });
    } catch (e) {
      setBanner(resumeBanner, resumeBannerText, `Not removed: ${e instanceof Error ? e.message : String(e)}`, "error");
    } finally {
      removeResumeBtn.disabled = false;
    }
  };

  chooseJsonBtn.onclick = () => { importInput.click(); };
  importInput.onchange = async () => {
    const file = importInput.files?.[0];
    importInput.value = "";
    if (!file) return;
    await handleImportFile(file);
  };

  // Drag-and-drop support on dropzones
  const bindDrop = (zone: HTMLElement, onFile: (file: File) => Promise<void>) => {
    zone.addEventListener("dragover", e => {
      e.preventDefault();
      zone.classList.add("drag-over");
    });
    zone.addEventListener("dragleave", () => {
      zone.classList.remove("drag-over");
    });
    zone.addEventListener("drop", e => {
      e.preventDefault();
      zone.classList.remove("drag-over");
      const file = (e as DragEvent).dataTransfer?.files?.[0];
      if (file) void onFile(file);
    });
  };
  bindDrop(resumeDropzone, handleResumeFile);
  bindDrop(importDropzone, handleImportFile);

  modeSwitchBtn.onclick = () => {
    setMode(mode === "resume" ? "import" : "resume");
  };
  closeTabBtn.onclick = closeTab;
  closeImportTabBtn.onclick = closeTab;

  syncModeUi();
  if (mode === "resume") {
    await refreshResume();
  }

  return {
    getMode: () => mode,
    setMode,
    handleResumeFile,
    handleImportFile,
    refreshResume,
  };
}

// Auto-boot when loaded in the extension tab (picker.html).
// popup.ts imports buildPickerPath from this module, so the boot must key on the page actually being picker.html:
// any other page that happens to have a #mode-resume element must not start a picker.
const onPickerPage = typeof window !== "undefined" && /\/picker\.html$/.test(window.location?.pathname ?? "");
if (onPickerPage && typeof document !== "undefined" && typeof chrome !== "undefined" && chrome?.runtime?.sendMessage) {
  if (document.getElementById("mode-resume")) {
    void initPicker({
      doc: document,
      search: window.location.search,
      send: <T>(msg: ExtensionToBackground) => chrome.runtime.sendMessage<T>(msg),
      confirmFn: msg => window.confirm(msg),
      closeTab: () => window.close(),
      replaceUrl: path => {
        try { window.history.replaceState(null, "", path); } catch { /* ignore */ }
      },
    }).then(ctrl => {
      window.addEventListener("focus", () => {
        if (ctrl.getMode() === "resume") void ctrl.refreshResume();
      });
    });
  }
}
