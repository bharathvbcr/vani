// Background resume session coordinator tests: job-scoped build isolation across SPA and
// full-page navigations, MV3 service worker restart recovery, and in-memory fallback.
import { describe, expect, test } from "bun:test";
import {
  type AttachPayload,
  type ResumeBuildSession,
  type ResumeSessionStore,
  createResumeSessionCoordinator,
} from "../src/resumesession";
import { resumeKey, toBase64 } from "../src/resume";

const PDF = new TextEncoder().encode("%PDF-1.4\n%synthetic test pdf\n%%EOF\n");
const PDF_B64 = toBase64(PDF);
const JOB_A = "https://boards.greenhouse.io/acme/jobs/11111";
const JOB_B = "https://boards.greenhouse.io/acme/jobs/22222";
const FULL_PAGE_OTHER = "https://jobs.lever.co/other/33333";

function makeMemoryStore(initial: Record<string, ResumeBuildSession> = {}) {
  let data: Record<string, ResumeBuildSession> = structuredClone(initial);
  const store: ResumeSessionStore = {
    load: async () => structuredClone(data),
    save: async records => { data = structuredClone(records); },
  };
  return {
    store,
    snapshot: () => structuredClone(data),
  };
}

describe("resume session coordinator", () => {
  test("build started for Job A saves under Job A's key even after SPA navigation to Job B and never attaches to Job B", async () => {
    let tabUrl: string | null = JOB_A;
    let pollCount = 0;
    const saved: Array<{ url: string; name: string; pdf: string }> = [];
    const attached: Array<{ tabId: number; origin: string; file: AttachPayload }> = [];
    const mem = makeMemoryStore();

    const coord = createResumeSessionCoordinator({
      store: mem.store,
      sleep: async () => {},
      pollMs: 1,
      startJob: async () => ({ job: "agent-job-a" }),
      pollJob: async id => {
        expect(id).toBe("agent-job-a");
        pollCount++;
        if (pollCount === 1) {
          // Simulate SPA navigation from Job A to Job B mid-build
          tabUrl = JOB_B;
          return { pending: true };
        }
        return { done: true, reply: { name: "Resume_JobA.pdf", pdf: PDF_B64, bytes: PDF.length, version: 4 } };
      },
      saveResume: async (url, name, pdf) => {
        saved.push({ url, name, pdf });
        return { ok: true };
      },
      getTabUrl: async () => tabUrl,
      attachToTab: async (tabId, origin, file) => {
        attached.push({ tabId, origin, file });
        return [{ label: "Resume/CV", filled: true, review: true }];
      },
    });

    const started = await coord.startBuild({
      tabId: 7,
      originUrl: JOB_A,
      origin: "https://boards.greenhouse.io",
      kind: "resumeJob",
      request: { key: "greenhouse:acme:11111" },
      what: "a version for this tracked job (saved in Vani)",
    });
    expect(started).toEqual({
      ok: true,
      postingKey: resumeKey(JOB_A)!,
      agentJobId: "agent-job-a",
      status: "running",
    });

    await coord.flush();

    // Saved strictly under Job A's originUrl, never Job B
    expect(saved).toEqual([{ url: JOB_A, name: "Resume_JobA.pdf", pdf: PDF_B64 }]);
    // Never attached to Job B
    expect(attached).toEqual([]);
    // No PDF bytes persisted in session storage
    expect(JSON.stringify(mem.snapshot())).not.toContain(PDF_B64);

    // Pending completion notice is stored for Job A and absent for Job B
    const statusB = await coord.getStatus(JOB_B);
    expect(statusB).toEqual({ found: false });

    const statusA = await coord.getStatus(JOB_A);
    expect(statusA).toMatchObject({
      found: true,
      postingKey: resumeKey(JOB_A)!,
      status: "completed",
      name: "Resume_JobA.pdf",
      version: 4,
      attached: false,
      pendingNotice: true,
    });
    expect(JSON.stringify(statusA)).not.toContain(PDF_B64);

    // Consuming clears pendingNotice
    const consumed = await coord.getStatus(JOB_A, { consume: true });
    expect(consumed.pendingNotice).toBe(true);
    const afterConsume = await coord.getStatus(JOB_A);
    expect(afterConsume.pendingNotice).toBe(false);
  });

  test("build started for Job A survives full-page navigation to another site, saves under Job A, and skips attachResume", async () => {
    let tabUrl: string | null = JOB_A;
    let polls = 0;
    const saved: Array<{ url: string; name: string }> = [];
    const attached: Array<{ tabId: number; file: AttachPayload }> = [];

    const coord = createResumeSessionCoordinator({
      sleep: async () => {},
      pollMs: 1,
      startJob: async () => ({ job: "agent-fullpage" }),
      pollJob: async () => {
        polls++;
        if (polls === 1) {
          // Simulate full-page navigation to a completely different origin
          tabUrl = FULL_PAGE_OTHER;
          return { pending: true };
        }
        return { done: true, reply: { name: "Resume_FullPage.pdf", pdf: PDF_B64, bytes: PDF.length } };
      },
      saveResume: async (url, name) => {
        saved.push({ url, name });
        return { ok: true };
      },
      getTabUrl: async () => tabUrl,
      attachToTab: async (tabId, _origin, file) => {
        attached.push({ tabId, file });
        return [{ label: "Resume/CV", filled: true }];
      },
    });

    await coord.startBuild({
      tabId: 12,
      originUrl: JOB_A,
      origin: "https://boards.greenhouse.io",
      kind: "resume",
      request: { job: { company: "Acme", title: "SWE", description: "Build things" } },
    });
    await coord.flush();

    expect(saved).toEqual([{ url: JOB_A, name: "Resume_FullPage.pdf" }]);
    expect(attached).toEqual([]);
    const statusA = await coord.getStatus(JOB_A);
    expect(statusA).toMatchObject({ found: true, status: "completed", attached: false, pendingNotice: true });
  });

  test("build started for Job A attaches directly when the tab remains on Job A", async () => {
    const saved: string[] = [];
    const attached: Array<{ tabId: number; origin: string; name: string }> = [];

    const coord = createResumeSessionCoordinator({
      sleep: async () => {},
      pollMs: 1,
      startJob: async () => ({ job: "agent-stay" }),
      pollJob: async () => ({ done: true, reply: { name: "Resume_Stay.pdf", pdf: PDF_B64, bytes: PDF.length } }),
      saveResume: async url => { saved.push(url); return { ok: true }; },
      getTabUrl: async () => JOB_A,
      attachToTab: async (tabId, origin, file) => {
        attached.push({ tabId, origin, name: file.name });
        return [{ label: "Resume/CV", filled: true, review: true }];
      },
    });

    await coord.startBuild({
      tabId: 5,
      originUrl: JOB_A,
      origin: "https://boards.greenhouse.io",
      kind: "resume",
      request: { job: { company: "Acme", title: "SWE", description: "Build" } },
    });
    await coord.flush();

    expect(saved).toEqual([JOB_A]);
    expect(attached).toEqual([{ tabId: 5, origin: "https://boards.greenhouse.io", name: "Resume_Stay.pdf" }]);
    const status = await coord.getStatus(JOB_A);
    expect(status).toMatchObject({ found: true, status: "completed", attached: true, pendingNotice: false });
  });

  test("MV3 service worker restart recovers an in-flight agentJobId from session storage and finishes resumePut under the original postingKey without duplicating jobStart", async () => {
    const mem = makeMemoryStore();
    let releaseFirstPoll!: () => void;
    const firstPollGate = new Promise<void>(r => { releaseFirstPoll = r; });

    let worker1Starts = 0;
    const worker1 = createResumeSessionCoordinator({
      store: mem.store,
      sleep: async () => {},
      pollMs: 1,
      startJob: async () => { worker1Starts++; return { job: "agent-restart-99" }; },
      pollJob: async () => {
        // Simulate worker 1 dying before the agent finishes
        await firstPollGate;
        return { ok: false, code: "agent", error: "worker stopped" };
      },
      saveResume: async () => ({ ok: true }),
      getTabUrl: async () => JOB_A,
      attachToTab: async () => [],
    });

    const started = await worker1.startBuild({
      tabId: 19,
      originUrl: JOB_A,
      origin: "https://boards.greenhouse.io",
      kind: "resumeJob",
      request: { key: "greenhouse:acme:11111" },
    });
    expect(started.ok).toBe(true);
    expect(worker1Starts).toBe(1);

    // Session storage now holds the running agentJobId
    const persisted = mem.snapshot();
    const keyA = resumeKey(JOB_A)!;
    expect(persisted[keyA]?.agentJobId).toBe("agent-restart-99");
    expect(persisted[keyA]?.status).toBe("running");

    // Simulate MV3 service worker restart: brand new coordinator reading the same session store
    let worker2Starts = 0;
    const polledIds: string[] = [];
    const saved: Array<{ url: string; name: string; pdf: string }> = [];
    const attached: AttachPayload[] = [];

    const worker2 = createResumeSessionCoordinator({
      store: mem.store,
      sleep: async () => {},
      pollMs: 1,
      startJob: async () => { worker2Starts++; return { job: "should-not-start" }; },
      pollJob: async id => {
        polledIds.push(id);
        return { done: true, reply: { name: "Resume_Recovered.pdf", pdf: PDF_B64, bytes: PDF.length, version: 2 } };
      },
      saveResume: async (url, name, pdf) => {
        saved.push({ url, name, pdf });
        return { ok: true };
      },
      // Tab navigated away while worker was restarting
      getTabUrl: async () => JOB_B,
      attachToTab: async (_tabId, _origin, file) => {
        attached.push(file);
        return [{ label: "Resume/CV", filled: true }];
      },
    });

    const resumed = await worker2.recover();
    expect(resumed).toBe(1);
    await worker2.flush();

    expect(worker2Starts).toBe(0);
    expect(polledIds).toEqual(["agent-restart-99"]);
    expect(saved).toEqual([{ url: JOB_A, name: "Resume_Recovered.pdf", pdf: PDF_B64 }]);
    expect(attached).toEqual([]);
    const statusA = await worker2.getStatus(JOB_A);
    expect(statusA).toMatchObject({
      found: true,
      postingKey: keyA,
      status: "completed",
      name: "Resume_Recovered.pdf",
      version: 2,
      attached: false,
      pendingNotice: true,
    });

    // Unblock worker1's hanging promise cleanly
    releaseFirstPoll();
  });

  test("duplicate startBuild while a build is already running on the same postingKey reuses the active session", async () => {
    let release!: () => void;
    const gate = new Promise<void>(r => { release = r; });
    let starts = 0;

    const coord = createResumeSessionCoordinator({
      sleep: async () => {},
      pollMs: 1,
      startJob: async () => { starts++; return { job: "agent-dedup-1" }; },
      pollJob: async () => {
        await gate;
        return { done: true, reply: { name: "Resume_Dedup.pdf", pdf: PDF_B64, bytes: PDF.length } };
      },
      saveResume: async () => ({ ok: true }),
      getTabUrl: async () => JOB_A,
      attachToTab: async () => [{ label: "Resume/CV", filled: true }],
    });

    const first = await coord.startBuild({
      tabId: 3,
      originUrl: JOB_A,
      origin: "https://boards.greenhouse.io",
      kind: "resume",
      request: { job: { company: "Acme", title: "SWE", description: "Desc" } },
    });
    const second = await coord.startBuild({
      tabId: 3,
      originUrl: JOB_A,
      origin: "https://boards.greenhouse.io",
      kind: "resume",
      request: { job: { company: "Acme", title: "SWE", description: "Desc" } },
    });

    expect(starts).toBe(1);
    expect(first.ok && first.agentJobId).toBe("agent-dedup-1");
    expect(second).toMatchObject({ ok: true, agentJobId: "agent-dedup-1", alreadyRunning: true, status: "running" });

    release();
    await coord.flush();
  });

  test("falls back cleanly to in-memory storage when session storage throws", async () => {
    const brokenStore: ResumeSessionStore = {
      load: async () => { throw new Error("session storage unavailable"); },
      save: async () => { throw new Error("session storage unavailable"); },
    };
    const saved: string[] = [];
    const coord = createResumeSessionCoordinator({
      store: brokenStore,
      sleep: async () => {},
      pollMs: 1,
      startJob: async () => ({ job: "agent-mem-1" }),
      pollJob: async () => ({ done: true, reply: { name: "Resume_Mem.pdf", pdf: PDF_B64, bytes: PDF.length } }),
      saveResume: async url => { saved.push(url); return { ok: true }; },
      getTabUrl: async () => JOB_A,
      attachToTab: async () => [{ label: "Resume/CV", filled: true }],
    });

    const started = await coord.startBuild({
      tabId: 4,
      originUrl: JOB_A,
      origin: "https://boards.greenhouse.io",
      kind: "resume",
      request: { job: { company: "Acme", title: "SWE", description: "Desc" } },
    });
    expect(started.ok).toBe(true);
    await coord.flush();

    expect(saved).toEqual([JOB_A]);
    const status = await coord.getStatus(JOB_A);
    expect(status).toMatchObject({ found: true, status: "completed", name: "Resume_Mem.pdf", attached: true });
  });
});
