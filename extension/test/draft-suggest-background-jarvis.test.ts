// Isolated background worker tests verifying Draft and Suggest Jarvis containment
// at the message trust boundary (both `draft` and `jobStart`).
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
const EXT = "chrome-extension://testextensionidxxxxxxxxxxxxxxxx/";
let local: Record<string, unknown> = {};
const nativeSent: object[] = [];
const draftSent: object[] = [];
let nativeReply: ((m: Record<string, unknown>) => unknown) | undefined;
let draftReply: ((m: Record<string, unknown>) => unknown) | undefined;

beforeAll(async () => {
  const on = { addListener() {} };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendNativeMessage(_app: string, m: Record<string, unknown>, cb: (r: unknown) => void) {
        const runtime = (g.chrome as { runtime: { lastError?: { message: string } | undefined } }).runtime;
        if (m.op === "draft") {
          draftSent.push(m);
          if (draftReply) {
            runtime.lastError = undefined;
            cb(draftReply(m));
            return;
          }
        }
        nativeSent.push(m);
        if (nativeReply) {
          runtime.lastError = undefined;
          cb(nativeReply(m));
          return;
        }
        runtime.lastError = { message: "host not found" };
        cb(undefined);
        runtime.lastError = undefined;
      },
      connectNative(_app: string) {
        const msgListeners: Array<(r: unknown) => void> = [];
        const discListeners: Array<() => void> = [];
        return {
          onMessage: { addListener(cb: (r: unknown) => void) { msgListeners.push(cb); } },
          onDisconnect: { addListener(cb: () => void) { discListeners.push(cb); } },
          postMessage(m: Record<string, unknown>) {
            if (m.op === "draft") {
              draftSent.push(m);
              queueMicrotask(() => {
                if (draftReply) {
                  const reply = draftReply(m);
                  for (const cb of msgListeners) cb(reply);
                } else {
                  for (const cb of discListeners) cb();
                }
              });
              return;
            }
            nativeSent.push(m);
            queueMicrotask(() => {
              if (nativeReply) {
                const reply = nativeReply(m);
                for (const cb of msgListeners) cb(reply);
              } else {
                for (const cb of discListeners) cb();
              }
            });
          },
          disconnect() {},
        };
      },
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
  await import("../src/background.ts?draft-suggest-jarvis");
});

afterAll(() => {
  g.chrome = saved.chrome;
  g.browser = saved.browser;
});

beforeEach(() => {
  local = {};
  nativeSent.length = 0;
  draftSent.length = 0;
  nativeReply = undefined;
  draftReply = undefined;
});

async function ask(msg: unknown, sender: object = { tab: { id: 3 }, frameId: 0, url: "https://boards.greenhouse.io/acme/jobs/1" }): Promise<unknown> {
  return new Promise(resolve => {
    listener!(msg, sender, r => resolve(r));
  });
}

const JARVIS_VALUES: Record<string, string> = {
  given_name: "Zqjarvisgiven",
  family_name: "Zqjarvisfamily",
  email: "zqjarvis@example.invalid",
  github: "zqjarvishandle",
};

describe("background trust boundary: Jarvis containment for draft and jobStart", () => {
  test("direct draft scrubs Jarvis-only names/handles via contacts.get (never contacts.list) and refuses identifying questions", async () => {
    nativeReply = m => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "get") {
        return { bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } }, rev: 1 };
      }
      if (m.op === "contacts") {
        const req = m.request as { op?: string; key?: string };
        expect(req.op).toBe("get");
        if (req.key && req.key in JARVIS_VALUES) return { text: JARVIS_VALUES[req.key] };
        return { status: "missing" };
      }
      return { error: "unexpected op" };
    };
    draftReply = () => ({ draft: "Grounded essay response.", model: "claude", evidence_items: 1 });

    const reply = await ask({
      type: "draft",
      question: "Why do you want to work at Acme?",
      job: {
        company: "Acme for Zqjarvisgiven",
        title: "Staff Engineer (zqjarvishandle)",
        description: [
          "Build distributed systems in Go and TypeScript for enterprise workloads.",
          "Signed in as Zqjarvisgiven Zqjarvisfamily.",
          "Profile: zqjarvishandle.",
          "Docs: https://acme.example/eng.",
        ].join("\n"),
      },
    }) as { ok: boolean; draft?: string };

    expect(reply.ok).toBe(true);
    expect(draftSent.length).toBe(1);
    const wire = JSON.stringify(draftSent[0]);
    expect(wire).not.toContain("Zqjarvisgiven");
    expect(wire).not.toContain("Zqjarvisfamily");
    expect(wire).not.toContain("zqjarvishandle");
    expect(wire).toContain("https://acme.example/eng");

    // A question naming a Jarvis-only name is refused at the trust boundary before reaching the host.
    draftSent.length = 0;
    const refused = await ask({
      type: "draft",
      question: "Why Acme, Zqjarvisgiven?",
      job: { company: "Acme", title: "Engineer", description: "Build distributed systems in Go and TypeScript for enterprise workloads." },
    }) as { ok: boolean; code?: string };
    expect(refused.ok).toBe(false);
    expect(refused.code).toBe("bad_request");
    expect(draftSent.length).toBe(0);
  });

  test("direct draft fails closed with code unavailable when Jarvis returns not_run without absent: true", async () => {
    nativeReply = m => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "get") {
        return { bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } }, rev: 1 };
      }
      if (m.op === "contacts") {
        return { status: "not_run", error: "inputs read failed: bank executable is missing", jarvis_owns_contacts: true };
      }
      return { error: "unexpected op" };
    };
    draftReply = () => ({ draft: "must not be called" });

    const reply = await ask({
      type: "draft",
      question: "Why Acme?",
      job: { company: "Acme", title: "Engineer", description: "Build distributed systems in Go and TypeScript for enterprise workloads." },
    }) as { ok: boolean; code?: string; error?: string };

    expect(reply.ok).toBe(false);
    expect(reply.code).toBe("unavailable");
    expect(reply.error).toContain("Jarvis contacts");
    expect(draftSent.length).toBe(0);
  });

  test("jobStart (draft and suggest) scrubs Jarvis-only names/handles and fails closed when Jarvis is unreachable", async () => {
    nativeReply = m => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "get") {
        return { bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } }, rev: 1 };
      }
      if (m.op === "contacts") {
        const req = m.request as { op?: string; key?: string };
        expect(req.op).toBe("get");
        if (req.key && req.key in JARVIS_VALUES) return { text: JARVIS_VALUES[req.key] };
        return { status: "missing" };
      }
      if (m.op === "jobStart") return { job: "j1" };
      return { error: "unexpected op" };
    };

    const suggestReply = await ask({
      type: "jobStart",
      kind: "suggest",
      request: {
        job: {
          company: "Acme for Zqjarvisgiven",
          title: "Engineer (zqjarvishandle)",
          description: "Build systems.\nApplicant: Zqjarvisfamily.\nDocs: https://acme.example/docs",
        },
        fields: [
          { id: "f0", label: "Why Acme?", kind: "textarea" },
          { id: "f1", label: "Why Acme, Zqjarvisgiven?", kind: "textarea" },
          { id: "c0", label: "Select handle", kind: "choice", options: ["zqjarvishandle", "Other"] },
        ],
      },
    }) as { job?: string };
    expect(suggestReply.job).toBe("j1");
    const sentJobStart = nativeSent.find(m => (m as { op?: string }).op === "jobStart") as { request: { fields: { id: string }[] } };
    expect(sentJobStart).toBeDefined();
    expect(sentJobStart.request.fields.map(f => f.id)).toEqual(["f0"]);
    const wire = JSON.stringify(sentJobStart);
    expect(wire).not.toContain("Zqjarvisgiven");
    expect(wire).not.toContain("Zqjarvisfamily");
    expect(wire).not.toContain("zqjarvishandle");
    expect(wire).toContain("https://acme.example/docs");

    // Now fail Jarvis without absent: true -> jobStart must fail closed with code unavailable and send no jobStart.
    nativeSent.length = 0;
    nativeReply = m => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "get") {
        return { bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } }, rev: 1 };
      }
      if (m.op === "contacts") {
        return { status: "not_run", note: "the check did not run", jarvis_owns_contacts: true };
      }
      return { job: "should-not-start" };
    };
    const failed = await ask({
      type: "jobStart",
      kind: "draft",
      request: { question: "Why Acme?", job: { company: "Acme", title: "Engineer", description: "Build distributed systems for customers." } },
    }) as { error?: string; code?: string };
    expect(failed.code).toBe("unavailable");
    expect(nativeSent.some(m => (m as { op?: string }).op === "jobStart")).toBe(false);
  });

  test("succeeds with bank-only containment when Jarvis is absent (unsupported + jarvis_owns_contacts: false)", async () => {
    nativeReply = m => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "get") {
        return { bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } }, rev: 1 };
      }
      if (m.op === "contacts") {
        return { code: "unsupported", error: "contacts are not available here", jarvis_owns_contacts: false };
      }
      if (m.op === "jobStart") return { job: "j2" };
      return { error: "unexpected op" };
    };
    const reply = await ask({
      type: "jobStart",
      kind: "suggest",
      request: {
        job: { company: "Acme", title: "Engineer", description: "Build distributed systems." },
        fields: [{ id: "f0", label: "Why Acme?", kind: "textarea" }],
      },
    }) as { job?: string };
    expect(reply.job).toBe("j2");
  });

  test("jobStart (autofill) strips/withholds bank and Jarvis identifying values and fails closed on Jarvis error", async () => {
    nativeReply = m => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "get") {
        return {
          bank: {
            version: 1,
            answers: {
              "first name": {
                key: "first name",
                labels: ["First name"],
                kind: "text",
                value: ["Zqbankgiven"],
                sensitivity: "standard",
                signatures: [],
                uses: 1,
                fills: 1,
                updatedAt: "2026-12-01T00:00:00.000Z",
                review: false,
              },
            },
            settings: { captureSelfId: false, disabledHosts: [] },
          },
          rev: 1,
        };
      }
      if (m.op === "contacts") {
        const req = m.request as { op?: string; key?: string };
        expect(req.op).toBe("get");
        if (req.key && req.key in JARVIS_VALUES) return { text: JARVIS_VALUES[req.key] };
        return { status: "missing" };
      }
      if (m.op === "jobStart") return { job: "j-auto" };
      return { error: "unexpected op" };
    };

    const reply = await ask({
      type: "jobStart",
      kind: "autofill",
      request: {
        v: 1,
        provider: "manvi",
        job: {
          company: "Acme for Zqjarvisgiven",
          title: "Engineer (zqjarvishandle)",
          description: "Build Go services.\nApplicant: Zqbankgiven.\nDocs: https://acme.example/eng",
          url: "https://boards.greenhouse.io/acme/jobs/4123456789?token=abc",
        },
        fields: [
          { id: "a0", label: "Years of Go", kind: "text", value: ["8"], fill: { state: "confident", key: "years_go" } },
          { id: "a1", label: "Notes for Zqjarvisgiven", kind: "text", value: ["x"], fill: { state: "none" } },
          { id: "a2", label: "Additional notes", kind: "text", value: ["Reach Zqjarvisfamily"], fill: { state: "typed" } },
        ],
        bank: [
          { key: "years_go", labels: ["Years of Go"], value: ["8"], kind: "text" },
          { key: "Zqjarvisgiven_key", labels: ["Custom"], value: ["leaked"], kind: "text" },
        ],
      },
    }) as { job?: string };

    expect(reply.job).toBe("j-auto");
    const sent = nativeSent.find(m => (m as { op?: string }).op === "jobStart") as {
      request: { fields: Array<{ id: string; value?: string[]; value_withheld?: true }>; bank: Array<{ key: string }> };
    };
    expect(sent).toBeDefined();
    const wire = JSON.stringify(sent);
    expect(wire).not.toContain("Zqjarvisgiven");
    expect(wire).not.toContain("Zqjarvisfamily");
    expect(wire).not.toContain("zqjarvishandle");
    expect(wire).not.toContain("Zqbankgiven");
    expect(wire).not.toContain("token=abc");
    expect(wire).toContain("https://acme.example/eng");
    expect(sent.request.fields.map(f => f.id)).toEqual(["a0", "a2"]);
    expect(sent.request.fields[1]?.value).toBeUndefined();
    expect(sent.request.fields[1]?.value_withheld).toBe(true);
    expect(sent.request.bank.map(a => a.key)).toEqual(["years_go"]);

    // Now fail Jarvis -> autofill must fail closed with code unavailable and never send jobStart.
    nativeSent.length = 0;
    nativeReply = m => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "get") {
        return { bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } }, rev: 1 };
      }
      if (m.op === "contacts") {
        return { status: "not_run", note: "the check did not run", jarvis_owns_contacts: true };
      }
      return { job: "must-not-start" };
    };
    const failed = await ask({
      type: "jobStart",
      kind: "autofill",
      request: {
        v: 1,
        job: { company: "Acme", title: "Engineer", description: "Build systems.", url: "https://boards.greenhouse.io/acme/jobs/1" },
        fields: [{ id: "a0", label: "Years of Go", kind: "text", fill: { state: "none" } }],
        bank: [],
      },
    }) as { error?: string; code?: string };
    expect(failed.code).toBe("unavailable");
    expect(nativeSent.some(m => (m as { op?: string }).op === "jobStart")).toBe(false);
  });

  test("contacts.choose blocks identifying/contact-shaped labels with skipped and fails closed with not_run on Jarvis error", async () => {
    nativeReply = m => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "get") {
        return { bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } }, rev: 1 };
      }
      if (m.op === "contacts") {
        const req = m.request as { op?: string; key?: string };
        if (req.op === "get") {
          return req.key && req.key in JARVIS_VALUES ? { text: JARVIS_VALUES[req.key] } : { status: "missing" };
        }
        if (req.op === "choose") return { status: "none" };
      }
      return { error: "unexpected op" };
    };

    const skippedEmail = await ask({ type: "contacts", op: "choose", label: "Reach ada@example.com", kind: "text" });
    expect(skippedEmail).toEqual({ status: "skipped" });

    const skippedJarvis = await ask({ type: "contacts", op: "choose", label: "Portfolio for Zqjarvisgiven", kind: "text" });
    expect(skippedJarvis).toEqual({ status: "skipped" });
    expect(nativeSent.some(m => (m as { op?: string; request?: { op?: string } }).op === "contacts" && (m as { request?: { op?: string } }).request?.op === "choose")).toBe(false);

    const benign = await ask({ type: "contacts", op: "choose", label: "Sales region", kind: "text" });
    expect(benign).toEqual({ status: "none" });
    expect(nativeSent.some(m => (m as { op?: string; request?: { op?: string } }).op === "contacts" && (m as { request?: { op?: string } }).request?.op === "choose")).toBe(true);

    // Fail Jarvis -> contacts.choose fails closed with not_run and does not forward choose.
    nativeSent.length = 0;
    nativeReply = m => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "get") {
        return { bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } }, rev: 1 };
      }
      if (m.op === "contacts") {
        return { status: "not_run", note: "the check did not run", jarvis_owns_contacts: true };
      }
      return { error: "unexpected op" };
    };
    const notRun = await ask({ type: "contacts", op: "choose", label: "Sales region", kind: "text" }) as { status?: string };
    expect(notRun.status).toBe("not_run");
    expect(nativeSent.some(m => (m as { op?: string; request?: { op?: string } }).op === "contacts" && (m as { request?: { op?: string } }).request?.op === "choose")).toBe(false);
  });
});
