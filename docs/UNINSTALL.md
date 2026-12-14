# Uninstalling Vani & Managing Local Data

This guide explains how to export your local Vani data, wipe specific stores, unregister background agents, or completely uninstall Vani from your machine.

## 1. Export Your Data Before Deleting

To create a portable, owner-readable (`0600`) `.tar.gz` backup of all local Vani stores (CLI config, CLI state, profile vault excluding API keys, App Group bank/activity/settings/attachments, browser extension storage snapshot, and `rkb` career knowledge base) with a `manifest.json` and SHA-256 checksums:

```bash
vani data export --out ~/vani-backup.tar.gz
```

- API keys are **excluded by default**. Pass `--include-secrets` only if you explicitly want to include Keychain API keys in the archive.
- You can also export data from **VaniApply.app → Settings → Export All Data…** or **VaniApply.app → Activity → Export Activity…**, or export your answer bank (optionally including contact details from Jarvis) from the browser extension popup's **Settings → Backup & Restore** section.
- To export only the `rkb` career knowledge base:
  ```bash
  rkb data export --out ~/rkb-backup.tar.gz
  ```

## 2. Selective Data Wipe

You can wipe individual stores without uninstalling Vani. All destructive CLI commands require `--yes` (or `--dry-run` to preview what would be deleted):

```bash
# Preview what would be deleted
vani data wipe --scope all --dry-run

# Wipe a specific scope: all | bank | activity | jobs | letters | resumes | keychain | rkb
vani data wipe --scope bank --yes
vani data wipe --scope activity --yes
vani data wipe --scope keychain --yes

# Wipe only rkb
rkb data wipe --dry-run
rkb data wipe --yes
```

In **VaniApply.app**:
- **Settings**: Use **Clear Bank…** to reset the answer bank, **Unregister Agent** to unload the native messaging LaunchAgent, or **Delete All Data…** to run a full data wipe.
- **Activity**: Use **Clear Activity…** to clear recorded fill activity.
- **Job Detail (Tailored resume card)**: Use **Export letter** and **Delete letter** to manage stored cover letters per job.

In the **Browser Extension Popup (Settings → Backup & Restore)**:
- **Clear bank**: Clears the stored answer bank.
- **Reset local storage**: Clears extension `storage.local` and `storage.session` data.
- **Reset Mac app link**: Clears the paired Mac app connection state (`vaniHome`).

## 3. Full Uninstall

### Option A: Using the Vani CLI (recommended)

```bash
# Preview every item that will be removed
vani data uninstall --dry-run

# Remove Vani agents, manifests, Keychain items, App Group, CLI config/state, and UserDefaults
vani data uninstall --yes

# Also remove the local rkb career knowledge base
vani data uninstall --yes --include-rkb
```

### Option B: Standalone Shell Script (works even if the `vani` binary is already gone)

```bash
# Preview
./scripts/uninstall.sh --dry-run

# Uninstall
./scripts/uninstall.sh --yes

# Uninstall including rkb
./scripts/uninstall.sh --yes --include-rkb
```

## 4. What Gets Removed

Both `vani data uninstall` and `scripts/uninstall.sh` remove the following local artifacts:

| Category | Paths / Identifiers |
|---|---|
| **LaunchAgents** | `~/Library/LaunchAgents/dev.vbcr.vani.apply.agent.plist`<br>`~/Library/LaunchAgents/dev.vbcr.vani.schedule.agent.plist`<br>`~/Library/LaunchAgents/dev.vani.daemon.plist` |
| **Native Messaging Hosts** | Only `dev.vbcr.vani_apply.json` inside Chrome, Chromium, Brave, Edge, and Arc `NativeMessagingHosts` directories (unrelated manifests are never touched). |
| **macOS Keychain** | Services: `vani`, `openrouter-api-key`, `subq-api-key`, `gemini-api-key`, `adzuna-api-key`, `himalayas-api-key`. |
| **App Group Container** | `~/Library/Group Containers/HAUHVD8M37.dev.vbcr.vani` (answer bank, activity log, settings, attachments). |
| **CLI Config & State** | `~/.config/vani` (or `$VANI_CONFIG` parent) and `~/.local/state/vani` (or `$VANI_STATE_DIR`). |
| **UserDefaults** | `dev.vbcr.vani.apply`. |
| **rkb (opt-in via `--include-rkb`)** | `~/career/CurriculumVitae` (or `$RKB_CODE_ROOT/career/CurriculumVitae`). |

## 5. Manual Steps (Browser Extensions & App Binary)

Browsers do not allow CLI tools or shell scripts to uninstall extensions automatically. Complete these steps manually:

1. **Chrome / Chromium / Brave / Edge / Arc**:
   - Open `chrome://extensions` (or your browser's Extensions page).
   - Locate **Vani Apply** and click **Remove**.
2. **Safari**:
   - Open **Safari → Settings → Extensions** and uncheck **Vani Apply**.
3. **macOS App & CLI Binaries**:
   - Delete `VaniApply.app` from `/Applications` (or wherever it was installed).
   - Remove the `vani` and `rkb` binaries from your `PATH` (for example, `rm -f "$(which vani)" "$(which rkb)"`).
