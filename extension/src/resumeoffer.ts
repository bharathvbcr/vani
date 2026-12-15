// The offer Fill makes on a form whose resume box it left empty because no resume is
// chosen for this job: build one with rkb in the owner's template and attach it, or choose a PDF. Nothing
// happens without a click. Either way the PDF is then bound to the job (resumePut), so
// the next Fill on this job attaches it without asking, and it is attached now, outlined
// yellow. A build asks Vani first whether it tracks this posting: a tracked one is built as the next
// saved version of that job's resume (job kind "resumeJob", by key), any other page is built
// statelessly from the page's text (job kind "resume") and the bar says nothing was saved as a version.
// No DOM and no chrome.* here: content.ts draws the bar and supplies the pieces.
import type { JobInfo } from "./draft";
import type { FillOutcome } from "./fill";
import type { AttachResumeReply } from "./messages";
import { MAX_RESUME_BYTES, type RecentResume, type ResumeFetch, buildResumeJobRequest, buildResumeRequest, checkResumeName, isPdf, parseBuiltResume, resumeKey, toBase64 } from "./resume";

export type OfferAction = "legacy" | "recent" | "build" | "choose" | "retry" | "view" | "dismiss";
export type AttachResult = FillOutcome[] | AttachResumeReply;

/** A picked file: bytes is null when it was over the cap and so never read. */
export interface PickedFile { name: string; size: number; bytes: Uint8Array | null }

export interface OfferUi {
  /** Show the question (or a failure, with the same choices to try again). `recentLabel` is the label of the "recent" or "legacy" action when it is among them. */
  ask(text: string, actions: OfferAction[], recentLabel?: string): void;
  /** Working: the buttons are disabled and the text says what is happening. */
  busy(text: string): void;
  /** The outcome; the bar goes away by itself. A built resume does not use this: View has to stay. */
  done(text: string): void;
  hide(): void;
}

/** An agent job to run: the stateless build of a page, or the keyed build of a tracked posting. */
export interface BuildJob { kind: "resume" | "resumeJob"; request: object }

/** Which tracked posting this page is: its key, none (`key: null`, `ambiguous` when two postings claim it), or why Vani could not say. */
export type TrackedJob = { key: string | null; ambiguous?: boolean } | { error: string };

export interface OfferDeps {
  ui: OfferUi;
  /** The current page URL when an action starts or finishes. */
  currentUrl(): string;
  job(): JobInfo;
  /** Ask Vani which tracked posting this page is. Never throws. */
  find(url: string): Promise<TrackedJob>;
  /** Run the agent job; resolves with vani's reply or a failure object. Never throws. */
  build(job: BuildJob, onTick: (elapsedMs: number) => void): Promise<unknown>;
  /** Let the owner pick a PDF (a file input clicked from the button press); null on Cancel. */
  pick(): Promise<PickedFile | null>;
  /** Bind the PDF to this job page in the Mac app. */
  save(url: string, name: string, pdf: string): Promise<{ error?: string }>;
  /** The resume the Mac app bound most recently, for any job: name and date only. Null when there is none or it could not be asked. Never throws. */
  recent(): Promise<RecentResume | null>;
  /** Bind that resume to this job in the Mac app and fetch it (the same reply as this job's own resume); a reason when it could not. */
  useRecent(url: string): Promise<ResumeFetch>;
  /** An ambiguous pre-#366 Workday legacy resume matching this URL's shared legacy key: name and date only; null when none; rejects when the lookup could not run. Optional. */
  legacy?(url: string): Promise<RecentResume | null>;
  /** Copy that legacy resume onto this job's current posting key (leaving the legacy key untouched) and fetch it. Optional. */
  useLegacy?(url: string): Promise<ResumeFetch>;
  /** Attach it to the page's resume box now. */
  attach(r: Extract<ResumeFetch, { ok: true }>): Promise<AttachResult>;
  /**
   * Open this PDF in Preview. The bytes are the ones just built or chosen, so this works
   * even when saving them for the job failed. `error` means Preview did not open and the
   * page is showing the PDF itself.
   */
  open(r: Extract<ResumeFetch, { ok: true }>): Promise<{ error?: string }>;
}

export const OFFER_TEXT =
  "No resume is chosen for this job, so the resume box is empty. Build one now from your knowledge base " +
  "tailored to this posting in your own resume template (check it before you submit), or choose a PDF?";

const pickDay = (r: RecentResume): string | undefined => /^\d{4}-\d{2}-\d{2}/.exec(r.pickedAt)?.[0];

/** The recent resume's button: its name, and when it was chosen (a date, or "earlier" when the Mac app gave none). */
export function recentLabel(r: RecentResume): string {
  return `Attach ${r.name} (chosen ${pickDay(r) ?? "earlier"})`;
}

/** The offer's text when a recent resume exists: it says the file was made for another job. */
export function offerTextWithRecent(r: RecentResume): string {
  return `${OFFER_TEXT} Or attach ${r.name}, the resume you chose for another job; it was not made for this posting.`;
}

/** The legacy resume's button: names the file saved under an older shared Workday key. */
export function legacyLabel(r: RecentResume): string {
  const day = pickDay(r);
  return `Reuse ${r.name} (legacy${day ? `, ${day}` : ""})`;
}

/** The offer's text when an ambiguous legacy Workday resume exists: explains why it was not auto-attached. */
export function offerTextWithLegacy(r: RecentResume): string {
  return `${OFFER_TEXT} Or reuse ${r.name} from a shared Workday key (not attached automatically).`;
}

/** The legacy lookup rejected (the Mac app did not answer): shown, never read as "no legacy resume". */
const LEGACY_UNCHECKED = "unchecked" as const;
export const LEGACY_UNCHECKED_TEXT = "Could not check whether an earlier shared Workday resume is saved for this job.";

export function createResumeOffer(d: OfferDeps) {
  let dismissed = false;
  let working = false;
  let ready: Extract<ResumeFetch, { ok: true }> | null = null;
  let pendingRetry: { r: Extract<ResumeFetch, { ok: true }>; startKey: string | null; kept: string; saved: string } | null = null;
  /** Counts what the bar has been told, so a late lookup never replaces a bar that has moved on. */
  let shown = 0;
  const ask = (text: string, actions: OfferAction[], label?: string): void => { shown++; d.ui.ask(text, actions, label); };

  type AttachFailureKind = "none" | "transport" | "timeout" | "busy" | "reply";

  function normalizeAttach(res: AttachResult): { outcomes: FillOutcome[]; failureKind: AttachFailureKind } {
    if (Array.isArray(res)) return { outcomes: res, failureKind: "none" };
    const outcomes = Array.isArray(res.outcomes) ? res.outcomes : [];
    const hasTransport = Array.isArray(res.transportFailed) && res.transportFailed.length > 0;
    const hasTimedOut = Array.isArray(res.timedOut) && res.timedOut.length > 0;
    const hasBusy = Array.isArray(res.busy) && res.busy.length > 0;
    const hasReplyFailed = Array.isArray(res.replyFailed) && res.replyFailed.length > 0;
    const hasFailed = Array.isArray(res.failed) && res.failed.length > 0;
    const hasError = Boolean(res.error);
    let failureKind: AttachFailureKind = "none";
    if (hasTransport) failureKind = "transport";
    else if (hasTimedOut) failureKind = "timeout";
    else if (hasBusy) failureKind = "busy";
    else if (hasReplyFailed || hasFailed || hasError) failureKind = "reply";
    return { outcomes, failureKind };
  }

  async function runAttach(
    r: Extract<ResumeFetch, { ok: true }>,
    startKey: string | null,
    kept: string,
    saved: string,
  ): Promise<void> {
    if (resumeKey(d.currentUrl()) !== startKey) {
      pendingRetry = null;
      ready = r;
      if (saved) {
        ask(`${r.name} was not attached because this page changed to a different job.${kept}${saved}`, ["view", "dismiss"]);
      } else {
        ask(`Saved ${r.name} for the previous job without touching this page.${kept}`, ["view", "dismiss"]);
      }
      return;
    }
    let raw: AttachResult;
    try {
      raw = await d.attach(r);
    } catch {
      raw = { outcomes: [], transportFailed: [-1] };
    }
    ready = r;
    const { outcomes: out, failureKind } = normalizeAttach(raw);
    const filled = out.find(o => o.filled);
    if (filled) {
      pendingRetry = null;
      ask(`Attached ${r.name} (yellow).${kept} Open it and check it before you submit.${saved}`, ["view", "dismiss"]);
      return;
    }
    if (failureKind !== "none") {
      pendingRetry = { r, startKey, kept, saved };
      const reason = failureKind === "timeout"
        ? "the form frame timed out"
        : failureKind === "busy"
          ? "the form frame is busy with another fill"
          : "the form frame did not respond";
      ask(`${r.name} was not attached: ${reason}.${kept}${saved}`, ["retry", "view", "choose", "dismiss"]);
      return;
    }
    pendingRetry = null;
    const miss = out.find(o => !o.filled);
    const why = miss?.detail ?? (miss?.reason === "has_value" ? "the resume box already holds a file"
      : miss?.reason === "detached" || !miss ? "the resume box is gone from the page" : `the resume box was left as it was (${miss.reason})`);
    ask(`${r.name} was not attached: ${why}.${kept}${saved}`, ["view", "choose", "dismiss"]);
  }

  /** `kept` closes the bar's line with where the build went: a saved version, or the reason none was saved. */
  async function finish(
    r: ResumeFetch,
    what: string,
    startUrl: string,
    startKey: string | null,
    kept = "",
    alreadyBound = false,
  ): Promise<void> {
    pendingRetry = null;
    if (!r.ok) { ask(`${what} failed: ${r.detail}`, ["build", "choose", "dismiss"]); return; }
    d.ui.busy(`Attaching ${r.name}…`);
    let saved = "";
    // The recent resume was bound to this job by the Mac app in the same call that returned it: saving it again would only rewrite the binding.
    if (!alreadyBound) {
      try {
        const s = await d.save(startUrl, r.name, toBase64(r.bytes));
        if (s.error) saved = ` It was not saved for this job (${s.error}), so the next Fill will ask again.`;
      } catch (e) {
        saved = ` It was not saved for this job (${e instanceof Error ? e.message : String(e)}).`;
      }
    }
    await runAttach(r, startKey, kept, saved);
  }

  async function runReuse(
    fn: (url: string) => Promise<ResumeFetch>,
    busyText: string,
    what: string,
    missingDetail: string,
    kept: string,
  ): Promise<void> {
    if (working) return;
    working = true;
    const startUrl = d.currentUrl();
    const startKey = resumeKey(startUrl);
    try {
      d.ui.busy(busyText);
      let r: ResumeFetch;
      try { r = await fn(startUrl); } catch (e) { r = { ok: false, reason: "resume_unavailable", detail: e instanceof Error ? e.message : String(e) }; }
      if (!r.ok && r.reason === "no_resume") r = { ok: false, reason: "no_resume", detail: missingDetail };
      await finish(r, what, startUrl, startKey, kept, true);
    } finally {
      working = false;
    }
  }

  return {
    /** After a Fill: offer when a resume box was left empty for want of a resume. */
    offerAfterFill(outcomes: FillOutcome[]): boolean {
      if (dismissed || working || !outcomes.some(o => o.reason === "no_resume")) return false;
      ask(OFFER_TEXT, ["build", "choose", "dismiss"]);
      // An ambiguous legacy Workday resume (if any) or the most recent resume joins the same bar as its primary action.
      // A late answer replaces it only while nothing else has been shown, so it never undoes a click, a dismissal or a result.
      const at = shown;
      const startUrl = d.currentUrl();
      const settled = d.legacy
        ? Promise.all([d.legacy(startUrl).catch(() => LEGACY_UNCHECKED), d.recent().catch(() => null)])
        : d.recent().then(rec => [null, rec] as const, () => [null, null] as const);
      void settled.then(([leg, rec]) => {
        if (dismissed || working || shown !== at) return;
        // A legacy lookup that could not run is said so; it is not the same as "no legacy resume".
        if (leg === LEGACY_UNCHECKED) {
          if (rec) ask(`${offerTextWithRecent(rec)} ${LEGACY_UNCHECKED_TEXT}`, ["recent", "build", "choose", "dismiss"], recentLabel(rec));
          else ask(`${OFFER_TEXT} ${LEGACY_UNCHECKED_TEXT}`, ["build", "choose", "dismiss"]);
        } else if (leg) ask(offerTextWithLegacy(leg), ["legacy", "build", "choose", "dismiss"], legacyLabel(leg));
        else if (rec) ask(offerTextWithRecent(rec), ["recent", "build", "choose", "dismiss"], recentLabel(rec));
      });
      return true;
    },

    /** Explicit opt-in reuse of a shared legacy Workday resume: copies it to this posting's key and attaches it yellow. */
    async useLegacy(): Promise<void> {
      if (!d.useLegacy) return;
      await runReuse(d.useLegacy, "Reusing legacy resume…", "Reusing legacy resume", "that legacy resume is no longer saved", " Copied from a shared Workday key; check it fits.");
    },

    /** The primary action: this job gets the most recently chosen resume (bound by the Mac app), attached now and outlined yellow. */
    async useRecent(): Promise<void> {
      await runReuse(d.useRecent, "Attaching your most recent resume…", "Attaching the recent resume", "there is no earlier resume to reuse", " It was chosen for another job and is now this job's resume; check it fits this posting.");
    },

    async build(): Promise<void> {
      if (working) return;
      working = true;
      const startUrl = d.currentUrl();
      const startKey = resumeKey(startUrl);
      try {
        // Snapshot the starting page's job info before any async lookup so an SPA navigation
        // while d.find(startUrl) is in flight never builds from the next job's DOM.
        const startJob = d.job();
        d.ui.busy("Checking whether Vani tracks this job…");
        let found: TrackedJob;
        try { found = await d.find(startUrl); } catch (e) { found = { error: e instanceof Error ? e.message : String(e) }; }
        const key = "error" in found ? null : found.key;
        // A check that could not run is not "untracked": the build still goes statelessly, and the bar says the check failed.
        const notSaved = "error" in found
          ? ` Vani could not tell whether it tracks this posting (${found.error.slice(0, 120)}), so this resume was not saved as a version.`
          : found.ambiguous
            ? " More than one posting Vani tracks claims this page, so this resume was not saved as a version."
            : " Vani does not track this posting, so this resume was not saved as a version.";
        let job: BuildJob;
        if (key) {
          job = { kind: "resumeJob", request: buildResumeJobRequest(key) };
        } else {
          try { job = { kind: "resume", request: buildResumeRequest(startJob) }; } catch (e) {
            ask(`Cannot build one here: ${e instanceof Error ? e.message : String(e)}.${notSaved}`, ["choose", "dismiss"]);
            return;
          }
        }
        const what = key ? "a version for this tracked job (saved in Vani)" : "a resume for this job (not saved as a version)";
        d.ui.busy(`Building ${what} in your template…`);
        const reply = await d.build(job, ms => d.ui.busy(`Building ${what} in your template… ${Math.round(ms / 1000)} s`));
        const built = parseBuiltResume(reply);
        const kept = !key ? notSaved : ` Saved in Vani as ${built.ok && built.version ? `v${built.version}` : "a version"} of this job's resume.`;
        await finish(built, "Building the resume", startUrl, startKey, kept);
      } finally {
        working = false;
      }
    },

    async choose(): Promise<void> {
      if (working) return;
      working = true;
      const startUrl = d.currentUrl();
      const startKey = resumeKey(startUrl);
      try {
        const f = await d.pick();
        if (!f) return;
        const name = checkResumeName(f.name);
        let r: ResumeFetch;
        if (!name) r = { ok: false, reason: "resume_unavailable", detail: "choose a .pdf file" };
        else if (!f.bytes || f.size > MAX_RESUME_BYTES || f.bytes.length > MAX_RESUME_BYTES) r = { ok: false, reason: "resume_unavailable", detail: `the file is over ${MAX_RESUME_BYTES / 1024} KB` };
        else if (!isPdf(f.bytes)) r = { ok: false, reason: "resume_unavailable", detail: "that file is not a PDF" };
        else r = { ok: true, name, bytes: f.bytes, pickedAt: new Date().toISOString() };
        await finish(r, "Choosing the PDF", startUrl, startKey);
      } finally {
        working = false;
      }
    },

    async view(): Promise<void> {
      if (working || !ready) return;
      working = true;
      const file = ready;
      d.ui.busy(`Opening ${file.name} in Preview…`);
      try {
        const o = await d.open(file);
        // An attach that is still retryable keeps its Retry: the bar View redraws must not drop it.
        const actions: OfferAction[] = pendingRetry ? ["retry", "view", "choose", "dismiss"] : ["view", "dismiss"];
        if (o.error) ask(`Preview did not open ${file.name} (${o.error}). It is shown on this page instead. If the preview is blank, this page blocked it. Check it before you submit.`, actions);
        else ask(`Opened ${file.name} in Preview. Check it before you submit.`, actions);
      } finally {
        working = false;
      }
    },

    async retry(): Promise<void> {
      if (working || !pendingRetry) return;
      working = true;
      const ctx = pendingRetry;
      try {
        d.ui.busy(`Retrying ${ctx.r.name}...`);
        await runAttach(ctx.r, ctx.startKey, ctx.kept, ctx.saved);
      } finally {
        working = false;
      }
    },

    dismiss(): void {
      dismissed = true;
      pendingRetry = null;
      d.ui.hide();
    },

    resetForRoute(_nextUrl?: string): void {
      dismissed = false;
      ready = null;
      pendingRetry = null;
      shown++;
      if (!working) d.ui.hide();
    },
  };
}
