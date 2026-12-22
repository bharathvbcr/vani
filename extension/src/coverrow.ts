// The popup's "Cover letter" row: shows which cover letter is bound in Vani Apply
// for the active tab's job page and opens its PDF in Preview (View) when available.
// Raw PDF bytes and body text stay in the Mac app; View asks the app to open a
// temporary preview copy, matching resumerow.ts.
import { postingKey } from "./applied";
import { isRecord } from "./guards";
import type { ExtensionToBackground } from "./messages";
import { checkResumeName, MAX_RESUME_BYTES, parseResumeOpen } from "./resume";
import { announce } from "./announce";

export type CoverInfo =
  | { found: false }
  | { found: true; name: string; bytes: number; textBytes: number; pickedAt: string; hasPDF: boolean }
  | { error: string };

export type CoverOpenResult =
  | { ok: true; name: string; bytes: number }
  | { found: false }
  | { error: string };

const clip = (s: string) => (s.length > 200 ? `${s.slice(0, 199)}...` : s);

/** The Mac app's coverInfo reply, for the popup. Never includes PDF bytes or letter body. */
export function parseCoverInfo(r: unknown): CoverInfo {
  if (!isRecord(r)) return { error: "the Vani Apply Mac app sent no reply" };
  if (typeof r.error === "string") {
    return { error: clip(r.code === "unreachable" ? "the Vani Apply Mac app isn't reachable" : r.error) };
  }
  if (r.found === false) return { found: false };
  if (
    r.found === true &&
    typeof r.bytes === "number" && Number.isSafeInteger(r.bytes) && r.bytes >= 0 && r.bytes <= MAX_RESUME_BYTES &&
    typeof r.textBytes === "number" && Number.isSafeInteger(r.textBytes) && r.textBytes >= 0
  ) {
    return {
      found: true,
      name: checkResumeName(r.name) ?? "Cover_Letter.pdf",
      bytes: r.bytes,
      textBytes: r.textBytes,
      pickedAt: typeof r.pickedAt === "string" ? r.pickedAt.slice(0, 40) : "",
      hasPDF: r.bytes > 0,
    };
  }
  return { error: "the Vani Apply Mac app's reply was not understood" };
}

/** The Mac app's coverOpen reply. The PDF itself is never in this reply. */
export function parseCoverOpen(r: unknown): CoverOpenResult {
  const parsed = parseResumeOpen(r);
  if ("found" in parsed) return { found: false };
  return parsed;
}

export interface CoverRowEls {
  row: HTMLElement;
  name: HTMLElement;
  status: HTMLElement;
  view: HTMLButtonElement;
}

export interface CoverRowOptions {
  /** Returns false once a newer rescan started or the popup closed; stale async replies are dropped. */
  isCurrent?: () => boolean;
  /** Announces polite status updates through the shared live region. Defaults to announce(). */
  announce?: (msg: string) => void;
}

type Send = <T>(msg: ExtensionToBackground) => Promise<T>;

const kb = (n: number) => `${Math.max(1, Math.round(n / 1024))} KB`;

function asLive(v: string | { url?: string; tabId?: number } | undefined): { url?: string; tabId?: number } {
  if (typeof v === "string") return { url: v };
  return v ?? {};
}

export async function coverRow(
  tabUrl: string | undefined,
  els: CoverRowEls,
  send: Send,
  /** The tab at the moment View is clicked. A string is its URL. The row was drawn for `tabUrl`. */
  liveURL?: () => Promise<string | { url?: string; tabId?: number } | undefined>,
  opts?: CoverRowOptions,
): Promise<void> {
  const stale = (): boolean => (opts?.isCurrent ? !opts.isCurrent() : false);
  if (stale()) return;
  if (!tabUrl || !postingKey(tabUrl)) {
    els.row.hidden = true;
    return;
  }
  els.row.hidden = false;
  let pageURL = tabUrl;
  const announceMsg = opts?.announce ?? ((s: string) => announce(s));
  const note = (s: string): void => { els.status.hidden = false; els.status.textContent = s; announceMsg(s); };

  /** The live tab must still be the posting this row was drawn for. A navigation or failed read does not open Preview. */
  async function stillThisPage(): Promise<boolean> {
    if (!liveURL) return !stale();
    let now: { url?: string; tabId?: number };
    try { now = asLive(await liveURL()); } catch { now = {}; }
    if (stale()) return false;
    if (now.url === undefined) {
      note("Could not check which page is open, so the cover letter was not opened.");
      return false;
    }
    if (postingKey(now.url) !== postingKey(pageURL)) {
      pageURL = now.url;
      if (postingKey(now.url)) await show();
      else {
        els.name.textContent = "this page is not a job page";
        els.view.hidden = true;
      }
      if (stale()) return false;
      note("This page changed, so that cover letter was not opened.");
      return false;
    }
    return true;
  }

  async function show(): Promise<void> {
    let info;
    try {
      info = parseCoverInfo(await send<unknown>({ type: "coverInfo", url: pageURL }));
    } catch (e) {
      info = { error: String(e) };
    }
    if (stale()) return;
    els.view.disabled = false;
    els.view.hidden = true;
    els.status.hidden = true;
    els.status.textContent = "";
    if ("error" in info) {
      els.name.textContent = /reachable/.test(info.error)
        ? "needs the Vani Apply Mac app, which keeps the cover letter"
        : `could not be read: ${info.error}`;
    } else if (!info.found) {
      els.name.textContent = "none chosen; Fill leaves cover letter fields empty";
    } else {
      const when = info.pickedAt ? `, chosen ${info.pickedAt.slice(0, 10)}` : "";
      if (info.hasPDF) {
        els.name.textContent = `${info.name} (PDF ${kb(info.bytes)} + text${when})`;
        els.view.hidden = false;
      } else {
        els.name.textContent = `Text only (${kb(info.textBytes)}${when})`;
        els.view.hidden = true;
      }
    }
  }

  els.view.onclick = async () => {
    if (stale()) return;
    els.view.disabled = true;
    try {
      if (!await stillThisPage()) return;
      note("Opening in Preview...");
      const r = parseCoverOpen(await send<unknown>({ type: "coverOpen", url: pageURL }));
      if (stale()) return;
      if ("ok" in r) {
        note(`Opened ${r.name} in Preview`);
      } else if ("found" in r) {
        els.name.textContent = "none chosen; Fill leaves cover letter fields empty";
        note("No cover letter is saved for this page");
        els.view.hidden = true;
      } else {
        note(`Could not open it: ${r.error}`);
      }
    } catch (e) {
      if (!stale()) note(`Could not open it: ${e instanceof Error ? e.message : String(e)}`);
    } finally {
      if (!stale()) els.view.disabled = false;
    }
  };

  await show();
}
