import { describe, expect, test } from "bun:test";
import {
  CREDENTIAL_VAULT_NAMESPACE,
  VaultDecryptionError,
  VaultLockedError,
  decryptBank,
  decryptCredentials,
  deriveCredentialSalt,
  deriveCredentialVaultKey,
  deriveVaultKey,
  emptyCredentialVault,
  encryptBank,
  encryptCredentials,
  generateSalt,
  isEncryptedCredentialEnvelope,
  normalizeCredentialOrigin,
} from "../src/vault";
import { createStore, type LocalArea, type SessionArea } from "../src/store";
import { emptyBank } from "../src/types";
import { checkSender, checkToBackground, senderContext, verifiedCredentialOrigin } from "../src/messages";

function memArea(): LocalArea & { data: Record<string, unknown> } {
  const data: Record<string, unknown> = {};
  return {
    data,
    async get(key: string) {
      return Object.hasOwn(data, key) ? { [key]: data[key] } : {};
    },
    async set(items: Record<string, unknown>) {
      Object.assign(data, items);
    },
    async remove(key: string) {
      delete data[key];
    },
  };
}

function memSession(): SessionArea & { data: Record<string, unknown> } {
  const data: Record<string, unknown> = {};
  return {
    data,
    async get(key: string) {
      return Object.hasOwn(data, key) ? { [key]: data[key] } : {};
    },
    async set(items: Record<string, unknown>) {
      Object.assign(data, items);
    },
    async remove(key: string) {
      delete data[key];
    },
  };
}

const NEVER_NATIVE = () => Promise.reject(new Error("no native host"));

describe("isolated credential vault crypto (vault.ts)", () => {
  test("normalizeCredentialOrigin enforces exact http(s) origin and rejects wildcards/paths/credentials", () => {
    expect(normalizeCredentialOrigin("https://acme.wd5.myworkdayjobs.com")).toBe("https://acme.wd5.myworkdayjobs.com");
    expect(normalizeCredentialOrigin("https://ACME.WD5.MYWORKDAYJOBS.COM/")).toBe("https://acme.wd5.myworkdayjobs.com");
    expect(normalizeCredentialOrigin("http://localhost:8080")).toBe("http://localhost:8080");

    // Wildcards, paths, query strings, embedded creds, non-http(s) must all be rejected.
    expect(normalizeCredentialOrigin("https://*.myworkdayjobs.com")).toBeNull();
    expect(normalizeCredentialOrigin("*.myworkdayjobs.com")).toBeNull();
    expect(normalizeCredentialOrigin("https://acme.wd5.myworkdayjobs.com/login")).toBeNull();
    expect(normalizeCredentialOrigin("https://user:pass@acme.wd5.myworkdayjobs.com")).toBeNull();
    expect(normalizeCredentialOrigin("javascript:alert(1)")).toBeNull();
    expect(normalizeCredentialOrigin("file:///etc/passwd")).toBeNull();
    expect(normalizeCredentialOrigin("null")).toBeNull();
    expect(normalizeCredentialOrigin("")).toBeNull();
  });

  test("domain-separated salt and AAD isolate credentials from vaniBank even with identical passphrase and salt", async () => {
    const pass = "correct horse battery staple";
    const salt = generateSalt();
    const iterations = 1_000;

    const credSalt = await deriveCredentialSalt(salt);
    expect(credSalt.byteLength).toBe(32);
    expect(Buffer.from(credSalt).equals(Buffer.from(salt))).toBe(false);

    const bankKey = await deriveVaultKey(pass, salt, iterations);
    const credKey = await deriveCredentialVaultKey(pass, salt, iterations);

    const credData = {
      version: 1 as const,
      credentials: {
        "https://acme.wd5.myworkdayjobs.com": {
          origin: "https://acme.wd5.myworkdayjobs.com",
          username: "applicant.demo@example.invalid",
          password: "synthetic-test-password-123!",
          updatedAt: "2026-12-19T00:00:00.000Z",
        },
      },
    };

    const credEnv = await encryptCredentials(credData, credKey, salt, iterations);
    expect(isEncryptedCredentialEnvelope(credEnv)).toBe(true);
    expect(credEnv.ns).toBe(CREDENTIAL_VAULT_NAMESPACE);
    expect(credEnv.alg).toBe("AES-GCM");
    expect(credEnv.kdf).toBe("PBKDF2-SHA256");

    // Plaintext password/username must not appear in serialized envelope.
    const serialized = JSON.stringify(credEnv);
    expect(serialized).not.toContain("applicant.demo@example.invalid");
    expect(serialized).not.toContain("synthetic-test-password-123!");

    // Decrypting with credential key succeeds.
    const decrypted = await decryptCredentials(credEnv, credKey);
    expect(decrypted).toEqual(credData);

    // Decrypting credential envelope with vaniBank key MUST fail closed.
    await expect(decryptCredentials(credEnv, bankKey)).rejects.toThrow(VaultDecryptionError);

    // Cross-replaying a vaniBank envelope into decryptCredentials MUST fail closed.
    const bankEnv = await encryptBank(emptyBank(), bankKey, salt, iterations);
    await expect(decryptCredentials(bankEnv as unknown as typeof credEnv, bankKey)).rejects.toThrow(VaultDecryptionError);

    // Cross-replaying a credential envelope into decryptBank MUST fail closed.
    await expect(decryptBank(credEnv as unknown as typeof bankEnv, credKey)).rejects.toThrow(VaultDecryptionError);
  });
});

describe("isolated credential store (store.ts)", () => {
  test("stores credentials under vaniCredentials separate from vaniBank, fails closed when locked, and rejects mismatched origins", async () => {
    const local = memArea();
    const session = memSession();
    const store = createStore({ transport: NEVER_NATIVE, local, session, vaultIterations: 1_000 });

    // Uninitialized state fails closed.
    expect(await store.credentialVaultStatus()).toEqual({ initialized: false, locked: true, originCount: 0 });
    await expect(store.getCredentialForOrigin("https://acme.wd5.myworkdayjobs.com")).rejects.toThrow(VaultLockedError);

    // Setup and save credential.
    await store.setupCredentialVault("my-strong-cred-passphrase");
    await store.saveCredential("https://acme.wd5.myworkdayjobs.com", "applicant.demo@example.invalid", "synth-pass-999!");

    // Storage namespace is strictly separate from vaniBank and ciphertext-only.
    expect(local.data["vaniBank"]).toBeUndefined();
    expect(isEncryptedCredentialEnvelope(local.data["vaniCredentials"])).toBe(true);
    expect(JSON.stringify(local.data)).not.toContain("synth-pass-999!");
    expect(JSON.stringify(local.data)).not.toContain("applicant.demo@example.invalid");

    // Session key is cached in session storage under its own key, never in local storage.
    expect(session.data["vaniCredVaultSessionKey"]).toBeDefined();
    expect(session.data["vaniVaultSessionKey"]).toBeUndefined();
    expect(local.data["vaniCredVaultSessionKey"]).toBeUndefined();

    // Exact origin lookup succeeds.
    const found = await store.getCredentialForOrigin("https://acme.wd5.myworkdayjobs.com");
    expect(found?.username).toBe("applicant.demo@example.invalid");
    expect(found?.password).toBe("synth-pass-999!");

    // Mismatched origins (subdomain, scheme, port, wildcard) MUST return null.
    expect(await store.getCredentialForOrigin("https://evil.wd5.myworkdayjobs.com")).toBeNull();
    expect(await store.getCredentialForOrigin("http://acme.wd5.myworkdayjobs.com")).toBeNull();
    expect(await store.getCredentialForOrigin("https://acme.wd5.myworkdayjobs.com:8443")).toBeNull();
    expect(await store.getCredentialForOrigin("https://*.myworkdayjobs.com")).toBeNull();

    // Locking clears session key and fails closed.
    await store.lockCredentialVault();
    expect(session.data["vaniCredVaultSessionKey"]).toBeUndefined();
    expect(await store.credentialVaultStatus()).toEqual({ initialized: true, locked: true, originCount: 0 });
    await expect(store.getCredentialForOrigin("https://acme.wd5.myworkdayjobs.com")).rejects.toThrow(VaultLockedError);

    // Metadata probe never exposes secrets and reports locked:true.
    const probeLocked = await store.hasCredentialForOrigin("https://acme.wd5.myworkdayjobs.com");
    expect(probeLocked).toEqual({
      initialized: true,
      locked: true,
      hasCredential: false,
      origin: "https://acme.wd5.myworkdayjobs.com",
    });

    // Wrong passphrase fails closed.
    await expect(store.unlockCredentialVault("wrong-passphrase")).rejects.toThrow(VaultDecryptionError);

    // Right passphrase unlocks again.
    await store.unlockCredentialVault("my-strong-cred-passphrase");
    const probeUnlocked = await store.hasCredentialForOrigin("https://acme.wd5.myworkdayjobs.com");
    expect(probeUnlocked).toEqual({
      initialized: true,
      locked: false,
      hasCredential: true,
      origin: "https://acme.wd5.myworkdayjobs.com",
    });
  });
});

describe("origin-verified credential messaging (messages.ts)", () => {
  const OWN = "chrome-extension://testext/";

  test("allows credProbe and credGet only from verified top-level or same-origin http(s) frames", () => {
    const topCtx = senderContext({ tab: { id: 1, url: "https://acme.wd5.myworkdayjobs.com/login" }, url: "https://acme.wd5.myworkdayjobs.com/login", frameId: 0 }, OWN);
    expect(verifiedCredentialOrigin(topCtx)).toBe("https://acme.wd5.myworkdayjobs.com");
    expect(checkSender({ type: "credProbe" }, topCtx)).toBeNull();
    expect(checkSender({ type: "credGet" }, topCtx)).toBeNull();

    // Same-origin subframe is allowed.
    const sameOriginSub = senderContext({ tab: { id: 1, url: "https://acme.wd5.myworkdayjobs.com/apply" }, url: "https://acme.wd5.myworkdayjobs.com/auth-frame", frameId: 2 }, OWN);
    expect(verifiedCredentialOrigin(sameOriginSub)).toBe("https://acme.wd5.myworkdayjobs.com");
    expect(checkSender({ type: "credGet" }, sameOriginSub)).toBeNull();
  });

  test("rejects cross-origin iframes and page-supplied origin/host/url overrides", () => {
    const crossOriginSub = senderContext({
      tab: { id: 1, url: "https://careers.acme.com/apply" },
      url: "https://evil-embed.example.net/login",
      frameId: 3,
    }, OWN);
    expect(verifiedCredentialOrigin(crossOriginSub)).toBeNull();
    expect(checkSender({ type: "credGet" }, crossOriginSub)).not.toBeNull();
    expect(checkSender({ type: "credProbe" }, crossOriginSub)).not.toBeNull();

    // Page attempting to spoof origin/host/url on credGet is refused.
    const topCtx = senderContext({ tab: { id: 1, url: "https://acme.wd5.myworkdayjobs.com/login" }, url: "https://acme.wd5.myworkdayjobs.com/login", frameId: 0 }, OWN);
    expect(checkSender({ type: "credGet", origin: "https://other.example.com" } as unknown as { type: "credGet" }, topCtx)).not.toBeNull();
    expect(checkSender({ type: "credGet", host: "other.example.com" } as unknown as { type: "credGet" }, topCtx)).not.toBeNull();

    // Wildcard origins in credSave are rejected by checkToBackground.
    const wildcardSave = checkToBackground({
      type: "credSave",
      origin: "https://*.myworkdayjobs.com",
      username: "user@example.invalid",
      password: "pw",
    });
    expect("error" in wildcardSave).toBe(true);
  });
});
