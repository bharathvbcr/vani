// The popup's "Resume for this job" row: shows which PDF is bound to the active
// tab's job page, opens the dedicated picker tab to bind one (Attach PDF), opens it in
// Preview (View) and unbinds it (Remove). The bytes stay in the Mac app. View asks the
// app to open Preview; the popup never receives the file.
import type { ExtensionToBackground } from "./messages";
import { buildPickerPath } from "./picker";
import { parseResumeInfo, parseResumeOpen, resumeKey } from "./resume";
import { announce } from "./announce";

export interface ResumeRowEls {
  row: HTMLElement;
  name: HTMLElement;
  status: HTMLElement;
  pick: HTMLButtonElement;
  view: HTMLButtonElement;
  remove: HTMLButtonElement;
  useLegacy?: HTMLButtonElement;
}

export interface ResumeRowOptions {
  /** Returns false once a newer rescan started or the popup closed; stale async replies are dropped. */
  isCurrent?: () => boolean;
  /** Opens the dedicated picker extension tab for this job posting. Defaults to chrome.tabs.create. */
  openPicker?: (target: { url: string; tabId?: number }) => Promise<void> | void;
  /** Announces polite status updates through the shared live region. Defaults to announce(). */
  announce?: (msg: string) => void;
}

type Send = <T>(msg: ExtensionToBackground) => Promise<T>;

const kb = (n: number) => `${Math.max(1, Math.round(n / 1024))} KB`;

function asLive(v: string | { url?: string; tabId?: number } | undefined): { url?: string; tabId?: number } {
  if (typeof v === "string") return { url: v };
  return v ?? {};
}

export async function resumeRow(
  tabUrl: string | undefined,
  els: ResumeRowEls,
  send: Send,
  /** The tab at the moment View is clicked. A string is its URL. The row was drawn for `tabUrl`. */
  liveURL?: () => Promise<string | { url?: string; tabId?: number } | undefined>,
  /** The tab the row was drawn for. The background re-reads this tab; the message never carries its URL as the page to open. */
  tabId?: number,
  opts?: ResumeRowOptions,
): Promise<void> {
  const stale = (): boolean => opts?.isCurrent ? !opts.isCurrent() : false;
  if (stale()) return;
  if (!tabUrl || !resumeKey(tabUrl)) { els.row.hidden = true; return; }
  els.row.hidden = false;
  let pageURL = tabUrl;
  let boundTab = tabId;
  /** The posting key the row is showing. View, Choose and Remove send this, and only while the tab is still this page. */
  let shownKey: string | null = resumeKey(tabUrl);
  /** The row's latest read: Choose waits for it, or it would open the picker with the key from before the read answered. */
  let showPromise: Promise<void> = Promise.resolve();

  const announceMsg = opts?.announce ?? ((s: string) => announce(s));
  const note = (s: string): void => { els.status.hidden = false; els.status.textContent = s; announceMsg(s); };
  const leg = els.useLegacy;

  /** The live tab must still be the posting this row was drawn for. A move or a failed read does not open, choose, or remove. */
  async function stillThisPage(action: "opened" | "chosen" | "removed"): Promise<boolean> {
    if (!liveURL) return !stale();
    let now: { url?: string; tabId?: number };
    try { now = asLive(await liveURL()); } catch { now = {}; }
    if (stale()) return false;
    if (now.url === undefined) {
      note(`Could not check which page is open, so the resume was not ${action}.`);
      return false;
    }
    if (now.tabId !== undefined) boundTab = now.tabId;
    if (resumeKey(now.url) !== resumeKey(pageURL)) {
      pageURL = now.url;
      if (resumeKey(now.url)) await show();
      else {
        els.name.textContent = "this page is not a job page";
        els.view.hidden = true;
        els.remove.hidden = true;
        if (leg) leg.hidden = true;
      }
      if (stale()) return false;
      note(`This page changed, so that resume was not ${action}.`);
      return false;
    }
    return true;
  }

  async function show(): Promise<void> {
    let info;
    try {
      info = parseResumeInfo(await send<unknown>(
        boundTab === undefined ? { type: "resumeInfo", url: pageURL } : { type: "resumeInfo", url: pageURL, tabId: boundTab },
      ));
    } catch (e) { info = { error: String(e) }; }
    if (stale()) return;
    // This row owns the buttons now: a View an older row left pending must not keep them disabled.
    els.view.disabled = false;
    els.remove.hidden = true;
    els.view.hidden = true;
    if (leg) { leg.hidden = true; leg.disabled = false; }
    els.status.hidden = true;
    els.status.textContent = "";
    shownKey = resumeKey(pageURL);
    if ("error" in info) {
      els.name.textContent = /reachable/.test(info.error)
        ? "needs the Vani Apply Mac app, which keeps the resume"
        : `could not be read: ${info.error}`;
    } else if (!info.found) {
      els.name.textContent = info.several
        ? "More than one resume is saved on this page."
        : "none chosen; Fill leaves the resume box empty";
      if (!info.several && leg) {
        try {
          const legacy = parseResumeInfo(await send<unknown>({ type: "resumeLegacyInfo", url: pageURL }));
          if (stale()) return;
          if ("error" in legacy) note(`Could not check for an earlier shared Workday resume: ${legacy.error}`);
          else if (legacy.found) {
            note(`Legacy Workday resume: ${legacy.name} (${kb(legacy.bytes)}). Not attached automatically.`);
            leg.hidden = false;
          }
        } catch (e) {
          if (!stale()) note(`Could not check for an earlier shared Workday resume: ${e instanceof Error ? e.message : String(e)}`);
        }
      }
    } else {
      shownKey = info.key ?? shownKey;
      els.name.textContent = `${info.name} (${kb(info.bytes)}${info.pickedAt ? `, chosen ${info.pickedAt.slice(0, 10)}` : ""})`;
      els.remove.hidden = false;
      els.view.hidden = false;
    }
  }

  els.view.onclick = async () => {
    if (stale()) return;
    els.view.disabled = true;
    try {
      // View opens the posting this row is showing. A job board can change the posting
      // while the popup stays open; do not open, choose, or remove that other file.
      if (!await stillThisPage("opened")) return;
      note("Opening in Preview…");
      const key = shownKey ?? resumeKey(pageURL);
      const r = parseResumeOpen(await send<unknown>({
        type: "resumePreview",
        ...(key ? { key } : {}),
        ...(boundTab !== undefined ? { tabId: boundTab } : {}),
      }));
      if (stale()) return;
      if ("ok" in r) note(`Opened ${r.name} in Preview`);
      else if ("found" in r && r.changed) {
        // The background read the tab after we did. If that page is already a different posting, show it.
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
        note("This page changed, so that resume was not opened.");
      } else if ("found" in r && r.several) {
        els.view.hidden = true;
        els.remove.hidden = true;
        els.name.textContent = "More than one resume is saved on this page.";
        note("More than one resume is saved on this page, so none was opened.");
      } else if ("found" in r) {
        els.name.textContent = "none chosen; Fill leaves the resume box empty";
        note("No resume is saved for this page");
        els.view.hidden = true;
        els.remove.hidden = true;
      } else note(`Could not open it: ${r.error}`);
    } catch (e) {
      if (!stale()) note(`Could not open it: ${e instanceof Error ? e.message : String(e)}`);
    } finally {
      if (!stale()) els.view.disabled = false;
    }
  };

  els.pick.onclick = async () => {
    await showPromise;
    if (stale()) return;
    if (!await stillThisPage("chosen")) return;
    const targetUrl = shownKey ?? pageURL;
    if (!resumeKey(targetUrl)) {
      note("This page is not a job posting, so no resume picker was opened.");
      return;
    }
    const target = boundTab === undefined ? { url: targetUrl } : { url: targetUrl, tabId: boundTab };
    try {
      if (opts?.openPicker) {
        await opts.openPicker(target);
      } else {
        const pickerUrl = chrome.runtime.getURL(buildPickerPath({ mode: "resume", ...target }));
        await chrome.tabs.create({ url: pickerUrl });
      }
    } catch (e) {
      if (!stale()) note(`Could not open resume picker: ${e instanceof Error ? e.message : String(e)}`);
    }
  };

  if (leg) leg.onclick = async () => {
    if (stale()) return;
    leg.disabled = true;
    try {
      if (!await stillThisPage("chosen")) return;
      const r = await send<{ found?: boolean; error?: string }>({ type: "resumeUseLegacy", url: pageURL });
      if (stale()) return;
      if (r?.error || r?.found === false) {
        note(r?.error ? `Could not reuse: ${r.error}` : "That legacy resume is no longer saved.");
        if (r?.found === false) leg.hidden = true;
        return;
      }
    } catch (e) {
      if (!stale()) note(`Could not reuse: ${e instanceof Error ? e.message : String(e)}`);
      return;
    } finally {
      if (!stale()) leg.disabled = false;
    }
    await show();
  };

  els.remove.onclick = async () => {
    if (stale()) return;
    if (!await stillThisPage("removed")) return;
    try {
      const r = await send<{ ok?: boolean; error?: string }>({ type: "resumeDelete", url: shownKey ?? pageURL });
      if (stale()) return;
      if (r?.error) { els.name.textContent = `not removed: ${r.error}`; return; }
    } catch (e) {
      if (!stale()) els.name.textContent = `not removed: ${e instanceof Error ? e.message : String(e)}`;
      return;
    }
    showPromise = show();
    await showPromise;
  };

  showPromise = show();
  await showPromise;
}
