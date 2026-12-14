#!/bin/bash
# Build, sign, notarize, generate a Sparkle appcast, and (unless --dry-run) publish a public GitHub release of Vani.
#   scripts/release.sh vMAJOR.MINOR.PATCH [--dry-run] [--skip-tests] [--allow-no-tessl] [--skip-notarize]
# Policy (docs/RELEASE.md): signed with Developer ID Application (hardened runtime + secure timestamp),
# notarized with `xcrun notarytool` and stapled with `xcrun stapler`, and published to the public
# GitHub repo bharathvbcr/vani with an EdDSA-signed Sparkle 2 appcast.xml.
#
# --dry-run builds, signs and verifies into dist/ and reports every precondition
#   that would refuse a real release; it never tags, pushes or creates a release.
# --skip-tests skips `scripts/test.sh`; the release notes say so loudly.
# --allow-no-tessl lets a release embed a vani built without -tags tessl (no semantic matching); without the flag
#   such a build is refused, and with it the release notes say so.
# --skip-notarize skips Apple notarization and stapling (rehearsal only; release notes say so).
#
# The tag must name the tree that was built. The build reads the live working tree, so after it (immediately before
# tagging) the script re-verifies that HEAD is still HEAD_SHA, that no tracked or untracked file appeared or changed
# (gitignored build outputs stay ignored), and that go.work and go.work.sum, the ignored files the Go build reads, hash
# as they did before the build; it refuses otherwise. The other ignored inputs are not compared: the extension's dist
# folders and macos/.build are outputs the build itself regenerates, and the Tessl archive lives outside the repo
# (bundle.sh records its hash in the engine stamp).
# (Chosen over building in a detached worktree of HEAD_SHA: the build needs ignored local state - go.work, the
# extension's dist folders, the Tessl archive - that a fresh worktree does not carry.)
#
# Test seams (tests only; never set them for a real release):
#   VANI_RELEASE_GIT          git executable (default: git)
#   VANI_RELEASE_GH           gh executable  (default: gh)
#   VANI_RELEASE_XCRUN        xcrun executable (default: xcrun)
#   VANI_RELEASE_SIGN_UPDATE  Sparkle sign_update executable (default: sign_update)
set -euo pipefail

GIT="${VANI_RELEASE_GIT:-git}"
GH="${VANI_RELEASE_GH:-gh}"
XCRUN="${VANI_RELEASE_XCRUN:-xcrun}"
SIGN_UPDATE="${VANI_RELEASE_SIGN_UPDATE:-sign_update}"

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
DIST="$ROOT/dist"
PLIST="$ROOT/macos/Support/App-Info.plist"
APP_NAME="Vani Apply.app"
REPO="bharathvbcr/vani"

die() { echo "release.sh: refusing: $*" >&2; exit 1; }

DRY=0
SKIP_TESTS=0
ALLOW_NO_TESSL=0
SKIP_NOTARIZE=0
VERSION=""
for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY=1 ;;
    --skip-tests) SKIP_TESTS=1 ;;
    --allow-no-tessl) ALLOW_NO_TESSL=1 ;;
    --skip-notarize) SKIP_NOTARIZE=1 ;;
    -*) die "unknown flag $arg (usage: scripts/release.sh vMAJOR.MINOR.PATCH [--dry-run] [--skip-tests] [--allow-no-tessl] [--skip-notarize])" ;;
    *) [ -z "$VERSION" ] || die "more than one VERSION given"; VERSION="$arg" ;;
  esac
done
[ -n "$VERSION" ] || die "VERSION missing (usage: scripts/release.sh vMAJOR.MINOR.PATCH [--dry-run] [--skip-tests] [--allow-no-tessl] [--skip-notarize])"

# Preconditions that always refuse, dry run or not.
[[ "$VERSION" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] \
  || die "version-format: '$VERSION' is not vMAJOR.MINOR.PATCH"
PLIST_VERSION="$(/usr/libexec/PlistBuddy -c 'Print :CFBundleShortVersionString' "$PLIST" 2>/dev/null)" \
  || die "plist-unreadable: cannot read CFBundleShortVersionString from $PLIST"
[ "v$PLIST_VERSION" = "$VERSION" ] \
  || die "version-mismatch: $VERSION given but CFBundleShortVersionString is $PLIST_VERSION (bump $PLIST first)"
[ -z "${VANI_CLI_BINARY:-}" ] \
  || die "vani-cli-override: VANI_CLI_BINARY is set; a release embeds the stamped vani it builds itself"
[ "$SKIP_NOTARIZE" = 0 ] || [ "$DRY" = 1 ] \
  || die "skip-notarize-requires-dry-run: --skip-notarize is only allowed with --dry-run"

"$GH" repo view "$REPO" --json nameWithOwner --jq .nameWithOwner >/dev/null 2>&1 \
  || die "repo-unreachable: could not reach $REPO through gh"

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
# Every emptiness test on a command's output below captures that output on its own line first: a failed command prints
# nothing, and testing "$(cmd)" inline would read its failure as a clean result.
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
PLIST_ED_KEY="$(/usr/libexec/PlistBuddy -c 'Print :SUPublicEDKey' "$PLIST" 2>/dev/null || true)"
if [ -z "${VANI_SPARKLE_PUBLIC_ED_KEY:-}" ] && [ -z "$PLIST_ED_KEY" ]; then
  problem "sparkle-public-key-missing: set VANI_SPARKLE_PUBLIC_ED_KEY or SUPublicEDKey in $PLIST so Sparkle can verify updates"
fi

if [ "$SKIP_TESTS" = 1 ]; then
  echo "release.sh: WARNING tests skipped (--skip-tests); the release notes will say so" >&2
  NOTES+=("tests-skipped")
else
  # One runner for every gate (scripts/test.sh): Go, Swift, the extension's Bun tests and its type-check run
  # concurrently, uncached (--fresh), with the Jobs tab UI tests (--ui), and each suite's exit code is left in the
  # run directory.
  RUNDIR="$ROOT/tmp/test-runs"
  # --ui: a release is run in the foreground at the owner's terminal, where the window tests may take focus.
  if ! "$ROOT/scripts/test.sh" --fresh --ui; then
    LAST="$RUNDIR/latest"
    [ "$(cat "$LAST/go.rc" 2>/dev/null || echo 1)" = 0 ] || die "go-tests-failed: see $LAST/go.log"
    [ "$(cat "$LAST/swift.rc" 2>/dev/null || echo 1)" = 0 ] || die "swift-tests-failed: see $LAST/swift.log and swift-serial.log"
    [ "$(cat "$LAST/bun.rc" 2>/dev/null || echo 1)" = 0 ] || die "extension-tests-failed: see $LAST/bun.log"
    [ "$(cat "$LAST/types.rc" 2>/dev/null || echo 1)" = 0 ] || die "typecheck-failed: see $LAST/types.log"
    [ "$(cat "$LAST/compat.rc" 2>/dev/null || echo 1)" = 0 ] || die "compat-tests-failed: see $LAST/compat.log"
    die "tests-failed: scripts/test.sh exited non-zero with every suite passing (see $LAST)"
  fi
  if [ -f "$RUNDIR/latest/bun.rerun" ]; then
    echo "release.sh: WARNING $(cat "$RUNDIR/latest/bun.rerun") extension test(s) failed under --parallel and passed only on a serial re-run (see $RUNDIR/latest/bun.log)" >&2
  fi
  # A Swift test that skipped (no Go vani built, runner not trusted for accessibility) is not a test that ran.
  if [ -f "$RUNDIR/latest/swift.skipped" ]; then
    SWIFT_SKIPPED="$(cat "$RUNDIR/latest/swift.skipped")"
    echo "release.sh: WARNING $(cat "$RUNDIR/latest/swift.skipped") Swift tests skipped (reasons: $RUNDIR/latest/swift-skips.txt); the release notes say so" >&2
  fi
fi

# Build: bundle.sh signs inside-out with Developer ID Application (by default) + secure timestamp,
# and stamps the embedded vani with VANI_VERSION.
rm -rf "$DIST"
mkdir -p "$DIST"
BUILD_INFO="$DIST/.build-info"
SIGN_ID="${VANI_SIGN_IDENTITY:-Developer ID Application}"
VANI_SIGN_IDENTITY="$SIGN_ID" VANI_SIGN_TIMESTAMP=1 VANI_BUILD_INFO_OUT="$BUILD_INFO" VANI_VERSION="$VERSION" "$ROOT/macos/scripts/bundle.sh"
# The embedding engine must be in the vani that ships: bundle.sh records whether it was (a build without it only warns).
NO_TESSL=0
TESSL_STATE="$(sed -n 's/^tessl=//p' "$BUILD_INFO" 2>/dev/null | head -n1 || true)"
if [ "$TESSL_STATE" != "1" ]; then
  NO_TESSL=1
  if [ "$ALLOW_NO_TESSL" = 1 ]; then
    echo "release.sh: WARNING vani built without -tags tessl (--allow-no-tessl); the release notes say so" >&2
  else
    problem "no-tessl: the embedded vani was not built with -tags tessl (build info: '${TESSL_STATE:-missing}'); this build is refused unless --allow-no-tessl is passed (or build the engine archive)"
  fi
fi
APP="$ROOT/macos/build/$APP_NAME"
codesign --verify --deep --strict "$APP" || die "codesign-verify-failed: $APP"

CLI="$APP/Contents/Helpers/vani"
GOT="$("$CLI" version)" || die "cli-version-failed: $CLI version"
[ "$GOT" = "vani $VERSION" ] || die "cli-version-mismatch: embedded vani reports '$GOT'"

APP_ZIP="Vani-Apply-$VERSION.zip"
CLI_ZIP="vani-$VERSION-darwin-arm64.zip"
ditto -c -k --keepParent "$APP" "$DIST/$APP_ZIP"

NOTARIZED=0
if [ "$SKIP_NOTARIZE" = 1 ]; then
  echo "release.sh: WARNING notarization skipped (--skip-notarize); the release notes will say so" >&2
  NOTES+=("notarize-skipped")
else
  NOTARY_PROFILE="${VANI_NOTARY_PROFILE:-vani-notary}"
  "$XCRUN" notarytool submit "$DIST/$APP_ZIP" --keychain-profile "$NOTARY_PROFILE" --wait \
    || die "notarize-failed: xcrun notarytool submit failed (profile $NOTARY_PROFILE)"
  "$XCRUN" stapler staple "$APP" \
    || die "staple-failed: xcrun stapler staple failed on $APP"
  rm -f "$DIST/$APP_ZIP"
  ditto -c -k --keepParent "$APP" "$DIST/$APP_ZIP"
  NOTARIZED=1
fi

CLI_STAGE="$DIST/.cli-stage"
mkdir -p "$CLI_STAGE"
cp "$CLI" "$CLI_STAGE/vani"
ditto -c -k "$CLI_STAGE" "$DIST/$CLI_ZIP"
rm -rf "$CLI_STAGE"

# Generate Sparkle 2 appcast.xml with EdDSA signature.
BUILD_NUM="$(/usr/libexec/PlistBuddy -c 'Print :CFBundleVersion' "$PLIST" 2>/dev/null || echo "1")"
APP_BYTES="$(wc -c < "$DIST/$APP_ZIP" | tr -d ' ')"
ED_SIG=""
if command -v "$SIGN_UPDATE" >/dev/null 2>&1 || [ -x "$SIGN_UPDATE" ]; then
  SIG_OUT="$("$SIGN_UPDATE" ${VANI_SPARKLE_ED_KEY_FILE:+-f "$VANI_SPARKLE_ED_KEY_FILE"} "$DIST/$APP_ZIP" 2>&1)" \
    || die "sparkle-sign-failed: $SIGN_UPDATE failed: $SIG_OUT"
  ED_SIG="$(printf '%s\n' "$SIG_OUT" | sed -n 's/.*sparkle:edSignature="\([^"]*\)".*/\1/p' | head -n1)"
  [ -n "$ED_SIG" ] || ED_SIG="$(printf '%s\n' "$SIG_OUT" | head -n1 | tr -d '\r\n')"
elif [ "$DRY" = 1 ]; then
  echo "release.sh: dry-run would refuse: sparkle-sign-missing ($SIGN_UPDATE not found)" >&2
  NOTES+=("sparkle-sign-missing")
  ED_SIG="DRY_RUN_UNSIGNED"
else
  die "sparkle-sign-missing: $SIGN_UPDATE not found on PATH (set VANI_RELEASE_SIGN_UPDATE or install Sparkle tools)"
fi

PUB_DATE="$(LC_ALL=C date -u '+%a, %d %b %Y %H:%M:%S +0000')"
DOWNLOAD_URL="https://github.com/$REPO/releases/download/$VERSION/$APP_ZIP"
cat > "$DIST/appcast.xml" <<EOF
<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0" xmlns:sparkle="http://www.andymatuschak.org/xml-namespaces/sparkle" xmlns:dc="http://purl.org/dc/elements/1.1/">
  <channel>
    <title>Vani Apply</title>
    <link>https://github.com/$REPO/releases</link>
    <description>Updates for Vani Apply</description>
    <language>en</language>
    <item>
      <title>Vani Apply $VERSION</title>
      <pubDate>$PUB_DATE</pubDate>
      <sparkle:version>$BUILD_NUM</sparkle:version>
      <sparkle:shortVersionString>$PLIST_VERSION</sparkle:shortVersionString>
      <sparkle:minimumSystemVersion>14.0</sparkle:minimumSystemVersion>
      <enclosure url="$DOWNLOAD_URL" sparkle:edSignature="$ED_SIG" length="$APP_BYTES" type="application/octet-stream" />
    </item>
  </channel>
</rss>
EOF

(cd "$DIST" && shasum -a 256 "$APP_ZIP" "$CLI_ZIP" appcast.xml > SHA256SUMS)

# Signing summary: team id and identity kind only.
SIGN_INFO="$(codesign -dv --verbose=2 "$APP" 2>&1)"
TEAM="$(printf '%s\n' "$SIGN_INFO" | sed -n 's/^TeamIdentifier=//p' | head -n1)"
KIND="$(printf '%s\n' "$SIGN_INFO" | sed -n 's/^Authority=\([^:]*\):.*/\1/p' | head -n1)"
SUMMARY="${KIND:-unknown identity}, team ${TEAM:-unknown}, hardened runtime"

NOTES_FILE="$DIST/.release-notes.md"
{
  echo "# Vani $VERSION"
  echo
  echo "- Commit: $HEAD_SHA"
  if [ "$NOTARIZED" = 1 ]; then
    echo "- Signing: $SUMMARY. **Notarized and stapled.**"
  else
    echo "- Signing: $SUMMARY. **Not notarized (--skip-notarize).**"
  fi
  case " ${NOTES[*]:-} " in
    *tests-skipped*) echo "- **TESTS WERE SKIPPED for this release (--skip-tests).**" ;;
  esac
  [ "$NO_TESSL" = 0 ] || echo "- **Built WITHOUT the Tessl embedding engine** (--allow-no-tessl): semantic knowledge-base matching reports \"not run\"."
  [ -z "$SWIFT_SKIPPED" ] || echo "- **$SWIFT_SKIPPED Swift tests skipped, not run** (no Go vani built, or the runner not trusted for accessibility)."
  echo
  echo "## Install or update"
  echo "- Existing installs update automatically via **Vani Apply ▸ Check for Updates…** (Sparkle 2, EdDSA verified)."
  echo "- Fresh install: download $APP_ZIP, verify with \`shasum -a 256 -c SHA256SUMS\`, unzip, and move \`$APP_NAME\` to /Applications."
  echo "- On launch, Vani Apply keeps your \`vani\` CLI symlink pointed at \`Vani Apply.app/Contents/Helpers/vani\`."
  echo
  echo "## Roll back"
  echo "Open Settings ▸ Updates ▸ **Prepare for Downgrade** (unregisters login agents), replace \`/Applications/$APP_NAME\` with the previous release, and reopen. See docs/RELEASE.md."
} > "$NOTES_FILE"

echo
echo "built $VERSION at ${HEAD_SHA:0:7}: $SUMMARY"
ls -l "$DIST/$APP_ZIP" "$DIST/$CLI_ZIP" "$DIST/appcast.xml" "$DIST/SHA256SUMS"

# The tag below names HEAD_SHA, so the artifacts above must have been built from exactly that tree: HEAD must not have
# moved, no tracked file may differ from it, no untracked file may have appeared (the build's own outputs are
# gitignored), and the ignored files the build reads must be unchanged.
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
"$GH" release create "$VERSION" "$DIST/$APP_ZIP" "$DIST/$CLI_ZIP" "$DIST/appcast.xml" "$DIST/SHA256SUMS" \
  --repo "$REPO" --title "Vani $VERSION" --notes-file "$NOTES_FILE"
echo "published $VERSION to $REPO"
