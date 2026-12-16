// Isolated encrypted local sign-in credential store for one-click job-portal login fill.
// Strictly separate from Bank, vaniBank, and bank.json: never migrated, never exported/imported
// with the answer bank, never sent to models, and never stored in plaintext in chrome.storage.local.
// Uses Web Crypto AES-256-GCM + PBKDF2-SHA256 via vault.ts; caches the derived key only in
// chrome.storage.session with fail-closed revocation on lock.
import { createLock, isRecord } from "./guards";
import {
  type EncryptedBankEnvelope,
  VAULT_DEFAULT_ITERATIONS,
  VaultDecryptionError,
  VaultLockedError,
  base64ToBytes,
  bytesToBase64,
  decryptEnvelopeText,
  deriveVaultKey,
  encryptEnvelopeJson,
  exportSessionKey,
  generateSalt,
  importSessionKey,
  isEncryptedBankEnvelope,
  isSessionKeyRecord,
  validatePassphrase,
} from "./vault";

export const SIGNIN_CREDS_KEY = "vaniSigninCreds";
export const SIGNIN_SESSION_KEY = "vaniSigninSessionKey";
export const SIGNIN_REVOKED_KEY = "vaniSigninRevoked";
export const MAX_SIGNIN_ORIGINS = 200;
export const MAX_SIGNIN_USERNAME_CHARS = 320;
export const MAX_SIGNIN_PASSWORD_CHARS = 512;
const DEFAULT_SESSION_TIMEOUT_MS = 1_500;

export interface SignInCredential {
  origin: string;
  username: string;
  password: string;
  updatedAt: string;
}

export interface SignInCredentialSummary {
  origin: string;
  username: string;
  updatedAt: string;
}

export interface SignInStoreStatus {
  enabled: boolean;
  locked: boolean;
  count: number;
  origins: SignInCredentialSummary[];
}

export type SignInOriginCheck =
  | { state: "unconfigured" }
  | { state: "locked" }
  | { state: "none" }
  | { state: "ready"; username: string };

export type SignInOriginFill =
  | { state: "unconfigured" }
  | { state: "locked" }
  | { state: "none" }
  | { state: "ready"; username: string; password: string };

interface SignInPayload {
  v: 1;
  entries: Record<string, SignInCredential>;
}

export interface SignInStorageArea {
  get(keys: string): Promise<Record<string, unknown>>;
  set(items: Record<string, unknown>): Promise<void>;
  remove?(keys: string): Promise<void>;
}

export interface SignInStoreDeps {
  local: SignInStorageArea;
  session?: SignInStorageArea | null;
  iterations?: number;
  sessionTimeoutMs?: number;
  now?: () => string;
}

function msgOf(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

function bounded<T>(p: Promise<T>, ms: number, label: string): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    const t = setTimeout(() => reject(new Error(label)), ms);
    p.then(
      v => { clearTimeout(t); resolve(v); },
      e => { clearTimeout(t); reject(e); },
    );
  });
}

/**
 * Canonical exact origin (`protocol//host`, including non-default port).
 * Rejects non-http(s) URLs, embedded credentials, and malformed strings.
 */
export function normalizeOrigin(raw: unknown): string | null {
  if (typeof raw !== "string") return null;
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > 512) return null;
  let u: URL;
  try {
    u = new URL(trimmed);
  } catch {
    return null;
  }
  if (u.protocol !== "http:" && u.protocol !== "https:") return null;
  if (u.username || u.password) return null;
  if (!u.origin || u.origin === "null") return null;
  return u.origin;
}

function parsePayload(text: string): SignInPayload {
  let raw: unknown;
  try {
    raw = JSON.parse(text);
  } catch {
    throw new VaultDecryptionError("Decrypted sign-in store is not valid JSON.");
  }
  if (!isRecord(raw) || raw.v !== 1 || !isRecord(raw.entries)) {
    throw new VaultDecryptionError("Decrypted sign-in store has an invalid format.");
  }
  const entries: Record<string, SignInCredential> = {};
  for (const [k, v] of Object.entries(raw.entries)) {
    const origin = normalizeOrigin(k);
    if (!origin || !isRecord(v)) continue;
    if (typeof v.username !== "string" || typeof v.password !== "string") continue;
    if (!v.username || !v.password) continue;
    entries[origin] = {
      origin,
      username: v.username.slice(0, MAX_SIGNIN_USERNAME_CHARS),
      password: v.password.slice(0, MAX_SIGNIN_PASSWORD_CHARS),
      updatedAt: typeof v.updatedAt === "string" ? v.updatedAt : new Date(0).toISOString(),
    };
  }
  return { v: 1, entries };
}

function summarize(entries: Record<string, SignInCredential>): SignInCredentialSummary[] {
  return Object.values(entries)
    .map(({ origin, username, updatedAt }) => ({ origin, username, updatedAt }))
    .sort((a, b) => a.origin.localeCompare(b.origin));
}

export interface SignInStore {
  status(): Promise<SignInStoreStatus>;
  enable(passphrase: string): Promise<SignInStoreStatus>;
  unlock(passphrase: string): Promise<SignInStoreStatus>;
  lock(): Promise<SignInStoreStatus>;
  reset(): Promise<SignInStoreStatus>;
  put(origin: string, username: string, password: string): Promise<SignInStoreStatus>;
  remove(origin: string): Promise<SignInStoreStatus>;
  checkOrigin(origin: string | null): Promise<SignInOriginCheck>;
  getForOrigin(origin: string | null): Promise<SignInOriginFill>;
}

export function createSignInStore(deps: SignInStoreDeps): SignInStore {
  const {
    local,
    session = null,
    iterations = VAULT_DEFAULT_ITERATIONS,
    sessionTimeoutMs = DEFAULT_SESSION_TIMEOUT_MS,
    now = () => new Date().toISOString(),
  } = deps;

  const serialize = createLock();
  let keyMem: { key: CryptoKey; salt: Uint8Array<ArrayBuffer>; iterations: number } | null = null;
  let lockGeneration = 0;
  let keyRevoked = false;

  async function sessionClear(key: string): Promise<void> {
    if (!session) return;
    if (typeof session.remove === "function") {
      await bounded(session.remove(key), sessionTimeoutMs, "session storage timed out");
    } else {
      await bounded(session.set({ [key]: null }), sessionTimeoutMs, "session storage timed out");
    }
  }

  async function loadSessionKey(): Promise<{ key: CryptoKey; salt: Uint8Array<ArrayBuffer>; iterations: number } | null> {
    if (keyMem) return keyMem;
    if (!session || keyRevoked) return null;
    const generation = lockGeneration;
    try {
      if ((await local.get(SIGNIN_REVOKED_KEY))[SIGNIN_REVOKED_KEY] === true) {
        keyRevoked = true;
        return null;
      }
      const raw = (await bounded(session.get(SIGNIN_SESSION_KEY), sessionTimeoutMs, "session storage timed out"))[SIGNIN_SESSION_KEY];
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
    try {
      if (typeof local.remove === "function") await local.remove(SIGNIN_REVOKED_KEY);
      else await local.set({ [SIGNIN_REVOKED_KEY]: false });
    } catch (e) {
      console.error(`Vani: could not clear the sign-in key revocation marker: ${msgOf(e)}`);
    }
    if (!session) return;
    try {
      const keyB64 = await exportSessionKey(key);
      await bounded(
        session.set({ [SIGNIN_SESSION_KEY]: { keyB64, saltB64: bytesToBase64(salt), iterations: iter } }),
        sessionTimeoutMs,
        "session storage timed out",
      );
    } catch (e) {
      console.error(`Vani: could not cache unlocked sign-in key in session storage: ${msgOf(e)}`);
    }
  }

  async function clearSessionKey(): Promise<void> {
    lockGeneration++;
    keyMem = null;
    if (!session) return;
    try {
      await sessionClear(SIGNIN_SESSION_KEY);
    } catch (e) {
      keyRevoked = true;
      try {
        await local.set({ [SIGNIN_REVOKED_KEY]: true });
      } catch (e2) {
        console.error(`Vani: could not record that the sign-in key is revoked: ${msgOf(e2)}`);
      }
      throw new Error(`the sign-in key could not be removed from this browser session (${msgOf(e)}); it will not be used again. Lock again to retry`);
    }
  }

  async function readEnvelope(): Promise<EncryptedBankEnvelope | null> {
    const raw = (await local.get(SIGNIN_CREDS_KEY))[SIGNIN_CREDS_KEY];
    return isEncryptedBankEnvelope(raw) ? raw : null;
  }

  async function decryptCurrent(envelope: EncryptedBankEnvelope): Promise<{ payload: SignInPayload; active: { key: CryptoKey; salt: Uint8Array<ArrayBuffer>; iterations: number } } | null> {
    const active = await loadSessionKey();
    if (!active) return null;
    try {
      const text = await decryptEnvelopeText(envelope, active.key);
      return { payload: parsePayload(text), active };
    } catch {
      return null;
    }
  }

  async function readStatus(): Promise<SignInStoreStatus> {
    const env = await readEnvelope();
    if (!env) return { enabled: false, locked: false, count: 0, origins: [] };
    const opened = await decryptCurrent(env);
    if (!opened) return { enabled: true, locked: true, count: 0, origins: [] };
    const origins = summarize(opened.payload.entries);
    return { enabled: true, locked: false, count: origins.length, origins };
  }

  return {
    status: () => readStatus(),

    async enable(passphrase: string): Promise<SignInStoreStatus> {
      validatePassphrase(passphrase);
      return serialize(async () => {
        const existing = await readEnvelope();
        if (existing) throw new Error("Sign-in store is already enabled. Unlock it or reset it first.");
        const salt = generateSalt();
        const key = await deriveVaultKey(passphrase, salt, iterations);
        const payload: SignInPayload = { v: 1, entries: {} };
        const envelope = await encryptEnvelopeJson(payload, key, salt, iterations);
        await local.set({ [SIGNIN_CREDS_KEY]: envelope });
        await saveSessionKey(key, salt, iterations);
        return { enabled: true, locked: false, count: 0, origins: [] };
      });
    },

    unlock(passphrase: string): Promise<SignInStoreStatus> {
      if (typeof passphrase !== "string" || passphrase.length === 0) {
        return Promise.reject(new VaultDecryptionError("Enter your sign-in store passphrase."));
      }
      return serialize(async () => {
        const env = await readEnvelope();
        if (!env) throw new VaultDecryptionError("Sign-in store is not enabled.");
        const salt = base64ToBytes(env.salt);
        const key = await deriveVaultKey(passphrase, salt, env.iterations);
        const text = await decryptEnvelopeText(env, key);
        const payload = parsePayload(text);
        await saveSessionKey(key, salt, env.iterations);
        const origins = summarize(payload.entries);
        return { enabled: true, locked: false, count: origins.length, origins };
      });
    },

    lock(): Promise<SignInStoreStatus> {
      return serialize(async () => {
        await clearSessionKey();
        return readStatus();
      });
    },

    reset(): Promise<SignInStoreStatus> {
      return serialize(async () => {
        if (typeof local.remove === "function") await local.remove(SIGNIN_CREDS_KEY);
        else await local.set({ [SIGNIN_CREDS_KEY]: null });
        try {
          await clearSessionKey();
        } catch (e) {
          console.error(`Vani: sign-in credentials were deleted, but ${msgOf(e)}`);
        }
        return { enabled: false, locked: false, count: 0, origins: [] };
      });
    },

    put(rawOrigin: string, username: string, password: string): Promise<SignInStoreStatus> {
      const origin = normalizeOrigin(rawOrigin);
      if (!origin) return Promise.reject(new Error("Enter a valid http(s) site origin (for example https://company.myworkdayjobs.com)."));
      const user = typeof username === "string" ? username.trim() : "";
      if (!user || user.length > MAX_SIGNIN_USERNAME_CHARS) {
        return Promise.reject(new Error("Enter an email or username."));
      }
      if (typeof password !== "string" || password.length === 0 || password.length > MAX_SIGNIN_PASSWORD_CHARS) {
        return Promise.reject(new Error("Enter a password."));
      }
      return serialize(async () => {
        const env = await readEnvelope();
        if (!env) throw new VaultLockedError("Enable the sign-in store with a passphrase first.");
        const opened = await decryptCurrent(env);
        if (!opened) throw new VaultLockedError("Sign-in store is locked. Unlock it first.");
        const entries = { ...opened.payload.entries };
        if (!Object.hasOwn(entries, origin) && Object.keys(entries).length >= MAX_SIGNIN_ORIGINS) {
          throw new Error(`Sign-in store holds at most ${MAX_SIGNIN_ORIGINS} origins.`);
        }
        entries[origin] = { origin, username: user, password, updatedAt: now() };
        const nextEnv = await encryptEnvelopeJson({ v: 1, entries }, opened.active.key, opened.active.salt, opened.active.iterations);
        await local.set({ [SIGNIN_CREDS_KEY]: nextEnv });
        const origins = summarize(entries);
        return { enabled: true, locked: false, count: origins.length, origins };
      });
    },

    remove(rawOrigin: string): Promise<SignInStoreStatus> {
      const origin = normalizeOrigin(rawOrigin);
      if (!origin) return Promise.reject(new Error("Invalid origin."));
      return serialize(async () => {
        const env = await readEnvelope();
        if (!env) throw new VaultLockedError("Sign-in store is not enabled.");
        const opened = await decryptCurrent(env);
        if (!opened) throw new VaultLockedError("Sign-in store is locked. Unlock it first.");
        const entries = { ...opened.payload.entries };
        delete entries[origin];
        const nextEnv = await encryptEnvelopeJson({ v: 1, entries }, opened.active.key, opened.active.salt, opened.active.iterations);
        await local.set({ [SIGNIN_CREDS_KEY]: nextEnv });
        const origins = summarize(entries);
        return { enabled: true, locked: false, count: origins.length, origins };
      });
    },

    async checkOrigin(rawOrigin: string | null): Promise<SignInOriginCheck> {
      const origin = normalizeOrigin(rawOrigin);
      if (!origin) return { state: "none" };
      const env = await readEnvelope();
      if (!env) return { state: "unconfigured" };
      const opened = await decryptCurrent(env);
      if (!opened) return { state: "locked" };
      const hit = Object.hasOwn(opened.payload.entries, origin) ? opened.payload.entries[origin] : undefined;
      return hit ? { state: "ready", username: hit.username } : { state: "none" };
    },

    async getForOrigin(rawOrigin: string | null): Promise<SignInOriginFill> {
      const origin = normalizeOrigin(rawOrigin);
      if (!origin) return { state: "none" };
      const env = await readEnvelope();
      if (!env) return { state: "unconfigured" };
      const opened = await decryptCurrent(env);
      if (!opened) return { state: "locked" };
      const hit = Object.hasOwn(opened.payload.entries, origin) ? opened.payload.entries[origin] : undefined;
      return hit ? { state: "ready", username: hit.username, password: hit.password } : { state: "none" };
    },
  };
}
