# Extension ingest: scraped jobs and saved searches

When the extension scrapes a listing page, the user can send the jobs to Vani. Vani then:

1. Queues the jobs.
2. Folds them into the ledger and analyses them (triage, then score, then explain).
3. If the user asks, saves the page as a watchlist board, so later runs search it again.

## Why there is a spool

- The daemon holds the ledger's exclusive lock (`ledger.Open`, `filelock.TryLock`) for its whole life, so no other process can write the ledger while it runs.
- The daemon loads `config.json` at start (`cmdDaemon`) and re-reads the whole file before each run and each inbox poll (`env.reloadConfig`). Only the schedule is fixed for the process's life (a change is noted on stderr and applies after a restart; so does a replaced `vani` binary, which the same reload notices and answers with exit 75). A file that cannot be read keeps the previous config and records `config_stale`.

So `vani jobs ingest` does not write the ledger. It writes a batch file to an inbox, and the ledger owner drains the inbox. A poll that leaves the ledger unusable ends the daemon (exit 1, `daemon.ErrFatal`) within one poll interval.

## Flow

```
extension popup / content drawer
  -> runtime message {type:"ingestJobs", page:{url,title}, saveSearch, jobs:[...]}
background.ts
  -> native {op:"jobsIngest", page:{url,title}, save_search, jobs:[...]}
NativeProtocol.swift (Chrome host via JobsBackend; Safari via agent XPC)
  -> `vani jobs ingest --json`, request JSON on stdin (the native request minus "op")
vani jobs ingest
  -> validates the batch and, with save_search, adds the board to config.json
  -> writes <stateDir>/inbox/<ns>-<rand>.json
  -> when the ledger lock is free (no daemon running), drains the inbox now
daemon
  -> drains the inbox every 2 minutes and at the start of each daily run
  -> folds each batch with Reconciler.ReconcilePartial (no absence pass)
  -> advances the new Live keys, bounded by advance_per_run
  -> each daily run re-reads the watchlist, so a saved board is searched from then on
```

## `vani jobs ingest --json`: input on stdin

```json
{
  "page": {"url": "https://careers.acme.com/search?q=engineer", "title": "Jobs at Acme"},
  "save_search": true,
  "jobs": [
    {"title": "...", "company": "...", "location": "...", "url": "https://...",
     "snippet": "...", "posted": "..."}
  ]
}
```

### Bounds

Anything over a bound is refused, never cut.

| Item | Bound |
|---|---|
| stdin | 1 MiB |
| jobs | 1..200 |
| `title` | 1..300 bytes, required |
| `company` | ≤200 bytes |
| `location` | ≤200 bytes |
| `url` | required, http(s), ≤2048 bytes as sent, accepted by `posting.CanonicalURL` |
| `snippet` | ≤4000 bytes; it becomes `Posting.Description`, which is untrusted text |
| `posted` | ≤64 bytes; parsed only when it is RFC 3339, otherwise ignored |
| `page.url` | https only when `save_search` is set, ≤2048 bytes |
| `page.title` | ≤300 bytes |

- A job that breaks a rule is rejected on its own, and the reason is reported. The other jobs are still queued.
- Two jobs with the same canonical URL count once.

### Owner scrub of URLs

Before validation, every job URL and `page.url` is checked against the owner identity (identifying words, letterhead, Jarvis) that also scrubs the text fields.

- A job is keyed by its URL as sent, or it is not queued. The scrub never rewrites a job URL in a way its posting key sees (`posting.CanonicalURL`, which `PageKey` hashes). A job whose scrub would change that canonical URL is rejected at its own index, and the other jobs in the batch still queue:
  - a query parameter named for a credential or an account (the saved-search list below, plus username and user id) gives `url carries a credential parameter (a token, session, password or user id) that its posting key would read; send the link without it`;
  - a parameter whose value names the owner or holds an email address, or a personal-named parameter (phone, first/last/full name, applicant, candidate) whose value holds any contact, a phone number included, gives `url names the owner or holds a contact`.
- Only what the canonical URL drops anyway is scrubbed from a queued job URL: the userinfo, the fragment, and a `utm_*` parameter, even one whose value names the owner. Ad and click trackers (`ref`, `trk`, `gclid`) stay unless their value names the owner. A URL with nothing to drop is kept byte for byte.
- A URL whose host or path names the owner or holds an email address is refused. The path is checked whole after decoding, and each segment is checked as sent and decoded on its own, so an escaped `/` (`ZqTrack%2FOwner`) cannot split an owner word. Query names and values are checked as sent and decoded too: a `+` (`ZqTrack+Owner`) joins an owner word as sent but decodes to a space. A job is rejected at its own index with the reason `url names the owner or holds a contact`. A page URL like that refuses the whole batch (exit 2), and nothing is queued.
- A personal-named parameter whose value holds no owner or contact data is a filter (`candidate_type=experienced`) and stays, on job and page URLs alike.
- Digit runs are not read as phone numbers outside a personal-named parameter (job ids are 10-digit runs on LinkedIn and Greenhouse).
- A parameter the posting identity reads is never dropped for its name: the job-naming parameters (`gh_jid`, `jid`, `job_id`, `jobid`, `req_id`, `career_job_req_id`, `jobId`, `currentJobId`; `internal/joburl.IDParams`) and `for`/`token` on a Greenhouse embedded form (`boards.greenhouse.io/embed/job_app`). The embed `token` counts only when it is held once and is the numeric posting id; a second `token` value, or a `token` that is not a posting id, rejects the job. If an identity parameter names the owner or holds an email address, the job is rejected with `url names the owner or holds a contact`.
- A parameter name counts in its joined and split forms: `user_id`, `userId` and `userid` are all credentials, as are `e_mail` and `pass_word`. `job_id` is neither.
- The job URL bound (2048 bytes) applies to the link as sent, before the scrub: `url exceeds 2048 bytes`.
- A job URL that does not parse or has no host is refused by validation (`url is not http(s)`). A job URL with a host but no host name (`https://:443/jobs/1`) is refused with `url has no host, ...`. A malformed query pair (a `;` separator, a bad `%` escape) in an otherwise valid job URL does not refuse the job: canonicalization drops that pair, so it is neither checked nor stored.
- A nonempty `page.url` with no host name (`https://:443/search` included), that does not parse, or whose query `url.ParseQuery` refuses refuses the whole batch (exit 2, `page.url url has no host, ...`), and nothing is spooled. An omitted `page.url` is valid.
- The page URL is not a posting key, so it is scrubbed, not refused, for a dropped parameter. With `save_search`, a page that lost a parameter the saved board would have kept (one whose value named the owner or held a contact, such as an owner-valued `q`) is not saved: `search.status` is `invalid` with a reason, and the jobs still queue. A page that lost only a tracker or a credential, which the saved board URL drops anyway, is saved as chosen.
- A dropped pair is cut from the page query as sent; every kept pair stays byte for byte and in order, so the scrub does not re-encode the page. A page that is still over 2048 bytes once scrubbed (a path `url.URL` re-escapes) refuses the batch (exit 2, `page.url url exceeds 2048 bytes once scrubbed`), and nothing is spooled.
- With `save_search`, a page that is already a saved `pg` board as sent, but that its scrub changed so the scrubbed URL is no longer that board (a new owner word in its search, a parameter newly read as a credential), keeps that board: the jobs fold under its token, nothing new is saved, and `search.status` is `exists` with the board's token and no URL. The page as sent is that board when the board URL has its scheme, host and path, the page holds every query pair of the board URL, and the page's other pairs are trackers or credentials. The lookup is read-only. A page that is more than one saved board this way refuses the batch (exit 2, `page.url is more than one saved search ...`), so its jobs never queue under the scrape token. A page that is no saved board behaves as above.

## Output on stdout

The exit code is 0 even when some jobs were rejected.

```json
{
  "queued": 12,
  "duplicates": 1,
  "rejected": [{"index": 3, "reason": "url is not http(s)"}],
  "search": {"status": "added|exists|not_requested|unsupported|invalid|error",
             "ats": "gh", "token": "acme", "company": "Acme", "url": "...", "reason": "..."},
  "analysis": "daemon|next_run"
}
```

`analysis` says when the jobs will be analysed:

- `daemon`: a daemon holds the ledger, and its inbox poll will analyse them within minutes.
- `next_run`: no daemon is running. The jobs were folded into the ledger as `live` and wait for the next `run-once` or daemon run.

The output never claims that analysis happened.

Exit codes:

- 2: the payload is malformed, or no job is valid and no search was saved. The reply always carries `"error"` (the Swift host shows only that on a non-zero exit); when jobs were rejected it also carries `rejected`, e.g. `"no job in the batch was valid: job 0: url is not http(s)"`.
- 1: a runtime failure.

## Saving the search (`save_search: true`)

The listing URL becomes one board. It is checked with `config.ValidBoard`, deduplicated with `sameBoard`, and written with `config.Save`. This reuses the `watchlist add` code.

| Listing URL | Board |
|---|---|
| `boards.greenhouse.io/{t}`, `job-boards.greenhouse.io/{t}` | `gh/{t}` |
| `jobs.lever.co/{s}` (`jobs.eu.lever.co` → region `eu`) | `lv/{s}` |
| `jobs.gem.com/{t}` | `gm/{t}` |
| `jobs.smartrecruiters.com/{c}`, `careers.smartrecruiters.com/{c}` | `sr/{c}` |
| `jobs.ashbyhq.com/{n}` | `ab/{n}`. A name with a space (`Hippocratic%20AI`) cannot be a token, which every posting key is built from, so the token is its lower-case slug (`hippocratic-ai`) and `board_name` holds the literal name the API is asked for. |
| `lifeattiktok.com/search[/{id}]` | `tt/tiktok` |
| `wd{N}.myworkdaysite.com/[locale/]recruiting/{tenant}/{site}` | `wd/{tenant}/{site}` on that host (it names no tenant, so the path does), with the search taken from `q` as below. |
| `{tenant}.wd{N}.myworkdayjobs.com/[locale/]{site}` | `wd/{tenant}/{site}`, with host set and the search taken from `q` when present. Only `q` is kept: the adapter applies no facets, so other URL parameters do not narrow the board. Before saving, Vani makes one limit-1 request to the board host (`workday.CheckSize`, through `egress`) for the search's total. A search over the board's cap (`workday.MaxPostings`, 5000, or the board's `max_postings`), which would fail every daily run, is not saved: status `invalid`, with a reason that says to narrow it with search terms. If the request fails, the search is not saved either: status `invalid`, with a reason that says it could not be checked and to try again. In both cases the jobs are still queued. |
| `{tenant}.fa.oraclecloud.com/hcmUI/CandidateExperience/{lang}/sites/{site}` | `oc/{tenant}/{site}` on that host, with search terms parsed from query parameters (`k` or `keyword`) when present. |
| `{client}.jibeapply.com/...` (Jibe's own host; a custom careers domain is not recognised) | `jb/{client}` on that host, with the search from `keywords` (else `q`) and `location` kept as the board's location filter. |
| Workable (`apply.workable.com`), Rippling (`ats.rippling.com`), and per-tenant ATS hosts (Recruitee, Pinpoint, BambooHR, Personio) | Saved as a `pg` board (below) rather than an ATS board, so specific URL search paths, department facets, and query filters are preserved for future Lightpanda scrapes. |
| A known aggregator: linkedin, indeed, glassdoor (and its country sites .co.in, .co.uk, .ca, .com.au, .sg, .de, .fr, .ie), naukri, ziprecruiter, wellfound, dice, monster, simplyhired, plus their subdomains | No board. Status is `unsupported`, with reason "{host} needs a signed-in browser; Vani cannot search it on its own". The jobs are still queued. |
| Any other https page | A `pg` board, described below |

If the config cannot be read or written (or another process holds its update lock for ten seconds), the status is `error` with a `reason`; the jobs are still queued and the exit code is 0. The saved URL drops query parameters that can carry a credential (any name with the word token, auth, key, secret, email, session or sid in it).

For a `pg` board:

- **`token`:** a slug of the host, made unique against the watchlist by adding a short hash of the path.
- **`url`:** the listing URL, scrubbed of tracking parameters. These are `utm_*`, `gclid`, `fbclid`, `msclkid`, `ref`, `refid`, `trk`, `trackingId`, `sid`, `session*` and `token`. Search parameters such as `q`, `location` and `department` are kept, because they are the search.
- **`link_pattern`:** derived from the scraped job URLs. It is `^https://{QuoteMeta(host)}/{QuoteMeta(longest common path prefix)}`.
  - Every scraped job URL must match it, and so must at least two distinct ones.
  - If the job URLs span more than one host, the status is `invalid`, with a reason.
  - The link host may differ from the listing host only when it is same-site (same registrable domain or subdomain) with `page.url` or matches a recognized hosted ATS domain (Workday, Greenhouse, Lever, Ashby, SmartRecruiters, Taleo/Oracle HCM, iCIMS, BambooHR, Rippling, SuccessFactors). The same host-scope rule is enforced for every `jobs[].url` in the extension, Swift native host, and Go CLI.
- **`allowed_hosts`:** the listing host is added. This is the same thing `watchlist add --allow-host` does.
  - **Security impact:** this widens what the daemon may fetch.
  - **Sender and store-build boundaries:** the extension background worker accepts `ingestJobs` only from `popup`, `extensionTab`, and `topFrame` (and `bootCrawler` only from `topFrame`), refusing subframes with `bad_request`. Chrome Web Store (`VANI_STORE_BUILD`) builds refuse `ingestJobs` and `armSaveSearch` with `unavailable`.
  - **Popup-armed `save_search` contract:** `popup` and `extensionTab` senders may set `save_search: true` directly. A `topFrame` sender (such as a multi-page `crawlToVani` run that continues after the popup closes) may send `save_search: true` only by consuming a short-lived, single-use grant stored in `chrome.storage.session` and armed by the toolbar popup (`armSaveSearch`) for that exact `(tabId, pageOrigin)`. The on-page scraped drawer always sends `save_search: false` and directs users to the toolbar popup to save a daily search. Widening `allowed_hosts` never follows from unprompted page content.
  - The `pg` adapter still honours `robots.txt` and pacing.

`company` is taken from the majority company of the scraped jobs. When there is none, it falls back to the page title, then to the host.

## Folding a batch (ledger owner only)

- **Board and keys:** every batch is folded under a `pg` board. Its token is the saved board's token when that board is `pg`, and otherwise the host slug. Each job is keyed `posting.PageKey(token, url)`. No new ATS value is introduced, and no `Board` field is added.
- **Duplicates:** when an ATS board later lists the same role, `twinOf`/`markWeakTwins` marks the weakly keyed record as the duplicate.
- **`Reconciler.ReconcilePartial`:** it shares the listing loop with `Reconcile` but skips the absence pass. A scrape is not a full listing and must never age out records.
- **Bad batch files:** a batch file that cannot be parsed is moved to `inbox/bad/` and reported. Neither the daemon nor the drain retries it. `bad/` keeps the newest 200 files; a drain deletes older ones.
- **Spool full:** with 1,000 batches already waiting, `jobs ingest` fails (exit 1, `error` in the JSON reply: "inbox: spool is full ...") and writes nothing. Drain the inbox (daemon or `vani run`) and send the batch again.
- **Drain bounds:** at most 50 files per drain.

## Native op `jobsIngest`

- **Request:** `{"op":"jobsIngest","page":{...},"save_search":bool,"jobs":[...]}`. Swift checks the shape and the bounds before running the CLI, then passes the CLI's JSON through.
- **Errors:** `{"error","code"}`, where `code` is one of `bad_request`, `unsupported` or `jobs`.
- **What may be logged:** the event and the counts only. Never a page URL, a title or a job.

It replaces the extension's `trackJob`/`jobTrack`. That op was sent, but no host ever handled it.

## Saved searches in the app

`vani watchlist list --json` prints `[{ats, token, company, region?, host?, search?, searches?, url?, link_pattern?}]`. The macOS Jobs tab shows these as "Saved searches".
