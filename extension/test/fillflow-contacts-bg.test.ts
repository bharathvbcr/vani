// The background never caches contacts "unsupported" replies: every contacts operation (get, choose, list, put,
// import) is forwarded live to the native host so late Jarvis setup takes effect immediately for AI Review and popup
// migration on both Chrome and Safari.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { buildAutofillRequest, type ReviewSource } from "../src/autofilljob";
import { loadReviewContacts, readGet, readImport } from "../src/contacts";
import { emptyBank, type FieldInfo } from "../src/types";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const savedGlobals = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
const natives: Array<{ op?: string; request?: { op?: string; key?: string; items?: Array<{ key: string; text: string }> } }> = [];
let nativeReply: (m: object) => unknown = () => undefined;

function installChrome(): void {
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendNativeMessage(_a: string, m: object, cb: (r: unknown) => void) {
        natives.push(m as never);
        const runtime = (g.chrome as { runtime: { lastError?: { message: string } | undefined } }).runtime;
        const r = nativeReply(m);
        if (r === undefined) { runtime.lastError = { message: "host not found" }; cb(undefined); runtime.lastError = undefined; return; }
        runtime.lastError = undefined;
        cb(r);
      },
      connectNative() { throw new Error("no host"); },
      lastError: undefined,
    },
    storage: { local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined }, session: undefined },
    tabs: { onUpdated: { addListener() {} }, onRemoved: { addListener() {} }, query: async () => [], get: async (id: number) => ({ id }), sendMessage: async () => undefined },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: { addListener() {} } },
  };
}

beforeAll(async () => {
  installChrome();
  await import("../src/background.ts?fillflowcontacts");
});
afterAll(() => { g.chrome = savedGlobals.chrome; g.browser = savedGlobals.browser; });

async function ask(msg: unknown, sender: object): Promise<unknown> {
  let out: unknown;
  let done: () => void = () => undefined;
  const answered = new Promise<void>(r => { done = r; });
  listener!(msg, sender, r => { out = r; done(); });
  await Promise.race([answered, new Promise(r => setTimeout(r, 2000))]);
  return out;
}

const page = { tab: { id: 5 }, frameId: 0, url: "https://jobs.example/apply" };
const popup = {};
const get = { type: "contacts", op: "get", key: "email" };
const choose = { type: "contacts", op: "choose", label: "Hobby", kind: "text" };
const contactCalls = (op?: string) => natives.filter(n => n.op === "contacts" && (op === undefined || n.request?.op === op)).length;
const unsupported = (owns: boolean | undefined) => ({ status: "not_run", note: "the check did not run", code: "unsupported", error: "contacts are not available here", ...(owns === undefined ? {} : { jarvis_owns_contacts: owns }) });

describe("background forwards every contacts request live to the native host", () => {
  const bankMsg = (m: object): unknown => {
    const op = (m as { op?: string }).op;
    if (op === "ping") return { ok: true, protocol: 1 };
    if (op === "get") return { bank: emptyBank(), rev: 1 };
    return undefined;
  };

  test("replies without code unsupported stay askable: uncoded, unavailable, unreachable, silent", async () => {
    const replies: unknown[] = [
      { status: "not_run", note: "the check did not run", jarvis_owns_contacts: false },
      { status: "not_run", note: "the check did not run", code: "unavailable", jarvis_owns_contacts: true },
      { error: "x", code: "unreachable" },
      undefined,
    ];
    for (const reply of replies) {
      nativeReply = m => {
        const b = bankMsg(m);
        if (b !== undefined) return b;
        return reply;
      };
      const before = contactCalls();
      await ask(get, page);
      // choose probes contacts.get live via outboundGate and fails closed (not_run) without caching.
      const chooseReply = await ask(choose, page) as { status?: string };
      expect(chooseReply.status, JSON.stringify(reply)).toBe("not_run");
      await ask(get, page);
      expect(contactCalls() - before, JSON.stringify(reply)).toBe(3);
      expect(contactCalls("choose"), JSON.stringify(reply)).toBe(0);
    }
  });

  test("an unsupported reply (jarvis_owns_contacts false or true) is never cached: subsequent get, choose, list, put, and import all reach the host", async () => {
    for (const owns of [false, true, undefined]) {
      nativeReply = m => {
        const b = bankMsg(m);
        if (b !== undefined) return b;
        return unsupported(owns);
      };
      const before = contactCalls();
      const beforeChoose = contactCalls("choose");
      expect(await ask(get, page)).toEqual(unsupported(owns));
      const chooseReply = await ask(choose, page);
      if (owns === false) {
        // Jarvis absent: outboundGate probes contacts.get (1 call, absent: true) then forwards choose live.
        expect(chooseReply).toEqual(unsupported(false));
        expect(contactCalls("choose") - beforeChoose).toBe(1);
      } else {
        // Jarvis not proven absent: outboundGate probes contacts.get live and fails closed without forwarding choose.
        expect(chooseReply).toEqual({ status: "not_run", note: "the check did not run" });
        expect(contactCalls("choose") - beforeChoose).toBe(0);
      }
      expect(await ask({ type: "contacts", op: "list" }, popup)).toEqual(unsupported(owns));
      expect(await ask({ type: "contacts", op: "put", key: "email", text: "synthetic@example.invalid" }, popup)).toEqual(unsupported(owns));
      expect(await ask({ type: "contacts", op: "import", items: [{ key: "email", text: "synthetic@example.invalid" }] }, popup)).toEqual(unsupported(owns));
      // owns === false makes 1 extra contacts.get probe before forwarding choose (6 total); otherwise 5 live contacts calls.
      expect(contactCalls() - before, `owns=${String(owns)}`).toBe(owns === false ? 6 : 5);
    }
  });

  test("late Jarvis setup recovery: AI Review loads live Jarvis contacts and redacts them after an earlier unsupported reply", async () => {
    // 1. Before Jarvis is configured, a check sees unsupported(false).
    nativeReply = () => unsupported(false);
    const early = await loadReviewContacts(key => ask({ type: "contacts", op: "get", key }, page).then(readGet));
    expect(early).toEqual({ ok: true, contacts: {} });

    // 2. User configures Jarvis; the host now returns stored contact values.
    const stored: Record<string, string> = {
      given_name: "Zqsetupgiven",
      family_name: "Zqsetupfamily",
      email: "zqsetup@example.invalid",
      phone: "+1 555 019 7777",
    };
    nativeReply = (m: object) => {
      const req = (m as { request?: { op?: string; key?: string } }).request;
      if (req?.op === "get" && req.key && req.key in stored) return { text: stored[req.key] };
      return { status: "missing" };
    };

    const loaded = await loadReviewContacts(key => ask({ type: "contacts", op: "get", key }, page).then(readGet));
    expect(loaded).toEqual({ ok: true, contacts: stored });
    if (!loaded.ok) return;

    const info = (label: string, value: string[] = []): FieldInfo => ({
      kind: "text", label, name: "", autocomplete: "", automationId: "", options: [], required: false, value,
    });
    const sources: ReviewSource[] = [
      { info: info("Notes", ["Contact Zqsetupgiven or zqsetup@example.invalid"]), value: ["Contact Zqsetupgiven or zqsetup@example.invalid"] },
      { info: info("Years of Go", ["7"]), value: ["7"] },
    ];
    const built = buildAutofillRequest(sources, {
      provider: "claude-code",
      job: { company: "Acme", title: "Engineer", description: "Prepared for Zqsetupfamily.\nRemote role." },
      href: "https://boards.example.invalid/acme/1",
      bank: emptyBank(),
      contacts: loaded.contacts,
    });
    expect(built.ok).toBe(true);
    if (!built.ok) return;
    const wire = JSON.stringify(built.built.request);
    expect(wire).not.toContain("Zqsetupgiven");
    expect(wire).not.toContain("Zqsetupfamily");
    expect(wire).not.toContain("zqsetup@example.invalid");
    expect(wire).toContain("Years of Go");
  });

  test("late Jarvis setup recovery: popup list, import, and put succeed immediately after an earlier unsupported reply", async () => {
    // 1. Before Jarvis is configured, popup list sees unsupported(false).
    nativeReply = () => unsupported(false);
    expect(await ask({ type: "contacts", op: "list" }, popup)).toEqual(unsupported(false));

    // 2. User configures Jarvis; popup opens again: list succeeds, import runs, put writes live.
    const hostStore: Record<string, string> = {};
    nativeReply = (m: object) => {
      const req = (m as { request?: { op?: string; key?: string; text?: string; items?: Array<{ key: string; text: string }> } }).request;
      if (req?.op === "list") return { keys: Object.keys(hostStore) };
      if (req?.op === "import") {
        const storedKeys: string[] = [];
        for (const item of req.items ?? []) {
          hostStore[item.key] = item.text;
          storedKeys.push(item.key);
        }
        return { stored: storedKeys, failed: [] };
      }
      if (req?.op === "put" && req.key && typeof req.text === "string") {
        hostStore[req.key] = req.text;
        return { stored: true };
      }
      if (req?.op === "get" && req.key) {
        return req.key in hostStore ? { text: hostStore[req.key] } : { status: "missing" };
      }
      return { status: "missing" };
    };

    const listed = await ask({ type: "contacts", op: "list" }, popup);
    expect(listed).toEqual({ keys: [] });

    const imported = readImport(await ask({
      type: "contacts",
      op: "import",
      items: [{ key: "email", text: "zqmigrated@example.invalid" }],
    }, popup));
    expect(imported).toEqual({ ok: true, stored: ["email"], note: "" });

    expect(await ask({ type: "contacts", op: "put", key: "phone", text: "+1 555 019 6666" }, popup)).toEqual({ stored: true });
    expect(await ask({ type: "contacts", op: "list" }, popup)).toEqual({ keys: ["email", "phone"] });
    expect(await ask({ type: "contacts", op: "get", key: "email" }, page)).toEqual({ text: "zqmigrated@example.invalid" });
  });
});

describe("contacts timeout budgets", () => {
  test("background passes 15,000 ms for short contacts ops (get, put, list, import), 55,000 ms for choose, and honors Fill budgetMs", async () => {
    const seenMs: Array<{ op: string; ms: number | undefined }> = [];
    const origSetTimeout = globalThis.setTimeout;
    const origClearTimeout = globalThis.clearTimeout;
    let activeOp = "";
    let freshListener: Listener | undefined;
    g.browser = undefined;
    g.chrome = {
      runtime: {
        onMessage: { addListener(cb: Listener) { freshListener = cb; } },
        sendNativeMessage(_a: string, m: object, cb: (r: unknown) => void) {
          const msg = m as { op?: string; request?: { op?: string } };
          if (msg.op === "ping") { cb({ ok: true, protocol: 1 }); return; }
          if (msg.op === "get") { cb({ bank: emptyBank(), rev: 1 }); return; }
          activeOp = msg.request?.op ?? "";
          if (msg.op === "contacts" && msg.request?.op === "get") {
            cb({ status: "missing" });
            return;
          }
          cb({ status: "ok" });
        },
        connectNative() { throw new Error("no host"); },
        lastError: undefined,
      },
      storage: { local: { get: async () => ({}), set: async () => undefined, remove: async () => undefined }, session: undefined },
      tabs: { onUpdated: { addListener() {} }, onRemoved: { addListener() {} }, query: async () => [], get: async (id: number) => ({ id }), sendMessage: async () => undefined },
      action: undefined,
      scripting: { executeScript: async () => [] },
      commands: { onCommand: { addListener() {} } },
    };
    const bg = await import("../src/background.ts?contacts-timeouts");
    expect(bg.CONTACTS_SHORT_MS).toBe(15_000);
    expect(bg.CONTACTS_CHOOSE_MS).toBe(55_000);

    const askFresh = async (msg: unknown, sender: object): Promise<unknown> => {
      let out: unknown;
      let done: () => void = () => undefined;
      const answered = new Promise<void>(r => { done = r; });
      freshListener!(msg, sender, r => { out = r; done(); });
      await answered;
      return out;
    };

    const recordedDelays: number[] = [];
    globalThis.setTimeout = ((fn: TimerHandler, ms?: number, ...args: unknown[]) => {
      if (typeof ms === "number") recordedDelays.push(ms);
      return origSetTimeout(fn, ms, ...args);
    }) as typeof setTimeout;
    try {
      for (const tc of [
        { msg: { type: "contacts", op: "get", key: "email" }, sender: page, expectedMs: 15_000 },
        { msg: { type: "contacts", op: "put", key: "email", text: "synthetic@example.test" }, sender: popup, expectedMs: 15_000 },
        { msg: { type: "contacts", op: "list" }, sender: popup, expectedMs: 15_000 },
        { msg: { type: "contacts", op: "import", items: [{ key: "email", text: "synthetic@example.test" }] }, sender: popup, expectedMs: 15_000 },
        { msg: { type: "contacts", op: "choose", label: "Hobby", kind: "text" }, sender: page, expectedMs: 55_000 },
      ]) {
        recordedDelays.length = 0;
        await askFresh(tc.msg, tc.sender);
        const lastDelay = recordedDelays[recordedDelays.length - 1];
        seenMs.push({ op: activeOp, ms: lastDelay });
        expect(lastDelay, tc.msg.op).toBe(tc.expectedMs);
      }

      // Fill budgetMs clamps both get and choose below their default IPC budgets.
      recordedDelays.length = 0;
      await askFresh({ type: "contacts", op: "get", key: "email", budgetMs: 3_000 }, page);
      expect(recordedDelays.every(d => d <= 3_000)).toBe(true);
      expect(recordedDelays.length).toBeGreaterThan(0);

      recordedDelays.length = 0;
      await askFresh({ type: "contacts", op: "choose", label: "Hobby", kind: "text", budgetMs: 4_000 }, page);
      expect(recordedDelays.every(d => d <= 4_000)).toBe(true);
      expect(recordedDelays.length).toBeGreaterThan(0);
    } finally {
      globalThis.setTimeout = origSetTimeout;
      globalThis.clearTimeout = origClearTimeout;
    }
    expect(seenMs.map(s => [s.op, s.ms])).toEqual([
      ["get", 15_000],
      ["put", 15_000],
      ["list", 15_000],
      ["import", 15_000],
      ["choose", 55_000],
    ]);
  });
});
