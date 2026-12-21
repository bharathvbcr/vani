// End-to-end background router tests for the split credential store:
// SenderContext-only origin derivation, browser-only AES-256-GCM enforcement,
// Mac app Keychain bridge, fail-closed unreachable behavior, explicit migration,
// and outbound AI request scrubbing.
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { CREDENTIALS_KEY, CREDENTIALS_SESSION_KEY } from "../src/credentials";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

const g = globalThis as Record<string, unknown>;
const saved = { chrome: g.chrome, browser: g.browser };
let listener: Listener | undefined;
const EXT = "chrome-extension://credtestextensionidxxxxxxxxxxxx/";
let local: Record<string, unknown> = {};
let session: Record<string, unknown> = {};
let nativeSent: Array<Record<string, unknown>> = [];
let nativeReply: ((m: Record<string, unknown>) => unknown) | undefined;

beforeAll(async () => {
  const on = { addListener() {} };
  g.browser = undefined;
  g.chrome = {
    runtime: {
      onMessage: { addListener(cb: Listener) { listener = cb; } },
      sendNativeMessage(_app: string, m: Record<string, unknown>, cb: (r: unknown) => void) {
        nativeSent.push(m);
        const runtime = (g.chrome as { runtime: { lastError?: { message: string } | undefined } }).runtime;
        if (nativeReply) {
          runtime.lastError = undefined;
          cb(nativeReply(m));
          return;
        }
        runtime.lastError = { message: "host not found" };
        cb(undefined);
        runtime.lastError = undefined;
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
      session: {
        get: async (k: string | string[]) => Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in session).map(x => [x, session[x]])),
        set: async (items: Record<string, unknown>) => { session = { ...session, ...items }; },
        remove: async (k: string | string[]) => { for (const x of Array.isArray(k) ? k : [k]) delete session[x]; },
      },
    },
    tabs: {
      onUpdated: on,
      onRemoved: on,
      query: async () => [],
      get: async () => { throw new Error("No tab"); },
      sendMessage: async () => undefined,
    },
    action: undefined,
    scripting: { executeScript: async () => [] },
    commands: { onCommand: on },
  };
  await import("../src/background.ts?credentials-bg");
});

afterAll(() => { g.chrome = saved.chrome; g.browser = saved.browser; });
beforeEach(() => { nativeSent = []; });

async function ask(msg: unknown, sender: object = {}): Promise<Record<string, unknown>> {
  const replies: unknown[] = [];
  let done: () => void = () => undefined;
  const answered = new Promise<void>(r => { done = r; });
  listener!(msg, sender, r => { replies.push(r); done(); });
  await Promise.race([answered, new Promise(r => setTimeout(r, 2000))]);
  return (replies[0] ?? {}) as Record<string, unknown>;
}

const popup = {};
const greenhouse = { tab: { id: 10, url: "https://boards.greenhouse.io/acme/jobs/1" }, frameId: 0, url: "https://boards.greenhouse.io/acme/jobs/1", origin: "https://boards.greenhouse.io" };
const workday = { tab: { id: 11, url: "https://acme.wd5.myworkdayjobs.com/careers" }, frameId: 0, url: "https://acme.wd5.myworkdayjobs.com/careers", origin: "https://acme.wd5.myworkdayjobs.com" };

describe("background credential handlers", () => {
  test("browser-only mode: mandatory encryption, SenderContext-only origin derivation, lock/unlock, no vaniBank writes", async () => {
    local = {};
    session = {};
    nativeReply = undefined;

    // Initially unconfigured/locked in browser-only mode.
    expect(await ask({ type: "credCheckOrigin" }, greenhouse)).toEqual({ state: "unconfigured" });
    expect(await ask({ type: "credGet" }, greenhouse)).toMatchObject({ code: "vault_locked" });
    expect(await ask({ type: "credPut", username: "a@example.test", password: "synthetic-pw-1" }, greenhouse)).toMatchObject({ code: "vault_locked" });

    // Page supplying its own origin is rejected before anything runs.
    expect(await ask({ type: "credCheckOrigin", origin: "https://evil.example" }, greenhouse)).toMatchObject({ code: "bad_request" });
    expect(await ask({ type: "credGet", origin: "https://evil.example" }, greenhouse)).toMatchObject({ code: "bad_request" });
    expect(await ask({ type: "credPut", origin: "https://evil.example", username: "a@example.test", password: "synthetic-pw-1" }, greenhouse)).toMatchObject({ code: "bad_request" });
    expect(await ask({ type: "credDelete", origin: "https://evil.example" }, greenhouse)).toMatchObject({ code: "bad_request" });

    // Unlock from popup initializes mandatory encrypted store.
    const unlocked = await ask({ type: "credUnlock", passphrase: "correct horse battery staple" }, popup);
    expect(unlocked).toMatchObject({
      ok: true,
      credentials: { mode: "browser", initialized: true, locked: false, migrationPending: false },
    });
    expect(session[CREDENTIALS_SESSION_KEY]).toBeDefined();

    // Prototype-inherited origin on a page message is ignored; SenderContext origin wins.
    const putMsg = Object.assign(Object.create({ origin: "https://evil.example" }), {
      type: "credPut",
      username: "synthetic.user@example.test",
      password: "SyntheticPortalPassword!99",
    });
    expect(await ask(putMsg, greenhouse)).toMatchObject({ ok: true });

    // Stored under vaniCredentials as AES-256-GCM envelope; plaintext never appears; vaniBank untouched.
    expect(local.vaniBank).toBeUndefined();
    const raw = JSON.stringify(local[CREDENTIALS_KEY]);
    expect(raw).toContain("AES-GCM");
    expect(raw).not.toContain("SyntheticPortalPassword!99");
    expect(raw).not.toContain("synthetic.user@example.test");

    // Passive credCheckOrigin returns state + username only, never password.
    const checked = await ask({ type: "credCheckOrigin" }, greenhouse);
    expect(checked).toEqual({ state: "ready", username: "synthetic.user@example.test" });
    expect(JSON.stringify(checked)).not.toContain("SyntheticPortalPassword!99");
    expect(await ask({ type: "credCheckOrigin" }, workday)).toEqual({ state: "none" });

    // Same origin reads back; different origin gets found: false.
    expect(await ask({ type: "credGet" }, greenhouse)).toMatchObject({
      found: true,
      origin: "https://boards.greenhouse.io",
      username: "synthetic.user@example.test",
      password: "SyntheticPortalPassword!99",
    });
    expect(await ask({ type: "credGet" }, workday)).toEqual({ found: false });

    // Popup can list origins.
    expect(await ask({ type: "credListOrigins" }, popup)).toEqual({ ok: true, origins: ["https://boards.greenhouse.io"] });

    // Lock clears session key and refuses subsequent reads.
    expect(await ask({ type: "credLock" }, popup)).toMatchObject({ ok: true });
    expect(session[CREDENTIALS_SESSION_KEY]).toBeUndefined();
    expect(await ask({ type: "credCheckOrigin" }, greenhouse)).toEqual({ state: "locked" });
    expect(await ask({ type: "credGet" }, greenhouse)).toMatchObject({ code: "vault_locked" });
  });

  test("Mac app mode: Keychain bridge over native messaging, explicit migration, and fail-closed unreachable", async () => {
    const keychain = new Map<string, { origin: string; username: string; password: string; updatedAt: string }>();
    nativeReply = m => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "credPut") {
        keychain.set(String(m.origin), {
          origin: String(m.origin),
          username: String(m.username),
          password: String(m.password),
          updatedAt: new Date().toISOString(),
        });
        return { ok: true };
      }
      if (m.op === "credGet") {
        const hit = keychain.get(String(m.origin));
        return hit ? { found: true, ...hit } : { found: false };
      }
      if (m.op === "credListOrigins") return { origins: [...keychain.keys()].sort() };
      if (m.op === "credDelete") return { ok: true, deleted: keychain.delete(String(m.origin)) };
      return { ok: true };
    };

    // Trigger Mac app detection via resetHome+credStatus.
    await ask({ type: "resetHome" }, popup);
    const status = await ask({ type: "credStatus" }, popup);
    expect(status).toMatchObject({
      ok: true,
      credentials: { mode: "mac-app", initialized: true, locked: false, migrationPending: true },
    });

    // Explicit migration moves browser vaniCredentials to Keychain and removes browser copy.
    const migrated = await ask({ type: "credMigrate", passphrase: "correct horse battery staple" }, popup);
    expect(migrated).toMatchObject({ ok: true, migrated: 1 });
    expect(local[CREDENTIALS_KEY]).toBeUndefined();
    expect(local.vaniBank).toBeUndefined();
    expect(keychain.get("https://boards.greenhouse.io")?.password).toBe("SyntheticPortalPassword!99");

    // Passive check in Mac app mode uses credListOrigins and never returns password.
    nativeSent = [];
    const macCheck = await ask({ type: "credCheckOrigin" }, greenhouse);
    expect(macCheck.state).toBe("ready");
    expect(JSON.stringify(macCheck)).not.toContain("SyntheticPortalPassword!99");
    expect(nativeSent.some(m => m.op === "credGet")).toBe(false);
    expect(await ask({ type: "credCheckOrigin" }, workday)).toEqual({ state: "none" });

    // Page reads from Keychain via exact SenderContext origin.
    expect(await ask({ type: "credGet" }, greenhouse)).toMatchObject({
      found: true,
      origin: "https://boards.greenhouse.io",
      username: "synthetic.user@example.test",
      password: "SyntheticPortalPassword!99",
    });

    // When Mac app becomes unreachable, credential reads/writes fail closed (never fall back to browser).
    nativeReply = undefined;
    expect(await ask({ type: "credCheckOrigin" }, greenhouse)).toEqual({ state: "unreachable" });
    expect(await ask({ type: "credGet" }, greenhouse)).toMatchObject({ code: "unreachable" });
    expect(await ask({ type: "credPut", username: "u@example.test", password: "pw" }, workday)).toMatchObject({ code: "unreachable" });
    expect(local[CREDENTIALS_KEY]).toBeUndefined();
  });
});
