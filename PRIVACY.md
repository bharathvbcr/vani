<!-- AUTO-GENERATED from docs/privacy-data-flows.json -->
<!-- Do not edit manually. Run `node scripts/sync-privacy-manifest.mjs` to update. -->

# Vani Privacy Policy

> **Manifest version:** `2026-12-21.1`  
> **Canonical hosted URL:** <https://github.com/bharathvbcr/vani/blob/main/PRIVACY.md>  
> **License & source notices:** [docs/LEGAL.md](docs/LEGAL.md)

## Summary

Vani is a local-first job-listing reader and form-filling assistant across macOS (Vani Apply), a Go daemon (vanid), and a Chrome/Safari WebExtension. Saved answers, fill reports, and activity logs stay on your device, and the browser extension requires no account and sends nothing to a Vani server (there is none). Network traffic occurs when you fetch job listings from configured ATS/job-board sources, when you start a listing crawl in the extension (same-origin requests to the job board you are on), or when you invoke optional AI features (drafting with your configured LLM provider, OpenRouter Liquid decision triage, or AI form review via Claude Code, Antigravity, or Manvi). Vani does not submit forms automatically during Fill; a page is submitted only when you explicitly enable 'Allow submit on this page' and click 'Submit this page'.

## Data Categories

| Category | Description | Local Storage | External Sharing |
| --- | --- | --- | --- |
| **Job-Application Answers Bank** | Reusable answers to job-application questions (work history, education, work authorization, links, custom free-text drafts) plus per-site disable flags. | App Group bank.json (when Vani Apply Mac app is connected) or chrome.storage.local key vaniBank (browser-only installs; optionally encrypted with a passphrase) | Only when you explicitly press Review (personal contact/name/work-authorization values and secrets are withheld; self-ID is included only when opted in). |
| **Voluntary Self-Identification Answers (Opt-In)** | Demographic questions (gender, race/ethnicity, veteran status, disability, sexual orientation). Off by default and masked in the UI. | Same local answers bank (bank.json or chrome.storage.local vaniBank), only when the user enables 'Voluntary Self-ID answers'. | Never sent to Draft or Suggest; included in AI Review only if the user explicitly enabled Voluntary Self-ID. |
| **Diagnostic Fill Reports** | Field labels, widget kinds, match routes, score bands, and timings for fields Fill could not finish, plus learned-label rows on save. Never stores answer values, page values, or secret/self-ID labels. Contact details, emails, and 7+ digit runs are scrubbed best-effort. | App Group fill-reports.jsonl (and one rotated copy fill-reports.1.jsonl) | Never sent off-device. |
| **Local Activity Log** | Event names, page hostnames, and field counts only. Never records question labels or answer values. | App Group activity.jsonl | Never sent off-device. |
| **Job Postings, Marks, Motivation Notes & Resumes** | Fetched public job postings, user-entered saved/applied/hidden marks, motivation notes for 'Why this company?' drafts, and per-job resume PDFs. | Local Vani state directory (~/Library/Application Support/Vani/state) and config (~/Library/Application Support/Vani/config.json) | Job descriptions and motivation notes are sent only to the configured AI provider when you run triage, Draft, or Suggest. |
| **Origin-Scoped Job-Portal Credentials (Isolated)** | Optional exact-origin portal login credentials kept strictly separate from the answer bank, exports, logs, and AI requests. | macOS Keychain (kSecClassInternetPassword in shared Keychain Access Group when Vani Apply Mac app is connected) or mandatory AES-256-GCM encrypted chrome.storage.local key vaniCredentials (browser-only installs) | Never sent off-device, never written to bank.json or exports, and scrubbed from outbound AI requests. |

## Local Storage Paths & Disk Protection

| Surface | Path | Format & Protection | Retention |
| --- | --- | --- | --- |
| **Browser extension (browser-only installs)** | `chrome.storage.local (keys: vaniBank, vaniBankMerged, vaniVaultPref, vaniCredentials); chrome.storage.session (vaniVaultSessionKey, vaniCredentialsSessionKey, only while unlocked)` | vaniBank is plaintext JSON by default (protected at rest by OS disk encryption) with an optional AES-256-GCM browser vault (PBKDF2-SHA256, 310,000 iterations). vaniCredentials is always mandatory AES-256-GCM ciphertext (PBKDF2-SHA256, 310,000 iterations) with no plaintext or disable-encryption mode; derived keys are held only in chrome.storage.session and never in chrome.storage.local. | Stored locally in the browser profile until cleared by the user or migrated to the Vani Apply Mac app (vaniBank merges into bank.json; vaniCredentials requires an explicit unlock-and-transfer into macOS Keychain and never touches bank.json). |
| **Vani Apply macOS app & connected Chrome/Safari extensions** | `macOS Data Protection Keychain (kSecClassInternetPassword, service domain dev.vbcr.vani.credentials, shared Keychain Access Group HAUHVD8M37.dev.vbcr.vani)` | OS-managed encrypted Keychain items scoped by exact portal origin (this-device-only, non-synchronizable); shared between vani-apply-host (Chrome) and VaniApplyExtension (Safari) without writing to bank.json, fill-reports.jsonl, or activity.jsonl. | Stored locally in the macOS Keychain until updated or deleted by the user. |
| **Vani Apply macOS app & connected Chrome/Safari extensions** | `~/Library/Group Containers/HAUHVD8M37.dev.vbcr.vani/apply/bank.json` | Plaintext JSON in mode 0700 directory, file mode 0600; protected at rest by macOS FileVault. | Stored locally until edited, replaced via Import, or deleted by the user. |
| **Vani Apply macOS app** | `~/Library/Group Containers/HAUHVD8M37.dev.vbcr.vani/apply/fill-reports.jsonl (and fill-reports.1.jsonl)` | Append-only JSONL, mode 0600, capped at 2 MiB with one rotated backup. | Bounded by 2 MiB rotation (max two files); delete both files at any time to clear. |
| **Vani Apply macOS app** | `~/Library/Group Containers/HAUHVD8M37.dev.vbcr.vani/apply/activity.jsonl` | Append-only JSONL, mode 0600 (event names, hostnames, and counts only). | Stored locally until deleted by the user. |
| **Go CLI / Daemon (vanid)** | `~/Library/Application Support/Vani/{config.json, state/}` | Local JSON/JSONL ledger, marks, and autofill outcome counts (<state>/autofill/outcomes.jsonl, capped at 4 MiB). | Stored locally until deleted by the user; outcomes.jsonl stops growing at 4 MiB. |

## Opt-In Form Submission

- **Default behavior:** Fill, Suggest, and Review never click a form's Submit button automatically.
- **Opt-in mechanism:** Vani submits a page only when the user explicitly enables the 'Allow submit on this page' checkbox (#submit-arm) and clicks the 'Submit this page' button (#submit-page) in the extension popup.
- **Safeguards:** The submit button remains disabled while '#submit-arm' is unchecked or while required fields are still missing. Submitting a page does not automatically mark the job as Applied.

## Secret Exclusions & Personal Data Protection

- Passwords and password-typed inputs are never captured into the answer bank (vaniBank / bank.json), imported, exported, logged, or sent to any model. Optional origin-scoped portal credentials live exclusively in the macOS Keychain (Mac app mode) or mandatory AES-256-GCM vaniCredentials (browser-only mode), and active credential values are scrubbed from outbound AI requests.
- Payment card numbers, CVV/CVC codes, expiry dates, bank account numbers, routing numbers, and IBANs are refused on every write path (capture, put, import, manual add).
- Government IDs (Social Security Numbers, tax IDs, passport numbers, driver's license numbers) and dates of birth are refused on every write path.
- Security questions, one-time passcodes (OTP/2FA), and CAPTCHAs are never stored or filled.
- Personal data (name, contact details, work authorization) is withheld from AI Review prompts by shape and value scrubbing in both the extension and Go backend (see docs/RUNTIME.md for best-effort scrubber limits).
- Voluntary self-identification questions (gender, race/ethnicity, veteran, disability, orientation) are off by default, masked in the UI, and never sent to Draft or Suggest.

## External Network Traffic & Third-Party Destinations

The browser extension requires no account and sends nothing to a Vani server. Network traffic comes from the local `vani` CLI/daemon, from a listing crawl you start in the extension, and from AI actions you invoke:

| Feature / Flow | Category | When It Runs | Destination | Data Leaving Device | Retention |
| --- | --- | --- | --- | --- | --- |
| **Configured LLM provider (vani draft & re-triage)** | Cloud AI | On demand (when you click Draft, Suggest essay drafting, or Re-triage) | The provider and model set in llm.provider / llm.model of your Vani config (via Manvi), using your own key or account | Question label, public job-posting text, and optional user-authored motivation notes. Never receives saved personal answers, secrets, or self-ID. | Governed by your account terms with that provider |
| **OpenRouter (decision model)** | Cloud AI | When running vanid triage or browser Suggest question classification (when OpenRouter key is configured) | openrouter.ai (the decision model set in your Vani config; google/gemini-decision-2 unless you change it) | Public job-posting text (for triage) or free-text question labels only (for Suggest). Never receives saved personal answers, secrets, or self-ID. | Governed by your OpenRouter account terms |
| **A model provider you add in Settings** | Cloud AI | Off until you add a provider and choose it for the language model, the decision model or a workflow | The API address you enter for that provider, which can be a server on this Mac | The same data the workflow you give it would send to a built-in provider, and that provider's own API key. Never another provider's key. | Governed by your terms with that provider |
| **Model list (Browse in Settings, vani config models --catalog)** | Cloud AI | On demand (when you click Browse beside a model) | The model-list endpoint of the provider you are browsing | That provider's own API key, or nothing for OpenRouter's public list. No job, answer or resume data. | Governed by your terms with that provider |
| **Claude Code (AI form review provider: claude-code)** | Cloud AI Review | On demand (only when you press Review with provider 'claude-code') | Anthropic via local 'claude -p' CLI using your own Claude Code login | Page question labels, field options, non-personal current form values, and non-personal saved answers (secrets and personal name/contact/work-auth values withheld; self-ID only if enabled). Runs with tools, MCP, and session persistence disabled. | Governed by your Claude Code plan; --no-session-persistence is passed on every run |
| **Antigravity (AI form review provider: antigravity)** | Cloud AI Review | On demand (only when you press Review with provider 'antigravity') | Antigravity backend via local 'agy --print' CLI using your Antigravity login, plus ungated Google web search (agy's built-in web search is not permission-gated and remains enabled, sending queries to Google as noted in docs/RUNTIME.md) | Page question labels, field options, non-personal current form values, and non-personal saved answers (secrets and personal name/contact/work-auth values withheld; self-ID only if enabled). Shell, file I/O, URL fetches, subagents, workflows, and MCP are denied via session settings, but built-in Google web search remains enabled. | Governed by your Antigravity plan; Vani deletes each local print-mode conversation immediately after the run via 'agy conversations clean --yes <id>' |
| **Manvi (AI form review provider: manvi)** | Cloud AI Review | On demand (only when you press Review with provider 'manvi') | Your configured llm.provider / llm.model via Manvi (metered by your daily LLM cap) | Page question labels, field options, non-personal current form values, and non-personal saved answers (secrets and personal name/contact/work-auth values withheld; self-ID only if enabled). | Governed by your configured LLM provider terms |
| **Anthropic via Manvi (AI form review provider: anthropic)** | Cloud AI Review | On demand (only when you press Review with provider 'anthropic' or configure workflows.autofill_review) | Anthropic API (api.anthropic.com) via Manvi using your configured key or account (metered by your daily LLM cap) | Page question labels, field options, non-personal current form values, and non-personal saved answers (secrets and personal name/contact/work-auth values withheld; self-ID only if enabled). | Governed by your Anthropic account/API terms |
| **Google AI Studio / Gemini via Manvi (AI form review provider: gemini)** | Cloud AI Review | On demand (only when you press Review with provider 'gemini' or configure workflows.autofill_review) | Google AI Studio / Gemini API (generativelanguage.googleapis.com) via Manvi using your configured key (metered by your daily LLM cap) | Page question labels, field options, non-personal current form values, and non-personal saved answers (secrets and personal name/contact/work-auth values withheld; self-ID only if enabled). | Governed by your Google AI Studio / Gemini API terms |
| **SubQ Snap Decision Model (AI form review provider: subq)** | Cloud AI Review | On demand (only when you press Review with provider 'subq' or configure workflows.autofill_review) | api.subq.ai (SubQ Snap decision model via fielddecide, metered by your daily decision cap) | Page question labels, choice options, and non-personal candidate answer labels/values for unmatched fields (secrets and personal values scrubbed/withheld; typed and confident fields are skipped). | Governed by your SubQ account/API terms |
| **OpenRouter Liquid Decision Model (AI form review provider: openrouter)** | Cloud AI Review | On demand (only when you press Review with provider 'openrouter' or configure workflows.autofill_review) | openrouter.ai (Liquid decision model via fielddecide, metered by your daily decision cap) | Page question labels, choice options, and non-personal candidate answer labels/values for unmatched fields (secrets and personal values scrubbed/withheld; typed and confident fields are skipped). | Governed by your OpenRouter account terms |
| **Gemini Decision Model (AI form review provider: gemini-decision)** | Cloud AI Review | On demand (only when you press Review with provider 'gemini-decision' or configure workflows.autofill_review) | generativelanguage.googleapis.com (Gemini Decisions API via fielddecide, metered by your daily decision cap) | Page question labels, choice options, and non-personal candidate answer labels/values for unmatched fields (secrets and personal values scrubbed/withheld; typed and confident fields are skipped). | Governed by your Google AI Studio / Gemini API terms |
| **39 Built-in ATS & Job-Board Platforms** | Job Ingestion | When vanid runs scheduled or manual job-listing ingestion for boards you configure | Public career pages, ATS JSON APIs, and job-search APIs/MCP servers across the 39 built-in platforms listed below (plus optional user-configured XML feeds, career pages, and freehire.me board suggestions) | Read-only HTTP requests identifying as 'Vani/0.1 (+personal job-listing reader)' and search parameters (no user profile, resume, cookies, or account logins; Adzuna uses your own free API key when configured). | Stateless read-only HTTP fetches; governed by each board operator's server logs |
| **Browser extension listing crawl ('Crawl all pages')** | Job Ingestion (browser) | Only when you start a crawl from the scraper on a job-listing page | The job board you are on: same-origin requests (the board's own listing API or its next-page links); links to other sites are never followed | Ordinary page and listing-API requests made with your browser's session for that board; the listings read are handed to the local vani daemon. No saved answers are sent. | Governed by that job board's server logs |

## Supported ATS & Job-Board Platforms (39)

When you configure boards for `vanid` ingestion, Vani sends read-only HTTP requests to public career pages, ATS APIs, or job-search endpoints across these built-in platforms:

| Code | Platform | Endpoint / Host Pattern |
| --- | --- | --- |
| `gh` | Greenhouse | `boards-api.greenhouse.io / boards.greenhouse.io` |
| `lv` | Lever | `api.lever.co / api.eu.lever.co` |
| `ab` | Ashby | `api.ashbyhq.com / jobs.ashbyhq.com` |
| `wd` | Workday | `*.myworkdayjobs.com / *.myworkdaysite.com` |
| `az` | Amazon | `amazon.jobs` |
| `gg` | Google | `google.com/about/careers` |
| `ap` | Apple | `jobs.apple.com` |
| `ef` | Eightfold | `*.eightfold.ai / employer PCSX career sites` |
| `jb` | Jibe | `iCIMS Jibe career sites` |
| `gm` | Gem | `api.gem.com/job_board/v0 / jobs.gem.com` |
| `sr` | SmartRecruiters | `api.smartrecruiters.com / jobs.smartrecruiters.com` |
| `ib` | IBM | `careers.ibm.com` |
| `av` | Avature | `*.avature.net / employer Avature portals` |
| `ds` | D. E. Shaw | `deshaw.com/careers` |
| `at` | Atlassian | `atlassian.com/careers` |
| `mt` | Meta | `www.metacareers.com` |
| `jv` | Jobvite | `jobs.jobvite.com` |
| `oc` | Oracle HCM | `Oracle Recruiting Cloud candidate-experience sites` |
| `rp` | Rippling | `api.rippling.com` |
| `wk` | Workable | `apply.workable.com` |
| `rc` | Recruitee | `*.recruitee.com` |
| `pp` | Pinpoint | `*.pinpointhq.com` |
| `bh` | BambooHR | `*.bamboohr.com/careers` |
| `ps` | Personio | `*.jobs.personio.com` |
| `bz` | Breezy HR | `*.breezy.hr` |
| `tm` | Teamtailor | `*.teamtailor.com` |
| `hv` | HireHive | `*.hirehive.com` |
| `hb` | HiBob | `*.careers.hibob.com` |
| `mn` | Manatal | `api.manatal.com / www.careers-page.com` |
| `jz` | JazzHR | `*.applytojob.com` |
| `ic` | iCIMS | `*.icims.com` |
| `tt` | TikTok | `lifeattiktok.com` |
| `tb` | TalentBrew | `Radancy TalentBrew career sites` |
| `sf` | SAP SuccessFactors | `*.successfactors.com / *.successfactors.eu / *.sapsf.com / *.sapsf.eu / employer CSB career sites` |
| `hm` | Himalayas | `himalayas.app/jobs/api/search` |
| `ro` | Remote OK | `remoteok.com/api` |
| `zr` | ZipRecruiter | `api.ziprecruiter.com/mcp` |
| `dc` | Dice | `mcp.dice.com/mcp` |
| `ad` | Adzuna | `api.adzuna.com` |

## Browser Extension Host Permissions (26)

The Chrome and Safari WebExtension requests static content-script access only for the following built-in ATS, auth, and apply host patterns (plus `activeTab` when you invoke it on another page):

- `https://boards.greenhouse.io/*`
- `https://job-boards.greenhouse.io/*`
- `https://boards.eu.greenhouse.io/*`
- `https://job-boards.eu.greenhouse.io/*`
- `https://jobs.lever.co/*`
- `https://jobs.eu.lever.co/*`
- `https://jobs.ashbyhq.com/*`
- `https://*.myworkdayjobs.com/*`
- `https://*.myworkdaysite.com/*`
- `https://*.workday.com/*`
- `https://*.myworkday.com/*`
- `https://*.smartrecruiters.com/*`
- `https://apply.workable.com/*`
- `https://*.icims.com/*`
- `https://*.bamboohr.com/*`
- `https://jobs.jobvite.com/*`
- `https://*.successfactors.com/*`
- `https://*.successfactors.eu/*`
- `https://*.sapsf.com/*`
- `https://*.sapsf.eu/*`
- `https://*.taleo.net/*`
- `https://*.oraclecloud.com/*`
- `https://*.rippling-ats.com/*`
- `https://ats.rippling.com/*`
- `https://www.linkedin.com/*`
- `https://smartapply.indeed.com/*`

### Opt-In Optional Host Permissions (1)

For custom employer career sites and third-party SSO hosts not listed above, the extension declares the following optional host permission scope. Access is never granted by default; it is requested per origin only when you click **Enable on this site** in the popup, and can be revoked at any time in **Settings** or browser extension settings:

- `https://*/*`

## Retention Windows

| Scope | Retention Window |
| --- | --- |
| **Local answer bank (vaniBank / bank.json)** | Retained on your device until you edit, delete, or clear extension/app data. |
| **Diagnostic fill reports (fill-reports.jsonl)** | Capped at 2 MiB with one rotated file (fill-reports.1.jsonl); delete manually to clear immediately. |
| **Autofill outcome telemetry (<state>/autofill/outcomes.jsonl)** | Counts and timings only (no labels or values); stops growing at 4 MiB. |
| **Third-party AI providers (your configured LLM provider, OpenRouter, Claude Code, Antigravity, Manvi)** | Governed by your own account/API plan with each provider. For Antigravity, Vani runs 'agy conversations clean --yes <id>' after every print-mode review to delete local conversation history. |
| **ATS and job-board platforms** | Public listing fetches are read-only; when you submit an application, retention is governed by that employer or ATS. |

## Contact & Takedown Requests

- **GitHub Issues:** <https://github.com/bharathvbcr/vani/issues>
- **Notes:** For privacy questions, source inclusion/exclusion requests, or data-handling inquiries, open an issue on GitHub.
