// Isolated background worker tests verifying resume and draft Jarvis PII scrubbing
// at the background message trust boundary without polluting background.test.ts state.
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
const EXT = "chrome-extension://testextensionidxxxxxxxxxxxxxxxx/";
let local: Record<string, unknown> = {};
const nativeSent: Record<string, unknown>[] = [];
let bankAnswers: Record<string, unknown> = {};
let nativeReply: ((m: Record<string, unknown>) => unknown) | undefined;
let rev = 100;

beforeAll(async () => {
  const on = { addListener() {} };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendNativeMessage(_app: string, m: Record<string, unknown>, cb: (r: unknown) => void) {
        nativeSent.push(m);
        const runtime = (g.chrome as { runtime: { lastError?: { message: string } | undefined } }).runtime;
        runtime.lastError = undefined;
        if (m.op === "ping") {
          queueMicrotask(() => cb({ ok: true, protocol: 1, rev }));
          return;
        }
        if (m.op === "get") {
          queueMicrotask(() => cb({ rev, bank: { version: 1, answers: bankAnswers, settings: { captureSelfId: false, disabledHosts: [] } } }));
          return;
        }
        queueMicrotask(() => cb(nativeReply ? nativeReply(m) : { error: "unexpected op" }));
      },
      connectNative() { throw new Error("no host"); },
      getURL: (p: string) => EXT + p,
      lastError: undefined,
    },
    storage: {
      local: {
        get: async (k: string | string[]) => Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in local).map(x => [x, local[x]])),
        set: async (items: Record<string, unknown>) => { local = { ...local, ...items }; },
        remove: async (k: string | string[]) => { for (const x of Array.isArray(k) ? k : [k]) delete local[x]; },
      },
      session: undefined,
    },
    tabs: {
      onUpdated: { addListener() {} },
      onRemoved: { addListener() {} },
      query: async () => [],
      get: async () => { throw new Error("No tab"); },
      sendMessage: async () => undefined,
    },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: on },
  };
  await import("../src/background.ts?privacy-boundary");
});

afterAll(() => {
  g.chrome = saved.chrome;
  g.browser = saved.browser;
});

beforeEach(async () => {
  local = {};
  bankAnswers = {};
  nativeSent.length = 0;
  nativeReply = undefined;
  rev++;
  await ask({ type: "getBank", fresh: true }, {});
  nativeSent.length = 0;
});

const content = { tab: { id: 3 }, frameId: 0, url: "https://a.example/" };

async function ask(msg: unknown, sender: object = content): Promise<unknown> {
  return new Promise(resolve => {
    listener!(msg, sender, r => resolve(r));
  });
}

describe("background privacy boundary (resume & draft)", () => {
  test("jobStart(resume) enforces bank and Jarvis scrubbing at the background boundary", async () => {
    bankAnswers = {
      "street address": {
        key: "street address",
        labels: ["Street Address"],
        kind: "text",
        value: ["742 Evergreen Terrace"],
        sensitivity: "standard",
        signatures: [],
        uses: 1,
        fills: 1,
        updatedAt: "2026-01-01T00:00:00Z",
      },
    };
    rev++;
    await ask({ type: "getBank", fresh: true }, {});
    nativeSent.length = 0;

    nativeReply = m => {
      if (m.op === "contacts") {
        const req = m.request as { op?: string; key?: string } | undefined;
        if (req?.op === "get") {
          if (req.key === "given_name") return { text: "Zqjarvisgiven" };
          if (req.key === "linkedin") return { text: "https://linkedin.com/in/zqjarvislink" };
          return { status: "missing" };
        }
      }
      return { job: "j2" };
    };

    const request = {
      job: {
        company: "Acme for Zqjarvisgiven",
        title: "Staff Engineer",
        description: [
          "Build distributed Go services.",
          "Signed in as Zqjarvisgiven.",
          "Address: 742 Evergreen Terrace.",
          "Profile: https://linkedin.com/in/zqjarvislink",
        ].join("\n"),
      },
    };
    const r = await ask({ type: "jobStart", kind: "resume", request }, content);
    expect(r).toEqual({ job: "j2" });
    const started = nativeSent.find(m => m.op === "jobStart") as { op: string; kind: string; request: { job: { company: string; title: string; description: string } } } | undefined;
    expect(started).toBeDefined();
    expect(started!.kind).toBe("resume");
    expect(started!.request.job.company).toBe("");
    expect(started!.request.job.title).toBe("Staff Engineer");
    expect(started!.request.job.description).toBe("Build distributed Go services.");
  });

  test("draft and jobStart(resume) fail closed when Jarvis contacts are unreachable", async () => {
    nativeReply = m => {
      if (m.op === "contacts") return { error: "jarvis serve did not answer", code: "jarvis_unavailable" };
      return { job: "should-not-run" };
    };

    const jr = await ask({ type: "jobStart", kind: "resume", request: { job: { company: "Acme", title: "Eng", description: "Build systems." } } }, content);
    expect(jr).toMatchObject({ code: "unavailable" });
    expect(nativeSent.some(m => m.op === "jobStart")).toBe(false);

    const dr = await ask({ type: "draft", question: "Why Acme?", job: { company: "Acme", title: "Eng", description: "Build distributed systems in Go for cloud infrastructure." } }, content);
    expect(dr).toMatchObject({ ok: false, code: "unavailable" });
  });

  test("draft refuses questions containing Jarvis-only identifying words before leaving the browser", async () => {
    nativeReply = m => {
      if (m.op === "contacts") {
        const req = m.request as { op?: string; key?: string } | undefined;
        if (req?.op === "get") {
          if (req.key === "given_name") return { text: "Zqjarvisgiven" };
          return { status: "missing" };
        }
      }
      return { error: "should not reach host" };
    };

    const dr = await ask({ type: "draft", question: "Why Acme, Zqjarvisgiven?", job: { company: "Acme", title: "Eng", description: "Build distributed systems in Go for cloud infrastructure." } }, content);
    expect(dr).toMatchObject({ ok: false, code: "bad_request" });
    expect(nativeSent.some(m => m.op === "draft")).toBe(false);
  });

  test("jobStart(resume) succeeds with bank-only scrubbing when Jarvis is absent", async () => {
    bankAnswers = {
      "first name": {
        key: "first name",
        labels: ["First Name"],
        kind: "text",
        value: ["Zqbankonly"],
        sensitivity: "standard",
        signatures: [],
        uses: 1,
        fills: 1,
        updatedAt: "2026-01-01T00:00:00Z",
      },
    };
    rev++;
    await ask({ type: "getBank", fresh: true }, {});
    nativeSent.length = 0;

    nativeReply = m => {
      if (m.op === "contacts") return { code: "unsupported", jarvis_owns_contacts: false };
      return { job: "j3" };
    };

    const r = await ask({
      type: "jobStart",
      kind: "resume",
      request: {
        job: {
          company: "Acme",
          title: "Engineer",
          description: "Build distributed systems.\nWelcome Zqbankonly.",
        },
      },
    }, content);
    expect(r).toEqual({ job: "j3" });
    const started = nativeSent.find(m => m.op === "jobStart") as { request: { job: { description: string } } } | undefined;
    expect(started?.request.job.description).toBe("Build distributed systems.");
  });
});
