// Background worker integration tests for the multi-step flow state machine:
// SPA progression, full-page reload resumption via frameReady, halt conditions,
// stagnation timeout, user Stop, origin changes, and fillLeases coordination.
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { FLOW_STORE_KEY } from "../src/multistep";

type MsgListener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
type UpdatedListener = (tabId: number, info: { status?: string; url?: string }) => void;
type RemovedListener = (tabId: number) => void;

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
let listener: MsgListener | undefined;
let updatedListeners: UpdatedListener[] = [];
let removedListeners: RemovedListener[] = [];
let sessionData: Record<string, unknown> = {};
let sentToTab: Array<{ tabId: number; frameId: number | undefined; msg: Record<string, unknown> }> = [];
let tabResponder: (tabId: number, msg: Record<string, unknown>, frameId?: number) => Promise<unknown> | unknown = () => ({ ok: true });
let bgModule: typeof import("../src/background");

beforeAll(async () => {
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: MsgListener) { listener = cb; } },
      sendNativeMessage(_app: string, _m: Record<string, unknown>, cb: (r: unknown) => void) { cb({ ok: true }); },
      connectNative() { throw new Error("no host"); },
      getURL: (p: string) => `chrome-extension://testmultistepidxxxxxxxxxxxxxxxxxx/${p}`,
      lastError: undefined,
    },
    storage: {
      local: {
        get: async () => ({}),
        set: async () => {},
        remove: async () => {},
      },
      session: {
        get: async (k: string | string[]) => {
          const keys = Array.isArray(k) ? k : [k];
          return Object.fromEntries(keys.filter(x => x in sessionData).map(x => [x, structuredClone(sessionData[x])]));
        },
        set: async (items: Record<string, unknown>) => {
          for (const [k, v] of Object.entries(items)) sessionData[k] = structuredClone(v);
        },
        remove: async (k: string | string[]) => {
          for (const x of Array.isArray(k) ? k : [k]) delete sessionData[x];
        },
      },
    },
    tabs: {
      onUpdated: { addListener(cb: UpdatedListener) { updatedListeners.push(cb); } },
      onRemoved: { addListener(cb: RemovedListener) { removedListeners.push(cb); } },
      query: async () => [{ id: 10, url: "https://acme.wd5.myworkdayjobs.com/apply" }],
      get: async (id: number) => ({ id, url: "https://acme.wd5.myworkdayjobs.com/apply" }),
      sendMessage: async (tabId: number, msg: Record<string, unknown>, opts?: { frameId?: number }) => {
        sentToTab.push({ tabId, frameId: opts?.frameId, msg });
        return await tabResponder(tabId, msg, opts?.frameId);
      },
    },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: { addListener() {} } },
  };
  bgModule = await import("../src/background.ts?multistep-bg");
  bgModule.multiStepConfig.stepWaitMs = 120;
  bgModule.multiStepConfig.resumeDelayMs = 20;
});

afterAll(() => {
  g.chrome = saved.chrome;
  g.browser = saved.browser;
});

beforeEach(async () => {
  sessionData = {};
  sentToTab = [];
  bgModule.multiStepConfig.stepWaitMs = 120;
  bgModule.multiStepConfig.resumeDelayMs = 20;
  await bgModule.flowStore.clearAll();
});

async function sendBg(msg: unknown, sender: object): Promise<unknown> {
  return new Promise((resolve) => {
    const timer = setTimeout(() => resolve({ error: "timeout" }), 2000);
    listener!(msg, sender, r => {
      clearTimeout(timer);
      resolve(r);
    });
  });
}

async function waitFor(pred: () => boolean, timeoutMs = 1500): Promise<void> {
  const start = Date.now();
  while (Date.now() - start < timeoutMs) {
    if (pred()) return;
    await new Promise(r => setTimeout(r, 15));
  }
  throw new Error("waitFor timed out");
}

const workdaySender = (tabId = 10, url = "https://acme.wd5.myworkdayjobs.com/apply") => ({
  tab: { id: tabId, url },
  frameId: 0,
  url,
  origin: "https://acme.wd5.myworkdayjobs.com",
});

describe("background multi-step flow orchestration", () => {
  test("SPA multi-step wizard: fills step 1, clicks Save and Continue, detects step 2, halts on final Submit", async () => {
    const sender = workdaySender(10);
    await sendBg({ type: "frameReady" }, sender);

    let step = 1;
    let fillCount = 0;
    let advanceClicks = 0;

    tabResponder = async (_tabId, msg) => {
      if (msg.type === "fill") {
        fillCount++;
        return { outcomes: [{ filled: true, label: `Field ${step}` }], exit: "done", fields: 2 };
      }
      if (msg.type === "flowEvaluate") {
        if (step === 1) {
          return {
            missedCount: 0,
            fileMissing: false,
            validationError: null,
            authGate: null,
            hasFinalSubmit: false,
            advanceCount: 1,
            advanceLabel: "Save and Continue",
            stepSignature: "https://acme.wd5.myworkdayjobs.com/apply|1/2|2;text:first",
            hasFields: true,
          };
        }
        return {
          missedCount: 0,
          fileMissing: false,
          validationError: null,
          authGate: null,
          hasFinalSubmit: true,
          advanceCount: 0,
          stepSignature: "https://acme.wd5.myworkdayjobs.com/apply|2/2|1;text:confirm",
          hasFields: true,
        };
      }
      if (msg.type === "flowAdvance") {
        advanceClicks++;
        const flowId = String(msg.flowId);
        // Simulate SPA step change right after clicking Save and Continue.
        step = 2;
        setTimeout(() => {
          void sendBg({
            type: "flowStepChanged",
            flowId,
            stepSignature: "https://acme.wd5.myworkdayjobs.com/apply|2/2|1;text:confirm",
          }, sender);
        }, 15);
        return { clicked: true, label: "Save and Continue" };
      }
      return { ok: true };
    };

    const started = await sendBg({ type: "flowStart", portalId: "workday" }, sender) as { ok: boolean };
    expect(started.ok).toBe(true);

    await waitFor(() => sentToTab.some(s => s.msg.type === "flowSync" && s.msg.active === false && s.msg.reason === "final_submit"));

    expect(fillCount).toBe(2);
    expect(advanceClicks).toBe(1);
    expect(await bgModule.flowStore.get(10)).toBeNull();
  });

  test("full-page reload: persists in chrome.storage.session and resumes on frameReady", async () => {
    const sender1 = workdaySender(11, "https://acme.wd5.myworkdayjobs.com/apply/step1");
    await sendBg({ type: "frameReady" }, sender1);

    let step = 1;
    let fillCount = 0;

    tabResponder = async (_tabId, msg) => {
      if (msg.type === "fill") {
        fillCount++;
        return { outcomes: [{ filled: true, label: `Step ${step}` }], exit: "done", fields: 1 };
      }
      if (msg.type === "flowEvaluate") {
        return step === 1
          ? {
            missedCount: 0, fileMissing: false, validationError: null, authGate: null,
            hasFinalSubmit: false, advanceCount: 1, advanceLabel: "Next",
            stepSignature: "step1-sig", hasFields: true,
          }
          : {
            missedCount: 0, fileMissing: false, validationError: null, authGate: null,
            hasFinalSubmit: true, advanceCount: 0,
            stepSignature: "step2-sig", hasFields: true,
          };
      }
      if (msg.type === "flowAdvance") {
        // Simulate full-page navigation closing the message channel, then loading & frameReady on step 2.
        step = 2;
        setTimeout(() => {
          for (const cb of updatedListeners) cb(11, { status: "loading", url: "https://acme.wd5.myworkdayjobs.com/apply/step2" });
          setTimeout(() => {
            void sendBg({ type: "frameReady" }, workdaySender(11, "https://acme.wd5.myworkdayjobs.com/apply/step2"));
          }, 15);
        }, 10);
        throw new Error("The message port closed before a response was received.");
      }
      return { ok: true };
    };

    const started = await sendBg({ type: "flowStart", portalId: "taleo" }, sender1) as { ok: boolean };
    expect(started.ok).toBe(true);

    // Wait until step 1 persisted waiting_transition in chrome.storage.session and step 2 completes.
    await waitFor(() => sentToTab.some(s => s.msg.type === "flowSync" && s.msg.active === false && s.msg.reason === "final_submit"));
    expect(fillCount).toBe(2);
    expect(await bgModule.flowStore.get(11)).toBeNull();
  });

  test("halts without clicking Next on missed required fields", async () => {
    const sender = workdaySender(12);
    await sendBg({ type: "frameReady" }, sender);

    let advanceCalled = false;
    tabResponder = async (_tabId, msg) => {
      if (msg.type === "fill") return { outcomes: [], exit: "done", fields: 2 };
      if (msg.type === "flowEvaluate") {
        return {
          missedCount: 1, fileMissing: false, validationError: null, authGate: null,
          hasFinalSubmit: false, advanceCount: 1, advanceLabel: "Next",
          stepSignature: "sig-missed", hasFields: true,
        };
      }
      if (msg.type === "flowAdvance") { advanceCalled = true; return { clicked: true }; }
      return { ok: true };
    };

    await sendBg({ type: "flowStart", portalId: "workday" }, sender);
    await waitFor(() => sentToTab.some(s => s.msg.type === "flowSync" && s.msg.active === false && s.msg.reason === "missed_fields"));
    expect(advanceCalled).toBe(false);
    expect(await bgModule.flowStore.get(12)).toBeNull();
  });

  test("halts with stagnation notice when signature does not change within timeout", async () => {
    const sender = workdaySender(13);
    await sendBg({ type: "frameReady" }, sender);

    tabResponder = async (_tabId, msg) => {
      if (msg.type === "fill") return { outcomes: [], exit: "done", fields: 1 };
      if (msg.type === "flowEvaluate") {
        return {
          missedCount: 0, fileMissing: false, validationError: null, authGate: null,
          hasFinalSubmit: false, advanceCount: 1, advanceLabel: "Next",
          stepSignature: "unchanged-sig", hasFields: true,
        };
      }
      if (msg.type === "flowAdvance") return { clicked: true, label: "Next" };
      return { ok: true };
    };

    await sendBg({ type: "flowStart", portalId: "workday" }, sender);
    await waitFor(() => sentToTab.some(s => s.msg.type === "flowSync" && s.msg.active === false && s.msg.reason === "stagnation"));
    expect(await bgModule.flowStore.get(13)).toBeNull();
  });

  test("user Stop cancels flow immediately and deletes session store entry", async () => {
    const sender = workdaySender(14);
    await sendBg({ type: "frameReady" }, sender);
    bgModule.multiStepConfig.stepWaitMs = 5_000;

    tabResponder = async (_tabId, msg) => {
      if (msg.type === "fill") return { outcomes: [], exit: "done", fields: 1 };
      if (msg.type === "flowEvaluate") {
        return {
          missedCount: 0, fileMissing: false, validationError: null, authGate: null,
          hasFinalSubmit: false, advanceCount: 1, advanceLabel: "Next",
          stepSignature: "sig-stop", hasFields: true,
        };
      }
      if (msg.type === "flowAdvance") return { clicked: true, label: "Next" };
      return { ok: true };
    };

    await sendBg({ type: "flowStart", portalId: "workday" }, sender);
    await waitFor(() => Boolean((sessionData[FLOW_STORE_KEY] as Record<string, unknown> | undefined)?.["14"]));

    const stopped = await sendBg({ type: "flowStop" }, sender) as { ok: boolean };
    expect(stopped.ok).toBe(true);
    expect(await bgModule.flowStore.get(14)).toBeNull();
    expect((sessionData[FLOW_STORE_KEY] as Record<string, unknown> | undefined)?.["14"]).toBeUndefined();
  });

  test("origin change halts flow and clears session store", async () => {
    const sender = workdaySender(15);
    await sendBg({ type: "frameReady" }, sender);
    bgModule.multiStepConfig.stepWaitMs = 5_000;

    tabResponder = async (_tabId, msg) => {
      if (msg.type === "fill") return { outcomes: [], exit: "done", fields: 1 };
      if (msg.type === "flowEvaluate") {
        return {
          missedCount: 0, fileMissing: false, validationError: null, authGate: null,
          hasFinalSubmit: false, advanceCount: 1, advanceLabel: "Next",
          stepSignature: "sig-origin", hasFields: true,
        };
      }
      if (msg.type === "flowAdvance") return { clicked: true, label: "Next" };
      return { ok: true };
    };

    await sendBg({ type: "flowStart", portalId: "workday" }, sender);
    await waitFor(() => Boolean((sessionData[FLOW_STORE_KEY] as Record<string, unknown> | undefined)?.["15"]));

    for (const cb of updatedListeners) cb(15, { url: "https://other-host.example.com/home" });
    await waitFor(() => sentToTab.some(s => s.msg.type === "flowSync" && s.msg.active === false && s.msg.reason === "origin_changed"));
    expect(await bgModule.flowStore.get(15)).toBeNull();
  });
});
