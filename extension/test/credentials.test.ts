import { describe, expect, test } from "bun:test";
import { exportBank } from "../src/bank";
import {
  CREDENTIALS_KEY,
  CREDENTIALS_SESSION_KEY,
  CredentialOriginError,
  LEGACY_SIGNIN_CREDS_KEY,
  createCredentialStore,
  normalizeOrigin,
} from "../src/credentials";
import { buildAutofillRequest } from "../src/autofilljob";
import { checkSender, checkToBackground, senderContext } from "../src/messages";
import { credentialSecrets, holdsSecret, loginIdentifierWording, scrub, scrubJobInfo } from "../src/privacy";
import { BankUnreachableError, type LocalArea, type SessionArea, VaultDecryptionError, VaultLockedError, createStore } from "../src/store";
import { emptyBank } from "../src/types";
import { deriveVaultKey, encryptEnvelopeJson, generateSalt, isEncryptedEnvelope } from "../src/vault";

// Fixtures are repeated words so that no scanner, and no reader, can take one for a real secret.
const PASS_A = "banana-banana-banana";
const PASS_B = "guava-guava-guava";
const PHRASE = "melon melon melon melon";
const LEGACY_PHRASE = "papaya papaya papaya";
const WRONG_PHRASE = "kiwi kiwi kiwi kiwi";

function memLocal(initial: Record<string, unknown> = {}): LocalArea & { data: Record<string, unknown> } {
  const data: Record<string, unknown> = { ...initial };
  return {
    data,
    get: async k => (Object.hasOwn(data, k) ? { [k]: data[k] } : {}),
    set: async items => { Object.assign(data, items); },
    remove: async k => { delete data[k]; },
  };
}

function memSession(initial: Record<string, unknown> = {}): SessionArea & { data: Record<string, unknown> } {
  const data: Record<string, unknown> = { ...initial };
  return {
    data,
    get: async k => (Object.hasOwn(data, k) ? { [k]: data[k] } : {}),
    set: async items => { Object.assign(data, items); },
    remove: async k => { delete data[k]; },
  };
}

describe("normalizeOrigin exact-origin enforcement", () => {
  test("accepts canonical http(s) origins and rejects paths, queries, userinfo, and non-http(s)", () => {
    expect(normalizeOrigin("https://acme.myworkdayjobs.com")).toBe("https://acme.myworkdayjobs.com");
    expect(normalizeOrigin("https://portal.example.com:8443")).toBe("https://portal.example.com:8443");
    expect(normalizeOrigin("http://localhost:3000")).toBe("http://localhost:3000");

    for (const bad of [
      "",
      "https://acme.myworkdayjobs.com/",
      "https://acme.myworkdayjobs.com/login",
      "https://acme.myworkdayjobs.com?next=/",
      "https://acme.myworkdayjobs.com#frag",
      "https://user:pass@acme.myworkdayjobs.com",
      "https://acme.myworkdayjobs.com:443",
      "http://example.com:80",
      "javascript:alert(1)",
      "file:///etc/passwd",
      "chrome-extension://abcdefghijklmnop",
      "null",
    ]) {
      expect(normalizeOrigin(bad)).toBeNull();
    }
  });
});

describe("browser-only mandatory AES-256-GCM credential store", () => {
  test("stores only AES-256-GCM ciphertext in vaniCredentials and caches key only in session storage", async () => {
    const local = memLocal();
    const session = memSession();
    const creds = createCredentialStore({
      storageMode: async () => "browser",
      nativeCall: async () => { throw new Error("should not call native in browser mode"); },
      local,
      session,
      iterations: 1_000,
    });

    // Locked before unlock.
    expect(await creds.status()).toEqual({ mode: "browser", locked: true, initialized: false, migrationPending: false });
    await expect(creds.put("https://acme.myworkdayjobs.com", "alice@example.test", PASS_A)).rejects.toBeInstanceOf(VaultLockedError);
    await expect(creds.get("https://acme.myworkdayjobs.com")).rejects.toBeInstanceOf(VaultLockedError);

    // Passphrase length enforced.
    await expect(creds.unlock("short")).rejects.toThrow("at least 8");

    // Unlock initializes mandatory encrypted envelope.
    await creds.unlock(PHRASE);
    expect(await creds.status()).toEqual({ mode: "browser", locked: false, initialized: true, migrationPending: false });
    expect(isEncryptedEnvelope(local.data[CREDENTIALS_KEY])).toBe(true);
    expect(session.data[CREDENTIALS_SESSION_KEY]).toBeDefined();

    // Put & get exact origin.
    await creds.put("https://acme.myworkdayjobs.com", "alice@example.test", PASS_A);
    const rawStored = JSON.stringify(local.data);
    expect(rawStored).not.toContain("alice@example.test");
    expect(rawStored).not.toContain(PASS_A);
    expect(rawStored).not.toContain("acme.myworkdayjobs.com");
    expect(local.data["vaniBank"]).toBeUndefined();

    const got = await creds.get("https://acme.myworkdayjobs.com");
    expect(got?.username).toBe("alice@example.test");
    expect(got?.password).toBe(PASS_A);
    expect(await creds.get("https://other.myworkdayjobs.com")).toBeNull();
    expect(await creds.listOrigins()).toEqual(["https://acme.myworkdayjobs.com"]);

    // Session key survives worker restart (new store instance with same local+session).
    const restarted = createCredentialStore({
      storageMode: async () => "browser",
      nativeCall: async () => { throw new Error("no native"); },
      local,
      session,
      iterations: 1_000,
    });
    expect((await restarted.get("https://acme.myworkdayjobs.com"))?.password).toBe(PASS_A);

    // Lock clears session key and requires passphrase again.
    await restarted.lock();
    expect(session.data[CREDENTIALS_SESSION_KEY]).toBeUndefined();
    expect(restarted.activeSecrets()).toEqual([]);
    await expect(restarted.get("https://acme.myworkdayjobs.com")).rejects.toBeInstanceOf(VaultLockedError);

    // Wrong passphrase fails closed.
    await expect(restarted.unlock(WRONG_PHRASE)).rejects.toBeInstanceOf(VaultDecryptionError);

    // Correct passphrase unlocks again and delete removes entry.
    await restarted.unlock(PHRASE);
    expect(await restarted.delete("https://acme.myworkdayjobs.com")).toEqual({ removed: true });
    expect(await restarted.listOrigins()).toEqual([]);
  });

  test("rejects plaintext data placed under vaniCredentials (no plaintext fallback)", async () => {
    const local = memLocal({
      [CREDENTIALS_KEY]: { v: 1, items: { "https://acme.myworkdayjobs.com": { username: "a", password: "b" } } },
    });
    const session = memSession();
    const creds = createCredentialStore({
      storageMode: async () => "browser",
      nativeCall: async () => ({}),
      local,
      session,
      iterations: 1_000,
    });
    await expect(creds.unlock(PHRASE)).rejects.toBeInstanceOf(VaultDecryptionError);
  });
});

describe("Mac app Keychain bridge and fail-closed behavior", () => {
  test("routes credPut/credGet/credListOrigins/credDelete over native messaging with zero writes to bank.json or chrome.storage.local", async () => {
    const local = memLocal();
    const session = memSession();
    const keychain = new Map<string, { origin: string; username: string; password: string; updatedAt: string }>();
    const bankOps: string[] = [];

    const nativeCall = async (msg: object): Promise<unknown> => {
      const m = msg as Record<string, unknown>;
      if (m.op === "put" || m.op === "patch" || m.op === "log" || m.op === "fillReport") {
        bankOps.push(String(m.op));
      }
      switch (m.op) {
        case "credPut": {
          const rec = {
            origin: String(m.origin),
            username: String(m.username),
            password: String(m.password),
            updatedAt: "2026-12-16T00:00:00.000Z",
          };
          keychain.set(rec.origin, rec);
          return { ok: true, origin: rec.origin, updatedAt: rec.updatedAt };
        }
        case "credGet": {
          const rec = keychain.get(String(m.origin));
          return rec ? { found: true, ...rec } : { found: false };
        }
        case "credListOrigins":
          return { origins: [...keychain.keys()].sort() };
        case "credDelete":
          return { ok: true, removed: keychain.delete(String(m.origin)) };
        default:
          return { error: "unexpected op" };
      }
    };

    const creds = createCredentialStore({
      storageMode: async () => "mac-app",
      nativeCall,
      local,
      session,
    });

    await creds.put("https://acme.myworkdayjobs.com", "alice@example.test", PASS_A);
    expect(await creds.get("https://acme.myworkdayjobs.com")).toEqual({
      origin: "https://acme.myworkdayjobs.com",
      username: "alice@example.test",
      password: PASS_A,
      updatedAt: "2026-12-16T00:00:00.000Z",
    });
    expect(await creds.listOrigins()).toEqual(["https://acme.myworkdayjobs.com"]);
    expect(await creds.delete("https://acme.myworkdayjobs.com")).toEqual({ removed: true });
    expect(await creds.get("https://acme.myworkdayjobs.com")).toBeNull();

    // Zero writes to bank or browser storage.
    expect(bankOps).toEqual([]);
    expect(local.data).toEqual({});
    expect(session.data).toEqual({});
  });

  test("fails closed with BankUnreachableError when Mac app is linked (homeIsMacApp) and unreachable", async () => {
    const local = memLocal({ vaniBankHome: "mac-app" });
    const session = memSession();
    const bankStore = createStore({
      transport: async () => { throw new Error("native host not running"); },
      local,
      session,
    });
    const creds = createCredentialStore({
      storageMode: () => bankStore.storageMode(),
      nativeCall: async () => ({ error: "unreachable", code: "unreachable" }),
      local,
      session,
    });

    await expect(creds.get("https://acme.myworkdayjobs.com")).rejects.toBeInstanceOf(BankUnreachableError);
    await expect(creds.put("https://acme.myworkdayjobs.com", "alice", PASS_A)).rejects.toBeInstanceOf(BankUnreachableError);
    await expect(creds.listOrigins()).rejects.toBeInstanceOf(BankUnreachableError);
    await expect(creds.delete("https://acme.myworkdayjobs.com")).rejects.toBeInstanceOf(BankUnreachableError);
    // Must never silently fall back to browser storage.
    expect(local.data[CREDENTIALS_KEY]).toBeUndefined();
  });
});

describe("browser-to-Keychain explicit migration", () => {
  test("decrypts vaniCredentials, transfers to Keychain via credPut, removes browser copy, and never touches bank.json", async () => {
    const local = memLocal();
    const session = memSession();
    let mode: "browser" | "mac-app" = "browser";
    const keychain = new Map<string, { username: string; password: string }>();
    let bankWrites = 0;

    const creds = createCredentialStore({
      storageMode: async () => mode,
      nativeCall: async msg => {
        const m = msg as Record<string, unknown>;
        if (m.op === "put" || m.op === "patch") bankWrites++;
        if (m.op === "credListOrigins") return { origins: [...keychain.keys()] };
        if (m.op === "credPut") {
          keychain.set(String(m.origin), { username: String(m.username), password: String(m.password) });
          return { ok: true, origin: m.origin, updatedAt: "2026-12-16T00:00:00.000Z" };
        }
        return { error: "unexpected" };
      },
      local,
      session,
      iterations: 1_000,
    });

    // Save two credentials in browser-only mode.
    await creds.unlock(PHRASE);
    await creds.put("https://acme.myworkdayjobs.com", "alice@example.test", PASS_A);
    await creds.put("https://boards.greenhouse.io", "alice_gh", PASS_B);
    await creds.lock();

    // User installs Mac app -> mode switches to mac-app.
    mode = "mac-app";
    expect((await creds.status()).migrationPending).toBe(true);

    // Wrong passphrase leaves browser copy intact.
    await expect(creds.migrateToKeychain(WRONG_PHRASE)).rejects.toBeInstanceOf(VaultDecryptionError);
    expect(local.data[CREDENTIALS_KEY]).toBeDefined();
    expect(keychain.size).toBe(0);

    // Correct passphrase migrates both to Keychain and removes browser copy.
    const res = await creds.migrateToKeychain(PHRASE);
    expect(res).toEqual({
      migrated: 2,
      origins: ["https://acme.myworkdayjobs.com", "https://boards.greenhouse.io"],
    });
    expect(keychain.get("https://acme.myworkdayjobs.com")).toEqual({ username: "alice@example.test", password: PASS_A });
    expect(keychain.get("https://boards.greenhouse.io")).toEqual({ username: "alice_gh", password: PASS_B });
    expect(local.data[CREDENTIALS_KEY]).toBeUndefined();
    expect(session.data[CREDENTIALS_SESSION_KEY]).toBeUndefined();
    expect((await creds.status()).migrationPending).toBe(false);
    expect(bankWrites).toBe(0);
  });

  test("preserves browser copy if a Keychain credPut fails mid-migration", async () => {
    const local = memLocal();
    const session = memSession();
    let mode: "browser" | "mac-app" = "browser";
    const creds = createCredentialStore({
      storageMode: async () => mode,
      nativeCall: async msg => (msg as { op?: string }).op === "credListOrigins"
        ? { origins: [] }
        : { error: "keychain locked", code: "keychain" },
      local,
      session,
      iterations: 1_000,
    });
    await creds.unlock(PHRASE);
    await creds.put("https://acme.myworkdayjobs.com", "alice@example.test", PASS_A);
    mode = "mac-app";
    await expect(creds.migrateToKeychain(PHRASE)).rejects.toThrow("keychain locked");
    expect(local.data[CREDENTIALS_KEY]).toBeDefined();
  });

  test("migrates legacy vaniSigninCreds into encrypted vaniCredentials (browser-only) and into Keychain (mac-app) without plaintext fallback", async () => {
    const salt = generateSalt();
    const key = await deriveVaultKey(LEGACY_PHRASE, salt, 1_000);
    const legacyEnvelope = await encryptEnvelopeJson(
      {
        v: 1,
        entries: {
          "https://acme.myworkdayjobs.com": {
            origin: "https://acme.myworkdayjobs.com",
            username: "legacy_user@example.test",
            password: PASS_A,
            updatedAt: "2026-12-01T00:00:00.000Z",
          },
        },
      },
      key,
      salt,
      1_000,
    );

    // 1. Browser-only migration: vaniSigninCreds -> vaniCredentials.
    const localBrowser = memLocal({ [LEGACY_SIGNIN_CREDS_KEY]: legacyEnvelope });
    const sessionBrowser = memSession();
    const browserStore = createCredentialStore({
      storageMode: async () => "browser",
      nativeCall: async () => ({}),
      local: localBrowser,
      session: sessionBrowser,
      iterations: 1_000,
    });
    expect(await browserStore.status()).toMatchObject({
      mode: "browser",
      initialized: false,
      locked: true,
      legacyMigrationPending: true,
    });
    // Wrong passphrase leaves legacy key untouched.
    await expect(browserStore.migrate(WRONG_PHRASE)).rejects.toBeInstanceOf(VaultDecryptionError);
    expect(localBrowser.data[LEGACY_SIGNIN_CREDS_KEY]).toBeDefined();
    expect(localBrowser.data[CREDENTIALS_KEY]).toBeUndefined();

    // Correct passphrase migrates into encrypted vaniCredentials and deletes vaniSigninCreds.
    const migratedBrowser = await browserStore.migrate(LEGACY_PHRASE);
    expect(migratedBrowser).toEqual({ migrated: 1, origins: ["https://acme.myworkdayjobs.com"] });
    expect(localBrowser.data[LEGACY_SIGNIN_CREDS_KEY]).toBeUndefined();
    expect(isEncryptedEnvelope(localBrowser.data[CREDENTIALS_KEY])).toBe(true);
    expect(await browserStore.checkOrigin("https://acme.myworkdayjobs.com")).toEqual({
      state: "ready",
      username: "legacy_user@example.test",
    });
    expect((await browserStore.get("https://acme.myworkdayjobs.com"))?.password).toBe(PASS_A);

    // 2. Plaintext legacy value is rejected (zero plaintext fallback).
    const localPlain = memLocal({
      [LEGACY_SIGNIN_CREDS_KEY]: { v: 1, entries: { "https://acme.myworkdayjobs.com": { username: "a", password: "b" } } },
    });
    const plainStore = createCredentialStore({
      storageMode: async () => "browser",
      nativeCall: async () => ({}),
      local: localPlain,
      session: memSession(),
      iterations: 1_000,
    });
    await expect(plainStore.migrate(LEGACY_PHRASE)).rejects.toBeInstanceOf(VaultDecryptionError);
    expect(localPlain.data[LEGACY_SIGNIN_CREDS_KEY]).toBeDefined();

    // 3. Mac app mode migration: vaniSigninCreds -> Keychain directly.
    const localMac = memLocal({ [LEGACY_SIGNIN_CREDS_KEY]: legacyEnvelope });
    const keychain = new Map<string, { username: string; password: string }>();
    const macStore = createCredentialStore({
      storageMode: async () => "mac-app",
      nativeCall: async msg => {
        const m = msg as Record<string, unknown>;
        if (m.op === "credListOrigins") return { origins: [...keychain.keys()] };
        if (m.op === "credPut") {
          keychain.set(String(m.origin), { username: String(m.username), password: String(m.password) });
          return { ok: true, origin: m.origin, updatedAt: "2026-12-20T00:00:00.000Z" };
        }
        return { error: "unexpected" };
      },
      local: localMac,
      session: memSession(),
      iterations: 1_000,
    });
    expect(await macStore.status()).toMatchObject({ mode: "mac-app", migrationPending: true, legacyMigrationPending: true });
    const migratedMac = await macStore.migrate(LEGACY_PHRASE);
    expect(migratedMac).toEqual({ migrated: 1, origins: ["https://acme.myworkdayjobs.com"] });
    expect(localMac.data[LEGACY_SIGNIN_CREDS_KEY]).toBeUndefined();
    expect(keychain.get("https://acme.myworkdayjobs.com")).toEqual({
      username: "legacy_user@example.test",
      password: PASS_A,
    });
  });
});

describe("sender policy, exact-origin enforcement, and privacy/AI isolation", () => {
  test("checkSender refuses page-supplied origin on credGet, credPut, and credDelete", () => {
    const extRoot = "chrome-extension://testext/";
    const pageCtx = senderContext(
      { tab: { id: 1, url: "https://acme.myworkdayjobs.com/en-US/jobs" }, frameId: 0, url: "https://acme.myworkdayjobs.com/en-US/jobs", origin: "https://acme.myworkdayjobs.com" },
      extRoot,
    );
    const popupCtx = senderContext({}, extRoot);

    for (const msg of [
      { type: "credGet", origin: "https://evil.example" },
      { type: "credPut", origin: "https://evil.example", username: "a", password: "b" },
      { type: "credDelete", origin: "https://evil.example" },
    ]) {
      const checked = checkToBackground(msg);
      expect("msg" in checked).toBe(true);
      if ("msg" in checked) {
        expect(checkSender(checked.msg, pageCtx)?.code).toBe("bad_request");
        expect(checkSender(checked.msg, popupCtx)).toBeNull();
      }
    }

    // Without origin, page sender is allowed (background derives origin from SenderContext).
    for (const msg of [
      { type: "credGet" },
      { type: "credPut", username: "alice", password: PASS_A },
      { type: "credDelete" },
    ]) {
      const checked = checkToBackground(msg);
      expect("msg" in checked).toBe(true);
      if ("msg" in checked) {
        expect(checkSender(checked.msg, pageCtx)).toBeNull();
      }
    }

    // Subframes are refused on credCheck, credGet, credPut, and credDelete.
    const subCtx = senderContext(
      { tab: { id: 1, url: "https://acme.myworkdayjobs.com/en-US/jobs" }, frameId: 2, url: "https://acme.myworkdayjobs.com/embed", origin: "https://acme.myworkdayjobs.com" },
      extRoot,
    );
    for (const msg of [
      { type: "credCheck" },
      { type: "credGet" },
      { type: "credPut", username: "alice", password: PASS_A },
      { type: "credDelete" },
    ]) {
      const checked = checkToBackground(msg);
      expect("msg" in checked).toBe(true);
      if ("msg" in checked) {
        expect(checkSender(checked.msg, subCtx)?.code).toBe("bad_request");
      }
    }

    // Popup-only credential management ops are refused from pages.
    for (const msg of [
      { type: "credStatus" },
      { type: "credListOrigins" },
      { type: "credUnlock", passphrase: PHRASE },
      { type: "credLock" },
      { type: "credReset" },
      { type: "credMigrate", passphrase: PHRASE },
    ]) {
      const checked = checkToBackground(msg);
      expect("msg" in checked).toBe(true);
      if ("msg" in checked) {
        expect(checkSender(checked.msg, pageCtx)?.code).toBe("bad_request");
        expect(checkSender(checked.msg, popupCtx)).toBeNull();
      }
    }
  });

  test("privacy.ts scrubs credential passwords and login-identifier tokens; exportBank and buildAutofillRequest never leak them", () => {
    const secrets = credentialSecrets([{ username: "alice_workday99", password: PASS_B }]);
    expect(holdsSecret("Welcome alice_workday99 to portal", secrets)).toBe(true);
    expect(holdsSecret(`Leaked token: ${PASS_B} here`, secrets)).toBe(true);
    expect(holdsSecret("Ordinary engineering question", secrets)).toBe(false);
    expect(loginIdentifierWording("Portal Username")).toBe(true);
    expect(loginIdentifierWording("Login ID")).toBe(true);
    expect(loginIdentifierWording("Years of Go")).toBe(false);

    const scrubbedObj = scrub({ note: `Pass is ${PASS_B}`, user: "Signed in as alice_workday99", safe: "5 years" }, [], secrets);
    expect(scrubbedObj).toEqual({ note: "", user: "", safe: "5 years" });

    const job = scrubJobInfo(
      { company: "Acme", title: "Engineer", description: `Great role\nDebug: ${PASS_B}\nUser: alice_workday99\nRemote friendly` },
      [],
      200,
      300,
      10_000,
      secrets,
    );
    expect(job.description).toBe("Great role\nRemote friendly");

    // exportBank never contains credentials.
    const exported = exportBank(emptyBank());
    expect(exported).not.toContain(PASS_B);
    expect(exported).not.toContain("alice_workday99");

    // buildAutofillRequest never includes credential passwords or usernames even if they appear in page text.
    const built = buildAutofillRequest(
      [
        {
          info: {
            kind: "text",
            label: "Why do you want to work here?",
            name: "why",
            autocomplete: "",
            automationId: "",
            options: [],
            required: false,
            value: [`My password ${PASS_B} leaked into text`],
          },
          value: [`My password ${PASS_B} leaked into text`],
        },
        {
          info: {
            kind: "text",
            label: "Years of experience",
            name: "yoe",
            autocomplete: "",
            automationId: "",
            options: [],
            required: false,
            value: ["7"],
          },
          value: ["7"],
        },
      ],
      {
        provider: "manvi",
        job: { company: "Acme", title: "Engineer", description: `Role\n${PASS_B}\nalice_workday99\nBuild systems` },
        href: "https://acme.myworkdayjobs.com/apply",
        bank: emptyBank(),
        credentials: [{ username: "alice_workday99", password: PASS_B }],
      },
    );
    expect(built.ok).toBe(true);
    if (built.ok) {
      const wire = JSON.stringify(built.built.request);
      expect(wire).not.toContain(PASS_B);
      expect(wire).not.toContain("alice_workday99");
      expect(wire).toContain("Build systems");
      expect(wire).toContain("Years of experience");
    }
  });
});

/** A Mac-app store over an in-memory Keychain, fed by the two browser stores a migration reads. */
async function macFixture(opts: {
  held?: Array<[string, string]>;
  current?: Array<[string, string]>;
  legacy?: Array<[string, string]>;
  legacyPhrase?: string;
  listReply?: unknown;
}) {
  const local = memLocal();
  const session = memSession();
  let mode: "browser" | "mac-app" = "browser";
  const keychain = new Map<string, string>(opts.held ?? []);
  const ops: string[] = [];
  const creds = createCredentialStore({
    storageMode: async () => mode,
    nativeCall: async msg => {
      const m = msg as Record<string, unknown>;
      ops.push(String(m.op));
      if (m.op === "credListOrigins") return opts.listReply ?? { origins: [...keychain.keys()] };
      if (m.op === "credPut") {
        keychain.set(String(m.origin), String(m.password));
        return { ok: true };
      }
      return { error: "unexpected" };
    },
    local,
    session,
    iterations: 1_000,
  });
  if (opts.current) {
    await creds.unlock(PHRASE);
    for (const [origin, password] of opts.current) await creds.put(origin, "mango_user", password);
    await creds.lock();
  }
  if (opts.legacy) {
    const salt = generateSalt();
    const key = await deriveVaultKey(opts.legacyPhrase ?? PHRASE, salt, 1_000);
    const entries = Object.fromEntries(opts.legacy.map(([origin, password]) => [origin, { origin, username: "mango_user", password }]));
    local.data[LEGACY_SIGNIN_CREDS_KEY] = await encryptEnvelopeJson({ v: 1, entries }, key, salt, 1_000);
  }
  mode = "mac-app";
  return { creds, local, keychain, ops };
}

const ORIGIN_A = "https://a.myworkdayjobs.com";
const ORIGIN_B = "https://b.myworkdayjobs.com";

describe("Keychain migration never overwrites a newer entry", () => {
  test("an entry already in the Keychain wins over the browser and legacy copies", async () => {
    const f = await macFixture({
      held: [[ORIGIN_A, "held-held-held"]],
      current: [[ORIGIN_A, PASS_A]],
      legacy: [[ORIGIN_A, PASS_B], [ORIGIN_B, PASS_B]],
    });
    expect(await f.creds.migrate(PHRASE)).toEqual({ migrated: 1, origins: [ORIGIN_B] });
    expect([...f.keychain]).toEqual([[ORIGIN_A, "held-held-held"], [ORIGIN_B, PASS_B]]);
    expect(f.local.data[CREDENTIALS_KEY]).toBeUndefined();
    expect(f.local.data[LEGACY_SIGNIN_CREDS_KEY]).toBeUndefined();
  });

  test("the current browser copy wins over the legacy one", async () => {
    const f = await macFixture({ current: [[ORIGIN_A, PASS_A]], legacy: [[ORIGIN_A, PASS_B]] });
    expect(await f.creds.migrate(PHRASE)).toEqual({ migrated: 1, origins: [ORIGIN_A] });
    expect(f.keychain.get(ORIGIN_A)).toBe(PASS_A);
  });

  test("an unreadable Keychain list writes nothing and keeps both browser copies", async () => {
    for (const listReply of [{ error: "keychain locked", code: "keychain" }, { ok: true }]) {
      const f = await macFixture({ current: [[ORIGIN_A, PASS_A]], legacy: [[ORIGIN_B, PASS_B]], listReply });
      await expect(f.creds.migrate(PHRASE)).rejects.toThrow();
      expect(f.ops).not.toContain("credPut");
      expect(f.local.data[CREDENTIALS_KEY]).toBeDefined();
      expect(f.local.data[LEGACY_SIGNIN_CREDS_KEY]).toBeDefined();
    }
  });
});

describe("Keychain migration reports a legacy store it could not decrypt", () => {
  test("moves the current store, reports the failure, keeps the legacy store, and a retry finishes", async () => {
    const f = await macFixture({ current: [[ORIGIN_A, PASS_A]], legacy: [[ORIGIN_B, PASS_B]], legacyPhrase: LEGACY_PHRASE });
    const failure = await f.creds.migrate(PHRASE).then(() => null, (e: unknown) => e as Error);
    expect(failure).toBeInstanceOf(VaultDecryptionError);
    expect(failure?.message).toContain("Moved 1 saved sign-in");
    expect(failure?.message).not.toContain(PASS_A);
    expect(f.keychain.get(ORIGIN_A)).toBe(PASS_A);
    expect(f.local.data[CREDENTIALS_KEY]).toBeUndefined();
    expect(f.local.data[LEGACY_SIGNIN_CREDS_KEY]).toBeDefined();
    expect(await f.creds.status()).toMatchObject({ migrationPending: true, legacyMigrationPending: true });

    expect(await f.creds.migrate(LEGACY_PHRASE)).toEqual({ migrated: 1, origins: [ORIGIN_B] });
    expect(f.keychain.get(ORIGIN_B)).toBe(PASS_B);
    expect(f.local.data[LEGACY_SIGNIN_CREDS_KEY]).toBeUndefined();
  });

  test("a legacy value that is no envelope is reported the same way, after the current store moved", async () => {
    const f = await macFixture({ current: [[ORIGIN_A, PASS_A]] });
    f.local.data[LEGACY_SIGNIN_CREDS_KEY] = { v: 1, entries: {} };
    await expect(f.creds.migrate(PHRASE)).rejects.toThrow("Moved 1 saved sign-in");
    expect(f.local.data[CREDENTIALS_KEY]).toBeUndefined();
    expect(f.local.data[LEGACY_SIGNIN_CREDS_KEY]).toBeDefined();
  });
});

/** An unlocked browser store holding two origins, and a way to build what a restarted worker would hold. */
async function twoSaved() {
  const local = memLocal();
  const session = memSession();
  const worker = () => createCredentialStore({
    storageMode: async () => "browser",
    nativeCall: async () => ({ error: "no native" }),
    local,
    session,
    iterations: 1_000,
  });
  const first = worker();
  await first.unlock(PHRASE);
  await first.put(ORIGIN_A, "mango_user", PASS_A);
  await first.put(ORIGIN_B, "kiwi_user", PASS_B);
  return { worker };
}

const passwords = (records: Array<{ password: string }>) => records.map(r => r.password).sort();

describe("outbound scrubbing after a service-worker restart", () => {
  test("one saved credential already in memory does not stop the rest from being loaded", async () => {
    const { worker } = await twoSaved();
    const got = worker();
    await got.get(ORIGIN_A);
    expect(passwords(await got.hydrateActiveSecrets())).toEqual([PASS_A, PASS_B]);

    const saved = worker();
    await saved.put(ORIGIN_A, "mango_user", PASS_A);
    expect(passwords(await saved.hydrateActiveSecrets())).toEqual([PASS_A, PASS_B]);
  });

  test("lock forgets the hydration, so the next unlock is read again", async () => {
    const { worker } = await twoSaved();
    const creds = worker();
    await creds.hydrateActiveSecrets();
    await creds.lock();
    expect(await creds.hydrateActiveSecrets()).toEqual([]);
    await creds.unlock(PHRASE);
    expect(passwords(await creds.hydrateActiveSecrets())).toEqual([PASS_A, PASS_B]);
  });

  test("a page check or a popup listing keeps no password in memory, and scrubbing still finds them all", async () => {
    const { worker } = await twoSaved();
    const creds = worker();
    expect(await creds.checkOrigin(ORIGIN_A)).toEqual({ state: "ready", username: "mango_user" });
    await creds.listSummaries();
    expect(creds.activeSecrets()).toEqual([]);
    expect(passwords(await creds.hydrateActiveSecrets())).toEqual([PASS_A, PASS_B]);
  });
});

describe("reset discards a legacy store whose passphrase is lost", () => {
  test("in the browser, reset removes the current and legacy stores", async () => {
    const local = memLocal({ [LEGACY_SIGNIN_CREDS_KEY]: { v: 1 }, vaniSigninRevoked: true });
    const session = memSession({ vaniSigninSessionKey: { keyB64: "" } });
    const creds = createCredentialStore({ storageMode: async () => "browser", nativeCall: async () => ({}), local, session, iterations: 1_000 });
    await creds.unlock(PHRASE);
    await creds.reset();
    expect(local.data).toEqual({});
    expect(session.data).toEqual({});
    expect(await creds.status()).toEqual({ mode: "browser", locked: true, initialized: false, migrationPending: false });
  });

  test("with the Mac app, reset removes only the browser copies and sends the Keychain nothing", async () => {
    const f = await macFixture({ held: [[ORIGIN_A, PASS_A]], legacy: [[ORIGIN_B, PASS_B]], legacyPhrase: LEGACY_PHRASE });
    await f.creds.reset();
    expect(f.local.data[LEGACY_SIGNIN_CREDS_KEY]).toBeUndefined();
    expect((await f.creds.status()).migrationPending).toBe(false);
    expect(f.ops).toEqual([]);
    expect([...f.keychain]).toEqual([[ORIGIN_A, PASS_A]]);
  });

  test("a legacy store that could not be removed is not reported as reset", async () => {
    const local = memLocal({ [LEGACY_SIGNIN_CREDS_KEY]: { v: 1 } });
    const remove = local.remove;
    local.remove = async k => {
      if (k === LEGACY_SIGNIN_CREDS_KEY) throw new Error("storage unavailable");
      return remove(k);
    };
    const creds = createCredentialStore({ storageMode: async () => "browser", nativeCall: async () => ({}), local, session: memSession() });
    await expect(creds.reset()).rejects.toThrow("storage unavailable");
  });
});
