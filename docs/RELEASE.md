# Releasing Vani

## Policy

Vani ships through two channels from one versioned git tag on the public repository `bharathvbcr/vani`:

- **Direct download (GitHub Releases).** Signed with `Developer ID Application` (`--timestamp`, hardened runtime, inside-out), notarized with `xcrun notarytool`, and stapled with `xcrun stapler`. Includes Chrome native messaging (`vani-apply-host`) and the standalone `vani` CLI (`vani-vX.Y.Z-darwin-arm64.zip`).
- **Mac App Store (App Store Connect / TestFlight).** Compiled with `-DMAC_APP_STORE`, signed with `Apple Distribution` (`--timestamp`) and App Sandbox entitlements (`Group-MAS.entitlements`, `Extension.entitlements`, `Helper-Inherit.entitlements`), with embedded provisioning profiles (`embedded.provisionprofile`). Packaged via `productbuild --component` with `3rd Party Mac Developer Installer` into `Vani-Apply-vX.Y.Z-mas.pkg` and uploaded via `xcrun altool`. Stores default config and state inside the shared App Group container (`<App Group>/vani/`) and uses security-scoped bookmarks for user-selected external paths. Chrome native messaging is gated off with guidance to the direct build.
- **Team ID parameterization.** Defaults to `HAUHVD8M37` and can be overridden via `VANI_TEAM_ID` across Swift (`VaniTeamID` in `Info.plist`), Go (`-ldflags`), entitlements, and launchd plists.
- **Version.** `vMAJOR.MINOR.PATCH`, equal to `CFBundleShortVersionString` in `macos/Support/App-Info.plist`; `vani version` prints it (`dev` for an unstamped build).
- **Secrets.** Signing certificates, provisioning profiles (`VANI_APP_PROVISIONPROFILE`, `VANI_EXTENSION_PROVISIONPROFILE`), notary keychain profile (`VANI_NOTARY_PROFILE`), and App Store Connect API keys (`VANI_ASC_KEY_ID`, `VANI_ASC_ISSUER_ID`, `VANI_ASC_KEY_PATH`) live only in local keychains or protected CI secrets, never in git.

## Cut a release

1. Bump the marketing version (`App-Info.plist`, `Extension-Info.plist`, `extension/static/manifest.json`) and merge to `main`. **Push `main` yourself**: the script requires HEAD to equal `origin/main`.
2. Rehearse (`--dry-run` builds, signs, verifies into `dist/`, and reports preconditions without tagging, pushing, or publishing):

   ```bash
   scripts/release.sh v0.1.0 --channel both --dry-run
   ```

3. Publish:

   ```bash
   # Direct notarized GitHub release only (default):
   VANI_NOTARY_PROFILE="vani-notary" scripts/release.sh v0.1.0

   # Both direct GitHub release and Mac App Store upload:
   VANI_NOTARY_PROFILE="vani-notary" \
   VANI_APP_PROVISIONPROFILE="/path/to/VaniApply_MAS.provisionprofile" \
   VANI_EXTENSION_PROVISIONPROFILE="/path/to/VaniApplyExtension_MAS.provisionprofile" \
   VANI_ASC_KEY_ID="YOUR_KEY_ID" \
   VANI_ASC_ISSUER_ID="YOUR_ISSUER_ID" \
   VANI_ASC_KEY_PATH="/path/to/AuthKey.p8" \
   scripts/release.sh v0.1.0 --channel both
   ```

Refusals, each named in the message: `version-format`, `version-mismatch`, `unknown-channel`, `invalid-team-id`, `dirty-tree`, `not-on-main`, `head-not-origin-main`, `tag-exists-locally`, `tag-exists-on-origin`, `go-tests-failed`, `swift-tests-failed`, `extension-tests-failed`, `typecheck-failed`, `codesign-verify-failed`, `notarize-failed`, `stapler-failed`, `productbuild-failed`, `mas-upload-failed`. Optional flags: `--skip-tests`, `--allow-no-tessl`, `--skip-notarize`, `--skip-upload`.

## Install (Direct Download)

1. Download the two zips and `SHA256SUMS` from the release (`gh release download vX.Y.Z --repo bharathvbcr/vani`), then `shasum -a 256 -c SHA256SUMS`.
2. Quit Vani Apply. Unzip the app zip and replace `/Applications/Vani Apply.app` with it.
3. Unzip the CLI and place `vani` on your PATH, replacing the old one.
4. Open the app (Gatekeeper verifies the stapled notarization ticket).

## Roll back

Rolling back is reinstalling the previous release:

1. Download the previous release's zips (`gh release download vPREVIOUS --repo bharathvbcr/vani`) and verify them against its `SHA256SUMS`.
2. Quit Vani Apply, replace `/Applications/Vani Apply.app` with the previous app, replace the `vani` binary likewise, and reopen.
3. If the bad release should not be installed again, delete it and its tag:
   `gh release delete vX.Y.Z --repo bharathvbcr/vani --yes --cleanup-tag`.

State (config, ledger) is not part of the app and is untouched by either direction.

## Test seams

`scripts/release.sh` reads `VANI_RELEASE_GIT`, `VANI_RELEASE_GH`, `VANI_RELEASE_XCRUN`, and `VANI_RELEASE_PRODUCTBUILD` so its tests (`cmd/vani/release_script_test.go`) never reach the network. Do not set them for a real release.
