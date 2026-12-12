// The background stops asking a host that answers contacts with code "unsupported" (whether jarvis_owns_contacts
// is false, true, or omitted), for the rest of its life: those calls cannot succeed, and a choose is a 45 s call.
// Anything else that did not run (unreachable, unavailable, silent, uncoded) is asked again next time.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const savedGlobals = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
const natives: Array<{ op?: string; request?: { op?: string } }> = [];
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

describe("a host that answers contacts unsupported is asked once", () => {
  test("replies without code unsupported stay askable: uncoded, unavailable, unreachable, silent", async () => {
    // Each is asked twice, so a memo set by any of them would show as a missing second call.
    const replies: unknown[] = [
      { status: "not_run", note: "the check did not run", jarvis_owns_contacts: false },
      { status: "not_run", note: "the check did not run", code: "unavailable", jarvis_owns_contacts: true },
      { error: "x", code: "unreachable" },
      undefined,
    ];
    for (const reply of replies) {
      nativeReply = () => reply;
      const before = contactCalls();
      await ask(get, page);
      await ask(choose, page);
      await ask(get, page);
      expect(contactCalls() - before, JSON.stringify(reply)).toBe(3);
    }
  });

  test("the first unsupported reply reaches the page as sent; list, get, put and choose are then answered here, in the same shape, with no host call", async () => {
    nativeReply = () => unsupported(false);
    const before = contactCalls();
    expect(await ask(get, page)).toEqual(unsupported(false));
    expect(contactCalls() - before).toBe(1);
    nativeReply = () => { throw new Error("the host must not be asked again"); };
    expect(await ask(get, page)).toEqual(unsupported(false));
    expect(await ask(choose, page)).toEqual(unsupported(false));
    expect(await ask({ ...get, key: "phone" }, page)).toEqual(unsupported(false));
    expect(await ask({ type: "contacts", op: "list" }, popup)).toEqual(unsupported(false));
    expect(await ask({ type: "contacts", op: "put", key: "email", text: "synthetic@example.test" }, popup)).toEqual(unsupported(false));
    expect(contactCalls() - before).toBe(1);
  });

  test("import still reaches the host even after noJarvis is cached; only a successful import clears the cache", async () => {
    const importMsg = { type: "contacts", op: "import", items: [{ key: "email", text: "synthetic@example.test" }] };
    // An import that is itself refused, or stores nothing, leaves the cached reply in place.
    for (const refused of [unsupported(false), { stored: [], failed: ["email"] }, { error: "x", code: "unreachable" }]) {
      nativeReply = () => refused;
      const before = contactCalls();
      await ask(importMsg, popup);
      expect(contactCalls() - before).toBe(1);
      nativeReply = () => { throw new Error("the host must not be asked while the cache holds"); };
      expect(await ask(get, page)).toEqual(unsupported(false));
    }
    nativeReply = () => ({ stored: ["email"], failed: [] });
    const before = contactCalls();
    await ask(importMsg, popup);
    expect(natives.slice(-1).map(n => n.request?.op)).toEqual(["import"]);
    expect(contactCalls() - before).toBe(1);
    // Jarvis answered the import, so contacts are asked again.
    nativeReply = () => ({ status: "ok", value: "synthetic@example.test" });
    expect(await ask(get, page)).toEqual({ status: "ok", value: "synthetic@example.test" });
    expect(contactCalls() - before).toBe(2);
    // Re-seed the cache for the tests that follow on this module instance.
    nativeReply = () => unsupported(false);
    await ask(get, page);
  });

  test("list or put receiving unsupported(false) first caches noJarvis for all of list, get, put, and choose", async () => {
    for (const first of [
      { tag: "list", msg: { type: "contacts", op: "list" }, sender: popup },
      { tag: "put", msg: { type: "contacts", op: "put", key: "email", text: "synthetic@example.test" }, sender: popup },
    ]) {
      let freshListener: Listener | undefined;
      const freshNatives: Array<{ op?: string; request?: { op?: string } }> = [];
      let freshReply: (m: object) => unknown = () => unsupported(false);
      (g.chrome as Record<string, unknown>).runtime = {
        onMessage: { addListener(cb: Listener) { freshListener = cb; } },
        sendNativeMessage(_a: string, m: object, cb: (r: unknown) => void) {
          freshNatives.push(m as never);
          cb(freshReply(m));
        },
        connectNative() { throw new Error("no host"); },
        lastError: undefined,
      };
      await import(`../src/background.ts?fillflowcontacts-${first.tag}`);
      const askFresh = async (msg: unknown, sender: object): Promise<unknown> => {
        let out: unknown;
        let done: () => void = () => undefined;
        const answered = new Promise<void>(r => { done = r; });
        freshListener!(msg, sender, r => { out = r; done(); });
        await Promise.race([answered, new Promise(r => setTimeout(r, 2000))]);
        return out;
      };
      expect(await askFresh(first.msg, first.sender)).toEqual(unsupported(false));
      freshReply = () => { throw new Error(`host asked again after ${first.tag}`); };
      expect(await askFresh({ type: "contacts", op: "list" }, popup)).toEqual(unsupported(false));
      expect(await askFresh(get, page)).toEqual(unsupported(false));
      expect(await askFresh({ type: "contacts", op: "put", key: "phone", text: "555-0100" }, popup)).toEqual(unsupported(false));
      expect(await askFresh(choose, page)).toEqual(unsupported(false));
      expect(freshNatives.filter(n => n.op === "contacts").length).toBe(1);
    }
  });

  test("an unsupported reply with jarvis_owns_contacts: true is also cached and preserves jarvis_owns_contacts", async () => {
    // Load a fresh background module instance to test caching independently of the previous test.
    installChrome();
    await import("../src/background.ts?fillflowcontacts-owned");
    nativeReply = () => unsupported(true);
    const before = contactCalls();
    expect(await ask(get, page)).toEqual(unsupported(true));
    expect(contactCalls() - before).toBe(1);
    nativeReply = () => { throw new Error("the host must not be asked again"); };
    expect(await ask(get, page)).toEqual(unsupported(true));
    expect(await ask(choose, page)).toEqual(unsupported(true));
    expect(contactCalls() - before).toBe(1);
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
          const req = (m as { request?: { op?: string } }).request;
          activeOp = req?.op ?? "";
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
        seenMs.push({ op: activeOp, ms: recordedDelays[0] });
        expect(recordedDelays[0], tc.msg.op).toBe(tc.expectedMs);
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
