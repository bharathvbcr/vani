// Content-script side of frames.ts (per-realm fill lock + runtime.onMessage listener),
// kept separate from popup/background fan-out so content-core.js does not bundle tab/frame probing.
import type { CaptureReply, FillReply, ScanReply } from "./messages";
import { checkToContent } from "./replyguards";
import { checkResumeFile, checkResumeName } from "./resume";

/** Reply when a fill is already writing. Not an empty outcome list: that would look like a successful fill of nothing. */
export const FILL_BUSY = "a fill is already running";

let fillClaimed = false;
let fillRecording = false;

export function tryClaimFill(): boolean {
  if (fillClaimed) return false;
  fillClaimed = true;
  return true;
}

export function releaseFillClaim(): void {
  fillClaimed = false;
  fillRecording = false;
}

export function fillAlreadyRecording(): boolean {
  return fillClaimed && fillRecording;
}

export function noteFillRecording(): void {
  if (fillClaimed) fillRecording = true;
}

export function fillClaimHeld(): boolean {
  return fillClaimed;
}

let fillCaller = false;

export function fillInvokedByHolder(): boolean {
  return fillCaller;
}

function callHeldFill<T>(fn: () => T): T {
  fillCaller = true;
  try {
    return fn();
  } finally {
    fillCaller = false;
  }
}

export interface ContentHandlers {
  scan(): Promise<ScanReply>;
  fill(overwrite?: boolean, typeahead?: boolean, reopen?: boolean): Promise<FillReply>;
  noFields?(): void;
  submitPage?(): Promise<unknown> | unknown;
  capture(): Promise<CaptureReply>;
  clearMarks?(): void | Promise<void>;
  appliedShow: (() => Promise<void>) | null;
  scrapeJobs?(): Promise<unknown> | unknown;
  crawlToVani?(saveSearch: boolean, mode: "page" | "all" | "stop" | "status", urls?: string[]): Promise<unknown> | unknown;
  getRelevance?(): Promise<unknown> | unknown;
  jumpToMissed?(index: number): void | Promise<void>;
  insertTailored?(label: string, text: string, ordinal?: number, overwrite?: boolean): { ok: boolean; error?: string; reason?: string } | Promise<{ ok: boolean; error?: string; reason?: string }>;
  draftField?(label: string, ordinal?: number): { ok: boolean; error?: string } | Promise<{ ok: boolean; error?: string }>;
  attachResume?(name: string, pdf: string, pickedAt: string): Promise<unknown> | unknown;
  resumeNoted?(name: string): void;
  fillSettled?(): void;
  fillBusy?(): void;
  stillFilling?(): boolean;
}

type Listener = (msg: unknown, sender: chrome.runtime.MessageSender, sendResponse: (response?: unknown) => void) => boolean;

export function contentListener(h: ContentHandlers): Listener {
  return (raw, _sender, sendResponse) => {
    const c = checkToContent(raw);
    if ("error" in c) {
      sendResponse({ error: c.error });
      return false;
    }
    const msg = c.msg;
    if (msg.type === "appliedShow") {
      const show = h.appliedShow;
      if (!show) { sendResponse({ shown: false }); return false; }
      void Promise.resolve().then(show).then(() => sendResponse({ shown: true }), () => sendResponse({ shown: false }));
      return true;
    }
    if (msg.type === "noFields") {
      let shown = false;
      try { if (h.noFields) { h.noFields(); shown = true; } } catch { /* a notice is never worth an error reply */ }
      sendResponse({ shown });
      return false;
    }
    if (msg.type === "stillFilling") {
      let shown = false;
      try { shown = h.stillFilling?.() === true; } catch { /* a notice is never worth an error reply */ }
      sendResponse({ shown });
      return false;
    }
    if (msg.type === "clearMarks") {
      const clear = h.clearMarks;
      void Promise.resolve().then(() => clear?.()).then(() => sendResponse({ ok: true }), (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "scrapeJobs") {
      void Promise.resolve().then(() => h.scrapeJobs?.()).then(sendResponse, (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "crawlToVani") {
      void Promise.resolve()
        .then(() => h.crawlToVani ? h.crawlToVani(msg.saveSearch, msg.mode, msg.urls) : { ok: false, error: "This frame cannot crawl." })
        .then(sendResponse, (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "getRelevance") {
      void Promise.resolve().then(() => h.getRelevance?.()).then(sendResponse, (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "jumpToMissed") {
      void Promise.resolve().then(() => h.jumpToMissed?.(msg.index)).then(() => sendResponse({ ok: true }), (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "insertTailored") {
      void Promise.resolve()
        .then(() => h.insertTailored ? h.insertTailored(msg.label, msg.text, msg.ordinal, msg.overwrite) : { ok: false, error: "This frame cannot insert." })
        .then(result => sendResponse(result && typeof result === "object" ? result : { ok: false, error: "This frame cannot insert." }),
          (e: unknown) => sendResponse({ ok: false, error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "draftField") {
      void Promise.resolve()
        .then(() => h.draftField ? h.draftField(msg.label, msg.ordinal) : { ok: false, error: "This frame cannot draft." })
        .then(sendResponse, (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "attachResume") {
      const file = checkResumeFile(msg.name, msg.pdf);
      if ("error" in file) { sendResponse({ error: file.error }); return false; }
      void Promise.resolve().then(() => h.attachResume?.(msg.name, msg.pdf, msg.pickedAt)).then(sendResponse, (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
      return true;
    }
    if (msg.type === "resumeNoted") {
      const name = checkResumeName(msg.name);
      if (!name || !h.resumeNoted) { sendResponse({ shown: false }); return false; }
      h.resumeNoted(name);
      sendResponse({ shown: true });
      return false;
    }
    if (msg.type === "submitPage") {
      void Promise.resolve().then(() => h.submitPage?.() ?? { error: "This frame cannot submit.", code: "off" })
        .then(sendResponse, (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e), code: "off" }));
      return true;
    }
    if (msg.type === "fill") {
      if (!tryClaimFill()) {
        try { h.fillBusy?.(); } catch { /* the refusal is still delivered */ }
        sendResponse({ error: FILL_BUSY });
        return false;
      }
      const finish = (send: () => void): void => {
        releaseFillClaim();
        try { h.fillSettled?.(); } catch { /* the fill result is still delivered */ }
        send();
      };
      void Promise.resolve()
        .then(() => callHeldFill(() => h.fill(msg.overwrite, msg.typeahead, msg.reopen)))
        .then(
          res => finish(() => sendResponse(res)),
          (e: unknown) => finish(() => sendResponse({ error: e instanceof Error ? e.message : String(e) })),
        );
      return true;
    }
    const run = (): Promise<unknown> => msg.type === "scan" ? h.scan() : h.capture();
    void Promise.resolve().then(run).then(sendResponse, (e: unknown) => sendResponse({ error: e instanceof Error ? e.message : String(e) }));
    return true;
  };
}
