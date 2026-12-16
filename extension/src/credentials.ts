// Mandatory-encrypted, origin-scoped local credential store (vaniCredentials).
// Strictly isolated from vaniBank, Bank, exportBank, and Mac-app bank.json migration.
// Never persists plaintext credentials and never logs passphrases, passwords, or records.
import { createLock, isRecord } from "./guards";
import {
  type EncryptedEnvelope,
  VAULT_DEFAULT_ITERATIONS,
  VaultDecryptionError,
  VaultLockedError,
  base64ToBytes,
  bytesToBase64,
  decryptEnvelope,
  deriveVaultKey,
  encryptEnvelope,
  exportSessionKey,
  generateSalt,
  importSessionKey,
  isEncryptedEnvelope,
  isSessionKeyRecord,
  validatePassphrase,
} from "./vault";
import type { LocalArea, SessionArea } from "./store";

export const CREDENTIALS_KEY = "vaniCredentials";
export const CREDENTIALS_SESSION_KEY = "vaniCredentialsSessionKey";
export const CREDENTIALS_REVOKED_KEY = "vaniCredentialsKeyRevoked";

export const MAX_CREDENTIALS = 200;
export const MAX_ORIGIN_CHARS = 256;
export const MAX_USERNAME_CHARS = 320;
export const MAX_PASSWORD_CHARS = 512;
const SESSION_TIMEOUT_MS = 2_000;

export interface CredentialRecord {
  origin: string;
  username: string;
  password: string;
  updatedAt: string;
}

export interface CredentialPayload {
  version: 1;
  records: Record<string, CredentialRecord>;
}

export interface CredentialStatus {
  initialized: boolean;
  locked: boolean;
  requiresSetup: boolean;
}

export class CredentialSetupRequiredError extends Error {
  override name = "CredentialSetupRequiredError";
  readonly code = "credentials_setup_required";
}

const FORBIDDEN_KEYS: ReadonlySet<string> = new Set(["__proto__", "constructor", "prototype"]);

/** True when `raw` is a canonical exact HTTPS origin (e.g. "https://portal.example.com"). */
export function isExactHttpsOrigin(raw: unknown): raw is string {
  if (typeof raw !== "string" || raw.length === 0 || raw.length > MAX_ORIGIN_CHARS) return false;
  if (FORBIDDEN_KEYS.has(raw)) return false;
  try {
    const u = new URL(raw);
    return u.protocol === "https:" && u.origin !== "null" && u.origin === raw;
  } catch {
    return false;
  }
}

/** Extract the exact HTTPS origin from a full URL string, or null if not HTTPS or invalid. */
export function httpsOriginFromUrl(url: string | undefined): string | null {
  if (typeof url !== "string" || url.length === 0) return null;
  try {
    const u = new URL(url);
    return u.protocol === "https:" && u.origin !== "null" && u.origin.length <= MAX_ORIGIN_CHARS ? u.origin : null;
  } catch {
    return null;
  }
}

export function emptyCredentialPayload(): CredentialPayload {
  return { version: 1, records: {} };
}

export function parseCredentialPayload(text: string): CredentialPayload {
  const raw: unknown = JSON.parse(text);
  if (!isRecord(raw) || raw.version !== 1 || !isRecord(raw.records)) {
    throw new Error("malformed credential payload");
  }
  const records: Record<string, CredentialRecord> = {};
  const entries = Object.entries(raw.records);
  if (entries.length > MAX_CREDENTIALS) throw new Error("too many credential records");
  for (const [key, val] of entries) {
    if (!isExactHttpsOrigin(key) || !isRecord(val)) throw new Error("invalid credential origin entry");
    if (
      val.origin !== key ||
      typeof val.username !== "string" || val.username.length === 0 || val.username.length > MAX_USERNAME_CHARS ||
      typeof val.password !== "string" || val.password.length === 0 || val.password.length > MAX_PASSWORD_CHARS ||
      typeof val.updatedAt !== "string" || val.updatedAt.length === 0 || val.updatedAt.length > 40
    ) {
      throw new Error("malformed credential record");
    }
    records[key] = {
      origin: key,
      username: val.username,
      password: val.password,
      updatedAt: val.updatedAt,
    };
  }
  return { version: 1, records };
}

function bounded<T>(op: Promise<T>, ms: number, what: string): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  return Promise.race([op, new Promise<never>((_, reject) => { timer = setTimeout(() => reject(new Error(what)), ms); })])
    .finally(() => clearTimeout(timer));
}

function msgOf(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

function chromeLocal(): LocalArea {
  return {
    get: k => chrome.storage.local.get(k),
    set: i => chrome.storage.local.set(i),
    remove: k => chrome.storage.local.remove(k),
  };
}

function chromeSession(): SessionArea | undefined {
  if (typeof chrome === "undefined") return undefined;
  const s = chrome.storage?.session;
  return s ? { get: k => s.get(k), set: i => s.set(i), ...(typeof s.remove === "function" ? { remove: k => s.remove(k) } : {}) } : undefined;
}

export interface CredentialStoreOptions {
  local?: LocalArea;
  session?: SessionArea | null;
  sessionTimeoutMs?: number;
  iterations?: number;
  now?: () => number;
}

export function createCredentialStore(opts: CredentialStoreOptions = {}) {
  const local = opts.local ?? chromeLocal();
  const session = opts.session === undefined ? chromeSession() : opts.session ?? undefined;
  const sessionTimeoutMs = opts.sessionTimeoutMs ?? SESSION_TIMEOUT_MS;
  const iterations = opts.iterations ?? VAULT_DEFAULT_ITERATIONS;
  const now = opts.now ?? Date.now;

  let keyMem: { key: CryptoKey; salt: Uint8Array<ArrayBuffer>; iterations: number } | null = null;
  let keyRevoked = false;
  let lockGeneration = 0;
  const serialize = createLock();

  async function loadSessionKey(): Promise<{ key: CryptoKey; salt: Uint8Array<ArrayBuffer>; iterations: number } | null> {
    if (keyMem) return keyMem;
    if (!session || keyRevoked) return null;
    const generation = lockGeneration;
    try {
      if ((await local.get(CREDENTIALS_REVOKED_KEY))[CREDENTIALS_REVOKED_KEY] === true) { keyRevoked = true; return null; }
      const raw = (await bounded(session.get(CREDENTIALS_SESSION_KEY), sessionTimeoutMs, "session storage timed out"))[CREDENTIALS_SESSION_KEY];
      if (!isSessionKeyRecord(raw)) return null;
      const key = await importSessionKey(raw.keyB64);
      const salt = base64ToBytes(raw.saltB64);
      if (generation !== lockGeneration) return null;
      keyMem = { key, salt, iterations: raw.iterations };
      return keyMem;
    } catch {
      return null;
    }
  }

  async function saveSessionKey(key: CryptoKey, salt: Uint8Array<ArrayBuffer>, iter: number): Promise<void> {
    keyMem = { key, salt, iterations: iter };
    keyRevoked = false;
    await local.remove(CREDENTIALS_REVOKED_KEY).catch(() => undefined);
    if (!session) return;
    try {
      const keyB64 = await exportSessionKey(key);
      await bounded(
        session.set({ [CREDENTIALS_SESSION_KEY]: { keyB64, saltB64: bytesToBase64(salt), iterations: iter } }),
        sessionTimeoutMs,
        "session storage timed out",
      );
    } catch {
      // Keep in-memory key for this worker lifetime; session cache is best effort.
    }
  }

  async function clearSessionKey(): Promise<void> {
    lockGeneration++;
    keyMem = null;
    if (!session) return;
    try {
      if (typeof session.remove === "function") {
        await bounded(session.remove(CREDENTIALS_SESSION_KEY), sessionTimeoutMs, "session storage timed out");
      } else {
        await bounded(session.set({ [CREDENTIALS_SESSION_KEY]: null }), sessionTimeoutMs, "session storage timed out");
      }
    } catch (e) {
      keyRevoked = true;
      await local.set({ [CREDENTIALS_REVOKED_KEY]: true }).catch(() => undefined);
      throw new Error(`credential session key could not be removed (${msgOf(e)}); it will not be used again. Lock again to retry`);
    }
  }

  async function readEnvelope(): Promise<EncryptedEnvelope | null> {
    const raw = (await local.get(CREDENTIALS_KEY))[CREDENTIALS_KEY];
    if (raw === undefined) return null;
    if (!isEncryptedEnvelope(raw)) {
      throw new VaultDecryptionError("Encrypted credential store is malformed.");
    }
    return raw;
  }

  async function loadUnlockedPayload(): Promise<{ payload: CredentialPayload; active: { key: CryptoKey; salt: Uint8Array<ArrayBuffer>; iterations: number } }> {
    const env = await readEnvelope();
    if (env === null) {
      throw new CredentialSetupRequiredError("Create a credential passphrase before saving or accessing sign-in credentials.");
    }
    const active = await loadSessionKey();
    if (!active) {
      throw new VaultLockedError("Credential store is locked. Enter your passphrase to unlock.");
    }
    const payload = await decryptEnvelope(env, active.key, parseCredentialPayload);
    return { payload, active };
  }

  return {
    async status(): Promise<CredentialStatus> {
      const raw = (await local.get(CREDENTIALS_KEY))[CREDENTIALS_KEY];
      const initialized = isEncryptedEnvelope(raw);
      if (!initialized) return { initialized: false, locked: true, requiresSetup: true };
      const active = await loadSessionKey();
      return { initialized: true, locked: active === null, requiresSetup: false };
    },

    async setup(passphrase: string): Promise<void> {
      validatePassphrase(passphrase);
      return serialize(async () => {
        const existing = (await local.get(CREDENTIALS_KEY))[CREDENTIALS_KEY];
        if (existing !== undefined) {
          throw new Error("Credential store is already initialized. Unlock it with your passphrase or reset it first.");
        }
        const salt = generateSalt();
        const key = await deriveVaultKey(passphrase, salt, iterations);
        const env = await encryptEnvelope(emptyCredentialPayload(), key, salt, iterations);
        await local.set({ [CREDENTIALS_KEY]: env });
        await saveSessionKey(key, salt, iterations);
      });
    },

    async unlock(passphrase: string): Promise<void> {
      if (typeof passphrase !== "string" || passphrase.length === 0) {
        throw new VaultDecryptionError("Enter your credential passphrase.");
      }
      return serialize(async () => {
        const env = await readEnvelope();
        if (env === null) {
          throw new CredentialSetupRequiredError("Create a credential passphrase before unlocking sign-in credentials.");
        }
        const salt = base64ToBytes(env.salt);
        const key = await deriveVaultKey(passphrase, salt, env.iterations);
        await decryptEnvelope(env, key, parseCredentialPayload);
        await saveSessionKey(key, salt, env.iterations);
      });
    },

    async lock(): Promise<void> {
      await clearSessionKey();
    },

    async save(origin: string, username: string, password: string): Promise<CredentialRecord> {
      if (!isExactHttpsOrigin(origin)) throw new Error("Credential origin must be an exact HTTPS origin.");
      if (typeof username !== "string" || username.trim().length === 0 || username.length > MAX_USERNAME_CHARS) {
        throw new Error("Credential username must be a non-empty bounded string.");
      }
      if (typeof password !== "string" || password.length === 0 || password.length > MAX_PASSWORD_CHARS) {
        throw new Error("Credential password must be a non-empty bounded string.");
      }
      return serialize(async () => {
        const { payload, active } = await loadUnlockedPayload();
        const replacing = Object.hasOwn(payload.records, origin);
        if (!replacing && Object.keys(payload.records).length >= MAX_CREDENTIALS) {
          throw new Error(`Credential store is full (max ${MAX_CREDENTIALS} origins).`);
        }
        const record: CredentialRecord = {
          origin,
          username: username.trim(),
          password,
          updatedAt: new Date(now()).toISOString(),
        };
        const next: CredentialPayload = {
          version: 1,
          records: { ...payload.records, [origin]: record },
        };
        const env = await encryptEnvelope(next, active.key, active.salt, active.iterations);
        await local.set({ [CREDENTIALS_KEY]: env });
        return record;
      });
    },

    async listOrigins(): Promise<string[]> {
      return serialize(async () => {
        const env = await readEnvelope();
        if (env === null) return [];
        const active = await loadSessionKey();
        if (!active) throw new VaultLockedError("Credential store is locked. Enter your passphrase to unlock.");
        const payload = await decryptEnvelope(env, active.key, parseCredentialPayload);
        return Object.keys(payload.records).sort();
      });
    },

    async getForOrigin(origin: string): Promise<CredentialRecord | null> {
      if (!isExactHttpsOrigin(origin)) throw new Error("Credential lookup requires an exact HTTPS origin.");
      return serialize(async () => {
        const env = await readEnvelope();
        if (env === null) return null;
        const active = await loadSessionKey();
        if (!active) throw new VaultLockedError("Credential store is locked. Enter your passphrase to unlock.");
        const payload = await decryptEnvelope(env, active.key, parseCredentialPayload);
        return Object.hasOwn(payload.records, origin) ? payload.records[origin]! : null;
      });
    },

    async deleteOrigin(origin: string): Promise<boolean> {
      if (!isExactHttpsOrigin(origin)) throw new Error("Credential origin must be an exact HTTPS origin.");
      return serialize(async () => {
        const { payload, active } = await loadUnlockedPayload();
        if (!Object.hasOwn(payload.records, origin)) return false;
        const records = { ...payload.records };
        delete records[origin];
        const env = await encryptEnvelope({ version: 1, records }, active.key, active.salt, active.iterations);
        await local.set({ [CREDENTIALS_KEY]: env });
        return true;
      });
    },

    async reset(): Promise<void> {
      return serialize(async () => {
        await local.remove(CREDENTIALS_KEY);
        let cleared = true;
        try {
          await clearSessionKey();
        } catch {
          cleared = false;
        }
        if (cleared) {
          await local.remove(CREDENTIALS_REVOKED_KEY).catch(() => undefined);
          keyRevoked = false;
        }
      });
    },

    /** Non-throwing snapshot of unlocked usernames and passwords for defense-in-depth AI request scrubbing. */
    async unlockedSecrets(): Promise<{ usernames: string[]; passwords: string[] }> {
      try {
        const env = await readEnvelope();
        if (env === null) return { usernames: [], passwords: [] };
        const active = await loadSessionKey();
        if (!active) return { usernames: [], passwords: [] };
        const payload = await decryptEnvelope(env, active.key, parseCredentialPayload);
        const usernames = new Set<string>();
        const passwords = new Set<string>();
        for (const rec of Object.values(payload.records)) {
          if (rec.username.length > 0) usernames.add(rec.username);
          if (rec.password.length > 0) passwords.add(rec.password);
        }
        return { usernames: [...usernames], passwords: [...passwords] };
      } catch {
        return { usernames: [], passwords: [] };
      }
    },
  };
}

const credentialStore = createCredentialStore();
export const credentialsStatus = credentialStore.status;
export const credentialsSetup = credentialStore.setup;
export const credentialsUnlock = credentialStore.unlock;
export const credentialsLock = credentialStore.lock;
export const credentialsSave = credentialStore.save;
export const credentialsListOrigins = credentialStore.listOrigins;
export const credentialsGetForOrigin = credentialStore.getForOrigin;
export const credentialsDeleteOrigin = credentialStore.deleteOrigin;
export const credentialsReset = credentialStore.reset;
export const unlockedCredentialSecrets = credentialStore.unlockedSecrets;
