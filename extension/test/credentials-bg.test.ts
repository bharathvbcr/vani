// End-to-end background router tests for the split credential store:
// SenderContext-only origin derivation, browser-only AES-256-GCM enforcement,
// Mac app Keychain bridge, fail-closed unreachable behavior, explicit migration,
// and outbound AI request scrubbing.
import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { CREDENTIALS_KEY, CREDENTIALS_SESSION_KEY } from "../src/credentials";

type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;

// Fixtures are repeated words so that no scanner, and no reader, can take one for a real secret.
const words = (word: string): string => Array(3).fill(word).join("-");
const FAKE_PASS = words("banana");
const OTHER_PASS = words("guava");
const FAKE_PHRASE = words("melon");
const FAKE_USER = "mango.mango@example.test";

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
          const reply = nativeReply(m);
          if (reply !== undefined) {
            runtime.lastError = undefined;
            cb(reply);
            return;
          }
        }
        runtime.lastError = { message: "host not found" };
        cb(undefined);
        runtime.lastError = undefined;
      },
      connectNative() {
        const msgListeners: Array<(r: unknown) => void> = [];
        const discListeners: Array<() => void> = [];
        return {
          onMessage: { addListener(cb: (r: unknown) => void) { msgListeners.push(cb); } },
          onDisconnect: { addListener(cb: () => void) { discListeners.push(cb); } },
          disconnect() {},
          postMessage(m: Record<string, unknown>) {
            nativeSent.push(m);
            const runtime = (g.chrome as { runtime: { lastError?: { message: string } | undefined } }).runtime;
            if (nativeReply) {
              runtime.lastError = undefined;
              const reply = nativeReply(m);
              queueMicrotask(() => { for (const cb of msgListeners) cb(reply); });
              return;
            }
            runtime.lastError = { message: "host not found" };
            queueMicrotask(() => {
              for (const cb of discListeners) cb();
              runtime.lastError = undefined;
            });
          },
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
    await ask({ type: "resetHome" }, popup);

    // Initially locked in browser-only mode.
    expect(await ask({ type: "credGet" }, greenhouse)).toMatchObject({ code: "vault_locked" });
    expect(await ask({ type: "credPut", username: FAKE_USER, password: FAKE_PASS }, greenhouse)).toMatchObject({ code: "vault_locked" });

    // Page supplying its own origin is rejected before anything runs.
    expect(await ask({ type: "credGet", origin: "https://evil.example" }, greenhouse)).toMatchObject({ code: "bad_request" });
    expect(await ask({ type: "credPut", origin: "https://evil.example", username: FAKE_USER, password: FAKE_PASS }, greenhouse)).toMatchObject({ code: "bad_request" });
    expect(await ask({ type: "credDelete", origin: "https://evil.example" }, greenhouse)).toMatchObject({ code: "bad_request" });

    // Unlock from popup initializes mandatory encrypted store.
    const unlocked = await ask({ type: "credUnlock", passphrase: FAKE_PHRASE }, popup);
    expect(unlocked).toMatchObject({
      ok: true,
      credentials: { mode: "browser", initialized: true, locked: false, migrationPending: false },
    });
    expect(session[CREDENTIALS_SESSION_KEY]).toBeDefined();

    // Prototype-inherited origin on a page message is ignored; SenderContext origin wins.
    const putMsg = Object.assign(Object.create({ origin: "https://evil.example" }), {
      type: "credPut",
      username: FAKE_USER,
      password: FAKE_PASS,
    });
    expect(await ask(putMsg, greenhouse)).toMatchObject({ ok: true });

    // Stored under vaniCredentials as AES-256-GCM envelope; plaintext never appears; vaniBank untouched.
    expect(local.vaniBank).toBeUndefined();
    const raw = JSON.stringify(local[CREDENTIALS_KEY]);
    expect(raw).toContain("AES-GCM");
    expect(raw).not.toContain(FAKE_PASS);
    expect(raw).not.toContain(FAKE_USER);

    // Same origin reads back; different origin gets found: false; credCheck never exposes password.
    const checked = await ask({ type: "credCheck" }, greenhouse);
    expect(checked).toEqual({ state: "ready", username: FAKE_USER });
    expect(JSON.stringify(checked)).not.toContain(FAKE_PASS);
    expect(await ask({ type: "credCheck" }, workday)).toEqual({ state: "none" });
    // Subframe is refused on credCheck and credGet.
    const subframe = { tab: { id: 10, url: "https://boards.greenhouse.io/acme/jobs/1" }, frameId: 2, url: "https://boards.greenhouse.io/embed", origin: "https://boards.greenhouse.io" };
    expect(await ask({ type: "credCheck" }, subframe)).toMatchObject({ code: "bad_request" });
    expect(await ask({ type: "credGet" }, subframe)).toMatchObject({ code: "bad_request" });

    expect(await ask({ type: "credGet" }, greenhouse)).toMatchObject({
      found: true,
      origin: "https://boards.greenhouse.io",
      username: FAKE_USER,
      password: FAKE_PASS,
    });
    expect(await ask({ type: "credGet" }, workday)).toEqual({ found: false });

    // Popup can list origins and non-secret summaries.
    const listed = await ask({ type: "credListOrigins" }, popup);
    expect(listed).toMatchObject({
      ok: true,
      origins: ["https://boards.greenhouse.io"],
      items: [{ origin: "https://boards.greenhouse.io", username: FAKE_USER }],
    });
    expect(JSON.stringify(listed)).not.toContain(FAKE_PASS);

    // Lock clears session key and refuses subsequent reads.
    expect(await ask({ type: "credLock" }, popup)).toMatchObject({ ok: true });
    expect(session[CREDENTIALS_SESSION_KEY]).toBeUndefined();
    expect(await ask({ type: "credCheck" }, greenhouse)).toEqual({ state: "locked" });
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
      if (m.op === "credListOrigins") {
        const items = [...keychain.values()]
          .sort((a, b) => a.origin.localeCompare(b.origin))
          .map(({ origin, username, updatedAt }) => ({ origin, username, updatedAt }));
        return { origins: items.map(i => i.origin), items };
      }
      if (m.op === "credDelete") return { ok: true, removed: keychain.delete(String(m.origin)) };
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
    const migrated = await ask({ type: "credMigrate", passphrase: FAKE_PHRASE }, popup);
    expect(migrated).toMatchObject({ ok: true, migrated: 1 });
    expect(local[CREDENTIALS_KEY]).toBeUndefined();
    expect(local.vaniBank).toBeUndefined();
    expect(keychain.get("https://boards.greenhouse.io")?.password).toBe(FAKE_PASS);

    // Page reads from Keychain via exact SenderContext origin, and credCheck uses metadata-only listSummaries.
    expect(await ask({ type: "credCheck" }, greenhouse)).toEqual({
      state: "ready",
      username: FAKE_USER,
    });
    expect(await ask({ type: "credGet" }, greenhouse)).toMatchObject({
      found: true,
      origin: "https://boards.greenhouse.io",
      username: FAKE_USER,
      password: FAKE_PASS,
    });

    // When Mac app becomes unreachable, credential reads/writes fail closed (never fall back to browser).
    nativeReply = undefined;
    expect(await ask({ type: "credGet" }, greenhouse)).toMatchObject({ code: "unreachable" });
    expect(await ask({ type: "credPut", username: FAKE_USER, password: FAKE_PASS }, workday)).toMatchObject({ code: "unreachable" });
    expect(local[CREDENTIALS_KEY]).toBeUndefined();
  });

  test("outbound AI draft and jobStart scrub password and username after simulated service-worker restart", async () => {
    // Seed unlocked browser credential store, then re-import background.ts to simulate an MV3 worker restart
    // where in-memory activeByOrigin is empty while chrome.storage.session still holds the derived key.
    const browserFixtureUser = "papaya_papaya_99";
    const browserFixturePass = OTHER_PASS;
    const keychainFixtureUser = "kiwi_kiwi_88";
    const keychainFixturePass = words("lychee");
    local = {};
    session = {};
    nativeReply = undefined;
    await ask({ type: "resetHome" }, popup);
    await ask({ type: "credUnlock", passphrase: FAKE_PHRASE }, popup);
    await ask({
      type: "credPut",
      origin: "https://boards.greenhouse.io",
      username: browserFixtureUser,
      password: browserFixturePass,
    }, popup);

    // Simulate MV3 service-worker restart by importing a fresh instance of background.ts with the same local+session.
    let restartedListener: Listener | undefined;
    const prevAdd = (g.chrome as { runtime: { onMessage: { addListener: (cb: Listener) => void } } }).runtime.onMessage.addListener;
    (g.chrome as { runtime: { onMessage: { addListener: (cb: Listener) => void } } }).runtime.onMessage.addListener = (cb: Listener) => {
      restartedListener = cb;
    };
    await import("../src/background.ts?credentials-bg-restart-browser");
    (g.chrome as { runtime: { onMessage: { addListener: (cb: Listener) => void } } }).runtime.onMessage.addListener = prevAdd;

    async function askRestarted(msg: unknown, sender: object): Promise<Record<string, unknown>> {
      const replies: unknown[] = [];
      let done: () => void = () => undefined;
      const answered = new Promise<void>(r => { done = r; });
      restartedListener!(msg, sender, r => { replies.push(r); done(); });
      await Promise.race([answered, new Promise(r => setTimeout(r, 2000))]);
      return (replies[0] ?? {}) as Record<string, unknown>;
    }

    // Intercept outbound native draft and jobStart requests to verify secrets are scrubbed.
    const outbound: Array<Record<string, unknown>> = [];
    nativeReply = m => {
      if (m.op === "ping" || m.op === "get") return undefined;
      if (m.op === "draft" || m.op === "jobStart") {
        outbound.push(m);
        return m.op === "draft" ? { ok: true, draft: "stub", model: "test", evidenceItems: 0 } : { ok: true, job: "j1" };
      }
      if (m.op === "contacts") return { code: "unsupported", jarvis_owns_contacts: false };
      return { ok: true };
    };
    // Keep browser mode for storageMode() while native intercepts draft/jobStart.
    const longDesc = "We are hiring a Staff Software Engineer to build distributed systems, APIs, and developer tools at Acme Corp.";
    // A question containing a secret is refused before hitting the wire.
    const rBlocked = await askRestarted({
      type: "draft",
      question: `Tell us about ${browserFixturePass}`,
      job: { company: "Acme", title: "Engineer", description: longDesc },
    }, greenhouse);
    expect(rBlocked.ok).toBe(false);
    expect(outbound.length).toBe(0);

    // Outbound draft with secrets in company/title scrubs them to empty before sending over the wire.
    const rDraft = await askRestarted({
      type: "draft",
      question: "Why do you want to work at Acme?",
      job: { company: `Acme ${browserFixturePass}`, title: `Engineer ${browserFixtureUser}`, description: longDesc },
    }, greenhouse);
    // Outbound jobStart (suggest) with secrets in description lines and a field label scrubs them before sending.
    const rJob = await askRestarted({
      type: "jobStart",
      kind: "suggest",
      request: {
        job: { company: "Acme", title: "Engineer", description: `${longDesc}\nLeaked ${browserFixturePass}\nUser ${browserFixtureUser}` },
        fields: [
          { label: "Why are you interested in this role?", kind: "textarea" },
          { label: `Notes with ${browserFixturePass}`, kind: "textarea" },
        ],
      },
    }, greenhouse);

    const browserWire = JSON.stringify(outbound);
    expect([rDraft, rJob, outbound.length]).toEqual([expect.objectContaining({ ok: true }), expect.objectContaining({ ok: true }), 2]);
    expect(browserWire).not.toContain(browserFixturePass);
    expect(browserWire).not.toContain(browserFixtureUser);

    // Now test Mac app mode after a fresh worker restart: activeByOrigin is empty, Keychain holds origin credential.
    local = { vaniBankHome: "mac-app" };
    session = {};
    const macOutbound: Array<Record<string, unknown>> = [];
    nativeReply = m => {
      if (m.op === "ping") return { ok: true, protocol: 1 };
      if (m.op === "get") return { ok: true, rev: 1, bank: { version: 1, answers: {}, settings: { captureSelfId: false, disabledHosts: [] } } };
      if (m.op === "contacts") return { code: "unsupported", jarvis_owns_contacts: false };
      if (m.op === "credGet" && m.origin === "https://boards.greenhouse.io") {
        return {
          found: true,
          origin: "https://boards.greenhouse.io",
          username: keychainFixtureUser,
          password: keychainFixturePass,
          updatedAt: "2026-12-20T00:00:00.000Z",
        };
      }
      if (m.op === "draft" || m.op === "jobStart") {
        macOutbound.push(m);
        return m.op === "draft" ? { ok: true, draft: "stub", model: "test", evidenceItems: 0 } : { ok: true, job: "j2" };
      }
      return { ok: true };
    };

    let macRestartedListener: Listener | undefined;
    (g.chrome as { runtime: { onMessage: { addListener: (cb: Listener) => void } } }).runtime.onMessage.addListener = (cb: Listener) => {
      macRestartedListener = cb;
    };
    await import("../src/background.ts?credentials-bg-restart-mac");
    (g.chrome as { runtime: { onMessage: { addListener: (cb: Listener) => void } } }).runtime.onMessage.addListener = prevAdd;

    async function askMacRestarted(msg: unknown, sender: object): Promise<Record<string, unknown>> {
      const replies: unknown[] = [];
      let done: () => void = () => undefined;
      const answered = new Promise<void>(r => { done = r; });
      macRestartedListener!(msg, sender, r => { replies.push(r); done(); });
      await Promise.race([answered, new Promise(r => setTimeout(r, 2000))]);
      return (replies[0] ?? {}) as Record<string, unknown>;
    }

    const rMacDraft = await askMacRestarted({
      type: "draft",
      question: "Why do you want to join this engineering team?",
      job: { company: `Acme ${keychainFixturePass}`, title: `Engineer ${keychainFixtureUser}`, description: longDesc },
    }, greenhouse);
    const rMacJob = await askMacRestarted({
      type: "jobStart",
      kind: "draft",
      request: {
        question: "Why do you want to join this engineering team?",
        job: { company: "Acme", title: "Engineer", description: `${longDesc}\nSecret ${keychainFixturePass}\nLogin ${keychainFixtureUser}` },
      },
    }, greenhouse);

    const macWire = JSON.stringify(macOutbound);
    expect([rMacDraft, rMacJob, macOutbound.length]).toEqual([expect.objectContaining({ ok: true }), expect.objectContaining({ ok: true }), 2]);
    expect(macWire).not.toContain(keychainFixturePass);
    expect(macWire).not.toContain(keychainFixtureUser);
  });

  test("after a restart, one page sign-in does not leave the other saved passwords unscrubbed", async () => {
    local = {};
    session = {};
    nativeReply = undefined;
    await ask({ type: "resetHome" }, popup);
    await ask({ type: "credUnlock", passphrase: FAKE_PHRASE }, popup);
    await ask({ type: "credPut", origin: "https://boards.greenhouse.io", username: "mango_board_user", password: FAKE_PASS }, popup);
    await ask({ type: "credPut", origin: "https://acme.wd5.myworkdayjobs.com", username: "papaya_work_user", password: OTHER_PASS }, popup);

    const runtime = (g.chrome as { runtime: { onMessage: { addListener: (cb: Listener) => void } } }).runtime;
    const prevAdd = runtime.onMessage.addListener;
    let restarted: Listener | undefined;
    runtime.onMessage.addListener = cb => { restarted = cb; };
    await import("../src/background.ts?credentials-bg-restart-after-get");
    runtime.onMessage.addListener = prevAdd;
    const askRestarted = async (msg: unknown, sender: object): Promise<Record<string, unknown>> => {
      const reply = new Promise<unknown>(resolve => { restarted!(msg, sender, resolve); });
      return (await Promise.race([reply, new Promise(r => setTimeout(r, 2000))]) ?? {}) as Record<string, unknown>;
    };

    const outbound: Array<Record<string, unknown>> = [];
    nativeReply = m => {
      if (m.op === "ping" || m.op === "get") return undefined;
      if (m.op === "draft") {
        outbound.push(m);
        return { ok: true, draft: "stub", model: "test", evidenceItems: 0 };
      }
      if (m.op === "contacts") return { code: "unsupported", jarvis_owns_contacts: false };
      return { ok: true };
    };
    expect(await askRestarted({ type: "credGet" }, greenhouse)).toMatchObject({ found: true });
    expect(await askRestarted({
      type: "draft",
      question: "Why do you want to work at Acme?",
      job: { company: `Acme ${OTHER_PASS}`, title: "Engineer", description: "We are hiring an engineer to build developer tools." },
    }, greenhouse)).toMatchObject({ ok: true });
    expect(outbound.length).toBe(1);
    expect(JSON.stringify(outbound)).not.toContain(OTHER_PASS);
  });
});
