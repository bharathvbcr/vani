// clearBank, clearLocal and resetHome over the real background worker behind a fake Mac app. The owner can only
// clear what the worker actually reached: a Mac app that does not answer, or a bank that cannot be read, is an
// error and nothing is written (before, a failed read fell back to an empty bank and wiped the settings).
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
let local: Record<string, unknown> = {};
let nativeSent: Array<Record<string, unknown>> = [];
let hostGone = false;
let getFailures = 0;
let disabledHosts: string[] = [];
let macAnswers: Record<string, unknown> = {};
let putBank: { answers: Record<string, unknown>; settings: { disabledHosts: string[] } } | undefined;

function row(key: string, value: string): Record<string, unknown> {
  return { key, labels: [key], kind: "text", value: [value], sensitivity: "standard", signatures: [], uses: 1, fills: 0, updatedAt: "2026-05-01T00:00:00Z", review: false };
}

function host(m: Record<string, unknown>): unknown {
  switch (m.op) {
    case "ping": return { ok: true, protocol: 1, rev: 1 };
    case "get":
      if (getFailures > 0) { getFailures--; return { error: "bank read failed" }; }
      return { rev: 1, bank: { version: 1, answers: macAnswers, settings: { captureSelfId: false, disabledHosts } } };
    case "put": putBank = m.bank as typeof putBank; return { ok: true, rev: 2 };
    case "log": return { ok: true };
    default: return { error: "unknown op" };
  }
}

beforeAll(async () => {
  const on = { addListener() {} };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendNativeMessage(_app: string, m: Record<string, unknown>, cb: (r: unknown) => void) {
        nativeSent.push(m);
        const runtime = (g.chrome as { runtime: { lastError?: { message: string } } }).runtime;
        if (hostGone) {
          runtime.lastError = { message: "host not found" };
          cb(undefined);
          runtime.lastError = undefined;
          return;
        }
        queueMicrotask(() => cb(JSON.parse(JSON.stringify(host(m)))));
      },
      connectNative() { throw new Error("no host"); },
      getURL: (p: string) => "chrome-extension://testextensionidxxxxxxxxxxxxxxxx/" + p,
      getManifest: () => ({ version: "9.8.7" }),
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
    tabs: { onUpdated: on, onRemoved: on, query: async () => [], get: async () => { throw new Error("No tab"); }, sendMessage: async () => undefined },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: on },
  };
  await import("../src/background.ts?datalife-bg");
});
afterAll(async () => {
  hostGone = true;
  local = {};
  await ask({ type: "getBank", fresh: true }, {});
  g.chrome = saved.chrome;
  g.browser = saved.browser;
});
beforeEach(async () => {
  disabledHosts = ["blocked.example"];
  macAnswers = { city: row("city", "Berlin") };
  getFailures = 0;
  putBank = undefined;
  hostGone = true;
  await ask({ type: "getBank", fresh: true }, {});
  hostGone = false;
  local = {};
  nativeSent = [];
});

// eslint-disable-next-line @typescript-eslint/no-explicit-any
async function ask(msg: unknown, sender: object): Promise<any> {
  let reply: unknown;
  let done: () => void = () => undefined;
  const answered = new Promise<void>(r => { done = r; });
  listener!(msg, sender, r => { reply = r; done(); });
  await Promise.race([answered, new Promise(r => setTimeout(r, 2000))]);
  return reply;
}
const popup = {};
const page = { tab: { id: 3, url: "https://jobs.example/apply" }, frameId: 0, url: "https://jobs.example/apply" };
const puts = () => nativeSent.filter(m => m.op === "put");

describe("clearBank", () => {
  test("clears the answers and keeps the settings", async () => {
    expect((await ask({ type: "getBank", fresh: true }, popup)).mode).toBe("mac-app");
    const r = await ask({ type: "clearBank" }, popup);
    expect(r).toMatchObject({ ok: true });
    expect(putBank?.answers).toEqual({});
    expect(putBank?.settings.disabledHosts).toEqual(["blocked.example"]);
  });

  test("keeps the settings as the Mac app holds them now, not as an earlier read cached them", async () => {
    expect((await ask({ type: "getBank", fresh: true }, popup)).mode).toBe("mac-app"); // the worker now holds a copy
    disabledHosts = ["blocked.example", "added-elsewhere.example"]; // another writer changed them since
    expect(await ask({ type: "clearBank" }, popup)).toMatchObject({ ok: true });
    expect(putBank?.settings.disabledHosts).toEqual(["blocked.example", "added-elsewhere.example"]);
  });

  test("a bank read that fails is an error and nothing is written, never an empty bank over the settings", async () => {
    expect((await ask({ type: "getBank", fresh: true }, popup)).mode).toBe("mac-app");
    nativeSent = [];
    getFailures = 1;
    const r = await ask({ type: "clearBank" }, popup);
    expect(typeof r.error).toBe("string");
    expect(r.ok).toBeUndefined();
    expect(puts()).toEqual([]);
    expect(putBank).toBeUndefined();
  });

  test("a Mac app that stopped answering is an error, not a cleared browser copy", async () => {
    expect((await ask({ type: "getBank", fresh: true }, popup)).mode).toBe("mac-app");
    hostGone = true;
    await ask({ type: "getBank", fresh: true }, popup); // ends the trusted window
    nativeSent = [];
    const r = await ask({ type: "clearBank" }, popup);
    expect(typeof r.error).toBe("string");
    expect(r.ok).toBeUndefined();
    expect(puts()).toEqual([]);
    expect(local.vaniBank).toBeUndefined();
  });

  test("a page cannot ask for any of the three", async () => {
    expect((await ask({ type: "getBank", fresh: true }, popup)).mode).toBe("mac-app");
    nativeSent = [];
    for (const type of ["clearBank", "clearLocal", "resetHome"]) {
      const r = await ask({ type }, page);
      expect(r.ok).toBeUndefined();
      expect(typeof r.error).toBe("string");
    }
    expect(puts()).toEqual([]);
  });
});

describe("clearLocal and resetHome", () => {
  test("clearLocal removes the browser bank and markers and leaves other keys", async () => {
    local = { vaniBank: { version: 1 }, vaniBankMerged: "x", vaniBankHome: "mac-app", vaniContactsCopied: true, unrelated: "keep" };
    expect(await ask({ type: "clearLocal" }, popup)).toMatchObject({ ok: true });
    expect(local).toEqual({ unrelated: "keep" });
  });

  test("clearLocal rejects without includeVault when browser vault encryption is active and succeeds with includeVault: true", async () => {
    const encryptedEnvelope = { v: 1, kdf: "PBKDF2-SHA256", iterations: 2000, salt: "AAAA", iv: "BBBB", ct: "CCCC" };
    local = {
      vaniBank: encryptedEnvelope,
      vaniVaultPref: "encrypted",
      vaniBankMerged: "x",
      vaniBankHomeReset: true,
      vaniContactsCopied: true,
      unrelated: "keep",
    };

    const rejected = await ask({ type: "clearLocal" }, popup);
    expect(rejected.ok).toBeUndefined();
    expect(typeof rejected.error).toBe("string");
    expect(rejected.error).toMatch(/vault encryption is active/i);
    expect(local.vaniBank).toEqual(encryptedEnvelope);
    expect(local.vaniVaultPref).toBe("encrypted");
    expect(local.vaniContactsCopied).toBe(true);

    const malformed = await ask({ type: "clearLocal", includeVault: "yes" }, popup);
    expect(malformed.ok).toBeUndefined();
    expect(malformed.error).toMatch(/malformed clearLocal/i);

    const wiped = await ask({ type: "clearLocal", includeVault: true }, popup);
    expect(wiped).toMatchObject({ ok: true });
    expect(local).toEqual({ unrelated: "keep" });
  });

  test("resetHome removes only the Mac app link marker", async () => {
    local = { vaniBank: { version: 1 }, vaniBankHome: "mac-app" };
    expect(await ask({ type: "resetHome" }, popup)).toMatchObject({ ok: true });
    expect(local.vaniBankHome).toBeUndefined();
    expect(local.vaniBank).toBeDefined();
  });
});
