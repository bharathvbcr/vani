// Background coordinator for job-scoped resume tailoring builds.
// Owns the agent jobStart/jobPoll lifecycle so multi-minute builds survive SPA route
// changes, full-page navigations, and MV3 service worker restarts. Completed PDFs are
// always saved to the originating posting key via resumePut, and DOM attachment runs
// only when the tab's current URL still matches that posting key.
// No chrome.* globals here: background.ts supplies the storage, native host, and tab hooks.
import { createLock, isRecord } from "./guards";
import type { FillOutcome } from "./fill";
import {
  RESUME_JOB_TIMEOUT_MS,
  RESUME_KEYED_TIMEOUT_MS,
  parseBuiltResume,
  resumeKey,
  toBase64,
} from "./resume";

export type ResumeBuildKind = "resume" | "resumeJob";
export type ResumeBuildState = "running" | "completed" | "failed";

/** Bounded retention for session records in chrome.storage.session. */
export const MAX_RESUME_SESSIONS = 32;
/** Terminal session records (completed/failed) expire after 30 minutes. */
export const RESUME_SESSION_TTL_MS = 30 * 60_000;
const POLL_MS = 2000;
const MAX_BACKOFF_MS = 16_000;

/** Transient poll codes that are retried with exponential backoff until the overall timeout. */
const TRANSIENT_POLL: ReadonlySet<string> = new Set(["unreachable", "timeout"]);

type JobFailure = { ok: false; code: string; error: string };
type JobStep = { job: string } | { pending: true } | { done: true; reply: unknown } | JobFailure;

function parseStep(x: unknown): JobStep {
  if (isRecord(x)) {
    if (typeof x.error === "string" || (x.ok === false && typeof x.code === "string")) {
      const text = typeof x.error === "string" ? x.error : "Vani refused the request.";
      const code = typeof x.code === "string" ? x.code : "provider";
      if (code === "agent" && /^no such job\b/i.test(text)) {
        return { ok: false, code: "no_such_job", error: "The Vani Apply agent no longer has this request (it finished a few minutes ago, or the agent restarted). Run it again." };
      }
      return { ok: false, code, error: text.slice(0, 500) };
    }
    if (typeof x.job === "string" && x.job.length > 0 && x.job.length <= 64) return { job: x.job };
    if (x.pending === true) return { pending: true };
    if (x.done === true && "reply" in x) return { done: true, reply: x.reply };
  }
  return { ok: false, code: "bad_reply", error: "Vani sent a reply that was not understood." };
}

/**
 * Persisted build session metadata. Never holds PDF bytes: bytes stay confined to
 * native host storage (resumePut) and the verified target tab's attachResume call.
 */
export interface ResumeBuildSession {
  postingKey: string;
  tabId: number;
  originUrl: string;
  origin: string;
  kind: ResumeBuildKind;
  agentJobId: string;
  status: ResumeBuildState;
  startedAt: number;
  timeoutMs: number;
  what?: string;
  notSaved?: string;
  name?: string;
  pickedAt?: string;
  version?: number;
  saveError?: string;
  attached?: boolean;
  outcomes?: FillOutcome[];
  error?: string;
  errorCode?: string;
  /** True when the build finished while the tab was away (or has not been surfaced yet). */
  pendingNotice?: boolean;
  expires: number;
}

export interface ResumeSessionStore {
  load(): Promise<Record<string, ResumeBuildSession>>;
  save(records: Record<string, ResumeBuildSession>): Promise<void>;
}

export interface AttachPayload {
  name: string;
  pdf: string;
  pickedAt: string;
}

export interface ResumeSessionDeps {
  store?: ResumeSessionStore;
  now?(): number;
  sleep?(ms: number): Promise<void>;
  pollMs?: number;
  ttlMs?: number;
  /** Start an agent job (`jobStart`). */
  startJob(kind: ResumeBuildKind, request: object): Promise<unknown>;
  /** Poll an agent job (`jobResult`). */
  pollJob(agentJobId: string): Promise<unknown>;
  /** Bind the finished PDF to `originUrl` in the Mac app (`runResume` resumePut). */
  saveResume(originUrl: string, name: string, pdf: string): Promise<unknown>;
  /** Read the tab's current URL, or null if the tab is gone. */
  getTabUrl(tabId: number): Promise<string | null>;
  /** Send `attachResume` to registered same-origin frames in `tabId` and return outcomes. */
  attachToTab(tabId: number, origin: string, file: AttachPayload): Promise<FillOutcome[]>;
}

export interface StartBuildInput {
  tabId: number;
  originUrl: string;
  origin: string;
  kind: ResumeBuildKind;
  request: object;
  what?: string;
  notSaved?: string;
}

export type StartBuildReply =
  | { ok: true; postingKey: string; agentJobId: string; alreadyRunning?: boolean; status: ResumeBuildState }
  | { ok: false; error: string; code: string };

/** Sanitized status returned to content scripts. Never carries PDF bytes. */
export interface ResumeBuildStatusReply {
  found: boolean;
  postingKey?: string;
  status?: ResumeBuildState;
  kind?: ResumeBuildKind;
  elapsedMs?: number;
  what?: string;
  notSaved?: string;
  name?: string;
  pickedAt?: string;
  version?: number;
  saveError?: string;
  attached?: boolean;
  outcomes?: FillOutcome[];
  error?: string;
  errorCode?: string;
  pendingNotice?: boolean;
}

export interface ResumeSessionCoordinator {
  startBuild(input: StartBuildInput): Promise<StartBuildReply>;
  getStatus(url: string, opts?: { consume?: boolean }): Promise<ResumeBuildStatusReply>;
  recover(): Promise<number>;
  /** Wait for all currently active in-memory pollers to finish (useful in tests). */
  flush(): Promise<void>;
}

function isValidSession(x: unknown, t: number): x is ResumeBuildSession {
  if (!isRecord(x)) return false;
  if (typeof x.postingKey !== "string" || x.postingKey === "") return false;
  if (typeof x.tabId !== "number" || !Number.isInteger(x.tabId) || x.tabId < 0) return false;
  if (typeof x.originUrl !== "string" || x.originUrl === "") return false;
  if (typeof x.origin !== "string" || x.origin === "") return false;
  if (x.kind !== "resume" && x.kind !== "resumeJob") return false;
  if (typeof x.agentJobId !== "string" || x.agentJobId === "" || x.agentJobId.length > 64) return false;
  if (x.status !== "running" && x.status !== "completed" && x.status !== "failed") return false;
  if (typeof x.startedAt !== "number" || !Number.isFinite(x.startedAt)) return false;
  if (typeof x.timeoutMs !== "number" || !Number.isFinite(x.timeoutMs) || x.timeoutMs <= 0) return false;
  if (typeof x.expires !== "number" || !Number.isFinite(x.expires) || x.expires <= t) return false;
  return true;
}

function extractSaveError(reply: unknown): string | undefined {
  if (isRecord(reply) && typeof reply.error === "string" && reply.error.trim() !== "") {
    return reply.error.trim().slice(0, 200);
  }
  return undefined;
}

export function createResumeSessionCoordinator(deps: ResumeSessionDeps): ResumeSessionCoordinator {
  const now = deps.now ?? Date.now;
  const sleep = deps.sleep ?? (ms => new Promise<void>(r => setTimeout(r, ms)));
  const pollMs = deps.pollMs ?? POLL_MS;
  const ttlMs = deps.ttlMs ?? RESUME_SESSION_TTL_MS;

  let memory: Record<string, ResumeBuildSession> = {};
  const store: ResumeSessionStore = deps.store ?? {
    load: async () => memory,
    save: async v => { memory = v; },
  };
  let cache: Record<string, ResumeBuildSession> = {};
  let unsaved = false;
  const locked = createLock();

  /** Active poll loops keyed by postingKey so recover() and startBuild() never duplicate polling. */
  const activePollers = new Map<string, Promise<void>>();

  async function readAll(): Promise<Record<string, ResumeBuildSession>> {
    let raw: Record<string, ResumeBuildSession>;
    if (unsaved) {
      raw = cache;
    } else {
      try {
        raw = await store.load();
      } catch {
        raw = cache;
      }
    }
    const live: Record<string, ResumeBuildSession> = {};
    const t = now();
    for (const [k, v] of Object.entries(raw ?? {})) {
      if (isValidSession(v, t)) live[k] = v;
    }
    return live;
  }

  async function writeAll(records: Record<string, ResumeBuildSession>): Promise<void> {
    const keep = Object.entries(records)
      .sort((a, b) => b[1].expires - a[1].expires)
      .slice(0, MAX_RESUME_SESSIONS);
    cache = Object.fromEntries(keep);
    try {
      await store.save(cache);
      unsaved = false;
    } catch {
      unsaved = true;
    }
  }

  async function putSession(session: ResumeBuildSession): Promise<void> {
    await locked(async () => {
      const m = await readAll();
      m[session.postingKey] = session;
      await writeAll(m);
    });
  }

  async function pollAgentJob(session: ResumeBuildSession): Promise<{ ok: true; reply: unknown } | JobFailure> {
    let misses = 0;
    let wait = pollMs;
    let lastTransient: JobFailure | undefined;
    const deadline = session.startedAt + session.timeoutMs;
    while (now() < deadline) {
      let s: JobStep;
      try {
        s = parseStep(await deps.pollJob(session.agentJobId));
        misses = 0;
      } catch {
        if (++misses >= 3) return { ok: false, code: "unreachable", error: "The Vani Apply Mac app isn't reachable from this browser." };
        const remaining = deadline - now();
        if (remaining <= 0) break;
        await sleep(Math.min(wait, remaining));
        continue;
      }
      if ("ok" in s && TRANSIENT_POLL.has(s.code)) {
        lastTransient = s;
        const remaining = deadline - now();
        if (remaining <= 0) break;
        await sleep(Math.min(wait, remaining));
        wait = Math.min(wait * 2, MAX_BACKOFF_MS);
        continue;
      }
      lastTransient = undefined;
      wait = pollMs;
      if ("pending" in s) {
        const remaining = deadline - now();
        if (remaining <= 0) break;
        await sleep(Math.min(wait, remaining));
        continue;
      }
      if ("done" in s) return { ok: true, reply: s.reply };
      if ("ok" in s) return s;
      return { ok: false, code: "bad_reply", error: "Vani sent a reply that was not understood." };
    }
    return lastTransient ?? { ok: false, code: "timeout", error: "Vani took too long. Try again." };
  }

  async function finishSession(session: ResumeBuildSession, result: { ok: true; reply: unknown } | JobFailure): Promise<void> {
    const rawReply = result.ok ? result.reply : { error: result.error, code: result.code };
    const built = parseBuiltResume(rawReply);
    if (!built.ok) {
      await putSession({
        ...session,
        status: "failed",
        error: built.detail,
        errorCode: result.ok ? "bad_reply" : result.code,
        pendingNotice: true,
        expires: now() + ttlMs,
      });
      return;
    }

    const pdf = toBase64(built.bytes);
    let saveError: string | undefined;
    try {
      const saveReply = await deps.saveResume(session.originUrl, built.name, pdf);
      saveError = extractSaveError(saveReply);
    } catch (e) {
      saveError = (e instanceof Error ? e.message : String(e)).slice(0, 200);
    }

    let currentTabUrl: string | null = null;
    try {
      currentTabUrl = await deps.getTabUrl(session.tabId);
    } catch {
      currentTabUrl = null;
    }
    const tabMatches = currentTabUrl !== null && resumeKey(currentTabUrl) === session.postingKey;

    let attached = false;
    let outcomes: FillOutcome[] = [];
    if (tabMatches) {
      try {
        outcomes = await deps.attachToTab(session.tabId, session.origin, {
          name: built.name,
          pdf,
          pickedAt: built.pickedAt,
        });
        attached = outcomes.some(o => o.filled);
      } catch {
        attached = false;
        outcomes = [];
      }
    }

    await putSession({
      ...session,
      status: "completed",
      name: built.name,
      pickedAt: built.pickedAt,
      ...(built.version !== undefined ? { version: built.version } : {}),
      ...(saveError !== undefined ? { saveError } : {}),
      attached,
      outcomes,
      // When the tab navigated away, keep pendingNotice true so returning to Job A attaches/surfaces it.
      pendingNotice: !tabMatches,
      expires: now() + ttlMs,
    });
  }

  function ensurePoller(session: ResumeBuildSession): void {
    if (activePollers.has(session.postingKey)) return;
    const p = (async () => {
      try {
        const result = await pollAgentJob(session);
        await finishSession(session, result);
      } catch (e) {
        await putSession({
          ...session,
          status: "failed",
          error: (e instanceof Error ? e.message : String(e)).slice(0, 200),
          errorCode: "provider",
          pendingNotice: true,
          expires: now() + ttlMs,
        });
      } finally {
        activePollers.delete(session.postingKey);
      }
    })();
    activePollers.set(session.postingKey, p);
  }

  return {
    async startBuild(input) {
      const key = resumeKey(input.originUrl);
      if (!key) {
        return { ok: false, error: "this page has no job address a resume can be built for", code: "bad_request" };
      }

      // Check for an already-running session on this posting key so we never duplicate builds.
      const existing = await locked(async () => (await readAll())[key] ?? null);
      if (existing && existing.status === "running") {
        ensurePoller(existing);
        return {
          ok: true,
          postingKey: key,
          agentJobId: existing.agentJobId,
          alreadyRunning: true,
          status: "running",
        };
      }

      let step: JobStep;
      try {
        step = parseStep(await deps.startJob(input.kind, input.request));
      } catch {
        return { ok: false, error: "The Vani Apply Mac app isn't reachable from this browser.", code: "unreachable" };
      }
      if (!("job" in step)) {
        return "ok" in step
          ? { ok: false, error: step.error, code: step.code }
          : { ok: false, error: "Vani sent a reply that was not understood.", code: "bad_reply" };
      }

      const startedAt = now();
      const timeoutMs = input.kind === "resumeJob" ? RESUME_KEYED_TIMEOUT_MS : RESUME_JOB_TIMEOUT_MS;
      const session: ResumeBuildSession = {
        postingKey: key,
        tabId: input.tabId,
        originUrl: input.originUrl,
        origin: input.origin,
        kind: input.kind,
        agentJobId: step.job,
        status: "running",
        startedAt,
        timeoutMs,
        ...(input.what !== undefined ? { what: input.what } : {}),
        ...(input.notSaved !== undefined ? { notSaved: input.notSaved } : {}),
        expires: startedAt + timeoutMs + ttlMs,
      };
      await putSession(session);
      ensurePoller(session);

      return {
        ok: true,
        postingKey: key,
        agentJobId: step.job,
        status: "running",
      };
    },

    async getStatus(url, opts) {
      const key = resumeKey(url);
      if (!key) return { found: false };
      return locked(async () => {
        const m = await readAll();
        const s = m[key];
        if (!s) return { found: false };
        const reply: ResumeBuildStatusReply = {
          found: true,
          postingKey: s.postingKey,
          status: s.status,
          kind: s.kind,
          ...(s.status === "running" ? { elapsedMs: Math.max(0, now() - s.startedAt) } : {}),
          ...(s.what !== undefined ? { what: s.what } : {}),
          ...(s.notSaved !== undefined ? { notSaved: s.notSaved } : {}),
          ...(s.name !== undefined ? { name: s.name } : {}),
          ...(s.pickedAt !== undefined ? { pickedAt: s.pickedAt } : {}),
          ...(s.version !== undefined ? { version: s.version } : {}),
          ...(s.saveError !== undefined ? { saveError: s.saveError } : {}),
          ...(s.attached !== undefined ? { attached: s.attached } : {}),
          ...(s.outcomes !== undefined ? { outcomes: s.outcomes } : {}),
          ...(s.error !== undefined ? { error: s.error } : {}),
          ...(s.errorCode !== undefined ? { errorCode: s.errorCode } : {}),
          ...(s.pendingNotice !== undefined ? { pendingNotice: s.pendingNotice } : {}),
        };
        if (opts?.consume && s.status !== "running" && s.pendingNotice) {
          m[key] = { ...s, pendingNotice: false };
          await writeAll(m);
        }
        return reply;
      });
    },

    async recover() {
      const running = await locked(async () => {
        const m = await readAll();
        return Object.values(m).filter(s => s.status === "running");
      });
      let resumed = 0;
      for (const s of running) {
        if (!activePollers.has(s.postingKey)) {
          ensurePoller(s);
          resumed++;
        }
      }
      return resumed;
    },

    async flush() {
      while (activePollers.size > 0) {
        await Promise.all([...activePollers.values()]);
      }
    },
  };
}
