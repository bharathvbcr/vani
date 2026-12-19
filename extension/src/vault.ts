// Zero-dependency Web Crypto AES-256-GCM vault for browser-only vaniBank storage.
// Uses native crypto.subtle (PBKDF2-SHA256 + AES-GCM) with zero external runtime dependencies.
// The derived key is cached only in chrome.storage.session and never written to chrome.storage.local.
import { isRecord } from "./guards";
import { MAX_CREDENTIAL_FIELD_CHARS, normalizeCredentialOrigin } from "./credorigin";
export { MAX_CREDENTIAL_FIELD_CHARS, normalizeCredentialOrigin };
import { parseBank } from "./bank";
import type { Bank } from "./types";

export const VAULT_ENVELOPE_VERSION = 1;
export const VAULT_ALG = "AES-GCM";
export const VAULT_KDF = "PBKDF2-SHA256";
export const VAULT_DEFAULT_ITERATIONS = 310_000;
export const VAULT_MIN_PASSPHRASE_LENGTH = 8;
const SALT_BYTES = 16;
const IV_BYTES = 12;

export interface EncryptedBankEnvelope {
  v: 1;
  alg: "AES-GCM";
  kdf: "PBKDF2-SHA256";
  iterations: number;
  salt: string;
  iv: string;
  ct: string;
}

export interface SessionKeyRecord {
  keyB64: string;
  saltB64: string;
  iterations: number;
}

export class VaultLockedError extends Error {
  override name = "VaultLockedError";
  readonly code = "vault_locked";
}

export class VaultDecryptionError extends Error {
  override name = "VaultDecryptionError";
  readonly code = "vault_decrypt_failed";
}

export function bytesToBase64(bytes: Uint8Array): string {
  let bin = "";
  for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]!);
  return btoa(bin);
}

export function base64ToBytes(b64: string): Uint8Array<ArrayBuffer> {
  const bin = atob(b64);
  const out = new Uint8Array(new ArrayBuffer(bin.length));
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

export function randomBytes(len: number): Uint8Array<ArrayBuffer> {
  const out = new Uint8Array(new ArrayBuffer(len));
  crypto.getRandomValues(out);
  return out;
}

export function generateSalt(): Uint8Array<ArrayBuffer> {
  return randomBytes(SALT_BYTES);
}

export function isEncryptedBankEnvelope(raw: unknown): raw is EncryptedBankEnvelope {
  if (!isRecord(raw)) return false;
  return (
    raw.v === VAULT_ENVELOPE_VERSION &&
    raw.alg === VAULT_ALG &&
    raw.kdf === VAULT_KDF &&
    typeof raw.iterations === "number" &&
    Number.isSafeInteger(raw.iterations) &&
    raw.iterations >= 1_000 &&
    typeof raw.salt === "string" &&
    raw.salt.length > 0 &&
    typeof raw.iv === "string" &&
    raw.iv.length > 0 &&
    typeof raw.ct === "string" &&
    raw.ct.length > 0
  );
}

export function isSessionKeyRecord(raw: unknown): raw is SessionKeyRecord {
  if (!isRecord(raw)) return false;
  return (
    typeof raw.keyB64 === "string" &&
    raw.keyB64.length > 0 &&
    typeof raw.saltB64 === "string" &&
    raw.saltB64.length > 0 &&
    typeof raw.iterations === "number" &&
    Number.isSafeInteger(raw.iterations) &&
    raw.iterations >= 1_000
  );
}

export function validatePassphrase(passphrase: string): void {
  if (typeof passphrase !== "string" || passphrase.length < VAULT_MIN_PASSPHRASE_LENGTH) {
    throw new Error(`Passphrase must be at least ${VAULT_MIN_PASSPHRASE_LENGTH} characters.`);
  }
}

/**
 * Derive a 256-bit AES-GCM CryptoKey from a user passphrase using PBKDF2-SHA256.
 * Extractable is enabled only so the raw key bytes can be cached in chrome.storage.session
 * across MV3 service worker restarts (and never persisted to chrome.storage.local).
 */
export async function deriveVaultKey(
  passphrase: string,
  salt: Uint8Array<ArrayBuffer>,
  iterations = VAULT_DEFAULT_ITERATIONS,
): Promise<CryptoKey> {
  const encoded = new TextEncoder().encode(passphrase);
  const keyMaterial = await crypto.subtle.importKey(
    "raw",
    encoded,
    "PBKDF2",
    false,
    ["deriveKey"],
  );
  return crypto.subtle.deriveKey(
    { name: "PBKDF2", salt, iterations, hash: "SHA-256" },
    keyMaterial,
    { name: "AES-GCM", length: 256 },
    true,
    ["encrypt", "decrypt"],
  );
}

export async function exportSessionKey(key: CryptoKey): Promise<string> {
  const raw = await crypto.subtle.exportKey("raw", key);
  return bytesToBase64(new Uint8Array(raw));
}

export async function importSessionKey(keyB64: string): Promise<CryptoKey> {
  const raw = base64ToBytes(keyB64);
  if (raw.byteLength !== 32) {
    throw new VaultDecryptionError("Invalid cached vault key length.");
  }
  return crypto.subtle.importKey(
    "raw",
    raw,
    { name: "AES-GCM", length: 256 },
    false,
    ["encrypt", "decrypt"],
  );
}

/**
 * Encrypt a Bank as an AES-256-GCM envelope with a fresh 12-byte random IV.
 */
export async function encryptBank(
  bank: Bank,
  key: CryptoKey,
  salt: Uint8Array<ArrayBuffer>,
  iterations = VAULT_DEFAULT_ITERATIONS,
): Promise<EncryptedBankEnvelope> {
  const iv = randomBytes(IV_BYTES);
  const plaintext = new TextEncoder().encode(JSON.stringify(bank));
  const ctBuf = await crypto.subtle.encrypt({ name: "AES-GCM", iv }, key, plaintext);
  return {
    v: VAULT_ENVELOPE_VERSION,
    alg: VAULT_ALG,
    kdf: VAULT_KDF,
    iterations,
    salt: bytesToBase64(salt),
    iv: bytesToBase64(iv),
    ct: bytesToBase64(new Uint8Array(ctBuf)),
  };
}

/**
 * Decrypt an AES-256-GCM envelope and validate the resulting Bank.
 * Throws VaultDecryptionError when the key is wrong or ciphertext/IV is tampered.
 */
export async function decryptBank(envelope: EncryptedBankEnvelope, key: CryptoKey): Promise<Bank> {
  let iv: Uint8Array<ArrayBuffer>;
  let ct: Uint8Array<ArrayBuffer>;
  try {
    iv = base64ToBytes(envelope.iv);
    ct = base64ToBytes(envelope.ct);
  } catch {
    throw new VaultDecryptionError("Encrypted browser vault is malformed.");
  }
  if (iv.byteLength !== IV_BYTES) {
    throw new VaultDecryptionError("Encrypted browser vault has an invalid IV.");
  }
  let plainBuf: ArrayBuffer;
  try {
    plainBuf = await crypto.subtle.decrypt({ name: "AES-GCM", iv }, key, ct);
  } catch {
    throw new VaultDecryptionError("Wrong passphrase or corrupted encrypted vault.");
  }
  const text = new TextDecoder().decode(plainBuf);
  try {
    return parseBank(text).bank;
  } catch (e) {
    throw new VaultDecryptionError(`Decrypted vault is not a valid answer bank: ${e instanceof Error ? e.message : String(e)}`);
  }
}

// --- Isolated portal credential vault (separate namespace, domain-separated salt and AAD) ---

export const CREDENTIAL_VAULT_NAMESPACE = "vaniCredentials:v1";
export const CREDENTIAL_ENVELOPE_VERSION = 1;
export const MAX_CREDENTIAL_ORIGINS = 500;
export const MAX_CREDENTIAL_VAULT_BYTES = 512 * 1024;

const CREDENTIAL_DOMAIN_PREFIX = new TextEncoder().encode(`${CREDENTIAL_VAULT_NAMESPACE}\0`);
const CREDENTIAL_AAD = new TextEncoder().encode(CREDENTIAL_VAULT_NAMESPACE);

export interface CredentialRecord {
  /** Exact normalized origin (scheme + host + optional non-default port). Never a wildcard. */
  origin: string;
  username: string;
  password: string;
  updatedAt: string;
}

export interface CredentialVaultData {
  version: 1;
  credentials: Record<string, CredentialRecord>;
}

export interface EncryptedCredentialEnvelope {
  v: 1;
  ns: "vaniCredentials:v1";
  alg: "AES-GCM";
  kdf: "PBKDF2-SHA256";
  iterations: number;
  salt: string;
  iv: string;
  ct: string;
}

export function emptyCredentialVault(): CredentialVaultData {
  return { version: 1, credentials: {} };
}

export function isEncryptedCredentialEnvelope(raw: unknown): raw is EncryptedCredentialEnvelope {
  if (!isRecord(raw)) return false;
  return (
    raw.v === CREDENTIAL_ENVELOPE_VERSION &&
    raw.ns === CREDENTIAL_VAULT_NAMESPACE &&
    raw.alg === VAULT_ALG &&
    raw.kdf === VAULT_KDF &&
    typeof raw.iterations === "number" &&
    Number.isSafeInteger(raw.iterations) &&
    raw.iterations >= 1_000 &&
    typeof raw.salt === "string" &&
    raw.salt.length > 0 &&
    typeof raw.iv === "string" &&
    raw.iv.length > 0 &&
    typeof raw.ct === "string" &&
    raw.ct.length > 0
  );
}

/**
 * Derive a domain-separated 32-byte PBKDF2 salt for portal credentials:
 * SHA-256("vaniCredentials:v1\0" || salt). Ensures credential keys are cryptographically
 * independent of vaniBank keys even if the same passphrase and raw salt bytes were ever reused.
 */
export async function deriveCredentialSalt(salt: Uint8Array<ArrayBuffer>): Promise<Uint8Array<ArrayBuffer>> {
  const combined = new Uint8Array(new ArrayBuffer(CREDENTIAL_DOMAIN_PREFIX.byteLength + salt.byteLength));
  combined.set(CREDENTIAL_DOMAIN_PREFIX, 0);
  combined.set(salt, CREDENTIAL_DOMAIN_PREFIX.byteLength);
  const digest = await crypto.subtle.digest("SHA-256", combined);
  return new Uint8Array(digest);
}

/**
 * Derive a 256-bit AES-GCM CryptoKey for the isolated credential vault using
 * PBKDF2-SHA256 with a domain-separated salt.
 */
export async function deriveCredentialVaultKey(
  passphrase: string,
  salt: Uint8Array<ArrayBuffer>,
  iterations = VAULT_DEFAULT_ITERATIONS,
): Promise<CryptoKey> {
  const domainSalt = await deriveCredentialSalt(salt);
  return deriveVaultKey(passphrase, domainSalt, iterations);
}

export function parseCredentialVault(text: string): CredentialVaultData {
  const parsed: unknown = JSON.parse(text);
  if (!isRecord(parsed) || parsed.version !== 1 || !isRecord(parsed.credentials)) {
    throw new Error("credential vault structure is invalid");
  }
  const credentials: Record<string, CredentialRecord> = {};
  const entries = Object.entries(parsed.credentials);
  if (entries.length > MAX_CREDENTIAL_ORIGINS) {
    throw new Error("credential vault exceeds origin limit");
  }
  for (const [key, val] of entries) {
    const normKey = normalizeCredentialOrigin(key);
    if (!normKey || !isRecord(val)) {
      throw new Error("credential vault contains an invalid origin entry");
    }
    const normOrigin = normalizeCredentialOrigin(val.origin);
    if (normOrigin !== normKey) {
      throw new Error("credential entry origin does not match its key");
    }
    if (
      typeof val.username !== "string" ||
      val.username.length === 0 ||
      val.username.length > MAX_CREDENTIAL_FIELD_CHARS ||
      typeof val.password !== "string" ||
      val.password.length === 0 ||
      val.password.length > MAX_CREDENTIAL_FIELD_CHARS ||
      typeof val.updatedAt !== "string"
    ) {
      throw new Error("credential entry has invalid fields");
    }
    credentials[normKey] = {
      origin: normKey,
      username: val.username,
      password: val.password,
      updatedAt: val.updatedAt,
    };
  }
  return { version: 1, credentials };
}

/**
 * Encrypt CredentialVaultData with AES-256-GCM using a fresh 12-byte IV and
 * namespace-bound Additional Authenticated Data (AAD).
 */
export async function encryptCredentials(
  data: CredentialVaultData,
  key: CryptoKey,
  salt: Uint8Array<ArrayBuffer>,
  iterations = VAULT_DEFAULT_ITERATIONS,
): Promise<EncryptedCredentialEnvelope> {
  const encoded = new TextEncoder().encode(JSON.stringify(data));
  if (encoded.byteLength > MAX_CREDENTIAL_VAULT_BYTES) {
    throw new Error("Credential vault exceeds maximum size limit.");
  }
  const iv = randomBytes(IV_BYTES);
  const ctBuf = await crypto.subtle.encrypt(
    { name: "AES-GCM", iv, additionalData: CREDENTIAL_AAD },
    key,
    encoded,
  );
  return {
    v: CREDENTIAL_ENVELOPE_VERSION,
    ns: CREDENTIAL_VAULT_NAMESPACE,
    alg: VAULT_ALG,
    kdf: VAULT_KDF,
    iterations,
    salt: bytesToBase64(salt),
    iv: bytesToBase64(iv),
    ct: bytesToBase64(new Uint8Array(ctBuf)),
  };
}

/**
 * Decrypt an EncryptedCredentialEnvelope and validate the resulting CredentialVaultData.
 * Fails closed with VaultDecryptionError on wrong key, tampered ciphertext, or namespace mismatch.
 */
export async function decryptCredentials(
  envelope: EncryptedCredentialEnvelope,
  key: CryptoKey,
): Promise<CredentialVaultData> {
  if (!isEncryptedCredentialEnvelope(envelope)) {
    throw new VaultDecryptionError("Encrypted credential vault envelope is invalid.");
  }
  let iv: Uint8Array<ArrayBuffer>;
  let ct: Uint8Array<ArrayBuffer>;
  try {
    iv = base64ToBytes(envelope.iv);
    ct = base64ToBytes(envelope.ct);
  } catch {
    throw new VaultDecryptionError("Encrypted credential vault is malformed.");
  }
  if (iv.byteLength !== IV_BYTES) {
    throw new VaultDecryptionError("Encrypted credential vault has an invalid IV.");
  }
  let plainBuf: ArrayBuffer;
  try {
    plainBuf = await crypto.subtle.decrypt(
      { name: "AES-GCM", iv, additionalData: CREDENTIAL_AAD },
      key,
      ct,
    );
  } catch {
    throw new VaultDecryptionError("Wrong passphrase or corrupted encrypted credential vault.");
  }
  const text = new TextDecoder().decode(plainBuf);
  try {
    return parseCredentialVault(text);
  } catch (e) {
    throw new VaultDecryptionError(`Decrypted credential vault is invalid: ${e instanceof Error ? e.message : String(e)}`);
  }
}
