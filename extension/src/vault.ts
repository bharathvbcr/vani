// Zero-dependency Web Crypto AES-256-GCM vault for browser-only vaniBank storage.
// Uses native crypto.subtle (PBKDF2-SHA256 + AES-GCM) with zero external runtime dependencies.
// The derived key is cached only in chrome.storage.session and never written to chrome.storage.local.
import { isRecord } from "./guards";
import { parseBank } from "./bank";
import type { Bank } from "./types";

export const VAULT_ENVELOPE_VERSION = 1;
export const VAULT_ALG = "AES-GCM";
export const VAULT_KDF = "PBKDF2-SHA256";
export const VAULT_DEFAULT_ITERATIONS = 310_000;
export const VAULT_MIN_PASSPHRASE_LENGTH = 8;
const SALT_BYTES = 16;
const IV_BYTES = 12;

export interface EncryptedEnvelope {
  v: 1;
  alg: "AES-GCM";
  kdf: "PBKDF2-SHA256";
  iterations: number;
  salt: string;
  iv: string;
  ct: string;
}

export type EncryptedBankEnvelope = EncryptedEnvelope;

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

export function isEncryptedEnvelope(raw: unknown): raw is EncryptedEnvelope {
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

export const isEncryptedBankEnvelope = isEncryptedEnvelope;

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
 * Encrypt a UTF-8 string payload as an AES-256-GCM envelope with a fresh 12-byte random IV.
 */
export async function encryptEnvelope(
  plaintext: string,
  key: CryptoKey,
  salt: Uint8Array<ArrayBuffer>,
  iterations = VAULT_DEFAULT_ITERATIONS,
): Promise<EncryptedEnvelope> {
  const iv = randomBytes(IV_BYTES);
  const bytes = new TextEncoder().encode(plaintext);
  const ctBuf = await crypto.subtle.encrypt({ name: "AES-GCM", iv }, key, bytes);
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
 * Encrypt any JSON-serializable payload as an AES-256-GCM envelope with a fresh 12-byte random IV.
 */
export async function encryptEnvelopeJson(
  payload: unknown,
  key: CryptoKey,
  salt: Uint8Array<ArrayBuffer>,
  iterations = VAULT_DEFAULT_ITERATIONS,
): Promise<EncryptedEnvelope> {
  return encryptEnvelope(JSON.stringify(payload), key, salt, iterations);
}

/**
 * Decrypt an AES-256-GCM envelope to its UTF-8 string payload.
 * Throws VaultDecryptionError when the key is wrong or ciphertext/IV is tampered.
 */
export async function decryptEnvelope(envelope: EncryptedEnvelope, key: CryptoKey): Promise<string> {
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
  return new TextDecoder().decode(plainBuf);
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
  return encryptEnvelope(JSON.stringify(bank), key, salt, iterations);
}

/**
 * Decrypt an AES-256-GCM envelope and validate the resulting Bank.
 * Throws VaultDecryptionError when the key is wrong or ciphertext/IV is tampered.
 */
export async function decryptBank(envelope: EncryptedBankEnvelope, key: CryptoKey): Promise<Bank> {
  const text = await decryptEnvelope(envelope, key);
  try {
    return parseBank(text).bank;
  } catch (e) {
    throw new VaultDecryptionError(`Decrypted vault is not a valid answer bank: ${e instanceof Error ? e.message : String(e)}`);
  }
}

export const decryptEnvelopeText = decryptEnvelope;
