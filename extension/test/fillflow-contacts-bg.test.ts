// Non-fresh Fill contacts get/choose calls cache a host's code "unsupported" reply in memory for a short TTL
// (CONTACTS_UNSUPPORTED_TTL_MS), preserving jarvis_owns_contacts. Popup list/put/import and AI Review's fresh: true
// calls always bypass the negative cache, never populate it, and clear it on any non-unsupported live reply.
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const savedGlobals = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
const natives: Array<{ op?: string; request?: { op?: string; key?: string } }> = [];
let nativeReply: (m: object) => unknown = () => undefined;
let now = 1_000_000;
let bgMod: typeof import("../src/background");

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
  bgMod = await import("../src/background.ts?fillflowcontacts");
});
beforeEach(() => {
  now = 1_000_000;
  bgMod.setContactsClock(() => now);
  bgMod.contactsUnsupported.clear();
});
afterAll(() => {
  bgMod?.setContactsClock(() => Date.now());
  bgMod?.contactsUnsupported.clear();
  g.chrome = savedGlobals.chrome;
  g.browser = savedGlobals.browser;
});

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

describe("contacts unsupported negative cache with bounded TTL and live bypass", () => {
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

  test("non-fresh get and choose reuse cached unsupported within TTL and query the host again once TTL expires", async () => {
    nativeReply = () => unsupported(false);
    const before = contactCalls();
    expect(await ask(get, page)).toEqual(unsupported(false));
    expect(contactCalls() - before).toBe(1);

    // Within TTL: non-fresh get and choose return cached reply without invoking native host.
    nativeReply = () => { throw new Error("the host must not be asked within TTL"); };
    now += bgMod.CONTACTS_UNSUPPORTED_TTL_MS - 1;
    expect(await ask(get, page)).toEqual(unsupported(false));
    expect(await ask(choose, page)).toEqual(unsupported(false));
    expect(await ask({ ...get, key: "phone" }, page)).toEqual(unsupported(false));
    expect(contactCalls() - before).toBe(1);

    // At expiresAt (now === start + TTL): cache expires automatically and next call hits the host.
    now += 1;
    nativeReply = () => ({ text: "synthetic@example.test" });
    expect(await ask(get, page)).toEqual({ text: "synthetic@example.test" });
    expect(contactCalls() - before).toBe(2);

    // Re-seed via choose, verify choose also expires after TTL.
    nativeReply = () => unsupported(false);
    expect(await ask(choose, page)).toEqual(unsupported(false));
    expect(contactCalls() - before).toBe(3);
    now += bgMod.CONTACTS_UNSUPPORTED_TTL_MS;
    nativeReply = () => ({ status: "none" });
    expect(await ask(choose, page)).toEqual({ status: "none" });
    expect(contactCalls() - before).toBe(4);
  });

  test("fresh: true on get and choose bypasses active cache, never populates it, and clears it on a non-unsupported reply", async () => {
    // With an empty cache, fresh: true receiving unsupported does not populate the cache.
    nativeReply = () => unsupported(false);
    const before = contactCalls();
    expect(await ask({ ...get, fresh: true }, page)).toEqual(unsupported(false));
    expect(await ask({ ...choose, fresh: true }, page)).toEqual(unsupported(false));
    expect(await ask(get, page)).toEqual(unsupported(false));
    expect(contactCalls() - before).toBe(3); // all 3 hit the host; only the 3rd (non-fresh) seeded the cache

    // Active cache now holds unsupported(false). fresh: true bypasses it; still unsupported keeps cache intact.
    expect(await ask({ ...get, fresh: true }, page)).toEqual(unsupported(false));
    expect(contactCalls() - before).toBe(4);
    nativeReply = () => { throw new Error("non-fresh get should still hit active cache"); };
    expect(await ask(get, page)).toEqual(unsupported(false));
    expect(contactCalls() - before).toBe(4);

    // Live non-unsupported reply on fresh: true get clears the cache immediately.
    nativeReply = () => ({ text: "synthetic@example.test" });
    expect(await ask({ ...get, fresh: true }, page)).toEqual({ text: "synthetic@example.test" });
    expect(contactCalls() - before).toBe(5);
    expect(await ask(get, page)).toEqual({ text: "synthetic@example.test" });
    expect(contactCalls() - before).toBe(6);

    // Same for fresh: true choose clearing an active cache.
    nativeReply = () => unsupported(false);
    expect(await ask(get, page)).toEqual(unsupported(false));
    expect(contactCalls() - before).toBe(7);
    nativeReply = () => ({ status: "none" });
    expect(await ask({ ...choose, fresh: true }, page)).toEqual({ status: "none" });
    expect(contactCalls() - before).toBe(8);
    nativeReply = () => ({ text: "synthetic@example.test" });
    expect(await ask(get, page)).toEqual({ text: "synthetic@example.test" });
    expect(contactCalls() - before).toBe(9);
  });

  test("list, put, and import always bypass the negative cache, never populate it, and clear it on any non-unsupported reply", async () => {
    const listMsg = { type: "contacts", op: "list" };
    const putMsg = { type: "contacts", op: "put", key: "email", text: "synthetic@example.test" };
    const importMsg = { type: "contacts", op: "import", items: [{ key: "email", text: "synthetic@example.test" }] };

    // Starting from empty cache: list or put receiving unsupported never populates contactsUnsupported.
    nativeReply = () => unsupported(false);
    let before = contactCalls();
    expect(await ask(listMsg, popup)).toEqual(unsupported(false));
    expect(await ask(putMsg, popup)).toEqual(unsupported(false));
    expect(await ask(get, page)).toEqual(unsupported(false));
    expect(contactCalls() - before).toBe(3);

    // Cache is now seeded by non-fresh get. list, put, and import still reach the host.
    before = contactCalls();
    expect(await ask(listMsg, popup)).toEqual(unsupported(false));
    expect(await ask(putMsg, popup)).toEqual(unsupported(false));
    expect(await ask(importMsg, popup)).toEqual(unsupported(false));
    expect(contactCalls() - before).toBe(3);
    // Because they returned unsupported, the non-fresh cache entry is still active.
    nativeReply = () => { throw new Error("non-fresh get should still hit cache"); };
    expect(await ask(get, page)).toEqual(unsupported(false));
    expect(contactCalls() - before).toBe(3);

    // Popup list receiving a live non-unsupported reply clears the cache so subsequent get/copyContactsOnce succeed.
    nativeReply = () => ({ keys: ["email"] });
    expect(await ask(listMsg, popup)).toEqual({ keys: ["email"] });
    nativeReply = () => ({ text: "synthetic@example.test" });
    expect(await ask(get, page)).toEqual({ text: "synthetic@example.test" });
    expect(contactCalls() - before).toBe(5);

    // Re-seed cache; popup put receiving a live non-unsupported reply clears the cache.
    nativeReply = () => unsupported(false);
    expect(await ask(get, page)).toEqual(unsupported(false));
    nativeReply = () => ({ stored: true });
    expect(await ask(putMsg, popup)).toEqual({ stored: true });
    nativeReply = () => ({ text: "synthetic@example.test" });
    expect(await ask(get, page)).toEqual({ text: "synthetic@example.test" });

    // Re-seed cache; any non-unsupported reply (including import or transient error) clears the cache.
    for (const liveReply of [{ stored: ["email"], failed: [] }, { stored: [], failed: ["email"] }, { error: "x", code: "unreachable" }]) {
      nativeReply = () => unsupported(false);
      await ask(get, page);
      nativeReply = () => liveReply;
      const beforeImport = contactCalls();
      await ask(importMsg, popup);
      expect(contactCalls() - beforeImport).toBe(1);
      nativeReply = () => ({ text: "synthetic@example.test" });
      expect(await ask(get, page)).toEqual({ text: "synthetic@example.test" });
      expect(contactCalls() - beforeImport).toBe(2);
    }
  });

  test("an unsupported reply with jarvis_owns_contacts: true is also cached for non-fresh get/choose and preserves jarvis_owns_contacts", async () => {
    nativeReply = () => unsupported(true);
    const before = contactCalls();
    expect(await ask(get, page)).toEqual(unsupported(true));
    expect(contactCalls() - before).toBe(1);
    nativeReply = () => { throw new Error("the host must not be asked again within TTL"); };
    expect(await ask(get, page)).toEqual(unsupported(true));
    expect(await ask(choose, page)).toEqual(unsupported(true));
    expect(contactCalls() - before).toBe(1);

    // Expires after TTL.
    now += bgMod.CONTACTS_UNSUPPORTED_TTL_MS;
    nativeReply = () => ({ text: "synthetic@example.test" });
    expect(await ask(get, page)).toEqual({ text: "synthetic@example.test" });
    expect(contactCalls() - before).toBe(2);
  });
});
