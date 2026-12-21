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
export const LEGACY_SIGNIN_CREDS_KEY = "vaniSigninCreds";
const LEGACY_SIGNIN_SESSION_KEY = "vaniSigninSessionKey";
const LEGACY_SIGNIN_REVOKED_KEY = "vaniSigninRevoked";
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

export interface CredentialSummary {
  origin: string;
  username: string;
  updatedAt: string;
}

export type CredentialOriginCheck =
  | { state: "unconfigured" }
  | { state: "locked" }
  | { state: "none" }
  | { state: "ready"; username: string };

export interface CredentialStoreStatus {
  mode: StorageMode;
  locked: boolean;
  initialized: boolean;
  migrationPending: boolean;
  legacyMigrationPending?: boolean;
}

export interface CredentialMigrationResult {
  migrated: number;
  origins: string[];
}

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

function parseLegacySignInMap(text: string): CredentialMap {
  let raw: unknown;
  try { raw = JSON.parse(text); } catch {
    throw new VaultDecryptionError("Decrypted legacy sign-in store is not valid JSON.");
  }
  if (!isRecord(raw) || raw.v !== 1 || !isRecord(raw.entries)) {
    throw new VaultDecryptionError("Decrypted legacy sign-in store has an invalid format.");
  }
  const out: CredentialMap = Object.create(null) as CredentialMap;
  for (const [k, v] of Object.entries(raw.entries)) {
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

function summarizeMap(items: CredentialMap): CredentialSummary[] {
  return Object.keys(items)
    .sort()
    .map(origin => {
      const rec = items[origin]!;
      return { origin: rec.origin, username: rec.username, updatedAt: rec.updatedAt };
    });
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
  unlock(passphrase: string): Promise<void>;
  lock(): Promise<void>;
  /** Delete the browser-held sign-in stores, current and legacy. Only on the user's explicit Reset. */
  reset(): Promise<void>;
  put(origin: string, username: string, password: string): Promise<{ origin: string; updatedAt: string }>;
  get(origin: string): Promise<CredentialRecord | null>;
  checkOrigin(origin: string | null): Promise<CredentialOriginCheck>;
  listOrigins(): Promise<string[]>;
  listSummaries(): Promise<CredentialSummary[]>;
  delete(origin: string): Promise<{ removed: boolean }>;
  migrate(passphrase: string): Promise<CredentialMigrationResult>;
  migrateToKeychain(passphrase: string): Promise<CredentialMigrationResult>;
  /** Hydrate active secrets on demand (e.g. after MV3 service-worker restart) for outbound AI scrubbing. */
  hydrateActiveSecrets(origin?: string | null): Promise<CredentialRecord[]>;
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
  // Whether the whole browser store has been read into activeByOrigin. A non-empty map does not say so:
  // one put or get leaves it holding one origin of many.
  let hydrated = false;

  function holdAll(items: CredentialMap): void {
    for (const rec of Object.values(items)) activeByOrigin.set(rec.origin, rec);
    hydrated = true;
  }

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
    hydrated = false;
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

  function parseNativeSummaries(r: Record<string, unknown>): CredentialSummary[] {
    if (Array.isArray(r.items)) {
      const byOrigin = new Map<string, CredentialSummary>();
      for (const row of r.items) {
        if (!isRecord(row)) continue;
        const origin = normalizeOrigin(row.origin);
        if (!origin) continue;
        byOrigin.set(origin, {
          origin,
          username: typeof row.username === "string" ? row.username.slice(0, MAX_USERNAME_CHARS) : "",
          updatedAt: typeof row.updatedAt === "string" ? row.updatedAt.slice(0, 40) : "",
        });
      }
      return [...byOrigin.values()].sort((a, b) => a.origin.localeCompare(b.origin));
    }
    // A reply with neither list is a list that failed: reading it as empty would let a migration overwrite entries.
    if (!Array.isArray(r.origins)) throw new Error("Mac app returned a malformed credential list.");
    return r.origins
      .filter((o): o is string => normalizeOrigin(o) !== null)
      .sort()
      .map(origin => ({ origin, username: "", updatedAt: "" }));
  }

  async function clearLegacySignInArtifacts(): Promise<void> {
    // Not caught: a store that is still there must not read as migrated or reset.
    await local.remove(LEGACY_SIGNIN_CREDS_KEY);
    await local.remove(LEGACY_SIGNIN_REVOKED_KEY).catch(() => undefined);
    if (!session) return;
    try {
      if (session.remove) await bounded(session.remove(LEGACY_SIGNIN_SESSION_KEY), sessionTimeoutMs, "session storage timed out");
      else await bounded(session.set({ [LEGACY_SIGNIN_SESSION_KEY]: null }), sessionTimeoutMs, "session storage timed out");
    } catch { /* best-effort cleanup of legacy session key */ }
  }

  const store: CredentialStore = {
    async status(): Promise<CredentialStoreStatus> {
      let mode: StorageMode = "browser";
      try {
        mode = await storageMode();
      } catch {
        mode = "mac-app";
      }
      const raw = (await local.get(CREDENTIALS_KEY))[CREDENTIALS_KEY];
      const legacyRaw = (await local.get(LEGACY_SIGNIN_CREDS_KEY))[LEGACY_SIGNIN_CREDS_KEY];
      const initialized = raw !== undefined;
      const legacyPending = legacyRaw !== undefined;
      if (mode === "mac-app") {
        return {
          mode,
          locked: false,
          initialized,
          migrationPending: initialized || legacyPending,
          ...(legacyPending ? { legacyMigrationPending: true } : {}),
        };
      }
      const active = await loadSessionKey();
      return {
        mode,
        locked: active === null,
        initialized,
        migrationPending: false,
        ...(legacyPending ? { legacyMigrationPending: true } : {}),
      };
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
        holdAll(map);
      });
    },

    async lock(): Promise<void> {
      return serialize(() => clearSessionKey());
    },

    // Discards what this browser holds, the legacy store included (there is no recovering a forgotten
    // passphrase). Keychain entries are never touched, so this applies with the Mac app too.
    async reset(): Promise<void> {
      return serialize(async () => {
        await local.remove(CREDENTIALS_KEY);
        await clearLegacySignInArtifacts();
        await clearSessionKey().catch(() => undefined);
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

    async checkOrigin(rawOrigin: string | null): Promise<CredentialOriginCheck> {
      const origin = normalizeOrigin(rawOrigin);
      if (!origin) return { state: "none" };

      const mode = await storageMode();
      if (mode === "mac-app") {
        const r = await callNative({ op: "credListOrigins" });
        const summaries = parseNativeSummaries(r);
        const hit = summaries.find(item => item.origin === origin);
        return hit ? { state: "ready", username: hit.username } : { state: "none" };
      }

      return serialize(async () => {
        const raw = (await local.get(CREDENTIALS_KEY))[CREDENTIALS_KEY];
        if (raw === undefined) return { state: "unconfigured" };
        const active = await loadSessionKey();
        if (!active) return { state: "locked" };
        const map = await loadLocalMap(active);
        const hit = Object.hasOwn(map, origin) ? map[origin] : undefined;
        return hit ? { state: "ready", username: hit.username } : { state: "none" };
      });
    },

    async listSummaries(): Promise<CredentialSummary[]> {
      const mode = await storageMode();
      if (mode === "mac-app") {
        const r = await callNative({ op: "credListOrigins" });
        return parseNativeSummaries(r);
      }

      return serialize(async () => {
        const raw = (await local.get(CREDENTIALS_KEY))[CREDENTIALS_KEY];
        if (raw === undefined) return [];
        const active = await loadSessionKey();
        if (!active) {
          throw new VaultLockedError("Browser credential store is locked. Unlock with your passphrase first.");
        }
        return summarizeMap(await loadLocalMap(active));
      });
    },

    async listOrigins(): Promise<string[]> {
      return (await store.listSummaries()).map(item => item.origin);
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

    async migrate(passphrase: string): Promise<CredentialMigrationResult> {
      return serialize(async () => {
        const mode = await storageMode();
        const rawCurrent = (await local.get(CREDENTIALS_KEY))[CREDENTIALS_KEY];
        const rawLegacy = (await local.get(LEGACY_SIGNIN_CREDS_KEY))[LEGACY_SIGNIN_CREDS_KEY];

        if (mode === "mac-app") {
          if (rawCurrent === undefined && rawLegacy === undefined) {
            return { migrated: 0, origins: [] };
          }
          if (typeof passphrase !== "string" || passphrase.length === 0) {
            throw new VaultDecryptionError("Enter your browser credential passphrase to migrate to macOS Keychain.");
          }
          let currentMap: CredentialMap | null = null;
          let legacyMap: CredentialMap | null = null;
          let legacyFailure: string | null = null;

          if (rawCurrent !== undefined) {
            const env = assertEnvelope(rawCurrent);
            const salt = base64ToBytes(env.salt);
            const key = await deriveVaultKey(passphrase, salt, env.iterations);
            currentMap = parseCredentialMap(await decryptEnvelope(env, key));
          }

          if (rawLegacy !== undefined) {
            try {
              if (!isEncryptedEnvelope(rawLegacy)) {
                throw new VaultDecryptionError("Legacy sign-in store is not a valid AES-256-GCM envelope.");
              }
              const salt = base64ToBytes(rawLegacy.salt);
              const key = await deriveVaultKey(passphrase, salt, rawLegacy.iterations);
              legacyMap = parseLegacySignInMap(await decryptEnvelope(rawLegacy, key));
            } catch (e) {
              if (currentMap === null) throw e;
              // The current store still moves; the failure is reported once it has, and the legacy data stays.
              legacyFailure = msgOf(e);
            }
          }

          // A legacy entry never replaces one the Keychain already holds, or one the current browser store
          // brings. Listed before any write, so a list that fails changes nothing.
          const held = legacyMap === null
            ? new Set<string>()
            : new Set(parseNativeSummaries(await callNative({ op: "credListOrigins" })).map(item => item.origin));
          const migratedRecords: CredentialRecord[] = [];
          const send = async (rec: CredentialRecord): Promise<void> => {
            await callNative({ op: "credPut", origin: rec.origin, username: rec.username, password: rec.password });
            migratedRecords.push(rec);
          };
          for (const origin of Object.keys(currentMap ?? {}).sort()) {
            await send(currentMap![origin]!);
            held.add(origin);
          }
          for (const origin of Object.keys(legacyMap ?? {}).sort()) {
            if (!held.has(origin)) await send(legacyMap![origin]!);
          }

          // Only remove browser copies after every Keychain write has succeeded.
          if (currentMap) {
            await local.remove(CREDENTIALS_KEY);
            await clearSessionKey().catch(() => undefined);
          }
          if (legacyMap) {
            await clearLegacySignInArtifacts();
          }
          // Restore active secrets for the migrated origins so outbound AI scrubbing stays active.
          for (const rec of migratedRecords) activeByOrigin.set(rec.origin, rec);
          const origins = migratedRecords.map(rec => rec.origin).sort();
          if (legacyFailure !== null) {
            throw new VaultDecryptionError(`Moved ${origins.length} saved sign-in(s) to macOS Keychain, but the older sign-in store was not moved (${legacyFailure}). It is kept: retry with its passphrase, or Reset to discard it.`);
          }
          return { migrated: origins.length, origins };
        }

        // Browser-only mode: migrate legacy vaniSigninCreds -> encrypted vaniCredentials.
        if (rawLegacy === undefined) {
          return { migrated: 0, origins: [] };
        }
        if (typeof passphrase !== "string" || passphrase.length === 0) {
          throw new VaultDecryptionError("Enter your legacy sign-in store passphrase to migrate.");
        }
        if (!isEncryptedEnvelope(rawLegacy)) {
          throw new VaultDecryptionError("Legacy sign-in store is not a valid AES-256-GCM envelope.");
        }
        const legacySalt = base64ToBytes(rawLegacy.salt);
        const legacyKey = await deriveVaultKey(passphrase, legacySalt, rawLegacy.iterations);
        const legacyMap = parseLegacySignInMap(await decryptEnvelope(rawLegacy, legacyKey));
        const legacyOrigins = Object.keys(legacyMap).sort();

        let targetActive: ActiveKey;
        let targetMap: CredentialMap;
        if (rawCurrent === undefined) {
          validatePassphrase(passphrase);
          const salt = generateSalt();
          const key = await deriveVaultKey(passphrase, salt, iterations);
          targetActive = { key, salt, iterations };
          targetMap = Object.create(null) as CredentialMap;
        } else {
          let active = await loadSessionKey();
          if (!active) {
            const env = assertEnvelope(rawCurrent);
            try {
              const salt = base64ToBytes(env.salt);
              const key = await deriveVaultKey(passphrase, salt, env.iterations);
              await decryptEnvelope(env, key);
              active = { key, salt, iterations: env.iterations };
            } catch {
              throw new VaultLockedError("Unlock your browser credential store first before migrating legacy sign-in credentials.");
            }
          }
          targetActive = active;
          targetMap = await loadLocalMap(targetActive);
        }

        for (const origin of legacyOrigins) {
          if (!Object.hasOwn(targetMap, origin)) {
            targetMap[origin] = legacyMap[origin]!;
          }
        }
        await writeLocalMap(targetMap, targetActive);
        await saveSessionKey(targetActive.key, targetActive.salt, targetActive.iterations);
        // Delete legacy vaniSigninCreds only after vaniCredentials is persisted.
        await clearLegacySignInArtifacts();
        holdAll(targetMap);
        return { migrated: legacyOrigins.length, origins: legacyOrigins };
      });
    },

    async migrateToKeychain(passphrase: string): Promise<CredentialMigrationResult> {
      if ((await storageMode()) !== "mac-app") {
        throw new Error("Credential migration to macOS Keychain requires the Vani Apply Mac app.");
      }
      return store.migrate(passphrase);
    },

    async hydrateActiveSecrets(origin?: string | null): Promise<CredentialRecord[]> {
      let mode: StorageMode = "mac-app";
      try {
        mode = await storageMode();
      } catch {
        mode = "mac-app";
      }
      if (mode === "browser") {
        // Serialized, so a concurrent lock cannot be followed by this read refilling the map.
        return serialize(async () => {
          if (!hydrated) {
            try {
              const active = await loadSessionKey();
              if (active) holdAll(await loadLocalMap(active));
            } catch { /* locked or corrupt: nothing to hydrate, and the next request tries again */ }
          }
          return [...activeByOrigin.values()];
        });
      }
      const norm = normalizeOrigin(origin);
      if (norm && !activeByOrigin.has(norm)) {
        try {
          await store.get(norm);
        } catch { /* unreachable or unavailable: keep scrubbing best-effort */ }
      }
      return [...activeByOrigin.values()];
    },

    activeSecrets(): CredentialRecord[] {
      return [...activeByOrigin.values()];
    },
  };
  return store;
}
