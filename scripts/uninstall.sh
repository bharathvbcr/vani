#!/usr/bin/env bash
# Uninstall Vani components and local user data from macOS / Unix systems.
#
# Usage:
#   scripts/uninstall.sh --dry-run [--include-rkb]
#   scripts/uninstall.sh --yes [--include-rkb]
#
# Safe defaults:
# - Refuses to delete anything unless --yes or --dry-run is passed.
# - Only removes Vani's own Chrome/Chromium NativeMessagingHosts manifest
#   (dev.vbcr.vani_apply.json), never touching unrelated manifests.
# - Never prints secret values from Keychain.

set -euo pipefail

DRY_RUN=0
YES=0
INCLUDE_RKB=0

for arg in "$@"; do
  case "$arg" in
    --dry-run)
      DRY_RUN=1
      ;;
    --yes)
      YES=1
      ;;
    --include-rkb)
      INCLUDE_RKB=1
      ;;
    -h|--help)
      cat <<'EOF'
Usage: scripts/uninstall.sh [--dry-run] [--yes] [--include-rkb]

Options:
  --dry-run      List every LaunchAgent, NativeMessagingHost manifest, Keychain
                 entry, UserDefaults domain, and directory that would be removed
                 without deleting anything.
  --yes          Confirm destructive removal of all Vani artifacts.
  --include-rkb  Also remove the local rkb career knowledge-base directory.
  -h, --help     Show this help message.
EOF
      exit 0
      ;;
    *)
      echo "Unknown option: $arg" >&2
      echo "Run with --help for usage." >&2
      exit 2
      ;;
  esac
done

if [[ "$DRY_RUN" -eq 0 && "$YES" -eq 0 ]]; then
  echo "Refusing to uninstall without --yes (pass --dry-run to preview)." >&2
  exit 2
fi

HOME_DIR="${HOME:-}"
if [[ -z "$HOME_DIR" ]]; then
  echo "HOME is not set." >&2
  exit 1
fi

UID_NUM="$(id -u)"
IS_DARWIN=0
if [[ "$(uname -s)" == "Darwin" ]]; then
  IS_DARWIN=1
fi

log_action() {
  local kind="$1"
  local target="$2"
  if [[ "$DRY_RUN" -eq 1 ]]; then
    printf '[dry-run] %-16s %s\n' "$kind" "$target"
  else
    printf '[remove]  %-16s %s\n' "$kind" "$target"
  fi
}

remove_path() {
  local kind="$1"
  local path="$2"
  if [[ -e "$path" || -L "$path" ]]; then
    log_action "$kind" "$path"
    if [[ "$DRY_RUN" -eq 0 ]]; then
      rm -rf -- "$path"
    fi
  fi
}

# 1. Unload and remove Vani LaunchAgents
LAUNCH_AGENTS_DIR="$HOME_DIR/Library/LaunchAgents"
LAUNCH_AGENTS=(
  "dev.vbcr.vani.apply.agent.plist"
  "dev.vbcr.vani.schedule.agent.plist"
  "dev.vani.daemon.plist"
)

for plist in "${LAUNCH_AGENTS[@]}"; do
  plist_path="$LAUNCH_AGENTS_DIR/$plist"
  if [[ -e "$plist_path" || -L "$plist_path" ]]; then
    if [[ "$IS_DARWIN" -eq 1 ]]; then
      log_action "launchctl" "bootout gui/$UID_NUM $plist_path"
      if [[ "$DRY_RUN" -eq 0 ]]; then
        launchctl bootout "gui/$UID_NUM" "$plist_path" 2>/dev/null || true
      fi
    fi
    remove_path "launchagent" "$plist_path"
  fi
done

# 2. Remove ONLY Vani's Chrome/Chromium NativeMessagingHosts manifest
NMH_MANIFEST_NAME="dev.vbcr.vani_apply.json"
NMH_DIRS=(
  "$HOME_DIR/Library/Application Support/Google/Chrome/NativeMessagingHosts"
  "$HOME_DIR/Library/Application Support/Chromium/NativeMessagingHosts"
  "$HOME_DIR/Library/Application Support/BraveSoftware/Brave-Browser/NativeMessagingHosts"
  "$HOME_DIR/Library/Application Support/Microsoft Edge/NativeMessagingHosts"
  "$HOME_DIR/Library/Application Support/Arc/User Data/NativeMessagingHosts"
  "$HOME_DIR/.config/google-chrome/NativeMessagingHosts"
  "$HOME_DIR/.config/chromium/NativeMessagingHosts"
)

for dir in "${NMH_DIRS[@]}"; do
  manifest_path="$dir/$NMH_MANIFEST_NAME"
  if [[ -f "$manifest_path" || -L "$manifest_path" ]]; then
    remove_path "native-host" "$manifest_path"
  fi
done

# 3. Remove Vani Keychain items (macOS only; never prints secret values)
KEYCHAIN_SERVICES=(
  "vani"
  "openrouter-api-key"
  "subq-api-key"
  "gemini-api-key"
  "adzuna-api-key"
  "himalayas-api-key"
)

if [[ "$IS_DARWIN" -eq 1 ]] && command -v security >/dev/null 2>&1; then
  for svc in "${KEYCHAIN_SERVICES[@]}"; do
    if security find-generic-password -s "$svc" >/dev/null 2>&1; then
      log_action "keychain" "service=$svc"
      if [[ "$DRY_RUN" -eq 0 ]]; then
        # Delete all matching entries for this service (e.g. multiple accounts under "vani")
        while security delete-generic-password -s "$svc" >/dev/null 2>&1; do
          :
        done
      fi
    fi
  done
fi

# 4. Remove App Group container (bank, activity, settings, attachments)
APP_GROUP_DIR="${VANI_APPLY_STORE_DIR:-$HOME_DIR/Library/Group Containers/HAUHVD8M37.dev.vbcr.vani}"
remove_path "app-group" "$APP_GROUP_DIR"

# 5. Remove CLI config and state directories
if [[ -n "${VANI_CONFIG:-}" ]]; then
  CLI_CONFIG_DIR="$(dirname "$VANI_CONFIG")"
else
  CLI_CONFIG_DIR="${XDG_CONFIG_HOME:-$HOME_DIR/.config}/vani"
fi
remove_path "cli-config" "$CLI_CONFIG_DIR"

CLI_STATE_DIR="${VANI_STATE_DIR:-${XDG_STATE_HOME:-$HOME_DIR/.local/state}/vani}"
remove_path "cli-state" "$CLI_STATE_DIR"

# 6. Clear UserDefaults domain for VaniApply (macOS only)
if [[ "$IS_DARWIN" -eq 1 ]] && command -v defaults >/dev/null 2>&1; then
  if defaults read dev.vbcr.vani.apply >/dev/null 2>&1; then
    log_action "defaults" "dev.vbcr.vani.apply"
    if [[ "$DRY_RUN" -eq 0 ]]; then
      defaults delete dev.vbcr.vani.apply 2>/dev/null || true
    fi
  fi
fi

# 7. Optional: remove rkb career knowledge-base store
if [[ "$INCLUDE_RKB" -eq 1 ]]; then
  if [[ -n "${RKB_CODE_ROOT:-}" ]]; then
    RKB_DIR="$RKB_CODE_ROOT/career/CurriculumVitae"
  else
    RKB_DIR="$HOME_DIR/career/CurriculumVitae"
  fi
  remove_path "rkb" "$RKB_DIR"
fi

echo ""
if [[ "$DRY_RUN" -eq 1 ]]; then
  echo "Dry-run complete. Re-run with --yes to remove the listed items."
else
  echo "Vani local artifacts have been removed."
fi

cat <<'EOF'

Manual browser extension removal (cannot be automated by CLI/scripts):
  - Chrome / Brave / Edge / Arc:
      Open chrome://extensions, locate "Vani Apply", and click "Remove".
  - Safari:
      Open Safari -> Settings -> Extensions, uncheck "Vani Apply", then delete
      VaniApply.app from /Applications (or wherever it was installed).
EOF
