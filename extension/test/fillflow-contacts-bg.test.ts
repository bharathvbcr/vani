// The background stops asking a host that does not support contacts (code "unsupported", regardless of
// jarvis_owns_contacts) for the rest of its life: those calls cannot succeed, and a choose is a 45 s call.
// Anything else that did not run (uncoded, unreachable, silent) is asked again next time.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { readChoice, readGet } from "../src/contacts";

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

describe("a host that does not support contacts is asked once", () => {
  test("replies without code unsupported stay askable: uncoded, unreachable, silent", async () => {
    // Each is asked three times, so a memo set by any of them would show as a missing call.
    const replies: unknown[] = [{ status: "not_run", note: "the check did not run", jarvis_owns_contacts: false }, { error: "x", code: "unreachable" }, undefined];
    for (const reply of replies) {
      nativeReply = () => reply;
      const before = contactCalls();
      await ask(get, page);
      await ask(choose, page);
      await ask(get, page);
      expect(contactCalls() - before, JSON.stringify(reply)).toBe(3);
    }
  });

  test("the first unsupported reply (jarvis_owns_contacts: false) is cached for get and choose and preserves absent: true", async () => {
    nativeReply = () => unsupported(false);
    const before = contactCalls();
    const first = await ask(get, page);
    expect(first).toEqual(unsupported(false));
    expect(contactCalls() - before).toBe(1);
    nativeReply = () => { throw new Error("the host must not be asked again"); };
    const secondGet = await ask(get, page);
    const secondChoose = await ask(choose, page);
    expect(secondGet).toEqual(unsupported(false));
    expect(secondChoose).toEqual(unsupported(false));
    expect(await ask({ ...get, key: "phone" }, page)).toEqual(unsupported(false));
    expect(contactCalls() - before).toBe(1);
    expect(readGet(secondGet)).toMatchObject({ status: "not_run", owned: false, absent: true });
    expect(readChoice(secondChoose)).toMatchObject({ status: "not_run", absent: true });
  });

  test("put, list and import still reach the host: only get and choose are cached", async () => {
    nativeReply = () => ({ stored: true, status: "ok" });
    const before = contactCalls();
    await ask({ type: "contacts", op: "put", key: "email", text: "synthetic@example.test" }, popup);
    await ask({ type: "contacts", op: "list" }, popup);
    await ask({ type: "contacts", op: "import", items: [{ key: "email", text: "synthetic@example.test" }] }, popup);
    expect(natives.slice(-3).map(n => n.request?.op)).toEqual(["put", "list", "import"]);
    expect(contactCalls() - before).toBe(3);
  });

  test("code: unsupported with jarvis_owns_contacts: true is cached for get and choose, prevents repeat native calls, and preserves owned: true", async () => {
    installChrome();
    await import("../src/background.ts?fillflowcontacts-owned");
    nativeReply = () => unsupported(true);
    const before = contactCalls();
    const first = await ask(get, page);
    expect(first).toEqual(unsupported(true));
    expect(contactCalls() - before).toBe(1);

    nativeReply = () => { throw new Error("the host must not be asked again"); };
    const cachedGet = await ask({ ...get, key: "phone" }, page);
    const cachedChoose = await ask(choose, page);
    expect(cachedGet).toEqual(unsupported(true));
    expect(cachedChoose).toEqual(unsupported(true));
    expect(contactCalls() - before).toBe(1);

    // Preserves jarvis_owns_contacts: true so contacts.ts reports owned: true (not absent: true).
    const parsedGet = readGet(cachedGet);
    expect(parsedGet).toMatchObject({ status: "not_run", owned: true });
    expect(parsedGet.absent).toBeUndefined();
    const parsedChoose = readChoice(cachedChoose);
    expect(parsedChoose).toMatchObject({ status: "not_run" });
    expect(parsedChoose.absent).toBeUndefined();

    // Explicit user actions (put, list, import) still bypass the get/choose negative cache.
    nativeReply = () => ({ stored: true, status: "ok" });
    await ask({ type: "contacts", op: "put", key: "email", text: "synthetic@example.test" }, popup);
    await ask({ type: "contacts", op: "list" }, popup);
    await ask({ type: "contacts", op: "import", items: [{ key: "email", text: "synthetic@example.test" }] }, popup);
    expect(contactCalls() - before).toBe(4);
  });
});
