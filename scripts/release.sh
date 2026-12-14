#!/bin/bash
# Build, sign, notarize/package, and (unless --dry-run) publish a release of Vani.
#   scripts/release.sh vMAJOR.MINOR.PATCH [--channel direct|mas|both] [--dry-run] [--skip-tests] [--allow-no-tessl] [--skip-notarize] [--skip-upload]
#
# Channels (docs/RELEASE.md):
#   direct (default) Developer ID Application signing (--timestamp), xcrun notarytool notarization,
#                    xcrun stapler stapling/validation, and GitHub Release upload (Vani-Apply-vX.Y.Z.zip,
#                    vani-vX.Y.Z-darwin-arm64.zip, SHA256SUMS) on the public bharathvbcr/vani repo.
#   mas              Sandboxed Mac App Store build (VANI_DISTRIBUTION=mas, Apple Distribution),
#                    productbuild --component installer package (Vani-Apply-vX.Y.Z-mas.pkg),
#                    and App Store Connect upload via xcrun altool.
#   both             Builds and publishes both direct (GitHub Release) and mas (App Store Connect)
#                    from a single versioned git tag.
#
# Parameterization & credentials (kept in local keychain or CI secrets, never in git):
#   VANI_TEAM_ID                    Apple Developer Team ID (default: HAUHVD8M37)
#   VANI_DIRECT_SIGN_IDENTITY       Direct signing identity (default: Developer ID Application)
#   VANI_MAS_SIGN_IDENTITY          MAS app signing identity (default: Apple Distribution)
#   VANI_MAS_INSTALLER_IDENTITY     MAS pkg signing identity (default: 3rd Party Mac Developer Installer)
#   VANI_NOTARY_PROFILE             Keychain profile for xcrun notarytool submit --keychain-profile
#   VANI_ASC_KEY_ID                 App Store Connect API key ID (for notarytool & altool)
#   VANI_ASC_ISSUER_ID              App Store Connect API issuer ID (for notarytool & altool)
#   VANI_ASC_KEY_PATH               Path to AuthKey_<KEY_ID>.p8 (for notarytool & altool)
#
# Test seams (tests only; never set them for a real release):
#   VANI_RELEASE_GIT          git executable          (default: git)
#   VANI_RELEASE_GH           gh executable           (default: gh)
#   VANI_RELEASE_XCRUN        xcrun executable        (default: xcrun)
#   VANI_RELEASE_PRODUCTBUILD productbuild executable (default: productbuild)
set -euo pipefail

GIT="${VANI_RELEASE_GIT:-git}"
GH="${VANI_RELEASE_GH:-gh}"
XCRUN="${VANI_RELEASE_XCRUN:-xcrun}"
PRODUCTBUILD="${VANI_RELEASE_PRODUCTBUILD:-productbuild}"
PLISTBUDDY="${VANI_PLISTBUDDY:-/usr/libexec/PlistBuddy}"

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DIST="$ROOT/dist"
PLIST="$ROOT/macos/Support/App-Info.plist"
APP_NAME="Vani Apply.app"
REPO="bharathvbcr/vani"
TEAM_ID="${VANI_TEAM_ID:-HAUHVD8M37}"

die() { echo "release.sh: refusing: $*" >&2; exit 1; }

USAGE="usage: scripts/release.sh vMAJOR.MINOR.PATCH [--channel direct|mas|both] [--dry-run] [--skip-tests] [--allow-no-tessl] [--skip-notarize] [--skip-upload]"

DRY=0
SKIP_TESTS=0
ALLOW_NO_TESSL=0
SKIP_NOTARIZE=0
SKIP_UPLOAD=0
CHANNEL="direct"
VERSION=""

while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) DRY=1 ;;
    --skip-tests) SKIP_TESTS=1 ;;
    --allow-no-tessl) ALLOW_NO_TESSL=1 ;;
    --skip-notarize) SKIP_NOTARIZE=1 ;;
    --skip-upload) SKIP_UPLOAD=1 ;;
    --channel)
      shift
      [ $# -gt 0 ] || die "--channel requires an argument (direct, mas, or both)"
      CHANNEL="$1"
      ;;
    --channel=*)
      CHANNEL="${1#--channel=}"
      ;;
    -*) die "unknown flag $1 ($USAGE)" ;;
    *) [ -z "$VERSION" ] || die "more than one VERSION given"; VERSION="$1" ;;
  esac
  shift
done
[ -n "$VERSION" ] || die "VERSION missing ($USAGE)"

case "$CHANNEL" in
  direct|mas|both) ;;
  *) die "unknown-channel: '$CHANNEL' (expected direct, mas, or both)" ;;
esac

DO_DIRECT=0
DO_MAS=0
[ "$CHANNEL" = "direct" ] || [ "$CHANNEL" = "both" ] && DO_DIRECT=1
[ "$CHANNEL" = "mas" ] || [ "$CHANNEL" = "both" ] && DO_MAS=1

# Preconditions that always refuse, dry run or not.
[[ "$VERSION" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] \
  || die "version-format: '$VERSION' is not vMAJOR.MINOR.PATCH"
PLIST_VERSION="$("$PLISTBUDDY" -c 'Print :CFBundleShortVersionString' "$PLIST" 2>/dev/null)" \
  || die "plist-unreadable: cannot read CFBundleShortVersionString from $PLIST"
[ "v$PLIST_VERSION" = "$VERSION" ] \
  || die "version-mismatch: $VERSION given but CFBundleShortVersionString is $PLIST_VERSION (bump $PLIST first)"
[ -z "${VANI_CLI_BINARY:-}" ] \
  || die "vani-cli-override: VANI_CLI_BINARY is set; a release embeds the stamped vani it builds itself"
[[ "$TEAM_ID" =~ ^[A-Za-z0-9]+$ ]] \
  || die "invalid-team-id: VANI_TEAM_ID='$TEAM_ID'"

# Preconditions on git state: refuse for a real release, report in a dry run.
NOTES=()
SWIFT_SKIPPED=""
problem() {
  if [ "$DRY" = 1 ]; then
    echo "release.sh: dry-run would refuse: $*" >&2
    NOTES+=("$*")
  else
    die "$*"
  fi
}

# Ignored files the Go build reads (go.work points the build at sibling checkouts); git cannot see them change.
build_inputs() {
  local f
  for f in go.work go.work.sum; do
    if [ -f "$ROOT/$f" ]; then shasum -a 256 "$ROOT/$f"; else echo "absent $f"; fi
  done
}

HEAD_SHA="$("$GIT" -C "$ROOT" rev-parse HEAD)"
INPUTS_BEFORE="$(build_inputs)"
TREE_STATUS="$("$GIT" -C "$ROOT" status --porcelain)" || problem "git-status-failed: could not read the working tree state"
[ -z "$TREE_STATUS" ] || problem "dirty-tree: working tree has uncommitted changes"
BRANCH="$("$GIT" -C "$ROOT" branch --show-current)"
[ "$BRANCH" = "main" ] || problem "not-on-main: HEAD is on '${BRANCH:-detached}'"
REMOTE_MAIN="$("$GIT" -C "$ROOT" ls-remote origin refs/heads/main | cut -f1)" \
  || problem "origin-unreadable: could not read origin/main"
if [ -z "$REMOTE_MAIN" ]; then
  problem "origin-main-missing: origin has no main branch"
elif [ "$REMOTE_MAIN" != "$HEAD_SHA" ]; then
  problem "head-not-origin-main: HEAD ${HEAD_SHA:0:7} != origin/main ${REMOTE_MAIN:0:7} (push main first)"
fi
if "$GIT" -C "$ROOT" rev-parse -q --verify "refs/tags/$VERSION" >/dev/null; then
  problem "tag-exists-locally: $VERSION"
fi
REMOTE_TAG="$("$GIT" -C "$ROOT" ls-remote --tags origin "refs/tags/$VERSION")" || problem "tag-lookup-failed: could not ask origin whether $VERSION exists"
[ -z "$REMOTE_TAG" ] || problem "tag-exists-on-origin: $VERSION"

if [ "$SKIP_TESTS" = 1 ]; then
  echo "release.sh: WARNING tests skipped (--skip-tests); the release notes will say so" >&2
  NOTES+=("tests-skipped")
else
  RUNDIR="$ROOT/tmp/test-runs"
  if ! "$ROOT/scripts/test.sh" --fresh --ui; then
    LAST="$RUNDIR/latest"
    [ "$(cat "$LAST/go.rc" 2>/dev/null || echo 1)" = 0 ] || die "go-tests-failed: see $LAST/go.log"
    [ "$(cat "$LAST/swift.rc" 2>/dev/null || echo 1)" = 0 ] || die "swift-tests-failed: see $LAST/swift.log and swift-serial.log"
    [ "$(cat "$LAST/bun.rc" 2>/dev/null || echo 1)" = 0 ] || die "extension-tests-failed: see $LAST/bun.log"
    [ "$(cat "$LAST/types.rc" 2>/dev/null || echo 1)" = 0 ] || die "typecheck-failed: see $LAST/types.log"
    die "tests-failed: scripts/test.sh exited non-zero with every suite passing (see $LAST)"
  fi
  if [ -f "$RUNDIR/latest/bun.rerun" ]; then
    echo "release.sh: WARNING $(cat "$RUNDIR/latest/bun.rerun") extension test(s) failed under --parallel and passed only on a serial re-run (see $RUNDIR/latest/bun.log)" >&2
  fi
  if [ -f "$RUNDIR/latest/swift.skipped" ]; then
    SWIFT_SKIPPED="$(cat "$RUNDIR/latest/swift.skipped")"
    echo "release.sh: WARNING $(cat "$RUNDIR/latest/swift.skipped") Swift tests skipped (reasons: $RUNDIR/latest/swift-skips.txt); the release notes say so" >&2
  fi
fi

# Build: bundle.sh signs inside-out and stamps the embedded vani with VANI_VERSION and VANI_TEAM_ID.
rm -rf "$DIST"
mkdir -p "$DIST"

NO_TESSL=0
check_tessl() {
  local info="$1"
  local state
  state="$(sed -n 's/^tessl=//p' "$info" 2>/dev/null | head -n1 || true)"
  if [ "$state" != "1" ]; then
    NO_TESSL=1
    if [ "$ALLOW_NO_TESSL" = 1 ]; then
      echo "release.sh: WARNING vani built without -tags tessl (--allow-no-tessl); the release notes say so" >&2
    else
      problem "no-tessl: the embedded vani was not built with -tags tessl (build info: '${state:-missing}'); this build is refused unless --allow-no-tessl is passed (or build the engine archive)"
    fi
  fi
}

notarize_archive() {
  local archive="$1"
  if [ -n "${VANI_NOTARY_PROFILE:-}" ]; then
    "$XCRUN" notarytool submit "$archive" --keychain-profile "$VANI_NOTARY_PROFILE" --wait \
      || die "notarize-failed: xcrun notarytool submit failed for $archive"
  elif [ -n "${VANI_ASC_KEY_ID:-}" ] && [ -n "${VANI_ASC_ISSUER_ID:-}" ] && [ -n "${VANI_ASC_KEY_PATH:-}" ]; then
    "$XCRUN" notarytool submit "$archive" \
      --key "$VANI_ASC_KEY_PATH" --key-id "$VANI_ASC_KEY_ID" --issuer "$VANI_ASC_ISSUER_ID" --wait \
      || die "notarize-failed: xcrun notarytool submit failed for $archive"
  else
    problem "notary-credentials-missing: set VANI_NOTARY_PROFILE or VANI_ASC_KEY_ID/VANI_ASC_ISSUER_ID/VANI_ASC_KEY_PATH (or pass --skip-notarize)"
    return 1
  fi
}

upload_mas_pkg() {
  local pkg="$1"
  if [ -n "${VANI_ASC_KEY_ID:-}" ] && [ -n "${VANI_ASC_ISSUER_ID:-}" ]; then
    if [ -n "${VANI_ASC_KEY_PATH:-}" ]; then
      API_PRIVATE_KEYS_DIR="$(dirname "$VANI_ASC_KEY_PATH")" \
        "$XCRUN" altool --upload-package "$pkg" --type macos \
        --apiKey "$VANI_ASC_KEY_ID" --apiIssuer "$VANI_ASC_ISSUER_ID" \
        || die "mas-upload-failed: xcrun altool upload failed for $pkg"
    else
      "$XCRUN" altool --upload-package "$pkg" --type macos \
        --apiKey "$VANI_ASC_KEY_ID" --apiIssuer "$VANI_ASC_ISSUER_ID" \
        || die "mas-upload-failed: xcrun altool upload failed for $pkg"
    fi
  else
    problem "asc-credentials-missing: set VANI_ASC_KEY_ID and VANI_ASC_ISSUER_ID (and VANI_ASC_KEY_PATH) for App Store Connect upload (or pass --skip-upload)"
    return 1
  fi
}

APP_ZIP="Vani-Apply-$VERSION.zip"
CLI_ZIP="vani-$VERSION-darwin-arm64.zip"
MAS_PKG="Vani-Apply-$VERSION-mas.pkg"
SHA_FILES=()
SUMMARY=""
NOTARIZED=0
MAS_UPLOADED=0

if [ "$DO_DIRECT" = 1 ]; then
  BUILD_INFO="$DIST/.build-info-direct"
  DIRECT_IDENTITY="${VANI_DIRECT_SIGN_IDENTITY:-${VANI_SIGN_IDENTITY:-Developer ID Application}}"
  VANI_DISTRIBUTION=direct \
    VANI_TEAM_ID="$TEAM_ID" \
    VANI_SIGN_IDENTITY="$DIRECT_IDENTITY" \
    VANI_BUILD_INFO_OUT="$BUILD_INFO" \
    VANI_VERSION="$VERSION" \
    "$ROOT/macos/scripts/bundle.sh"
  check_tessl "$BUILD_INFO"

  APP="$ROOT/macos/build/$APP_NAME"
  codesign --verify --deep --strict "$APP" || die "codesign-verify-failed: $APP"

  CLI="$APP/Contents/Helpers/vani"
  GOT="$("$CLI" version)" || die "cli-version-failed: $CLI version"
  [ "$GOT" = "vani $VERSION" ] || die "cli-version-mismatch: embedded vani reports '$GOT'"

  ditto -c -k --keepParent "$APP" "$DIST/$APP_ZIP"

  if [ "$SKIP_NOTARIZE" = 1 ]; then
    echo "release.sh: WARNING notarization skipped (--skip-notarize); the release notes will say so" >&2
    NOTES+=("notarization-skipped")
  else
    if notarize_archive "$DIST/$APP_ZIP"; then
      "$XCRUN" stapler staple "$APP" || die "stapler-failed: xcrun stapler staple failed for $APP"
      "$XCRUN" stapler validate "$APP" || die "stapler-validate-failed: xcrun stapler validate failed for $APP"
      # Re-archive after stapling so the distributed zip carries the offline Gatekeeper ticket.
      rm -f "$DIST/$APP_ZIP"
      ditto -c -k --keepParent "$APP" "$DIST/$APP_ZIP"
      NOTARIZED=1
    fi
  fi

  CLI_STAGE="$DIST/.cli-stage"
  mkdir -p "$CLI_STAGE"
  cp "$CLI" "$CLI_STAGE/vani"
  ditto -c -k "$CLI_STAGE" "$DIST/$CLI_ZIP"
  rm -rf "$CLI_STAGE"
  SHA_FILES+=("$APP_ZIP" "$CLI_ZIP")

  SIGN_INFO="$(codesign -dv --verbose=2 "$APP" 2>&1)"
  TEAM="$(printf '%s\n' "$SIGN_INFO" | sed -n 's/^TeamIdentifier=//p' | head -n1)"
  KIND="$(printf '%s\n' "$SIGN_INFO" | sed -n 's/^Authority=\([^:]*\):.*/\1/p' | head -n1)"
  SUMMARY="${KIND:-unknown identity}, team ${TEAM:-$TEAM_ID}, hardened runtime"
fi

if [ "$DO_MAS" = 1 ]; then
  MAS_BUILD_INFO="$DIST/.build-info-mas"
  MAS_IDENTITY="${VANI_MAS_SIGN_IDENTITY:-Apple Distribution}"
  MAS_INSTALLER_IDENTITY="${VANI_MAS_INSTALLER_IDENTITY:-3rd Party Mac Developer Installer}"
  MAS_OUT="$ROOT/macos/build-mas"
  VANI_DISTRIBUTION=mas \
    VANI_TEAM_ID="$TEAM_ID" \
    VANI_SIGN_IDENTITY="$MAS_IDENTITY" \
    VANI_BUNDLE_OUT="$MAS_OUT" \
    VANI_BUILD_INFO_OUT="$MAS_BUILD_INFO" \
    VANI_VERSION="$VERSION" \
    "$ROOT/macos/scripts/bundle.sh"
  check_tessl "$MAS_BUILD_INFO"

  MAS_APP="$MAS_OUT/$APP_NAME"
  codesign --verify --deep --strict "$MAS_APP" || die "codesign-verify-failed: $MAS_APP"

  MAS_CLI="$MAS_APP/Contents/Helpers/vani"
  MAS_GOT="$("$MAS_CLI" version)" || die "cli-version-failed: $MAS_CLI version"
  [ "$MAS_GOT" = "vani $VERSION" ] || die "cli-version-mismatch: embedded MAS vani reports '$MAS_GOT'"

  "$PRODUCTBUILD" --component "$MAS_APP" /Applications \
    --sign "$MAS_INSTALLER_IDENTITY" "$DIST/$MAS_PKG" \
    || die "productbuild-failed: could not package $MAS_PKG"
  SHA_FILES+=("$MAS_PKG")

  if [ -z "$SUMMARY" ]; then
    SIGN_INFO="$(codesign -dv --verbose=2 "$MAS_APP" 2>&1)"
    TEAM="$(printf '%s\n' "$SIGN_INFO" | sed -n 's/^TeamIdentifier=//p' | head -n1)"
    KIND="$(printf '%s\n' "$SIGN_INFO" | sed -n 's/^Authority=\([^:]*\):.*/\1/p' | head -n1)"
    SUMMARY="${KIND:-Apple Distribution}, team ${TEAM:-$TEAM_ID}, App Sandbox"
  fi
fi

(cd "$DIST" && shasum -a 256 "${SHA_FILES[@]}" > SHA256SUMS)

NOTES_FILE="$DIST/.release-notes.md"
{
  echo "# Vani $VERSION"
  echo
  echo "- Commit: $HEAD_SHA"
  if [ "$DO_DIRECT" = 1 ]; then
    if [ "$NOTARIZED" = 1 ]; then
      echo "- Direct signing: $SUMMARY. Notarized and stapled."
    else
      echo "- Direct signing: $SUMMARY. **Not notarized.**"
    fi
  fi
  if [ "$DO_MAS" = 1 ]; then
    echo "- Mac App Store package: \`$MAS_PKG\` (App Sandbox, team $TEAM_ID)."
  fi
  case " ${NOTES[*]:-} " in
    *tests-skipped*) echo "- **TESTS WERE SKIPPED for this release (--skip-tests).**" ;;
  esac
  [ "$NO_TESSL" = 0 ] || echo "- **Built WITHOUT the Tessl embedding engine** (--allow-no-tessl): semantic knowledge-base matching reports \"not run\"."
  [ -z "$SWIFT_SKIPPED" ] || echo "- **$SWIFT_SKIPPED Swift tests skipped, not run** (no Go vani built, or the runner not trusted for accessibility)."
  echo
  if [ "$DO_DIRECT" = 1 ]; then
    if [ "$NOTARIZED" = 0 ]; then
      echo "## First open"
      echo "Gatekeeper will not recognise an unnotarized signature. Right-click the app, choose Open, then Open again."
      echo
    fi
    echo "## Install (Direct Download)"
    echo "1. Download $APP_ZIP and $CLI_ZIP, and verify with \`shasum -a 256 -c SHA256SUMS\`."
    echo "2. Quit Vani Apply, unzip, and move \`$APP_NAME\` to /Applications (replace the old one)."
    echo "3. Unzip the CLI and put \`vani\` on your PATH (for example /usr/local/bin/vani)."
    echo
  fi
  echo "## Roll back"
  echo "Download the previous release's zips, quit Vani Apply, replace /Applications/$APP_NAME with the"
  echo "previous app, replace the vani binary likewise, and reopen. See docs/RELEASE.md."
} > "$NOTES_FILE"

echo
echo "built $VERSION ($CHANNEL) at ${HEAD_SHA:0:7}: $SUMMARY"
(cd "$DIST" && ls -l "${SHA_FILES[@]}" SHA256SUMS)

# The tag below names HEAD_SHA, so the artifacts above must have been built from exactly that tree.
[ "$("$GIT" -C "$ROOT" rev-parse HEAD)" = "$HEAD_SHA" ] || problem "head-moved: HEAD changed from ${HEAD_SHA:0:7} during the build; the artifacts do not match it"
TREE_STATUS="$("$GIT" -C "$ROOT" status --porcelain)" || problem "git-status-failed: could not re-read the working tree state after the build"
[ -z "$TREE_STATUS" ] || problem "tree-changed: a file changed or appeared during the build; the artifacts do not match ${HEAD_SHA:0:7}"
INPUTS_AFTER="$(build_inputs)"
[ "$INPUTS_AFTER" = "$INPUTS_BEFORE" ] || problem "build-inputs-changed: go.work or go.work.sum changed during the build; the artifacts do not match ${HEAD_SHA:0:7}"

if [ "$DRY" = 1 ]; then
  echo "dry run: nothing tagged, pushed or published. Notes: $NOTES_FILE"
  if [ "${#NOTES[@]}" -gt 0 ]; then
    echo "a real release would be refused for: ${NOTES[*]}"
  fi
  exit 0
fi

"$GIT" -C "$ROOT" tag -a "$VERSION" -m "Vani $VERSION" "$HEAD_SHA"
"$GIT" -C "$ROOT" push origin "refs/tags/$VERSION"

if [ "$DO_DIRECT" = 1 ]; then
  "$GH" release create "$VERSION" "$DIST/$APP_ZIP" "$DIST/$CLI_ZIP" "$DIST/SHA256SUMS" \
    --repo "$REPO" --title "Vani $VERSION" --notes-file "$NOTES_FILE"
  echo "published direct release $VERSION to $REPO"
fi

if [ "$DO_MAS" = 1 ]; then
  if [ "$SKIP_UPLOAD" = 1 ]; then
    echo "release.sh: skipped App Store Connect upload (--skip-upload); package ready at $DIST/$MAS_PKG"
  else
    upload_mas_pkg "$DIST/$MAS_PKG"
    MAS_UPLOADED=1
    echo "uploaded Mac App Store package $MAS_PKG to App Store Connect"
  fi
fi
