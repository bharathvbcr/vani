import { describe, expect, test } from "bun:test";
import type { VaultStatus } from "../src/store";
import { vaultView } from "../src/vaultview";

const base: VaultStatus = { mode: "browser", migrationPending: false, encrypted: false, locked: false, legacyPlaintext: false, osDiskAcknowledged: false };

describe("vault card visibility", () => {
  test("an encrypted browser copy waiting for the Mac app keeps the passphrase row and Unlock, and nothing else", () => {
    const v = vaultView({ ...base, mode: "mac-app", migrationPending: true, encrypted: true, locked: true });
    expect(v).toMatchObject({ card: true, badge: "Locked", passphraseRow: true, unlock: true, enable: false, lock: false, disable: false, reset: false, legacyBanner: false });
  });

  test("the Mac app's bank with nothing waiting hides the card: browser-only encryption setup is off there", () => {
    expect(vaultView({ ...base, mode: "mac-app" }).card).toBe(false);
    expect(vaultView({ ...base, mode: "mac-app", encrypted: true, locked: true }).card).toBe(false);
  });

  test("a waiting copy that is already unlocked shows the card but offers no setup or unlock", () => {
    const v = vaultView({ ...base, mode: "mac-app", migrationPending: true, encrypted: true, locked: false });
    expect(v).toMatchObject({ card: true, badge: "Unlocked", passphraseRow: false, unlock: false, enable: false, lock: false, disable: false, reset: false });
  });

  test("browser mode keeps its controls: enable when plain, unlock/disable/reset when locked, lock/disable when unlocked", () => {
    expect(vaultView(base)).toMatchObject({ card: true, enable: true, passphraseRow: true, unlock: false, lock: false, disable: false, reset: false });
    expect(vaultView({ ...base, legacyPlaintext: true }).legacyBanner).toBe(true);
    expect(vaultView({ ...base, legacyPlaintext: true, osDiskAcknowledged: true }).legacyBanner).toBe(false);
    expect(vaultView({ ...base, encrypted: true, locked: true })).toMatchObject({ enable: false, unlock: true, lock: false, disable: true, reset: true, passphraseRow: true });
    expect(vaultView({ ...base, encrypted: true, locked: false })).toMatchObject({ enable: false, unlock: false, lock: true, disable: true, reset: false, passphraseRow: true });
  });

  test("orphaned encrypted preference without a bank hides Unlock and surfaces recovery reset", () => {
    const v = vaultView({ ...base, encrypted: true, locked: true, orphanedPref: true });
    expect(v).toEqual({
      card: true,
      badge: "Reset needed",
      legacyBanner: false,
      orphanedBanner: true,
      passphraseRow: false,
      enable: false,
      unlock: false,
      lock: false,
      disable: false,
      reset: true,
    });
  });

  // Disable asks for the current passphrase, and the popup empties the field after an enable or unlock: a Disable
  // shown without the field could only answer "Enter your current passphrase".
  test("every state that offers Disable also shows the passphrase field", () => {
    for (const encrypted of [false, true]) for (const locked of [false, true]) for (const mode of ["browser", "mac-app"] as const) for (const migrationPending of [false, true]) for (const orphanedPref of [false, true]) {
      const v = vaultView({ ...base, mode, encrypted, locked, migrationPending, orphanedPref });
      if (v.disable || v.unlock || v.enable) expect(v.passphraseRow).toBe(true);
    }
  });
});
