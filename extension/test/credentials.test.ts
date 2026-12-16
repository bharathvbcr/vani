import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { exportBank } from "../src/bank";
import { buildAutofillRequest, type ReviewSource } from "../src/autofilljob";
import {
  CREDENTIALS_KEY,
  CREDENTIALS_REVOKED_KEY,
  CREDENTIALS_SESSION_KEY,
  CredentialSetupRequiredError,
  createCredentialStore,
  httpsOriginFromUrl,
  isExactHttpsOrigin,
  parseCredentialPayload,
} from "../src/credentials";
import { checkSender, checkToBackground, scrubJobStartIdentifying, scrubOutboundSecrets, senderContext } from "../src/messages";
import {
  bankIdentifyingWords,
  credentialIdentifyingWords,
  holdsSecret,
  identifyingWording,
  isPersonalQuestion,
  leaks,
  loginWording,
  scrub,
  scrubJobInfo,
} from "../src/privacy";
import { type LocalArea, type SessionArea, type Transport, createStore } from "../src/store";
import { type Answer, type Bank, type FieldInfo, emptyBank } from "../src/types";
import {
  VaultDecryptionError,
  VaultLockedError,
  decryptEnvelope,
  deriveVaultKey,
  encryptEnvelope,
  generateSalt,
  isEncryptedEnvelope,
} from "../src/vault";

class MemoryLocal implements LocalArea {
  data: Record<string, unknown> = {};
  async get(key: string): Promise<Record<string, unknown>> {
    return key in this.data ? { [key]: structuredClone(this.data[key]) } : {};
  }
  async set(items: Record<string, unknown>): Promise<void> {
    for (const [k, v] of Object.entries(items)) this.data[k] = structuredClone(v);
  }
  async remove(key: string): Promise<void> {
    delete this.data[key];
  }
}

class MemorySession implements SessionArea {
  data: Record<string, unknown> = {};
  async get(key: string): Promise<Record<string, unknown>> {
    return key in this.data ? { [key]: structuredClone(this.data[key]) } : {};
  }
  async set(items: Record<string, unknown>): Promise<void> {
    for (const [k, v] of Object.entries(items)) this.data[k] = structuredClone(v);
  }
  async remove(key: string): Promise<void> {
    delete this.data[key];
  }
}

class StuckSession extends MemorySession {
  failRemove = false;
  override async remove(key: string): Promise<void> {
    if (this.failRemove) throw new Error("session remove failed");
    await super.remove(key);
  }
}

function answer(key: string, value: string): Answer {
  return {
    key,
    labels: [key],
    kind: "text",
    value: [value],
    sensitivity: "standard",
    signatures: [],
    uses: 1,
    fills: 0,
    updatedAt: "2026-12-16T00:00:00.000Z",
    review: false,
  };
}

function fieldInfo(label: string, over: Partial<FieldInfo> = {}): FieldInfo {
  return {
    kind: "text",
    label,
    name: "",
    autocomplete: "",
    automationId: "",
    options: [],
    required: false,
    value: [],
    ...over,
  };
}

describe("generalized AES-256-GCM envelope helpers (vault.ts)", () => {
  test("encryptEnvelope and decryptEnvelope round-trip credential payloads with unique IVs and reject wrong keys/tampering", async () => {
    const salt = generateSalt();
    const rightKey = await deriveVaultKey("correct-cred-passphrase", salt, 2_000);
    const wrongKey = await deriveVaultKey("wrong-cred-passphrase", salt, 2_000);
    const payload = {
      version: 1,
      records: {
        "https://acme.myworkdayjobs.com": {
          origin: "https://acme.myworkdayjobs.com",
          username: "applicant@example.invalid",
          password: "ZqPassword!2026",
          updatedAt: "2026-12-16T00:00:00.000Z",
        },
      },
    };

    const env1 = await encryptEnvelope(payload, rightKey, salt, 2_000);
    const env2 = await encryptEnvelope(payload, rightKey, salt, 2_000);
    expect(isEncryptedEnvelope(env1)).toBe(true);
    expect(env1.iv).not.toBe(env2.iv);
    expect(JSON.stringify(env1)).not.toContain("ZqPassword!2026");
    expect(JSON.stringify(env1)).not.toContain("applicant@example.invalid");

    const decoded = await decryptEnvelope(env1, rightKey, parseCredentialPayload);
    expect(decoded).toEqual(payload);

    await expect(decryptEnvelope(env1, wrongKey, parseCredentialPayload)).rejects.toBeInstanceOf(VaultDecryptionError);
    const tampered = { ...env1, ct: env1.ct.slice(0, -2) + (env1.ct.endsWith("AA") ? "BB" : "AA") };
    await expect(decryptEnvelope(tampered, rightKey, parseCredentialPayload)).rejects.toBeInstanceOf(VaultDecryptionError);
  });
});

describe("mandatory-encrypted local credential store (credentials.ts)", () => {
  test("writing a credential without passphrase setup fails closed and writes zero plaintext to chrome.storage.local", async () => {
    const local = new MemoryLocal();
    const session = new MemorySession();
    const creds = createCredentialStore({ local, session, iterations: 2_000 });

    expect(await creds.status()).toEqual({ initialized: false, locked: true, requiresSetup: true });
    await expect(
      creds.save("https://acme.myworkdayjobs.com", "applicant@example.invalid", "ZqPass!999"),
    ).rejects.toBeInstanceOf(CredentialSetupRequiredError);

    expect(local.data[CREDENTIALS_KEY]).toBeUndefined();
    expect(JSON.stringify(local.data)).not.toContain("ZqPass!999");
    expect(JSON.stringify(local.data)).not.toContain("applicant@example.invalid");
  });

  test("setup, save, list origins, exact-origin retrieval, worker restart via session key, lock, wrong passphrase, unlock, delete, and reset", async () => {
    const local = new MemoryLocal();
    const session = new MemorySession();
    let tick = Date.UTC(2026, 11, 16, 12, 0, 0);
    const creds1 = createCredentialStore({ local, session, iterations: 2_000, now: () => tick });

    // Short passphrase rejected
    await expect(creds1.setup("short")).rejects.toThrow(/at least 8 characters/);

    // Setup initializes encrypted envelope and caches key ONLY in session storage
    await creds1.setup("strong-credential-passphrase");
    expect(await creds1.status()).toEqual({ initialized: true, locked: false, requiresSetup: false });
    expect(isEncryptedEnvelope(local.data[CREDENTIALS_KEY])).toBe(true);
    expect(session.data[CREDENTIALS_SESSION_KEY]).toBeDefined();
    expect(local.data[CREDENTIALS_SESSION_KEY]).toBeUndefined();

    // Re-running setup refuses to overwrite existing encrypted store
    await expect(creds1.setup("another-strong-passphrase")).rejects.toThrow(/already initialized/);

    // Save credentials for two exact HTTPS origins
    const saved = await creds1.save("https://acme.myworkdayjobs.com", "zq.user@example.invalid", "ZqPortalPass!42");
    expect(saved).toEqual({
      origin: "https://acme.myworkdayjobs.com",
      username: "zq.user@example.invalid",
      password: "ZqPortalPass!42",
      updatedAt: "2026-12-16T12:00:00.000Z",
    });
    tick += 5_000;
    await creds1.save("https://jobs.lever.co", "zq_lever_handle", "ZqLeverPass!88");

    // chrome.storage.local holds ONLY an AES-256-GCM envelope under vaniCredentials; no plaintext, no vaniBank
    expect(isEncryptedEnvelope(local.data[CREDENTIALS_KEY])).toBe(true);
    expect(local.data.vaniBank).toBeUndefined();
    const rawLocal = JSON.stringify(local.data);
    expect(rawLocal).not.toContain("ZqPortalPass!42");
    expect(rawLocal).not.toContain("ZqLeverPass!88");
    expect(rawLocal).not.toContain("zq.user@example.invalid");
    expect(rawLocal).not.toContain("zq_lever_handle");

    // List origins returns only origin strings (sorted), never usernames or passwords
    expect(await creds1.listOrigins()).toEqual(["https://acme.myworkdayjobs.com", "https://jobs.lever.co"]);

    // Exact origin matching only (no subdomain, port, or http matches)
    expect(await creds1.getForOrigin("https://acme.myworkdayjobs.com")).toEqual(saved);
    expect(await creds1.getForOrigin("https://other.myworkdayjobs.com")).toBeNull();
    expect(await creds1.getForOrigin("https://myworkdayjobs.com")).toBeNull();
    expect(await creds1.getForOrigin("https://acme.myworkdayjobs.com:8443")).toBeNull();
    await expect(creds1.getForOrigin("http://acme.myworkdayjobs.com")).rejects.toThrow(/exact HTTPS origin/);

    // Simulate MV3 service worker restart: new instance restores key from chrome.storage.session
    const creds2 = createCredentialStore({ local, session, iterations: 2_000 });
    expect(await creds2.status()).toEqual({ initialized: true, locked: false, requiresSetup: false });
    expect((await creds2.getForOrigin("https://jobs.lever.co"))?.password).toBe("ZqLeverPass!88");

    // Lock clears session key and refuses reads/writes with VaultLockedError
    await creds2.lock();
    expect(session.data[CREDENTIALS_SESSION_KEY]).toBeUndefined();
    expect(await creds2.status()).toEqual({ initialized: true, locked: true, requiresSetup: false });
    await expect(creds2.getForOrigin("https://acme.myworkdayjobs.com")).rejects.toBeInstanceOf(VaultLockedError);
    await expect(creds2.listOrigins()).rejects.toBeInstanceOf(VaultLockedError);
    await expect(creds2.save("https://acme.myworkdayjobs.com", "a", "b")).rejects.toBeInstanceOf(VaultLockedError);
    // unlockedSecrets fails closed without throwing when locked
    expect(await creds2.unlockedSecrets()).toEqual({ usernames: [], passwords: [] });

    // Wrong passphrase rejected and remains locked
    await expect(creds2.unlock("wrong-passphrase-123")).rejects.toBeInstanceOf(VaultDecryptionError);
    expect((await creds2.status()).locked).toBe(true);

    // Correct passphrase unlocks again
    await creds2.unlock("strong-credential-passphrase");
    expect((await creds2.status()).locked).toBe(false);
    expect((await creds2.getForOrigin("https://acme.myworkdayjobs.com"))?.password).toBe("ZqPortalPass!42");

    // Delete single origin
    expect(await creds2.deleteOrigin("https://jobs.lever.co")).toBe(true);
    expect(await creds2.deleteOrigin("https://jobs.lever.co")).toBe(false);
    expect(await creds2.listOrigins()).toEqual(["https://acme.myworkdayjobs.com"]);

    // Reset wipes encrypted store and session key
    await creds2.reset();
    expect(local.data[CREDENTIALS_KEY]).toBeUndefined();
    expect(session.data[CREDENTIALS_SESSION_KEY]).toBeUndefined();
    expect(await creds2.status()).toEqual({ initialized: false, locked: true, requiresSetup: true });
  });

  test("lock revokes session key fail-closed if session.remove fails", async () => {
    const local = new MemoryLocal();
    const session = new StuckSession();
    const creds = createCredentialStore({ local, session, iterations: 2_000 });
    await creds.setup("stuck-cred-passphrase");
    await creds.save("https://acme.myworkdayjobs.com", "u@example.invalid", "ZqStuckPass!1");

    session.failRemove = true;
    await expect(creds.lock()).rejects.toThrow(/session remove failed/);
    expect(local.data[CREDENTIALS_REVOKED_KEY]).toBe(true);

    const restarted = createCredentialStore({ local, session, iterations: 2_000 });
    expect((await restarted.status()).locked).toBe(true);
    await expect(restarted.getForOrigin("https://acme.myworkdayjobs.com")).rejects.toBeInstanceOf(VaultLockedError);

    session.failRemove = false;
    await restarted.unlock("stuck-cred-passphrase");
    expect(local.data[CREDENTIALS_REVOKED_KEY]).toBeUndefined();
    expect((await restarted.getForOrigin("https://acme.myworkdayjobs.com"))?.password).toBe("ZqStuckPass!1");
  });

  test("rejects plaintext injection under vaniCredentials (no plaintext fallback)", async () => {
    const local = new MemoryLocal();
    const session = new MemorySession();
    local.data[CREDENTIALS_KEY] = {
      version: 1,
      records: {
        "https://acme.myworkdayjobs.com": {
          origin: "https://acme.myworkdayjobs.com",
          username: "plain@example.invalid",
          password: "PlaintextPassword!",
          updatedAt: "2026-12-16T00:00:00.000Z",
        },
      },
    };
    const creds = createCredentialStore({ local, session, iterations: 2_000 });
    await expect(creds.getForOrigin("https://acme.myworkdayjobs.com")).rejects.toBeInstanceOf(VaultDecryptionError);
    await expect(creds.save("https://acme.myworkdayjobs.com", "u", "p")).rejects.toBeInstanceOf(VaultDecryptionError);
  });

  test("origin helpers strictly enforce canonical HTTPS origins", () => {
    expect(isExactHttpsOrigin("https://acme.myworkdayjobs.com")).toBe(true);
    expect(isExactHttpsOrigin("https://acme.myworkdayjobs.com:8443")).toBe(true);
    expect(isExactHttpsOrigin("http://acme.myworkdayjobs.com")).toBe(false);
    expect(isExactHttpsOrigin("https://acme.myworkdayjobs.com/login")).toBe(false);
    expect(isExactHttpsOrigin("file:///etc/passwd")).toBe(false);
    expect(isExactHttpsOrigin("null")).toBe(false);
    expect(httpsOriginFromUrl("https://acme.myworkdayjobs.com/en-US/jobs/login?next=/apply")).toBe("https://acme.myworkdayjobs.com");
    expect(httpsOriginFromUrl("http://acme.myworkdayjobs.com/login")).toBeNull();
    expect(httpsOriginFromUrl(undefined)).toBeNull();
  });
});

describe("isolation from answer bank, exportBank, and Mac app migration", () => {
  test("Mac app migration moves vaniBank to bank.json while leaving vaniCredentials encrypted and usable in the extension", async () => {
    const local = new MemoryLocal();
    const session = new MemorySession();

    // Populate both vaniBank (browser-only) and vaniCredentials
    const seedBank = emptyBank();
    seedBank.answers.city = answer("city", "Portland");
    local.data.vaniBank = seedBank;

    const creds = createCredentialStore({ local, session, iterations: 2_000 });
    await creds.setup("cred-passphrase-mac-mode");
    await creds.save("https://acme.myworkdayjobs.com", "zq.portal@example.invalid", "ZqIsolatedSecret!77");

    // Connect Vani Apply Mac app -> triggers migrate()
    let hostBank = emptyBank();
    let hostRev = 0;
    const macTransport: Transport = async msg => {
      const m = msg as Record<string, unknown>;
      if (m.op === "ping") return { ok: true, protocol: 1, rev: hostRev };
      if (m.op === "get") return { rev: hostRev, bank: hostBank };
      if (m.op === "put") {
        hostRev++;
        hostBank = m.bank as Bank;
        return { rev: hostRev, droppedSecret: 0 };
      }
      return { ok: true };
    };

    const store = createStore({ transport: macTransport, local, session, vaultIterations: 2_000 });
    expect(await store.storageMode()).toBe("mac-app");
    const loadedBank = await store.loadBank({ fresh: true });

    // vaniBank migrated to Mac app bank.json; contains zero credentials
    expect(hostBank.answers.city?.value).toEqual(["Portland"]);
    expect(local.data.vaniBank).toBeUndefined();
    const hostJson = JSON.stringify(hostBank);
    expect(hostJson).not.toContain("ZqIsolatedSecret!77");
    expect(hostJson).not.toContain("zq.portal@example.invalid");

    // exportBank produces JSON with zero credential entries
    const exported = exportBank(loadedBank);
    expect(exported).toContain("Portland");
    expect(exported).not.toContain("ZqIsolatedSecret!77");
    expect(exported).not.toContain("zq.portal@example.invalid");
    expect(exported).not.toContain("vaniCredentials");

    // vaniCredentials remains encrypted and usable in Mac app mode
    expect(isEncryptedEnvelope(local.data[CREDENTIALS_KEY])).toBe(true);
    expect((await creds.getForOrigin("https://acme.myworkdayjobs.com"))?.password).toBe("ZqIsolatedSecret!77");
    await creds.save("https://jobs.ashbyhq.com", "zq.ashby@example.invalid", "ZqAshbySecret!55");
    expect(await creds.listOrigins()).toEqual(["https://acme.myworkdayjobs.com", "https://jobs.ashbyhq.com"]);
  });
});

describe("privacy scrubber defense-in-depth: password redaction and login-field screening", () => {
  test("loginWording and identifyingWording remove user/username/login blind spots without false positives on ordinary questions", () => {
    for (const label of ["username", "User name", "login", "Login name", "Login email", "User ID", "Portal login", "Sign in email", "Workday username (required)"]) {
      expect([label, loginWording(label)]).toEqual([label, true]);
      expect([label, identifyingWording(label)]).toEqual([label, true]);
      expect([label, isPersonalQuestion(label)]).toEqual([label, true]);
    }
    for (const safe of ["Years of Go", "Describe your user research experience", "How many users did your service support?", "School name"]) {
      expect([safe, loginWording(safe)]).toEqual([safe, false]);
    }
  });

  test("holdsSecret, leaks, scrub, and scrubJobInfo redact unlocked credential passwords by exact substring match", () => {
    const secrets = ["ZqSuper$ecret2026!"];
    const credIdents = credentialIdentifyingWords(["zq_portal_login", "zq.login@example.invalid"]);

    expect(holdsSecret("echoed ZqSuper$ecret2026! inline", secrets)).toBe(true);
    expect(holdsSecret("zqsuper$ecret2026!", secrets)).toBe(false); // exact substring match
    expect(leaks("prefixZqSuper$ecret2026!suffix", [], secrets)).toBe(true);
    expect(leaks("Signed in as zq_portal_login", credIdents, secrets)).toBe(true);

    const scrubbed = scrub(
      { note: "My value is ZqSuper$ecret2026!", login: "zq_portal_login", safe: "7 years of Go" },
      credIdents,
      secrets,
    );
    expect(scrubbed).toEqual({ note: "", login: "", safe: "7 years of Go" });

    const job = scrubJobInfo(
      {
        company: "Acme",
        title: "Staff Engineer",
        description: "Build reliable systems.\nLeaked password ZqSuper$ecret2026! here.\nRemote friendly.",
      },
      credIdents,
      200,
      300,
      20_000,
      secrets,
    );
    expect(job.description).toBe("Build reliable systems.\nRemote friendly.");
  });

  test("buildAutofillRequest blanks DOM-echoed password and login identifier values and withholds login-labeled fields", () => {
    const bank = emptyBank();
    bank.answers["years of go"] = answer("years of go", "7");
    const sources: ReviewSource[] = [
      { info: fieldInfo("Portal login", { value: ["zq_portal_handle"] }), value: ["zq_portal_handle"] },
      { info: fieldInfo("Username", { value: ["zq.login@example.invalid"] }), value: ["zq.login@example.invalid"] },
      { info: fieldInfo("Additional notes", { kind: "textarea", value: ["Echoed ZqSuper$ecret2026! in DOM"] }), value: ["Echoed ZqSuper$ecret2026! in DOM"] },
      { info: fieldInfo("Years of Go", { value: ["7"] }), value: ["7"] },
    ];
    const built = buildAutofillRequest(sources, {
      provider: "claude-code",
      job: {
        company: "Acme",
        title: "Engineer",
        description: "Work on backend.\nDebug ZqSuper$ecret2026! line.\nGreat team.",
      },
      href: "https://acme.myworkdayjobs.com/apply/1",
      bank,
      credentialSecrets: ["ZqSuper$ecret2026!"],
      credentialUsernames: ["zq_portal_handle", "zq.login@example.invalid"],
    });
    expect(built.ok).toBe(true);
    if (!built.ok) return;
    const wire = JSON.stringify(built.built.request);
    expect(wire).not.toContain("ZqSuper$ecret2026!");
    expect(wire).not.toContain("zq_portal_handle");
    expect(wire).not.toContain("zq.login@example.invalid");
    expect(wire).toContain("Years of Go");
    expect(wire).toContain("Work on backend.");
    expect(wire).toContain("Great team.");

    // scrubJobStartIdentifying and scrubOutboundSecrets also strip passwords
    const draftScrubbed = scrubJobStartIdentifying(
      "draft",
      { question: "Why Acme?", job: { company: "Acme", title: "Eng", description: "Secret ZqSuper$ecret2026! line\nGood line" } },
      credentialIdentifyingWords(["zq_portal_handle"]),
      ["ZqSuper$ecret2026!"],
    );
    expect(draftScrubbed.ok).toBe(true);
    if (draftScrubbed.ok) {
      expect(JSON.stringify(draftScrubbed.request)).not.toContain("ZqSuper$ecret2026!");
      expect(JSON.stringify(draftScrubbed.request)).toContain("Good line");
    }

    const outbound = scrubOutboundSecrets(
      { v: 1, url: "https://acme.myworkdayjobs.com/apply", fields: [{ id: "a0", value: ["ZqSuper$ecret2026!"] }] },
      credentialIdentifyingWords(["zq_portal_handle"]),
      ["ZqSuper$ecret2026!"],
    );
    expect(JSON.stringify(outbound)).not.toContain("ZqSuper$ecret2026!");
    expect(JSON.stringify(outbound)).toContain("https://acme.myworkdayjobs.com/apply");
  });
});

describe("background service worker credential handlers and strict SenderContext origin enforcement", () => {
  type Listener = (msg: unknown, sender: object, sendResponse: (r?: unknown) => void) => boolean;
  const g = globalThis as Record<string, unknown>;
  const saved = { chrome: g.chrome, browser: g.browser };
  let listener: Listener | undefined;
  let localData: Record<string, unknown> = {};
  let sessionData: Record<string, unknown> = {};
  let nativeSent: Array<Record<string, unknown>> = [];
  const EXT = "chrome-extension://credtestextensionidxxxxxxxxxxxx/";

  beforeAll(async () => {
    const on = { addListener() {} };
    g.browser = undefined;
    g.chrome = {
      runtime: {
        onMessage: { addListener(cb: Listener) { listener = cb; } },
        sendNativeMessage(_app: string, m: Record<string, unknown>, cb: (r: unknown) => void) {
          nativeSent.push(m);
          (g.chrome as { runtime: { lastError?: unknown } }).runtime.lastError = undefined;
          cb({ ok: true });
        },
        connectNative() { throw new Error("no host"); },
        getURL: (p: string) => EXT + p,
        getManifest: () => ({ version: "0.1.0" }),
        lastError: undefined,
      },
      storage: {
        local: {
          get: async (k: string | string[]) => Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in localData).map(x => [x, structuredClone(localData[x])])),
          set: async (items: Record<string, unknown>) => { for (const [k, v] of Object.entries(items)) localData[k] = structuredClone(v); },
          remove: async (k: string | string[]) => { for (const x of Array.isArray(k) ? k : [k]) delete localData[x]; },
        },
        session: {
          get: async (k: string | string[]) => Object.fromEntries((Array.isArray(k) ? k : [k]).filter(x => x in sessionData).map(x => [x, structuredClone(sessionData[x])])),
          set: async (items: Record<string, unknown>) => { for (const [k, v] of Object.entries(items)) sessionData[k] = structuredClone(v); },
          remove: async (k: string | string[]) => { for (const x of Array.isArray(k) ? k : [k]) delete sessionData[x]; },
        },
      },
      tabs: { onUpdated: on, onRemoved: on, query: async () => [], sendMessage: async () => undefined },
      action: undefined,
      scripting: { executeScript: async () => [] },
      commands: { onCommand: on },
    };
    await import("../src/background.ts?credentials-test");
  });

  afterAll(() => { g.chrome = saved.chrome; g.browser = saved.browser; });
  beforeEach(async () => {
    nativeSent = [];
    // Reset credential store via background message so in-memory key is cleared too
    await ask({ type: "credentialsReset" }, {});
    localData = {};
    sessionData = {};
  });

  async function ask(msg: unknown, sender: object = {}): Promise<Record<string, unknown>> {
    const replies: unknown[] = [];
    let done: () => void = () => undefined;
    const answered = new Promise<void>(r => { done = r; });
    listener!(msg, sender, r => { replies.push(r); done(); });
    await Promise.race([answered, new Promise(r => setTimeout(r, 3000))]);
    return (replies[0] ?? {}) as Record<string, unknown>;
  }

  const popup = {};
  const acmeTop = { tab: { id: 1, url: "https://acme.myworkdayjobs.com/login" }, frameId: 0, url: "https://acme.myworkdayjobs.com/login", origin: "https://acme.myworkdayjobs.com" };
  const acmeSameOriginSub = { tab: { id: 1, url: "https://acme.myworkdayjobs.com/login" }, frameId: 2, url: "https://acme.myworkdayjobs.com/embed", origin: "https://acme.myworkdayjobs.com" };
  const crossOriginSub = { tab: { id: 1, url: "https://evil.example/phish" }, frameId: 2, url: "https://acme.myworkdayjobs.com/login", origin: "https://acme.myworkdayjobs.com" };
  const otherOriginTop = { tab: { id: 2, url: "https://other.myworkdayjobs.com/login" }, frameId: 0, url: "https://other.myworkdayjobs.com/login", origin: "https://other.myworkdayjobs.com" };
  const httpTop = { tab: { id: 3, url: "http://acme.myworkdayjobs.com/login" }, frameId: 0, url: "http://acme.myworkdayjobs.com/login", origin: "http://acme.myworkdayjobs.com" };

  test("full background handler lifecycle enforces exact HTTPS sender origin, blocks cross-origin iframes and page-supplied URLs/origins, and logs no secrets", async () => {
    const logs: string[] = [];
    const origError = console.error;
    const origLog = console.log;
    console.error = (...args: unknown[]) => logs.push(args.map(String).join(" "));
    console.log = (...args: unknown[]) => logs.push(args.map(String).join(" "));
    try {
      // Save before setup fails closed with credentials_setup_required
      const preSetup = await ask({ type: "credentialsSave", username: "zq@example.invalid", password: "ZqBgPassword!1" }, acmeTop);
      expect(preSetup.code).toBe("credentials_setup_required");
      expect(localData[CREDENTIALS_KEY]).toBeUndefined();

      // Setup via popup
      const setupReply = await ask({ type: "credentialsSetup", passphrase: "bg-cred-passphrase-1" }, popup);
      expect(setupReply).toEqual({ ok: true, credentials: { initialized: true, locked: false, requiresSetup: false } });

      // Page-supplied origin or url is refused by checkSender
      expect((await ask({ type: "credentialsSave", origin: "https://other.example", username: "u", password: "p" }, acmeTop)).code).toBe("bad_request");
      expect((await ask({ type: "credentialsGet", origin: "https://acme.myworkdayjobs.com" }, otherOriginTop)).code).toBe("bad_request");
      expect((await ask({ type: "credentialsGet", url: "https://acme.myworkdayjobs.com/login" }, otherOriginTop)).code).toBe("bad_request");

      // Save from exact HTTPS topFrame derives origin from SenderContext
      const saveReply = await ask({ type: "credentialsSave", username: "zq.bg@example.invalid", password: "ZqBgPassword!1" }, acmeTop);
      expect(saveReply.ok).toBe(true);
      expect(saveReply.origin).toBe("https://acme.myworkdayjobs.com");
      expect(isEncryptedEnvelope(localData[CREDENTIALS_KEY])).toBe(true);
      expect(JSON.stringify(localData)).not.toContain("ZqBgPassword!1");

      // Exact origin topFrame and same-origin subframe retrieve the credential
      const gotTop = await ask({ type: "credentialsGet" }, acmeTop);
      expect(gotTop).toMatchObject({ ok: true, credential: { origin: "https://acme.myworkdayjobs.com", username: "zq.bg@example.invalid", password: "ZqBgPassword!1" } });
      const gotSameSub = await ask({ type: "credentialsGet" }, acmeSameOriginSub);
      expect(gotSameSub).toMatchObject({ ok: true, credential: { origin: "https://acme.myworkdayjobs.com", username: "zq.bg@example.invalid", password: "ZqBgPassword!1" } });

      // Cross-origin iframe, unrelated origin, and HTTP page NEVER receive credentials
      expect((await ask({ type: "credentialsGet" }, crossOriginSub)).code).toBe("bad_request");
      expect(await ask({ type: "credentialsGet" }, otherOriginTop)).toEqual({ ok: true, credential: null });
      expect((await ask({ type: "credentialsGet" }, httpTop)).code).toBe("bad_request");

      // Popup lists origins only (no passwords/usernames)
      expect(await ask({ type: "credentialsList" }, popup)).toEqual({ ok: true, origins: ["https://acme.myworkdayjobs.com"] });

      // Background jobStart("autofill") scrubs unlocked credential password before forwarding to native host
      await ask({
        type: "jobStart",
        kind: "autofill",
        request: { v: 1, job: { company: "Acme", title: "Eng", description: "Leaked ZqBgPassword!1" }, fields: [{ id: "a0", value: ["ZqBgPassword!1"] }], bank: [] },
      }, acmeTop);
      const jobCall = nativeSent.find(m => m.op === "jobStart" && m.kind === "autofill");
      expect(jobCall).toBeDefined();
      expect(JSON.stringify(jobCall)).not.toContain("ZqBgPassword!1");

      // Lock, refuse get, wrong passphrase rejected, unlock, delete
      expect(await ask({ type: "credentialsLock" }, popup)).toEqual({ ok: true, credentials: { initialized: true, locked: true, requiresSetup: false } });
      expect((await ask({ type: "credentialsGet" }, acmeTop)).code).toBe("vault_locked");
      expect((await ask({ type: "credentialsUnlock", passphrase: "wrong-bg-passphrase" }, popup)).code).toBe("vault_decrypt_failed");
      expect(await ask({ type: "credentialsUnlock", passphrase: "bg-cred-passphrase-1" }, popup)).toEqual({ ok: true, credentials: { initialized: true, locked: false, requiresSetup: false } });
      expect(await ask({ type: "credentialsDelete", origin: "https://acme.myworkdayjobs.com" }, popup)).toEqual({ ok: true, deleted: true });
      expect(await ask({ type: "credentialsList" }, popup)).toEqual({ ok: true, origins: [] });

      // No passwords, passphrases, or usernames were ever logged to console or activity log
      const allLogs = logs.join("\n");
      expect(allLogs).not.toContain("ZqBgPassword!1");
      expect(allLogs).not.toContain("bg-cred-passphrase-1");
      expect(allLogs).not.toContain("zq.bg@example.invalid");
      expect(nativeSent.filter(m => m.op === "log")).toEqual([]);
    } finally {
      console.error = origError;
      console.log = origLog;
    }
  });

  test("message validation and checkSender enforce strict shapes for credential messages", () => {
    expect("error" in checkToBackground({ type: "credentialsDelete", origin: "http://insecure.example" })).toBe(true);
    expect("error" in checkToBackground({ type: "credentialsSave", username: "", password: "x" })).toBe(true);
    expect("error" in checkToBackground({ type: "credentialsSave", username: "u", password: "" })).toBe(true);
    const pageCtx = senderContext(acmeTop, EXT);
    expect(checkSender({ type: "credentialsGet" }, pageCtx)).toBeNull();
    expect(checkSender({ type: "credentialsSave", username: "u", password: "p", origin: "https://acme.myworkdayjobs.com" }, pageCtx)?.code).toBe("bad_request");
  });
});
