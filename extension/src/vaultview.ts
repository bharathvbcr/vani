// Which parts of the popup's vault card show for a vault state (popup.ts renderVault). Kept apart from the DOM so
// the rules can be tested without a popup.
import type { VaultStatus } from "./store";

export interface VaultView {
  card: boolean;
  badge: "Not encrypted" | "Locked" | "Unlocked" | "Reset needed";
  legacyBanner: boolean;
  orphanedBanner: boolean;
  passphraseRow: boolean;
  enable: boolean;
  unlock: boolean;
  lock: boolean;
  disable: boolean;
  reset: boolean;
}

/**
 * The card is for answers kept in this browser. Once the Mac app holds the bank, browser-only encryption setup is
 * off, but an encrypted browser copy that still waits to be moved there (migrationPending) keeps the passphrase row
 * and Unlock: the copy moves only after an unlock, and this card has the only Unlock control.
 */
export function vaultView(v: VaultStatus): VaultView {
  const badge = !v.encrypted ? "Not encrypted" : v.locked ? "Locked" : "Unlocked";
  if (v.mode !== "browser") {
    const unlock = v.migrationPending && v.locked;
    return { card: v.migrationPending, badge, legacyBanner: false, orphanedBanner: false, passphraseRow: unlock, enable: false, unlock, lock: false, disable: false, reset: false };
  }
  if (v.orphanedPref) {
    return {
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
    };
  }
  return {
    card: true,
    badge,
    legacyBanner: v.legacyPlaintext && !v.encrypted && !v.osDiskAcknowledged,
    orphanedBanner: false,
    // Enable, Unlock and Disable each read the passphrase, and Disable is offered unlocked too.
    passphraseRow: true,
    enable: !v.encrypted,
    unlock: v.encrypted && v.locked,
    lock: v.encrypted && !v.locked,
    // Turning encryption off needs the passphrase, so it is offered while locked too; reset only while locked.
    disable: v.encrypted,
    reset: v.encrypted && v.locked,
  };
}
