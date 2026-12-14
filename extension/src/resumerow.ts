// The popup's "Resume for this job" row: shows which PDF is bound to the active
// tab's job page, opens the dedicated picker tab to bind one (Attach PDF), opens it in
// Preview (View) and unbinds it (Remove). The bytes stay in the Mac app. View asks the
// app to open Preview; the popup never receives the file.
import type { ExtensionToBackground } from "./messages";
import { buildPickerPath } from "./picker";
import { parseResumeInfo, parseResumeOpen, resumeKey } from "./resume";

export interface DocRowEls {
  row: HTMLElement;
  name: HTMLElement;
  meta?: HTMLElement;
  status: HTMLElement;
  view: HTMLButtonElement;
  remove: HTMLButtonElement;
}

export interface ResumeRowEls extends DocRowEls {
  pick: HTMLButtonElement;
}

export interface ResumeRowOptions {
  /** Returns false once a newer rescan started or the popup closed; stale async replies are dropped. */
  isCurrent?: () => boolean;
  /** Opens the dedicated picker extension tab for this job posting. Defaults to chrome.tabs.create. */
  openPicker?: (target: { url: string; tabId?: number }) => Promise<void> | void;
}

export type LiveTab = () => Promise<string | { url?: string; tabId?: number } | undefined>;
type Send = <T>(msg: ExtensionToBackground) => Promise<T>;

export const kb = (n: number) => `${Math.max(1, Math.round(n / 1024))} KB`;
export const chosenDate = (p: string) => (p ? `, chosen ${p.slice(0, 10)}` : "");
const errMsg = (e: unknown) => (e instanceof Error ? e.message : String(e));

function asLive(v: string | { url?: string; tabId?: number } | undefined): { url?: string; tabId?: number } {
  if (typeof v === "string") return { url: v };
  return v ?? {};
}

export interface DocRowConfig {
  noun: "resume" | "cover letter";
  emptyText: string;
  infoType: "resumeInfo" | "coverInfo";
  openType: "resumePreview" | "coverOpen";
  deleteType: "resumeDelete" | "coverDelete";
  renderInfo: (raw: unknown, els: DocRowEls) => { key?: string; showActions: boolean; showView: boolean } | { error: string } | { several: true } | null;
}

/** Shared live-tab, Preview, and Remove controller for Job resume and Job cover letter cards. */
export async function jobDocRow(
  tabUrl: string | undefined,
  els: DocRowEls,
  send: Send,
  cfg: DocRowConfig,
  liveURL?: LiveTab,
  tabId?: number,
  opts?: { isCurrent?: () => boolean; onBound?: (ctx: { stillThisPage: (action: "opened" | "chosen" | "removed") => Promise<boolean>; getTarget: () => { url: string; tabId?: number } }) => void },
): Promise<void> {
  const stale = (): boolean => (opts?.isCurrent ? !opts.isCurrent() : false);
  if (stale()) return;
  if (!tabUrl || !resumeKey(tabUrl)) { els.row.hidden = true; return; }
  els.row.hidden = false;
  let pageURL = tabUrl;
  let boundTab = tabId;
  let shownKey: string | null = resumeKey(tabUrl);

  const hide = () => {
    els.view.hidden = true;
    els.remove.hidden = true;
    if (els.meta) els.meta.hidden = true;
  };
  const setStatus = (text: string) => {
    els.status.hidden = false;
    els.status.textContent = text;
  };

  async function stillThisPage(action: "opened" | "chosen" | "removed"): Promise<boolean> {
    if (!liveURL) return !stale();
    let now: { url?: string; tabId?: number };
    try { now = asLive(await liveURL()); } catch { now = {}; }
    if (stale()) return false;
    if (now.url === undefined) {
      setStatus(`Could not check which page is open, so the ${cfg.noun} was not ${action}.`);
      return false;
    }
    if (now.tabId !== undefined) boundTab = now.tabId;
    if (resumeKey(now.url) !== resumeKey(pageURL)) {
      pageURL = now.url;
      if (resumeKey(now.url)) await show();
      else {
        els.name.textContent = "this page is not a job page";
        hide();
      }
      if (stale()) return false;
      setStatus(`This page changed, so that ${cfg.noun} was not ${action}.`);
      return false;
    }
    return true;
  }

  async function show(): Promise<void> {
    let raw: unknown;
    try {
      raw = await send<unknown>(
        boundTab === undefined ? { type: cfg.infoType, url: pageURL } : { type: cfg.infoType, url: pageURL, tabId: boundTab },
      );
    } catch (e) { raw = { error: String(e) }; }
    if (stale()) return;
    els.view.disabled = false;
    hide();
    els.status.hidden = true;
    els.status.textContent = "";
    shownKey = resumeKey(pageURL);
    const parsed = cfg.renderInfo(raw, els);
    if (parsed && "error" in parsed) {
      els.name.textContent = /reachable/.test(parsed.error)
        ? `needs the Vani Apply Mac app, which keeps the ${cfg.noun}`
        : `could not be read: ${parsed.error}`;
    } else if (parsed && "several" in parsed) {
      els.name.textContent = `More than one ${cfg.noun} is saved on this page.`;
    } else if (!parsed) {
      els.name.textContent = cfg.emptyText;
    } else {
      shownKey = parsed.key ?? shownKey;
      els.remove.hidden = !parsed.showActions;
      els.view.hidden = !parsed.showView;
      if (els.meta) els.meta.hidden = !parsed.showActions;
    }
  }

  els.view.onclick = async () => {
    if (stale()) return;
    els.view.disabled = true;
    els.status.hidden = false;
    try {
      if (!await stillThisPage("opened")) return;
      els.status.textContent = "Opening in Preview\u2026";
      const key = shownKey ?? resumeKey(pageURL);
      const r = parseResumeOpen(await send<unknown>({
        type: cfg.openType,
        ...(key ? { key } : {}),
        ...(boundTab !== undefined ? { tabId: boundTab } : {}),
      }));
      if (stale()) return;
      if ("ok" in r) els.status.textContent = `Opened ${r.name} in Preview`;
      else if ("found" in r && r.changed) {
        if (liveURL) {
          try {
            const again = asLive(await liveURL());
            if (stale()) return;
            if (again.tabId !== undefined) boundTab = again.tabId;
            if (again.url && resumeKey(again.url) && resumeKey(again.url) !== resumeKey(pageURL)) {
              pageURL = again.url;
              await show();
            }
          } catch { /* the sentence below still says we did not open */ }
        }
        if (stale()) return;
        setStatus(`This page changed, so that ${cfg.noun} was not opened.`);
      } else if ("found" in r && r.several) {
        hide();
        els.name.textContent = `More than one ${cfg.noun} is saved on this page.`;
        els.status.textContent = `More than one ${cfg.noun} is saved on this page, so none was opened.`;
      } else if ("found" in r) {
        els.name.textContent = cfg.emptyText;
        els.status.textContent = `No ${cfg.noun} is saved for this page`;
        hide();
      } else els.status.textContent = `Could not open it: ${r.error}`;
    } catch (e) {
      if (!stale()) els.status.textContent = `Could not open it: ${errMsg(e)}`;
    } finally {
      if (!stale()) els.view.disabled = false;
    }
  };

  els.remove.onclick = async () => {
    if (stale()) return;
    if (!await stillThisPage("removed")) return;
    try {
      const r = await send<{ ok?: boolean; error?: string }>({ type: cfg.deleteType, url: shownKey ?? pageURL });
      if (stale()) return;
      if (r?.error) { els.name.textContent = `not removed: ${r.error}`; return; }
    } catch (e) {
      if (!stale()) els.name.textContent = `not removed: ${errMsg(e)}`;
      return;
    }
    await show();
  };

  opts?.onBound?.({
    stillThisPage,
    getTarget: () => (boundTab === undefined ? { url: shownKey ?? pageURL } : { url: shownKey ?? pageURL, tabId: boundTab }),
  });

  await show();
}

export async function resumeRow(
  tabUrl: string | undefined,
  els: ResumeRowEls,
  send: Send,
  /** The tab at the moment View is clicked. A string is its URL. The row was drawn for `tabUrl`. */
  liveURL?: LiveTab,
  /** The tab the row was drawn for. The background re-reads this tab; the message never carries its URL as the page to open. */
  tabId?: number,
  opts?: ResumeRowOptions,
): Promise<void> {
  const stale = (): boolean => (opts?.isCurrent ? !opts.isCurrent() : false);
  await jobDocRow(tabUrl, els, send, {
    noun: "resume",
    emptyText: "none chosen; Fill leaves the resume box empty",
    infoType: "resumeInfo",
    openType: "resumePreview",
    deleteType: "resumeDelete",
    renderInfo(raw, e) {
      const info = parseResumeInfo(raw);
      if ("error" in info) return { error: info.error };
      if (!info.found) return info.several ? { several: true } : null;
      e.name.textContent = `${info.name} (${kb(info.bytes)}${chosenDate(info.pickedAt)})`;
      return { key: info.key, showActions: true, showView: true };
    },
  }, liveURL, tabId, {
    isCurrent: opts?.isCurrent,
    onBound({ stillThisPage, getTarget }) {
      els.pick.onclick = async () => {
        if (stale()) return;
        if (!await stillThisPage("chosen")) return;
        const target = getTarget();
        if (!resumeKey(target.url)) {
          els.status.hidden = false;
          els.status.textContent = "This page is not a job posting, so no resume picker was opened.";
          return;
        }
        try {
          if (opts?.openPicker) await opts.openPicker(target);
          else await chrome.tabs.create({ url: chrome.runtime.getURL(buildPickerPath({ mode: "resume", ...target })) });
        } catch (e) {
          if (!stale()) {
            els.status.hidden = false;
            els.status.textContent = `Could not open resume picker: ${errMsg(e)}`;
          }
        }
      };
    },
  });
}
