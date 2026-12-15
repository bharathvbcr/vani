import { afterEach, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { runAbortableTransport, spawnTransport } from "../src/store";
import { draftTransport, requestDraft } from "../src/draft";

const g = globalThis as Record<string, unknown>;
const savedGlobals = {
  chrome: g.chrome,
  browser: g.browser,
  setTimeout: globalThis.setTimeout,
  clearTimeout: globalThis.clearTimeout,
};

interface FakeTimer {
  id: number;
  ms: number;
  fn: () => void;
}

function installFakeTimers() {
  let nextId = 1;
  const active = new Map<number, FakeTimer>();
  globalThis.setTimeout = ((fn: TimerHandler, ms?: number, ...args: unknown[]) => {
    const id = nextId++;
    const callback = typeof fn === "function" ? () => (fn as (...a: unknown[]) => void)(...args) : () => undefined;
    active.set(id, { id, ms: typeof ms === "number" ? ms : 0, fn: callback });
    return id as unknown as ReturnType<typeof setTimeout>;
  }) as typeof setTimeout;
  globalThis.clearTimeout = ((id?: ReturnType<typeof setTimeout>) => {
    active.delete(id as unknown as number);
  }) as typeof clearTimeout;
  return {
    count: () => active.size,
    delays: () => [...active.values()].map(t => t.ms),
    fireAll: () => {
      for (const t of [...active.values()]) {
        if (!active.delete(t.id)) continue;
        t.fn();
      }
    },
  };
}

afterEach(() => {
  globalThis.setTimeout = savedGlobals.setTimeout;
  globalThis.clearTimeout = savedGlobals.clearTimeout;
  g.chrome = savedGlobals.chrome;
  g.browser = savedGlobals.browser;
});

interface FakePort {
  msgL: Array<(m: unknown) => void>;
  discL: Array<() => void>;
  postMessage(m: object): void;
  disconnect(): void;
  onMessage: { addListener(cb: (m: unknown) => void): void };
  onDisconnect: { addListener(cb: () => void): void };
}

function installFakeDraftPort(opts: {
  onPost?: (port: FakePort, msg: object) => void;
  lastError?: { message: string };
} = {}) {
  const state = { disconnected: 0, posted: [] as object[] };
  const port: FakePort = {
    msgL: [],
    discL: [],
    postMessage(m) {
      state.posted.push(m);
      opts.onPost?.(port, m);
    },
    disconnect() {
      state.disconnected++;
    },
    onMessage: { addListener(cb) { port.msgL.push(cb); } },
    onDisconnect: { addListener(cb) { port.discL.push(cb); } },
  };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      connectNative: () => port,
      lastError: opts.lastError,
    },
  };
  return { port, state };
}

describe("runAbortableTransport", () => {
  test("enforces single settlement, clears timer, and runs cleanup once", async () => {
    const timers = installFakeTimers();
    let cleanups = 0;
    let ctlRef: Parameters<Parameters<typeof runAbortableTransport>[1]>[0] | undefined;
    const p = runAbortableTransport(500, ctl => {
      ctlRef = ctl;
      ctl.onCleanup(() => { cleanups++; });
    });
    expect(timers.count()).toBe(1);
    expect(timers.delays()).toEqual([500]);
    ctlRef!.resolve({ ok: true });
    ctlRef!.resolve({ ok: "late" });
    ctlRef!.reject(new Error("late error"));
    expect(await p).toEqual({ ok: true });
    expect(cleanups).toBe(1);
    expect(timers.count()).toBe(0);
    timers.fireAll();
    expect(cleanups).toBe(1);
  });

  test("timeout runs cleanup once and ignores late resolution", async () => {
    const timers = installFakeTimers();
    let cleanups = 0;
    let ctlRef: Parameters<Parameters<typeof runAbortableTransport>[1]>[0] | undefined;
    const p = runAbortableTransport(250, ctl => {
      ctlRef = ctl;
      ctl.onCleanup(() => { cleanups++; });
    });
    expect(timers.count()).toBe(1);
    timers.fireAll();
    await expect(p).rejects.toThrow("timed out");
    expect(cleanups).toBe(1);
    expect(timers.count()).toBe(0);
    ctlRef!.resolve({ late: true });
    expect(cleanups).toBe(1);
  });

  test("synchronous throw in start clears timer, runs cleanup once, and rejects", async () => {
    const timers = installFakeTimers();
    let cleanups = 0;
    const p = runAbortableTransport(500, ctl => {
      ctl.onCleanup(() => { cleanups++; });
      throw new Error("boom");
    });
    await expect(p).rejects.toThrow("boom");
    expect(cleanups).toBe(1);
    expect(timers.count()).toBe(0);
  });
});

describe("spawnTransport shared abortable behavior", () => {
  test("single settlement and timer cleanup on reply, error, and timeout", async () => {
    const timers = installFakeTimers();
    let cbRef: ((r: unknown) => void) | undefined;
    g.browser = undefined;
    g.chrome = {
      runtime: {
        sendNativeMessage(_host: string, _msg: object, cb: (r: unknown) => void) {
          cbRef = cb;
        },
        lastError: undefined,
      },
    };
    const p1 = spawnTransport({ op: "ping" }, 1_000);
    expect(timers.count()).toBe(1);
    cbRef!({ ok: true });
    cbRef!({ ok: "duplicate" });
    expect(await p1).toEqual({ ok: true });
    expect(timers.count()).toBe(0);

    const p2 = spawnTransport({ op: "ping" }, 300);
    expect(timers.count()).toBe(1);
    timers.fireAll();
    await expect(p2).rejects.toThrow("timed out");
    expect(timers.count()).toBe(0);
    cbRef!({ late: true });
  });

  test("synchronous sendNativeMessage throw clears timer and rejects", async () => {
    const timers = installFakeTimers();
    g.browser = undefined;
    g.chrome = {
      runtime: {
        sendNativeMessage() { throw new Error("sendNativeMessage failed"); },
        lastError: undefined,
      },
    };
    const p = spawnTransport({ op: "ping" }, 1_000);
    await expect(p).rejects.toThrow("sendNativeMessage failed");
    expect(timers.count()).toBe(0);
  });
});

describe("draftTransport shared abortable behavior", () => {
  test("disconnects port and clears timer on timeout", async () => {
    const timers = installFakeTimers();
    const { port, state } = installFakeDraftPort();
    const p = draftTransport({ op: "draft" }, 200);
    expect(timers.count()).toBe(1);
    expect(timers.delays()).toEqual([200]);
    timers.fireAll();
    await expect(p).rejects.toThrow("timed out");
    expect(state.disconnected).toBe(1);
    expect(timers.count()).toBe(0);
    // Late message or disconnect after timeout must not double-disconnect or re-settle.
    for (const l of port.msgL) l({ draft: "late" });
    for (const l of port.discL) l();
    expect(state.disconnected).toBe(1);
  });

  test("disconnects port and clears timer on onDisconnect", async () => {
    const timers = installFakeTimers();
    const { state } = installFakeDraftPort({
      lastError: { message: "host crashed" },
      onPost: p => queueMicrotask(() => { for (const l of p.discL) l(); }),
    });
    await expect(draftTransport({ op: "draft" }, 5_000)).rejects.toThrow("host crashed");
    expect(state.disconnected).toBe(1);
    expect(timers.count()).toBe(0);
  });

  test("disconnects port and clears timer when postMessage throws", async () => {
    const timers = installFakeTimers();
    const { state } = installFakeDraftPort({
      onPost: () => { throw new Error("Attempting to use a disconnected port object"); },
    });
    await expect(draftTransport({ op: "draft" }, 5_000)).rejects.toThrow("disconnected port");
    expect(state.disconnected).toBe(1);
    expect(timers.count()).toBe(0);
  });

  test("requestDraft forwards timeoutMs to draftTransport and disconnects port on stall", async () => {
    const timers = installFakeTimers();
    const { state } = installFakeDraftPort();
    const job = { company: "Acme", title: "Engineer", description: "We build distributed systems at scale. ".repeat(4) };
    const promise = requestDraft("Why this company?", job, { timeoutMs: 150 });
    expect(timers.count()).toBe(1);
    expect(timers.delays()).toEqual([150]);
    timers.fireAll();
    const reply = await promise;
    expect(reply.ok).toBe(false);
    if (!reply.ok) expect(reply.code).toBe("timeout");
    expect(state.disconnected).toBe(1);
    expect(timers.count()).toBe(0);
  });
});

describe("background NATIVE_OP_BUDGET_MS vs Swift XPC timeouts and Safari lane wait caps", () => {
  function swiftNumber(relPath: string, pattern: RegExp): number {
    const src = readFileSync(join(import.meta.dir, "..", "..", relPath), "utf8");
    const m = src.match(pattern);
    if (!m?.[1]) throw new Error(`Could not find ${pattern} in ${relPath}`);
    return Number(m[1]);
  }

  test("every long-running extension op budget exceeds its Swift XPC timeout and .jobs covers lane wait + XPC", async () => {
    const sentDelays: Array<{ op: string; ms: number }> = [];
    let listener: ((msg: unknown, sender: unknown, reply: (r: unknown) => void) => boolean | void) | undefined;
    const origSetTimeout = savedGlobals.setTimeout;
    let activeOp = "";
    g.browser = undefined;
    g.chrome = {
      runtime: {
        id: "test-ext",
        getManifest: () => ({ version: "1.0.0" }),
        onMessage: { addListener(fn: typeof listener) { listener = fn; } },
        sendNativeMessage(_host: string, msg: object, cb: (r: unknown) => void) {
          activeOp = String((msg as { op?: unknown }).op ?? "");
          if (activeOp === "ping") {
            cb({ ok: true, protocol: 1 });
            return;
          }
          if (activeOp === "get") {
            cb({ bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } }, rev: 1 });
            return;
          }
          if (activeOp === "contacts") {
            cb({ code: "unsupported", jarvis_owns_contacts: false });
            return;
          }
          cb({ ok: true, job: "j1", pending: true });
        },
        connectNative() { throw new Error("no port"); },
        lastError: undefined,
      },
      storage: { local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined }, session: undefined },
      tabs: { onUpdated: { addListener() {} }, onRemoved: { addListener() {} }, query: async () => [], get: async (id: number) => ({ id }), sendMessage: async () => undefined },
      action: undefined,
      scripting: { executeScript: async () => [] },
      commands: { onCommand: { addListener() {} } },
    };

    const bg = await import("../src/background.ts?budget-check");
    const budgets = bg.NATIVE_OP_BUDGET_MS;

    const xpcShortSec = swiftNumber("macos/Sources/VaniApplyKit/Agent.swift", /callTimeout:\s*TimeInterval\s*=\s*(\d+)/);
    const xpcJobSec = swiftNumber("macos/Sources/VaniApplyKit/Agent.swift", /jobCallTimeout:\s*TimeInterval\s*=\s*(\d+)/);
    const ingestBaseSec = swiftNumber("macos/Sources/VaniApplyKit/JobIngest.swift", /ingestTimeout:\s*TimeInterval\s*=\s*(\d+)/);
    const xpcIngestSec = ingestBaseSec + 5; // XPCAgentClient.ingestCallTimeout = JobsClient.ingestTimeout + 5
    const xpcSimilarSec = swiftNumber("macos/Sources/VaniApplyKit/SimilarLabels.swift", /xpcCallSeconds:\s*TimeInterval\s*=\s*(\d+)/);
    const contactsShortSec = swiftNumber("macos/Sources/VaniApplyKit/Contacts.swift", /shortTimeout:\s*TimeInterval\s*=\s*(\d+)/);
    const contactsChooseSec = swiftNumber("macos/Sources/VaniApplyKit/Contacts.swift", /chooseTimeout:\s*TimeInterval\s*=\s*(\d+)/);
    const xpcContactsShortSec = contactsShortSec + 5;
    const xpcContactsChooseSec = contactsChooseSec + 5;
    const safariJobsWaitSec = swiftNumber("macos/Sources/VaniApplyKit/NativeLanes.swift", /defaultMaxWaits:[\s\S]*?\.jobs:\s*(\d+)/);

    expect(safariJobsWaitSec).toBeLessThanOrEqual(4);
    expect(budgets.default).toBeGreaterThan(xpcShortSec * 1_000);
    expect(budgets.jobStart).toBe(15_000);
    expect(budgets.jobResult).toBe(15_000);
    expect(budgets.jobStart).toBeGreaterThan((xpcJobSec + safariJobsWaitSec) * 1_000);
    expect(budgets.jobResult).toBeGreaterThan((xpcJobSec + safariJobsWaitSec) * 1_000);
    expect(budgets.jobsIngest).toBeGreaterThan(xpcIngestSec * 1_000);
    expect(budgets.similar).toBeGreaterThan(xpcSimilarSec * 1_000);
    expect(budgets.contactsShort).toBeGreaterThan(xpcContactsShortSec * 1_000);
    expect(budgets.contactsChoose).toBeGreaterThan(xpcContactsChooseSec * 1_000);

    // Verify jobStart and jobPoll actually dispatch with the 15 s budget.
    const ask = (msg: unknown) =>
      new Promise<unknown>(resolve => {
        listener!(msg, { id: "test-ext", tab: { id: 1, url: "https://boards.greenhouse.io/acme/jobs/1" }, frameId: 0, url: "https://boards.greenhouse.io/acme/jobs/1" }, resolve);
      });

    globalThis.setTimeout = ((fn: TimerHandler, ms?: number, ...args: unknown[]) => {
      if (typeof ms === "number") sentDelays.push({ op: activeOp || "pending", ms });
      return origSetTimeout(fn, ms, ...args);
    }) as typeof setTimeout;
    let startReply: unknown;
    let pollReply: unknown;
    try {
      startReply = await ask({ type: "jobStart", kind: "resume", request: { job: "https://boards.greenhouse.io/acme/jobs/1" } });
      pollReply = await ask({ type: "jobPoll", job: "j1" });
    } finally {
      globalThis.setTimeout = origSetTimeout;
    }
    expect(startReply).toEqual({ ok: true, job: "j1", pending: true });
    expect(pollReply).toEqual({ ok: true, job: "j1", pending: true });
    expect(sentDelays.filter(d => d.ms === 15_000).length).toBeGreaterThanOrEqual(2);
  });
});
