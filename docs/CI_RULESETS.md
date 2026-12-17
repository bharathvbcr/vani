# GitHub Branch Ruleset Setup (`main`)

Repository rulesets live in GitHub repository settings rather than inside git, so activating them requires repository admin permissions. This document records the required status checks for `main` and the exact procedure to apply [`.github/rulesets/main-branch-protection.json`](../.github/rulesets/main-branch-protection.json).

## Required Status Checks

Every workflow with a matrix reports a single stable aggregator job so the ruleset never drifts when matrix shards change:

| Required Check Context | Workflow | Underlying Jobs |
| --- | --- | --- |
| `macos-swift-ci` | `.github/workflows/macos-swift-ci.yml` | `macos-swift-ci` (macOS Swift tests + `-DMAC_APP_STORE` compile check) |
| `govulncheck` | `.github/workflows/security.yml` | Aggregator over `govulncheck-module` matrix (`root`, `decide`, `rkb`) |
| `bun-audit` | `.github/workflows/security.yml` | `bun-audit` (`extension/` lockfile audit) |
| `gofmt` | `.github/workflows/go-quality.yml` | `gofmt` (`gofmt -l` + aggregator host table sync check) |
| `go-race` | `.github/workflows/go-quality.yml` | Aggregator over `go-race-shard` matrix (`cmd-0..3`, `root-0..1`, `nested`) |
| `extension-ci` | `.github/workflows/extension-ci.yml` | `extension-browser-and-eval-gate` (`name: extension-ci`) |
| `fresh-install` | `.github/workflows/fresh-install.yml` | Aggregator over `fresh-install-os` matrix (`ubuntu-latest`, `macos-latest`) |

All seven contexts are pinned to `integration_id: 15368` (GitHub Actions).

## Applying the Ruleset (Repository Admin)

### Option 1: GitHub CLI (`gh api`)

1. Check whether any rulesets already exist:

   ```bash
   gh api repos/bharathvbcr/vani/rulesets
   ```

2. Create the ruleset from the committed template:

   ```bash
   gh api \
     --method POST \
     -H "Accept: application/vnd.github+json" \
     -H "X-GitHub-Api-Version: 2022-11-28" \
     repos/bharathvbcr/vani/rulesets \
     --input .github/rulesets/main-branch-protection.json
   ```

3. Verify the ruleset is active on `~DEFAULT_BRANCH` (`main`):

   ```bash
   gh api repos/bharathvbcr/vani/rulesets --jq '.[] | {id, name, enforcement, target}'
   ```

To update an existing ruleset later, replace `POST repos/bharathvbcr/vani/rulesets` with `PUT repos/bharathvbcr/vani/rulesets/<RULESET_ID>`.

### Option 2: GitHub Web UI

1. Open **Settings → Rules → Rulesets → New ruleset → New branch ruleset**.
2. Name the ruleset `main-branch-protection`, set **Enforcement status** to **Active**, and target **Default branch** (`main`).
3. Enable:
   - **Restrict deletions**
   - **Block force pushes**
   - **Require a pull request before merging**
   - **Require status checks to pass**, adding each of the seven GitHub Actions contexts listed in the table above.
4. Click **Create**.

## Note on Path-Filtered Workflows

`security.yml`, `go-quality.yml`, and `extension-ci.yml` currently define `on.pull_request.paths` filters so unrelated PRs (for example, docs-only changes) do not trigger unnecessary runs. When a workflow is skipped by a `paths` filter, GitHub marks any required status check from that workflow as **Expected — Waiting for status to be reported**.

If you want docs-only PRs to merge without admin bypass while keeping all seven checks required, either:
- Remove `paths:` from those workflows' `pull_request` triggers, or
- Use a repository admin bypass actor on the ruleset for non-code PRs.
