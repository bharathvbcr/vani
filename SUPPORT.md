# Support & Troubleshooting

If you run into a problem with the `vani` CLI, **Vani Apply.app**, or the browser extension, start here before opening an issue.

> **Security issues:** Do not open a public issue for security vulnerabilities. Report them privately via [GitHub Security Advisories](https://github.com/bharathvbcr/vani/security/advisories/new) (see [SECURITY.md](SECURITY.md)).

## Quick Troubleshooting

1. **Check your version and config** (free, local, no network calls):
   ```sh
   VANI_NO_KEYCHAIN=1 vani version
   VANI_NO_KEYCHAIN=1 vani config check
   VANI_NO_KEYCHAIN=1 vani status
   ```
2. **Inspect the latest run's failures** (free, local):
   ```sh
   VANI_NO_KEYCHAIN=1 vani runs list
   VANI_NO_KEYCHAIN=1 vani runs failures
   ```
3. **Check setup and runtime docs**:
   - New-user setup: [docs/ONBOARDING.md](docs/ONBOARDING.md) and [docs/SETUP.md](docs/SETUP.md)
   - Runtime internals & locks: [docs/RUNTIME.md](docs/RUNTIME.md)
   - macOS app: [macos/README.md](macos/README.md)
   - Browser extension: [extension/README.md](extension/README.md)

## Generate a Redacted Diagnostic Bundle (`vani support bundle`)

When filing a bug report for the CLI or **Vani Apply.app**, generate a local diagnostic bundle first:

```sh
VANI_NO_KEYCHAIN=1 vani support bundle --out /tmp/vani-support-bundle.json
```

Options:
- `--out PATH`: Write the redacted JSON bundle to `PATH` (if omitted in text mode, writes to `<state dir>/support/vani-support-bundle-<timestamp>.json`).
- `--json`: Print one JSON object on stdout (path, bytes, warnings). With `--out` the file is the bundle; `--json` without `--out` writes no file and echoes the bundle in the reply.
- `--runs N`: Include up to `N` recent run records (default `10`).

`vani support bundle` is **free and offline**: it makes zero network requests, zero LLM calls, and never prompts macOS Keychain.

### What is included
- CLI version, OS, architecture, and Go runtime version
- Config validation status (valid/invalid/unavailable, board count, allowed-host count, and redacted validation error if invalid)
- Recent run summaries and latest failure report
- Bounded fill-issue aggregate counts: **portal and host names** (so which job sites you filled on), exit/trigger counts (keys redacted, at most 20 per host), scan-problem counts. No raw form values or page labels.
- Run summaries include board errors text, and the failure report names **company and board names** you watch.
- Redaction metadata and warnings

All text fields are passed through Vani's secret redactor (API keys, bearer/basic tokens, home directory path, and OS username) and screened against `<state dir>/tracks/identifying-words.txt` (lines containing identifying terms are withheld).

**The bundle fails closed.** If `identifying-words.txt` is missing, unreadable, or has no personal terms, the screen cannot run, so *every* free-text field (run and board errors, failure text, config error text, portal and host names, fill-report exit/trigger keys) is replaced by a `[withheld: ...]` marker and `redaction.free_text_withheld` is `true`. Add at least one term to the file and run the bundle again to get the detail.

### What is excluded by design
- Answer banks (`bank.json`) and contact details
- Resumes and cover letters
- Vault secrets, API keys, and Keychain items
- Private job notes (`jobs note`)
- Work-authorization and sponsorship readings

Always review the generated bundle before pasting or uploading it to a public issue, and check that host and company names are ones you are willing to share.

## Browser Extension Diagnostics

In the **Vani Apply** browser extension popup, open **Settings → Support & Feedback** and click **Copy diagnostics**. This copies only:
- Extension version
- Browser user agent
- Active tab host (never the full URL path/query or any saved answers)

## Opening an Issue

Use the [GitHub issue chooser](https://github.com/bharathvbcr/vani/issues/new/choose) to pick the right form:
- **[Bug report](https://github.com/bharathvbcr/vani/issues/new?template=bug_report.yml)** — CLI, macOS app, extension, or adapter bugs
- **[Feature request](https://github.com/bharathvbcr/vani/issues/new?template=feature_request.yml)** — Enhancements and workflow ideas
- **[Job source or copied-code notice](https://github.com/bharathvbcr/vani/issues/new?template=source_notice.yml)** — Employer/board inclusion or exclusion notices (see [docs/LEGAL.md](docs/LEGAL.md))
