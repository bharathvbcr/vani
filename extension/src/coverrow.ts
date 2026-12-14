// The popup's "Job cover letter" card: shows which cover letter is bound to the active
// tab's job page, opens its PDF in Preview (View letter), and unbinds it (Remove).
// Cover letters are authored and approved in the Mac app; PDF bytes and body text never
// enter the popup process.
import type { ExtensionToBackground } from "./messages";
import { type CoverInfo, parseCoverInfo } from "./resume";
import { type DocRowEls, type LiveTab, chosenDate, jobDocRow, kb } from "./resumerow";

export type { CoverInfo };
export { parseCoverInfo };
export type CoverRowEls = DocRowEls;
export interface CoverRowOptions {
  /** Returns false once a newer rescan started or the popup closed; stale async replies are dropped. */
  isCurrent?: () => boolean;
}

type Send = <T>(msg: ExtensionToBackground) => Promise<T>;

export async function coverRow(
  tabUrl: string | undefined,
  els: CoverRowEls,
  send: Send,
  liveURL?: LiveTab,
  tabId?: number,
  opts?: CoverRowOptions,
): Promise<void> {
  await jobDocRow(tabUrl, els, send, {
    noun: "cover letter",
    emptyText: "none chosen; choose one in the Vani Apply Mac app",
    infoType: "coverInfo",
    openType: "coverOpen",
    deleteType: "coverDelete",
    renderInfo(raw, e) {
      const info = parseCoverInfo(raw);
      if ("error" in info) return { error: info.error };
      if (!info.found) return info.several ? { several: true } : null;
      const date = chosenDate(info.pickedAt);
      if (info.hasPDF) {
        e.name.textContent = `${info.name} (${kb(info.bytes)}, ${info.textBytes > 0 ? "PDF and text" : "PDF"}${date})`;
      } else {
        e.name.textContent = `Text only (${kb(info.textBytes)}${date})`;
      }
      return { key: info.key, showActions: true, showView: info.hasPDF };
    },
  }, liveURL, tabId, opts);
}
