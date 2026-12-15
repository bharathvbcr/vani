import { describe, expect, test } from "bun:test";
import { type Answer, type Bank, emptyBank } from "../src/types";
import {
  VaultDecryptionError,
  VaultLockedError,
  decryptBank,
  deriveVaultKey,
  encryptBank,
  generateSalt,
  isEncryptedBankEnvelope,
} from "../src/vault";
import { type LocalArea, type SessionArea, type Transport, createStore } from "../src/store";
import { checkToBackground } from "../src/messages";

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
    updatedAt: "2026-12-14T00:00:00Z",
    review: false,
  };
}

function bankOf(...as: Answer[]): Bank {
  const b = emptyBank();
  for (const a of as) b.answers[a.key] = a;
  return b;
}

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

const downTransport: Transport = async () => {
  throw new Error("Specified native messaging host not found.");
};

describe("vault Web Crypto AES-GCM primitives", () => {
  test("encryptBank and decryptBank round-trip with PBKDF2-SHA256 and unique IVs", async () => {
    const bank = bankOf(answer("city", "San Francisco"), answer("salary", "185000"));
    const salt = generateSalt();
    const key = await deriveVaultKey("correct-horse-battery-staple", salt, 2_000);

    const env1 = await encryptBank(bank, key, salt, 2_000);
    const env2 = await encryptBank(bank, key, salt, 2_000);

    expect(isEncryptedBankEnvelope(env1)).toBe(true);
    expect(env1.v).toBe(1);
    expect(env1.alg).toBe("AES-GCM");
    expect(env1.kdf).toBe("PBKDF2-SHA256");
    expect(env1.iterations).toBe(2_000);
    expect(env1.iv).not.toBe(env2.iv);
    expect(JSON.stringify(env1)).not.toContain("San Francisco");
    expect(JSON.stringify(env1)).not.toContain("185000");

    const decrypted = await decryptBank(env1, key);
    expect(decrypted.answers.city?.value).toEqual(["San Francisco"]);
    expect(decrypted.answers.salary?.value).toEqual(["185000"]);
  });

  test("wrong passphrase and tampered ciphertext are rejected with VaultDecryptionError", async () => {
    const bank = bankOf(answer("city", "Seattle"));
    const salt = generateSalt();
    const rightKey = await deriveVaultKey("right-passphrase-123", salt, 2_000);
    const wrongKey = await deriveVaultKey("wrong-passphrase-999", salt, 2_000);

    const env = await encryptBank(bank, rightKey, salt, 2_000);
    await expect(decryptBank(env, wrongKey)).rejects.toBeInstanceOf(VaultDecryptionError);

    const tampered = { ...env, ct: env.ct.slice(0, -2) + (env.ct.endsWith("AA") ? "BB" : "AA") };
    await expect(decryptBank(tampered, rightKey)).rejects.toBeInstanceOf(VaultDecryptionError);
  });
});

describe("store browser-only encrypted vault lifecycle & migration", () => {
  test("legacy plaintext bank loads seamlessly, migrates to encrypted vault, survives worker restart via session key, locks, rejects wrong passphrase, unlocks, and disables cleanly", async () => {
    const local = new MemoryLocal();
    const session = new MemorySession();

    // Seed legacy plaintext vaniBank
    local.data.vaniBank = bankOf(answer("school", "Stanford University"));

    const store1 = createStore({ transport: downTransport, local, session, vaultIterations: 2_000 });
    const before = await store1.vaultStatus();
    expect(before.mode).toBe("browser");
    expect(before.encrypted).toBe(false);
    expect(before.legacyPlaintext).toBe(true);
    expect(before.osDiskAcknowledged).toBe(false);

    // Legacy plaintext reads without data loss
    const loadedLegacy = await store1.loadBank();
    expect(loadedLegacy.answers.school?.value).toEqual(["Stanford University"]);

    // Short passphrase rejected
    await expect(store1.enableVault("short")).rejects.toThrow(/at least 8 characters/);

    // Enable encryption: migrates plaintext in place to AES-GCM envelope
    await store1.enableVault("strong-vault-passphrase");

    expect(isEncryptedBankEnvelope(local.data.vaniBank)).toBe(true);
    expect(JSON.stringify(local.data.vaniBank)).not.toContain("Stanford University");
    // Session key is cached ONLY in chrome.storage.session, never in chrome.storage.local
    expect(session.data.vaniVaultSessionKey).toBeDefined();
    expect(local.data.vaniVaultSessionKey).toBeUndefined();

    // Write another answer while unlocked -> still stored encrypted
    await store1.updateBank(b => ({
      ...b,
      answers: { ...b.answers, degree: answer("degree", "Master of Science") },
    }));
    expect(isEncryptedBankEnvelope(local.data.vaniBank)).toBe(true);
    expect(JSON.stringify(local.data.vaniBank)).not.toContain("Master of Science");

    // Simulate MV3 service worker restart: new store instance with same local + session areas
    const store2 = createStore({ transport: downTransport, local, session, vaultIterations: 2_000 });
    const status2 = await store2.vaultStatus();
    expect(status2.encrypted).toBe(true);
    expect(status2.locked).toBe(false);
    const loadedAfterRestart = await store2.loadBank();
    expect(loadedAfterRestart.answers.school?.value).toEqual(["Stanford University"]);
    expect(loadedAfterRestart.answers.degree?.value).toEqual(["Master of Science"]);

    // Lock vault -> clears session key and refuses reads with VaultLockedError
    await store2.lockVault();
    expect(session.data.vaniVaultSessionKey).toBeUndefined();
    const lockedStatus = await store2.vaultStatus();
    expect(lockedStatus.encrypted).toBe(true);
    expect(lockedStatus.locked).toBe(true);
    await expect(store2.loadBank()).rejects.toBeInstanceOf(VaultLockedError);

    // Wrong passphrase rejected and stays locked
    await expect(store2.unlockVault("incorrect-passphrase")).rejects.toBeInstanceOf(VaultDecryptionError);
    expect((await store2.vaultStatus()).locked).toBe(true);

    // Correct passphrase unlocks and restores data
    await store2.unlockVault("strong-vault-passphrase");
    expect((await store2.vaultStatus()).locked).toBe(false);
    const unlockedBank = await store2.loadBank();
    expect(unlockedBank.answers.degree?.value).toEqual(["Master of Science"]);

    // Disable encryption restores plaintext without data loss
    await store2.disableVault("strong-vault-passphrase");
    expect(isEncryptedBankEnvelope(local.data.vaniBank)).toBe(false);
    expect(session.data.vaniVaultSessionKey).toBeUndefined();
    const plainAfterDisable = await store2.loadBank();
    expect(plainAfterDisable.answers.school?.value).toEqual(["Stanford University"]);
    expect(plainAfterDisable.answers.degree?.value).toEqual(["Master of Science"]);
    expect((await store2.vaultStatus()).osDiskAcknowledged).toBe(true);
  });

  test("reset refuses a plaintext bank: forgot-passphrase never deletes readable answers", async () => {
    const local = new MemoryLocal();
    const session = new MemorySession();
    local.data.vaniBank = bankOf(answer("city", "Boston"));
    const store = createStore({ transport: downTransport, local, session, vaultIterations: 2_000 });
    await expect(store.resetEncryptedVault()).rejects.toBeInstanceOf(VaultDecryptionError);
    expect((await store.loadBank()).answers.city?.value).toEqual(["Boston"]);
  });

  test("enable refuses while the Mac app holds the bank", async () => {
    const local = new MemoryLocal();
    const session = new MemorySession();
    const macTransport: Transport = async msg => {
      const m = msg as Record<string, unknown>;
      if (m.op === "ping") return { ok: true, protocol: 1, rev: 0 };
      if (m.op === "get") return { rev: 0, bank: emptyBank() };
      return { ok: true };
    };
    const store = createStore({ transport: macTransport, local, session, vaultIterations: 2_000 });
    await expect(store.enableVault("strong-vault-passphrase")).rejects.toThrow(/only when answers are stored in this browser/);
    expect(local.data.vaniBank).toBeUndefined();
    expect(local.data.vaniVaultPref).toBeUndefined();
  });

  test("passphrase-loss recovery path resets locked vault safely", async () => {
    const local = new MemoryLocal();
    const session = new MemorySession();
    local.data.vaniBank = bankOf(answer("city", "Boston"));

    const store = createStore({ transport: downTransport, local, session, vaultIterations: 2_000 });
    await store.enableVault("forgotten-passphrase");
    await store.lockVault();
    await expect(store.loadBank()).rejects.toBeInstanceOf(VaultLockedError);

    await store.resetEncryptedVault();
    const status = await store.vaultStatus();
    expect(status.encrypted).toBe(false);
    expect(status.locked).toBe(false);
    expect(Object.keys((await store.loadBank()).answers)).toEqual([]);
  });

  test("Mac app migration decrypts unlocked browser vault and leaves locked vault safely in place", async () => {
    const local = new MemoryLocal();
    const session = new MemorySession();
    local.data.vaniBank = bankOf(answer("city", "Austin"));

    const browserStore = createStore({ transport: downTransport, local, session, vaultIterations: 2_000 });
    await browserStore.enableVault("mac-migrate-pass");
    await browserStore.lockVault();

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

    // While locked: Mac app connects, leaves encrypted browser copy intact, records migrationNote
    const lockedMacStore = createStore({ transport: macTransport, local, session, vaultIterations: 2_000 });
    expect(await lockedMacStore.storageMode()).toBe("mac-app");
    expect(lockedMacStore.migrationNote()).toContain("encrypted and locked");
    expect(isEncryptedBankEnvelope(local.data.vaniBank)).toBe(true);

    // After unlocking: next Mac app contact decrypts, merges into Mac app, and cleans browser copy
    await lockedMacStore.unlockVault("mac-migrate-pass");
    await lockedMacStore.loadBank({ fresh: true });
    expect(hostBank.answers.city?.value).toEqual(["Austin"]);
    expect(local.data.vaniBank).toBeUndefined();
    expect(session.data.vaniVaultSessionKey).toBeUndefined();
  });

  test("vaultStatus says an encrypted browser copy awaits migration while the Mac app holds the bank, until it moves", async () => {
    const local = new MemoryLocal();
    const session = new MemorySession();
    local.data.vaniBank = bankOf(answer("city", "Austin"));
    const browserStore = createStore({ transport: downTransport, local, session, vaultIterations: 2_000 });
    expect((await browserStore.vaultStatus()).migrationPending).toBe(false);
    await browserStore.enableVault("pending-migrate-pass");
    await browserStore.lockVault();

    let hostBank = emptyBank();
    let hostRev = 0;
    const macTransport: Transport = async msg => {
      const m = msg as Record<string, unknown>;
      if (m.op === "ping") return { ok: true, protocol: 1, rev: hostRev };
      if (m.op === "get") return { rev: hostRev, bank: hostBank };
      if (m.op === "put") { hostRev++; hostBank = m.bank as Bank; return { rev: hostRev, droppedSecret: 0 }; }
      return { ok: true };
    };
    const macStore = createStore({ transport: macTransport, local, session, vaultIterations: 2_000 });
    expect(await macStore.vaultStatus()).toMatchObject({ mode: "mac-app", migrationPending: true, encrypted: true, locked: true });
    await macStore.unlockVault("pending-migrate-pass");
    await macStore.loadBank({ fresh: true });
    expect(await macStore.vaultStatus()).toMatchObject({ mode: "mac-app", migrationPending: false });
  });
});

/** A session area whose remove fails while `failRemove` is set (a browser that will not drop the record). */
class StuckSession extends MemorySession {
  failRemove = false;
  override async remove(key: string): Promise<void> {
    if (this.failRemove) throw new Error("session remove failed");
    await super.remove(key);
  }
}

describe("store: a lock that cannot remove the session key", () => {
  test("rejects, and the leftover record unlocks nothing in this worker or a later one until a new unlock", async () => {
    const local = new MemoryLocal();
    const session = new StuckSession();
    local.data.vaniBank = bankOf(answer("city", "Lyon"));
    const store = createStore({ transport: downTransport, local, session, vaultIterations: 2_000 });
    await store.enableVault("stuck-session-pass");
    expect((await store.vaultStatus()).locked).toBe(false);

    session.failRemove = true;
    await expect(store.lockVault()).rejects.toThrow(/could not be removed.*session remove failed/);
    expect(session.data.vaniVaultSessionKey).toBeDefined(); // the record is still there...
    expect((await store.vaultStatus()).locked).toBe(true); // ...and is not used again
    await expect(store.loadBank()).rejects.toBeInstanceOf(VaultLockedError);

    // A restarted worker reads the same storage: the revocation marker keeps the record from unlocking.
    const restarted = createStore({ transport: downTransport, local, session, vaultIterations: 2_000 });
    expect((await restarted.vaultStatus()).locked).toBe(true);
    await expect(restarted.loadBank()).rejects.toBeInstanceOf(VaultLockedError);

    // Lock again once the browser cooperates: the record is removed.
    session.failRemove = false;
    await restarted.lockVault();
    expect(session.data.vaniVaultSessionKey).toBeUndefined();

    // A new unlock lifts the revocation, and a later worker restores that key again.
    await restarted.unlockVault("stuck-session-pass");
    expect(local.data.vaniVaultKeyRevoked).toBeUndefined();
    const later = createStore({ transport: downTransport, local, session, vaultIterations: 2_000 });
    expect((await later.vaultStatus()).locked).toBe(false);
    expect((await later.loadBank()).answers.city?.value).toEqual(["Lyon"]);
  });

  test("disable still succeeds and revokes the key when the session record cannot be removed", async () => {
    const local = new MemoryLocal();
    const session = new StuckSession();
    local.data.vaniBank = bankOf(answer("city", "Oslo"));
    const store = createStore({ transport: downTransport, local, session, vaultIterations: 2_000 });
    await store.enableVault("stuck-disable-pass");
    session.failRemove = true;
    await store.disableVault("stuck-disable-pass");
    expect(isEncryptedBankEnvelope(local.data.vaniBank)).toBe(false);
    expect(local.data.vaniVaultKeyRevoked).toBe(true);
    const restarted = createStore({ transport: downTransport, local, session, vaultIterations: 2_000 });
    expect((await restarted.loadBank()).answers.city?.value).toEqual(["Oslo"]);
    expect(await restarted.vaultStatus()).toMatchObject({ encrypted: false, locked: false });
  });
});

describe("store: browser vault size and quota", () => {
  test("enable checks the build's effective local limit, not only MAX_BANK_BYTES", async () => {
    const local = new MemoryLocal();
    const session = new MemorySession();
    local.data.vaniBank = bankOf(answer("big", "x".repeat(3_000)));
    const store = createStore({ transport: downTransport, local, session, vaultIterations: 2_000, maxLocalBytes: 2_000 });
    await expect(store.enableVault("size-limit-pass")).rejects.toThrow(/over the 2 KB limit/);
    expect(isEncryptedBankEnvelope(local.data.vaniBank)).toBe(false);
    expect(local.data.vaniVaultPref).toBeUndefined();
  });

  test("a quota refusal while encrypting is reported as the browser's quota, with its reason, not as a size over the limit", async () => {
    const local = new MemoryLocal();
    const session = new MemorySession();
    local.data.vaniBank = bankOf(answer("city", "Rome"));
    local.set = async () => { throw new Error("QUOTA_BYTES quota exceeded"); };
    const store = createStore({ transport: downTransport, local, session, vaultIterations: 2_000, maxLocalBytes: 10_000_000 });
    const err = await store.enableVault("quota-pass").then(() => null, (e: unknown) => e as Error);
    expect(err?.message).toMatch(/storage quota is used up.*QUOTA_BYTES quota exceeded/);
    expect(err?.message).not.toMatch(/KB limit/);
  });
});


/** A session area whose next get of the key record is held after it has read: a status read that has the record in hand. */
class HeldSession extends MemorySession {
  private release: (() => void) | null = null;
  private entered: (() => void) | null = null;
  armed = false;
  readonly enteredP: Promise<void>;
  constructor() {
    super();
    this.enteredP = new Promise(r => { this.entered = r; });
  }
  override async get(key: string): Promise<Record<string, unknown>> {
    const out = await super.get(key);
    if (this.armed && key === "vaniVaultSessionKey") {
      this.armed = false;
      const gate = new Promise<void>(r => { this.release = r; });
      this.entered?.();
      await gate;
    }
    return out;
  }
  go(): void { this.release?.(); }
}

describe("store: a lock that lands while a status read restores the session key", () => {
  test("the read that started before the lock does not make the cleared key active again", async () => {
    const local = new MemoryLocal();
    const session = new HeldSession();
    local.data.vaniBank = bankOf(answer("city", "Lisbon"));
    const first = createStore({ transport: downTransport, local, session, vaultIterations: 2_000 });
    await first.enableVault("race-lock-passphrase");
    expect(session.data.vaniVaultSessionKey).toBeDefined();

    // A restarted worker: no key in memory, the session record still there.
    const store = createStore({ transport: downTransport, local, session, vaultIterations: 2_000 });
    session.armed = true;
    const status = store.vaultStatus();
    await session.enteredP; // the status read holds the record and is about to import it
    await store.lockVault();
    expect(session.data.vaniVaultSessionKey).toBeUndefined();
    session.go();
    await status;

    await expect(store.loadBank()).rejects.toBeInstanceOf(VaultLockedError);
    expect((await store.vaultStatus()).locked).toBe(true);
    // An unlock after the lock still works.
    await store.unlockVault("race-lock-passphrase");
    expect((await store.loadBank()).answers.city?.value).toEqual(["Lisbon"]);
  });
});

describe("store: forgot-passphrase reset that stopped halfway", () => {
  test("a reset whose preference removal failed after the ciphertext went can be retried to the end", async () => {
    const local = new MemoryLocal();
    const session = new MemorySession();
    local.data.vaniBank = bankOf(answer("city", "Oslo"));
    const store = createStore({ transport: downTransport, local, session, vaultIterations: 2_000 });
    await store.enableVault("half-reset-passphrase");
    await store.lockVault();

    const remove = local.remove.bind(local);
    let failPref = true;
    local.remove = async (key: string) => {
      if (failPref && key === "vaniVaultPref") throw new Error("storage remove failed");
      await remove(key);
    };
    await expect(store.resetEncryptedVault()).rejects.toThrow(/storage remove failed/);
    expect(local.data.vaniBank).toBeUndefined(); // the ciphertext is gone...
    expect(local.data.vaniVaultPref).toBe("encrypted"); // ...and the preference still says encrypted
    const orphaned = await store.vaultStatus();
    expect(orphaned.encrypted).toBe(true);
    expect(orphaned.locked).toBe(true);
    expect(orphaned.orphanedPref).toBe(true);

    failPref = false;
    await store.resetEncryptedVault();
    expect(local.data.vaniVaultPref).toBeUndefined();
    const after = await store.vaultStatus();
    expect(after.encrypted).toBe(false);
    expect(after.orphanedPref).toBe(false);
    await store.replaceBank(bankOf(answer("city", "Bergen")));
    expect((await store.loadBank()).answers.city?.value).toEqual(["Bergen"]);
  });

  test("the retry path still refuses a plaintext bank, and a store with nothing encrypted has nothing to reset", async () => {
    const local = new MemoryLocal();
    local.data.vaniBank = bankOf(answer("city", "Boston"));
    local.data.vaniVaultPref = "encrypted"; // a stray preference beside readable answers
    const store = createStore({ transport: downTransport, local, session: new MemorySession(), vaultIterations: 2_000 });
    await expect(store.resetEncryptedVault()).rejects.toBeInstanceOf(VaultDecryptionError);
    expect(local.data.vaniBank).toBeDefined();

    const empty = new MemoryLocal();
    const bare = createStore({ transport: downTransport, local: empty, session: new MemorySession(), vaultIterations: 2_000 });
    await expect(bare.resetEncryptedVault()).rejects.toBeInstanceOf(VaultDecryptionError);
  });
});

describe("store: an orphan-only reset re-checks the orphan state when it commits", () => {
  test("a bank saved after the orphan prompt opened is never deleted by the setting-only reset", async () => {
    const local = new MemoryLocal();
    const session = new MemorySession();
    local.data.vaniBank = bankOf(answer("city", "Oslo"));
    const store = createStore({ transport: downTransport, local, session, vaultIterations: 2_000 });
    await store.enableVault("orphan-race-passphrase");
    const envelope = structuredClone(local.data.vaniBank);
    // An earlier reset that left the preference: the popup reads the orphan state and opens the setting-only prompt.
    delete local.data.vaniBank;
    expect((await store.vaultStatus()).orphanedPref).toBe(true);
    // Another view saves encrypted answers while the prompt is open.
    local.data.vaniBank = envelope;
    await expect(store.resetEncryptedVault({ orphanOnly: true })).rejects.toBeInstanceOf(VaultDecryptionError);
    expect(isEncryptedBankEnvelope(local.data.vaniBank)).toBe(true);
    expect(local.data.vaniVaultPref).toBe("encrypted");
    expect((await store.vaultStatus()).orphanedPref).toBe(false);
    // The answers are still readable with the key that saved them.
    expect((await store.loadBank()).answers.city?.value).toEqual(["Oslo"]);
  });

  test("a still-orphaned preference is cleared by the orphan-only reset; the full reset still deletes ciphertext", async () => {
    const local = new MemoryLocal();
    local.data.vaniVaultPref = "encrypted";
    const store = createStore({ transport: downTransport, local, session: new MemorySession(), vaultIterations: 2_000 });
    await store.resetEncryptedVault({ orphanOnly: true });
    expect(local.data.vaniVaultPref).toBeUndefined();
    expect((await store.vaultStatus()).orphanedPref).toBe(false);

    const local2 = new MemoryLocal();
    local2.data.vaniBank = bankOf(answer("city", "Lima"));
    const store2 = createStore({ transport: downTransport, local: local2, session: new MemorySession(), vaultIterations: 2_000 });
    await store2.enableVault("full-reset-passphrase");
    await store2.resetEncryptedVault();
    expect(local2.data.vaniBank).toBeUndefined();
  });
});

describe("vaultReset message: orphanOnly is a boolean or absent", () => {
  test("accepted with orphanOnly true, false or absent; refused with any other value", () => {
    for (const ok of [{ type: "vaultReset" }, { type: "vaultReset", orphanOnly: true }, { type: "vaultReset", orphanOnly: false }]) {
      expect("msg" in checkToBackground(ok)).toBe(true);
    }
    for (const bad of [{ type: "vaultReset", orphanOnly: "true" }, { type: "vaultReset", orphanOnly: 1 }, { type: "vaultReset", orphanOnly: null }]) {
      expect("error" in checkToBackground(bad)).toBe(true);
    }
  });
});
