import { describe, expect, test } from "bun:test";
import {
  type CheckConfirmReply,
  type FanOut,
} from "../src/frames";
import {
  type ConfirmationBaseline,
  MAX_BASELINE_COUNT,
  MAX_BASELINE_ENTRIES,
  SUBMIT_LOADING_CAP_MS,
  SUBMIT_PENDING_TTL_MS,
  SUBMIT_REDIRECT_WAIT_MS,
  type ToContent,
  checkSender,
  checkToBackground,
  checkToContent,
  sanitizeBaseline,
} from "../src/messages";
import type { SessionMapBacking } from "../src/sessionstore";
import {
  type FrameEntryLike,
  type SubmitCoordinatorDeps,
  type SubmitStateRecord,
  type TabLike,
  createSubmitCoordinator,
  sanitizeSubmitStateRecord,
} from "../src/submitcoordinator";

function memStore(): SessionMapBacking<SubmitStateRecord> & { data: Record<string, unknown> } {
  const data: Record<string, unknown> = {};
  return {
    data,
    async get(key) {
      return key in data ? { [key]: structuredClone(data[key]) } : {};
    },
    async set(items) {
      for (const [k, v] of Object.entries(items)) data[k] = structuredClone(v);
    },
    async remove(key) {
      delete data[key];
    },
  };
}

function makeHarness(overrides: Partial<SubmitCoordinatorDeps> = {}) {
  let clock = 1_000_000;
  const store = memStore();
  const dispatched: Array<{ tabId: number; timeoutMs: number }> = [];
  const checks: Array<{ tabId: number; msg: ToContent; opts: { frames: number[]; frameId?: number; origin?: string; timeoutMs: number } }> = [];
  const notified: Array<{ tabId: number; urls: Array<string | undefined> }> = [];
  let tabState: TabLike = { id: 7, url: "https://boards.greenhouse.io/acme/jobs/123", status: "complete" };
  let frameEntries: FrameEntryLike[] = [
    { frameId: 0, origin: "https://boards.greenhouse.io", url: "https://boards.greenhouse.io/acme/jobs/123" },
  ];
  let checkImpl: (tabId: number, msg: ToContent, opts: { frames: number[]; frameId?: number; origin?: string; timeoutMs: number }) => Promise<FanOut<CheckConfirmReply>> =
    async () => ({ answered: [], failed: [] });
  let dispatchImpl: (tabId: number, timeoutMs: number) => Promise<FanOut<{ sent?: boolean; code?: string; detail?: string; error?: string }>> =
    async () => ({ answered: [], failed: [] });

  const coordinator = createSubmitCoordinator({
    now: () => clock,
    store,
    navWaitMs: overrides.navWaitMs ?? 80,
    loadingCapMs: overrides.loadingCapMs ?? 300,
    ttlMs: overrides.ttlMs ?? 600,
    dispatchSubmit: async (tabId, timeoutMs) => {
      dispatched.push({ tabId, timeoutMs });
      return dispatchImpl(tabId, timeoutMs);
    },
    queryCheckConfirm: async (tabId, msg, opts) => {
      checks.push({ tabId, msg, opts });
      return checkImpl(tabId, msg, opts);
    },
    listFrames: async (_tabId, origin) =>
      frameEntries.filter(f => !origin || f.origin === origin).map(f => f.frameId),
    listFrameEntries: async () => frameEntries,
    getTab: async () => tabState,
    notifyAppliedAfterConfirm: async (tabId, urls) => {
      notified.push({ tabId, urls });
    },
    ...overrides,
  });

  return {
    coordinator,
    store,
    dispatched,
    checks,
    notified,
    advance(ms: number) { clock += ms; },
    now: () => clock,
    setTab(t: TabLike) { tabState = t; },
    setFrames(f: FrameEntryLike[]) { frameEntries = f; },
    setDispatch(fn: typeof dispatchImpl) { dispatchImpl = fn; },
    setCheck(fn: typeof checkImpl) { checkImpl = fn; },
  };
}

const flush = async (ms = 20): Promise<void> => { await new Promise(r => setTimeout(r, ms)); };

describe("SubmitCoordinator state machine", () => {
  test("overlapping submitPage calls attach to the active attempt without a second fan-out", async () => {
    const h = makeHarness();
    let releaseDispatch!: (v: FanOut<{ sent?: boolean; code?: string }>) => void;
    h.setDispatch(() => new Promise(r => { releaseDispatch = r; }));

    const p1 = h.coordinator.submitPage(7);
    await flush(10);
    // Content script begins clicking
    const begin = await h.coordinator.submitBegin(7, {
      url: "https://boards.greenhouse.io/acme/jobs/123",
      tabURL: "https://boards.greenhouse.io/acme/jobs/123",
      frameId: 0,
      origin: "https://boards.greenhouse.io",
      startHref: "https://boards.greenhouse.io/acme/jobs/123",
      baseline: { "thank you for your application": 1 },
    });
    expect(begin.ok).toBe(true);
    if (!begin.ok) throw new Error("expected ok");

    // Second concurrent submitPage attaches to the same attempt instead of fanning out again.
    const p2 = h.coordinator.submitPage(7);
    await flush(10);
    expect(h.dispatched).toHaveLength(1);

    // Content script confirms the attempt.
    const conf = await h.coordinator.submitConfirm(7, {
      attemptId: begin.attemptId,
      frameId: 0,
      url: "https://boards.greenhouse.io/acme/jobs/123/confirmation",
    });
    expect(conf).toEqual({ ok: true });

    releaseDispatch({ answered: [{ frameId: 0, reply: { sent: true } }], failed: [] });
    const [r1, r2] = await Promise.all([p1, p2]);
    expect(r1).toEqual({ sent: true });
    expect(r2).toEqual({ sent: true });
    expect(h.notified).toHaveLength(1);
    expect(await h.coordinator.get(7)).toBeNull();
  });

  test("rejects invalid transitions: mismatched attemptId, wrong frameId, and duplicate submitBegin", async () => {
    const h = makeHarness();
    const b1 = await h.coordinator.submitBegin(7, {
      url: "https://boards.greenhouse.io/acme/jobs/123",
      frameId: 2,
      origin: "https://boards.greenhouse.io",
    });
    expect(b1.ok).toBe(true);
    if (!b1.ok) throw new Error("expected ok");

    // Duplicate submitBegin while clicking is rejected with pending.
    const b2 = await h.coordinator.submitBegin(7, {
      url: "https://boards.greenhouse.io/acme/jobs/123",
      frameId: 2,
    });
    expect(b2.ok).toBe(false);
    if (!b2.ok) expect(b2.code).toBe("pending");

    // Wrong attemptId cannot confirm or mark unconfirmed.
    expect(await h.coordinator.submitConfirm(7, { attemptId: "wrong-id", frameId: 2 })).toEqual({ ok: false });
    expect(await h.coordinator.submitUnconfirmed(7, { attemptId: "wrong-id", frameId: 2 })).toEqual({ ok: false });

    // Wrong frameId cannot confirm or abort-clear.
    expect(await h.coordinator.submitConfirm(7, { attemptId: b1.attemptId, frameId: 99 })).toEqual({ ok: false });
    expect(await h.coordinator.submitClear(7, { abort: true, attemptId: b1.attemptId, frameId: 99 })).toEqual({ ok: false });

    // Matching frameId + attemptId can abort-clear cleanly.
    expect(await h.coordinator.submitClear(7, { abort: true, attemptId: b1.attemptId, frameId: 2 })).toEqual({ ok: true });
    expect(await h.coordinator.get(7)).toBeNull();
  });

  test("scoped frameReady ignores unrelated third-party iframes and suppresses wakeups while tab is loading", async () => {
    const h = makeHarness({ navWaitMs: 500, loadingCapMs: 1_000, ttlMs: 2_000 });
    h.setDispatch(async () => ({ answered: [], failed: [{ frameId: 0, error: "channel closed" }] }));

    // Start submitPage and transition into awaiting_navigation via submitBegin during dispatch.
    let attemptId = "";
    h.setDispatch(async () => {
      const b = await h.coordinator.submitBegin(7, {
        url: "https://boards.greenhouse.io/acme/jobs/123",
        tabURL: "https://company.example/careers",
        frameId: 4,
        origin: "https://boards.greenhouse.io",
        startHref: "https://boards.greenhouse.io/acme/jobs/123",
      });
      if (b.ok) attemptId = b.attemptId;
      return { answered: [], failed: [{ frameId: 4, error: "channel closed" }] };
    });

    const p = h.coordinator.submitPage(7);
    await flush(15);
    expect((await h.coordinator.get(7))?.phase).toBe("awaiting_navigation");

    // Unrelated third-party analytics/ad iframe -> ignored.
    await h.coordinator.onFrameReady(7, {
      frameId: 99,
      origin: "https://ads.thirdparty.example",
      url: "https://ads.thirdparty.example/pixel",
    });
    await flush(10);
    expect(h.checks).toHaveLength(0);
    expect((await h.coordinator.get(7))?.phase).toBe("awaiting_navigation");

    // Tab is loading (reported via getTab even if tabLoading set was cold) -> matching frameReady suppressed.
    h.setTab({ id: 7, url: "https://company.example/careers", status: "loading" });
    await h.coordinator.onFrameReady(7, {
      frameId: 4,
      origin: "https://boards.greenhouse.io",
      url: "https://boards.greenhouse.io/acme/jobs/123/confirmation",
    });
    await flush(10);
    expect(h.checks).toHaveLength(0);

    // Tab finishes loading -> checkConfirm runs and confirms.
    h.setTab({ id: 7, url: "https://company.example/careers", status: "complete" });
    h.setCheck(async (_tabId, msg) => ({
      answered: [{ frameId: 4, reply: { confirmed: true, attemptId: msg.type === "checkConfirm" ? msg.attemptId : undefined } }],
      failed: [],
    }));
    await h.coordinator.onTabUpdated(7, { status: "complete" });
    expect(await p).toEqual({ sent: true });
    expect(h.checks.length).toBeGreaterThanOrEqual(1);
    expect(h.checks[0]!.msg).toMatchObject({ type: "checkConfirm", attemptId });
  });

  test("extends awaiting_navigation deadline while tab is loading up to hard cap, then marks unconfirmed", async () => {
    const h = makeHarness({ navWaitMs: 30, loadingCapMs: 120, ttlMs: 500 });
    h.setDispatch(async () => {
      await h.coordinator.submitBegin(7, {
        url: "https://boards.greenhouse.io/acme/jobs/123",
        frameId: 0,
        origin: "https://boards.greenhouse.io",
      });
      return { answered: [], failed: [{ frameId: 0, error: "navigating" }] };
    });

    const p = h.coordinator.submitPage(7);
    await flush(10);

    // Tab enters loading and stays loading past navWaitMs (30ms).
    h.setTab({ id: 7, url: "https://boards.greenhouse.io/acme/jobs/123", status: "loading" });
    await h.coordinator.onTabUpdated(7, { status: "loading" });
    h.advance(40);
    await flush(45);

    // Still awaiting_navigation (not unconfirmed yet because loadingCapMs=120 has not elapsed).
    const mid = await h.coordinator.get(7);
    expect(mid?.phase).toBe("awaiting_navigation");
    expect(h.checks).toHaveLength(0);

    // Advance past loadingCapMs -> deadline triggers checkConfirm -> unconfirmed.
    h.advance(100);
    const outcome = await p;
    expect(outcome.sent).toBe(false);
    expect(outcome.code).toBe("unconfirmed");
    expect((await h.coordinator.get(7))?.phase).toBe("unconfirmed");
  });

  test("worker-restart simulation: clears in-memory maps mid-redirect, resumes at 20s with baselined checkConfirm, and resolves { sent: true }", async () => {
    const baseline: ConfirmationBaseline = { "thank you for your application": 1 };
    const startHref = "https://boards.greenhouse.io/acme/jobs/123";
    const h = makeHarness({
      navWaitMs: SUBMIT_REDIRECT_WAIT_MS,
      loadingCapMs: SUBMIT_LOADING_CAP_MS,
      ttlMs: SUBMIT_PENDING_TTL_MS,
    });

    let attemptId = "";
    h.setDispatch(async () => {
      const b = await h.coordinator.submitBegin(7, {
        url: startHref,
        tabURL: startHref,
        frameId: 0,
        origin: "https://boards.greenhouse.io",
        startHref,
        baseline,
      });
      if (b.ok) attemptId = b.attemptId;
      return { answered: [], failed: [{ frameId: 0, error: "navigating" }] };
    });

    // Begin submit and enter loading.
    const initialPromise = h.coordinator.submitPage(7);
    await flush(15);
    h.setTab({ id: 7, url: startHref, status: "loading" });
    await h.coordinator.onTabUpdated(7, { status: "loading" });
    expect((await h.coordinator.get(7))?.phase).toBe("awaiting_navigation");

    // Simulate MV3 service worker suspension & restart mid-redirect.
    h.coordinator.resetInMemoryState();
    void initialPromise; // original caller was in pre-restart worker memory

    // 20 seconds elapse (well past old 10s wait / 15s TTL, within 45s cap / 60s expiry).
    h.advance(20_000);

    // Reloaded coordinator sees persisted state from chrome.storage.session.
    const persisted = await h.coordinator.get(7);
    expect(persisted?.phase).toBe("awaiting_navigation");
    expect(persisted?.attemptId).toBe(attemptId);
    expect(persisted?.startHref).toBe(startHref);
    expect(persisted?.baseline).toEqual(baseline);

    // A reopened popup (or caller) attaches via submitStatus(wait: true).
    const waiterPromise = h.coordinator.submitStatus(7, { wait: true, attemptId });

    // Page finishes redirecting at 20s.
    h.setTab({ id: 7, url: "https://boards.greenhouse.io/acme/jobs/123/confirmation", status: "complete" });
    h.setCheck(async (_tabId, msg) => {
      expect(msg.type).toBe("checkConfirm");
      if (msg.type === "checkConfirm") {
        expect(msg.attemptId).toBe(attemptId);
        expect(msg.startHref).toBe(startHref);
        expect(msg.baseline).toEqual(baseline);
      }
      return { answered: [{ frameId: 0, reply: { confirmed: true, attemptId } }], failed: [] };
    });

    await h.coordinator.onTabUpdated(7, { status: "complete" });
    expect(await waiterPromise).toEqual({ sent: true });
    expect(h.checks).toHaveLength(1);
    expect(h.notified).toHaveLength(1);
    expect(await h.coordinator.get(7)).toBeNull();
  });

  test("onTabRemoved resolves in-flight callers without leaving orphaned promises or records", async () => {
    const h = makeHarness({ navWaitMs: 500, loadingCapMs: 1_000, ttlMs: 2_000 });
    h.setDispatch(async () => {
      await h.coordinator.submitBegin(7, { url: "https://boards.greenhouse.io/acme/jobs/123", frameId: 0 });
      return { answered: [], failed: [{ frameId: 0, error: "navigating" }] };
    });

    const p = h.coordinator.submitPage(7);
    await flush(15);
    await h.coordinator.onTabRemoved(7);
    const out = await p;
    expect(out.sent).toBe(false);
    expect(out.error).toContain("closed");
    expect(await h.coordinator.get(7)).toBeNull();
  });
});

describe("baseline & session-store sanitization", () => {
  const NOW = 1_000_000;

  test("sanitizeBaseline accepts valid static phrase counts and rejects PII, non-integers, oversized maps, and wrong types", () => {
    expect(sanitizeBaseline({ "thank you for your application": 1, "application has been received": 2 })).toEqual({
      "thank you for your application": 1,
      "application has been received": 2,
    });
    expect(sanitizeBaseline({})).toEqual({});

    // Rejects arbitrary text / PII keys that are not confirmation phrases.
    expect(sanitizeBaseline({ "jane.doe@example.com": 1 })).toBeNull();
    expect(sanitizeBaseline({ "submit application": 1 })).toBeNull();

    // Rejects negative, zero, NaN, float, or oversized counts.
    expect(sanitizeBaseline({ "thank you for your application": 0 })).toBeNull();
    expect(sanitizeBaseline({ "thank you for your application": -1 })).toBeNull();
    expect(sanitizeBaseline({ "thank you for your application": 1.5 })).toBeNull();
    expect(sanitizeBaseline({ "thank you for your application": MAX_BASELINE_COUNT + 1 })).toBeNull();

    // Rejects arrays, primitives, and oversized entry counts.
    expect(sanitizeBaseline([])).toBeNull();
    expect(sanitizeBaseline("thank you")).toBeNull();
    const tooMany: Record<string, number> = {};
    for (let i = 0; i <= MAX_BASELINE_ENTRIES; i++) tooMany[`thank you for your application ${i}`] = 1;
    expect(sanitizeBaseline(tooMany)).toBeNull();
  });

  test("sanitizeSubmitStateRecord rejects expired records, invalid phases, malformed baselines, and strips unknown fields", () => {
    const valid = {
      phase: "awaiting_navigation",
      attemptId: "att-123",
      startedAt: NOW - 5_000,
      phaseDeadline: NOW + 10_000,
      expiresAt: NOW + 55_000,
      url: "https://boards.greenhouse.io/acme/jobs/123",
      tabURL: "https://boards.greenhouse.io/acme/jobs/123",
      frameId: 0,
      origin: "https://boards.greenhouse.io",
      startHref: "https://boards.greenhouse.io/acme/jobs/123",
      baseline: { "thank you for your application": 1 },
      extraSecret: "should-be-stripped",
    };

    const cleaned = sanitizeSubmitStateRecord(valid, NOW);
    expect(cleaned).not.toBeNull();
    expect((cleaned as unknown as Record<string, unknown>).extraSecret).toBeUndefined();

    // Expired record rejected.
    expect(sanitizeSubmitStateRecord({ ...valid, expiresAt: NOW - 1 }, NOW)).toBeNull();
    // Over-TTL record rejected.
    expect(sanitizeSubmitStateRecord({ ...valid, expiresAt: NOW + SUBMIT_PENDING_TTL_MS + 10_000 }, NOW)).toBeNull();
    // Unknown phase rejected.
    expect(sanitizeSubmitStateRecord({ ...valid, phase: "hacked" }, NOW)).toBeNull();
    // Malformed baseline rejected.
    expect(sanitizeSubmitStateRecord({ ...valid, baseline: { "my ssn 123-45-6789": 1 } }, NOW)).toBeNull();
    // Non-http URL rejected.
    expect(sanitizeSubmitStateRecord({ ...valid, startHref: "javascript:alert(1)" }, NOW)).toBeNull();
  });

  test("message validators reject malformed baseline and cross-origin startHref on submitBegin and checkConfirm", () => {
    const okBg = checkToBackground({
      type: "submitBegin",
      url: "https://boards.greenhouse.io/acme/jobs/123",
      startHref: "https://boards.greenhouse.io/acme/jobs/123",
      baseline: { "thank you for your application": 1 },
    });
    expect("error" in okBg).toBe(false);

    // Malformed baseline rejected by TO_BACKGROUND and TO_CONTENT.
    const badBg = checkToBackground({
      type: "submitBegin",
      url: "https://boards.greenhouse.io/acme/jobs/123",
      baseline: { "arbitrary pii text": 1 },
    });
    expect("error" in badBg).toBe(true);
    const badContent = checkToContent({
      type: "checkConfirm",
      attemptId: "att-1",
      baseline: { "thank you for your application": -5 },
    });
    expect("error" in badContent).toBe(true);

    // Cross-origin startHref rejected by checkSender.
    const res = checkToBackground({
      type: "submitBegin",
      url: "https://boards.greenhouse.io/acme/jobs/123",
      startHref: "https://evil.example/phish",
    });
    expect("error" in res).toBe(false);
    if (!("error" in res)) {
      expect(checkSender(res.msg, {
        kind: "topFrame",
        tabId: 7,
        frameId: 0,
        url: "https://boards.greenhouse.io/acme/jobs/123",
        tabURL: "https://boards.greenhouse.io/acme/jobs/123",
        origin: "https://boards.greenhouse.io",
        hosts: ["boards.greenhouse.io"],
      })).not.toBeNull();
    }
  });
});
