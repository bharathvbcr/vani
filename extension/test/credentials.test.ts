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
    await expect(creds.put("https://acme.myworkdayjobs.com", "alice@example.test", "S3cr3t!Pass")).rejects.toBeInstanceOf(VaultLockedError);
    await expect(creds.get("https://acme.myworkdayjobs.com")).rejects.toBeInstanceOf(VaultLockedError);

    // Passphrase length enforced.
    await expect(creds.unlock("short")).rejects.toThrow("at least 8");

    // Unlock initializes mandatory encrypted envelope.
    await creds.unlock("correct horse battery staple");
    expect(await creds.status()).toEqual({ mode: "browser", locked: false, initialized: true, migrationPending: false });
    expect(isEncryptedEnvelope(local.data[CREDENTIALS_KEY])).toBe(true);
    expect(session.data[CREDENTIALS_SESSION_KEY]).toBeDefined();

    // Put & get exact origin.
    await creds.put("https://acme.myworkdayjobs.com", "alice@example.test", "S3cr3t!Pass");
    const rawStored = JSON.stringify(local.data);
    expect(rawStored).not.toContain("alice@example.test");
    expect(rawStored).not.toContain("S3cr3t!Pass");
    expect(rawStored).not.toContain("acme.myworkdayjobs.com");
    expect(local.data["vaniBank"]).toBeUndefined();

    const got = await creds.get("https://acme.myworkdayjobs.com");
    expect(got?.username).toBe("alice@example.test");
    expect(got?.password).toBe("S3cr3t!Pass");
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
    expect((await restarted.get("https://acme.myworkdayjobs.com"))?.password).toBe("S3cr3t!Pass");

    // Lock clears session key and requires passphrase again.
    await restarted.lock();
    expect(session.data[CREDENTIALS_SESSION_KEY]).toBeUndefined();
    expect(restarted.activeSecrets()).toEqual([]);
    await expect(restarted.get("https://acme.myworkdayjobs.com")).rejects.toBeInstanceOf(VaultLockedError);

    // Wrong passphrase fails closed.
    await expect(restarted.unlock("wrong passphrase")).rejects.toBeInstanceOf(VaultDecryptionError);

    // Correct passphrase unlocks again and delete removes entry.
    await restarted.unlock("correct horse battery staple");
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
    await expect(creds.unlock("correct horse battery staple")).rejects.toBeInstanceOf(VaultDecryptionError);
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

    await creds.put("https://acme.myworkdayjobs.com", "alice@example.test", "KeychainPass#99");
    expect(await creds.get("https://acme.myworkdayjobs.com")).toEqual({
      origin: "https://acme.myworkdayjobs.com",
      username: "alice@example.test",
      password: "KeychainPass#99",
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
    await expect(creds.put("https://acme.myworkdayjobs.com", "alice", "secret")).rejects.toBeInstanceOf(BankUnreachableError);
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
    await creds.unlock("migration passphrase");
    await creds.put("https://acme.myworkdayjobs.com", "alice@example.test", "PassOne!1");
    await creds.put("https://boards.greenhouse.io", "alice_gh", "PassTwo!2");
    await creds.lock();

    // User installs Mac app -> mode switches to mac-app.
    mode = "mac-app";
    expect((await creds.status()).migrationPending).toBe(true);

    // Wrong passphrase leaves browser copy intact.
    await expect(creds.migrateToKeychain("wrong passphrase")).rejects.toBeInstanceOf(VaultDecryptionError);
    expect(local.data[CREDENTIALS_KEY]).toBeDefined();
    expect(keychain.size).toBe(0);

    // Correct passphrase migrates both to Keychain and removes browser copy.
    const res = await creds.migrateToKeychain("migration passphrase");
    expect(res).toEqual({
      migrated: 2,
      origins: ["https://acme.myworkdayjobs.com", "https://boards.greenhouse.io"],
    });
    expect(keychain.get("https://acme.myworkdayjobs.com")).toEqual({ username: "alice@example.test", password: "PassOne!1" });
    expect(keychain.get("https://boards.greenhouse.io")).toEqual({ username: "alice_gh", password: "PassTwo!2" });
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
      nativeCall: async () => ({ error: "keychain locked", code: "keychain" }),
      local,
      session,
      iterations: 1_000,
    });
    await creds.unlock("migration passphrase");
    await creds.put("https://acme.myworkdayjobs.com", "alice@example.test", "PassOne!1");
    mode = "mac-app";
    await expect(creds.migrateToKeychain("migration passphrase")).rejects.toThrow("keychain locked");
    expect(local.data[CREDENTIALS_KEY]).toBeDefined();
  });

  test("migrates legacy vaniSigninCreds into encrypted vaniCredentials (browser-only) and into Keychain (mac-app) without plaintext fallback", async () => {
    const salt = generateSalt();
    const key = await deriveVaultKey("legacy-passphrase-1", salt, 1_000);
    const legacyEnvelope = await encryptEnvelopeJson(
      {
        v: 1,
        entries: {
          "https://acme.myworkdayjobs.com": {
            origin: "https://acme.myworkdayjobs.com",
            username: "legacy_user@example.test",
            password: "LegacyPassword#42",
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
    await expect(browserStore.migrate("wrong-passphrase")).rejects.toBeInstanceOf(VaultDecryptionError);
    expect(localBrowser.data[LEGACY_SIGNIN_CREDS_KEY]).toBeDefined();
    expect(localBrowser.data[CREDENTIALS_KEY]).toBeUndefined();

    // Correct passphrase migrates into encrypted vaniCredentials and deletes vaniSigninCreds.
    const migratedBrowser = await browserStore.migrate("legacy-passphrase-1");
    expect(migratedBrowser).toEqual({ migrated: 1, origins: ["https://acme.myworkdayjobs.com"] });
    expect(localBrowser.data[LEGACY_SIGNIN_CREDS_KEY]).toBeUndefined();
    expect(isEncryptedEnvelope(localBrowser.data[CREDENTIALS_KEY])).toBe(true);
    expect(await browserStore.checkOrigin("https://acme.myworkdayjobs.com")).toEqual({
      state: "ready",
      username: "legacy_user@example.test",
    });
    expect((await browserStore.get("https://acme.myworkdayjobs.com"))?.password).toBe("LegacyPassword#42");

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
    await expect(plainStore.migrate("legacy-passphrase-1")).rejects.toBeInstanceOf(VaultDecryptionError);
    expect(localPlain.data[LEGACY_SIGNIN_CREDS_KEY]).toBeDefined();

    // 3. Mac app mode migration: vaniSigninCreds -> Keychain directly.
    const localMac = memLocal({ [LEGACY_SIGNIN_CREDS_KEY]: legacyEnvelope });
    const keychain = new Map<string, { username: string; password: string }>();
    const macStore = createCredentialStore({
      storageMode: async () => "mac-app",
      nativeCall: async msg => {
        const m = msg as Record<string, unknown>;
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
    const migratedMac = await macStore.migrate("legacy-passphrase-1");
    expect(migratedMac).toEqual({ migrated: 1, origins: ["https://acme.myworkdayjobs.com"] });
    expect(localMac.data[LEGACY_SIGNIN_CREDS_KEY]).toBeUndefined();
    expect(keychain.get("https://acme.myworkdayjobs.com")).toEqual({
      username: "legacy_user@example.test",
      password: "LegacyPassword#42",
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
      { type: "credPut", username: "alice", password: "secret" },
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
      { type: "credPut", username: "alice", password: "secret" },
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
      { type: "credUnlock", passphrase: "correct horse battery staple" },
      { type: "credLock" },
      { type: "credReset" },
      { type: "credMigrate", passphrase: "correct horse battery staple" },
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
    const secrets = credentialSecrets([{ username: "alice_workday99", password: "Sup3r!Secret#Pass" }]);
    expect(holdsSecret("Welcome alice_workday99 to portal", secrets)).toBe(true);
    expect(holdsSecret("Leaked token: Sup3r!Secret#Pass here", secrets)).toBe(true);
    expect(holdsSecret("Ordinary engineering question", secrets)).toBe(false);
    expect(loginIdentifierWording("Portal Username")).toBe(true);
    expect(loginIdentifierWording("Login ID")).toBe(true);
    expect(loginIdentifierWording("Years of Go")).toBe(false);

    const scrubbedObj = scrub({ note: "Pass is Sup3r!Secret#Pass", user: "Signed in as alice_workday99", safe: "5 years" }, [], secrets);
    expect(scrubbedObj).toEqual({ note: "", user: "", safe: "5 years" });

    const job = scrubJobInfo(
      { company: "Acme", title: "Engineer", description: "Great role\nDebug: Sup3r!Secret#Pass\nUser: alice_workday99\nRemote friendly" },
      [],
      200,
      300,
      10_000,
      secrets,
    );
    expect(job.description).toBe("Great role\nRemote friendly");

    // exportBank never contains credentials.
    const exported = exportBank(emptyBank());
    expect(exported).not.toContain("Sup3r!Secret#Pass");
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
            value: ["My password Sup3r!Secret#Pass leaked into text"],
          },
          value: ["My password Sup3r!Secret#Pass leaked into text"],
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
        job: { company: "Acme", title: "Engineer", description: "Role\nSup3r!Secret#Pass\nalice_workday99\nBuild systems" },
        href: "https://acme.myworkdayjobs.com/apply",
        bank: emptyBank(),
        credentials: [{ username: "alice_workday99", password: "Sup3r!Secret#Pass" }],
      },
    );
    expect(built.ok).toBe(true);
    if (built.ok) {
      const wire = JSON.stringify(built.built.request);
      expect(wire).not.toContain("Sup3r!Secret#Pass");
      expect(wire).not.toContain("alice_workday99");
      expect(wire).toContain("Build systems");
      expect(wire).toContain("Years of experience");
    }
  });
});
