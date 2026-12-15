// Isolated background worker tests verifying Draft and Suggest Jarvis containment
// at the message trust boundary (both `draft` and `jobStart`).
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
let clearContactsCache: (() => void) | undefined;
const EXT = "chrome-extension://testextensionidxxxxxxxxxxxxxxxx/";
let local: Record<string, unknown> = {};
const nativeSent: object[] = [];
const draftSent: object[] = [];
let nativeReply: ((m: Record<string, unknown>) => unknown) | undefined;
let draftReply: ((m: Record<string, unknown>) => unknown) | undefined;
/** The onDisconnect listeners of every port connectNative handed out, so afterAll can close them. */
const openPorts: Array<Array<() => void>> = [];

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
        openPorts.push(discListeners);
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
  const mod = await import("../src/background.ts?draft-suggest-jarvis");
  clearContactsCache = mod.clearBackgroundContactsCache;
});

afterAll(() => {
  // store.ts keeps one port transport for the process (its nativeTransport is bound when the module first loads),
  // and bun runs every test file in one process: a port left open here would carry this file's nativeReply into
  // a later file's bank calls (datalife-bg's clearBank got "unexpected op"). Disconnect it, as Chrome does when
  // the host goes away, so the next call connects through that file's own chrome mock.
  for (const listeners of openPorts.splice(0)) for (const cb of listeners) cb();
  g.chrome = saved.chrome;
  g.browser = saved.browser;
});

beforeEach(() => {
  local = {};
  nativeSent.length = 0;
  draftSent.length = 0;
  nativeReply = undefined;
  draftReply = undefined;
  clearContactsCache?.();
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
    clearContactsCache?.();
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

  test("jobStart (resume) scrubs Jarvis identifying words including city and country, and fails closed when Jarvis is unavailable", async () => {
    const withLocation: Record<string, string> = {
      ...JARVIS_VALUES,
      city: "Zqjarviscity",
      country: "Zqjarviscountry",
    };
    nativeReply = m => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "get") {
        return { bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } }, rev: 1 };
      }
      if (m.op === "contacts") {
        const req = m.request as { op?: string; key?: string };
        expect(req.op).toBe("get");
        if (req.key && req.key in withLocation) return { text: withLocation[req.key] };
        return { status: "missing" };
      }
      if (m.op === "jobStart") return { job: "j-resume" };
      return { error: "unexpected op" };
    };

    const okReply = await ask({
      type: "jobStart",
      kind: "resume",
      request: {
        job: {
          company: "Acme Zqjarviscity",
          title: "Principal Engineer (zqjarvishandle)",
          description: [
            "Build distributed Go and TypeScript systems.",
            "Prepared for Zqjarvisgiven Zqjarvisfamily.",
            "Based in Zqjarviscity, Zqjarviscountry.",
            "Docs: https://acme.example/careers",
          ].join("\n"),
        },
      },
    }) as { job?: string };

    expect(okReply.job).toBe("j-resume");
    const sentResume = nativeSent.find(m => (m as { op?: string }).op === "jobStart") as { kind: string; request: { job: { company: string; title: string; description: string } } };
    expect(sentResume).toBeDefined();
    expect(sentResume.kind).toBe("resume");
    expect(sentResume.request.job.company).toBe("");
    expect(sentResume.request.job.title).toBe("");
    const wire = JSON.stringify(sentResume);
    expect(wire).not.toContain("Zqjarvisgiven");
    expect(wire).not.toContain("Zqjarvisfamily");
    expect(wire).not.toContain("zqjarvishandle");
    expect(wire).not.toContain("Zqjarviscity");
    expect(wire).not.toContain("Zqjarviscountry");
    expect(wire).toContain("Build distributed Go and TypeScript systems.");
    expect(wire).toContain("https://acme.example/careers");

    // Fail closed when Jarvis is configured and unavailable.
    clearContactsCache?.();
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
      kind: "resume",
      request: {
        job: {
          company: "Acme",
          title: "Engineer",
          description: "Build distributed systems.",
        },
      },
    }) as { error?: string; code?: string };
    expect(failed.code).toBe("unavailable");
    expect(failed.error).toContain("Resume cancelled");
    expect(nativeSent.some(m => (m as { op?: string }).op === "jobStart")).toBe(false);
  });

  test("loadBackgroundContacts reuses in-memory cache across consecutive requests and clears on contacts put and import", async () => {
    let contactGets = 0;
    let currentCity = "Zqoldcity";
    nativeReply = m => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "get") {
        return { bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } }, rev: 1 };
      }
      if (m.op === "contacts") {
        const req = m.request as { op?: string; key?: string; text?: string; items?: Array<{ key: string; text: string }> };
        if (req.op === "get") {
          contactGets++;
          if (req.key === "city") return { text: currentCity };
          if (req.key && req.key in JARVIS_VALUES) return { text: JARVIS_VALUES[req.key] };
          return { status: "missing" };
        }
        if (req.op === "put") {
          if (req.key === "city" && req.text) currentCity = req.text;
          return { stored: true };
        }
        if (req.op === "import") {
          for (const item of req.items ?? []) {
            if (item.key === "city") currentCity = item.text;
          }
          return { stored: (req.items ?? []).map(i => i.key) };
        }
      }
      if (m.op === "jobStart") return { job: "j-cached" };
      return { error: "unexpected op" };
    };

    // First request populates cache.
    const r1 = await ask({
      type: "jobStart",
      kind: "resume",
      request: { job: { company: "Acme", title: "Engineer", description: "Role in Zqoldcity.\nBuild Go services." } },
    }) as { job?: string };
    expect(r1.job).toBe("j-cached");
    const afterFirst = contactGets;
    expect(afterFirst).toBeGreaterThan(0);

    // Consecutive suggest and resume requests reuse cached contacts without calling contacts.get again.
    const r2 = await ask({
      type: "jobStart",
      kind: "suggest",
      request: {
        job: { company: "Acme", title: "Engineer", description: "Role in Zqoldcity.\nBuild Go services." },
        fields: [{ id: "f0", label: "Why Acme?", kind: "textarea" }],
      },
    }) as { job?: string };
    expect(r2.job).toBe("j-cached");
    expect(contactGets).toBe(afterFirst);

    // contacts put invalidates cache so updated city is fetched and scrubbed.
    await ask({ type: "contacts", op: "put", key: "city", text: "Zqnewcity" }, { url: EXT + "popup.html" });
    nativeSent.length = 0;
    const r3 = await ask({
      type: "jobStart",
      kind: "resume",
      request: { job: { company: "Acme", title: "Engineer", description: "Role in Zqnewcity.\nBuild Go services." } },
    }) as { job?: string };
    expect(r3.job).toBe("j-cached");
    expect(contactGets).toBeGreaterThan(afterFirst);
    const afterPut = contactGets;
    const sentAfterPut = nativeSent.find(m => (m as { op?: string }).op === "jobStart");
    expect(JSON.stringify(sentAfterPut)).not.toContain("Zqnewcity");

    // contacts import invalidates cache too.
    await ask({ type: "contacts", op: "import", items: [{ key: "city", text: "Zqimportcity" }] }, { url: EXT + "popup.html" });
    nativeSent.length = 0;
    const r4 = await ask({
      type: "jobStart",
      kind: "resume",
      request: { job: { company: "Acme", title: "Engineer", description: "Role in Zqimportcity.\nBuild Go services." } },
    }) as { job?: string };
    expect(r4.job).toBe("j-cached");
    expect(contactGets).toBeGreaterThan(afterPut);
    const sentAfterImport = nativeSent.find(m => (m as { op?: string }).op === "jobStart");
    expect(JSON.stringify(sentAfterImport)).not.toContain("Zqimportcity");
  });
});
