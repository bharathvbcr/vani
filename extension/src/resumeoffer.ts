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
import {
  MAX_RESUME_BYTES,
  type RecentResume,
  type ResumeFetch,
  buildResumeJobRequest,
  buildResumeRequest,
  checkResumeName,
  isPdf,
  parseBuiltResume,
  resumeKey,
  toBase64,
} from "./resume";
import type { ResumeBuildStatusReply, StartBuildReply } from "./resumesession";

export type OfferAction = "recent" | "build" | "choose" | "view" | "dismiss";

/** A picked file: bytes is null when it was over the cap and so never read. */
export interface PickedFile { name: string; size: number; bytes: Uint8Array | null }

export interface OfferUi {
  /** Show the question (or a failure, with the same choices to try again). `recentLabel` is the label of the "recent" action when it is among them. */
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
  /** Current page URL (used to key dismissals and guard against SPA route drift). */
  url?: () => string;
  job(): JobInfo;
  /** Ask Vani which tracked posting this page is. Never throws. */
  find(): Promise<TrackedJob>;
  /** Run the agent job; resolves with vani's reply or a failure object. Never throws. Used when startBuild is not provided. */
  build(job: BuildJob, onTick: (elapsedMs: number) => void): Promise<unknown>;
  /** Start a background-managed build session in the service worker. */
  startBuild?: (job: BuildJob, meta: { url: string; what: string; notSaved: string }) => Promise<StartBuildReply>;
  /** Poll or check a background-managed build session for `url`. */
  buildStatus?: (url: string, opts?: { consume?: boolean }) => Promise<ResumeBuildStatusReply | null>;
  /** Fetch the already-saved PDF for `url` (used to attach a build that finished while the user was away). */
  fetchSaved?: (url: string) => Promise<ResumeFetch>;
  /** Open the saved PDF for `url` in Preview (when the background attached it directly without sending bytes here). */
  openSaved?: (name: string) => Promise<{ error?: string }>;
  /** Sleep between background build status polls (defaults to 1500 ms). */
  pollWait?: (ms: number) => Promise<void>;
  /** Let the owner pick a PDF (a file input clicked from the button press); null on Cancel. */
  pick(): Promise<PickedFile | null>;
  /** Bind the PDF to this job page in the Mac app. */
  save(name: string, pdf: string): Promise<{ error?: string }>;
  /** The resume the Mac app bound most recently, for any job: name and date only. Null when there is none or it could not be asked. Never throws. */
  recent(): Promise<RecentResume | null>;
  /** Bind that resume to this job in the Mac app and fetch it (the same reply as this job's own resume); a reason when it could not. */
  useRecent(): Promise<ResumeFetch>;
  /** Attach it to the page's resume box now. */
  attach(r: Extract<ResumeFetch, { ok: true }>): Promise<FillOutcome[]>;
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

/** The recent resume's button: its name, and when it was chosen (a date, or "earlier" when the Mac app gave none). */
export function recentLabel(r: RecentResume): string {
  const day = /^\d{4}-\d{2}-\d{2}/.exec(r.pickedAt)?.[0];
  return `Attach ${r.name} (chosen ${day ?? "earlier"})`;
}

/** The offer's text when a recent resume exists: it says the file was made for another job. */
export function offerTextWithRecent(r: RecentResume): string {
  return `${OFFER_TEXT} Or attach ${r.name}, the resume you chose for another job; it was not made for this posting.`;
}

const STATUS_POLL_MS = 1500;

function keptText(s: Pick<ResumeBuildStatusReply, "kind" | "version" | "notSaved">): string {
  if (s.kind === "resumeJob") {
    return ` Saved in Vani as ${s.version ? `v${s.version}` : "a version"} of this job's resume.`;
  }
  return s.notSaved ?? "";
}

function attachMissReason(outcomes: FillOutcome[] | undefined): string {
  const miss = outcomes?.find(o => !o.filled);
  return miss?.detail ?? (miss?.reason === "has_value" ? "the resume box already holds a file"
    : miss?.reason === "detached" || !miss ? "the resume box is gone from the page" : `the resume box was left as it was (${miss.reason})`);
}

export function createResumeOffer(d: OfferDeps) {
  const dismissedKeys = new Set<string>();
  let currentUrl: string | undefined = d.url?.();
  let working = false;
  let ready: Extract<ResumeFetch, { ok: true }> | null = null;
  let readySavedName: string | null = null;
  /** Counts what the bar has been told, so a late lookup never replaces a bar that has moved on. */
  let shown = 0;
  /** Incremented on every SPA route change so in-flight polls for a prior job stop touching the UI. */
  let routeGen = 0;

  const pollWait = d.pollWait ?? (ms => new Promise<void>(r => setTimeout(r, ms)));

  const activeUrl = (): string => d.url?.() ?? currentUrl ?? "";
  const keyFor = (u: string): string => resumeKey(u) ?? u;
  const currentKey = (): string => keyFor(activeUrl());
  const dismissedFor = (key: string): boolean => dismissedKeys.has(key);

  const ask = (text: string, actions: OfferAction[], label?: string): void => {
    shown++;
    d.ui.ask(text, actions, label);
  };

  /** `kept` closes the bar's line with where the build went: a saved version, or the reason none was saved. */
  async function finish(
    r: ResumeFetch,
    what: string,
    kept = "",
    alreadyBound = false,
    expectedKey?: string,
    expectedGen?: number,
  ): Promise<void> {
    if (expectedGen !== undefined && routeGen !== expectedGen) return;
    if (expectedKey !== undefined && currentKey() !== expectedKey) return;
    if (!r.ok) { ask(`${what} failed: ${r.detail}`, ["build", "choose", "dismiss"]); return; }
    d.ui.busy(`Attaching ${r.name}…`);
    let saved = "";
    // The recent resume was bound to this job by the Mac app in the same call that returned it: saving it again would only rewrite the binding.
    if (!alreadyBound) {
      try {
        const s = await d.save(r.name, toBase64(r.bytes));
        if (s.error) saved = ` It was not saved for this job (${s.error}), so the next Fill will ask again.`;
      } catch (e) {
        saved = ` It was not saved for this job (${e instanceof Error ? e.message : String(e)}).`;
      }
    }
    if (expectedGen !== undefined && routeGen !== expectedGen) return;
    if (expectedKey !== undefined && currentKey() !== expectedKey) return;
    const out = await d.attach(r);
    if (expectedGen !== undefined && routeGen !== expectedGen) return;
    if (expectedKey !== undefined && currentKey() !== expectedKey) return;
    ready = r;
    readySavedName = r.name;
    const filled = out.find(o => o.filled);
    if (filled) {
      ask(`Attached ${r.name} (yellow).${kept} Open it and check it before you submit.${saved}`, ["view", "dismiss"]);
      return;
    }
    const why = attachMissReason(out);
    ask(`${r.name} was not attached: ${why}.${kept}${saved}`, ["view", "choose", "dismiss"]);
  }

  /** Surface a terminal background session status on the current posting (attaching saved PDF if it finished while away). */
  async function presentBackgroundResult(
    s: ResumeBuildStatusReply,
    url: string,
    expectedKey: string,
    expectedGen: number,
  ): Promise<void> {
    if (routeGen !== expectedGen || currentKey() !== expectedKey) return;
    if (s.status === "failed") {
      ask(`Building the resume failed: ${s.error ?? "Vani sent no resume"}`, ["build", "choose", "dismiss"]);
      return;
    }
    if (s.status !== "completed" || !s.name) return;
    const kept = keptText(s);
    const saved = s.saveError ? ` It was not saved for this job (${s.saveError}), so the next Fill will ask again.` : "";

    // If the background skipped DOM attachment because the user had navigated away, fetch the saved PDF and attach now.
    if (s.attached !== true && d.fetchSaved) {
      d.ui.busy(`Attaching ${s.name}…`);
      let fetched: ResumeFetch;
      try {
        fetched = await d.fetchSaved(url);
      } catch (e) {
        fetched = { ok: false, reason: "resume_unavailable", detail: e instanceof Error ? e.message : String(e) };
      }
      if (routeGen !== expectedGen || currentKey() !== expectedKey) return;
      if (fetched.ok) {
        const out = await d.attach(fetched);
        if (routeGen !== expectedGen || currentKey() !== expectedKey) return;
        ready = fetched;
        readySavedName = fetched.name;
        if (out.some(o => o.filled)) {
          ask(`Attached ${fetched.name} (yellow).${kept} Open it and check it before you submit.${saved}`, ["view", "dismiss"]);
        } else {
          ask(`${fetched.name} was not attached: ${attachMissReason(out)}.${kept}${saved}`, ["view", "choose", "dismiss"]);
        }
        return;
      }
      // Could not fetch saved PDF (e.g. save had failed): still inform the user clearly.
      ask(`${s.name} was not attached: ${fetched.detail}.${kept}${saved}`, ["build", "choose", "dismiss"]);
      return;
    }

    ready = null;
    readySavedName = s.name;
    if (s.attached) {
      ask(`Attached ${s.name} (yellow).${kept} Open it and check it before you submit.${saved}`, ["view", "dismiss"]);
    } else {
      ask(`${s.name} was not attached: ${attachMissReason(s.outcomes)}.${kept}${saved}`, ["view", "choose", "dismiss"]);
    }
  }

  /** Poll background coordinator status while the user remains on `expectedKey` / `expectedGen`. */
  async function watchBackgroundBuild(url: string, what: string, expectedKey: string, expectedGen: number): Promise<void> {
    if (!d.buildStatus) return;
    working = true;
    try {
      while (routeGen === expectedGen && currentKey() === expectedKey) {
        let status: ResumeBuildStatusReply | null = null;
        try {
          status = await d.buildStatus(url);
        } catch {
          status = null;
        }
        if (routeGen !== expectedGen || currentKey() !== expectedKey) return;
        if (!status || !status.found) return;
        if (status.status === "running") {
          const secs = Math.round((status.elapsedMs ?? 0) / 1000);
          const label = status.what ?? what;
          d.ui.busy(secs > 0 ? `Building ${label} in your template… ${secs} s` : `Building ${label} in your template…`);
          await pollWait(STATUS_POLL_MS);
          continue;
        }
        if (status.pendingNotice) {
          try { await d.buildStatus(url, { consume: true }); } catch { /* ignore */ }
        }
        await presentBackgroundResult(status, url, expectedKey, expectedGen);
        return;
      }
    } finally {
      if (routeGen === expectedGen) working = false;
    }
  }

  return {
    /** Whether the offer has been dismissed for `key` (or for the current posting if omitted). */
    dismissedFor(key?: string): boolean {
      return dismissedFor(key ?? currentKey());
    },

    /** Notify the offer of an SPA route change (or initial page load) to clear stale UI and sync with background sessions. */
    async onRouteChange(nextUrl: string): Promise<void> {
      const prevKey = currentUrl !== undefined ? keyFor(currentUrl) : null;
      const nextKey = keyFor(nextUrl);
      currentUrl = nextUrl;
      if (prevKey !== null && prevKey !== nextKey) {
        routeGen++;
        shown++;
        working = false;
        ready = null;
        readySavedName = null;
        d.ui.hide();
      }
      if (!d.buildStatus || !nextUrl) return;
      const gen = routeGen;
      let status: ResumeBuildStatusReply | null = null;
      try {
        status = await d.buildStatus(nextUrl);
      } catch {
        return;
      }
      if (routeGen !== gen || currentKey() !== nextKey || !status || !status.found) return;
      if (status.status === "running") {
        const label = status.what ?? "a resume for this job";
        const secs = Math.round((status.elapsedMs ?? 0) / 1000);
        d.ui.busy(secs > 0 ? `Building ${label} in your template… ${secs} s` : `Building ${label} in your template…`);
        await watchBackgroundBuild(nextUrl, label, nextKey, gen);
      } else if (status.pendingNotice) {
        working = true;
        try {
          try { await d.buildStatus(nextUrl, { consume: true }); } catch { /* ignore */ }
          await presentBackgroundResult(status, nextUrl, nextKey, gen);
        } finally {
          if (routeGen === gen) working = false;
        }
      }
    },

    /** After a Fill: offer when a resume box was left empty for want of a resume. */
    offerAfterFill(outcomes: FillOutcome[]): boolean {
      const key = currentKey();
      if (dismissedFor(key) || working || !outcomes.some(o => o.reason === "no_resume")) return false;
      ask(OFFER_TEXT, ["build", "choose", "dismiss"]);
      // The recent resume, when the Mac app has one, joins the same bar as its primary action. The bar is already up; a
      // late answer replaces it only while nothing else has been shown, so it never undoes a click, a dismissal or a result.
      const at = shown;
      const gen = routeGen;
      void d.recent().then(
        r => {
          if (r && routeGen === gen && currentKey() === key && !dismissedFor(key) && !working && shown === at) {
            ask(offerTextWithRecent(r), ["recent", "build", "choose", "dismiss"], recentLabel(r));
          }
        },
        () => undefined,
      );
      return true;
    },

    /** The primary action: this job gets the most recently chosen resume (bound by the Mac app), attached now and outlined yellow. */
    async useRecent(): Promise<void> {
      if (working) return;
      working = true;
      const startedKey = currentKey();
      const startedGen = routeGen;
      try {
        d.ui.busy("Attaching your most recent resume…");
        let r: ResumeFetch;
        try { r = await d.useRecent(); } catch (e) { r = { ok: false, reason: "resume_unavailable", detail: e instanceof Error ? e.message : String(e) }; }
        if (!r.ok && r.reason === "no_resume") r = { ok: false, reason: "no_resume", detail: "there is no earlier resume to reuse" };
        await finish(r, "Attaching the recent resume", " It was chosen for another job and is now this job's resume; check it fits this posting.", true, startedKey, startedGen);
      } finally {
        if (routeGen === startedGen) working = false;
      }
    },

    async build(): Promise<void> {
      if (working) return;
      working = true;
      const startedUrl = activeUrl();
      const startedKey = keyFor(startedUrl);
      const startedGen = routeGen;
      try {
        d.ui.busy("Checking whether Vani tracks this job…");
        let found: TrackedJob;
        try { found = await d.find(); } catch (e) { found = { error: e instanceof Error ? e.message : String(e) }; }
        if (routeGen !== startedGen || currentKey() !== startedKey) return;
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
          try { job = { kind: "resume", request: buildResumeRequest(d.job()) }; } catch (e) {
            ask(`Cannot build one here: ${e instanceof Error ? e.message : String(e)}.${notSaved}`, ["choose", "dismiss"]);
            return;
          }
        }
        const what = key ? "a version for this tracked job (saved in Vani)" : "a resume for this job (not saved as a version)";
        d.ui.busy(`Building ${what} in your template…`);

        if (d.startBuild && d.buildStatus) {
          let started: StartBuildReply;
          try {
            started = await d.startBuild(job, { url: startedUrl, what, notSaved });
          } catch (e) {
            started = { ok: false, error: e instanceof Error ? e.message : String(e), code: "unreachable" };
          }
          if (routeGen !== startedGen || currentKey() !== startedKey) return;
          if (!started.ok) {
            ask(`Building the resume failed: ${started.error}`, ["build", "choose", "dismiss"]);
            return;
          }
          await watchBackgroundBuild(startedUrl, what, startedKey, startedGen);
          return;
        }

        const reply = await d.build(job, ms => {
          if (routeGen === startedGen && currentKey() === startedKey) {
            d.ui.busy(`Building ${what} in your template… ${Math.round(ms / 1000)} s`);
          }
        });
        const built = parseBuiltResume(reply);
        const kept = !key ? notSaved : ` Saved in Vani as ${built.ok && built.version ? `v${built.version}` : "a version"} of this job's resume.`;
        await finish(built, "Building the resume", kept, false, startedKey, startedGen);
      } finally {
        if (routeGen === startedGen) working = false;
      }
    },

    async choose(): Promise<void> {
      if (working) return;
      working = true;
      const startedKey = currentKey();
      const startedGen = routeGen;
      try {
        const f = await d.pick();
        if (!f) return;
        const name = checkResumeName(f.name);
        let r: ResumeFetch;
        if (!name) r = { ok: false, reason: "resume_unavailable", detail: "choose a .pdf file" };
        else if (!f.bytes || f.size > MAX_RESUME_BYTES || f.bytes.length > MAX_RESUME_BYTES) r = { ok: false, reason: "resume_unavailable", detail: `the file is over ${MAX_RESUME_BYTES / 1024} KB` };
        else if (!isPdf(f.bytes)) r = { ok: false, reason: "resume_unavailable", detail: "that file is not a PDF" };
        else r = { ok: true, name, bytes: f.bytes, pickedAt: new Date().toISOString() };
        await finish(r, "Choosing the PDF", "", false, startedKey, startedGen);
      } finally {
        if (routeGen === startedGen) working = false;
      }
    },

    async view(): Promise<void> {
      if (working || (!ready && !readySavedName)) return;
      working = true;
      const startedGen = routeGen;
      const file = ready;
      const name = file?.name ?? readySavedName!;
      d.ui.busy(`Opening ${name} in Preview…`);
      try {
        const o = file
          ? await d.open(file)
          : d.openSaved
            ? await d.openSaved(name)
            : { error: "Preview did not open" };
        if (routeGen !== startedGen) return;
        if (o.error) ask(`Preview did not open ${name} (${o.error}). It is shown on this page instead. If the preview is blank, this page blocked it. Check it before you submit.`, ["view", "dismiss"]);
        else ask(`Opened ${name} in Preview. Check it before you submit.`, ["view", "dismiss"]);
      } finally {
        if (routeGen === startedGen) working = false;
      }
    },

    dismiss(): void {
      dismissedKeys.add(currentKey());
      shown++;
      d.ui.hide();
    },
  };
}
