# Security Policy

## Reporting a Vulnerability

**Do not report security vulnerabilities in public GitHub issues, pull requests, or discussions.**

Please report vulnerabilities privately using [GitHub Security Advisories](https://github.com/bharathvbcr/vani/security/advisories/new).

When submitting a report, please include:
- A description of the vulnerability and its potential impact.
- Affected surface (`vani` CLI, `Vani Apply.app`, browser extension, or nested `decide/` / `rkb/` modules).
- Minimal steps to reproduce or a proof of concept.
- Your `vani version` output and OS/browser version if relevant.

## Scope

In scope:
- Unintended leakage of secrets (API keys, Keychain credentials) or personal data (identifying words, resumes, cover letters, answer banks, private job notes, work-authorization/sponsorship readings) to logs, diagnostic bundles, or external hosts/models.
- Egress boundary bypasses (`allowed_hosts`, `robots.txt` handling, or unauthenticated network calls).
- Prompt injection or command injection from untrusted job-posting or web-page text.
- Browser extension privilege, native messaging, or cross-origin isolation bugs.

Out of scope:
- Issues requiring physical access to an unlocked machine with existing access to the user's local state directory.
- Third-party job-board outages or rate limits.

## Privacy Warning for Public Reports

Never post any of the following in public issues or pull requests:
- OpenRouter, Anthropic, Gemini, Adzuna, or other API keys and bearer tokens
- macOS Keychain items or local vault secrets
- Answer banks (`bank.json`), resumes, cover letters, or private job notes
- Personal names, email addresses, phone numbers, home paths, or work-authorization/sponsorship details

When sharing troubleshooting information publicly, use `vani support bundle` (see [SUPPORT.md](SUPPORT.md)) and review the generated file before attaching or pasting it.

## Response Expectations

Vani is maintained as a personal noncommercial project. Security reports sent via GitHub Security Advisories are reviewed on a best-effort basis, with an initial acknowledgment target within 7 days.
