#!/bin/bash
# Build, assemble and sign "Vani Apply.app" into macos/build/. Installs nothing.
#   macos/scripts/bundle.sh
#
# Distribution profiles (VANI_DISTRIBUTION):
#   dev    (default) Apple Development cert, --timestamp=none, unsandboxed app + Chrome host.
#   direct Developer ID Application cert, --timestamp, unsandboxed app + Chrome host (for notarized GitHub releases).
#   mas    Apple Distribution cert, --timestamp, -DMAC_APP_STORE, App Sandbox entitlements on app & all helpers,
#          embedded provisioning profiles (VANI_APP_PROVISIONPROFILE, VANI_EXTENSION_PROVISIONPROFILE), no Chrome host.
#
# Parameterization:
#   VANI_TEAM_ID                    Apple Developer Team ID (default: HAUHVD8M37).
#   VANI_SIGN_IDENTITY              Overrides the default signing identity for VANI_DISTRIBUTION.
#   VANI_BUILD_CONFIG               Swift build config (default: release).
#   VANI_BUNDLE_OUT                 Absolute destination folder (default: macos/build).
#   VANI_REUSE_EXTENSION=1          Packs existing extension/dist-* folders instead of rebuilding.
#   VANI_BUILD_INFO_OUT             File path receiving "tessl=1|0|unknown" for scripts/release.sh.
#   VANI_APP_PROVISIONPROFILE       MAS provisioning profile for dev.vbcr.vani.apply.
#   VANI_EXTENSION_PROVISIONPROFILE MAS provisioning profile for dev.vbcr.vani.apply.extension.
#   VANI_ALLOW_UNSIGNED_PROFILES=1  Allow mas dry-runs without provisioning profiles (never for App Store upload).
set -euo pipefail

MACOS="$(cd "$(dirname "$0")/.." && pwd)"
VANI="$(dirname "$MACOS")"
DISTRIBUTION="${VANI_DISTRIBUTION:-dev}"
TEAM_ID="${VANI_TEAM_ID:-HAUHVD8M37}"
CONFIG="${VANI_BUILD_CONFIG:-release}"
OUT="${VANI_BUNDLE_OUT:-$MACOS/build}"

case "$DISTRIBUTION" in
  dev)
    IDENTITY="${VANI_SIGN_IDENTITY:-Apple Development}"
    TIMESTAMP_FLAG="--timestamp=none"
    ;;
  direct)
    IDENTITY="${VANI_SIGN_IDENTITY:-Developer ID Application}"
    TIMESTAMP_FLAG="--timestamp"
    ;;
  mas)
    IDENTITY="${VANI_SIGN_IDENTITY:-Apple Distribution}"
    TIMESTAMP_FLAG="--timestamp"
    ;;
  *)
    echo "bundle.sh: unknown VANI_DISTRIBUTION '$DISTRIBUTION' (expected dev, direct, or mas)" >&2
    exit 1
    ;;
esac

[[ "$TEAM_ID" =~ ^[A-Z0-9]{10}$ ]] || { echo "bundle.sh: invalid VANI_TEAM_ID: $TEAM_ID" >&2; exit 1; }
case "$OUT" in /*) ;; *) echo "VANI_BUNDLE_OUT must be an absolute path: $OUT" >&2; exit 1 ;; esac

if [ "$DISTRIBUTION" = "mas" ] && [ "${VANI_ALLOW_UNSIGNED_PROFILES:-0}" != "1" ]; then
  [ -n "${VANI_APP_PROVISIONPROFILE:-}" ] && [ -f "$VANI_APP_PROVISIONPROFILE" ] \
    || { echo "bundle.sh: mas build requires VANI_APP_PROVISIONPROFILE pointing to a .provisionprofile file" >&2; exit 1; }
  [ -n "${VANI_EXTENSION_PROVISIONPROFILE:-}" ] && [ -f "$VANI_EXTENSION_PROVISIONPROFILE" ] \
    || { echo "bundle.sh: mas build requires VANI_EXTENSION_PROVISIONPROFILE pointing to a .provisionprofile file" >&2; exit 1; }
fi

SWIFT_FLAGS=()
if [ "$DISTRIBUTION" = "mas" ]; then
  SWIFT_FLAGS+=(-Xswiftc -DMAC_APP_STORE)
fi

swift build -c "$CONFIG" --package-path "$MACOS" ${SWIFT_FLAGS[@]+"${SWIFT_FLAGS[@]}"}
BIN="$(swift build -c "$CONFIG" --package-path "$MACOS" ${SWIFT_FLAGS[@]+"${SWIFT_FLAGS[@]}"} --show-bin-path)"
if [ "${VANI_REUSE_EXTENSION:-}" = "1" ]; then
  [ -d "$VANI/extension/dist-safari" ] || { echo "VANI_REUSE_EXTENSION=1 needs extension/dist-safari; run bun run extension/build.ts" >&2; exit 1; }
  if [ "$DISTRIBUTION" != "mas" ]; then
    [ -d "$VANI/extension/dist-chrome" ] || { echo "VANI_REUSE_EXTENSION=1 needs extension/dist-chrome; run bun run extension/build.ts" >&2; exit 1; }
  fi
else
  bun run "$VANI/extension/build.ts"
fi

# Assemble and sign in a staging folder; the previous app is replaced only once
# the new one is complete and verified, so a failed step leaves it working.
FINAL="$OUT/Vani Apply.app"
mkdir -p "$OUT"
STAGE="$(mktemp -d "$OUT/.stage.XXXXXX")"
trap 'rm -rf "$STAGE"' EXIT
APP="$STAGE/Vani Apply.app"
APPEX="$APP/Contents/PlugIns/Vani Apply Extension.appex"
ENT="$STAGE/entitlements"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Helpers" "$APP/Contents/Resources" "$APPEX/Contents/MacOS" "$APPEX/Contents/Resources" "$ENT"

# Render parameterized entitlements and launchd plist in staging without mutating tracked files.
render_team() {
  sed "s/HAUHVD8M37/$TEAM_ID/g" "$1" > "$2"
}
render_team "$MACOS/Support/Extension.entitlements" "$ENT/Extension.entitlements"
render_team "$MACOS/Support/Extension-MAS.entitlements" "$ENT/Extension-MAS.entitlements"
render_team "$MACOS/Support/Group.entitlements" "$ENT/Group.entitlements"
render_team "$MACOS/Support/Group-MAS.entitlements" "$ENT/Group-MAS.entitlements"
cp "$MACOS/Support/Helper-Inherit.entitlements" "$ENT/Helper-Inherit.entitlements"

PLISTBUDDY="${VANI_PLISTBUDDY:-/usr/libexec/PlistBuddy}"

set_plist_string() {
  local plist="$1" key="$2" val="$3"
  "$PLISTBUDDY" -c "Set :$key $val" "$plist" 2>/dev/null \
    || "$PLISTBUDDY" -c "Add :$key string $val" "$plist"
}

cp "$MACOS/Support/App-Info.plist" "$APP/Contents/Info.plist"
set_plist_string "$APP/Contents/Info.plist" "VaniTeamID" "$TEAM_ID"
set_plist_string "$APP/Contents/Info.plist" "VaniDistributionChannel" "$DISTRIBUTION"
printf 'APPL????' > "$APP/Contents/PkgInfo"
cp "$MACOS/Support/AppIcon.icns" "$APP/Contents/Resources/AppIcon.icns"
cp "$BIN/VaniApply" "$APP/Contents/MacOS/VaniApply"
# The on-device (Apple Intelligence) decision helper; vani (internal/decide/fmbackend) runs it per form field.
cp "$BIN/vani-fm" "$APP/Contents/MacOS/vani-fm"
if [ "$DISTRIBUTION" != "mas" ]; then
  cp "$BIN/vani-apply-host" "$APP/Contents/Helpers/vani-apply-host"
fi
# The login-item agent (SMAppService) that runs vani jobs for Safari (and Chrome on direct builds).
cp "$BIN/vani-apply-agent" "$APP/Contents/Helpers/vani-apply-agent"
mkdir -p "$APP/Contents/Library/LaunchAgents"
render_team "$MACOS/Support/LaunchAgents/dev.vbcr.vani.apply.agent.plist" \
  "$APP/Contents/Library/LaunchAgents/dev.vbcr.vani.apply.agent.plist"
# The opt-in login item that keeps `vani daemon` running (Pipeline > Run on schedule).
cp "$BIN/vani-schedule-agent" "$APP/Contents/Helpers/vani-schedule-agent"
cp "$MACOS/Support/LaunchAgents/dev.vbcr.vani.schedule.agent.plist" "$APP/Contents/Library/LaunchAgents/"

# Vani's Go CLI, for `vani draft` (Claude answer drafts) from the app and helpers.
if [ -n "${VANI_CLI_BINARY:-}" ]; then
  [ -x "$VANI_CLI_BINARY" ] || { echo "VANI_CLI_BINARY is not an executable: $VANI_CLI_BINARY" >&2; exit 1; }
  cp "$VANI_CLI_BINARY" "$APP/Contents/Helpers/vani"
  [ -z "${VANI_BUILD_INFO_OUT:-}" ] || echo "tessl=unknown" > "$VANI_BUILD_INFO_OUT"
else
  TESSL_GO_DIR="$VANI/../../research/tessl/go"
  if [ -z "${TESSL_ARCHIVE:-}" ] && [ "$(uname -s)/$(uname -m)" = "Darwin/arm64" ] && [ ! -f "$TESSL_GO_DIR/engine/target/release/libgusset.a" ] && [ -f "$TESSL_GO_DIR/Makefile" ]; then
    make -C "$TESSL_GO_DIR" engine
  fi
  TESSL_ARCHIVE="${TESSL_ARCHIVE:-$TESSL_GO_DIR/engine/target/release/libgusset.a}"
  GO_TAGS=""
  TESSL_BUILT=0
  TESSL_CFLAGS=""
  if [ "$(uname -s)/$(uname -m)" = "Darwin/arm64" ] && [ -f "$TESSL_ARCHIVE" ]; then
    GO_TAGS="tessl"
    TESSL_BUILT=1
    TESSL_SHA="$(shasum -a 256 "$TESSL_ARCHIVE" | cut -c1-16)"
    TESSL_CFLAGS="-DTESSL_ENGINE_SHA=${TESSL_SHA}"
  else
    echo "bundle.sh: building vani without -tags tessl (no Apple silicon or no $TESSL_ARCHIVE): semantic matching will report \"not run\"" >&2
  fi
  [ -z "${VANI_BUILD_INFO_OUT:-}" ] || echo "tessl=$TESSL_BUILT" > "$VANI_BUILD_INFO_OUT"
  GO_LDFLAGS="-X github.com/bharathvbcr/Vani/internal/config.teamID=$TEAM_ID"
  if [ -n "${VANI_VERSION:-}" ]; then
    GO_LDFLAGS="-X main.version=$VANI_VERSION $GO_LDFLAGS"
  fi
  CGO_CFLAGS="${TESSL_CFLAGS:+$TESSL_CFLAGS }${CGO_CFLAGS:-}" go -C "$VANI" build ${GO_TAGS:+-tags "$GO_TAGS"} -ldflags "$GO_LDFLAGS" -trimpath -o "$APP/Contents/Helpers/vani" ./cmd/vani
fi

cp "$MACOS/Support/Extension-Info.plist" "$APPEX/Contents/Info.plist"
set_plist_string "$APPEX/Contents/Info.plist" "VaniTeamID" "$TEAM_ID"
set_plist_string "$APPEX/Contents/Info.plist" "VaniDistributionChannel" "$DISTRIBUTION"
cp "$BIN/VaniApplyExtension" "$APPEX/Contents/MacOS/VaniApplyExtension"
cp -R "$VANI/extension/dist-safari/." "$APPEX/Contents/Resources/"

if [ "$DISTRIBUTION" = "mas" ]; then
  if [ -n "${VANI_APP_PROVISIONPROFILE:-}" ] && [ -f "$VANI_APP_PROVISIONPROFILE" ]; then
    cp "$VANI_APP_PROVISIONPROFILE" "$APP/Contents/embedded.provisionprofile"
  fi
  if [ -n "${VANI_EXTENSION_PROVISIONPROFILE:-}" ] && [ -f "$VANI_EXTENSION_PROVISIONPROFILE" ]; then
    cp "$VANI_EXTENSION_PROVISIONPROFILE" "$APPEX/Contents/embedded.provisionprofile"
  fi
else
  # The unpacked Chrome extension, for "Load unpacked" (Browsers > Show Extension Folder).
  cp -R "$VANI/extension/dist-chrome" "$APP/Contents/Resources/chrome-extension"
fi
# Stage and verify LICENSE and NOTICE across the app, the Safari appex and (outside mas, which ships no
# Chrome extension) the embedded Chrome extension, before codesigning so the signature seals them.
if [ "$DISTRIBUTION" = "mas" ]; then
  "$VANI/scripts/compliance.sh" stage macos_app_mas "$APP"
else
  "$VANI/scripts/compliance.sh" stage macos_app "$APP"
fi

sign() { codesign --force --options runtime "$TIMESTAMP_FLAG" --sign "$IDENTITY" "$@"; }

if [ "$DISTRIBUTION" = "mas" ]; then
  sign --entitlements "$ENT/Extension-MAS.entitlements" "$APPEX"
  sign --entitlements "$ENT/Group-MAS.entitlements" --identifier dev.vbcr.vani.apply.agent "$APP/Contents/Helpers/vani-apply-agent"
  sign --entitlements "$ENT/Group-MAS.entitlements" --identifier dev.vbcr.vani.schedule.agent "$APP/Contents/Helpers/vani-schedule-agent"
  sign --entitlements "$ENT/Helper-Inherit.entitlements" --identifier dev.vbcr.vani.cli "$APP/Contents/Helpers/vani"
  sign --entitlements "$ENT/Helper-Inherit.entitlements" --identifier dev.vbcr.vani.fm "$APP/Contents/MacOS/vani-fm"
  sign --entitlements "$ENT/Group-MAS.entitlements" "$APP"
else
  sign --entitlements "$ENT/Extension.entitlements" "$APPEX"
  sign --entitlements "$ENT/Group.entitlements" --identifier dev.vbcr.vani.apply.host "$APP/Contents/Helpers/vani-apply-host"
  sign --entitlements "$ENT/Group.entitlements" --identifier dev.vbcr.vani.apply.agent "$APP/Contents/Helpers/vani-apply-agent"
  sign --entitlements "$ENT/Group.entitlements" --identifier dev.vbcr.vani.schedule.agent "$APP/Contents/Helpers/vani-schedule-agent"
  sign --identifier dev.vbcr.vani.cli "$APP/Contents/Helpers/vani"
  sign --identifier dev.vbcr.vani.fm "$APP/Contents/MacOS/vani-fm"
  sign --entitlements "$ENT/Group.entitlements" "$APP"
fi

codesign --verify --deep --strict "$APP"

# keychain-access-groups is a restricted entitlement: without a provisioning profile that grants it, macOS
# kills the program at launch although codesign --verify passes. Only mas embeds profiles.
if [ "$DISTRIBUTION" = "mas" ]; then
  for target in "$APP" "$APPEX"; do
    ent_out="$(codesign -d --entitlements :- "$target" 2>/dev/null || true)"
    if ! printf '%s\n' "$ent_out" | grep -q 'keychain-access-groups'; then
      echo "bundle.sh: missing keychain-access-groups entitlement on $target" >&2
      exit 1
    fi
  done
else
  for target in "$APP" "$APPEX" "$APP"/Contents/Helpers/* "$APP/Contents/MacOS/vani-fm"; do
    ent_out="$(codesign -d --entitlements :- "$target" 2>/dev/null || true)"
    if printf '%s\n' "$ent_out" | grep -q 'keychain-access-groups'; then
      echo "bundle.sh: $target carries keychain-access-groups with no provisioning profile: macOS would refuse to launch it" >&2
      exit 1
    fi
  done
  # Prove macOS launches a program signed as the app is: a copy of the one-shot helper with the app's
  # entitlements. Its own exit status is not judged, only a kill by signal (128 and up).
  PROBE="$STAGE/launch-probe"
  cp "$BIN/vani-fm" "$PROBE"
  sign --entitlements "$ENT/Group.entitlements" --identifier dev.vbcr.vani.launchprobe "$PROBE"
  probe_rc=0
  "$PROBE" < /dev/null > /dev/null 2>&1 || probe_rc=$?
  rm -f "$PROBE"
  if [ "$probe_rc" -ge 126 ]; then
    echo "bundle.sh: macOS did not launch a program signed with the app's entitlements (status $probe_rc)" >&2
    exit 1
  fi
fi

if [ "$DISTRIBUTION" = "mas" ]; then
  for target in \
    "$APP" \
    "$APPEX" \
    "$APP/Contents/Helpers/vani-apply-agent" \
    "$APP/Contents/Helpers/vani-schedule-agent" \
    "$APP/Contents/Helpers/vani" \
    "$APP/Contents/MacOS/vani-fm"
  do
    ent_out="$(codesign -d --entitlements :- "$target" 2>/dev/null || true)"
    if ! printf '%s\n' "$ent_out" | grep -q 'com.apple.security.app-sandbox'; then
      echo "bundle.sh: mas build missing com.apple.security.app-sandbox entitlement on $target" >&2
      exit 1
    fi
  done
fi

# vani finds the on-device helper as ../MacOS/vani-fm from the folder it runs in
# (internal/decide/fmbackend): refuse a bundle where that path is not an executable file.
[ -f "$APP/Contents/Helpers/../MacOS/vani-fm" ] && [ -x "$APP/Contents/Helpers/../MacOS/vani-fm" ] || { echo "bundle.sh: vani-fm is not at Contents/MacOS/vani-fm" >&2; exit 1; }
rm -rf "$FINAL"
mv "$APP" "$FINAL"
echo "built and signed ($DISTRIBUTION, team $TEAM_ID): $FINAL"
