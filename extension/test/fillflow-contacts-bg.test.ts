// The background caches a host's `code === "unsupported"` contacts reply keyed on `contacts_generation`
// for `get` (non-fresh) and `choose`. Any native reply carrying a different `contacts_generation`
// (including `getBank`) invalidates the cache immediately. AI Review (`fresh: true`), popup `list`/`put`,
// and `import` always bypass the cache. Older hosts omitting `contacts_generation` never cache forever.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const savedGlobals = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
const natives: Array<{ op?: string; request?: { op?: string; [k: string]: unknown } }> = [];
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
const freshGet = { type: "contacts", op: "get", key: "email", fresh: true };
const choose = { type: "contacts", op: "choose", label: "Hobby", kind: "text" };
const contactCalls = (op?: string) => natives.filter(n => n.op === "contacts" && (op === undefined || n.request?.op === op)).length;
const unsupported = (owns: boolean | undefined, gen: string | null = "j:0|m:0") => ({
  status: "not_run",
  note: "the check did not run",
  code: "unsupported",
  error: "contacts are not available here",
  ...(owns === undefined ? {} : { jarvis_owns_contacts: owns }),
  ...(gen === null ? {} : { contacts_generation: gen }),
});

describe("generation-keyed contacts unsupported cache", () => {
  test("replies without code unsupported stay askable: uncoded, unavailable, unreachable, silent", async () => {
    const replies: unknown[] = [
      { status: "not_run", note: "the check did not run", jarvis_owns_contacts: false, contacts_generation: "j:0|m:0" },
      { status: "not_run", note: "the check did not run", code: "unavailable", jarvis_owns_contacts: true, contacts_generation: "j:1|m:0" },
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

  test("caches unsupported get/choose for the same contacts_generation, while fresh get and popup list/put bypass the cache", async () => {
    nativeReply = () => unsupported(false, "j:0|m:0");
    const before = contactCalls();
    expect(await ask(get, page)).toEqual(unsupported(false, "j:0|m:0"));
    expect(contactCalls() - before).toBe(1);

    // Non-fresh get and choose hit the cache without calling the host.
    nativeReply = () => { throw new Error("the host must not be asked for cached get/choose"); };
    expect(await ask(get, page)).toEqual(unsupported(false, "j:0|m:0"));
    expect(await ask(choose, page)).toEqual(unsupported(false, "j:0|m:0"));
    expect(await ask({ ...get, key: "phone" }, page)).toEqual(unsupported(false, "j:0|m:0"));
    expect(contactCalls() - before).toBe(1);

    // AI Review (fresh: true) always bypasses the cache and does not forward `fresh` to the native host.
    nativeReply = () => unsupported(false, "j:0|m:0");
    expect(await ask(freshGet, page)).toEqual(unsupported(false, "j:0|m:0"));
    expect(contactCalls() - before).toBe(2);
    expect(natives.at(-1)?.request).toEqual({ op: "get", key: "email" });

    // Popup list and put always bypass the cache.
    expect(await ask({ type: "contacts", op: "list" }, popup)).toEqual(unsupported(false, "j:0|m:0"));
    expect(await ask({ type: "contacts", op: "put", key: "email", text: "synthetic@example.test" }, popup)).toEqual(unsupported(false, "j:0|m:0"));
    expect(contactCalls("list")).toBeGreaterThanOrEqual(1);
    expect(contactCalls("put")).toBeGreaterThanOrEqual(1);
    expect(contactCalls() - before).toBe(4);
  });

  test("any native reply with a new contacts_generation (including getBank) invalidates the negative cache immediately", async () => {
    // Seed cache with generation g1.
    nativeReply = () => unsupported(false, "j:0|m:0");
    await ask(get, page);
    const before = contactCalls();
    nativeReply = () => { throw new Error("should be cached at j:0|m:0"); };
    expect(await ask(get, page)).toEqual(unsupported(false, "j:0|m:0"));
    expect(contactCalls() - before).toBe(0);

    // Simulate user configuring Jarvis: getBank receives a new contacts_generation (j:1:100:50:9|m:0).
    nativeReply = (m: object) => {
      const op = (m as { op?: string }).op;
      if (op === "ping") return { ok: true, protocol: 1, rev: 1 };
      if (op === "get") {
        return {
          rev: 1,
          bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } },
          contacts_generation: "j:1:100:50:9|m:0",
        };
      }
      return { key: "email", text: "jarvis@example.test", contacts_generation: "j:1:100:50:9|m:0" };
    };
    const bankReply = await ask({ type: "getBank", fresh: true }, popup) as { mode?: string };
    expect(bankReply.mode).toBe("mac-app");

    // Next non-fresh get immediately calls the host and returns the live Jarvis value.
    expect(await ask(get, page)).toEqual({ key: "email", text: "jarvis@example.test", contacts_generation: "j:1:100:50:9|m:0" });
    expect(contactCalls() - before).toBe(1);
  });

  test("import still reaches the host even after unsupported is cached; only a successful import clears the cache", async () => {
    // Seed cache at g1.
    nativeReply = () => unsupported(false, "j:0|m:0");
    await ask(get, page);
    const importMsg = { type: "contacts", op: "import", items: [{ key: "email", text: "synthetic@example.test" }] };
    // An import that is itself refused, or stores nothing, leaves the cached reply in place when generation is unchanged.
    for (const refused of [unsupported(false, "j:0|m:0"), { stored: [], failed: ["email"], contacts_generation: "j:0|m:0" }, { error: "x", code: "unreachable" }]) {
      nativeReply = () => refused;
      const before = contactCalls();
      await ask(importMsg, popup);
      expect(contactCalls() - before).toBe(1);
      nativeReply = () => { throw new Error("the host must not be asked while the cache holds"); };
      expect(await ask(get, page)).toEqual(unsupported(false, "j:0|m:0"));
    }
    nativeReply = () => ({ stored: ["email"], failed: [], contacts_generation: "j:1:100:50:9|m:1:101:0:10" });
    const before = contactCalls();
    await ask(importMsg, popup);
    expect(natives.slice(-1).map(n => n.request?.op)).toEqual(["import"]);
    expect(contactCalls() - before).toBe(1);
    // Jarvis answered the import, so contacts are asked again.
    nativeReply = () => ({ key: "email", text: "synthetic@example.test", contacts_generation: "j:1:100:50:9|m:1:101:0:10" });
    expect(await ask(get, page)).toEqual({ key: "email", text: "synthetic@example.test", contacts_generation: "j:1:100:50:9|m:1:101:0:10" });
    expect(contactCalls() - before).toBe(2);
  });

  test("older native hosts that omit contacts_generation bypass the negative cache safely", async () => {
    installChrome();
    await import("../src/background.ts?fillflowcontacts-legacy");
    nativeReply = () => unsupported(false, null);
    const before = contactCalls();
    expect(await ask(get, page)).toEqual(unsupported(false, null));
    expect(await ask(get, page)).toEqual(unsupported(false, null));
    expect(await ask(choose, page)).toEqual(unsupported(false, null));
    expect(contactCalls() - before).toBe(3);
  });

  test("list or put receiving unsupported with a generation caches for get/choose while list/put still bypass", async () => {
    for (const first of [
      { tag: "list", msg: { type: "contacts", op: "list" }, sender: popup },
      { tag: "put", msg: { type: "contacts", op: "put", key: "email", text: "synthetic@example.test" }, sender: popup },
    ]) {
      let freshListener: Listener | undefined;
      const freshNatives: Array<{ op?: string; request?: { op?: string } }> = [];
      let freshReply: (m: object) => unknown = () => unsupported(false, "j:0|m:0");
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
      expect(await askFresh(first.msg, first.sender)).toEqual(unsupported(false, "j:0|m:0"));
      // Cached for get/choose at same generation.
      freshReply = () => { throw new Error(`host asked again for get/choose after ${first.tag}`); };
      expect(await askFresh(get, page)).toEqual(unsupported(false, "j:0|m:0"));
      expect(await askFresh(choose, page)).toEqual(unsupported(false, "j:0|m:0"));
      expect(freshNatives.filter(n => n.op === "contacts").length).toBe(1);
      // Popup list/put still bypasses and reaches the host.
      freshReply = () => ({ keys: ["email"], contacts_generation: "j:1|m:0" });
      expect(await askFresh({ type: "contacts", op: "list" }, popup)).toEqual({ keys: ["email"], contacts_generation: "j:1|m:0" });
      expect(freshNatives.filter(n => n.op === "contacts").length).toBe(2);
    }
  });

  test("an unsupported reply with jarvis_owns_contacts: true is also cached per generation and preserves jarvis_owns_contacts", async () => {
    installChrome();
    await import("../src/background.ts?fillflowcontacts-owned");
    nativeReply = () => unsupported(true, "j:1:50:10:2|m:0");
    const before = contactCalls();
    expect(await ask(get, page)).toEqual(unsupported(true, "j:1:50:10:2|m:0"));
    expect(contactCalls() - before).toBe(1);
    nativeReply = () => { throw new Error("the host must not be asked again"); };
    expect(await ask(get, page)).toEqual(unsupported(true, "j:1:50:10:2|m:0"));
    expect(await ask(choose, page)).toEqual(unsupported(true, "j:1:50:10:2|m:0"));
    expect(contactCalls() - before).toBe(1);
  });
});
