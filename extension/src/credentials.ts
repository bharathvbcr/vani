// Split origin-scoped credential store:
// - Mac app mode (useNative()): routes credPut/credGet/credListOrigins/credDelete over native messaging
//   to macOS Keychain (kSecClassInternetPassword), failing closed when the Mac app is linked and unreachable.
// - Browser-only mode: mandatory AES-256-GCM encrypted vaniCredentials envelope in chrome.storage.local
//   using vault.ts PBKDF2-SHA256 + AES-GCM primitives, with derived key cached only in chrome.storage.session.
//   No plaintext fallback and no disable-encryption option.
// Credentials never touch Bank, bank.json, fill-reports.jsonl, or activity.jsonl.
import { createLock, isRecord } from "./guards";
import { BankUnreachableError, type LocalArea, type SessionArea, type StorageMode } from "./store";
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

export const CREDENTIALS_KEY = "vaniCredentials";
export const CREDENTIALS_SESSION_KEY = "vaniCredentialsSessionKey";
const CREDENTIALS_REVOKED_KEY = "vaniCredentialsKeyRevoked";
const SESSION_TIMEOUT_MS = 2_000;
export const MAX_ORIGIN_CHARS = 256;
export const MAX_USERNAME_CHARS = 512;
export const MAX_PASSWORD_CHARS = 4096;

export interface CredentialRecord {
  origin: string;
  username: string;
  password: string;
  updatedAt: string;
}

export interface CredentialStoreStatus {
  mode: StorageMode;
  locked: boolean;
  initialized: boolean;
  migrationPending: boolean;
}

export interface CredentialMigrationResult {
  migrated: number;
  origins: string[];
}

export type CredentialOriginCheck =
  | { state: "unconfigured" }
  | { state: "locked" }
  | { state: "none" }
  | { state: "ready"; username?: string }
  | { state: "unreachable" };

export class CredentialOriginError extends Error {
  override name = "CredentialOriginError";
  readonly code = "bad_request";
}

interface ActiveKey {
  key: CryptoKey;
  salt: Uint8Array<ArrayBuffer>;
  iterations: number;
}

type CredentialMap = Record<string, CredentialRecord>;

const msgOf = (e: unknown): string => (e instanceof Error ? e.message : String(e));

function bounded<T>(p: Promise<T>, ms: number, message: string): Promise<T> {
  return new Promise((resolve, reject) => {
    const t = setTimeout(() => reject(new Error(message)), ms);
    p.then(
      v => { clearTimeout(t); resolve(v); },
      e => { clearTimeout(t); reject(e); },
    );
  });
}

/** Validate and normalize an exact http(s) origin (scheme + host + optional non-default port; no path/query/hash/userinfo). */
export function normalizeOrigin(raw: unknown): string | null {
  if (typeof raw !== "string" || raw.length === 0 || raw.length > MAX_ORIGIN_CHARS) return null;
  let u: URL;
  try { u = new URL(raw); } catch { return null; }
  if (u.protocol !== "http:" && u.protocol !== "https:") return null;
  if (u.username !== "" || u.password !== "") return null;
  if (u.origin === "null" || u.origin !== raw) return null;
  return u.origin;
}

function validateUsername(raw: unknown): string {
  if (typeof raw !== "string" || raw.length === 0 || raw.length > MAX_USERNAME_CHARS || /[\u0000-\u001f\u007f]/.test(raw)) {
    throw new CredentialOriginError("Username must be a non-empty bounded string without control characters.");
  }
  return raw;
}

function validatePassword(raw: unknown): string {
  if (typeof raw !== "string" || raw.length === 0 || raw.length > MAX_PASSWORD_CHARS) {
    throw new CredentialOriginError("Password must be a non-empty bounded string.");
  }
  return raw;
}

function parseCredentialMap(text: string): CredentialMap {
  let raw: unknown;
  try { raw = JSON.parse(text); } catch {
    throw new VaultDecryptionError("Decrypted credential store is not valid JSON.");
  }
  if (!isRecord(raw) || raw.v !== 1 || !isRecord(raw.items)) {
    throw new VaultDecryptionError("Decrypted credential store has an invalid format.");
  }
  const out: CredentialMap = Object.create(null) as CredentialMap;
  for (const [k, v] of Object.entries(raw.items)) {
    const origin = normalizeOrigin(k);
    if (!origin || !isRecord(v)) continue;
    if (typeof v.username !== "string" || typeof v.password !== "string" || v.username === "" || v.password === "") continue;
    out[origin] = {
      origin,
      username: v.username.slice(0, MAX_USERNAME_CHARS),
      password: v.password.slice(0, MAX_PASSWORD_CHARS),
      updatedAt: typeof v.updatedAt === "string" ? v.updatedAt.slice(0, 40) : new Date(0).toISOString(),
    };
  }
  return out;
}

function serializeCredentialMap(items: CredentialMap): string {
  const plain: Record<string, CredentialRecord> = {};
  for (const origin of Object.keys(items).sort()) {
    const rec = items[origin];
    if (rec) plain[origin] = rec;
  }
  return JSON.stringify({ v: 1, items: plain });
}

export interface CredentialStoreOptions {
  storageMode: () => Promise<StorageMode>;
  nativeCall: (msg: object) => Promise<unknown>;
  local: LocalArea;
  session?: SessionArea;
  iterations?: number;
  now?: () => string;
  sessionTimeoutMs?: number;
}

export interface CredentialStore {
  status(): Promise<CredentialStoreStatus>;
  checkOrigin(origin: string): Promise<CredentialOriginCheck>;
  unlock(passphrase: string): Promise<void>;
  lock(): Promise<void>;
  reset(): Promise<void>;
  put(origin: string, username: string, password: string): Promise<{ origin: string; updatedAt: string }>;
  get(origin: string): Promise<CredentialRecord | null>;
  listOrigins(): Promise<string[]>;
  delete(origin: string): Promise<{ removed: boolean }>;
  migrateToKeychain(passphrase: string): Promise<CredentialMigrationResult>;
  /** In-memory active credentials seen in this session, used only to scrub outbound AI requests. */
  activeSecrets(): CredentialRecord[];
}

export function createCredentialStore(opts: CredentialStoreOptions): CredentialStore {
  const { storageMode, nativeCall, local, session } = opts;
  const iterations = opts.iterations ?? VAULT_DEFAULT_ITERATIONS;
  const now = opts.now ?? (() => new Date().toISOString());
  const sessionTimeoutMs = opts.sessionTimeoutMs ?? SESSION_TIMEOUT_MS;
  const serialize = createLock();

  let keyMem: ActiveKey | null = null;
  let keyRevoked = false;
  const activeByOrigin = new Map<string, CredentialRecord>();

  async function saveSessionKey(key: CryptoKey, salt: Uint8Array<ArrayBuffer>, iter: number): Promise<void> {
    keyMem = { key, salt, iterations: iter };
    keyRevoked = false;
    await local.remove(CREDENTIALS_REVOKED_KEY).catch(() => undefined);
    if (!session) return;
    const keyB64 = await exportSessionKey(key);
    await bounded(
      session.set({ [CREDENTIALS_SESSION_KEY]: { keyB64, saltB64: bytesToBase64(salt), iterations: iter } }),
      sessionTimeoutMs,
      "session storage timed out",
    );
  }

  async function clearSessionKey(): Promise<void> {
    keyMem = null;
    activeByOrigin.clear();
    if (!session) return;
    try {
      if (session.remove) {
        await bounded(session.remove(CREDENTIALS_SESSION_KEY), sessionTimeoutMs, "session storage timed out");
      } else {
        await bounded(session.set({ [CREDENTIALS_SESSION_KEY]: null }), sessionTimeoutMs, "session storage timed out");
      }
      keyRevoked = false;
      await local.remove(CREDENTIALS_REVOKED_KEY).catch(() => undefined);
    } catch (e) {
      keyRevoked = true;
      await local.set({ [CREDENTIALS_REVOKED_KEY]: true }).catch(() => undefined);
      throw new Error(`Could not clear credential session key (${msgOf(e)})`);
    }
  }

  async function loadSessionKey(): Promise<ActiveKey | null> {
    if (keyMem) return keyMem;
    if (keyRevoked) return null;
    try {
      if ((await local.get(CREDENTIALS_REVOKED_KEY))[CREDENTIALS_REVOKED_KEY] === true) {
        keyRevoked = true;
        return null;
      }
    } catch {
      return null;
    }
    if (!session) return null;
    try {
      const rec = (await bounded(session.get(CREDENTIALS_SESSION_KEY), sessionTimeoutMs, "session storage timed out"))[CREDENTIALS_SESSION_KEY];
      if (!isSessionKeyRecord(rec)) return null;
      const key = await importSessionKey(rec.keyB64);
      const salt = base64ToBytes(rec.saltB64);
      keyMem = { key, salt, iterations: rec.iterations };
      return keyMem;
    } catch {
      return null;
    }
  }

  function assertEnvelope(raw: unknown): EncryptedEnvelope {
    if (!isEncryptedEnvelope(raw)) {
      throw new VaultDecryptionError("Browser credential store is not a valid AES-256-GCM envelope.");
    }
    return raw;
  }

  async function loadLocalMap(active: ActiveKey): Promise<CredentialMap> {
    const raw = (await local.get(CREDENTIALS_KEY))[CREDENTIALS_KEY];
    if (raw === undefined) return Object.create(null) as CredentialMap;
    const text = await decryptEnvelope(assertEnvelope(raw), active.key);
    return parseCredentialMap(text);
  }

  async function writeLocalMap(items: CredentialMap, active: ActiveKey): Promise<void> {
    const env = await encryptEnvelope(serializeCredentialMap(items), active.key, active.salt, active.iterations);
    await local.set({ [CREDENTIALS_KEY]: env });
  }

  async function callNative(msg: object): Promise<Record<string, unknown>> {
    let reply: unknown;
    try {
      reply = await nativeCall(msg);
    } catch (e) {
      throw new BankUnreachableError(`Vani Apply Mac app is unreachable (${msgOf(e)})`);
    }
    if (!isRecord(reply)) {
      throw new BankUnreachableError("Vani Apply Mac app returned a malformed credential reply.");
    }
    if (typeof reply.error === "string") {
      if (reply.code === "unreachable") {
        throw new BankUnreachableError(reply.error);
      }
      throw new Error(reply.error);
    }
    return reply;
  }

  return {
    async status(): Promise<CredentialStoreStatus> {
      let mode: StorageMode = "browser";
      try {
        mode = await storageMode();
      } catch {
        mode = "mac-app";
      }
      const raw = (await local.get(CREDENTIALS_KEY))[CREDENTIALS_KEY];
      const initialized = raw !== undefined;
      if (mode === "mac-app") {
        return {
          mode,
          locked: false,
          initialized,
          migrationPending: initialized,
        };
      }
      const active = await loadSessionKey();
      return {
        mode,
        locked: active === null,
        initialized,
        migrationPending: false,
      };
    },

    async checkOrigin(rawOrigin: string): Promise<CredentialOriginCheck> {
      const origin = normalizeOrigin(rawOrigin);
      if (!origin) return { state: "none" };
      let mode: StorageMode;
      try {
        mode = await storageMode();
      } catch {
        return { state: "unreachable" };
      }
      if (mode === "mac-app") {
        try {
          const r = await callNative({ op: "credListOrigins" });
          const origins = Array.isArray(r.origins)
            ? r.origins.filter((o): o is string => normalizeOrigin(o) !== null)
            : [];
          if (!origins.includes(origin)) return { state: "none" };
          const cached = activeByOrigin.get(origin);
          return cached ? { state: "ready", username: cached.username } : { state: "ready" };
        } catch (e) {
          if (e instanceof BankUnreachableError) return { state: "unreachable" };
          throw e;
        }
      }
      return serialize(async () => {
        const raw = (await local.get(CREDENTIALS_KEY))[CREDENTIALS_KEY];
        if (raw === undefined) return { state: "unconfigured" };
        const active = await loadSessionKey();
        if (!active) return { state: "locked" };
        const map = await loadLocalMap(active);
        const rec = Object.hasOwn(map, origin) ? map[origin]! : null;
        if (!rec) return { state: "none" };
        return { state: "ready", username: rec.username };
      });
    },

    async unlock(passphrase: string): Promise<void> {
      return serialize(async () => {
        if ((await storageMode()) === "mac-app") {
          throw new Error("Browser credential unlock applies only when credentials are stored in this browser.");
        }
        const raw = (await local.get(CREDENTIALS_KEY))[CREDENTIALS_KEY];
        if (raw === undefined) {
          validatePassphrase(passphrase);
          const salt = generateSalt();
          const key = await deriveVaultKey(passphrase, salt, iterations);
          const env = await encryptEnvelope(serializeCredentialMap(Object.create(null) as CredentialMap), key, salt, iterations);
          await local.set({ [CREDENTIALS_KEY]: env });
          await saveSessionKey(key, salt, iterations);
          return;
        }
        if (typeof passphrase !== "string" || passphrase.length === 0) {
          throw new VaultDecryptionError("Enter your credential vault passphrase.");
        }
        const env = assertEnvelope(raw);
        const salt = base64ToBytes(env.salt);
        const key = await deriveVaultKey(passphrase, salt, env.iterations);
        const text = await decryptEnvelope(env, key);
        const map = parseCredentialMap(text);
        await saveSessionKey(key, salt, env.iterations);
        activeByOrigin.clear();
        for (const rec of Object.values(map)) activeByOrigin.set(rec.origin, rec);
      });
    },

    async lock(): Promise<void> {
      return serialize(() => clearSessionKey());
    },

    async reset(): Promise<void> {
      return serialize(async () => {
        if ((await storageMode()) === "mac-app") {
          throw new Error("Browser credential reset applies only when credentials are stored in this browser.");
        }
        await local.remove(CREDENTIALS_KEY);
        await clearSessionKey().catch(() => undefined);
        keyMem = null;
        keyRevoked = false;
        activeByOrigin.clear();
        await local.remove(CREDENTIALS_REVOKED_KEY).catch(() => undefined);
      });
    },

    async put(rawOrigin: string, rawUsername: string, rawPassword: string): Promise<{ origin: string; updatedAt: string }> {
      const origin = normalizeOrigin(rawOrigin);
      if (!origin) throw new CredentialOriginError("Invalid credential origin.");
      const username = validateUsername(rawUsername);
      const password = validatePassword(rawPassword);

      return serialize(async () => {
        const mode = await storageMode();
        if (mode === "mac-app") {
          const r = await callNative({ op: "credPut", origin, username, password });
          const updatedAt = typeof r.updatedAt === "string" ? r.updatedAt : now();
          activeByOrigin.set(origin, { origin, username, password, updatedAt });
          return { origin, updatedAt };
        }
        const active = await loadSessionKey();
        if (!active) {
          throw new VaultLockedError("Browser credential store is locked. Unlock with your passphrase first.");
        }
        const map = await loadLocalMap(active);
        const updatedAt = now();
        const rec: CredentialRecord = { origin, username, password, updatedAt };
        map[origin] = rec;
        await writeLocalMap(map, active);
        activeByOrigin.set(origin, rec);
        return { origin, updatedAt };
      });
    },

    async get(rawOrigin: string): Promise<CredentialRecord | null> {
      const origin = normalizeOrigin(rawOrigin);
      if (!origin) throw new CredentialOriginError("Invalid credential origin.");

      const mode = await storageMode();
      if (mode === "mac-app") {
        const r = await callNative({ op: "credGet", origin });
        if (r.found !== true) return null;
        if (typeof r.username !== "string" || typeof r.password !== "string") {
          throw new Error("Mac app returned an incomplete credential.");
        }
        const rec: CredentialRecord = {
          origin,
          username: r.username,
          password: r.password,
          updatedAt: typeof r.updatedAt === "string" ? r.updatedAt : "",
        };
        activeByOrigin.set(origin, rec);
        return rec;
      }

      return serialize(async () => {
        const active = await loadSessionKey();
        if (!active) {
          throw new VaultLockedError("Browser credential store is locked. Unlock with your passphrase first.");
        }
        const map = await loadLocalMap(active);
        const rec = Object.hasOwn(map, origin) ? map[origin]! : null;
        if (rec) activeByOrigin.set(origin, rec);
        return rec;
      });
    },

    async listOrigins(): Promise<string[]> {
      const mode = await storageMode();
      if (mode === "mac-app") {
        const r = await callNative({ op: "credListOrigins" });
        if (!Array.isArray(r.origins)) return [];
        return r.origins.filter((o): o is string => normalizeOrigin(o) !== null).sort();
      }

      return serialize(async () => {
        const raw = (await local.get(CREDENTIALS_KEY))[CREDENTIALS_KEY];
        if (raw === undefined) return [];
        const active = await loadSessionKey();
        if (!active) {
          throw new VaultLockedError("Browser credential store is locked. Unlock with your passphrase first.");
        }
        const map = await loadLocalMap(active);
        return Object.keys(map).sort();
      });
    },

    async delete(rawOrigin: string): Promise<{ removed: boolean }> {
      const origin = normalizeOrigin(rawOrigin);
      if (!origin) throw new CredentialOriginError("Invalid credential origin.");

      return serialize(async () => {
        const mode = await storageMode();
        if (mode === "mac-app") {
          const r = await callNative({ op: "credDelete", origin });
          activeByOrigin.delete(origin);
          return { removed: r.removed === true };
        }
        const active = await loadSessionKey();
        if (!active) {
          throw new VaultLockedError("Browser credential store is locked. Unlock with your passphrase first.");
        }
        const map = await loadLocalMap(active);
        const existed = Object.hasOwn(map, origin);
        if (existed) {
          delete map[origin];
          await writeLocalMap(map, active);
        }
        activeByOrigin.delete(origin);
        return { removed: existed };
      });
    },

    async migrateToKeychain(passphrase: string): Promise<CredentialMigrationResult> {
      return serialize(async () => {
        if ((await storageMode()) !== "mac-app") {
          throw new Error("Credential migration to macOS Keychain requires the Vani Apply Mac app.");
        }
        const raw = (await local.get(CREDENTIALS_KEY))[CREDENTIALS_KEY];
        if (raw === undefined) {
          return { migrated: 0, origins: [] };
        }
        if (typeof passphrase !== "string" || passphrase.length === 0) {
          throw new VaultDecryptionError("Enter your browser credential passphrase to migrate to macOS Keychain.");
        }
        const env = assertEnvelope(raw);
        const salt = base64ToBytes(env.salt);
        const key = await deriveVaultKey(passphrase, salt, env.iterations);
        const map = parseCredentialMap(await decryptEnvelope(env, key));
        const origins = Object.keys(map).sort();
        for (const origin of origins) {
          const rec = map[origin]!;
          await callNative({ op: "credPut", origin: rec.origin, username: rec.username, password: rec.password });
          activeByOrigin.set(rec.origin, rec);
        }
        // Only remove browser copy after every Keychain write has succeeded.
        await local.remove(CREDENTIALS_KEY);
        await clearSessionKey().catch(() => undefined);
        // Restore active secrets for the migrated origins so outbound AI scrubbing stays active.
        for (const origin of origins) {
          const rec = map[origin]!;
          activeByOrigin.set(rec.origin, rec);
        }
        return { migrated: origins.length, origins };
      });
    },

    activeSecrets(): CredentialRecord[] {
      return [...activeByOrigin.values()];
    },
  };
}
