# Releasing Vani

## Policy

- **Public release.** Releases are published as public GitHub releases in `bharathvbcr/vani`.
- **Signing.** Signed inside-out with the **Developer ID Application** certificate (team `HAUHVD8M37`,
  hardened runtime, secure `--timestamp`) via `macos/scripts/bundle.sh`. `VANI_SIGN_IDENTITY` overrides
  for local rehearsal.
- **Notarization.** `scripts/release.sh` submits `Vani-Apply-vX.Y.Z.zip` to Apple via
  `xcrun notarytool submit --keychain-profile "${VANI_NOTARY_PROFILE:-vani-notary}" --wait`, staples the
  ticket to `Vani Apply.app` with `xcrun stapler staple`, and re-zips the stapled bundle. Gatekeeper
  accepts the app without right-click overrides. (`--skip-notarize` is for dry-run rehearsal only.)
- **Sparkle 2 auto-updates.** `Vani Apply.app` embeds `Sparkle.framework` configured with `SUFeedURL`
  (`https://github.com/bharathvbcr/vani/releases/latest/download/appcast.xml`) and `SUPublicEDKey`.
  `scripts/release.sh` signs the release zip with EdDSA (`sign_update`) and uploads `appcast.xml`
  alongside `Vani-Apply-vX.Y.Z.zip`, `vani-vX.Y.Z-darwin-arm64.zip`, and `SHA256SUMS`.
- **Version.** `vMAJOR.MINOR.PATCH`, equal to `CFBundleShortVersionString` in
  `macos/Support/App-Info.plist`; `vani version` prints it (`dev` for an unstamped build).

## Cut a release

1. Bump the marketing version (`App-Info.plist`, `Extension-Info.plist`, `extension/static/manifest.json`)
   and `CFBundleVersion`, then merge to `main`. **Push `main` yourself**: the script requires HEAD to equal `origin/main`.
2. Rehearse. This builds, signs and verifies into `dist/` and reports what would refuse; it never tags,
   pushes or publishes:

   ```bash
   scripts/release.sh v0.1.0 --dry-run --skip-notarize
   ```

3. Publish. This runs `scripts/test.sh --fresh --ui` (Go, Swift, Bun, TypeScript, specs, and the N/N-1
   `compat` fixture gate), builds and signs with Developer ID Application, notarizes and staples the app,
   generates the EdDSA-signed `appcast.xml`, creates an annotated tag, pushes only that tag, and runs
   `gh release create`:

   ```bash
   scripts/release.sh v0.1.0
   ```

Refusals, each named in the message: `version-format`, `version-mismatch`, `repo-unreachable`,
`dirty-tree`, `not-on-main`, `head-not-origin-main`, `tag-exists-locally`, `tag-exists-on-origin`,
`go-tests-failed`, `swift-tests-failed`, `extension-tests-failed`, `typecheck-failed`,
`compat-tests-failed`, `codesign-verify-failed`, `notarize-failed`, `staple-failed`,
`sparkle-sign-missing`, `sparkle-sign-failed`. `--skip-tests` skips tests, `--allow-no-tessl` allows
building without `-tags tessl`, and `--skip-notarize` skips Apple notarization; all are loudly noted
in the release notes.

## Install and update

1. Existing installs update in-place via **Vani Apply ▸ Check for Updates…** (Sparkle 2 verifies the
   EdDSA signature, unregisters `vani-apply-agent` and `vani-schedule-agent` before replacing the bundle,
   and re-registers them automatically on relaunch).
2. Fresh install: download `Vani-Apply-vX.Y.Z.zip` and `SHA256SUMS`, verify with
   `shasum -a 256 -c SHA256SUMS`, unzip, and move `Vani Apply.app` to `/Applications`.
3. On launch, Vani Apply automatically synchronizes your `vani` CLI symlink (`/usr/local/bin/vani` or
   `~/.local/bin/vani`) to `Vani Apply.app/Contents/Helpers/vani` (without overwriting standalone regular files).
4. Model keys and vault entries are stored in the Data Protection Keychain under shared access group
   `HAUHVD8M37.dev.vbcr.vani` via `vani-apply-agent`, so credentials persist across Sparkle updates
   without per-binary Keychain ACL re-prompts.

## Roll back

1. In the newer app, open **Settings ▸ Updates ▸ Prepare for Downgrade** to cleanly unregister
   `vani-apply-agent` and `vani-schedule-agent`.
2. Download the previous release's zip (`gh release download vPREVIOUS --repo bharathvbcr/vani`) and
   verify it against `SHA256SUMS`.
3. Quit Vani Apply, replace `/Applications/Vani Apply.app` with the previous release, and reopen.
   On launch, the previous app re-registers its own agents and re-syncs the `vani` CLI symlink.
   All persisted stores preserve unknown fields across N <-> N-1 cycles.
4. If the bad release should not be offered to Sparkle clients, delete it and its tag:
   `gh release delete vX.Y.Z --repo bharathvbcr/vani --yes --cleanup-tag`.

## Test seams

`scripts/release.sh` reads `VANI_RELEASE_GIT`, `VANI_RELEASE_GH`, `VANI_RELEASE_XCRUN`, and
`VANI_RELEASE_SIGN_UPDATE` so its tests (`cmd/vani/release_script_test.go`) never reach the network.
Do not set them for a real release.
