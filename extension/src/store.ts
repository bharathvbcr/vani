// The answer bank's storage. When the Vani Apply Mac app is installed and
// answers a native-messaging ping, it holds the bank (one file shared with
// Safari); otherwise the bank stays in chrome.storage.local. Once the Mac app
// has answered, the bank lives there for good: a Mac app that stops answering
// is an error (BankUnreachableError), never a reason to use the browser's copy.
import { createLock, isRecord } from "./guards";
import { type Answer, type Bank, emptyBank } from "./types";
import { MAX_BANK_BYTES, MAX_LOCAL_BANK_BYTES, bankBytes, mergeBanks, parseBank } from "./bank";
import { createBankMemo } from "./bankcache";
import { createPortTransport } from "./nativeport";
import type { FillReport, FillReportMeta } from "./fillreportwire";
import { NATIVE_HOST, type Transport, type TransportSettlement, runAbortableTransport } from "./nativehost";
import {
  type CredentialRecord,
  type CredentialVaultData,
  MAX_CREDENTIAL_FIELD_CHARS,
  MAX_CREDENTIAL_ORIGINS,
  VAULT_DEFAULT_ITERATIONS,
  VaultDecryptionError,
  VaultLockedError,
  base64ToBytes,
  bytesToBase64,
  decryptBank,
  decryptCredentials,
  deriveCredentialVaultKey,
  deriveVaultKey,
  emptyCredentialVault,
  encryptBank,
  encryptCredentials,
  exportSessionKey,
  generateSalt,
  importSessionKey,
  isEncryptedBankEnvelope,
  isEncryptedCredentialEnvelope,
  isSessionKeyRecord,
  normalizeCredentialOrigin,
  validatePassphrase,
} from "./vault";

export { VaultDecryptionError, VaultLockedError };

export { NATIVE_HOST, type Transport, type TransportSettlement, runAbortableTransport };
const KEY = "vaniBank";
/** The digest of the browser bank last merged into the Mac app ("" or absent: none). See migrate(). */
const MERGED_KEY = "vaniBankMerged";
/** Set to HOME_MAC once the Mac app has answered a ping: from then on the bank is the Mac app's. See homeIsMacApp(). */
const HOME_KEY = "vaniBankHome";
const HOME_MAC = "mac-app";
/** Set by an explicit Reset Link: until the Mac app answers again, MERGED_KEY (kept for migration dedupe) no longer says "the Mac app's". */
const HOME_RESET_KEY = "vaniBankHomeReset";
/** Unlocked browser vault key cached ONLY in chrome.storage.session (never chrome.storage.local). */
const VAULT_SESSION_KEY = "vaniVaultSessionKey";
/** Browser-only user preference: "encrypted" | "os-disk". */
const VAULT_PREF_KEY = "vaniVaultPref";
/**
 * Set (true) in chrome.storage.local when a lock could not remove VAULT_SESSION_KEY from the session area: a worker
 * that starts later must not restore the key from that leftover record. Cleared only by a new unlock. Holds no key.
 */
const VAULT_REVOKED_KEY = "vaniVaultKeyRevoked";
/** Isolated encrypted portal credential vault in chrome.storage.local (separate namespace from vaniBank). */
const CRED_KEY = "vaniCredentials";
/** Unlocked credential vault key cached ONLY in chrome.storage.session (never chrome.storage.local). */
const CRED_SESSION_KEY = "vaniCredVaultSessionKey";
/** Fail-closed revocation marker for CRED_SESSION_KEY when session removal fails. */
const CRED_REVOKED_KEY = "vaniCredVaultKeyRevoked";
/**
 * The count of fill reports not delivered (a non-negative integer, never a report or page text), kept in
 * chrome.storage.session so an MV3 worker restart does not lose it before the next delivered report carries it.
 */
const FILL_REPORTS_DROPPED_KEY = "vaniFillReportsDropped";
const CALL_TIMEOUT_MS = 5_000;
/** Deadline for one chrome.storage.session operation: a call that never settles must not hang the ping that records the marker. */
const SESSION_TIMEOUT_MS = 2_000;
const MODE_TTL_MS = 30_000;
const MAX_ATTEMPTS = 3;
/** Whole-bank reads one getSnapshot makes before it gives up on a host whose revision keeps moving mid-transfer. */
const MAX_SNAPSHOT_READS = 5;

export type StorageMode = "mac-app" | "browser";

export interface PatchOutcome {
  rev: number;
  droppedSecret: number;
  /** Set only when a `baseRev` was given and the Mac app's bank had moved on: nothing was written, `rev` is its current one. */
  conflict?: boolean;
}

/** The most undelivered fill reports counted; the wire's meta.dropped bound (fillreportwire.ts). */
const MAX_DROPPED = 1_000_000;

export interface LogEntry {
  event: "capture" | "fill" | "edit" | "delete" | "import" | "settings";
  host?: string;
  counts?: Record<string, number>;
}

export interface VaultStatus {
  mode: StorageMode;
  /** The Mac app holds the bank, but an encrypted browser copy still waits to be moved to it (it needs an unlock). */
  migrationPending: boolean;
  encrypted: boolean;
  locked: boolean;
  legacyPlaintext: boolean;
  osDiskAcknowledged: boolean;
  /** True when vaniVaultPref is "encrypted" but no vaniBank exists (e.g. an earlier reset left an orphaned preference). */
  orphanedPref?: boolean;
}

export interface CredentialVaultStatus {
  initialized: boolean;
  locked: boolean;
  originCount: number;
}

export interface CredentialProbeResult {
  initialized: boolean;
  locked: boolean;
  hasCredential: boolean;
  origin: string | null;
}

/** The slice of chrome.storage.local the store uses. */
export interface LocalArea {
  get(key: string): Promise<Record<string, unknown>>;
  set(items: Record<string, unknown>): Promise<void>;
  remove(key: string): Promise<void>;
}

/** The slice of chrome.storage.session the store uses: a second place for the bank-home marker and the unlocked browser vault key. It outlives a stopped worker, not the browser. */
export interface SessionArea {
  get(key: string): Promise<Record<string, unknown>>;
  set(items: Record<string, unknown>): Promise<void>;
  remove?(key: string): Promise<void>;
}

/**
 * The bank is the Mac app's and the Mac app could not be reached (not running, disconnected, timed out). Nothing was
 * read from or written to the browser in its place: the caller reports it, and a check that needed the bank fails closed.
 */
export class BankUnreachableError extends Error {
  override name = "BankUnreachableError";
}
/** The host could not be reached (not installed, disconnected, timed out). Past a ping that answered, the bank is unreachable. */
class TransportError extends BankUnreachableError {}
/** The host answered `{"error": ...}`. Never a reason to fall back: the bank lives there. */
class NativeError extends Error {}
/** A chunked bank arrived with a different byte length than the host said it had. Nothing is parsed or written back. */
export class ChunkIntegrityError extends NativeError {
  override name = "ChunkIntegrityError";
}

/** One host process per message: Safari's promise API when present, else Chrome's callback API.
 *  A passed deadline is this call's only timer. A late reply after it fires is ignored. */
export const spawnTransport: Transport = (msg, timeoutMs) =>
  runAbortableTransport(timeoutMs, ctl => {
    if (globalThis.browser?.runtime?.sendNativeMessage) {
      globalThis.browser.runtime.sendNativeMessage(NATIVE_HOST, msg).then(
        v => ctl.resolve(v),
        e => ctl.reject(e instanceof Error ? e : new Error(String(e))),
      );
      return;
    }
    chrome.runtime.sendNativeMessage(NATIVE_HOST, msg, response => {
      const err = chrome.runtime.lastError;
      if (err) ctl.reject(new Error(err.message ?? "native messaging failed"));
      else ctl.resolve(response);
    });
  });

/** Safari, or a Chrome that has no connectNative, is one host process per message. */
function hostIsPerMessage(): boolean {
  return Boolean(globalThis.browser?.runtime?.sendNativeMessage || typeof chrome === "undefined" || !chrome.runtime?.connectNative);
}

let portTransport: Transport | undefined;
let portConnect: unknown;

/** One port per connectNative. A later, different connectNative must not inherit the previous port's queue or backoff. */
function chromePortTransport(): Transport {
  const connect = chrome.runtime.connectNative;
  if (portTransport === undefined || portConnect !== connect) {
    portConnect = connect;
    portTransport = createPortTransport({ connect: () => chrome.runtime.connectNative(NATIVE_HOST), spawn: spawnTransport });
  }
  return portTransport;
}

/** Transport for this call. Callers that captured `nativeTransport` at load keep that binding;
 *  this reads the host again, so a Chrome that gains connectNative after the module was imported still uses one port. */
export function currentNativeTransport(): Transport {
  return hostIsPerMessage() ? spawnTransport : chromePortTransport();
}

/** Chosen when this module is first evaluated. Safari and a Chrome without connectNative are `spawnTransport` itself. */
export const nativeTransport: Transport = hostIsPerMessage() ? spawnTransport : chromePortTransport();

/** chrome.storage.session, or undefined where the browser has none (or there is no chrome at all). */
function chromeSession(): SessionArea | undefined {
  if (typeof chrome === "undefined") return undefined;
  const s = chrome.storage?.session;
  return s ? { get: k => s.get(k), set: i => s.set(i), ...(typeof s.remove === "function" ? { remove: k => s.remove(k) } : {}) } : undefined;
}

const chromeLocal: LocalArea = {
  get: k => chrome.storage.local.get(k),
  set: i => chrome.storage.local.set(i),
  remove: k => chrome.storage.local.remove(k),
};

function isRev(x: unknown): x is number {
  return typeof x === "number" && Number.isSafeInteger(x) && x >= 0;
}

/**
 * Mirrors Swift's NativeMessaging.chunkRanges: a chunk's JSON-string form must fit Chrome's 1 MiB
 * reply minus 4096 bytes of envelope, and a raw byte costs at most 6 once escaped, so every chunk
 * but the last holds at least this many bytes.
 */
const MIN_FULL_CHUNK_BYTES = Math.floor((1024 * 1024 - 4096) / 6);
/** The most chunks a bank at the cap (Swift Limits.maxBankBytes = MAX_BANK_BYTES) can need. */
export const MAX_CHUNK_COUNT = Math.ceil(MAX_BANK_BYTES / MIN_FULL_CHUNK_BYTES);

/**
 * The host's chunk count is untrusted input to a polling loop. Refuse before the first getChunk
 * unless totalBytes is a positive safe integer within the bank cap and chunkCount is an integer in
 * 1..min(totalBytes, MAX_CHUNK_COUNT) (each chunk carries at least one byte).
 */
function checkedChunkCount(count: unknown, totalBytes: unknown): number {
  if (typeof totalBytes !== "number" || !Number.isSafeInteger(totalBytes) || totalBytes < 1 || totalBytes > MAX_BANK_BYTES) {
    throw new ChunkIntegrityError(`chunked get reports an impossible totalBytes: ${String(totalBytes)}`);
  }
  if (typeof count !== "number" || !Number.isSafeInteger(count) || count < 1 || count > Math.min(totalBytes, MAX_CHUNK_COUNT)) {
    throw new ChunkIntegrityError(`chunked get reports an impossible chunkCount: ${String(count)}`);
  }
  return count;
}

/** What one bank read spent in the Mac app: time inside its native calls (every get and getChunk, retries included) and how many replies came back. */
export interface BankReadTiming { ms: number; chunks: number }

interface Snapshot { rev: number; bank: Bank; native?: BankReadTiming }

function snapshot(r: Record<string, unknown>): Snapshot {
  if (!isRev(r.rev)) throw new NativeError("native reply has no valid rev");
  return { rev: r.rev, bank: parseBank(JSON.stringify(r.bank)).bank };
}

function tooBig(bytes: number, limit = MAX_BANK_BYTES): Error {
  return new Error(`answer bank is ${Math.round(bytes / 1000)} KB, over the ${limit / 1000} KB limit; delete some answers and try again`);
}

/**
 * A browser quota refusal of a chrome.storage.local write, worded as what it is: the browser's storage is full. It is
 * not the explicit size limit (tooBig): an encrypted bank under that limit can still exceed the quota, and so can a
 * bank beside other stored data. The browser's own reason is kept. Any other error is returned unchanged.
 */
function quotaRefusal(e: unknown): unknown {
  const m = msgOf(e);
  if (!/quota/i.test(m)) return e;
  return new Error(`the browser refused to store the answers because its storage quota is used up (${m}); delete some answers and try again`);
}

/** `op`, or a rejection with `what` after `ms`. The one deadline helper: native calls and session-area operations both use it. */
function bounded<T>(op: Promise<T>, ms: number, what: string): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  return Promise.race([op, new Promise<never>((_, reject) => { timer = setTimeout(() => reject(new Error(what)), ms); })])
    .finally(() => clearTimeout(timer));
}

function msgOf(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

/** SHA-256 (hex) of a stored bank's JSON: what "the same content" means for the migration marker. A short hash could collide and skip a real merge. */
async function digestOf(raw: unknown): Promise<string> {
  const bytes = new TextEncoder().encode(JSON.stringify(raw));
  return Array.from(new Uint8Array(await crypto.subtle.digest("SHA-256", bytes)), b => b.toString(16).padStart(2, "0")).join("");
}

export interface StoreOptions {
  transport?: Transport;
  local?: LocalArea;
  /** Second home of the bank-home marker. Default: chrome.storage.session when the browser has it; null: none. */
  session?: SessionArea | null;
  timeoutMs?: number;
  /** Deadline for one chrome.storage.session operation (default SESSION_TIMEOUT_MS). */
  sessionTimeoutMs?: number;
  modeTtlMs?: number;
  /** How long a bank read from the Mac app is served again without asking (default BANK_FRESH_MS). */
  freshMs?: number;
  /** PBKDF2 iteration count for browser vault encryption (default VAULT_DEFAULT_ITERATIONS). */
  vaultIterations?: number;
  /** Largest bank written to chrome.storage.local: MAX_LOCAL_BANK_BYTES in the store build (no unlimitedStorage), else MAX_BANK_BYTES. */
  maxLocalBytes?: number;
  now?: () => number;
}

export function createStore(opts: StoreOptions = {}) {
  const transport = opts.transport ?? nativeTransport;
  const local = opts.local ?? chromeLocal;
  const session = opts.session === undefined ? chromeSession() : opts.session ?? undefined;
  const timeoutMs = opts.timeoutMs ?? CALL_TIMEOUT_MS;
  const sessionTimeoutMs = opts.sessionTimeoutMs ?? SESSION_TIMEOUT_MS;
  const ttl = opts.modeTtlMs ?? MODE_TTL_MS;
  const vaultIterations = opts.vaultIterations ?? VAULT_DEFAULT_ITERATIONS;
  const localLimit = opts.maxLocalBytes ?? ((typeof VANI_STORE_BUILD === "boolean" && VANI_STORE_BUILD) ? MAX_LOCAL_BANK_BYTES : MAX_BANK_BYTES);
  const now = opts.now ?? Date.now;

  // The Mac app's bank as last read, for loadSnapshot(). Every write below invalidates it (the write's
  // result is not known exactly, or the host may have changed what it stored), and so does any failed call.
  const memo = createBankMemo<Snapshot>({ fetch: () => getSnapshot(), now, freshMs: opts.freshMs });

  let nativeUntil = 0; // native confirmed reachable until this time
  let migrated = false;
  let mergedHere = ""; // digest of the browser bank this worker merged into the Mac app (see migrate)
  let note: string | null = null;
  let pingPromise: Promise<boolean> | null = null;
  let homeUnstored = false; // the Mac app answered but HOME_KEY could not be written to either area: this worker still knows
  let fillReportsDropped = 0; // fill reports not delivered since the last one that was (a count, never a report)
  let droppedHydrated: Promise<void> | null = null; // the session count read once per worker, added to fillReportsDropped
  let fillReportsUnsupported = false; // the Mac app answered "unknown op": stop for this worker's lifetime
  let migratePromise: Promise<void> | null = null;
  let vaultKeyMem: { key: CryptoKey; salt: Uint8Array<ArrayBuffer>; iterations: number } | null = null;
  let keyRevoked = false; // a lock could not remove the session record: never restore the key from it (VAULT_REVOKED_KEY)
  let lockGeneration = 0; // bumped by every clear: a session-key restore that started before it must not make the key active

  // Isolated state for the portal credential vault (never shares keys or storage with vaniBank).
  let credKeyMem: { key: CryptoKey; salt: Uint8Array<ArrayBuffer>; iterations: number } | null = null;
  let credKeyRevoked = false;
  let credLockGeneration = 0;

  const serializeWrite = createLock();
  const serializeCredWrite = createLock();
  // logFillReport: the count a report carries is taken off only once the Mac app accepted it, so a second report must
  // not read the count before the first one settled, or both carry it (two overlapping reports after a restart: [1, 1]).
  const serializeFillReport = createLock();

  /** Add the count a previous worker left in the session area, once. A missing, malformed or slow area adds nothing. */
  function hydrateDropped(): Promise<void> {
    droppedHydrated ??= (async () => {
      if (!session) return;
      try {
        const raw = (await bounded(session.get(FILL_REPORTS_DROPPED_KEY), sessionTimeoutMs, "session storage timed out"))[FILL_REPORTS_DROPPED_KEY];
        if (isRev(raw)) fillReportsDropped = Math.min(fillReportsDropped + raw, MAX_DROPPED);
      } catch { /* best effort: the in-memory count still rides on the next report */ }
    })();
    return droppedHydrated;
  }

  /** Write the current count to the session area. Best effort and bounded; never throws. */
  async function persistDropped(): Promise<void> {
    if (!session) return;
    try {
      await bounded(session.set({ [FILL_REPORTS_DROPPED_KEY]: fillReportsDropped }), sessionTimeoutMs, "session storage timed out");
    } catch { /* the in-memory count stands */ }
  }

  async function loadSessionVaultKey(): Promise<{ key: CryptoKey; salt: Uint8Array<ArrayBuffer>; iterations: number } | null> {
    if (vaultKeyMem) return vaultKeyMem;
    if (!session || keyRevoked) return null;
    const generation = lockGeneration;
    try {
      // A failed lock leaves the record behind; the marker it wrote keeps that record from unlocking anything.
      if ((await local.get(VAULT_REVOKED_KEY))[VAULT_REVOKED_KEY] === true) { keyRevoked = true; return null; }
      const raw = (await bounded(session.get(VAULT_SESSION_KEY), sessionTimeoutMs, "session storage timed out"))[VAULT_SESSION_KEY];
      if (!isSessionKeyRecord(raw)) return null;
      const key = await importSessionKey(raw.keyB64);
      const salt = base64ToBytes(raw.saltB64);
      // A lock that ran during the awaits above (vaultStatus reads outside serializeWrite) cleared this key: keep it cleared.
      if (generation !== lockGeneration) return null;
      vaultKeyMem = { key, salt, iterations: raw.iterations };
      return vaultKeyMem;
    } catch {
      return null;
    }
  }

  async function saveSessionVaultKey(key: CryptoKey, salt: Uint8Array<ArrayBuffer>, iterations: number): Promise<void> {
    vaultKeyMem = { key, salt, iterations };
    keyRevoked = false;
    try {
      await local.remove(VAULT_REVOKED_KEY);
    } catch (e) {
      // Fail closed: a later worker still refuses the session record and asks for the passphrase again.
      console.error(`Vani: could not clear the vault revocation marker: ${msgOf(e)}`);
    }
    if (!session) return;
    try {
      const keyB64 = await exportSessionKey(key);
      await bounded(
        session.set({ [VAULT_SESSION_KEY]: { keyB64, saltB64: bytesToBase64(salt), iterations } }),
        sessionTimeoutMs,
        "session storage timed out",
      );
    } catch (e) {
      console.error(`Vani: could not cache unlocked vault key in session storage: ${msgOf(e)}`);
    }
  }

  /** Remove `key` from the session area (or overwrite it with null where the area has no remove). Throws on failure. */
  async function sessionClear(key: string): Promise<void> {
    if (!session) return;
    if (typeof session.remove === "function") {
      await bounded(session.remove(key), sessionTimeoutMs, "session storage timed out");
    } else {
      await bounded(session.set({ [key]: null }), sessionTimeoutMs, "session storage timed out");
    }
  }

  /**
   * Forget the unlocked vault key. A session record that cannot be removed is revoked instead (in this worker, and
   * through VAULT_REVOKED_KEY for a later one), so it never unlocks a read again, and the failure is thrown: the
   * caller decides whether it fails its request (lockVault does) or only reports it.
   */
  async function clearSessionVaultKey(): Promise<void> {
    lockGeneration++;
    vaultKeyMem = null;
    if (!session) return;
    try {
      await sessionClear(VAULT_SESSION_KEY);
    } catch (e) {
      keyRevoked = true;
      try {
        await local.set({ [VAULT_REVOKED_KEY]: true });
      } catch (e2) {
        console.error(`Vani: could not record that the vault key is revoked: ${msgOf(e2)}`);
      }
      throw new Error(`the vault key could not be removed from this browser session (${msgOf(e)}); it will not be used again. Lock again to retry`);
    }
  }

  /** clearSessionVaultKey for a path whose own work is done (the encrypted copy is gone): the key is revoked either way, so a failure is reported, not thrown. */
  async function clearSessionVaultKeyAfter(what: string): Promise<void> {
    try {
      await clearSessionVaultKey();
    } catch (e) {
      console.error(`Vani: ${what}, but ${msgOf(e)}`);
    }
  }

  async function loadSessionCredKey(): Promise<{ key: CryptoKey; salt: Uint8Array<ArrayBuffer>; iterations: number } | null> {
    if (credKeyMem) return credKeyMem;
    if (!session || credKeyRevoked) return null;
    const generation = credLockGeneration;
    try {
      if ((await local.get(CRED_REVOKED_KEY))[CRED_REVOKED_KEY] === true) { credKeyRevoked = true; return null; }
      const raw = (await bounded(session.get(CRED_SESSION_KEY), sessionTimeoutMs, "session storage timed out"))[CRED_SESSION_KEY];
      if (!isSessionKeyRecord(raw)) return null;
      const key = await importSessionKey(raw.keyB64);
      const salt = base64ToBytes(raw.saltB64);
      if (generation !== credLockGeneration) return null;
      credKeyMem = { key, salt, iterations: raw.iterations };
      return credKeyMem;
    } catch {
      return null;
    }
  }

  async function saveSessionCredKey(key: CryptoKey, salt: Uint8Array<ArrayBuffer>, iterations: number): Promise<void> {
    credKeyMem = { key, salt, iterations };
    credKeyRevoked = false;
    try {
      await local.remove(CRED_REVOKED_KEY);
    } catch (e) {
      console.error(`Vani: could not clear the credential vault revocation marker: ${msgOf(e)}`);
    }
    if (!session) return;
    try {
      const keyB64 = await exportSessionKey(key);
      await bounded(
        session.set({ [CRED_SESSION_KEY]: { keyB64, saltB64: bytesToBase64(salt), iterations } }),
        sessionTimeoutMs,
        "session storage timed out",
      );
    } catch (e) {
      console.error(`Vani: could not cache unlocked credential vault key in session storage: ${msgOf(e)}`);
    }
  }

  async function clearSessionCredKey(): Promise<void> {
    credLockGeneration++;
    credKeyMem = null;
    if (!session) return;
    try {
      await sessionClear(CRED_SESSION_KEY);
    } catch (e) {
      credKeyRevoked = true;
      try {
        await local.set({ [CRED_REVOKED_KEY]: true });
      } catch (e2) {
        console.error(`Vani: could not record that the credential vault key is revoked: ${msgOf(e2)}`);
      }
      throw new Error(`the credential vault key could not be removed from this browser session (${msgOf(e)}); it will not be used again. Lock again to retry`);
    }
  }

  async function loadCredentialsLocked(): Promise<CredentialVaultData> {
    const raw = (await local.get(CRED_KEY))[CRED_KEY];
    if (raw === undefined) {
      throw new VaultLockedError("Credential vault is not initialized.");
    }
    if (!isEncryptedCredentialEnvelope(raw)) {
      throw new VaultDecryptionError("Stored credential vault is malformed or not encrypted.");
    }
    const active = await loadSessionCredKey();
    if (!active) {
      throw new VaultLockedError("Credential vault is locked. Unlock it to access saved credentials.");
    }
    return decryptCredentials(raw, active.key);
  }

  async function writeCredentialsLocked(data: CredentialVaultData): Promise<void> {
    const active = await loadSessionCredKey();
    if (!active) {
      throw new VaultLockedError("Credential vault is locked. Unlock it before saving credentials.");
    }
    const envelope = await encryptCredentials(data, active.key, active.salt, active.iterations);
    await setLocalBank({ [CRED_KEY]: envelope });
  }

  /** One bounded request. Throws TransportError (unreachable) or NativeError (host said no). */
  async function call(msg: object): Promise<Record<string, unknown>> {
    let reply: unknown;
    try {
      reply = await bounded(transport(msg), timeoutMs, "timed out");
    } catch (e) {
      nativeUntil = 0;
      memo.invalidate();
      throw new TransportError(`Mac app unreachable: ${msgOf(e)}`);
    }
    if (!isRecord(reply)) { nativeUntil = 0; memo.invalidate(); throw new TransportError("Mac app sent no reply"); }
    if (typeof reply.error === "string") throw new NativeError(reply.error);
    return reply;
  }

  /**
   * One consistent read of the bank. A chunked transfer restarts when the host's revision moves mid-transfer
   * (a conflict reply), at most MAX_SNAPSHOT_READS reads in all; a host that never settles is an error the
   * caller reports, not a loop.
   */
  async function getSnapshot(): Promise<Snapshot> {
    const native: BankReadTiming = { ms: 0, chunks: 0 };
    for (let read = 0; read < MAX_SNAPSHOT_READS; read++) {
      const snap = await readSnapshot(native);
      if (snap !== "moved") return { ...snap, native };
    }
    throw new NativeError(`the answer bank kept changing while it was being read (${MAX_SNAPSHOT_READS} tries); try again`);
  }

  /** One native call, its time and its reply added to `native` whether it answered, refused or failed. */
  async function timedCall(msg: object, native: BankReadTiming): Promise<Record<string, unknown>> {
    const started = now();
    try {
      return await call(msg);
    } finally {
      native.ms += Math.max(0, now() - started);
      native.chunks++;
    }
  }

  /** One read of the bank, or "moved" when the host's revision changed under a chunked transfer. */
  async function readSnapshot(native: BankReadTiming): Promise<Snapshot | "moved"> {
    const r = await timedCall({ op: "get" }, native);
    if (r.chunked === true) {
      const rev = r.rev;
      if (!isRev(rev)) throw new NativeError("chunked get reply has no valid rev");
      const chunkCount = checkedChunkCount(r.chunkCount, r.totalBytes);
      const chunks: string[] = [typeof r.chunk === "string" ? r.chunk : ""];
      for (let i = 1; i < chunkCount; i++) {
        const next = await timedCall({ op: "getChunk", rev, chunkIndex: i }, native);
        if (next.conflict === true) return "moved";
        if (next.rev !== rev || typeof next.chunk !== "string") {
          throw new NativeError("chunked transfer rev mismatch or missing chunk");
        }
        chunks.push(next.chunk);
      }
      const joined = chunks.join("");
      // totalBytes is the UTF-8 byte length of the whole encoded bank (Swift's Data.count). A mismatch
      // means a chunk was lost, doubled or cut inside a character: refuse rather than parse, and
      // never let a damaged bank reach a write-back.
      const received = new TextEncoder().encode(joined).length;
      if (typeof r.totalBytes !== "number" || r.totalBytes !== received) {
        throw new ChunkIntegrityError(`chunked bank is ${received} bytes but the host sent ${String(r.totalBytes)}`);
      }
      return { rev, bank: parseBank(joined).bank };
    }
    return snapshot(r);
  }

  /**
   * A patch as one put, for a Mac app that has no patch op. With a baseRev it is one rev-checked
   * attempt (a moved bank is a conflict, as a patch's would be: the rows were computed from that
   * revision); without one, it retries on the current bank like commit.
   */
  async function patchByPut(upsert: Answer[], deleteKeys: string[], baseRev?: number): Promise<PatchOutcome> {
    for (let attempt = 0; attempt < MAX_ATTEMPTS; attempt++) {
      const snap = await getSnapshot();
      if (baseRev !== undefined && snap.rev !== baseRev) return { rev: snap.rev, droppedSecret: 0, conflict: true };
      const answers = { ...snap.bank.answers };
      for (const k of deleteKeys) delete answers[k];
      for (const a of upsert) answers[a.key] = a;
      const next: Bank = { ...snap.bank, answers };
      const bytes = bankBytes(next);
      if (bytes > MAX_BANK_BYTES) throw tooBig(bytes);
      let r: Record<string, unknown>;
      try {
        r = await call({ op: "put", baseRev: snap.rev, bank: next });
      } finally {
        memo.invalidate();
      }
      if (r.conflict === true) {
        if (baseRev !== undefined) return { rev: isRev(r.rev) ? r.rev : snap.rev, droppedSecret: 0, conflict: true };
        continue;
      }
      if (!isRev(r.rev)) throw new NativeError("native put reply has no valid rev");
      return { rev: r.rev, droppedSecret: typeof r.droppedSecret === "number" ? r.droppedSecret : 0 };
    }
    throw new Error("answer bank changed concurrently; try again");
  }

  /** get -> fn -> put(baseRev), re-running fn on the current snapshot after each conflict. */
  async function commit(fn: (b: Bank) => Bank, first?: Snapshot): Promise<Bank> {
    let snap = first ?? await getSnapshot();
    for (let attempt = 0; attempt < MAX_ATTEMPTS; attempt++) {
      const next = fn(snap.bank);
      const bytes = bankBytes(next);
      if (bytes > MAX_BANK_BYTES) throw tooBig(bytes);
      let r: Record<string, unknown>;
      try {
        r = await call({ op: "put", baseRev: snap.rev, bank: next });
      } finally {
        memo.invalidate(); // even a timed-out put may have landed
      }
      if (r.conflict === true) {
        if (r.chunked === true || !r.bank) {
          snap = await getSnapshot();
        } else {
          snap = snapshot(r);
        }
        continue;
      }
      if (!isRev(r.rev)) throw new NativeError("native put reply has no valid rev");
      return next;
    }
    throw new Error("answer bank changed concurrently; try again");
  }

  /** The digests of browser banks already merged into the Mac app: the one in storage and the one this worker holds. */
  async function mergedDigests(): Promise<string[]> {
    const stored = (await local.get(MERGED_KEY))[MERGED_KEY];
    return [mergedHere, typeof stored === "string" ? stored : ""].filter(d => d !== "");
  }

  /**
   * Move a bank left in chrome.storage.local into the Mac app, once per worker lifetime.
   *
   * Invariant: a browser bank is merged into the Mac app at most once per content, and never dropped before it is
   * merged. The merge is the only step that must not repeat (the Mac app's bank has moved on since: an answer deleted
   * there would be re-added from a stale browser copy), and removing the copy is the step that can fail. So the order
   * is: merge (put) -> record the merged content's digest (MERGED_KEY) -> remove the copy.
   *  - The put fails: nothing is recorded, the copy stays, the next call merges it.
   *  - The put lands and the worker dies before the digest is written: the copy is merged again next time, which loses
   *    nothing (the per-key newest wins) and can only re-add a key deleted in that instant.
   *  - The digest is recorded and the removal fails (or the worker dies): the next call sees the copy's digest in
   *    MERGED_KEY, skips the merge and only retries the removal. This worker also keeps the digest in memory, so a
   *    failed digest write does not re-merge within its lifetime.
   * A copy with other content (a browser-only install's bank, or one an older build wrote during an outage) has another
   * digest and is merged. localWrite clears MERGED_KEY in the write that changes the browser bank. A leftover copy is
   * never built on: once the Mac app has answered, useNative() never lets a read or write reach the browser bank.
   */
  async function migrate(): Promise<void> {
    if (migrated) return;
    if (migratePromise) return migratePromise;
    migratePromise = (async () => {
      try {
        const raw = (await local.get(KEY))[KEY];
        if (raw === undefined) { migrated = true; return; }
        let localBank: Bank;
        if (isEncryptedBankEnvelope(raw)) {
          const active = await loadSessionVaultKey();
          if (!active) {
            note = "Answers saved in this browser are encrypted and locked. Unlock your vault in Settings to move them to the Mac app.";
            console.error(note);
            return;
          }
          try {
            localBank = await decryptBank(raw, active.key);
          } catch (e) {
            note = `Encrypted answers saved in this browser could not be decrypted and were left in place: ${msgOf(e)}`;
            console.error(note);
            return;
          }
        } else {
          try {
            localBank = parseBank(JSON.stringify(raw)).bank;
          } catch (e) {
            migrated = true;
            note = `Answers saved in this browser could not be read and were left in place: ${msgOf(e)}`;
            console.error(note);
            return;
          }
        }
        const digest = await digestOf(isEncryptedBankEnvelope(raw) ? localBank : raw);
        if (!(await mergedDigests()).includes(digest)) {
          await commit(b => mergeBanks(b, localBank));
          mergedHere = digest;
          try {
            await local.set({ [MERGED_KEY]: digest });
          } catch (e) {
            console.error(`Vani: could not record that the browser answers were moved: ${msgOf(e)}`);
          }
        }
        mergedHere = digest;
        migrated = true;
        note = null;
        try {
          await local.remove(KEY); // only after the put succeeded; a failure leaves a copy that is never merged again
        } catch (e) {
          console.error(`Vani: answers saved in this browser were moved to the Mac app, but the browser copy could not be removed: ${msgOf(e)}`);
        }
        if (isEncryptedBankEnvelope(raw)) {
          await local.remove(VAULT_PREF_KEY).catch(e => console.error(`Vani: could not clear the browser vault preference: ${msgOf(e)}`));
          await clearSessionVaultKeyAfter("encrypted browser answers were moved to the Mac app");
        }
      } catch (e) {
        note = `Answers saved in this browser were not moved to the Mac app (left in place): ${msgOf(e)}`;
        console.error(note);
      } finally {
        migratePromise = null;
      }
    })();
    return migratePromise;
  }

  /**
   * Remember that the Mac app answered: write HOME_KEY to chrome.storage.local and, where the browser has it, to
   * chrome.storage.session, each unless it is already there. The two writes start together, so a local operation that
   * is slow or stuck cannot keep the session marker from being recorded before the worker is stopped. A session
   * operation is bounded (sessionTimeoutMs); a timeout counts as "that area did not take it". One area taking the
   * write is enough: a worker restarted after a failed local write finds the marker in the session area. Each failure
   * is logged and the write is tried again at the next ping; only when neither area took it does the marker live in
   * memory alone (homeUnstored).
   * Not covered: both writes fail and the browser then restarts; the worker stopped before either write landed; and a
   * local area that never settles, which still holds this call (and so the ping) up, as it did before the session area.
   */
  async function recordHome(): Promise<void> {
    const put = async (area: Pick<LocalArea, "get" | "set">): Promise<void> => {
      if ((await area.get(HOME_KEY))[HOME_KEY] !== HOME_MAC) await area.set({ [HOME_KEY]: HOME_MAC });
    };
    const writes = [put(local), ...(session ? [bounded(put(session), sessionTimeoutMs, "session storage timed out")] : [])];
    let stored = false;
    for (const r of await Promise.allSettled(writes)) {
      if (r.status === "fulfilled") stored = true;
      else console.error(`Vani: could not record that the answers are kept by the Mac app: ${msgOf(r.reason)}`);
    }
    homeUnstored = !stored;
  }

  /**
   * Whether this install's bank is the Mac app's: it has answered a ping (HOME_KEY in either area, which outlives the
   * worker), or an older build merged a browser bank into it (a non-empty MERGED_KEY, written only after that merge).
   * A storage area that cannot be read rejects: that is not evidence of a browser-only install. A session read that
   * does not settle within sessionTimeoutMs is such a failure, never "no marker".
   */
  async function homeIsMacApp(): Promise<boolean> {
    if (homeUnstored) return true;
    if ((await local.get(HOME_KEY))[HOME_KEY] === HOME_MAC) return true;
    if (session && (await bounded(session.get(HOME_KEY), sessionTimeoutMs, "session storage timed out"))[HOME_KEY] === HOME_MAC) return true;
    if ((await local.get(HOME_RESET_KEY))[HOME_RESET_KEY] === true) return false;
    const merged = (await local.get(MERGED_KEY))[MERGED_KEY];
    return typeof merged === "string" && merged !== "";
  }

  /**
   * True when the Mac app answers a ping (cached for 30 s). An unreachable host means "no" only on an install whose
   * bank has never been the Mac app's; on one that has, it is a BankUnreachableError, so no read or write falls back
   * to the browser's copy (which is empty there, or holds only what an outage left).
   */
  async function useNative(): Promise<boolean> {
    if (now() < nativeUntil) { await migrate(); return true; } // no-op once migrated; retries a failed one
    if (pingPromise) return pingPromise;
    pingPromise = (async () => {
      try {
        let r: Record<string, unknown>;
        try {
          r = await call({ op: "ping" });
        } catch (e) {
          if (!(e instanceof TransportError)) throw e;
          if (await homeIsMacApp()) throw new BankUnreachableError(`your saved answers are kept by the Vani Apply Mac app, which did not answer (${msgOf(e)})`);
          return false;
        }
        if (r.ok !== true || r.protocol !== 1) throw new NativeError(`unsupported Mac app protocol ${String(r.protocol)}`);
        await recordHome();
        await migrate();
        nativeUntil = now() + ttl;
        return true;
      } finally {
        pingPromise = null;
      }
    })();
    return pingPromise;
  }

  async function localLoad(): Promise<Bank> {
    const raw = (await local.get(KEY))[KEY];
    if (raw === undefined) return emptyBank();
    if (isEncryptedBankEnvelope(raw)) {
      const active = await loadSessionVaultKey();
      if (!active) {
        throw new VaultLockedError("Browser vault is locked. Enter your passphrase in Settings to unlock.");
      }
      return decryptBank(raw, active.key);
    }
    try {
      return parseBank(JSON.stringify(raw)).bank;
    } catch (e) {
      note = `Answers saved in this browser could not be read and were left in place: ${msgOf(e)}`;
      console.error(note);
      return emptyBank();
    }
  }

  /** One chrome.storage.local write of the bank (or of it with other keys); a quota refusal is reported as one (quotaRefusal). */
  async function setLocalBank(items: Record<string, unknown>): Promise<void> {
    try {
      await local.set(items);
    } catch (e) {
      throw quotaRefusal(e);
    }
  }

  /** prevBytes: the size of the bank this write replaces. A write that shrinks an already-oversized bank is allowed, so answers can be deleted one at a time. */
  async function localWrite(bank: Bank, prevBytes?: number): Promise<void> {
    const bytes = bankBytes(bank);
    if (bytes > localLimit && (prevBytes === undefined || bytes >= prevBytes)) throw tooBig(bytes, localLimit);
    const existing = (await local.get(KEY))[KEY];
    const pref = (await local.get(VAULT_PREF_KEY))[VAULT_PREF_KEY];
    if (isEncryptedBankEnvelope(existing) || pref === "encrypted" || vaultKeyMem !== null) {
      const active = await loadSessionVaultKey();
      if (!active) {
        throw new VaultLockedError("Browser vault is locked. Enter your passphrase in Settings before saving.");
      }
      const envelope = await encryptBank(bank, active.key, active.salt, active.iterations);
      await setLocalBank({ [KEY]: envelope, [MERGED_KEY]: "" });
    } else {
      // New content, so no earlier merge covers it: the marker is cleared in the same write.
      await setLocalBank({ [KEY]: bank, [MERGED_KEY]: "" });
    }
    mergedHere = "";
    // Only a browser-only install writes here: if the Mac app is installed later, move it over at the first contact.
    migrated = false;
  }

  /**
   * The bank and, from the Mac app, its revision (null: kept in this browser, which has none). A bank
   * read from the Mac app in the last `freshMs` is served again without a native call, and concurrent
   * reads share one; `fresh` always asks (use it before a read-modify-write that sends no baseRev).
   */
  async function loadSnapshot(o: { fresh?: boolean } = {}): Promise<{ bank: Bank; rev: number | null; native?: BankReadTiming }> {
    if (!o.fresh) {
      // Held only because the Mac app answered moments ago. Not while a migration is owed: useNative() retries it.
      const held = migrated ? memo.peek() : undefined;
      if (held) return { bank: held.bank, rev: held.rev };
    }
    if (await useNative()) {
      // The read's own timing rides only on a read this call asked for: a memoised copy was timed for someone else.
      if (o.fresh) { const s = await memo.fresh(); return { bank: s.bank, rev: s.rev, ...(s.native ? { native: s.native } : {}) }; }
      const s = await memo.get();
      return { bank: s.bank, rev: s.rev };
    }
    return { bank: await serializeWrite(async () => localLoad()), rev: null };
  }

  return {
    loadSnapshot,

    async loadBank(o: { fresh?: boolean } = {}): Promise<Bank> {
      return (await loadSnapshot(o)).bank;
    },

    async updateBank(fn: (b: Bank) => Bank): Promise<Bank> {
      return serializeWrite(async () => {
        if (await useNative()) return commit(fn);
        const prev = await localLoad();
        const next = fn(prev);
        await localWrite(next, bankBytes(prev));
        return next;
      });
    },

    /** Import: replace the whole bank. */
    async replaceBank(bank: Bank): Promise<void> {
      return serializeWrite(async () => {
        if (await useNative()) { await commit(() => bank); return; }
        await localWrite(bank);
      });
    },

    /**
     * Remove browser storage keys from local and session storage and reset cached state.
     * When an encrypted browser vault (or encrypted vault preference) is active, requires `{ includeVault: true }`
     * so a generic reset cannot accidentally wipe encryption. Clears the session vault key with fail-closed revocation.
     * A key that could not be removed from either area rejects (after the others were tried), so the caller can retry.
     */
    async clearLocal(opts: { includeVault?: boolean } = {}): Promise<void> {
      return serializeWrite(async () => {
        const existing = (await local.get(KEY))[KEY];
        const pref = (await local.get(VAULT_PREF_KEY))[VAULT_PREF_KEY];
        if ((isEncryptedBankEnvelope(existing) || pref === "encrypted") && opts.includeVault !== true) {
          throw new Error("Browser vault encryption is active. Confirm resetting the encrypted vault to clear local storage, or use Clear bank to empty answers while keeping encryption.");
        }
        const failed: string[] = [];
        let sessionKeyCleared = true;
        try {
          await clearSessionVaultKey();
        } catch (e) {
          sessionKeyCleared = false;
          failed.push(`${VAULT_SESSION_KEY} (${msgOf(e)})`);
        }
        const localKeys = [KEY, MERGED_KEY, HOME_KEY, HOME_RESET_KEY, VAULT_PREF_KEY];
        if (sessionKeyCleared) localKeys.push(VAULT_REVOKED_KEY);
        for (const k of localKeys) {
          await local.remove(k).catch(e => { failed.push(`${k} (browser storage: ${msgOf(e)})`); });
        }
        for (const k of [KEY, MERGED_KEY, HOME_KEY]) {
          await sessionClear(k).catch(e => { failed.push(`${k} (session storage: ${msgOf(e)})`); });
        }
        if (sessionKeyCleared) keyRevoked = false;
        nativeUntil = 0;
        migrated = false;
        mergedHere = "";
        note = null;
        homeUnstored = false;
        memo.invalidate();
        if (failed.length > 0) throw new Error(`could not remove ${failed.join(", ")}; try again`);
      });
    },

    /**
     * Clear the vaniBankHome Mac-app link marker from browser local and session storage so the extension can re-detect
     * storage mode. A marker left in either area still sends the next offline read to the Mac app, so that rejects.
     */
    async resetHome(): Promise<void> {
      return serializeWrite(async () => {
        const failed: string[] = [];
        // Written first: it outranks the migration digest left in MERGED_KEY, which homeIsMacApp would read as the link.
        await local.set({ [HOME_RESET_KEY]: true }).catch(e => { failed.push(`browser storage: ${msgOf(e)}`); });
        await local.remove(HOME_KEY).catch(e => { failed.push(`browser storage: ${msgOf(e)}`); });
        await sessionClear(HOME_KEY).catch(e => { failed.push(`session storage: ${msgOf(e)}`); });
        nativeUntil = 0;
        homeUnstored = false;
        memo.invalidate();
        if (failed.length > 0) throw new Error(`could not clear the Mac app link marker (${failed.join("; ")}); try again`);
      });
    },

    async storageMode(): Promise<StorageMode> {
      return (await useNative()) ? "mac-app" : "browser";
    },

    /** Current encryption and migration status for browser-only or Mac app storage. */
    async vaultStatus(): Promise<VaultStatus> {
      let mode: StorageMode = "browser";
      try {
        mode = (await useNative()) ? "mac-app" : "browser";
      } catch {
        mode = "mac-app";
      }
      const raw = (await local.get(KEY))[KEY];
      const pref = (await local.get(VAULT_PREF_KEY))[VAULT_PREF_KEY];
      const encrypted = isEncryptedBankEnvelope(raw) || pref === "encrypted";
      const orphanedPref = raw === undefined && pref === "encrypted";
      const active = encrypted ? await loadSessionVaultKey() : null;
      const legacyPlaintext = raw !== undefined && !isEncryptedBankEnvelope(raw);
      return {
        mode,
        migrationPending: mode === "mac-app" && isEncryptedBankEnvelope(raw),
        encrypted,
        locked: encrypted && active === null,
        legacyPlaintext,
        osDiskAcknowledged: pref === "os-disk",
        orphanedPref,
      };
    },

    /** Enable (or re-key) browser-only AES-GCM encryption, migrating any legacy plaintext bank in place. */
    async enableVault(passphrase: string): Promise<void> {
      validatePassphrase(passphrase);
      return serializeWrite(async () => {
        // The Mac app's bank is the app's file, not this browser's storage: encrypting the browser copy there would
        // only hide an empty or stale bank behind a passphrase.
        if (await useNative()) throw new Error("Browser vault encryption applies only when answers are stored in this browser.");
        const bank = await localLoad();
        const bytes = bankBytes(bank);
        // The same limit as every other browser write (localWrite): the store build's is smaller than MAX_BANK_BYTES.
        if (bytes > localLimit) throw tooBig(bytes, localLimit);
        const salt = generateSalt();
        const key = await deriveVaultKey(passphrase, salt, vaultIterations);
        const envelope = await encryptBank(bank, key, salt, vaultIterations);
        await setLocalBank({ [KEY]: envelope, [VAULT_PREF_KEY]: "encrypted", [MERGED_KEY]: "" });
        await saveSessionVaultKey(key, salt, vaultIterations);
        mergedHere = "";
        migrated = false;
      });
    },

    /** Unlock an encrypted browser vault with the user's passphrase and cache the derived key in chrome.storage.session. */
    async unlockVault(passphrase: string): Promise<void> {
      if (typeof passphrase !== "string" || passphrase.length === 0) {
        throw new VaultDecryptionError("Enter your vault passphrase.");
      }
      return serializeWrite(async () => {
        const raw = (await local.get(KEY))[KEY];
        if (!isEncryptedBankEnvelope(raw)) {
          throw new VaultDecryptionError("Browser vault is not encrypted.");
        }
        const salt = base64ToBytes(raw.salt);
        const key = await deriveVaultKey(passphrase, salt, raw.iterations);
        await decryptBank(raw, key); // verify passphrase before caching
        await saveSessionVaultKey(key, salt, raw.iterations);
      });
    },

    /** Lock the encrypted browser vault by clearing the key from memory and chrome.storage.session; rejects when the session record could not be removed (it is revoked, and a retry removes it). */
    async lockVault(): Promise<void> {
      await clearSessionVaultKey();
    },

    /** Verify passphrase, decrypt the browser bank back to OS-disk-protected plaintext, and clear the session key. */
    async disableVault(passphrase: string): Promise<void> {
      if (typeof passphrase !== "string" || passphrase.length === 0) {
        throw new VaultDecryptionError("Enter your current vault passphrase to disable encryption.");
      }
      return serializeWrite(async () => {
        const raw = (await local.get(KEY))[KEY];
        if (!isEncryptedBankEnvelope(raw)) {
          await local.set({ [VAULT_PREF_KEY]: "os-disk" });
          await clearSessionVaultKeyAfter("encryption is off");
          return;
        }
        const salt = base64ToBytes(raw.salt);
        const key = await deriveVaultKey(passphrase, salt, raw.iterations);
        const bank = await decryptBank(raw, key);
        await setLocalBank({ [KEY]: bank, [VAULT_PREF_KEY]: "os-disk", [MERGED_KEY]: "" });
        await clearSessionVaultKeyAfter("encryption is off");
        mergedHere = "";
        migrated = false;
      });
    },

    /** Dismiss the legacy plaintext migration prompt while keeping OS-level disk protection. */
    async acknowledgeOsDiskProtection(): Promise<void> {
      await local.set({ [VAULT_PREF_KEY]: "os-disk" });
    },

    /**
     * Safe recovery path when a browser-only passphrase is forgotten: wipes the unreadable ciphertext so the user can start fresh or re-import JSON.
     * `orphanOnly` is the popup's setting-only reset (it showed an orphaned preference and promised to delete no answers): it is checked
     * again here, under the write lock, and an encrypted bank saved since then is refused, never deleted.
     */
    async resetEncryptedVault(opts: { orphanOnly?: boolean } = {}): Promise<void> {
      return serializeWrite(async () => {
        // Only an encrypted bank may be wiped here: a plaintext bank is readable and is never thrown away by "forgot passphrase".
        // A reset that removed the ciphertext but not the preference left no bank and "encrypted": a retry finishes that one.
        const existing = (await local.get(KEY))[KEY];
        const unfinished = existing === undefined && (await local.get(VAULT_PREF_KEY))[VAULT_PREF_KEY] === "encrypted";
        if (opts.orphanOnly === true && !unfinished) {
          throw new VaultDecryptionError("Encrypted answers were saved in this browser since this reset was offered, so nothing was deleted. Check the vault again; resetting it now deletes those answers.");
        }
        if (!isEncryptedBankEnvelope(existing) && !unfinished) {
          throw new VaultDecryptionError("Browser vault is not encrypted; there is nothing to reset.");
        }
        await local.remove(KEY);
        await local.remove(VAULT_PREF_KEY);
        await local.set({ [MERGED_KEY]: "" });
        await clearSessionVaultKeyAfter("the encrypted answers were deleted");
        mergedHere = "";
        migrated = false;
      });
    },

    /** Set when browser-stored answers could not be moved to (or read for) the Mac app. */
    migrationNote(): string | null { return note; },

    /** Fire-and-forget activity log. Mac app only; never throws, never delays the caller. */
    logActivity(entry: LogEntry): Promise<void> {
      if (now() >= nativeUntil) return Promise.resolve();
      return call({ op: "log", entry }).then(() => undefined, () => undefined);
    },

    /**
     * Fire-and-forget fill report (fillreportwire.ts). Mac app only; never throws, never rejects. A report that cannot
     * be delivered (the Mac app is not reachable, it refused, or it is too old to know the op) is counted, never kept:
     * page labels must not rest in a second place. The count (an integer only) is kept in chrome.storage.session
     * across MV3 worker restarts, rides on the next delivered report's meta.dropped, and is taken off only after the
     * Mac app answered that report { ok: true }. After "unknown op" this worker stops trying. Reports go one at a time
     * (serializeFillReport), so the count rides on one report, not on every report that overlapped it; an accepted
     * report renews the reachability window, so a report queued behind it is not dropped while the host answers.
     */
    logFillReport(report: FillReport, meta: Omit<FillReportMeta, "dropped">): Promise<void> {
      return serializeFillReport(async () => {
        await hydrateDropped();
        const drop = (): Promise<void> => {
          fillReportsDropped = Math.min(fillReportsDropped + 1, MAX_DROPPED);
          return persistDropped();
        };
        if (fillReportsUnsupported || now() >= nativeUntil) return drop();
        const dropped = fillReportsDropped;
        try {
          const r = await call({ op: "fillReport", report, meta: { ...meta, dropped } });
          if (r.ok !== true) return drop();
          // An accepted report is as good a sign of the Mac app as a ping: renew the window, so a report queued behind
          // this one is not dropped because the ping's window lapsed while it waited. A transport failure still closes
          // it (call sets nativeUntil = 0).
          nativeUntil = Math.max(nativeUntil, now() + ttl);
          if (dropped > 0) {
            fillReportsDropped = Math.max(0, fillReportsDropped - dropped);
            await persistDropped();
          }
        } catch (e) {
          if (e instanceof NativeError && /^unknown op\b/.test(e.message)) fillReportsUnsupported = true;
          await drop();
        }
      });
    },

    /**
     * Granular row-level delta update without full bank transfer. With `baseRev` (Mac app only) the
     * host refuses the patch when its bank has moved on: nothing is written and `conflict` is set.
     */
    async patchAnswers(upsert: Answer[], deleteKeys: string[] = [], baseRev?: number): Promise<PatchOutcome> {
      return serializeWrite(async () => {
        if (await useNative()) {
          const held = baseRev === undefined ? undefined : memo.peek();
          let r: Record<string, unknown>;
          try {
            r = await call({ op: "patch", upsert, delete: deleteKeys, ...(baseRev === undefined ? {} : { baseRev }) });
          } catch (e) {
            // A Mac app built before the patch op answers "unknown op": make the same change with get + put.
            if (e instanceof NativeError && /^unknown op\b/.test(e.message)) return patchByPut(upsert, deleteKeys, baseRev);
            throw e;
          } finally {
            memo.invalidate(); // even a timed-out patch may have landed
          }
          if (r.conflict === true) return { rev: isRev(r.rev) ? r.rev : 0, droppedSecret: 0, conflict: true };
          if (!isRev(r.rev)) throw new NativeError("native patch reply has no valid rev");
          const droppedSecret = typeof r.droppedSecret === "number" ? r.droppedSecret : 0;
          // The held bank plus exactly this patch is the host's bank now, provided the host stored every row
          // and moved one revision; otherwise the next read asks.
          if (held && baseRev !== undefined && held.rev === baseRev && r.rev === baseRev + 1 && droppedSecret === 0) {
            const answers = { ...held.bank.answers };
            for (const k of deleteKeys) delete answers[k];
            for (const a of upsert) answers[a.key] = a;
            memo.set({ rev: r.rev, bank: { ...held.bank, answers } });
          }
          return { rev: r.rev, droppedSecret };
        }
        const current = await localLoad();
        const answers = { ...current.answers };
        for (const k of deleteKeys) {
          delete answers[k];
        }
        let droppedSecret = 0;
        for (const a of upsert) {
          if (a.sensitivity === "secret") {
            droppedSecret++;
            continue;
          }
          answers[a.key] = a;
        }
        const updated: Bank = { ...current, answers };
        await localWrite(updated);
        return { rev: 0, droppedSecret };
      });
    },

    // --- Isolated portal credential vault API ---

    async credentialVaultStatus(): Promise<CredentialVaultStatus> {
      const raw = (await local.get(CRED_KEY))[CRED_KEY];
      const initialized = isEncryptedCredentialEnvelope(raw);
      if (!initialized) return { initialized: false, locked: true, originCount: 0 };
      const active = await loadSessionCredKey();
      if (!active) return { initialized: true, locked: true, originCount: 0 };
      try {
        const data = await decryptCredentials(raw, active.key);
        return { initialized: true, locked: false, originCount: Object.keys(data.credentials).length };
      } catch {
        return { initialized: true, locked: true, originCount: 0 };
      }
    },

    async setupCredentialVault(passphrase: string): Promise<void> {
      validatePassphrase(passphrase);
      return serializeCredWrite(async () => {
        const existing = (await local.get(CRED_KEY))[CRED_KEY];
        if (isEncryptedCredentialEnvelope(existing)) {
          throw new Error("Credential vault is already initialized. Unlock or reset it first.");
        }
        const salt = generateSalt();
        const key = await deriveCredentialVaultKey(passphrase, salt, vaultIterations);
        const envelope = await encryptCredentials(emptyCredentialVault(), key, salt, vaultIterations);
        await setLocalBank({ [CRED_KEY]: envelope });
        await saveSessionCredKey(key, salt, vaultIterations);
      });
    },

    async unlockCredentialVault(passphrase: string): Promise<void> {
      if (typeof passphrase !== "string" || passphrase.length === 0) {
        throw new VaultDecryptionError("Enter your credential vault passphrase.");
      }
      return serializeCredWrite(async () => {
        const raw = (await local.get(CRED_KEY))[CRED_KEY];
        if (!isEncryptedCredentialEnvelope(raw)) {
          throw new VaultDecryptionError("Credential vault is not initialized.");
        }
        const salt = base64ToBytes(raw.salt);
        const key = await deriveCredentialVaultKey(passphrase, salt, raw.iterations);
        await decryptCredentials(raw, key); // verify passphrase before caching
        await saveSessionCredKey(key, salt, raw.iterations);
      });
    },

    async lockCredentialVault(): Promise<void> {
      await clearSessionCredKey();
    },

    async resetCredentialVault(): Promise<void> {
      return serializeCredWrite(async () => {
        await local.remove(CRED_KEY);
        try {
          await clearSessionCredKey();
        } catch (e) {
          console.error(`Vani: credential vault was reset, but ${msgOf(e)}`);
        }
      });
    },

    async saveCredential(origin: string, username: string, password: string): Promise<void> {
      const normOrigin = normalizeCredentialOrigin(origin);
      if (!normOrigin) {
        throw new Error("Credential origin must be an exact http(s) scheme and host without wildcards.");
      }
      if (typeof username !== "string" || username.trim().length === 0 || username.length > MAX_CREDENTIAL_FIELD_CHARS) {
        throw new Error("Username must be a non-empty bounded string.");
      }
      if (typeof password !== "string" || password.length === 0 || password.length > MAX_CREDENTIAL_FIELD_CHARS) {
        throw new Error("Password must be a non-empty bounded string.");
      }
      return serializeCredWrite(async () => {
        const data = await loadCredentialsLocked();
        if (!Object.hasOwn(data.credentials, normOrigin) && Object.keys(data.credentials).length >= MAX_CREDENTIAL_ORIGINS) {
          throw new Error(`Credential vault limit of ${MAX_CREDENTIAL_ORIGINS} origins reached.`);
        }
        const next: CredentialVaultData = {
          version: 1,
          credentials: {
            ...data.credentials,
            [normOrigin]: {
              origin: normOrigin,
              username: username.trim(),
              password,
              updatedAt: new Date(now()).toISOString(),
            },
          },
        };
        await writeCredentialsLocked(next);
      });
    },

    async deleteCredential(origin: string): Promise<boolean> {
      const normOrigin = normalizeCredentialOrigin(origin);
      if (!normOrigin) return false;
      return serializeCredWrite(async () => {
        const data = await loadCredentialsLocked();
        if (!Object.hasOwn(data.credentials, normOrigin)) return false;
        const credentials = { ...data.credentials };
        delete credentials[normOrigin];
        await writeCredentialsLocked({ version: 1, credentials });
        return true;
      });
    },

    async listCredentialOrigins(): Promise<string[]> {
      return serializeCredWrite(async () => {
        const data = await loadCredentialsLocked();
        return Object.keys(data.credentials).sort();
      });
    },

    /** Metadata-only check for an exact origin: never returns username or password. */
    async hasCredentialForOrigin(exactOrigin: string): Promise<CredentialProbeResult> {
      const normOrigin = normalizeCredentialOrigin(exactOrigin);
      const raw = (await local.get(CRED_KEY))[CRED_KEY];
      if (!isEncryptedCredentialEnvelope(raw)) {
        return { initialized: false, locked: true, hasCredential: false, origin: normOrigin };
      }
      if (!normOrigin) {
        return { initialized: true, locked: (await loadSessionCredKey()) === null, hasCredential: false, origin: null };
      }
      const active = await loadSessionCredKey();
      if (!active) {
        return { initialized: true, locked: true, hasCredential: false, origin: normOrigin };
      }
      try {
        const data = await decryptCredentials(raw, active.key);
        return {
          initialized: true,
          locked: false,
          hasCredential: Object.hasOwn(data.credentials, normOrigin),
          origin: normOrigin,
        };
      } catch {
        return { initialized: true, locked: true, hasCredential: false, origin: normOrigin };
      }
    },

    /** Exact-origin lookup only. Fails closed with VaultLockedError when locked; never allows wildcard or subdomain matches. */
    async getCredentialForOrigin(exactOrigin: string): Promise<CredentialRecord | null> {
      const normOrigin = normalizeCredentialOrigin(exactOrigin);
      if (!normOrigin) return null;
      return serializeCredWrite(async () => {
        const data = await loadCredentialsLocked();
        if (!Object.hasOwn(data.credentials, normOrigin)) return null;
        const rec = data.credentials[normOrigin]!;
        if (rec.origin !== normOrigin) return null;
        return { ...rec };
      });
    },
  };
}

const store = createStore();
export const loadBank = store.loadBank;
export const loadSnapshot = store.loadSnapshot;
export const updateBank = store.updateBank;
export const replaceBank = store.replaceBank;
export const storageMode = store.storageMode;
export const vaultStatus = store.vaultStatus;
export const enableVault = store.enableVault;
export const unlockVault = store.unlockVault;
export const lockVault = store.lockVault;
export const disableVault = store.disableVault;
export const acknowledgeOsDiskProtection = store.acknowledgeOsDiskProtection;
export const resetEncryptedVault = store.resetEncryptedVault;
export const migrationNote = store.migrationNote;
export const logActivity = store.logActivity;
export const logFillReport = store.logFillReport;
export const patchAnswers = store.patchAnswers;
export const clearLocal = store.clearLocal;
export const resetHome = store.resetHome;
export const credentialVaultStatus = store.credentialVaultStatus;
export const setupCredentialVault = store.setupCredentialVault;
export const unlockCredentialVault = store.unlockCredentialVault;
export const lockCredentialVault = store.lockCredentialVault;
export const resetCredentialVault = store.resetCredentialVault;
export const saveCredential = store.saveCredential;
export const deleteCredential = store.deleteCredential;
export const listCredentialOrigins = store.listCredentialOrigins;
export const hasCredentialForOrigin = store.hasCredentialForOrigin;
export const getCredentialForOrigin = store.getCredentialForOrigin;
