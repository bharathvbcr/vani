#!/bin/bash
# Build, assemble and sign "Vani Apply Demo.app": the app under its own bundle id, for scripted demos over
# synthetic data. It serves only a demo root (macos/Sources/VaniApplyKit/DemoMode.swift) and installs nothing.
#   macos/scripts/demo-bundle.sh [--debug] [--skip-build] [--jobs N]
#
#   --debug       bundle a debug build (faster to make; default is release)
#   --skip-build  bundle what .build already holds
#   --jobs N      passed to swift build -j
#   VANI_DEMO_OUT       absolute destination folder (default: <repo>/build/demo)
#   VANI_SIGN_IDENTITY  signing identity (default: "-", ad hoc). A real one keeps macOS privacy grants, such as
#                       screen recording, from one build to the next.
#
# Left out on purpose: the App Group entitlement (it would open the owner's answer bank), the Safari extension,
# the login agents and the bundled vani, which a demo takes from its root instead.
set -euo pipefail

MACOS="$(cd "$(dirname "$0")/.." && pwd)"
VANI="$(dirname "$MACOS")"
CONFIG=release
BUILD=1
JOBS=()
OUT="${VANI_DEMO_OUT:-$VANI/build/demo}"
IDENTITY="${VANI_SIGN_IDENTITY:--}"
NAME="Vani Apply Demo"
BUNDLE_ID=dev.vbcr.vani.apply.demo

while [ $# -gt 0 ]; do
  case "$1" in
    --debug) CONFIG=debug ;;
    --skip-build) BUILD=0 ;;
    --jobs) [[ "${2:-}" =~ ^[1-9][0-9]?$ ]] || { echo "demo-bundle.sh: --jobs needs a number" >&2; exit 2; }; JOBS=(-j "$2"); shift ;;
    *) echo "demo-bundle.sh: unknown argument '$1' (expected --debug, --skip-build or --jobs N)" >&2; exit 2 ;;
  esac
  shift
done
case "$OUT" in /*) ;; *) echo "VANI_DEMO_OUT must be an absolute path: $OUT" >&2; exit 1 ;; esac

if [ "$BUILD" = 1 ]; then
  swift build -c "$CONFIG" --package-path "$MACOS" --product VaniApply ${JOBS[@]+"${JOBS[@]}"}
fi
BIN="$(swift build -c "$CONFIG" --package-path "$MACOS" --show-bin-path)"
[ -x "$BIN/VaniApply" ] || { echo "demo-bundle.sh: no $CONFIG build at $BIN/VaniApply; run without --skip-build" >&2; exit 1; }

# Assembled beside the destination and moved in once verified, so a failed step leaves the last bundle working.
mkdir -p "$OUT"
STAGE="$(mktemp -d "$OUT/.stage.XXXXXX")"
trap 'rm -rf "$STAGE"' EXIT
APP="$STAGE/$NAME.app"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"
PLIST="$APP/Contents/Info.plist"
cp "$MACOS/Support/App-Info.plist" "$PLIST"
for pair in "CFBundleIdentifier $BUNDLE_ID" "CFBundleName $NAME" "CFBundleDisplayName $NAME" "CFBundleExecutable VaniApplyDemo"; do
  /usr/libexec/PlistBuddy -c "Set :${pair%% *} ${pair#* }" "$PLIST"
done
printf 'APPL????' > "$APP/Contents/PkgInfo"
cp "$MACOS/Support/AppIcon.icns" "$APP/Contents/Resources/AppIcon.icns"
cp "$VANI/LICENSE" "$APP/Contents/Resources/LICENSE"
cp "$BIN/VaniApply" "$APP/Contents/MacOS/VaniApplyDemo"

codesign --force --timestamp=none --sign "$IDENTITY" --identifier "$BUNDLE_ID" "$APP"
codesign --verify --deep --strict "$APP"
# Read back rather than trusted: an app group here would reach the owner's data.
if ENTITLEMENTS="$(codesign -d --entitlements :- "$APP" 2>/dev/null)" && printf '%s' "$ENTITLEMENTS" | grep -q 'application-groups'; then
  echo "demo-bundle.sh: the demo app carries an App Group entitlement" >&2
  exit 1
fi
[ "$(/usr/libexec/PlistBuddy -c 'Print :CFBundleIdentifier' "$PLIST")" = "$BUNDLE_ID" ] || { echo "demo-bundle.sh: wrong bundle id" >&2; exit 1; }

FINAL="$OUT/$NAME.app"
rm -rf "$FINAL"
mv "$APP" "$FINAL"
echo "built and signed ($CONFIG, identity $IDENTITY): $FINAL"
